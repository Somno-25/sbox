package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sbox-panel/sbox-panel/internal/model"
)

func TestV140SubStoreFileModeProfileRulesAndPreview(t *testing.T) {
	srv, st, _, _, basePath := newTestServer(t)
	defer srv.StopAutoSync()
	token := m5InitAdmin(t, srv, basePath)
	ctx := context.Background()

	_ = st.UpdatePanelSettings(ctx, model.PanelSettings{
		InstanceID:  "hw-sg",
		WebBasePath: basePath,
		ListenPort:  18080,
		PublicIPv4:  "188.239.22.220",
		LogLevel:    "info",
	})
	if n1, err := st.GetNode(ctx, 1); err == nil {
		n1.Name = "hw-sg"
		n1.PublicIPv4 = "188.239.22.220"
		_ = st.UpdateNode(ctx, n1)
	}

	mRec := doJSON(t, srv, http.MethodPost, basePath+"/api/v1/members", map[string]any{"name": "alice", "enabled": true}, token)
	var alice model.Member
	_ = json.Unmarshal(mRec.Body.Bytes(), &alice)

	// Add Snell v5 inbound on hw-sg.
	snellRec := doJSON(t, srv, http.MethodPost, basePath+"/api/v1/inbounds", map[string]any{
		"node_id":     1,
		"name":        "Snell Main",
		"tag":         "snell-main",
		"protocol":    "snell",
		"listen_port": 26500,
		"settings": map[string]any{
			"version":   5,
			"psk":       "SnellSecretKey31Chars0123456789",
			"obfs_mode": "none",
			"udp":       true,
		},
	}, token)
	if snellRec.Code != http.StatusCreated {
		t.Fatalf("create snell inbound failed (%d): %s", snellRec.Code, snellRec.Body.String())
	}

	// 1. Public subscription endpoint accepts ?format=loon
	pubReq := httptest.NewRequest(http.MethodGet, basePath+"/sub/"+alice.SubToken+"?format=loon", nil)
	pubRec := httptest.NewRecorder()
	srv.ServeHTTP(pubRec, pubReq)
	if pubRec.Code != http.StatusOK || !strings.Contains(pubRec.Body.String(), "[General]") ||
		!strings.Contains(pubRec.Body.String(), `= Snell, 188.239.22.220, 26500, "SnellSecretKey31Chars0123456789", version=5, udp=true`) {
		t.Fatalf("GET /sub/{token}?format=loon unexpected (%d):\n%s", pubRec.Code, pubRec.Body.String())
	}

	// 2. POST /api/v1/sync-targets/preview-profile for loon & external custom_template_url
	tplSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "[Proxy]\n{{PROXIES}}\n[Group]\nPick = select, {{PROXY_NAMES}}\n")
	}))
	defer tplSrv.Close()

	prevRec := doJSON(t, srv, http.MethodPost, basePath+"/api/v1/sync-targets/preview-profile", map[string]any{
		"member_id": alice.ID,
		"format":    "loon",
		"profile_rules": map[string]any{
			"enable_group_by_node": true,
			"enable_ai":            true,
			"enable_streaming":     false,
			"enable_telegram":      true,
			"enable_apple":         true,
			"enable_adblock":       true,
			"enable_cn_direct":     true,
			"final_policy":         "proxy",
			"custom_rules":         "DOMAIN-SUFFIX,mytest.internal,DIRECT",
		},
	}, token)
	if prevRec.Code != http.StatusOK {
		t.Fatalf("preview-profile failed (%d): %s", prevRec.Code, prevRec.Body.String())
	}
	var prevResp struct {
		Format    string `json:"format"`
		Filename  string `json:"filename"`
		NodeCount int    `json:"node_count"`
		Content   string `json:"content"`
	}
	_ = json.Unmarshal(prevRec.Body.Bytes(), &prevResp)
	if prevResp.Format != "loon" || prevResp.NodeCount != 1 || !strings.HasSuffix(prevResp.Filename, "-loon.conf") ||
		!strings.Contains(prevResp.Content, "🖥 hw-sg = url-test") ||
		!strings.Contains(prevResp.Content, "DOMAIN-SUFFIX,mytest.internal,DIRECT") ||
		strings.Contains(prevResp.Content, "🎬 流媒体") {
		t.Fatalf("unexpected preview-profile response: %+v", prevResp)
	}

	prevTplRec := doJSON(t, srv, http.MethodPost, basePath+"/api/v1/sync-targets/preview-profile", map[string]any{
		"member_id": alice.ID,
		"format":    "loon",
		"profile_rules": map[string]any{
			"custom_template_url": tplSrv.URL,
		},
	}, token)
	if prevTplRec.Code != http.StatusOK {
		t.Fatalf("preview-profile with custom_template_url failed (%d): %s", prevTplRec.Code, prevTplRec.Body.String())
	}
	var prevTplResp struct {
		Content string `json:"content"`
	}
	_ = json.Unmarshal(prevTplRec.Body.Bytes(), &prevTplResp)
	if !strings.Contains(prevTplResp.Content, "Pick = select, [hw-sg] Snell Main") ||
		!strings.Contains(prevTplResp.Content, `= Snell, 188.239.22.220, 26500`) {
		t.Fatalf("unexpected custom_template_url preview output:\n%s", prevTplResp.Content)
	}

	// 3. Create & push Sub-Store target in `file` mode (/api/files)
	var pushedPath string
	var pushedBody map[string]any
	subStoreSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/files":
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/files":
			pushedPath = r.URL.Path
			_ = json.NewDecoder(r.Body).Decode(&pushedBody)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success"})
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer subStoreSrv.Close()

	createRec := doJSON(t, srv, http.MethodPost, basePath+"/api/v1/sync-targets", map[string]any{
		"name":      "Loon Full Profile",
		"type":      "sub_store",
		"member_id": alice.ID,
		"config": map[string]any{
			"sub_store_url":  subStoreSrv.URL,
			"sub_store_name": "my-loon",
			"sub_store_mode": "file",
			"profile_rules": map[string]any{
				"enable_group_by_node": true,
				"enable_ai":            true,
				"enable_streaming":     true,
				"enable_telegram":      true,
				"enable_apple":         true,
				"enable_adblock":       true,
				"enable_cn_direct":     true,
				"final_policy":         "proxy",
				"custom_rules":         "DOMAIN,custom.direct.test,DIRECT",
			},
		},
	}, token)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create sub_store file target failed (%d): %s", createRec.Code, createRec.Body.String())
	}
	var tgt model.SyncTargetView
	_ = json.Unmarshal(createRec.Body.Bytes(), &tgt)
	if tgt.Format != "loon" || tgt.Config.SubStoreMode != "file" || tgt.Config.ProfileRules == nil || !tgt.Config.ProfileRules.EnableAI {
		t.Fatalf("unexpected created file target view: %+v", tgt)
	}

	pushRec := doJSON(t, srv, http.MethodPost, basePath+"/api/v1/sync-targets/"+strconvFormatInt(tgt.ID)+"/push", nil, token)
	if pushRec.Code != http.StatusOK {
		t.Fatalf("push sub_store file target failed (%d): %s", pushRec.Code, pushRec.Body.String())
	}
	var pushResp struct {
		Target model.SyncTargetView `json:"target"`
		Result struct {
			Success   bool   `json:"success"`
			RemoteURL string `json:"remote_url"`
		} `json:"result"`
	}
	_ = json.Unmarshal(pushRec.Body.Bytes(), &pushResp)
	if !pushResp.Result.Success || pushedPath != "/api/files" ||
		pushResp.Result.RemoteURL != subStoreSrv.URL+"/api/file/my-loon" ||
		pushResp.Target.LastRemoteURL != subStoreSrv.URL+"/api/file/my-loon" {
		t.Fatalf("unexpected file-mode push response: %+v (pushedPath=%q)", pushResp, pushedPath)
	}
	contentStr, _ := pushedBody["content"].(string)
	if pushedBody["type"] != "file" || !strings.Contains(contentStr, "[General]") ||
		!strings.Contains(contentStr, "[Remote Rule]") || !strings.Contains(contentStr, "DOMAIN,custom.direct.test,DIRECT") {
		t.Fatalf("unexpected pushed Sub-Store file payload: %+v", pushedBody)
	}
}
