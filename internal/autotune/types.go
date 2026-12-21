package autotune

import "time"

// State represents the autonomous tuning state machine mode on a node.
type State string

const (
	StateBalanced   State = "balanced"
	StateLowLatency State = "low_latency"
	StateThroughput State = "throughput"
	StateUDPBoost   State = "udp_boost"
	StateMemGuard   State = "mem_guard"
	StateReadOnly   State = "readonly"
	StatePaused     State = "paused"
)

// Capability describes whether the current node allows live kernel net sysctl writes.
type Capability string

const (
	CapabilityFull        Capability = "full"
	CapabilityReadOnly    Capability = "readonly"
	CapabilityUnsupported Capability = "unsupported"
)

// MemoryTier classifies host RAM to cap socket buffer limits safely and prevent OOM.
type MemoryTier string

const (
	MemoryTier512M MemoryTier = "512m"
	MemoryTier1G   MemoryTier = "1g"
	MemoryTier2G   MemoryTier = "2g"
	MemoryTier4G   MemoryTier = "4g+"
)

// Metrics holds the most recent kernel and interface traffic sample used by the
// closed-loop tuning controller.
type Metrics struct {
	AvgPacketBytes       float64   `json:"avg_packet_bytes"`
	PacketRate           float64   `json:"packet_rate"`
	ThroughputBps        float64   `json:"throughput_bps"`
	TCPRetransRate       float64   `json:"tcp_retrans_rate"`
	TCPOutSegsDelta      uint64    `json:"tcp_out_segs_delta"`
	UDPRcvbufErrorsDelta uint64    `json:"udp_rcvbuf_errors_delta"`
	MemTotalBytes        uint64    `json:"mem_total_bytes"`
	MemAvailableBytes    uint64    `json:"mem_available_bytes"`
	MemAvailablePct      float64   `json:"mem_available_pct"`
	SampledAt            time.Time `json:"sampled_at"`
}

// SysctlSnapshot captures the observed values of the whitelisted Linux network sysctls.
type SysctlSnapshot struct {
	CongestionControl     string   `json:"congestion_control"`
	AvailableCongestion   []string `json:"available_congestion,omitempty"`
	DefaultQdisc          string   `json:"default_qdisc"`
	RmemMax               int64    `json:"rmem_max"`
	WmemMax               int64    `json:"wmem_max"`
	RmemDefault           int64    `json:"rmem_default"`
	WmemDefault           int64    `json:"wmem_default"`
	TCPRmem               string   `json:"tcp_rmem"`
	TCPWmem               string   `json:"tcp_wmem"`
	TCPNotsentLowat       int64    `json:"tcp_notsent_lowat"`
	TCPSlowStartAfterIdle int64    `json:"tcp_slow_start_after_idle"`
	TCPMTUProbing         int64    `json:"tcp_mtu_probing"`
	TCPFastOpen           int64    `json:"tcp_fastopen"`
	TCPTWReuse            int64    `json:"tcp_tw_reuse"`
	Somaxconn             int64    `json:"somaxconn"`
	NetdevMaxBacklog      int64    `json:"netdev_max_backlog"`
	TCPECN                int64    `json:"tcp_ecn"`
}

// AdjustmentEvent records an autonomous state transition or rollback for auditability.
type AdjustmentEvent struct {
	Timestamp time.Time         `json:"timestamp"`
	FromState State             `json:"from_state"`
	ToState   State             `json:"to_state"`
	Reason    string            `json:"reason"`
	Changes   map[string]string `json:"changes,omitempty"`
	Rollback  bool              `json:"rollback,omitempty"`
}

// Status is the full read-only snapshot surfaced to API, cluster telemetry, and Web UI.
type Status struct {
	Enabled              bool              `json:"enabled"`
	Capability           Capability        `json:"capability"`
	CapabilityReason     string            `json:"capability_reason,omitempty"`
	State                State             `json:"state"`
	StateReason          string            `json:"state_reason,omitempty"`
	MemoryTier           MemoryTier        `json:"memory_tier"`
	HasUDPWorkload       bool              `json:"has_udp_workload"`
	WritableSysctl       bool              `json:"writable_sysctl"`
	BaselineSaved        bool              `json:"baseline_saved"`
	PersistedConfPath    string            `json:"persisted_conf_path,omitempty"`
	DegradeRollbackCount int               `json:"degrade_rollback_count"`
	CooldownUntil        *time.Time        `json:"cooldown_until,omitempty"`
	Current              SysctlSnapshot    `json:"current"`
	Metrics              Metrics           `json:"metrics"`
	RecentEvents         []AdjustmentEvent `json:"recent_events"`
	UpdatedAt            time.Time         `json:"updated_at"`
}

// Options configures an autonomous network tuning engine.
type Options struct {
	DataDir             string
	Interval            time.Duration
	Cooldown            time.Duration
	DegradeBlockWindow  time.Duration
	PersistConfPath     string
	Backend             Backend
	OnLog               func(level, msg string)
	Now                 func() time.Time
}
