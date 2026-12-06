package live

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/deployvariant"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// DEF-010 F-BAD-DEPLOY, offline.
//
// bdCluster is the lowest layer only: every handle, resolver, prober ledger
// and the qualification harness above it are real code. It models what the
// live blocker was about: a multi-replica RollingUpdate Deployment whose
// template, serving pods and kubelet-reported image digests are distinct
// facts, and a dataplane in which a pod running the bad-v1 build answers
// exactly the requests deployvariant.BadV1 selects with a failure, while its
// readiness stays healthy so the rollout completes.

const (
	bdNSUID   = "6f1f6c2e-0000-4000-8000-00000000d010"
	bdDepUID  = "6f1f6c2e-0000-4000-8000-00000000d011"
	bdRecipe  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	bdRev     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	otherImg  = "reg.example/arena/node@sha256:3333333333333333333333333333333333333333333333333333333333333333"
	goodDigID = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	badDigID  = "reg.example/arena/node-bad@sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

type bdPod struct {
	name, uid, image, imageID string
	ready, terminating        bool
	readyAt                   time.Time
}

type bdCluster struct {
	mu sync.Mutex

	now func() time.Time

	nsExists  bool
	nsUID     string
	nsLabels  map[string]string
	depUID    string
	depLabels map[string]string
	replicas  int
	spec      string
	ann       map[string]string
	pods      []*bdPod
	seq       int

	// imageIDOf is what the kubelet reports for a pod started from a ref.
	imageIDOf map[string]string
	// neverReady refs crash-loop: their pods never pass readiness, so a
	// rollout to them never completes (the never-ready shape).
	neverReady map[string]bool
	// failRestore makes every rollout of the good image fail.
	failRestore bool

	calls []string
	rr    int

	// good and bad are the image refs this cluster's dataplane treats as
	// the good and the bad-v1 build (cycle 2: real refs from sealed evidence).
	good, bad string
}

func newBDCluster(replicas int) *bdCluster {
	return newBDClusterRefs(replicas, goodImage, badImage, map[string]string{goodImage: goodDigID, badImage: badDigID})
}

func newBDClusterRefs(replicas int, good, bad string, imageIDOf map[string]string) *bdCluster {
	c := &bdCluster{
		nsExists: true, nsUID: bdNSUID,
		nsLabels:  map[string]string{ownedLabel: "true", managedByLabel: managedByValue},
		depUID:    bdDepUID,
		depLabels: map[string]string{ownedLabel: "true", managedByLabel: managedByValue, appNameLabel: testDeploy},
		replicas:  replicas, spec: good, ann: map[string]string{},
		imageIDOf:  imageIDOf,
		neverReady: map[string]bool{},
		good:       good, bad: bad,
	}
	for i := 0; i < replicas; i++ {
		c.addPodLocked(good, time.Time{})
	}

	return c
}

func (c *bdCluster) addPodLocked(image string, at time.Time) {
	c.seq++
	p := &bdPod{name: fmt.Sprintf("%s-%d", testDeploy, c.seq), uid: fmt.Sprintf("uid-%d", c.seq), image: image}
	if !c.neverReady[image] {
		p.ready, p.readyAt, p.imageID = true, at, c.imageIDOf[image]
	}
	c.pods = append(c.pods, p)
}

// rolloutLocked is the Deployment controller under RollingUpdate. A
// revision whose pods never pass readiness only ever gets its surge pod:
// the previous revision keeps serving and the rollout does not complete.
func (c *bdCluster) rolloutLocked(at time.Time) error {
	if c.neverReady[c.spec] {
		for _, p := range c.pods {
			if p.image == c.spec && !p.terminating {
				return errors.New("kubectl command failed")
			}
		}
		c.addPodLocked(c.spec, at)

		return errors.New("kubectl command failed")
	}
	if c.failRestore && c.spec == c.good {
		return errors.New("kubectl command failed")
	}
	have := 0
	for _, p := range c.pods {
		if p.terminating {
			continue
		}
		if p.image == c.spec {
			have++

			continue
		}
		p.terminating, p.ready = true, false
	}
	for ; have < c.replicas; have++ {
		c.addPodLocked(c.spec, at)
	}

	return nil
}

func (c *bdCluster) Run(_ context.Context, args ...string) (kubectl.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	join := strings.Join(args, " ")
	c.calls = append(c.calls, join)

	switch {
	case join == "get namespace "+testNS+" --ignore-not-found -o json":
		if !c.nsExists {
			return kubectl.Result{}, nil
		}

		return kubectl.Result{Stdout: mustJSON(map[string]any{"metadata": map[string]any{"name": testNS, "uid": c.nsUID, "labels": c.nsLabels}})}, nil

	case strings.HasPrefix(join, "get deployment "):
		return kubectl.Result{Stdout: mustJSON(map[string]any{
			"metadata": map[string]any{"uid": c.depUID, "labels": c.depLabels, "annotations": c.ann},
			"spec": map[string]any{
				"replicas": c.replicas,
				"selector": map[string]any{"matchLabels": map[string]string{appNameLabel: testDeploy}},
				"template": map[string]any{"spec": map[string]any{"containers": []map[string]any{{"name": testContainer, "image": c.spec}}}},
			},
		})}, nil

	case strings.HasPrefix(join, "set image deployment/"):
		kv := strings.SplitN(args[3], "=", 2)
		if kv[0] == testContainer {
			c.spec = kv[1]
		}

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "rollout status "):
		return kubectl.Result{}, c.rolloutLocked(c.now())

	case strings.HasPrefix(join, "annotate deployment/"):
		kv := strings.SplitN(args[2], "=", 2)
		c.ann[kv[0]] = kv[1]

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "get pods "):
		items := []map[string]any{}
		for _, p := range c.pods {
			meta := map[string]any{"name": p.name, "uid": p.uid}
			if p.terminating {
				meta["deletionTimestamp"] = "2026-03-01T12:00:00Z"
			}
			status := map[string]any{"phase": "Running"}
			if p.imageID != "" {
				status["containerStatuses"] = []map[string]any{{"name": testContainer, "imageID": p.imageID}}
			}
			if p.ready {
				status["conditions"] = []map[string]any{{"type": "Ready", "status": "True", "lastTransitionTime": p.readyAt.Format(time.RFC3339)}}
			}
			items = append(items, map[string]any{
				"metadata": meta,
				"spec":     map[string]any{"containers": []map[string]any{{"name": testContainer, "image": p.image}}},
				"status":   status,
			})
		}

		return kubectl.Result{Stdout: mustJSON(map[string]any{"items": items})}, nil
	}

	return kubectl.Result{}, fmt.Errorf("unexpected kubectl call: %s", join)
}

// request is one ordinary business request through the Service: it lands on
// a Ready, non-terminating pod round-robin, and a bad-v1 pod fails exactly the
// requests the variant selects. It reports whether the request failed.
func (c *bdCluster) request(input string) (failed bool, served bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var serving []*bdPod
	for _, p := range c.pods {
		if p.ready && !p.terminating {
			serving = append(serving, p)
		}
	}
	if len(serving) == 0 {
		return true, false
	}
	p := serving[c.rr%len(serving)]
	c.rr++
	if p.image == c.bad {
		return deployvariant.BadV1.Selected(input), true
	}

	return false, true
}

func (c *bdCluster) errorRate(prefix string, n int) float64 {
	failed := 0
	for i := 0; i < n; i++ {
		if f, _ := c.request(fmt.Sprintf("%s-%d", prefix, i)); f {
			failed++
		}
	}

	return float64(failed) / float64(n)
}

func (c *bdCluster) count(prefix string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, call := range c.calls {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}

	return n
}

func (c *bdCluster) servingImages() (good, bad int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range c.pods {
		if !p.ready || p.terminating {
			continue
		}
		if p.image == c.bad {
			bad++
		} else if p.image == c.good {
			good++
		}
	}

	return good, bad
}

func (c *bdCluster) journal() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := ""
	for _, v := range c.ann {
		out += v
	}

	return out
}

type bdProber struct {
	c  *bdCluster
	mu sync.Mutex
	n  int
}

func (p *bdProber) Probe(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	p.mu.Lock()
	p.n++
	in := fmt.Sprintf("probe-%d", p.n)
	p.mu.Unlock()
	failed, _ := p.c.request(in)

	return failed, nil
}

func bdBinding(minReplicas int) *BadDeployBinding {
	return &BadDeployBinding{
		Schema: BadDeploySchemaV1, GoodImage: goodImage,
		NamespaceUID: bdNSUID, DeploymentUID: bdDepUID, MinReplicas: minReplicas,
		Variants: map[string]BadVariantBinding{"1": {Image: badImage, Variant: deployvariant.BadV1.Name, RecipeSHA256: bdRecipe, SourceRevision: bdRev}},
	}
}

func bdTarget(minReplicas int) Target {
	return Target{
		Kind: provider.KindKubernetes, Namespace: testNS, Deployment: testDeploy, Container: testContainer,
		BadImages: map[string]string{"1": badImage}, ReplacementTimeoutSec: 30, ProbeURL: "http://127.0.0.1:1/work",
		BadDeploy: bdBinding(minReplicas),
	}
}

type bdWorld struct {
	clk *clock
	c   *bdCluster
	r   *Resolver
}

func newBDWorld(t *testing.T, replicas int, mutate func(*Config)) *bdWorld {
	t.Helper()

	return newBDWorldOn(t, newBDCluster(replicas), mutate)
}

func newBDWorldOn(t *testing.T, c *bdCluster, mutate func(*Config)) *bdWorld {
	t.Helper()
	w := &bdWorld{clk: newClock(), c: c}
	w.c.now = w.clk.now
	cfg := Config{
		Targets:  map[provider.Ref]Target{refKube: bdTarget(2)},
		Qualify:  map[string]provider.Ref{actuator.ActuatorBadDeploy: refKube},
		PhaseSec: 5,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	r, err := NewResolver(cfg, Deps{
		Kubectl:   w.c,
		Now:       w.clk.now,
		Sleep:     func(ctx context.Context, d time.Duration) error { w.clk.advance(d); return ctx.Err() },
		Getenv:    func(string) string { return "" },
		NewProber: func(Target, RowLocker) Prober { return &bdProber{c: w.c} },
	})
	if err != nil {
		t.Fatalf("resolver: %v", err)
	}
	w.r = r

	return w
}

func (w *bdWorld) handle(t *testing.T) provider.Handle {
	t.Helper()
	h, err := w.r.Resolve(context.Background(), refKube)
	if err != nil {
		t.Fatal(err)
	}

	return h
}

// TestDEF010RegressionObservableAtTwoReplicasAndRollbackRecovers is the
// DEF-010 core: replicas=2, the bad-v1 build takes over the whole serving
// set (readiness passes, the rollout completes), the regression is visible
// to ordinary requests at the variant's rate, and the rollback restores the
// pinned good digest on every serving pod with the regression gone.
func TestDEF010RegressionObservableAtTwoReplicasAndRollbackRecovers(t *testing.T) {
	w := newBDWorld(t, 2, nil)
	ctx := context.Background()
	h := w.handle(t)

	if rate := w.c.errorRate("baseline", 4000); rate != 0 {
		t.Fatalf("baseline error rate %.3f", rate)
	}

	m := imageSwap("ep-qualify/F-BAD-DEPLOY")
	res, err := h.Apply(ctx, m)
	if err != nil || !res.Created {
		t.Fatalf("apply: %+v %v", res, err)
	}
	if good, bad := w.c.servingImages(); good != 0 || bad != 2 {
		t.Fatalf("after Apply the serving set is good=%d bad=%d, want the whole set bad", good, bad)
	}
	in, err := h.Inspect(ctx, m.Key)
	if err != nil || in.Presence != provider.Present {
		t.Fatalf("inspect: %+v %v", in, err)
	}
	rate := w.c.errorRate("faulted", 8000)
	if rate < 0.22 || rate > 0.28 {
		t.Fatalf("regression at replicas=2 realized %.3f, want ~0.25", rate)
	}
	j := w.c.journal()
	if !strings.Contains(j, `"g":"`+goodImage+`"`) || !strings.Contains(j, `"b":"`+badImage+`"`) {
		t.Fatalf("journal does not bind the exact good/bad digests: %s", j)
	}

	rr, err := h.Revert(ctx, m.Key)
	if err != nil || !rr.Removed {
		t.Fatalf("revert: %+v %v", rr, err)
	}
	if good, bad := w.c.servingImages(); good != 2 || bad != 0 {
		t.Fatalf("after Revert good=%d bad=%d", good, bad)
	}
	in, err = h.Inspect(ctx, m.Key)
	if err != nil || in.Presence != provider.Absent || in.Cause != provider.ClearedByRevert {
		t.Fatalf("inspect after revert: %+v %v", in, err)
	}
	if rate := w.c.errorRate("recovered", 4000); rate != 0 {
		t.Fatalf("recovered error rate %.3f", rate)
	}
	// Duplicate recovery is a no-op; a repeated Apply never re-injects.
	if _, err := h.Revert(ctx, m.Key); err != nil {
		t.Fatal(err)
	}
	sets := w.c.count("set image")
	if r, err := h.Apply(ctx, m); err != nil || r.Created || w.c.count("set image") != sets {
		t.Fatalf("re-apply after restore re-injected: %+v %v", r, err)
	}
}

// TestDEF010GateAShapedQualificationPassesAtTwoReplicas runs the real
// qualification harness (inject, observe actuation, observe effect, recover,
// dataplane stabilization, formal recovery window) over the bound target.
func TestDEF010GateAShapedQualificationPassesAtTwoReplicas(t *testing.T) {
	w := newBDWorld(t, 2, nil)
	rep, err := RunQualification(context.Background(), actuator.ActuatorBadDeploy, w.r)
	if err != nil || !rep.Passed {
		t.Fatalf("qualification: passed=%v err=%v steps=%+v", rep.Passed, err, rep.Steps)
	}
	if good, bad := w.c.servingImages(); good != 2 || bad != 0 {
		t.Fatalf("after qualification good=%d bad=%d", good, bad)
	}
	effect, verdict := false, false
	for _, s := range rep.Steps {
		if s.Name == actuator.StepCleanupRecover {
			t.Fatalf("a passing run needed cleanup: %+v", rep.Steps)
		}
		if s.Evidence == nil {
			continue
		}
		ex, aff := f6obs(*s.Evidence, "exercised_ops"), f6obs(*s.Evidence, "bad_image_ops")
		switch s.Name {
		case actuator.StepObserveEffect:
			// The faulted phase saw the regression on ordinary probes, at
			// a rate consistent with bad-v1 and far from an outage.
			effect = ex >= 20 && aff > 0 && aff*100 <= ex*50
			t.Logf("faulted phase: %d/%d probes failed", aff, ex)
		case actuator.StepVerifyRecovery:
			verdict = ex >= 20 && aff == 0
		}
	}
	if !effect || !verdict {
		t.Fatalf("effect=%v recovery=%v steps=%+v", effect, verdict, rep.Steps)
	}
}

func TestDEF010NegativePathsRefuseBeforeAnyMutation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*bdCluster)
		m      provider.Mutation
		want   string
	}{
		{"unknown variant", nil, provider.Mutation{Key: "ep-qualify/F-BAD-DEPLOY", Operation: opImageSwap, Params: map[string]int64{"bad_variant": 2, "restore_on_recover": 1}, Expiry: provider.ExpiryNone}, "not a registered bad image"},
		{"namespace not owned", func(c *bdCluster) { delete(c.nsLabels, ownedLabel) }, imageSwap("ep-qualify/F-BAD-DEPLOY"), "not an owned arena-ctl world"},
		{"namespace missing", func(c *bdCluster) { c.nsExists = false }, imageSwap("ep-qualify/F-BAD-DEPLOY"), "not an owned arena-ctl world"},
		{"namespace UID differs", func(c *bdCluster) { c.nsUID = "other" }, imageSwap("ep-qualify/F-BAD-DEPLOY"), "namespace UID"},
		{"deployment not owned", func(c *bdCluster) { c.depLabels[managedByLabel] = "helm" }, imageSwap("ep-qualify/F-BAD-DEPLOY"), "not an owned arena-ctl workload"},
		{"deployment UID differs", func(c *bdCluster) { c.depUID = "other" }, imageSwap("ep-qualify/F-BAD-DEPLOY"), "deployment UID"},
		{"template digest differs", func(c *bdCluster) { c.spec = otherImg }, imageSwap("ep-qualify/F-BAD-DEPLOY"), "not the bound good image digest"},
		{"running digest differs", func(c *bdCluster) { c.pods[0].imageID = "sha256:" + strings.Repeat("4", 64) }, imageSwap("ep-qualify/F-BAD-DEPLOY"), "not wholly the pinned good digest"},
		{"running digest unknown", func(c *bdCluster) { c.pods[1].imageID = "" }, imageSwap("ep-qualify/F-BAD-DEPLOY"), "not wholly the pinned good digest"},
		{"replicas below binding", func(c *bdCluster) { c.replicas = 1; c.pods = c.pods[:1] }, imageSwap("ep-qualify/F-BAD-DEPLOY"), "desired replicas 1"},
		{"capacity not serving", func(c *bdCluster) { c.pods[1].ready = false }, imageSwap("ep-qualify/F-BAD-DEPLOY"), "only 1 of 2 replicas"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newBDWorld(t, 2, nil)
			if tc.mutate != nil {
				tc.mutate(w.c)
			}
			_, err := w.handle(t).Apply(context.Background(), tc.m)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
			if n := w.c.count("set image") + w.c.count("annotate"); n != 0 {
				t.Fatalf("refused Apply still mutated the workload (%d writes)", n)
			}
		})
	}
}

// TestDEF010BadDigestMismatchFailsClosedAndCleanupRestores: the bad ref is
// rolled out but the kubelet runs some other digest under it. Activation is
// refused, and the qualification cleanup restores the good digest.
func TestDEF010BadDigestMismatchFailsClosedAndCleanupRestores(t *testing.T) {
	w := newBDWorld(t, 2, nil)
	w.c.imageIDOf[badImage] = "sha256:" + strings.Repeat("5", 64)
	rep, err := RunQualification(context.Background(), actuator.ActuatorBadDeploy, w.r)
	if err == nil || rep.Passed || !strings.Contains(err.Error(), "digest other than the pinned one") {
		t.Fatalf("digest mismatch qualified or failed for the wrong reason: %v", err)
	}
	requireCleanupOK(t, rep)
	if good, bad := w.c.servingImages(); good != 2 || bad != 0 {
		t.Fatalf("cleanup left good=%d bad=%d", good, bad)
	}
}

// TestDEF010NeverReadyBadBuildFailsClosedAndCleanupRestores: the old
// DEF-010 shape (a bad build that never passes readiness) can no longer
// masquerade as an injected fault: activation fails within the bound.
func TestDEF010NeverReadyBadBuildFailsClosedAndCleanupRestores(t *testing.T) {
	w := newBDWorld(t, 2, nil)
	w.c.neverReady[badImage] = true
	rep, err := RunQualification(context.Background(), actuator.ActuatorBadDeploy, w.r)
	if err == nil || rep.Passed {
		t.Fatal("a never-ready bad build qualified")
	}
	requireCleanupOK(t, rep)
	if good, bad := w.c.servingImages(); good != 2 || bad != 0 {
		t.Fatalf("cleanup left good=%d bad=%d", good, bad)
	}
}

// TestDEF010RollbackFailureFailsClosed: the controller never rolls the good
// image back. Revert reports the failure, the journal stays active, and the
// fault is still reported present: nothing can read it as recovered.
func TestDEF010RollbackFailureFailsClosed(t *testing.T) {
	w := newBDWorld(t, 2, nil)
	ctx := context.Background()
	h := w.handle(t)
	m := imageSwap("ep-qualify/F-BAD-DEPLOY")
	if _, err := h.Apply(ctx, m); err != nil {
		t.Fatal(err)
	}
	w.c.failRestore = true
	res, err := h.Revert(ctx, m.Key)
	if err == nil || res.Removed {
		t.Fatalf("revert claimed recovery: %+v %v", res, err)
	}
	if !strings.Contains(w.c.journal(), `"s":"`+stateActive+`"`) {
		t.Fatalf("journal cleared despite failed rollback: %s", w.c.journal())
	}
	if in, err := h.Inspect(ctx, m.Key); err != nil || in.Presence != provider.Present {
		t.Fatalf("failed rollback not reported present: %+v %v", in, err)
	}

	// Restored good template whose pods run a foreign digest: still refused.
	w.c.failRestore = false
	w.c.imageIDOf[goodImage] = "sha256:" + strings.Repeat("6", 64)
	if res, err := h.Revert(ctx, m.Key); err == nil || res.Removed {
		t.Fatalf("restore onto a foreign good digest claimed recovery: %+v %v", res, err)
	}
	if !strings.Contains(w.c.journal(), `"s":"`+stateActive+`"`) {
		t.Fatal("journal cleared on a digest-mismatched restore")
	}
}

// TestDEF010RevertRefusesUnownedWorkload: ownership is re-checked before
// the restore; a namespace that stopped being an owned world is never
// written to.
func TestDEF010RevertRefusesUnownedWorkload(t *testing.T) {
	w := newBDWorld(t, 2, nil)
	ctx := context.Background()
	h := w.handle(t)
	m := imageSwap("ep-qualify/F-BAD-DEPLOY")
	if _, err := h.Apply(ctx, m); err != nil {
		t.Fatal(err)
	}
	sets := w.c.count("set image")
	w.c.nsLabels = map[string]string{}
	if _, err := h.Revert(ctx, m.Key); err == nil || !strings.Contains(err.Error(), "owned") {
		t.Fatalf("revert on an unowned namespace: %v", err)
	}
	if w.c.count("set image") != sets {
		t.Fatal("revert wrote to an unowned namespace")
	}
}

func TestDEF010BindingValidation(t *testing.T) {
	base := func() Config {
		return Config{Targets: map[provider.Ref]Target{refKube: bdTarget(2)}, Qualify: map[string]provider.Ref{actuator.ActuatorBadDeploy: refKube}}
	}
	if err := base().Validate(); err != nil {
		t.Fatalf("valid binding refused: %v", err)
	}
	bad := map[string]func(*Target){
		"schema":        func(t *Target) { t.BadDeploy.Schema = "v0" },
		"unpinned good": func(t *Target) { t.BadDeploy.GoodImage = "reg.example/arena/node:latest" },
		"unpinned bad": func(t *Target) {
			v := t.BadDeploy.Variants["1"]
			v.Image = "reg.example/bad:1"
			t.BadDeploy.Variants["1"] = v
			t.BadImages["1"] = v.Image
		},
		"bad equals good": func(t *Target) {
			v := t.BadDeploy.Variants["1"]
			v.Image = goodImage
			t.BadDeploy.Variants["1"] = v
			t.BadImages["1"] = goodImage
		},
		"bad_images differs": func(t *Target) { t.BadImages["1"] = otherImg },
		"extra bad image":    func(t *Target) { t.BadImages["2"] = otherImg },
		"unknown variant":    func(t *Target) { v := t.BadDeploy.Variants["1"]; v.Variant = "bad-v9"; t.BadDeploy.Variants["1"] = v },
		"no recipe":          func(t *Target) { v := t.BadDeploy.Variants["1"]; v.RecipeSHA256 = ""; t.BadDeploy.Variants["1"] = v },
		"no revision": func(t *Target) {
			v := t.BadDeploy.Variants["1"]
			v.SourceRevision = "abc"
			t.BadDeploy.Variants["1"] = v
		},
		"no UIDs":       func(t *Target) { t.BadDeploy.NamespaceUID = "" },
		"replicas zero": func(t *Target) { t.BadDeploy.MinReplicas = 0 },
		"replicas huge": func(t *Target) { t.BadDeploy.MinReplicas = 11 },
		"variant number 0": func(t *Target) {
			t.BadDeploy.Variants["0"] = t.BadDeploy.Variants["1"]
			delete(t.BadDeploy.Variants, "1")
			t.BadImages = map[string]string{"0": badImage}
		},
		"wrong kind": func(t *Target) { t.Kind = provider.KindRedis },
	}
	for name, f := range bad {
		c := base()
		tg := c.Targets[refKube]
		b := *tg.BadDeploy
		b.Variants = map[string]BadVariantBinding{"1": tg.BadDeploy.Variants["1"]}
		tg.BadDeploy = &b
		tg.BadImages = map[string]string{"1": badImage}
		f(&tg)
		c.Targets[refKube] = tg
		if err := c.Validate(); err == nil {
			t.Errorf("%s: invalid binding accepted", name)
		}
	}

	// Gate-A (production wrapper) refuses an unbound F-BAD-DEPLOY target;
	// unbound legacy targets outside Gate-A keep validating.
	c := base()
	tg := c.Targets[refKube]
	tg.BadDeploy = nil
	c.Targets[refKube] = tg
	if err := c.Validate(); err != nil {
		t.Fatalf("legacy target refused outside Gate-A: %v", err)
	}
	c.QualificationAttemptID = "gatea-" + strings.Repeat("c", 64)
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), BadDeploySchemaV1) {
		t.Fatalf("Gate-A accepted an unbound F-BAD-DEPLOY target: %v", err)
	}
	c = base()
	c.QualificationAttemptID = "gatea-" + strings.Repeat("c", 64)
	if err := c.Validate(); err != nil {
		t.Fatalf("Gate-A refused a bound target: %v", err)
	}
}

// The selector can never be injected through the Kubernetes adapter: only
// the image carries it.
func TestDEF010VariantIsNeverAdapterWritableEnv(t *testing.T) {
	for _, n := range kubectl.AllowedEnv {
		if n == deployvariant.EnvVariant {
			t.Fatalf("%s is adapter-writable", n)
		}
	}
}

func TestDEF010RunningDigestForms(t *testing.T) {
	for in, want := range map[string]bool{
		"sha256:" + strings.Repeat("a", 64):                                 true,
		"docker.io/library/x@sha256:" + strings.Repeat("a", 64):             true,
		"docker-pullable://reg.example/x@sha256:" + strings.Repeat("a", 64): true,
		"sha256:" + strings.Repeat("a", 63):                                 false,
		"":                                                                  false,
		"sha256:" + strings.Repeat("A", 64):                                 false,
	} {
		if _, ok := runningDigest(in); ok != want {
			t.Errorf("runningDigest(%q) = %v", in, ok)
		}
	}
}

func requireCleanupOK(t *testing.T, rep actuator.QualificationReport) {
	t.Helper()
	for _, s := range rep.Steps {
		if s.Name == actuator.StepCleanupRecover {
			if s.Status != "OK" {
				t.Fatalf("cleanup %+v", s)
			}

			return
		}
	}
	t.Fatalf("no cleanup step: %+v", rep.Steps)
}
