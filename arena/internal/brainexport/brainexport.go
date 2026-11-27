// Package brainexport is the only path from a finalized episode archive to
// a training-facing (snapshot brain/) artifact. It reads a finalized
// archive read-only, decompresses it as a stream, and extracts exactly one
// member: brain/brainview.json, whose manifest class must be BRAIN and whose
// SHA-256 must match the archive manifest. Every other member -- the
// evaluator truth, outcome, seal, episode meta and raw observation planes --
// is skipped unread.
//
// The package imports the standard library, the zstd decoder and
// internal/brainview only (pinned by TestImportBoundary): it cannot name an
// evaluator, experiment-truth, factory, fault, dataset or production type,
// so no evaluator value can flow into what it returns.
package brainexport

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"

	"github.com/psekashyap/odys/arena/internal/brainview"
)

const (
	brainEntry    = "brain/brainview.json"
	brain5sEntry  = "brain/brainview-5s.json"
	manifestEntry = "manifest.json"
	classBrain    = "BRAIN"
	archiveSchema = "arena.episode.archive.v1"
	markerSchema  = "arena.episode.complete.v1"
)

var (
	// ErrArchive reports an archive that is not a finalized, intact one.
	ErrArchive = errors.New("brainexport: archive refused")
	// ErrNotAllowlisted reports bytes that are not exactly a canonical,
	// valid BrainView (an unknown key, a non-canonical encoding, an invalid
	// value).
	ErrNotAllowlisted = errors.New("brainexport: not an allowlisted BrainView")

	episodePattern = regexp.MustCompile(`^ep-[0-9a-f]{20}$`)
)

// Export is one extracted BrainView.
type Export struct {
	EpisodeID       string
	ArchiveSHA256   string
	BrainViewSHA256 string
	Raw             []byte
}

type marker struct {
	SchemaVersion string `json:"schema_version"`
	EpisodeID     string `json:"episode_id"`
	ArchiveSchema string `json:"archive_schema"`
	ArchiveSHA256 string `json:"archive_sha256"`
	ArchiveSize   int64  `json:"archive_size"`
}

type manifestEntryRecord struct {
	Path   string `json:"path"`
	Class  string `json:"class"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type archiveManifest struct {
	SchemaVersion string                `json:"schema_version"`
	EpisodeID     string                `json:"episode_id"`
	TruthSeal     string                `json:"truth_seal"`
	Entries       []manifestEntryRecord `json:"entries"`
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

// ReadBrainView reads episodeID's BrainView from the archive store rooted
// at archiveRoot (<archiveRoot>/episodes/<id>/), read-only.
func ReadBrainView(archiveRoot, episodeID string) (Export, error) {
	return readBrainMember(archiveRoot, episodeID, brainEntry, CheckAllowlisted)
}

// readBrainMember extracts one BRAIN-class member (brain/brainview.json, or
// on a dual-cadence archive brain/brainview-5s.json) and proves it with
// check. Every other member is skipped unread.
func readBrainMember(archiveRoot, episodeID, member string, check func([]byte) error) (Export, error) {
	bad := func(format string, args ...any) (Export, error) {
		return Export{}, fmt.Errorf("%w: %s: %s", ErrArchive, episodeID, fmt.Sprintf(format, args...))
	}
	if !episodePattern.MatchString(episodeID) {
		return bad("episode id")
	}
	dir := filepath.Join(archiveRoot, "episodes", episodeID)
	if _, err := os.Lstat(filepath.Join(dir, "FINALIZING")); err == nil {
		return bad("archive is still finalizing")
	}
	mraw, err := os.ReadFile(filepath.Join(dir, "COMPLETE"))
	if err != nil {
		return bad("completion marker: %v", err)
	}
	var m marker
	dec := json.NewDecoder(bytes.NewReader(mraw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil || m.SchemaVersion != markerSchema || m.ArchiveSchema != archiveSchema || m.EpisodeID != episodeID {
		return bad("completion marker %+v: %v", m, err)
	}
	side, err := os.ReadFile(filepath.Join(dir, "archive.sha256"))
	if err != nil || strings.TrimSpace(string(side)) != m.ArchiveSHA256+"  archive.tar.zst" {
		return bad("archive.sha256 does not name the marker's digest")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "archive.tar.zst"))
	if err != nil {
		return bad("%v", err)
	}
	if sha256Hex(raw) != m.ArchiveSHA256 || int64(len(raw)) != m.ArchiveSize {
		return bad("archive bytes are not the finalized archive")
	}
	zr, err := zstd.NewReader(bytes.NewReader(raw), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return bad("%v", err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	var brain, man []byte
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return bad("tar: %v", err)
		}
		switch h.Name {
		case member:
			if brain != nil {
				return bad("duplicate %s", member)
			}
			if brain, err = io.ReadAll(tr); err != nil {
				return bad("%v", err)
			}
		case manifestEntry:
			if man != nil {
				return bad("duplicate %s", manifestEntry)
			}
			if man, err = io.ReadAll(tr); err != nil {
				return bad("%v", err)
			}
		default:
			// Every other member (evaluator class) is skipped unread.
		}
	}
	if brain == nil || man == nil {
		return bad("archive lacks %s or %s", member, manifestEntry)
	}
	var am archiveManifest
	if err := json.Unmarshal(man, &am); err != nil || am.SchemaVersion != archiveSchema || am.EpisodeID != episodeID {
		return bad("archive manifest: %v", err)
	}
	// The BRAIN-class entries are exactly brain/brainview.json, plus on a
	// dual-cadence archive brain/brainview-5s.json (DUAL-CADENCE CANDIDATE);
	// any other BRAIN-class entry refuses the archive.
	var entry *manifestEntryRecord
	brains := map[string]bool{}
	for i, e := range am.Entries {
		if e.Class != classBrain {
			continue
		}
		if (e.Path != brainEntry && e.Path != brain5sEntry) || brains[e.Path] {
			return bad("unexpected BRAIN-class manifest entry %s", e.Path)
		}
		brains[e.Path] = true
		if e.Path == member {
			entry = &am.Entries[i]
		}
	}
	if !brains[brainEntry] || entry == nil || entry.SHA256 != sha256Hex(brain) || entry.Size != int64(len(brain)) {
		return bad("the BRAIN-class manifest entry %s is not these bytes", member)
	}
	if err := check(brain); err != nil {
		return Export{}, err
	}

	return Export{EpisodeID: episodeID, ArchiveSHA256: m.ArchiveSHA256, BrainViewSHA256: entry.SHA256, Raw: brain}, nil
}

// CheckAllowlisted proves raw is exactly a canonical, valid BrainView:
// strict decoding into the explicit brainview field set (any unknown key
// fails), brainview.Validate (value allowlists), and byte equality with
// brainview.Marshal of the decoded view (nothing outside the declared fields
// survives a round trip). It never relies on field names alone.
func CheckAllowlisted(raw []byte) error {
	var v brainview.BrainView
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return fmt.Errorf("%w: %v", ErrNotAllowlisted, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: trailing data", ErrNotAllowlisted)
	}
	if err := v.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrNotAllowlisted, err)
	}
	canon, err := brainview.Marshal(v)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNotAllowlisted, err)
	}
	if !bytes.Equal(canon, bytes.TrimRight(raw, "\n")) {
		return fmt.Errorf("%w: bytes are not the canonical encoding of the declared fields", ErrNotAllowlisted)
	}

	return nil
}

// ErrNotAuthorized reports a BRAIN_5S view the sealed dataset record does
// not authorize (R2 M2): no record, a record of another episode or archive,
// a status other than ARCHIVED (a WITHHELD view among them), or a
// brainview_5s_sha256 that is not this archive's 5 s view.
var ErrNotAuthorized = errors.New("brainexport: 5 s view not authorized by the dataset record")

// Plane5sAuthorization is the authorized dataset-record identity of one
// episode's BRAIN_5S view: the sealed record's episode_id, archive_sha256,
// brainview_5s_status and brainview_5s_sha256 (R2 M2).
type Plane5sAuthorization struct {
	EpisodeID         string
	ArchiveSHA256     string
	Status            string
	BrainView5sSHA256 string
}

// datasetRecordKeys are the only dataset-record fields this package reads;
// every other value of the label-side record is decoded into nothing and
// never reaches an Export.
var datasetRecordKeys = map[string]bool{
	"episode_id": true, "archive_sha256": true, "brainview_5s_status": true, "brainview_5s_sha256": true,
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Plane5sAuthorizationOf reads the 5 s view's authorization from a sealed
// dataset record's bytes. It refuses anything but one JSON object, any
// top-level key that is not plain ASCII, any key that encoding/json would
// match to one of the four fields without being byte-equal to it
// (strings.EqualFold, encoding/json's own case folding: "BRAINVIEW_5S_STATUS",
// and with ASCII refused, U+017F "ſ" for "s" and U+212A "K" for "k" too),
// and a repeated field (a decoder would silently take the last one). The
// four values are read from the token walk itself, by exact key, as JSON
// strings; every other value is skipped. R2 review R2-2.
func Plane5sAuthorizationOf(datasetRecord []byte) (Plane5sAuthorization, error) {
	refuse := func(format string, args ...any) (Plane5sAuthorization, error) {
		return Plane5sAuthorization{}, fmt.Errorf("%w: %s", ErrNotAuthorized, fmt.Sprintf(format, args...))
	}
	dec := json.NewDecoder(bytes.NewReader(datasetRecord))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return refuse("the dataset record is not a JSON object")
	}
	seen := map[string]bool{}
	values := map[string]string{}
	for dec.More() {
		tok, err := dec.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return refuse("the dataset record is not a JSON object")
		}
		for i := 0; i < len(key); i++ {
			if key[i] >= utf8.RuneSelf {
				return refuse("the dataset record has a non-ASCII key %q", key)
			}
		}
		for k := range datasetRecordKeys {
			if strings.EqualFold(key, k) && key != k {
				return refuse("%q folds to the record's field %s", key, k)
			}
		}
		if datasetRecordKeys[key] {
			if seen[key] {
				return refuse("the dataset record repeats %s", key)
			}
			seen[key] = true
			var v string
			if err := dec.Decode(&v); err != nil {
				return refuse("%s is not a string", key)
			}
			values[key] = v

			continue
		}
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return refuse("the dataset record is not a JSON object")
		}
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return refuse("the dataset record is not a JSON object")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return refuse("trailing data after the dataset record")
	}

	return Plane5sAuthorization{EpisodeID: values["episode_id"], ArchiveSHA256: values["archive_sha256"],
		Status: values["brainview_5s_status"], BrainView5sSHA256: values["brainview_5s_sha256"]}, nil
}

// ReadBrainView5s reads a dual-cadence archive's BRAIN_5S view
// (brain/brainview-5s.json, DUAL-CADENCE CANDIDATE) exactly as ReadBrainView
// reads the Factory view: finalized and intact archive, the BRAIN-class
// manifest entry's digest, and CheckAllowlisted5s. Its raw record is
// evaluator-class and is verified evaluator-side
// (episodeharness.VerifyBrainView5s), never here. An archive without it is
// refused (it has no 5 s view, which is never a 15 s view relabelled).
//
// R2 M2: it returns the view only when auth, the sealed dataset record's
// identity, authorizes exactly this view: brainview_5s_status ARCHIVED,
// brainview_5s_sha256 equal to the archive manifest's digest of the member
// (and so to its bytes), the record's episode, and the record's
// archive_sha256 equal to the COMPLETE marker's (a record cannot authorize
// another archive of the episode). A WITHHELD view, or any mismatch, is
// refused with ErrNotAuthorized and nothing is returned.
func ReadBrainView5s(archiveRoot string, auth Plane5sAuthorization) (Export, error) {
	refuse := func(format string, args ...any) (Export, error) {
		return Export{}, fmt.Errorf("%w: %s: %s", ErrNotAuthorized, auth.EpisodeID, fmt.Sprintf(format, args...))
	}
	if auth.Status != string(brainview.Plane5sArchived) {
		return refuse("brainview_5s_status %q is not ARCHIVED", auth.Status)
	}
	if !hex64.MatchString(auth.BrainView5sSHA256) || !hex64.MatchString(auth.ArchiveSHA256) {
		return refuse("the record names no 5 s view digest or no archive digest")
	}
	e, err := readBrainMember(archiveRoot, auth.EpisodeID, brain5sEntry, CheckAllowlisted5s)
	if err != nil {
		return Export{}, err
	}
	if e.ArchiveSHA256 != auth.ArchiveSHA256 {
		return refuse("the record's archive_sha256 is not this archive's")
	}
	if e.BrainViewSHA256 != auth.BrainView5sSHA256 || sha256Hex(e.Raw) != auth.BrainView5sSHA256 {
		return refuse("brainview_5s_sha256 is not this archive's 5 s view")
	}

	return e, nil
}

// The record-file reader is dataset.ReadBrainView5sForRecord: it needs the
// strict dataset decoder, which this package may not import
// (TestImportBoundary). R2 review R2-2.

// CheckAllowlisted5s proves raw is exactly a canonical, valid BRAIN_5S view
// (brainview.DecodeBrain5s: strict decode, BRAIN_5S value allowlists, and
// byte equality with its canonical encoding).
func CheckAllowlisted5s(raw []byte) error {
	if _, err := brainview.DecodeBrain5s(bytes.TrimRight(raw, "\n")); err != nil {
		return fmt.Errorf("%w: %v", ErrNotAllowlisted, err)
	}

	return nil
}

// Structure is a BrainView's construction-level shape: the facts that must
// not depend on episode mode by construction.
type Structure struct {
	SchemaVersion         string    `json:"schema_version"`
	WindowSeconds         float64   `json:"window_seconds"`
	MetricSeries          int       `json:"metric_series"`
	MinSamplesPerSeries   int       `json:"min_samples_per_series"`
	MaxSamplesPerSeries   int       `json:"max_samples_per_series"`
	SampleStepsSeconds    []float64 `json:"sample_steps_seconds"`
	PlaneStatuses         []string  `json:"plane_statuses"`
	CoverageMatchesWindow bool      `json:"metrics_coverage_matches_window"`
	LogRecords            int       `json:"log_records"`
	Spans                 int       `json:"spans"`
}

// StructureOf reads a validated BrainView's structure.
func StructureOf(raw []byte) (Structure, error) {
	var v brainview.BrainView
	if err := json.Unmarshal(raw, &v); err != nil {
		return Structure{}, err
	}
	s := Structure{SchemaVersion: v.SchemaVersion, WindowSeconds: v.Window.End.Sub(v.Window.Start).Seconds(), MetricSeries: len(v.Metrics),
		LogRecords: len(v.Logs), Spans: len(v.Traces), SampleStepsSeconds: []float64{},
		PlaneStatuses: []string{string(v.Completeness.Logs.Status), string(v.Completeness.Metrics.Status), string(v.Completeness.Traces.Status), string(v.Completeness.Kubernetes.Status)}}
	c := v.Completeness.Metrics.Covered
	s.CoverageMatchesWindow = c != nil && c.Start.Equal(v.Window.Start) && c.End.Equal(v.Window.End)
	steps := map[float64]bool{}
	for i, m := range v.Metrics {
		n := len(m.Samples)
		if i == 0 || n < s.MinSamplesPerSeries {
			s.MinSamplesPerSeries = n
		}
		if n > s.MaxSamplesPerSeries {
			s.MaxSamplesPerSeries = n
		}
		for j := 1; j < len(m.Samples); j++ {
			steps[m.Samples[j].At.Sub(m.Samples[j-1].At).Seconds()] = true
		}
	}
	for st := range steps {
		s.SampleStepsSeconds = append(s.SampleStepsSeconds, st)
	}
	sortFloats(s.SampleStepsSeconds)

	return s, nil
}

func sortFloats(xs []float64) {
	for i := 1; i < len(xs); i++ {
		for j := i; j > 0 && xs[j] < xs[j-1]; j-- {
			xs[j], xs[j-1] = xs[j-1], xs[j]
		}
	}
}
