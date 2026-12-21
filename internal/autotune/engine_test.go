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
	if st.Current.TCPMTUProbing != 1 || st.Current.TCPSlowStartAfterIdle != 0 {
		t.Fatalf("expected mtu_probing=1 and slow_start_after_idle=0, got %+v", st.Current)
	}
	if st.Current.TCPECN != 2 {
		t.Fatalf("tcp_ecn must never be touched, got %d", st.Current.TCPECN)
	}
	if !st.BaselineSaved {
		t.Fatalf("expected baseline snapshot to be saved")
	}
	if len(fb.persisted["/etc/sysctl.d/99-sbox-autotune.conf"]) == 0 {
		t.Fatalf("expected sysctl.d persistence conf to be written")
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

func TestClosedLoopPacketAdaptationAndDegradationRollback(t *testing.T) {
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

	// Step 1 & 2: Small-packet interactive traffic (avg 250B, 100 pkt/s) -> debounces 2 ticks -> low_latency.
	for i := 0; i < 2; i++ {
		now = now.Add(60 * time.Second)
		fb.counters.TotalPackets += 6000
		fb.counters.TotalBytes += 6000 * 250
		fb.counters.TCPOutSegs += 3000
		fb.counters.TCPRetransSegs += 15 // 0.5% healthy retrans
		eng.Step()
	}

	st := eng.Status()
	if st.State != StateLowLatency {
		t.Fatalf("expected transition to low_latency for small packets, got %s", st.State)
	}
	if st.Current.TCPNotsentLowat != 16384 {
		t.Fatalf("expected tcp_notsent_lowat=16384 in low_latency, got %d", st.Current.TCPNotsentLowat)
	}

	// Advance past cooldown, then simulate large-packet high-throughput traffic (avg 1300B, >1 MiB/s).
	now = now.Add(6 * time.Minute)
	fb.counters.TotalPackets += 300000
	fb.counters.TotalBytes += 300000 * 1300
	fb.counters.TCPOutSegs += 50000
	fb.counters.TCPRetransSegs += 250 // 0.5%
	eng.Step()

	now = now.Add(60 * time.Second)
	fb.counters.TotalPackets += 100000
	fb.counters.TotalBytes += 100000 * 1300
	fb.counters.TCPOutSegs += 50000
	fb.counters.TCPRetransSegs += 250 // 0.5%
	eng.Step()

	st = eng.Status()
	if st.State != StateThroughput {
		t.Fatalf("expected transition to throughput for large packets, got %s", st.State)
	}
	if st.Current.TCPNotsentLowat != 131072 {
		t.Fatalf("expected tcp_notsent_lowat=131072 in throughput, got %d", st.Current.TCPNotsentLowat)
	}

	// Simulate post-switch degradation: TCP retransmission spikes from 0.5% to 8.0%!
	now = now.Add(60 * time.Second)
	fb.counters.TotalPackets += 50000
	fb.counters.TotalBytes += 50000 * 1300
	fb.counters.TCPOutSegs += 20000
	fb.counters.TCPRetransSegs += 1600 // 8.0% retransmission!
	eng.Step()

	st = eng.Status()
	if st.State != StateLowLatency {
		t.Fatalf("expected automatic rollback to low_latency after retransmission spike, got %s", st.State)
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

	// Notify Hysteria2 config -> should raise UDP buffers automatically.
	eng.NotifyConfigChanged([]byte(`{"inbounds":[{"type":"hysteria2"}]}`))
	st := eng.Status()
	if !st.HasUDPWorkload || st.Current.RmemMax < (12<<20) {
		t.Fatalf("expected HasUDPWorkload=true and rmem_max>=12MiB for 1G tier, got udp=%v rmem=%d", st.HasUDPWorkload, st.Current.RmemMax)
	}

	// Simulate UDP RcvbufErrors spike -> should trigger udp_boost.
	now = now.Add(60 * time.Second)
	fb.counters.UDPRcvbufErrors += 25
	eng.Step()
	st = eng.Status()
	if st.State != StateUDPBoost || st.Current.RmemMax != (16<<20) {
		t.Fatalf("expected udp_boost and 16MiB rmem_max, got state=%s rmem=%d", st.State, st.Current.RmemMax)
	}

	// Drop available memory to 10% -> must immediately trigger mem_guard (ignoring cooldown).
	now = now.Add(60 * time.Second)
	fb.counters.MemAvailBytes = uint64(float64(fb.counters.MemTotalBytes) * 0.10)
	eng.Step()
	st = eng.Status()
	if st.State != StateMemGuard || st.Current.RmemMax != (4<<20) {
		t.Fatalf("expected immediate mem_guard contraction to 4MiB, got state=%s rmem=%d", st.State, st.Current.RmemMax)
	}

	// Recover memory to 20% (< 25% hysteresis threshold) -> must stay in mem_guard.
	now = now.Add(60 * time.Second)
	fb.counters.MemAvailBytes = uint64(float64(fb.counters.MemTotalBytes) * 0.20)
	eng.Step()
	if eng.Status().State != StateMemGuard {
		t.Fatalf("expected hysteresis to keep mem_guard at 20%% available memory")
	}

	// Recover memory to 35% (>= 25%) -> should return to balanced.
	now = now.Add(60 * time.Second)
	fb.counters.MemAvailBytes = uint64(float64(fb.counters.MemTotalBytes) * 0.35)
	eng.Step()
	if eng.Status().State != StateBalanced {
		t.Fatalf("expected recovery to balanced at 35%% available memory, got %s", eng.Status().State)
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

