package live

import (
	"context"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/datastore"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// pgHandle is the F4 handle. It only calls the narrow row-lock capability of
// the existing pgx backend.
type pgHandle struct {
	ref    provider.Ref
	t      Target
	rl     RowLocker
	ledger *Ledger
	deps   Deps
	// episodeMode is set when the resolver is bound to an episode: the
	// qualification probe ledger is then never read. An episode datastore
	// target reads its evidence from observer instead; a fixed target has
	// none.
	episodeMode bool
	// observer is the episode workload evidence path of an episode datastore
	// target: the contention-row updates the datastore's in-world users
	// started, and how long they waited. datastore names the resolved world
	// datastore for the resolution audit.
	observer  *workloadObserver
	datastore string
	audit     func(Resolution)
}

func (h *pgHandle) Ref() provider.Ref   { return h.ref }
func (h *pgHandle) Kind() provider.Kind { return h.t.Kind }

func (h *pgHandle) invalid(detail string) error {
	return &provider.Error{Kind: provider.ErrorInvalidMutation, Ref: h.ref, Detail: detail}
}

func (h *pgHandle) Apply(ctx context.Context, m provider.Mutation) (provider.ApplyResult, error) {
	if err := m.Validate(); err != nil {
		return provider.ApplyResult{}, err
	}
	if m.Operation != "postgres.held_lock" {
		return provider.ApplyResult{}, h.invalid("unsupported operation")
	}
	// The hold is bounded inside PostgreSQL (idle_in_transaction_session_timeout).
	if m.Expiry != provider.ExpiryTargetNative {
		return provider.ApplyResult{}, h.invalid("held lock expires on the target; expiry must be TARGET_NATIVE")
	}

	holdMs, rows := m.Params["hold_ms"], m.Params["lock_rows"]
	if len(m.Params) != 2 || holdMs <= 0 || rows <= 0 {
		return provider.ApplyResult{}, h.invalid("unexpected parameters")
	}

	// Never hold past the fault's absolute deadline.
	hold := time.Duration(holdMs) * time.Millisecond
	if until := m.ExpiresAt.Sub(h.deps.Now()); until < hold {
		hold = until
	}

	started, err := h.rl.StartRowLockHold(ctx, datastore.RowLockRequest{Key: string(m.Key), Rows: int(rows), Hold: hold})
	if err != nil {
		if ctx.Err() != nil {
			return provider.ApplyResult{}, ctx.Err()
		}

		return provider.ApplyResult{}, &provider.Error{Kind: provider.ErrorInvalidMutation, Ref: h.ref, Detail: fmt.Sprintf("held lock not started: %v", err)}
	}

	if h.observer != nil && h.audit != nil {
		h.audit(Resolution{Ref: h.ref, Key: m.Key, Namespace: h.observer.namespace, Service: h.t.Deployment,
			Datastore: h.datastore, Candidates: 1, At: h.deps.Now()})
	}

	return provider.ApplyResult{Created: started, AppliedAt: h.deps.Now(), TargetIdentityKnown: true}, nil
}

func (h *pgHandle) unreachable(err error) error {
	if err == nil {
		return nil
	}

	return &provider.Error{Kind: provider.ErrorUnreachable, Ref: h.ref, Detail: "postgres unreachable"}
}

func (h *pgHandle) Inspect(ctx context.Context, key provider.MutationKey) (provider.Inspection, error) {
	applied, released, err := h.rl.RowLockJournal(ctx, string(key))
	if err != nil {
		return provider.Inspection{}, h.unreachable(err)
	}
	if !applied {
		return provider.Inspection{Presence: provider.Absent}, nil
	}

	held, err := h.rl.RowLockHeld(ctx, string(key))
	if err != nil {
		return provider.Inspection{}, h.unreachable(err)
	}
	if held {
		return provider.Inspection{Presence: provider.Present, Applied: true}, nil
	}

	cause := provider.ClearedByTargetTTL
	if released {
		cause = provider.ClearedByRevert
	}

	return provider.Inspection{Presence: provider.Absent, Applied: true, Cause: cause}, nil
}

func (h *pgHandle) Revert(ctx context.Context, key provider.MutationKey) (provider.RevertResult, error) {
	ended, err := h.rl.ReleaseRowLockHold(ctx, string(key))
	if err != nil {
		return provider.RevertResult{}, h.unreachable(err)
	}

	return provider.RevertResult{Removed: ended}, nil
}

// Sample reports the operations on the locked path in the window.
//
// For an episode datastore target they are the world's own contention-row
// updates, read passively from its users' runtime registries: exercised is
// every update started in the window, affected every one that waited at
// least intervention.LockWaitThreshold. Sample never touches the database,
// so it can never be the contender. In qualification mode they are the
// contender probes the qualification drove. A fixed target once the resolver
// is bound to an episode has neither.
func (h *pgHandle) Sample(ctx context.Context, _ provider.MutationKey, from, to time.Time) (provider.Sample, error) {
	if !to.After(from) {
		return provider.Sample{}, fmt.Errorf("sample window must be non-empty")
	}
	if h.observer != nil {
		return h.observer.sample(ctx, from, to)
	}
	if h.episodeMode {
		return provider.Sample{}, errNoEpisodeEvidence(h.ref)
	}

	return h.ledger.sample(h.ref, from, to), nil
}
