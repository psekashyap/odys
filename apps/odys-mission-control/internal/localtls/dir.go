package localtls

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Refusals of PrepareDir.
var (
	ErrDir          = errors.New("localtls: certificate directory refused")
	ErrDirInsideGit = fmt.Errorf("%w: inside a git checkout", ErrDir)
)

// CAFile is the authority certificate's file name inside a certificate
// directory; a host's files are <host>.pem and <host>-key.pem.
const CAFile = "ca.pem"

// PrepareDir makes dir fit to hold disposable certificates: an absolute,
// clean path outside any git checkout, either absent (its parent must
// exist; it is then created 0700) or an empty directory owned by this
// process with mode 0700 exactly. A symlink, a file, a non-empty or shared
// directory is refused, never adopted or repaired.
func PrepareDir(dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" {
		return fmt.Errorf("%w: %q is not a clean absolute path", ErrDir, dir)
	}
	if insideGit(dir) {
		return fmt.Errorf("%w: %q", ErrDirInsideGit, dir)
	}
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		pfi, perr := os.Lstat(filepath.Dir(dir))
		if perr != nil || !pfi.IsDir() {
			return fmt.Errorf("%w: parent of %q is not a directory", ErrDir, dir)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			return fmt.Errorf("%w: %v", ErrDir, err)
		}

		return os.Chmod(dir, 0o700) // umask-proof
	case err != nil:
		return fmt.Errorf("%w: %v", ErrDir, err)
	case fi.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("%w: %q is a symlink", ErrDir, dir)
	case !fi.IsDir():
		return fmt.Errorf("%w: %q is not a directory", ErrDir, dir)
	case fi.Mode().Perm() != 0o700:
		return fmt.Errorf("%w: %q has mode %04o, want 0700", ErrDir, dir, fi.Mode().Perm())
	}
	if err := ownedByCaller(fi); err != nil {
		return fmt.Errorf("%w: %q: %v", ErrDir, dir, err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrDir, err)
	}
	if len(ents) != 0 {
		return fmt.Errorf("%w: %q is not empty", ErrDir, dir)
	}

	return nil
}

// insideGit reports whether p's nearest existing ancestor (resolved
// physically) lies inside a git checkout.
func insideGit(p string) bool {
	d := p
	for {
		if _, err := os.Lstat(d); err == nil {
			break
		}
		if parent := filepath.Dir(d); parent != d {
			d = parent
			continue
		}

		return true // nothing of the path exists
	}
	real, err := filepath.EvalSymlinks(d)
	if err != nil {
		return true
	}
	for d := real; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return true
		}
		if filepath.Dir(d) == d {
			return false
		}
	}
}

// Write puts the authority certificate and every leaf into dir (prepared
// by PrepareDir): ca.pem and <host>.pem 0644, <host>-key.pem 0600, each
// created exclusively. There is no authority key to write.
func (i *Issued) Write(dir string) error {
	if err := PrepareDir(dir); err != nil {
		return err
	}
	if err := create(filepath.Join(dir, CAFile), i.CAPEM, 0o644); err != nil {
		return err
	}
	for _, l := range i.Leaves {
		if err := create(filepath.Join(dir, l.Host+".pem"), l.CertPEM, 0o644); err != nil {
			return err
		}
		if err := create(filepath.Join(dir, l.Host+"-key.pem"), l.KeyPEM, 0o600); err != nil {
			return err
		}
	}

	return nil
}

func create(path string, b []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrDir, err)
	}
	if _, err := f.Write(b); err != nil {
		f.Close()

		return err
	}
	if err := f.Chmod(mode); err != nil { // umask-proof
		f.Close()

		return err
	}

	return f.Close()
}

// ErrCertificate is the refusal class of LoadCertificates.
var ErrCertificate = errors.New("localtls: certificate refused")

// LoadCertificates reads the authority (ca.pem) and one leaf per host from
// dir. The authority must be a disposable test authority in shape (name,
// CA constraints, key usage, the .test name constraint, P-256, in
// validity, self-signed). Each leaf must chain cryptographically to that
// exact authority for its hostname with serverAuth usage, name exactly its
// host, be in validity at now, not be an authority itself, and match a
// private key file with mode 0600 or 0400; a directory holding files for
// other hosts is refused (one directory serves exactly its routes). An
// issuer name that merely resembles the authority proves nothing: only the
// signature chain to ca.pem does.
//
// Custody at serve time (F-5): dir itself must be a real directory (not a
// symlink) with mode 0700 owned by this process, and every file is opened
// without following a symbolic link and checked on the open descriptor to
// be a regular file with a single hard link, so nothing outside the
// directory can be substituted for the material it holds.
func LoadCertificates(dir string, hosts []string, now time.Time) (map[string]tls.Certificate, error) {
	if err := checkDir(dir); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCertificate, err)
	}
	ca, err := loadAuthority(filepath.Join(dir, CAFile), now)
	if err != nil {
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	want := map[string]bool{CAFile: true}
	out := map[string]tls.Certificate{}
	for _, h := range hosts {
		if err := CheckHost(h); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCertificate, err)
		}
		cp, kp := filepath.Join(dir, h+".pem"), filepath.Join(dir, h+"-key.pem")
		want[h+".pem"], want[h+"-key.pem"] = true, true
		keyPEM, kfi, err := readRegular(kp)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCertificate, err)
		}
		if kfi.Mode().Perm() != 0o600 && kfi.Mode().Perm() != 0o400 {
			return nil, fmt.Errorf("%w: %s must be a regular file with mode 0600 or 0400 (is %04o)", ErrCertificate, kp, kfi.Mode().Perm())
		}
		certPEM, _, err := readRegular(cp)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrCertificate, err)
		}
		cert, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrCertificate, h, err)
		}
		leaf, err := x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrCertificate, h, err)
		}
		cert.Leaf = leaf
		if err := checkLeaf(leaf, h, now); err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrCertificate, cp, err)
		}
		if !bytes.Equal(leaf.RawIssuer, ca.RawSubject) {
			return nil, fmt.Errorf("%w: %s: issuer is not the authority in %s", ErrCertificate, cp, CAFile)
		}
		chains, err := leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: h, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
		if err != nil || len(chains) == 0 {
			return nil, fmt.Errorf("%w: %s: does not chain to the authority in %s: %v", ErrCertificate, cp, CAFile, err)
		}
		out[h] = cert
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCertificate, err)
	}
	for _, e := range ents {
		if !want[e.Name()] {
			return nil, fmt.Errorf("%w: %s holds %q, which no route uses", ErrCertificate, dir, e.Name())
		}
	}

	return out, nil
}

// maxPEMBytes bounds every file LoadCertificates reads.
const maxPEMBytes = 64 << 10

// checkDir is the serve-time custody of the certificate directory: a clean
// absolute path to a real directory (no symlink) with mode 0700 owned by
// this process. Nothing is repaired.
func checkDir(dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return fmt.Errorf("certificate directory %q is not a clean absolute path", dir)
	}
	fi, err := os.Lstat(dir)
	switch {
	case err != nil:
		return fmt.Errorf("certificate directory: %v", err)
	case fi.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("certificate directory %q is a symlink", dir)
	case !fi.IsDir():
		return fmt.Errorf("certificate directory %q is not a directory", dir)
	case fi.Mode().Perm() != 0o700:
		return fmt.Errorf("certificate directory %q has mode %04o, want 0700", dir, fi.Mode().Perm())
	}
	if err := ownedByCaller(fi); err != nil {
		return fmt.Errorf("certificate directory %q: %v", dir, err)
	}

	return nil
}

// readRegular reads a file opened without following a symbolic link,
// requiring on the open descriptor a regular file with exactly one hard
// link and at most maxPEMBytes; the bytes returned are the bytes checked.
func readRegular(path string) ([]byte, os.FileInfo, error) {
	f, err := openNoFollow(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s is not a regular file", path)
	}
	if n, ok := linkCount(fi); !ok || n != 1 {
		return nil, nil, fmt.Errorf("%s must have exactly one link (has %d)", path, n)
	}
	if fi.Size() > maxPEMBytes {
		return nil, nil, fmt.Errorf("%s is larger than %d bytes", path, maxPEMBytes)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxPEMBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(b)) != fi.Size() {
		return nil, nil, fmt.Errorf("%s changed while being read", path)
	}

	return b, fi, nil
}

// loadAuthority reads ca.pem (exactly one certificate) and requires the
// shape Issue gives a disposable test authority.
func loadAuthority(path string, now time.Time) (*x509.Certificate, error) {
	raw, _, err := readRegular(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCertificate, err)
	}
	blk, rest := pem.Decode(raw)
	if blk == nil || blk.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("%w: %s must hold exactly one CERTIFICATE block", ErrCertificate, path)
	}
	ca, err := x509.ParseCertificate(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrCertificate, path, err)
	}
	if err := checkAuthority(ca, now); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrCertificate, path, err)
	}

	return ca, nil
}

// checkAuthority is what the authority certificate must satisfy.
func checkAuthority(ca *x509.Certificate, now time.Time) error {
	pub, isECDSA := ca.PublicKey.(*ecdsa.PublicKey)
	switch {
	case ca.Subject.CommonName != CACommonName:
		return fmt.Errorf("named %q, not a disposable test authority", ca.Subject.CommonName)
	case !ca.IsCA || !ca.BasicConstraintsValid || ca.MaxPathLen != 0 || !ca.MaxPathLenZero:
		return errors.New("not a path-length-0 authority")
	case ca.KeyUsage&x509.KeyUsageCertSign == 0:
		return errors.New("cannot sign certificates")
	case !ca.PermittedDNSDomainsCritical || len(ca.PermittedDNSDomains) != 1 || ca.PermittedDNSDomains[0] != Suffix ||
		len(ca.ExcludedDNSDomains) != 0 || len(ca.PermittedIPRanges) != 0 || len(ca.PermittedEmailAddresses) != 0 || len(ca.PermittedURIDomains) != 0:
		return errors.New("not constrained to " + Suffix)
	case !isECDSA || pub.Curve != elliptic.P256():
		return errors.New("not a P-256 key")
	case now.Before(ca.NotBefore) || !now.Before(ca.NotAfter):
		return errors.New("outside its validity")
	case ca.NotAfter.Sub(ca.NotBefore) > MaxValidity+backdate:
		return errors.New("valid for longer than a disposable authority may be")
	case ca.CheckSignatureFrom(ca) != nil:
		return errors.New("not self-signed")
	}

	return nil
}

// checkLeaf is what every served leaf must satisfy.
func checkLeaf(leaf *x509.Certificate, host string, now time.Time) error {
	switch {
	case leaf.IsCA:
		return errors.New("is an authority certificate")
	case len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != host || len(leaf.IPAddresses) != 0 || len(leaf.EmailAddresses) != 0 || len(leaf.URIs) != 0:
		return fmt.Errorf("names %v, want exactly %q", append(append([]string{}, leaf.DNSNames...), fmt.Sprint(leaf.IPAddresses, leaf.EmailAddresses, leaf.URIs)), host)
	case leaf.Issuer.CommonName != CACommonName:
		return fmt.Errorf("issued by %q, not a disposable test authority", leaf.Issuer.CommonName)
	case now.Before(leaf.NotBefore):
		return fmt.Errorf("not valid before %s", leaf.NotBefore.UTC().Format(time.RFC3339))
	case !now.Before(leaf.NotAfter):
		return fmt.Errorf("expired at %s", leaf.NotAfter.UTC().Format(time.RFC3339))
	case leaf.NotAfter.Sub(leaf.NotBefore) > MaxValidity+backdate:
		return fmt.Errorf("valid for %v, longer than %v", leaf.NotAfter.Sub(leaf.NotBefore), MaxValidity)
	case !strings.HasSuffix(host, Suffix):
		return errors.New("not under " + Suffix)
	}

	return nil
}
