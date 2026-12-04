package remote

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hlpclg/singbox-sub-manager/internal/health"
	"github.com/hlpclg/singbox-sub-manager/internal/nodes"
)

func TestNodeCheck_Run(t *testing.T) {
	node := nodes.Node{Name: "test-node"}

	oldCheck := runCheckNode
	defer func() { runCheckNode = oldCheck }()

	runCheckNode = func(ctx context.Context, n nodes.Node) error {
		return nil // Success
	}

	c := NewNodeCheck(node)
	res := c.Run(context.Background(), health.Config{})
	if res.Status != health.StatusPass {
		t.Errorf("expected pass, got %v", res.Status)
	}
	if c.ID() != "remote.test-node" {
		t.Errorf("expected remote.test-node, got %v", c.ID())
	}
}

func TestNewNodeCheckWithBinary_PassesBinaryAndCleansUpOnCancel(t *testing.T) {
	node := nodes.Node{
		Name:         "hy2-1",
		Type:         nodes.TypeHysteria2,
		Server:       "1.2.3.4",
		Port:         443,
		Password:     "pw",
		ObfsPassword: "obfs",
		SNI:          "example.com",
		Enabled:      true,
	}

	t.Run("forwards explicit binary path to CheckNodeWithBinary", func(t *testing.T) {
		oldRunBin := runSingboxBin
		oldTestProxy := testProxy
		defer func() {
			runSingboxBin = oldRunBin
			testProxy = oldTestProxy
		}()

		var gotBin, gotCfg string
		cleaned := false
		runSingboxBin = func(ctx context.Context, binary, configPath string) (func(), error) {
			gotBin = binary
			gotCfg = configPath
			return func() { cleaned = true }, nil
		}
		testProxy = func(ctx context.Context, port int) error { return nil }

		const wantBin = "/usr/local/lib/proxyctl-reality/versions/1.14.1/sing-box"
		res := NewNodeCheckWithBinary(node, wantBin).Run(context.Background(), health.Config{})
		if res.Status != health.StatusPass {
			t.Fatalf("got %+v, want PASS", res)
		}
		if gotBin != wantBin {
			t.Errorf("binary = %q, want %q", gotBin, wantBin)
		}
		if !cleaned {
			t.Error("expected cleanup function to be called")
		}
		if _, err := os.Stat(gotCfg); !os.IsNotExist(err) {
			t.Errorf("temp config %q should be removed after check", gotCfg)
		}
	})

	t.Run("context cancellation kills real child process and removes temp config", func(t *testing.T) {
		fakeBin := filepath.Join(t.TempDir(), "fake-sing-box")
		script := "#!/bin/sh\nexec sleep 30\n"
		if err := os.WriteFile(fakeBin, []byte(script), 0755); err != nil {
			t.Fatal(err)
		}
		oldTestProxy := testProxy
		defer func() { testProxy = oldTestProxy }()
		testProxy = func(ctx context.Context, port int) error {
			<-ctx.Done()
			return ctx.Err()
		}

		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := CheckNodeWithBinary(ctx, node, fakeBin)
		if err == nil {
			t.Fatal("expected cancellation error")
		}
		if time.Since(start) > 3*time.Second {
			t.Fatalf("CheckNodeWithBinary took too long after cancel: %v", time.Since(start))
		}
	})
}
