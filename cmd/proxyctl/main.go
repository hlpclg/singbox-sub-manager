package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/hlpclg/singbox-sub-manager/internal/hostlock"
	"github.com/hlpclg/singbox-sub-manager/internal/nodes"
	"github.com/hlpclg/singbox-sub-manager/internal/render"
	"github.com/hlpclg/singbox-sub-manager/internal/subscriptionvalidate"
)

const defaultSubscriptionRoot = "/var/www/proxy-sub"

type mergeLockEnv struct {
	subRoot         string
	lockPaths       hostlock.Paths
	acquire         func(ctx context.Context, paths hostlock.Paths, opts hostlock.AcquireOptions, levels ...hostlock.Level) (*hostlock.Lease, error)
	write           func(outputDir string, ns []nodes.Node) error
	publishTxnDir   string
	publishTombGlob string
}

var newMergeLockEnv = productionMergeLockEnv

func productionMergeLockEnv() mergeLockEnv {
	return mergeLockEnv{
		subRoot:         defaultSubscriptionRoot,
		lockPaths:       hostlock.ProdPaths(),
		acquire:         hostlock.Acquire,
		write:           render.Write,
		publishTxnDir:   publishTxnDir,
		publishTombGlob: publishTombGlob,
	}
}

// resolvePathForContainment resolves p component-by-component from left to
// right (matching kernel symlink semantics without lexically collapsing ".."
// before expanding preceding symlinks), including dangling symlink targets, so
// paths like "dirlink/../tok/clash.yaml" that land inside subRoot cannot bypass
// locking or publish-transaction guards.
func resolvePathForContainment(p string) (string, error) {
	raw := p
	if !filepath.IsAbs(raw) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		raw = wd + string(filepath.Separator) + raw
	}
	cur := string(filepath.Separator)
	rest := splitPathSegments(raw)
	const maxSymlinkHops = 40
	hops := 0
	for len(rest) > 0 {
		seg := rest[0]
		rest = rest[1:]
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, seg)
		if info, err := os.Lstat(next); err == nil && info.Mode()&os.ModeSymlink != 0 {
			hops++
			if hops > maxSymlinkHops {
				return "", fmt.Errorf("too many levels of symbolic links resolving %s", p)
			}
			target, rerr := os.Readlink(next)
			if rerr != nil {
				return "", rerr
			}
			targetSegs := splitPathSegments(target)
			if filepath.IsAbs(target) {
				cur = string(filepath.Separator)
			}
			rest = append(targetSegs, rest...)
			continue
		}
		cur = next
	}
	return filepath.Clean(cur), nil
}

func splitPathSegments(p string) []string {
	parts := strings.Split(p, string(filepath.Separator))
	out := make([]string, 0, len(parts))
	for _, s := range parts {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func isUnderSubscriptionRoot(outputDir, subRoot string) (bool, error) {
	if subRoot == "" {
		return false, nil
	}
	outResolved, err := resolvePathForContainment(outputDir)
	if err != nil {
		return false, err
	}
	rootResolved, err := resolvePathForContainment(subRoot)
	if err != nil {
		return false, err
	}
	rel, err := filepath.Rel(rootResolved, outResolved)
	if err != nil {
		return false, err
	}
	if rel == "." {
		return true, nil
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)), nil
}

var Version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		return usage(stderr)
	}

	switch args[0] {
	case "node":
		return cmdNode(args[1:], stdout, stderr)
	case "merge":
		return cmdMerge(args[1:], stdout, stderr)
	case "validate":
		return cmdValidate(args[1:], stdout, stderr)
	case "subscription":
		return cmdSubscription(args[1:], stdout, stderr)
	case "monitor":
		return cmdMonitor(args[1:], stdout, stderr)
	case "health":
		return cmdHealth(args[1:], stdout, stderr)
	case "backup":
		return cmdBackup(args[1:], stdout, stderr)
	case "restore":
		return cmdRestore(args[1:], stdout, stderr)
	case "version":
		fmt.Fprintln(stdout, Version)
		return 0
	default:
		return usage(stderr)
	}
}

func usage(stderr io.Writer) int {
	fmt.Fprintln(stderr, "usage: proxyctl <command> [args]")
	fmt.Fprintln(stderr, "commands:")
	fmt.Fprintln(stderr, "  node     list|add|edit|remove|enable|disable|migrate|publish")
	fmt.Fprintln(stderr, "  merge    --nodes nodes.conf --output DIR")
	fmt.Fprintln(stderr, "  validate --nodes nodes.conf")
	fmt.Fprintln(stderr, "  subscription build --nodes nodes.conf --output DIR")
	fmt.Fprintln(stderr, "  health   [--json] [--verbose] [--domain DOMAIN] [--remote --nodes PATH]")
	fmt.Fprintln(stderr, "  monitor  [pause|resume|status]")
	fmt.Fprintln(stderr, "  backup   [--out PATH] [--keep N] | list")
	fmt.Fprintln(stderr, "  restore  <archive-path> [--dry-run] [--no-restart]")
	fmt.Fprintln(stderr, "  version  -- show version")
	return 2
}

func cmdMerge(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("merge", flag.ContinueOnError)
	fs.SetOutput(stderr)
	nodeFile := fs.String("nodes", "nodes.conf", "node configuration file")
	output := fs.String("output", ".", "output directory")
	l1FD := fs.Int("l1-fd", -1, "inherited L1 lock file descriptor (internal)")
	l2FD := fs.Int("l2-fd", -1, "inherited L2 lock file descriptor (internal)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	hasL1 := set["l1-fd"]
	hasL2 := set["l2-fd"]
	if hasL1 != hasL2 {
		fmt.Fprintln(stderr, "error: --l1-fd and --l2-fd must be provided together")
		return 2
	}
	if hasL1 && (*l1FD < 0 || *l2FD < 0) {
		fmt.Fprintln(stderr, "error: --l1-fd and --l2-fd must be non-negative integers")
		return 2
	}

	env := newMergeLockEnv()
	underLiveRoot, err := mergeTargetsLiveRoot(*output, env.subRoot)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}

	if hasL1 || underLiveRoot {
		var opts hostlock.AcquireOptions
		if hasL1 {
			opts.Inherited = map[hostlock.Level]int{
				hostlock.L1: *l1FD,
				hostlock.L2: *l2FD,
			}
		}
		lease, err := env.acquire(context.Background(), env.lockPaths, opts, hostlock.L1, hostlock.L2)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		defer lease.Release()
	}

	if underLiveRoot {
		if reason := publishTxnGuardReason(env.publishTxnDir, env.publishTombGlob); reason != "" {
			fmt.Fprintln(stderr, "error:", reason)
			return 1
		}
	}

	ns, err := nodes.ParseFile(*nodeFile)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	ns = nodes.Enabled(ns)
	if len(ns) == 0 {
		fmt.Fprintln(stderr, "error: no enabled nodes")
		return 1
	}
	writeFn := env.write
	if writeFn == nil {
		writeFn = render.Write
	}
	if err := writeFn(*output, ns); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	fmt.Fprintf(stdout, "generated %d nodes in %s\n", len(ns), *output)
	return 0
}

// mergeTargetsLiveRoot reports whether outputDir itself OR either of the
// subscription output files it writes (clash.yaml / sr.txt, including symlink
// targets) resolves inside subRoot.
func mergeTargetsLiveRoot(outputDir, subRoot string) (bool, error) {
	if subRoot == "" {
		return false, nil
	}
	for _, candidate := range []string{
		outputDir,
		filepath.Join(outputDir, "clash.yaml"),
		filepath.Join(outputDir, "sr.txt"),
	} {
		in, err := isUnderSubscriptionRoot(candidate, subRoot)
		if err != nil {
			return false, err
		}
		if in {
			return true, nil
		}
	}
	return false, nil
}

func cmdValidate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	nodeFile := fs.String("nodes", "nodes.conf", "node configuration file")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	ns, err := nodes.ParseFile(*nodeFile)
	if err != nil {
		fmt.Fprintln(stderr, "validation failed: nodes.conf error:", err)
		return 1
	}
	ns = nodes.Enabled(ns)
	if len(ns) == 0 {
		fmt.Fprintln(stderr, "validation failed: no enabled nodes")
		return 1
	}

	if _, err := subscriptionvalidate.Validate(ns); err != nil {
		fmt.Fprintln(stderr, "validation failed:", err)
		return 1
	}

	fmt.Fprintln(stdout, "validation passed")
	return 0
}

func cmdSubscription(args []string, stdout, stderr io.Writer) int {
	if len(args) < 1 || args[0] != "build" {
		fmt.Fprintln(stderr, "usage: proxyctl subscription build --nodes nodes.conf --output DIR")
		return 2
	}
	return cmdMerge(args[1:], stdout, stderr)
}
