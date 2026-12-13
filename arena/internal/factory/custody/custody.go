// Package custody implements the per-slot evidence seal, its
// re-verification and the off-VM upload read-back contract:
//
//	C01 SLOT_SEAL_REVERIFY_FAILED (PAUSE) re-verify of the per-slot SHA256 seal failed
//	                                      (manifest pin mismatch, missing, extra,
//	                                      changed or refused file)
//	C02 OFFVM_READBACK_FAILED     (PAUSE) an upload or its independent read-back failed
//	                                      or did not reproduce the sealed hash
//
// No live Uploader is implemented here or has been executed anywhere
// (LiveUploaderStatus = NOT_EXECUTED). The independent off-VM destination,
// its credentials and its reader principal require human approval and an
// independent infrastructure owner.
//
// What these checks prove and do not prove: SealSlot/Reverify detect drift
// between two reads by honest code (bit rot, a partial write, an accidental
// edit, a stray file, a symlink planted by a buggy tool). They run as the
// operator UID, which on this host is root-equivalent; a same-UID or root
// actor can rewrite the evidence, the SHA256SUMS file and the ledger pin
// together. They are not a custody boundary. Only an off-VM write-once copy
// read back by a principal the operator does not control turns the seal into
// evidence that survives this host.
package custody

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"
)

// Reserved rule IDs (DAY9-INTERFACE-CONTRACT §2).
const (
	RuleNone           = ""
	RuleSealReverify   = "C01"
	RuleReadbackFailed = "C02"
)

// ManifestName is the seal file at the root of a sealed directory.
const ManifestName = "SHA256SUMS"

// LiveUploaderStatus records that no live uploader exists or ran.
const LiveUploaderStatus = "NOT_EXECUTED"

// Entry is one sealed file.
type Entry struct {
	Path   string // slash-separated, relative to the sealed dir
	SHA256 string
	Size   int64
}

// Manifest is a parsed SHA256SUMS.
type Manifest struct {
	Entries []Entry
}

// SealPinPath is the external seal pin of a stage directory (the
// validator's --seal-file): a sibling file, never inside the stage.
func SealPinPath(dir string) string { return dir + ".SEAL.sha256" }

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

// validRel refuses names sha256sum would escape or that could escape the
// root: empty or dot components, backslashes, control characters, invalid
// UTF-8.
func validRel(rel string) error {
	if rel == "" || strings.HasPrefix(rel, "/") || !utf8.ValidString(rel) {
		return fmt.Errorf("path %q is empty, absolute or not UTF-8", rel)
	}
	for _, r := range rel {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return fmt.Errorf("path %q contains a control character or backslash", rel)
		}
	}
	for _, c := range strings.Split(rel, "/") {
		if c == "" || c == "." || c == ".." {
			return fmt.Errorf("path %q has an empty, '.' or '..' component", rel)
		}
	}

	return nil
}

// Encode renders the canonical SHA256SUMS: "<64 hex>  <path>\n", sorted by
// path bytewise, unique paths, sha256sum -c compatible.
func (m Manifest) Encode() ([]byte, error) {
	es := append([]Entry(nil), m.Entries...)
	sort.Slice(es, func(i, j int) bool { return es[i].Path < es[j].Path })
	var b bytes.Buffer
	for i, e := range es {
		if err := validRel(e.Path); err != nil {
			return nil, err
		}
		if i > 0 && es[i-1].Path == e.Path {
			return nil, fmt.Errorf("duplicate path %q", e.Path)
		}
		if len(e.SHA256) != 64 || strings.ToLower(e.SHA256) != e.SHA256 {
			return nil, fmt.Errorf("bad digest for %q", e.Path)
		}
		if _, err := hex.DecodeString(e.SHA256); err != nil {
			return nil, fmt.Errorf("bad digest for %q", e.Path)
		}
		fmt.Fprintf(&b, "%s  %s\n", e.SHA256, e.Path)
	}

	return b.Bytes(), nil
}

// ParseManifest parses SHA256SUMS strictly: it must re-encode to exactly
// the same bytes (canonical order, no blank lines, no escapes, trailing
// newline). Sizes are not in the format and are left 0.
func ParseManifest(raw []byte) (Manifest, error) {
	var m Manifest
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		return m, errors.New("manifest is empty or lacks a trailing newline")
	}
	for i, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if len(line) < 67 || line[64:66] != "  " {
			return m, fmt.Errorf("manifest line %d is not '<sha256>  <path>'", i+1)
		}
		m.Entries = append(m.Entries, Entry{SHA256: line[:64], Path: line[66:]})
	}
	again, err := m.Encode()
	if err != nil {
		return m, err
	}
	if !bytes.Equal(again, raw) {
		return m, errors.New("manifest is not canonical (order, case or format)")
	}

	return m, nil
}

// checkRoot requires an absolute, clean, symlink-free path to a real
// directory. This is a pathname check at one instant, not a custody
// guarantee (another writer can swap an ancestor afterwards).
func checkRoot(dir string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return fmt.Errorf("dir %q must be absolute and clean", dir)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if real != dir {
		return fmt.Errorf("dir %q resolves through a symlink to %q", dir, real)
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%q is not a directory", dir)
	}

	return nil
}

// hashFile opens path without following symlinks and without blocking on a
// FIFO, requires a regular file with exactly one link whose identity matches
// the walk's lstat, and checks that size/mtime/ctime did not change while
// hashing.
func hashFile(path string, want fs.FileInfo) (string, int64, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", 0, fmt.Errorf("open %s: %w", path, err)
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	var before, after syscall.Stat_t
	if err := syscall.Fstat(fd, &before); err != nil {
		return "", 0, err
	}
	if before.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return "", 0, fmt.Errorf("%s is not a regular file", path)
	}
	if before.Nlink != 1 {
		return "", 0, fmt.Errorf("%s has %d hard links (an alias could change it after the seal)", path, before.Nlink)
	}
	if ws, ok := want.Sys().(*syscall.Stat_t); !ok || ws.Dev != before.Dev || ws.Ino != before.Ino {
		return "", 0, fmt.Errorf("%s changed identity between walk and open", path)
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	if err := syscall.Fstat(fd, &after); err != nil {
		return "", 0, err
	}
	if n != before.Size || after.Size != before.Size || after.Mtim != before.Mtim || after.Ctim != before.Ctim {
		return "", 0, fmt.Errorf("%s changed while it was hashed", path)
	}

	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// scan walks dir and hashes every regular file except the root manifest.
// It returns the entries and a list of refusals (symlinks, special files,
// hard links, bad names, empty directories). It never follows a symlink.
func scan(dir string) ([]Entry, []string, error) {
	var entries []Entry
	var refused []string
	nonEmpty := map[string]bool{}
	var dirs []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(dir, path)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if verr := validRel(rel); verr != nil {
			refused = append(refused, verr.Error())
			if d.IsDir() {
				return fs.SkipDir
			}

			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			refused = append(refused, "symlink: "+rel)
		case info.IsDir():
			dirs = append(dirs, rel)
		case !info.Mode().IsRegular():
			refused = append(refused, fmt.Sprintf("special file (%s): %s", info.Mode().Type(), rel))
		case rel == ManifestName:
			// the seal itself
		default:
			sum, n, herr := hashFile(path, info)
			if herr != nil {
				refused = append(refused, herr.Error())

				return nil
			}
			entries = append(entries, Entry{Path: rel, SHA256: sum, Size: n})
			for p := filepath.Dir(rel); p != "."; p = filepath.Dir(p) {
				nonEmpty[filepath.ToSlash(p)] = true
			}
		}

		return nil
	})
	for _, d := range dirs {
		if !nonEmpty[d] {
			refused = append(refused, "empty directory (not representable in SHA256SUMS): "+d)
		}
	}
	sort.Strings(refused)

	return entries, refused, err
}

// SealSlot seals dir: it hashes every regular file under it, refuses
// symlinks, special files, hard-linked files, unsafe names and empty
// directories, writes the canonical SHA256SUMS at dir's root write-once
// (O_EXCL, 0444, fsync) and returns its bytes and sha256. An existing
// SHA256SUMS (a second seal) or an empty tree is refused. The returned
// sha256 is the pin the production controller ledgers and later passes to Reverify.
func SealSlot(dir string) ([]byte, string, error) {
	if err := checkRoot(dir); err != nil {
		return nil, "", err
	}
	if _, err := os.Lstat(filepath.Join(dir, ManifestName)); err == nil {
		return nil, "", fmt.Errorf("%s already sealed (write-once)", dir)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, "", err
	}
	entries, refused, err := scan(dir)
	if err != nil {
		return nil, "", err
	}
	if len(refused) > 0 {
		return nil, "", fmt.Errorf("seal refused: %s", strings.Join(refused, "; "))
	}
	if len(entries) == 0 {
		return nil, "", fmt.Errorf("%s holds no files: nothing to seal", dir)
	}
	raw, err := Manifest{Entries: entries}.Encode()
	if err != nil {
		return nil, "", err
	}
	path := filepath.Join(dir, ManifestName)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o444)
	if err != nil {
		return nil, "", err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()

		return nil, "", err
	}
	if err := f.Sync(); err != nil {
		f.Close()

		return nil, "", err
	}
	if err := f.Close(); err != nil {
		return nil, "", err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}

	return raw, sha256Hex(raw), nil
}

// Verdict is a re-verify result.
type Verdict struct {
	RuleID     string   `json:"rule_id"`
	Missing    []string `json:"missing,omitempty"`
	Extra      []string `json:"extra,omitempty"`
	Mismatched []string `json:"mismatched,omitempty"`
	Refused    []string `json:"refused,omitempty"`
	Reasons    []string `json:"reasons,omitempty"`
}

// OK reports a clean re-verify.
func (v Verdict) OK() bool { return v.RuleID == RuleNone }

func c01(format string, args ...any) Verdict {
	return Verdict{RuleID: RuleSealReverify, Reasons: []string{fmt.Sprintf(format, args...)}}
}

// readManifest reads dir/SHA256SUMS without following a symlink.
func readManifest(dir string) ([]byte, error) {
	path := filepath.Join(dir, ManifestName)
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()

	return io.ReadAll(io.LimitReader(f, 256<<20))
}

// Reverify re-reads dir and compares it with the sealed manifest whose
// sha256 the caller pinned (from its ledger): C01 when the manifest is
// absent, unreadable, non-canonical or not the pin, when a sealed file is
// missing or changed, when an unsealed file or directory appears, or when a
// symlink or special file is present. It writes nothing.
func Reverify(dir, manifestSHA256 string) Verdict {
	if len(manifestSHA256) != 64 {
		return c01("manifest pin %q is not a sha256", manifestSHA256)
	}
	if err := checkRoot(dir); err != nil {
		return c01("%v", err)
	}
	raw, err := readManifest(dir)
	if err != nil {
		return c01("manifest unreadable: %v", err)
	}
	if got := sha256Hex(raw); got != manifestSHA256 {
		return c01("manifest sha256 %s is not the pinned %s", got, manifestSHA256)
	}
	m, err := ParseManifest(raw)
	if err != nil {
		return c01("manifest: %v", err)
	}
	entries, refused, err := scan(dir)
	if err != nil {
		return c01("walk: %v", err)
	}
	var v Verdict
	v.Refused = refused
	want := map[string]string{}
	for _, e := range m.Entries {
		want[e.Path] = e.SHA256
	}
	got := map[string]string{}
	for _, e := range entries {
		got[e.Path] = e.SHA256
		w, ok := want[e.Path]
		switch {
		case !ok:
			v.Extra = append(v.Extra, e.Path)
		case w != e.SHA256:
			v.Mismatched = append(v.Mismatched, e.Path)
		}
	}
	for _, e := range m.Entries {
		if _, ok := got[e.Path]; !ok {
			v.Missing = append(v.Missing, e.Path)
		}
	}
	sort.Strings(v.Extra)
	sort.Strings(v.Missing)
	sort.Strings(v.Mismatched)
	if len(v.Missing)+len(v.Extra)+len(v.Mismatched)+len(v.Refused) > 0 {
		v.RuleID = RuleSealReverify
		v.Reasons = append(v.Reasons, fmt.Sprintf("re-verify failed: %d missing, %d extra, %d changed, %d refused",
			len(v.Missing), len(v.Extra), len(v.Mismatched), len(v.Refused)))
	}

	return v
}
