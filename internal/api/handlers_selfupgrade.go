package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/sbox-panel/sbox-panel/internal/cluster"
	"github.com/sbox-panel/sbox-panel/internal/model"
	"github.com/sbox-panel/sbox-panel/internal/selfupgrade"
)

type panelUpgradeRequest struct {
	Version  string `json:"version"`
	ProxyURL string `json:"proxy_url"`
}

type panelUpgradeAgentItem struct {
	NodeID   int64                     `json:"node_id"`
	NodeName string                    `json:"node_name"`
	Result   selfupgrade.UpgradeResult `json:"result"`
}

func (s *Server) panelUpgradeRepo() string {
	if r := strings.TrimSpace(s.selfUpgradeRepo); r != "" {
		return r
	}
	return selfupgrade.DefaultRepo
}

func decodeOptionalUpgradeRequest(r *http.Request) (panelUpgradeRequest, error) {
	var req panelUpgradeRequest
	if r.Body == nil {
		return req, nil
	}
	if err := decodeJSON(r, &req); err != nil && !errors.Is(err, io.EOF) {
		return req, err
	}
	req.Version = strings.TrimSpace(req.Version)
	req.ProxyURL = strings.TrimSpace(req.ProxyURL)
	return req, nil
}

func (s *Server) handlePanelVersion(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"current_version":  s.panelVersion,
		"repo":             s.panelUpgradeRepo(),
		"os":               runtime.GOOS,
		"arch":             runtime.GOARCH,
		"can_self_upgrade": selfupgrade.CanSelfUpgrade(),
	})
}

const panelUpdateCheckCacheTTL = 10 * time.Minute

func (s *Server) handlePanelUpdateCheck(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	proxyURL := strings.TrimSpace(r.URL.Query().Get("proxy_url"))
	if proxyURL == "" {
		proxyURL, _ = s.store.GetSettingDefault(ctx, model.SettingGithubProxy, "")
	}
	forceRefresh := strings.EqualFold(r.URL.Query().Get("refresh"), "true") || r.URL.Query().Get("refresh") == "1"
	cacheKey := s.panelUpgradeRepo() + "|" + proxyURL + "|" + s.panelVersion + "|" + s.selfUpgradeAPIBase

	if !forceRefresh {
		s.updateCheckMu.Lock()
		if s.updateCheckCache != nil &&
			s.updateCheckCache.key == cacheKey &&
			time.Since(s.updateCheckCache.fetchedAt) < panelUpdateCheckCacheTTL {
			cached := s.updateCheckCache.result
			s.updateCheckMu.Unlock()
			writeJSON(w, http.StatusOK, cached)
			return
		}
		s.updateCheckMu.Unlock()
	}

	checkCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	res, err := selfupgrade.CheckLatest(checkCtx, s.panelVersion, s.panelUpgradeRepo(), proxyURL, s.selfUpgradeAPIBase)
	if err != nil {
		writeError(w, http.StatusBadGateway, "check panel update failed: "+err.Error())
		return
	}

	if res != nil {
		s.updateCheckMu.Lock()
		s.updateCheckCache = &cachedUpdateCheck{
			key:       cacheKey,
			result:    *res,
			fetchedAt: time.Now(),
		}
		s.updateCheckMu.Unlock()
	}

	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePanelUpgrade(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	req, err := decodeOptionalUpgradeRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	proxyURL := req.ProxyURL
	if proxyURL == "" {
		proxyURL, _ = s.store.GetSettingDefault(ctx, model.SettingGithubProxy, "")
	}

	upCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	res, newExePath, err := selfupgrade.PrepareUpgrade(upCtx, selfupgrade.UpgradeOptions{
		TargetVersion:  req.Version,
		Repo:           s.panelUpgradeRepo(),
		ProxyURL:       proxyURL,
		DataDir:        s.dataDir,
		CurrentVersion: s.panelVersion,
		APIBaseURL:     s.selfUpgradeAPIBase,
	})
	if err != nil {
		if s.telemetry != nil {
			s.telemetry.PublishLog("error", "panel", "master self-upgrade failed: "+err.Error())
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"error":        err.Error(),
			"success":      false,
			"from_version": res.FromVersion,
			"to_version":   res.ToVersion,
			"restarting":   false,
			"message":      res.Message,
		})
		return
	}

	willRestart := s.triggerRestart != nil && newExePath != ""
	res.Restarting = willRestart
	if s.telemetry != nil {
		s.telemetry.PublishLog("info", "panel", fmt.Sprintf("master panel upgraded %s -> %s (restarting=%v)", res.FromVersion, res.ToVersion, willRestart))
	}

	writeJSON(w, http.StatusOK, res)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	if willRestart {
		s.triggerRestart(newExePath)
	}
}

func (s *Server) handleUpgradeAgentNode(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid node id")
		return
	}
	if id == 1 {
		writeError(w, http.StatusBadRequest, "use POST /api/v1/panel/upgrade to upgrade the local master node")
		return
	}

	ctrl, node, ok := s.resolveOnlineController(w, ctx, id)
	if !ok {
		return
	}

	req, err := decodeOptionalUpgradeRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	proxyURL := req.ProxyURL
	if proxyURL == "" {
		proxyURL = strings.TrimSpace(node.GithubProxy)
	}
	if proxyURL == "" {
		proxyURL, _ = s.store.GetSettingDefault(ctx, model.SettingGithubProxy, "")
	}

	upCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	res, err := ctrl.UpgradePanel(upCtx, selfupgrade.UpgradeOptions{
		TargetVersion: req.Version,
		Repo:          s.panelUpgradeRepo(),
		ProxyURL:      proxyURL,
	})
	if err != nil {
		res = selfupgrade.UpgradeResult{
			Success:     false,
			FromVersion: node.AgentVersion,
			Restarting:  false,
			Message:     err.Error(),
		}
	}

	if s.telemetry != nil {
		level := "info"
		if !res.Success {
			level = "error"
		}
		s.telemetry.PublishLog(level, "cluster", fmt.Sprintf("agent %q (node=%d) self-upgrade: success=%v %s -> %s (%s)",
			node.Name, node.ID, res.Success, res.FromVersion, res.ToVersion, res.Message))
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleUpgradePanelAll(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	req, err := decodeOptionalUpgradeRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	nodes, err := s.store.ListNodes(ctx)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list nodes")
		return
	}
	masterDefaultProxy, _ := s.store.GetSettingDefault(ctx, model.SettingGithubProxy, "")

	type remoteTarget struct {
		node model.Node
		ctrl cluster.NodeController
	}
	var remotes []remoteTarget
	for _, n := range nodes {
		if n.IsLocal || s.hub == nil {
			continue
		}
		if ctrl, ok := s.hub.Get(n.ID); ok && ctrl.IsOnline() {
			remotes = append(remotes, remoteTarget{node: n, ctrl: ctrl})
		}
	}

	// Step 1: Upgrade all online remote Agents concurrently FIRST so they receive RPCs before Master restarts.
	agentResults := make([]panelUpgradeAgentItem, len(remotes))
	var wg sync.WaitGroup
	for i, rt := range remotes {
		wg.Add(1)
		go func(idx int, t remoteTarget) {
			defer wg.Done()
			proxy := req.ProxyURL
			if proxy == "" {
				proxy = strings.TrimSpace(t.node.GithubProxy)
			}
			if proxy == "" {
				proxy = masterDefaultProxy
			}
			opCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
			res, upErr := t.ctrl.UpgradePanel(opCtx, selfupgrade.UpgradeOptions{
				TargetVersion: req.Version,
				Repo:          s.panelUpgradeRepo(),
				ProxyURL:      proxy,
			})
			cancel()
			if upErr != nil {
				res = selfupgrade.UpgradeResult{
					Success:     false,
					FromVersion: t.node.AgentVersion,
					Restarting:  false,
					Message:     upErr.Error(),
				}
			}
			agentResults[idx] = panelUpgradeAgentItem{
				NodeID:   t.node.ID,
				NodeName: t.node.Name,
				Result:   res,
			}
		}(i, rt)
	}
	wg.Wait()

	// Step 2: Prepare Master in-place self-upgrade.
	masterProxy := req.ProxyURL
	if masterProxy == "" {
		masterProxy = masterDefaultProxy
	}
	masterCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	masterRes, newExePath, masterErr := selfupgrade.PrepareUpgrade(masterCtx, selfupgrade.UpgradeOptions{
		TargetVersion:  req.Version,
		Repo:           s.panelUpgradeRepo(),
		ProxyURL:       masterProxy,
		DataDir:        s.dataDir,
		CurrentVersion: s.panelVersion,
		APIBaseURL:     s.selfUpgradeAPIBase,
	})
	cancel()

	willRestart := false
	if masterErr != nil {
		masterRes = selfupgrade.UpgradeResult{
			Success:     false,
			FromVersion: s.panelVersion,
			ToVersion:   masterRes.ToVersion,
			Restarting:  false,
			Message:     masterErr.Error(),
		}
	} else {
		willRestart = s.triggerRestart != nil && newExePath != ""
		masterRes.Restarting = willRestart
	}

	if s.telemetry != nil {
		s.telemetry.PublishLog("info", "panel", fmt.Sprintf("cluster self-upgrade complete: agents=%d master_success=%v restarting=%v",
			len(agentResults), masterRes.Success, willRestart))
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"master": masterRes,
		"agents": agentResults,
	})
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	if willRestart {
		s.triggerRestart(newExePath)
	}
}
