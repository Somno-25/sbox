package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sbox-panel/sbox-panel/internal/cluster"
	"github.com/sbox-panel/sbox-panel/internal/model"
	"github.com/sbox-panel/sbox-panel/internal/store"
)

// TestCreateSelfSignedCertForOfflineNode reproduces the offline-node saving flow:
// the certificate endpoint must not return 503 "节点当前离线", and the generated
// PEMs must be stored without panel-local paths so the agent config uses paths
// relative to the node's own dataDir.
func TestCreateSelfSignedCertForOfflineNode(t *testing.T) {
	srv, st, _, bp, tok := setupAuthedTestServer(t)
	ctx := context.Background()

	// A freshly created agent node is offline and has no runtime information.
	rec := doJSON(t, srv, http.MethodPost, bp+"/api/v1/nodes", map[string]any{
		"name": "offline-agent",
	}, tok)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create offline node failed: %d %s", rec.Code, rec.Body.String())
	}
	var nodeResp struct {
		Node  model.NodeView `json:"node"`
		Token string         `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &nodeResp); err != nil {
		t.Fatalf("decode node response: %v", err)
	}
	nodeID := nodeResp.Node.ID
	if nodeID <= 1 {
		t.Fatalf("expected a remote node id, got %d", nodeID)
	}
	if ctrl, ok := srv.hub.Get(nodeID); ok && ctrl.IsOnline() {
		t.Fatalf("node %d unexpectedly online; test requires an offline node", nodeID)
	}

	rec = doJSON(t, srv, http.MethodPost, bp+"/api/v1/certificates/self-signed", map[string]any{
		"node_id":    nodeID,
		"name":       "offline self signed",
		"domains":    []string{"offline.example"},
		"valid_days": 365,
	}, tok)
	if rec.Code == http.StatusServiceUnavailable {
		t.Fatalf("offline node must not be rejected with 503: %s", rec.Body.String())
	}
	if rec.Code != http.StatusCreated {
		t.Fatalf("create self-signed cert on offline node failed: %d %s", rec.Code, rec.Body.String())
	}
	var created model.Certificate
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode certificate response: %v", err)
	}
	if created.ID == 0 || created.NodeID != nodeID || created.Type != "self_signed" {
		t.Fatalf("unexpected certificate response: %+v", created)
	}

	// PEMs are not part of the JSON response; verify what was persisted.
	stored, err := st.GetCertificate(ctx, created.ID)
	if err != nil {
		t.Fatalf("load stored certificate: %v", err)
	}
	if !strings.HasPrefix(stored.CertPEM, "-----BEGIN CERTIFICATE-----") {
		t.Fatalf("cert PEM was not stored: %q", stored.CertPEM)
	}
	if !strings.HasPrefix(stored.KeyPEM, "-----BEGIN PRIVATE KEY-----") {
		t.Fatalf("key PEM was not stored: %q", stored.KeyPEM)
	}
	if stored.CertPath != "" || stored.KeyPath != "" {
		t.Fatalf("panel-local cert paths must stay empty, got cert_path=%q key_path=%q", stored.CertPath, stored.KeyPath)
	}
	if stored.Fingerprint == "" {
		t.Fatal("stored certificate is missing its fingerprint metadata")
	}

	certID := stored.ID
	// The agent has never connected and has no data directory yet.
	rec = doJSON(t, srv, http.MethodPost, bp+"/api/v1/inbounds", map[string]any{
		"node_id":        nodeID,
		"name":           "offline hy2",
		"tag":            "hy2-offline",
		"protocol":       "hysteria2",
		"listen_port":    28443,
		"certificate_id": certID,
		"settings":       map[string]any{"up_mbps": 100, "down_mbps": 100},
	}, tok)
	if rec.Code != http.StatusCreated {
		t.Fatalf("cert returned 201, but create inbound on never-connected node returned %d: %s", rec.Code, rec.Body.String())
	}

	node, err := st.GetNode(ctx, nodeID)
	if err != nil {
		t.Fatalf("load saved node: %v", err)
	}
	if node.DataDir != "" {
		t.Fatalf("saving inbound persisted a node data directory: %q", node.DataDir)
	}
	savedCert, err := st.GetCertificate(ctx, certID)
	if err != nil {
		t.Fatalf("load certificate after saving inbound: %v", err)
	}
	if savedCert.CertPath != "" || savedCert.KeyPath != "" {
		t.Fatalf("saving inbound persisted certificate paths: %q, %q", savedCert.CertPath, savedCert.KeyPath)
	}

	agentDir := t.TempDir()
	agentCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	applied := make(chan error, 1)
	hub := cluster.NewHub(nil, cluster.HubCallbacks{
		AuthenticateToken: func(token string) (int64, bool) {
			return nodeID, token == nodeResp.Token
		},
		OnAgentConnected: func(id int64, hello cluster.NodeHello) {
			// Mirror the initial sync: save the agent's runtime info, then apply.
			err := st.UpdateNodeRuntimeInfo(agentCtx, id, store.NodeRuntimeUpdate{
				OS:      hello.OS,
				DataDir: hello.DataDir,
			})
			if err == nil {
				err = srv.RecompileAndApplyNode(agentCtx, id)
			}
			applied <- err
		},
	})
	defer hub.Close()
	srv.hub = hub
	httpSrv := httptest.NewServer(http.HandlerFunc(hub.HandleAgentWS))
	defer httpSrv.Close()

	agentDone := make(chan error, 1)
	go func() {
		defer close(agentDone)
		agentDone <- cluster.RunAgent(agentCtx, cluster.AgentConfig{
			MasterURL: httpSrv.URL,
			Token:     nodeResp.Token,
			DataDir:   agentDir,
		})
	}()
	defer func() {
		cancel()
		<-agentDone
	}()
	select {
	case err := <-applied:
		if err != nil {
			t.Fatalf("apply after first agent connection: %v", err)
		}
	case err := <-agentDone:
		t.Fatalf("agent exited before applying config: %v", err)
	case <-agentCtx.Done():
		t.Fatalf("waiting for first agent sync: %v", agentCtx.Err())
	}

	cfg, err := os.ReadFile(filepath.Join(agentDir, "run", "config.json"))
	if err != nil {
		t.Fatalf("read applied config: %v", err)
	}
	var appliedConfig struct {
		Inbounds []struct {
			Tag string `json:"tag"`
			TLS struct {
				CertPath string `json:"certificate_path"`
				KeyPath  string `json:"key_path"`
			} `json:"tls"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(cfg, &appliedConfig); err != nil {
		t.Fatalf("decode applied config: %v", err)
	}
	certDir := filepath.Join(agentDir, "certs", fmt.Sprintf("cert-%d", certID))
	certPath := filepath.Join(certDir, "fullchain.pem")
	keyPath := filepath.Join(certDir, "privkey.pem")
	inboundFound := false
	for _, inbound := range appliedConfig.Inbounds {
		if inbound.Tag == "hy2-offline" {
			inboundFound = true
			if inbound.TLS.CertPath != certPath || inbound.TLS.KeyPath != keyPath {
				t.Fatalf("applied TLS paths = (%q, %q), want (%q, %q)",
					inbound.TLS.CertPath, inbound.TLS.KeyPath, certPath, keyPath)
			}
			break
		}
	}
	if !inboundFound {
		t.Fatal("saved Hysteria2 inbound missing from applied config")
	}
	for file, want := range map[string]string{certPath: stored.CertPEM, keyPath: stored.KeyPEM} {
		pem, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read applied PEM %s: %v", file, err)
		}
		if string(pem) != want {
			t.Fatalf("applied PEM %s differs from stored PEM", file)
		}
	}
}
