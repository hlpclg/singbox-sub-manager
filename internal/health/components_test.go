package health

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newLocalTLSServer(t *testing.T, domain string, handler http.Handler) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: domain},
		DNSNames:     []string{domain},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)

	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{der},
			PrivateKey:  priv,
		}},
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, pool
}

func TestCheckHTTPSCaddy_PassFailCancelTimeout(t *testing.T) {
	const domain = "sub.example.test"

	t.Run("200 ok passes", func(t *testing.T) {
		srv, pool := newLocalTLSServer(t, domain, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/.well-known/proxyctl-health" && r.Host == domain {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("ok"))
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		cfg := Config{
			Domain:          domain,
			LoopbackTLSAddr: srv.Listener.Addr().String(),
			RootCAs:         pool,
			Timeouts:        DefaultTimeouts(),
		}
		res := httpsCaddyCheck().Run(context.Background(), cfg)
		if res.Status != StatusPass {
			t.Fatalf("got %+v, want PASS", res)
		}
	})

	t.Run("non-ok body or non-200 status fails", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			body   string
		}{
			{"wrong body", http.StatusOK, "not-ok"},
			{"404 status", http.StatusNotFound, "ok"},
			{"500 status", http.StatusInternalServerError, "ok"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				srv, pool := newLocalTLSServer(t, domain, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				cfg := Config{
					Domain:          domain,
					LoopbackTLSAddr: srv.Listener.Addr().String(),
					RootCAs:         pool,
					Timeouts:        DefaultTimeouts(),
				}
				res := httpsCaddyCheck().Run(context.Background(), cfg)
				if res.Status != StatusFail {
					t.Fatalf("got %+v, want FAIL", res)
				}
			})
		}
	})

	t.Run("connection refused and TLS handshake failure fail", func(t *testing.T) {
		// Find an unused loopback port for connection refused.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		closedAddr := ln.Addr().String()
		ln.Close()

		cfgRefused := Config{
			Domain:          domain,
			LoopbackTLSAddr: closedAddr,
			Timeouts:        DefaultTimeouts(),
		}
		if res := httpsCaddyCheck().Run(context.Background(), cfgRefused); res.Status != StatusFail {
			t.Fatalf("connection refused got %+v, want FAIL", res)
		}

		// Server cert for wrong domain -> TLS handshake failure.
		srv, pool := newLocalTLSServer(t, "other.example.test", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}))
		cfgWrongTLS := Config{
			Domain:          domain,
			LoopbackTLSAddr: srv.Listener.Addr().String(),
			RootCAs:         pool,
			Timeouts:        DefaultTimeouts(),
		}
		if res := httpsCaddyCheck().Run(context.Background(), cfgWrongTLS); res.Status != StatusFail {
			t.Fatalf("TLS mismatch got %+v, want FAIL", res)
		}
	})

	t.Run("cancelled and timed-out context fail promptly", func(t *testing.T) {
		release := make(chan struct{})
		srv, pool := newLocalTLSServer(t, domain, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-release
		}))
		defer close(release)

		cfg := Config{
			Domain:          domain,
			LoopbackTLSAddr: srv.Listener.Addr().String(),
			RootCAs:         pool,
			Timeouts:        Timeouts{TCPConnect: time.Second, TLS: time.Second, HTTP: 200 * time.Millisecond},
		}
		res := httpsCaddyCheck().Run(context.Background(), cfg)
		if res.Status != StatusFail {
			t.Fatalf("timeout got %+v, want FAIL", res)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		res = httpsCaddyCheck().Run(ctx, cfg)
		if res.Status != StatusFail {
			t.Fatalf("cancelled got %+v, want FAIL", res)
		}
	})
}

func TestHealthAssembly_RoleUncertainAndEmptyCenter(t *testing.T) {
	const domain = "sub.example.test"
	const tok = "abcdef0123456789abcdef0123456789"

	t.Run("empty center with valid 0-node nodes.conf warns with uninitialized_subscription", func(t *testing.T) {
		dir := t.TempDir()
		nodesFile := filepath.Join(dir, "nodes.conf")
		if err := os.WriteFile(nodesFile, []byte("# schema-version: 2\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if !IsUninitializedSubscription(true, nodesFile) {
			t.Fatal("expected IsUninitializedSubscription=true for schema-v2 empty nodes.conf")
		}

		srv, pool := newLocalTLSServer(t, domain, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		cfg := Config{
			Domain:                    domain,
			SubscriptionRoot:          dir,
			Token:                     tok,
			LoopbackTLSAddr:           srv.Listener.Addr().String(),
			RootCAs:                   pool,
			UninitializedSubscription: true,
			Timeouts:                  DefaultTimeouts(),
		}
		for _, chk := range []Check{clashCheck(), srCheck(), httpsSubscriptionCheck()} {
			res := chk.Run(context.Background(), cfg)
			if res.Status != StatusWarn || res.Code != CodeUninitializedSubscription {
				t.Errorf("%s: got status=%q code=%q, want warn + %q", chk.ID(), res.Status, res.Code, CodeUninitializedSubscription)
			}
		}
	})

	t.Run("missing or corrupt nodes.conf or StatusUncertain never degrades to WARN", func(t *testing.T) {
		dir := t.TempDir()
		missing := filepath.Join(dir, "missing.conf")
		if IsUninitializedSubscription(true, missing) {
			t.Error("missing nodes.conf must return false")
		}
		corrupt := filepath.Join(dir, "corrupt.conf")
		if err := os.WriteFile(corrupt, []byte("[bad]\nPORT=abc\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if IsUninitializedSubscription(true, corrupt) {
			t.Error("corrupt nodes.conf must return false")
		}
		validEmpty := filepath.Join(dir, "empty.conf")
		if err := os.WriteFile(validEmpty, []byte("# schema-version: 2\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if IsUninitializedSubscription(false, validEmpty) {
			t.Error("StatusUncertain (centerYes=false) must return false")
		}
		withEnabledNode := filepath.Join(dir, "populated.conf")
		if err := os.WriteFile(withEnabledNode, []byte("[n1]\nTYPE=hysteria2\nSERVER=1.2.3.4\nPORT=443\nPASSWORD=p\nOBFS_PASSWORD=o\nSNI=s\nENABLED=true\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if IsUninitializedSubscription(true, withEnabledNode) {
			t.Error("populated nodes.conf with >=1 enabled node must return false")
		}

		cfg := Config{
			Domain:                    domain,
			SubscriptionRoot:          dir,
			Token:                     tok,
			UninitializedSubscription: false,
			Timeouts:                  DefaultTimeouts(),
		}
		if res := clashCheck().Run(context.Background(), cfg); res.Status != StatusFail || res.Code != "" {
			t.Errorf("clashCheck without UninitializedSubscription = %+v, want FAIL with empty code", res)
		}
		if res := srCheck().Run(context.Background(), cfg); res.Status != StatusFail || res.Code != "" {
			t.Errorf("srCheck without UninitializedSubscription = %+v, want FAIL with empty code", res)
		}
	})

	t.Run("corrupt or missing nodes.conf or StatusUncertain fails all 3 subscription checks even when stale files exist and HTTP returns 200", func(t *testing.T) {
		dir := t.TempDir()
		tokDir := filepath.Join(dir, tok)
		if err := os.MkdirAll(tokDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tokDir, "clash.yaml"), []byte("proxies: []\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tokDir, "sr.txt"), []byte("hysteria2://a\n"), 0644); err != nil {
			t.Fatal(err)
		}
		srv, pool := newLocalTLSServer(t, domain, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("proxies: []\n"))
		}))

		corruptNodes := filepath.Join(dir, "corrupt.conf")
		if err := os.WriteFile(corruptNodes, []byte("[bad]\nPORT=abc\n"), 0600); err != nil {
			t.Fatal(err)
		}
		validNodes := filepath.Join(dir, "valid.conf")
		if err := os.WriteFile(validNodes, []byte("# schema-version: 2\n"), 0600); err != nil {
			t.Fatal(err)
		}

		for _, tc := range []struct {
			name      string
			centerYes bool
			nodesPath string
		}{
			{"corrupt nodes.conf", true, corruptNodes},
			{"missing nodes.conf", true, filepath.Join(dir, "missing.conf")},
			{"StatusUncertain", false, validNodes},
		} {
			t.Run(tc.name, func(t *testing.T) {
				uninit, stateErr := EvaluateSubscriptionState(tc.centerYes, tc.nodesPath)
				if uninit || stateErr == "" {
					t.Fatalf("EvaluateSubscriptionState = (%v, %q), want (false, non-empty)", uninit, stateErr)
				}
				cfg := Config{
					Domain:                    domain,
					SubscriptionRoot:          dir,
					Token:                     tok,
					LoopbackTLSAddr:           srv.Listener.Addr().String(),
					RootCAs:                   pool,
					UninitializedSubscription: uninit,
					SubscriptionStateError:    stateErr,
					Timeouts:                  DefaultTimeouts(),
				}
				for _, chk := range []Check{clashCheck(), srCheck(), httpsSubscriptionCheck()} {
					res := chk.Run(context.Background(), cfg)
					if res.Status != StatusFail {
						t.Errorf("%s: got %+v, want StatusFail despite stale files/HTTP 200", chk.ID(), res)
					}
				}
			})
		}
	})

	t.Run("StatusUncertain emits role.center FAIL listing reasons", func(t *testing.T) {
		checks := ChecksForComponents(ComponentSpec{
			CenterEnabled:   true,
			CenterUncertain: true,
			CenterReasons:   []string{"install.json unparseable", "default nodes.conf does not exist"},
		})
		if len(checks) == 0 || checks[0].ID() != "role.center" {
			t.Fatalf("first check = %v, want role.center", checks)
		}
		res := checks[0].Run(context.Background(), Config{})
		if res.Status != StatusFail || !strings.Contains(res.Message, "install.json unparseable") || !strings.Contains(res.Message, "nodes.conf") {
			t.Fatalf("role.center result = %+v", res)
		}
	})
}

func TestHealthAssembly_ComponentMatrix(t *testing.T) {
	idsOf := func(checks []Check) []string {
		out := make([]string, len(checks))
		for i, c := range checks {
			out[i] = c.ID()
		}
		return out
	}
	has := func(ids []string, target string) bool {
		for _, id := range ids {
			if id == target {
				return true
			}
		}
		return false
	}

	t.Run("pure center excludes sing-box and includes https.caddy and all subscription IDs", func(t *testing.T) {
		ids := idsOf(ChecksForComponents(ComponentSpec{CenterEnabled: true}))
		for _, want := range []string{
			"service.caddy", "port.tcp443", "port.tcp80", "config.caddy",
			"subscription.token", "https.caddy", "subscription.clash", "subscription.sr",
			"http.subscription", "tls.certificate", "tls.expiry", "dns.resolve", "disk.space",
		} {
			if !has(ids, want) {
				t.Errorf("pure center missing %q in %v", want, ids)
			}
		}
		for _, banned := range []string{"service.singbox", "port.udp443", "config.singbox", "role.center", "service.reality"} {
			if has(ids, banned) {
				t.Errorf("pure center unexpectedly includes %q", banned)
			}
		}
	})

	t.Run("cohost center + installed Reality appends reality checks", func(t *testing.T) {
		ids := idsOf(ChecksForComponents(ComponentSpec{
			CenterEnabled:    true,
			RealityEnabled:   true,
			RealityInstalled: true,
		}))
		for _, want := range []string{"service.caddy", "https.caddy", "service.reality", "port.reality", "config.reality"} {
			if !has(ids, want) {
				t.Errorf("cohost missing %q in %v", want, ids)
			}
		}
	})

	t.Run("pure node host skips center checks and keeps disk.space", func(t *testing.T) {
		ids := idsOf(ChecksForComponents(ComponentSpec{
			CenterEnabled:    false,
			RealityEnabled:   true,
			RealityInstalled: true,
		}))
		for _, want := range []string{"service.reality", "port.reality", "config.reality", "disk.space"} {
			if !has(ids, want) {
				t.Errorf("pure node missing %q in %v", want, ids)
			}
		}
		for _, banned := range []string{"service.caddy", "https.caddy", "subscription.token"} {
			if has(ids, banned) {
				t.Errorf("pure node unexpectedly includes %q", banned)
			}
		}
	})

	t.Run("inconsistent or unfinished Reality emits instance.reality FAIL", func(t *testing.T) {
		checks := ChecksForComponents(ComponentSpec{
			CenterEnabled:  false,
			RealityEnabled: true,
			RealityFailed:  true,
			RealityReason:  "unfinished reality transaction",
		})
		ids := idsOf(checks)
		if !has(ids, "instance.reality") || !has(ids, "disk.space") {
			t.Fatalf("got ids %v, want instance.reality and disk.space", ids)
		}
		res := checks[0].Run(context.Background(), Config{})
		if res.Status != StatusFail || !strings.Contains(res.Message, "unfinished reality transaction") {
			t.Fatalf("instance.reality = %+v", res)
		}
	})

	t.Run("port.reality and config.reality execution paths", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()

		cfg := Config{
			RealityAddr:       ln.Addr().String(),
			RealitySingboxBin: "/usr/local/lib/proxyctl-reality/versions/1.14.1/sing-box",
			RealityConfig:     "/etc/proxyctl-reality/config.json",
			Runner: fakeRunnerFunc(func(ctx context.Context, name string, args ...string) CommandResult {
				if name == "/usr/local/lib/proxyctl-reality/versions/1.14.1/sing-box" && len(args) == 3 && args[0] == "check" {
					return CommandResult{ExitCode: 0}
				}
				return CommandResult{ExitCode: 1}
			}),
			Timeouts: DefaultTimeouts(),
		}
		if res := realityPortCheck().Run(context.Background(), cfg); res.Status != StatusPass {
			t.Errorf("port.reality = %+v, want PASS", res)
		}
		if res := realityConfigCheck().Run(context.Background(), cfg); res.Status != StatusPass {
			t.Errorf("config.reality = %+v, want PASS", res)
		}
		if res := realityPortCheck().Run(context.Background(), Config{Timeouts: DefaultTimeouts()}); res.Status != StatusFail {
			t.Errorf("port.reality with no port = %+v, want FAIL", res)
		}
		if res := realityConfigCheck().Run(context.Background(), Config{Timeouts: DefaultTimeouts()}); res.Status != StatusFail {
			t.Errorf("config.reality with no bin = %+v, want FAIL", res)
		}
	})

	t.Run("RemoteRuntimeMissingCheck serializes code field in JSON", func(t *testing.T) {
		res := RemoteRuntimeMissingCheck().Run(context.Background(), Config{})
		if res.Status != StatusWarn || res.Code != CodeRemoteProbeRuntimeMissing {
			t.Fatalf("got %+v", res)
		}
		data, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"code":"remote_probe_runtime_missing"`) {
			t.Errorf("json = %s, want code field", data)
		}
	})

	t.Run("Hy2 installed schedules service.hy2, port.hy2, config.hy2", func(t *testing.T) {
		checks := ChecksForComponents(ComponentSpec{
			Hy2Enabled:   true,
			Hy2Installed: true,
		})
		ids := idsOf(checks)
		for _, want := range []string{"service.hy2", "port.hy2", "config.hy2", "disk.space"} {
			if !has(ids, want) {
				t.Errorf("missing %s in %v", want, ids)
			}
		}
		if has(ids, "service.caddy") || has(ids, "service.reality") {
			t.Errorf("unexpected non-hy2 checks in %v", ids)
		}
	})

	t.Run("Hy2 failed reports instance.hy2 FAIL", func(t *testing.T) {
		checks := ChecksForComponents(ComponentSpec{
			Hy2Enabled: true,
			Hy2Failed:  true,
			Hy2Reason:  "unfinished hysteria2 transaction",
		})
		ids := idsOf(checks)
		if !has(ids, "instance.hy2") {
			t.Fatalf("missing instance.hy2 in %v", ids)
		}
		res := checks[0].Run(context.Background(), Config{})
		if res.Status != StatusFail || !strings.Contains(res.Message, "unfinished hysteria2 transaction") {
			t.Fatalf("instance.hy2 = %+v", res)
		}
	})

	t.Run("port.hy2 and config.hy2 execution paths", func(t *testing.T) {
		if !parseUDPPort("  sl  local_address rem_address st\n   0: 00000000:20FB 00000000:0000 07\n", 8443) {
			t.Fatal("parseUDPPort should match hex 20FB (8443)")
		}
		if parseUDPPort("  sl  local_address rem_address st\n   0: 00000000:01BB 00000000:0000 07\n", 8443) {
			t.Fatal("parseUDPPort should not match 443 when looking for 8443")
		}
		cfg := Config{
			Hy2SingboxBin: "/usr/local/lib/proxyctl-hy2/versions/1.14.1/sing-box",
			Hy2Config:     "/etc/proxyctl-hy2/config.json",
			Runner: fakeRunnerFunc(func(ctx context.Context, name string, args ...string) CommandResult {
				if name == "/usr/local/lib/proxyctl-hy2/versions/1.14.1/sing-box" && len(args) == 3 && args[0] == "check" {
					return CommandResult{ExitCode: 0}
				}
				return CommandResult{ExitCode: 1}
			}),
			Timeouts: DefaultTimeouts(),
		}
		if res := hy2ConfigCheck().Run(context.Background(), cfg); res.Status != StatusPass {
			t.Errorf("config.hy2 = %+v, want PASS", res)
		}
		if res := hy2PortCheck().Run(context.Background(), Config{Timeouts: DefaultTimeouts()}); res.Status != StatusFail {
			t.Errorf("port.hy2 with no port = %+v, want FAIL", res)
		}
		if res := hy2ConfigCheck().Run(context.Background(), Config{Timeouts: DefaultTimeouts()}); res.Status != StatusFail {
			t.Errorf("config.hy2 with no bin = %+v, want FAIL", res)
		}
	})
}

type fakeRunnerFunc func(ctx context.Context, name string, args ...string) CommandResult

func (f fakeRunnerFunc) Run(ctx context.Context, name string, args ...string) CommandResult {
	return f(ctx, name, args...)
}
