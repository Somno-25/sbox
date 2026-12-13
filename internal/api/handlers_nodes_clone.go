package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/sbox-panel/sbox-panel/internal/cert"
	"github.com/sbox-panel/sbox-panel/internal/cluster"
	"github.com/sbox-panel/sbox-panel/internal/model"
	"github.com/sbox-panel/sbox-panel/internal/store"
)

func inboundNeedsCertificate(proto string, settings map[string]any) bool {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "hysteria2", "tuic", "anytls", "trojan":
		return true
	case "vless":
		mode, _ := settings["tls_mode"].(string)
		return strings.EqualFold(strings.TrimSpace(mode), "tls")
	default:
		return false
	}
}

func (s *Server) ensureNodeSelfSignedCert(ctx context.Context, nodeID int64) (*int64, bool, error) {
	certs, err := s.store.ListCertificates(ctx, nodeID)
	if err != nil {
		return nil, false, err
	}
	if len(certs) > 0 {
		id := certs[0].ID
		return &id, false, nil
	}

	var ctrl cluster.NodeController
	if s.hub != nil {
		if c, ok := s.hub.Get(nodeID); ok && c.IsOnline() {
			ctrl = c
		}
	}

	domains := []string{"www.bing.com"}
	validDays := 3650
	rec := &model.Certificate{
		NodeID:    nodeID,
		Name:      "自动自签证书",
		Type:      "self_signed",
		Domains:   domains,
		AutoRenew: false,
	}
	if err := s.store.CreateCertificate(ctx, rec); err != nil {
		return nil, false, err
	}

	var bundle *cluster.CertFileBundle
	if ctrl != nil {
		bundle, err = ctrl.GenerateSelfSigned(ctx, rec.ID, domains, validDays)
	} else {
		bundle, err = generateOfflineSelfSignedCert(domains, validDays)
	}
	if err != nil {
		_ = s.store.DeleteCertificate(ctx, rec.ID)
		return nil, false, err
	}

	applyCertBundleToRecord(rec, bundle)
	if err := s.store.UpdateCertificate(ctx, rec); err != nil {
		_ = s.store.DeleteCertificate(ctx, rec.ID)
		return nil, false, err
	}

	id := rec.ID
	return &id, true, nil
}

func rotateClonedInboundSettings(proto string, settings map[string]any) error {
	switch strings.ToLower(strings.TrimSpace(proto)) {
	case "vless":
		mode, _ := settings["tls_mode"].(string)
		if mode == "" || strings.EqualFold(strings.TrimSpace(mode), "reality") {
			kp, err := cert.GenerateRealityKeypair()
			if err != nil {
				return fmt.Errorf("generate reality keypair: %w", err)
			}
			settings["reality_private_key"] = kp.PrivateKey
			settings["reality_public_key"] = kp.PublicKey
			settings["reality_short_ids"] = []string{kp.ShortID}
		}
	case "snell":
		settings["psk"] = generateAlphanumericPSK(31)
	case "shadowsocks":
		method, _ := settings["method"].(string)
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(method)), "2022-") {
			key, err := cert.GenerateSS2022Key(method)
			if err != nil {
				return fmt.Errorf("generate ss2022 key: %w", err)
			}
			settings["server_password"] = key
		}
	case "shadowtls":
		method, _ := settings["ss_method"].(string)
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(method)), "2022-") {
			key, err := cert.GenerateSS2022Key(method)
			if err != nil {
				return fmt.Errorf("generate shadowtls ss2022 key: %w", err)
			}
			settings["ss_server_password"] = key
		}
	}
	return nil
}

// handleCloneNodeInbounds clones all enabled inbounds from source_node_id onto target node {id},
// assigning fresh non-conflicting ports, rotating per-node cryptographic secrets, auto-provisioning
// a self-signed certificate when TLS is required, compiling & applying config, and triggering auto-sync.
func (s *Server) handleCloneNodeInbounds(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	targetNodeID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || targetNodeID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid target node id")
		return
	}

	var req struct {
		SourceNodeID int64 `json:"source_node_id"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.SourceNodeID <= 0 {
		writeError(w, http.StatusBadRequest, "source_node_id is required")
		return
	}
	if req.SourceNodeID == targetNodeID {
		writeError(w, http.StatusBadRequest, "源节点与目标节点不能相同")
		return
	}

	targetNode, err := s.store.GetNode(ctx, targetNodeID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "target node not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load target node")
		return
	}

	sourceNode, err := s.store.GetNode(ctx, req.SourceNodeID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "source node not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to load source node")
		return
	}

	srcAll, err := s.store.ListInbounds(ctx, req.SourceNodeID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list source node inbounds")
		return
	}
	var srcInbounds []model.Inbound
	for _, ib := range srcAll {
		if ib.Enabled {
			srcInbounds = append(srcInbounds, ib)
		}
	}
	if len(srcInbounds) == 0 {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("源节点 %s 没有已启用的入站协议可克隆", sourceNode.Name))
		return
	}

	existingTarget, err := s.store.ListInbounds(ctx, targetNodeID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list target node inbounds")
		return
	}
	usedPorts := make(map[int]bool, len(existingTarget))
	usedTags := make(map[string]bool, len(existingTarget))
	for _, ib := range existingTarget {
		usedPorts[ib.ListenPort] = true
		usedTags[ib.Tag] = true
	}

	// Pre-parse settings and check if any cloned inbound needs a TLS certificate.
	parsedSettings := make([]map[string]any, len(srcInbounds))
	needsTLS := false
	for i, src := range srcInbounds {
		cfg := map[string]any{}
		if len(src.Settings) > 0 {
			_ = json.Unmarshal(src.Settings, &cfg)
		}
		parsedSettings[i] = cfg
		if inboundNeedsCertificate(src.Protocol, cfg) {
			needsTLS = true
		}
	}

	var targetCertID *int64
	certCreated := false
	if needsTLS {
		targetCertID, certCreated, err = s.ensureNodeSelfSignedCert(ctx, targetNodeID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "为目标节点自动准备证书失败: "+err.Error())
			return
		}
	}

	created := make([]model.Inbound, 0, len(srcInbounds))
	var failedMsgs []string

	for i, src := range srcInbounds {
		cfg := parsedSettings[i]
		if err := rotateClonedInboundSettings(src.Protocol, cfg); err != nil {
			failedMsgs = append(failedMsgs, fmt.Sprintf("%s: %v", src.Name, err))
			continue
		}

		port := 0
		for attempt := 0; attempt < 64; attempt++ {
			candidatePort := randomHighPort()
			if !usedPorts[candidatePort] {
				port = candidatePort
				break
			}
		}
		if port == 0 {
			failedMsgs = append(failedMsgs, fmt.Sprintf("%s: 无法分配空闲端口", src.Name))
			continue
		}
		usedPorts[port] = true

		tag := fmt.Sprintf("%s-%d", src.Protocol, port)
		for suffix := 2; usedTags[tag]; suffix++ {
			tag = fmt.Sprintf("%s-%d-%d", src.Protocol, port, suffix)
		}
		usedTags[tag] = true

		settingsRaw, err := json.Marshal(cfg)
		if err != nil {
			failedMsgs = append(failedMsgs, fmt.Sprintf("%s: %v", src.Name, err))
			continue
		}

		var certID *int64
		if inboundNeedsCertificate(src.Protocol, cfg) {
			certID = targetCertID
		}

		memberIDs := append([]int64(nil), src.MemberIDs...)
		if memberIDs == nil {
			memberIDs = []int64{}
		}

		cand := &model.Inbound{
			NodeID:        targetNodeID,
			Name:          src.Name,
			Tag:           tag,
			Protocol:      src.Protocol,
			Enabled:       true,
			Listen:        src.Listen,
			ListenPort:    port,
			Settings:      settingsRaw,
			CertificateID: certID,
			MemberMode:    src.MemberMode,
			MemberIDs:     memberIDs,
			ExternalHost:  "",
			ExternalPort:  0,
			ExtraEntries:  []model.ExtraEntry{},
		}

		if err := s.validateInboundCandidate(ctx, *cand); err != nil {
			failedMsgs = append(failedMsgs, fmt.Sprintf("%s: %v", src.Name, err))
			continue
		}
		if err := s.store.CreateInbound(ctx, cand); err != nil {
			failedMsgs = append(failedMsgs, fmt.Sprintf("%s: %v", src.Name, err))
			continue
		}
		created = append(created, *cand)
	}

	if len(created) == 0 {
		msg := "克隆入站失败"
		if len(failedMsgs) > 0 {
			msg += ": " + strings.Join(failedMsgs, "; ")
		}
		writeError(w, http.StatusBadRequest, msg)
		return
	}

	applyWarning := ""
	if err := s.RecompileAndApplyNode(ctx, targetNodeID); err != nil {
		applyWarning = err.Error()
	}
	s.TriggerAutoSync()

	if s.telemetry != nil {
		s.telemetry.PublishLog("info", "panel", fmt.Sprintf("cloned %d inbounds from node %q to %q", len(created), sourceNode.Name, targetNode.Name))
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"cloned_count":        len(created),
		"inbounds":            created,
		"certificate_created": certCreated,
		"apply_warning":       applyWarning,
		"skipped":             failedMsgs,
	})
}
