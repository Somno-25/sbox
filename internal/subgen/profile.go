package subgen

import (
	"fmt"
	"strings"
)

const (
	loonProxyTestURL    = "http://www.gstatic.com/generate_204"
	loonInternetTestURL = "http://www.apple.com/library/test/success.html"

	loonRuleBase  = "https://raw.githubusercontent.com/blackmatrix7/ios_rule_script/master/rule/Loon"
	clashRuleBase = "https://raw.githubusercontent.com/blackmatrix7/ios_rule_script/master/rule/Clash"

	singGeositeBase = "https://raw.githubusercontent.com/SagerNet/sing-geosite/rule-set"
	singGeoipBase   = "https://raw.githubusercontent.com/SagerNet/sing-geoip/rule-set"
)

// ProfileRulesConfig controls full client profile generation (proxy groups, remote rulesets,
// custom rules, and optional custom template injection) for Loon, Clash, and sing-box.
type ProfileRulesConfig struct {
	EnableGroupByNode bool   `json:"enable_group_by_node"`
	EnableAI          bool   `json:"enable_ai"`
	EnableStreaming   bool   `json:"enable_streaming"`
	EnableTelegram    bool   `json:"enable_telegram"`
	EnableApple       bool   `json:"enable_apple"`
	EnableAdBlock     bool   `json:"enable_adblock"`
	EnableCNDirect    bool   `json:"enable_cn_direct"`
	FinalPolicy       string `json:"final_policy"` // "proxy" (default) | "direct"
	CustomRules       string `json:"custom_rules,omitempty"`
	CustomTemplate    string `json:"custom_template,omitempty"`
	CustomTemplateURL string `json:"custom_template_url,omitempty"`
}

// DefaultProfileRules returns the recommended default client profile rules configuration.
func DefaultProfileRules() ProfileRulesConfig {
	return ProfileRulesConfig{
		EnableGroupByNode: true,
		EnableAI:          true,
		EnableStreaming:   true,
		EnableTelegram:    true,
		EnableApple:       true,
		EnableAdBlock:     true,
		EnableCNDirect:    true,
		FinalPolicy:       "proxy",
	}
}

type vpsGroup struct {
	NodeName  string
	GroupName string
	Members   []string
}

func normalizeFinalPolicy(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "direct") {
		return "direct"
	}
	return "proxy"
}

func parseCustomRuleLines(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "//") || strings.HasPrefix(t, ";") {
			continue
		}
		out = append(out, t)
	}
	return out
}

func buildVPSGroups(nodes []resolvedNode, nameFn func(resolvedNode) string, groupPrefix string, sanitizeNode func(string) string) []vpsGroup {
	order := make([]string, 0)
	byNode := make(map[string]*vpsGroup)
	for _, rn := range nodes {
		memberName := nameFn(rn)
		if memberName == "" {
			continue
		}
		nodeKey := strings.TrimSpace(rn.NodeName)
		if nodeKey == "" {
			nodeKey = "local"
		}
		displayNode := nodeKey
		if sanitizeNode != nil {
			displayNode = sanitizeNode(nodeKey)
		}
		grp, exists := byNode[nodeKey]
		if !exists {
			grp = &vpsGroup{
				NodeName:  nodeKey,
				GroupName: groupPrefix + displayNode,
			}
			byNode[nodeKey] = grp
			order = append(order, nodeKey)
		}
		grp.Members = append(grp.Members, memberName)
	}
	out := make([]vpsGroup, 0, len(order))
	for _, k := range order {
		if g := byNode[k]; len(g.Members) > 0 {
			out = append(out, *g)
		}
	}
	return out
}

// applyCustomTemplate injects proxiesBlock into {{PROXIES}} (preserving leading indentation
// when {{PROXIES}} is preceded by spaces/tabs on its line) and proxyNamesCSV into {{PROXY_NAMES}}.
func applyCustomTemplate(tpl, proxiesBlock, proxyNamesCSV string) string {
	out := strings.ReplaceAll(tpl, "\r\n", "\n")

	if strings.Contains(out, "{{PROXIES}}") {
		lines := strings.Split(out, "\n")
		for i, line := range lines {
			if !strings.Contains(line, "{{PROXIES}}") {
				continue
			}
			idx := strings.Index(line, "{{PROXIES}}")
			prefix := line[:idx]
			if strings.TrimSpace(prefix) == "" && prefix != "" && proxiesBlock != "" {
				indented := indentBlock(proxiesBlock, prefix)
				lines[i] = indented + line[idx+len("{{PROXIES}}"):]
			} else {
				lines[i] = strings.ReplaceAll(line, "{{PROXIES}}", proxiesBlock)
			}
		}
		out = strings.Join(lines, "\n")
	}

	out = strings.ReplaceAll(out, "{{PROXY_NAMES}}", proxyNamesCSV)
	return out
}

func indentBlock(block, indent string) string {
	parts := strings.Split(block, "\n")
	for i, p := range parts {
		if p != "" {
			parts[i] = indent + p
		}
	}
	return strings.Join(parts, "\n")
}

// renderLoonProfile compiles a complete Loon 3.x `.conf` profile including [General], [Proxy],
// [Proxy Group], [Remote Rule], and [Rule], or injects proxies into rules.CustomTemplate.
func renderLoonProfile(nodes []resolvedNode, rules *ProfileRulesConfig) string {
	r := DefaultProfileRules()
	if rules != nil {
		r = *rules
	}

	validNodes := make([]resolvedNode, 0, len(nodes))
	proxyLines := make([]string, 0, len(nodes))
	proxyNames := make([]string, 0, len(nodes))
	for _, rn := range nodes {
		line := renderLoonLine(rn)
		if line == "" {
			continue
		}
		validNodes = append(validNodes, rn)
		proxyLines = append(proxyLines, line)
		proxyNames = append(proxyNames, sanitizeLoonName(rn.Name))
	}

	if tpl := strings.TrimSpace(r.CustomTemplate); tpl != "" {
		return applyCustomTemplate(r.CustomTemplate, strings.Join(proxyLines, "\n"), strings.Join(proxyNames, ", "))
	}

	var vpsGroups []vpsGroup
	var vpsGroupNames []string
	if r.EnableGroupByNode && len(validNodes) > 0 {
		vpsGroups = buildVPSGroups(validNodes, func(rn resolvedNode) string {
			return sanitizeLoonName(rn.Name)
		}, "🖥 ", sanitizeLoonName)
		for _, g := range vpsGroups {
			vpsGroupNames = append(vpsGroupNames, g.GroupName)
		}
	}

	var b strings.Builder

	// [General]
	b.WriteString("[General]\n")
	b.WriteString("proxy-test-url = " + loonProxyTestURL + "\n")
	b.WriteString("internet-test-url = " + loonInternetTestURL + "\n")
	b.WriteString("test-timeout = 3\n")
	b.WriteString("ip-mode = dual\n")
	b.WriteString("ipv6 = true\n")
	b.WriteString("skip-proxy = 192.168.0.0/16, 10.0.0.0/8, 172.16.0.0/12, localhost, *.local, timestamp.apple.com\n")
	b.WriteString("bypass-tun = 192.168.0.0/16, 10.0.0.0/8, 172.16.0.0/12, 100.64.0.0/10, 127.0.0.0/8\n")
	b.WriteString("dns-server = system, 223.5.5.5, 119.29.29.29, 1.1.1.1\n\n")

	// [Proxy]
	b.WriteString("[Proxy]\n")
	for _, line := range proxyLines {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')

	// [Proxy Group]
	b.WriteString("[Proxy Group]\n")
	if len(proxyNames) > 0 {
		mainChoices := make([]string, 0, len(proxyNames)+len(vpsGroupNames)+2)
		mainChoices = append(mainChoices, "♻️ 自动测速")
		mainChoices = append(mainChoices, vpsGroupNames...)
		mainChoices = append(mainChoices, proxyNames...)
		mainChoices = append(mainChoices, "DIRECT")
		fmt.Fprintf(&b, "🚀 节点选择 = select, %s\n", strings.Join(mainChoices, ", "))
		fmt.Fprintf(&b, "♻️ 自动测速 = url-test, %s, url=%s, interval=300, tolerance=50\n",
			strings.Join(proxyNames, ", "), loonProxyTestURL)
	} else {
		b.WriteString("🚀 节点选择 = select, DIRECT\n")
		b.WriteString("♻️ 自动测速 = select, DIRECT\n")
	}

	for _, g := range vpsGroups {
		fmt.Fprintf(&b, "%s = url-test, %s, url=%s, interval=300, tolerance=50\n",
			g.GroupName, strings.Join(g.Members, ", "), loonProxyTestURL)
	}

	buildServiceChoices := func(directFirst bool) string {
		choices := make([]string, 0, len(proxyNames)+len(vpsGroupNames)+3)
		if directFirst {
			choices = append(choices, "DIRECT")
		}
		choices = append(choices, "🚀 节点选择")
		if len(proxyNames) > 0 {
			choices = append(choices, "♻️ 自动测速")
			choices = append(choices, vpsGroupNames...)
			choices = append(choices, proxyNames...)
		}
		if !directFirst {
			choices = append(choices, "DIRECT")
		}
		return strings.Join(choices, ", ")
	}

	if r.EnableAI {
		fmt.Fprintf(&b, "🤖 AI 服务 = select, %s\n", buildServiceChoices(false))
	}
	if r.EnableStreaming {
		fmt.Fprintf(&b, "🎬 流媒体 = select, %s\n", buildServiceChoices(false))
	}
	if r.EnableTelegram {
		fmt.Fprintf(&b, "💬 Telegram = select, %s\n", buildServiceChoices(false))
	}
	if r.EnableApple {
		fmt.Fprintf(&b, "🍎 Apple = select, %s\n", buildServiceChoices(true))
	}
	b.WriteByte('\n')

	// [Remote Rule]
	var remoteRules []string
	if r.EnableAdBlock {
		remoteRules = append(remoteRules, fmt.Sprintf("%s/AdvertisingLite/AdvertisingLite.list, policy=REJECT, tag=AdvertisingLite, enabled=true", loonRuleBase))
	}
	if r.EnableAI {
		remoteRules = append(remoteRules,
			fmt.Sprintf("%s/OpenAI/OpenAI.list, policy=🤖 AI 服务, tag=OpenAI, enabled=true", loonRuleBase),
			fmt.Sprintf("%s/Claude/Claude.list, policy=🤖 AI 服务, tag=Claude, enabled=true", loonRuleBase),
			fmt.Sprintf("%s/Gemini/Gemini.list, policy=🤖 AI 服务, tag=Gemini, enabled=true", loonRuleBase),
		)
	}
	if r.EnableStreaming {
		remoteRules = append(remoteRules,
			fmt.Sprintf("%s/YouTube/YouTube.list, policy=🎬 流媒体, tag=YouTube, enabled=true", loonRuleBase),
			fmt.Sprintf("%s/Netflix/Netflix.list, policy=🎬 流媒体, tag=Netflix, enabled=true", loonRuleBase),
			fmt.Sprintf("%s/Disney/Disney.list, policy=🎬 流媒体, tag=Disney, enabled=true", loonRuleBase),
		)
	}
	if r.EnableTelegram {
		remoteRules = append(remoteRules, fmt.Sprintf("%s/Telegram/Telegram.list, policy=💬 Telegram, tag=Telegram, enabled=true", loonRuleBase))
	}
	if r.EnableApple {
		remoteRules = append(remoteRules, fmt.Sprintf("%s/Apple/Apple.list, policy=🍎 Apple, tag=Apple, enabled=true", loonRuleBase))
	}
	if r.EnableCNDirect {
		remoteRules = append(remoteRules,
			fmt.Sprintf("%s/Lan/Lan.list, policy=DIRECT, tag=Lan, enabled=true", loonRuleBase),
			fmt.Sprintf("%s/ChinaMax/ChinaMax_Domain.list, policy=DIRECT, tag=ChinaMax, enabled=true", loonRuleBase),
		)
	}
	if len(remoteRules) > 0 {
		b.WriteString("[Remote Rule]\n")
		for _, rr := range remoteRules {
			b.WriteString(rr)
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}

	// [Rule]
	b.WriteString("[Rule]\n")
	for _, custom := range parseCustomRuleLines(r.CustomRules) {
		b.WriteString(custom)
		b.WriteByte('\n')
	}
	b.WriteString("IP-CIDR, 127.0.0.0/8, DIRECT, no-resolve\n")
	b.WriteString("IP-CIDR, 10.0.0.0/8, DIRECT, no-resolve\n")
	b.WriteString("IP-CIDR, 172.16.0.0/12, DIRECT, no-resolve\n")
	b.WriteString("IP-CIDR, 192.168.0.0/16, DIRECT, no-resolve\n")
	b.WriteString("IP-CIDR, 100.64.0.0/10, DIRECT, no-resolve\n")
	if r.EnableCNDirect {
		b.WriteString("GEOIP, CN, DIRECT\n")
	}
	if normalizeFinalPolicy(r.FinalPolicy) == "direct" {
		b.WriteString("FINAL, DIRECT")
	} else {
		b.WriteString("FINAL, 🚀 节点选择")
	}

	return b.String()
}
