package hy2node

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// SelfcheckParams configures the three-endpoint local Hysteria2 self-check (§6.2).
type SelfcheckParams struct {
	SingboxBin    string
	ListenPort    int
	Password      string
	ObfsPassword  string
	SNI           string
	SelfcheckPort int
	Timeout       time.Duration
}

// RenderSelfcheckClientConfig renders the temporary sing-box client config
// for local three-endpoint self-check (explicitly setting tls.insecure=true
// and server_name=<sni> per spec §6.2).
func RenderSelfcheckClientConfig(mixedPort int, p SelfcheckParams) ([]byte, error) {
	cfg := map[string]interface{}{
		"log": map[string]interface{}{
			"level": "error",
		},
		"inbounds": []interface{}{
			map[string]interface{}{
				"type":        "mixed",
				"tag":         "mixed-in",
				"listen":      "127.0.0.1",
				"listen_port": mixedPort,
			},
		},
		"outbounds": []interface{}{
			map[string]interface{}{
				"type":        "hysteria2",
				"tag":         "proxy",
				"server":      "127.0.0.1",
				"server_port": p.ListenPort,
				"password":    p.Password,
				"obfs": map[string]interface{}{
					"type":     "salamander",
					"password": p.ObfsPassword,
				},
				"tls": map[string]interface{}{
					"enabled":     true,
					"insecure":    true,
					"server_name": p.SNI,
				},
			},
		},
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// RunSelfcheck executes spec §6.2's three-endpoint local self-check:
// temporary Hy2 client (private sing-box) -> local proxyctl-hy2
// (127.0.0.1:<listen_port>) -> proxyctl-owned HTTP endpoint
// (127.0.0.1:<selfcheck_port>) returning a random nonce.
// On timeout, cancellation, or completion, the temporary client process group
// is killed with SIGKILL and waited, the temp config removed, and the HTTP
// listener closed.
func RunSelfcheck(ctx context.Context, p SelfcheckParams) error {
	if p.SingboxBin == "" {
		return errors.New("selfcheck: empty sing-box binary path")
	}
	if p.Timeout <= 0 {
		p.Timeout = 15 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()

	nonceBytes := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, nonceBytes); err != nil {
		return fmt.Errorf("selfcheck: generate nonce: %w", err)
	}
	nonce := hex.EncodeToString(nonceBytes)

	// 1. Start local HTTP endpoint on 127.0.0.1:<SelfcheckPort>.
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p.SelfcheckPort))
	if err != nil {
		return fmt.Errorf("selfcheck: listen 127.0.0.1:%d: %w", p.SelfcheckPort, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/"+nonce, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, nonce)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		_ = srv.Serve(ln)
	}()
	defer func() {
		_ = srv.Close()
		_ = ln.Close()
	}()

	// 2. Pick ephemeral mixed-inbound port for the temporary sing-box client.
	mixedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("selfcheck: pick mixed port: %w", err)
	}
	mixedPort := mixedLn.Addr().(*net.TCPAddr).Port
	_ = mixedLn.Close()

	clientCfg, err := RenderSelfcheckClientConfig(mixedPort, p)
	if err != nil {
		return fmt.Errorf("selfcheck: render client config: %w", err)
	}
	tmpCfg, err := os.CreateTemp("", "proxyctl-hy2-selfcheck-*.json")
	if err != nil {
		return fmt.Errorf("selfcheck: create temp config: %w", err)
	}
	tmpCfgPath := tmpCfg.Name()
	defer os.Remove(tmpCfgPath)
	if _, err := tmpCfg.Write(clientCfg); err != nil {
		_ = tmpCfg.Close()
		return fmt.Errorf("selfcheck: write temp config: %w", err)
	}
	if err := tmpCfg.Close(); err != nil {
		return fmt.Errorf("selfcheck: close temp config: %w", err)
	}

	// 3. Start temporary sing-box client in its own process group.
	cmd := exec.Command(p.SingboxBin, "run", "-c", tmpCfgPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("selfcheck: start temporary sing-box client: %w", err)
	}
	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()
	cleanupProc := func() {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-waitDone
	}
	defer cleanupProc()

	// 4. Poll HTTP GET through the temporary proxy until nonce matches or ctx expires.
	proxyURL, err := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", mixedPort))
	if err != nil {
		return err
	}
	httpClient := &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyURL(proxyURL),
		},
		Timeout: 3 * time.Second,
	}
	defer httpClient.CloseIdleConnections()

	targetURL := fmt.Sprintf("http://127.0.0.1:%d/%s", p.SelfcheckPort, nonce)
	var lastErr error
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()

	for {
		req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
		if rerr != nil {
			return rerr
		}
		resp, derr := httpClient.Do(req)
		if derr == nil {
			body, berr := io.ReadAll(io.LimitReader(resp.Body, 256))
			_ = resp.Body.Close()
			if berr == nil && resp.StatusCode == http.StatusOK && string(body) == nonce {
				return nil
			}
			lastErr = fmt.Errorf("status=%d body=%q err=%v", resp.StatusCode, string(body), berr)
		} else {
			lastErr = derr
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("selfcheck timed out or cancelled (%w; last=%v)", ctx.Err(), lastErr)
		case err := <-waitDone:
			// Re-put so defer cleanupProc doesn't deadlock waiting on waitDone.
			waitDone <- err
			return fmt.Errorf("selfcheck: temporary sing-box client exited early: %v (last=%v)", err, lastErr)
		case <-ticker.C:
		}
	}
}
