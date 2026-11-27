package productionrun

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// LedgerSchema names the production ledger records.
const LedgerSchema = "arena.factory.production-ledger.v1"

// Ledger record kinds.
const (
	KindSegmentOpen        = "SEGMENT_OPEN"
	KindProductionInit     = "PRODUCTION_INIT"
	KindAuthorized         = "AUTHORIZED"
	KindEpochSealed        = "EPOCH_SEALED"
	KindSlotSelected       = "SLOT_SELECTED"
	KindPlanned            = "SLOT_PLANNED"
	KindPreflightOK        = "PREFLIGHT_OK"
	KindStart              = "EPISODE_START"
	KindObservation        = "OBSERVATION"
	KindEpisodeReturned    = "EPISODE_RETURNED"
	KindArchiveVerified    = "ARCHIVE_VERIFIED"
	KindCleanupVerified    = "CLEANUP_VERIFIED"
	KindAdmission          = "ADMISSION_RECORDED"
	KindTruthRecorded      = "EVALUATOR_TRUTH_RECORDED"
	KindDQVerified         = "DQ_VERIFIED"
	KindPostflightOK       = "POSTFLIGHT_OK"
	KindClosed             = "GENERATION_CLOSED"
	KindDiskWarning        = "DISK_WARNING"
	KindStopRequestHonored = "STOP_REQUEST_HONORED"
	KindStop               = "STOP"
	KindResume             = "RESUME"
	KindCredentialAudit    = "GATE_A_CREDENTIAL_AUDIT"
	// D9 kinds.
	KindGateAStarted   = "GATE_A_STARTED"
	KindGateAVerdict   = "GATE_A_VERDICT"
	KindGateAAdmitted  = "GATE_A_ADMITTED"
	KindQuiescence     = "GATE_A_QUIESCENCE"
	KindStageSealed    = "STAGE_SEALED"
	KindExternalDQ     = "EXTERNAL_DQ_VERDICT"
	KindUploadVerified = "UPLOAD_VERIFIED"
	// KindGateARegistryHead is the external witness of the Gate-A attempt
	// registry head (D9-010), written by gatea-run in its witness ledger.
	KindGateARegistryHead = "GATE_A_REGISTRY_HEAD"
	// C14-COMPOUND: member B's Gate-A stage of a compound slot (pilot
	// authority revision 4 only; never written for any other slot).
	KindGateABStarted  = "GATE_A_B_STARTED"
	KindGateABVerdict  = "GATE_A_B_VERDICT"
	KindGateABAdmitted = "GATE_A_B_ADMITTED"
)

var knownKinds = map[string]bool{
	KindSegmentOpen: true, KindProductionInit: true, KindAuthorized: true, KindEpochSealed: true, KindSlotSelected: true,
	KindPlanned: true, KindPreflightOK: true, KindStart: true, KindObservation: true, KindEpisodeReturned: true,
	KindArchiveVerified: true, KindCleanupVerified: true, KindAdmission: true, KindTruthRecorded: true, KindDQVerified: true,
	KindPostflightOK: true, KindClosed: true, KindDiskWarning: true, KindStopRequestHonored: true, KindStop: true, KindResume: true,
	KindCredentialAudit: true, KindGateAStarted: true, KindGateAVerdict: true, KindGateAAdmitted: true, KindQuiescence: true,
	KindStageSealed: true, KindExternalDQ: true, KindUploadVerified: true, KindGateARegistryHead: true,
	KindGateABStarted: true, KindGateABVerdict: true, KindGateABAdmitted: true,
}

// Modes: a dry-run ledger is never extended by a live controller.
const (
	ModeLive   = "LIVE"
	ModeDryRun = "DRY_RUN"
)

var genesis = strings.Repeat("0", 64)

// ErrLedger reports a broken ledger (H29).
var ErrLedger = errors.New("productionrun: ledger integrity failed")

// Entry is one ledger line.
type Entry struct {
	Schema     string          `json:"schema"`
	Seq        int64           `json:"seq"`
	PrevSHA256 string          `json:"prev_sha256"`
	At         time.Time       `json:"at"`
	Mode       string          `json:"mode"`
	Segment    int64           `json:"segment"`
	Kind       string          `json:"kind"`
	Sequence   int64           `json:"sequence"`
	Record     json.RawMessage `json:"record"`
}

// Decode decodes the entry's record.
func (e Entry) Decode(v any) error { return json.Unmarshal(e.Record, v) }

// SegmentOpenRecord opens a segment: it names its epoch and the head of the
// previous segment, so the chain spans segment files.
type SegmentOpenRecord struct {
	Segment          int64  `json:"segment"`
	PriorSegmentHead string `json:"prior_segment_head_sha256"`
}

var segmentPattern = regexp.MustCompile(`^E([0-9]{4,})\.jsonl$`)

// Ledger is the segmented, append-only, hash-chained production ledger:
// ledger/E0001.jsonl, E0002.jsonl, ... one chain across the files. It is
// the only authority for production state.
type Ledger struct {
	dir     string
	mode    string
	entries []Entry
	shas    []string // SHA-256 of each entry's line
	lastSHA string
	segment int64
}

// SegmentPath is the file of one segment.
func SegmentPath(dir string, segment int64) string {
	return filepath.Join(dir, fmt.Sprintf("E%04d.jsonl", segment))
}

// OpenLedger reads and verifies every segment under dir (none = empty).
// Segments must be contiguous from E0001; each must start with its
// SEGMENT_OPEN record naming the previous segment's head; every line must
// decode strictly, carry the next seq, the previous line's SHA-256, a known
// kind, its segment and the controller's mode; a truncated last line fails.
func OpenLedger(dir, mode string) (*Ledger, error) {
	if mode != ModeLive && mode != ModeDryRun {
		return nil, fmt.Errorf("%w: mode %q", ErrLedger, mode)
	}
	l := &Ledger{dir: dir, mode: mode, lastSHA: genesis}
	names, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrLedger, err)
	}
	var segs []int64
	for _, n := range names {
		m := segmentPattern.FindStringSubmatch(n.Name())
		if m == nil || n.IsDir() {
			continue
		}
		var s int64
		fmt.Sscanf(m[1], "%d", &s)
		segs = append(segs, s)
	}
	sort.Slice(segs, func(i, j int) bool { return segs[i] < segs[j] })
	for i, s := range segs {
		if s != int64(i+1) {
			return nil, fmt.Errorf("%w: segments %v are not contiguous from E0001", ErrLedger, segs)
		}
		if err := l.readSegment(s); err != nil {
			return nil, err
		}
	}

	return l, nil
}

func (l *Ledger) readSegment(s int64) error {
	raw, err := os.ReadFile(SegmentPath(l.dir, s))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrLedger, err)
	}
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		return fmt.Errorf("%w: segment E%04d is empty or its last record is truncated", ErrLedger, s)
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	first := true
	for sc.Scan() {
		line := sc.Bytes()
		var e Entry
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil {
			return fmt.Errorf("%w: seq %d: %v", ErrLedger, len(l.entries), err)
		}
		switch {
		case e.Schema != LedgerSchema:
			return fmt.Errorf("%w: seq %d schema %q", ErrLedger, len(l.entries), e.Schema)
		case e.Seq != int64(len(l.entries)):
			return fmt.Errorf("%w: seq %d where %d was expected", ErrLedger, e.Seq, len(l.entries))
		case e.PrevSHA256 != l.lastSHA:
			return fmt.Errorf("%w: seq %d breaks the hash chain", ErrLedger, e.Seq)
		case !knownKinds[e.Kind]:
			return fmt.Errorf("%w: seq %d unknown kind %q", ErrLedger, e.Seq, e.Kind)
		case e.Mode != l.mode:
			return fmt.Errorf("%w: seq %d is a %s record; this controller is %s", ErrLedger, e.Seq, e.Mode, l.mode)
		case e.Segment != s:
			return fmt.Errorf("%w: seq %d names segment %d inside E%04d", ErrLedger, e.Seq, e.Segment, s)
		case first && e.Kind != KindSegmentOpen:
			return fmt.Errorf("%w: segment E%04d does not open with %s", ErrLedger, s, KindSegmentOpen)
		case !first && e.Kind == KindSegmentOpen:
			return fmt.Errorf("%w: seq %d reopens segment E%04d", ErrLedger, e.Seq, s)
		}
		if first {
			var o SegmentOpenRecord
			if err := e.Decode(&o); err != nil || o.Segment != s || o.PriorSegmentHead != l.lastSHA {
				return fmt.Errorf("%w: segment E%04d open record %+v", ErrLedger, s, o)
			}
			first = false
		}
		sum := sha256.Sum256(line)
		l.lastSHA = hex.EncodeToString(sum[:])
		l.entries = append(l.entries, e)
		l.shas = append(l.shas, l.lastSHA)
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%w: %v", ErrLedger, err)
	}
	l.segment = s

	return nil
}

// Entries returns a copy of the verified entries.
func (l *Ledger) Entries() []Entry { return append([]Entry(nil), l.entries...) }

// HeadSHA256 is the SHA-256 of the last line.
func (l *Ledger) HeadSHA256() string { return l.lastSHA }

// Len is the number of entries.
func (l *Ledger) Len() int { return len(l.entries) }

// Segment is the current (last) segment, 0 when empty.
func (l *Ledger) Segment() int64 { return l.segment }

// OpenSegment starts segment s (the next one) with its SEGMENT_OPEN record.
func (l *Ledger) OpenSegment(s int64, at time.Time) error {
	if s != l.segment+1 {
		return fmt.Errorf("%w: segment E%04d after E%04d", ErrLedger, s, l.segment)
	}
	if err := os.MkdirAll(l.dir, 0o700); err != nil {
		return err
	}
	prev := l.segment
	l.segment = s
	if _, err := l.append(KindSegmentOpen, 0, SegmentOpenRecord{Segment: s, PriorSegmentHead: l.lastSHA}, at); err != nil {
		l.segment = prev

		return err
	}

	return nil
}

// Append writes one record durably (O_APPEND, fsync) to the current segment.
func (l *Ledger) Append(kind string, sequence int64, record any, at time.Time) (Entry, error) {
	if kind == KindSegmentOpen {
		return Entry{}, fmt.Errorf("%w: segments are opened with OpenSegment", ErrLedger)
	}
	if l.segment == 0 {
		return Entry{}, fmt.Errorf("%w: no open segment", ErrLedger)
	}

	return l.append(kind, sequence, record, at)
}

func (l *Ledger) append(kind string, sequence int64, record any, at time.Time) (Entry, error) {
	if !knownKinds[kind] {
		return Entry{}, fmt.Errorf("%w: unknown kind %q", ErrLedger, kind)
	}
	rec, err := json.Marshal(record)
	if err != nil {
		return Entry{}, err
	}
	e := Entry{Schema: LedgerSchema, Seq: int64(len(l.entries)), PrevSHA256: l.lastSHA, At: at.UTC(), Mode: l.mode,
		Segment: l.segment, Kind: kind, Sequence: sequence, Record: rec}
	line, err := json.Marshal(e)
	if err != nil {
		return Entry{}, err
	}
	f, err := os.OpenFile(SegmentPath(l.dir, l.segment), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return Entry{}, err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()

		return Entry{}, err
	}
	if err := f.Sync(); err != nil {
		f.Close()

		return Entry{}, err
	}
	if err := f.Close(); err != nil {
		return Entry{}, err
	}
	sum := sha256.Sum256(line)
	l.lastSHA = hex.EncodeToString(sum[:])
	l.entries = append(l.entries, e)
	l.shas = append(l.shas, l.lastSHA)

	return e, nil
}

// EntrySHA256 is the SHA-256 of entry seq's line, if the ledger holds it.
func (l *Ledger) EntrySHA256(seq int64) (string, bool) {
	if seq < 0 || seq >= int64(len(l.shas)) {
		return "", false
	}

	return l.shas[seq], true
}
