package remediation

import (
	"context"
	"fmt"
	"regexp"
	"sync"
	"time"
)

// The ODYS recovery handoff (odys.recovery-request.v1).
//
// The executor stays the only actor: it is the single Kubernetes writer of the
// episode and runs the action itself, at its one remediation point (after a
// fault's EFFECT phase closed, before restoration), through the Controller and
// Executor that already exist. The handoff only narrows when that happens. A
// catalogue decision that would execute is executed only when, in addition,
// ODYS has recorded a governance-approved request for exactly that action on
// exactly that target of this episode, issued after the fault was applied and
// not yet expired, and the operator's STOP latch is clear. Everything else is
// refused and recorded, and the existing restoration path (RequestRecovery,
// cleanup, STOP, destroy) runs unchanged afterwards in every case.
//
// ODYS's side (apps/odys-demo/live_observer.py --handoff-dir) writes a request
// only for an ALLOWED governance verdict (TTL, dedup, token buckets, budgets,
// cooldowns, human approval for rollback) under an ADOPTED experiment
// remediation grant naming this world that sets in_episode_auto_remediation.
// The executor checks none of that again and needs none of it to stay safe:
// it never executes anything the catalogue, the Controller and the Executor
// would not, and it reads requests only. Nothing it decides goes back to ODYS
// during the episode (the record joins the evaluator-side outcome, rule I).

// HandoffSchema is the request schema the executor reads.
const HandoffSchema = "odys.recovery-request.v1"

// MaxHandoffTTL bounds a request's life (issued_at .. expires_at).
const MaxHandoffTTL = 15 * time.Minute

// MaxHandoffActions is the per-episode blast-radius budget: one executed
// action per episode, whatever the number of faults or requests.
const MaxHandoffActions = 1

// Handoff refusal reasons (Decision.Reason when the catalogue selected an
// action and the handoff did not approve it).
const (
	ReasonHandoffApproved   Reason = "HANDOFF_APPROVED"
	ReasonHandoffNoRequest  Reason = "HANDOFF_NO_APPROVED_REQUEST"
	ReasonHandoffUnreadable Reason = "HANDOFF_UNREADABLE"
	ReasonHandoffProtected  Reason = "HANDOFF_PROTECTED_ACTION"
	ReasonHandoffStop       Reason = "HANDOFF_STOP_LATCH"
	ReasonHandoffBudget     Reason = "HANDOFF_EPISODE_BUDGET_SPENT"
)

// protectedActions are never executed through the handoff, approved or not.
// rollout_undo (F-BAD-DEPLOY) stays blocked until its own safety conditions
// are reviewed separately; lifting it is a reviewed change of this map.
var protectedActions = map[Action]bool{ActionRolloutUndo: true}

// HandoffRequest is one ODYS request (strictly decoded by the source).
type HandoffRequest struct {
	Schema        string    `json:"schema"`
	EpisodeID     string    `json:"episode_id"`
	DecisionID    string    `json:"decision_id"`
	VerdictSHA256 string    `json:"verdict_sha256"`
	GrantSHA256   string    `json:"grant_sha256"`
	Action        Action    `json:"action"`
	Target        string    `json:"target"`
	IssuedAt      time.Time `json:"issued_at"`
	ExpiresAt     time.Time `json:"expires_at"`
}

// HandoffSource returns every request recorded for the episode so far, in
// order. It must not block; any error refuses the handoff (fail closed).
type HandoffSource interface {
	Requests(ctx context.Context) ([]HandoffRequest, error)
}

// HandoffRecord is the evaluator-side record of one gated decision.
type HandoffRecord struct {
	Considered int    `json:"considered"`
	DecisionID string `json:"decision_id,omitempty"`
	// VerdictSHA256 and GrantSHA256 tie an approved action to ODYS's sealed
	// governance verdict and the adopted grant it was issued under.
	VerdictSHA256 string     `json:"verdict_sha256,omitempty"`
	GrantSHA256   string     `json:"grant_sha256,omitempty"`
	IssuedAt      *time.Time `json:"issued_at,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	// Refusals lists why each considered request did not match (in order).
	Refusals []string `json:"refusals,omitempty"`
	Error    string   `json:"error,omitempty"`
}

var (
	decisionIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	sha256Re     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// HandoffReadBudget bounds one read of the request source. A read that does
// not return in time refuses the handoff (UNREADABLE); the fault's driver
// then continues to restoration, so a stalled filesystem can delay a fault's
// recovery request by at most this much.
const HandoffReadBudget = 5 * time.Second

// Handoff gates one episode's catalogue decisions. Every fault driver of a
// compound episode runs on its own goroutine. mu guards only the in-memory
// arbitration (the budget, the consumed decision ids and the match): no read,
// clock, latch or executor call ever happens while it is held, so one driver's
// gate can never wait on another driver's I/O, and the fault schedule (apply
// instants, effect windows, overlaps, recovery requests) of every other driver
// is untouched. Two drivers can still never both pass the one-action budget.
type Handoff struct {
	mu        sync.Mutex
	src       HandoffSource
	episodeID string
	stopped   func() bool
	used      int
	consumed  map[string]bool
	// readBudget is HandoffReadBudget unless a test shortens it.
	readBudget time.Duration
}

// NewHandoff builds the gate for one episode. stopped reports the operator's
// STOP latch and must fail closed (true when it cannot tell).
func NewHandoff(src HandoffSource, episodeID string, stopped func() bool) (*Handoff, error) {
	if src == nil || stopped == nil || episodeID == "" {
		return nil, fmt.Errorf("%w: handoff needs a source, a STOP latch and an episode id", ErrRefused)
	}

	return &Handoff{src: src, episodeID: episodeID, stopped: stopped, consumed: map[string]bool{}, readBudget: HandoffReadBudget}, nil
}

// Stopped reports the STOP latch (checked again right before execution).
func (h *Handoff) Stopped() bool { return h.stopped() }

// Gate narrows a catalogue decision. A decision that does not execute is
// returned unchanged (nothing is read). appliedAt is the fault's own
// application instant; clock is the executor clock, read after the requests
// (a request written while they were read is not "in the future").
//
// Order: the STOP latch and the protected-action rule (no lock), a budget
// pre-check (lock, memory only), the bounded read and the clock (no lock),
// then the arbitration itself (lock, memory only).
func (h *Handoff) Gate(ctx context.Context, d Decision, appliedAt time.Time, clock func() time.Time) (Decision, *HandoffRecord) {
	if !d.Execute {
		return d, nil
	}
	rec := &HandoffRecord{}
	refuse := func(r Reason) (Decision, *HandoffRecord) {
		d.Execute, d.Reason = false, r

		return d, rec
	}
	switch {
	case h.stopped():
		return refuse(ReasonHandoffStop)
	case protectedActions[d.Action]:
		return refuse(ReasonHandoffProtected)
	case h.spent():
		return refuse(ReasonHandoffBudget)
	}
	reqs, err := h.read(ctx)
	if err != nil {
		rec.Error = err.Error()

		return refuse(ReasonHandoffUnreadable)
	}
	rec.Considered = len(reqs)
	now := clock()

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.used >= MaxHandoffActions {
		return refuse(ReasonHandoffBudget)
	}
	for i, r := range reqs {
		if why := h.mismatch(r, d, appliedAt, now); why != "" {
			rec.Refusals = append(rec.Refusals, fmt.Sprintf("%d: %s", i+1, why))

			continue
		}
		h.used++
		h.consumed[r.DecisionID] = true
		rec.DecisionID, rec.VerdictSHA256, rec.GrantSHA256 = r.DecisionID, r.VerdictSHA256, r.GrantSHA256
		ia, ea := r.IssuedAt.UTC(), r.ExpiresAt.UTC()
		rec.IssuedAt, rec.ExpiresAt = &ia, &ea
		d.Reason = ReasonHandoffApproved

		return d, rec
	}

	return refuse(ReasonHandoffNoRequest)
}

func (h *Handoff) spent() bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.used >= MaxHandoffActions
}

// read is one bounded read of the source, outside the lock. A source that
// does not return within the budget (or before ctx ends) refuses; its
// goroutine finishes on its own when the read returns.
func (h *Handoff) read(ctx context.Context) ([]HandoffRequest, error) {
	type result struct {
		reqs []HandoffRequest
		err  error
	}
	rctx, cancel := context.WithTimeout(ctx, h.readBudget)
	defer cancel()
	ch := make(chan result, 1)
	go func() {
		r, err := h.src.Requests(rctx)
		ch <- result{r, err}
	}()
	select {
	case r := <-ch:
		return r.reqs, r.err
	case <-rctx.Done():
		return nil, fmt.Errorf("handoff read: %w", rctx.Err())
	}
}

func (h *Handoff) mismatch(r HandoffRequest, d Decision, appliedAt, now time.Time) string {
	switch {
	case r.Schema != HandoffSchema:
		return "schema"
	case r.EpisodeID != h.episodeID:
		return "another episode"
	case !decisionIDRe.MatchString(r.DecisionID) || !sha256Re.MatchString(r.VerdictSHA256) || !sha256Re.MatchString(r.GrantSHA256):
		return "identity"
	case h.consumed[r.DecisionID]:
		return "already used"
	case r.Action != d.Action:
		return "action differs from the catalogue action"
	case r.Target != d.Target:
		return "target differs from the faulted workload"
	case r.IssuedAt.IsZero() || r.ExpiresAt.IsZero() || !r.ExpiresAt.After(r.IssuedAt) || r.ExpiresAt.Sub(r.IssuedAt) > MaxHandoffTTL:
		return "lifetime"
	case appliedAt.IsZero() || r.IssuedAt.Before(appliedAt):
		return "issued before the fault"
	case r.IssuedAt.After(now):
		return "issued in the future"
	case !now.Before(r.ExpiresAt):
		return "expired"
	}

	return ""
}
