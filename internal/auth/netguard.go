package auth

import (
	"context"
	"fmt"
	"net"
	"time"
)

var (
	// Alibaba Cloud metadata IP (100.100.100.200/32).
	alibabaMetadataIP = net.ParseIP("100.100.100.200")
)

// IsBlockedMetadataIP reports whether ip belongs to cloud instance metadata,
// link-local, or unspecified ranges that outbound URL fetchers must never dial.
func IsBlockedMetadataIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		// 0.0.0.0/8 ("this network")
		if ip4[0] == 0 {
			return true
		}
		// 169.254.0.0/16 (AWS/GCP/Azure/Huawei Cloud IMDS)
		if ip4[0] == 169 && ip4[1] == 254 {
			return true
		}
		// 100.100.100.200 (Alibaba Cloud IMDS)
		if ip4.Equal(alibabaMetadataIP) {
			return true
		}
	}
	return false
}

// SafeOutboundDialContext returns a net.Dialer DialContext wrapper that resolves
// the target host and refuses to connect to cloud metadata or link-local IPs
// (mitigating SSRF and DNS rebinding attacks while still permitting loopback
// services such as a co-located Sub-Store instance).
func SafeOutboundDialContext(timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	baseDialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid target address %q: %w", addr, err)
		}
		if ip := net.ParseIP(host); ip != nil {
			if IsBlockedMetadataIP(ip) {
				return nil, fmt.Errorf("outbound connection to restricted metadata/link-local IP %s is blocked", ip.String())
			}
			return baseDialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		}

		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("no IP addresses resolved for host %q", host)
		}
		for _, ipAddr := range ips {
			if IsBlockedMetadataIP(ipAddr.IP) {
				return nil, fmt.Errorf("outbound connection to restricted metadata/link-local IP %s (resolved from %q) is blocked", ipAddr.IP.String(), host)
			}
		}

		var lastErr error
		for _, ipAddr := range ips {
			conn, dialErr := baseDialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		return nil, lastErr
	}
}
