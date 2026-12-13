package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// F6 recovery stabilization, live side.
//
// An earlier live run (V5 in the test names) observed: rollout complete, the good pod the sole Ready endpoint, the
// bad pod still Terminating, and yet the first service-path requests after
// that still failed for ~2s. The formal recovery window opened immediately
// and required zero degraded probes, so a correctly recovered F6 was reported
// RECOVERY_NOT_OBSERVED. stabCluster models exactly that: the pod view is
// revision-exact, the terminating bad pod stays listed, and the dataplane
// lags the endpoint view by a scripted number of requests.

type stabPod struct {
	name, uid, image   string
	ready, terminating bool
}

type stabCluster struct {
	mu sync.Mutex

	spec        string
	annotations map[string]string
	pods        []*stabPod
	seq         int

	// rolloutErr is a controller that never converges.
	rolloutErr error
	// keepBadServing is a rollout that reports complete while the bad
	// revision is still a Ready, non-terminating endpoint.
	keepBadServing bool
}

func newStabCluster() *stabCluster {
	c := &stabCluster{spec: goodImage, annotations: map[string]string{}}
	c.addPodLocked(goodImage)

	return c
}

func (c *stabCluster) addPodLocked(image string) {
	c.seq++
	c.pods = append(c.pods, &stabPod{name: fmt.Sprintf("%s-%d", testDeploy, c.seq), uid: fmt.Sprintf("uid-%d", c.seq), image: image, ready: true})
}

// convergeLocked is the Deployment controller: old-revision pods start
// terminating (and leave the endpoints) but stay listed, and one Ready pod of
// the template revision exists.
func (c *stabCluster) convergeLocked() {
	have := false
	for _, p := range c.pods {
		if p.terminating {
			continue
		}
		if p.image == c.spec {
			have = true

			continue
		}
		if c.keepBadServing && p.image == badImage {
			continue
		}
		p.terminating, p.ready = true, false
	}
	if !have {
		c.addPodLocked(c.spec)
	}
}

// converge runs the controller while the bad template is live: it is how the
// faulted phase ends up with the bad pod as the only endpoint.
func (c *stabCluster) convergeIfFaulted() {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.spec == badImage {
		c.convergeLocked()
	}
}

// servingState is what a request to the Service can reach right now.
func (c *stabCluster) servingState() (good, bad int) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, p := range c.pods {
		if !p.ready || p.terminating {
			continue
		}
		if p.image == badImage {
			bad++
		} else {
			good++
		}
	}

	return good, bad
}

// reviveBad puts the old bad pod back into the serving set.
func (c *stabCluster) reviveBad() {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, p := range c.pods {
		if p.image == badImage {
			p.terminating, p.ready = false, true
		}
	}
}

func (c *stabCluster) setSpec(image string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.spec = image
}

// setJournalState rewrites the single journal's state.
func (c *stabCluster) setJournalState(state string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	for k, v := range c.annotations {
		var j journal
		if json.Unmarshal([]byte(v), &j) == nil {
			j.State = state
			b, _ := json.Marshal(j)
			c.annotations[k] = string(b)
		}
	}
}

func (c *stabCluster) Run(_ context.Context, args ...string) (kubectl.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	join := strings.Join(args, " ")
	switch {
	case join == "get namespace kube-system -o jsonpath={.metadata.uid}":
		return kubectl.Result{Stdout: []byte(testClusterUID)}, nil

	case strings.HasPrefix(join, "get deployment "):
		return kubectl.Result{Stdout: mustJSON(map[string]any{
			"metadata": map[string]any{"annotations": c.annotations},
			"spec": map[string]any{
				"selector": map[string]any{"matchLabels": map[string]string{"app": testDeploy}},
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
		if c.rolloutErr != nil {
			return kubectl.Result{}, c.rolloutErr
		}
		c.convergeLocked()

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "annotate deployment/"):
		kv := strings.SplitN(args[2], "=", 2)
		c.annotations[kv[0]] = kv[1]

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "get pods "):
		items := []map[string]any{}
		for _, p := range c.pods {
			items = append(items, podJSONWith(&simPod{name: p.name, uid: p.uid, ready: p.ready, terminating: p.terminating}, p.image))
		}

		return kubectl.Result{Stdout: mustJSON(map[string]any{"items": items})}, nil
	}

	return kubectl.Result{}, fmt.Errorf("unexpected kubectl call: %s", join)
}

// dataplane is the service path as requests see it. While the bad revision
// can serve, or nothing serves, every request fails: that is the fault. Once
// only the good revision serves, the first len(lag) requests follow the
// script (true = degraded) and later ones return tail: the lag between the
// endpoint view and the dataplane.
type dataplane struct {
	c *stabCluster

	mu      sync.Mutex
	lag     []bool
	tail    bool
	after   int // requests served after the fault, once only good serves
	faulted int
	onReq   func(after int)
}

func (d *dataplane) request() (degraded bool) {
	good, bad := d.c.servingState()
	d.mu.Lock()
	if bad > 0 || good == 0 {
		d.faulted++
		d.mu.Unlock()

		return true
	}
	if d.faulted == 0 {
		// Before the fault ever reached the service: healthy, and not part
		// of any recovery.
		d.mu.Unlock()

		return false
	}
	d.after++
	n := d.after
	if n <= len(d.lag) {
		degraded = d.lag[n-1]
	} else {
		degraded = d.tail
	}
	hook := d.onReq
	d.mu.Unlock()
	if hook != nil {
		hook(n)
	}

	return degraded
}

func (d *dataplane) served() int {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.after
}

type dataplaneProber struct{ d *dataplane }

func (p dataplaneProber) Probe(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}

	return p.d.request(), nil
}

type stabWorld struct {
	clk *clock
	c   *stabCluster
	d   *dataplane
	r   *Resolver
}

// newStabWorld builds a real Resolver over the stab cluster. With probeURL
// set, the resolver's own HTTPProber drives the service path.
func newStabWorld(t *testing.T, probeURL string) *stabWorld {
	t.Helper()

	w := &stabWorld{clk: newClock(), c: newStabCluster()}
	w.d = &dataplane{c: w.c}
	target := Target{
		Kind: "kubernetes", Namespace: testNS, Deployment: testDeploy, Container: testContainer,
		BadImages: map[string]string{"1": badImage}, ReplacementTimeoutSec: 120, ProbeURL: probeURL,
	}
	cfg := Config{
		Targets:  map[provider.Ref]Target{refKube: target},
		Qualify:  map[string]provider.Ref{actuator.ActuatorBadDeploy: refKube, actuator.ActuatorPodCrash: refKube},
		PhaseSec: 5,
	}
	deps := Deps{
		Kubectl: w.c,
		Now:     w.clk.now,
		Sleep: func(ctx context.Context, d time.Duration) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			w.clk.advance(d)
			w.c.convergeIfFaulted()

			return nil
		},
		Getenv: func(k string) string {
			if k == EnvKubeContext {
				return "kind-arena-test"
			}

			return ""
		},
	}
	if probeURL == "" {
		deps.NewProber = func(Target, RowLocker) Prober { return dataplaneProber{d: w.d} }
	}
	r, err := NewResolver(cfg, deps)
	if err != nil {
		t.Fatal(err)
	}
	w.r = r

	return w
}

var f6Key = fault.IdempotencyKeyFor("ep-qualify", actuator.ActuatorBadDeploy)

// reverted applies the bad image, lets it become the only endpoint, and
// reverts it through the real handle: the state stabilization starts from.
func (w *stabWorld) reverted(t *testing.T) {
	t.Helper()

	ctx := context.Background()
	h, err := w.r.Resolve(ctx, refKube)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Apply(ctx, imageSwap(string(f6Key))); err != nil {
		t.Fatalf("apply: %v", err)
	}
	w.c.convergeIfFaulted()
	if good, bad := w.c.servingState(); good != 0 || bad != 1 {
		t.Fatalf("precondition: bad pod is not the sole endpoint: good=%d bad=%d", good, bad)
	}
	if !w.d.request() {
		t.Fatal("precondition: the bad revision served a request cleanly")
	}
	if res, err := h.Revert(ctx, f6Key); err != nil || !res.Removed {
		t.Fatalf("revert: %+v %v", res, err)
	}
}

func field(d actuator.Diagnostic, name string) string {
	for _, f := range d.Fields {
		if f.Name == name {
			return f.Value
		}
	}

	return "<absent>"
}

func wantFields(t *testing.T, d actuator.Diagnostic, kv ...string) {
	t.Helper()

	for i := 0; i+1 < len(kv); i += 2 {
		if got := field(d, kv[i]); got != kv[i+1] {
			t.Errorf("%s: %s=%s, want %s\n%s", d.Phase, kv[i], got, kv[i+1], d)
		}
	}
}

func verdictEvidence(t *testing.T, rep actuator.QualificationReport) fault.Evidence {
	t.Helper()

	for _, s := range rep.Steps {
		if s.Name == actuator.StepVerifyRecovery && s.Evidence != nil {
			return *s.Evidence
		}
	}
	t.Fatalf("no verify_recovery evidence: %+v", rep.Steps)

	return fault.Evidence{}
}

func f6obs(ev fault.Evidence, signal string) int64 {
	for _, o := range ev.Observations {
		if o.Signal == signal {
			return o.Value
		}
	}

	return -1
}

// TestD5CP9F6V5FailureShapeStabilizesThenRecovers is the exact V5 shape,
// through the real gate path (RecordQualification) and the resolver's real
// HTTPProber against a loopback service: reconciliation reports complete,
// the endpoint view is good-only, the bad pod object is still Terminating,
// and the service path answers FAIL, FAIL, then SUCCESS. The failures land in
// dataplane stabilization, the clean streak opens the formal window, the
// strict formal window is fully clean, and a receipt is recorded.
func TestD5CP9F6V5FailureShapeStabilizesThenRecovers(t *testing.T) {
	baseline := runtime.NumGoroutine()

	var w *stabWorld
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		if w.d.request() {
			rw.WriteHeader(http.StatusBadGateway)

			return
		}
		rw.WriteHeader(http.StatusOK)
	}))
	w = newStabWorld(t, srv.URL)
	w.d.lag = []bool{true, true}

	store, _ := receiptStore(t)
	rep, err := RecordQualification(context.Background(), actuator.ActuatorBadDeploy, w.r, store, testBuild)
	if err != nil || !rep.Passed {
		t.Fatalf("V5 shape did not qualify: %v\n%+v", err, rep)
	}
	if _, err := os.Stat(store.Path(actuator.ActuatorBadDeploy)); err != nil {
		t.Fatalf("no receipt recorded: %v", err)
	}

	if len(rep.Diagnostics) != 1 {
		t.Fatalf("diagnostics %+v", rep.Diagnostics)
	}
	sd := rep.Diagnostics[0]
	if sd.Phase != actuator.PhaseDataplaneStabilization {
		t.Fatalf("phase %s", sd.Phase)
	}
	// FAIL, FAIL were absorbed by stabilization; four clean in a row opened
	// the formal window. The bad pod object was still Terminating and did not
	// block anything, because it was not serving.
	wantFields(t, sd,
		"outcome", "STABILIZED", "probes_total", "6", "probes_degraded", "2", "probes_clean", "4",
		"clean_streak", "4", "required_streak", "4", "first_degraded_ms", "0", "last_degraded_ms", "250",
		"endpoint_wait_rounds", "0", "mutation_journal_cleared", "true", "mutation_present", "false",
		"template_restored", "true", "serving_pods", "1", "serving_good", "1", "serving_bad", "0",
		"terminating_pods", "2", "terminating_bad", "1")

	// The formal window is untouched and strict: 20 probes, all clean.
	ev := verdictEvidence(t, rep)
	if f6obs(ev, "exercised_ops") != 20 || f6obs(ev, "bad_image_ops") != 0 || f6obs(ev, "mutation_present") != 0 {
		t.Fatalf("formal window %+v", ev.Observations)
	}
	// 2 lagging + 4 streak + 20 formal requests reached the recovered path.
	if n := w.d.served(); n != 26 {
		t.Fatalf("%d post-recovery requests, want 26", n)
	}

	srv.Close()
	srv.Client().CloseIdleConnections()
	http.DefaultTransport.(*http.Transport).CloseIdleConnections()
	assertNoGoroutineLeak(t, baseline)
}

// TestD5CP9F6PreRepairSemanticsFailTheV5Shape pins why the repair exists:
// the same world with the stabilization hook removed (the V5 sequence,
// formal window straight after Revert) reports RECOVERY_NOT_OBSERVED.
func TestD5CP9F6PreRepairSemanticsFailTheV5Shape(t *testing.T) {
	w := newStabWorld(t, "")
	w.d.lag = []bool{true, true}

	reg := fault.NewRegistry()
	if err := actuator.RegisterAll(reg, actuator.Env{Resolver: w.r, Now: w.r.deps.Now}); err != nil {
		t.Fatal(err)
	}
	env, err := w.r.QualificationEnv(actuator.ActuatorBadDeploy, reg)
	if err != nil {
		t.Fatal(err)
	}
	if env.StabilizeRecovery == nil {
		t.Fatal("F6 qualification is not wired for stabilization")
	}
	env.StabilizeRecovery = nil // V5

	rep, err := actuator.Qualify(context.Background(), actuator.ActuatorBadDeploy, env)
	if err == nil || rep.Passed {
		t.Fatal("pre-repair semantics passed the V5 shape; the regression test proves nothing")
	}
	if last := rep.Steps[len(rep.Steps)-1]; last.Name != actuator.StepVerifyRecovery || last.Status != string(episode.RecoveryNotObserved) {
		t.Fatalf("last step %+v", last)
	}
	// The V5 diagnostic gap is closed too: the failure says what it saw.
	fd := rep.Diagnostics[len(rep.Diagnostics)-1]
	wantFields(t, fd, "probes_total", "20", "probes_degraded", "2", "probes_clean", "18",
		"first_degraded_ms", "0", "last_degraded_ms", "250", "serving_good", "1", "serving_bad", "0",
		"terminating_bad", "1", "mutation_present", "false", "verdict_bad_image_ops", "2")
}

// TestD5CP9F6PersistentDataplaneFailureFailsClosed: reconciliation completes
// and the endpoints are good-only, but the service path never recovers. The
// single attempt fails closed at the stabilization bound with diagnostics;
// there is no formal window and no retry.
func TestD5CP9F6PersistentDataplaneFailureFailsClosed(t *testing.T) {
	w := newStabWorld(t, "")
	w.d.tail = true

	store, dir := receiptStore(t)
	rep, err := RecordQualification(context.Background(), actuator.ActuatorBadDeploy, w.r, store, testBuild)
	if err == nil || rep.Passed {
		t.Fatal("a dataplane that never recovered was qualified")
	}
	if got := files(t, dir); len(got) != 0 {
		t.Fatalf("a receipt was recorded for a failed run: %v", got)
	}
	// The run failed with the mutation in place, so the last step is the
	// cleanup that removed it; the failing step is the one before.
	if last := lastStep(t, rep); last.Name != actuator.StepRecover || last.Status != actuator.StatusDataplaneNotStabilized {
		t.Fatalf("last step %+v", last)
	}
	requireCleanedUp(t, rep)
	if !strings.Contains(err.Error(), "did not stabilize within 30s") {
		t.Fatalf("err %v", err)
	}
	sd := rep.Diagnostics[0]
	// 30s at 250ms: 121 probes, all degraded, streak never started.
	wantFields(t, sd, "outcome", "TIMEOUT", "elapsed_ms", "30000", "bound_ms", "30000",
		"probe_interval_ms", "250", "probes_total", "121", "probes_degraded", "121", "probes_clean", "0",
		"clean_streak", "0", "required_streak", "4", "first_degraded_ms", "0", "last_degraded_ms", "30000",
		"serving_good", "1", "serving_bad", "0", "mutation_present", "false")
	if n := w.d.served(); n != 121 {
		t.Fatalf("%d post-recovery requests: the formal window ran or stabilization overran", n)
	}
}

// Stabilization in isolation, after a real Apply/Revert.
func TestD5CP9F6StabilizationStreak(t *testing.T) {
	const C, D = false, true
	cases := []struct {
		name    string
		lag     []bool
		tail    bool
		pass    bool
		total   string
		clean   string
		degrade string
		streak  string
	}{
		// One lucky success followed by failure never satisfies it.
		{"one success then failure", []bool{C}, D, false, "121", "1", "120", "0"},
		// Three clean in a row is one short of the required streak.
		{"streak one short", []bool{C, C, C}, D, false, "121", "3", "118", "0"},
		// A failure resets the streak: 3 clean, fail, then 4 clean. Without
		// the reset it would have passed at the fifth probe.
		{"failure resets streak", []bool{C, C, C, D}, C, true, "8", "7", "1", "4"},
		{"clean from the start", nil, C, true, "4", "4", "0", "4"},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			w := newStabWorld(t, "")
			w.reverted(t)
			w.d.lag, w.d.tail = tc.lag, tc.tail

			d, err := w.r.stabilizeImageSwap(context.Background(), refKube, f6Key)
			if (err == nil) != tc.pass {
				t.Fatalf("pass=%v err=%v\n%s", err == nil, err, d)
			}
			wantFields(t, d, "probes_total", tc.total, "probes_clean", tc.clean, "probes_degraded", tc.degrade, "clean_streak", tc.streak)
		})
	}
}

// No probe is issued while the bad revision is still a serving endpoint,
// even though the rollout reported complete; the bound then fails closed.
func TestD5CP9F6BadRevisionServingBlocksStabilization(t *testing.T) {
	w := newStabWorld(t, "")
	w.c.keepBadServing = true
	w.reverted(t)

	d, err := w.r.stabilizeImageSwap(context.Background(), refKube, f6Key)
	if err == nil {
		t.Fatal("stabilized while the bad revision was serving")
	}
	wantFields(t, d, "outcome", "ENDPOINTS_NOT_CONVERGED", "probes_total", "0", "endpoint_wait_rounds", "121",
		"serving_good", "1", "serving_bad", "1", "terminating_bad", "0")
	if n := w.d.served(); n != 0 {
		t.Fatalf("%d probes reached the service before the endpoints converged", n)
	}
}

// A terminating bad pod that no longer serves does not block stabilization.
func TestD5CP9F6TerminatingNonServingBadPodAllowed(t *testing.T) {
	w := newStabWorld(t, "")
	w.reverted(t)

	d, err := w.r.stabilizeImageSwap(context.Background(), refKube, f6Key)
	if err != nil {
		t.Fatalf("a terminating, non-serving bad pod blocked stabilization: %v\n%s", err, d)
	}
	wantFields(t, d, "outcome", "STABILIZED", "terminating_pods", "2", "terminating_bad", "1", "serving_bad", "0")
}

// The bad revision returning to the serving set after convergence fails at
// once; it is not waited out.
func TestD5CP9F6BadRevisionReappearingFails(t *testing.T) {
	w := newStabWorld(t, "")
	w.reverted(t)
	w.d.onReq = func(n int) {
		if n == 2 {
			w.c.reviveBad()
		}
	}

	d, err := w.r.stabilizeImageSwap(context.Background(), refKube, f6Key)
	if err == nil || !strings.Contains(err.Error(), "returned to the serving set") {
		t.Fatalf("err %v", err)
	}
	wantFields(t, d, "outcome", "BAD_REVISION_SERVING", "probes_total", "2", "serving_bad", "1", "elapsed_ms", "500")
}

// A mutation that is still (or again) in place, or a journal that
// reconciliation never cleared, blocks stabilization before any probe.
func TestD5CP9F6ActiveMutationBlocksStabilization(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(c *stabCluster)
		outcome string
	}{
		{"bad image back on template", func(c *stabCluster) { c.setSpec(badImage) }, "MUTATION_PRESENT"},
		{"journal not cleared", func(c *stabCluster) { c.setJournalState(stateActive) }, "MUTATION_NOT_CLEARED"},
		{"template holds another image", func(c *stabCluster) { c.setSpec(goodImage + "x") }, "TEMPLATE_NOT_RESTORED"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			w := newStabWorld(t, "")
			w.reverted(t)
			tc.mutate(w.c)

			d, err := w.r.stabilizeImageSwap(context.Background(), refKube, f6Key)
			if err == nil {
				t.Fatal("stabilized with the mutation not cleared")
			}
			wantFields(t, d, "outcome", tc.outcome, "probes_total", "0")
			if n := w.d.served(); n != 0 {
				t.Fatalf("%d probes issued", n)
			}
		})
	}
}

// Stabilization never starts before control-plane reconciliation: a rollout
// that never converges fails Recover, and no stabilization probe runs.
func TestD5CP9F6NoStabilizationBeforeReconciliation(t *testing.T) {
	w := newStabWorld(t, "")
	w.c.rolloutErr = errors.New("kubectl command failed")

	rep, err := RunQualification(context.Background(), actuator.ActuatorBadDeploy, w.r)
	if err == nil || rep.Passed {
		t.Fatal("qualified without reconciliation")
	}
	if last := lastStep(t, rep); last.Name != actuator.StepObserveEffect {
		t.Fatalf("recover recorded a step despite failing: %+v", rep.Steps)
	}
	requireCleanedUp(t, rep)
	if len(rep.Diagnostics) != 0 || w.d.served() != 0 {
		t.Fatalf("stabilization ran before reconciliation: %+v served=%d", rep.Diagnostics, w.d.served())
	}
}

// Degradation inside the formal window still fails, after a successful
// stabilization, and the failure carries the formal diagnostics.
func TestD5CP9F6FormalRecoveryDegradationStillFails(t *testing.T) {
	w := newStabWorld(t, "")
	w.d.onReq = nil
	// 4 clean open the formal window; formal request 8 (overall 12) degrades.
	lag := make([]bool, 12)
	lag[11] = true
	w.d.lag = lag

	rep, err := RunQualification(context.Background(), actuator.ActuatorBadDeploy, w.r)
	if err == nil || rep.Passed {
		t.Fatal("a degraded formal window was accepted")
	}
	if last := rep.Steps[len(rep.Steps)-1]; last.Name != actuator.StepVerifyRecovery || last.Status != string(episode.RecoveryNotObserved) {
		t.Fatalf("last step %+v", last)
	}
	if len(rep.Diagnostics) != 2 {
		t.Fatalf("diagnostics %+v", rep.Diagnostics)
	}
	wantFields(t, rep.Diagnostics[0], "outcome", "STABILIZED", "probes_total", "4")
	wantFields(t, rep.Diagnostics[1], "probes_total", "20", "probes_degraded", "1", "probes_clean", "19",
		"first_degraded_ms", "1750", "last_degraded_ms", "1750", "window_ms", "5000",
		"verdict_mutation_present", "0", "verdict_exercised_ops", "20", "verdict_bad_image_ops", "1",
		"serving_good", "1", "serving_bad", "0", "mutation_journal_cleared", "true")
	if !strings.Contains(err.Error(), "verdict_bad_image_ops=1") {
		t.Fatalf("error lacks diagnostics: %v", err)
	}
}

// Parent cancellation stops stabilization promptly, as a cancellation.
func TestD5CP9F6StabilizationParentCancellation(t *testing.T) {
	w := newStabWorld(t, "")
	w.reverted(t)
	w.d.tail = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.d.onReq = func(n int) {
		if n == 3 {
			cancel()
		}
	}

	d, err := w.r.stabilizeImageSwap(ctx, refKube, f6Key)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	wantFields(t, d, "outcome", "CANCELLED", "probes_total", "3")

	// Already cancelled: nothing is read or probed.
	w2 := newStabWorld(t, "")
	w2.reverted(t)
	if _, err := w2.r.stabilizeImageSwap(ctx, refKube, f6Key); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if w2.d.served() != 0 {
		t.Fatal("probed under a cancelled context")
	}
}

// A hung probe is cut off both by the parent's deadline (reported as the
// parent's) and by the stabilization bound itself (reported as a closed
// failure): the stabilization context never outlives either.
func TestD5CP9F6StabilizationCutsHungProbe(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)

	t.Run("parent deadline", func(t *testing.T) {
		w := newStabWorld(t, srv.URL)
		w.reverted(t)
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		start := time.Now()
		d, err := w.r.stabilizeImageSwap(ctx, refKube, f6Key)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err %v", err)
		}
		if el := time.Since(start); el > 5*time.Second {
			t.Fatalf("stabilization outlived its parent by %s", el)
		}
		wantFields(t, d, "outcome", "CANCELLED", "probes_total", "0")
	})

	t.Run("stabilization bound", func(t *testing.T) {
		w := newStabWorld(t, srv.URL)
		tg := w.r.cfg.Targets[refKube]
		tg.ReplacementTimeoutSec = 1 // a smaller configured bound lowers it
		w.r.cfg.Targets[refKube] = tg
		w.reverted(t)

		start := time.Now()
		d, err := w.r.stabilizeImageSwap(context.Background(), refKube, f6Key)
		if err == nil || !strings.Contains(err.Error(), "did not stabilize within 1s") {
			t.Fatalf("err %v", err)
		}
		if el := time.Since(start); el > 5*time.Second {
			t.Fatalf("stabilization overran its bound: %s", el)
		}
		wantFields(t, d, "outcome", "TIMEOUT", "bound_ms", "1000", "probes_total", "0")
	})
}

// Only F6 gets the hooks; F1-F5 qualification environments are unchanged.
func TestD5CP9F6HooksAreF6Only(t *testing.T) {
	w := newWorld()
	r := w.resolver()
	for id := range w.cfg.Qualify {
		env, err := r.QualificationEnv(id, fault.NewRegistry())
		if err != nil {
			t.Fatal(err)
		}
		isF6 := id == actuator.ActuatorBadDeploy
		if (env.StabilizeRecovery != nil) != isF6 || (env.DescribeRecoveryWindow != nil) != isF6 {
			t.Errorf("%s: stabilization wired=%v, want %v", id, env.StabilizeRecovery != nil, isF6)
		}
	}
}

// Stabilization is qualification-only: it never probes an episode.
func TestD5CP9F6StabilizationRefusesEpisode(t *testing.T) {
	w := newStabWorld(t, "")
	w.r.cfg.Targets[refKube] = func(t Target) Target { t.Scope = ScopeEpisode; return t }(w.r.cfg.Targets[refKube])
	if _, err := w.r.stabilizeImageSwap(context.Background(), refKube, f6Key); err == nil {
		t.Fatal("stabilization ran against an episode target")
	}
	if w.d.served() != 0 {
		t.Fatal("an episode target was probed")
	}
}

func assertNoGoroutineLeak(t *testing.T, baseline int) {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for {
		n := runtime.NumGoroutine()
		if n <= baseline {
			return
		}
		if time.Now().After(deadline) {
			buf := make([]byte, 1<<16)
			t.Fatalf("goroutines %d > baseline %d\n%s", n, baseline, buf[:runtime.Stack(buf, true)])
		}
		time.Sleep(20 * time.Millisecond)
	}
}


// lastStep is the last qualification step, ignoring the cleanup step a run
// that failed with its mutation in place always appends.
func lastStep(t *testing.T, rep actuator.QualificationReport) actuator.Step {
	t.Helper()
	if len(rep.Steps) == 0 {
		t.Fatal("the report has no steps")
	}
	last := rep.Steps[len(rep.Steps)-1]
	if last.Name == actuator.StepCleanupRecover && len(rep.Steps) > 1 {
		return rep.Steps[len(rep.Steps)-2]
	}

	return last
}

// requireCleanedUp asserts the run removed the mutation it applied.
func requireCleanedUp(t *testing.T, rep actuator.QualificationReport) {
	t.Helper()
	for _, s := range rep.Steps {
		if s.Name == actuator.StepCleanupRecover {
			return
		}
	}
	t.Fatalf("a failed run left its mutation in place: %+v", rep.Steps)
}
