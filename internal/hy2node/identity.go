package hy2node

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
)

const secretByteLen = 24

// Identity holds the freshly generated Hysteria2 authentication secrets (§6.2).
type Identity struct {
	Password     string
	ObfsPassword string
}

// GenerateIdentity generates 24-byte random hex password and obfs_password.
func GenerateIdentity() (Identity, error) {
	return GenerateIdentityFrom(rand.Reader)
}

// GenerateIdentityFrom generates Identity from an injectable reader for tests.
func GenerateIdentityFrom(r io.Reader) (Identity, error) {
	pw := make([]byte, secretByteLen)
	if _, err := io.ReadFull(r, pw); err != nil {
		return Identity{}, fmt.Errorf("generate password: %w", err)
	}
	obfs := make([]byte, secretByteLen)
	if _, err := io.ReadFull(r, obfs); err != nil {
		return Identity{}, fmt.Errorf("generate obfs_password: %w", err)
	}
	return Identity{
		Password:     hex.EncodeToString(pw),
		ObfsPassword: hex.EncodeToString(obfs),
	}, nil
}
