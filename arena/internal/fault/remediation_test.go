package fault

import (
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// INTERFACES section 4: a fault target replaced (or cleared) by an ODYS
// remediation is REPLACED_BY_REMEDIATION / cleared_by_remediation -- a
// removal attributed to that action, recovery verified from it -- instead of
// TARGET_REPLACED (RECOVERY_UNVERIFIABLE, an INVALID episode).

type attributorCall struct {
	rec controlstate.Record
	at  time.Time
}

// attributeTo answers every question with m (ok) and records the questions.
func attributeTo(m controlstate.Remediation, ok bool, calls *[]attributorCall) RemediationAttributor {
	return func(rec controlstate.Record, at time.Time) (controlstate.Remediation, bool) {
		*calls = append(*calls, attributorCall{rec, at})
		if !ok || m.At.After(at) {
			return controlstate.Remediation{}, false
		}

		return m, true
	}
}

func remediationAt(at time.Time) controlstate.Remediation {
	return controlstate.Remediation{DecisionID: "dec-1", PreInterventionSHA256: strings.Repeat("0f", 32), At: at}
}

func instanceWorld(t *testing.T, mode RecoveryMode) (*contractWorld, *contractProcess, controlstate.Record) {
	t.Helper()
	w := testWorld(t, mode, flaw(""))
	w.target.SetInstance(contractTargetRef, "instance-0")
	p := testProcess(t, w)

	return w, p, injectForReplacement(t, w, p)
}

func TestReplacedByRemediationIsARemovalVerifiedOnTheReplacement(t *testing.T) {
	for _, mode := range []RecoveryMode{ControllerReconcile, TargetNativeTTL} {
		t.Run(string(mode), func(t *testing.T) {
			w, p, rec := instanceWorld(t, mode)
			ctx := testCtx(t)
			act := rec.AppliedAt.Add(5 * time.Second)
			var calls []attributorCall
			p.ctrl.remediation = attributeTo(remediationAt(act), true, &calls)

			// The remediation replaces the instance well before the backstop.
			w.clock.Set(act.Add(3 * time.Second))
			w.target.ReplaceInstance(contractTargetRef)
			if _, err := p.ctrl.RequestRecovery(ctx, w.key()); err != nil {
				t.Fatal(err)
			}
			got := mustReconcile(t, ctx, p.ctrl, w.key(), episode.FaultRemoved)
			if got.ReplacedByRemediation == nil || *got.ReplacedByRemediation != remediationAt(act) || got.ClearedByRemediation != nil {
				t.Fatalf("attribution %+v / %+v", got.ReplacedByRemediation, got.ClearedByRemediation)
			}
			if !got.RemovedAt.Equal(act) {
				t.Fatalf("removed at %s, want the remediation's %s", got.RemovedAt, act)
			}
			if !w.clock.Now().Before(w.spec.Deadline) {
				t.Fatal("the test did not run before the backstop")
			}
			if len(calls) == 0 || !calls[0].at.Equal(w.clock.Now()) || calls[0].rec.FaultID != w.spec.FaultID {
				t.Fatalf("attributor asked %+v", calls)
			}

			// Recovery is measured from the remediation, on the replacement.
			w.target.Exercise(contractTargetRef, 10)
			w.clock.Set(w.clock.Now().Add(30 * time.Second))
			got = mustReconcile(t, ctx, p.ctrl, w.key(), episode.FaultRecoveryVerified)
			if got.Recovery != episode.RecoveryRecovered || got.ReplacedByRemediation == nil || got.Validate() != nil {
				t.Fatalf("recovery %+v", got)
			}
		})
	}
}

// No remediation accounts for the replacement: today's behaviour exactly.
func TestUnattributedReplacementStaysTargetReplaced(t *testing.T) {
	for name, attr := range map[string]func(*[]attributorCall) RemediationAttributor{
		"no audit": func(*[]attributorCall) RemediationAttributor { return nil },
		"no match": func(c *[]attributorCall) RemediationAttributor {
			return attributeTo(controlstate.Remediation{}, false, c)
		},
		"after T": func(c *[]attributorCall) RemediationAttributor {
			return attributeTo(remediationAt(contractEpoch.Add(time.Hour)), true, c)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, p, _ := instanceWorld(t, ControllerReconcile)
			ctx := testCtx(t)
			var calls []attributorCall
			p.ctrl.remediation = attr(&calls)
			w.target.ReplaceInstance(contractTargetRef)
			w.target.Exercise(contractTargetRef, 10)
			w.clock.Set(w.spec.Deadline.Add(time.Second))
			got, err := p.ctrl.Reconcile(ctx, w.key())
			if err != nil {
				t.Fatal(err)
			}
			if got.State != episode.FaultRecoveryFailed || got.RecoveryFailure != controlstate.RecoveryFailureTargetReplaced ||
				got.ReplacedByRemediation != nil || got.ClearedByRemediation != nil {
				t.Fatalf("record %+v", got)
			}
		})
	}
}

// A TTL-mode fault without an audit is still awaited to its deadline.
func TestTTLModeWithoutAuditStillAwaitsTheDeadline(t *testing.T) {
	w, p, _ := instanceWorld(t, TargetNativeTTL)
	ctx := testCtx(t)
	w.target.ReplaceInstance(contractTargetRef)
	if _, err := p.ctrl.RequestRecovery(ctx, w.key()); err != nil {
		t.Fatal(err)
	}
	mustReconcile(t, ctx, p.ctrl, w.key(), episode.FaultRecoveryRequested)
}

// The mutation is already gone before the backstop (a remediation reverted
// it): cleared_by_remediation, removed at the target's own clearing instant.
func TestClearedByRemediationBeforeTheBackstop(t *testing.T) {
	for _, mode := range []RecoveryMode{ControllerReconcile, TargetNativeTTL} {
		t.Run(string(mode), func(t *testing.T) {
			w, p, rec := instanceWorld(t, mode)
			ctx := testCtx(t)
			act := rec.AppliedAt.Add(5 * time.Second)
			var calls []attributorCall
			p.ctrl.remediation = attributeTo(remediationAt(act), true, &calls)
			w.clock.Set(act.Add(time.Second))
			revert(t, w)
			cleared := w.clock.Now()
			w.clock.Set(cleared.Add(10 * time.Second))
			if _, err := p.ctrl.RequestRecovery(ctx, w.key()); err != nil {
				t.Fatal(err)
			}
			got := mustReconcile(t, ctx, p.ctrl, w.key(), episode.FaultRemoved)
			if got.ClearedByRemediation == nil || *got.ClearedByRemediation != remediationAt(act) || got.ReplacedByRemediation != nil {
				t.Fatalf("attribution %+v", got)
			}
			if !got.RemovedAt.Equal(cleared) || len(calls) == 0 || !calls[len(calls)-1].at.Equal(cleared) {
				t.Fatalf("removed %s (cleared %s), asked %+v", got.RemovedAt, cleared, calls)
			}
		})
	}
}

// The experiment's own removal at the backstop is never attributed to a
// remediation, even when the audit holds a matching action.
func TestBackstopRemovalIsNotARemediation(t *testing.T) {
	w, p, rec := instanceWorld(t, ControllerReconcile)
	ctx := testCtx(t)
	var calls []attributorCall
	p.ctrl.remediation = attributeTo(remediationAt(rec.AppliedAt.Add(time.Second)), true, &calls)
	w.clock.Set(w.spec.Deadline.Add(time.Second))
	got := mustReconcile(t, ctx, p.ctrl, w.key(), episode.FaultRemoved)
	if got.ClearedByRemediation != nil || got.ReplacedByRemediation != nil {
		t.Fatalf("backstop removal attributed: %+v", got)
	}
}

func revert(t *testing.T, w *contractWorld) {
	t.Helper()
	ctx := testCtx(t)
	ph, err := w.providerHandle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := ph.Revert(ctx, provider.MutationKey(w.spec.IdempotencyKey)); err != nil || !res.Removed {
		t.Fatalf("revert %+v %v", res, err)
	}
}
