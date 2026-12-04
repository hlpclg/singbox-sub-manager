package role

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hlpclg/singbox-sub-manager/internal/hy2node"
	"github.com/hlpclg/singbox-sub-manager/internal/realitynode"
)

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func setupCenterFixture(t *testing.T, status Status) Paths {
	t.Helper()
	dir := t.TempDir()
	paths := Paths{
		InstallJSON:      filepath.Join(dir, "etc", "install.json"),
		DefaultTokenFile: filepath.Join(dir, "var", "token"),
		DefaultNodesConf: filepath.Join(dir, "etc", "nodes.conf"),
	}
	switch status {
	case StatusNo:
		return paths
	case StatusUncertain:
		if err := os.MkdirAll(filepath.Dir(paths.InstallJSON), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.InstallJSON, []byte(`{"domain":""}`), 0644); err != nil {
			t.Fatal(err)
		}
		return paths
	case StatusYes:
		subRoot := filepath.Join(dir, "www", "proxy-sub")
		for _, d := range []string{filepath.Dir(paths.InstallJSON), filepath.Dir(paths.DefaultTokenFile), subRoot} {
			if err := os.MkdirAll(d, 0755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(paths.DefaultTokenFile, []byte("abcdef0123456789abcdef0123456789\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.DefaultNodesConf, []byte("# schema-version: 2\n"), 0600); err != nil {
			t.Fatal(err)
		}
		installJSON := `{"mode":"center","domain":"sub.example.com","subscription_root":"` + subRoot + `","token_file":"` + paths.DefaultTokenFile + `"}`
		if err := os.WriteFile(paths.InstallJSON, []byte(installJSON), 0644); err != nil {
			t.Fatal(err)
		}
		return paths
	default:
		t.Fatalf("unexpected status %v", status)
		return paths
	}
}

func setupRealityFixture(t *testing.T, want realitynode.InstanceStatus) realitynode.Roots {
	t.Helper()
	dir := t.TempDir()
	roots := realitynode.Roots{
		SystemdUnit:   filepath.Join(dir, "etc/systemd/system/proxyctl-reality.service"),
		ConfigDir:     filepath.Join(dir, "etc/proxyctl-reality"),
		Config:        filepath.Join(dir, "etc/proxyctl-reality/config.json"),
		StateDir:      filepath.Join(dir, "var/lib/proxyctl-reality"),
		Secrets:       filepath.Join(dir, "var/lib/proxyctl-reality/secrets.json"),
		Instance:      filepath.Join(dir, "var/lib/proxyctl-reality/instance.json"),
		Manifest:      filepath.Join(dir, "var/lib/proxyctl-reality/manifest.json"),
		BinDir:        filepath.Join(dir, "usr/local/lib/proxyctl-reality"),
		TxnDir:        filepath.Join(dir, "var/lib/proxyctl-reality-txn"),
		TombstoneGlob: filepath.Join(dir, "var/lib/.proxyctl-reality-txn.tomb-*"),
	}
	uid, gid := os.Getuid(), os.Getgid()
	mkdir := func(p string, mode os.FileMode) {
		if err := os.MkdirAll(p, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p string, body []byte, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}

	secretsData := []byte(`{"schema":1,"uuid":"11111111-1111-4111-8111-111111111111","private_key":"priv","short_id":"01234567"}`)
	instanceData := []byte(`{"schema":1,"name":"co1","server":"1.2.3.4","listen_port":8443,"sni":"example.com","selfcheck_port":18443}`)

	switch want {
	case realitynode.StatusNotInstalled:
		return roots
	case realitynode.StatusUnfinishedTxn:
		mkdir(roots.TxnDir, 0700)
		return roots
	case realitynode.StatusInconsistent:
		write(roots.SystemdUnit, []byte("[Unit]\n"), 0644)
		return roots
	case realitynode.StatusUninstalledKeepIdentity:
		mkdir(roots.StateDir, 0700)
		write(roots.Secrets, secretsData, 0600)
		write(roots.Instance, instanceData, 0600)
		m := realitynode.Manifest{
			Schema:         1,
			State:          realitynode.ManifestStateUninstalled,
			SingboxCurrent: "1.14.1",
			Entries: []realitynode.ManifestEntry{
				{Path: roots.StateDir, Mode: 0700, UID: uid, GID: gid},
				{Path: roots.Secrets, Mode: 0600, UID: uid, GID: gid, Schema: 1},
				{Path: roots.Instance, Mode: 0600, UID: uid, GID: gid, Schema: 1},
			},
		}
		mData, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		write(roots.Manifest, mData, 0600)
		return roots
	case realitynode.StatusInstalled:
		unitData := []byte("[Unit]\nfixture\n")
		cfgData := []byte(`{"inbounds":[]}`)
		binPath := filepath.Join(roots.BinDir, "versions", "1.14.1", "sing-box")
		binData := []byte("fake-sing-box")
		mkdir(roots.ConfigDir, 0700)
		mkdir(roots.StateDir, 0700)
		mkdir(roots.BinDir, 0755)
		write(roots.SystemdUnit, unitData, 0644)
		write(roots.Config, cfgData, 0600)
		write(roots.Secrets, secretsData, 0600)
		write(roots.Instance, instanceData, 0600)
		write(binPath, binData, 0755)
		m := realitynode.Manifest{
			Schema:         1,
			State:          realitynode.ManifestStateInstalled,
			SingboxCurrent: "1.14.1",
			Entries: []realitynode.ManifestEntry{
				{Path: roots.SystemdUnit, Mode: 0644, UID: uid, GID: gid, SHA256: sha256Hex(unitData)},
				{Path: roots.ConfigDir, Mode: 0700, UID: uid, GID: gid},
				{Path: roots.Config, Mode: 0600, UID: uid, GID: gid, SHA256: sha256Hex(cfgData)},
				{Path: roots.StateDir, Mode: 0700, UID: uid, GID: gid},
				{Path: roots.Secrets, Mode: 0600, UID: uid, GID: gid, Schema: 1},
				{Path: roots.Instance, Mode: 0600, UID: uid, GID: gid, Schema: 1},
				{Path: roots.BinDir, Mode: 0755, UID: uid, GID: gid},
				{Path: binPath, Mode: 0755, UID: uid, GID: gid, SHA256: sha256Hex(binData)},
			},
		}
		mData, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		write(roots.Manifest, mData, 0600)
		return roots
	default:
		t.Fatalf("unexpected reality status %v", want)
		return roots
	}
}

func TestDetectHostComponents_Matrix(t *testing.T) {
	centerCases := []struct {
		status      Status
		wantEnabled bool
	}{
		{StatusNo, false},
		{StatusUncertain, true},
		{StatusYes, true},
	}
	realityCases := []struct {
		status      realitynode.InstanceStatus
		wantEnabled bool
	}{
		{realitynode.StatusNotInstalled, false},
		{realitynode.StatusInstalled, true},
		{realitynode.StatusUninstalledKeepIdentity, true},
		{realitynode.StatusInconsistent, true},
		{realitynode.StatusUnfinishedTxn, true},
	}

	for _, cc := range centerCases {
		for _, rc := range realityCases {
			cPaths := setupCenterFixture(t, cc.status)
			rRoots := setupRealityFixture(t, rc.status)

			got := DetectHostComponents(OSFS(), cPaths, realitynode.OSStateFS(), rRoots)
			if got.Center.Status != cc.status {
				t.Errorf("center=%v reality=%v: got Center.Status=%v, want %v (reasons=%v)",
					cc.status, rc.status, got.Center.Status, cc.status, got.Center.Reasons)
			}
			if got.CenterEnabled() != cc.wantEnabled {
				t.Errorf("center=%v: CenterEnabled()=%v, want %v", cc.status, got.CenterEnabled(), cc.wantEnabled)
			}
			if cc.status == StatusUncertain && len(got.Center.Reasons) == 0 {
				t.Errorf("center=StatusUncertain: expected non-empty Reasons")
			}
			if got.Reality.Status != rc.status {
				t.Errorf("center=%v reality=%v: got Reality.Status=%v, want %v (reasons=%v)",
					cc.status, rc.status, got.Reality.Status, rc.status, got.Reality.Reasons)
			}
			if got.RealityEnabled() != rc.wantEnabled {
				t.Errorf("reality=%v: RealityEnabled()=%v, want %v", rc.status, got.RealityEnabled(), rc.wantEnabled)
			}
		}
	}
}

func TestResolveSingboxRuntime(t *testing.T) {
	t.Run("prefers valid Reality manifest private sing-box over PATH", func(t *testing.T) {
		roots := setupRealityFixture(t, realitynode.StatusInstalled)
		got, err := ResolveSingboxRuntime(realitynode.OSStateFS(), roots, func(string) (string, error) {
			return "/usr/local/bin/sing-box", nil
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		want := filepath.Join(roots.BinDir, "versions", "1.14.1", "sing-box")
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("falls back to PATH sing-box when no Reality installed", func(t *testing.T) {
		roots := setupRealityFixture(t, realitynode.StatusNotInstalled)
		got, err := ResolveSingboxRuntime(realitynode.OSStateFS(), roots, func(name string) (string, error) {
			if name == "sing-box" {
				return "/usr/bin/sing-box", nil
			}
			return "", os.ErrNotExist
		})
		if err != nil || got != "/usr/bin/sing-box" {
			t.Fatalf("got (%q, %v), want (/usr/bin/sing-box, nil)", got, err)
		}
	})

	t.Run("returns ErrSingboxRuntimeNotFound when neither exists", func(t *testing.T) {
		roots := setupRealityFixture(t, realitynode.StatusNotInstalled)
		_, err := ResolveSingboxRuntime(realitynode.OSStateFS(), roots, func(string) (string, error) {
			return "", os.ErrNotExist
		})
		if err != ErrSingboxRuntimeNotFound {
			t.Fatalf("got err=%v, want ErrSingboxRuntimeNotFound", err)
		}
	})

	t.Run("rejects path traversal singbox_current and falls back to PATH", func(t *testing.T) {
		roots := setupRealityFixture(t, realitynode.StatusInstalled)
		// Create an outside executable and point singbox_current to it via ..
		evilDir := filepath.Join(filepath.Dir(roots.BinDir), "evil")
		if err := os.MkdirAll(evilDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(evilDir, "sing-box"), []byte("#!/bin/sh\n"), 0755); err != nil {
			t.Fatal(err)
		}
		// Keep valid manifest entries so DetectInstanceState still returns StatusInstalled,
		// while mutating SingboxCurrent to a traversal path.
		manBytes, err := os.ReadFile(roots.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		var m realitynode.Manifest
		if err := json.Unmarshal(manBytes, &m); err != nil {
			t.Fatal(err)
		}
		m.SingboxCurrent = "../../evil"
		newMan, _ := json.Marshal(m)
		if err := os.WriteFile(roots.Manifest, newMan, 0600); err != nil {
			t.Fatal(err)
		}
		if _, ok := ReadRealityRuntimeInfo(realitynode.OSStateFS(), roots); ok {
			t.Fatal("ReadRealityRuntimeInfo must reject traversal singbox_current")
		}
		got, err := ResolveSingboxRuntime(realitynode.OSStateFS(), roots, func(string) (string, error) {
			return "/usr/bin/sing-box", nil
		})
		if err != nil || got != "/usr/bin/sing-box" {
			t.Fatalf("ResolveSingboxRuntime = (%q, %v), want fallback to /usr/bin/sing-box", got, err)
		}
	})

	t.Run("rejects binary not registered in manifest.Entries", func(t *testing.T) {
		roots := setupRealityFixture(t, realitynode.StatusInstalled)
		unregDir := filepath.Join(roots.BinDir, "versions", "9.9.9")
		if err := os.MkdirAll(unregDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(unregDir, "sing-box"), []byte("unregistered"), 0755); err != nil {
			t.Fatal(err)
		}
		manBytes, err := os.ReadFile(roots.Manifest)
		if err != nil {
			t.Fatal(err)
		}
		var m realitynode.Manifest
		if err := json.Unmarshal(manBytes, &m); err != nil {
			t.Fatal(err)
		}
		m.SingboxCurrent = "9.9.9"
		newMan, _ := json.Marshal(m)
		if err := os.WriteFile(roots.Manifest, newMan, 0600); err != nil {
			t.Fatal(err)
		}
		if _, ok := ReadRealityRuntimeInfo(realitynode.OSStateFS(), roots); ok {
			t.Fatal("ReadRealityRuntimeInfo must reject unregistered singbox_current binary")
		}
	})

	t.Run("rejects symlink intermediate versions dir and non-executable binary", func(t *testing.T) {
		roots := setupRealityFixture(t, realitynode.StatusInstalled)
		// Replace versions dir with a symlink pointing to a real copy.
		realVersions := filepath.Join(filepath.Dir(roots.BinDir), "real-versions")
		origVersions := filepath.Join(roots.BinDir, "versions")
		if err := os.Rename(origVersions, realVersions); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realVersions, origVersions); err != nil {
			t.Fatal(err)
		}
		if _, ok := ReadRealityRuntimeInfo(realitynode.OSStateFS(), roots); ok {
			t.Fatal("ReadRealityRuntimeInfo must reject symlinked versions directory")
		}

		// Also test non-executable leaf.
		roots2 := setupRealityFixture(t, realitynode.StatusInstalled)
		binPath := filepath.Join(roots2.BinDir, "versions", "1.14.1", "sing-box")
		if err := os.Chmod(binPath, 0644); err != nil {
			t.Fatal(err)
		}
		if _, ok := ReadRealityRuntimeInfo(realitynode.OSStateFS(), roots2); ok {
			t.Fatal("ReadRealityRuntimeInfo must reject non-executable binary")
		}

		// Also test config.json replaced by a symlink pointing outside ConfigDir
		// with identical content and permissions.
		roots3 := setupRealityFixture(t, realitynode.StatusInstalled)
		origCfgBytes, err := os.ReadFile(roots3.Config)
		if err != nil {
			t.Fatal(err)
		}
		outsideCfg := filepath.Join(t.TempDir(), "outside-config.json")
		if err := os.WriteFile(outsideCfg, origCfgBytes, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(outsideCfg, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(roots3.Config); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideCfg, roots3.Config); err != nil {
			t.Fatal(err)
		}
		if _, ok := ReadRealityRuntimeInfo(realitynode.OSStateFS(), roots3); ok {
			t.Fatal("ReadRealityRuntimeInfo must reject symlinked config.json")
		}

		// Also test symlinked systemd unit and symlinked secrets.json.
		for _, tc := range []struct {
			name   string
			target func(realitynode.Roots) string
			mode   os.FileMode
		}{
			{name: "unit", target: func(r realitynode.Roots) string { return r.SystemdUnit }, mode: 0644},
			{name: "secrets.json", target: func(r realitynode.Roots) string { return r.Secrets }, mode: 0600},
		} {
			r := setupRealityFixture(t, realitynode.StatusInstalled)
			p := tc.target(r)
			orig, err := os.ReadFile(p)
			if err != nil {
				t.Fatalf("%s read: %v", tc.name, err)
			}
			outside := filepath.Join(t.TempDir(), "outside-"+tc.name)
			if err := os.WriteFile(outside, orig, tc.mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(outside, tc.mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, p); err != nil {
				t.Fatal(err)
			}
			if _, ok := ReadRealityRuntimeInfo(realitynode.OSStateFS(), r); ok {
				t.Fatalf("ReadRealityRuntimeInfo must reject symlinked %s", tc.name)
			}
		}
	})
}

func setupHy2Fixture(t *testing.T, want hy2node.InstanceStatus) hy2node.Roots {
	t.Helper()
	dir := t.TempDir()
	roots := hy2node.Roots{
		SystemdUnit:   filepath.Join(dir, "etc/systemd/system/proxyctl-hy2.service"),
		ConfigDir:     filepath.Join(dir, "etc/proxyctl-hy2"),
		Config:        filepath.Join(dir, "etc/proxyctl-hy2/config.json"),
		CertDir:       filepath.Join(dir, "etc/proxyctl-hy2/certs"),
		Cert:          filepath.Join(dir, "etc/proxyctl-hy2/certs/server.crt"),
		Key:           filepath.Join(dir, "etc/proxyctl-hy2/certs/server.key"),
		StateDir:      filepath.Join(dir, "var/lib/proxyctl-hy2"),
		Secrets:       filepath.Join(dir, "var/lib/proxyctl-hy2/secrets.json"),
		Instance:      filepath.Join(dir, "var/lib/proxyctl-hy2/instance.json"),
		Manifest:      filepath.Join(dir, "var/lib/proxyctl-hy2/manifest.json"),
		BinDir:        filepath.Join(dir, "usr/local/lib/proxyctl-hy2"),
		TxnDir:        filepath.Join(dir, "var/lib/proxyctl-hy2-txn"),
		TombstoneGlob: filepath.Join(dir, "var/lib/.proxyctl-hy2-txn.tomb-*"),
	}
	uid, gid := os.Getuid(), os.Getgid()
	mkdir := func(p string, mode os.FileMode) {
		if err := os.MkdirAll(p, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p string, body []byte, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, body, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}

	secretsData := []byte(`{"schema":1,"password":"pw","obfs_password":"obfs"}`)
	instanceData := []byte(`{"schema":1,"name":"hy1","server":"1.2.3.4","listen_port":8443,"sni":"hy.example.com","selfcheck_port":18443}`)

	switch want {
	case hy2node.StatusNotInstalled:
		return roots
	case hy2node.StatusUnfinishedTxn:
		mkdir(roots.TxnDir, 0700)
		return roots
	case hy2node.StatusInconsistent:
		write(roots.SystemdUnit, []byte("[Unit]\n"), 0644)
		return roots
	case hy2node.StatusInstalled:
		mkdir(roots.ConfigDir, 0755)
		mkdir(roots.CertDir, 0700)
		mkdir(roots.StateDir, 0700)
		verDir := filepath.Join(roots.BinDir, "versions", "1.14.1")
		mkdir(verDir, 0755)
		binPath := filepath.Join(verDir, "sing-box")
		binData := []byte("#!/bin/sh\nexit 0\n")
		unitData := []byte("[Unit]\nDescription=hy2\n")
		cfgData := []byte(`{"inbounds":[]}`)
		certData := []byte("-----BEGIN CERTIFICATE-----\nCERT\n-----END CERTIFICATE-----\n")
		keyData := []byte("-----BEGIN PRIVATE KEY-----\nKEY\n-----END PRIVATE KEY-----\n")
		write(roots.SystemdUnit, unitData, 0644)
		write(roots.Config, cfgData, 0600)
		write(roots.Cert, certData, 0644)
		write(roots.Key, keyData, 0600)
		write(roots.Secrets, secretsData, 0600)
		write(roots.Instance, instanceData, 0600)
		write(binPath, binData, 0755)
		m := hy2node.Manifest{
			Schema:         1,
			State:          hy2node.ManifestStateInstalled,
			SingboxCurrent: "1.14.1",
			Entries: []hy2node.ManifestEntry{
				{Path: roots.ConfigDir, Mode: 0755, UID: uid, GID: gid},
				{Path: roots.CertDir, Mode: 0700, UID: uid, GID: gid},
				{Path: roots.StateDir, Mode: 0700, UID: uid, GID: gid},
				{Path: roots.BinDir, Mode: 0755, UID: uid, GID: gid},
				{Path: roots.SystemdUnit, Mode: 0644, UID: uid, GID: gid, SHA256: sha256Hex(unitData)},
				{Path: roots.Config, Mode: 0600, UID: uid, GID: gid, SHA256: sha256Hex(cfgData)},
				{Path: roots.Cert, Mode: 0644, UID: uid, GID: gid, SHA256: sha256Hex(certData)},
				{Path: roots.Key, Mode: 0600, UID: uid, GID: gid, SHA256: sha256Hex(keyData)},
				{Path: roots.Secrets, Mode: 0600, UID: uid, GID: gid, Schema: 1},
				{Path: roots.Instance, Mode: 0600, UID: uid, GID: gid, Schema: 1},
				{Path: binPath, Mode: 0755, UID: uid, GID: gid, SHA256: sha256Hex(binData)},
			},
		}
		mb, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		write(roots.Manifest, mb, 0600)
		return roots
	default:
		t.Fatalf("unexpected hy2 status %v", want)
		return roots
	}
}

func TestDetectHostComponentsAllAndHy2Runtime(t *testing.T) {
	t.Run("DetectHostComponentsAll detects Hy2 installed and Hy2Enabled", func(t *testing.T) {
		cPaths := setupCenterFixture(t, StatusNo)
		rRoots := setupRealityFixture(t, realitynode.StatusNotInstalled)
		hRoots := setupHy2Fixture(t, hy2node.StatusInstalled)

		got := DetectHostComponentsAll(OSFS(), cPaths, realitynode.OSStateFS(), rRoots, hy2node.OSStateFS(), hRoots)
		if got.CenterEnabled() || got.RealityEnabled() || !got.Hy2Enabled() {
			t.Fatalf("got Center=%v Reality=%v Hy2=%v, want false/false/true",
				got.CenterEnabled(), got.RealityEnabled(), got.Hy2Enabled())
		}
		info, ok := ReadHy2RuntimeInfo(hy2node.OSStateFS(), hRoots)
		if !ok {
			t.Fatal("ReadHy2RuntimeInfo failed on valid installed fixture")
		}
		if info.ListenPort != 8443 || info.ConfigPath != hRoots.Config {
			t.Fatalf("unexpected Hy2RuntimeInfo: %+v", info)
		}
	})

	t.Run("ReadHy2RuntimeInfo rejects symlinked assets", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			target func(hy2node.Roots) string
			mode   os.FileMode
		}{
			{name: "unit", target: func(r hy2node.Roots) string { return r.SystemdUnit }, mode: 0644},
			{name: "config", target: func(r hy2node.Roots) string { return r.Config }, mode: 0600},
			{name: "cert", target: func(r hy2node.Roots) string { return r.Cert }, mode: 0644},
			{name: "key", target: func(r hy2node.Roots) string { return r.Key }, mode: 0600},
			{name: "secrets", target: func(r hy2node.Roots) string { return r.Secrets }, mode: 0600},
		} {
			r := setupHy2Fixture(t, hy2node.StatusInstalled)
			p := tc.target(r)
			orig, err := os.ReadFile(p)
			if err != nil {
				t.Fatalf("%s read: %v", tc.name, err)
			}
			outside := filepath.Join(t.TempDir(), "outside-"+tc.name)
			if err := os.WriteFile(outside, orig, tc.mode); err != nil {
				t.Fatal(err)
			}
			_ = os.Chmod(outside, tc.mode)
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, p); err != nil {
				t.Fatal(err)
			}
			if _, ok := ReadHy2RuntimeInfo(hy2node.OSStateFS(), r); ok {
				t.Fatalf("ReadHy2RuntimeInfo must reject symlinked %s", tc.name)
			}
		}

		// Also verify ancestor directory symlink (e.g. usr/local/lib -> outside) is rejected.
		r := setupHy2Fixture(t, hy2node.StatusInstalled)
		libDir := filepath.Dir(r.BinDir)
		movedLib := filepath.Join(t.TempDir(), "moved-lib")
		if err := os.Rename(libDir, movedLib); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(movedLib, libDir); err != nil {
			t.Fatal(err)
		}
		if _, ok := ReadHy2RuntimeInfo(hy2node.OSStateFS(), r); ok {
			t.Fatal("ReadHy2RuntimeInfo must reject symlinked ancestor directory above BinDir")
		}
	})

	t.Run("ResolveSingboxRuntimeWithHy2 priority Reality -> Hy2 -> PATH", func(t *testing.T) {
		rRoots := setupRealityFixture(t, realitynode.StatusInstalled)
		hRoots := setupHy2Fixture(t, hy2node.StatusInstalled)
		emptyR := setupRealityFixture(t, realitynode.StatusNotInstalled)
		emptyH := setupHy2Fixture(t, hy2node.StatusNotInstalled)

		pathLook := func(name string) (string, error) { return "/usr/local/bin/sing-box", nil }

		// 1. Both installed -> prefers Reality.
		got, err := ResolveSingboxRuntimeWithHy2(realitynode.OSStateFS(), rRoots, hy2node.OSStateFS(), hRoots, pathLook)
		if err != nil || got != filepath.Join(rRoots.BinDir, "versions", "1.14.1", "sing-box") {
			t.Fatalf("both installed: got (%q, %v), want reality binary", got, err)
		}
		// 2. Only Hy2 installed -> uses Hy2.
		got, err = ResolveSingboxRuntimeWithHy2(realitynode.OSStateFS(), emptyR, hy2node.OSStateFS(), hRoots, pathLook)
		if err != nil || got != filepath.Join(hRoots.BinDir, "versions", "1.14.1", "sing-box") {
			t.Fatalf("hy2 only: got (%q, %v), want hy2 binary", got, err)
		}
		// 3. Neither installed -> falls back to PATH.
		got, err = ResolveSingboxRuntimeWithHy2(realitynode.OSStateFS(), emptyR, hy2node.OSStateFS(), emptyH, pathLook)
		if err != nil || got != "/usr/local/bin/sing-box" {
			t.Fatalf("neither installed: got (%q, %v), want PATH binary", got, err)
		}
	})
}
