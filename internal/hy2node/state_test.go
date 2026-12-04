package hy2node

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func testRoots(t *testing.T) Roots {
	t.Helper()
	base := t.TempDir()
	return Roots{
		SystemdUnit:   filepath.Join(base, "etc/systemd/system/proxyctl-hy2.service"),
		ConfigDir:     filepath.Join(base, "etc/proxyctl-hy2"),
		Config:        filepath.Join(base, "etc/proxyctl-hy2/config.json"),
		CertDir:       filepath.Join(base, "etc/proxyctl-hy2/certs"),
		Cert:          filepath.Join(base, "etc/proxyctl-hy2/certs/server.crt"),
		Key:           filepath.Join(base, "etc/proxyctl-hy2/certs/server.key"),
		StateDir:      filepath.Join(base, "var/lib/proxyctl-hy2"),
		Secrets:       filepath.Join(base, "var/lib/proxyctl-hy2/secrets.json"),
		Instance:      filepath.Join(base, "var/lib/proxyctl-hy2/instance.json"),
		Manifest:      filepath.Join(base, "var/lib/proxyctl-hy2/manifest.json"),
		BinDir:        filepath.Join(base, "usr/local/lib/proxyctl-hy2"),
		TxnDir:        filepath.Join(base, "var/lib/proxyctl-hy2-txn"),
		TombstoneGlob: filepath.Join(base, "var/lib/.proxyctl-hy2-txn.tomb-*"),
	}
}

func writeFileMode(t *testing.T, path string, data []byte, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func makeDirMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func setupInstalledFixture(t *testing.T) Roots {
	t.Helper()
	r := testRoots(t)
	uid, gid := os.Getuid(), os.Getgid()
	ver := "1.14.1"
	binPath := filepath.Join(r.BinDir, "versions", ver, "sing-box")

	makeDirMode(t, r.ConfigDir, 0700)
	makeDirMode(t, r.CertDir, 0700)
	makeDirMode(t, r.StateDir, 0700)
	makeDirMode(t, filepath.Dir(binPath), 0755)
	makeDirMode(t, r.BinDir, 0755)

	unitSHA := writeFileMode(t, r.SystemdUnit, []byte("[Unit]\nDescription=hy2\n"), 0644)
	cfgSHA := writeFileMode(t, r.Config, []byte(`{"inbounds":[]}`), 0600)
	certSHA := writeFileMode(t, r.Cert, []byte("cert-pem"), 0644)
	keySHA := writeFileMode(t, r.Key, []byte("key-pem"), 0600)
	binSHA := writeFileMode(t, binPath, []byte("#!/bin/sh\n"), 0755)

	secBytes, _ := json.Marshal(SecretsFile{Schema: 1, Password: "pw1", ObfsPassword: "obfs1"})
	writeFileMode(t, r.Secrets, secBytes, 0600)
	instBytes, _ := json.Marshal(InstanceFile{Schema: 1, Name: "hy2-1", Server: "1.2.3.4", ListenPort: 443, SNI: "www.bing.com", SelfcheckPort: 50001})
	writeFileMode(t, r.Instance, instBytes, 0600)

	man := Manifest{
		Schema:         1,
		State:          ManifestStateInstalled,
		SingboxCurrent: ver,
		Entries: []ManifestEntry{
			{Path: r.SystemdUnit, Mode: 0644, UID: uid, GID: gid, SHA256: unitSHA},
			{Path: r.ConfigDir, Mode: 0700, UID: uid, GID: gid},
			{Path: r.Config, Mode: 0600, UID: uid, GID: gid, SHA256: cfgSHA},
			{Path: r.CertDir, Mode: 0700, UID: uid, GID: gid},
			{Path: r.Cert, Mode: 0644, UID: uid, GID: gid, SHA256: certSHA},
			{Path: r.Key, Mode: 0600, UID: uid, GID: gid, SHA256: keySHA},
			{Path: r.StateDir, Mode: 0700, UID: uid, GID: gid},
			{Path: r.Secrets, Mode: 0600, UID: uid, GID: gid, Schema: 1},
			{Path: r.Instance, Mode: 0600, UID: uid, GID: gid, Schema: 1},
			{Path: r.BinDir, Mode: 0755, UID: uid, GID: gid},
			{Path: binPath, Mode: 0755, UID: uid, GID: gid, SHA256: binSHA},
		},
	}
	manBytes, _ := json.Marshal(man)
	writeFileMode(t, r.Manifest, manBytes, 0600)
	return r
}

func TestDetectInstanceState_AllFiveStates(t *testing.T) {
	t.Run("NotInstalled on clean roots", func(t *testing.T) {
		r := testRoots(t)
		got := DetectInstanceState(OSStateFS(), r)
		if got.Status != StatusNotInstalled {
			t.Fatalf("status = %v, want NotInstalled (reasons=%v)", got.Status, got.Reasons)
		}
	})

	t.Run("Installed on valid manifest and assets", func(t *testing.T) {
		r := setupInstalledFixture(t)
		got := DetectInstanceState(OSStateFS(), r)
		if got.Status != StatusInstalled {
			t.Fatalf("status = %v, want Installed (reasons=%v)", got.Status, got.Reasons)
		}
	})

	t.Run("UninstalledKeepIdentity on preserved state only", func(t *testing.T) {
		r := testRoots(t)
		uid, gid := os.Getuid(), os.Getgid()
		makeDirMode(t, r.StateDir, 0700)
		secBytes, _ := json.Marshal(SecretsFile{Schema: 1, Password: "pw1", ObfsPassword: "obfs1"})
		writeFileMode(t, r.Secrets, secBytes, 0600)
		instBytes, _ := json.Marshal(InstanceFile{Schema: 1, Name: "hy2-1", Server: "1.2.3.4", ListenPort: 443, SNI: "www.bing.com", SelfcheckPort: 50001})
		writeFileMode(t, r.Instance, instBytes, 0600)
		man := Manifest{
			Schema: 1,
			State:  ManifestStateUninstalled,
			Entries: []ManifestEntry{
				{Path: r.StateDir, Mode: 0700, UID: uid, GID: gid},
				{Path: r.Secrets, Mode: 0600, UID: uid, GID: gid, Schema: 1},
				{Path: r.Instance, Mode: 0600, UID: uid, GID: gid, Schema: 1},
			},
		}
		manBytes, _ := json.Marshal(man)
		writeFileMode(t, r.Manifest, manBytes, 0600)

		got := DetectInstanceState(OSStateFS(), r)
		if got.Status != StatusUninstalledKeepIdentity {
			t.Fatalf("status = %v, want UninstalledKeepIdentity (reasons=%v)", got.Status, got.Reasons)
		}

		// Leftover unit file turns keep-identity into Inconsistent.
		writeFileMode(t, r.SystemdUnit, []byte("leftover"), 0644)
		got2 := DetectInstanceState(OSStateFS(), r)
		if got2.Status != StatusInconsistent {
			t.Fatalf("status with leftover unit = %v, want Inconsistent", got2.Status)
		}
	})

	t.Run("UnfinishedTxn takes priority over Installed", func(t *testing.T) {
		r := setupInstalledFixture(t)
		makeDirMode(t, r.TxnDir, 0700)
		got := DetectInstanceState(OSStateFS(), r)
		if got.Status != StatusUnfinishedTxn {
			t.Fatalf("status = %v, want UnfinishedTxn", got.Status)
		}
		_ = os.RemoveAll(r.TxnDir)

		tomb := filepath.Join(filepath.Dir(r.TxnDir), ".proxyctl-hy2-txn.tomb-abc123")
		makeDirMode(t, tomb, 0700)
		got2 := DetectInstanceState(OSStateFS(), r)
		if got2.Status != StatusUnfinishedTxn {
			t.Fatalf("status with tombstone = %v, want UnfinishedTxn", got2.Status)
		}
	})

	t.Run("Inconsistent on hash mismatch or unknown schema", func(t *testing.T) {
		r := setupInstalledFixture(t)
		writeFileMode(t, r.Cert, []byte("tampered-cert"), 0644)
		got := DetectInstanceState(OSStateFS(), r)
		if got.Status != StatusInconsistent {
			t.Fatalf("status on tampered cert = %v, want Inconsistent", got.Status)
		}

		r2 := setupInstalledFixture(t)
		writeFileMode(t, r2.Manifest, []byte(`{"schema":99,"state":"installed"}`), 0600)
		got2 := DetectInstanceState(OSStateFS(), r2)
		if got2.Status != StatusInconsistent {
			t.Fatalf("status on unknown schema = %v, want Inconsistent", got2.Status)
		}
	})
}
