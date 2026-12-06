package cluster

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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sbox-panel/sbox-panel/internal/coremgr"
	"github.com/sbox-panel/sbox-panel/internal/selfupgrade"
	"github.com/sbox-panel/sbox-panel/internal/telemetry"
)

func TestDetectAgentPublicIPs_EchoAndFiltering(t *testing.T) {
	origV4 := agentIPv4EchoServices
	origV6 := agentIPv6EchoServices
	origTimeout := agentIPDetectTimeout
	defer func() {
		agentIPv4EchoServices = origV4
		agentIPv6EchoServices = origV6
		agentIPDetectTimeout = origTimeout
	}()

	// First echo returns a private IP (must be rejected), second returns a real public IPv4.
	privateSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "10.128.0.2\n")
	}))
	defer privateSrv.Close()

	publicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "35.212.210.56\n")
	}))
	defer publicSrv.Close()

	agentIPv4EchoServices = []string{privateSrv.URL, publicSrv.URL}
	agentIPv6EchoServices = nil
	agentIPDetectTimeout = 2 * time.Second

	v4, _ := detectAgentPublicIPs(context.Background())
	if v4 != "35.212.210.56" {
		t.Fatalf("expected detected public IPv4=35.212.210.56 (rejecting 10.128.0.2), got %q", v4)
	}
}

func TestAgentSelfUpgradeRPCAndHelloPublicIP(t *testing.T) {
	// Save & restore echo endpoints and selfupgrade hooks.
	origV4 := agentIPv4EchoServices
	origV6 := agentIPv6EchoServices
	origTimeout := agentIPDetectTimeout
	defer func() {
		agentIPv4EchoServices = origV4
		agentIPv6EchoServices = origV6
		agentIPDetectTimeout = origTimeout
	}()

	ipEchoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "35.212.210.56")
	}))
	defer ipEchoSrv.Close()
	agentIPv4EchoServices = []string{ipEchoSrv.URL}
	agentIPv6EchoServices = nil
	agentIPDetectTimeout = 2 * time.Second

	// Prepare mock GitHub release server + fake executable path.
	agentDir := t.TempDir()
	fakeExe := filepath.Join(agentDir, "sbox-panel")
	if err := os.WriteFile(fakeExe, []byte("old-agent-1.2.0"), 0o755); err != nil {
		t.Fatalf("write fake agent exe: %v", err)
	}
	newBinary := []byte("new-agent-1.3.0-binary-payload")
	sum := sha256.Sum256(newBinary)
	newSHA := hex.EncodeToString(sum[:])

	restoreHooks := selfupgrade.SetHooksForTesting(
		"linux",
		"amd64",
		func() (string, error) { return fakeExe, nil },
		func(_ context.Context, p string) (string, error) {
			raw, err := os.ReadFile(p)
			if err != nil {
				return "", err
			}
			if !strings.Contains(string(raw), "1.3.0") {
				return "", fmt.Errorf("unexpected payload")
			}
			return "sbox-panel 1.3.0", nil
		},
	)
	defer restoreHooks()

	var ghSrv *httptest.Server
	ghSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/Somno-25/sbox/releases/latest", "/repos/Somno-25/sbox/releases/tags/v1.3.0":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.3.0",
				"assets": []map[string]any{
					{
						"name":                 "sbox-panel-linux-amd64",
						"size":                 len(newBinary),
						"browser_download_url": ghSrv.URL + "/dl/sbox-panel-linux-amd64",
					},
					{
						"name":                 "checksums.txt",
						"size":                 128,
						"browser_download_url": ghSrv.URL + "/dl/checksums.txt",
					},
				},
			})
		case "/dl/sbox-panel-linux-amd64":
			_, _ = w.Write(newBinary)
		case "/dl/checksums.txt":
			_, _ = fmt.Fprintf(w, "%s  sbox-panel-linux-amd64\n", newSHA)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()

	// Spin up Master Hub + WebSocket server.
	masterDir := t.TempDir()
	localTel := telemetry.NewHub(nil)
	localCore := coremgr.NewManager(coremgr.Options{DataDir: masterDir})
	localDriver := NewLocalDriver(1, masterDir, "1.2.0", localCore, localTel)

	connectedCh := make(chan NodeHello, 1)
	hub := NewHub(localDriver, HubCallbacks{
		AuthenticateToken: func(tok string) (int64, bool) {
			if tok == "agent-secret-token" {
				return 2, true
			}
			return 0, false
		},
		OnAgentConnected: func(nodeID int64, hello NodeHello) {
			if nodeID == 2 {
				select {
				case connectedCh <- hello:
				default:
				}
			}
		},
	})
	defer hub.Close()

	wsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sbox-test/api/v1/agent/ws" {
			hub.HandleAgentWS(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	defer wsSrv.Close()

	// Start Agent with restart hook capture.
	agentCtx, agentCancel := context.WithCancel(context.Background())
	defer agentCancel()

	restartedCh := make(chan string, 1)
	var agentWG sync.WaitGroup
	agentWG.Add(1)
	go func() {
		defer agentWG.Done()
		_ = RunAgent(agentCtx, AgentConfig{
			MasterURL:          wsSrv.URL + "/sbox-test",
			Token:              "agent-secret-token",
			DataDir:            agentDir,
			AgentVersion:       "1.2.0",
			SelfUpgradeAPIBase: ghSrv.URL,
			OnSelfUpgradeRestart: func(newExePath string) error {
				select {
				case restartedCh <- newExePath:
				default:
				}
				agentCancel()
				return nil
			},
		})
	}()

	// 1. Wait for Agent NodeHello and verify auto-detected public IPv4!
	var hello NodeHello
	select {
	case hello = <-connectedCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for agent NodeHello")
	}
	if hello.PublicIPv4 != "35.212.210.56" || hello.AgentVersion != "1.2.0" {
		t.Fatalf("unexpected agent NodeHello: %+v", hello)
	}

	// 1b. Invoke RemoteDriver.DetectPublicIPs over WebSocket RPC!
	ctrl, ok := hub.Get(2)
	if !ok || !ctrl.IsOnline() {
		t.Fatalf("expected node 2 online in hub")
	}
	if detector, ok := ctrl.(interface {
		DetectPublicIPs(context.Context) (string, string, error)
	}); !ok {
		t.Fatalf("expected RemoteDriver to implement DetectPublicIPs")
	} else {
		detV4, _, detErr := detector.DetectPublicIPs(context.Background())
		if detErr != nil {
			t.Fatalf("RemoteDriver.DetectPublicIPs failed: %v", detErr)
		}
		if detV4 != "35.212.210.56" {
			t.Fatalf("expected RemoteDriver.DetectPublicIPs=35.212.210.56, got %q", detV4)
		}
	}

	// 2. Invoke RemoteDriver.UpgradePanel over WebSocket RPC!
	res, err := ctrl.UpgradePanel(context.Background(), selfupgrade.UpgradeOptions{
		TargetVersion: "v1.3.0",
	})
	if err != nil {
		t.Fatalf("RemoteDriver.UpgradePanel failed: %v", err)
	}
	if !res.Success || !res.Restarting || res.FromVersion != "1.2.0" || res.ToVersion != "v1.3.0" || res.BinaryPath != fakeExe {
		t.Fatalf("unexpected UpgradePanel result: %+v", res)
	}

	// 3. Verify Agent triggers in-place restart callback ~500ms after returning WS response!
	select {
	case restartedExe := <-restartedCh:
		if restartedExe != fakeExe {
			t.Fatalf("expected restart exe %q, got %q", fakeExe, restartedExe)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for agent OnSelfUpgradeRestart callback")
	}

	// Verify binary was swapped and backup preserved.
	gotBin, _ := os.ReadFile(fakeExe)
	if string(gotBin) != string(newBinary) {
		t.Fatalf("expected swapped agent binary, got %q", string(gotBin))
	}
	gotBak, _ := os.ReadFile(fakeExe + ".bak")
	if string(gotBak) != "old-agent-1.2.0" {
		t.Fatalf("expected agent backup binary, got %q", string(gotBak))
	}

	agentCancel()
	agentWG.Wait()
}
