package localtls

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

var hosts = []string{"brain.odys.test", "eval.odys.test"}

func issue(t *testing.T, o IssueOptions) *Issued {
	t.Helper()
	if o.Hosts == nil {
		o.Hosts = hosts
	}
	i, err := Issue(o)
	if err != nil {
		t.Fatal(err)
	}

	return i
}

func TestIssueAuthorityShape(t *testing.T) {
	i := issue(t, IssueOptions{})
	ca := i.CA
	if !ca.IsCA || !ca.BasicConstraintsValid || ca.MaxPathLen != 0 || !ca.MaxPathLenZero {
		t.Errorf("CA constraints: isCA %v maxPathLen %d zero %v", ca.IsCA, ca.MaxPathLen, ca.MaxPathLenZero)
	}
	if ca.Subject.CommonName != CACommonName || ca.Issuer.CommonName != CACommonName {
		t.Errorf("CA names: %q issued by %q", ca.Subject.CommonName, ca.Issuer.CommonName)
	}
	if ca.KeyUsage != x509.KeyUsageCertSign|x509.KeyUsageCRLSign {
		t.Errorf("CA key usage %v", ca.KeyUsage)
	}
	if !ca.PermittedDNSDomainsCritical || !reflect.DeepEqual(ca.PermittedDNSDomains, []string{Suffix}) || len(ca.ExcludedDNSDomains) != 0 {
		t.Errorf("CA name constraints %v critical %v", ca.PermittedDNSDomains, ca.PermittedDNSDomainsCritical)
	}
	pub, ok := ca.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		t.Errorf("CA key %T (browsers want P-256)", ca.PublicKey)
	}
	sum := sha256.Sum256(ca.Raw)
	if i.Fingerprint != hex.EncodeToString(sum[:]) {
		t.Errorf("fingerprint %s is not sha256 of the DER", i.Fingerprint)
	}
	// the two fingerprint forms are one digest (F-1): the viewer's colon form and the executable hex form agree
	if colon := i.FingerprintColon(); len(colon) != 95 || strings.ToLower(strings.ReplaceAll(colon, ":", "")) != i.Fingerprint ||
		colon != strings.ToUpper(colon) || strings.Count(colon, ":") != 31 {
		t.Errorf("FingerprintColon %q does not spell %s", colon, i.Fingerprint)
	}
	if !i.NotAfter.Equal(ca.NotAfter) || ca.NotAfter.Sub(ca.NotBefore) != DefaultValidity+backdate {
		t.Errorf("validity %s..%s", ca.NotBefore, ca.NotAfter)
	}
	// ca.pem holds the certificate only: one CERTIFICATE block, no key
	blk, rest := pem.Decode(i.CAPEM)
	if blk == nil || blk.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Errorf("ca.pem: %v rest %d", blk, len(rest))
	}
	if strings.Contains(string(i.CAPEM), "PRIVATE") {
		t.Error("ca.pem names a private key")
	}
	// the authority key is retained nowhere: no Issued field, and no Leaf field but the leaf's own tls pair, is a signer
	for _, typ := range []reflect.Type{reflect.TypeOf(Issued{}), reflect.TypeOf(Leaf{})} {
		for f := 0; f < typ.NumField(); f++ {
			ft := typ.Field(f).Type
			if ft == reflect.TypeOf((*ecdsa.PrivateKey)(nil)) || ft == reflect.TypeOf((*crypto.Signer)(nil)).Elem() || ft.String() == "crypto.PrivateKey" {
				t.Errorf("%s.%s is a private key field", typ.Name(), typ.Field(f).Name)
			}
		}
	}
	// two authorities are never the same
	j := issue(t, IssueOptions{})
	if j.Fingerprint == i.Fingerprint {
		t.Error("two Issue calls gave the same authority")
	}
}

func TestIssueLeaves(t *testing.T) {
	i := issue(t, IssueOptions{})
	if len(i.Leaves) != 2 || i.Leaves[0].Host != hosts[0] || i.Leaves[1].Host != hosts[1] {
		t.Fatalf("leaves %+v", i.Leaves)
	}
	for _, l := range i.Leaves {
		leaf := l.Cert.Leaf
		if leaf == nil {
			t.Fatal("leaf not parsed")
		}
		if !reflect.DeepEqual(leaf.DNSNames, []string{l.Host}) || len(leaf.IPAddresses) != 0 || len(leaf.EmailAddresses) != 0 || len(leaf.URIs) != 0 {
			t.Errorf("%s: SANs %v %v", l.Host, leaf.DNSNames, leaf.IPAddresses)
		}
		if leaf.IsCA || leaf.KeyUsage != x509.KeyUsageDigitalSignature || !reflect.DeepEqual(leaf.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) {
			t.Errorf("%s: usage %v %v isCA %v", l.Host, leaf.KeyUsage, leaf.ExtKeyUsage, leaf.IsCA)
		}
		if _, ok := leaf.PublicKey.(*ecdsa.PublicKey); !ok {
			t.Errorf("%s: key %T", l.Host, leaf.PublicKey)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: l.Host, Roots: i.Pool()}); err != nil {
			t.Errorf("%s does not verify for its own name: %v", l.Host, err)
		}
		other := hosts[0]
		if other == l.Host {
			other = hosts[1]
		}
		var he x509.HostnameError
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: other, Roots: i.Pool()}); !errors.As(err, &he) {
			t.Errorf("%s verifies for %s: %v", l.Host, other, err)
		}
		if _, err := leaf.Verify(x509.VerifyOptions{DNSName: l.Host, Roots: x509.NewCertPool()}); err == nil {
			t.Errorf("%s verifies without the authority", l.Host)
		}
		if blk, _ := pem.Decode(l.KeyPEM); blk == nil || blk.Type != "PRIVATE KEY" {
			t.Errorf("%s: key PEM %v", l.Host, blk)
		}
		if leaf.NotAfter.After(i.CA.NotAfter) {
			t.Errorf("%s outlives its authority", l.Host)
		}
	}
	if c := i.Certificates(); len(c) != 2 || c[hosts[0]].Leaf.DNSNames[0] != hosts[0] {
		t.Errorf("Certificates() %v", c)
	}
}

func TestIssueValidityAndRefusals(t *testing.T) {
	fixed := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	i := issue(t, IssueOptions{Validity: 2 * time.Hour, Now: func() time.Time { return fixed }})
	if !i.CA.NotBefore.Equal(fixed.Add(-backdate)) || !i.NotAfter.Equal(fixed.Add(2*time.Hour)) {
		t.Errorf("validity %s..%s", i.CA.NotBefore, i.NotAfter)
	}
	for name, o := range map[string]IssueOptions{
		"too long":   {Hosts: hosts, Validity: MaxValidity + time.Second},
		"negative":   {Hosts: hosts, Validity: -time.Second},
		"no host":    {},
		"duplicate":  {Hosts: []string{"a.test", "a.test"}},
		"bad host":   {Hosts: []string{"a.example"}},
		"upper host": {Hosts: []string{"A.test"}},
	} {
		if _, err := Issue(o); !errors.Is(err, ErrIssue) {
			t.Errorf("%s: %v, want ErrIssue", name, err)
		}
	}
	if _, err := Issue(IssueOptions{Hosts: hosts, Validity: MaxValidity}); err != nil {
		t.Errorf("the maximum validity itself is refused: %v", err)
	}
}
