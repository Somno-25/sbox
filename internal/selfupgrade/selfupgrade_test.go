package selfupgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.2.0", "1.3.0", -1},
		{"v1.2.0", "v1.3.0", -1},
		{"1.2.0", "v1.2.0", 0},
		{"v1.3.0", "v1.2.0", 1},
		{"v1.10.0", "v1.2.0", 1},
		{"v1.3.0-rc.1", "v1.3.0", -1},
		{"v1.3.0", "v1.3.0-dev", 1},
		{"dev", "v1.0.0", -1},
		{"0.1.0-dev", "v1.3.0", -1},
		{"v1.2.3+build1", "1.2.3", 0},
	}
	for _, tc := range cases {
		got := CompareSemver(tc.a, tc.b)
		if got != tc.want {
			t.Errorf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestShouldAutoUpgradeAgent(t *testing.T) {
	cases := []struct {
		master  string
		agent   string
		wantTag string
		wantOK  bool
	}{
		{"2.1.1", "2.0.0", "v2.1.1", true},
		{"v2.1.1", "v2.1.0", "v2.1.1", true},
		{"2.1.1", "dev", "v2.1.1", true},
		{"2.1.1", "2.1.1", "", false},
		{"2.1.0", "2.1.1", "", false},
		{"dev", "2.0.0", "", false},
		{"0.1.0", "0.0.9", "", false},
		{"2.1.1", "", "", false},
	}
	for _, tc := range cases {
		tag, ok := ShouldAutoUpgradeAgent(tc.master, tc.agent)
		if ok != tc.wantOK || tag != tc.wantTag {
			t.Errorf("ShouldAutoUpgradeAgent(%q, %q) = (%q, %v), want (%q, %v)",
				tc.master, tc.agent, tag, ok, tc.wantTag, tc.wantOK)
		}
	}
}

func TestParseChecksumForAsset(t *testing.T) {
	hash := strings.Repeat("a", 64)
	content := fmt.Sprintf(`
# comment line
%s  sbox-panel-linux-amd64
%s *./sbox-panel-linux-arm64
`, hash, strings.Repeat("b", 64))

	got, ok := parseChecksumForAsset(content, "sbox-panel-linux-amd64")
	if !ok || got != hash {
		t.Fatalf("expected %s, got %q (ok=%v)", hash, got, ok)
	}
	got2, ok2 := parseChecksumForAsset(content, "sbox-panel-linux-arm64")
	if !ok2 || got2 != strings.Repeat("b", 64) {
		t.Fatalf("expected arm64 checksum, got %q (ok=%v)", got2, ok2)
	}
	if _, found := parseChecksumForAsset(content, "missing-asset"); found {
		t.Fatalf("expected missing-asset not found")
	}
}

func TestCheckLatestAndPrepareUpgrade_EndToEnd(t *testing.T) {
	// Save & restore package hooks.
	origGOOS, origGOARCH := targetGOOS, targetGOARCH
	origResolve, origVerify := resolveExePath, verifyBinaryFunc
	defer func() {
		targetGOOS, targetGOARCH = origGOOS, origGOARCH
		resolveExePath, verifyBinaryFunc = origResolve, origVerify
	}()

	targetGOOS = "linux"
	targetGOARCH = "amd64"

	oldContent := []byte("#!/bin/sh\necho sbox-panel 1.2.0\n")
	newContent := []byte("#!/bin/sh\necho sbox-panel 1.3.0\n")
	sum := sha256.Sum256(newContent)
	newSHA := hex.EncodeToString(sum[:])

	var srv *httptest.Server
	serveBadChecksum := false
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/Somno-25/sbox/releases/latest", "/repos/Somno-25/sbox/releases/tags/v1.3.0":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     "v1.3.0",
				"name":         "v1.3.0",
				"html_url":     "https://github.com/Somno-25/sbox/releases/tag/v1.3.0",
				"body":         "In-place self-upgrade support",
				"published_at": "2026-12-01T10:00:00Z",
				"assets": []map[string]any{
					{
						"name":                 "sbox-panel-linux-amd64",
						"size":                 len(newContent),
						"browser_download_url": srv.URL + "/download/sbox-panel-linux-amd64",
					},
					{
						"name":                 "checksums.txt",
						"size":                 128,
						"browser_download_url": srv.URL + "/download/checksums.txt",
					},
				},
			})
		case "/download/sbox-panel-linux-amd64":
			_, _ = w.Write(newContent)
		case "/download/checksums.txt":
			if serveBadChecksum {
				_, _ = fmt.Fprintf(w, "%s  sbox-panel-linux-amd64\n", strings.Repeat("0", 64))
			} else {
				_, _ = fmt.Fprintf(w, "%s  sbox-panel-linux-amd64\n", newSHA)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 1. CheckLatest reports update available and CanSelfUpgrade=true for linux/amd64
	check, err := CheckLatest(context.Background(), "1.2.0", DefaultRepo, "", srv.URL)
	if err != nil {
		t.Fatalf("CheckLatest failed: %v", err)
	}
	if !check.HasUpdate || check.LatestVersion != "v1.3.0" || !check.CanSelfUpgrade ||
		check.AssetName != "sbox-panel-linux-amd64" || check.ChecksumsURL == "" {
		t.Fatalf("unexpected CheckResult: %+v", check)
	}

	// Prepare temp fake executable directory.
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "sbox-panel")
	if err := os.WriteFile(exePath, oldContent, 0o755); err != nil {
		t.Fatalf("write fake exe: %v", err)
	}
	resolveExePath = func() (string, error) { return exePath, nil }
	verifyBinaryFunc = func(_ context.Context, path string) (string, error) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if !strings.Contains(string(raw), "1.3.0") {
			return "", fmt.Errorf("unexpected binary payload")
		}
		return "sbox-panel 1.3.0", nil
	}

	// 2. SHA-256 mismatch MUST be rejected without modifying live binary!
	serveBadChecksum = true
	badRes, _, badErr := PrepareUpgrade(context.Background(), UpgradeOptions{
		TargetVersion:  "v1.3.0",
		CurrentVersion: "1.2.0",
		DataDir:        tmpDir,
		APIBaseURL:     srv.URL,
	})
	if badErr == nil || badRes.Success || !strings.Contains(badErr.Error(), "SHA-256") {
		t.Fatalf("expected SHA-256 mismatch failure, got res=%+v err=%v", badRes, badErr)
	}
	stillOld, _ := os.ReadFile(exePath)
	if string(stillOld) != string(oldContent) {
		t.Fatalf("live binary was modified despite checksum failure!")
	}

	// 3. Valid checksum succeeds: backs up old binary to .bak and atomically swaps new binary.
	serveBadChecksum = false
	res, newPath, err := PrepareUpgrade(context.Background(), UpgradeOptions{
		TargetVersion:  "latest",
		CurrentVersion: "1.2.0",
		DataDir:        tmpDir,
		APIBaseURL:     srv.URL,
	})
	if err != nil || !res.Success || !res.Restarting || res.ToVersion != "v1.3.0" || newPath != exePath {
		t.Fatalf("PrepareUpgrade failed: res=%+v newPath=%q err=%v", res, newPath, err)
	}

	swapped, _ := os.ReadFile(exePath)
	if string(swapped) != string(newContent) {
		t.Fatalf("expected new binary at %s, got %q", exePath, string(swapped))
	}
	bak, err := os.ReadFile(exePath + ".bak")
	if err != nil || string(bak) != string(oldContent) {
		t.Fatalf("expected backup of old binary at %s.bak, got %q (err=%v)", exePath, string(bak), err)
	}
}

func TestReExecSelfOnWindowsReturnsUnsupported(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows-only check")
	}
	if err := ReExecSelf("C:\\nonexistent.exe"); err == nil {
		t.Fatalf("expected ReExecSelf to return unsupported error on Windows")
	}
}
