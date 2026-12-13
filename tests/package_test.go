package tests

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	return filepath.Dir(wd)
}

func writeFile(t *testing.T, path, content string, perm os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	info, err := os.Stat(src)
	if err != nil {
		t.Fatalf("stat %s: %v", src, err)
	}
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	writeFile(t, dst, string(data), info.Mode().Perm())
}

func cleanGitEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_") {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = cleanGitEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, out)
	}
	return string(out)
}

var thirteenTestdataFixtures = []string{
	"internal/backup/testdata/v0.7.0-backup.tar.gz",
	"internal/realitynode/testdata/probe/reality.service",
	"internal/realitynode/testdata/probe/server_config.golden.json",
	"internal/realitynode/testdata/v0.10/installed/etc/proxyctl-reality/config.json",
	"internal/realitynode/testdata/v0.10/installed/etc/systemd/system/proxyctl-reality.service",
	"internal/realitynode/testdata/v0.10/installed/usr/local/lib/proxyctl-reality/versions/1.14.1/sing-box",
	"internal/realitynode/testdata/v0.10/installed/var/lib/proxyctl-reality/instance.json",
	"internal/realitynode/testdata/v0.10/installed/var/lib/proxyctl-reality/manifest.json",
	"internal/realitynode/testdata/v0.10/installed/var/lib/proxyctl-reality/secrets.json",
	"internal/realitynode/testdata/v0.10/uninstalled/var/lib/proxyctl-reality/instance.json",
	"internal/realitynode/testdata/v0.10/uninstalled/var/lib/proxyctl-reality/manifest.json",
	"internal/realitynode/testdata/v0.10/uninstalled/var/lib/proxyctl-reality/secrets.json",
	"internal/transaction/testdata/schema1/journal.json",
}

type mockRepo struct {
	dir     string
	shimDir string
	logFile string
}

func newMockRepo(t *testing.T, initGit bool) *mockRepo {
	t.Helper()
	base := t.TempDir()
	dir := filepath.Join(base, "repo")
	shimDir := filepath.Join(base, "shims")
	logFile := filepath.Join(base, "go-shim.log")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir repo: %v", err)
	}
	if err := os.MkdirAll(shimDir, 0o755); err != nil {
		t.Fatalf("mkdir shims: %v", err)
	}

	root := repoRoot(t)
	copyFile(t, filepath.Join(root, "Makefile"), filepath.Join(dir, "Makefile"))
	pkgScript := filepath.Join(root, "scripts", "package-archive.sh")
	if _, err := os.Stat(pkgScript); err == nil {
		copyFile(t, pkgScript, filepath.Join(dir, "scripts", "package-archive.sh"))
	}

	writeFile(t, filepath.Join(dir, ".gitignore"), "bin/\ndist/\n*.log\n.env\nnodes.conf\n.agent/\n.DS_Store\n.workbuddy/\n/proxyctl\nplan.md\n", 0o644)
	writeFile(t, filepath.Join(dir, "AGENTS.md"), "# mock agents\n", 0o644)
	writeFile(t, filepath.Join(dir, "LICENSE"), "MIT\n", 0o644)
	writeFile(t, filepath.Join(dir, "README.md"), "# committed readme\n", 0o644)
	writeFile(t, filepath.Join(dir, "SECURITY.md"), "# committed security\n", 0o644)
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/mock\n\ngo 1.22\n", 0o644)
	writeFile(t, filepath.Join(dir, "go.sum"), "", 0o644)
	writeFile(t, filepath.Join(dir, "install-proxy.sh"), "#!/usr/bin/env bash\necho committed-install\n", 0o755)
	writeFile(t, filepath.Join(dir, "merge-nodes.sh"), "#!/usr/bin/env bash\necho committed-merge\n", 0o755)
	writeFile(t, filepath.Join(dir, "bootstrap-node.sh"), "#!/usr/bin/env bash\necho committed-bootstrap\n", 0o755)
	writeFile(t, filepath.Join(dir, ".github/workflows/ci.yml"), "name: CI\n", 0o644)
	writeFile(t, filepath.Join(dir, ".github/workflows/release.yml"), "name: Release\n", 0o644)
	writeFile(t, filepath.Join(dir, "cmd/proxyctl/main.go"), "package main\nfunc main() {}\n", 0o644)
	writeFile(t, filepath.Join(dir, "docs/packaging.md"), "# packaging\n", 0o644)
	writeFile(t, filepath.Join(dir, "examples/nodes.conf.example"), "# example\n", 0o644)
	writeFile(t, filepath.Join(dir, "internal/sample/sample.go"), "package sample\n", 0o644)
	writeFile(t, filepath.Join(dir, "tests/test_release_assets.sh"), "#!/usr/bin/env bash\nexit 0\n", 0o755)
	writeFile(t, filepath.Join(dir, "tests/package_test.go"), "package tests\n", 0o644)
	for _, rel := range thirteenTestdataFixtures {
		writeFile(t, filepath.Join(dir, rel), "mock-fixture:"+rel+"\n", 0o644)
	}

	if initGit {
		runGit(t, dir, "init", "-q")
		runGit(t, dir, "config", "user.name", "Test User")
		runGit(t, dir, "config", "user.email", "test@example.com")
		runGit(t, dir, "add", ".")
		runGit(t, dir, "commit", "-q", "-m", "initial mock commit")
	}

	m := &mockRepo{dir: dir, shimDir: shimDir, logFile: logFile}
	m.installGoShim(t, "")
	return m
}

func (m *mockRepo) installGoShim(t *testing.T, extraCase string) {
	t.Helper()
	script := `#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "` + m.logFile + `"
` + extraCase + `
if [[ "${1:-}" == "build" ]]; then
  out="" prev=""
  for arg in "$@"; do
    if [[ "$prev" == "-o" ]]; then out="$arg"; break; fi
    prev="$arg"
  done
  if [[ -n "$out" ]]; then
    mkdir -p "$(dirname "$out")"
    printf '#!/usr/bin/env bash\necho mock-proxyctl\n' > "$out"
    chmod 0755 "$out"
  fi
fi
exit 0
`
	writeFile(t, filepath.Join(m.shimDir, "go"), script, 0o755)
}

func (m *mockRepo) makeEnv(extra ...string) []string {
	env := cleanGitEnv(os.Environ())
	var out []string
	pathSet := false
	for _, kv := range env {
		if strings.HasPrefix(kv, "PATH=") {
			out = append(out, "PATH="+m.shimDir+":"+strings.TrimPrefix(kv, "PATH="))
			pathSet = true
		} else {
			out = append(out, kv)
		}
	}
	if !pathSet {
		out = append(out, "PATH="+m.shimDir+":/usr/local/bin:/usr/bin:/bin")
	}
	out = append(out, extra...)
	return out
}

func (m *mockRepo) runCmd(t *testing.T, extraEnv []string, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = m.dir
	cmd.Env = m.makeEnv(extraEnv...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (m *mockRepo) runMake(t *testing.T, extraEnv ...string) (string, error) {
	t.Helper()
	return m.runCmd(t, extraEnv, "make", "package")
}

func realGitBin(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("lookpath git: %v", err)
	}
	return p
}

func readArchiveEntries(t *testing.T, archivePath string) map[string]string {
	t.Helper()
	f, err := os.Open(archivePath)
	if err != nil {
		t.Fatalf("open archive %s: %v", archivePath, err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader %s: %v", archivePath, err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	entries := make(map[string]string)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("tar next: %v", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		if hdr.Typeflag == tar.TypeDir {
			entries[hdr.Name] = "<dir>"
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatalf("tar read %s: %v", hdr.Name, err)
		}
		entries[hdr.Name] = string(data)
	}
	return entries
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func distEntryNames(t *testing.T, repoDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(repoDir, "dist"))
	if err != nil {
		t.Fatalf("readdir dist: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", path)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func waitForProcessDead(t *testing.T, pid int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		err := syscall.Kill(pid, 0)
		if err == syscall.ESRCH {
			return
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatalf("child pid %d still alive after %v (kill(0)=%v)", pid, timeout, err)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestPackageNormalAllowlistRootLayoutAndPreservesUnrelatedDistFiles(t *testing.T) {
	m := newMockRepo(t, true)
	unrelated := filepath.Join(m.dir, "dist", ".proxy-installer.tar.gz.tmp.unrelated")
	writeFile(t, unrelated, "keep-me\n", 0o600)

	out, err := m.runMake(t)
	if err != nil {
		t.Fatalf("make package failed: %v\n%s", err, out)
	}

	archivePath := filepath.Join(m.dir, "dist", "proxy-installer.tar.gz")
	info, err := os.Lstat(archivePath)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("archive missing or non-regular: err=%v", err)
	}
	if data, rerr := os.ReadFile(unrelated); rerr != nil || string(data) != "keep-me\n" {
		t.Fatalf("unrelated file in dist was deleted or modified: err=%v data=%q", rerr, data)
	}

	logBytes, err := os.ReadFile(m.logFile)
	if err != nil {
		t.Fatalf("read go shim log: %v", err)
	}
	for _, want := range []string{"test ./...", "vet ./...", "build -trimpath -o bin/proxyctl ./cmd/proxyctl"} {
		if !strings.Contains(string(logBytes), want) {
			t.Fatalf("expected gate %q in go log:\n%s", want, string(logBytes))
		}
	}

	entries := readArchiveEntries(t, archivePath)
	for name := range entries {
		if !strings.HasPrefix(name, "./") {
			t.Fatalf("archive entry %q does not have ./ root layout", name)
		}
	}

	required := []string{
		"./.gitignore", "./AGENTS.md", "./LICENSE", "./Makefile", "./README.md", "./SECURITY.md",
		"./bootstrap-node.sh", "./go.mod", "./go.sum", "./install-proxy.sh", "./merge-nodes.sh",
		"./.github/workflows/ci.yml", "./.github/workflows/release.yml",
		"./cmd/proxyctl/main.go", "./docs/packaging.md", "./examples/nodes.conf.example",
		"./internal/sample/sample.go", "./scripts/package-archive.sh",
		"./tests/test_release_assets.sh", "./tests/package_test.go",
	}
	for _, rel := range thirteenTestdataFixtures {
		required = append(required, "./"+rel)
	}
	for _, want := range required {
		if _, ok := entries[want]; !ok {
			t.Fatalf("required entry missing from archive: %s", want)
		}
	}
}

func TestPackageExcludesSensitiveWorkspaceAndCommittedProbes(t *testing.T) {
	m := newMockRepo(t, true)

	// Untracked/ignored workspace files.
	for rel, content := range map[string]string{
		".env": ".env\n", ".env.local": "local\n", "nodes.conf": "real\n", "token": "tok\n",
		"server.key": "k\n", "private.pem": "p\n", "secrets.json": "s\n", "debug.log": "l\n",
		"bin/proxyctl": "b\n", "dist/old.tar.gz": "d\n", ".DS_Store": "m\n",
		".agent/state.json": "a\n", ".workbuddy/note.txt": "w\n", "proxyctl": "r\n", "plan.md": "p\n",
	} {
		writeFile(t, filepath.Join(m.dir, rel), content, 0o600)
	}

	// Committed probe files that must be rejected by positive allowlist + literal pathspecs.
	committedProbes := []string{
		"docs/id_rsa",
		"docs/credentials.json",
		"docs/*",
		"docs/*.md",
		"docs/leaked.pem",
		"docs/.hidden.md",
		"internal/backup/testdata/.env",
		"cmd/secrets.json",
		"cmd/debug.log",
		"committed_secret.key",
	}
	for _, rel := range committedProbes {
		writeFile(t, filepath.Join(m.dir, rel), "probe-secret:"+rel+"\n", 0o600)
	}
	addArgs := append([]string{"add", "-f", "--"}, committedProbes...)
	runGit(t, m.dir, addArgs...)
	runGit(t, m.dir, "commit", "-q", "-m", "commit probe files")

	out, err := m.runMake(t)
	if err != nil {
		t.Fatalf("make package failed: %v\n%s", err, out)
	}

	entries := readArchiveEntries(t, filepath.Join(m.dir, "dist", "proxy-installer.tar.gz"))
	forbidden := []string{
		"./.git", "./.git/HEAD", "./.env", "./.env.local", "./nodes.conf", "./token",
		"./server.key", "./private.pem", "./secrets.json", "./debug.log",
		"./bin/proxyctl", "./dist/old.tar.gz", "./dist/proxy-installer.tar.gz",
		"./.DS_Store", "./.agent/state.json", "./.workbuddy/note.txt", "./proxyctl", "./plan.md",
	}
	for _, rel := range committedProbes {
		forbidden = append(forbidden, "./"+rel)
	}
	for _, bad := range forbidden {
		if _, ok := entries[bad]; ok {
			t.Fatalf("forbidden file leaked into archive: %s", bad)
		}
	}
	for _, keep := range []string{
		"./examples/nodes.conf.example",
		"./internal/backup/testdata/v0.7.0-backup.tar.gz",
		"./internal/realitynode/testdata/v0.10/installed/var/lib/proxyctl-reality/secrets.json",
		"./internal/realitynode/testdata/v0.10/uninstalled/var/lib/proxyctl-reality/secrets.json",
	} {
		if _, ok := entries[keep]; !ok {
			t.Fatalf("expected compatible fixture missing: %s", keep)
		}
	}
}

func TestPackageExcludesDirtyStagedAndUnstagedChanges(t *testing.T) {
	m := newMockRepo(t, true)

	writeFile(t, filepath.Join(m.dir, "README.md"), "# UNSTAGED_SECRET_TOKEN\n", 0o644)
	writeFile(t, filepath.Join(m.dir, "install-proxy.sh"), "#!/usr/bin/env bash\necho STAGED_SECRET_TOKEN\n", 0o755)
	runGit(t, m.dir, "add", "install-proxy.sh")
	writeFile(t, filepath.Join(m.dir, "cmd/proxyctl/staged_only.go"), "package main\n", 0o644)
	runGit(t, m.dir, "add", "cmd/proxyctl/staged_only.go")

	out, err := m.runMake(t)
	if err != nil {
		t.Fatalf("make package failed: %v\n%s", err, out)
	}

	entries := readArchiveEntries(t, filepath.Join(m.dir, "dist", "proxy-installer.tar.gz"))
	if got := entries["./README.md"]; got != "# committed readme\n" {
		t.Fatalf("README.md leaked unstaged edit: got %q", got)
	}
	if got := entries["./install-proxy.sh"]; got != "#!/usr/bin/env bash\necho committed-install\n" {
		t.Fatalf("install-proxy.sh leaked staged edit: got %q", got)
	}
	if _, ok := entries["./cmd/proxyctl/staged_only.go"]; ok {
		t.Fatalf("staged-only file leaked into archive")
	}
}

func TestPackageRepeatRunDeterministicAndClean(t *testing.T) {
	m := newMockRepo(t, true)
	archivePath := filepath.Join(m.dir, "dist", "proxy-installer.tar.gz")

	if out, err := m.runMake(t); err != nil {
		t.Fatalf("first make package failed: %v\n%s", err, out)
	}
	sum1 := sha256File(t, archivePath)

	if out, err := m.runMake(t); err != nil {
		t.Fatalf("second make package failed: %v\n%s", err, out)
	}
	sum2 := sha256File(t, archivePath)

	if sum1 != sum2 {
		t.Fatalf("repeat run changed archive sha256: %s != %s", sum1, sum2)
	}
	names := distEntryNames(t, m.dir)
	if len(names) != 1 || names[0] != "proxy-installer.tar.gz" {
		t.Fatalf("unexpected files left in dist: %v", names)
	}
}

func TestPackageRejectsWrongGitRootAndSymlinks(t *testing.T) {
	t.Run("non_git_dir", func(t *testing.T) {
		m := newMockRepo(t, false)
		if out, err := m.runMake(t); err == nil {
			t.Fatalf("expected failure in non-git dir:\n%s", out)
		}
		if _, err := os.Lstat(filepath.Join(m.dir, "dist", "proxy-installer.tar.gz")); !os.IsNotExist(err) {
			t.Fatalf("expected no archive, err=%v", err)
		}
	})

	t.Run("subdirectory_of_parent_git_repo", func(t *testing.T) {
		parent := t.TempDir()
		runGit(t, parent, "init", "-q")
		runGit(t, parent, "config", "user.name", "T")
		runGit(t, parent, "config", "user.email", "t@e")
		writeFile(t, filepath.Join(parent, "root.txt"), "p\n", 0o644)
		runGit(t, parent, "add", ".")
		runGit(t, parent, "commit", "-q", "-m", "parent")

		m := newMockRepo(t, false)
		sub := filepath.Join(parent, "sub")
		if err := os.Rename(m.dir, sub); err != nil {
			t.Fatalf("move repo: %v", err)
		}
		m.dir = sub
		if out, err := m.runMake(t); err == nil {
			t.Fatalf("expected failure in parent subdir:\n%s", out)
		}
	})

	t.Run("external_git_dir_env", func(t *testing.T) {
		m := newMockRepo(t, true)
		other := newMockRepo(t, true)
		if out, err := m.runMake(t, "GIT_DIR="+filepath.Join(other.dir, ".git")); err == nil {
			t.Fatalf("expected failure with external GIT_DIR:\n%s", out)
		}
	})

	t.Run("dist_is_symlink", func(t *testing.T) {
		m := newMockRepo(t, true)
		outside := t.TempDir()
		keepFile := filepath.Join(outside, "keep.txt")
		writeFile(t, keepFile, "do-not-touch\n", 0o644)
		if err := os.Symlink(outside, filepath.Join(m.dir, "dist")); err != nil {
			t.Fatalf("symlink dist: %v", err)
		}
		if out, err := m.runMake(t); err == nil {
			t.Fatalf("expected failure when dist is symlink:\n%s", out)
		}
		if _, err := os.Lstat(filepath.Join(outside, "proxy-installer.tar.gz")); !os.IsNotExist(err) {
			t.Fatalf("archive escaped via dist symlink")
		}
		if data, err := os.ReadFile(keepFile); err != nil || string(data) != "do-not-touch\n" {
			t.Fatalf("outside file altered: err=%v data=%q", err, data)
		}
	})

	t.Run("output_is_symlink", func(t *testing.T) {
		m := newMockRepo(t, true)
		outside := t.TempDir()
		target := filepath.Join(outside, "target.txt")
		writeFile(t, target, "original\n", 0o644)
		if err := os.MkdirAll(filepath.Join(m.dir, "dist"), 0o755); err != nil {
			t.Fatalf("mkdir dist: %v", err)
		}
		if err := os.Symlink(target, filepath.Join(m.dir, "dist", "proxy-installer.tar.gz")); err != nil {
			t.Fatalf("symlink output: %v", err)
		}
		if out, err := m.runMake(t); err == nil {
			t.Fatalf("expected failure when output is symlink:\n%s", out)
		}
		if data, err := os.ReadFile(target); err != nil || string(data) != "original\n" {
			t.Fatalf("symlink target altered: err=%v data=%q", err, data)
		}
	})
}

func TestPackageFailureLeavesNoStaleArtifactAndPreservesUnrelated(t *testing.T) {
	realGit := realGitBin(t)

	t.Run("check_fails", func(t *testing.T) {
		m := newMockRepo(t, true)
		if out, err := m.runMake(t); err != nil {
			t.Fatalf("seed failed: %v\n%s", err, out)
		}
		unrelated := filepath.Join(m.dir, "dist", ".proxy-installer.tar.gz.tmp.unrelated")
		writeFile(t, unrelated, "keep\n", 0o600)

		m.installGoShim(t, `if [[ "${1:-}" == "test" ]]; then exit 1; fi`)
		if out, err := m.runMake(t); err == nil {
			t.Fatalf("expected check failure:\n%s", out)
		}
		if names := distEntryNames(t, m.dir); len(names) != 1 || names[0] != ".proxy-installer.tar.gz.tmp.unrelated" {
			t.Fatalf("unexpected dist entries after check failure: %v", names)
		}
	})

	t.Run("build_fails", func(t *testing.T) {
		m := newMockRepo(t, true)
		if out, err := m.runMake(t); err != nil {
			t.Fatalf("seed failed: %v\n%s", err, out)
		}
		m.installGoShim(t, `if [[ "${1:-}" == "build" ]]; then exit 1; fi`)
		if out, err := m.runMake(t); err == nil {
			t.Fatalf("expected build failure:\n%s", out)
		}
		if names := distEntryNames(t, m.dir); len(names) != 0 {
			t.Fatalf("unexpected dist entries after build failure: %v", names)
		}
	})

	t.Run("ls_tree_partial_failure", func(t *testing.T) {
		m := newMockRepo(t, true)
		if out, err := m.runMake(t); err != nil {
			t.Fatalf("seed failed: %v\n%s", err, out)
		}
		writeFile(t, filepath.Join(m.shimDir, "git"), `#!/usr/bin/env bash
if [[ "${1:-}" == "ls-tree" ]]; then
  printf 'Makefile\0go.mod\0install-proxy.sh\0merge-nodes.sh\0bootstrap-node.sh\0LICENSE\0'
  exit 1
fi
exec "`+realGit+`" "$@"
`, 0o755)
		if out, err := m.runCmd(t, nil, "bash", "scripts/package-archive.sh"); err == nil {
			t.Fatalf("expected ls-tree failure, got success:\n%s", out)
		}
		if _, err := os.Lstat(filepath.Join(m.dir, "dist", "proxy-installer.tar.gz")); !os.IsNotExist(err) {
			t.Fatalf("stale archive remained after ls-tree failure")
		}
	})

	t.Run("archive_failure_preserves_unrelated", func(t *testing.T) {
		m := newMockRepo(t, true)
		if out, err := m.runMake(t); err != nil {
			t.Fatalf("seed failed: %v\n%s", err, out)
		}
		unrelated := filepath.Join(m.dir, "dist", ".proxy-installer.tar.gz.tmp.unrelated")
		writeFile(t, unrelated, "keep\n", 0o600)

		writeFile(t, filepath.Join(m.shimDir, "git"), `#!/usr/bin/env bash
for a in "$@"; do
  if [[ "$a" == "archive" ]]; then
    out="" prev=""
    for b in "$@"; do
      if [[ "$prev" == "-o" ]]; then out="$b"; break; fi
      prev="$b"
    done
    [[ -n "$out" ]] && printf 'partial' > "$out"
    exit 1
  fi
done
exec "`+realGit+`" "$@"
`, 0o755)
		if out, err := m.runMake(t); err == nil {
			t.Fatalf("expected archive failure:\n%s", out)
		}
		if names := distEntryNames(t, m.dir); len(names) != 1 || names[0] != ".proxy-installer.tar.gz.tmp.unrelated" {
			t.Fatalf("unexpected dist entries after archive failure: %v", names)
		}
	})
}

func TestPackageCancellationAndTimeoutCleanup(t *testing.T) {
	realGit := realGitBin(t)

	installHangingGitShim := func(t *testing.T, m *mockRepo, readyFile, pidFile string) {
		t.Helper()
		writeFile(t, filepath.Join(m.shimDir, "git"), `#!/usr/bin/env bash
for a in "$@"; do
  if [[ "$a" == "archive" ]]; then
    printf '%s\n' "$$" > "`+pidFile+`"
    touch "`+readyFile+`"
    exec sleep 60
  fi
done
exec "`+realGit+`" "$@"
`, 0o755)
	}

	readPID := func(t *testing.T, pidFile string) int {
		t.Helper()
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatalf("read pidfile: %v", err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			t.Fatalf("parse pid %q: %v", string(raw), err)
		}
		return pid
	}

	t.Run("standalone_sigterm_to_script_reaps_child_and_cleans", func(t *testing.T) {
		m := newMockRepo(t, true)
		if out, err := m.runMake(t); err != nil {
			t.Fatalf("seed failed: %v\n%s", err, out)
		}
		unrelated := filepath.Join(m.dir, "dist", ".proxy-installer.tar.gz.tmp.unrelated")
		writeFile(t, unrelated, "keep\n", 0o600)

		tmp := t.TempDir()
		readyFile := filepath.Join(tmp, "ready")
		pidFile := filepath.Join(tmp, "child.pid")
		installHangingGitShim(t, m, readyFile, pidFile)

		var outBuf bytes.Buffer
		cmd := exec.Command("bash", "scripts/package-archive.sh")
		cmd.Dir = m.dir
		cmd.Env = m.makeEnv()
		cmd.Stdout = &outBuf
		cmd.Stderr = &outBuf
		if err := cmd.Start(); err != nil {
			t.Fatalf("start script: %v", err)
		}
		waitForFile(t, readyFile, 10*time.Second)
		childPID := readPID(t, pidFile)

		// Send SIGTERM ONLY to package-archive.sh (not the process group).
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("signal script: %v", err)
		}
		if err := cmd.Wait(); err == nil {
			t.Fatalf("expected non-zero exit on standalone SIGTERM:\n%s", outBuf.String())
		}
		waitForProcessDead(t, childPID, 5*time.Second)
		if names := distEntryNames(t, m.dir); len(names) != 1 || names[0] != ".proxy-installer.tar.gz.tmp.unrelated" {
			t.Fatalf("unexpected dist entries after standalone SIGTERM: %v", names)
		}
	})

	t.Run("make_pgid_sigterm_cleans", func(t *testing.T) {
		m := newMockRepo(t, true)
		if out, err := m.runMake(t); err != nil {
			t.Fatalf("seed failed: %v\n%s", err, out)
		}
		tmp := t.TempDir()
		readyFile := filepath.Join(tmp, "ready")
		pidFile := filepath.Join(tmp, "child.pid")
		installHangingGitShim(t, m, readyFile, pidFile)

		var outBuf bytes.Buffer
		cmd := exec.Command("make", "package")
		cmd.Dir = m.dir
		cmd.Env = m.makeEnv()
		cmd.Stdout = &outBuf
		cmd.Stderr = &outBuf
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatalf("start make: %v", err)
		}
		waitForFile(t, readyFile, 10*time.Second)
		childPID := readPID(t, pidFile)

		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != nil {
			t.Fatalf("signal pgid: %v", err)
		}
		if err := cmd.Wait(); err == nil {
			t.Fatalf("expected non-zero exit on pgid SIGTERM:\n%s", outBuf.String())
		}
		waitForProcessDead(t, childPID, 5*time.Second)
		if names := distEntryNames(t, m.dir); len(names) != 0 {
			t.Fatalf("unexpected dist entries after pgid SIGTERM: %v", names)
		}
	})

	t.Run("timeout_reaps_child_and_cleans", func(t *testing.T) {
		m := newMockRepo(t, true)
		if out, err := m.runMake(t); err != nil {
			t.Fatalf("seed failed: %v\n%s", err, out)
		}
		unrelated := filepath.Join(m.dir, "dist", ".proxy-installer.tar.gz.tmp.unrelated")
		writeFile(t, unrelated, "keep\n", 0o600)

		tmp := t.TempDir()
		readyFile := filepath.Join(tmp, "ready")
		pidFile := filepath.Join(tmp, "child.pid")
		installHangingGitShim(t, m, readyFile, pidFile)

		start := time.Now()
		out, err := m.runCmd(t, []string{"PACKAGE_ARCHIVE_TIMEOUT=1"}, "bash", "scripts/package-archive.sh")
		if err == nil {
			t.Fatalf("expected timeout failure, got success:\n%s", out)
		}
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Fatalf("timeout took too long: %v", elapsed)
		}
		childPID := readPID(t, pidFile)
		waitForProcessDead(t, childPID, 5*time.Second)
		if names := distEntryNames(t, m.dir); len(names) != 1 || names[0] != ".proxy-installer.tar.gz.tmp.unrelated" {
			t.Fatalf("unexpected dist entries after timeout: %v", names)
		}
	})
}
