package productionrun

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
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
)

// StopRequestSchema names a human STOP request: control/STOP-REQUEST.json.
// A human writes it (never the controller); the controller honors it at
// the next slot boundary, never interrupting a running episode, and never
// deletes it.
const StopRequestSchema = "arena.factory.production-stop-request.v1"

// Stop request reasons.
const (
	ReasonHumanStop          = "HUMAN_STOP"
	ReasonDatasetSufficiency = "DATASET_SUFFICIENCY_DECISION"
)

// StopRequest is a human STOP request.
type StopRequest struct {
	Schema      string    `json:"schema"`
	CampaignID  string    `json:"campaign_id"`
	Reason      string    `json:"reason"`
	RequestedBy string    `json:"requested_by"`
	RequestedAt time.Time `json:"requested_at"`
	Note        string    `json:"note,omitempty"`
}

// ReadStopRequest reads control/STOP-REQUEST.json if present. A present
// but malformed request is honored as a HUMAN_STOP (fail safe: the human
// wanted the production stopped).
func ReadStopRequest(path, campaignID string) (*StopRequest, string, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return &StopRequest{Reason: ReasonHumanStop, Note: "unreadable request: " + err.Error()}, "", nil
	}
	sum := sha256.Sum256(raw)
	sha := hex.EncodeToString(sum[:])
	var r StopRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil || r.Schema != StopRequestSchema || r.CampaignID != campaignID ||
		(r.Reason != ReasonHumanStop && r.Reason != ReasonDatasetSufficiency) || strings.TrimSpace(r.RequestedBy) == "" {
		return &StopRequest{Reason: ReasonHumanStop, RequestedBy: r.RequestedBy, Note: fmt.Sprintf("malformed request honored as HUMAN_STOP: %v", err)}, sha, nil
	}

	return &r, sha, nil
}

// ResolutionSchema names a human resolution of a non-ABORT stop. v2 (Day 9
// A1, R01) binds the document to the exact open stop: its rule, its slot
// sequence and the ledger entry that recorded it. v1 documents named only
// the rule and are refused.
const ResolutionSchema = "arena.factory.production-resolution.v2"

// Resolution is a human resolution record.
type Resolution struct {
	Schema       string `json:"schema"`
	CampaignID   string `json:"campaign_id"`
	ResolvedRule RuleID `json:"resolved_rule"`
	// ResolvedSequence is the open stop's slot sequence (Stop.Sequence).
	ResolvedSequence *int64 `json:"resolved_sequence"`
	// ResolvedStopLedgerSeq is the ledger seq of the STOP entry resolved
	// (status: unresolved_stop_ledger_seq).
	ResolvedStopLedgerSeq *int64    `json:"resolved_stop_ledger_seq"`
	ResolvedBy            string    `json:"resolved_by"`
	ResolvedAt            time.Time `json:"resolved_at"`
	Note                  string    `json:"note"`
}

// LoadResolution reads a pinned resolution strictly.
func LoadResolution(path, wantSHA256 string) (Resolution, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Resolution{}, err
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != wantSHA256 {
		return Resolution{}, fmt.Errorf("resolution sha256 does not match the pin")
	}
	var r Resolution
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return Resolution{}, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Resolution{}, errors.New("trailing data")
	}
	if r.Schema != ResolutionSchema || strings.TrimSpace(string(r.ResolvedRule)) == "" || strings.TrimSpace(r.ResolvedBy) == "" || r.ResolvedAt.IsZero() ||
		strings.TrimSpace(r.Note) == "" || r.ResolvedSequence == nil || r.ResolvedStopLedgerSeq == nil {
		return Resolution{}, fmt.Errorf("a %s resolution names its rule, slot sequence and STOP ledger entry, the human, when and why", ResolutionSchema)
	}

	return r, nil
}

// VerifyResolution checks that the external resolution document at path
// (absolute and clean) still has the pinned sha256, is a valid resolution
// and resolves exactly the open stop (rule, slot sequence and STOP ledger
// entry) for this campaign, by the human the RESUME names. Ledger replay
// calls it for every RESUME record, so a hash-chained RESUME without its
// document is never trusted (R01).
//
// Residual (documented, not solved here): a writer with the controller's
// UID can fabricate both a matching document and the ledger record.
// Authenticity needs an independent signer or witness and an enforced
// privilege boundary, neither of which exists on this host.
func VerifyResolution(path, sha256Pin string, rule RuleID, resolvedBy string, open *Stop, openLedgerSeq int64, campaignID string) (Resolution, error) {
	if open == nil {
		return Resolution{}, errors.New("no open stop to resolve")
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return Resolution{}, fmt.Errorf("resolution path %q must be absolute and clean", path)
	}
	r, err := LoadResolution(path, sha256Pin)
	if err != nil {
		return Resolution{}, err
	}
	switch {
	case r.CampaignID != campaignID:
		return Resolution{}, fmt.Errorf("resolution for campaign %q does not resolve a stop of campaign %q", r.CampaignID, campaignID)
	case r.ResolvedRule != rule || r.ResolvedRule != open.Rule:
		return Resolution{}, fmt.Errorf("resolution of %s does not resolve the open stop %s", r.ResolvedRule, open.Rule)
	case *r.ResolvedSequence != open.Sequence:
		return Resolution{}, fmt.Errorf("resolution of P%06d does not resolve the open stop at P%06d", *r.ResolvedSequence, open.Sequence)
	case *r.ResolvedStopLedgerSeq != openLedgerSeq:
		return Resolution{}, fmt.Errorf("resolution of STOP ledger seq %d does not resolve the open STOP at ledger seq %d", *r.ResolvedStopLedgerSeq, openLedgerSeq)
	case r.ResolvedBy != resolvedBy:
		return Resolution{}, fmt.Errorf("resolution by %q does not resolve a RESUME by %q", r.ResolvedBy, resolvedBy)
	}

	return r, nil
}

// Lock re-exports the qualified single-writer run lock: O_EXCL, PID plus
// kernel boot ID liveness, a held lock is a concurrent controller and a
// stale one is never stolen.
var (
	AcquireLock  = campaignrun.AcquireLock
	ProcessAlive = campaignrun.ProcessAlive
	BootID       = campaignrun.BootID
	ErrLockHeld  = campaignrun.ErrLockHeld
	ErrLockStale = campaignrun.ErrLockStale
)
