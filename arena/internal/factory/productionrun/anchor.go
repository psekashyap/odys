package productionrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Out-of-ledger anchors (Day 9 A1, A7-F2).
//
// The hash chain proves consistency, not completeness: a same-UID writer can
// drop trailing records at a line boundary (for example the STOP that
// recorded an ABORT) and leave a valid chain. Two anchors outside the
// ledger make that detectable as long as they survive:
//
//   - control/LEDGER-HEAD.json names the ledger seq and line SHA-256 of the
//     last record the controller appended (rewritten atomically after every
//     append);
//   - every STOP latch the controller writes for a recorded stop names the
//     ledger seq and line SHA-256 of that STOP record. A human review
//     renames the latch (STOP.reviewed-*), which keeps it.
//
// At start (Run, Resume) and in Status the ledger must still contain every
// anchored record, byte for byte; otherwise the ledger was truncated or
// rewritten behind the controller: H29 (ABORT).
//
// Residual (FINDING-DESIGN, carried): a writer with the controller's UID
// who also deletes or rewrites the anchors is not detected. Authenticity of
// the ledger head needs an external, protected head witness or a signer.

// LedgerHeadFile is the head anchor in control/.
const LedgerHeadFile = "LEDGER-HEAD.json"

// LedgerAnchorSchema names the head anchor.
const LedgerAnchorSchema = "arena.factory.production-ledger-anchor.v1"

// LedgerAnchor is the content of control/LEDGER-HEAD.json.
type LedgerAnchor struct {
	Schema      string    `json:"schema"`
	Mode        string    `json:"mode"`
	LedgerSeq   int64     `json:"ledger_seq"`
	EntrySHA256 string    `json:"entry_sha256"`
	At          time.Time `json:"at"`
}

// latchFile is the part of a STOP latch the anchor check reads.
type latchFile struct {
	Schema      string `json:"schema"`
	Mode        string `json:"mode"`
	Stop        Stop   `json:"stop"`
	LedgerSeq   *int64 `json:"ledger_seq,omitempty"`
	EntrySHA256 string `json:"ledger_entry_sha256,omitempty"`
}

// writeHeadAnchor records the ledger head in control/ (write, fsync, rename).
func writeHeadAnchor(root, mode string, l *Ledger, at time.Time) error {
	seq := int64(l.Len() - 1)
	sha, ok := l.EntrySHA256(seq)
	if !ok {
		return nil
	}
	raw, err := json.Marshal(LedgerAnchor{Schema: LedgerAnchorSchema, Mode: mode, LedgerSeq: seq, EntrySHA256: sha, At: at.UTC()})
	if err != nil {
		return err
	}
	dir := filepath.Join(root, "control")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+LedgerHeadFile+".tmp")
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

	return os.Rename(tmp, filepath.Join(dir, LedgerHeadFile))
}

// VerifyAnchors checks that the ledger still holds every record anchored in
// control/: the head anchor and every anchored STOP latch, reviewed or not.
// An unparseable latch is not an anchor (foreign latches are handled by the
// latch rules); an unparseable head anchor is a failure.
func VerifyAnchors(root string, l *Ledger) error {
	dir := filepath.Join(root, "control")
	names, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: control directory: %v", ErrLedger, err)
	}
	holds := func(seq int64, sha string) bool {
		got, ok := l.EntrySHA256(seq)
		return ok && got == sha
	}
	for _, n := range names {
		name := n.Name()
		if n.IsDir() {
			continue
		}
		switch {
		case name == LedgerHeadFile:
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return fmt.Errorf("%w: %s: %v", ErrLedger, name, err)
			}
			var a LedgerAnchor
			if err := json.Unmarshal(raw, &a); err != nil || a.Schema != LedgerAnchorSchema {
				return fmt.Errorf("%w: %s is not a ledger anchor: %v", ErrLedger, name, err)
			}
			if !holds(a.LedgerSeq, a.EntrySHA256) {
				return fmt.Errorf("%w: control/%s anchors ledger seq %d (%s) but the ledger (%d records) does not hold it: truncated or rewritten",
					ErrLedger, name, a.LedgerSeq, a.EntrySHA256, l.Len())
			}
		case strings.HasPrefix(name, "STOP") && !strings.HasPrefix(name, "STOP-REQUEST"):
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return fmt.Errorf("%w: %s: %v", ErrLedger, name, err)
			}
			var lf latchFile
			if json.Unmarshal(raw, &lf) != nil || lf.LedgerSeq == nil {
				continue
			}
			if !holds(*lf.LedgerSeq, lf.EntrySHA256) {
				return fmt.Errorf("%w: latch control/%s records %s %s (%s) at ledger seq %d, which the ledger (%d records) no longer holds: truncated or rewritten",
					ErrLedger, name, lf.Stop.Rule, lf.Stop.Name, lf.Stop.Class, *lf.LedgerSeq, l.Len())
			}
		}
	}

	return nil
}
