// Package hy2node implements the standalone Hysteria2 node service lifecycle
// (design spec §6). state.go defines exclusive asset paths (§6.2), manifest
// schema, and read-only five-state instance classification.
package hy2node

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
)

// InstanceStatus is the five-valued priority-ordered instance classification.
type InstanceStatus int

const (
	StatusNotInstalled InstanceStatus = iota
	StatusUnfinishedTxn
	StatusInstalled
	StatusUninstalledKeepIdentity
	StatusInconsistent
)

func (s InstanceStatus) String() string {
	switch s {
	case StatusUnfinishedTxn:
		return "unfinished_txn"
	case StatusNotInstalled:
		return "not_installed"
	case StatusInstalled:
		return "installed"
	case StatusUninstalledKeepIdentity:
		return "uninstalled_keep_identity"
	case StatusInconsistent:
		return "inconsistent"
	default:
		return "unknown"
	}
}

// Roots are the fixed exclusive asset paths for standalone Hysteria2 (§6.2).
// /run/lock/proxyctl-hysteria2.lock (L4) is deliberately excluded: lock files
// are not instance assets and never participate in state classification.
type Roots struct {
	SystemdUnit   string // /etc/systemd/system/proxyctl-hy2.service
	ConfigDir     string // /etc/proxyctl-hy2
	Config        string // /etc/proxyctl-hy2/config.json
	CertDir       string // /etc/proxyctl-hy2/certs
	Cert          string // /etc/proxyctl-hy2/certs/server.crt
	Key           string // /etc/proxyctl-hy2/certs/server.key
	StateDir      string // /var/lib/proxyctl-hy2
	Secrets       string // /var/lib/proxyctl-hy2/secrets.json
	Instance      string // /var/lib/proxyctl-hy2/instance.json
	Manifest      string // /var/lib/proxyctl-hy2/manifest.json
	BinDir        string // /usr/local/lib/proxyctl-hy2
	TxnDir        string // /var/lib/proxyctl-hy2-txn
	TombstoneGlob string // /var/lib/.proxyctl-hy2-txn.tomb-*
}

// ProdRoots returns the fixed production paths from spec §6.2.
func ProdRoots() Roots {
	return Roots{
		SystemdUnit:   "/etc/systemd/system/proxyctl-hy2.service",
		ConfigDir:     "/etc/proxyctl-hy2",
		Config:        "/etc/proxyctl-hy2/config.json",
		CertDir:       "/etc/proxyctl-hy2/certs",
		Cert:          "/etc/proxyctl-hy2/certs/server.crt",
		Key:           "/etc/proxyctl-hy2/certs/server.key",
		StateDir:      "/var/lib/proxyctl-hy2",
		Secrets:       "/var/lib/proxyctl-hy2/secrets.json",
		Instance:      "/var/lib/proxyctl-hy2/instance.json",
		Manifest:      "/var/lib/proxyctl-hy2/manifest.json",
		BinDir:        "/usr/local/lib/proxyctl-hy2",
		TxnDir:        "/var/lib/proxyctl-hy2-txn",
		TombstoneGlob: "/var/lib/.proxyctl-hy2-txn.tomb-*",
	}
}

// StateFS is an injectable read-only filesystem seam for unit tests.
type StateFS struct {
	ReadFile func(string) ([]byte, error)
	Stat     func(string) (os.FileInfo, error)
	Lstat    func(string) (os.FileInfo, error)
	Glob     func(pattern string) ([]string, error)
}

// OSStateFS returns a StateFS backed by the real filesystem.
func OSStateFS() StateFS {
	return StateFS{ReadFile: os.ReadFile, Stat: os.Stat, Lstat: os.Lstat, Glob: filepath.Glob}
}

func (f StateFS) lstat(p string) (os.FileInfo, error) {
	if f.Lstat != nil {
		return f.Lstat(p)
	}
	return f.Stat(p)
}

const (
	manifestSchema    = 1
	dynamicFileSchema = 1

	ManifestStateInstalled   = "installed"
	ManifestStateUninstalled = "uninstalled"
)

// ManifestEntry records one owned asset in manifest.json.
type ManifestEntry struct {
	Path   string `json:"path"`
	Mode   uint32 `json:"mode"`
	UID    int    `json:"uid"`
	GID    int    `json:"gid"`
	SHA256 string `json:"sha256,omitempty"`
	Schema int    `json:"schema,omitempty"`
}

func (e ManifestEntry) isConflicting() bool   { return e.SHA256 != "" && e.Schema != 0 }
func (e ManifestEntry) isDir() bool           { return e.SHA256 == "" && e.Schema == 0 }
func (e ManifestEntry) isImmutableFile() bool { return e.SHA256 != "" && e.Schema == 0 }
func (e ManifestEntry) isDynamicFile() bool   { return e.Schema != 0 && e.SHA256 == "" }

// Manifest is persisted at Roots.Manifest (schema=1).
type Manifest struct {
	Schema          int             `json:"schema"`
	State           string          `json:"state"` // "installed" or "uninstalled"
	SingboxCurrent  string          `json:"singbox_current"`
	SingboxPrevious string          `json:"singbox_previous,omitempty"`
	Entries         []ManifestEntry `json:"entries"`
}

// SecretsFile is persisted at Roots.Secrets (mode 0600).
type SecretsFile struct {
	Schema       int    `json:"schema"`
	Password     string `json:"password"`
	ObfsPassword string `json:"obfs_password"`
}

// InstanceFile is persisted at Roots.Instance (mode 0600).
type InstanceFile struct {
	Schema        int    `json:"schema"`
	Name          string `json:"name"`
	Server        string `json:"server"`
	ListenPort    int    `json:"listen_port"`
	SNI           string `json:"sni"`
	SelfcheckPort int    `json:"selfcheck_port"`
}

// DetectResult is the read-only classification returned by DetectInstanceState.
type DetectResult struct {
	Status  InstanceStatus
	Reasons []string
}

// DetectInstanceState classifies the Hysteria2 instance on disk into one of
// five states using strict priority order:
//  1. UnfinishedTxn (txn dir or tombstone exists)
//  2. NotInstalled (none of the root asset paths exist)
//  3. Installed / UninstalledKeepIdentity (manifest schema=1 + all entries valid)
//  4. Inconsistent (any missing, corrupted, unexpected, or mismatched asset)
func DetectInstanceState(fs StateFS, r Roots) DetectResult {
	return detectInstanceState(fs, r, false)
}

// CanReinstall reports whether Reinstall is allowed for the current on-disk
// state (Installed, UninstalledKeepIdentity, or Installed with only broken/missing
// server.crt/server.key that Reinstall will renew in-transaction per §6.2).
func CanReinstall(fs StateFS, r Roots) bool {
	st := detectInstanceStateAllowBrokenCerts(fs, r).Status
	return st == StatusInstalled || st == StatusUninstalledKeepIdentity
}

// detectInstanceStateAllowBrokenCerts classifies an instance while optionally
// tolerating missing/mismatched/invalid Cert and Key files on an Installed
// instance so Reinstall can enter its transactional paired cert-renewal path
// (§6.2) without relaxing DetectInstanceState for read-only/guard callers.
func detectInstanceStateAllowBrokenCerts(fs StateFS, r Roots) DetectResult {
	return detectInstanceState(fs, r, true)
}

const fullModeMask = os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky

func detectInstanceState(fs StateFS, r Roots, allowBrokenCerts bool) DetectResult {
	// 1. Unfinished transaction or tombstone takes top priority.
	if _, err := fs.lstat(r.TxnDir); err == nil {
		return DetectResult{Status: StatusUnfinishedTxn, Reasons: []string{"transaction directory present: " + r.TxnDir}}
	} else if !os.IsNotExist(err) {
		return DetectResult{Status: StatusInconsistent, Reasons: []string{"stat txn dir: " + err.Error()}}
	}
	if r.TombstoneGlob != "" {
		matches, err := fs.Glob(r.TombstoneGlob)
		if err != nil {
			return DetectResult{Status: StatusInconsistent, Reasons: []string{"glob tombstones: " + err.Error()}}
		}
		if len(matches) > 0 {
			return DetectResult{Status: StatusUnfinishedTxn, Reasons: []string{"transaction tombstone present: " + matches[0]}}
		}
	}

	// 2. Check whether ANY root asset exists (using Lstat so dangling symlinks are detected).
	rootPaths := []string{r.SystemdUnit, r.ConfigDir, r.StateDir, r.BinDir}
	anyExists := false
	for _, p := range rootPaths {
		if _, err := fs.lstat(p); err == nil {
			anyExists = true
		} else if !os.IsNotExist(err) {
			return DetectResult{Status: StatusInconsistent, Reasons: []string{"stat " + p + ": " + err.Error()}}
		}
	}
	if !anyExists {
		return DetectResult{Status: StatusNotInstalled}
	}

	// 3. Validate manifest.json itself (non-symlink regular file, mode 0600 per §6.2).
	manInfo, merr := fs.lstat(r.Manifest)
	if merr != nil {
		return DetectResult{Status: StatusInconsistent, Reasons: []string{"stat manifest: " + merr.Error()}}
	}
	if manInfo.Mode()&os.ModeSymlink != 0 || !manInfo.Mode().IsRegular() {
		return DetectResult{Status: StatusInconsistent, Reasons: []string{"manifest must be a regular non-symlink file: " + r.Manifest}}
	}
	if manInfo.Mode()&fullModeMask != 0600 {
		return DetectResult{Status: StatusInconsistent, Reasons: []string{"manifest mode mismatch (want 0600): " + r.Manifest}}
	}
	data, err := fs.ReadFile(r.Manifest)
	if err != nil {
		return DetectResult{Status: StatusInconsistent, Reasons: []string{"read manifest: " + err.Error()}}
	}
	var man Manifest
	if err := json.Unmarshal(data, &man); err != nil {
		return DetectResult{Status: StatusInconsistent, Reasons: []string{"invalid manifest JSON: " + err.Error()}}
	}
	if man.Schema != manifestSchema {
		return DetectResult{Status: StatusInconsistent, Reasons: []string{"unsupported manifest schema"}}
	}
	if man.State != ManifestStateInstalled && man.State != ManifestStateUninstalled {
		return DetectResult{Status: StatusInconsistent, Reasons: []string{"unknown manifest state: " + man.State}}
	}

	var reasons []string
	seen := make(map[string]bool, len(man.Entries))
	for _, e := range man.Entries {
		if e.Path == "" || seen[e.Path] {
			reasons = append(reasons, "duplicate or empty manifest entry: "+e.Path)
			continue
		}
		seen[e.Path] = true
		if e.isConflicting() {
			reasons = append(reasons, "conflicting manifest entry (both sha256 and schema): "+e.Path)
			continue
		}
		isCertAsset := allowBrokenCerts && man.State == ManifestStateInstalled && (e.Path == r.Cert || e.Path == r.Key)
		info, serr := fs.lstat(e.Path)
		if serr != nil {
			if isCertAsset && os.IsNotExist(serr) {
				continue
			}
			reasons = append(reasons, "missing asset: "+e.Path)
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			reasons = append(reasons, "symlink not allowed: "+e.Path)
			continue
		}
		if e.isDir() {
			if !info.IsDir() {
				reasons = append(reasons, "expected directory: "+e.Path)
				continue
			}
		} else {
			if !info.Mode().IsRegular() {
				reasons = append(reasons, "expected regular file: "+e.Path)
				continue
			}
		}
		if info.Mode()&fullModeMask != os.FileMode(e.Mode) {
			if !isCertAsset {
				reasons = append(reasons, "mode mismatch: "+e.Path)
			}
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			if int(st.Uid) != e.UID || int(st.Gid) != e.GID {
				if !isCertAsset {
					reasons = append(reasons, "owner mismatch: "+e.Path)
				}
			}
		}
		if e.isImmutableFile() {
			b, rerr := fs.ReadFile(e.Path)
			if rerr != nil {
				if !isCertAsset {
					reasons = append(reasons, "read asset: "+e.Path)
				}
				continue
			}
			sum := sha256.Sum256(b)
			if hex.EncodeToString(sum[:]) != e.SHA256 {
				if !isCertAsset {
					reasons = append(reasons, "sha256 mismatch: "+e.Path)
				}
			}
		}
		if e.isDynamicFile() {
			if e.Schema != dynamicFileSchema {
				reasons = append(reasons, "unsupported dynamic file schema: "+e.Path)
				continue
			}
			if !validateDynamicFile(fs, r, e.Path) {
				reasons = append(reasons, "invalid dynamic file: "+e.Path)
			}
		}
	}

	// Required entries by state.
	switch man.State {
	case ManifestStateInstalled:
		if man.SingboxCurrent == "" {
			reasons = append(reasons, "manifest missing singbox_current")
		}
		binPath := filepath.Join(r.BinDir, "versions", man.SingboxCurrent, "sing-box")
		// Intermediate directories under BinDir must be real directories (no symlinks).
		for _, inter := range []string{
			filepath.Join(r.BinDir, "versions"),
			filepath.Join(r.BinDir, "versions", man.SingboxCurrent),
		} {
			ii, ierr := fs.lstat(inter)
			if ierr != nil {
				reasons = append(reasons, "missing intermediate dir: "+inter)
			} else if ii.Mode()&os.ModeSymlink != 0 || !ii.IsDir() {
				reasons = append(reasons, "symlink or non-dir intermediate path: "+inter)
			}
		}
		required := []string{
			r.SystemdUnit, r.ConfigDir, r.Config, r.CertDir, r.Cert, r.Key,
			r.StateDir, r.Secrets, r.Instance, r.BinDir, binPath,
		}
		for _, req := range required {
			if !seen[req] {
				reasons = append(reasons, "manifest missing required installed asset: "+req)
			}
		}
		if len(reasons) > 0 {
			return DetectResult{Status: StatusInconsistent, Reasons: reasons}
		}
		return DetectResult{Status: StatusInstalled}

	case ManifestStateUninstalled:
		// Keep-identity state must retain StateDir/Secrets/Instance and must NOT
		// leave behind unit, config, certs, or private binary (including dangling symlinks).
		required := []string{r.StateDir, r.Secrets, r.Instance}
		for _, req := range required {
			if !seen[req] {
				reasons = append(reasons, "manifest missing required keep-identity asset: "+req)
			}
		}
		for _, forbidden := range []string{r.SystemdUnit, r.ConfigDir, r.BinDir} {
			if _, serr := fs.lstat(forbidden); serr == nil {
				reasons = append(reasons, "unexpected leftover asset in uninstalled state: "+forbidden)
			} else if !os.IsNotExist(serr) {
				reasons = append(reasons, "stat forbidden asset "+forbidden+": "+serr.Error())
			}
		}
		if len(reasons) > 0 {
			return DetectResult{Status: StatusInconsistent, Reasons: reasons}
		}
		return DetectResult{Status: StatusUninstalledKeepIdentity}
	}

	return DetectResult{Status: StatusInconsistent, Reasons: reasons}
}

func validateDynamicFile(fs StateFS, r Roots, path string) bool {
	data, err := fs.ReadFile(path)
	if err != nil {
		return false
	}
	switch path {
	case r.Secrets:
		var s SecretsFile
		if err := json.Unmarshal(data, &s); err != nil {
			return false
		}
		return s.Schema == dynamicFileSchema && s.Password != "" && s.ObfsPassword != ""
	case r.Instance:
		var inst InstanceFile
		if err := json.Unmarshal(data, &inst); err != nil {
			return false
		}
		return inst.Schema == dynamicFileSchema &&
			inst.Name != "" &&
			inst.Server != "" &&
			inst.ListenPort >= 1 && inst.ListenPort <= 65535 &&
			inst.SNI != "" &&
			inst.SelfcheckPort >= 1 && inst.SelfcheckPort <= 65535
	default:
		var anyJSON map[string]interface{}
		return json.Unmarshal(data, &anyJSON) == nil
	}
}
