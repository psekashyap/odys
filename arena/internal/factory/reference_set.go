package factory

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// ReferenceSetSchema identifies a topology reference-set file.
const ReferenceSetSchema = "arena.factory.topology_reference_set.v1"

// Reference-set modes. The mode is always explicit: an episode compared
// against nothing says so (EMPTY) instead of looking novel by accident.
const (
	ReferenceSetEmpty = "EMPTY"
	ReferenceSetFile  = "FILE"
)

// ErrInvalidReferenceSet reports an unusable topology reference set.
var ErrInvalidReferenceSet = errors.New("factory: invalid topology reference set")

// ReferenceSet is the deterministic read-only corpus of existing worlds an
// episode's topology is compared against.
type ReferenceSet struct {
	Mode string
	// SHA256 is the reference file's pinned digest; empty for EMPTY.
	SHA256 string
	// Source binds a set derived from a frozen corpus to that corpus.
	Source *ReferenceSetSource
	Worlds []CorpusWorld
}

// ReferenceSetRecord is what a DQ sidecar records about the reference set
// it was compared against.
type ReferenceSetRecord struct {
	Mode   string              `json:"mode"`
	SHA256 string              `json:"sha256,omitempty"`
	Size   int                 `json:"size"`
	Source *ReferenceSetSource `json:"source,omitempty"`
}

// referenceSetFile is the on-disk encoding.
type referenceSetFile struct {
	Schema string              `json:"schema"`
	Source *ReferenceSetSource `json:"source,omitempty"`
	Worlds []CorpusWorld       `json:"worlds"`
}

// EmptyReferenceSet is the explicit empty corpus.
func EmptyReferenceSet() ReferenceSet { return ReferenceSet{Mode: ReferenceSetEmpty} }

// Record summarizes the set for a sidecar.
func (r ReferenceSet) Record() ReferenceSetRecord {
	rec := ReferenceSetRecord{Mode: r.Mode, SHA256: r.SHA256, Size: len(r.Worlds)}
	if r.Source != nil {
		s := *r.Source
		rec.Source = &s
	}

	return rec
}

// EncodeReferenceSet canonically encodes worlds (world ID -> world spec) as
// a reference-set file. It only reads the worlds it is given: a frozen
// dataset's sealed world.json files can be fingerprinted without writing
// anything back to them.
func EncodeReferenceSet(worlds map[string]worldgen.WorldSpec) ([]byte, error) {
	return encodeReferenceSet(worlds, nil)
}

func encodeReferenceSet(worlds map[string]worldgen.WorldSpec, source *ReferenceSetSource) ([]byte, error) {
	ids := make([]string, 0, len(worlds))
	for id := range worlds {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	file := referenceSetFile{Schema: ReferenceSetSchema, Source: source, Worlds: make([]CorpusWorld, 0, len(ids))}
	for _, id := range ids {
		if !dqEpisodeIDPattern.MatchString(id) {
			return nil, fmt.Errorf("%w: world id %q", ErrInvalidReferenceSet, id)
		}
		fp, err := FingerprintTopology(worlds[id])
		if err != nil {
			return nil, err
		}
		file.Worlds = append(file.Worlds, CorpusWorld{WorldID: id, Fingerprint: fp})
	}

	return canonicalIndentedJSON(file)
}

// LoadReferenceSet reads a reference-set file read-only, refuses it unless
// its bytes have the pinned SHA-256, and strictly decodes it. The file is
// opened O_RDONLY and never written, renamed or re-encoded.
func LoadReferenceSet(path, wantSHA256 string) (ReferenceSet, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return ReferenceSet{}, fmt.Errorf("%w: path %q must be absolute and clean", ErrInvalidReferenceSet, path)
	}
	if !sha256Pattern.MatchString(wantSHA256) {
		return ReferenceSet{}, fmt.Errorf("%w: a FILE reference set needs its pinned lowercase SHA-256", ErrInvalidReferenceSet)
	}
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return ReferenceSet{}, fmt.Errorf("%w: %v", ErrInvalidReferenceSet, err)
	}
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err != nil {
		return ReferenceSet{}, fmt.Errorf("%w: %v", ErrInvalidReferenceSet, err)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != wantSHA256 {
		return ReferenceSet{}, fmt.Errorf("%w: sha256 %s, pinned %s", ErrInvalidReferenceSet, got, wantSHA256)
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var file referenceSetFile
	if err := dec.Decode(&file); err != nil {
		return ReferenceSet{}, fmt.Errorf("%w: %v", ErrInvalidReferenceSet, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return ReferenceSet{}, fmt.Errorf("%w: trailing data", ErrInvalidReferenceSet)
	}
	if file.Schema != ReferenceSetSchema {
		return ReferenceSet{}, fmt.Errorf("%w: schema %q", ErrInvalidReferenceSet, file.Schema)
	}
	for i, w := range file.Worlds {
		if !dqEpisodeIDPattern.MatchString(w.WorldID) || (i > 0 && w.WorldID <= file.Worlds[i-1].WorldID) {
			return ReferenceSet{}, fmt.Errorf("%w: world ids must be valid, unique and sorted (%q)", ErrInvalidReferenceSet, w.WorldID)
		}
		if w.Fingerprint.Version != TopologyFingerprintVersion ||
			!sha256Pattern.MatchString(w.Fingerprint.ExactTopologyFingerprint) ||
			!sha256Pattern.MatchString(w.Fingerprint.NormalizedTopologyFingerprint) {
			return ReferenceSet{}, fmt.Errorf("%w: world %q fingerprint is not a %s fingerprint", ErrInvalidReferenceSet, w.WorldID, TopologyFingerprintVersion)
		}
	}

	if file.Source != nil {
		if err := file.Source.validate(len(file.Worlds)); err != nil {
			return ReferenceSet{}, err
		}
	}

	return ReferenceSet{Mode: ReferenceSetFile, SHA256: wantSHA256, Source: file.Source, Worlds: file.Worlds}, nil
}

func canonicalIndentedJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}
