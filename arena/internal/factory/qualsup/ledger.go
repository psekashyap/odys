package qualsup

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
	"sort"
	"time"
)

// LedgerSchema is one supervisor ledger line.
const LedgerSchema = "arena.day9.qualification-ledger.v1"

// Ledger kinds.
const (
	KindCampaignStarted = "CAMPAIGN_STARTED"
	KindPreflight       = "PREFLIGHT"
	KindCaseStarted     = "CASE_STARTED"
	KindCaseExited      = "CASE_EXITED"
	KindCaseClassified  = "CASE_CLASSIFIED"
	KindCleanupChecked  = "CLEANUP_CHECKED"
	KindRecoveryAttempt = "RECOVERY_ATTEMPT"
	KindCustody         = "CUSTODY_COMPLETED"
	KindCaseSealed      = "CASE_SEALED"
	KindAdvance         = "ADVANCE"
	KindHalt            = "HALT"
	KindQuarantine      = "QUARANTINE"
	KindCampaignEnded   = "CAMPAIGN_ENDED"
)

// Entry is one ledger line. PreviousSHA256 chains it to the line before.
type Entry struct {
	Schema         string          `json:"schema"`
	Seq            int64           `json:"seq"`
	At             time.Time       `json:"at"`
	Kind           string          `json:"kind"`
	CaseID         string          `json:"case_id,omitempty"`
	Data           json.RawMessage `json:"data"`
	PreviousSHA256 string          `json:"previous_sha256"`
}

// LedgerFile / HeadFile are the campaign ledger and its head anchor (R5-F3):
// the anchor records the last line's sequence and chain hash, so deleting
// whole trailing lines (a HALT, a QUARANTINE) is detected. A same-UID
// writer can rewrite both; an external witness is a separate gate.
const (
	LedgerFile = "QUALIFICATION-LEDGER.jsonl"
	HeadFile   = "QUALIFICATION-LEDGER.HEAD.json"
)

type headAnchor struct {
	Seq  int64  `json:"seq"`
	Head string `json:"head_sha256"`
}

// Ledger is the supervisor's append-only, hash-chained record.
type Ledger struct {
	dir     string
	path    string
	head    string
	seq     int64
	entries []Entry
}

// ErrLedger reports a ledger that does not replay.
var ErrLedger = errors.New("qualsup: ledger integrity")

func lineSHA(line []byte) string { s := sha256.Sum256(line); return hex.EncodeToString(s[:]) }

// OpenLedger opens (or creates) the campaign ledger for the supervisor and
// verifies its chain; it completes an interrupted append's anchor.
func OpenLedger(dir string) (*Ledger, error) { return openLedger(dir, true) }

// OpenLedgerReadOnly verifies the ledger by the same rules and writes
// nothing (qual-status, qual-check and Preflight are read-only).
func OpenLedgerReadOnly(dir string) (*Ledger, error) { return openLedger(dir, false) }

func openLedger(dir string, write bool) (*Ledger, error) {
	if write {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
	}
	l := &Ledger{dir: dir, path: filepath.Join(dir, LedgerFile)}
	var anchor *headAnchor
	if raw, err := os.ReadFile(filepath.Join(dir, HeadFile)); err == nil {
		var h headAnchor
		if json.Unmarshal(raw, &h) != nil {
			return nil, fmt.Errorf("%w: unreadable head anchor", ErrLedger)
		}
		anchor = &h
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	raw, err := os.ReadFile(l.path)
	if errors.Is(err, os.ErrNotExist) {
		if anchor != nil && anchor.Seq > 0 {
			return nil, fmt.Errorf("%w: the head anchor records %d entries but the ledger is absent", ErrLedger, anchor.Seq)
		}

		return l, nil
	}
	if err != nil {
		return nil, err
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 1<<16), 1<<24)
	prevHead := ""
	for sc.Scan() {
		line := sc.Bytes()
		var e Entry
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&e); err != nil {
			return nil, fmt.Errorf("%w: line %d: %v", ErrLedger, l.seq+1, err)
		}
		if e.Schema != LedgerSchema || e.Seq != l.seq+1 || e.PreviousSHA256 != l.head {
			return nil, fmt.Errorf("%w: line %d breaks the chain", ErrLedger, l.seq+1)
		}
		l.entries = append(l.entries, e)
		prevHead = l.head
		l.seq, l.head = e.Seq, lineSHA(append(append([]byte{}, line...), '\n'))
	}
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		return nil, fmt.Errorf("%w: truncated last line", ErrLedger)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	// R5b-N1: an append is the fsynced line, then the anchor. A crash between
	// the two leaves exactly one extra, correctly chained entry: accept it and
	// complete the anchor. Anything else (entries removed, more than one
	// extra, an anchor that is not the chain's previous head) refuses.
	interrupted := (anchor == nil && l.seq == 1) || (anchor != nil && anchor.Seq == l.seq-1 && anchor.Head == prevHead)
	if interrupted {
		if !write {
			return l, nil
		}

		return l, l.writeAnchor()
	}
	if l.seq > 0 && (anchor == nil || anchor.Seq != l.seq || anchor.Head != l.head) {
		return nil, fmt.Errorf("%w: the ledger (%d entries) does not match its head anchor %+v (trailing entries removed or appended outside the supervisor)", ErrLedger, l.seq, anchor)
	}

	return l, nil
}

// Append writes one entry (fsynced) and returns it.
func (l *Ledger) Append(at time.Time, kind, caseID string, data any) (Entry, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return Entry{}, err
	}
	e := Entry{Schema: LedgerSchema, Seq: l.seq + 1, At: at.UTC(), Kind: kind, CaseID: caseID, Data: raw, PreviousSHA256: l.head}
	line, err := json.Marshal(e)
	if err != nil {
		return Entry{}, err
	}
	line = append(line, '\n')
	f, err := os.OpenFile(l.path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return Entry{}, err
	}
	if _, err := f.Write(line); err != nil {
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
	l.entries = append(l.entries, e)
	l.seq, l.head = e.Seq, lineSHA(line)

	return e, l.writeAnchor()
}

// writeAnchor replaces the head anchor atomically (fsynced temp + rename).
func (l *Ledger) writeAnchor() error {
	raw, _ := json.Marshal(headAnchor{Seq: l.seq, Head: l.head})
	tmp := filepath.Join(l.dir, HeadFile+".tmp")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		f.Close()

		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()

		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	return os.Rename(tmp, filepath.Join(l.dir, HeadFile))
}

// Entries returns the replayed entries.
func (l *Ledger) Entries() []Entry { return append([]Entry(nil), l.entries...) }

// Head is the chain head.
func (l *Ledger) Head() string { return l.head }

// CaseProgress is what the ledger says about one case.
type CaseProgress struct {
	Started, Exited, Classified, Sealed, Advanced bool
	Outcome                                       string
	RecoveryAttempts                              int
}

// Progress is the campaign as the ledger records it.
type Progress struct {
	ManifestSHA256 string
	Started        time.Time
	Cases          map[string]*CaseProgress
	Halted         *HaltRecord
	Quarantined    bool
	Ended          bool
	Aborts         int
	// Consecutive counters (reset by an outcome of another kind).
	EngineeringStreak, AdmissionStreak int
}

// HaltRecord is why the campaign stopped.
type HaltRecord struct {
	Reason string `json:"reason"`
	CaseID string `json:"case_id,omitempty"`
}

// Replay derives the campaign progress from the ledger.
func (l *Ledger) Replay() (Progress, error) {
	p := Progress{Cases: map[string]*CaseProgress{}}
	get := func(id string) *CaseProgress {
		if p.Cases[id] == nil {
			p.Cases[id] = &CaseProgress{}
		}

		return p.Cases[id]
	}
	for _, e := range l.entries {
		switch e.Kind {
		case KindCampaignStarted:
			var r struct {
				ManifestSHA256 string `json:"manifest_sha256"`
			}
			if err := json.Unmarshal(e.Data, &r); err != nil || (p.ManifestSHA256 != "" && p.ManifestSHA256 != r.ManifestSHA256) {
				return p, fmt.Errorf("%w: the ledger belongs to another manifest", ErrLedger)
			}
			if p.ManifestSHA256 == "" {
				p.ManifestSHA256, p.Started = r.ManifestSHA256, e.At
			}
		case KindCaseStarted:
			c := get(e.CaseID)
			if c.Started {
				return p, fmt.Errorf("%w: case %s started twice", ErrLedger, e.CaseID)
			}
			c.Started = true
		case KindCaseExited:
			get(e.CaseID).Exited = true
		case KindCaseClassified:
			var r Classification
			if err := json.Unmarshal(e.Data, &r); err != nil {
				return p, fmt.Errorf("%w: %v", ErrLedger, err)
			}
			c := get(e.CaseID)
			c.Classified, c.Outcome = true, r.Outcome
			switch {
			case r.Outcome == OutcomeAbort:
				p.Aborts++
			case r.Outcome == OutcomeEngineeringFail:
				p.EngineeringStreak++
				p.AdmissionStreak = 0
			case r.Outcome == OutcomeAdmissionRefused:
				p.AdmissionStreak++
				p.EngineeringStreak = 0
			default:
				p.EngineeringStreak, p.AdmissionStreak = 0, 0
			}
		case KindRecoveryAttempt:
			get(e.CaseID).RecoveryAttempts++
		case KindCaseSealed:
			get(e.CaseID).Sealed = true
		case KindAdvance:
			get(e.CaseID).Advanced = true
		case KindQuarantine:
			p.Quarantined = true
		case KindHalt:
			var r HaltRecord
			if err := json.Unmarshal(e.Data, &r); err != nil {
				return p, fmt.Errorf("%w: %v", ErrLedger, err)
			}
			p.Halted = &r
		case KindCampaignEnded:
			p.Ended = true
		}
	}

	return p, nil
}

// StartedCases lists the cases the ledger records as started (sorted).
func (p Progress) StartedCases() []string {
	var out []string
	for id, c := range p.Cases {
		if c.Started {
			out = append(out, id)
		}
	}
	sort.Strings(out)

	return out
}
