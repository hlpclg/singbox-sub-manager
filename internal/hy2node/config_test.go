package hy2node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateInstallParams(t *testing.T) {
	valid := InstallParams{Name: "hy2-us", Server: "1.2.3.4", Port: DefaultPort, SNI: DefaultSNI}
	if err := ValidateInstallParams(valid); err != nil {
		t.Fatalf("valid params rejected: %v", err)
	}
	for _, tc := range []struct {
		name string
		mod  func(*InstallParams)
	}{
		{"leading dash name", func(p *InstallParams) { p.Name = "-bad" }},
		{"ipv6 server", func(p *InstallParams) { p.Server = "2001:db8::1" }},
		{"port zero", func(p *InstallParams) { p.Port = 0 }},
		{"port overflow", func(p *InstallParams) { p.Port = 65536 }},
		{"ip literal sni", func(p *InstallParams) { p.SNI = "1.2.3.4" }},
		{"single label sni", func(p *InstallParams) { p.SNI = "localhost" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := valid
			tc.mod(&p)
			if err := ValidateInstallParams(p); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestCheckNoLegacySingbox(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.json")
	unit := filepath.Join(dir, "sing-box.service")

	if err := CheckNoLegacySingbox(os.Stat, cfg, unit); err != nil {
		t.Fatalf("clean host rejected: %v", err)
	}
	if err := os.WriteFile(cfg, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CheckNoLegacySingbox(os.Stat, cfg, unit); err == nil {
		t.Fatal("expected legacy config.json to be rejected")
	}
	_ = os.Remove(cfg)
	if err := os.WriteFile(unit, []byte("[Unit]\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := CheckNoLegacySingbox(os.Stat, cfg, unit); err == nil {
		t.Fatal("expected legacy sing-box.service to be rejected")
	}
}

func TestRenderServerConfigAndPasteOutput(t *testing.T) {
	raw, err := RenderServerConfig(ServerConfigParams{
		ListenPort:    8443,
		Password:      "pw-secret",
		ObfsPassword:  "obfs-secret",
		CertPath:      "/etc/proxyctl-hy2/certs/server.crt",
		KeyPath:       "/etc/proxyctl-hy2/certs/server.key",
		SelfcheckPort: 54321,
	})
	if err != nil {
		t.Fatalf("RenderServerConfig: %v", err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	inbounds := parsed["inbounds"].([]interface{})
	inb := inbounds[0].(map[string]interface{})
	if inb["type"] != "hysteria2" || int(inb["listen_port"].(float64)) != 8443 {
		t.Errorf("unexpected inbound: %v", inb)
	}
	route := parsed["route"].(map[string]interface{})
	rules := route["rules"].([]interface{})
	if len(rules) != 2 {
		t.Fatalf("expected 2 route rules (allow selfcheck + reject private), got %d", len(rules))
	}

	out := InstallOutput(RegisterParams{
		Server:       "1.2.3.4",
		ListenPort:   8443,
		Password:     "pw-secret",
		ObfsPassword: "obfs-secret",
		SNI:          "www.bing.com",
		Name:         "hy2-us",
	})
	if !strings.Contains(out, "--min-version v0.11.0 --type hysteria2") {
		t.Errorf("InstallOutput missing --min-version v0.11.0 --type hysteria2: %q", out)
	}
	execLines := 0
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if !strings.HasPrefix(line, "#") {
			execLines++
		}
	}
	if execLines != 1 {
		t.Errorf("InstallOutput executable lines = %d, want 1:\n%s", execLines, out)
	}
}
