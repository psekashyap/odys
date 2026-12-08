package live

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

const (
	opPodCrash  = "kubernetes.pod_crash"
	opImageSwap = "kubernetes.image_swap"

	stateActive  = "active"
	stateCleared = "cleared"

	defaultReplacementTimeout = 120 * time.Second
	replacementPoll           = time.Second

	// settleWindow is the trailing interval of the episode's own workload
	// that must be clean before a recovery is dated. It is long enough to
	// hold several requests at the lowest arrival rate an episode world
	// drives (one per second) and short enough that a real recovery is
	// dated within seconds of happening.
	settleWindow = 5 * time.Second
	// settlePoll is how often the trailing window is re-read.
	settlePoll = time.Second
	// quietBound is how long the affected path may carry no traffic at all
	// before the recovery is dated from the control plane instead. A path
	// nothing exercises cannot corroborate a recovery -- and it cannot
	// contradict one either, so waiting longer would only delay a removal
	// the episode's own recovery verification will judge on its own
	// evidence.
	quietBound = 15 * time.Second
)

// journal is the durable, non-secret record a kube mutation keeps on the
// Deployment as one annotation, keyed by a hash of the idempotency key. It is
// the target-side memory that makes Apply single-use and Revert restartable:
// a fresh controller needs nothing but the Ref and the key.
type journal struct {
	Op        string `json:"o"`
	State     string `json:"s"`
	Container string `json:"c,omitempty"`
	Good      string `json:"g,omitempty"` // F6: exact original good image
	Bad       string `json:"b,omitempty"` // F6: the applied bad image
	Pod       string `json:"p,omitempty"` // F1: exact crashed pod
	PodUID    string `json:"u,omitempty"` // F1: its UID
	// PriorReadyUIDs is the pre-crash serving set. A pod already satisfying
	// capacity before the crash cannot be credited as its replacement.
	PriorReadyUIDs []string `json:"pr,omitempty"`
	At             int64    `json:"t"`
	// ClearedAt is when the mutation actually stopped being in effect on
	// the workload, in Unix nanoseconds: the instant the crashed pod's
	// replacement became Ready (F1) or the restored revision had rolled out
	// (F6), and, in an episode, once the episode's own workload was
	// observed to have settled behind it. It is the removal instant of the
	// fault's lifecycle, which is not the later instant some caller got
	// round to asking (DB5-007, DB5-008).
	ClearedAt int64 `json:"ca,omitempty"`
}

func annotationKey(key provider.MutationKey) string {
	sum := sha256.Sum256([]byte(key))

	return "arena.internal/h-" + hex.EncodeToString(sum[:8])
}

// kubeHandle serves F1 (kubernetes.pod_crash) and F6 (kubernetes.image_swap)
// through the shared kubectl adapter only.
type kubeHandle struct {
	ref    provider.Ref
	t      Target
	kube   *kubectl.Adapter
	ledger *Ledger
	deps   Deps
	// episodeMode is set when the resolver is bound to an episode: the
	// qualification probe ledger is then never read.
	episodeMode bool
	// observer is the episode workload evidence path of an episode-scoped
	// target; nil for a fixed target.
	observer *workloadObserver
	// Tests can script the same natural-workload sample without driving a
	// qualification probe or requiring a Kubernetes control listener.
	workloadSample func(context.Context, time.Time, time.Time) (provider.Sample, error)
	audit          func(Resolution)
}

func (h *kubeHandle) Ref() provider.Ref   { return h.ref }
func (h *kubeHandle) Kind() provider.Kind { return h.t.Kind }

func (h *kubeHandle) invalid(detail string) error {
	return &provider.Error{Kind: provider.ErrorInvalidMutation, Ref: h.ref, Detail: detail}
}

func (h *kubeHandle) unreachable() error {
	return &provider.Error{Kind: provider.ErrorUnreachable, Ref: h.ref, Detail: "kubernetes unreachable"}
}

// read returns the journal for key, whether it exists, and the deployment.
func (h *kubeHandle) read(ctx context.Context, key provider.MutationKey) (journal, bool, kubectl.Deployment, error) {
	d, err := h.kube.GetDeployment(ctx, h.t.Namespace, h.t.Deployment)
	if err != nil {
		if ctx.Err() != nil {
			return journal{}, false, d, ctx.Err()
		}

		return journal{}, false, d, h.unreachable()
	}

	raw, ok := d.Annotations[annotationKey(key)]
	if !ok {
		return journal{}, false, d, nil
	}

	var j journal
	if err := json.Unmarshal([]byte(raw), &j); err != nil {
		return journal{}, false, d, h.invalid("journal is unreadable")
	}

	return j, true, d, nil
}

func (h *kubeHandle) write(ctx context.Context, key provider.MutationKey, j journal) error {
	raw, _ := json.Marshal(j)
	if err := h.kube.Annotate(ctx, h.t.Namespace, h.t.Deployment, annotationKey(key), string(raw)); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		return h.unreachable()
	}

	return nil
}

func (h *kubeHandle) Apply(ctx context.Context, m provider.Mutation) (provider.ApplyResult, error) {
	if err := m.Validate(); err != nil {
		return provider.ApplyResult{}, err
	}
	// Both kube mutations persist until a controller reconciles them.
	if m.Expiry != provider.ExpiryNone {
		return provider.ApplyResult{}, h.invalid("kubernetes mutations are cleared by reconcile; expiry must be NONE")
	}

	switch m.Operation {
	case opPodCrash:
		return h.applyPodCrash(ctx, m)
	case opImageSwap:
		return h.applyImageSwap(ctx, m)
	default:
		return provider.ApplyResult{}, h.invalid("unsupported operation")
	}
}

func (h *kubeHandle) applyPodCrash(ctx context.Context, m provider.Mutation) (provider.ApplyResult, error) {
	// A fixed target crashes exactly the configured pod (the Gate A
	// contract). Only an episode-scoped target may leave the pod unnamed:
	// it is then late-bound inside the episode namespace.
	lateBound := h.t.Scope == ScopeEpisode && h.t.Pod == ""
	if (h.t.Pod == "" && !lateBound) || len(m.Params) != 1 || m.Params["pod_count"] != 1 {
		return provider.ApplyResult{}, h.invalid("pod crash targets exactly one configured pod")
	}

	j, exists, d, err := h.read(ctx, m.Key)
	if err != nil {
		return provider.ApplyResult{}, err
	}
	if !exists {
		priorReadyUIDs, err := h.readyPodUIDs(ctx, d.Selector)
		if err != nil {
			return provider.ApplyResult{}, err
		}
		var (
			pod        kubectl.Pod
			candidates = 1
		)
		if lateBound {
			pod, candidates, err = h.resolvePod(ctx, d.Selector)
			if err != nil {
				return provider.ApplyResult{}, err
			}
		} else {
			var found bool
			pod, found, err = h.kube.GetPod(ctx, h.t.Namespace, h.t.Pod)
			if err != nil {
				return provider.ApplyResult{}, h.unreachable()
			}
			if !found || pod.Terminating {
				return provider.ApplyResult{}, h.invalid("intended pod is not running")
			}
		}
		if lateBound && h.audit != nil {
			h.audit(Resolution{Ref: h.ref, Key: m.Key, Namespace: h.t.Namespace, Service: h.t.Deployment,
				Pod: pod.Name, PodUID: pod.UID, Candidates: candidates, At: h.deps.Now()})
		}

		j = journal{Op: opPodCrash, State: stateActive, Pod: pod.Name, PodUID: pod.UID, PriorReadyUIDs: priorReadyUIDs, At: h.deps.Now().Unix()}
		// Journal first: a crash between the two steps leaves the key used and
		// the deletion to be completed by the next Apply.
		if err := h.write(ctx, m.Key, j); err != nil {
			return provider.ApplyResult{}, err
		}
		if err := h.kube.DeletePod(ctx, h.t.Namespace, j.Pod); err != nil {
			return provider.ApplyResult{}, h.unreachable()
		}

		return provider.ApplyResult{Created: true, AppliedAt: time.Unix(j.At, 0), TargetIdentity: j.PodUID, TargetIdentityKnown: true}, nil
	}

	// Existing key: complete a half-done deletion, never delete a second time.
	if j.State == stateActive {
		if pod, found, err := h.kube.GetPod(ctx, h.t.Namespace, j.Pod); err == nil && found && pod.UID == j.PodUID && !pod.Terminating {
			if err := h.kube.DeletePod(ctx, h.t.Namespace, j.Pod); err != nil {
				return provider.ApplyResult{}, h.unreachable()
			}
		}
	}

	return provider.ApplyResult{Created: false, AppliedAt: time.Unix(j.At, 0), TargetIdentity: j.PodUID, TargetIdentityKnown: true}, nil
}

func (h *kubeHandle) applyImageSwap(ctx context.Context, m provider.Mutation) (provider.ApplyResult, error) {
	if h.t.BadDeploy != nil {
		return h.applyImageSwapBound(ctx, m)
	}
	if len(m.Params) != 2 || m.Params["restore_on_recover"] != 1 {
		return provider.ApplyResult{}, h.invalid("image swap needs bad_variant and restore_on_recover=1")
	}
	bad, ok := h.t.BadImages[strconv.FormatInt(m.Params["bad_variant"], 10)]
	if !ok {
		return provider.ApplyResult{}, h.invalid("bad_variant is not a registered bad image")
	}

	j, exists, d, err := h.read(ctx, m.Key)
	if err != nil {
		return provider.ApplyResult{}, err
	}
	if !exists {
		good := d.Images[h.t.Container]
		if good == "" || good == bad {
			return provider.ApplyResult{}, h.invalid("current image is missing or already the bad image")
		}

		// Capture the exact good image before touching anything.
		j = journal{Op: opImageSwap, State: stateActive, Container: h.t.Container, Good: good, Bad: bad, At: h.deps.Now().Unix()}
		if err := h.write(ctx, m.Key, j); err != nil {
			return provider.ApplyResult{}, err
		}
		if err := h.kube.SetImage(ctx, h.t.Namespace, h.t.Deployment, h.t.Container, bad); err != nil {
			return provider.ApplyResult{}, h.unreachable()
		}

		return provider.ApplyResult{Created: true, AppliedAt: time.Unix(j.At, 0), TargetIdentityKnown: true}, nil
	}

	// Existing key: finish an interrupted swap, never a second one, and never
	// re-inject after the good image was restored.
	if j.State == stateActive && d.Images[j.Container] != j.Bad {
		if err := h.kube.SetImage(ctx, h.t.Namespace, h.t.Deployment, j.Container, j.Bad); err != nil {
			return provider.ApplyResult{}, h.unreachable()
		}
	}

	return provider.ApplyResult{Created: false, AppliedAt: time.Unix(j.At, 0), TargetIdentityKnown: true}, nil
}

func (h *kubeHandle) Inspect(ctx context.Context, key provider.MutationKey) (provider.Inspection, error) {
	j, exists, d, err := h.read(ctx, key)
	if err != nil {
		return provider.Inspection{}, err
	}
	if !exists {
		return provider.Inspection{Presence: provider.Absent}, nil
	}

	in := provider.Inspection{Presence: provider.Absent, Applied: true, AppliedAt: time.Unix(j.At, 0)}
	if j.ClearedAt != 0 {
		in.ClearedAt = time.Unix(0, j.ClearedAt).UTC()
	}
	if j.State == stateCleared {
		in.Cause = provider.ClearedByRevert

		return in, nil
	}

	switch j.Op {
	case opImageSwap:
		if h.t.BadDeploy != nil {
			p, err := h.bdPresence(ctx, d, j)
			if err != nil {
				return provider.Inspection{}, err
			}
			in.Presence = p

			break
		}
		in.Presence = presence(d.Images[j.Container] == j.Bad)
	case opPodCrash:
		pod, found, err := h.kube.GetPod(ctx, h.t.Namespace, j.Pod)
		if err != nil {
			return provider.Inspection{}, h.unreachable()
		}
		// Landed once the original pod is gone or on its way out.
		in.Presence = presence(!found || pod.UID != j.PodUID || pod.Terminating)
		// The pod may have been replaced long before the controller asks
		// for recovery. Expose that actual Ready transition during effect
		// observation, while the journal still retains the mutation key.
		if readyAt, ready, err := h.replacementReadyAt(ctx, d.Selector, j); err != nil {
			return provider.Inspection{}, err
		} else if ready && !readyAt.IsZero() {
			in.ClearedAt = readyAt
		}
	}

	return in, nil
}

func presence(present bool) provider.Presence {
	if present {
		return provider.Present
	}

	return provider.Absent
}

func (h *kubeHandle) Revert(ctx context.Context, key provider.MutationKey) (provider.RevertResult, error) {
	j, exists, d, err := h.read(ctx, key)
	if err != nil {
		return provider.RevertResult{}, err
	}
	if !exists || j.State == stateCleared {
		return provider.RevertResult{}, nil // duplicate recovery is a no-op
	}

	// reconciledAt is when the control plane was observed to have put the
	// workload back; it is the earliest instant the fault can be said to
	// have stopped being in effect.
	var reconciledAt time.Time

	switch j.Op {
	case opImageSwap:
		if h.t.BadDeploy != nil {
			if err := h.bdBeforeRestore(ctx, d, j); err != nil {
				return provider.RevertResult{}, err
			}
		}
		// Restore exactly the recorded original image; an already-restored
		// image is left alone so repeats are harmless.
		if d.Images[j.Container] != j.Good {
			if err := h.kube.SetImage(ctx, h.t.Namespace, h.t.Deployment, j.Container, j.Good); err != nil {
				return provider.RevertResult{}, h.unreachable()
			}
		}
		// CONTROLLER_RECONCILE: restoring the pod template is an instruction
		// to the controller, not the recovery itself. Until the controller
		// has rolled the good image out and retired the bad replicas, the bad
		// pod can still be the workload's only Ready endpoint, so returning
		// here would claim a recovery the workload cannot yet serve.
		if h.t.BadDeploy != nil {
			// DEF-010: the completed rollout must also have put every
			// serving pod back on the pinned good digest; otherwise the
			// journal stays active and the recovery is not claimed.
			if err := h.bdAwaitServing(ctx, j, false); err != nil {
				return provider.RevertResult{}, err
			}
		} else if err := h.awaitRolloutReconciled(ctx); err != nil {
			return provider.RevertResult{}, err
		}
		reconciledAt = h.deps.Now()
	case opPodCrash:
		readyAt, ready, err := h.awaitReplacement(ctx, d.Selector, j)
		if err != nil {
			return provider.RevertResult{}, err
		}
		if !ready {
			return provider.RevertResult{Removed: false}, nil
		}
		// The replacement pod's own Ready transition dates the end of the
		// outage, whenever this Revert happens to run: a fault whose target
		// was back in three seconds is not a four-minute fault because the
		// controller only asked at its deadline (DB5-008).
		reconciledAt = readyAt
		if reconciledAt.IsZero() {
			reconciledAt = h.deps.Now()
		}
	}

	// Control-plane reconciliation is not the recovery. In an episode the
	// authoritative signal is the episode's own workload: callers can still
	// be failing against a revision the control plane already considers
	// rolled out, which is how a Gate-B recovery window came to open 0.6 s
	// after the last caller error (DB5-007). The recovery is dated from the
	// instant the natural workload was observed clean, not before.
	settledAt := reconciledAt
	if j.Op == opImageSwap {
		// F6 needs natural caller evidence after rollout. F1 ends when its
		// replacement became Ready; waiting for a later sample would date a
		// three-second pod outage at the four-minute TTL instead.
		settledAt, err = h.awaitWorkloadSettled(ctx, reconciledAt)
		if err != nil {
			return provider.RevertResult{}, err
		}
	}

	j.State = stateCleared
	j.ClearedAt = settledAt.UnixNano()
	if err := h.write(ctx, key, j); err != nil {
		return provider.RevertResult{}, err
	}

	return provider.RevertResult{Removed: true}, nil
}

// awaitWorkloadSettled returns the instant the fault stopped being in effect
// for the episode's own workload: the first instant at which the trailing
// settleWindow of the affected path carries at least one exercised operation
// and no affected one.
//
// It is deliberately not the qualification path's StabilizeRecovery: that
// drives and reads qualification probes, which an episode never has. Here
// nothing is driven at all -- the natural workload is the only traffic, and
// this only reads the counters the callers already keep.
//
// Outside an episode (no workload observer) there is no natural workload to
// settle behind, and the control-plane instant stands.
func (h *kubeHandle) awaitWorkloadSettled(ctx context.Context, reconciledAt time.Time) (time.Time, error) {
	if h.observer == nil && h.workloadSample == nil {
		if reconciledAt.IsZero() {
			return h.deps.Now(), nil
		}

		return reconciledAt, nil
	}

	bound := defaultReplacementTimeout
	if h.t.ReplacementTimeoutSec > 0 {
		bound = time.Duration(h.t.ReplacementTimeoutSec) * time.Second
	}
	started := h.deps.Now()
	deadline := started.Add(bound)
	// quietSince is when the affected path was last seen carrying traffic.
	quietSince := started

	for {
		now := h.deps.Now()
		from := now.Add(-settleWindow)
		if !reconciledAt.IsZero() && from.Before(reconciledAt) {
			// Never judge the settle window against traffic from before the
			// control plane put the workload back: those failures are the
			// fault itself, not an unsettled recovery.
			from = reconciledAt
		}
		if now.After(from) {
			var s provider.Sample
			var err error
			if h.workloadSample != nil {
				s, err = h.workloadSample(ctx, from, now)
			} else {
				s, err = h.observer.sample(ctx, from, now)
			}
			if err != nil {
				return time.Time{}, err
			}
			switch {
			case s.Exercised > 0 && s.Affected == 0 && !now.Before(reconciledAt.Add(settleWindow)):
				// The natural workload has been clean for a whole settle
				// window: this is the instant the fault stopped being in
				// effect for the world's own traffic.
				return now, nil
			case s.Exercised > 0:
				// Callers are still failing behind a control plane that
				// considers itself reconciled: keep waiting (DB5-007).
				quietSince = now
			case now.Sub(quietSince) >= quietBound:
				// Nothing exercises this path. Date the removal from the
				// control plane and leave the judgement to the episode's
				// own recovery verification.
				if reconciledAt.IsZero() {
					return now, nil
				}

				return reconciledAt, nil
			}
		}

		if !h.deps.Now().Before(deadline) {
			return time.Time{}, &provider.Error{
				Kind: provider.ErrorUnreachable, Ref: h.ref,
				Detail: "the episode workload did not settle after the fault was reverted",
			}
		}
		if err := h.deps.Sleep(ctx, settlePoll); err != nil {
			return time.Time{}, err
		}
	}
}

// awaitRolloutReconciled waits, within the recovery bound, for the controller
// to finish rolling out the restored image: every replica updated, no old
// replica left pending termination, and the updated replicas available.
//
// awaitReplacement cannot serve this: it is pod-crash-specific, keyed on the
// crashed pod's UID, and an image restore crashes no pod — any already-Ready
// pod (including the bad one) would satisfy it immediately. Rollout status is
// the primitive this package already uses for a template change that the
// controller must reconcile (see EnableRuntimeControl / RestoreRuntimeControl).
//
// A rollout that does not converge within the bound is reported as an error
// rather than as a completed recovery: recovery is never claimed on a
// workload the controller has not actually brought back.
func (h *kubeHandle) awaitRolloutReconciled(ctx context.Context) error {
	bound := defaultReplacementTimeout
	if h.t.ReplacementTimeoutSec > 0 {
		bound = time.Duration(h.t.ReplacementTimeoutSec) * time.Second
	}
	if err := h.kube.RolloutStatus(ctx, h.t.Namespace, h.t.Deployment, int(bound/time.Second)); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		return fmt.Errorf(
			"controller did not reconcile the restored image within %s: %w",
			bound,
			err,
		)
	}

	return nil
}

// awaitReplacement verifies, within a bound, that a Ready pod other than the
// crashed one exists, and returns when that pod became Ready.
func (h *kubeHandle) awaitReplacement(ctx context.Context, selector string, j journal) (time.Time, bool, error) {
	bound := defaultReplacementTimeout
	if h.t.ReplacementTimeoutSec > 0 {
		bound = time.Duration(h.t.ReplacementTimeoutSec) * time.Second
	}
	deadline := h.deps.Now().Add(bound)

	for {
		readyAt, found, err := h.replacementReadyAt(ctx, selector, j)
		if err != nil {
			return time.Time{}, false, err
		}
		if found {
			return readyAt, true, nil
		}

		if !h.deps.Now().Before(deadline) {
			return time.Time{}, false, nil
		}
		if err := h.deps.Sleep(ctx, replacementPoll); err != nil {
			return time.Time{}, false, err
		}
	}
}

func (h *kubeHandle) replacementReadyAt(ctx context.Context, selector string, j journal) (time.Time, bool, error) {
	pods, err := h.kube.ListPods(ctx, h.t.Namespace, selector)
	if err != nil {
		if ctx.Err() != nil {
			return time.Time{}, false, ctx.Err()
		}
		return time.Time{}, false, h.unreachable()
	}
	var readyAt time.Time
	found := false
	for _, p := range pods {
		if p.UID == j.PodUID || !p.Ready || p.Terminating || containsUID(j.PriorReadyUIDs, p.UID) {
			continue
		}
		// Readiness must be attributable to the post-crash restoration. A
		// missing or older transition cannot establish that ordering.
		if p.ReadyAt.IsZero() || p.ReadyAt.Before(time.Unix(j.At, 0)) {
			continue
		}
		found = true
		if readyAt.IsZero() || (!p.ReadyAt.IsZero() && p.ReadyAt.Before(readyAt)) {
			readyAt = p.ReadyAt
		}
	}
	return readyAt, found, nil
}

func (h *kubeHandle) readyPodUIDs(ctx context.Context, selector string) ([]string, error) {
	pods, err := h.kube.ListPods(ctx, h.t.Namespace, selector)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		return nil, h.unreachable()
	}

	uids := make([]string, 0, len(pods))
	for _, pod := range pods {
		if pod.Ready && !pod.Terminating && pod.UID != "" {
			uids = append(uids, pod.UID)
		}
	}
	sort.Strings(uids)

	return uids, nil
}

func containsUID(uids []string, uid string) bool {
	for _, candidate := range uids {
		if candidate == uid {
			return true
		}
	}

	return false
}

// resolvePod late-binds the crash target: the service's pods are listed by
// its own Deployment selector inside the bound episode namespace only, and
// the deterministic selectPod rule picks one. No Ready pod fails closed as an
// unreachable target, so the actuation is reported UNVERIFIABLE rather than
// pointed anywhere else.
func (h *kubeHandle) resolvePod(ctx context.Context, selector string) (kubectl.Pod, int, error) {
	pods, err := h.kube.ListPods(ctx, h.t.Namespace, selector)
	if err != nil {
		if ctx.Err() != nil {
			return kubectl.Pod{}, 0, ctx.Err()
		}

		return kubectl.Pod{}, 0, h.unreachable()
	}
	pod, candidates, ok := selectPod(pods)
	if !ok {
		return kubectl.Pod{}, 0, &provider.Error{Kind: provider.ErrorUnreachable, Ref: h.ref, Detail: "the service has no ready pod to crash"}
	}

	return pod, candidates, nil
}

// Sample reports the operations on the affected path in the window.
//
// For an episode-scoped target they are the episode's own workload: the
// synchronous calls the service's in-world callers made to it, and those
// that failed (workloadObserver). In qualification mode they are the
// qualification's own probes of ordinary traffic. Once the resolver is bound
// to an episode a fixed target has neither, and reports that rather than a
// count.
//
// For a pod crash it also carries the Kubernetes plane's own account
// (podReplaced): whether the crashed pod was terminated and replaced inside
// the window, which needs no traffic at all.
func (h *kubeHandle) Sample(ctx context.Context, key provider.MutationKey, from, to time.Time) (provider.Sample, error) {
	if !to.After(from) {
		return provider.Sample{}, fmt.Errorf("sample window must be non-empty")
	}
	var s provider.Sample
	switch {
	case h.observer != nil:
		var err error
		if s, err = h.observer.sample(ctx, from, to); err != nil {
			return provider.Sample{}, err
		}
	case h.episodeMode:
		return provider.Sample{}, errNoEpisodeEvidence(h.ref)
	default:
		s = h.ledger.sample(h.ref, from, to)
	}
	replaced, err := h.podReplaced(ctx, key, from, to)
	if err != nil {
		return provider.Sample{}, err
	}
	s.TargetReplaced = replaced

	return s, nil
}

// podReplaced reports whether, by the Kubernetes plane, the pod crash keyed
// by key terminated its pod and replaced it inside [from, to]: the crash was
// applied inside the window, the crashed pod (the journal's UID) is gone or
// terminating, and a pod with a new UID, outside the pre-crash serving set,
// became Ready no earlier than the crash and no later than to. Kubernetes
// dates both instants to the second, so the window's start is compared at
// that resolution. Any other key (no journal, another operation) is false.
func (h *kubeHandle) podReplaced(ctx context.Context, key provider.MutationKey, from, to time.Time) (bool, error) {
	j, exists, d, err := h.read(ctx, key)
	if err != nil {
		return false, err
	}
	if !exists || j.Op != opPodCrash || j.PodUID == "" {
		return false, nil
	}
	crashAt := time.Unix(j.At, 0)
	if crashAt.Before(from.Truncate(time.Second)) || !crashAt.Before(to) {
		return false, nil
	}
	pod, found, err := h.kube.GetPod(ctx, h.t.Namespace, j.Pod)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}

		return false, h.unreachable()
	}
	if found && pod.UID == j.PodUID && !pod.Terminating {
		return false, nil
	}
	readyAt, ok, err := h.replacementReadyAt(ctx, d.Selector, j)
	if err != nil || !ok {
		return false, err
	}

	return !readyAt.After(to), nil
}
