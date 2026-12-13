package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sbox-panel/sbox-panel/internal/cert"
	"github.com/sbox-panel/sbox-panel/internal/model"
)

func TestSetupDefaultMemberAndCloneNodeInbounds(t *testing.T) {
	srv, _, _, _, basePath := newTestServer(t)

	// 1. Setup with create_default_member: true
	setupBody, _ := json.Marshal(map[string]any{
		"username":              "admin",
		"password":              "StrongPassword123!",
		"create_default_member": true,
	})
	setupRec := httptest.NewRecorder()
	srv.ServeHTTP(setupRec, httptest.NewRequest(http.MethodPost, basePath+"/api/v1/auth/setup", bytes.NewReader(setupBody)))
	if setupRec.Code != http.StatusOK {
		t.Fatalf("setup failed (%d): %s", setupRec.Code, setupRec.Body.String())
	}
	var setupResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(setupRec.Body.Bytes(), &setupResp)
	token := setupResp.Token

	authedReq := func(method, path string, payload any) *httptest.ResponseRecorder {
		var body []byte
		if payload != nil {
			body, _ = json.Marshal(payload)
		}
		req := httptest.NewRequest(method, basePath+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Verify default member was created automatically
	memRec := authedReq(http.MethodGet, "/api/v1/members", nil)
	if memRec.Code != http.StatusOK {
		t.Fatalf("list members failed (%d): %s", memRec.Code, memRec.Body.String())
	}
	var memResp struct {
		Members []model.Member `json:"members"`
	}
	_ = json.Unmarshal(memRec.Body.Bytes(), &memResp)
	if len(memResp.Members) != 1 || memResp.Members[0].Name != "default" || !memResp.Members[0].Enabled {
		t.Fatalf("expected 1 enabled default member, got %+v", memResp.Members)
	}

	// 2. Create a self-signed cert on Master (node 1)
	certRec := authedReq(http.MethodPost, "/api/v1/certificates/self-signed", map[string]any{
		"node_id": 1,
		"name":    "master-self",
		"domains": []string{"www.bing.com"},
	})
	if certRec.Code != http.StatusCreated {
		t.Fatalf("create self-signed cert failed (%d): %s", certRec.Code, certRec.Body.String())
	}
	var masterCert model.Certificate
	_ = json.Unmarshal(certRec.Body.Bytes(), &masterCert)

	// 3. Create VLESS Reality, Hysteria2, and Snell inbounds on Master (node 1)
	kp, err := cert.GenerateRealityKeypair()
	if err != nil {
		t.Fatalf("generate reality keypair: %v", err)
	}
	vlessRec := authedReq(http.MethodPost, "/api/v1/inbounds", map[string]any{
		"node_id":     1,
		"name":        "VLESS Reality",
		"protocol":    "vless",
		"listen":      "::",
		"listen_port": 31001,
		"member_mode": "all",
		"settings": map[string]any{
			"tls_mode":                 "reality",
			"flow":                     "xtls-rprx-vision",
			"reality_handshake_server": "www.microsoft.com",
			"reality_handshake_port":   443,
			"reality_private_key":      kp.PrivateKey,
			"reality_public_key":       kp.PublicKey,
			"reality_short_ids":        []string{kp.ShortID},
			"reality_sni":              "www.microsoft.com",
		},
	})
	if vlessRec.Code != http.StatusCreated {
		t.Fatalf("create vless failed (%d): %s", vlessRec.Code, vlessRec.Body.String())
	}

	hy2Rec := authedReq(http.MethodPost, "/api/v1/inbounds", map[string]any{
		"node_id":        1,
		"name":           "Hysteria2",
		"protocol":       "hysteria2",
		"listen":         "::",
		"listen_port":    31002,
		"certificate_id": masterCert.ID,
		"member_mode":    "all",
		"settings": map[string]any{
			"up_mbps":   100,
			"down_mbps": 100,
		},
	})
	if hy2Rec.Code != http.StatusCreated {
		t.Fatalf("create hy2 failed (%d): %s", hy2Rec.Code, hy2Rec.Body.String())
	}

	snellPSK := "OriginSnellPSK1234567890abcdef1"
	snellRec := authedReq(http.MethodPost, "/api/v1/inbounds", map[string]any{
		"node_id":     1,
		"name":        "Snell v5",
		"protocol":    "snell",
		"listen":      "::",
		"listen_port": 31003,
		"member_mode": "all",
		"settings": map[string]any{
			"version": 5,
			"psk":     snellPSK,
		},
	})
	if snellRec.Code != http.StatusCreated {
		t.Fatalf("create snell failed (%d): %s", snellRec.Code, snellRec.Body.String())
	}

	// 4. Create remote target node (node 2)
	nodeRec := authedReq(http.MethodPost, "/api/v1/nodes", map[string]any{
		"name": "us-vps",
	})
	if nodeRec.Code != http.StatusCreated {
		t.Fatalf("create remote node failed (%d): %s", nodeRec.Code, nodeRec.Body.String())
	}
	var nodeResp struct {
		Node model.Node `json:"node"`
	}
	_ = json.Unmarshal(nodeRec.Body.Bytes(), &nodeResp)
	targetID := nodeResp.Node.ID

	// Reject cloning a node into itself
	selfCloneRec := authedReq(http.MethodPost, fmt.Sprintf("/api/v1/nodes/%d/clone-inbounds", targetID), map[string]any{
		"source_node_id": targetID,
	})
	if selfCloneRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 cloning self, got %d", selfCloneRec.Code)
	}

	// 5. Clone inbounds from node 1 -> node 2
	cloneRec := authedReq(http.MethodPost, fmt.Sprintf("/api/v1/nodes/%d/clone-inbounds", targetID), map[string]any{
		"source_node_id": 1,
	})
	if cloneRec.Code != http.StatusCreated {
		t.Fatalf("clone inbounds failed (%d): %s", cloneRec.Code, cloneRec.Body.String())
	}
	var cloneResp struct {
		ClonedCount        int             `json:"cloned_count"`
		Inbounds           []model.Inbound `json:"inbounds"`
		CertificateCreated bool            `json:"certificate_created"`
	}
	_ = json.Unmarshal(cloneRec.Body.Bytes(), &cloneResp)
	if cloneResp.ClonedCount != 3 || len(cloneResp.Inbounds) != 3 {
		t.Fatalf("expected 3 cloned inbounds, got %+v", cloneResp)
	}
	if !cloneResp.CertificateCreated {
		t.Fatalf("expected auto self-signed cert to be created on target node")
	}

	seenPorts := map[int]bool{}
	for _, ib := range cloneResp.Inbounds {
		if ib.NodeID != targetID {
			t.Fatalf("cloned inbound has wrong node_id=%d", ib.NodeID)
		}
		if seenPorts[ib.ListenPort] {
			t.Fatalf("duplicate cloned port %d", ib.ListenPort)
		}
		seenPorts[ib.ListenPort] = true

		var cfg map[string]any
		_ = json.Unmarshal(ib.Settings, &cfg)
		switch ib.Protocol {
		case "vless":
			if cfg["reality_private_key"] == kp.PrivateKey || cfg["reality_public_key"] == kp.PublicKey {
				t.Fatalf("expected rotated Reality keypair on cloned node")
			}
		case "snell":
			if cfg["psk"] == snellPSK || cfg["psk"] == "" {
				t.Fatalf("expected rotated Snell PSK on cloned node, got %v", cfg["psk"])
			}
		case "hysteria2":
			if ib.CertificateID == nil || *ib.CertificateID == masterCert.ID {
				t.Fatalf("expected target node self-signed cert on cloned hy2, got %v", ib.CertificateID)
			}
		}
	}
}
