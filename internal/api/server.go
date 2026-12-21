package api

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/sbox-panel/sbox-panel/internal/auth"
	"github.com/sbox-panel/sbox-panel/internal/coremgr"
	"github.com/sbox-panel/sbox-panel/internal/model"
	"github.com/sbox-panel/sbox-panel/internal/selfupgrade"
	"github.com/sbox-panel/sbox-panel/internal/store"
)

type cachedGzipAsset struct {
	gzBytes     []byte
	contentType string
	etag        string
}

type cachedUpdateCheck struct {
	key       string
	result    selfupgrade.CheckResult
	fetchedAt time.Time
}

type cachedCoreReleases struct {
	releases  []coremgr.ReleaseInfo
	fetchedAt time.Time
}

type contextKey string

const ctxKeyUsername contextKey = "username"

func strconvFormatInt(v int64) string {
	return strconv.FormatInt(v, 10)
}

func newBytesReader(b []byte) *bytes.Reader {
	return bytes.NewReader(b)
}

// Server handles dynamic Web Base Path gating, REST/SSE APIs, Agent WS, and embedded SPA serving.
type Server struct {
	store              *store.Store
	tokens             *auth.TokenManager
	limiter            *auth.LoginRateLimiter
	apiLimiter         *auth.LoginRateLimiter
	passkeyChallenges  *auth.PasskeyChallengeStore
	hub                ClusterHub
	core              CoreManager
	telemetry         TelemetryHub
	staticFS          fs.FS
	dataDir           string
	panelVersion       string
	startedAt          time.Time
	onPanelCertChange  func()
	triggerRestart     func(newExePath string)
	selfUpgradeAPIBase string
	selfUpgradeRepo    string

	basePath  atomic.Value // string
	decoyHTML atomic.Value // string
	apiRouter chi.Router

	gzipAssetCache sync.Map // map[string]*cachedGzipAsset

	updateCheckMu    sync.Mutex
	updateCheckCache *cachedUpdateCheck

	coreReleasesMu    sync.Mutex
	coreReleasesCache map[string]cachedCoreReleases

	autoSyncMu     sync.Mutex
	autoSyncTimer  *time.Timer
	autoSyncDelay  time.Duration
	autoSyncClosed bool
}

// NewServer creates and wires the HTTP server handler.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Store == nil {
		return nil, errors.New("api: store is required")
	}
	if cfg.Tokens == nil {
		return nil, errors.New("api: token manager is required")
	}
	if cfg.RateLimiter == nil {
		cfg.RateLimiter = auth.NewLoginRateLimiter(5, 5*time.Minute, 15*time.Minute)
	}
	if cfg.PanelVersion == "" {
		cfg.PanelVersion = "0.1.0-dev"
	}
	if cfg.StartedAt.IsZero() {
		cfg.StartedAt = time.Now().UTC()
	}

	hub := cfg.Hub
	if hub == nil {
		hub = newFallbackHub(cfg.DataDir, cfg.PanelVersion, cfg.StartedAt, cfg.Core, cfg.Telemetry)
	}

	s := &Server{
		store:              cfg.Store,
		tokens:             cfg.Tokens,
		limiter:            cfg.RateLimiter,
		apiLimiter:         auth.NewLoginRateLimiter(15, 5*time.Minute, 15*time.Minute),
		passkeyChallenges:  auth.NewPasskeyChallengeStore(),
		hub:                hub,
		core:              cfg.Core,
		telemetry:         cfg.Telemetry,
		staticFS:          cfg.StaticFS,
		dataDir:           cfg.DataDir,
		panelVersion:       cfg.PanelVersion,
		startedAt:          cfg.StartedAt,
		onPanelCertChange:  cfg.OnPanelCertChange,
		triggerRestart:     cfg.TriggerRestart,
		selfUpgradeAPIBase: cfg.SelfUpgradeAPIBase,
		selfUpgradeRepo:    cfg.SelfUpgradeRepo,
		autoSyncDelay:      3 * time.Second,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	bp, _, err := cfg.Store.GetSetting(ctx, model.SettingWebBasePath)
	if err != nil {
		return nil, fmt.Errorf("load web_base_path: %w", err)
	}
	s.SetBasePath(bp)

	decoy, _, _ := cfg.Store.GetSetting(ctx, model.SettingDecoyHTML)
	s.decoyHTML.Store(decoy)

	s.apiRouter = s.buildAPIRouter()
	return s, nil
}

// BasePath returns the current normalized secret Web Base Path (e.g. "/sbox-9f3k2a").
func (s *Server) BasePath() string {
	if v, ok := s.basePath.Load().(string); ok {
		return v
	}
	return ""
}

// SetBasePath updates the live secret Web Base Path immediately without process restart.
func (s *Server) SetBasePath(bp string) {
	norm := store.NormalizeBasePath(bp)
	if norm == "/" {
		norm = ""
	}
	s.basePath.Store(norm)
}

// SetDecoyHTML configures optional decoy HTML returned on root and unknown paths.
func (s *Server) SetDecoyHTML(html string) {
	s.decoyHTML.Store(html)
}

func (s *Server) buildAPIRouter() chi.Router {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer)

	// Milestone 5: Public Client Subscription Endpoint ({web_base_path}/sub/{token}, token-authenticated)
	r.Get("/sub/{token}", s.handlePublicSubscription)
	r.Head("/sub/{token}", s.handlePublicSubscription)

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(gzipMiddleware)

		// Public auth routes
		r.Get("/auth/status", s.handleAuthStatus)
		r.Post("/auth/setup", s.handleAuthSetup)
		r.Post("/auth/login", s.handleAuthLogin)
		r.Post("/auth/passkey/login/begin", s.handlePasskeyLoginBegin)
		r.Post("/auth/passkey/login/finish", s.handlePasskeyLoginFinish)
		r.Post("/auth/logout", s.handleAuthLogout)

		// Milestone 3: Reverse-connect Agent WebSocket (token-authenticated inside hub, IP rate-limited)
		r.Get("/agent/ws", s.handleAgentWSWithRateLimit)

		// Authenticated admin routes
		r.Group(func(r chi.Router) {
			r.Use(s.requireAuth)

			r.Post("/auth/password", s.handleChangePassword)
			r.Post("/auth/totp/setup", s.handleTOTPSetup)
			r.Post("/auth/totp/enable", s.handleTOTPEnable)
			r.Post("/auth/totp/disable", s.handleTOTPDisable)
			r.Get("/auth/passkeys", s.handleListPasskeys)
			r.Post("/auth/passkeys/register/begin", s.handlePasskeyRegisterBegin)
			r.Post("/auth/passkeys/register/finish", s.handlePasskeyRegisterFinish)
			r.Delete("/auth/passkeys/{id}", s.handleDeletePasskey)
			r.Put("/auth/login-policy", s.handleUpdateLoginPolicy)

			// Milestone 3: Multi-Node Cluster Management
			r.Get("/nodes", s.handleListNodes)
			r.Post("/nodes", s.handleCreateNode)
			r.Put("/nodes/{id}", s.handleUpdateNode)
			r.Post("/nodes/{id}/reset-token", s.handleResetNodeToken)
			r.Delete("/nodes/{id}", s.handleDeleteNode)
			r.Post("/nodes/upgrade-all", s.handleUpgradeAllNodes)
			r.Post("/nodes/{id}/clone-inbounds", s.handleCloneNodeInbounds)
			r.Post("/nodes/{id}/upgrade-agent", s.handleUpgradeAgentNode)
			r.Post("/nodes/upgrade-panel-all", s.handleUpgradePanelAll)

			// v1.3.0: Panel Version & In-Place Self-Upgrade
			r.Get("/panel/version", s.handlePanelVersion)
			r.Get("/panel/update/check", s.handlePanelUpdateCheck)
			r.Post("/panel/upgrade", s.handlePanelUpgrade)
			r.Post("/panel/enable-self-signed-https", s.handleEnablePanelSelfSignedHTTPS)

			r.Get("/dashboard/summary", s.handleDashboardSummary)
			r.Get("/dashboard/stream", s.handleDashboardStream)

			r.Get("/core/status", s.handleCoreStatus)
			r.Post("/core/start", s.handleCoreStart)
			r.Post("/core/stop", s.handleCoreStop)
			r.Post("/core/restart", s.handleCoreRestart)
			r.Post("/core/reload", s.handleCoreReload)
			r.Post("/core/rollback", s.handleCoreRollback)
			r.Get("/core/releases", s.handleCoreReleases)
			r.Post("/core/upgrade", s.handleCoreUpgrade)
			r.Post("/core/upload", s.handleCoreUpload)
			r.Get("/core/config", s.handleCoreConfig)
			r.Put("/core/config/override", s.handleCoreConfigOverride)

			// Autonomous Network Tuning (node-scoped)
			r.Get("/autotune/status", s.handleAutoTuneStatus)
			r.Put("/autotune/enabled", s.handleAutoTuneSetEnabled)
			r.Post("/autotune/restore", s.handleAutoTuneRestore)

			r.Get("/logs/recent", s.handleLogsRecent)
			r.Get("/logs/stream", s.handleLogsStream)

			r.Get("/connections", s.handleConnectionsList)
			r.Delete("/connections/{id}", s.handleConnectionClose)

			r.Get("/settings", s.handleGetSettings)
			r.Put("/settings", s.handleUpdateSettings)

			// Milestone 2/3: Certificates & Reality/SS2022 Tools (node-scoped)
			r.Get("/certificates", s.handleListCertificates)
			r.Post("/certificates/self-signed", s.handleCreateSelfSignedCert)
			r.Post("/certificates/external", s.handleCreateExternalCert)
			r.Post("/certificates/acme", s.handleCreateACMECert)
			r.Post("/certificates/{id}/renew", s.handleRenewCertificate)
			r.Delete("/certificates/{id}", s.handleDeleteCertificate)

			r.Post("/tools/reality-keypair", s.handleToolRealityKeypair)
			r.Post("/tools/reality-probe", s.handleToolRealityProbe)
			r.Post("/tools/ss2022-key", s.handleToolSS2022Key)
			r.Post("/tools/detect-ip", s.handleToolDetectIP)

			// Milestone 2/3: Global Members (changes sync to all online nodes)
			r.Get("/members", s.handleListMembers)
			r.Post("/members", s.handleCreateMember)
			r.Put("/members/{id}", s.handleUpdateMember)
			r.Post("/members/{id}/toggle", s.handleToggleMember)
			r.Post("/members/{id}/reset-credentials", s.handleResetMemberCredentials)
			r.Delete("/members/{id}", s.handleDeleteMember)

			// Milestone 2/3: Multi-Protocol Inbounds (node-scoped)
			r.Get("/inbounds", s.handleListInbounds)
			r.Get("/inbounds/defaults/{protocol}", s.handleInboundDefaults)
			r.Get("/inbounds/{id}/links", s.handleInboundLinks)
			r.Post("/inbounds/check-ports", s.handleCheckAllInboundPorts)
			r.Post("/inbounds/{id}/check-port", s.handleCheckInboundPort)
			r.Post("/inbounds", s.handleCreateInbound)
			r.Put("/inbounds/{id}", s.handleUpdateInbound)
			r.Post("/inbounds/{id}/toggle", s.handleToggleInbound)
			r.Delete("/inbounds/{id}", s.handleDeleteInbound)

			// Milestone 2/3: Historical Traffic Stats (cluster-wide or node-scoped)
			r.Get("/traffic/stats", s.handleTrafficStats)
			r.Post("/traffic/reset", s.handleTrafficReset)

			// Milestone 4: Upstream Outbound Subscriptions
			r.Get("/upstreams", s.handleListUpstreams)
			r.Post("/upstreams", s.handleCreateUpstream)
			r.Put("/upstreams/{id}", s.handleUpdateUpstream)
			r.Post("/upstreams/{id}/sync", s.handleSyncUpstream)
			r.Delete("/upstreams/{id}", s.handleDeleteUpstream)

			// Milestone 4: Extra Outbounds & One-Click Cloudflare WARP
			r.Get("/outbounds", s.handleListOutbounds)
			r.Post("/outbounds", s.handleCreateOutbound)
			r.Post("/outbounds/warp/register", s.handleRegisterWARP)
			r.Put("/outbounds/{id}", s.handleUpdateOutbound)
			r.Post("/outbounds/{id}/toggle", s.handleToggleOutbound)
			r.Delete("/outbounds/{id}", s.handleDeleteOutbound)

			// Milestone 4: Live Clash API Proxy Groups
			r.Get("/proxies", s.handleListProxies)
			r.Post("/proxies/delay", s.handleProxyDelay)
			r.Put("/proxies/select", s.handleSelectProxy)

			// Milestone 4: Visual Routing Rules & Presets
			r.Get("/routing/presets", s.handleListRoutingPresets)
			r.Get("/routing/rules", s.handleListRoutingRules)
			r.Post("/routing/rules", s.handleCreateRoutingRule)
			r.Put("/routing/rules/{id}", s.handleUpdateRoutingRule)
			r.Post("/routing/rules/reorder", s.handleReorderRoutingRules)
			r.Post("/routing/rules/apply-preset", s.handleApplyRoutingPreset)
			r.Delete("/routing/rules/{id}", s.handleDeleteRoutingRule)
			r.Put("/routing/default-outbound", s.handleSetDefaultOutbound)

			// Milestone 5: Cluster Client Subscriptions, Remote Sync Push & Encrypted Backup
			r.Get("/subscriptions/preview", s.handleSubscriptionPreview)

			r.Get("/sync-targets", s.handleListSyncTargets)
			r.Post("/sync-targets", s.handleCreateSyncTarget)
			r.Put("/sync-targets/{id}", s.handleUpdateSyncTarget)
			r.Delete("/sync-targets/{id}", s.handleDeleteSyncTarget)
			r.Post("/sync-targets/{id}/push", s.handlePushSyncTarget)
			r.Post("/sync-targets/push-all", s.handlePushAllSyncTargets)
			r.Post("/sync-targets/preview-profile", s.handlePreviewSyncProfile)
			r.Get("/sync-targets/history", s.handleListSyncHistory)

			r.Post("/backup/export", s.handleBackupExport)
			r.Post("/backup/restore", s.handleBackupRestore)
			r.Get("/backup/remote/config", s.handleGetRemoteBackupConfig)
			r.Put("/backup/remote/config", s.handleUpdateRemoteBackupConfig)
			r.Post("/backup/remote/push", s.handleRemoteBackupPush)
			r.Get("/backup/remote/list", s.handleRemoteBackupList)
			r.Post("/backup/remote/restore", s.handleRemoteBackupRestore)
		})
	})

	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not found")
	})

	return r
}

// ServeHTTP enforces the dynamic secret Web Base Path before routing API or SPA traffic.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")

	bp := s.BasePath()
	reqPath := r.URL.Path

	var relPath string
	if bp != "" {
		if reqPath == bp {
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				target := bp + "/"
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, target, http.StatusFound)
				return
			}
			s.serveNotFoundOrDecoy(w, r)
			return
		}
		if !strings.HasPrefix(reqPath, bp+"/") {
			s.serveNotFoundOrDecoy(w, r)
			return
		}
		relPath = strings.TrimPrefix(reqPath, bp)
	} else {
		relPath = reqPath
	}

	if relPath == "" {
		relPath = "/"
	}

	if relPath == "/api" || strings.HasPrefix(relPath, "/api/") || strings.HasPrefix(relPath, "/sub/") {
		r2 := r.Clone(r.Context())
		u := *r.URL
		u.Path = relPath
		u.RawPath = ""
		r2.URL = &u
		s.apiRouter.ServeHTTP(w, r2)
		return
	}

	s.serveSPA(w, r, relPath, bp)
}

func (s *Server) serveNotFoundOrDecoy(w http.ResponseWriter, _ *http.Request) {
	if html, ok := s.decoyHTML.Load().(string); ok && strings.TrimSpace(html) != "" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(html))
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte("404 page not found\n"))
}

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

func acceptsGzip(r *http.Request) bool {
	return strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip")
}

func isCompressibleStaticPath(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".js", ".mjs", ".css", ".html", ".svg", ".json", ".txt", ".xml":
		return true
	default:
		return false
	}
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	wroteHeader bool
	bypass      bool
}

func (w *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *gzipResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	ct := strings.ToLower(w.Header().Get("Content-Type"))
	if code == http.StatusNoContent ||
		code == http.StatusNotModified ||
		w.Header().Get("Content-Encoding") != "" ||
		strings.HasPrefix(ct, "text/event-stream") ||
		strings.HasPrefix(ct, "application/octet-stream") ||
		strings.HasPrefix(ct, "application/gzip") {
		w.bypass = true
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.Header().Del("Content-Length")
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Add("Vary", "Accept-Encoding")
	w.ResponseWriter.WriteHeader(code)
}

func (w *gzipResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.bypass {
		return w.ResponseWriter.Write(p)
	}
	if w.gz == nil {
		gz := gzipWriterPool.Get().(*gzip.Writer)
		gz.Reset(w.ResponseWriter)
		w.gz = gz
	}
	return w.gz.Write(p)
}

func (w *gzipResponseWriter) Flush() {
	if w.gz != nil {
		_ = w.gz.Flush()
	}
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (w *gzipResponseWriter) Close() {
	if w.gz != nil {
		_ = w.gz.Close()
		w.gz.Reset(io.Discard)
		gzipWriterPool.Put(w.gz)
		w.gz = nil
	}
}

func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !acceptsGzip(r) ||
			r.Method == http.MethodHead ||
			strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
			r.URL.Path == "/api/v1/dashboard/stream" ||
			r.URL.Path == "/api/v1/logs/stream" ||
			r.URL.Path == "/api/v1/agent/ws" ||
			r.URL.Path == "/api/v1/backup/export" {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{ResponseWriter: w}
		defer gw.Close()
		next.ServeHTTP(gw, r)
	})
}

func (s *Server) getCachedGzipAsset(cleaned string) (*cachedGzipAsset, error) {
	if v, ok := s.gzipAssetCache.Load(cleaned); ok {
		return v.(*cachedGzipAsset), nil
	}
	raw, err := fs.ReadFile(s.staticFS, cleaned)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := gz.Write(raw); err != nil {
		_ = gz.Close()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(raw)
	ct := mime.TypeByExtension(path.Ext(cleaned))
	if ct == "" {
		ct = http.DetectContentType(raw)
	}
	entry := &cachedGzipAsset{
		gzBytes:     buf.Bytes(),
		contentType: ct,
		etag:        `"` + hex.EncodeToString(sum[:8]) + `"`,
	}
	actual, _ := s.gzipAssetCache.LoadOrStore(cleaned, entry)
	return actual.(*cachedGzipAsset), nil
}

func (s *Server) serveSPA(w http.ResponseWriter, r *http.Request, relPath, basePath string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if s.staticFS == nil {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(injectBasePath([]byte("<!doctype html><html><head><title>sbox-panel</title></head><body><h1>sbox-panel</h1></body></html>"), basePath, nil))
		return
	}

	cleaned := strings.TrimPrefix(path.Clean("/"+relPath), "/")
	if cleaned != "" && cleaned != "." && cleaned != "index.html" {
		if info, err := fs.Stat(s.staticFS, cleaned); err == nil && !info.IsDir() {
			if strings.HasPrefix(cleaned, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			if isCompressibleStaticPath(cleaned) && acceptsGzip(r) {
				if cached, err := s.getCachedGzipAsset(cleaned); err == nil {
					w.Header().Set("Vary", "Accept-Encoding")
					w.Header().Set("ETag", cached.etag)
					if inm := strings.TrimSpace(r.Header.Get("If-None-Match")); inm != "" && inm == cached.etag {
						w.WriteHeader(http.StatusNotModified)
						return
					}
					w.Header().Set("Content-Type", cached.contentType)
					w.Header().Set("Content-Encoding", "gzip")
					w.Header().Set("Content-Length", strconv.Itoa(len(cached.gzBytes)))
					w.WriteHeader(http.StatusOK)
					if r.Method != http.MethodHead {
						_, _ = w.Write(cached.gzBytes)
					}
					return
				}
			}
			http.ServeFileFS(w, r, s.staticFS, cleaned)
			return
		}
		// Missing asset files under assets/ should return 404 rather than index.html
		if strings.HasPrefix(cleaned, "assets/") {
			http.NotFound(w, r)
			return
		}
	}

	rawIndex, err := fs.ReadFile(s.staticFS, "index.html")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "embedded frontend index.html missing")
		return
	}

	authBootstrap := s.buildAuthStatus(r.Context(), r)
	injected := injectBasePath(rawIndex, basePath, authBootstrap)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if acceptsGzip(r) && r.Method != http.MethodHead {
		var buf bytes.Buffer
		gz := gzipWriterPool.Get().(*gzip.Writer)
		gz.Reset(&buf)
		_, _ = gz.Write(injected)
		_ = gz.Close()
		gz.Reset(io.Discard)
		gzipWriterPool.Put(gz)
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Add("Vary", "Accept-Encoding")
		w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(buf.Bytes())
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(injected)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(injected)
	}
}

func injectBasePath(htmlBytes []byte, basePath string, authBootstrap map[string]any) []byte {
	encodedBP, _ := json.Marshal(basePath)
	bootstrapJS := ""
	if authBootstrap != nil {
		if encodedAuth, err := json.Marshal(authBootstrap); err == nil {
			// Escape "</" so JSON strings cannot break out of the inline <script> tag.
			safeAuth := strings.ReplaceAll(string(encodedAuth), "</", `<\/`)
			bootstrapJS = fmt.Sprintf("window.__PANEL_AUTH_BOOTSTRAP__ = %s;", safeAuth)
		}
	}
	var snippet string
	if basePath != "" {
		snippet = fmt.Sprintf(`<base href="%s/"><script>window.__PANEL_BASE_PATH__ = %s;%s</script>`, escapeAttr(basePath), string(encodedBP), bootstrapJS)
	} else {
		snippet = fmt.Sprintf(`<script>window.__PANEL_BASE_PATH__ = %s;%s</script>`, string(encodedBP), bootstrapJS)
	}

	lower := bytes.ToLower(htmlBytes)
	if idx := bytes.Index(lower, []byte("<head>")); idx >= 0 {
		insertAt := idx + len("<head>")
		var buf bytes.Buffer
		buf.Grow(len(htmlBytes) + len(snippet) + 2)
		buf.Write(htmlBytes[:insertAt])
		buf.WriteString("\n    ")
		buf.WriteString(snippet)
		buf.Write(htmlBytes[insertAt:])
		return buf.Bytes()
	}
	if idx := bytes.Index(lower, []byte("</head>")); idx >= 0 {
		var buf bytes.Buffer
		buf.Grow(len(htmlBytes) + len(snippet) + 2)
		buf.Write(htmlBytes[:idx])
		buf.WriteString(snippet)
		buf.WriteByte('\n')
		buf.Write(htmlBytes[idx:])
		return buf.Bytes()
	}
	return append([]byte(snippet+"\n"), htmlBytes...)
}

func escapeAttr(s string) string {
	r := strings.NewReplacer("&", "&amp;", `"`, "&quot;", "<", "&lt;", ">", "&gt;")
	return r.Replace(s)
}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCaptureWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("underlying ResponseWriter does not implement http.Hijacker")
	}
	return hj.Hijack()
}

func (w *statusCaptureWriter) Flush() {
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (s *Server) handleAgentWSWithRateLimit(w http.ResponseWriter, r *http.Request) {
	ip := auth.ClientIP(r)
	if allowed, _ := s.apiLimiter.Allow(ip); !allowed {
		http.Error(w, "too many unauthorized attempts", http.StatusTooManyRequests)
		return
	}
	sc := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
	s.hub.HandleAgentWS(sc, r)
	if sc.status == http.StatusUnauthorized {
		s.apiLimiter.RecordFailure(ip)
	}
}

func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		allowQuery := r.URL.Path == "/api/v1/dashboard/stream" || r.URL.Path == "/api/v1/logs/stream"
		token := auth.ExtractTokenAllowQuery(r, allowQuery)
		claims, err := s.tokens.VerifyToken(token)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		ctx := context.WithValue(r.Context(), ctxKeyUsername, claims.Username)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func usernameFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(ctxKeyUsername).(string); ok {
		return v
	}
	return ""
}

func isRequestSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"error": msg,
	})
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 2<<20))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	return nil
}

func isValidBasePath(bp string) bool {
	if bp == "" || bp == "/" {
		return false
	}
	if !strings.HasPrefix(bp, "/") {
		return false
	}
	if strings.HasPrefix(bp, "/api") && (len(bp) == 4 || bp[4] == '/') {
		return false
	}
	if len(bp) > 64 {
		return false
	}
	for _, r := range bp {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '/' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}
