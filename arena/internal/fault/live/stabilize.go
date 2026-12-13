package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// F6 recovery has three phases, and only the last one is the recovery
// verdict:
//
//  1. CONTROL-PLANE RECONCILIATION (kubeHandle.Revert): the good image is
//     restored on the template, the rollout has completed and the mutation
//     journal is cleared.
//  2. DATAPLANE STABILIZATION (stabilizeImageSwap): the serving set, read by
//     revision, holds only the good image, and then the ordinary Gate-A
//     service path answers cleanly stabilizationCleanStreak times in a row.
//  3. FORMAL RECOVERY (the harness's recovered-phase window and
//     VerifyRecovery), unchanged and strict: every probe in it must be clean.
//
// A completed rollout and a good-only endpoint set can precede the moment
// every service-path request reaches the restored backend by a few seconds
// (about 2s in an earlier live run). Phase 2 absorbs exactly that and nothing else: its failures are
// evidence that recovery has not begun, it is bounded, and it fails closed.
const (
	// stabilizationBound caps phase 2. It is 30s because the observed
	// endpoint-to-dataplane lag is ~2-3s (an order of magnitude of headroom),
	// it outlasts several full 10s HTTP probe timeouts so one hung request
	// cannot exhaust it alone, and it stays well inside the 120s rollout
	// bound of phase 1 and the gate's own qualification timeout. A smaller
	// configured replacement bound lowers it.
	stabilizationBound = 30 * time.Second
	// stabilizationCleanStreak is how many consecutive clean service-path
	// probes open the formal window. At the 250ms probe cadence four clean
	// probes span about a second of steady service: more than one lucky
	// request after a flapping dataplane, far less than the formal window.
	stabilizationCleanStreak = 4
)

// servingView is the control-plane view of an image-swap target, read by
// revision. A pod serves when it is Ready and not terminating: a terminating
// pod has left the Service's ready endpoints, so a bad pod that is merely
// still being garbage-collected does not count against recovery.
type servingView struct {
	journalCleared  bool
	mutationPresent bool
	templateGood    bool
	serving         int
	servingGood     int
	servingBad      int
	servingOther    int
	terminating     int
	terminatingBad  int
}

// goodOnly is true when every serving endpoint runs the restored good image
// and there is at least one.
func (v servingView) goodOnly() bool {
	return v.serving > 0 && v.servingGood == v.serving
}

func (v servingView) add(d *actuator.Diagnostic) {
	d.Add("mutation_journal_cleared", v.journalCleared)
	d.Add("mutation_present", v.mutationPresent)
	d.Add("template_restored", v.templateGood)
	d.Add("serving_pods", v.serving)
	d.Add("serving_good", v.servingGood)
	d.Add("serving_bad", v.servingBad)
	d.Add("serving_other", v.servingOther)
	d.Add("terminating_pods", v.terminating)
	d.Add("terminating_bad", v.terminatingBad)
}

// readServing reads the image-swap journal and the workload's pods. Images
// are compared against the journal and never reported.
func (r *Resolver) readServing(ctx context.Context, ref provider.Ref, t Target, key provider.MutationKey) (servingView, error) {
	unreachable := func() error {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		return &provider.Error{Kind: provider.ErrorUnreachable, Ref: ref, Detail: "kubernetes unreachable"}
	}

	d, err := r.kube.GetDeployment(ctx, t.Namespace, t.Deployment)
	if err != nil {
		return servingView{}, unreachable()
	}
	raw, ok := d.Annotations[annotationKey(key)]
	if !ok {
		return servingView{}, errors.New("no image-swap mutation journal")
	}
	var j journal
	if err := json.Unmarshal([]byte(raw), &j); err != nil || j.Op != opImageSwap || j.Good == "" || j.Bad == "" {
		return servingView{}, errors.New("image-swap mutation journal is unreadable")
	}
	pods, err := r.kube.ListPods(ctx, t.Namespace, d.Selector)
	if err != nil {
		return servingView{}, unreachable()
	}

	v := servingView{
		journalCleared:  j.State == stateCleared,
		mutationPresent: d.Images[j.Container] == j.Bad,
		templateGood:    d.Images[j.Container] == j.Good,
	}
	for _, p := range pods {
		img := p.Images[j.Container]
		if p.Terminating {
			v.terminating++
			if img == j.Bad {
				v.terminatingBad++
			}

			continue
		}
		if !p.Ready {
			continue
		}
		v.serving++
		switch img {
		case j.Good:
			v.servingGood++
		case j.Bad:
			v.servingBad++
		default:
			v.servingOther++
		}
	}

	return v, nil
}

// stabilizeImageSwap is phase 2 for one F6 qualification. It runs once, after
// Revert returned, and either opens the formal window or fails closed:
//
//   - the mutation journal must be cleared (reconciliation completed) and the
//     template must hold the good image, on every round; otherwise fail;
//   - no probe is issued until the serving set is good-only; a bad or
//     unknown revision serving after good-only was once observed fails at
//     once;
//   - each clean probe extends the streak, each degraded one resets it;
//   - reaching stabilizationCleanStreak succeeds; reaching the bound fails.
//
// Probes use the target's ordinary Gate-A prober and are deliberately not
// recorded in the ledger: they are not part of any verdict window.
//
// The results are named so the deferred summary reaches the caller.
func (r *Resolver) stabilizeImageSwap(ctx context.Context, ref provider.Ref, key provider.MutationKey) (diag actuator.Diagnostic, _ error) {
	diag = actuator.Diagnostic{Phase: actuator.PhaseDataplaneStabilization}

	t, ok := r.cfg.Targets[ref]
	if !ok {
		return diag, &provider.Error{Kind: provider.ErrorUnknownRef, Ref: ref, Detail: "no such target"}
	}
	if t.Scope == ScopeEpisode || r.boundEpisode() != nil {
		return diag, fmt.Errorf("dataplane stabilization is qualification-only and never probes an episode")
	}
	pr, err := r.prober(ref)
	if err != nil {
		return diag, err
	}

	bound := stabilizationBound
	if rb := time.Duration(t.ReplacementTimeoutSec) * time.Second; rb > 0 && rb < bound {
		bound = rb
	}
	// The child context only ever shortens the parent's: parent cancellation
	// still wins, and a probe hung past the bound is cut off.
	sctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()

	start := r.deps.Now()
	deadline := start.Add(bound)

	var (
		view                        servingView
		total, clean, degraded      int
		streak, endpointWaits       int
		firstDegraded, lastDegraded time.Duration
		convergedOnce               bool
		outcome                     = "TIMEOUT"
	)
	defer func() {
		diag.Add("outcome", outcome)
		diag.Add("elapsed_ms", r.deps.Now().Sub(start).Milliseconds())
		diag.Add("bound_ms", bound.Milliseconds())
		diag.Add("probe_interval_ms", probeInterval.Milliseconds())
		diag.Add("probes_total", total)
		diag.Add("probes_clean", clean)
		diag.Add("probes_degraded", degraded)
		diag.Add("clean_streak", streak)
		diag.Add("required_streak", stabilizationCleanStreak)
		if degraded > 0 {
			diag.Add("first_degraded_ms", firstDegraded.Milliseconds())
			diag.Add("last_degraded_ms", lastDegraded.Milliseconds())
		}
		diag.Add("endpoint_wait_rounds", endpointWaits)
		view.add(&diag)
	}()

	// cut maps a context error to the right outcome: the parent's
	// cancellation is returned as such, the bound as a closed failure.
	cut := func(err error) error {
		if ctx.Err() != nil {
			outcome = "CANCELLED"

			return ctx.Err()
		}
		if sctx.Err() != nil {
			return fmt.Errorf("dataplane did not stabilize within %s", bound)
		}
		outcome = "ERROR"

		return err
	}

	for {
		v, err := r.readServing(sctx, ref, t, key)
		if err != nil {
			return diag, cut(err)
		}
		view = v

		switch {
		case !v.journalCleared:
			outcome = "MUTATION_NOT_CLEARED"

			return diag, errors.New("mutation journal is not cleared: control-plane reconciliation has not completed")
		case v.mutationPresent:
			outcome = "MUTATION_PRESENT"

			return diag, errors.New("the bad image is back on the deployment template")
		case !v.templateGood:
			outcome = "TEMPLATE_NOT_RESTORED"

			return diag, errors.New("the deployment template does not hold the recorded good image")
		case convergedOnce && (v.servingBad > 0 || v.servingOther > 0):
			outcome = "BAD_REVISION_SERVING"

			return diag, errors.New("a non-good revision returned to the serving set after it had converged")
		}

		if !v.goodOnly() {
			// WAIT_ENDPOINT_CONVERGENCE: nothing may be probed yet.
			streak = 0
			endpointWaits++
		} else {
			convergedOnce = true
			at := r.deps.Now()
			bad, err := pr.Probe(sctx)
			if err != nil {
				return diag, cut(err)
			}
			total++
			if bad {
				degraded++
				streak = 0
				if degraded == 1 {
					firstDegraded = at.Sub(start)
				}
				lastDegraded = at.Sub(start)
			} else {
				clean++
				streak++
			}
			if streak >= stabilizationCleanStreak {
				outcome = "STABILIZED"

				return diag, nil
			}
		}

		if !r.deps.Now().Before(deadline) {
			if !convergedOnce {
				outcome = "ENDPOINTS_NOT_CONVERGED"

				return diag, fmt.Errorf("serving set did not converge to the good revision within %s", bound)
			}

			return diag, fmt.Errorf("dataplane did not stabilize within %s: %d consecutive clean probe(s) of %d required", bound, streak, stabilizationCleanStreak)
		}
		if err := r.deps.Sleep(sctx, probeInterval); err != nil {
			return diag, cut(err)
		}
	}
}

// describeImageSwapRecovery summarizes a failed formal recovery window: the
// qualification probes recorded in it and the serving set as it is now.
func (r *Resolver) describeImageSwapRecovery(ctx context.Context, ref provider.Ref, key provider.MutationKey, w fault.ObservationWindow) actuator.Diagnostic {
	d := actuator.Diagnostic{Phase: actuator.PhaseFormalRecovery}
	st := r.ledger.stats(ref, w.Start, w.End)
	d.Add("probes_total", st.total)
	d.Add("probes_clean", st.total-st.degraded)
	d.Add("probes_degraded", st.degraded)
	if st.degraded > 0 {
		d.Add("first_degraded_ms", st.firstDegraded.Milliseconds())
		d.Add("last_degraded_ms", st.lastDegraded.Milliseconds())
	}
	if t, ok := r.cfg.Targets[ref]; ok {
		if v, err := r.readServing(ctx, ref, t, key); err == nil {
			v.add(&d)
		} else {
			d.Add("serving_view", "unavailable")
		}
	}

	return d
}
