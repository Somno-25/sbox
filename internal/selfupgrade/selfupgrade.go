package selfupgrade

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultRepo is the default GitHub repository hosting sbox-panel releases.
	DefaultRepo = "Somno-25/sbox"

	defaultGitHubAPIBase = "https://api.github.com"
	maxDownloadBytes     = 100 << 20 // 100 MiB cap
	maxChecksumsBytes    = 1 << 20   // 1 MiB cap
	downloadTimeout      = 120 * time.Second
	apiTimeout           = 25 * time.Second
	verifyTimeout        = 10 * time.Second
)

// Package-private hooks overridable in unit tests.
var (
	targetGOOS       = runtime.GOOS
	targetGOARCH     = runtime.GOARCH
	resolveExePath   = defaultResolveExePath
	verifyBinaryFunc = defaultVerifyBinary
	upgradeMu        sync.Mutex
)

// CheckResult describes the latest available release relative to the running binary.
type CheckResult struct {
	CurrentVersion string `json:"current_version"`
	LatestVersion  string `json:"latest_version"`
	HasUpdate      bool   `json:"has_update"`
	ReleaseURL     string `json:"release_url,omitempty"`
	PublishedAt    string `json:"published_at,omitempty"`
	Notes          string `json:"notes,omitempty"`
	AssetName      string `json:"asset_name,omitempty"`
	DownloadURL    string `json:"download_url,omitempty"`
	ChecksumsURL   string `json:"checksums_url,omitempty"`
	Size           int64  `json:"size,omitempty"`
	CanSelfUpgrade bool   `json:"can_self_upgrade"`
	Reason         string `json:"reason,omitempty"`
}

// UpgradeOptions controls an in-place sbox-panel self-upgrade.
type UpgradeOptions struct {
	TargetVersion  string `json:"version,omitempty"` // "" or "latest" -> latest release
	Repo           string `json:"repo,omitempty"`    // default "Somno-25/sbox"
	ProxyURL       string `json:"proxy_url,omitempty"`
	DataDir        string `json:"-"`
	CurrentVersion string `json:"-"`
	APIBaseURL     string `json:"-"` // optional for httptest
}

// UpgradeResult reports the outcome of a panel self-upgrade operation.
type UpgradeResult struct {
	Success     bool   `json:"success"`
	FromVersion string `json:"from_version"`
	ToVersion   string `json:"to_version"`
	BinaryPath  string `json:"binary_path,omitempty"`
	Restarting  bool   `json:"restarting"`
	Message     string `json:"message"`
}

type githubRelease struct {
	TagName     string        `json:"tag_name"`
	Name        string        `json:"name"`
	HTMLURL     string        `json:"html_url"`
	Body        string        `json:"body"`
	Draft       bool          `json:"draft"`
	Prerelease  bool          `json:"prerelease"`
	PublishedAt string        `json:"published_at"`
	Assets      []githubAsset `json:"assets"`
}

type githubAsset struct {
	Name               string `json:"name"`
	Size               int64  `json:"size"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

// CanSelfUpgrade reports whether the current platform supports Linux in-place self-upgrade.
func CanSelfUpgrade() bool {
	return targetGOOS == "linux"
}

// SetHooksForTesting overrides platform/executable/verification hooks for unit tests
// and returns a restore function. Not safe for concurrent use across parallel tests.
func SetHooksForTesting(goos, goarch string, resolveFn func() (string, error), verifyFn func(context.Context, string) (string, error)) func() {
	origGOOS, origGOARCH := targetGOOS, targetGOARCH
	origResolve, origVerify := resolveExePath, verifyBinaryFunc
	if goos != "" {
		targetGOOS = goos
	}
	if goarch != "" {
		targetGOARCH = goarch
	}
	if resolveFn != nil {
		resolveExePath = resolveFn
	}
	if verifyFn != nil {
		verifyBinaryFunc = verifyFn
	}
	return func() {
		targetGOOS, targetGOARCH = origGOOS, origGOARCH
		resolveExePath, verifyBinaryFunc = origResolve, origVerify
	}
}

// CheckLatest queries GitHub Releases for the latest version matching the host OS/arch.
func CheckLatest(ctx context.Context, currentVersion, repo, proxyURL, apiBaseURL string) (*CheckResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	repo = normalizeRepo(repo)
	apiBase := normalizeAPIBase(apiBaseURL)

	rel, err := fetchLatestRelease(ctx, apiBase, repo, proxyURL)
	if err != nil {
		return nil, err
	}

	return buildCheckResult(currentVersion, rel), nil
}

// PrepareUpgrade downloads, SHA-256 verifies, sanity-checks, and atomically swaps the new binary.
// The caller is responsible for flushing responses and invoking ReExecSelf(newExePath).
func PrepareUpgrade(ctx context.Context, opts UpgradeOptions) (result UpgradeResult, newExePath string, err error) {
	if !upgradeMu.TryLock() {
		return UpgradeResult{
			Success:     false,
			FromVersion: strings.TrimSpace(opts.CurrentVersion),
			Message:     "panel self-upgrade is already in progress",
		}, "", errors.New("selfupgrade: upgrade already in progress")
	}
	defer upgradeMu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}

	fromVer := strings.TrimSpace(opts.CurrentVersion)
	repo := normalizeRepo(opts.Repo)
	apiBase := normalizeAPIBase(opts.APIBaseURL)
	targetVer := strings.TrimSpace(opts.TargetVersion)

	var rel *githubRelease
	if targetVer == "" || strings.EqualFold(targetVer, "latest") {
		rel, err = fetchLatestRelease(ctx, apiBase, repo, opts.ProxyURL)
	} else {
		rel, err = fetchReleaseByTag(ctx, apiBase, repo, targetVer, opts.ProxyURL)
	}
	if err != nil {
		return UpgradeResult{
			Success:     false,
			FromVersion: fromVer,
			Message:     fmt.Sprintf("failed to fetch release metadata: %v", err),
		}, "", err
	}

	asset, checksumsAsset := selectAssets(rel.Assets, targetGOOS, targetGOARCH)
	if asset == nil {
		e := fmt.Errorf("no release asset found for %s/%s in %s", targetGOOS, targetGOARCH, rel.TagName)
		return UpgradeResult{
			Success:     false,
			FromVersion: fromVer,
			ToVersion:   rel.TagName,
			Message:     e.Error(),
		}, "", e
	}

	exePath, exeErr := resolveExePath()
	if exeErr != nil {
		return UpgradeResult{
			Success:     false,
			FromVersion: fromVer,
			ToVersion:   rel.TagName,
			Message:     fmt.Sprintf("resolve executable path: %v", exeErr),
		}, "", exeErr
	}
	exeDir := filepath.Dir(exePath)

	// Determine staging directory: prefer <exeDir> for atomic rename; fall back to <DataDir>/bin
	// when <exeDir> is read-only (e.g. legacy systemd unit with ProtectSystem=strict).
	inPlace := true
	stageDir := exeDir
	stagedPath := filepath.Join(exeDir, ".sbox-panel-upgrade.tmp")
	if !isDirWritable(exeDir) {
		inPlace = false
		dataDir := strings.TrimSpace(opts.DataDir)
		if dataDir == "" {
			e := fmt.Errorf("executable directory %s is not writable and data_dir is unset", exeDir)
			return UpgradeResult{
				Success:     false,
				FromVersion: fromVer,
				ToVersion:   rel.TagName,
				Message:     e.Error(),
			}, "", e
		}
		stageDir = filepath.Join(dataDir, "bin")
		if mkErr := os.MkdirAll(stageDir, 0o755); mkErr != nil {
			e := fmt.Errorf("executable directory %s is not writable and failed to create fallback dir %s: %w", exeDir, stageDir, mkErr)
			return UpgradeResult{
				Success:     false,
				FromVersion: fromVer,
				ToVersion:   rel.TagName,
				Message:     e.Error(),
			}, "", e
		}
		stagedPath = filepath.Join(stageDir, ".sbox-panel-upgrade.tmp")
		log.Printf("selfupgrade: executable dir %s is read-only; falling back to %s/sbox-panel.new", exeDir, stageDir)
	}

	// Clean up any leftover temp file from an aborted run and ensure removal on failure.
	_ = os.Remove(stagedPath)
	cleanupStaged := true
	defer func() {
		if cleanupStaged {
			_ = os.Remove(stagedPath)
		}
	}()

	dlCtx, dlCancel := context.WithTimeout(ctx, downloadTimeout)
	defer dlCancel()

	actualHash, err := downloadFileWithSHA256(dlCtx, asset.BrowserDownloadURL, opts.ProxyURL, stagedPath)
	if err != nil {
		return UpgradeResult{
			Success:     false,
			FromVersion: fromVer,
			ToVersion:   rel.TagName,
			Message:     fmt.Sprintf("download %s failed: %v", asset.Name, err),
		}, "", err
	}

	// Strictly verify SHA-256 against checksums.txt whenever checksums.txt is present in the release.
	if checksumsAsset != nil && strings.TrimSpace(checksumsAsset.BrowserDownloadURL) != "" {
		checksumsRaw, csErr := downloadSmallText(dlCtx, checksumsAsset.BrowserDownloadURL, opts.ProxyURL, maxChecksumsBytes)
		if csErr != nil {
			return UpgradeResult{
				Success:     false,
				FromVersion: fromVer,
				ToVersion:   rel.TagName,
				Message:     fmt.Sprintf("download checksums.txt failed: %v", csErr),
			}, "", csErr
		}
		expectedHash, found := parseChecksumForAsset(checksumsRaw, asset.Name)
		if !found {
			e := fmt.Errorf("checksums.txt does not contain an entry for %s", asset.Name)
			return UpgradeResult{
				Success:     false,
				FromVersion: fromVer,
				ToVersion:   rel.TagName,
				Message:     e.Error(),
			}, "", e
		}
		if !strings.EqualFold(actualHash, expectedHash) {
			e := fmt.Errorf("SHA-256 checksum mismatch for %s: expected %s, got %s", asset.Name, expectedHash, actualHash)
			return UpgradeResult{
				Success:     false,
				FromVersion: fromVer,
				ToVersion:   rel.TagName,
				Message:     e.Error(),
			}, "", e
		}
	}

	if err := os.Chmod(stagedPath, 0o755); err != nil {
		return UpgradeResult{
			Success:     false,
			FromVersion: fromVer,
			ToVersion:   rel.TagName,
			Message:     fmt.Sprintf("chmod staged binary: %v", err),
		}, "", err
	}

	// Sanity-verify the downloaded binary before touching the live executable.
	verifyCtx, verifyCancel := context.WithTimeout(ctx, verifyTimeout)
	verOut, verifyErr := verifyBinaryFunc(verifyCtx, stagedPath)
	verifyCancel()
	if verifyErr != nil {
		e := fmt.Errorf("staged binary sanity check failed: %w", verifyErr)
		return UpgradeResult{
			Success:     false,
			FromVersion: fromVer,
			ToVersion:   rel.TagName,
			Message:     e.Error(),
		}, "", e
	}

	toVer := strings.TrimSpace(rel.TagName)
	if parsed := parseVersionFromOutput(verOut); parsed != "" && toVer == "" {
		toVer = parsed
	}

	if inPlace {
		// Copy active binary to <exePath>.bak safely before atomic rename so live binary is never missing.
		if _, statErr := os.Stat(exePath); statErr == nil {
			bakPath := exePath + ".bak"
			if bakErr := copyFileAtomic(exePath, bakPath, 0o755); bakErr != nil {
				log.Printf("selfupgrade: warn: backup %s -> %s failed: %v", exePath, bakPath, bakErr)
			}
		}

		if err := replaceFile(stagedPath, exePath); err != nil {
			return UpgradeResult{
				Success:     false,
				FromVersion: fromVer,
				ToVersion:   toVer,
				Message:     fmt.Sprintf("atomic replace %s failed: %v", exePath, err),
			}, "", err
		}
		cleanupStaged = false
		_ = os.Chmod(exePath, 0o755)

		return UpgradeResult{
			Success:     true,
			FromVersion: fromVer,
			ToVersion:   toVer,
			BinaryPath:  exePath,
			Restarting:  CanSelfUpgrade(),
			Message:     fmt.Sprintf("upgraded binary in-place to %s (%s)", toVer, exePath),
		}, exePath, nil
	}

	// Read-only executable directory fallback: place verified binary at <DataDir>/bin/sbox-panel.new.
	fallbackPath := filepath.Join(stageDir, "sbox-panel.new")
	if err := replaceFile(stagedPath, fallbackPath); err != nil {
		return UpgradeResult{
			Success:     false,
			FromVersion: fromVer,
			ToVersion:   toVer,
			Message:     fmt.Sprintf("move staged binary to %s failed: %v", fallbackPath, err),
		}, "", err
	}
	cleanupStaged = false
	_ = os.Chmod(fallbackPath, 0o755)

	note := fmt.Sprintf("executable dir %s is read-only; staged verified %s at %s (update systemd ReadWritePaths to persist across service restarts)", exeDir, toVer, fallbackPath)
	return UpgradeResult{
		Success:     true,
		FromVersion: fromVer,
		ToVersion:   toVer,
		BinaryPath:  fallbackPath,
		Restarting:  CanSelfUpgrade(),
		Message:     note,
	}, fallbackPath, nil
}

func buildCheckResult(currentVersion string, rel *githubRelease) *CheckResult {
	cur := strings.TrimSpace(currentVersion)
	latest := strings.TrimSpace(rel.TagName)
	asset, checksumsAsset := selectAssets(rel.Assets, targetGOOS, targetGOARCH)

	res := &CheckResult{
		CurrentVersion: cur,
		LatestVersion:  latest,
		HasUpdate:      CompareSemver(cur, latest) < 0,
		ReleaseURL:     strings.TrimSpace(rel.HTMLURL),
		PublishedAt:    strings.TrimSpace(rel.PublishedAt),
		Notes:          strings.TrimSpace(rel.Body),
		CanSelfUpgrade: targetGOOS == "linux",
	}
	if asset != nil {
		res.AssetName = asset.Name
		res.DownloadURL = asset.BrowserDownloadURL
		res.Size = asset.Size
	}
	if checksumsAsset != nil {
		res.ChecksumsURL = checksumsAsset.BrowserDownloadURL
	}

	if targetGOOS != "linux" {
		res.CanSelfUpgrade = false
		res.Reason = fmt.Sprintf("in-place self-upgrade is supported on Linux only (current OS: %s)", targetGOOS)
	} else if asset == nil {
		res.CanSelfUpgrade = false
		res.Reason = fmt.Sprintf("release %s does not include binary asset for %s/%s", latest, targetGOOS, targetGOARCH)
	}
	return res
}

func selectAssets(assets []githubAsset, goos, goarch string) (binAsset, checksums *githubAsset) {
	wantExact := fmt.Sprintf("sbox-panel-%s-%s", goos, goarch)
	wantExe := wantExact + ".exe"

	for i := range assets {
		a := &assets[i]
		name := strings.TrimSpace(a.Name)
		switch {
		case strings.EqualFold(name, "checksums.txt"):
			checksums = a
		case name == wantExact:
			binAsset = a
		case goos == "windows" && name == wantExe && binAsset == nil:
			binAsset = a
		}
	}
	return binAsset, checksums
}

func fetchLatestRelease(ctx context.Context, apiBase, repo, proxyURL string) (*githubRelease, error) {
	latestURL := fmt.Sprintf("%s/repos/%s/releases/latest", apiBase, repo)
	rel, status, err := fetchSingleRelease(ctx, latestURL, proxyURL)
	if err == nil && rel != nil && !rel.Draft {
		return rel, nil
	}
	if status != http.StatusNotFound {
		return nil, err
	}

	// Fallback to listing top 5 releases if /releases/latest returns 404.
	listURL := fmt.Sprintf("%s/repos/%s/releases?per_page=5", apiBase, repo)
	list, listErr := fetchReleaseList(ctx, listURL, proxyURL)
	if listErr != nil {
		return nil, listErr
	}
	var fallback *githubRelease
	for i := range list {
		r := &list[i]
		if r.Draft {
			continue
		}
		if !r.Prerelease {
			return r, nil
		}
		if fallback == nil {
			fallback = r
		}
	}
	if fallback != nil {
		return fallback, nil
	}
	return nil, fmt.Errorf("no published releases found in %s", repo)
}

func fetchReleaseByTag(ctx context.Context, apiBase, repo, tag, proxyURL string) (*githubRelease, error) {
	candidates := []string{tag}
	if !strings.HasPrefix(tag, "v") && !strings.HasPrefix(tag, "V") {
		candidates = []string{"v" + tag, tag}
	} else {
		candidates = []string{tag, strings.TrimPrefix(strings.TrimPrefix(tag, "v"), "V")}
	}

	var lastErr error
	for _, cand := range candidates {
		tagURL := fmt.Sprintf("%s/repos/%s/releases/tags/%s", apiBase, repo, url.PathEscape(cand))
		rel, status, err := fetchSingleRelease(ctx, tagURL, proxyURL)
		if err == nil && rel != nil {
			return rel, nil
		}
		lastErr = err
		if status != http.StatusNotFound {
			break
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("release tag %q not found", tag)
	}
	return nil, lastErr
}

func fetchSingleRelease(ctx context.Context, rawURL, proxyURL string) (*githubRelease, int, error) {
	client, finalURL, err := clientAndURLForProxy(rawURL, proxyURL, false, apiTimeout)
	if err != nil {
		return nil, 0, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, finalURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", "sbox-panel")
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, resp.StatusCode, fmt.Errorf("github API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var rel githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&rel); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("decode release JSON: %w", err)
	}
	return &rel, resp.StatusCode, nil
}

func fetchReleaseList(ctx context.Context, rawURL, proxyURL string) ([]githubRelease, error) {
	client, finalURL, err := clientAndURLForProxy(rawURL, proxyURL, false, apiTimeout)
	if err != nil {
		return nil, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, apiTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, finalURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "sbox-panel")
	req.Header.Set("Accept", "application/vnd.github+json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return nil, fmt.Errorf("github API HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var list []githubRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&list); err != nil {
		return nil, fmt.Errorf("decode release list JSON: %w", err)
	}
	return list, nil
}

func downloadFileWithSHA256(ctx context.Context, rawURL, proxyURL, dstPath string) (string, error) {
	client, finalURL, err := clientAndURLForProxy(rawURL, proxyURL, true, downloadTimeout)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, finalURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "sbox-panel")

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return "", fmt.Errorf("download HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", err
	}

	hasher := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(f, hasher), io.LimitReader(resp.Body, maxDownloadBytes+1))
	syncErr := f.Sync()
	closeErr := f.Close()

	if copyErr != nil {
		return "", copyErr
	}
	if syncErr != nil {
		return "", syncErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n == 0 {
		return "", errors.New("downloaded binary is empty")
	}
	if n > maxDownloadBytes {
		return "", fmt.Errorf("downloaded binary exceeds %d MiB safety limit", maxDownloadBytes>>20)
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func downloadSmallText(ctx context.Context, rawURL, proxyURL string, limit int64) (string, error) {
	client, finalURL, err := clientAndURLForProxy(rawURL, proxyURL, true, apiTimeout)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, finalURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "sbox-panel")

	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// parseChecksumForAsset parses standard `sha256sum` output lines ("<hex>  <filename>")
// and returns the 64-char hex digest matching assetName.
func parseChecksumForAsset(content, assetName string) (string, bool) {
	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		digest := strings.TrimSpace(fields[0])
		if len(digest) != 64 {
			continue
		}
		if _, err := hex.DecodeString(digest); err != nil {
			continue
		}
		fileField := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		fileField = strings.TrimPrefix(fileField, "./")
		if filepath.Base(strings.ReplaceAll(fileField, "\\", "/")) == assetName {
			return strings.ToLower(digest), true
		}
	}
	return "", false
}

// CompareSemver compares two version strings (e.g. "1.2.0", "v1.3.0", "v1.3.0-rc.1", "dev").
// Returns -1 if a < b, 0 if a == b, +1 if a > b.
func CompareSemver(a, b string) int {
	va, okA := parseSemver(a)
	vb, okB := parseSemver(b)
	if !okA && !okB {
		return strings.Compare(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	if !okA {
		return -1 // non-semver like "dev" is always older than any valid release
	}
	if !okB {
		return 1
	}

	if va.major != vb.major {
		return cmpInt(va.major, vb.major)
	}
	if va.minor != vb.minor {
		return cmpInt(va.minor, vb.minor)
	}
	if va.patch != vb.patch {
		return cmpInt(va.patch, vb.patch)
	}

	// Final release > prerelease (e.g. 1.3.0 > 1.3.0-rc.1)
	if va.prerelease == "" && vb.prerelease != "" {
		return 1
	}
	if va.prerelease != "" && vb.prerelease == "" {
		return -1
	}
	return strings.Compare(va.prerelease, vb.prerelease)
}

// ShouldAutoUpgradeAgent reports whether a connected Agent running agentVersion
// should automatically self-upgrade to match masterVersion. Non-release / dev
// Master versions (such as "dev" or default "0.1.0") never trigger auto-upgrades.
func ShouldAutoUpgradeAgent(masterVersion, agentVersion string) (string, bool) {
	mv, okM := parseSemver(masterVersion)
	if !okM {
		return "", false
	}
	if mv.major == 0 && mv.minor <= 1 && mv.patch == 0 {
		return "", false
	}
	av := strings.TrimSpace(agentVersion)
	if av == "" {
		return "", false
	}
	if CompareSemver(av, masterVersion) >= 0 {
		return "", false
	}
	norm := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(masterVersion), "v"), "V")
	return "v" + norm, true
}

type semver struct {
	major      int
	minor      int
	patch      int
	prerelease string
}

func parseSemver(raw string) (semver, bool) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if s == "" {
		return semver{}, false
	}
	// Strip build metadata (+...)
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) == 0 || len(parts) > 3 {
		return semver{}, false
	}
	nums := [3]int{}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return semver{}, false
		}
		nums[i] = n
	}
	return semver{major: nums[0], minor: nums[1], patch: nums[2], prerelease: pre}, true
}

func cmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func defaultResolveExePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	// On Linux, /proc/self/exe appends " (deleted)" if the old inode was unlinked.
	exe = strings.TrimSuffix(exe, " (deleted)")
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}
	return exe, nil
}

func defaultVerifyBinary(ctx context.Context, binPath string) (string, error) {
	cmd := exec.CommandContext(ctx, binPath, "version")
	out, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(out))
	if err != nil {
		return trimmed, fmt.Errorf("%w (output: %s)", err, trimmed)
	}
	if trimmed == "" {
		return "", errors.New("binary returned empty version output")
	}
	return trimmed, nil
}

func parseVersionFromOutput(out string) string {
	fields := strings.Fields(out)
	if len(fields) >= 2 && strings.EqualFold(fields[0], "sbox-panel") {
		return strings.TrimSpace(fields[1])
	}
	if len(fields) == 1 {
		return strings.TrimSpace(fields[0])
	}
	return ""
}

func isDirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".sbox-write-check-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

func copyFileAtomic(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".sbox-bak-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, perm); err != nil {
		return err
	}
	if err := replaceFile(tmpPath, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func replaceFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	} else if runtime.GOOS != "windows" {
		return err
	}
	_ = os.Remove(dst)
	return os.Rename(src, dst)
}

func normalizeRepo(repo string) string {
	r := strings.Trim(strings.TrimSpace(repo), "/")
	if r == "" {
		return DefaultRepo
	}
	return r
}

func normalizeAPIBase(apiBase string) string {
	b := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if b == "" {
		return defaultGitHubAPIBase
	}
	return b
}

func clientAndURLForProxy(rawURL, proxyURL string, isDownload bool, timeout time.Duration) (*http.Client, string, error) {
	baseClient := &http.Client{Timeout: timeout}
	trimmed := strings.TrimSpace(proxyURL)
	if trimmed == "" {
		return baseClient, rawURL, nil
	}

	// Explicit mirror template e.g. https://mirror.example.com/{url}
	if strings.Contains(trimmed, "{url}") {
		if isDownload {
			return baseClient, strings.ReplaceAll(trimmed, "{url}", rawURL), nil
		}
		return baseClient, rawURL, nil
	}

	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, "", fmt.Errorf("malformed proxy URL %q", proxyURL)
	}

	scheme := strings.ToLower(parsed.Scheme)
	isMirrorPrefix := false
	if scheme == "http" || scheme == "https" {
		if strings.HasSuffix(trimmed, "/") {
			isMirrorPrefix = true
		} else if scheme == "https" && parsed.Port() == "" && !isLoopbackOrIP(parsed.Hostname()) {
			isMirrorPrefix = true
		}
	}
	if isMirrorPrefix {
		if isDownload {
			return baseClient, strings.TrimRight(trimmed, "/") + "/" + rawURL, nil
		}
		return baseClient, rawURL, nil
	}

	if scheme != "http" && scheme != "https" && scheme != "socks5" && scheme != "socks5h" {
		return nil, "", fmt.Errorf("unsupported proxy scheme %q", parsed.Scheme)
	}

	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyURL(parsed)
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}, rawURL, nil
}

func isLoopbackOrIP(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	return net.ParseIP(host) != nil
}
