package autotune

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
)

// Whitelisted sysctl keys permitted for autonomous tuning.
// Note: net.ipv4.tcp_ecn is intentionally NOT in the writable whitelist because
// forcing ECN=1 breaks connectivity through many residential routers and ISP middleboxes.
const (
	keyDefaultQdisc          = "net.core.default_qdisc"
	keyTCPCongestionControl  = "net.ipv4.tcp_congestion_control"
	keyTCPAvailCongestion    = "net.ipv4.tcp_available_congestion_control"
	keyRmemMax               = "net.core.rmem_max"
	keyWmemMax               = "net.core.wmem_max"
	keyRmemDefault           = "net.core.rmem_default"
	keyWmemDefault           = "net.core.wmem_default"
	keyTCPRmem               = "net.ipv4.tcp_rmem"
	keyTCPWmem               = "net.ipv4.tcp_wmem"
	keyTCPNotsentLowat       = "net.ipv4.tcp_notsent_lowat"
	keyTCPSlowStartAfterIdle = "net.ipv4.tcp_slow_start_after_idle"
	keyTCPMTUProbing         = "net.ipv4.tcp_mtu_probing"
	keyTCPFastOpen           = "net.ipv4.tcp_fastopen"
	keyTCPTWReuse            = "net.ipv4.tcp_tw_reuse"
	keySomaxconn             = "net.core.somaxconn"
	keyNetdevMaxBacklog      = "net.core.netdev_max_backlog"
	keyTCPECN                = "net.ipv4.tcp_ecn"
)

// managedSysctlKeys lists all keys actively tuned and persisted to /etc/sysctl.d.
// Intentionally excludes:
//   - net.ipv4.tcp_ecn (breaks legacy middleboxes)
//   - net.ipv4.tcp_fastopen (distinct DPI traffic fingerprint with negligible gain per NaiveProxy/RFC research)
//   - net.core.rmem_default / wmem_default (inflating defaults wastes RAM on idle UDP/DNS sockets on small VPSs)
var managedSysctlKeys = []string{
	keyDefaultQdisc,
	keyTCPCongestionControl,
	keyRmemMax,
	keyWmemMax,
	keyTCPRmem,
	keyTCPWmem,
	keyTCPNotsentLowat,
	keyTCPSlowStartAfterIdle,
	keyTCPMTUProbing,
	keyTCPTWReuse,
	keySomaxconn,
	keyNetdevMaxBacklog,
}

// legacySysctlKeys were tuned in pre-v2.2.0 releases and are restored back to their saved
// baseline.json originals automatically on upgrade or baseline restore.
var legacySysctlKeys = []string{
	keyRmemDefault,
	keyWmemDefault,
	keyTCPFastOpen,
}

// RawNetCounters holds cumulative kernel counters read from /proc/net/{dev,snmp} and /proc/meminfo.
type RawNetCounters struct {
	TotalBytes      uint64
	TotalPackets    uint64
	TCPOutSegs      uint64
	TCPRetransSegs  uint64
	UDPRcvbufErrors uint64
	MemTotalBytes   uint64
	MemAvailBytes   uint64
}

// Backend abstracts Linux /proc and /etc/sysctl.d I/O so the engine is 100% unit-testable.
type Backend interface {
	IsLinux() bool
	ReadSysctl(key string) (string, error)
	WriteSysctl(key, value string) error
	ProbeWritable() (bool, string)
	ReadCounters() (RawNetCounters, error)
	WritePersistConf(path string, values map[string]string) error
	RemovePersistConf(path string) error
}

// ProcFSBackend implements Backend using standard Linux procfs files with zero external binaries.
type ProcFSBackend struct {
	ProcRoot string // defaults to "/proc"
	ForceOS  string // optional override for tests (defaults to runtime.GOOS)
}

// NewProcFSBackend returns a Linux procfs backend rooted at /proc.
func NewProcFSBackend() *ProcFSBackend {
	return &ProcFSBackend{ProcRoot: "/proc"}
}

func (b *ProcFSBackend) procRoot() string {
	if strings.TrimSpace(b.ProcRoot) != "" {
		return b.ProcRoot
	}
	return "/proc"
}

func (b *ProcFSBackend) IsLinux() bool {
	if b.ForceOS != "" {
		return b.ForceOS == "linux"
	}
	return runtime.GOOS == "linux"
}

func (b *ProcFSBackend) sysctlPath(key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" || strings.Contains(key, "/") || strings.Contains(key, "..") {
		return "", fmt.Errorf("autotune: invalid sysctl key %q", key)
	}
	rel := strings.ReplaceAll(key, ".", string(filepath.Separator))
	return filepath.Join(b.procRoot(), "sys", rel), nil
}

func (b *ProcFSBackend) ReadSysctl(key string) (string, error) {
	p, err := b.sysctlPath(key)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

func (b *ProcFSBackend) WriteSysctl(key, value string) error {
	if err := validateSysctlWrite(key, value); err != nil {
		return err
	}
	p, err := b.sysctlPath(key)
	if err != nil {
		return err
	}
	return os.WriteFile(p, []byte(strings.TrimSpace(value)+"\n"), 0o644)
}

// ProbeWritable checks whether /proc/sys/net allows non-destructive writes by opening a
// standard net sysctl O_WRONLY (or testing a harmless self-write when needed).
func (b *ProcFSBackend) ProbeWritable() (bool, string) {
	if !b.IsLinux() {
		return false, "non-Linux operating system"
	}
	candidates := []string{
		keyTCPMTUProbing,
		keyTCPSlowStartAfterIdle,
		keyTCPNotsentLowat,
	}
	var lastErr error
	for _, k := range candidates {
		p, err := b.sysctlPath(k)
		if err != nil {
			continue
		}
		f, err := os.OpenFile(p, os.O_WRONLY, 0)
		if err == nil {
			_ = f.Close()
			return true, ""
		}
		lastErr = err
	}
	if lastErr == nil {
		return false, "no writable /proc/sys/net entries found"
	}
	return false, lastErr.Error()
}

func (b *ProcFSBackend) ReadCounters() (RawNetCounters, error) {
	var out RawNetCounters
	if !b.IsLinux() {
		return out, errors.New("autotune: counters only supported on Linux")
	}

	if total, avail, err := parseProcMeminfo(filepath.Join(b.procRoot(), "meminfo")); err == nil {
		out.MemTotalBytes = total
		out.MemAvailBytes = avail
	}
	if bytesSum, pktsSum, err := parseProcNetDev(filepath.Join(b.procRoot(), "net", "dev")); err == nil {
		out.TotalBytes = bytesSum
		out.TotalPackets = pktsSum
	}
	if outSegs, retransSegs, udpRcvErrs, err := parseProcNetSNMP(filepath.Join(b.procRoot(), "net", "snmp")); err == nil {
		out.TCPOutSegs = outSegs
		out.TCPRetransSegs = retransSegs
		out.UDPRcvbufErrors = udpRcvErrs
	}
	return out, nil
}

func (b *ProcFSBackend) WritePersistConf(path string, values map[string]string) error {
	if strings.TrimSpace(path) == "" || len(values) == 0 {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		if err := validateSysctlWrite(k, values[k]); err != nil {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var sb strings.Builder
	sb.WriteString("# Managed automatically by sbox-panel autotune engine.\n")
	sb.WriteString("# Safe whitelist-only Linux network parameters; restore via sbox-panel UI if needed.\n")
	for _, k := range keys {
		sb.WriteString(k)
		sb.WriteString(" = ")
		sb.WriteString(strings.TrimSpace(values[k]))
		sb.WriteByte('\n')
	}

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(sb.String()), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (b *ProcFSBackend) RemovePersistConf(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// validateSysctlWrite enforces a strict hardcoded whitelist and numeric safety bounds
// so the engine can never touch arbitrary kernel parameters or dangerous settings (like tcp_ecn=1).
func validateSysctlWrite(key, value string) error {
	v := strings.TrimSpace(value)
	if v == "" || strings.ContainsAny(v, "\r\n;") {
		return fmt.Errorf("autotune: invalid sysctl value %q for %s", value, key)
	}

	switch key {
	case keyDefaultQdisc:
		switch v {
		case "fq", "fq_codel", "cake", "pfifo_fast":
			return nil
		default:
			return fmt.Errorf("autotune: disallowed qdisc %q", v)
		}
	case keyTCPCongestionControl:
		switch v {
		case "bbr3", "bbr2", "bbr", "cubic", "reno":
			return nil
		default:
			return fmt.Errorf("autotune: disallowed congestion control %q", v)
		}
	case keyRmemMax, keyWmemMax:
		return validateIntRange(key, v, 212992, 67108864) // 208 KiB .. 64 MiB
	case keyRmemDefault, keyWmemDefault:
		return validateIntRange(key, v, 131072, 4194304) // 128 KiB .. 4 MiB
	case keyTCPRmem, keyTCPWmem:
		return validateThreeIntTuple(key, v, 4096, 67108864)
	case keyTCPNotsentLowat:
		return validateIntRange(key, v, 16384, 4294967295) // 16 KiB .. kernel default uint32 max (for restore)
	case keyTCPSlowStartAfterIdle:
		return validateIntRange(key, v, 0, 1)
	case keyTCPMTUProbing:
		return validateIntRange(key, v, 0, 2)
	case keyTCPFastOpen:
		return validateIntRange(key, v, 0, 3)
	case keyTCPTWReuse:
		return validateIntRange(key, v, 0, 2)
	case keySomaxconn:
		return validateIntRange(key, v, 128, 65535)
	case keyNetdevMaxBacklog:
		return validateIntRange(key, v, 1000, 65536)
	default:
		return fmt.Errorf("autotune: sysctl key %q is not in safety whitelist", key)
	}
}

func validateIntRange(key, value string, minVal, maxVal int64) error {
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return fmt.Errorf("autotune: %s expects integer, got %q", key, value)
	}
	if n < minVal || n > maxVal {
		return fmt.Errorf("autotune: %s value %d outside safe bounds [%d, %d]", key, n, minVal, maxVal)
	}
	return nil
}

func validateThreeIntTuple(key, value string, minVal, maxVal int64) error {
	fields := strings.Fields(value)
	if len(fields) != 3 {
		return fmt.Errorf("autotune: %s expects 3 integers, got %q", key, value)
	}
	var prev int64
	for i, f := range fields {
		n, err := strconv.ParseInt(f, 10, 64)
		if err != nil {
			return fmt.Errorf("autotune: %s element %d invalid integer %q", key, i, f)
		}
		if n < minVal || n > maxVal {
			return fmt.Errorf("autotune: %s element %d (%d) outside safe bounds [%d, %d]", key, i, n, minVal, maxVal)
		}
		if i > 0 && n < prev {
			return fmt.Errorf("autotune: %s values must be non-decreasing: %q", key, value)
		}
		prev = n
	}
	return nil
}

func parseProcMeminfo(path string) (totalBytes, availBytes uint64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()

	var memTotal, memAvail, memFree, buffers, cached uint64
	var hasAvail bool

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		valKB, parseErr := strconv.ParseUint(fields[1], 10, 64)
		if parseErr != nil {
			continue
		}
		switch strings.TrimSuffix(fields[0], ":") {
		case "MemTotal":
			memTotal = valKB * 1024
		case "MemAvailable":
			memAvail = valKB * 1024
			hasAvail = true
		case "MemFree":
			memFree = valKB * 1024
		case "Buffers":
			buffers = valKB * 1024
		case "Cached":
			cached = valKB * 1024
		}
	}
	if err := sc.Err(); err != nil {
		return 0, 0, err
	}
	if !hasAvail {
		memAvail = memFree + buffers + cached
		if memAvail > memTotal {
			memAvail = memTotal
		}
	}
	return memTotal, memAvail, nil
}

func parseProcNetDev(path string) (totalBytes, totalPackets uint64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		iface := strings.TrimSpace(line[:colon])
		if isIgnoredNetIface(iface) {
			continue
		}
		fields := strings.Fields(line[colon+1:])
		// /proc/net/dev columns:
		// rx_bytes(0) rx_packets(1) ... tx_bytes(8) tx_packets(9) ...
		if len(fields) < 10 {
			continue
		}
		rxBytes, err1 := strconv.ParseUint(fields[0], 10, 64)
		rxPkts, err2 := strconv.ParseUint(fields[1], 10, 64)
		txBytes, err3 := strconv.ParseUint(fields[8], 10, 64)
		txPkts, err4 := strconv.ParseUint(fields[9], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			continue
		}
		totalBytes += rxBytes + txBytes
		totalPackets += rxPkts + txPkts
	}
	if err := sc.Err(); err != nil {
		return 0, 0, err
	}
	return totalBytes, totalPackets, nil
}

func isIgnoredNetIface(name string) bool {
	if name == "" || name == "lo" {
		return true
	}
	for _, prefix := range []string{"docker", "veth", "br-", "virbr", "cni", "flannel", "cali", "kube"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func parseProcNetSNMP(path string) (tcpOutSegs, tcpRetransSegs, udpRcvbufErrors uint64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, 0, err
	}
	defer f.Close()

	headers := make(map[string][]string)
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		colon := strings.IndexByte(line, ':')
		if colon <= 0 {
			continue
		}
		proto := strings.TrimSpace(line[:colon])
		fields := strings.Fields(line[colon+1:])
		if len(fields) == 0 {
			continue
		}
		if hdr, exists := headers[proto]; !exists {
			headers[proto] = fields
		} else {
			for i := 0; i < len(hdr) && i < len(fields); i++ {
				v, parseErr := strconv.ParseUint(fields[i], 10, 64)
				if parseErr != nil {
					continue
				}
				switch proto {
				case "Tcp":
					switch hdr[i] {
					case "OutSegs":
						tcpOutSegs = v
					case "RetransSegs":
						tcpRetransSegs = v
					}
				case "Udp":
					if hdr[i] == "RcvbufErrors" {
						udpRcvbufErrors = v
					}
				}
			}
			delete(headers, proto)
		}
	}
	if err := sc.Err(); err != nil {
		return 0, 0, 0, err
	}
	return tcpOutSegs, tcpRetransSegs, udpRcvbufErrors, nil
}

// detectUDPWorkloadFromConfig inspects a sing-box JSON config to see whether UDP-heavy
// proxy protocols (hysteria2, tuic, wireguard, shadowsocks) are active on this node.
func detectUDPWorkloadFromConfig(cfgJSON []byte) bool {
	if len(cfgJSON) == 0 {
		return false
	}
	var doc struct {
		Inbounds []struct {
			Type    string `json:"type"`
			Network string `json:"network"`
		} `json:"inbounds"`
		Endpoints []struct {
			Type string `json:"type"`
		} `json:"endpoints"`
	}
	if err := json.Unmarshal(cfgJSON, &doc); err != nil {
		return false
	}
	for _, ib := range doc.Inbounds {
		switch strings.ToLower(strings.TrimSpace(ib.Type)) {
		case "hysteria2", "tuic", "wireguard":
			return true
		case "shadowsocks":
			if !strings.EqualFold(strings.TrimSpace(ib.Network), "tcp") {
				return true
			}
		}
	}
	for _, ep := range doc.Endpoints {
		if strings.EqualFold(strings.TrimSpace(ep.Type), "wireguard") {
			return true
		}
	}
	return false
}

func detectUDPWorkloadFromDataDir(dataDir string) bool {
	if strings.TrimSpace(dataDir) == "" {
		return false
	}
	for _, rel := range []string{filepath.Join("run", "config.json"), "config.json"} {
		raw, err := os.ReadFile(filepath.Join(dataDir, rel))
		if err == nil && len(raw) > 0 {
			return detectUDPWorkloadFromConfig(raw)
		}
	}
	return false
}
