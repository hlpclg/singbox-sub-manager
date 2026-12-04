package hy2node

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/hlpclg/singbox-sub-manager/internal/nodes"
)

const (
	DefaultPort    = 443
	DefaultSNI     = "www.bing.com"
	maxHostnameLen = 253
	maxLabelLen    = 63

	LegacySingboxConfigPath  = "/etc/sing-box/config.json"
	LegacySingboxUnitPath    = "/etc/systemd/system/sing-box.service"
	LegacySingboxUsrUnitPath = "/usr/lib/systemd/system/sing-box.service"
	LegacySingboxLibUnitPath = "/lib/systemd/system/sing-box.service"
)

var hostnameLabelRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$`)

// InstallParams are the validated user-supplied parameters for Hy2 install.
type InstallParams struct {
	Name   string
	Server string
	Port   int
	SNI    string
}

// ValidateInstallParams enforces spec §6.1 parameter rules for Hysteria2:
//   - Name: nodes.ValidateName charset rule, must not start with '-'.
//   - Server: IPv4 literal or hostname, rejecting IPv6 literals.
//   - Port: 1-65535 (default 443).
//   - SNI: hostname, rejecting IP literals (default www.bing.com).
func ValidateInstallParams(p InstallParams) error {
	if err := nodes.ValidateName(p.Name); err != nil {
		return fmt.Errorf("name: %w", err)
	}
	if strings.HasPrefix(p.Name, "-") {
		return fmt.Errorf("name: must not start with '-'")
	}
	if err := validateServer(p.Server); err != nil {
		return fmt.Errorf("server: %w", err)
	}
	if p.Port < 1 || p.Port > 65535 {
		return fmt.Errorf("port: %d out of range 1-65535", p.Port)
	}
	if err := validateSNI(p.SNI); err != nil {
		return fmt.Errorf("sni: %w", err)
	}
	return nil
}

func validateServer(s string) error {
	if s == "" {
		return errors.New("empty")
	}
	if isIPv6Literal(s) {
		return errors.New("IPv6 literal is not supported")
	}
	if isIPv4Literal(s) {
		return nil
	}
	return validateHostname(s)
}

func validateSNI(s string) error {
	if s == "" {
		return errors.New("empty")
	}
	if isIPv4Literal(s) || isIPv6Literal(s) {
		return errors.New("must be a hostname, not an IP literal")
	}
	return validateHostname(s)
}

func isIPv4Literal(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && strings.Contains(s, ".") && ip.To4() != nil
}

func isIPv6Literal(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && strings.Contains(s, ":")
}

func validateHostname(s string) error {
	if len(s) > maxHostnameLen {
		return fmt.Errorf("hostname %q exceeds %d characters", s, maxHostnameLen)
	}
	if !strings.Contains(s, ".") {
		return fmt.Errorf("hostname %q must contain at least one '.'", s)
	}
	for _, label := range strings.Split(s, ".") {
		if len(label) < 1 || len(label) > maxLabelLen {
			return fmt.Errorf("hostname label %q must be 1-%d characters", label, maxLabelLen)
		}
		if !hostnameLabelRE.MatchString(label) {
			return fmt.Errorf("hostname label %q has invalid characters or leading/trailing '-'", label)
		}
	}
	return nil
}

// CheckNoLegacySingbox enforces G3 / §6.1: refuse installing standalone
// proxyctl-hy2 when legacy /etc/sing-box/config.json or any legacy
// sing-box.service unit (/etc, /usr/lib, /lib) exists.
func CheckNoLegacySingbox(statFn func(string) (os.FileInfo, error), configPath, unitPath string, extraUnitPaths ...string) error {
	if statFn == nil {
		statFn = os.Stat
	}
	if configPath == "" {
		configPath = LegacySingboxConfigPath
	}
	paths := []string{configPath}
	if unitPath == "" {
		paths = append(paths, LegacySingboxUnitPath, LegacySingboxUsrUnitPath, LegacySingboxLibUnitPath)
	} else {
		paths = append(paths, unitPath)
	}
	paths = append(paths, extraUnitPaths...)
	for _, p := range paths {
		if p == "" {
			continue
		}
		if _, err := statFn(p); err == nil {
			return fmt.Errorf("legacy sing-box detected at %s; disable and remove legacy sing-box before installing standalone proxyctl-hy2", p)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("check legacy sing-box path %s: %w", p, err)
		}
	}
	return nil
}

// localPrivateCIDRs is the fixed private/loopback/link-local reject list for
// the server's route rules; only 127.0.0.1/32 on selfcheck_port is exempted.
var localPrivateCIDRs = []string{
	"127.0.0.0/8",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"169.254.0.0/16",
	"100.64.0.0/10",
	"::1/128",
	"fc00::/7",
	"fe80::/10",
}

// ServerConfigParams holds all inputs needed to render /etc/proxyctl-hy2/config.json.
type ServerConfigParams struct {
	ListenPort    int
	Password      string
	ObfsPassword  string
	CertPath      string
	KeyPath       string
	SelfcheckPort int
}

// RenderServerConfig produces the sing-box JSON configuration for standalone
// Hysteria2 (spec §6.2), with salamander obfs, self-signed TLS cert/key, and
// private-address rejection exempting only 127.0.0.1/32:<selfcheck_port>.
func RenderServerConfig(p ServerConfigParams) ([]byte, error) {
	if p.ListenPort < 1 || p.ListenPort > 65535 {
		return nil, fmt.Errorf("invalid listen port: %d", p.ListenPort)
	}
	if p.SelfcheckPort < 1 || p.SelfcheckPort > 65535 {
		return nil, fmt.Errorf("invalid selfcheck port: %d", p.SelfcheckPort)
	}
	if p.Password == "" || p.ObfsPassword == "" {
		return nil, errors.New("password and obfs_password must be non-empty")
	}
	if p.CertPath == "" || p.KeyPath == "" {
		return nil, errors.New("cert and key paths must be non-empty")
	}

	cfg := map[string]interface{}{
		"log": map[string]interface{}{
			"level":     "warn",
			"timestamp": true,
		},
		"inbounds": []interface{}{
			map[string]interface{}{
				"type":        "hysteria2",
				"tag":         "hy2-in",
				"listen":      "::",
				"listen_port": p.ListenPort,
				"users": []interface{}{
					map[string]interface{}{
						"password": p.Password,
					},
				},
				"obfs": map[string]interface{}{
					"type":     "salamander",
					"password": p.ObfsPassword,
				},
				"tls": map[string]interface{}{
					"enabled":          true,
					"certificate_path": p.CertPath,
					"key_path":         p.KeyPath,
				},
			},
		},
		"outbounds": []interface{}{
			map[string]interface{}{
				"type": "direct",
				"tag":  "direct",
			},
		},
		"route": map[string]interface{}{
			"rules": []interface{}{
				map[string]interface{}{
					"ip_cidr":  []string{"127.0.0.1/32"},
					"port":     []int{p.SelfcheckPort},
					"action":   "route",
					"outbound": "direct",
				},
				map[string]interface{}{
					"ip_cidr": localPrivateCIDRs,
					"action":  "reject",
				},
			},
			"final": "direct",
		},
	}

	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal hy2 server config: %w", err)
	}
	return append(out, '\n'), nil
}

// RenderSystemdUnit renders /etc/systemd/system/proxyctl-hy2.service pointing
// at the pinned private sing-box binary and exclusive config file.
func RenderSystemdUnit(roots Roots, singboxVersion string) ([]byte, error) {
	if singboxVersion == "" || strings.ContainsAny(singboxVersion, "/\\\n\r\t ") {
		return nil, fmt.Errorf("invalid sing-box version: %q", singboxVersion)
	}
	binPath := filepath.Join(roots.BinDir, "versions", singboxVersion, "sing-box")
	unit := fmt.Sprintf(`[Unit]
Description=proxyctl standalone Hysteria2 service
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=%s run -c %s
Restart=on-failure
RestartSec=3s
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
`, binPath, roots.Config)
	return []byte(unit), nil
}

// PickSelfcheckPort selects a free loopback TCP port in [49152, 65000] for
// the three-endpoint self-check HTTP server.
func PickSelfcheckPort(exclude int) (int, error) {
	const minPort, maxPort = 49152, 65000
	for i := 0; i < 64; i++ {
		port := minPort + rand.Intn(maxPort-minPort+1)
		if port == exclude {
			continue
		}
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			_ = ln.Close()
			return port, nil
		}
	}
	return 0, errors.New("could not find an available loopback selfcheck port")
}
