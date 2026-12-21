package subgen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	geositeCNRuleSetURL = "https://raw.githubusercontent.com/SagerNet/sing-geosite/rule-set/geosite-cn.srs"
	geoipCNRuleSetURL   = "https://raw.githubusercontent.com/SagerNet/sing-geoip/rule-set/geoip-cn.srs"
	urlTestEndpoint     = "https://www.gstatic.com/generate_204"
)

func renderSingbox(nodes []resolvedNode, rules *ProfileRulesConfig) (string, error) {
	proxyTags := make([]string, 0, len(nodes))
	validNodes := make([]resolvedNode, 0, len(nodes))
	renderedOutbounds := make([]any, 0, len(nodes)+4)

	// Reserve tag names to guarantee helper shadowtls outbound tags never collide.
	usedTags := map[string]struct{}{
		"proxy":    {},
		"auto":     {},
		"direct":   {},
		"🤖 AI 服务": {},
		"🎬 流媒体":   {},
		"💬 Telegram": {},
		"🍎 Apple":  {},
	}
	for _, rn := range nodes {
		usedTags[rn.Name] = struct{}{}
	}
	allocHelperTag := func(base string) string {
		cand := base + "-stls"
		if _, exists := usedTags[cand]; !exists {
			usedTags[cand] = struct{}{}
			return cand
		}
		for i := 2; ; i++ {
			c := fmt.Sprintf("%s-stls-%d", base, i)
			if _, exists := usedTags[c]; !exists {
				usedTags[c] = struct{}{}
				return c
			}
		}
	}

	for _, rn := range nodes {
		obs := buildSingboxOutbounds(rn, allocHelperTag)
		if len(obs) == 0 {
			continue
		}
		proxyTags = append(proxyTags, rn.Name)
		validNodes = append(validNodes, rn)
		for _, ob := range obs {
			renderedOutbounds = append(renderedOutbounds, ob)
		}
	}

	// Custom template injection when rules.CustomTemplate is provided.
	if rules != nil && strings.TrimSpace(rules.CustomTemplate) != "" {
		jsonItems := make([]string, 0, len(renderedOutbounds))
		for _, ob := range renderedOutbounds {
			var b bytes.Buffer
			e := json.NewEncoder(&b)
			e.SetEscapeHTML(false)
			e.SetIndent("", "  ")
			if err := e.Encode(ob); err != nil {
				return "", fmt.Errorf("subgen: marshal sing-box template outbound: %w", err)
			}
			jsonItems = append(jsonItems, strings.TrimSuffix(b.String(), "\n"))
		}
		return applyCustomTemplate(rules.CustomTemplate, strings.Join(jsonItems, ",\n"), strings.Join(proxyTags, ", ")), nil
	}

	// Legacy backward-compatible sing-box 1.12+ JSON when rules == nil.
	if rules == nil {
		outbounds := make([]any, 0, len(renderedOutbounds)+3)
		if len(proxyTags) > 0 {
			selectorMembers := make([]string, 0, len(proxyTags)+2)
			selectorMembers = append(selectorMembers, "auto")
			selectorMembers = append(selectorMembers, proxyTags...)
			selectorMembers = append(selectorMembers, "direct")

			outbounds = append(outbounds, map[string]any{
				"type":      "selector",
				"tag":       "proxy",
				"outbounds": selectorMembers,
				"default":   "auto",
			})
			outbounds = append(outbounds, map[string]any{
				"type":      "urltest",
				"tag":       "auto",
				"outbounds": proxyTags,
				"url":       urlTestEndpoint,
				"interval":  "5m",
				"tolerance": 50,
			})
		} else {
			outbounds = append(outbounds, map[string]any{
				"type":      "selector",
				"tag":       "proxy",
				"outbounds": []string{"direct"},
				"default":   "direct",
			})
		}

		outbounds = append(outbounds, renderedOutbounds...)
		outbounds = append(outbounds, map[string]any{
			"type": "direct",
			"tag":  "direct",
		})

		doc := map[string]any{
			"log": map[string]any{
				"level":     "info",
				"timestamp": true,
			},
			"dns": map[string]any{
				"servers": []any{
					map[string]any{
						"tag":    "dns-remote",
						"type":   "https",
						"server": "1.1.1.1",
						"detour": "proxy",
					},
					map[string]any{
						"tag":    "dns-direct",
						"type":   "https",
						"server": "223.5.5.5",
					},
					map[string]any{
						"tag":  "dns-local",
						"type": "local",
					},
				},
				"rules": []any{
					map[string]any{
						"rule_set": "geosite-cn",
						"server":   "dns-direct",
					},
				},
				"final": "dns-remote",
			},
			"inbounds": []any{
				map[string]any{
					"type":        "mixed",
					"tag":         "mixed-in",
					"listen":      "127.0.0.1",
					"listen_port": 7890,
				},
			},
			"outbounds": outbounds,
			"route": map[string]any{
				"rules": []any{
					map[string]any{
						"action": "sniff",
					},
					map[string]any{
						"protocol": "dns",
						"action":   "hijack-dns",
					},
					map[string]any{
						"ip_is_private": true,
						"outbound":      "direct",
					},
					map[string]any{
						"rule_set": []string{"geosite-cn", "geoip-cn"},
						"outbound": "direct",
					},
				},
				"rule_set": []any{
					map[string]any{
						"tag":             "geosite-cn",
						"type":            "remote",
						"format":          "binary",
						"url":             geositeCNRuleSetURL,
						"download_detour": "proxy",
					},
					map[string]any{
						"tag":             "geoip-cn",
						"type":            "remote",
						"format":          "binary",
						"url":             geoipCNRuleSetURL,
						"download_detour": "proxy",
					},
				},
				"final":                   "proxy",
				"auto_detect_interface":   true,
				"default_domain_resolver": "dns-direct",
			},
			"experimental": map[string]any{
				"cache_file": map[string]any{
					"enabled": true,
				},
			},
		}
		return marshalSingboxJSON(doc)
	}

	// Full sing-box 1.12+ client profile with visual rule presets, per-VPS urltest groups, and SagerNet .srs rule_sets.
	var vpsGroups []vpsGroup
	var vpsGroupNames []string
	if rules.EnableGroupByNode && len(validNodes) > 0 {
		vpsGroups = buildVPSGroups(validNodes, func(rn resolvedNode) string { return rn.Name }, "🖥 ", nil)
		for _, g := range vpsGroups {
			vpsGroupNames = append(vpsGroupNames, g.GroupName)
		}
	}

	outbounds := make([]any, 0, len(renderedOutbounds)+len(vpsGroups)+8)
	if len(proxyTags) > 0 {
		selectorMembers := make([]string, 0, len(proxyTags)+len(vpsGroupNames)+2)
		selectorMembers = append(selectorMembers, "auto")
		selectorMembers = append(selectorMembers, vpsGroupNames...)
		selectorMembers = append(selectorMembers, proxyTags...)
		selectorMembers = append(selectorMembers, "direct")

		outbounds = append(outbounds, map[string]any{
			"type":      "selector",
			"tag":       "proxy",
			"outbounds": selectorMembers,
			"default":   "auto",
		})
		outbounds = append(outbounds, map[string]any{
			"type":      "urltest",
			"tag":       "auto",
			"outbounds": proxyTags,
			"url":       urlTestEndpoint,
			"interval":  "5m",
			"tolerance": 50,
		})
	} else {
		outbounds = append(outbounds, map[string]any{
			"type":      "selector",
			"tag":       "proxy",
			"outbounds": []string{"direct"},
			"default":   "direct",
		})
	}

	for _, g := range vpsGroups {
		outbounds = append(outbounds, map[string]any{
			"type":      "urltest",
			"tag":       g.GroupName,
			"outbounds": g.Members,
			"url":       urlTestEndpoint,
			"interval":  "5m",
			"tolerance": 50,
		})
	}

	buildServiceGroup := func(tag string, directFirst bool) map[string]any {
		members := make([]string, 0, len(proxyTags)+len(vpsGroupNames)+3)
		if directFirst {
			members = append(members, "direct")
		}
		members = append(members, "proxy")
		if len(proxyTags) > 0 {
			members = append(members, "auto")
			members = append(members, vpsGroupNames...)
			members = append(members, proxyTags...)
		}
		if !directFirst {
			members = append(members, "direct")
		}
		def := "proxy"
		if directFirst {
			def = "direct"
		}
		return map[string]any{
			"type":      "selector",
			"tag":       tag,
			"outbounds": members,
			"default":   def,
		}
	}

	if rules.EnableAI {
		outbounds = append(outbounds, buildServiceGroup("🤖 AI 服务", false))
	}
	if rules.EnableStreaming {
		outbounds = append(outbounds, buildServiceGroup("🎬 流媒体", false))
	}
	if rules.EnableTelegram {
		outbounds = append(outbounds, buildServiceGroup("💬 Telegram", false))
	}
	if rules.EnableApple {
		outbounds = append(outbounds, buildServiceGroup("🍎 Apple", true))
	}

	outbounds = append(outbounds, renderedOutbounds...)
	outbounds = append(outbounds, map[string]any{
		"type": "direct",
		"tag":  "direct",
	})

	routeRules := []any{
		map[string]any{"action": "sniff"},
		map[string]any{"protocol": "dns", "action": "hijack-dns"},
	}

	// Map user CustomRules lines (DOMAIN, DOMAIN-SUFFIX, DOMAIN-KEYWORD, IP-CIDR) with highest priority.
	for _, line := range parseCustomRuleLines(rules.CustomRules) {
		if mapped := mapCustomRuleToSingbox(line); mapped != nil {
			routeRules = append(routeRules, mapped)
		}
	}

	routeRules = append(routeRules, map[string]any{
		"ip_is_private": true,
		"outbound":      "direct",
	})

	ruleSets := make([]any, 0, 12)
	addRuleSet := func(tag, rawURL string) {
		ruleSets = append(ruleSets, map[string]any{
			"tag":             tag,
			"type":            "remote",
			"format":          "binary",
			"url":             rawURL,
			"download_detour": "proxy",
		})
	}

	if rules.EnableAdBlock {
		addRuleSet("geosite-category-ads-all", singGeositeBase+"/geosite-category-ads-all.srs")
		routeRules = append(routeRules, map[string]any{
			"rule_set": []string{"geosite-category-ads-all"},
			"action":   "reject",
		})
	}
	if rules.EnableAI {
		addRuleSet("geosite-openai", singGeositeBase+"/geosite-openai.srs")
		addRuleSet("geosite-anthropic", singGeositeBase+"/geosite-anthropic.srs")
		addRuleSet("geosite-google-gemini", singGeositeBase+"/geosite-google-gemini.srs")
		routeRules = append(routeRules, map[string]any{
			"rule_set": []string{"geosite-openai", "geosite-anthropic", "geosite-google-gemini"},
			"outbound": "🤖 AI 服务",
		})
	}
	if rules.EnableStreaming {
		addRuleSet("geosite-youtube", singGeositeBase+"/geosite-youtube.srs")
		addRuleSet("geosite-netflix", singGeositeBase+"/geosite-netflix.srs")
		addRuleSet("geosite-disney", singGeositeBase+"/geosite-disney.srs")
		routeRules = append(routeRules, map[string]any{
			"rule_set": []string{"geosite-youtube", "geosite-netflix", "geosite-disney"},
			"outbound": "🎬 流媒体",
		})
	}
	if rules.EnableTelegram {
		addRuleSet("geosite-telegram", singGeositeBase+"/geosite-telegram.srs")
		routeRules = append(routeRules, map[string]any{
			"rule_set": []string{"geosite-telegram"},
			"outbound": "💬 Telegram",
		})
	}
	if rules.EnableApple {
		addRuleSet("geosite-apple", singGeositeBase+"/geosite-apple.srs")
		routeRules = append(routeRules, map[string]any{
			"rule_set": []string{"geosite-apple"},
			"outbound": "🍎 Apple",
		})
	}

	dnsRules := make([]any, 0, 1)
	if rules.EnableCNDirect {
		addRuleSet("geosite-cn", singGeositeBase+"/geosite-cn.srs")
		addRuleSet("geoip-cn", singGeoipBase+"/geoip-cn.srs")
		routeRules = append(routeRules, map[string]any{
			"rule_set": []string{"geosite-cn", "geoip-cn"},
			"outbound": "direct",
		})
		dnsRules = append(dnsRules, map[string]any{
			"rule_set": "geosite-cn",
			"server":   "dns-direct",
		})
	}

	finalOutbound := "proxy"
	if normalizeFinalPolicy(rules.FinalPolicy) == "direct" {
		finalOutbound = "direct"
	}

	doc := map[string]any{
		"log": map[string]any{
			"level":     "info",
			"timestamp": true,
		},
		"dns": map[string]any{
			"servers": []any{
				map[string]any{
					"tag":    "dns-remote",
					"type":   "https",
					"server": "1.1.1.1",
					"detour": "proxy",
				},
				map[string]any{
					"tag":    "dns-direct",
					"type":   "https",
					"server": "223.5.5.5",
				},
				map[string]any{
					"tag":  "dns-local",
					"type": "local",
				},
			},
			"rules": dnsRules,
			"final": "dns-remote",
		},
		"inbounds": []any{
			map[string]any{
				"type":        "mixed",
				"tag":         "mixed-in",
				"listen":      "127.0.0.1",
				"listen_port": 7890,
			},
		},
		"outbounds": outbounds,
		"route": map[string]any{
			"rules":                   routeRules,
			"rule_set":                ruleSets,
			"final":                   finalOutbound,
			"auto_detect_interface":   true,
			"default_domain_resolver": "dns-direct",
		},
		"experimental": map[string]any{
			"cache_file": map[string]any{
				"enabled": true,
			},
		},
	}

	return marshalSingboxJSON(doc)
}

func mapCustomRuleToSingbox(line string) map[string]any {
	parts := strings.Split(line, ",")
	if len(parts) < 3 {
		return nil
	}
	kind := strings.ToUpper(strings.TrimSpace(parts[0]))
	val := strings.TrimSpace(parts[1])
	policy := strings.TrimSpace(parts[2])
	if val == "" || policy == "" {
		return nil
	}

	rule := make(map[string]any)
	switch kind {
	case "DOMAIN":
		rule["domain"] = []string{val}
	case "DOMAIN-SUFFIX":
		rule["domain_suffix"] = []string{val}
	case "DOMAIN-KEYWORD":
		rule["domain_keyword"] = []string{val}
	case "IP-CIDR", "IP-CIDR6":
		rule["ip_cidr"] = []string{val}
	default:
		return nil
	}

	switch strings.ToUpper(policy) {
	case "DIRECT":
		rule["outbound"] = "direct"
	case "REJECT":
		rule["action"] = "reject"
	case "PROXY", "🚀 节点选择":
		rule["outbound"] = "proxy"
	default:
		rule["outbound"] = policy
	}
	return rule
}

func marshalSingboxJSON(doc map[string]any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return "", fmt.Errorf("subgen: marshal sing-box config: %w", err)
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func buildSingboxOutbounds(rn resolvedNode, allocHelperTag func(string) string) []map[string]any {
	switch rn.Protocol {
	case "vless":
		return []map[string]any{buildSingboxVLESS(rn)}
	case "hysteria2":
		return []map[string]any{buildSingboxHysteria2(rn)}
	case "tuic":
		return []map[string]any{buildSingboxTUIC(rn)}
	case "anytls":
		return []map[string]any{buildSingboxAnyTLS(rn)}
	case "shadowsocks":
		return []map[string]any{buildSingboxShadowsocks(rn)}
	case "trojan":
		return []map[string]any{buildSingboxTrojan(rn)}
	case "shadowtls":
		return buildSingboxShadowTLSPair(rn, allocHelperTag)
	case "snell":
		return []map[string]any{buildSingboxSnell(rn)}
	case "socks", "mixed":
		return []map[string]any{buildSingboxSocks(rn)}
	case "http":
		return []map[string]any{buildSingboxHTTP(rn)}
	default:
		return nil
	}
}

func buildSingboxVLESS(rn resolvedNode) map[string]any {
	s := rn.vless
	ob := map[string]any{
		"type":            "vless",
		"tag":             rn.Name,
		"server":          rn.Host,
		"server_port":     rn.Port,
		"uuid":            strings.TrimSpace(rn.Member.UUID),
		"packet_encoding": "xudp",
		"udp_fragment":    true,
	}
	if flow := applyVLESSFlow(s); flow != "" {
		ob["flow"] = flow
	}

	switch s.TLSMode {
	case "reality":
		sni := strings.TrimSpace(s.ServerName)
		if sni == "" {
			sni = strings.TrimSpace(s.RealityHandshakeServer)
		}
		realityObj := map[string]any{
			"enabled":    true,
			"public_key": strings.TrimSpace(s.RealityPublicKey),
		}
		if sid := firstShortID(s.RealityShortIDs); sid != "" {
			realityObj["short_id"] = sid
		}
		tlsObj := map[string]any{
			"enabled": true,
			"utls": map[string]any{
				"enabled":     true,
				"fingerprint": "chrome",
			},
			"reality": realityObj,
		}
		if sni != "" {
			tlsObj["server_name"] = sni
		}
		ob["tls"] = tlsObj
	case "tls":
		tlsObj := map[string]any{
			"enabled":     true,
			"server_name": resolveSNI(rn, s.ServerName),
			"utls": map[string]any{
				"enabled":     true,
				"fingerprint": "chrome",
			},
		}
		if rn.CertSelfSigned {
			tlsObj["insecure"] = true
		}
		ob["tls"] = tlsObj
	}

	if tr := buildSingboxTransport(s.Transport, s.WSPath, s.WSHost, s.GRPCServiceName); tr != nil {
		ob["transport"] = tr
	}
	return ob
}

func buildSingboxHysteria2(rn resolvedNode) map[string]any {
	s := rn.hy2
	tlsObj := map[string]any{
		"enabled":     true,
		"server_name": resolveSNI(rn, ""),
	}
	if rn.CertSelfSigned {
		tlsObj["insecure"] = true
	}

	ob := map[string]any{
		"type":         "hysteria2",
		"tag":          rn.Name,
		"server":       rn.Host,
		"server_port":  rn.Port,
		"password":     strings.TrimSpace(rn.Member.Password),
		"udp_fragment": true,
		"tls":          tlsObj,
	}
	if ports := normalizePortRanges(s.ServerPorts, ":"); len(ports) > 0 {
		ob["server_ports"] = ports
	}
	// When the server enforces BBR (ignore_client_bandwidth), omit client Brutal up/down
	// targets so weak-network/mobile clients also negotiate BBR instead of self-congesting.
	if !s.IgnoreClientBandwidth {
		if s.UpMbps > 0 {
			ob["up_mbps"] = s.UpMbps
		}
		if s.DownMbps > 0 {
			ob["down_mbps"] = s.DownMbps
		}
	}
	if obfsPw := strings.TrimSpace(s.ObfsPassword); obfsPw != "" {
		ob["obfs"] = map[string]any{
			"type":     "salamander",
			"password": obfsPw,
		}
	}
	return ob
}

func buildSingboxTUIC(rn resolvedNode) map[string]any {
	s := rn.tuic
	tlsObj := map[string]any{
		"enabled":     true,
		"server_name": resolveSNI(rn, ""),
		"alpn":        []string{"h3"},
	}
	if rn.CertSelfSigned {
		tlsObj["insecure"] = true
	}

	ob := map[string]any{
		"type":               "tuic",
		"tag":                rn.Name,
		"server":             rn.Host,
		"server_port":        rn.Port,
		"uuid":               strings.TrimSpace(rn.Member.UUID),
		"password":           strings.TrimSpace(rn.Member.Password),
		"congestion_control": s.CongestionControl,
		"udp_relay_mode":     "native",
		"udp_fragment":       true,
		"tls":                tlsObj,
	}
	if s.ZeroRTTHandshake {
		ob["zero_rtt_handshake"] = true
	}
	if hb := strings.TrimSpace(s.Heartbeat); hb != "" {
		ob["heartbeat"] = hb
	}
	return ob
}

func buildSingboxAnyTLS(rn resolvedNode) map[string]any {
	tlsObj := map[string]any{
		"enabled":     true,
		"server_name": resolveSNI(rn, ""),
	}
	if rn.CertSelfSigned {
		tlsObj["insecure"] = true
	}

	return map[string]any{
		"type":        "anytls",
		"tag":         rn.Name,
		"server":      rn.Host,
		"server_port": rn.Port,
		"password":    strings.TrimSpace(rn.Member.Password),
		"tls":         tlsObj,
	}
}

func buildSingboxShadowsocks(rn resolvedNode) map[string]any {
	ob := map[string]any{
		"type":        "shadowsocks",
		"tag":         rn.Name,
		"server":      rn.Host,
		"server_port": rn.Port,
		"method":      rn.ss.Method,
		"password":    resolveSSPassword(rn.ss.Method, rn.ss.ServerPassword, rn.Member),
	}
	if rn.ss.Network == "tcp" || rn.ss.Network == "udp" {
		ob["network"] = rn.ss.Network
	}
	if rn.ss.Network != "tcp" {
		ob["udp_fragment"] = true
	}
	return ob
}

func buildSingboxTrojan(rn resolvedNode) map[string]any {
	s := rn.trojan
	tlsObj := map[string]any{
		"enabled":     true,
		"server_name": resolveSNI(rn, s.ServerName),
	}
	if rn.CertSelfSigned {
		tlsObj["insecure"] = true
	}

	ob := map[string]any{
		"type":         "trojan",
		"tag":          rn.Name,
		"server":       rn.Host,
		"server_port":  rn.Port,
		"password":     strings.TrimSpace(rn.Member.Password),
		"udp_fragment": true,
		"tls":          tlsObj,
	}
	if tr := buildSingboxTransport(s.Transport, s.WSPath, s.WSHost, s.GRPCServiceName); tr != nil {
		ob["transport"] = tr
	}
	return ob
}

func buildSingboxShadowTLSPair(rn resolvedNode, allocHelperTag func(string) string) []map[string]any {
	s := rn.shadowtls
	stlsTag := allocHelperTag(rn.Name)
	hsServer := strings.TrimSpace(s.HandshakeServer)
	if hsServer == "" {
		hsServer = rn.Host
	}

	outer := map[string]any{
		"type":        "shadowtls",
		"tag":         stlsTag,
		"server":      rn.Host,
		"server_port": rn.Port,
		"version":     3,
		"password":    strings.TrimSpace(rn.Member.Password),
		"tls": map[string]any{
			"enabled":     true,
			"server_name": hsServer,
			"utls": map[string]any{
				"enabled":     true,
				"fingerprint": "chrome",
			},
		},
	}

	var inner map[string]any
	if s.DetourProtocol == "vless" {
		inner = map[string]any{
			"type":   "vless",
			"tag":    rn.Name,
			"detour": stlsTag,
			"uuid":   strings.TrimSpace(rn.Member.UUID),
		}
	} else {
		inner = map[string]any{
			"type":     "shadowsocks",
			"tag":      rn.Name,
			"detour":   stlsTag,
			"method":   s.SSMethod,
			"password": resolveSSPassword(s.SSMethod, s.SSServerPassword, rn.Member),
		}
	}

	return []map[string]any{inner, outer}
}

func buildSingboxSnell(rn resolvedNode) map[string]any {
	s := rn.snell
	// Per official sing-box documentation, Snell outbound only accepts version 4 or 6
	// (Snell v5 uses the v4 client wire protocol).
	ob := map[string]any{
		"type":        "snell",
		"tag":         rn.Name,
		"server":      rn.Host,
		"server_port": rn.Port,
		"version":     4,
		"psk":         strings.TrimSpace(s.PSK),
	}
	if s.ObfsMode == "http" {
		ob["obfs_mode"] = "http"
	}
	return ob
}

func buildSingboxSocks(rn resolvedNode) map[string]any {
	ob := map[string]any{
		"type":        "socks",
		"tag":         rn.Name,
		"server":      rn.Host,
		"server_port": rn.Port,
		"version":     "5",
	}
	if rn.local.AuthEnabled && strings.TrimSpace(rn.Member.Name) != "" {
		ob["username"] = strings.TrimSpace(rn.Member.Name)
		ob["password"] = strings.TrimSpace(rn.Member.Password)
	}
	return ob
}

func buildSingboxHTTP(rn resolvedNode) map[string]any {
	ob := map[string]any{
		"type":        "http",
		"tag":         rn.Name,
		"server":      rn.Host,
		"server_port": rn.Port,
	}
	if rn.local.AuthEnabled && strings.TrimSpace(rn.Member.Name) != "" {
		ob["username"] = strings.TrimSpace(rn.Member.Name)
		ob["password"] = strings.TrimSpace(rn.Member.Password)
	}
	return ob
}

func buildSingboxTransport(transport, wsPath, wsHost, grpcSvc string) map[string]any {
	switch transport {
	case "ws":
		p := strings.TrimSpace(wsPath)
		if p == "" {
			p = "/"
		}
		tr := map[string]any{
			"type": "ws",
			"path": p,
		}
		if h := strings.TrimSpace(wsHost); h != "" {
			tr["headers"] = map[string]any{"Host": h}
		}
		return tr
	case "httpupgrade":
		p := strings.TrimSpace(wsPath)
		if p == "" {
			p = "/"
		}
		tr := map[string]any{
			"type": "httpupgrade",
			"path": p,
		}
		if h := strings.TrimSpace(wsHost); h != "" {
			tr["host"] = h
		}
		return tr
	case "grpc":
		svc := strings.TrimSpace(grpcSvc)
		if svc == "" {
			svc = "grpc"
		}
		return map[string]any{
			"type":         "grpc",
			"service_name": svc,
		}
	default:
		return nil
	}
}
