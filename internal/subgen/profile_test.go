package subgen

import (
	"encoding/json"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func sampleMultiNodeProfileInput() RenderInput {
	return RenderInput{
		InstanceID: "cluster-prod",
		Member: MemberCred{
			ID:       1,
			Name:     "alice",
			UUID:     "11111111-2222-3333-4444-555555555555",
			Password: "secret-password",
		},
		Nodes: []NodeEndpoint{
			{NodeID: 1, NodeName: "hw-sg", PublicIPv4: "188.239.22.220"},
			{NodeID: 2, NodeName: "gcp-us", PublicIPv4: "35.212.210.56"},
		},
		Inbounds: []InboundEntry{
			{
				ID:         1,
				NodeID:     1,
				Name:       "VLESS Reality",
				Tag:        "vless-1",
				Protocol:   "vless",
				ListenPort: 443,
				Settings:   json.RawMessage(`{"tls_mode":"reality","flow":"xtls-rprx-vision","transport":"tcp","reality_handshake_server":"www.microsoft.com","reality_public_key":"PUBKEY123","reality_short_ids":["abcd"]}`),
			},
			{
				ID:             2,
				NodeID:         1,
				Name:           "Hy2",
				Tag:            "hy2-1",
				Protocol:       "hysteria2",
				ListenPort:     26443,
				CertSelfSigned: true,
				CertDomains:    []string{"www.bing.com"},
				Settings:       json.RawMessage(`{"server_ports":"20000:40000"}`),
			},
			{
				ID:         3,
				NodeID:     1,
				Name:       "Snell v5",
				Tag:        "snell-1",
				Protocol:   "snell",
				ListenPort: 26500,
				Settings:   json.RawMessage(`{"version":5,"psk":"SnellKey31Chars0123456789abcdef","obfs_mode":"none","udp":true}`),
			},
			{
				ID:             4,
				NodeID:         2,
				Name:           "AnyTLS",
				Tag:            "anytls-2",
				Protocol:       "anytls",
				ListenPort:     8443,
				CertSelfSigned: true,
				CertDomains:    []string{"www.bing.com"},
			},
		},
	}
}

func TestV140RenderLoonFullProfileAndCustomRules(t *testing.T) {
	in := sampleMultiNodeProfileInput()
	rules := DefaultProfileRules()
	rules.CustomRules = "# comment ignored\nDOMAIN-SUFFIX,my-corp.internal,DIRECT\nDOMAIN,ai.custom.example,🤖 AI 服务\n"
	in.Rules = &rules

	out, err := Render(in, "loon")
	if err != nil {
		t.Fatalf("Render(loon) failed: %v", err)
	}
	if out.Format != "loon" || out.ContentType != "text/plain; charset=utf-8" || !strings.HasSuffix(out.Filename, "-loon.conf") {
		t.Fatalf("unexpected loon output metadata: %+v", out)
	}
	if len(out.Nodes) != 4 {
		t.Fatalf("expected 4 nodes, got %d", len(out.Nodes))
	}

	c := out.Content
	for _, want := range []string{
		"[General]",
		"proxy-test-url = http://www.gstatic.com/generate_204",
		"dns-server = system, 223.5.5.5, 119.29.29.29, 1.1.1.1",
		"[Proxy]",
		`[hw-sg] VLESS Reality = VLESS, 188.239.22.220, 443`,
		`[hw-sg] Hy2 = Hysteria2, 188.239.22.220, 26443`,
		`[hw-sg] Snell v5 = Snell, 188.239.22.220, 26500, "SnellKey31Chars0123456789abcdef", version=5, udp=true`,
		`[gcp-us] AnyTLS = AnyTLS, 35.212.210.56, 8443`,
		"[Proxy Group]",
		"🚀 节点选择 = select, ♻️ 自动测速, 🖥 hw-sg, 🖥 gcp-us,",
		"♻️ 自动测速 = url-test,",
		"🖥 hw-sg = url-test, [hw-sg] VLESS Reality, [hw-sg] Hy2, [hw-sg] Snell v5,",
		"🖥 gcp-us = url-test, [gcp-us] AnyTLS,",
		"🤖 AI 服务 = select, 🚀 节点选择,",
		"🎬 流媒体 = select, 🚀 节点选择,",
		"💬 Telegram = select, 🚀 节点选择,",
		"🍎 Apple = select, DIRECT, 🚀 节点选择,",
		"[Remote Rule]",
		"AdvertisingLite/AdvertisingLite.list",
		"OpenAI/OpenAI.list",
		"Claude/Claude.list",
		"Gemini/Gemini.list",
		"YouTube/YouTube.list",
		"Netflix/Netflix.list",
		"Disney/Disney.list",
		"Telegram/Telegram.list",
		"Apple/Apple.list",
		"ChinaMax/ChinaMax_Domain.list",
		"[Rule]",
		"DOMAIN-SUFFIX,my-corp.internal,DIRECT",
		"DOMAIN,ai.custom.example,🤖 AI 服务",
		"GEOIP, CN, DIRECT",
		"FINAL, 🚀 节点选择",
	} {
		if !strings.Contains(c, want) {
			t.Errorf("Loon full profile missing %q:\n%s", want, c)
		}
	}

	// Custom rules must appear BEFORE LAN IP-CIDR & FINAL rules.
	if strings.Index(c, "DOMAIN-SUFFIX,my-corp.internal,DIRECT") > strings.Index(c, "IP-CIDR, 127.0.0.0/8, DIRECT") {
		t.Errorf("expected custom rules before LAN IP-CIDR rules")
	}

	// Verify toggling rules off + FinalPolicy="direct".
	minRules := ProfileRulesConfig{
		EnableGroupByNode: false,
		EnableAI:          false,
		EnableStreaming:   false,
		EnableTelegram:    false,
		EnableApple:       false,
		EnableAdBlock:     false,
		EnableCNDirect:    false,
		FinalPolicy:       "direct",
	}
	in.Rules = &minRules
	minOut, err := Render(in, "loon")
	if err != nil {
		t.Fatalf("Render(loon minimal) failed: %v", err)
	}
	for _, forbidden := range []string{"🖥 hw-sg", "🤖 AI 服务", "[Remote Rule]", "GEOIP, CN, DIRECT", "FINAL, 🚀 节点选择"} {
		if strings.Contains(minOut.Content, forbidden) {
			t.Errorf("minimal Loon profile should not contain %q", forbidden)
		}
	}
	if !strings.Contains(minOut.Content, "FINAL, DIRECT") {
		t.Errorf("expected FINAL, DIRECT in minimal Loon profile")
	}
}

func TestV140RenderClashAndSingboxWithProfileRules(t *testing.T) {
	in := sampleMultiNodeProfileInput()
	rules := DefaultProfileRules()
	rules.CustomRules = "DOMAIN-SUFFIX,corp.example,DIRECT\nDOMAIN-KEYWORD,secretai,🤖 AI 服务\nIP-CIDR,8.8.4.4/32,REJECT\n"
	in.Rules = &rules

	// 1. Clash Mihomo with full rules + rule-providers
	clashOut, err := Render(in, "clash")
	if err != nil {
		t.Fatalf("Render(clash with rules) failed: %v", err)
	}
	var clashDoc struct {
		Proxies       []map[string]any             `yaml:"proxies"`
		ProxyGroups   []clashProxyGroup            `yaml:"proxy-groups"`
		RuleProviders map[string]clashRuleProvider `yaml:"rule-providers"`
		Rules         []string                     `yaml:"rules"`
	}
	if err := yaml.Unmarshal([]byte(clashOut.Content), &clashDoc); err != nil {
		t.Fatalf("invalid clash yaml: %v\n%s", err, clashOut.Content)
	}
	if len(clashDoc.Proxies) != 4 {
		t.Fatalf("expected 4 clash proxies, got %d", len(clashDoc.Proxies))
	}
	groupNames := make(map[string]bool)
	for _, g := range clashDoc.ProxyGroups {
		groupNames[g.Name] = true
	}
	for _, want := range []string{"🚀 节点选择", "♻️ 自动选择", "🖥 hw-sg", "🖥 gcp-us", "🤖 AI 服务", "🎬 流媒体", "💬 Telegram", "🍎 Apple"} {
		if !groupNames[want] {
			t.Errorf("clash proxy-groups missing %q (got %+v)", want, groupNames)
		}
	}
	for _, prov := range []string{"adblock", "openai", "claude", "gemini", "youtube", "netflix", "disney", "telegram", "apple", "lan", "china_max"} {
		if _, ok := clashDoc.RuleProviders[prov]; !ok {
			t.Errorf("clash rule-providers missing %q", prov)
		}
	}
	if len(clashDoc.Rules) == 0 || clashDoc.Rules[0] != "DOMAIN-SUFFIX,corp.example,DIRECT" {
		t.Errorf("expected custom rule first in clash rules, got %v", clashDoc.Rules)
	}
	if clashDoc.Rules[len(clashDoc.Rules)-1] != "MATCH,🚀 节点选择" {
		t.Errorf("expected MATCH,🚀 节点选择 last, got %v", clashDoc.Rules[len(clashDoc.Rules)-1])
	}

	// 2. sing-box 1.12+ with full rules + SagerNet .srs rule_sets + reject action
	sbOut, err := Render(in, "singbox")
	if err != nil {
		t.Fatalf("Render(singbox with rules) failed: %v", err)
	}
	var sbDoc map[string]any
	if err := json.Unmarshal([]byte(sbOut.Content), &sbDoc); err != nil {
		t.Fatalf("invalid singbox json: %v\n%s", err, sbOut.Content)
	}
	obs := sbDoc["outbounds"].([]any)
	obTags := make(map[string]bool)
	for _, o := range obs {
		obTags[o.(map[string]any)["tag"].(string)] = true
	}
	for _, want := range []string{"proxy", "auto", "🖥 hw-sg", "🖥 gcp-us", "🤖 AI 服务", "🎬 流媒体", "💬 Telegram", "🍎 Apple", "direct"} {
		if !obTags[want] {
			t.Errorf("singbox outbounds missing %q", want)
		}
	}
	route := sbDoc["route"].(map[string]any)
	ruleSets := route["rule_set"].([]any)
	rsTags := make(map[string]bool)
	for _, rs := range ruleSets {
		rsTags[rs.(map[string]any)["tag"].(string)] = true
	}
	for _, want := range []string{"geosite-category-ads-all", "geosite-openai", "geosite-anthropic", "geosite-google-gemini", "geosite-youtube", "geosite-netflix", "geosite-disney", "geosite-telegram", "geosite-apple", "geosite-cn", "geoip-cn"} {
		if !rsTags[want] {
			t.Errorf("singbox route.rule_set missing %q", want)
		}
	}

	hasRejectAd, hasCustomDomainSuffix, hasCustomIPReject := false, false, false
	for _, r := range route["rules"].([]any) {
		rm := r.(map[string]any)
		if rm["action"] == "reject" {
			if rs, ok := rm["rule_set"].([]any); ok && len(rs) == 1 && rs[0] == "geosite-category-ads-all" {
				hasRejectAd = true
			}
			if ips, ok := rm["ip_cidr"].([]any); ok && len(ips) == 1 && ips[0] == "8.8.4.4/32" {
				hasCustomIPReject = true
			}
		}
		if ds, ok := rm["domain_suffix"].([]any); ok && len(ds) == 1 && ds[0] == "corp.example" && rm["outbound"] == "direct" {
			hasCustomDomainSuffix = true
		}
	}
	if !hasRejectAd || !hasCustomDomainSuffix || !hasCustomIPReject {
		t.Errorf("singbox route.rules missing expected mapped rules: rejectAd=%v customDomain=%v customIPReject=%v",
			hasRejectAd, hasCustomDomainSuffix, hasCustomIPReject)
	}

	// Verify EnableCNDirect=false omits geosite-cn from dns.rules too (prevents dangling rule_set reference).
	rules.EnableCNDirect = false
	rules.FinalPolicy = "direct"
	in.Rules = &rules
	sbNoCN, err := Render(in, "singbox")
	if err != nil {
		t.Fatalf("Render(singbox no CN) failed: %v", err)
	}
	var sbNoCNDoc map[string]any
	_ = json.Unmarshal([]byte(sbNoCN.Content), &sbNoCNDoc)
	if sbNoCNDoc["route"].(map[string]any)["final"] != "direct" {
		t.Errorf("expected route.final=direct")
	}
	if len(sbNoCNDoc["dns"].(map[string]any)["rules"].([]any)) != 0 {
		t.Errorf("expected empty dns.rules when EnableCNDirect=false so geosite-cn is not referenced")
	}
}

func TestV140CustomTemplateInjectionAllFormats(t *testing.T) {
	in := sampleMultiNodeProfileInput()

	// 1. Loon custom template
	in.Rules = &ProfileRulesConfig{
		CustomTemplate: "[Proxy]\n{{PROXIES}}\n\n[Proxy Group]\nMyProxy = select, {{PROXY_NAMES}}, DIRECT\n",
	}
	loonOut, err := Render(in, "loon")
	if err != nil {
		t.Fatalf("Loon custom template failed: %v", err)
	}
	if !strings.Contains(loonOut.Content, `[hw-sg] Snell v5 = Snell,`) ||
		!strings.Contains(loonOut.Content, "MyProxy = select, [hw-sg] VLESS Reality, [hw-sg] Hy2, [hw-sg] Snell v5, [gcp-us] AnyTLS, DIRECT") {
		t.Errorf("unexpected Loon template output:\n%s", loonOut.Content)
	}

	// 2. Clash custom template (preserves YAML indentation)
	in.Rules = &ProfileRulesConfig{
		CustomTemplate: "proxies:\n  {{PROXIES}}\n# names: {{PROXY_NAMES}}\n",
	}
	clashOut, err := Render(in, "clash")
	if err != nil {
		t.Fatalf("Clash custom template failed: %v", err)
	}
	var parsedClash map[string]any
	if err := yaml.Unmarshal([]byte(clashOut.Content), &parsedClash); err != nil {
		t.Fatalf("Clash template produced invalid YAML: %v\n%s", err, clashOut.Content)
	}
	if len(parsedClash["proxies"].([]any)) != 4 {
		t.Errorf("expected 4 proxies in Clash custom template, got %d", len(parsedClash["proxies"].([]any)))
	}

	// 3. sing-box custom template
	in.Rules = &ProfileRulesConfig{
		CustomTemplate: "{\n  \"outbounds\": [\n    {{PROXIES}},\n    {\"type\": \"direct\", \"tag\": \"direct\"}\n  ]\n}\n",
	}
	sbOut, err := Render(in, "singbox")
	if err != nil {
		t.Fatalf("sing-box custom template failed: %v", err)
	}
	var parsedSB map[string]any
	if err := json.Unmarshal([]byte(sbOut.Content), &parsedSB); err != nil {
		t.Fatalf("sing-box template produced invalid JSON: %v\n%s", err, sbOut.Content)
	}
	if len(parsedSB["outbounds"].([]any)) != 5 {
		t.Errorf("expected 5 outbounds in sing-box custom template, got %d", len(parsedSB["outbounds"].([]any)))
	}
}
