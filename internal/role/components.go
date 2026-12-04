package role

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/hlpclg/singbox-sub-manager/internal/hy2node"
	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
)

// ErrSingboxRuntimeNotFound is returned when neither a manifest-registered
// private sing-box nor a PATH sing-box binary is available.
var ErrSingboxRuntimeNotFound = errors.New("no sing-box runtime available")

// RealityRuntimeInfo holds trusted runtime metadata read from an Installed
// standalone Reality instance.
type RealityRuntimeInfo struct {
	ListenPort int
	ConfigPath string
	SingboxBin string
}

// Hy2RuntimeInfo holds trusted runtime metadata read from an Installed
// standalone Hysteria2 instance.
type Hy2RuntimeInfo struct {
	ListenPort int
	ConfigPath string
	SingboxBin string
}

// HostComponents is the read-only aggregate view of the host's installed
// components (design spec §3). It never writes to disk or acquires locks.
type HostComponents struct {
	Center  Result
	Reality realitynode.DetectResult
	Hy2     hy2node.DetectResult
}

// CenterEnabled reports whether the subscription center component is enabled
// for health/monitor orchestration (spec §3: role != StatusNo, so StatusUncertain
// remains enabled and visibly reports failure rather than being silently skipped).
func (c HostComponents) CenterEnabled() bool {
	return c.Center.Status != StatusNo
}

// RealityEnabled reports whether a standalone VLESS Reality instance has any
// detected state on the host (spec §3: status != StatusNotInstalled).
func (c HostComponents) RealityEnabled() bool {
	return c.Reality.Status != realitynode.StatusNotInstalled
}

// Hy2Enabled reports whether a standalone Hysteria2 instance has any detected
// state on the host (spec §3: status != StatusNotInstalled).
func (c HostComponents) Hy2Enabled() bool {
	return c.Hy2.Status != hy2node.StatusNotInstalled
}

// DetectHostComponents inspects subscription-center role and standalone Reality
// instance state (Hy2 defaults to StatusNotInstalled for callers without Hy2 roots).
func DetectHostComponents(
	centerFS FS,
	centerPaths Paths,
	realityFS realitynode.StateFS,
	realityRoots realitynode.Roots,
) HostComponents {
	return HostComponents{
		Center:  DetectSubscriptionCenter(centerFS, centerPaths),
		Reality: realitynode.DetectInstanceState(realityFS, realityRoots),
		Hy2:     hy2node.DetectResult{Status: hy2node.StatusNotInstalled},
	}
}

// DetectHostComponentsAll inspects subscription center, Reality, and Hysteria2
// instance states in read-only mode (spec §3).
func DetectHostComponentsAll(
	centerFS FS,
	centerPaths Paths,
	realityFS realitynode.StateFS,
	realityRoots realitynode.Roots,
	hy2FS hy2node.StateFS,
	hy2Roots hy2node.Roots,
) HostComponents {
	return HostComponents{
		Center:  DetectSubscriptionCenter(centerFS, centerPaths),
		Reality: realitynode.DetectInstanceState(realityFS, realityRoots),
		Hy2:     hy2node.DetectInstanceState(hy2FS, hy2Roots),
	}
}

// ProdHostComponents runs DetectHostComponentsAll against the host's production
// filesystem paths.
func ProdHostComponents() HostComponents {
	return DetectHostComponentsAll(
		OSFS(), ProdPaths(),
		realitynode.OSStateFS(), realitynode.ProdRoots(),
		hy2node.OSStateFS(), hy2node.ProdRoots(),
	)
}

func isSafeSinglePathSegment(seg string) bool {
	if seg == "" || seg == "." || seg == ".." {
		return false
	}
	if strings.ContainsAny(seg, `/\`) {
		return false
	}
	return filepath.Base(seg) == seg
}

func hasManifestBinaryEntry(entries []realitynode.ManifestEntry, binPath string) bool {
	for _, e := range entries {
		if e.Path == binPath && e.SHA256 != "" && e.Schema == 0 {
			return true
		}
	}
	return false
}

// verifyNoSymlinkPath checks binDir, versions, versions/<ver>, and sing-box,
// as well as ConfigDir/Config and StateDir/Instance/Manifest using os.Lstat
// so neither intermediate directories nor leaf runtime files can be symlinks.
func verifyNoSymlinkPath(roots realitynode.Roots, ver string) bool {
	dirs := []string{
		roots.BinDir,
		filepath.Join(roots.BinDir, "versions"),
		filepath.Join(roots.BinDir, "versions", ver),
		roots.ConfigDir,
		roots.StateDir,
	}
	for _, d := range dirs {
		info, err := os.Lstat(d)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return false
		}
	}
	regFiles := []string{
		roots.SystemdUnit,
		roots.Config,
		roots.Secrets,
		roots.Instance,
		roots.Manifest,
	}
	for _, f := range regFiles {
		info, err := os.Lstat(f)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return false
		}
	}
	leaf := filepath.Join(roots.BinDir, "versions", ver, "sing-box")
	info, err := os.Lstat(leaf)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return false
	}
	return true
}

// ReadRealityRuntimeInfo extracts listen port, config path, and private
// sing-box binary path from a validated Installed Reality instance.
func ReadRealityRuntimeInfo(fsys realitynode.StateFS, roots realitynode.Roots) (RealityRuntimeInfo, bool) {
	if realitynode.DetectInstanceState(fsys, roots).Status != realitynode.StatusInstalled {
		return RealityRuntimeInfo{}, false
	}
	instData, err := fsys.ReadFile(roots.Instance)
	if err != nil {
		return RealityRuntimeInfo{}, false
	}
	var inst struct {
		ListenPort int `json:"listen_port"`
	}
	if err := json.Unmarshal(instData, &inst); err != nil || inst.ListenPort < 1 || inst.ListenPort > 65535 {
		return RealityRuntimeInfo{}, false
	}
	manData, err := fsys.ReadFile(roots.Manifest)
	if err != nil {
		return RealityRuntimeInfo{}, false
	}
	var man realitynode.Manifest
	if err := json.Unmarshal(manData, &man); err != nil || !isSafeSinglePathSegment(man.SingboxCurrent) {
		return RealityRuntimeInfo{}, false
	}
	binPath := filepath.Join(roots.BinDir, "versions", man.SingboxCurrent, "sing-box")
	if !hasManifestBinaryEntry(man.Entries, binPath) {
		return RealityRuntimeInfo{}, false
	}
	// If BinDir exists on the OS filesystem, enforce strict Lstat no-symlink
	// checks on every path segment from BinDir down to the binary. Only when
	// BinDir does not exist on the real OS (in-memory StateFS tests) fall back
	// to fsys.Stat.
	if _, osErr := os.Lstat(roots.BinDir); osErr == nil {
		if !verifyNoSymlinkPath(roots, man.SingboxCurrent) {
			return RealityRuntimeInfo{}, false
		}
	} else if !os.IsNotExist(osErr) {
		return RealityRuntimeInfo{}, false
	} else {
		fi, sErr := fsys.Stat(binPath)
		if sErr != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0111 == 0 {
			return RealityRuntimeInfo{}, false
		}
	}
	return RealityRuntimeInfo{
		ListenPort: inst.ListenPort,
		ConfigPath: roots.Config,
		SingboxBin: binPath,
	}, true
}

func hasHy2ManifestBinaryEntry(entries []hy2node.ManifestEntry, binPath string) bool {
	for _, e := range entries {
		if e.Path == binPath && e.SHA256 != "" && e.Schema == 0 {
			return true
		}
	}
	return false
}

// noSymlinkAncestors verifies that every path prefix from root down to target
// (inclusive) exists and is not a symlink.
func noSymlinkAncestors(target string) bool {
	cleaned := filepath.Clean(target)
	if !filepath.IsAbs(cleaned) {
		return false
	}
	parts := strings.Split(strings.TrimPrefix(cleaned, "/"), string(filepath.Separator))
	cur := "/"
	for _, p := range parts {
		if p == "" {
			continue
		}
		cur = filepath.Join(cur, p)
		info, err := os.Lstat(cur)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
	}
	return true
}

func verifyNoSymlinkHy2Path(roots hy2node.Roots, ver string) bool {
	dirs := []string{
		roots.BinDir,
		filepath.Join(roots.BinDir, "versions"),
		filepath.Join(roots.BinDir, "versions", ver),
		roots.ConfigDir,
		roots.CertDir,
		roots.StateDir,
	}
	for _, d := range dirs {
		if !noSymlinkAncestors(d) {
			return false
		}
		info, err := os.Lstat(d)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return false
		}
	}
	regFiles := []string{
		roots.SystemdUnit,
		roots.Config,
		roots.Cert,
		roots.Key,
		roots.Secrets,
		roots.Instance,
		roots.Manifest,
	}
	for _, f := range regFiles {
		if !noSymlinkAncestors(f) {
			return false
		}
		info, err := os.Lstat(f)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return false
		}
	}
	leaf := filepath.Join(roots.BinDir, "versions", ver, "sing-box")
	if !noSymlinkAncestors(leaf) {
		return false
	}
	info, err := os.Lstat(leaf)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return false
	}
	return true
}

// ReadHy2RuntimeInfo extracts listen port, config path, and private sing-box
// binary path from a validated Installed standalone Hysteria2 instance.
func ReadHy2RuntimeInfo(fsys hy2node.StateFS, roots hy2node.Roots) (Hy2RuntimeInfo, bool) {
	if hy2node.DetectInstanceState(fsys, roots).Status != hy2node.StatusInstalled {
		return Hy2RuntimeInfo{}, false
	}
	instData, err := fsys.ReadFile(roots.Instance)
	if err != nil {
		return Hy2RuntimeInfo{}, false
	}
	var inst struct {
		ListenPort int `json:"listen_port"`
	}
	if err := json.Unmarshal(instData, &inst); err != nil || inst.ListenPort < 1 || inst.ListenPort > 65535 {
		return Hy2RuntimeInfo{}, false
	}
	manData, err := fsys.ReadFile(roots.Manifest)
	if err != nil {
		return Hy2RuntimeInfo{}, false
	}
	var man hy2node.Manifest
	if err := json.Unmarshal(manData, &man); err != nil || !isSafeSinglePathSegment(man.SingboxCurrent) {
		return Hy2RuntimeInfo{}, false
	}
	binPath := filepath.Join(roots.BinDir, "versions", man.SingboxCurrent, "sing-box")
	if !hasHy2ManifestBinaryEntry(man.Entries, binPath) {
		return Hy2RuntimeInfo{}, false
	}
	if _, osErr := os.Lstat(roots.BinDir); osErr == nil {
		if !verifyNoSymlinkHy2Path(roots, man.SingboxCurrent) {
			return Hy2RuntimeInfo{}, false
		}
	} else if !os.IsNotExist(osErr) {
		return Hy2RuntimeInfo{}, false
	} else {
		fi, sErr := fsys.Stat(binPath)
		if sErr != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0111 == 0 {
			return Hy2RuntimeInfo{}, false
		}
	}
	return Hy2RuntimeInfo{
		ListenPort: inst.ListenPort,
		ConfigPath: roots.Config,
		SingboxBin: binPath,
	}, true
}

// ResolveSingboxRuntime resolves a sing-box binary for remote probes per
// design spec §7.2 (Reality manifest -> PATH).
func ResolveSingboxRuntime(
	realityFS realitynode.StateFS,
	realityRoots realitynode.Roots,
	lookPath func(string) (string, error),
) (string, error) {
	return ResolveSingboxRuntimeWithHy2(realityFS, realityRoots, hy2node.StateFS{}, hy2node.Roots{}, lookPath)
}

// ResolveSingboxRuntimeWithHy2 resolves a sing-box binary for remote probes
// per design spec §7.2:
//  1. Valid manifest-registered private sing-box (proxyctl-reality first, then proxyctl-hy2);
//  2. "sing-box" on system PATH;
//  3. ErrSingboxRuntimeNotFound when none exists.
func ResolveSingboxRuntimeWithHy2(
	realityFS realitynode.StateFS,
	realityRoots realitynode.Roots,
	hy2FS hy2node.StateFS,
	hy2Roots hy2node.Roots,
	lookPath func(string) (string, error),
) (string, error) {
	if info, ok := ReadRealityRuntimeInfo(realityFS, realityRoots); ok {
		return info.SingboxBin, nil
	}
	if hy2Roots.Manifest != "" && hy2FS.ReadFile != nil {
		if info, ok := ReadHy2RuntimeInfo(hy2FS, hy2Roots); ok {
			return info.SingboxBin, nil
		}
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if p, err := lookPath("sing-box"); err == nil && p != "" {
		return p, nil
	}
	return "", ErrSingboxRuntimeNotFound
}
