package localtls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"
)

const (
	// CACommonName names every disposable authority this package issues;
	// LoadCertificates refuses a leaf issued by anything else.
	CACommonName = "ODYS LOCAL TEST CA - NOT FOR PRODUCTION"
	// DefaultValidity and MaxValidity bound the life of the authority and of
	// every leaf: a local demonstration, not a credential to keep.
	DefaultValidity = 24 * time.Hour
	MaxValidity     = 7 * 24 * time.Hour
	// backdate absorbs a browser clock a few minutes behind this host's.
	backdate = 5 * time.Minute
)

// ErrIssue is the refusal class of Issue.
var ErrIssue = errors.New("localtls: cannot issue")

// IssueOptions select the hostnames and the validity.
type IssueOptions struct {
	Hosts    []string      // distinct, each passing CheckHost; one leaf each
	Validity time.Duration // 0 means DefaultValidity; above MaxValidity is refused
	Now      func() time.Time
}

// Leaf is one hostname's certificate and key.
type Leaf struct {
	Host    string
	CertPEM []byte
	KeyPEM  []byte // PKCS#8, mode 0600 when written
	Cert    tls.Certificate
}

// Issued is a one-shot authority's output. The authority's private key
// existed only inside Issue; nothing here can sign another certificate.
type Issued struct {
	CAPEM       []byte // the certificate only
	CA          *x509.Certificate
	Fingerprint string // lowercase hex sha256 of the authority certificate (DER)
	NotAfter    time.Time
	Leaves      []Leaf // in the order of IssueOptions.Hosts
}

// Issue creates a disposable ECDSA P-256 authority constrained to .test and
// one leaf per host (exactly one DNS SAN each, serverAuth). The authority
// key is discarded on return.
func Issue(o IssueOptions) (*Issued, error) {
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	validity := o.Validity
	switch {
	case validity == 0:
		validity = DefaultValidity
	case validity < 0 || validity > MaxValidity:
		return nil, fmt.Errorf("%w: validity %v must be between 0 and %v", ErrIssue, validity, MaxValidity)
	}
	if len(o.Hosts) == 0 {
		return nil, fmt.Errorf("%w: no hostname", ErrIssue)
	}
	seen := map[string]bool{}
	for _, h := range o.Hosts {
		if err := CheckHost(h); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrIssue, err)
		}
		if seen[h] {
			return nil, fmt.Errorf("%w: hostname %q given twice", ErrIssue, h)
		}
		seen[h] = true
	}
	start := now().UTC().Truncate(time.Second) // certificate times have second resolution
	notBefore, notAfter := start.Add(-backdate), start.Add(validity)

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader) // never leaves this function
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIssue, err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:                serial(),
		Subject:                     pkix.Name{CommonName: CACommonName},
		NotBefore:                   notBefore,
		NotAfter:                    notAfter,
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid:       true,
		IsCA:                        true,
		MaxPathLen:                  0,
		MaxPathLenZero:              true,
		PermittedDNSDomainsCritical: true,
		PermittedDNSDomains:         []string{Suffix},
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIssue, err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIssue, err)
	}
	sum := sha256.Sum256(caDER)
	out := &Issued{CAPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), CA: ca,
		Fingerprint: hex.EncodeToString(sum[:]), NotAfter: ca.NotAfter}
	for _, h := range o.Hosts {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrIssue, err)
		}
		tmpl := &x509.Certificate{
			SerialNumber:          serial(),
			Subject:               pkix.Name{CommonName: h},
			DNSNames:              []string{h},
			NotBefore:             notBefore,
			NotAfter:              notAfter,
			KeyUsage:              x509.KeyUsageDigitalSignature,
			ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
			BasicConstraintsValid: true,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrIssue, err)
		}
		kb, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrIssue, err)
		}
		leaf := Leaf{Host: h, CertPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			KeyPEM: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})}
		leaf.Cert, err = tls.X509KeyPair(leaf.CertPEM, leaf.KeyPEM)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrIssue, err)
		}
		leaf.Cert.Leaf, err = x509.ParseCertificate(der)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrIssue, err)
		}
		out.Leaves = append(out.Leaves, leaf)
	}

	return out, nil
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(err) // the system random source failed; nothing sensible can be issued
	}

	return n
}

// FingerprintColon is the fingerprint in the form certificate viewers show
// (upper-case hex pairs separated by colons), for a visual comparison
// against the browser's certificate dialog; Fingerprint is the same digest
// for the executable comparison.
func (i *Issued) FingerprintColon() string {
	var b strings.Builder
	for j := 0; j+2 <= len(i.Fingerprint); j += 2 {
		if j > 0 {
			b.WriteByte(':')
		}
		b.WriteString(strings.ToUpper(i.Fingerprint[j : j+2]))
	}

	return b.String()
}

// Pool is a root pool trusting this authority alone.
func (i *Issued) Pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(i.CA)

	return p
}

// TLSClientConfig is what a client trusting this authority alone uses.
func (i *Issued) TLSClientConfig() *tls.Config {
	return &tls.Config{RootCAs: i.Pool(), MinVersion: tls.VersionTLS13}
}

// Certificates maps each hostname to its leaf, as Config.Certificates wants.
func (i *Issued) Certificates() map[string]tls.Certificate {
	m := make(map[string]tls.Certificate, len(i.Leaves))
	for _, l := range i.Leaves {
		m[l.Host] = l.Cert
	}

	return m
}
