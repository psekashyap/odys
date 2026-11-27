// Package arenafmt is the independent ODYS mirror of the evaluator-class
// CP6 archive formats: the manifest, episode meta, completion marker,
// canonical evaluator truth with its seal, and the evaluator outcome
// (arena/internal/episodestore, arena/internal/evaluator). It re-implements
// the wire forms and arena's acceptance rules from source so a sealed
// archive can be verified without importing arena's internal packages; the
// pinned arena binaries cross-check it (internal/oracle).
//
// Everything here is evaluator-private. The Brain server must never import
// this package (pinned by internal/boundary_test.go).
package arenafmt

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// Schema identifiers accepted by this mirror; anything else is unsupported.
const (
	ArchiveSchema = "arena.episode.archive.v1"
	MetaSchema    = "arena.episode.meta.v1"
	MarkerSchema  = "arena.episode.complete.v1"
	TruthSchema   = "arena.evaluator.truth.v1"
	OutcomeSchema = "arena.evaluator.outcome.v1"

	// MetaStateArchived is the only meta state a finalized archive carries.
	MetaStateArchived = "ARCHIVED"

	sealDomain = "arena.evaluator.truth.seal.v1\x00"
	sealPrefix = "sha256:"
)

var (
	// ErrUnsupportedSchema mirrors episodestore.ErrUnsupportedSchema.
	ErrUnsupportedSchema = errors.New("arenafmt: unsupported schema version")
	// ErrInvalid mirrors the corrupt-archive class for a malformed record.
	ErrInvalid = errors.New("arenafmt: record rejected")
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Class says who may read an archive member.
type Class string

const (
	ClassBrain     Class = "BRAIN"
	ClassEvaluator Class = "EVALUATOR"
)

// Canonical archive member names (episodestore.Entry*).
const (
	EntryManifest    = "manifest.json"
	EntryMeta        = "meta/episode.json"
	EntryBrainView   = "brain/brainview.json"
	EntryTruth       = "evaluator/truth.json"
	EntryTruthSeal   = "evaluator/truth.seal"
	EntryOutcome     = "evaluator/outcome.json"
	EntryObsLogs     = "observation/logs.json"
	EntryObsMetrics  = "observation/metrics.json"
	EntryObsTraces   = "observation/traces.json"
	EntryObsKubernet = "observation/kubernetes.json"

	// Dual-cadence (arena exact-stage candidate afacd2d6,
	// episodestore/store_dual_cadence.go): the optional Brain plane, a
	// BRAIN_5S view and its raw record, always both or neither.
	EntryBrainView5s       = "brain/brainview-5s.json"
	EntryObsBrainMetrics5s = "observation/brain-metrics-5s.json"
)

// MemberSpec is one row of the closed member table.
type MemberSpec struct {
	Class    Class
	Required bool
}

// MemberTable mirrors episodestore.entryTable (the manifest itself is not
// listed in it). Any other member name is refused.
var MemberTable = map[string]MemberSpec{
	EntryMeta:        {ClassEvaluator, true},
	EntryBrainView:   {ClassBrain, true},
	EntryTruth:       {ClassEvaluator, true},
	EntryTruthSeal:   {ClassEvaluator, true},
	EntryOutcome:     {ClassEvaluator, true},
	EntryObsLogs:     {ClassEvaluator, false},
	EntryObsMetrics:  {ClassEvaluator, false},
	EntryObsTraces:   {ClassEvaluator, false},
	EntryObsKubernet: {ClassEvaluator, false},

	EntryBrainView5s:       {ClassBrain, false},
	EntryObsBrainMetrics5s: {ClassEvaluator, false},
}

// BrainPlane5sPaired mirrors episodestore checkBrainPlane5s's pairing rule:
// the 5 s view and its raw record are listed together or not at all.
func BrainPlane5sPaired(listed func(string) bool) bool {
	return listed(EntryBrainView5s) == listed(EntryObsBrainMetrics5s)
}

// Manifest mirrors episodestore.Manifest.
type Manifest struct {
	SchemaVersion string          `json:"schema_version"`
	EpisodeID     string          `json:"episode_id"`
	TruthSeal     string          `json:"truth_seal"`
	Entries       []ManifestEntry `json:"entries"`
}

// ManifestEntry mirrors episodestore.ManifestEntry.
type ManifestEntry struct {
	Path   string `json:"path"`
	Class  Class  `json:"class"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Meta mirrors episodestore.Meta.
type Meta struct {
	SchemaVersion    string   `json:"schema_version"`
	EpisodeID        string   `json:"episode_id"`
	State            string   `json:"state"`
	History          []string `json:"history"`
	RunEnvelopeStart string   `json:"run_envelope_start"`
}

// CompletionMarker mirrors episodestore.completionMarker.
type CompletionMarker struct {
	SchemaVersion string `json:"schema_version"`
	EpisodeID     string `json:"episode_id"`
	ArchiveSchema string `json:"archive_schema"`
	ArchiveSHA256 string `json:"archive_sha256"`
	ArchiveSize   int64  `json:"archive_size"`
}

// Marshal is arena's marshalJSON: compact, no HTML escaping, no trailing
// newline.
func Marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}

	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// StrictDecode is arena's strictDecode: unknown fields and trailing data
// are refused.
func StrictDecode(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}

	return nil
}

// LooseDecode is arena's jsonUnmarshalOne: one value, unknown fields allowed.
func LooseDecode(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}

	return nil
}

// SumHex is the lowercase hex SHA-256 of b.
func SumHex(b []byte) string {
	h := sha256.Sum256(b)

	return hex.EncodeToString(h[:])
}

var (
	episodeIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	secretMarkers    = []string{"password", "passwd", "secret", "token", "credential", "apikey", "api-key", "api_key", "bearer"}
	// SidecarPattern mirrors episodestore.sidecarPattern.
	SidecarPattern = regexp.MustCompile(`^([0-9a-f]{64})  archive\.tar\.zst\n$`)
)

// ContainsSecretMarker mirrors provider.ContainsSecretMarker.
func ContainsSecretMarker(s string) bool {
	lower := strings.ToLower(s)
	for _, m := range secretMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}

	return false
}

// ValidEpisodeID mirrors controlstate.ValidEpisodeID.
func ValidEpisodeID(id string) bool {
	return episodeIDPattern.MatchString(id) && !ContainsSecretMarker(id)
}

// SidecarBytes is the canonical archive.sha256 content.
func SidecarBytes(sha string) []byte { return []byte(sha + "  archive.tar.zst\n") }

// DecodeManifest checks a manifest member exactly as the CP6 reader does:
// strict decode, the archive schema, the episode id, byte canonicality, and
// a closed, strictly ordered, correctly classed entry list. Member digests
// are checked by the caller against what streamed past.
func DecodeManifest(data []byte, id string) (Manifest, error) {
	var m Manifest
	if err := StrictDecode(data, &m); err != nil {
		return Manifest{}, invalid("manifest: %v", err)
	}
	if m.SchemaVersion != ArchiveSchema {
		return Manifest{}, fmt.Errorf("%w: manifest %q", ErrUnsupportedSchema, m.SchemaVersion)
	}
	if m.EpisodeID != id {
		return Manifest{}, invalid("manifest names another episode")
	}
	if again, err := Marshal(m); err != nil || !bytes.Equal(again, data) {
		return Manifest{}, invalid("manifest is not canonical")
	}
	prev := ""
	for _, e := range m.Entries {
		spec, known := MemberTable[e.Path]
		if !known {
			return Manifest{}, invalid("manifest lists unknown entry %q", e.Path)
		}
		if e.Path <= prev {
			return Manifest{}, invalid("manifest entry %q duplicated or out of order", e.Path)
		}
		prev = e.Path
		if e.Class != spec.Class {
			return Manifest{}, invalid("manifest classifies %q as %s", e.Path, e.Class)
		}
	}

	return m, nil
}

// DecodeMarker checks a COMPLETE marker: strict, exact schemas, own episode.
func DecodeMarker(data []byte, id string) (CompletionMarker, error) {
	var c CompletionMarker
	if err := StrictDecode(data, &c); err != nil {
		return CompletionMarker{}, invalid("completion marker: %v", err)
	}
	if c.SchemaVersion != MarkerSchema || c.ArchiveSchema != ArchiveSchema {
		return CompletionMarker{}, fmt.Errorf("%w: marker %q / archive %q", ErrUnsupportedSchema, c.SchemaVersion, c.ArchiveSchema)
	}
	if c.EpisodeID != id {
		return CompletionMarker{}, invalid("completion marker names another episode")
	}

	return c, nil
}

// DecodeMeta checks the meta member: strict, exact schema, ARCHIVED.
func DecodeMeta(data []byte, id string) (Meta, error) {
	var m Meta
	if err := StrictDecode(data, &m); err != nil {
		return Meta{}, invalid("meta: %v", err)
	}
	if m.SchemaVersion != MetaSchema {
		return Meta{}, fmt.Errorf("%w: meta %q", ErrUnsupportedSchema, m.SchemaVersion)
	}
	if m.EpisodeID != id || m.State != MetaStateArchived {
		return Meta{}, invalid("meta does not describe this archived episode")
	}

	return m, nil
}

// Outcome mirrors evaluator.canonicalOutcome (the wire form).
type Outcome struct {
	SchemaVersion string           `json:"schema_version"`
	TruthSeal     string           `json:"truth_seal"`
	Faults        []OutcomeResult  `json:"faults"`
	Validity      string           `json:"validity"`
	Findings      []OutcomeFinding `json:"findings"`
	Reasons       []OutcomeReason  `json:"reasons"`
}

// OutcomeResult is one recorded fault result; instants are RFC3339Nano or
// "" when not recorded.
type OutcomeResult struct {
	FaultID   string `json:"fault_id"`
	Actuation string `json:"actuation"`
	Effect    string `json:"effect"`
	Recovery  string `json:"recovery"`
	AppliedAt string `json:"applied_at"`
	RemovedAt string `json:"removed_at"`
}

// OutcomeFinding mirrors evaluator.canonicalFinding.
type OutcomeFinding struct {
	FaultID string `json:"fault_id"`
	Kind    string `json:"kind"`
}

// OutcomeReason mirrors evaluator.canonicalReason.
type OutcomeReason struct {
	FaultID string `json:"fault_id"`
	Code    string `json:"code"`
}

// DecodeOutcome applies the CP6 reader's outcome rule (loose decode, exact
// schema, bound to the truth seal) and then returns the full record for
// display. A record that passes the reader but not the full wire form is
// returned with full=false and is shown only by its reader-checked fields.
func DecodeOutcome(data []byte, seal string) (o Outcome, full bool, err error) {
	var head struct {
		SchemaVersion string `json:"schema_version"`
		TruthSeal     string `json:"truth_seal"`
		Validity      string `json:"validity"`
	}
	if err := LooseDecode(data, &head); err != nil {
		return Outcome{}, false, invalid("outcome: %v", err)
	}
	if head.SchemaVersion != OutcomeSchema {
		return Outcome{}, false, fmt.Errorf("%w: outcome %q", ErrUnsupportedSchema, head.SchemaVersion)
	}
	if head.TruthSeal != seal {
		return Outcome{}, false, invalid("outcome references a different truth seal")
	}
	if StrictDecode(data, &o) == nil {
		if again, err := Marshal(o); err == nil && bytes.Equal(again, data) {
			return o, true, nil
		}
	}

	return Outcome{SchemaVersion: head.SchemaVersion, TruthSeal: head.TruthSeal, Validity: head.Validity}, false, nil
}

// SealOf is evaluator.sealOf rendered: "sha256:" + hex(SHA-256(domain || canonical)).
func SealOf(canonical []byte) string {
	h := sha256.New()
	h.Write([]byte(sealDomain))
	h.Write(canonical)

	return sealPrefix + hex.EncodeToString(h.Sum(nil))
}

var sealPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// ValidSeal mirrors evaluator.ParseTruthSeal's grammar.
func ValidSeal(s string) bool { return sealPattern.MatchString(s) }
