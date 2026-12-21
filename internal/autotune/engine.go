package autotune

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultTuneInterval       = 60 * time.Second
	defaultTuneCooldown       = 5 * time.Minute
	defaultDegradeBlockWindow = 6 * time.Hour
	defaultPersistConfPath    = "/etc/sysctl.d/99-sbox-autotune.conf"
	maxRecentEvents           = 20

	memGuardTriggerPct   = 15.0
	memGuardRecoverPct   = 25.0
	smallPacketMaxBytes  = 450.0
	largePacketMinBytes  = 900.0
	throughputMinBps     = 512 * 1024 // 512 KiB/s
	activeMinPacketRate  = 5.0        // 5 pkt/s
	udpDropBoostDelta    = 10
	udpDropMinAvailPct   = 30.0
	rollbackWatchTicks   = 3
	rollbackMinOutSegs   = 200
	rollbackMinRetrans   = 5.0 // %
	rollbackMinDeltaPct  = 3.0 // %
	debounceRequiredHits = 2
	maxUDPBoostLevel     = 2
)

type persistedState struct {
	Enabled              bool              `json:"enabled"`
	State                State             `json:"state,omitempty"`
	StateReason          string            `json:"state_reason,omitempty"`
	DegradeRollbackCount int               `json:"degrade_rollback_count,omitempty"`
	UDPBoostLevel        int               `json:"udp_boost_level,omitempty"`
	RecentEvents         []AdjustmentEvent `json:"recent_events,omitempty"`
	UpdatedAt            time.Time         `json:"updated_at,omitempty"`
}

type baselineFile struct {
	SavedAt time.Time         `json:"saved_at"`
	Values  map[string]string `json:"values"`
}

type degradeWatch struct {
	active         bool
	ticksLeft      int
	prevState      State
	targetState    State
	preRetransRate float64
}

// Engine runs zero-touch autonomous Linux network stack tuning with hysteresis,
// memory safety ceilings, and automatic degradation rollback.
type Engine struct {
	dataDir            string
	interval           time.Duration
	cooldown           time.Duration
	degradeBlockWindow time.Duration
	persistConfPath    string
	backend            Backend
	onLog              func(level, msg string)
	nowFn              func() time.Time

	mu                   sync.Mutex
	started              bool
	cancel               context.CancelFunc
	done                 chan struct{}
	enabled              bool
	capability           Capability
	capabilityReason     string
	state                State
	stateReason          string
	memoryTier           MemoryTier
	hasUDPWorkload       bool
	writableSysctl       bool
	baselineSaved        bool
	persistedConfPath    string
	degradeRollbackCount int
	udpBoostLevel        int
	cooldownUntil        time.Time
	blockedUntil         map[State]time.Time
	pendingCandidate     State
	pendingHits          int
	watch                degradeWatch
	lastApplied          map[string]string

	hasPrevCounters bool
	prevCounters    RawNetCounters
	prevSampleTime  time.Time

	current      SysctlSnapshot
	metrics      Metrics
	recentEvents []AdjustmentEvent
	updatedAt    time.Time
}

// NewEngine creates an autonomous tuning engine. Call Start(ctx) to begin background operation.
func NewEngine(opts Options) *Engine {
	interval := opts.Interval
	if interval <= 0 {
		interval = defaultTuneInterval
	}
	cooldown := opts.Cooldown
	if cooldown <= 0 {
		cooldown = defaultTuneCooldown
	}
	blockWin := opts.DegradeBlockWindow
	if blockWin <= 0 {
		blockWin = defaultDegradeBlockWindow
	}
	persistPath := opts.PersistConfPath
	if persistPath == "" && opts.Backend == nil {
		persistPath = defaultPersistConfPath
	}
	backend := opts.Backend
	if backend == nil {
		backend = NewProcFSBackend()
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	e := &Engine{
		dataDir:            strings.TrimSpace(opts.DataDir),
		interval:           interval,
		cooldown:           cooldown,
		degradeBlockWindow: blockWin,
		persistConfPath:    persistPath,
		backend:            backend,
		onLog:              opts.OnLog,
		nowFn:              nowFn,
		enabled:            true, // Zero-touch: enabled automatically out of the box
		capability:         CapabilityReadOnly,
		state:              StateBalanced,
		memoryTier:         MemoryTier1G,
		blockedUntil:       make(map[State]time.Time),
		lastApplied:        make(map[string]string),
		recentEvents:       make([]AdjustmentEvent, 0, maxRecentEvents),
	}

	e.loadPersistedEnabled()
	e.baselineSaved = e.hasBaselineFile()
	e.hasUDPWorkload = detectUDPWorkloadFromDataDir(e.dataDir)
	return e
}

// Start runs immediate bootstrap inspection & tuning, then launches the closed-loop worker.
func (e *Engine) Start(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}

	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return
	}
	runCtx, cancel := context.WithCancel(ctx)
	e.cancel = cancel
	e.done = make(chan struct{})
	e.started = true
	e.mu.Unlock()

	e.Bootstrap()

	go func() {
		defer close(e.done)
		ticker := time.NewTicker(e.interval)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				e.Step()
			}
		}
	}()
}

// Stop halts the background closed-loop goroutine cleanly.
func (e *Engine) Stop() {
	e.mu.Lock()
	if !e.started {
		e.mu.Unlock()
		return
	}
	cancel := e.cancel
	done := e.done
	e.started = false
	e.cancel = nil
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// Bootstrap probes node capability, captures initial baseline, and applies the optimal
// memory-aware balanced baseline immediately (zero manual intervention).
func (e *Engine) Bootstrap() {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.nowFn()
	e.updatedAt = now

	if !e.backend.IsLinux() {
		e.capability = CapabilityUnsupported
		e.capabilityReason = "仅 Linux 节点支持内核网络栈自动调优"
		e.writableSysctl = false
		e.state = StateReadOnly
		e.stateReason = e.capabilityReason
		return
	}

	writable, reason := e.backend.ProbeWritable()
	e.writableSysctl = writable
	if writable {
		e.capability = CapabilityFull
		e.capabilityReason = ""
	} else {
		e.capability = CapabilityReadOnly
		e.capabilityReason = fmt.Sprintf("/proc/sys/net 只读（%s），自动降级为只读观测模式", reason)
	}

	e.refreshSnapshotLocked(now)
	e.sampleCountersLocked(now)
	e.memoryTier = classifyMemoryTier(e.metrics.MemTotalBytes)

	if !e.writableSysctl {
		e.state = StateReadOnly
		e.stateReason = e.capabilityReason
		e.logf("info", "autotune started in read-only observation mode: %s", reason)
		return
	}

	if !e.enabled {
		e.state = StatePaused
		e.stateReason = "自动调优已暂停"
		return
	}

	// Capture original sysctl values once before the first automated write.
	if err := e.ensureBaselineLocked(now); err != nil {
		e.logf("warn", "autotune failed to save baseline snapshot: %v", err)
	}

	targetState := StateBalanced
	reasonText := fmt.Sprintf("启动自动基线调优（内存档位 %s，UDP 协议=%v）", e.memoryTier, e.hasUDPWorkload)
	if e.metrics.MemTotalBytes > 0 && e.metrics.MemAvailablePct < memGuardTriggerPct {
		targetState = StateMemGuard
		reasonText = fmt.Sprintf("启动检测到可用内存偏低 (%.1f%%)，直接进入内存保护档", e.metrics.MemAvailablePct)
	}

	profile := e.buildProfileLocked(targetState)
	changes, applyErr := e.applyProfileLocked(profile)
	e.state = targetState
	e.stateReason = reasonText
	e.refreshSnapshotLocked(now)

	if applyErr != nil {
		e.logf("warn", "autotune bootstrap partial apply: %v", applyErr)
	}
	if len(changes) > 0 {
		e.recordEventLocked(AdjustmentEvent{
			Timestamp: now,
			FromState: StateBalanced,
			ToState:   targetState,
			Reason:    reasonText,
			Changes:   changes,
		})
		e.persistCurrentLocked()
		e.logf("info", "autotune bootstrap applied %d sysctl parameters (state=%s, tier=%s, cc=%s, qdisc=%s)",
			len(changes), targetState, e.memoryTier, e.current.CongestionControl, e.current.DefaultQdisc)
	} else {
		if len(e.recentEvents) == 0 {
			e.recordEventLocked(AdjustmentEvent{
				Timestamp: now,
				FromState: targetState,
				ToState:   targetState,
				Reason:    fmt.Sprintf("已验证最优内核基线生效中（%s / %s，内存档位 %s）", e.current.CongestionControl, e.current.DefaultQdisc, e.memoryTier),
			})
		} else {
			e.savePersistedEnabledLocked()
		}
		e.logf("info", "autotune bootstrap verified optimal baseline (tier=%s, cc=%s, qdisc=%s)",
			e.memoryTier, e.current.CongestionControl, e.current.DefaultQdisc)
	}
}

// Step executes one closed-loop sample + decision cycle. Exported for deterministic unit tests.
func (e *Engine) Step() {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.nowFn()
	e.updatedAt = now

	if e.capability == CapabilityUnsupported {
		return
	}

	e.sampleCountersLocked(now)
	e.refreshSnapshotLocked(now)
	e.memoryTier = classifyMemoryTier(e.metrics.MemTotalBytes)

	if !e.writableSysctl {
		e.state = StateReadOnly
		return
	}
	if !e.enabled {
		e.state = StatePaused
		return
	}

	// 1. Highest priority: Memory safety guard (immediate, no cooldown).
	if e.metrics.MemTotalBytes > 0 && e.metrics.MemAvailablePct < memGuardTriggerPct {
		if e.state != StateMemGuard {
			e.transitionLocked(now, StateMemGuard, fmt.Sprintf("可用内存降至 %.1f%% (< %.0f%%)，自动收缩 socket 缓冲防 OOM", e.metrics.MemAvailablePct, memGuardTriggerPct), false)
			e.watch.active = false
			e.pendingHits = 0
		}
		return
	}
	if e.state == StateMemGuard {
		if e.metrics.MemAvailablePct >= memGuardRecoverPct {
			e.transitionLocked(now, StateBalanced, fmt.Sprintf("可用内存恢复至 %.1f%% (≥ %.0f%%)，退出内存保护恢复均衡档", e.metrics.MemAvailablePct, memGuardRecoverPct), false)
		}
		return
	}

	// 2. Degradation auto-rollback watch after recent state transitions.
	if e.watch.active {
		if e.metrics.TCPOutSegsDelta >= rollbackMinOutSegs &&
			e.metrics.TCPRetransRate >= rollbackMinRetrans &&
			(e.metrics.TCPRetransRate-e.watch.preRetransRate) >= rollbackMinDeltaPct {
			badState := e.watch.targetState
			revertState := e.watch.prevState
			if revertState == "" || revertState == StatePaused || revertState == StateReadOnly {
				revertState = StateBalanced
			}
			e.watch.active = false
			e.degradeRollbackCount++
			e.blockedUntil[badState] = now.Add(e.degradeBlockWindow)
			reason := fmt.Sprintf("切换至 %s 后 TCP 重传率升至 %.2f%%（切换前 %.2f%%），自动回滚至 %s 并冷却 %s",
				badState, e.metrics.TCPRetransRate, e.watch.preRetransRate, revertState, e.degradeBlockWindow)
			e.transitionLocked(now, revertState, reason, true)
			e.cooldownUntil = now.Add(e.cooldown)
			return
		}
		e.watch.ticksLeft--
		if e.watch.ticksLeft <= 0 {
			e.watch.active = false
		}
	}

	// 3. Baseline self-healing: recover if BBR or qdisc was externally tampered.
	e.healCoreBaselineLocked(now)

	// 4. UDP receive-buffer drop self-healing (e.g. Hysteria2 / TUIC burst drops).
	if e.metrics.UDPRcvbufErrorsDelta >= udpDropBoostDelta &&
		(e.metrics.MemTotalBytes == 0 || e.metrics.MemAvailablePct >= udpDropMinAvailPct) &&
		e.udpBoostLevel < maxUDPBoostLevel &&
		!e.isStateBlockedLocked(StateUDPBoost, now) &&
		!now.Before(e.cooldownUntil) {
		e.udpBoostLevel++
		reason := fmt.Sprintf("检测到 UDP 接收缓冲丢包 +%d，自动阶梯扩容 UDP/socket 缓冲（等级 %d/%d）",
			e.metrics.UDPRcvbufErrorsDelta, e.udpBoostLevel, maxUDPBoostLevel)
		prevRetrans := e.metrics.TCPRetransRate
		prevState := e.state
		e.transitionLocked(now, StateUDPBoost, reason, false)
		e.armWatchLocked(prevState, StateUDPBoost, prevRetrans)
		e.cooldownUntil = now.Add(e.cooldown)
		e.pendingHits = 0
		return
	}

	// 5. Packet-size & throughput adaptive state machine (with cooldown + 2-tick debounce).
	if now.Before(e.cooldownUntil) {
		return
	}
	if e.metrics.PacketRate < activeMinPacketRate {
		e.pendingHits = 0
		e.pendingCandidate = ""
		return
	}

	candidate := StateBalanced
	candidateReason := ""
	switch {
	case e.metrics.AvgPacketBytes > 0 && e.metrics.AvgPacketBytes < smallPacketMaxBytes:
		candidate = StateLowLatency
		candidateReason = fmt.Sprintf("检测到小包交互流量（均包长 %.0f B，速率 %.0f pkt/s），收紧 tcp_notsent_lowat 降低延迟抖动",
			e.metrics.AvgPacketBytes, e.metrics.PacketRate)
	case e.metrics.AvgPacketBytes > largePacketMinBytes &&
		e.metrics.ThroughputBps >= throughputMinBps &&
		(e.metrics.MemTotalBytes == 0 || e.metrics.MemAvailablePct >= memGuardRecoverPct):
		candidate = StateThroughput
		candidateReason = fmt.Sprintf("检测到大包高吞吐流量（均包长 %.0f B，速率 %.1f MiB/s），放宽发送缓冲释放长肥管道吞吐",
			e.metrics.AvgPacketBytes, e.metrics.ThroughputBps/(1024*1024))
	default:
		candidate = StateBalanced
		candidateReason = fmt.Sprintf("流量回归混合特征（均包长 %.0f B），切换回均衡自动调优档", e.metrics.AvgPacketBytes)
	}

	if candidate == e.state {
		e.pendingHits = 0
		e.pendingCandidate = ""
		return
	}
	// Avoid oscillating out of UDPBoost back to Balanced immediately unless small/large packet shift occurs.
	if e.state == StateUDPBoost && candidate == StateBalanced {
		e.pendingHits = 0
		e.pendingCandidate = ""
		return
	}
	if e.isStateBlockedLocked(candidate, now) {
		e.pendingHits = 0
		e.pendingCandidate = ""
		return
	}

	if e.pendingCandidate == candidate {
		e.pendingHits++
	} else {
		e.pendingCandidate = candidate
		e.pendingHits = 1
	}
	if e.pendingHits < debounceRequiredHits {
		return
	}

	prevState := e.state
	prevRetrans := e.metrics.TCPRetransRate
	e.pendingHits = 0
	e.pendingCandidate = ""
	e.transitionLocked(now, candidate, candidateReason, false)
	e.armWatchLocked(prevState, candidate, prevRetrans)
	e.cooldownUntil = now.Add(e.cooldown)
}

// NotifyConfigChanged re-evaluates whether sing-box runs UDP-heavy protocols (Hysteria2/TUIC/WireGuard)
// and immediately upgrades socket buffers if needed.
func (e *Engine) NotifyConfigChanged(cfgJSON []byte) {
	hasUDP := detectUDPWorkloadFromConfig(cfgJSON)

	e.mu.Lock()
	defer e.mu.Unlock()

	if hasUDP == e.hasUDPWorkload {
		return
	}
	e.hasUDPWorkload = hasUDP
	if !e.writableSysctl || !e.enabled || e.state == StateMemGuard {
		return
	}

	now := e.nowFn()
	profile := e.buildProfileLocked(e.state)
	changes, _ := e.applyProfileLocked(profile)
	e.refreshSnapshotLocked(now)
	if len(changes) > 0 {
		reason := "检测到节点配置变更，自动重新对齐 TCP/UDP 缓冲区"
		if hasUDP {
			reason = "检测到节点启用 UDP/QUIC 协议（Hysteria2/TUIC/WireGuard），自动提高 UDP 缓冲区下限"
		}
		e.recordEventLocked(AdjustmentEvent{
			Timestamp: now,
			FromState: e.state,
			ToState:   e.state,
			Reason:    reason,
			Changes:   changes,
		})
		e.persistCurrentLocked()
		e.logf("info", "autotune updated buffers after config change (has_udp=%v, changes=%d)", hasUDP, len(changes))
	}
}

// SetEnabled toggles autonomous tuning on or off and persists the preference.
func (e *Engine) SetEnabled(enabled bool) Status {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.nowFn()
	e.enabled = enabled
	e.savePersistedEnabledLocked()

	if !e.writableSysctl {
		e.state = StateReadOnly
		return e.statusLocked()
	}

	if !enabled {
		prev := e.state
		e.state = StatePaused
		e.stateReason = "用户已暂停自动调优（保持当前内核参数）"
		e.watch.active = false
		e.pendingHits = 0
		if prev != StatePaused {
			e.recordEventLocked(AdjustmentEvent{
				Timestamp: now,
				FromState: prev,
				ToState:   StatePaused,
				Reason:    e.stateReason,
			})
		}
		e.updatedAt = now
		return e.statusLocked()
	}

	// Resuming: ensure baseline saved and apply balanced profile immediately.
	_ = e.ensureBaselineLocked(now)
	e.transitionLocked(now, StateBalanced, "恢复全自动网络调优，重新应用安全基线", false)
	e.updatedAt = now
	return e.statusLocked()
}

// RestoreBaseline restores the original pre-tuning sysctl values saved before first write,
// removes the persisted /etc/sysctl.d file, and pauses auto-tuning so values remain restored.
func (e *Engine) RestoreBaseline() (Status, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if !e.writableSysctl {
		return e.statusLocked(), errors.New("当前节点 /proc/sys/net 为只读模式，无法写回系统原始参数")
	}

	bf, err := e.loadBaselineLocked()
	if err != nil {
		return e.statusLocked(), fmt.Errorf("未找到原始系统参数快照: %w", err)
	}

	now := e.nowFn()
	changes := make(map[string]string)
	var firstErr error
	for _, k := range managedSysctlKeys {
		origVal, ok := bf.Values[k]
		if !ok || strings.TrimSpace(origVal) == "" {
			continue
		}
		if err := e.backend.WriteSysctl(k, origVal); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		changes[k] = origVal
	}

	if e.persistConfPath != "" {
		_ = e.backend.RemovePersistConf(e.persistConfPath)
		e.persistedConfPath = ""
	}

	prev := e.state
	e.enabled = false
	e.savePersistedEnabledLocked()
	e.state = StatePaused
	e.stateReason = "已恢复原始系统内核参数并暂停自动调优"
	e.watch.active = false
	e.pendingHits = 0
	e.udpBoostLevel = 0
	e.refreshSnapshotLocked(now)
	e.recordEventLocked(AdjustmentEvent{
		Timestamp: now,
		FromState: prev,
		ToState:   StatePaused,
		Reason:    e.stateReason,
		Changes:   changes,
		Rollback:  true,
	})
	e.updatedAt = now
	e.logf("info", "autotune restored %d baseline sysctl parameters", len(changes))
	return e.statusLocked(), firstErr
}

// Status returns a deep-copied, thread-safe snapshot of the current autotune state.
func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.statusLocked()
}

func (e *Engine) statusLocked() Status {
	eventsCopy := make([]AdjustmentEvent, len(e.recentEvents))
	for i, ev := range e.recentEvents {
		cp := ev
		if len(ev.Changes) > 0 {
			cp.Changes = make(map[string]string, len(ev.Changes))
			for k, v := range ev.Changes {
				cp.Changes[k] = v
			}
		}
		eventsCopy[i] = cp
	}
	availCopy := append([]string(nil), e.current.AvailableCongestion...)
	snap := e.current
	snap.AvailableCongestion = availCopy

	var cooldownPtr *time.Time
	if !e.cooldownUntil.IsZero() && e.cooldownUntil.After(e.nowFn()) {
		t := e.cooldownUntil
		cooldownPtr = &t
	}

	return Status{
		Enabled:              e.enabled,
		Capability:           e.capability,
		CapabilityReason:     e.capabilityReason,
		State:                e.state,
		StateReason:          e.stateReason,
		MemoryTier:           e.memoryTier,
		HasUDPWorkload:       e.hasUDPWorkload,
		WritableSysctl:       e.writableSysctl,
		BaselineSaved:        e.baselineSaved,
		PersistedConfPath:    e.persistedConfPath,
		DegradeRollbackCount: e.degradeRollbackCount,
		CooldownUntil:        cooldownPtr,
		Current:              snap,
		Metrics:              e.metrics,
		RecentEvents:         eventsCopy,
		UpdatedAt:            e.updatedAt,
	}
}

func (e *Engine) transitionLocked(now time.Time, target State, reason string, isRollback bool) {
	prev := e.state
	profile := e.buildProfileLocked(target)
	changes, applyErr := e.applyProfileLocked(profile)
	e.state = target
	e.stateReason = reason
	e.refreshSnapshotLocked(now)
	e.recordEventLocked(AdjustmentEvent{
		Timestamp: now,
		FromState: prev,
		ToState:   target,
		Reason:    reason,
		Changes:   changes,
		Rollback:  isRollback,
	})
	if len(changes) > 0 {
		e.persistCurrentLocked()
	}
	if applyErr != nil {
		e.logf("warn", "autotune transition %s -> %s partial apply: %v", prev, target, applyErr)
	} else {
		e.logf("info", "autotune transition %s -> %s (%s)", prev, target, reason)
	}
}

func (e *Engine) armWatchLocked(prevState, targetState State, preRetransRate float64) {
	if targetState == StateBalanced || targetState == StateMemGuard {
		e.watch.active = false
		return
	}
	e.watch = degradeWatch{
		active:         true,
		ticksLeft:      rollbackWatchTicks,
		prevState:      prevState,
		targetState:    targetState,
		preRetransRate: preRetransRate,
	}
}

func (e *Engine) isStateBlockedLocked(st State, now time.Time) bool {
	until, ok := e.blockedUntil[st]
	if !ok {
		return false
	}
	if !now.Before(until) {
		delete(e.blockedUntil, st)
		return false
	}
	return true
}

func (e *Engine) healCoreBaselineLocked(now time.Time) {
	wantCC := pickBestCongestion(e.current.AvailableCongestion)
	changes := make(map[string]string)

	if wantCC != "" && e.current.CongestionControl != "" && e.current.CongestionControl != wantCC {
		if err := e.backend.WriteSysctl(keyTCPCongestionControl, wantCC); err == nil {
			changes[keyTCPCongestionControl] = wantCC
		}
	}
	if strings.HasPrefix(wantCC, "bbr") && e.current.DefaultQdisc != "fq" && e.current.DefaultQdisc != "cake" {
		if err := e.backend.WriteSysctl(keyDefaultQdisc, "fq"); err == nil {
			changes[keyDefaultQdisc] = "fq"
		}
	}
	if len(changes) > 0 {
		e.refreshSnapshotLocked(now)
		e.recordEventLocked(AdjustmentEvent{
			Timestamp: now,
			FromState: e.state,
			ToState:   e.state,
			Reason:    "检测到拥塞控制/队列调度偏离最优基线，已自动自愈恢复",
			Changes:   changes,
		})
		e.persistCurrentLocked()
		e.logf("info", "autotune healed baseline congestion/qdisc: %v", changes)
	}
}

// buildProfileLocked computes the safe, memory-bounded sysctl target map for the desired state.
func (e *Engine) buildProfileLocked(st State) map[string]string {
	type tierLimits struct {
		baseBuf    int64
		highBuf    int64
		udpFloor   int64
		udpCeiling int64
		defBuf     int64
		somaxconn  int64
		backlog    int64
	}

	var lim tierLimits
	switch e.memoryTier {
	case MemoryTier512M:
		lim = tierLimits{
			baseBuf:    4 << 20,  // 4 MiB
			highBuf:    8 << 20,  // 8 MiB
			udpFloor:   8 << 20,  // 8 MiB
			udpCeiling: 12 << 20, // 12 MiB
			defBuf:     262144,   // 256 KiB
			somaxconn:  4096,
			backlog:    4096,
		}
	case MemoryTier1G:
		lim = tierLimits{
			baseBuf:    8 << 20,  // 8 MiB
			highBuf:    16 << 20, // 16 MiB
			udpFloor:   12 << 20, // 12 MiB
			udpCeiling: 16 << 20, // 16 MiB
			defBuf:     524288,   // 512 KiB
			somaxconn:  8192,
			backlog:    8192,
		}
	case MemoryTier2G:
		lim = tierLimits{
			baseBuf:    16 << 20, // 16 MiB
			highBuf:    24 << 20, // 24 MiB
			udpFloor:   16 << 20, // 16 MiB
			udpCeiling: 32 << 20, // 32 MiB
			defBuf:     524288,   // 512 KiB
			somaxconn:  16384,
			backlog:    16384,
		}
	default: // 4g+
		lim = tierLimits{
			baseBuf:    16 << 20, // 16 MiB
			highBuf:    32 << 20, // 32 MiB
			udpFloor:   16 << 20, // 16 MiB
			udpCeiling: 32 << 20, // 32 MiB
			defBuf:     1048576,  // 1 MiB
			somaxconn:  32768,
			backlog:    32768,
		}
	}

	rmemMax := lim.baseBuf
	wmemMax := lim.baseBuf
	tcpBufMax := lim.baseBuf
	notsentLowat := int64(32768) // 32 KiB balanced default
	rmemDef := lim.defBuf
	wmemDef := lim.defBuf

	if e.hasUDPWorkload {
		if rmemMax < lim.udpFloor {
			rmemMax = lim.udpFloor
		}
		if wmemMax < lim.udpFloor {
			wmemMax = lim.udpFloor
		}
	}

	switch st {
	case StateLowLatency:
		notsentLowat = 16384 // 16 KiB: minimize kernel transmit queue bufferbloat for small packets
	case StateThroughput:
		rmemMax = maxInt64(rmemMax, lim.highBuf)
		wmemMax = maxInt64(wmemMax, lim.highBuf)
		tcpBufMax = lim.highBuf
		notsentLowat = 131072 // 128 KiB: keep high-BDP pipeline fed for large packets
	case StateUDPBoost:
		boosted := lim.udpFloor + int64(e.udpBoostLevel)*(4<<20)
		if boosted > lim.udpCeiling {
			boosted = lim.udpCeiling
		}
		rmemMax = maxInt64(rmemMax, boosted)
		wmemMax = maxInt64(wmemMax, boosted)
		rmemDef = maxInt64(rmemDef, 1048576)
		wmemDef = maxInt64(wmemDef, 1048576)
		notsentLowat = 32768
	case StateMemGuard:
		// Emergency contraction to protect sing-box from OOM killer.
		rmemMax = 4 << 20
		wmemMax = 4 << 20
		tcpBufMax = 4 << 20
		rmemDef = 131072
		wmemDef = 131072
		notsentLowat = 16384
	}

	prof := map[string]string{
		keyRmemMax:               strconv.FormatInt(rmemMax, 10),
		keyWmemMax:               strconv.FormatInt(wmemMax, 10),
		keyRmemDefault:           strconv.FormatInt(rmemDef, 10),
		keyWmemDefault:           strconv.FormatInt(wmemDef, 10),
		keyTCPRmem:               fmt.Sprintf("4096 131072 %d", tcpBufMax),
		keyTCPWmem:               fmt.Sprintf("4096 65536 %d", tcpBufMax),
		keyTCPNotsentLowat:       strconv.FormatInt(notsentLowat, 10),
		keyTCPSlowStartAfterIdle: "0",
		keyTCPMTUProbing:         "1", // PLPMTUD prevents blackhole stalls on PPPoE/4G/5G/IPv6 paths
		keyTCPFastOpen:           "3", // Passive server-side support without forcing client TFO
		keyTCPTWReuse:            "1",
		keySomaxconn:             strconv.FormatInt(lim.somaxconn, 10),
		keyNetdevMaxBacklog:      strconv.FormatInt(lim.backlog, 10),
	}

	if cc := pickBestCongestion(e.current.AvailableCongestion); cc != "" {
		prof[keyTCPCongestionControl] = cc
		if strings.HasPrefix(cc, "bbr") {
			prof[keyDefaultQdisc] = "fq"
		}
	}

	return prof
}

func (e *Engine) applyProfileLocked(profile map[string]string) (map[string]string, error) {
	changes := make(map[string]string)
	var firstErr error

	// Apply default_qdisc BEFORE tcp_congestion_control so BBR immediately gets fq pacing.
	order := []string{
		keyDefaultQdisc,
		keyTCPCongestionControl,
		keyRmemMax,
		keyWmemMax,
		keyRmemDefault,
		keyWmemDefault,
		keyTCPRmem,
		keyTCPWmem,
		keyTCPNotsentLowat,
		keyTCPSlowStartAfterIdle,
		keyTCPMTUProbing,
		keyTCPFastOpen,
		keyTCPTWReuse,
		keySomaxconn,
		keyNetdevMaxBacklog,
	}

	for _, k := range order {
		want, ok := profile[k]
		if !ok {
			continue
		}
		cur, err := e.backend.ReadSysctl(k)
		if err == nil && normalizeSysctlVal(cur) == normalizeSysctlVal(want) {
			e.lastApplied[k] = want
			continue
		}
		if err := e.backend.WriteSysctl(k, want); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s=%s: %w", k, want, err)
			}
			continue
		}
		changes[k] = want
		e.lastApplied[k] = want
	}
	return changes, firstErr
}

func (e *Engine) refreshSnapshotLocked(now time.Time) {
	readInt := func(k string) int64 {
		v, err := e.backend.ReadSysctl(k)
		if err != nil {
			return 0
		}
		n, _ := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return n
	}
	readStr := func(k string) string {
		v, err := e.backend.ReadSysctl(k)
		if err != nil {
			return ""
		}
		return strings.Join(strings.Fields(v), " ")
	}

	availRaw := readStr(keyTCPAvailCongestion)
	var avail []string
	if availRaw != "" {
		avail = strings.Fields(availRaw)
	}

	e.current = SysctlSnapshot{
		CongestionControl:     readStr(keyTCPCongestionControl),
		AvailableCongestion:   avail,
		DefaultQdisc:          readStr(keyDefaultQdisc),
		RmemMax:               readInt(keyRmemMax),
		WmemMax:               readInt(keyWmemMax),
		RmemDefault:           readInt(keyRmemDefault),
		WmemDefault:           readInt(keyWmemDefault),
		TCPRmem:               readStr(keyTCPRmem),
		TCPWmem:               readStr(keyTCPWmem),
		TCPNotsentLowat:       readInt(keyTCPNotsentLowat),
		TCPSlowStartAfterIdle: readInt(keyTCPSlowStartAfterIdle),
		TCPMTUProbing:         readInt(keyTCPMTUProbing),
		TCPFastOpen:           readInt(keyTCPFastOpen),
		TCPTWReuse:            readInt(keyTCPTWReuse),
		Somaxconn:             readInt(keySomaxconn),
		NetdevMaxBacklog:      readInt(keyNetdevMaxBacklog),
		TCPECN:                readInt(keyTCPECN),
	}
	e.updatedAt = now
}

func (e *Engine) sampleCountersLocked(now time.Time) {
	c, err := e.backend.ReadCounters()
	if err != nil {
		return
	}

	m := Metrics{
		MemTotalBytes:     c.MemTotalBytes,
		MemAvailableBytes: c.MemAvailBytes,
		SampledAt:         now,
	}
	if c.MemTotalBytes > 0 {
		m.MemAvailablePct = float64(c.MemAvailBytes) * 100.0 / float64(c.MemTotalBytes)
	}

	if e.hasPrevCounters {
		dt := now.Sub(e.prevSampleTime).Seconds()
		if dt <= 0 {
			dt = e.interval.Seconds()
		}
		if dt <= 0 {
			dt = 1
		}

		dBytes := safeDelta(c.TotalBytes, e.prevCounters.TotalBytes)
		dPkts := safeDelta(c.TotalPackets, e.prevCounters.TotalPackets)
		dOutSegs := safeDelta(c.TCPOutSegs, e.prevCounters.TCPOutSegs)
		dRetrans := safeDelta(c.TCPRetransSegs, e.prevCounters.TCPRetransSegs)
		dUDPErrs := safeDelta(c.UDPRcvbufErrors, e.prevCounters.UDPRcvbufErrors)

		m.ThroughputBps = float64(dBytes) / dt
		m.PacketRate = float64(dPkts) / dt
		if dPkts > 0 {
			m.AvgPacketBytes = float64(dBytes) / float64(dPkts)
		}
		m.TCPOutSegsDelta = dOutSegs
		if dOutSegs > 0 {
			m.TCPRetransRate = float64(dRetrans) * 100.0 / float64(dOutSegs)
			if m.TCPRetransRate > 100 {
				m.TCPRetransRate = 100
			}
		}
		m.UDPRcvbufErrorsDelta = dUDPErrs
	}

	e.prevCounters = c
	e.prevSampleTime = now
	e.hasPrevCounters = true
	e.metrics = m
}

func (e *Engine) baselinePath() string {
	if e.dataDir == "" {
		return ""
	}
	return filepath.Join(e.dataDir, "autotune-baseline.json")
}

func (e *Engine) statePath() string {
	if e.dataDir == "" {
		return ""
	}
	return filepath.Join(e.dataDir, "autotune-state.json")
}

func (e *Engine) hasBaselineFile() bool {
	p := e.baselinePath()
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func (e *Engine) ensureBaselineLocked(now time.Time) error {
	p := e.baselinePath()
	if p == "" {
		return nil
	}
	if e.hasBaselineFile() {
		e.baselineSaved = true
		return nil
	}
	vals := make(map[string]string, len(managedSysctlKeys))
	for _, k := range managedSysctlKeys {
		if v, err := e.backend.ReadSysctl(k); err == nil && strings.TrimSpace(v) != "" {
			vals[k] = normalizeSysctlVal(v)
		}
	}
	if len(vals) == 0 {
		return nil
	}
	bf := baselineFile{
		SavedAt: now,
		Values:  vals,
	}
	raw, err := json.MarshalIndent(bf, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	e.baselineSaved = true
	return nil
}

func (e *Engine) loadBaselineLocked() (*baselineFile, error) {
	p := e.baselinePath()
	if p == "" {
		return nil, errors.New("data directory not configured")
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var bf baselineFile
	if err := json.Unmarshal(raw, &bf); err != nil {
		return nil, err
	}
	if len(bf.Values) == 0 {
		return nil, errors.New("baseline snapshot is empty")
	}
	return &bf, nil
}

func (e *Engine) loadPersistedEnabled() {
	p := e.statePath()
	if p == "" {
		return
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var ps persistedState
	if err := json.Unmarshal(raw, &ps); err == nil {
		e.enabled = ps.Enabled
		if ps.State != "" {
			e.state = ps.State
		}
		if ps.StateReason != "" {
			e.stateReason = ps.StateReason
		}
		if ps.DegradeRollbackCount > 0 {
			e.degradeRollbackCount = ps.DegradeRollbackCount
		}
		if ps.UDPBoostLevel > 0 {
			e.udpBoostLevel = ps.UDPBoostLevel
		}
		if len(ps.RecentEvents) > 0 {
			events := ps.RecentEvents
			if len(events) > maxRecentEvents {
				events = events[len(events)-maxRecentEvents:]
			}
			e.recentEvents = append(e.recentEvents[:0], events...)
		}
		if !ps.UpdatedAt.IsZero() {
			e.updatedAt = ps.UpdatedAt
		}
	}
}

func (e *Engine) savePersistedEnabledLocked() {
	p := e.statePath()
	if p == "" {
		return
	}
	eventsCopy := make([]AdjustmentEvent, len(e.recentEvents))
	copy(eventsCopy, e.recentEvents)
	ps := persistedState{
		Enabled:              e.enabled,
		State:                e.state,
		StateReason:          e.stateReason,
		DegradeRollbackCount: e.degradeRollbackCount,
		UDPBoostLevel:        e.udpBoostLevel,
		RecentEvents:         eventsCopy,
		UpdatedAt:            e.updatedAt,
	}
	raw, err := json.MarshalIndent(ps, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err == nil {
		_ = os.Rename(tmp, p)
	}
}

func (e *Engine) persistCurrentLocked() {
	if e.persistConfPath == "" || len(e.lastApplied) == 0 {
		return
	}
	if err := e.backend.WritePersistConf(e.persistConfPath, e.lastApplied); err == nil {
		e.persistedConfPath = e.persistConfPath
	}
}

func (e *Engine) recordEventLocked(ev AdjustmentEvent) {
	if len(e.recentEvents) >= maxRecentEvents {
		copy(e.recentEvents, e.recentEvents[1:])
		e.recentEvents[len(e.recentEvents)-1] = ev
	} else {
		e.recentEvents = append(e.recentEvents, ev)
	}
	e.savePersistedEnabledLocked()
}

func (e *Engine) logf(level, format string, args ...any) {
	if e.onLog != nil {
		e.onLog(level, fmt.Sprintf(format, args...))
	}
}

func classifyMemoryTier(totalBytes uint64) MemoryTier {
	if totalBytes == 0 {
		return MemoryTier1G
	}
	const MiB = 1024 * 1024
	switch {
	case totalBytes <= 768*MiB:
		return MemoryTier512M
	case totalBytes <= 1536*MiB:
		return MemoryTier1G
	case totalBytes <= 3072*MiB:
		return MemoryTier2G
	default:
		return MemoryTier4G
	}
}

func pickBestCongestion(available []string) string {
	availSet := make(map[string]struct{}, len(available))
	for _, a := range available {
		availSet[strings.TrimSpace(a)] = struct{}{}
	}
	for _, pref := range []string{"bbr3", "bbr2", "bbr", "cubic"} {
		if _, ok := availSet[pref]; ok {
			return pref
		}
	}
	return ""
}

func normalizeSysctlVal(v string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(v)), " ")
}

func safeDelta(cur, prev uint64) uint64 {
	if cur >= prev {
		return cur - prev
	}
	return 0
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
