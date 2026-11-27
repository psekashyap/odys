package live

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// CP9 F6 regression: image-swap recovery declares CONTROLLER_RECONCILE, so
// Revert must not report success until the controller has actually rolled the
// restored image out.
//
// The pre-existing simulated cluster applies `set image` instantly and treats
// the Deployment template as the serving truth, so it cannot express the live
// failure: on a 1-replica RollingUpdate workload maxUnavailable rounds down to
// zero, and the bad pod keeps serving every request until the restored pod is
// Ready. reconcilingCluster below separates the two, which is the whole point.

// reconcilingCluster is the lowest layer only: every provider.Handle above it
// is real code. It distinguishes the Deployment template (specImage) from what
// the workload's only Ready endpoint actually runs (servingImage). The
// controller catches up exactly when a rollout is observed to completion,
// never as a side effect of writing the template.
type reconcilingCluster struct {
	mu sync.Mutex

	specImage    string
	servingImage string
	annotations  map[string]string
	pods         []*simPod
	seq          int

	// rolloutErr, when set, is a controller that never converges: the
	// rollout is still pending when the bound expires.
	rolloutErr error

	calls [][]string
}

func newReconcilingCluster() *reconcilingCluster {
	c := &reconcilingCluster{
		specImage:    goodImage,
		servingImage: goodImage,
		annotations:  map[string]string{},
	}
	c.seq++
	c.pods = append(c.pods, &simPod{name: "svc-a-0", uid: "uid-0", ready: true})

	return c
}

func (c *reconcilingCluster) snapshot() (spec, serving string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.specImage, c.servingImage
}

func (c *reconcilingCluster) annotation() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	joined := ""
	for _, v := range c.annotations {
		joined += v
	}

	return joined
}

// reconcile is the controller catching up with the template on its own, as it
// does while the faulted observation phase drives traffic: after the bad image
// is applied the bad pod really does end up serving every request.
func (c *reconcilingCluster) reconcile() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.servingImage = c.specImage
}

// makePodsReady is what the workload controller does over time while
// awaitReplacement polls.
func (c *reconcilingCluster) makePodsReady(at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, p := range c.pods {
		if !p.ready {
			p.readyAt = at
		}
		p.ready = true
	}
}

// callIndex is the index of the last call whose joined argv contains want, or
// -1. It makes ordering between two kubectl calls assertable.
func (c *reconcilingCluster) callIndex(want string) int {
	c.mu.Lock()
	defer c.mu.Unlock()

	found := -1
	for i, call := range c.calls {
		if strings.Contains(strings.Join(call, " "), want) {
			found = i
		}
	}

	return found
}

func (c *reconcilingCluster) countCalls(prefix string) int {
	c.mu.Lock()
	defer c.mu.Unlock()

	n := 0
	for _, call := range c.calls {
		if strings.HasPrefix(strings.Join(call, " "), prefix) {
			n++
		}
	}

	return n
}

// Run implements kubectl.Runner.
func (c *reconcilingCluster) Run(_ context.Context, args ...string) (kubectl.Result, error) {
	c.mu.Lock()
	c.calls = append(c.calls, append([]string(nil), args...))
	c.mu.Unlock()

	join := strings.Join(args, " ")
	c.mu.Lock()
	defer c.mu.Unlock()

	switch {
	case strings.HasPrefix(join, "get deployment "):
		return kubectl.Result{Stdout: mustJSON(map[string]any{
			"metadata": map[string]any{"annotations": c.annotations},
			"spec": map[string]any{
				"selector": map[string]any{"matchLabels": map[string]string{"app": testDeploy}},
				"template": map[string]any{"spec": map[string]any{"containers": []map[string]any{
					{"name": testContainer, "image": c.specImage},
				}}},
			},
		})}, nil

	case strings.HasPrefix(join, "set image deployment/"):
		// The template changes now; the workload does not. Until the
		// controller reconciles, the previous image keeps serving.
		kv := strings.SplitN(args[3], "=", 2)
		if kv[0] == testContainer {
			c.specImage = kv[1]
		}

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "rollout status "):
		if c.rolloutErr != nil {
			return kubectl.Result{}, c.rolloutErr
		}
		// A completed rollout means: updated replicas available and no old
		// replica left pending termination.
		c.servingImage = c.specImage

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "annotate deployment/"):
		if strings.HasSuffix(args[2], "-") && !strings.Contains(args[2], "=") {
			delete(c.annotations, strings.TrimSuffix(args[2], "-"))

			return kubectl.Result{}, nil
		}
		kv := strings.SplitN(args[2], "=", 2)
		c.annotations[kv[0]] = kv[1]

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "get pod ") && strings.HasSuffix(join, "--ignore-not-found -o json"):
		for _, p := range c.pods {
			if p.name == args[2] {
				return kubectl.Result{Stdout: mustJSON(podJSONWith(p, c.servingImage))}, nil
			}
		}

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "get pods "):
		items := []map[string]any{}
		for _, p := range c.pods {
			items = append(items, podJSONWith(p, c.servingImage))
		}

		return kubectl.Result{Stdout: mustJSON(map[string]any{"items": items})}, nil

	case strings.HasPrefix(join, "delete pod "):
		for i, p := range c.pods {
			if p.name == args[2] {
				c.pods = append(c.pods[:i], c.pods[i+1:]...)
				c.seq++
				c.pods = append(c.pods, &simPod{
					name: fmt.Sprintf("%s-r%d", testDeploy, c.seq),
					uid:  fmt.Sprintf("uid-%d", c.seq),
				})

				return kubectl.Result{}, nil
			}
		}

		return kubectl.Result{}, errors.New("kubectl command failed")
	}

	return kubectl.Result{}, fmt.Errorf("unexpected kubectl call: %s", join)
}

// reconcilingResolver builds a real Resolver over the reconciling cluster.
func reconcilingResolver(t *testing.T, c *reconcilingCluster) *Resolver {
	t.Helper()

	clk := newClock()
	cfg := Config{
		Targets: map[provider.Ref]Target{
			refKube: {
				Kind: "kubernetes", Namespace: testNS, Deployment: testDeploy,
				Container: testContainer, Pod: "svc-a-0",
				BadImages:             map[string]string{"1": badImage},
				ReplacementTimeoutSec: 30,
			},
		},
		Qualify: map[string]provider.Ref{
			"F-POD-CRASH": refKube, "F-BAD-DEPLOY": refKube,
		},
	}
	r, err := NewResolver(cfg, Deps{
		Kubectl: c,
		Now:     clk.now,
		Sleep: func(_ context.Context, d time.Duration) error {
			clk.advance(d)
			c.makePodsReady(clk.now()) // the controller catches up while we poll

			return nil
		},
		Getenv: func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("resolver: %v", err)
	}

	return r
}

// TestD5CP9F6ImageSwapRevertWaitsForControllerReconciliation is the CP9
// regression. Before the fix Revert returned as soon as `set image` was
// accepted, so the bad image was still the one serving traffic when
// VerifyRecovery opened its clean observation window and the recovery could
// never be proven. It now returns only once the controller has rolled the
// restored image out.
func TestD5CP9F6ImageSwapRevertWaitsForControllerReconciliation(t *testing.T) {
	c := newReconcilingCluster()
	ctx := context.Background()
	h, err := reconcilingResolver(t, c).Resolve(ctx, refKube)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	m := imageSwap("ep-qualify/F-BAD-DEPLOY")

	if r, err := h.Apply(ctx, m); err != nil || !r.Created {
		t.Fatalf("apply: %+v %v", r, err)
	}
	if spec, _ := c.snapshot(); spec != badImage {
		t.Fatalf("bad image not applied: %s", spec)
	}

	// The faulted phase runs: the controller rolls the bad image out, so the
	// bad pod is the workload's only Ready endpoint when recovery starts.
	// This is the live situation the old code returned into.
	c.reconcile()
	if _, serving := c.snapshot(); serving != badImage {
		t.Fatalf("precondition: bad image is not serving: %s", serving)
	}

	res, err := h.Revert(ctx, m.Key)
	if err != nil || !res.Removed {
		t.Fatalf("revert: %+v %v", res, err)
	}

	// (1) the configured good image is restored, exactly.
	spec, serving := c.snapshot()
	if spec != goodImage {
		t.Fatalf("restored template %q, want exactly %q", spec, goodImage)
	}

	// (2)+(3) the decisive assertion: at the moment Revert returned, the
	// restored image is what the workload actually serves. VerifyRecovery
	// opens its window here and requires zero degraded ops, so anything less
	// is a recovery claim the workload cannot support. Pre-fix this is still
	// badImage.
	if serving != goodImage {
		t.Fatalf(
			"Revert returned while %q was still serving: controller reconciliation was not awaited",
			serving,
		)
	}

	// The wait is the rollout observation, and it happens after the restore,
	// not before it.
	restore := c.callIndex("set image deployment/" + testDeploy)
	rollout := c.callIndex("rollout status")
	if rollout < 0 {
		t.Fatal("Revert never observed the rollout: it returned without awaiting reconciliation")
	}
	if rollout < restore {
		t.Fatalf("rollout observed at call %d, before the image restore at %d", rollout, restore)
	}
}

// TestD5CP9F6ImageSwapRevertDoesNotClaimRecoveryWhenRolloutFails pins the
// failure direction: a controller that does not converge within the bound must
// surface as a failed recovery, never as a completed one.
func TestD5CP9F6ImageSwapRevertDoesNotClaimRecoveryWhenRolloutFails(t *testing.T) {
	c := newReconcilingCluster()
	c.rolloutErr = errors.New("kubectl command failed")
	ctx := context.Background()
	h, err := reconcilingResolver(t, c).Resolve(ctx, refKube)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	m := imageSwap("ep-qualify/F-BAD-DEPLOY")

	if _, err := h.Apply(ctx, m); err != nil {
		t.Fatalf("apply: %v", err)
	}
	c.reconcile() // the bad image is serving when recovery is attempted

	res, err := h.Revert(ctx, m.Key)
	if err == nil {
		t.Fatal("revert reported success although the controller never reconciled")
	}
	if res.Removed {
		t.Fatalf("revert claimed removal on an unreconciled workload: %+v", res)
	}

	// The journal must stay active so a later attempt still restores, and so
	// nothing downstream can read this as a cleared fault.
	if a := c.annotation(); !strings.Contains(a, `"s":"`+stateActive+`"`) {
		t.Fatalf("journal was cleared despite a failed recovery: %s", a)
	}

	// The template is restored (the instruction was issued) but the workload
	// is not, and Revert said so rather than claiming otherwise.
	if spec, serving := c.snapshot(); spec != goodImage || serving != badImage {
		t.Fatalf("unexpected state: spec=%s serving=%s", spec, serving)
	}
}

// TestD5CP9F6RevertLeavesPodCrashRecoveryUnchanged pins that the repair is
// confined to image swap: F1 still recovers through awaitReplacement and never
// observes a rollout, which would be the wrong primitive for a crashed pod.
func TestD5CP9F6RevertLeavesPodCrashRecoveryUnchanged(t *testing.T) {
	c := newReconcilingCluster()
	ctx := context.Background()
	h, err := reconcilingResolver(t, c).Resolve(ctx, refKube)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	m := provider.Mutation{
		Key:       provider.MutationKey("ep-qualify/F-POD-CRASH"),
		Operation: opPodCrash,
		Params:    map[string]int64{"pod_count": 1},
		Expiry:    provider.ExpiryNone,
	}

	if r, err := h.Apply(ctx, m); err != nil || !r.Created {
		t.Fatalf("apply: %+v %v", r, err)
	}

	res, err := h.Revert(ctx, m.Key)
	if err != nil || !res.Removed {
		t.Fatalf("pod-crash revert regressed: %+v %v", res, err)
	}
	if n := c.countCalls("rollout status"); n != 0 {
		t.Fatalf("pod-crash recovery observed a rollout %d times; it must use awaitReplacement", n)
	}
	if a := c.annotation(); !strings.Contains(a, `"s":"`+stateCleared+`"`) {
		t.Fatalf("pod-crash journal not cleared: %s", a)
	}
	if spec, serving := c.snapshot(); spec != goodImage || serving != goodImage {
		t.Fatalf("pod-crash recovery touched images: spec=%s serving=%s", spec, serving)
	}
}
