package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/datastore"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/kubectl"
)

// clock is the shared manual clock of a simulated world.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *clock { return &clock{t: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)} }

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func (c *clock) sleep(_ context.Context, d time.Duration) error { c.advance(d); return nil }

const (
	testNS        = "arena-w1"
	testDeploy    = "svc-a"
	testContainer = "arena"
	goodImage     = "reg.example/arena/node@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	badImage      = "reg.example/arena/node-bad@sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

type simPod struct {
	name        string
	uid         string
	ready       bool
	readyAt     time.Time
	terminating bool
}

// cluster simulates the kubectl process and the arena-node pods behind it.
// It is the lowest layer only: every provider.Handle above it is real code.
// testClusterUID is the simulated cluster's kube-system namespace UID.
const testClusterUID = "5e5e0001-0000-4000-8000-5e5e00000001"

type cluster struct {
	clusterUID string

	mu   sync.Mutex
	clk  *clock
	pods []*simPod
	seq  int

	images      map[string]string
	env         map[string]string // allowlisted container env
	annotations map[string]string
	registries  map[string]*intervention.Registry
	controlOn   bool

	calls [][]string
}

func newCluster(clk *clock) *cluster {
	c := &cluster{
		clusterUID:  testClusterUID,
		clk:         clk,
		images:      map[string]string{testContainer: goodImage},
		env:         map[string]string{"ARENA_RUNTIME_CONTROL": "enabled"},
		annotations: map[string]string{},
		registries:  map[string]*intervention.Registry{},
		controlOn:   true,
	}
	c.addPod("svc-a-0", true)
	c.registries["svc-a-0"] = intervention.NewRegistry(clk.now)

	return c
}

func (c *cluster) addPod(name string, ready bool) *simPod {
	c.seq++
	p := &simPod{name: name, uid: fmt.Sprintf("uid-%d", c.seq), ready: ready}
	if ready {
		p.readyAt = c.clk.now()
	}
	c.pods = append(c.pods, p)

	return p
}

func (c *cluster) registry(pod string) *intervention.Registry { return c.registries[pod] }

// disableControl starts the workload the way it is materialized by default:
// no control environment variable, listener off.
func (c *cluster) disableControl() {
	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.env, "ARENA_RUNTIME_CONTROL")
	c.controlOn = false
}

func (c *cluster) soleReadyName() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, p := range c.pods {
		if p.ready && !p.terminating {
			return p.name
		}
	}

	return ""
}

func (c *cluster) envValue() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	v, ok := c.env["ARENA_RUNTIME_CONTROL"]

	return v, ok
}

// rollout replaces every pod, as a Deployment template change does. The new
// process reads its environment: control is on iff the variable is "enabled".
func (c *cluster) rolloutLocked() {
	c.pods = nil
	c.registries = map[string]*intervention.Registry{}
	c.seq++
	name := fmt.Sprintf("%s-e%d", testDeploy, c.seq)
	c.pods = append(c.pods, &simPod{name: name, uid: fmt.Sprintf("uid-%d", c.seq), ready: true, readyAt: c.clk.now()})
	c.registries[name] = intervention.NewRegistry(c.clk.now)
	c.controlOn = c.env["ARENA_RUNTIME_CONTROL"] == "enabled"
}

func (c *cluster) countCalls(prefix string) int {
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

func (c *cluster) readyPodExists() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, p := range c.pods {
		if p.ready && !p.terminating {
			return true
		}
	}

	return false
}

func (c *cluster) currentImage() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.images[testContainer]
}

// makeReplacementsReady is what the workload controller does over time.
func (c *cluster) makeReplacementsReady() {
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, p := range c.pods {
		if !p.ready {
			p.readyAt = c.clk.now()
		}
		p.ready = true
	}
}

func podJSON(p *simPod) map[string]any {
	md := map[string]any{"name": p.name, "uid": p.uid}
	if p.terminating {
		md["deletionTimestamp"] = "2026-03-01T12:00:00Z"
	}
	status := "False"
	if p.ready {
		status = "True"
	}

	condition := map[string]string{"type": "Ready", "status": status}
	if !p.readyAt.IsZero() {
		condition["lastTransitionTime"] = p.readyAt.Format(time.RFC3339Nano)
	}
	return map[string]any{"metadata": md, "status": map[string]any{"phase": "Running", "conditions": []map[string]string{condition}}}
}

// podJSONWith is podJSON with the pod spec's container image, so the serving
// set can be read by revision.
func podJSONWith(p *simPod, image string) map[string]any {
	out := podJSON(p)
	out["spec"] = map[string]any{"containers": []map[string]any{{"name": testContainer, "image": image}}}

	return out
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}

	return b
}

// Run implements kubectl.Runner.
func (c *cluster) Run(_ context.Context, args ...string) (kubectl.Result, error) {
	c.mu.Lock()
	c.calls = append(c.calls, append([]string(nil), args...))
	c.mu.Unlock()

	join := strings.Join(args, " ")
	c.mu.Lock()
	defer c.mu.Unlock()

	switch {
	case join == "get namespace kube-system -o jsonpath={.metadata.uid}":
		if c.clusterUID == "" {
			return kubectl.Result{}, errors.New("kubectl command failed")
		}

		return kubectl.Result{Stdout: []byte(c.clusterUID)}, nil

	case strings.HasPrefix(join, "get pod ") && strings.HasSuffix(join, "--ignore-not-found -o json"):
		for _, p := range c.pods {
			if p.name == args[2] {
				return kubectl.Result{Stdout: mustJSON(podJSONWith(p, c.images[testContainer]))}, nil
			}
		}

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "get pods "):
		items := []map[string]any{}
		for _, p := range c.pods {
			items = append(items, podJSONWith(p, c.images[testContainer]))
		}

		return kubectl.Result{Stdout: mustJSON(map[string]any{"items": items})}, nil

	case strings.HasPrefix(join, "delete pod "):
		name := args[2]
		for i, p := range c.pods {
			if p.name == name {
				c.pods = append(c.pods[:i], c.pods[i+1:]...)
				c.seq++
				c.pods = append(c.pods, &simPod{name: fmt.Sprintf("%s-r%d", testDeploy, c.seq), uid: fmt.Sprintf("uid-%d", c.seq)})

				return kubectl.Result{}, nil
			}
		}

		return kubectl.Result{}, errors.New("kubectl command failed")

	case strings.HasPrefix(join, "get deployment "):
		envList := []map[string]string{{"name": "ARENA_REDIS_ADDR", "value": "must-not-be-read"}}
		for k, v := range c.env {
			envList = append(envList, map[string]string{"name": k, "value": v})
		}

		return kubectl.Result{Stdout: mustJSON(map[string]any{
			"metadata": map[string]any{"annotations": c.annotations},
			"spec": map[string]any{
				"selector": map[string]any{"matchLabels": map[string]string{"app": testDeploy}},
				"template": map[string]any{"spec": map[string]any{"containers": []map[string]any{{"name": testContainer, "image": c.images[testContainer], "env": envList}}}},
			},
		})}, nil

	case strings.HasPrefix(join, "set env deployment/"):
		// set env deployment/D -c C NAME=value|NAME- -n ns
		item := args[5]
		if strings.HasSuffix(item, "-") {
			delete(c.env, strings.TrimSuffix(item, "-"))
		} else {
			kv := strings.SplitN(item, "=", 2)
			c.env[kv[0]] = kv[1]
		}
		c.rolloutLocked()

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "rollout status "):
		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "set image deployment/"):
		kv := strings.SplitN(args[3], "=", 2)
		c.images[kv[0]] = kv[1]

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "annotate deployment/"):
		if strings.HasSuffix(args[2], "-") && !strings.Contains(args[2], "=") {
			delete(c.annotations, strings.TrimSuffix(args[2], "-"))

			return kubectl.Result{}, nil
		}
		kv := strings.SplitN(args[2], "=", 2)
		c.annotations[kv[0]] = kv[1]

		return kubectl.Result{}, nil

	case strings.HasPrefix(join, "exec "):
		return c.exec(args)
	}

	return kubectl.Result{}, fmt.Errorf("unexpected kubectl call: %s", join)
}

// exec emulates `kubectl exec -n NS POD -c C -- /arena-node control ACTION JSON`
// by sending the same request through the real control handler.
func (c *cluster) exec(args []string) (kubectl.Result, error) {
	// exec -n ns pod -c container -- argv...
	pod, argv := args[3], args[7:]
	if len(argv) != 4 || argv[0] != "/arena-node" || argv[1] != "control" {
		return kubectl.Result{}, errors.New("kubectl command failed")
	}

	reg := c.registries[pod]
	if reg == nil || !c.controlOn {
		return kubectl.Result{}, errors.New("kubectl command failed") // listener disabled: connection refused, no JSON
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/"+argv[2], strings.NewReader(argv[3]))
	req.RemoteAddr = "127.0.0.1:40000"
	rec := httptest.NewRecorder()
	intervention.Handler(reg).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		return kubectl.Result{Stdout: rec.Body.Bytes()}, errors.New("kubectl command failed")
	}

	return kubectl.Result{Stdout: rec.Body.Bytes()}, nil
}

// pgWorld simulates the database behind the narrow row-lock capability.
type pgWorld struct {
	mu      sync.Mutex
	clk     *clock
	journal map[string]bool // key -> released
	holds   map[string]time.Time
	down    bool
	starts  int
}

func newPGWorld(clk *clock) *pgWorld {
	return &pgWorld{clk: clk, journal: map[string]bool{}, holds: map[string]time.Time{}}
}

func (w *pgWorld) locker() RowLocker { return &fakeLocker{w: w} }

type fakeLocker struct{ w *pgWorld }

func (l *fakeLocker) live(key string) bool {
	end, ok := l.w.holds[key]

	return ok && l.w.clk.now().Before(end)
}

func (l *fakeLocker) StartRowLockHold(_ context.Context, req datastore.RowLockRequest) (bool, error) {
	l.w.mu.Lock()
	defer l.w.mu.Unlock()

	if l.w.down {
		return false, errors.New("down")
	}
	if _, used := l.w.journal[req.Key]; used {
		return false, nil
	}
	l.w.journal[req.Key] = false
	l.w.holds[req.Key] = l.w.clk.now().Add(req.Hold)
	l.w.starts++

	return true, nil
}

func (l *fakeLocker) ReleaseRowLockHold(_ context.Context, key string) (bool, error) {
	l.w.mu.Lock()
	defer l.w.mu.Unlock()

	if l.w.down {
		return false, errors.New("down")
	}
	if !l.live(key) {
		return false, nil
	}
	delete(l.w.holds, key)
	l.w.journal[key] = true

	return true, nil
}

func (l *fakeLocker) RowLockHeld(_ context.Context, key string) (bool, error) {
	l.w.mu.Lock()
	defer l.w.mu.Unlock()

	if l.w.down {
		return false, errors.New("down")
	}

	return l.live(key), nil
}

func (l *fakeLocker) RowLockJournal(_ context.Context, key string) (bool, bool, error) {
	l.w.mu.Lock()
	defer l.w.mu.Unlock()

	if l.w.down {
		return false, false, errors.New("down")
	}
	released, used := l.w.journal[key]

	return used, released, nil
}

// ContendRowLock simulates the contender: behind a live hold it waits out its
// whole bound (time passes) and gives up; with nothing in its way it is
// granted at once. The blocking itself is proven against real PostgreSQL in
// the datastore package.
func (l *fakeLocker) ContendRowLock(_ context.Context, _ int, maxWait time.Duration) (datastore.RowLockContention, error) {
	l.w.mu.Lock()
	defer l.w.mu.Unlock()

	if l.w.down {
		return datastore.RowLockContention{}, errors.New("down")
	}
	for k := range l.w.holds {
		if l.live(k) {
			l.w.clk.advance(maxWait)

			return datastore.RowLockContention{Waited: maxWait}, nil
		}
	}

	return datastore.RowLockContention{Acquired: true}, nil
}

// world bundles one simulated environment.
type world struct {
	clk *clock
	k   *cluster
	pg  *pgWorld
	cfg Config
}

const (
	refKube  provider.Ref = "kube/svc-a"
	refCtl   provider.Ref = "ctl/svc-a"
	refRedis provider.Ref = "redis/cache-a"
	refPG    provider.Ref = "pg/main"
)

func newWorld() *world {
	clk := newClock()
	w := &world{clk: clk, k: newCluster(clk), pg: newPGWorld(clk)}

	w.cfg = Config{
		Targets: map[provider.Ref]Target{
			refKube:  {Kind: "kubernetes", Namespace: testNS, Deployment: testDeploy, Container: testContainer, Pod: "svc-a-0", BadImages: map[string]string{"1": badImage}, ReplacementTimeoutSec: 30},
			refCtl:   {Kind: "workload_control", Namespace: testNS, Pod: "svc-a-0", Container: testContainer},
			refRedis: {Kind: "redis", Namespace: testNS, Pod: "svc-a-0", Container: testContainer, Slot: "d0"},
			refPG:    {Kind: "postgresql", PostgresDSNEnv: "ARENA_PG_DSN_TEST"},
		},
		Qualify: map[string]provider.Ref{
			"F-POD-CRASH": refKube, "F-SERVICE-LATENCY": refCtl, "F-ERROR-RATE": refCtl,
			"F-PG-LOCK-CONTENTION": refPG, "F-REDIS-LATENCY": refRedis, "F-BAD-DEPLOY": refKube,
		},
		PhaseSec: 5,
	}

	return w
}

// resolver builds a fresh Resolver over the shared simulated world, as a
// restarted process would.
func (w *world) resolver() *Resolver {
	deps := Deps{
		Kubectl: w.k,
		Now:     w.clk.now,
		Sleep: func(ctx context.Context, d time.Duration) error {
			w.clk.advance(d)
			w.k.makeReplacementsReady() // the workload controller catches up while we poll

			return nil
		},
		Getenv: func(k string) string {
			if k == "ARENA_PG_DSN_TEST" {
				return "dsn-supplied-by-environment"
			}
			if k == EnvKubeContext {
				return "kind-arena-test"
			}

			return ""
		},
		OpenPostgres: func(context.Context, string) (RowLocker, func() error, error) {
			if w.pg.down {
				return nil, nil, errors.New("down")
			}

			return w.pg.locker(), nil, nil
		},
		NewProber: func(t Target, rl RowLocker) Prober { return simProber{w: w, t: t, rl: rl} },
	}

	r, err := NewResolver(w.cfg, deps)
	if err != nil {
		panic(err)
	}

	return r
}

// simProber stands in for ordinary traffic against the simulated world.
type simProber struct {
	w  *world
	t  Target
	rl RowLocker
}

func (p simProber) Probe(ctx context.Context) (bool, error) {
	switch {
	case p.t.Kind == "postgresql":
		return pgProber{rl: p.rl, threshold: pgWaitThreshold(p.t)}.Probe(ctx)
	case p.t.Kind == "kubernetes":
		// Regression or outage: no ready pod, or the bad image is deployed.
		return !p.w.k.readyPodExists() || p.w.k.currentImage() == badImage, nil
	case p.t.Kind == "redis":
		p.w.k.registry(p.pod()).Datastore(p.t.Slot)
	default:
		d := p.w.k.registry(p.pod()).Request("")
		if d.Delay > 0 {
			p.w.clk.advance(d.Delay) // the request really takes that long
		}

		return d.Fail || d.Delay > 0, nil
	}

	return false, nil
}

func (p simProber) pod() string {
	if p.t.Pod != "" {
		return p.t.Pod
	}

	return p.w.k.soleReadyName()
}

// dynWorld is a world whose runtime-control targets name only a Deployment
// and start with the control listener disabled, like a default workload.
func dynWorld(optIn bool) *world {
	w := newWorld()
	w.k.disableControl()
	for _, ref := range []provider.Ref{refCtl, refRedis} {
		t := w.cfg.Targets[ref]
		t.Pod, t.Deployment, t.EnableRuntimeControl = "", testDeploy, optIn
		w.cfg.Targets[ref] = t
	}

	return w
}
