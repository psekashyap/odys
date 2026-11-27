// Package archive is the ODYS streaming reader of finalized CP6 episode
// archives (arena/internal/episodestore). It runs arena's read-path checks
// in arena's order, against an operator-authorized evidence copy opened
// through os.Root with read-only handles: nothing is created, written,
// locked or synced, so the reader can never disturb its source.
//
// Integrity: the compressed file is hashed while it streams and every
// member is hashed as it passes; no member is released to the caller until
// the whole-file digest, the completion marker, the sidecar, the manifest
// and the truth seal all agree. A whole-file digest mismatch takes
// precedence over any scan error, so a damaged file is always reported as
// corruption, never as a resource refusal.
//
// Resource limits: ODYS keeps its own configurable budgets beside arena's
// archive contract. Input that exceeds arena's contract is CORRUPT (arena
// refuses it too); input that arena would admit but that exceeds an ODYS
// budget is a distinct RESOURCE_LIMIT refusal naming the limit, never a
// scientific corruption verdict. Memory is bounded by the zstd window, the
// retained members (each within MaxEntryBytes) and fixed copy buffers.
package archive

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/arenafmt"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/resource"
)

// Category is the documented failure class. Oracle parity compares
// categories, not error strings (docs/EXPORT.md maps arena's codes).
type Category string

const (
	CatInvalidID     Category = "INVALID_ID"
	CatNotFinalized  Category = "NOT_FINALIZED"
	CatCorrupt       Category = "CORRUPT"
	CatUnsupported   Category = "UNSUPPORTED_SCHEMA"
	CatResourceLimit Category = "RESOURCE_LIMIT"
	CatIO            Category = "IO"
)

// Stable failure codes (docs/EXPORT.md).
const (
	EInvalidID        = "E_INVALID_ID"
	ENotFinalized     = "E_NOT_FINALIZED"
	EDigestMismatch   = "E_DIGEST_MISMATCH"
	EMarkerMismatch   = "E_MARKER_MISMATCH"
	EMalformedMarker  = "E_MALFORMED_MARKER"
	EUnknownMember    = "E_UNKNOWN_MEMBER"
	EMemberOrder      = "E_MEMBER_ORDER"
	EUnsafeMember     = "E_UNSAFE_MEMBER"
	ETruncated        = "E_TRUNCATED"
	ECorruptStream    = "E_CORRUPT_STREAM"
	ETrailingData     = "E_TRAILING_DATA"
	EManifestMismatch = "E_MANIFEST_MISMATCH"
	ENonCanonical     = "E_NONCANONICAL"
	ESealMismatch     = "E_SEAL_MISMATCH"
	EUnsupported      = "E_UNSUPPORTED_SCHEMA"
	ELimitExceeded    = "E_LIMIT_EXCEEDED"
	EIO               = "E_IO"
)

// Error is a typed archive refusal.
type Error struct {
	Category Category `json:"category"`
	Code     string   `json:"code"`
	Detail   string   `json:"detail"`
	// Limit, LimitBytes and Observed are set for RESOURCE_LIMIT refusals.
	Limit      string `json:"limit,omitempty"`
	LimitBytes int64  `json:"limit_bytes,omitempty"`
	Observed   int64  `json:"observed_bytes,omitempty"`
}

func (e *Error) Error() string {
	if e.Category == CatResourceLimit {
		return fmt.Sprintf("archive: %s %s: %s (limit %s = %d bytes, observed %d)", e.Category, e.Code, e.Detail, e.Limit, e.LimitBytes, e.Observed)
	}

	return fmt.Sprintf("archive: %s %s: %s", e.Category, e.Code, e.Detail)
}

func fail(cat Category, code, format string, args ...any) *Error {
	return &Error{Category: cat, Code: code, Detail: fmt.Sprintf(format, args...)}
}

func corrupt(code, format string, args ...any) *Error {
	return fail(CatCorrupt, code, format, args...)
}

func overLimit(limit string, value, observed int64, detail string) *Error {
	return &Error{Category: CatResourceLimit, Code: ELimitExceeded, Detail: detail, Limit: limit, LimitBytes: value, Observed: observed}
}

// CategoryOf returns the category of an archive error ("" for nil, IO for
// anything untyped).
func CategoryOf(err error) Category {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Category
	}

	return CatIO
}

// Contract mirrors episodestore.ArchiveContract.
type Contract struct {
	MaxEntryBytes   int64
	MaxTotalBytes   int64
	MaxArchiveBytes int64
	MaxWindowBytes  int64
}

// ArenaContract mirrors episodestore.EpisodeArchiveContract.
var ArenaContract = Contract{MaxEntryBytes: 2 << 30, MaxTotalBytes: 6 << 30, MaxArchiveBytes: 2 << 30, MaxWindowBytes: 64 << 20}

// Limits are the ODYS operational budgets. Each must be within the arena
// contract; a zero field takes the default.
type Limits struct {
	MaxArchiveBytes int64 `json:"max_archive_bytes"`
	MaxEntryBytes   int64 `json:"max_entry_bytes"`
	MaxTotalBytes   int64 `json:"max_total_bytes"`
	MaxWindowBytes  int64 `json:"max_window_bytes"`
	// MaxStreamBytes bounds every decompressed byte, tar framing and
	// trailing padding included.
	MaxStreamBytes int64 `json:"max_stream_bytes"`
	// MaxSmallFileBytes bounds COMPLETE and archive.sha256.
	MaxSmallFileBytes int64 `json:"max_small_file_bytes"`
	// MaxDecodeMemory bounds the estimated peak memory of materializing the
	// BrainView (its size x resource.Amplification); checked on the member
	// header, only when the view is collected whole.
	MaxDecodeMemory int64 `json:"max_decode_memory_bytes"`
	// MaxElementBytes bounds one BrainView element in the streaming
	// verifier (its memory is bounded by this, not by the view).
	MaxElementBytes int64 `json:"max_element_bytes"`
}

// DefaultLimits are the exporter's defaults.
var DefaultLimits = Limits{
	MaxArchiveBytes:   1 << 30,
	MaxEntryBytes:     512 << 20,
	MaxTotalBytes:     2 << 30,
	MaxWindowBytes:    64 << 20,
	MaxStreamBytes:    2<<30 + 1<<20,
	MaxSmallFileBytes: 64 << 10,
}

// Normalize fills zero fields with defaults and clamps every budget to the
// arena contract (ODYS may be stricter, never looser).
func (l Limits) Normalize() Limits {
	def := func(v, d int64) int64 {
		if v <= 0 {
			return d
		}

		return v
	}
	l.MaxArchiveBytes = min(def(l.MaxArchiveBytes, DefaultLimits.MaxArchiveBytes), ArenaContract.MaxArchiveBytes)
	l.MaxEntryBytes = min(def(l.MaxEntryBytes, DefaultLimits.MaxEntryBytes), ArenaContract.MaxEntryBytes)
	l.MaxTotalBytes = min(def(l.MaxTotalBytes, DefaultLimits.MaxTotalBytes), ArenaContract.MaxTotalBytes)
	l.MaxWindowBytes = min(def(l.MaxWindowBytes, DefaultLimits.MaxWindowBytes), ArenaContract.MaxWindowBytes)
	l.MaxStreamBytes = def(l.MaxStreamBytes, l.MaxTotalBytes+1<<20)
	l.MaxSmallFileBytes = def(l.MaxSmallFileBytes, DefaultLimits.MaxSmallFileBytes)
	l.MaxDecodeMemory = def(l.MaxDecodeMemory, resource.Budget())
	l.MaxElementBytes = def(l.MaxElementBytes, brainplane.DefaultMaxElementBytes)

	return l
}

// Digest is one member's size and SHA-256 as it streamed past.
type Digest struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Stats are reader measurements.
type Stats struct {
	CompressedBytes   int64         `json:"compressed_bytes"`
	DecompressedBytes int64         `json:"decompressed_bytes"`
	RetainedBytes     int64         `json:"retained_bytes"`
	Elapsed           time.Duration `json:"elapsed_ns"`
}

// Verified is a fully verified archive. Every field was checked; nothing
// here is released for a refused archive.
type Verified struct {
	EpisodeID     string
	ArchiveSHA256 string
	ArchiveSize   int64
	Marker        arenafmt.CompletionMarker
	Manifest      arenafmt.Manifest
	ManifestBytes []byte
	Meta          arenafmt.Meta
	MetaBytes     []byte
	TruthSeal     string
	Truth         arenafmt.Truth
	TruthBytes    []byte
	Outcome       arenafmt.Outcome
	OutcomeFull   bool
	OutcomeBytes  []byte
	// BrainView is the decoded view when Options.BrainView is nil (small
	// views only); with a caller's sink it stays zero and the elements went
	// to the sink. The member itself is never retained.
	BrainView       brainplane.ArenaView
	BrainViewSHA256 string
	BrainViewSize   int64
	BrainViewStats  brainplane.StreamSummary
	// BrainView5s* describe the optional dual-cadence Brain member
	// brain/brainview-5s.json (a BRAIN_5S view, verified under the
	// release-candidate shape); HasBrainView5s is false for a 72427b7
	// archive, which reads exactly as before. Its elements went to
	// Options.BrainView5s; the member itself is never retained.
	HasBrainView5s    bool
	BrainView5sSHA256 string
	BrainView5sSize   int64
	BrainView5sStats  brainplane.StreamSummary
	// Digests holds every member, observation planes included.
	Digests map[string]Digest
	Stats   Stats
}

// Options tune one read.
type Options struct {
	Limits Limits
	// Observation, when set, receives each raw observation plane as it
	// streams (evaluator-only material). The bytes are unverified until
	// Open returns nil: on error the caller must discard what it received.
	Observation func(member string) io.Writer
	// BrainView, when set, receives every BrainView element as the member
	// streams through the bounded verifier; nothing is materialized. The
	// elements are unverified until Open returns nil: on error the caller
	// discards what it received. When nil, the view is collected into
	// Verified.BrainView (subject to the max_decode_memory preflight).
	BrainView brainplane.ElementSink
	// BrainView5s, when set, receives every element of the optional
	// dual-cadence member brain/brainview-5s.json as it streams through the
	// bounded verifier under the release-candidate shape (unverified until
	// Open returns nil). When nil the member is verified and discarded.
	BrainView5s brainplane.ElementSink
}

const (
	episodesDir    = "episodes"
	archiveFile    = "archive.tar.zst"
	sidecarFile    = "archive.sha256"
	markerFile     = "COMPLETE"
	finalizingFile = "FINALIZING"
)

// Open verifies the finalized archive of episode id inside store, an
// os.Root at a CP6 store root (the directory holding episodes/). It only
// opens files read-only.
func Open(store *os.Root, id string, opt Options) (*Verified, error) {
	start := time.Now()
	lim := opt.Limits.Normalize()
	if !arenafmt.ValidEpisodeID(id) {
		return nil, fail(CatInvalidID, EInvalidID, "unsafe episode id")
	}
	dir := path.Join(episodesDir, id)
	info, err := store.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fail(CatNotFinalized, ENotFinalized, "no episode directory")
	case err != nil:
		return nil, fail(CatIO, EIO, "episode directory: %v", err)
	case !info.IsDir():
		return nil, corrupt(EUnsafeMember, "episode path is not a directory")
	}
	if _, err := store.Lstat(path.Join(dir, finalizingFile)); err == nil {
		return nil, fail(CatNotFinalized, ENotFinalized, "FINALIZING guard present")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fail(CatIO, EIO, "finalizing guard: %v", err)
	}

	markerBytes, err := readSmall(store, path.Join(dir, markerFile), lim.MaxSmallFileBytes)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fail(CatNotFinalized, ENotFinalized, "no completion marker")
	}
	if err != nil {
		return nil, asMarkerErr("completion marker", err)
	}
	marker, err := arenafmt.DecodeMarker(markerBytes, id)
	if err != nil {
		return nil, fromFormat(err, EMalformedMarker)
	}
	sidecar, err := readSmall(store, path.Join(dir, sidecarFile), lim.MaxSmallFileBytes)
	if err != nil {
		return nil, asMarkerErr("sidecar", err)
	}
	m := arenafmt.SidecarPattern.FindSubmatch(sidecar)
	if m == nil {
		return nil, corrupt(EMalformedMarker, "malformed sidecar")
	}
	sidecarSHA := string(m[1])

	f, err := store.OpenFile(path.Join(dir, archiveFile), os.O_RDONLY, 0)
	if err != nil {
		return nil, corrupt(EIO, "archive: %v", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, corrupt(EUnsafeMember, "archive is not a regular file")
	}
	size := st.Size()
	if size > ArenaContract.MaxArchiveBytes {
		return nil, corrupt(ELimitExceeded, "archive too large for the arena contract")
	}
	if size > lim.MaxArchiveBytes {
		return nil, overLimit("max_archive_bytes", lim.MaxArchiveBytes, size, "compressed archive exceeds the ODYS budget")
	}
	if marker.ArchiveSHA256 != sidecarSHA || marker.ArchiveSize != size {
		return nil, corrupt(EMarkerMismatch, "archive does not match completion marker")
	}

	fileHash := sha256.New()
	counted := &countReader{r: io.LimitReader(f, size+1)}
	bvSink := opt.BrainView
	var collect *brainplane.CollectSink
	if bvSink == nil {
		collect = &brainplane.CollectSink{}
		bvSink = collect
	}
	sc := &scan{lim: lim, retain: retainMember, sink: opt.Observation, bvSink: bvSink, bvCollect: collect != nil, bv5Sink: opt.BrainView5s}
	scanErr := sc.run(io.TeeReader(counted, fileHash))
	// finish hashing whatever the scan did not consume, then decide
	if _, err := io.Copy(fileHash, counted); err != nil {
		return nil, corrupt(EIO, "archive read: %v", err)
	}
	actual := hex.EncodeToString(fileHash.Sum(nil))
	if counted.n != size || subtle.ConstantTimeCompare([]byte(actual), []byte(sidecarSHA)) != 1 {
		return nil, corrupt(EDigestMismatch, "archive SHA-256 does not match sidecar")
	}
	if scanErr != nil {
		return nil, scanErr
	}

	v := &Verified{EpisodeID: id, ArchiveSHA256: actual, ArchiveSize: size, Marker: marker, Digests: sc.digests}
	if err := v.check(id, sc.kept, sc.bv, sc.bv5, lim); err != nil {
		return nil, err
	}
	if collect != nil {
		v.BrainView = collect.View
	}
	v.Stats = Stats{CompressedBytes: size, DecompressedBytes: sc.stream, RetainedBytes: sc.retained, Elapsed: time.Since(start)}

	return v, nil
}

// readSmall reads a marker-sized file, refusing more than max bytes.
func readSmall(store *os.Root, name string, max int64) ([]byte, error) {
	f, err := store.OpenFile(name, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, overLimit("max_small_file_bytes", max, int64(len(b)), name+" exceeds the ODYS read budget")
	}

	return b, nil
}

func asMarkerErr(what string, err error) error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}

	return corrupt(EMalformedMarker, "%s: %v", what, err)
}

// fromFormat maps an arenafmt error to a typed archive error.
func fromFormat(err error, code string) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	switch {
	case errors.Is(err, arenafmt.ErrUnsupportedSchema), errors.Is(err, brainplane.ErrArenaViewSchema):
		return fail(CatUnsupported, EUnsupported, "%v", err)
	case errors.Is(err, arenafmt.ErrSealMismatch):
		return corrupt(ESealMismatch, "%v", err)
	}

	return corrupt(code, "%v", err)
}

// retainMember keeps what verification and the exporter need in memory;
// observation planes are verified by digest and streamed to the sink.
func retainMember(name string) bool {
	switch name {
	case arenafmt.EntryObsLogs, arenafmt.EntryObsMetrics, arenafmt.EntryObsTraces, arenafmt.EntryObsKubernet, arenafmt.EntryBrainView,
		arenafmt.EntryBrainView5s, arenafmt.EntryObsBrainMetrics5s:
		return false
	}

	return true
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)

	return n, err
}

// errStreamBudget marks the ODYS decompressed-stream budget.
var errStreamBudget = errors.New("archive: decompressed stream exceeds the ODYS budget")

// budgetReader fails once more than max bytes have been read.
type budgetReader struct {
	r        io.Reader
	n, max   int64
	exceeded bool
}

func (b *budgetReader) Read(p []byte) (int, error) {
	if b.n >= b.max+1 {
		b.exceeded = true

		return 0, errStreamBudget
	}
	if rem := b.max + 1 - b.n; int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := b.r.Read(p)
	b.n += int64(n)
	if b.n > b.max {
		b.exceeded = true

		return n, errStreamBudget
	}

	return n, err
}

type scan struct {
	lim     Limits
	retain  func(string) bool
	sink    func(string) io.Writer
	kept    map[string][]byte
	digests map[string]Digest
	// the BrainView member streams through the bounded verifier
	bvSink    brainplane.ElementSink
	bvCollect bool
	bv        *bvResult
	// the optional dual-cadence Brain member, verified under the
	// release-candidate shape
	bv5Sink  brainplane.ElementSink
	bv5      *bvResult
	stream   int64
	retained int64
}

// safeName mirrors episodestore.safeName.
func safeName(name string) bool {
	if name == "" || strings.ContainsAny(name, "\x00\\") || path.IsAbs(name) || path.Clean(name) != name {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == ".." || part == "." || part == "" {
			return false
		}
	}

	return true
}

// run mirrors episodestore.scanArchive under both the arena contract and
// the ODYS budgets.
func (s *scan) run(r io.Reader) (err error) {
	zr, zerr := zstd.NewReader(r,
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderMaxWindow(uint64(s.lim.MaxWindowBytes)),
		zstd.WithDecoderMaxMemory(uint64(s.lim.MaxWindowBytes)*2))
	if zerr != nil {
		return corrupt(ECorruptStream, "zstd: %v", zerr)
	}
	defer zr.Close()

	arenaLimited := &io.LimitedReader{R: zr, N: ArenaContract.MaxTotalBytes + 1}
	budget := &budgetReader{r: arenaLimited, max: s.lim.MaxStreamBytes}
	defer func() { s.stream = budget.n }()
	streamErr := func(what string, e error) *Error {
		switch {
		case budget.exceeded || errors.Is(e, errStreamBudget):
			return overLimit("max_stream_bytes", s.lim.MaxStreamBytes, budget.n, "decompressed stream exceeds the ODYS budget")
		case errors.Is(e, zstd.ErrWindowSizeExceeded) || errors.Is(e, zstd.ErrDecoderSizeExceeded):
			if s.lim.MaxWindowBytes < ArenaContract.MaxWindowBytes {
				return overLimit("max_window_bytes", s.lim.MaxWindowBytes, 0, "zstd window exceeds the ODYS budget")
			}

			return corrupt(ECorruptStream, "%s: %v", what, e)
		case errors.Is(e, io.ErrUnexpectedEOF):
			return corrupt(ETruncated, "%s: %v", what, e)
		}

		return corrupt(ECorruptStream, "%s: %v", what, e)
	}

	tr := tar.NewReader(budget)
	s.kept = map[string][]byte{}
	s.digests = map[string]Digest{}
	prev := ""
	var total int64
	buf := make([]byte, 64<<10)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return streamErr("tar", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			return corrupt(EUnsafeMember, "member %q is not a regular file (type %q)", hdr.Name, hdr.Typeflag)
		}
		if hdr.Linkname != "" {
			return corrupt(EUnsafeMember, "member %q carries a link target", hdr.Name)
		}
		if !safeName(hdr.Name) {
			return corrupt(EUnsafeMember, "unsafe member name %q", hdr.Name)
		}
		if _, dup := s.digests[hdr.Name]; dup {
			return corrupt(EMemberOrder, "duplicate member %q", hdr.Name)
		}
		if hdr.Name <= prev {
			return corrupt(EMemberOrder, "member %q out of canonical order", hdr.Name)
		}
		prev = hdr.Name
		if hdr.Name != arenafmt.EntryManifest {
			if _, ok := arenafmt.MemberTable[hdr.Name]; !ok {
				return corrupt(EUnknownMember, "unknown member %q", hdr.Name)
			}
		}
		if hdr.Size < 0 || hdr.Size > ArenaContract.MaxEntryBytes {
			return corrupt(ELimitExceeded, "member %q size %d out of range", hdr.Name, hdr.Size)
		}
		if total += hdr.Size; total > ArenaContract.MaxTotalBytes {
			return corrupt(ELimitExceeded, "archive content too large")
		}
		if hdr.Size > s.lim.MaxEntryBytes {
			return overLimit("max_entry_bytes", s.lim.MaxEntryBytes, hdr.Size, fmt.Sprintf("member %q exceeds the ODYS budget", hdr.Name))
		}
		if total > s.lim.MaxTotalBytes {
			return overLimit("max_total_bytes", s.lim.MaxTotalBytes, total, "archive content exceeds the ODYS budget")
		}

		if hdr.Name == arenafmt.EntryBrainView && s.bvCollect {
			if need := hdr.Size * resource.Amplification; need > s.lim.MaxDecodeMemory {
				return overLimit("max_decode_memory", s.lim.MaxDecodeMemory, need,
					fmt.Sprintf("decoding %q (%d bytes) needs an estimated %d bytes", hdr.Name, hdr.Size, need))
			}
		}
		h := sha256.New()
		var sink io.Writer = h
		var body *bytes.Buffer
		keep := hdr.Name == arenafmt.EntryManifest || s.retain(hdr.Name)
		switch {
		case keep:
			body = bytes.NewBuffer(make([]byte, 0, hdr.Size))
			sink = io.MultiWriter(h, body)
		case hdr.Name == arenafmt.EntryBrainView || hdr.Name == arenafmt.EntryBrainView5s:
			shape, bsink := brainplane.ShapeArena72427b7, s.bvSink
			if hdr.Name == arenafmt.EntryBrainView5s {
				shape, bsink = brainplane.ShapeRC5S, s.bv5Sink
			}
			pw, done := s.verifyBrainView(shape, bsink)
			sink = io.MultiWriter(h, pw)
			n, err := io.CopyBuffer(sink, io.LimitReader(tr, hdr.Size+1), buf)
			pw.Close()
			if hdr.Name == arenafmt.EntryBrainView5s {
				s.bv5 = <-done
			} else {
				s.bv = <-done
			}
			if err != nil {
				return streamErr(fmt.Sprintf("member %q", hdr.Name), err)
			}
			if n != hdr.Size {
				return corrupt(ETruncated, "member %q truncated", hdr.Name)
			}
			s.digests[hdr.Name] = Digest{Size: n, SHA256: hexSum(h)}

			continue
		case s.sink != nil:
			if w := s.sink(hdr.Name); w != nil {
				sink = io.MultiWriter(h, w)
			}
		}
		n, err := io.CopyBuffer(sink, io.LimitReader(tr, hdr.Size+1), buf)
		if err != nil {
			return streamErr(fmt.Sprintf("member %q", hdr.Name), err)
		}
		if n != hdr.Size {
			return corrupt(ETruncated, "member %q truncated", hdr.Name)
		}
		s.digests[hdr.Name] = Digest{Size: n, SHA256: hexSum(h)}
		if keep {
			s.kept[hdr.Name] = body.Bytes()
			s.retained += n
		}
	}
	// after the tar end marker only zero padding may follow; checked in
	// fixed chunks (never read into memory whole)
	for {
		n, err := budget.Read(buf)
		for _, b := range buf[:n] {
			if b != 0 {
				return corrupt(ETrailingData, "data after the tar end marker")
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return streamErr("trailing stream", err)
		}
	}
}

func hexSum(h hash.Hash) string { return hex.EncodeToString(h.Sum(nil)) }

// bvResult is the streaming verifier's verdict on the BrainView member.
type bvResult struct {
	sum brainplane.StreamSummary
	err error
}

// verifyBrainView starts the bounded verifier on a pipe under the rules of
// shape; the member is written to the returned writer, and the verdict
// arrives on done once the writer is closed. The verifier always drains the
// pipe, so the scan never blocks on it. A nil sink verifies only.
func (s *scan) verifyBrainView(shape brainplane.ViewShape, sink brainplane.ElementSink) (*io.PipeWriter, chan *bvResult) {
	pr, pw := io.Pipe()
	done := make(chan *bvResult, 1)
	if sink == nil {
		sink = brainplane.DiscardSink{}
	}
	go func() {
		sum, err := brainplane.VerifyArenaStreamShape(pr, sink, s.lim.MaxElementBytes, shape)
		_, _ = io.Copy(io.Discard, pr)
		done <- &bvResult{sum: sum, err: err}
	}()

	return pw, done
}

// check mirrors verified.checkManifest and verified.checkContent.
func (v *Verified) check(id string, kept map[string][]byte, bv, bv5 *bvResult, lim Limits) error {
	mb, ok := kept[arenafmt.EntryManifest]
	if !ok {
		return corrupt(EManifestMismatch, "missing manifest")
	}
	man, err := arenafmt.DecodeManifest(mb, id)
	if err != nil {
		return fromFormat(err, ENonCanonical)
	}
	listed := map[string]bool{}
	for _, e := range man.Entries {
		listed[e.Path] = true
		d, present := v.Digests[e.Path]
		if !present {
			return corrupt(EManifestMismatch, "manifest entry %q has no member", e.Path)
		}
		if d.Size != e.Size || d.SHA256 != e.SHA256 {
			return corrupt(EManifestMismatch, "manifest entry %q does not match member", e.Path)
		}
	}
	for name := range v.Digests {
		if name != arenafmt.EntryManifest && !listed[name] {
			return corrupt(EManifestMismatch, "member %q is not in the manifest", name)
		}
	}
	for name, spec := range arenafmt.MemberTable {
		if spec.Required && !listed[name] {
			return corrupt(EManifestMismatch, "missing mandatory entry %q", name)
		}
	}
	// dual-cadence: the 5 s view and its raw record, both or neither
	// (episodestore checkBrainPlane5s)
	if !arenafmt.BrainPlane5sPaired(func(n string) bool { return listed[n] }) {
		return corrupt(EManifestMismatch, "brain plane: brainview-5s and its raw record must be archived together")
	}
	v.Manifest, v.ManifestBytes = man, mb

	seal := string(kept[arenafmt.EntryTruthSeal])
	if !arenafmt.ValidSeal(seal) {
		return corrupt(ESealMismatch, "truth seal grammar")
	}
	if man.TruthSeal != seal {
		return corrupt(ESealMismatch, "manifest truth seal differs from the sealed entry")
	}
	truth, err := arenafmt.VerifyTruth(kept[arenafmt.EntryTruth], seal)
	if err != nil {
		return fromFormat(err, ENonCanonical)
	}
	if truth.EpisodeID != id {
		return corrupt(EManifestMismatch, "truth belongs to another episode")
	}
	v.TruthSeal, v.Truth, v.TruthBytes = seal, truth, kept[arenafmt.EntryTruth]

	outcome, full, err := arenafmt.DecodeOutcome(kept[arenafmt.EntryOutcome], seal)
	if err != nil {
		return fromFormat(err, ENonCanonical)
	}
	v.Outcome, v.OutcomeFull, v.OutcomeBytes = outcome, full, kept[arenafmt.EntryOutcome]

	meta, err := arenafmt.DecodeMeta(kept[arenafmt.EntryMeta], id)
	if err != nil {
		return fromFormat(err, ENonCanonical)
	}
	v.Meta, v.MetaBytes = meta, kept[arenafmt.EntryMeta]

	// the streamed verdict applies here, where the whole-view decode did
	if bv == nil { // no BrainView member: the verdict on empty input
		sum, err := brainplane.VerifyArenaStream(bytes.NewReader(nil), nil, lim.MaxElementBytes)
		bv = &bvResult{sum: sum, err: err}
	}
	if errors.Is(bv.err, brainplane.ErrElementTooLarge) {
		return overLimit("max_element_bytes", lim.MaxElementBytes, bv.sum.MaxElement, "a BrainView element exceeds the streaming element budget")
	}
	if bv.err != nil {
		return fromFormat(bv.err, ENonCanonical)
	}
	v.BrainViewSHA256, v.BrainViewSize, v.BrainViewStats = bv.sum.SHA256, bv.sum.Bytes, bv.sum

	// the optional BRAIN_5S member: a canonical, valid view under the
	// release-candidate shape, as arena's writer and BrainView5sJSON require
	if listed[arenafmt.EntryBrainView5s] {
		if bv5 == nil {
			return corrupt(EManifestMismatch, "manifest entry %q has no member", arenafmt.EntryBrainView5s)
		}
		if errors.Is(bv5.err, brainplane.ErrElementTooLarge) {
			return overLimit("max_element_bytes", lim.MaxElementBytes, bv5.sum.MaxElement, "a brainview-5s element exceeds the streaming element budget")
		}
		if bv5.err != nil {
			return fromFormat(fmt.Errorf("brainview-5s: %w", bv5.err), ENonCanonical)
		}
		d := v.Digests[arenafmt.EntryBrainView5s]
		if bv5.sum.SHA256 != d.SHA256 || bv5.sum.Bytes != d.Size {
			return corrupt(EManifestMismatch, "brainview-5s verifier digest differs from the member digest")
		}
		v.HasBrainView5s = true
		v.BrainView5sSHA256, v.BrainView5sSize, v.BrainView5sStats = bv5.sum.SHA256, bv5.sum.Bytes, bv5.sum
	}

	return nil
}
