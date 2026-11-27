// Package bundle reads an ODYS Evidence Bundle: a directory with two
// physically separate partitions, brain/ and evaluator/, each sealed by its
// own SHA256SUMS, and a root BUNDLE.json binding the two seals.
//
//	<bundle>/BUNDLE.json                 odys.bundle.v1 (no truth)
//	<bundle>/brain/SHA256SUMS            seal of the Brain partition
//	<bundle>/brain/BRAIN-MANIFEST.json   odys.brain.manifest.v1 (episode ids only)
//	<bundle>/brain/episodes/<ep>/...      odys.brain.episode.v2 (chunked, brainplane/chunked.go)
//	<bundle>/evaluator/SHA256SUMS        seal of the evaluator partition
//	<bundle>/evaluator/...               evaluator-class records
//
// Every partition is opened through os.Root, so no read can leave it, and is
// verified completely (every file listed, every listed file present and
// matching) before a single byte is served.
package bundle

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/resource"
)

// Schema ids.
const (
	BundleSchema        = "odys.bundle.v1"
	BrainManifestSchema = "odys.brain.manifest.v1"
)

// Kinds of bundle.
const (
	KindSyntheticTest = "SYNTHETIC_TEST"
	KindSealedExport  = "SEALED_EXPORT"
)

// Partition names.
const (
	PartitionBrain     = "brain"
	PartitionEvaluator = "evaluator"
)

// MaxFileBytes bounds any single file read from a partition.
const MaxFileBytes = 256 << 20

var (
	// ErrInvalid reports a bundle that fails verification.
	ErrInvalid = errors.New("bundle: invalid")
	// ErrSynthetic reports a synthetic bundle opened without explicit consent.
	ErrSynthetic = errors.New("bundle: synthetic bundle requires --allow-synthetic")

	sumsLine    = regexp.MustCompile(`^([0-9a-f]{64})  ([A-Za-z0-9._/-]{1,240})$`)
	safeRelPath = regexp.MustCompile(`^[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)*$`)
)

// Descriptor is BUNDLE.json. It carries the partition seals, never content.
type Descriptor struct {
	Schema     string           `json:"schema"`
	BundleKind string           `json:"bundle_kind"`
	Synthetic  bool             `json:"synthetic"`
	CreatedBy  string           `json:"created_by"`
	Partitions PartitionDigests `json:"partitions"`
}

// PartitionDigests are sha256(<partition>/SHA256SUMS).
type PartitionDigests struct {
	Brain     string `json:"brain"`
	Evaluator string `json:"evaluator"`
}

// BrainManifest is brain/BRAIN-MANIFEST.json: the sorted episode ids and
// nothing that groups, orders or sizes them by case.
type BrainManifest struct {
	Schema    string   `json:"schema"`
	Synthetic bool     `json:"synthetic"`
	Episodes  []string `json:"episodes"`
	// ExportKind and ODYS are set by a FACTORY_V2_EPISODE export (Phase H)
	// and absent from Day 9 bundles: the partition then also holds the
	// episode's verified ODYS records under odys/.
	ExportKind string     `json:"export_kind,omitempty"`
	ODYS       *BrainODYS `json:"odys,omitempty"`
	// Episode5s names the listed episode that is the dual-cadence BRAIN_5S
	// projection of the same Factory episode (FACTORY_V2_EPISODE only; the
	// other listed episode is its 72427b7 15 s projection). Absent from
	// every single-cadence bundle, whose bytes are unchanged.
	Episode5s string `json:"episode_5s,omitempty"`
}

// ExportKindFactoryEpisode marks a bundle of one sealed Factory V2 episode.
const ExportKindFactoryEpisode = "FACTORY_V2_EPISODE"

// BrainODYS lists the ODYS members of a FACTORY_V2_EPISODE Brain
// partition, by partition-relative path: the replay index the exporter
// wrote, the BrainView it names (byte-identical to the archive's one BRAIN
// member), and the odysrec-verified records and governance verdicts.
type BrainODYS struct {
	Index string `json:"index"`
	View  string `json:"view"`
	// View5s is the dual-cadence BRAIN_5S view when the pack exports both
	// views (odys/<ep>.brainview-5s.json; absent otherwise)
	View5s     string   `json:"view_5s,omitempty"`
	Records    []string `json:"records"`
	Governance []string `json:"governance"`
}

// Partition is one verified, read-only, os.Root-confined partition.
type Partition struct {
	Name string
	root *os.Root
	// dir is the partition directory itself, the descriptor every sealed
	// file is opened relative to (see openSealed).
	dir     *os.File
	sums    map[string]string
	sizes   map[string]int64 // byte size of each sealed file when its seal was verified
	SumsSHA string
	// decoded accounts the estimated decode memory of every file read
	decoded resource.Account
}

// ReadDescriptor reads and validates <dir>/BUNDLE.json and returns it with
// the bundle id (sha256 of its exact bytes).
func ReadDescriptor(dir string) (Descriptor, string, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return Descriptor{}, "", fmt.Errorf("%w: open bundle root: %v", ErrInvalid, err)
	}
	defer r.Close()
	d, id, _, err := ReadDescriptorAt(r)

	return d, id, err
}

// ReadDescriptorAt reads BUNDLE.json once through an open bundle root and
// returns the parsed descriptor, the bundle id and the exact bytes both
// were derived from, so a caller can bind those same bytes elsewhere.
func ReadDescriptorAt(r *os.Root) (Descriptor, string, []byte, error) {
	raw, err := readAll(r, "BUNDLE.json", new(resource.Account))
	if err != nil {
		return Descriptor{}, "", nil, err
	}
	d, id, err := ParseDescriptor(raw)
	if err != nil {
		return Descriptor{}, "", nil, err
	}

	return d, id, raw, nil
}

// ParseDescriptor validates the exact bytes of a BUNDLE.json and returns
// the descriptor with the bundle id (sha256 of those bytes).
func ParseDescriptor(raw []byte) (Descriptor, string, error) {
	if err := exactKeys(raw, descriptorKeys); err != nil {
		return Descriptor{}, "", fmt.Errorf("%w: BUNDLE.json keys: %v", ErrInvalid, err)
	}
	var d Descriptor
	if err := strictJSON(raw, &d); err != nil {
		return Descriptor{}, "", err
	}
	if d.Schema != BundleSchema || (d.BundleKind != KindSyntheticTest && d.BundleKind != KindSealedExport) ||
		d.Synthetic != (d.BundleKind == KindSyntheticTest) || !isSHA(d.Partitions.Brain) || !isSHA(d.Partitions.Evaluator) {
		return Descriptor{}, "", fmt.Errorf("%w: BUNDLE.json fields", ErrInvalid)
	}

	return d, sha256Hex(raw), nil
}

// OpenPartition opens <dir>/<name> through os.Root and verifies its seal
// against the descriptor. Nothing outside the partition is reachable.
func OpenPartition(dir, name string, d Descriptor) (*Partition, error) {
	if _, ok := partitionSeal(d, name); !ok {
		return nil, fmt.Errorf("%w: unknown partition %q", ErrInvalid, name)
	}
	r, err := os.OpenRoot(path.Join(dir, name))
	if err != nil {
		return nil, fmt.Errorf("%w: open partition %s: %v", ErrInvalid, name, err)
	}

	return openPartition(r, name, d)
}

// OpenPartitionAt opens <name> relative to an already open bundle root, so
// the partition comes from the same directory as the descriptor read
// through that root, whatever happens to the bundle path meanwhile.
func OpenPartitionAt(bundleRoot *os.Root, name string, d Descriptor) (*Partition, error) {
	if _, ok := partitionSeal(d, name); !ok {
		return nil, fmt.Errorf("%w: unknown partition %q", ErrInvalid, name)
	}
	r, err := bundleRoot.OpenRoot(name)
	if err != nil {
		return nil, fmt.Errorf("%w: open partition %s: %v", ErrInvalid, name, err)
	}

	return openPartition(r, name, d)
}

func partitionSeal(d Descriptor, name string) (string, bool) {
	want := map[string]string{PartitionBrain: d.Partitions.Brain, PartitionEvaluator: d.Partitions.Evaluator}[name]

	return want, want != ""
}

func openPartition(r *os.Root, name string, d Descriptor) (*Partition, error) {
	want, _ := partitionSeal(d, name)
	dir, err := r.Open(".")
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("%w: open partition %s: %v", ErrInvalid, name, err)
	}
	p := &Partition{Name: name, root: r, dir: dir}
	if err := p.verify(want); err != nil {
		p.Close()
		return nil, err
	}

	return p, nil
}

// Close releases the partition root and directory.
func (p *Partition) Close() error { return errors.Join(p.dir.Close(), p.root.Close()) }

func (p *Partition) verify(wantSumsSHA string) error {
	raw, err := readAll(p.root, "SHA256SUMS", new(resource.Account))
	if err != nil {
		return err
	}
	if got := sha256Hex(raw); got != wantSumsSHA {
		return fmt.Errorf("%w: %s/SHA256SUMS digest %s does not match BUNDLE.json", ErrInvalid, p.Name, got)
	}
	p.SumsSHA = wantSumsSHA
	p.sums = map[string]string{}
	p.sizes = map[string]int64{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		m := sumsLine.FindStringSubmatch(sc.Text())
		if m == nil || !safeRelPath.MatchString(m[2]) || m[2] == "SHA256SUMS" {
			return fmt.Errorf("%w: %s/SHA256SUMS line", ErrInvalid, p.Name)
		}
		if _, dup := p.sums[m[2]]; dup {
			return fmt.Errorf("%w: %s/SHA256SUMS duplicate", ErrInvalid, p.Name)
		}
		p.sums[m[2]] = m[1]
	}
	if len(p.sums) == 0 {
		return fmt.Errorf("%w: %s/SHA256SUMS empty", ErrInvalid, p.Name)
	}
	seen := map[string]bool{}
	err = fs.WalkDir(p.root.FS(), ".", func(rel string, de fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if de.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s/%s is a symlink", ErrInvalid, p.Name, rel)
		}
		if de.IsDir() || rel == "SHA256SUMS" {
			return nil
		}
		if !de.Type().IsRegular() {
			return fmt.Errorf("%w: %s/%s is not a regular file", ErrInvalid, p.Name, rel)
		}
		want, ok := p.sums[rel]
		if !ok {
			return fmt.Errorf("%w: %s/%s is not sealed", ErrInvalid, p.Name, rel)
		}
		// hashing streams: verifying a seal allocates nothing per file
		got, size, err := streamSHA(p.root, rel)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("%w: %s/%s does not match its seal", ErrInvalid, p.Name, rel)
		}
		seen[rel] = true
		p.sizes[rel] = size

		return nil
	})
	if err != nil {
		if errors.Is(err, ErrInvalid) {
			return err
		}

		return fmt.Errorf("%w: walk %s: %w", ErrInvalid, p.Name, err)
	}
	for rel := range p.sums {
		if !seen[rel] {
			return fmt.Errorf("%w: %s/%s is sealed but missing", ErrInvalid, p.Name, rel)
		}
	}

	return nil
}

// Read returns a sealed file of the partition. Unsealed names are refused
// even if present, so a partition can only ever serve what it sealed. The
// decode memory of a file read here is charged to the partition's own
// account (the caller keeps it decoded).
func (p *Partition) Read(rel string) ([]byte, string, error) {
	want, ok := p.sums[rel]
	if !ok {
		return nil, "", fs.ErrNotExist
	}
	b, err := p.readSealed(rel, MaxFileBytes, func(size int64) error { return p.decoded.Reserve(rel, size) },
		func(size int64) { p.decoded.Release(size * resource.Amplification) })
	if err != nil {
		return nil, "", err
	}

	return b, want, nil
}

// ReadBounded returns a sealed file of at most limit bytes without charging
// the partition's own account: reserve is called with the file size before
// any byte is read, so the caller accounts (and later releases) what it
// keeps decoded. A reservation the caller granted is returned to it,
// through release, if the read then fails, so a failed read never leaves
// memory charged.
//
// Every failure but a refused reservation is an integrity failure
// (ErrInvalid): the name was sealed and verified when the partition was
// opened, so a file that is missing, not a regular file with one link, of
// another size, unreadable or of other content has changed since. A
// refused reservation leaves the file as it was: that is the caller's
// resource limit, never tampering.
func (p *Partition) ReadBounded(rel string, limit int64, reserve func(size int64) error, release func(size int64)) ([]byte, error) {
	if _, ok := p.sums[rel]; !ok {
		return nil, fs.ErrNotExist
	}

	return p.readSealed(rel, limit, reserve, release)
}

// readSealed is Read and ReadBounded: the sealed file rel of at most limit
// bytes, acquired by openSealed, its size checked against the size sealed
// at open, reserved with reserve, read from the checked descriptor and
// hashed against its seal. release, when set, undoes a granted reservation
// on a later failure.
func (p *Partition) readSealed(rel string, limit int64, reserve func(size int64) error, release func(size int64)) ([]byte, error) {
	want := p.sums[rel]
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s/%s %s", ErrInvalid, p.Name, rel, fmt.Sprintf(format, args...))
	}
	f, size, err := p.openSealed(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	switch sealed, ok := p.sizes[rel]; {
	case ok && size != sealed:
		return nil, bad("is %d bytes, sealed at %d", size, sealed)
	case size > limit:
		return nil, bad("is %d bytes, beyond the %d-byte bound of a sealed file of its kind", size, limit)
	}
	if err := reserve(size); err != nil {
		return nil, err // the caller's resource limit; the file is as sealed
	}
	if release == nil {
		release = func(int64) {}
	}
	b := make([]byte, size)
	if _, err := io.ReadFull(f, b); err != nil {
		release(size)
		return nil, bad("could not be read in full: %v", err)
	}
	// one byte past the reported size proves the file did not grow while
	// it was read
	if n, err := f.Read(make([]byte, 1)); n != 0 || err != io.EOF {
		release(size)
		return nil, bad("grew while it was read")
	}
	if sha256Hex(b) != want {
		release(size)
		return nil, bad("changed after open: content does not match its seal")
	}

	return b, nil
}

// Sealed returns the sealed sha256 of rel ("" when rel is not sealed).
func (p *Partition) Sealed(rel string) string { return p.sums[rel] }

// Files lists the sealed relative paths with the given prefix, sorted.
func (p *Partition) Files(prefix string) []string {
	var out []string
	for rel := range p.sums {
		if strings.HasPrefix(rel, prefix) {
			out = append(out, rel)
		}
	}
	sort.Strings(out)

	return out
}

// ReadBrainManifest reads and validates brain/BRAIN-MANIFEST.json.
func ReadBrainManifest(p *Partition) (BrainManifest, error) {
	raw, _, err := p.Read("BRAIN-MANIFEST.json")
	if err != nil {
		return BrainManifest{}, fmt.Errorf("%w: BRAIN-MANIFEST.json: %v", ErrInvalid, err)
	}
	var m BrainManifest
	if err := strictJSON(raw, &m); err != nil {
		return BrainManifest{}, err
	}
	if m.Schema != BrainManifestSchema || !sort.StringsAreSorted(m.Episodes) {
		return BrainManifest{}, fmt.Errorf("%w: BRAIN-MANIFEST.json fields", ErrInvalid)
	}

	return m, nil
}

// streamSHA hashes rel and returns the digest and the number of bytes
// hashed.
func streamSHA(r *os.Root, rel string) (string, int64, error) {
	f, err := r.Open(rel)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return "", 0, err
	}

	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func readAll(r *os.Root, rel string, acct *resource.Account) ([]byte, error) {
	f, err := r.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	// refuse before allocating: what is read here is decoded next
	if err := acct.Reserve(rel, fi.Size()); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxFileBytes {
		return nil, fmt.Errorf("%w: %s exceeds %d bytes", ErrInvalid, rel, MaxFileBytes)
	}

	return b, nil
}

// keySet is the exact key set of a JSON object; a non-nil entry is the key
// set of the object that key must hold.
type keySet map[string]keySet

// descriptorKeys is BUNDLE.json's key set, partitions included.
var descriptorKeys = keySet{"schema": nil, "bundle_kind": nil, "synthetic": nil, "created_by": nil,
	"partitions": {PartitionBrain: nil, PartitionEvaluator: nil}}

// exactKeys makes a descriptor unambiguous before it is decoded:
// encoding/json lets the last of two equal keys win, and matches field names
// case-insensitively (Unicode folds included, so "Synthetic" or
// "ſynthetic" would set Synthetic). Every key must therefore be one of
// want, byte for byte after unescaping, appear exactly once, and every key of
// want must be present; nested sets are checked the same way.
func exactKeys(raw []byte, want keySet) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := objectKeys(dec, want); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("trailing data")
	}

	return nil
}

func objectKeys(dec *json.Decoder, want keySet) error {
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return errors.New("not an object")
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		k, _ := tok.(string)
		sub, known := want[k]
		switch {
		case !known:
			return fmt.Errorf("unexpected key %q", k)
		case seen[k]:
			return fmt.Errorf("duplicate key %q", k)
		}
		seen[k] = true
		if sub != nil {
			err = objectKeys(dec, sub)
		} else {
			err = dec.Decode(new(json.RawMessage))
		}
		if err != nil {
			return fmt.Errorf("%q: %w", k, err)
		}
	}
	if _, err := dec.Token(); err != nil {
		return err
	}
	if len(seen) != len(want) {
		return fmt.Errorf("%d of %d keys present", len(seen), len(want))
	}

	return nil
}

// StrictJSON decodes raw into v refusing unknown fields and trailing data.
func StrictJSON(raw []byte, v any) error { return strictJSON(raw, v) }

func strictJSON(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if dec.More() {
		return fmt.Errorf("%w: trailing data", ErrInvalid)
	}

	return nil
}

func isSHA(s string) bool { return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == "" }

// SHA256Hex is the lowercase hex sha256 of b.
func SHA256Hex(b []byte) string { return sha256Hex(b) }

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}
