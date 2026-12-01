package api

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

	"github.com/sbox-panel/sbox-panel/internal/auth"
	"github.com/sbox-panel/sbox-panel/internal/cluster"
	"github.com/sbox-panel/sbox-panel/internal/model"
	"github.com/sbox-panel/sbox-panel/internal/selfupgrade"
	"github.com/sbox-panel/sbox-panel/internal/store"
)

type fakeUpgradeController struct {
	*fallbackLocalController
	nodeID  int64
	isLocal bool
	online  bool

	mu          sync.Mutex
	onUpgrade   func(opts selfupgrade.UpgradeOptions) (selfupgrade.UpgradeResult, error)
	upgradeOpts []selfupgrade.UpgradeOptions
}

func (f *fakeUpgradeController) NodeID() int64  { return f.nodeID }
func (f *fakeUpgradeController) IsLocal() bool  { return f.isLocal }
func (f *fakeUpgradeController) IsOnline() bool { return f.online }
func (f *fakeUpgradeController) UpgradePanel(_ context.Context, opts selfupgrade.UpgradeOptions) (selfupgrade.UpgradeResult, error) {
	f.mu.Lock()
	f.upgradeOpts = append(f.upgradeOpts, opts)
	fn := f.onUpgrade
	f.mu.Unlock()
	if fn != nil {
		return fn(opts)
	}
	return selfupgrade.UpgradeResult{
		Success:     true,
		FromVersion: "1.2.0",
		ToVersion:   "v1.3.0",
		Restarting:  true,
		Message:     "agent upgraded",
	}, nil
}

type fakeUpgradeHub struct {
	mu    sync.RWMutex
	nodes map[int64]*fakeUpgradeController
	order []int64
}

func (h *fakeUpgradeHub) Get(nodeID int64) (cluster.NodeController, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	c, ok := h.nodes[nodeID]
	if !ok || !c.online {
		return nil, false
	}
	return c, true
}

func (h *fakeUpgradeHub) IsOnline(nodeID int64) bool {
	_, ok := h.Get(nodeID)
	return ok
}

func (h *fakeUpgradeHub) OnlineNodeIDs() []int64 {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var out []int64
	for _, id := range h.order {
		if c, ok := h.nodes[id]; ok && c.online {
			out = append(out, id)
		}
	}
	return out
}

func (h *fakeUpgradeHub) RuntimeState(nodeID int64) (cluster.NodeRuntimeState, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	c, ok := h.nodes[nodeID]
	if !ok || !c.online {
		return cluster.NodeRuntimeState{}, false
	}
	return c.RuntimeState(), true
}

func (h *fakeUpgradeHub) DisconnectNode(int64)                        {}
func (h *fakeUpgradeHub) HandleAgentWS(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusServiceUnavailable, "not implemented")
}

func TestV130PanelVersionUpdateCheckAndSelfUpgradeEndpoints(t *testing.T) {
	dir := t.TempDir()
	fakeExe := filepath.Join(dir, "sbox-panel")
	if err := os.WriteFile(fakeExe, []byte("old-master-1.2.0"), 0o755); err != nil {
		t.Fatalf("write fake master exe: %v", err)
	}
	newBinary := []byte("new-master-1.3.0-payload")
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
				return "", fmt.Errorf("bad binary")
			}
			return "sbox-panel 1.3.0", nil
		},
	)
	defer restoreHooks()

	var ghSrv *httptest.Server
	ghSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/Yan-nian/sbox/releases/latest", "/repos/Yan-nian/sbox/releases/tags/v1.3.0":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     "v1.3.0",
				"name":         "v1.3.0",
				"html_url":     "https://github.com/Yan-nian/sbox/releases/tag/v1.3.0",
				"body":         "Release v1.3.0 notes",
				"published_at": "2026-12-01T10:00:00Z",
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

	st, err := store.Open(filepath.Join(dir, "panel.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	basePath, _, jwtSecret, err := st.EnsureBootstrapDefaults(ctx, 18080)
	if err != nil {
		t.Fatalf("bootstrap defaults: %v", err)
	}

	// Create node 2 (online remote agent) and node 3 (offline remote agent).
	n2 := &model.Node{Name: "gcp-us", PublicIPv4: "35.212.210.56", AgentVersion: "1.2.0"}
	if err := st.CreateNode(ctx, n2); err != nil {
		t.Fatalf("create node 2: %v", err)
	}
	n3 := &model.Node{Name: "offline-node", AgentVersion: "1.1.0"}
	if err := st.CreateNode(ctx, n3); err != nil {
		t.Fatalf("create node 3: %v", err)
	}

	var eventOrder []string
	var eventMu sync.Mutex
	recordEvent := func(ev string) {
		eventMu.Lock()
		eventOrder = append(eventOrder, ev)
		eventMu.Unlock()
	}

	localCtrl := &fakeUpgradeController{
		fallbackLocalController: &fallbackLocalController{dataDir: dir, version: "1.2.0", startedAt: time.Now().UTC()},
		nodeID:                  1,
		isLocal:                 true,
		online:                  true,
	}
	remote2 := &fakeUpgradeController{
		fallbackLocalController: &fallbackLocalController{dataDir: dir, version: "1.2.0", startedAt: time.Now().UTC()},
		nodeID:                  n2.ID,
		isLocal:                 false,
		online:                  true,
		onUpgrade: func(opts selfupgrade.UpgradeOptions) (selfupgrade.UpgradeResult, error) {
			recordEvent("agent-2-upgraded")
			return selfupgrade.UpgradeResult{
				Success:     true,
				FromVersion: "1.2.0",
				ToVersion:   "v1.3.0",
				BinaryPath:  "/usr/local/bin/sbox-panel",
				Restarting:  true,
				Message:     "upgraded gcp-us to v1.3.0",
			}, nil
		},
	}
	remote3 := &fakeUpgradeController{
		fallbackLocalController: &fallbackLocalController{dataDir: dir, version: "1.1.0", startedAt: time.Now().UTC()},
		nodeID:                  n3.ID,
		isLocal:                 false,
		online:                  false,
	}
	hub := &fakeUpgradeHub{
		nodes: map[int64]*fakeUpgradeController{
			1:     localCtrl,
			n2.ID: remote2,
			n3.ID: remote3,
		},
		order: []int64{1, n2.ID, n3.ID},
	}

	var restartedPaths []string
	srv, err := NewServer(ServerConfig{
		Store:              st,
		Tokens:             auth.NewTokenManager(jwtSecret, auth.DefaultTokenTTL),
		RateLimiter:        auth.NewLoginRateLimiter(50, time.Minute, time.Minute),
		Hub:                hub,
		DataDir:            dir,
		PanelVersion:       "1.2.0",
		StartedAt:          time.Now().UTC(),
		SelfUpgradeAPIBase: ghSrv.URL,
		TriggerRestart: func(newExePath string) {
			recordEvent("master-restart:" + newExePath)
			eventMu.Lock()
			restartedPaths = append(restartedPaths, newExePath)
			eventMu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	defer srv.StopAutoSync()

	// 1. GET /api/v1/auth/status includes panel_version even before login!
	statusRec := doJSON(t, srv, http.MethodGet, basePath+"/api/v1/auth/status", nil, "")
	if statusRec.Code != http.StatusOK {
		t.Fatalf("auth/status failed (%d): %s", statusRec.Code, statusRec.Body.String())
	}
	var statusResp map[string]any
	_ = json.Unmarshal(statusRec.Body.Bytes(), &statusResp)
	if statusResp["panel_version"] != "1.2.0" {
		t.Fatalf("expected panel_version=1.2.0 in auth/status, got %+v", statusResp)
	}

	token := m5InitAdmin(t, srv, basePath)

	// 2. GET /api/v1/panel/version
	verRec := doJSON(t, srv, http.MethodGet, basePath+"/api/v1/panel/version", nil, token)
	if verRec.Code != http.StatusOK {
		t.Fatalf("panel/version failed (%d): %s", verRec.Code, verRec.Body.String())
	}
	var verResp struct {
		CurrentVersion string `json:"current_version"`
		Repo           string `json:"repo"`
		OS             string `json:"os"`
		Arch           string `json:"arch"`
		CanSelfUpgrade bool   `json:"can_self_upgrade"`
	}
	_ = json.Unmarshal(verRec.Body.Bytes(), &verResp)
	if verResp.CurrentVersion != "1.2.0" || verResp.Repo != selfupgrade.DefaultRepo || !verResp.CanSelfUpgrade {
		t.Fatalf("unexpected panel/version: %+v", verResp)
	}

	// 3. GET /api/v1/panel/update/check
	chkRec := doJSON(t, srv, http.MethodGet, basePath+"/api/v1/panel/update/check", nil, token)
	if chkRec.Code != http.StatusOK {
		t.Fatalf("panel/update/check failed (%d): %s", chkRec.Code, chkRec.Body.String())
	}
	var chkResp selfupgrade.CheckResult
	_ = json.Unmarshal(chkRec.Body.Bytes(), &chkResp)
	if !chkResp.HasUpdate || chkResp.LatestVersion != "v1.3.0" || !chkResp.CanSelfUpgrade || chkResp.Notes != "Release v1.3.0 notes" {
		t.Fatalf("unexpected panel/update/check: %+v", chkResp)
	}

	// 4. POST /api/v1/nodes/{id}/upgrade-agent validation + remote success
	if rec := doJSON(t, srv, http.MethodPost, basePath+"/api/v1/nodes/1/upgrade-agent", nil, token); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when calling upgrade-agent on local node 1, got %d", rec.Code)
	}
	if rec := doJSON(t, srv, http.MethodPost, basePath+"/api/v1/nodes/999/upgrade-agent", nil, token); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown node, got %d", rec.Code)
	}
	if rec := doJSON(t, srv, http.MethodPost, basePath+"/api/v1/nodes/"+strconvFormatInt(n3.ID)+"/upgrade-agent", nil, token); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for offline node, got %d", rec.Code)
	}

	agRec := doJSON(t, srv, http.MethodPost, basePath+"/api/v1/nodes/"+strconvFormatInt(n2.ID)+"/upgrade-agent", map[string]any{"version": "v1.3.0"}, token)
	if agRec.Code != http.StatusOK {
		t.Fatalf("upgrade-agent node 2 failed (%d): %s", agRec.Code, agRec.Body.String())
	}
	var agRes selfupgrade.UpgradeResult
	_ = json.Unmarshal(agRec.Body.Bytes(), &agRes)
	if !agRes.Success || agRes.ToVersion != "v1.3.0" || !agRes.Restarting {
		t.Fatalf("unexpected upgrade-agent result: %+v", agRes)
	}

	// 5. POST /api/v1/panel/upgrade (Master only)
	upRec := doJSON(t, srv, http.MethodPost, basePath+"/api/v1/panel/upgrade", map[string]any{"version": "v1.3.0"}, token)
	if upRec.Code != http.StatusOK {
		t.Fatalf("panel/upgrade failed (%d): %s", upRec.Code, upRec.Body.String())
	}
	var upRes selfupgrade.UpgradeResult
	_ = json.Unmarshal(upRec.Body.Bytes(), &upRes)
	if !upRes.Success || !upRes.Restarting || upRes.ToVersion != "v1.3.0" || upRes.BinaryPath != fakeExe {
		t.Fatalf("unexpected panel/upgrade result: %+v", upRes)
	}
	if len(restartedPaths) != 1 || restartedPaths[0] != fakeExe {
		t.Fatalf("expected TriggerRestart called once with %q, got %v", fakeExe, restartedPaths)
	}

	// 6. POST /api/v1/nodes/upgrade-panel-all -> upgrades online Agents FIRST, THEN Master!
	eventMu.Lock()
	eventOrder = nil
	eventMu.Unlock()

	allRec := doJSON(t, srv, http.MethodPost, basePath+"/api/v1/nodes/upgrade-panel-all", map[string]any{}, token)
	if allRec.Code != http.StatusOK {
		t.Fatalf("upgrade-panel-all failed (%d): %s", allRec.Code, allRec.Body.String())
	}
	var allResp struct {
		Master selfupgrade.UpgradeResult `json:"master"`
		Agents []panelUpgradeAgentItem   `json:"agents"`
	}
	_ = json.Unmarshal(allRec.Body.Bytes(), &allResp)
	if !allResp.Master.Success || !allResp.Master.Restarting || allResp.Master.ToVersion != "v1.3.0" {
		t.Fatalf("unexpected upgrade-panel-all master result: %+v", allResp.Master)
	}
	if len(allResp.Agents) != 1 || allResp.Agents[0].NodeID != n2.ID || allResp.Agents[0].NodeName != "gcp-us" || !allResp.Agents[0].Result.Success {
		t.Fatalf("unexpected upgrade-panel-all agents result: %+v", allResp.Agents)
	}

	eventMu.Lock()
	gotOrder := append([]string(nil), eventOrder...)
	eventMu.Unlock()
	if len(gotOrder) != 2 || gotOrder[0] != "agent-2-upgraded" || !strings.HasPrefix(gotOrder[1], "master-restart:") {
		t.Fatalf("expected remote agents upgraded BEFORE master restart, got order=%v", gotOrder)
	}
}
