package campaignrun

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// LedgerSchema names the campaign ledger records.
const LedgerSchema = "arena.factory.campaign-ledger.v1"

// Ledger record kinds.
const (
	KindCampaignInit     = "CAMPAIGN_INIT"
	KindAuthorized       = "AUTHORIZED"
	KindSelected         = "GENERATION_SELECTED"
	KindPlanned          = "GENERATION_PLANNED"
	KindPreflightOK      = "PREFLIGHT_OK"
	KindStart            = "GENERATION_START"
	KindObservation      = "OBSERVATION"
	KindEpisodeReturned  = "EPISODE_RETURNED"
	KindArchiveVerified  = "ARCHIVE_VERIFIED"
	KindCleanupVerified  = "CLEANUP_VERIFIED"
	KindAdmission        = "ADMISSION_RECORDED"
	KindDQVerified       = "DQ_VERIFIED"
	KindPostflightOK     = "POSTFLIGHT_OK"
	KindClosed           = "GENERATION_CLOSED"
	KindSkipped          = "GENERATION_SKIPPED"
	KindStop             = "STOP"
	KindResume           = "RESUME"
	KindBlockComplete    = "BLOCK_COMPLETE"
	KindCampaignComplete = "CAMPAIGN_COMPLETE"
)

var knownKinds = map[string]bool{
	KindCampaignInit: true, KindAuthorized: true, KindSelected: true, KindPlanned: true, KindPreflightOK: true,
	KindStart: true, KindObservation: true, KindEpisodeReturned: true, KindArchiveVerified: true, KindCleanupVerified: true,
	KindAdmission: true, KindDQVerified: true, KindPostflightOK: true, KindClosed: true, KindSkipped: true,
	KindStop: true, KindResume: true, KindBlockComplete: true, KindCampaignComplete: true,
}

// Entry is one ledger line.
type Entry struct {
	Schema     string          `json:"schema"`
	Seq        int64           `json:"seq"`
	PrevSHA256 string          `json:"prev_sha256"`
	At         time.Time       `json:"at"`
	Mode       string          `json:"mode"`
	Kind       string          `json:"kind"`
	Generation int64           `json:"generation"`
	Record     json.RawMessage `json:"record"`
}

// Modes: a dry-run ledger can never be extended by a live controller and
// vice versa.
const (
	ModeLive   = "LIVE"
	ModeDryRun = "DRY_RUN"
)

var genesis = strings.Repeat("0", 64)

// ErrLedger reports a broken ledger (rule H29).
var ErrLedger = errors.New("campaignrun: ledger integrity failed")

// Ledger is the append-only, hash-chained campaign ledger. The file is the
// only authority for campaign state.
type Ledger struct {
	path    string
	mode    string
	entries []Entry
	lastSHA string
}

// OpenLedger reads and verifies the ledger at path (absent = empty). Every
// line must decode strictly, carry the next seq and the SHA-256 of the
// previous line, a known kind and the controller's mode.
func OpenLedger(path, mode string) (*Ledger, error) {
	if mode != ModeLive && mode != ModeDryRun {
		return nil, fmt.Errorf("%w: mode %q", ErrLedger, mode)
	}
	l := &Ledger{path: path, mode: mode, lastSHA: genesis}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrLedger, err)
	}
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		return nil, fmt.Errorf("%w: last record is truncated (no newline)", ErrLedger)
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		var e Entry
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil {
			return nil, fmt.Errorf("%w: seq %d: %v", ErrLedger, len(l.entries), err)
		}
		switch {
		case e.Schema != LedgerSchema:
			return nil, fmt.Errorf("%w: seq %d schema %q", ErrLedger, len(l.entries), e.Schema)
		case e.Seq != int64(len(l.entries)):
			return nil, fmt.Errorf("%w: seq %d where %d was expected", ErrLedger, e.Seq, len(l.entries))
		case e.PrevSHA256 != l.lastSHA:
			return nil, fmt.Errorf("%w: seq %d breaks the hash chain", ErrLedger, e.Seq)
		case !knownKinds[e.Kind]:
			return nil, fmt.Errorf("%w: seq %d unknown kind %q", ErrLedger, e.Seq, e.Kind)
		case e.Mode != mode:
			return nil, fmt.Errorf("%w: seq %d is a %s record; this controller is %s", ErrLedger, e.Seq, e.Mode, mode)
		}
		sum := sha256.Sum256(line)
		l.lastSHA = hex.EncodeToString(sum[:])
		l.entries = append(l.entries, e)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrLedger, err)
	}

	return l, nil
}

// Entries returns a copy of the verified entries.
func (l *Ledger) Entries() []Entry { return append([]Entry(nil), l.entries...) }

// HeadSHA256 is the SHA-256 of the last line (genesis when empty).
func (l *Ledger) HeadSHA256() string { return l.lastSHA }

// Len is the number of entries.
func (l *Ledger) Len() int { return len(l.entries) }

// Append writes one record durably (O_APPEND, fsync).
func (l *Ledger) Append(kind string, generation int64, record any, at time.Time) (Entry, error) {
	if !knownKinds[kind] {
		return Entry{}, fmt.Errorf("%w: unknown kind %q", ErrLedger, kind)
	}
	rec, err := json.Marshal(record)
	if err != nil {
		return Entry{}, err
	}
	e := Entry{Schema: LedgerSchema, Seq: int64(len(l.entries)), PrevSHA256: l.lastSHA, At: at.UTC(), Mode: l.mode,
		Kind: kind, Generation: generation, Record: rec}
	line, err := json.Marshal(e)
	if err != nil {
		return Entry{}, err
	}
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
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

	return e, nil
}

// Decode decodes an entry's record into v.
func (e Entry) Decode(v any) error { return json.Unmarshal(e.Record, v) }
