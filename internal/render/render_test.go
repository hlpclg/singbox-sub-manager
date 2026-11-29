package render

import (
	"bytes"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hlpclg/singbox-sub-manager/internal/nodes"
	"gopkg.in/yaml.v3"
)

// twoEnabledNodes is the fixed input shared by R1, R3-R8: two enabled
// nodes, field values chosen arbitrarily but fixed for determinism.
var twoEnabledNodes = []nodes.Node{
	{Name: "JP-HY2", Server: "1.1.1.1", Port: 443, Password: "PASSWORD", ObfsPassword: "OBFS_PASSWORD", SNI: "www.bing.com", Enabled: true},
	{Name: "SG-HY2", Server: "2.2.2.2", Port: 443, Password: "PASSWORD2", ObfsPassword: "OBFS_PASSWORD2", SNI: "www.bing.com", Enabled: true},
}

// clashConfig is a minimal decode target for the tests in this file.
type clashConfig struct {
	DNS struct {
		Enable                bool              `yaml:"enable"`
		IPv6                  bool              `yaml:"ipv6"`
		EnhancedMode          string            `yaml:"enhanced-mode"`
		FakeIPRange           string            `yaml:"fake-ip-range"`
		DefaultNameserver     []string          `yaml:"default-nameserver"`
		Nameserver            []string          `yaml:"nameserver"`
		Fallback              []string          `yaml:"fallback"`
		ProxyServerNameserver []string          `yaml:"proxy-server-nameserver"`
		NameserverPolicy      map[string]string `yaml:"nameserver-policy"`
		FakeIPFilter          []string          `yaml:"fake-ip-filter"`
	} `yaml:"dns"`
	Proxies []struct {
		Name              string `yaml:"name"`
		Type              string `yaml:"type"`
		Server            string `yaml:"server"`
		Port              int    `yaml:"port"`
		UUID              string `yaml:"uuid"`
		Network           string `yaml:"network"`
		TLS               bool   `yaml:"tls"`
		ServerName        string `yaml:"servername"`
		Flow              string `yaml:"flow"`
		ClientFingerprint string `yaml:"client-fingerprint"`
		RealityOpts       struct {
			PublicKey string `yaml:"public-key"`
			ShortID   string `yaml:"short-id"`
		} `yaml:"reality-opts"`
	} `yaml:"proxies"`
	ProxyGroups []struct {
		Name    string   `yaml:"name"`
		Type    string   `yaml:"type"`
		Proxies []string `yaml:"proxies"`
	} `yaml:"proxy-groups"`
	RuleProviders map[string]struct {
		Type     string `yaml:"type"`
		Behavior string `yaml:"behavior"`
		URL      string `yaml:"url"`
		Path     string `yaml:"path"`
		Interval int    `yaml:"interval"`
	} `yaml:"rule-providers"`
	Rules []string `yaml:"rules"`
}

func decodeClash(t *testing.T, out string) clashConfig {
	t.Helper()
	var cfg clashConfig
	if err := yaml.Unmarshal([]byte(out), &cfg); err != nil {
		t.Fatalf("Clash output is not valid YAML: %v", err)
	}
	return cfg
}

// wantGroupNames is the literal 14-group name order transcribed from
// design §3.1 (基础组) and §3.2 (服务组).
var wantGroupNames = []string{
	"节点选择", "自动选择", "故障转移",
	"AI服务", "GitHub", "流媒体", "Disney", "TikTok", "Telegram", "Google",
	"Bilibili", "Apple", "Microsoft", "游戏",
}

// reservedNamesLiteral is the 16-item reserved name list transcribed
// from design §3.3: the 14 group names plus DIRECT and REJECT.
var reservedNamesLiteral = []string{
	"节点选择", "自动选择", "故障转移",
	"AI服务", "GitHub", "流媒体", "Disney", "TikTok", "Telegram", "Google",
	"Bilibili", "Apple", "Microsoft", "游戏",
	"DIRECT", "REJECT",
}

// R1: proxy-groups is exactly 14 entries, names and order per §3.1/§3.2.
func TestClashProxyGroupNamesAndOrder(t *testing.T) {
	cfg := decodeClash(t, Clash(twoEnabledNodes))
	if len(cfg.ProxyGroups) != len(wantGroupNames) {
		t.Fatalf("expected %d proxy-groups, got %d: %+v", len(wantGroupNames), len(cfg.ProxyGroups), cfg.ProxyGroups)
	}
	for i, name := range wantGroupNames {
		if cfg.ProxyGroups[i].Name != name {
			t.Errorf("proxy-groups[%d] = %q, want %q", i, cfg.ProxyGroups[i].Name, name)
		}
	}
}

// R3: the 11 service groups' first member equals the default egress
// from design §3.2.
func TestClashServiceGroupDefaultEgress(t *testing.T) {
	cfg := decodeClash(t, Clash(twoEnabledNodes))
	wantDefault := map[string]string{
		"AI服务":      "节点选择",
		"GitHub":    "节点选择",
		"流媒体":       "节点选择",
		"Disney":    "节点选择",
		"TikTok":    "节点选择",
		"Telegram":  "节点选择",
		"Google":    "节点选择",
		"Bilibili":  "DIRECT",
		"Apple":     "DIRECT",
		"Microsoft": "DIRECT",
		"游戏":        "DIRECT",
	}
	found := map[string]string{}
	for _, g := range cfg.ProxyGroups {
		if _, ok := wantDefault[g.Name]; ok {
			if len(g.Proxies) == 0 {
				t.Fatalf("group %q has no proxies", g.Name)
			}
			found[g.Name] = g.Proxies[0]
		}
	}
	for name, want := range wantDefault {
		got, ok := found[name]
		if !ok {
			t.Errorf("service group %q not found in output", name)
			continue
		}
		if got != want {
			t.Errorf("group %q first member = %q, want %q", name, got, want)
		}
	}
}

// wantRules is the complete 55-line rule list transcribed verbatim
// from v0.10.2 design §3 (supersedes v0.8 design §4.2).
var wantRules = []string{
	"DOMAIN-SUFFIX,local,DIRECT",
	"IP-CIDR,127.0.0.0/8,DIRECT,no-resolve",
	"IP-CIDR,10.0.0.0/8,DIRECT,no-resolve",
	"IP-CIDR,172.16.0.0/12,DIRECT,no-resolve",
	"IP-CIDR,192.168.0.0/16,DIRECT,no-resolve",
	"IP-CIDR6,::1/128,DIRECT,no-resolve",
	"IP-CIDR6,fc00::/7,DIRECT,no-resolve",
	"IP-CIDR6,fe80::/10,DIRECT,no-resolve",
	"DOMAIN-SUFFIX,aaplimg.com,DIRECT",
	"DOMAIN-SUFFIX,mzstatic.com,DIRECT",
	"DOMAIN-SUFFIX,cdn-apple.com,DIRECT",
	"DOMAIN-SUFFIX,chatgpt.com,AI服务",
	"DOMAIN-SUFFIX,openai.com,AI服务",
	"DOMAIN-SUFFIX,oaistatic.com,AI服务",
	"DOMAIN-SUFFIX,oaiusercontent.com,AI服务",
	"DOMAIN-SUFFIX,anthropic.com,AI服务",
	"DOMAIN-SUFFIX,claude.ai,AI服务",
	"RULE-SET,openai,AI服务",
	"RULE-SET,anthropic,AI服务",
	"DOMAIN-SUFFIX,github.com,GitHub",
	"DOMAIN-SUFFIX,githubusercontent.com,GitHub",
	"RULE-SET,github,GitHub",
	"RULE-SET,youtube,流媒体",
	"RULE-SET,netflix,流媒体",
	"RULE-SET,spotify,流媒体",
	"RULE-SET,disney,Disney",
	"RULE-SET,tiktok,TikTok",
	"RULE-SET,telegram,Telegram",
	"RULE-SET,telegram-ip,Telegram,no-resolve",
	"DOMAIN,play.googleapis.com,Google",
	"DOMAIN,android.clients.google.com,Google",
	"DOMAIN,android.googleapis.com,Google",
	"DOMAIN-SUFFIX,play.google.com,Google",
	"DOMAIN-SUFFIX,googleplay.com,Google",
	"DOMAIN-SUFFIX,googleapis.com,Google",
	"DOMAIN-SUFFIX,googleapis.cn,Google",
	"DOMAIN-SUFFIX,gvt1.com,Google",
	"DOMAIN-SUFFIX,gvt2.com,Google",
	"DOMAIN-SUFFIX,ggpht.com,Google",
	"DOMAIN-SUFFIX,googleusercontent.com,Google",
	"DOMAIN-SUFFIX,googleusercontent.cn,Google",
	"DOMAIN-SUFFIX,android.com,Google",
	"DOMAIN-SUFFIX,google.com,Google",
	"RULE-SET,google,Google",
	"RULE-SET,bilibili,Bilibili",
	"RULE-SET,apple,Apple",
	"RULE-SET,microsoft,Microsoft",
	"RULE-SET,category-games,游戏",
	"RULE-SET,private,DIRECT",
	"RULE-SET,apple-cn,DIRECT",
	"RULE-SET,cn,DIRECT",
	"RULE-SET,geolocation-cn,DIRECT",
	"RULE-SET,geolocation-not-cn,节点选择",
	"GEOIP,CN,DIRECT",
	"MATCH,节点选择",
}

// R4: rules list matches v0.10.2 design §3 (supersedes v0.8 design §4.2)
// exactly (count, content, order).
func TestClashRulesExactList(t *testing.T) {
	cfg := decodeClash(t, Clash(twoEnabledNodes))
	if len(cfg.Rules) != len(wantRules) {
		t.Fatalf("expected %d rules, got %d: %v", len(wantRules), len(cfg.Rules), cfg.Rules)
	}
	for i, want := range wantRules {
		if cfg.Rules[i] != want {
			t.Errorf("rules[%d] = %q, want %q", i, cfg.Rules[i], want)
		}
	}
}

// R5: order constraints from design §4.2.
func TestClashRuleOrderConstraints(t *testing.T) {
	cfg := decodeClash(t, Clash(twoEnabledNodes))
	rules := cfg.Rules

	indicesWithTargetSuffix := func(suffix string) []int {
		var idx []int
		for i, r := range rules {
			if strings.HasSuffix(r, suffix) {
				idx = append(idx, i)
			}
		}
		return idx
	}
	maxOf := func(idx []int) int {
		m := -1
		for _, i := range idx {
			if i > m {
				m = i
			}
		}
		return m
	}
	minOf := func(idx []int) int {
		m := len(rules)
		for _, i := range idx {
			if i < m {
				m = i
			}
		}
		return m
	}

	streaming := indicesWithTargetSuffix(",流媒体")
	google := indicesWithTargetSuffix(",Google")
	if len(streaming) == 0 || len(google) == 0 {
		t.Fatalf("expected both streaming and Google rules to exist: streaming=%v google=%v", streaming, google)
	}
	if maxOf(streaming) >= minOf(google) {
		t.Errorf("expected all 流媒体 rules before all Google rules: streaming=%v google=%v", streaming, google)
	}

	ai := indicesWithTargetSuffix(",AI服务")
	github := indicesWithTargetSuffix(",GitHub")
	microsoft := indicesWithTargetSuffix(",Microsoft")
	if len(ai) == 0 || len(github) == 0 || len(microsoft) == 0 {
		t.Fatalf("expected AI服务, GitHub and Microsoft rules to exist")
	}
	aiGithub := append(append([]int{}, ai...), github...)
	if maxOf(aiGithub) >= minOf(microsoft) {
		t.Errorf("expected AI服务/GitHub rules before Microsoft rules: aiGithub=%v microsoft=%v", aiGithub, microsoft)
	}

	games := indicesWithTargetSuffix(",游戏")
	if len(games) == 0 {
		t.Fatalf("expected 游戏 rules to exist")
	}
	if maxOf(microsoft) >= minOf(games) {
		t.Errorf("expected Microsoft rules before 游戏 rules: microsoft=%v games=%v", microsoft, games)
	}

	serviceGroupSuffixes := []string{",AI服务", ",GitHub", ",流媒体", ",Disney", ",TikTok", ",Telegram", ",Telegram,no-resolve", ",Google", ",Bilibili", ",Apple", ",Microsoft", ",游戏"}
	var service []int
	for _, s := range serviceGroupSuffixes {
		service = append(service, indicesWithTargetSuffix(s)...)
	}
	privateIdx := -1
	for i, r := range rules {
		if r == "RULE-SET,private,DIRECT" {
			privateIdx = i
			break
		}
	}
	if privateIdx < 0 {
		t.Fatalf("expected rule \"RULE-SET,private,DIRECT\" to exist")
	}
	if maxOf(service) >= privateIdx {
		t.Errorf("expected all service rules before RULE-SET,private,DIRECT (index %d): service=%v", privateIdx, service)
	}
}

// wantRuleProviders is the literal rule-provider table transcribed
// from design §4.1.
var wantRuleProviders = []struct {
	Name     string
	Behavior string
	URL      string
	Path     string
	Interval int
}{
	{"private", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/private.yaml", "./ruleset/private.yaml", 86400},
	{"cn", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/cn.yaml", "./ruleset/cn.yaml", 86400},
	{"geolocation-cn", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/geolocation-cn.yaml", "./ruleset/geolocation-cn.yaml", 86400},
	{"geolocation-not-cn", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/geolocation-!cn.yaml", "./ruleset/geolocation-not-cn.yaml", 86400},
	{"google", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/google.yaml", "./ruleset/google.yaml", 86400},
	{"openai", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/openai.yaml", "./ruleset/openai.yaml", 86400},
	{"anthropic", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/anthropic.yaml", "./ruleset/anthropic.yaml", 86400},
	{"github", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/github.yaml", "./ruleset/github.yaml", 86400},
	{"apple-cn", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/apple-cn.yaml", "./ruleset/apple-cn.yaml", 86400},
	{"youtube", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/youtube.yaml", "./ruleset/youtube.yaml", 86400},
	{"netflix", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/netflix.yaml", "./ruleset/netflix.yaml", 86400},
	{"spotify", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/spotify.yaml", "./ruleset/spotify.yaml", 86400},
	{"disney", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/disney.yaml", "./ruleset/disney.yaml", 86400},
	{"tiktok", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/tiktok.yaml", "./ruleset/tiktok.yaml", 86400},
	{"telegram", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/telegram.yaml", "./ruleset/telegram.yaml", 86400},
	{"telegram-ip", "ipcidr", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geoip/telegram.yaml", "./ruleset/telegram-ip.yaml", 86400},
	{"bilibili", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/bilibili.yaml", "./ruleset/bilibili.yaml", 86400},
	{"apple", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/apple.yaml", "./ruleset/apple.yaml", 86400},
	{"microsoft", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/microsoft.yaml", "./ruleset/microsoft.yaml", 86400},
	{"category-games", "domain", "https://raw.githubusercontent.com/MetaCubeX/meta-rules-dat/meta/geo/geosite/category-games.yaml", "./ruleset/category-games.yaml", 86400},
}

// R6: rule-providers name set, behavior, url, path, interval match
// design §4.1 exactly.
func TestClashRuleProvidersMatchTable(t *testing.T) {
	cfg := decodeClash(t, Clash(twoEnabledNodes))
	if len(cfg.RuleProviders) != len(wantRuleProviders) {
		t.Fatalf("expected %d rule-providers, got %d: %+v", len(wantRuleProviders), len(cfg.RuleProviders), cfg.RuleProviders)
	}
	for _, want := range wantRuleProviders {
		got, ok := cfg.RuleProviders[want.Name]
		if !ok {
			t.Errorf("rule-providers missing %q", want.Name)
			continue
		}
		if got.Type != "http" {
			t.Errorf("rule-provider %q type = %q, want %q", want.Name, got.Type, "http")
		}
		if got.Behavior != want.Behavior {
			t.Errorf("rule-provider %q behavior = %q, want %q", want.Name, got.Behavior, want.Behavior)
		}
		if got.URL != want.URL {
			t.Errorf("rule-provider %q url = %q, want %q", want.Name, got.URL, want.URL)
		}
		if got.Path != want.Path {
			t.Errorf("rule-provider %q path = %q, want %q", want.Name, got.Path, want.Path)
		}
		if got.Interval != want.Interval {
			t.Errorf("rule-provider %q interval = %d, want %d", want.Name, got.Interval, want.Interval)
		}
	}
}

// r7Baseline is the v0.10.2 render output (up to, but not including,
// "\nproxy-groups:") for twoEnabledNodes per v0.10.2 design §4
// (supersedes v0.8 design §4.3).
const r7Baseline = `mixed-port: 7890
allow-lan: false
mode: rule
log-level: info
ipv6: false

tun:
  enable: true
  stack: mixed
  auto-route: true
  auto-redirect: true
  strict-route: true
  mtu: 1400
  dns-hijack:
    - any:53

dns:
  enable: true
  ipv6: false
  enhanced-mode: fake-ip
  fake-ip-range: 198.18.0.1/16
  default-nameserver:
    - 223.5.5.5
    - 119.29.29.29
  nameserver:
    - https://dns.alidns.com/dns-query
    - https://doh.pub/dns-query
  fallback:
    - https://1.1.1.1/dns-query
    - https://8.8.8.8/dns-query
  proxy-server-nameserver:
    - https://1.1.1.1/dns-query
    - https://8.8.8.8/dns-query
  nameserver-policy:
    "+.aaplimg.com": https://223.5.5.5/dns-query
    "+.cdn-apple.com": https://223.5.5.5/dns-query
    "+.itunes.apple.com": https://223.5.5.5/dns-query
    "+.mzstatic.com": https://223.5.5.5/dns-query
  fake-ip-filter:
    - "*.lan"
    - "*.local"
    - "*.msftconnecttest.com"
    - "*.msftncsi.com"
    - "localhost"
    - "+.qq.com"
    - "+.qq.com.cn"
    - "+.wechat.com"
    - "+.wechatapp.com"
    - "+.qpic.cn"
    - "+.gtimg.cn"
    - "+.qlogo.cn"
    - "+.tenpay.com"
    - "+.apple.com"
    - "+.mzstatic.com"
    - "+.aaplimg.com"
    - "+.cdn-apple.com"
    - "+.icloud.com"

proxies:
  - name: "JP-HY2"
    type: hysteria2
    server: "1.1.1.1"
    port: 443
    password: "PASSWORD"
    obfs: salamander
    obfs-password: "OBFS_PASSWORD"
    sni: "www.bing.com"
    skip-cert-verify: true
    alpn: [h3]
  - name: "SG-HY2"
    type: hysteria2
    server: "2.2.2.2"
    port: 443
    password: "PASSWORD2"
    obfs: salamander
    obfs-password: "OBFS_PASSWORD2"
    sni: "www.bing.com"
    skip-cert-verify: true
    alpn: [h3]
`

// R7: output before "\nproxy-groups:" equals the v0.10.2 baseline byte
// for byte (v0.10.2 design §4, supersedes v0.8 design §4.3).
func TestClashPrefixBaseline(t *testing.T) {
	out := Clash(twoEnabledNodes)
	idx := strings.Index(out, "\nproxy-groups:")
	if idx < 0 {
		t.Fatalf("output does not contain \"\\nproxy-groups:\" marker")
	}
	got := out[:idx]
	if got != r7Baseline {
		t.Errorf("prefix before proxy-groups changed from v0.10.2 baseline\n--- got ---\n%s\n--- want ---\n%s", got, r7Baseline)
	}
}

// TestClashDNSConfiguration asserts semantic invariants of the v0.10.2
// dns section as a complement to the byte-exact R7 baseline.
func TestClashDNSConfiguration(t *testing.T) {
	cfg := decodeClash(t, Clash(twoEnabledNodes))
	if !cfg.DNS.Enable || cfg.DNS.IPv6 || cfg.DNS.EnhancedMode != "fake-ip" {
		t.Fatalf("unexpected basic dns settings: %+v", cfg.DNS)
	}
	wantDefaultNS := []string{"223.5.5.5", "119.29.29.29"}
	if len(cfg.DNS.DefaultNameserver) != len(wantDefaultNS) {
		t.Fatalf("default-nameserver = %v, want %v", cfg.DNS.DefaultNameserver, wantDefaultNS)
	}
	for i, want := range wantDefaultNS {
		if cfg.DNS.DefaultNameserver[i] != want {
			t.Errorf("default-nameserver[%d] = %q, want %q", i, cfg.DNS.DefaultNameserver[i], want)
		}
	}
	wantPolicy := map[string]string{
		"+.aaplimg.com":      "https://223.5.5.5/dns-query",
		"+.cdn-apple.com":    "https://223.5.5.5/dns-query",
		"+.itunes.apple.com": "https://223.5.5.5/dns-query",
		"+.mzstatic.com":     "https://223.5.5.5/dns-query",
	}
	if len(cfg.DNS.NameserverPolicy) != len(wantPolicy) {
		t.Fatalf("nameserver-policy = %v, want %v", cfg.DNS.NameserverPolicy, wantPolicy)
	}
	for k, want := range wantPolicy {
		if got := cfg.DNS.NameserverPolicy[k]; got != want {
			t.Errorf("nameserver-policy[%q] = %q, want %q", k, got, want)
		}
	}
	seen := make(map[string]bool, len(cfg.DNS.FakeIPFilter))
	for _, entry := range cfg.DNS.FakeIPFilter {
		if strings.HasPrefix(entry, "geosite:") {
			t.Errorf("fake-ip-filter must not depend on geosite: %q", entry)
		}
		if seen[entry] {
			t.Errorf("duplicate fake-ip-filter entry: %q", entry)
		}
		seen[entry] = true
	}
	for _, required := range []string{"localhost", "+.qq.com", "+.apple.com", "+.aaplimg.com", "+.cdn-apple.com"} {
		if !seen[required] {
			t.Errorf("fake-ip-filter missing required entry %q", required)
		}
	}
}

// R8: same input renders byte-identical output twice.
func TestClashDeterministic(t *testing.T) {
	a := Clash(twoEnabledNodes)
	b := Clash(twoEnabledNodes)
	if a != b {
		t.Errorf("Clash output is not deterministic across repeated calls with the same input")
	}
}

// R9: each of the 16 reserved names used as an enabled node's name
// triggers a conflict error containing that name.
func TestCheckNodeNamesRejectsReservedNames(t *testing.T) {
	for _, name := range reservedNamesLiteral {
		name := name
		t.Run(name, func(t *testing.T) {
			ns := []nodes.Node{{Name: name, Server: "1.2.3.4", Port: 443, Password: "p", ObfsPassword: "o", SNI: "example.com", Enabled: true}}
			err := CheckNodeNames(ns)
			if err == nil {
				t.Fatalf("expected error for reserved name %q, got nil", name)
			}
			if !strings.Contains(err.Error(), name) {
				t.Errorf("error %q does not contain node name %q", err.Error(), name)
			}
		})
	}
}

// R10: a reserved name on a disabled node does not conflict.
func TestCheckNodeNamesIgnoresDisabledNodes(t *testing.T) {
	ns := []nodes.Node{
		{Name: "GitHub", Server: "1.2.3.4", Port: 443, Password: "p", ObfsPassword: "o", SNI: "example.com", Enabled: false},
		{Name: "JP-HY2", Server: "5.6.7.8", Port: 443, Password: "p2", ObfsPassword: "o2", SNI: "example.com", Enabled: true},
	}
	if err := CheckNodeNames(ns); err != nil {
		t.Errorf("expected nil error when reserved name only used by a disabled node, got %v", err)
	}
}

// TestReservedNamesContract verifies the exported ReservedNames()
// contract: exact 16-item list per design §3.3, and a fresh slice on
// every call (mutating the returned slice must not affect the next
// call's result).
func TestReservedNamesContract(t *testing.T) {
	got := ReservedNames()
	if len(got) != len(reservedNamesLiteral) {
		t.Fatalf("ReservedNames() returned %d items, want %d: %v", len(got), len(reservedNamesLiteral), got)
	}
	for i, want := range reservedNamesLiteral {
		if got[i] != want {
			t.Errorf("ReservedNames()[%d] = %q, want %q", i, got[i], want)
		}
	}

	got[0] = "mutated"
	again := ReservedNames()
	if again[0] != reservedNamesLiteral[0] {
		t.Errorf("mutating a returned slice affected a subsequent ReservedNames() call: got %q, want %q", again[0], reservedNamesLiteral[0])
	}
}

// R11: Write does not touch the filesystem when node names conflict
// with a reserved name.
func TestWriteConflictNoFilesystemSideEffects(t *testing.T) {
	conflicting := []nodes.Node{
		{Name: "GitHub", Server: "1.2.3.4", Port: 443, Password: "p", ObfsPassword: "o", SNI: "example.com", Enabled: true},
	}

	t.Run("preexisting files unchanged", func(t *testing.T) {
		dir := t.TempDir()
		clashPath := filepath.Join(dir, "clash.yaml")
		srPath := filepath.Join(dir, "sr.txt")
		wantClash := []byte("preexisting clash.yaml\n")
		wantSR := []byte("preexisting sr.txt\n")
		if err := os.WriteFile(clashPath, wantClash, 0644); err != nil {
			t.Fatalf("failed to seed clash.yaml: %v", err)
		}
		if err := os.WriteFile(srPath, wantSR, 0644); err != nil {
			t.Fatalf("failed to seed sr.txt: %v", err)
		}

		if err := Write(dir, conflicting); err == nil {
			t.Fatalf("expected error from Write with a reserved node name, got nil")
		}

		gotClash, err := os.ReadFile(clashPath)
		if err != nil {
			t.Fatalf("failed to read clash.yaml after conflict: %v", err)
		}
		if !bytes.Equal(gotClash, wantClash) {
			t.Errorf("clash.yaml changed after Write conflict: got %q, want %q", gotClash, wantClash)
		}
		gotSR, err := os.ReadFile(srPath)
		if err != nil {
			t.Fatalf("failed to read sr.txt after conflict: %v", err)
		}
		if !bytes.Equal(gotSR, wantSR) {
			t.Errorf("sr.txt changed after Write conflict: got %q, want %q", gotSR, wantSR)
		}
	})

	t.Run("output directory not created", func(t *testing.T) {
		parent := t.TempDir()
		dir := filepath.Join(parent, "does-not-exist-yet")

		if err := Write(dir, conflicting); err == nil {
			t.Fatalf("expected error from Write with a reserved node name, got nil")
		}

		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("expected output directory %q to not exist after conflict, stat err=%v", dir, err)
		}
	})
}

var vlessRealityNode = nodes.Node{
	Name: "JP-Reality", Type: nodes.TypeVlessReality, Server: "1.2.3.4", Port: 443, SNI: "www.bing.com",
	UUID: "12345678-1234-1234-1234-123456789abc", PublicKey: "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8", ShortID: "0123456789abcdef",
	Enabled: true,
}

func TestClashVlessRealityProxyFields(t *testing.T) {
	cfg := decodeClash(t, Clash([]nodes.Node{vlessRealityNode}))
	if len(cfg.Proxies) != 1 {
		t.Fatalf("expected 1 proxy, got %d", len(cfg.Proxies))
	}
	p := cfg.Proxies[0]
	if p.Name != "JP-Reality" || p.Type != "vless" || p.Server != "1.2.3.4" || p.Port != 443 {
		t.Fatalf("basic fields mismatch: %+v", p)
	}
	if p.UUID != vlessRealityNode.UUID || p.Network != "tcp" || !p.TLS || p.ServerName != "www.bing.com" {
		t.Fatalf("connection fields mismatch: %+v", p)
	}
	if p.Flow != "xtls-rprx-vision" || p.ClientFingerprint != "chrome" {
		t.Fatalf("fixed reality params mismatch: %+v", p)
	}
	if p.RealityOpts.PublicKey != vlessRealityNode.PublicKey || p.RealityOpts.ShortID != vlessRealityNode.ShortID {
		t.Fatalf("reality-opts mismatch: %+v", p.RealityOpts)
	}
}

func TestShadowrocketVlessRealityURI(t *testing.T) {
	out := Shadowrocket([]nodes.Node{vlessRealityNode})
	line := strings.TrimSpace(out)
	u, err := url.Parse(line)
	if err != nil {
		t.Fatalf("invalid URI: %v", err)
	}
	if u.Scheme != "vless" {
		t.Fatalf("scheme = %q, want vless", u.Scheme)
	}
	if u.User.Username() != vlessRealityNode.UUID {
		t.Fatalf("userinfo = %q, want UUID", u.User.String())
	}
	if u.Host != "1.2.3.4:443" {
		t.Fatalf("host = %q, want 1.2.3.4:443", u.Host)
	}
	q := u.Query()
	want := map[string]string{
		"encryption": "none", "security": "reality", "sni": "www.bing.com",
		"fp": "chrome", "pbk": vlessRealityNode.PublicKey, "sid": vlessRealityNode.ShortID,
		"spx": "/", "flow": "xtls-rprx-vision", "type": "tcp",
	}
	for k, v := range want {
		if got := q.Get(k); got != v {
			t.Errorf("query[%q] = %q, want %q", k, got, v)
		}
	}
	if u.Fragment != "JP-Reality" {
		t.Fatalf("fragment = %q, want JP-Reality", u.Fragment)
	}
	if u.Path != "" {
		t.Fatalf("path = %q, want empty (vless-reality does not set a URL path)", u.Path)
	}
}

func TestShadowrocketIPv6HostBracketed(t *testing.T) {
	n := vlessRealityNode
	n.Server = "2001:db8::1"
	out := strings.TrimSpace(Shadowrocket([]nodes.Node{n}))
	u, err := url.Parse(out)
	if err != nil {
		t.Fatalf("invalid URI: %v", err)
	}
	if u.Host != "[2001:db8::1]:443" {
		t.Fatalf("host = %q, want bracketed IPv6 host", u.Host)
	}
}

func TestWriteRejectsInvalidNodeBeforeCreatingOutput(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "does-not-exist-yet")
	invalid := []nodes.Node{{Name: "JP-Reality", Type: nodes.TypeVlessReality, Server: "1.2.3.4", Port: 443, SNI: "s"}} // missing UUID/PublicKey
	if err := Write(dir, invalid); err == nil {
		t.Fatal("expected Write to reject an invalid node")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("expected output directory to not exist after validation failure, stat err=%v", err)
	}
}
