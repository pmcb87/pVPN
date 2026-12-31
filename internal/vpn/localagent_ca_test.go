package vpn

import (
	"crypto/x509"
	"encoding/pem"
	"testing"
	"time"
)

// parseOneCert decodes the first PEM certificate block in s.
func parseOneCert(t *testing.T, s string) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode([]byte(s))
	if block == nil || block.Type != "CERTIFICATE" {
		t.Fatalf("no CERTIFICATE PEM block found")
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	return c
}

// TestProtonVPNRootCA_BundleParses asserts the trust bundle is exactly the
// three expected certificates and that go-vpn-lib's AppendCertsFromPEM accepts
// it (the same call it makes internally to build the Local Agent trust pool).
func TestProtonVPNRootCA_BundleParses(t *testing.T) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(ProtonVPNRootCA)) {
		t.Fatal("AppendCertsFromPEM reported no certs added from the trust bundle")
	}

	rest := []byte(ProtonVPNRootCA)
	n := 0
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			t.Fatalf("unexpected non-certificate PEM block %q in trust bundle", block.Type)
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			t.Fatalf("trust bundle cert %d does not parse: %v", n, err)
		}
		n++
	}
	if n != 3 {
		t.Fatalf("trust bundle: got %d certs, want 3 (legacy root + 2019 root + 2022 intermediate)", n)
	}
}

// TestProtonVPNRootCA_CurrentPKIChain asserts the current intermediate chains
// to the current 2019 root and NOT to the legacy 2017 root — the distinct-PKI
// fact that is the whole reason we keep the legacy root in the bundle rather
// than relying on it.
func TestProtonVPNRootCA_CurrentPKIChain(t *testing.T) {
	legacy := parseOneCert(t, protonVPNRootCALegacy)
	root2019 := parseOneCert(t, protonVPNRootCA2019)
	inter := parseOneCert(t, protonVPNIntermediateCA1)

	for name, c := range map[string]*x509.Certificate{
		"legacy root":  legacy,
		"2019 root":    root2019,
		"intermediate": inter,
	} {
		if !c.IsCA {
			t.Errorf("%s is not marked CA", name)
		}
	}

	if err := inter.CheckSignatureFrom(root2019); err != nil {
		t.Errorf("intermediate does not verify against the 2019 root: %v", err)
	}
	if err := inter.CheckSignatureFrom(legacy); err == nil {
		t.Error("intermediate unexpectedly verifies against the legacy 2017 root; the PKIs are assumed distinct")
	}
}

// TestProtonVPNRootCA_NoTimeBomb is the regression guard for #8: the bundle
// must stay valid well past the legacy root's 2027-02-15 expiry.
func TestProtonVPNRootCA_NoTimeBomb(t *testing.T) {
	legacy := parseOneCert(t, protonVPNRootCALegacy)
	root2019 := parseOneCert(t, protonVPNRootCA2019)
	inter := parseOneCert(t, protonVPNIntermediateCA1)

	afterLegacyExpiry := time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)
	if !legacy.NotAfter.Before(afterLegacyExpiry) {
		t.Errorf("legacy root NotAfter = %s; expected before 2028 (sanity check on the time-bomb)", legacy.NotAfter)
	}
	if !root2019.NotAfter.After(afterLegacyExpiry) {
		t.Errorf("2019 root NotAfter = %s; expected after 2028 so the bundle outlives the legacy root", root2019.NotAfter)
	}
	if !inter.NotAfter.After(afterLegacyExpiry) {
		t.Errorf("intermediate NotAfter = %s; expected after 2028", inter.NotAfter)
	}
}
