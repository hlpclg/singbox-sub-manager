package hy2node

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVerifyUDPGate_DualStackAndMultiSocket(t *testing.T) {
	// Port 8443 = 0x20FB
	udp4 := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		"   0: 00000000:20FB 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 10001 2 00000000 0\n"
	udp6 := "  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		"   0: 00000000000000000000000000000000:20FB 00000000000000000000000000000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 10002 2 00000000 0\n"

	wantBin := "/usr/local/lib/proxyctl-hy2/versions/1.14.1/sing-box"
	baseDeps := UDPGateDeps{
		ReadUDP4: func() ([]byte, error) { return []byte(udp4), nil },
		ReadUDP6: func() ([]byte, error) { return []byte(udp6), nil },
		OwnerByInode: func(inodes map[string]bool) (map[string][]int, error) {
			return map[string][]int{
				"10001": {4242},
				"10002": {4242},
			}, nil
		},
		ReadExe: func(pid int) (string, error) {
			if pid == 4242 {
				return wantBin, nil
			}
			return "/usr/bin/other", nil
		},
	}

	if err := VerifyUDPGate("active", 4242, 8443, wantBin, baseDeps); err != nil {
		t.Fatalf("dual-stack multi-socket owned by MainPID failed: %v", err)
	}

	// Second socket owned by another PID must fail.
	foreignDeps := baseDeps
	foreignDeps.OwnerByInode = func(inodes map[string]bool) (map[string][]int, error) {
		return map[string][]int{"10001": {4242}, "10002": {9999}}, nil
	}
	if err := VerifyUDPGate("active", 4242, 8443, wantBin, foreignDeps); err == nil {
		t.Fatal("expected foreign PID on second UDP socket to fail gate")
	}

	// Wrong /proc/<pid>/exe must fail.
	wrongExe := baseDeps
	wrongExe.ReadExe = func(pid int) (string, error) { return "/usr/bin/sing-box", nil }
	if err := VerifyUDPGate("active", 4242, 8443, wantBin, wrongExe); err == nil {
		t.Fatal("expected mismatched exe to fail gate")
	}

	// Inactive unit must fail.
	if err := VerifyUDPGate("inactive", 4242, 8443, wantBin, baseDeps); err == nil {
		t.Fatal("expected inactive unit to fail gate")
	}
}

func TestRunSelfcheck_TimeoutKillsProcessGroupAndClosesListener(t *testing.T) {
	port, err := PickSelfcheckPort(0)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "grandchild.pid")
	fakeBin := filepath.Join(dir, "fake-sing-box")
	script := fmt.Sprintf(`#!/usr/bin/env bash
sleep 30 &
echo $! > %q
wait
`, pidFile)
	if err := os.WriteFile(fakeBin, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}

	err = RunSelfcheck(context.Background(), SelfcheckParams{
		SingboxBin:    fakeBin,
		ListenPort:    8443,
		Password:      "pw1",
		ObfsPassword:  "obfs1",
		SNI:           "www.bing.com",
		SelfcheckPort: port,
		Timeout:       250 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", err)
	}

	// Selfcheck listener must be closed so the port can be re-bound immediately.
	ln, lerr := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if lerr != nil {
		t.Fatalf("selfcheck port %d still bound after timeout: %v", port, lerr)
	}
	_ = ln.Close()
}

func TestRenderSelfcheckClientConfig_SetsTLSInsecure(t *testing.T) {
	raw, err := RenderSelfcheckClientConfig(10808, SelfcheckParams{
		ListenPort:   443,
		Password:     "pw",
		ObfsPassword: "obfs",
		SNI:          "www.bing.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	outb := parsed["outbounds"].([]interface{})[0].(map[string]interface{})
	tlsCfg := outb["tls"].(map[string]interface{})
	if tlsCfg["enabled"] != true || tlsCfg["insecure"] != true || tlsCfg["server_name"] != "www.bing.com" {
		t.Fatalf("unexpected client tls config: %v", tlsCfg)
	}
}
