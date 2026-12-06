package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/sbox-panel/sbox-panel/internal/auth"
	"github.com/sbox-panel/sbox-panel/internal/model"
	"github.com/sbox-panel/sbox-panel/internal/selfupgrade"
	"github.com/sbox-panel/sbox-panel/internal/store"
)

func (s *Server) loadStoredPasskeys(ctx context.Context) []auth.StoredPasskey {
	raw, _ := s.store.GetSettingDefault(ctx, model.SettingPasskeysJSON, "")
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var list []auth.StoredPasskey
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil
	}
	return list
}

func (s *Server) saveStoredPasskeys(ctx context.Context, list []auth.StoredPasskey) error {
	if list == nil {
		list = []auth.StoredPasskey{}
	}
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return s.store.SetSetting(ctx, model.SettingPasskeysJSON, string(b))
}

func (s *Server) hasAnyPasskeyOrAccessKey(ctx context.Context) bool {
	akHash, _ := s.store.GetSettingDefault(ctx, model.SettingAccessKeyHash, "")
	if strings.TrimSpace(akHash) != "" {
		return true
	}
	return len(s.loadStoredPasskeys(ctx)) > 0
}

func requestOrigin(r *http.Request) string {
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		return strings.TrimRight(origin, "/")
	}
	scheme := "http"
	if isRequestSecure(r) {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		host = "localhost"
	}
	return scheme + "://" + host
}

func maskAccessKey(raw string) string {
	if len(raw) <= 16 {
		return "sbox_ak_••••"
	}
	return raw[:12] + "••••" + raw[len(raw)-4:]
}

func (s *Server) rotateJWTSecretAndReissue(ctx context.Context, w http.ResponseWriter, r *http.Request, username string) string {
	newSecret, err := store.RandomHex(32)
	if err != nil {
		return ""
	}
	if err := s.store.SetSetting(ctx, model.SettingJWTSecret, newSecret); err != nil {
		return ""
	}
	s.tokens.SetSecret(newSecret)
	if username == "" {
		username, _ = s.store.GetSettingDefault(ctx, model.SettingAdminUsername, "admin")
	}
	fresh, err := s.tokens.IssueToken(username)
	if err != nil {
		return ""
	}
	auth.SetAuthCookie(w, fresh, s.BasePath(), isRequestSecure(r), s.tokens.TTL())
	return fresh
}

// --- Public Passkey & Access-Key Login Endpoints ---

func (s *Server) handleAuthLoginAccessKey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ip := auth.ClientIP(r)

	if allowed, retryAfter := s.limiter.Allow(ip); !allowed {
		sec := int(math.Ceil(retryAfter.Seconds()))
		if sec < 1 {
			sec = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(sec))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":           "too many failed login attempts, please try again later",
			"retry_after_sec": sec,
		})
		return
	}

	initVal, _ := s.store.GetSettingDefault(ctx, model.SettingInitialized, "false")
	if initVal != "true" {
		writeError(w, http.StatusBadRequest, "panel is not initialized yet")
		return
	}

	var req struct {
		AccessKey string `json:"access_key"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	candidate := strings.TrimSpace(req.AccessKey)
	storedHash, _ := s.store.GetSettingDefault(ctx, model.SettingAccessKeyHash, "")
	if storedHash == "" {
		writeError(w, http.StatusBadRequest, "尚未配置专属通行证密钥，请先登录后在「面板设置 → 账号安全」生成")
		return
	}

	ok, _ := auth.VerifyPassword(candidate, storedHash)
	if !ok {
		if blocked, retryAfter := s.limiter.RecordFailure(ip); blocked {
			sec := int(math.Ceil(retryAfter.Seconds()))
			if sec < 1 {
				sec = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(sec))
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"error":           "too many failed login attempts, IP temporarily blocked",
				"retry_after_sec": sec,
			})
			return
		}
		writeError(w, http.StatusUnauthorized, "通行证密钥无效")
		return
	}

	s.limiter.Reset(ip)
	storedUser, _ := s.store.GetSettingDefault(ctx, model.SettingAdminUsername, "admin")
	token, err := s.tokens.IssueToken(storedUser)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to issue session token")
		return
	}
	auth.SetAuthCookie(w, token, s.BasePath(), isRequestSecure(r), s.tokens.TTL())
	if s.telemetry != nil {
		s.telemetry.PublishLog("info", "panel", "admin signed in with access key from "+ip)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":         token,
		"requires_totp": false,
	})
}

func (s *Server) handlePasskeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ip := auth.ClientIP(r)
	if allowed, retryAfter := s.limiter.Allow(ip); !allowed {
		sec := int(math.Ceil(retryAfter.Seconds()))
		if sec < 1 {
			sec = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(sec))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":           "too many failed attempts, please try again later",
			"retry_after_sec": sec,
		})
		return
	}

	passkeys := s.loadStoredPasskeys(ctx)
	if len(passkeys) == 0 {
		writeError(w, http.StatusBadRequest, "尚未绑定任何系统通行密钥 (Passkey)")
		return
	}

	rpID, err := auth.ValidateRPID(r.Host)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	origin := requestOrigin(r)
	challenge, err := s.passkeyChallenges.Issue("login", rpID, origin)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to issue passkey challenge")
		return
	}

	allow := make([]map[string]any, 0, len(passkeys))
	for _, pk := range passkeys {
		item := map[string]any{
			"type": "public-key",
			"id":   pk.ID,
		}
		if len(pk.Transports) > 0 {
			item["transports"] = pk.Transports
		}
		allow = append(allow, item)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"challenge":        challenge,
		"rpId":             rpID,
		"timeout":          60000,
		"userVerification": "preferred",
		"allowCredentials": allow,
	})
}

func (s *Server) handlePasskeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ip := auth.ClientIP(r)
	if allowed, retryAfter := s.limiter.Allow(ip); !allowed {
		sec := int(math.Ceil(retryAfter.Seconds()))
		if sec < 1 {
			sec = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(sec))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":           "too many failed attempts, please try again later",
			"retry_after_sec": sec,
		})
		return
	}

	var req struct {
		Challenge         string `json:"challenge"`
		CredentialID      string `json:"credential_id"`
		ClientDataJSON    string `json:"client_data_json"`
		AuthenticatorData string `json:"authenticator_data"`
		Signature         string `json:"signature"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	expected, ok := s.passkeyChallenges.Consume(req.Challenge, "login")
	if !ok {
		s.limiter.RecordFailure(ip)
		writeError(w, http.StatusUnauthorized, "通行密钥挑战已过期或无效，请重试")
		return
	}

	passkeys := s.loadStoredPasskeys(ctx)
	idx := -1
	for i, pk := range passkeys {
		if pk.ID == strings.TrimSpace(req.CredentialID) {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.limiter.RecordFailure(ip)
		writeError(w, http.StatusUnauthorized, "未识别的通行密钥凭据")
		return
	}

	newSignCount, err := auth.VerifyWebAuthnAssertion(
		passkeys[idx],
		req.ClientDataJSON,
		req.AuthenticatorData,
		req.Signature,
		expected,
	)
	if err != nil {
		s.limiter.RecordFailure(ip)
		writeError(w, http.StatusUnauthorized, "通行密钥校验失败: "+err.Error())
		return
	}

	now := time.Now().UTC()
	passkeys[idx].SignCount = newSignCount
	passkeys[idx].LastUsedAt = &now
	_ = s.saveStoredPasskeys(ctx, passkeys)

	s.limiter.Reset(ip)
	storedUser, _ := s.store.GetSettingDefault(ctx, model.SettingAdminUsername, "admin")
	token, err := s.tokens.IssueToken(storedUser)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to issue session token")
		return
	}
	auth.SetAuthCookie(w, token, s.BasePath(), isRequestSecure(r), s.tokens.TTL())
	if s.telemetry != nil {
		s.telemetry.PublishLog("info", "panel", fmt.Sprintf("admin signed in with passkey %q from %s", passkeys[idx].Name, ip))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":         token,
		"requires_totp": false,
	})
}

// --- Authenticated Passkey, Access-Key & Login-Policy Management ---

func (s *Server) handleListPasskeys(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	akHash, _ := s.store.GetSettingDefault(ctx, model.SettingAccessKeyHash, "")
	akHint, _ := s.store.GetSettingDefault(ctx, model.SettingAccessKeyHint, "")
	pwDisabled, _ := s.store.GetSettingDefault(ctx, model.SettingPasswordLoginDisabled, "false")
	stored := s.loadStoredPasskeys(ctx)

	views := make([]auth.PasskeyPublicView, 0, len(stored))
	for _, pk := range stored {
		views = append(views, auth.PasskeyPublicView{
			ID:         pk.ID,
			Name:       pk.Name,
			Alg:        pk.Alg,
			Transports: pk.Transports,
			CreatedAt:  pk.CreatedAt,
			LastUsedAt: pk.LastUsedAt,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"access_key_configured":   strings.TrimSpace(akHash) != "",
		"access_key_hint":         akHint,
		"password_login_disabled": pwDisabled == "true",
		"passkeys":                views,
	})
}

func (s *Server) handleGenerateAccessKey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rnd, err := store.RandomHex(24)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate access key")
		return
	}
	rawKey := "sbox_ak_" + rnd
	hash, err := auth.HashPassword(rawKey)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to hash access key")
		return
	}
	hint := maskAccessKey(rawKey)
	if err := s.store.SetSettings(ctx, map[string]string{
		model.SettingAccessKeyHash: hash,
		model.SettingAccessKeyHint: hint,
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save access key")
		return
	}

	if s.telemetry != nil {
		s.telemetry.PublishLog("info", "panel", "admin access key generated/rotated ("+hint+")")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_key": rawKey,
		"hint":       hint,
	})
}

func (s *Server) handleRevokeAccessKey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	updates := map[string]string{
		model.SettingAccessKeyHash: "",
		model.SettingAccessKeyHint: "",
	}
	reEnabledPassword := false
	if len(s.loadStoredPasskeys(ctx)) == 0 {
		pwDisabled, _ := s.store.GetSettingDefault(ctx, model.SettingPasswordLoginDisabled, "false")
		if pwDisabled == "true" {
			updates[model.SettingPasswordLoginDisabled] = "false"
			reEnabledPassword = true
		}
	}
	if err := s.store.SetSettings(ctx, updates); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to revoke access key")
		return
	}
	if s.telemetry != nil {
		s.telemetry.PublishLog("info", "panel", "admin access key revoked")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                        true,
		"password_login_re_enabled": reEnabledPassword,
	})
}

func (s *Server) handlePasskeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	rpID, err := auth.ValidateRPID(r.Host)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	origin := requestOrigin(r)
	challenge, err := s.passkeyChallenges.Issue("register", rpID, origin)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to issue registration challenge")
		return
	}

	username, _ := s.store.GetSettingDefault(ctx, model.SettingAdminUsername, "admin")
	instanceID, _ := s.store.GetSettingDefault(ctx, model.SettingInstanceID, "sbox-panel")
	userHandle := base64.RawURLEncoding.EncodeToString([]byte("sbox-admin:" + username))

	existing := s.loadStoredPasskeys(ctx)
	exclude := make([]map[string]any, 0, len(existing))
	for _, pk := range existing {
		exclude = append(exclude, map[string]any{
			"type": "public-key",
			"id":   pk.ID,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"challenge": challenge,
		"rp": map[string]any{
			"name": "sbox-panel (" + instanceID + ")",
			"id":   rpID,
		},
		"user": map[string]any{
			"id":          userHandle,
			"name":        username,
			"displayName": username,
		},
		"pubKeyCredParams": []map[string]any{
			{"type": "public-key", "alg": auth.COSEAlgES256},
			{"type": "public-key", "alg": auth.COSEAlgRS256},
		},
		"timeout":            60000,
		"attestation":        "none",
		"excludeCredentials": exclude,
		"authenticatorSelection": map[string]any{
			"residentKey":      "preferred",
			"userVerification": "preferred",
		},
	})
}

func (s *Server) handlePasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		Name              string   `json:"name"`
		Challenge         string   `json:"challenge"`
		ClientDataJSON    string   `json:"client_data_json"`
		AttestationObject string   `json:"attestation_object"`
		Transports        []string `json:"transports"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	expected, ok := s.passkeyChallenges.Consume(req.Challenge, "register")
	if !ok {
		writeError(w, http.StatusBadRequest, "注册挑战已过期或无效，请重新发起绑定")
		return
	}

	stored, err := auth.VerifyWebAuthnRegistration(
		req.Name,
		req.ClientDataJSON,
		req.AttestationObject,
		req.Transports,
		expected,
	)
	if err != nil {
		writeError(w, http.StatusBadRequest, "通行密钥校验失败: "+err.Error())
		return
	}

	list := s.loadStoredPasskeys(ctx)
	for _, pk := range list {
		if pk.ID == stored.ID {
			writeError(w, http.StatusConflict, "该通行密钥已绑定")
			return
		}
	}
	list = append(list, *stored)
	if err := s.saveStoredPasskeys(ctx, list); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save passkey")
		return
	}

	if s.telemetry != nil {
		s.telemetry.PublishLog("info", "panel", fmt.Sprintf("registered WebAuthn passkey %q", stored.Name))
	}
	writeJSON(w, http.StatusCreated, auth.PasskeyPublicView{
		ID:         stored.ID,
		Name:       stored.Name,
		Alg:        stored.Alg,
		Transports: stored.Transports,
		CreatedAt:  stored.CreatedAt,
	})
}

func (s *Server) handleDeletePasskey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	targetID := strings.TrimSpace(chi.URLParam(r, "id"))
	if targetID == "" {
		writeError(w, http.StatusBadRequest, "passkey id is required")
		return
	}

	list := s.loadStoredPasskeys(ctx)
	filtered := make([]auth.StoredPasskey, 0, len(list))
	found := false
	for _, pk := range list {
		if pk.ID == targetID {
			found = true
			continue
		}
		filtered = append(filtered, pk)
	}
	if !found {
		writeError(w, http.StatusNotFound, "passkey not found")
		return
	}
	if err := s.saveStoredPasskeys(ctx, filtered); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to delete passkey")
		return
	}

	reEnabledPassword := false
	if len(filtered) == 0 {
		akHash, _ := s.store.GetSettingDefault(ctx, model.SettingAccessKeyHash, "")
		if strings.TrimSpace(akHash) == "" {
			pwDisabled, _ := s.store.GetSettingDefault(ctx, model.SettingPasswordLoginDisabled, "false")
			if pwDisabled == "true" {
				_ = s.store.SetSetting(ctx, model.SettingPasswordLoginDisabled, "false")
				reEnabledPassword = true
			}
		}
	}

	if s.telemetry != nil {
		s.telemetry.PublishLog("info", "panel", "deleted WebAuthn passkey "+targetID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                        true,
		"password_login_re_enabled": reEnabledPassword,
	})
}

func (s *Server) handleUpdateLoginPolicy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req struct {
		PasswordLoginDisabled bool `json:"password_login_disabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if req.PasswordLoginDisabled && !s.hasAnyPasskeyOrAccessKey(ctx) {
		writeError(w, http.StatusBadRequest, "为防止锁定面板，请先生成专属通行证密钥或绑定至少 1 个系统通行密钥，再关闭普通密码登录")
		return
	}

	val := "false"
	if req.PasswordLoginDisabled {
		val = "true"
	}
	if err := s.store.SetSetting(ctx, model.SettingPasswordLoginDisabled, val); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save login policy")
		return
	}

	if s.telemetry != nil {
		s.telemetry.PublishLog("info", "panel", "password_login_disabled updated to "+val)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                      true,
		"password_login_disabled": req.PasswordLoginDisabled,
	})
}

// --- One-Click Panel Self-Signed HTTPS ---

func (s *Server) handleEnablePanelSelfSignedHTTPS(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ctrl, localNode, ok := s.resolveOnlineController(w, ctx, 1)
	if !ok {
		return
	}

	seen := make(map[string]struct{})
	var domains []string
	addDomain := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		if _, exists := seen[d]; exists {
			return
		}
		seen[d] = struct{}{}
		domains = append(domains, d)
	}

	addDomain("localhost")
	addDomain("127.0.0.1")
	if localNode != nil {
		addDomain(localNode.PublicIPv4)
		addDomain(localNode.PublicIPv6)
	}
	if ps, err := s.store.GetPanelSettings(ctx); err == nil {
		addDomain(ps.PublicIPv4)
		addDomain(ps.PublicIPv6)
	}
	addDomain(extractNonLoopbackHost(r))

	rec := &model.Certificate{
		NodeID:    1,
		Name:      "panel-self-signed-https",
		Type:      "self_signed",
		Domains:   domains,
		AutoRenew: false,
	}
	if err := s.store.CreateCertificate(ctx, rec); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to allocate certificate record: "+err.Error())
		return
	}

	bundle, err := ctrl.GenerateSelfSigned(ctx, rec.ID, domains, 3650)
	if err != nil {
		_ = s.store.DeleteCertificate(ctx, rec.ID)
		writeError(w, http.StatusInternalServerError, "generate self-signed panel certificate failed: "+err.Error())
		return
	}
	applyCertBundleToRecord(rec, bundle)
	if err := s.store.UpdateCertificate(ctx, rec); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to save panel certificate: "+err.Error())
		return
	}

	if err := s.store.SetSetting(ctx, model.SettingPanelTLSCertID, strconv.FormatInt(rec.ID, 10)); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to bind panel HTTPS certificate: "+err.Error())
		return
	}
	if s.onPanelCertChange != nil {
		s.onPanelCertChange()
	}

	restarting := false
	if s.triggerRestart != nil && selfupgrade.CanSelfUpgrade() {
		if exePath, err := os.Executable(); err == nil && exePath != "" {
			restarting = true
			s.triggerRestart(exePath)
		}
	}

	httpsHost := r.Host
	if httpsHost == "" {
		httpsHost = "127.0.0.1"
	}
	httpsURL := "https://" + httpsHost + s.BasePath() + "/settings"

	if s.telemetry != nil {
		s.telemetry.PublishLog("info", "panel", fmt.Sprintf("enabled one-click self-signed panel HTTPS (cert_id=%d, restarting=%v)", rec.ID, restarting))
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"cert_id":    rec.ID,
		"domains":    rec.Domains,
		"restarting": restarting,
		"https_url":  httpsURL,
	})
}
