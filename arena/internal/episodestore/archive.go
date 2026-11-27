// Package episodestore is the local, filesystem-backed episode archive.
//
// Layout under the store root:
//
//	staging/<id>/            mutable work area (temp files only)
//	episodes/<id>/           finalized, never rewritten once COMPLETE exists
//	    archive.tar.zst        canonical archive
//	    archive.sha256         external SHA-256 sidecar of archive.tar.zst
//	    COMPLETE               completion marker, written last
//	envelopes/<id>.json      mutable RunEnvelope operational record
//
// Two integrity values are kept distinct on purpose. The truth seal (CP5)
// covers the canonical EvaluatorTruth bytes and lives inside the archive.
// The archive SHA covers the archive file as a whole and lives only in the
// external sidecar and marker: a file cannot contain its own digest.
//
// Reading is split by type. BrainArchive can only expose the BrainView;
// EvaluatorArchive is the privileged reader. Neither has a generic entry
// accessor.
package episodestore

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	// ArchiveSchema identifies the archive layout and manifest.
	ArchiveSchema = "arena.episode.archive.v1"
	metaSchema    = "arena.episode.meta.v1"
	markerSchema  = "arena.episode.complete.v1"

	archiveFile = "archive.tar.zst"
	sidecarFile = "archive.sha256"
	markerFile  = "COMPLETE"
	// finalizingFile is the commit guard: while it exists the episode is
	// not finalized, whatever else is on disk.
	finalizingFile = "FINALIZING"
)

// ArchiveContract is the one size contract the archive writer and the
// archive reader share (D6-AR-01). The writer refuses to finalize an
// episode the contract does not admit, and proves every archive it is about
// to mark COMPLETE by reading it back through the reader under the same
// contract; the reader enforces the same bounds against hostile input.
//
// The previous reader bounds (128 MiB per member, 256 MiB in total) were
// independent constants the writer never checked. A 56-service, 12-minute
// medium episode wrote 630 MB of members (logs 189 MB, traces 204 MB,
// BrainView 228 MB) that were marked COMPLETE and then refused by every
// reader, including the cleanup that must verify evidence before it
// destroys the world.
type ArchiveContract struct {
	// MaxEntryBytes bounds one uncompressed member.
	MaxEntryBytes int64
	// MaxTotalBytes bounds all uncompressed members together.
	MaxTotalBytes int64
	// MaxArchiveBytes bounds the compressed archive file.
	MaxArchiveBytes int64
	// MaxWindowBytes bounds the zstd window a reader accepts, and so the
	// decoder's memory: decompression streams through a window, never the
	// whole content.
	MaxWindowBytes int64
}

// EpisodeArchiveContract admits the largest supported episode with margin.
// Measured per-unit volumes of a 12-minute window (D6_POSTREPAIR_FULL_
// VALIDATION_02 M2): raw logs ~3.4 MB per service, raw traces ~552 B per
// span, BrainView ~0.56 of logs plus ~0.64 of traces. The largest supported
// world is 200 services (large_dense's bound) and its trace sink retains at
// most ~1,700 spans/s (worldgen.TraceSinkCeilingMemoryMiB): raw logs ~0.7 GB
// per RPS of traffic, raw traces <= ~0.7 GB, BrainView <= ~0.9 GB. A member
// may therefore reach 2 GiB and the members together 6 GiB. Compression
// measured ~12.6x, so a 2 GiB compressed file bounds the archive with
// margin. The writer's zstd window is 8 MiB; the reader accepts at most 64
// MiB, which is its decompression memory bound.
var EpisodeArchiveContract = ArchiveContract{
	MaxEntryBytes:   2 << 30,
	MaxTotalBytes:   6 << 30,
	MaxArchiveBytes: 2 << 30,
	MaxWindowBytes:  64 << 20,
}

// writerWindowBytes is the zstd window the writer encodes with; it must be
// within every reader's MaxWindowBytes.
const writerWindowBytes = 8 << 20

// ErrArchiveContract reports episode content the archive contract does not
// admit. Nothing is written and nothing is marked complete.
var ErrArchiveContract = errors.New("episodestore: episode exceeds the archive contract")

// admit checks uncompressed entries against the contract before anything is
// built.
func (c ArchiveContract) admit(entries map[string][]byte) error {
	var total int64
	for name, body := range entries {
		size := int64(len(body))
		if size > c.MaxEntryBytes {
			return fmt.Errorf("%w: entry %q is %d bytes, contract allows %d", ErrArchiveContract, name, size, c.MaxEntryBytes)
		}
		total += size
	}
	if total > c.MaxTotalBytes {
		return fmt.Errorf("%w: entries total %d bytes, contract allows %d", ErrArchiveContract, total, c.MaxTotalBytes)
	}

	return nil
}

// Class says who may read an entry.
type Class string

const (
	ClassBrain     Class = "BRAIN"
	ClassEvaluator Class = "EVALUATOR"
)

// Canonical entry paths. The table is closed: any other member name is
// rejected, so an archive can never smuggle in an extra entry or reclassify
// one.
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

	// DUAL-CADENCE CANDIDATE: the optional Brain plane, always both or
	// neither (store_dual_cadence.go).
	EntryBrainView5s       = "brain/brainview-5s.json"
	EntryObsBrainMetrics5s = "observation/brain-metrics-5s.json"
)

type entrySpec struct {
	class    Class
	required bool
}

var entryTable = map[string]entrySpec{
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

var (
	ErrInvalidEpisode     = errors.New("episodestore: invalid episode input")
	ErrNotFinalized       = errors.New("episodestore: archive is not finalized")
	ErrConflictingArchive = errors.New("episodestore: a different archive is already finalized for this episode")
	ErrCorruptArchive     = errors.New("episodestore: archive failed validation")
	ErrUnsupportedSchema  = errors.New("episodestore: unsupported schema version")
)

func corrupt(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrCorruptArchive, fmt.Sprintf(format, args...))
}

// Manifest describes the archive entries other than itself.
type Manifest struct {
	SchemaVersion string          `json:"schema_version"`
	EpisodeID     string          `json:"episode_id"`
	TruthSeal     string          `json:"truth_seal"`
	Entries       []ManifestEntry `json:"entries"`
}

// ManifestEntry is one archive member.
type ManifestEntry struct {
	Path   string `json:"path"`
	Class  Class  `json:"class"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Meta is the episode lifecycle summary. It carries no cleanup state: the
// RunEnvelope record lives outside the sealed archive.
type Meta struct {
	SchemaVersion string   `json:"schema_version"`
	EpisodeID     string   `json:"episode_id"`
	State         string   `json:"state"`
	History       []string `json:"history"`
	// RunEnvelopeStart names the only state a RunEnvelope may start from.
	RunEnvelopeStart string `json:"run_envelope_start"`
}

// completionMarker is the small external record written last.
type completionMarker struct {
	SchemaVersion string `json:"schema_version"`
	EpisodeID     string `json:"episode_id"`
	ArchiveSchema string `json:"archive_schema"`
	ArchiveSHA256 string `json:"archive_sha256"`
	ArchiveSize   int64  `json:"archive_size"`
}

func sumHex(b []byte) string {
	h := sha256.Sum256(b)

	return hex.EncodeToString(h[:])
}

func marshalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}

	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func strictDecode(data []byte, v any) error {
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

// safeName rejects anything that is not a clean, relative, forward-slash
// member name.
func safeName(name string) bool {
	if name == "" || strings.ContainsAny(name, "\x00\\") || path.IsAbs(name) {
		return false
	}
	if path.Clean(name) != name {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." || part == "." || part == "" {
			return false
		}
	}

	return true
}

// buildArchive produces the deterministic tar.zst for a set of entries
// (every entry except the manifest, which it derives). Entry order is
// lexicographic, every header uses a fixed epoch mtime, fixed mode and
// zero owner, so equal content gives equal bytes.
func buildArchive(episodeID, truthSeal string, entries map[string][]byte) (archive, manifestBytes []byte, err error) {
	m := Manifest{SchemaVersion: ArchiveSchema, EpisodeID: episodeID, TruthSeal: truthSeal, Entries: []ManifestEntry{}}
	names := make([]string, 0, len(entries))
	for name := range entries {
		spec, ok := entryTable[name]
		if !ok {
			return nil, nil, fmt.Errorf("%w: unknown entry %q", ErrInvalidEpisode, name)
		}
		names = append(names, name)
		m.Entries = append(m.Entries, ManifestEntry{Path: name, Class: spec.class, Size: int64(len(entries[name])), SHA256: sumHex(entries[name])})
	}
	sort.Strings(names)
	sort.Slice(m.Entries, func(i, j int) bool { return m.Entries[i].Path < m.Entries[j].Path })

	manifestBytes, err = marshalJSON(m)
	if err != nil {
		return nil, nil, err
	}

	all := map[string][]byte{EntryManifest: manifestBytes}
	for _, n := range names {
		all[n] = entries[n]
	}
	order := make([]string, 0, len(all))
	for n := range all {
		order = append(order, n)
	}
	sort.Strings(order)

	// The tar stream is compressed as it is written: the only full-size
	// buffer is the compressed archive.
	var out bytes.Buffer
	zw, err := zstd.NewWriter(&out, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedDefault),
		zstd.WithWindowSize(writerWindowBytes))
	if err != nil {
		return nil, nil, err
	}
	tw := tar.NewWriter(zw)
	for _, n := range order {
		hdr := &tar.Header{
			Typeflag: tar.TypeReg,
			Name:     n,
			Size:     int64(len(all[n])),
			Mode:     0o444,
			ModTime:  time.Unix(0, 0).UTC(),
			Format:   tar.FormatUSTAR,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			_ = zw.Close()

			return nil, nil, err
		}
		if _, err := tw.Write(all[n]); err != nil {
			_ = zw.Close()

			return nil, nil, err
		}
	}
	if err := tw.Close(); err != nil {
		_ = zw.Close()

		return nil, nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, nil, err
	}

	return out.Bytes(), manifestBytes, nil
}

// memberDigest is the size and SHA-256 of one archive member, computed as
// it streams past.
type memberDigest struct {
	size   int64
	sha256 string
}

// scanArchive decompresses and walks every member under the contract,
// failing closed on any structural problem: corrupt streams, a window over
// the contract, non-regular members, unsafe or unknown names, duplicates,
// out-of-order members, oversized members or content. Every member is
// hashed as it streams; only members retain() names are kept in memory
// (bounded by MaxEntryBytes each), so verifying a large archive costs the
// decoder window, not the content (D6-AR-01).
func scanArchive(data []byte, c ArchiveContract, retain func(string) bool) (map[string][]byte, map[string]memberDigest, error) {
	zr, err := zstd.NewReader(bytes.NewReader(data),
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxWindow(uint64(c.MaxWindowBytes)),
		zstd.WithDecoderMaxMemory(uint64(c.MaxWindowBytes)*2))
	if err != nil {
		return nil, nil, corrupt("zstd: %v", err)
	}
	defer zr.Close()

	limited := &io.LimitedReader{R: zr, N: c.MaxTotalBytes + 1}
	tr := tar.NewReader(limited)
	kept := map[string][]byte{}
	digests := map[string]memberDigest{}
	prev := ""
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, corrupt("tar: %v", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil, nil, corrupt("member %q is not a regular file (type %q)", hdr.Name, hdr.Typeflag)
		}
		if hdr.Linkname != "" {
			return nil, nil, corrupt("member %q carries a link target", hdr.Name)
		}
		if !safeName(hdr.Name) {
			return nil, nil, corrupt("unsafe member name %q", hdr.Name)
		}
		if _, dup := digests[hdr.Name]; dup {
			return nil, nil, corrupt("duplicate member %q", hdr.Name)
		}
		if hdr.Name <= prev {
			return nil, nil, corrupt("member %q out of canonical order", hdr.Name)
		}
		prev = hdr.Name
		if hdr.Name != EntryManifest {
			if _, ok := entryTable[hdr.Name]; !ok {
				return nil, nil, corrupt("unknown member %q", hdr.Name)
			}
		}
		if hdr.Size < 0 || hdr.Size > c.MaxEntryBytes {
			return nil, nil, corrupt("member %q size %d out of range", hdr.Name, hdr.Size)
		}
		if total += hdr.Size; total > c.MaxTotalBytes {
			return nil, nil, corrupt("archive content too large")
		}
		h := sha256.New()
		var sink io.Writer = h
		var body bytes.Buffer
		keep := hdr.Name == EntryManifest || retain(hdr.Name)
		if keep {
			body.Grow(int(hdr.Size))
			sink = io.MultiWriter(h, &body)
		}
		n, err := io.Copy(sink, io.LimitReader(tr, hdr.Size+1))
		if err != nil {
			return nil, nil, corrupt("member %q: %v", hdr.Name, err)
		}
		if n != hdr.Size {
			return nil, nil, corrupt("member %q truncated", hdr.Name)
		}
		digests[hdr.Name] = memberDigest{size: n, sha256: hex.EncodeToString(h.Sum(nil))}
		if keep {
			kept[hdr.Name] = body.Bytes()
		}
	}
	rest, err := io.ReadAll(limited)
	if err != nil {
		return nil, nil, corrupt("trailing stream: %v", err)
	}
	for _, b := range rest {
		if b != 0 {
			return nil, nil, corrupt("data after the tar end marker")
		}
	}

	return kept, digests, nil
}

// parseArchive reads every member into memory under the episode contract.
func parseArchive(data []byte) (map[string][]byte, error) {
	kept, _, err := scanArchive(data, EpisodeArchiveContract, func(string) bool { return true })

	return kept, err
}

// jsonUnmarshalOne decodes exactly one JSON value, allowing unknown fields.
func jsonUnmarshalOne(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}

	return nil
}
