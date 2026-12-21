package autotune

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

type fakeBackend struct {
	mu          sync.Mutex
	isLinux     bool
	writable    bool
	writeReason string
	sysctls     map[string]string
	counters    RawNetCounters
	persisted   map[string]map[string]string
}

func newFakeBackend(memTotalGiB float64, availCC string) *fakeBackend {
	memTotal := uint64(memTotalGiB * 1024 * 1024 * 1024)
	return &fakeBackend{
		isLinux:  true,
		writable: true,
		sysctls: map[string]string{
			keyTCPAvailCongestion:    availCC,
			keyTCPCongestionControl:  "cubic",
			keyDefaultQdisc:          "pfifo_fast",
			keyRmemMax:               "212992",
			keyWmemMax:               "212992",
			keyRmemDefault:           "212992",
			keyWmemDefault:           "212992",
			keyTCPRmem:               "4096 131072 6291456",
			keyTCPWmem:               "4096 16384 4194304",
			keyTCPNotsentLowat:       "4294967295",
			keyTCPSlowStartAfterIdle: "1",
			keyTCPMTUProbing:         "0",
			keyTCPFastOpen:           "1",
			keyTCPTWReuse:            "2",
			keySomaxconn:             "4096",
			keyNetdevMaxBacklog:      "1000",
			keyTCPECN:                "2",
		},
		counters: RawNetCounters{
			MemTotalBytes: memTotal,
			MemAvailBytes: uint64(float64(memTotal) * 0.70),
		},
		persisted: make(map[string]map[string]string),
	}
}

func (f *fakeBackend) IsLinux() bool { return f.isLinux }

func (f *fakeBackend) ReadSysctl(key string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.sysctls[key]
	if !ok {
		return "", os.ErrNotExist
	}
	return v, nil
}

func (f *fakeBackend) WriteSysctl(key, value string) error {
	if err := validateSysctlWrite(key, value); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.writable {
		return errors.New("read-only file system")
	}
	f.sysctls[key] = value
	return nil
}

func (f *fakeBackend) ProbeWritable() (bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writable, f.writeReason
}

func (f *fakeBackend) ReadCounters() (RawNetCounters, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.counters, nil
}

func (f *fakeBackend) WritePersistConf(path string, values map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := make(map[string]string, len(values))
	for k, v := range values {
		cp[k] = v
	}
	f.persisted[path] = cp
	return nil
}

func (f *fakeBackend) RemovePersistConf(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.persisted, path)
	return nil
}

func TestValidateSysctlWhitelistRejectsUnsafeKeys(t *testing.T) {
	if err := validateSysctlWrite("net.ipv4.tcp_ecn", "1"); err == nil {
		t.Fatalf("expected tcp_ecn write to be rejected")
	}
	if err := validateSysctlWrite("kernel.panic", "1"); err == nil {
		t.Fatalf("expected non-network sysctl write to be rejected")
	}
	if err := validateSysctlWrite(keyRmemMax, "9999999999"); err == nil {
		t.Fatalf("expected oversized rmem_max to be rejected")
	}
	if err := validateSysctlWrite(keyTCPRmem, "65536 4096 131072"); err == nil {
		t.Fatalf("expected non-monotonic tcp_rmem to be rejected")
	}
	if err := validateSysctlWrite(keyTCPCongestionControl, "bbr"); err != nil {
		t.Fatalf("expected bbr to be allowed, got: %v", err)
	}
}

func TestBootstrapBBRAndRestoreBaseline(t *testing.T) {
	dir := t.TempDir()
	fb := newFakeBackend(2.0, "cubic reno bbr")
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	eng := NewEngine(Options{
		DataDir:         dir,
		Backend:         fb,
		PersistConfPath: "/etc/sysctl.d/99-sbox-autotune.conf",
		Now:             func() time.Time { return now },
	})
	eng.Bootstrap()

	st := eng.Status()
	if !st.Enabled || st.Capability != CapabilityFull || st.State != StateBalanced {
		t.Fatalf("unexpected status after bootstrap: %+v", st)
	}
	if st.MemoryTier != MemoryTier2G {
		t.Fatalf("expected memory tier 2g, got %s", st.MemoryTier)
	}
	if st.Current.CongestionControl != "bbr" || st.Current.DefaultQdisc != "fq" {
		t.Fatalf("expected bbr+fq, got cc=%s qdisc=%s", st.Current.CongestionControl, st.Current.DefaultQdisc)
	}
	if st.Current.RmemMax != (16<<20) || st.Current.WmemMax != (16<<20) {
		t.Fatalf("expected 16MiB rmem_max/wmem_max on 2g tier, got rmem=%d wmem=%d", st.Current.RmemMax, st.Current.WmemMax)
	}
	if st.Current.TCPRmem != "4096 131072 16777216" || st.Current.TCPWmem != "4096 16384 16777216" {
		t.Fatalf("unexpected tcp_rmem/tcp_wmem: rmem=%q wmem=%q", st.Current.TCPRmem, st.Current.TCPWmem)
	}
	if st.Current.TCPNotsentLowat != 131072 {
		t.Fatalf("expected tcp_notsent_lowat=131072, got %d", st.Current.TCPNotsentLowat)
	}
	if st.Current.TCPMTUProbing != 1 || st.Current.TCPSlowStartAfterIdle != 0 {
		t.Fatalf("expected mtu_probing=1 and slow_start_after_idle=0, got %+v", st.Current)
	}
	// Deprecated / unsafe keys must never be modified on fresh nodes.
	if st.Current.TCPECN != 2 {
		t.Fatalf("tcp_ecn must never be touched, got %d", st.Current.TCPECN)
	}
	if st.Current.TCPFastOpen != 1 {
		t.Fatalf("tcp_fastopen must not be modified, got %d", st.Current.TCPFastOpen)
	}
	if st.Current.RmemDefault != 212992 || st.Current.WmemDefault != 212992 {
		t.Fatalf("rmem_default/wmem_default must not be inflated, got %d/%d", st.Current.RmemDefault, st.Current.WmemDefault)
	}
	if !st.BaselineSaved {
		t.Fatalf("expected baseline snapshot to be saved")
	}
	persisted := fb.persisted["/etc/sysctl.d/99-sbox-autotune.conf"]
	if len(persisted) == 0 {
		t.Fatalf("expected sysctl.d persistence conf to be written")
	}
	for _, forbidden := range []string{keyTCPFastOpen, keyRmemDefault, keyWmemDefault, keyTCPECN} {
		if _, exists := persisted[forbidden]; exists {
			t.Fatalf("persisted sysctl.d conf must not contain %s", forbidden)
		}
	}

	// Restore baseline should bring back original cubic/pfifo_fast and pause auto-tuning.
	restored, err := eng.RestoreBaseline()
	if err != nil {
		t.Fatalf("RestoreBaseline failed: %v", err)
	}
	if restored.Enabled || restored.State != StatePaused {
		t.Fatalf("expected paused state after restore, got %+v", restored)
	}
	if restored.Current.CongestionControl != "cubic" || restored.Current.DefaultQdisc != "pfifo_fast" {
		t.Fatalf("expected original cubic/pfifo_fast restored, got cc=%s qdisc=%s", restored.Current.CongestionControl, restored.Current.DefaultQdisc)
	}
	if _, exists := fb.persisted["/etc/sysctl.d/99-sbox-autotune.conf"]; exists {
		t.Fatalf("expected persisted sysctl.d conf to be removed on restore")
	}
}

func TestReadOnlyContainerDegradesGracefully(t *testing.T) {
	dir := t.TempDir()
	fb := newFakeBackend(1.0, "cubic bbr")
	fb.writable = false
	fb.writeReason = "read-only file system"

	eng := NewEngine(Options{
		DataDir: dir,
		Backend: fb,
	})
	eng.Bootstrap()

	st := eng.Status()
	if st.Capability != CapabilityReadOnly || st.State != StateReadOnly {
		t.Fatalf("expected readonly capability/state, got %+v", st)
	}
	if st.Current.CongestionControl != "cubic" {
		t.Fatalf("readonly mode must not mutate sysctl, got %s", st.Current.CongestionControl)
	}
}

func TestDeterministicBaselineNoFlappingAndGuardrailRollback(t *testing.T) {
	dir := t.TempDir()
	fb := newFakeBackend(2.0, "cubic bbr")
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	eng := NewEngine(Options{
		DataDir:            dir,
		Backend:            fb,
		Interval:           60 * time.Second,
		Cooldown:           5 * time.Minute,
		DegradeBlockWindow: 6 * time.Hour,
		Now:                func() time.Time { return now },
	})
	eng.Bootstrap()

	// Small-packet interactive traffic and large-packet bulk traffic must NOT flap out of balanced.
	for i := 0; i < 3; i++ {
		now = now.Add(60 * time.Second)
		fb.counters.TotalPackets += 6000
		fb.counters.TotalBytes += 6000 * 250
		fb.counters.TCPOutSegs += 3000
		fb.counters.TCPRetransSegs += 15 // 0.5% healthy retrans
		eng.Step()
	}
	for i := 0; i < 3; i++ {
		now = now.Add(60 * time.Second)
		fb.counters.TotalPackets += 100000
		fb.counters.TotalBytes += 100000 * 1400
		fb.counters.TCPOutSegs += 50000
		fb.counters.TCPRetransSegs += 250 // 0.5%
		eng.Step()
	}

	st := eng.Status()
	if st.State != StateBalanced {
		t.Fatalf("expected steady balanced state with zero packet-size flapping, got %s", st.State)
	}
	if st.Current.TCPNotsentLowat != 131072 {
		t.Fatalf("expected steady tcp_notsent_lowat=131072, got %d", st.Current.TCPNotsentLowat)
	}

	// Simulate external drift (e.g., another script flips CC back to cubic) -> self-healing restores bbr.
	fb.mu.Lock()
	fb.sysctls[keyTCPCongestionControl] = "cubic"
	fb.mu.Unlock()
	now = now.Add(60 * time.Second)
	eng.Step()
	if got := eng.Status().Current.CongestionControl; got != "bbr" {
		t.Fatalf("expected baseline self-healing to restore bbr, got %s", got)
	}

	// Simulate real UDP receive-buffer drops -> triggers udp_boost (20 MiB on 2g tier).
	now = now.Add(60 * time.Second)
	fb.counters.UDPRcvbufErrors += 25
	fb.counters.TCPOutSegs += 10000
	fb.counters.TCPRetransSegs += 50 // 0.5% pre-switch retrans
	eng.Step()

	st = eng.Status()
	if st.State != StateUDPBoost || st.Current.RmemMax != (20<<20) {
		t.Fatalf("expected udp_boost with 20MiB rmem_max, got state=%s rmem=%d", st.State, st.Current.RmemMax)
	}

	// Simulate post-switch degradation: TCP retransmission spikes from 0.5% to 8.0% -> auto rollback.
	now = now.Add(60 * time.Second)
	fb.counters.TotalPackets += 50000
	fb.counters.TotalBytes += 50000 * 1300
	fb.counters.TCPOutSegs += 20000
	fb.counters.TCPRetransSegs += 1600 // 8.0% retransmission!
	eng.Step()

	st = eng.Status()
	if st.State != StateBalanced {
		t.Fatalf("expected automatic rollback to balanced after retransmission spike, got %s", st.State)
	}
	if st.Current.RmemMax != (16<<20) {
		t.Fatalf("expected rmem_max restored to 16MiB baseline after rollback, got %d", st.Current.RmemMax)
	}
	if st.DegradeRollbackCount != 1 {
		t.Fatalf("expected DegradeRollbackCount=1, got %d", st.DegradeRollbackCount)
	}
	if len(st.RecentEvents) == 0 || !st.RecentEvents[len(st.RecentEvents)-1].Rollback {
		t.Fatalf("expected last event to be marked Rollback=true")
	}
}

func TestMemoryGuardHysteresisAndUDPBoost(t *testing.T) {
	dir := t.TempDir()
	fb := newFakeBackend(1.0, "cubic bbr")
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	eng := NewEngine(Options{
		DataDir:  dir,
		Backend:  fb,
		Interval: 60 * time.Second,
		Cooldown: 5 * time.Minute,
		Now:      func() time.Time { return now },
	})
	eng.Bootstrap()

	// 1G tier already ships with 16 MiB BDP ceiling (covers Hysteria2/quic-go out of the box).
	eng.NotifyConfigChanged([]byte(`{"inbounds":[{"type":"hysteria2"}]}`))
	st := eng.Status()
	if !st.HasUDPWorkload || st.Current.RmemMax != (16<<20) {
		t.Fatalf("expected HasUDPWorkload=true and 16MiB rmem_max for 1G tier, got udp=%v rmem=%d", st.HasUDPWorkload, st.Current.RmemMax)
	}

	// Simulate UDP RcvbufErrors spike -> should trigger udp_boost (+4 MiB -> 20 MiB) without touching rmem_default.
	now = now.Add(60 * time.Second)
	fb.counters.UDPRcvbufErrors += 25
	eng.Step()
	st = eng.Status()
	if st.State != StateUDPBoost || st.Current.RmemMax != (20<<20) {
		t.Fatalf("expected udp_boost and 20MiB rmem_max, got state=%s rmem=%d", st.State, st.Current.RmemMax)
	}
	if st.Current.RmemDefault != 212992 {
		t.Fatalf("udp_boost must not inflate rmem_default, got %d", st.Current.RmemDefault)
	}

	// Drop available memory to 10% -> must immediately trigger mem_guard (ignoring cooldown).
	now = now.Add(60 * time.Second)
	fb.counters.MemAvailBytes = uint64(float64(fb.counters.MemTotalBytes) * 0.10)
	eng.Step()
	st = eng.Status()
	if st.State != StateMemGuard || st.Current.RmemMax != (4<<20) || st.Current.TCPNotsentLowat != 65536 {
		t.Fatalf("expected immediate mem_guard contraction to 4MiB/64KiB, got state=%s rmem=%d lowat=%d",
			st.State, st.Current.RmemMax, st.Current.TCPNotsentLowat)
	}

	// Recover memory to 20% (< 25% hysteresis threshold) -> must stay in mem_guard.
	now = now.Add(60 * time.Second)
	fb.counters.MemAvailBytes = uint64(float64(fb.counters.MemTotalBytes) * 0.20)
	eng.Step()
	if eng.Status().State != StateMemGuard {
		t.Fatalf("expected hysteresis to keep mem_guard at 20%% available memory")
	}

	// Recover memory to 35% (>= 25%) -> should return to balanced (16 MiB / 128 KiB).
	now = now.Add(60 * time.Second)
	fb.counters.MemAvailBytes = uint64(float64(fb.counters.MemTotalBytes) * 0.35)
	eng.Step()
	st = eng.Status()
	if st.State != StateBalanced || st.Current.RmemMax != (16<<20) || st.Current.TCPNotsentLowat != 131072 {
		t.Fatalf("expected recovery to balanced (16MiB/128KiB) at 35%% available memory, got state=%s rmem=%d lowat=%d",
			st.State, st.Current.RmemMax, st.Current.TCPNotsentLowat)
	}
}

func TestUpgradeFromLegacyCleansUpDeprecatedKeysAndState(t *testing.T) {
	dir := t.TempDir()
	fb := newFakeBackend(1.0, "cubic bbr")
	// Simulate host currently holding pre-v2.2.0 legacy sysctls.
	fb.sysctls[keyTCPFastOpen] = "3"
	fb.sysctls[keyRmemDefault] = "524288"
	fb.sysctls[keyWmemDefault] = "524288"
	fb.sysctls[keyTCPNotsentLowat] = "16384"

	// Pre-seed pre-v2.2.0 baseline & state files.
	baselineJSON := `{
  "saved_at": "2026-12-20T00:00:00Z",
  "values": {
    "net.core.default_qdisc": "pfifo_fast",
    "net.ipv4.tcp_congestion_control": "cubic",
    "net.core.rmem_default": "212992",
    "net.core.wmem_default": "212992",
    "net.ipv4.tcp_fastopen": "1"
  }
}`
	if err := os.WriteFile(filepath.Join(dir, "autotune-baseline.json"), []byte(baselineJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	stateJSON := `{"enabled":true,"state":"low_latency","state_reason":"legacy"}`
	if err := os.WriteFile(filepath.Join(dir, "autotune-state.json"), []byte(stateJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	eng := NewEngine(Options{
		DataDir:         dir,
		Backend:         fb,
		PersistConfPath: "/etc/sysctl.d/99-sbox-autotune.conf",
		Now:             func() time.Time { return now },
	})
	eng.Bootstrap()

	st := eng.Status()
	if st.State != StateBalanced {
		t.Fatalf("expected legacy low_latency state normalized to balanced, got %s", st.State)
	}
	if st.Current.TCPFastOpen != 1 {
		t.Fatalf("expected legacy tcp_fastopen restored to 1, got %d", st.Current.TCPFastOpen)
	}
	if st.Current.RmemDefault != 212992 || st.Current.WmemDefault != 212992 {
		t.Fatalf("expected legacy rmem_default/wmem_default restored to 212992, got %d/%d",
			st.Current.RmemDefault, st.Current.WmemDefault)
	}
	if st.Current.TCPNotsentLowat != 131072 {
		t.Fatalf("expected tcp_notsent_lowat upgraded to 131072, got %d", st.Current.TCPNotsentLowat)
	}
	persisted := fb.persisted["/etc/sysctl.d/99-sbox-autotune.conf"]
	for _, legacy := range []string{keyTCPFastOpen, keyRmemDefault, keyWmemDefault} {
		if _, exists := persisted[legacy]; exists {
			t.Fatalf("upgraded sysctl.d conf must purge legacy key %s", legacy)
		}
	}
}

func TestProcFSParsers(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "net"), 0o755); err != nil {
		t.Fatal(err)
	}
	meminfo := "MemTotal:        2097152 kB\nMemFree:          100000 kB\nMemAvailable:    1048576 kB\n"
	if err := os.WriteFile(filepath.Join(root, "meminfo"), []byte(meminfo), 0o644); err != nil {
		t.Fatal(err)
	}
	netdev := `Inter-|   Receive                                                |  Transmit
 face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed
    lo: 9999999    9999    0    0    0     0          0         0  9999999    9999    0    0    0     0       0          0
  eth0: 1000000    1000    0    0    0     0          0         0   500000     500    0    0    0     0       0          0
`
	if err := os.WriteFile(filepath.Join(root, "net", "dev"), []byte(netdev), 0o644); err != nil {
		t.Fatal(err)
	}
	snmp := `Tcp: RtoAlgorithm RtoMin RtoMax MaxConn ActiveOpens PassiveOpens AttemptFails EstabResets CurrEstab InSegs OutSegs RetransSegs InErrs OutRsts InCsumErrors
Tcp: 1 200 120000 -1 10 20 0 0 5 10000 5000 42 0 0 0
Udp: InDatagrams NoPorts InErrors OutDatagrams RcvbufErrors SndbufErrors InCsumErrors IgnoredMulti MemErrors
Udp: 2000 0 1 1500 7 0 0 0 0
`
	if err := os.WriteFile(filepath.Join(root, "net", "snmp"), []byte(snmp), 0o644); err != nil {
		t.Fatal(err)
	}

	b := &ProcFSBackend{ProcRoot: root, ForceOS: "linux"}
	c, err := b.ReadCounters()
	if err != nil {
		t.Fatalf("ReadCounters failed: %v", err)
	}
	if c.MemTotalBytes != 2097152*1024 || c.MemAvailBytes != 1048576*1024 {
		t.Fatalf("unexpected meminfo: %+v", c)
	}
	if c.TotalBytes != 1500000 || c.TotalPackets != 1500 {
		t.Fatalf("expected lo ignored and eth0 summed to 1500000/1500, got %d/%d", c.TotalBytes, c.TotalPackets)
	}
	if c.TCPOutSegs != 5000 || c.TCPRetransSegs != 42 || c.UDPRcvbufErrors != 7 {
		t.Fatalf("unexpected snmp counters: out=%d retrans=%d udpErr=%d", c.TCPOutSegs, c.TCPRetransSegs, c.UDPRcvbufErrors)
	}

	// Verify baseline persistence works with real ProcFSBackend on live temp sys tree
	sysNet := filepath.Join(root, "sys", "net", "ipv4")
	if err := os.MkdirAll(sysNet, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sysNet, "tcp_mtu_probing"), []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok, reason := b.ProbeWritable()
	if !ok {
		t.Fatalf("expected ProbeWritable=true on temp procfs, reason=%s", reason)
	}
	if err := b.WriteSysctl(keyTCPMTUProbing, strconv.Itoa(1)); err != nil {
		t.Fatalf("WriteSysctl failed: %v", err)
	}
	got, err := b.ReadSysctl(keyTCPMTUProbing)
	if err != nil || got != "1" {
		t.Fatalf("ReadSysctl expected 1, got %q (err=%v)", got, err)
	}
}

func TestRecentEventsPersistAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	fb := newFakeBackend(2.0, "cubic bbr")
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	eng1 := NewEngine(Options{
		DataDir: dir,
		Backend: fb,
		Now:     func() time.Time { return now },
	})
	eng1.Bootstrap()
	st1 := eng1.Status()
	if len(st1.RecentEvents) != 1 {
		t.Fatalf("expected 1 bootstrap event, got %d", len(st1.RecentEvents))
	}

	// Simulate panel/agent upgrade & restart on the same DataDir with sysctl already tuned.
	now = now.Add(10 * time.Minute)
	eng2 := NewEngine(Options{
		DataDir: dir,
		Backend: fb,
		Now:     func() time.Time { return now },
	})
	eng2.Bootstrap()
	st2 := eng2.Status()
	if len(st2.RecentEvents) != 1 {
		t.Fatalf("expected persisted bootstrap event to survive restart, got %+v", st2.RecentEvents)
	}
	if st2.RecentEvents[0].Reason != st1.RecentEvents[0].Reason {
		t.Fatalf("persisted event mismatch: got %q, want %q", st2.RecentEvents[0].Reason, st1.RecentEvents[0].Reason)
	}
}

