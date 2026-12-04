package hy2node

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"time"
)

const (
	certValidityDuration = 365 * 24 * time.Hour
	certRenewBefore      = 30 * 24 * time.Hour
)

// CertPair holds PEM-encoded self-signed certificate and private key bytes.
type CertPair struct {
	CertPEM []byte
	KeyPEM  []byte
}

// GenerateSelfSignedCert creates a self-signed ECDSA P-256 X.509 certificate
// with CN=<sni>, DNSNames=[<sni>], and 365-day validity (spec §6.2).
func GenerateSelfSignedCert(sni string, now time.Time) (CertPair, error) {
	if err := validateSNI(sni); err != nil {
		return CertPair{}, fmt.Errorf("invalid sni for cert: %w", err)
	}
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return CertPair{}, fmt.Errorf("generate key: %w", err)
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return CertPair{}, fmt.Errorf("generate serial: %w", err)
	}
	notBefore := now.UTC().Add(-5 * time.Minute)
	notAfter := now.UTC().Add(certValidityDuration)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName: sni,
		},
		DNSNames:              []string{sni},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return CertPair{}, fmt.Errorf("create certificate: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return CertPair{}, fmt.Errorf("marshal private key: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return CertPair{CertPEM: certPEM, KeyPEM: keyPEM}, nil
}

// CertNeedsRenewal reports whether an existing cert/key pair must be renewed:
// missing/unparseable PEM, mismatched cert/key pair, missing SAN for sni,
// not yet valid, or fewer than 30 days remaining before NotAfter (spec §6.2).
func CertNeedsRenewal(certPEM, keyPEM []byte, sni string, now time.Time) (bool, string) {
	if len(certPEM) == 0 || len(keyPEM) == 0 {
		return true, "missing certificate or key"
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return true, fmt.Sprintf("certificate/key pair mismatch or invalid PEM: %v", err)
	}
	if len(pair.Certificate) == 0 {
		return true, "empty certificate chain"
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return true, fmt.Sprintf("parse x509 certificate: %v", err)
	}
	if now.UTC().Before(cert.NotBefore) {
		return true, "certificate not yet valid"
	}
	if cert.NotAfter.Sub(now.UTC()) < certRenewBefore {
		return true, "certificate expires within 30 days"
	}
	if err := cert.VerifyHostname(sni); err != nil {
		return true, fmt.Sprintf("certificate SAN does not match %q: %v", sni, err)
	}
	return false, ""
}
