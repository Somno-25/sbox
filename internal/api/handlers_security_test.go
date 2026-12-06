package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSecurityHardeningAndAccessKeyFlow(t *testing.T) {
	srv, _, _, _, basePath := newTestServer(t)

	// 1. Setup admin (password >= 8 chars) and verify security headers
	setupBody, _ := json.Marshal(map[string]any{
		"username": "admin",
		"password": "StrongPassword123!",
	})
	setupRec := httptest.NewRecorder()
	srv.ServeHTTP(setupRec, httptest.NewRequest(http.MethodPost, basePath+"/api/v1/auth/setup", bytes.NewReader(setupBody)))
	if setupRec.Code != http.StatusOK {
		t.Fatalf("setup failed (%d): %s", setupRec.Code, setupRec.Body.String())
	}
	if setupRec.Header().Get("X-Frame-Options") != "DENY" ||
		setupRec.Header().Get("Referrer-Policy") != "no-referrer" ||
		setupRec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing security headers: %+v", setupRec.Header())
	}
	var setupResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(setupRec.Body.Bytes(), &setupResp)
	token := setupResp.Token

	authedReq := func(method, path string, payload any, tok string) *httptest.ResponseRecorder {
		var body []byte
		if payload != nil {
			body, _ = json.Marshal(payload)
		}
		req := httptest.NewRequest(method, basePath+path, bytes.NewReader(body))
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 2. Non-SSE REST endpoint must reject ?token= query auth
	queryReq := httptest.NewRequest(http.MethodGet, basePath+"/api/v1/settings?token="+token, nil)
	queryRec := httptest.NewRecorder()
	srv.ServeHTTP(queryRec, queryReq)
	if queryRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 when using ?token= on REST endpoint, got %d", queryRec.Code)
	}

	// 3. Public unauthenticated mixed/socks/http inbound must be blocked
	badProxyRec := authedReq(http.MethodPost, "/api/v1/inbounds", map[string]any{
		"name":        "open-proxy",
		"protocol":    "mixed",
		"listen":      "::",
		"listen_port": 10808,
		"settings": map[string]any{
			"auth_enabled": false,
		},
	}, token)
	if badProxyRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 blocking public unauthenticated mixed proxy, got %d: %s", badProxyRec.Code, badProxyRec.Body.String())
	}

	// 4. Changing password must invalidate old JWT and return a fresh working token
	chgRec := authedReq(http.MethodPost, "/api/v1/auth/password", map[string]any{
		"current_password": "StrongPassword123!",
		"new_password":     "NewStrongPassword456!",
	}, token)
	if chgRec.Code != http.StatusOK {
		t.Fatalf("change password failed (%d): %s", chgRec.Code, chgRec.Body.String())
	}
	var chgResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(chgRec.Body.Bytes(), &chgResp)
	if chgResp.Token == "" || chgResp.Token == token {
		t.Fatalf("expected rotated fresh token after password change")
	}
	oldCheck := authedReq(http.MethodGet, "/api/v1/settings", nil, token)
	if oldCheck.Code != http.StatusUnauthorized {
		t.Fatalf("expected old token to be invalidated after password change, got %d", oldCheck.Code)
	}
	token = chgResp.Token

	// 5. Disabling password login without any Access Key or Passkey must be rejected (anti-lockout)
	lockoutRec := authedReq(http.MethodPut, "/api/v1/auth/login-policy", map[string]any{
		"password_login_disabled": true,
	}, token)
	if lockoutRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when disabling password login without passkey/access-key, got %d", lockoutRec.Code)
	}

	// 6. Generate Access Key, enable password-login-disabled, verify password login is 403 and access key login is 200
	genRec := authedReq(http.MethodPost, "/api/v1/auth/access-key/generate", nil, token)
	if genRec.Code != http.StatusOK {
		t.Fatalf("generate access key failed (%d): %s", genRec.Code, genRec.Body.String())
	}
	var genResp struct {
		AccessKey string `json:"access_key"`
		Hint      string `json:"hint"`
	}
	_ = json.Unmarshal(genRec.Body.Bytes(), &genResp)
	if genResp.AccessKey == "" {
		t.Fatalf("expected non-empty access key")
	}

	polRec := authedReq(http.MethodPut, "/api/v1/auth/login-policy", map[string]any{
		"password_login_disabled": true,
	}, token)
	if polRec.Code != http.StatusOK {
		t.Fatalf("enable password_login_disabled failed (%d): %s", polRec.Code, polRec.Body.String())
	}

	pwLoginRec := authedReq(http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "admin",
		"password": "NewStrongPassword456!",
	}, "")
	if pwLoginRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for password login when disabled, got %d", pwLoginRec.Code)
	}

	akLoginRec := authedReq(http.MethodPost, "/api/v1/auth/login/access-key", map[string]any{
		"access_key": genResp.AccessKey,
	}, "")
	if akLoginRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for access key login, got %d: %s", akLoginRec.Code, akLoginRec.Body.String())
	}

	// 7. Revoking the last Access Key must auto-re-enable password login (anti-lockout)
	revRec := authedReq(http.MethodDelete, "/api/v1/auth/access-key", nil, token)
	if revRec.Code != http.StatusOK {
		t.Fatalf("revoke access key failed (%d): %s", revRec.Code, revRec.Body.String())
	}
	var revResp struct {
		PasswordLoginReEnabled bool `json:"password_login_re_enabled"`
	}
	_ = json.Unmarshal(revRec.Body.Bytes(), &revResp)
	if !revResp.PasswordLoginReEnabled {
		t.Fatalf("expected password_login_re_enabled=true after revoking last access key")
	}

	// 8. Disabling public_sub_enabled must hide /sub/{token} behind 404
	mRec := authedReq(http.MethodPost, "/api/v1/members", map[string]any{"name": "alice"}, token)
	if mRec.Code != http.StatusCreated {
		t.Fatalf("create member failed (%d): %s", mRec.Code, mRec.Body.String())
	}
	var member struct {
		SubToken string `json:"sub_token"`
	}
	_ = json.Unmarshal(mRec.Body.Bytes(), &member)

	offRec := authedReq(http.MethodPut, "/api/v1/settings", map[string]any{
		"public_sub_enabled": false,
	}, token)
	if offRec.Code != http.StatusOK {
		t.Fatalf("disable public_sub_enabled failed (%d): %s", offRec.Code, offRec.Body.String())
	}

	subRec := httptest.NewRecorder()
	srv.ServeHTTP(subRec, httptest.NewRequest(http.MethodGet, basePath+"/sub/"+member.SubToken, nil))
	if subRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when public_sub_enabled=false, got %d", subRec.Code)
	}
}
