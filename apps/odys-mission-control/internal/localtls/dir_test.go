package localtls

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestWriteAndLoad(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tls")
	i := issue(t, IssueOptions{})
	if err := i.Write(dir); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir %v %v", fi.Mode(), err)
	}
	ents, _ := os.ReadDir(dir)
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
		fi, _ := e.Info()
		want := os.FileMode(0o644)
		if strings.HasSuffix(e.Name(), "-key.pem") {
			want = 0o600
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s mode %04o, want %04o", e.Name(), fi.Mode().Perm(), want)
		}
	}
	if strings.Join(names, " ") != "brain.odys.test-key.pem brain.odys.test.pem ca.pem eval.odys.test-key.pem eval.odys.test.pem" {
		t.Errorf("files %v", names)
	}
	for _, n := range names {
		b, _ := os.ReadFile(filepath.Join(dir, n))
		if strings.Contains(string(b), "PRIVATE") != strings.HasSuffix(n, "-key.pem") {
			t.Errorf("%s: unexpected private material presence", n)
		}
	}
	certs, err := LoadCertificates(dir, hosts, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(certs) != 2 || certs[hosts[1]].Leaf.DNSNames[0] != hosts[1] {
		t.Errorf("loaded %v", certs)
	}
	// a second issue into the same directory is refused: nothing is overwritten
	if err := issue(t, IssueOptions{}).Write(dir); !errors.Is(err, ErrDir) || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("second write: %v", err)
	}
}

func TestPrepareDirRefusals(t *testing.T) {
	base := t.TempDir()
	mk := func(name string, mode os.FileMode) string {
		p := filepath.Join(base, name)
		if err := os.Mkdir(p, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}

		return p
	}
	empty := mk("empty", 0o700)
	link := filepath.Join(base, "link")
	if err := os.Symlink(empty, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	shared := mk("shared", 0o755)
	full := mk("full", 0o700)
	if err := os.WriteFile(filepath.Join(full, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	git := mk("checkout", 0o700)
	if err := os.Mkdir(filepath.Join(git, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	gitLink := filepath.Join(base, "to-checkout")
	if err := os.Symlink(git, gitLink); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ dir, want string }{
		"relative":           {"tls", "clean absolute"},
		"dotdot":             {base + "/x/../tls", "clean absolute"},
		"trailing slash":     {empty + "/", "clean absolute"},
		"root":               {"/", "clean absolute"},
		"symlink":            {link, "symlink"},
		"file":               {file, "not a directory"},
		"shared mode":        {shared, "mode 0755"},
		"not empty":          {full, "not empty"},
		"missing parent":     {filepath.Join(base, "no", "tls"), "parent"},
		"inside checkout":    {filepath.Join(git, "tls"), "git checkout"},
		"existing in git":    {filepath.Join(git, ".git"), "git checkout"},
		"symlinked ancestor": {filepath.Join(gitLink, "tls"), "git checkout"},
	} {
		err := PrepareDir(tc.dir)
		if !errors.Is(err, ErrDir) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want ErrDir mentioning %q", name, err, tc.want)
		}
		if _, serr := os.Lstat(filepath.Join(base, "no")); serr == nil {
			t.Error("a refused path created its parent")
		}
	}
	if err := PrepareDir(empty); err != nil {
		t.Errorf("an empty 0700 directory of this uid refused: %v", err)
	}
	if os.Getuid() == 0 {
		foreign := mk("foreign", 0o700)
		if err := os.Chown(foreign, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		if err := PrepareDir(foreign); !errors.Is(err, ErrDir) || !strings.Contains(err.Error(), "owned by uid 65534") {
			t.Errorf("foreign owner: %v", err)
		}
	}
}

// otherAuthority is a leaf for host signed by another authority named caCN
// (a name that may copy the disposable authority's), with that authority's
// certificate: what a forger who knows the expected issuer name can make.
func otherAuthority(t *testing.T, host, caCN string) (certPEM, keyPEM, caPEM []byte) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: caCN}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, MaxPathLen: 0, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, PermittedDNSDomainsCritical: true, PermittedDNSDomains: []string{Suffix}}
	caDER, _ := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	ca, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	kb, _ := x509.MarshalPKCS8PrivateKey(key)

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
}

// caTrueLeaf is a certificate for host that carries CA:TRUE, issued by a
// forged authority named like the disposable one: an authority certificate
// standing where a leaf belongs.
func caTrueLeaf(t *testing.T, host string) (certPEM, keyPEM []byte) {
	t.Helper()
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	caTmpl := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: CACommonName}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, _ := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	ca, _ := x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	kb, _ := x509.MarshalPKCS8PrivateKey(key)

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})
}

// TestCheckLeafRefusesAuthority pins the leaf rule directly (F-7): CA:TRUE
// is refused whatever else the certificate says.
func TestCheckLeafRefusesAuthority(t *testing.T) {
	c, _ := caTrueLeaf(t, "eval.odys.test")
	blk, _ := pem.Decode(c)
	leaf, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkLeaf(leaf, "eval.odys.test", time.Now()); err == nil || !strings.Contains(err.Error(), "is an authority certificate") {
		t.Errorf("CA:TRUE leaf: %v", err)
	}
	if err := checkLeaf(issue(t, IssueOptions{}).Leaves[1].Cert.Leaf, "eval.odys.test", time.Now()); err != nil {
		t.Errorf("issued leaf: %v", err)
	}
}

// TestLoadCertificatesDirectoryCustody: at serve time the directory itself
// is checked (F-5): a symlink, a shared mode, a relative path and a foreign
// owner are refused before any file is read.
func TestLoadCertificatesDirectoryCustody(t *testing.T) {
	base := t.TempDir()
	d := filepath.Join(base, "tls")
	if err := issue(t, IssueOptions{}).Write(d); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	link := filepath.Join(base, "link")
	if err := os.Symlink(d, link); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ dir, want string }{
		"symlinked directory": {link, "is a symlink"},
		"relative":            {"tls", "clean absolute"},
		"trailing slash":      {d + "/", "clean absolute"},
		"missing":             {filepath.Join(base, "none"), "no such file"},
		"a file":              {filepath.Join(d, CAFile), "not a directory"},
	} {
		if _, err := LoadCertificates(tc.dir, hosts, now); !errors.Is(err, ErrCertificate) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want ErrCertificate mentioning %q", name, err, tc.want)
		}
	}
	if err := os.Chmod(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCertificates(d, hosts, now); !errors.Is(err, ErrCertificate) || !strings.Contains(err.Error(), "mode 0755") {
		t.Errorf("shared directory: %v", err)
	}
	if err := os.Chmod(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCertificates(d, hosts, now); err != nil {
		t.Errorf("restored directory refused: %v", err)
	}
	if os.Getuid() == 0 {
		if err := os.Chown(d, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadCertificates(d, hosts, now); !errors.Is(err, ErrCertificate) || !strings.Contains(err.Error(), "owned by uid 65534") {
			t.Errorf("foreign owner: %v", err)
		}
	}
}

func TestLoadCertificatesRefusals(t *testing.T) {
	fresh := func() string {
		d := filepath.Join(t.TempDir(), "tls")
		if err := issue(t, IssueOptions{}).Write(d); err != nil {
			t.Fatal(err)
		}

		return d
	}
	now := time.Now()
	cases := map[string]struct {
		edit func(dir string)
		want string
	}{
		"key mode 0644": {func(d string) { _ = os.Chmod(filepath.Join(d, "eval.odys.test-key.pem"), 0o644) }, "mode 0600 or 0400"},
		"missing key":   {func(d string) { _ = os.Remove(filepath.Join(d, "eval.odys.test-key.pem")) }, "no such file"},
		"swapped key": {func(d string) {
			b, _ := os.ReadFile(filepath.Join(d, "brain.odys.test-key.pem"))
			_ = os.WriteFile(filepath.Join(d, "eval.odys.test-key.pem"), b, 0o600)
		}, "private key does not match"},
		"other host's certificate": {func(d string) {
			b, _ := os.ReadFile(filepath.Join(d, "brain.odys.test.pem"))
			k, _ := os.ReadFile(filepath.Join(d, "brain.odys.test-key.pem"))
			_ = os.WriteFile(filepath.Join(d, "eval.odys.test.pem"), b, 0o644)
			_ = os.WriteFile(filepath.Join(d, "eval.odys.test-key.pem"), k, 0o600)
		}, "want exactly"},
		"foreign authority": {func(d string) {
			c, k, _ := otherAuthority(t, "eval.odys.test", "Some Real CA")
			_ = os.WriteFile(filepath.Join(d, "eval.odys.test.pem"), c, 0o644)
			_ = os.WriteFile(filepath.Join(d, "eval.odys.test-key.pem"), k, 0o600)
		}, "not a disposable test authority"},
		// a forged leaf whose issuer name copies the disposable authority's but which the authority in ca.pem never
		// signed: only the signature chain to that exact ca.pem counts
		"forged leaf with the authority's name": {func(d string) {
			c, k, _ := otherAuthority(t, "eval.odys.test", CACommonName)
			_ = os.WriteFile(filepath.Join(d, "eval.odys.test.pem"), c, 0o644)
			_ = os.WriteFile(filepath.Join(d, "eval.odys.test-key.pem"), k, 0o600)
		}, "does not chain to the authority"},
		// another authority with the right name replaces ca.pem: the issued leaves no longer chain to it
		"ca.pem of another authority with the same name": {func(d string) {
			_, _, ca := otherAuthority(t, "eval.odys.test", CACommonName)
			_ = os.WriteFile(filepath.Join(d, CAFile), ca, 0o644)
		}, "does not chain to the authority"},
		"ca.pem missing": {func(d string) { _ = os.Remove(filepath.Join(d, CAFile)) }, "no such file"},
		"ca.pem with a second block": {func(d string) {
			b, _ := os.ReadFile(filepath.Join(d, CAFile))
			_ = os.WriteFile(filepath.Join(d, CAFile), append(b, b...), 0o644)
		}, "exactly one CERTIFICATE block"},
		"ca.pem is a leaf": {func(d string) {
			b, _ := os.ReadFile(filepath.Join(d, "eval.odys.test.pem"))
			_ = os.WriteFile(filepath.Join(d, CAFile), b, 0o644)
		}, "not a disposable test authority"},
		"ca.pem without the .test constraint": {func(d string) {
			caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			tmpl := &x509.Certificate{SerialNumber: serial(), Subject: pkix.Name{CommonName: CACommonName}, NotBefore: time.Now().Add(-time.Hour),
				NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true, KeyUsage: x509.KeyUsageCertSign}
			der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &caKey.PublicKey, caKey)
			_ = os.WriteFile(filepath.Join(d, CAFile), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
		}, "not constrained to .test"},
		"unrouted file": {func(d string) { _ = os.WriteFile(filepath.Join(d, "other.odys.test.pem"), []byte("x"), 0o644) }, "which no route uses"},
		// F-7: a leaf that is itself an authority (CA:TRUE), issued under the disposable authority's name by a forger,
		// is refused as an authority certificate before any chain check
		"CA:TRUE leaf": {func(d string) {
			c, k := caTrueLeaf(t, "eval.odys.test")
			_ = os.WriteFile(filepath.Join(d, "eval.odys.test.pem"), c, 0o644)
			_ = os.WriteFile(filepath.Join(d, "eval.odys.test-key.pem"), k, 0o600)
		}, "is an authority certificate"},
		// F-5: nothing is read through a symbolic link, and nothing with a second hard link
		"symlinked key": {func(d string) {
			real := filepath.Join(filepath.Dir(d), "elsewhere-key.pem")
			b, _ := os.ReadFile(filepath.Join(d, "eval.odys.test-key.pem"))
			_ = os.WriteFile(real, b, 0o600)
			_ = os.Remove(filepath.Join(d, "eval.odys.test-key.pem"))
			_ = os.Symlink(real, filepath.Join(d, "eval.odys.test-key.pem"))
		}, "is a symbolic link"},
		"symlinked leaf": {func(d string) {
			real := filepath.Join(filepath.Dir(d), "elsewhere.pem")
			b, _ := os.ReadFile(filepath.Join(d, "eval.odys.test.pem"))
			_ = os.WriteFile(real, b, 0o644)
			_ = os.Remove(filepath.Join(d, "eval.odys.test.pem"))
			_ = os.Symlink(real, filepath.Join(d, "eval.odys.test.pem"))
		}, "is a symbolic link"},
		"symlinked ca.pem": {func(d string) {
			real := filepath.Join(filepath.Dir(d), "elsewhere-ca.pem")
			b, _ := os.ReadFile(filepath.Join(d, CAFile))
			_ = os.WriteFile(real, b, 0o644)
			_ = os.Remove(filepath.Join(d, CAFile))
			_ = os.Symlink(real, filepath.Join(d, CAFile))
		}, "is a symbolic link"},
		"hard-linked key": {func(d string) {
			_ = os.Link(filepath.Join(d, "eval.odys.test-key.pem"), filepath.Join(filepath.Dir(d), "second-link"))
		}, "exactly one link"},
		"key is a fifo": {func(d string) {
			_ = os.Remove(filepath.Join(d, "eval.odys.test-key.pem"))
			_ = syscall.Mkfifo(filepath.Join(d, "eval.odys.test-key.pem"), 0o600)
		}, "not a regular file"},
		"authority as leaf": {func(d string) {
			b, _ := os.ReadFile(filepath.Join(d, CAFile))
			_ = os.WriteFile(filepath.Join(d, "eval.odys.test.pem"), b, 0o644)
		}, "private key does not match"},
	}
	for name, tc := range cases {
		d := fresh()
		tc.edit(d)
		_, err := LoadCertificates(d, hosts, now)
		if !errors.Is(err, ErrCertificate) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want ErrCertificate mentioning %q", name, err, tc.want)
		}
	}
	// the authority and its leaves share one validity; outside it the authority is refused first
	d := fresh()
	if _, err := LoadCertificates(d, hosts, now.Add(DefaultValidity+time.Hour)); !errors.Is(err, ErrCertificate) || !strings.Contains(err.Error(), "outside its validity") {
		t.Errorf("expired: %v", err)
	}
	if _, err := LoadCertificates(d, hosts, now.Add(-time.Hour)); !errors.Is(err, ErrCertificate) || !strings.Contains(err.Error(), "outside its validity") {
		t.Errorf("not yet valid: %v", err)
	}
	// a leaf expired while its authority is valid (another authority's longer-lived certificate standing as ca.pem
	// cannot happen: the leaf would not chain), so the leaf rule is exercised through checkLeaf directly
	i := issue(t, IssueOptions{})
	if err := checkLeaf(i.Leaves[0].Cert.Leaf, hosts[0], now.Add(DefaultValidity+time.Hour)); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("checkLeaf expired: %v", err)
	}
	if err := checkLeaf(i.Leaves[0].Cert.Leaf, hosts[0], now.Add(-time.Hour)); err == nil || !strings.Contains(err.Error(), "not valid before") {
		t.Errorf("checkLeaf not yet valid: %v", err)
	}
	if _, err := LoadCertificates(d, []string{"eval.odys.test"}, now); !errors.Is(err, ErrCertificate) || !strings.Contains(err.Error(), "which no route uses") {
		t.Errorf("fewer routes than files: %v", err)
	}
	if _, err := LoadCertificates(d, []string{"eval.odys.example"}, now); !errors.Is(err, ErrCertificate) {
		t.Errorf("bad host: %v", err)
	}
}
