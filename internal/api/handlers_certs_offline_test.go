package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"testing"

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

	// A freshly created agent node is offline in the fallback hub used by unit tests.
	rec := doJSON(t, srv, http.MethodPost, bp+"/api/v1/nodes", map[string]any{
		"name": "offline-agent",
	}, tok)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create offline node failed: %d %s", rec.Code, rec.Body.String())
	}
	var nodeResp struct {
		Node model.NodeView `json:"node"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &nodeResp); err != nil {
		t.Fatalf("decode node response: %v", err)
	}
	nodeID := nodeResp.Node.ID
	if nodeID <= 1 {
		t.Fatalf("expected a remote node id, got %d", nodeID)
	}
	const nodeDataDir = "/opt/sbox-panel"
	if err := st.UpdateNodeRuntimeInfo(ctx, nodeID, store.NodeRuntimeUpdate{
		OS:      "linux",
		Arch:    "amd64",
		DataDir: nodeDataDir,
	}); err != nil {
		t.Fatalf("set node runtime info: %v", err)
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

	certDir := path.Join(nodeDataDir, "certs", fmt.Sprintf("cert-%d", stored.ID))
	expectedCertPath := path.Join(certDir, "fullchain.pem")
	expectedKeyPath := path.Join(certDir, "privkey.pem")

	// buildInboundSpec must derive the node-local paths when CertPath/KeyPath are empty.
	certID := stored.ID
	spec := srv.buildInboundSpec(model.Inbound{
		NodeID:        nodeID,
		Enabled:       true,
		CertificateID: &certID,
	}, "linux", nodeDataDir, nil, nil, map[int64]model.Certificate{certID: *stored})
	if spec.Cert == nil {
		t.Fatalf("inbound spec has no cert ref for certificate %d", certID)
	}
	if spec.Cert.CertPath != expectedCertPath || spec.Cert.KeyPath != expectedKeyPath {
		t.Fatalf("unexpected node-local cert paths: got (%s, %s), want (%s, %s)",
			spec.Cert.CertPath, spec.Cert.KeyPath, expectedCertPath, expectedKeyPath)
	}

	// The full remote config must reference the node-local path and never the
	// panel's temporary directory.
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
		t.Fatalf("create inbound on offline node failed: %d %s", rec.Code, rec.Body.String())
	}
	cfg, _, bundles, err := srv.buildConfigForNode(ctx, nodeID, nil)
	if err != nil {
		t.Fatalf("build config for offline node: %v", err)
	}
	// The stored PEMs must be queued as a bundle so OnAgentConnected ->
	// RecompileAndApplyNode writes them into the same node-local certs directory.
	bundleFound := false
	for _, b := range bundles {
		if b.CertID == certID && string(b.CertPEM) == stored.CertPEM && string(b.KeyPEM) == stored.KeyPEM {
			bundleFound = true
			break
		}
	}
	if !bundleFound {
		t.Fatalf("no cert bundle queued for cert %d; agent would not receive the PEMs", certID)
	}
	if !strings.Contains(string(cfg), expectedCertPath) {
		t.Fatalf("node config does not contain derived cert path %s:\n%s", expectedCertPath, cfg)
	}
	panelCertDir := filepath.ToSlash(filepath.Join(srv.dataDir, "certs", fmt.Sprintf("cert-%d", certID)))
	if strings.Contains(filepath.ToSlash(string(cfg)), panelCertDir) {
		t.Fatalf("panel-local cert path leaked into node config:\n%s", cfg)
	}
}
