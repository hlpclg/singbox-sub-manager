package hy2node

import (
	"crypto/x509"
	"encoding/pem"
	"testing"
	"time"
)

func TestGenerateIdentity(t *testing.T) {
	id, err := GenerateIdentity()
	if err != nil {
		t.Fatalf("GenerateIdentity: %v", err)
	}
	if len(id.Password) != 48 || len(id.ObfsPassword) != 48 {
		t.Fatalf("expected 48-char hex secrets (24 bytes), got len(%q)=%d len(%q)=%d",
			id.Password, len(id.Password), id.ObfsPassword, len(id.ObfsPassword))
	}
	if id.Password == id.ObfsPassword {
		t.Fatal("password and obfs_password unexpectedly identical")
	}
}

func TestSelfSignedCertAndRenewal(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	pair, err := GenerateSelfSignedCert("www.bing.com", now)
	if err != nil {
		t.Fatalf("GenerateSelfSignedCert: %v", err)
	}

	// Verify CN, SAN DNSNames, and 365-day validity.
	block, _ := pem.Decode(pair.CertPEM)
	if block == nil {
		t.Fatal("failed to decode cert PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	if cert.Subject.CommonName != "www.bing.com" {
		t.Errorf("CN = %q, want www.bing.com", cert.Subject.CommonName)
	}
	if len(cert.DNSNames) != 1 || cert.DNSNames[0] != "www.bing.com" {
		t.Errorf("DNSNames = %v, want [www.bing.com]", cert.DNSNames)
	}
	if got := cert.NotAfter.Sub(now); got != 365*24*time.Hour {
		t.Errorf("validity = %v, want 365d", got)
	}

	// Fresh cert does not need renewal.
	if renew, reason := CertNeedsRenewal(pair.CertPEM, pair.KeyPEM, "www.bing.com", now); renew {
		t.Fatalf("fresh cert should not need renewal, got reason=%q", reason)
	}

	// Cert with < 30 days remaining needs renewal.
	if renew, _ := CertNeedsRenewal(pair.CertPEM, pair.KeyPEM, "www.bing.com", now.Add(336*24*time.Hour)); !renew {
		t.Fatal("cert expiring in 29 days must need renewal")
	}

	// Different SNI needs renewal.
	if renew, _ := CertNeedsRenewal(pair.CertPEM, pair.KeyPEM, "other.example.com", now); !renew {
		t.Fatal("cert with mismatched SNI must need renewal")
	}

	// Mismatched key pair needs renewal.
	pair2, err := GenerateSelfSignedCert("www.bing.com", now)
	if err != nil {
		t.Fatal(err)
	}
	if renew, _ := CertNeedsRenewal(pair.CertPEM, pair2.KeyPEM, "www.bing.com", now); !renew {
		t.Fatal("mismatched cert/key pair must need renewal")
	}

	// Missing cert/key needs renewal.
	if renew, _ := CertNeedsRenewal(nil, nil, "www.bing.com", now); !renew {
		t.Fatal("missing cert/key must need renewal")
	}

	// Reject IP literal SNI.
	if _, err := GenerateSelfSignedCert("1.2.3.4", now); err == nil {
		t.Fatal("expected GenerateSelfSignedCert to reject IP literal SNI")
	}
}
