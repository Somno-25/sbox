package api

import (
	"net/http"
)

func (s *Server) handleAutoTuneStatus(w http.ResponseWriter, r *http.Request) {
	nodeID := parseNodeIDQuery(r, 1, false)
	ctrl, _, ok := s.resolveOnlineController(w, r.Context(), nodeID)
	if !ok {
		return
	}

	// Fast path: return the already-cached AutoTune snapshot from Hub RuntimeState in 0ms
	// to avoid blocking UI node switches on a cross-WAN WebSocket RPC round-trip.
	if s.hub != nil {
		if rt, ok := s.hub.RuntimeState(nodeID); ok && rt.Online && rt.AutoTune != nil {
			writeJSON(w, http.StatusOK, *rt.AutoTune)
			return
		}
	}

	st, err := ctrl.AutoTuneStatus(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "获取节点自动调优状态失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleAutoTuneSetEnabled(w http.ResponseWriter, r *http.Request) {
	nodeID := parseNodeIDQuery(r, 1, false)
	ctrl, _, ok := s.resolveOnlineController(w, r.Context(), nodeID)
	if !ok {
		return
	}

	var req struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "无效的请求体: "+err.Error())
		return
	}

	st, err := ctrl.SetAutoTuneEnabled(r.Context(), req.Enabled)
	if err != nil {
		writeError(w, http.StatusBadGateway, "更新节点自动调优状态失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleAutoTuneRestore(w http.ResponseWriter, r *http.Request) {
	nodeID := parseNodeIDQuery(r, 1, false)
	ctrl, _, ok := s.resolveOnlineController(w, r.Context(), nodeID)
	if !ok {
		return
	}

	st, err := ctrl.RestoreAutoTuneBaseline(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, "恢复原始系统内核参数失败: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}
