package live

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/datastore"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/kubectl"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// RowLocker is the narrow Postgres capability, implemented by the existing
// *datastore.PostgresBackend.
type RowLocker interface {
	StartRowLockHold(ctx context.Context, req datastore.RowLockRequest) (bool, error)
	ReleaseRowLockHold(ctx context.Context, key string) (bool, error)
	RowLockHeld(ctx context.Context, key string) (bool, error)
	RowLockJournal(ctx context.Context, key string) (applied, released bool, err error)
	ContendRowLock(ctx context.Context, rows int, maxWait time.Duration) (datastore.RowLockContention, error)
}

var _ RowLocker = (*datastore.PostgresBackend)(nil)

// Deps are the real infrastructure the resolver is built over. Production
// values come from ProductionDeps; only the lowest layers (the kubectl
// process, the pgx pool) are ever substituted, never a provider.Handle.
type Deps struct {
	Kubectl kubectl.Runner
	Now     func() time.Time
	Sleep   func(ctx context.Context, d time.Duration) error
	Getenv  func(string) string
	// OpenPostgres opens the existing pgx-backed backend for a DSN.
	OpenPostgres func(ctx context.Context, dsn string) (RowLocker, func() error, error)
	// AttachPostgres attaches to an episode world's datastore as the world
	// prepared it, creating and seeding nothing (datastore.AttachPostgres),
	// so a missing contention row fails the binding instead of being made.
	AttachPostgres func(ctx context.Context, dsn string) (RowLocker, func() error, error)
	// ForwardPostgres, when set (EnvEpisodePGRoute=portforward, DEF-009
	// route v2), reaches an episode datastore through a loopback kubectl
	// port-forward to its Service (the Gate-A method) instead of dialling its
	// ClusterIP from the host, which needs the forbidden host route. nil
	// keeps the ClusterIP route.
	ForwardPostgres func(ctx context.Context, namespace, datastore string) (dsn string, release func(), err error)
	// KafkaFetch opens the private KAFKA_FETCH_PAUSE control capability for a
	// resolved target. Production wires the exec-backed loopback path; tests
	// substitute only the layers beneath it.
	KafkaFetch KafkaFetchOpener
	// NewProber builds the observation prober for a target; nil uses the
	// default per Kind.
	NewProber func(t Target, rl RowLocker) Prober
}

// ProductionDeps wires the real kubectl runner, clock and the existing
// datastore.OpenPostgres pool constructor.
func ProductionDeps(getenv func(string) string) Deps {
	return Deps{
		Kubectl: kubectl.ExecRunner{Binary: getenv(EnvKubectl), ContextName: getenv(EnvKubeContext), RequireExplicitContext: true},
		Now:     time.Now,
		Sleep:   sleep,
		Getenv:  getenv,
		// Reaches the existing arena-node consumer through the loopback
		// control listener. With runtime control off it fails closed.
		KafkaFetch: openKafkaControl,
		OpenPostgres: func(ctx context.Context, dsn string) (RowLocker, func() error, error) {
			b, err := datastore.OpenPostgres(ctx, dsn, 4)
			if err != nil {
				return nil, nil, err
			}

			return b, b.Close, nil
		},
		AttachPostgres: func(ctx context.Context, dsn string) (RowLocker, func() error, error) {
			b, err := datastore.AttachPostgres(ctx, dsn, 4)
			if err != nil {
				return nil, nil, err
			}

			return b, b.Close, nil
		},
		ForwardPostgres: episodePGRoute(getenv),
	}
}

// EnvEpisodePGRoute selects the episode PostgreSQL route: "portforward" is
// DEF-009 route v2; unset or empty keeps the ClusterIP route; anything else
// fails the attach closed.
const EnvEpisodePGRoute = "ARENA_EPISODE_PG_ROUTE"

func episodePGRoute(getenv func(string) string) func(ctx context.Context, namespace, datastore string) (string, func(), error) {
	switch v := getenv(EnvEpisodePGRoute); v {
	case "":
		return nil
	case "portforward":
		kubeContext := getenv(EnvKubeContext)
		return func(ctx context.Context, namespace, datastore string) (string, func(), error) {
			// The forward lives as long as the resolver's cached row
			// locker, not the resolving call: Close releases it.
			return liveworld.GateAPostgresDSN(context.WithoutCancel(ctx), kubeContext, namespace, datastore)
		}
	default:
		return func(context.Context, string, string) (string, func(), error) {
			return "", nil, fmt.Errorf("%s=%q is not a known episode PostgreSQL route", EnvEpisodePGRoute, v)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Resolver implements provider.Resolver over real infrastructure.
type Resolver struct {
	cfg    Config
	deps   Deps
	kube   *kubectl.Adapter
	ledger *Ledger

	mu      sync.Mutex
	pgs     map[provider.Ref]RowLocker
	closers []func() error
	// episode is set once by BindEpisode; nil means qualification mode.
	episode     *episodeBinding
	resolutions []Resolution
}

var _ provider.Resolver = (*Resolver)(nil)

func NewResolver(cfg Config, deps Deps) (*Resolver, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if deps.Kubectl == nil || deps.Now == nil || deps.Sleep == nil {
		return nil, fmt.Errorf("live resolver needs a kubectl runner, clock and sleep")
	}
	if deps.Getenv == nil {
		deps.Getenv = os.Getenv
	}

	kube, err := kubectl.New(deps.Kubectl)
	if err != nil {
		return nil, err
	}

	return &Resolver{cfg: cfg, deps: deps, kube: kube, ledger: newLedger(), pgs: map[provider.Ref]RowLocker{}}, nil
}

// NewResolverFromEnv builds the production resolver, or returns
// ErrNotConfigured when the operator supplied no configuration.
func NewResolverFromEnv(getenv func(string) string) (*Resolver, error) {
	cfg, err := LoadConfigFromEnv(getenv)
	if err != nil {
		return nil, err
	}

	return NewResolver(cfg, ProductionDeps(getenv))
}

// Close releases pools the resolver opened.
// Config is the operator configuration the resolver was built from. Gate B
// reads its episode bindings from it, so one targets file describes one
// cluster for both gates.
func (r *Resolver) Config() Config { return r.cfg }

func (r *Resolver) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()

	var first error
	for _, c := range r.closers {
		if err := c(); err != nil && first == nil {
			first = err
		}
	}
	r.closers = nil

	return first
}

// Resolve turns an opaque Ref into a live Handle. Each call returns a fresh
// Handle value; handles hold no per-fault state.
func (r *Resolver) Resolve(ctx context.Context, ref provider.Ref) (provider.Handle, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := provider.ValidateRef(ref); err != nil {
		return nil, err
	}

	t, ok := r.cfg.Targets[ref]
	if !ok {
		return nil, &provider.Error{Kind: provider.ErrorUnknownRef, Ref: ref, Detail: "no such target"}
	}

	// Once bound to an episode, the probe ledger is never read: a handle
	// either has an episode workload evidence path or reports none.
	ep := r.boundEpisode()
	if t.Scope == ScopeEpisode {
		if ep == nil {
			return nil, &provider.Error{Kind: provider.ErrorUnreachable, Ref: ref, Detail: "episode target is not bound to an episode world"}
		}
		t.Namespace = ep.namespace
	}

	switch t.Kind {
	case provider.KindKubernetes:
		h := &kubeHandle{ref: ref, t: t, kube: r.kube, ledger: r.ledger, deps: r.deps, episodeMode: ep != nil, audit: r.recordResolution}
		if t.Scope == ScopeEpisode {
			h.observer = &workloadObserver{ref: ref, kube: r.kube, namespace: ep.namespace, container: t.Container, callers: ep.callersOf(t.Deployment)}
		}

		return h, nil
	case actuator.KindWorkloadControl, provider.KindRedis, actuator.KindRabbitMQ, actuator.KindMinIO:
		// A runtime intervention lives inside one pod's process, so the
		// instance that answers is part of the evidence: a replaced pod is
		// a process that never held the mutation (DB5-010).
		t, identity, err := r.podInstance(ctx, ref, t)
		if err != nil {
			return nil, err
		}

		return &controlHandle{ref: ref, t: t, kube: r.kube, ledger: r.ledger, deps: r.deps, audit: r.recordResolution, identity: identity}, nil
	case actuator.KindKafka:
		return r.kafka(ctx, ref, t)
	case provider.KindPostgreSQL:
		if t.Scope == ScopeEpisode {
			return r.episodePostgres(ctx, ref, t, ep)
		}
		rl, err := r.postgres(ctx, ref, t)
		if err != nil {
			return nil, err
		}

		return &pgHandle{ref: ref, t: t, rl: rl, ledger: r.ledger, deps: r.deps, episodeMode: ep != nil}, nil
	default:
		return nil, &provider.Error{Kind: provider.ErrorUnknownRef, Ref: ref, Detail: "unsupported provider kind"}
	}
}

func (r *Resolver) postgres(ctx context.Context, ref provider.Ref, t Target) (RowLocker, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if rl, ok := r.pgs[ref]; ok {
		return rl, nil
	}

	dsn := r.deps.Getenv(t.PostgresDSNEnv)
	if dsn == "" {
		return nil, &provider.Error{Kind: provider.ErrorUnreachable, Ref: ref, Detail: "postgres DSN environment variable is empty"}
	}
	if r.deps.OpenPostgres == nil {
		return nil, fmt.Errorf("live resolver has no postgres opener")
	}

	rl, closeFn, err := r.deps.OpenPostgres(ctx, dsn)
	if err != nil {
		return nil, &provider.Error{Kind: provider.ErrorUnreachable, Ref: ref, Detail: "postgres unreachable"}
	}
	r.pgs[ref] = rl
	if closeFn != nil {
		r.closers = append(r.closers, closeFn)
	}

	return rl, nil
}

func (r *Resolver) prober(ref provider.Ref) (Prober, error) {
	t, ok := r.cfg.Targets[ref]
	if !ok {
		return nil, &provider.Error{Kind: provider.ErrorUnknownRef, Ref: ref, Detail: "no such target"}
	}

	var rl RowLocker
	if t.Kind == provider.KindPostgreSQL {
		var err error
		if rl, err = r.postgres(context.Background(), ref, t); err != nil {
			return nil, err
		}
	}
	if r.deps.NewProber != nil {
		return r.deps.NewProber(t, rl), nil
	}

	if t.Kind == provider.KindPostgreSQL {
		return pgProber{rl: rl, threshold: pgWaitThreshold(t)}, nil
	}
	if t.ProbeURL == "" {
		return nil, fmt.Errorf("target %q has no probe_url to drive ordinary traffic", ref)
	}

	return HTTPProber{URL: t.ProbeURL, SlowAfter: time.Duration(t.SlowAfterMs) * time.Millisecond, Client: &http.Client{Timeout: 10 * time.Second}, Now: r.deps.Now}, nil
}

// pgProbeMaxWait bounds each contender probe.
const pgProbeMaxWait = 2 * time.Second

// pgWaitThreshold is how long a contender must wait to count as contended.
func pgWaitThreshold(t Target) time.Duration {
	if t.SlowAfterMs > 0 {
		return time.Duration(t.SlowAfterMs) * time.Millisecond
	}

	return 250 * time.Millisecond
}

type pgProber struct {
	rl        RowLocker
	threshold time.Duration
}

// Probe is the contender: it requests the held rows with a real blocking
// lock. It is degraded only if it genuinely waited at least the threshold,
// which is evidence of waiting, not of a refused lock.
func (p pgProber) Probe(ctx context.Context) (bool, error) {
	c, err := p.rl.ContendRowLock(ctx, 1, pgProbeMaxWait)
	if err != nil {
		return false, err
	}

	return c.Waited >= p.threshold, nil
}

// podIdentity is the configured pod's UID, empty when it cannot be read.
func (r *Resolver) podIdentity(ctx context.Context, namespace, pod string) string {
	p, found, err := r.kube.GetPod(ctx, namespace, pod)
	if err != nil || !found {
		return ""
	}

	return p.UID
}

// podInstance binds a runtime-intervention target to the one pod whose
// process holds the intervention: the sole Ready pod when none is
// configured, else the configured pod. A configured pod whose identity
// cannot be read yet still resolves, as V6 allowed, but its handle reads
// the identity again at every use and refuses to answer without one.
func (r *Resolver) podInstance(ctx context.Context, ref provider.Ref, t Target) (Target, instanceIdentity, error) {
	if t.Pod == "" {
		pod, err := r.soleReadyPod(ctx, ref, t)
		if err != nil {
			return t, instanceIdentity{}, err
		}
		t.Pod = pod.Name

		return t, instanceIdentity{uid: pod.UID}, nil
	}
	namespace, pod := t.Namespace, t.Pod
	lookup := func(ctx context.Context) string { return r.podIdentity(ctx, namespace, pod) }

	return t, instanceIdentity{uid: lookup(ctx), lookup: lookup}, nil
}

// instanceIdentity is the UID of the pod an instance-bound handle talks to.
// An intervention that lives in one pod's process dies with it, so an
// answer without the identity of the instance that gave it would claim the
// mutation outlives any one instance: exactly what makes a replaced pod
// look continuous (DB5-010, R3). A handle therefore never answers with an
// empty identity; when it cannot read one it is UNREACHABLE.
type instanceIdentity struct {
	uid    string
	lookup func(context.Context) string // nil: uid is the only identity
}

func (i instanceIdentity) get(ctx context.Context) string {
	if i.uid != "" || i.lookup == nil {
		return i.uid
	}

	return i.lookup(ctx)
}

// soleReadyPod resolves the one Ready, non-terminating pod of a single-replica
// deployment. Anything else is ambiguous and refused.
func (r *Resolver) soleReadyPod(ctx context.Context, ref provider.Ref, t Target) (kubectl.Pod, error) {
	unreachable := func(detail string) error {
		return &provider.Error{Kind: provider.ErrorUnreachable, Ref: ref, Detail: detail}
	}

	d, err := r.kube.GetDeployment(ctx, t.Namespace, t.Deployment)
	if err != nil {
		if ctx.Err() != nil {
			return kubectl.Pod{}, ctx.Err()
		}

		return kubectl.Pod{}, unreachable("kubernetes unreachable")
	}
	pods, err := r.kube.ListPods(ctx, t.Namespace, d.Selector)
	if err != nil {
		if ctx.Err() != nil {
			return kubectl.Pod{}, ctx.Err()
		}

		return kubectl.Pod{}, unreachable("kubernetes unreachable")
	}

	var ready []kubectl.Pod
	for _, p := range pods {
		if p.Ready && !p.Terminating {
			ready = append(ready, p)
		}
	}
	if len(ready) != 1 {
		return kubectl.Pod{}, unreachable("the workload does not have exactly one ready pod")
	}

	return ready[0], nil
}

// contentionChecker is the read-only presence check of a world datastore's
// contention row (datastore.PostgresBackend.ContentionRowPresent).
type contentionChecker interface {
	ContentionRowPresent(ctx context.Context) (bool, error)
}

// episodePostgres late-binds an episode datastore target. The target names
// only a world service and its local datastore slot; everything else is
// resolved privately from the bound world, and every gap fails closed:
//
//   - the slot must name a datastore of that service in this world;
//   - the datastore must be PostgreSQL and statically reachable by the
//     world's own admitted synchronous workload (eligibility only: the
//     effect itself is judged solely from the observed workload);
//   - its Service's cluster IP must have been read by the live-world control
//     plane at binding (the fault kubectl adapter has no Service surface);
//   - the world must have seeded the contention row (checked read-only on an
//     attach that creates nothing).
//
// The connection string is built here from the world's fixed datastore
// credentials and the cluster IP. It is never part of the target, the
// handle, the journal, the resolution audit or any error.
func (r *Resolver) episodePostgres(ctx context.Context, ref provider.Ref, t Target, ep *episodeBinding) (provider.Handle, error) {
	unreachable := func(detail string) error {
		return &provider.Error{Kind: provider.ErrorUnreachable, Ref: ref, Detail: detail}
	}

	ds, ok := ep.datastores[t.Deployment][t.Slot]
	if !ok {
		return nil, unreachable("the service has no such datastore slot in this world")
	}
	reachable, ok := ep.reachable[ds]
	if !ok {
		return nil, unreachable("the datastore is not a PostgreSQL datastore of this world")
	}
	if !reachable {
		return nil, unreachable("no admitted synchronous workload path reaches this datastore's contention row")
	}
	users := ep.usersOf(ds)
	if len(users) == 0 {
		return nil, unreachable("the datastore has no in-world workload")
	}

	r.mu.Lock()
	rl, cached := r.pgs[ref]
	r.mu.Unlock()
	if !cached {
		if r.deps.AttachPostgres == nil {
			return nil, fmt.Errorf("live resolver has no postgres attach")
		}
		var dsn string
		var release func()
		if r.deps.ForwardPostgres != nil {
			fwd, rel, err := r.deps.ForwardPostgres(ctx, ep.namespace, ds)
			if err != nil {
				return nil, unreachable("postgres port-forward failed")
			}
			dsn, release = fwd, rel
		} else {
			ip, ok := ep.addresses[ds]
			if !ok {
				return nil, unreachable("the datastore service has no known address in the episode namespace")
			}
			dsn = worldgen.PostgresDSN(ip)
		}
		opened, attachClose, err := r.deps.AttachPostgres(ctx, dsn)
		if err != nil {
			if release != nil {
				release()
			}

			return nil, unreachable("postgres unreachable")
		}
		closeFn := attachClose
		if release != nil {
			closeFn = func() error {
				var err error
				if attachClose != nil {
					err = attachClose()
				}
				release()

				return err
			}
		}
		checker, ok := opened.(contentionChecker)
		present := false
		if ok {
			present, err = checker.ContentionRowPresent(ctx)
		}
		if !ok || err != nil || !present {
			if closeFn != nil {
				_ = closeFn()
			}

			return nil, unreachable("the world datastore has no contention row")
		}

		r.mu.Lock()
		if existing, raced := r.pgs[ref]; raced {
			rl = existing
			if closeFn != nil {
				_ = closeFn()
			}
		} else {
			rl = opened
			r.pgs[ref] = rl
			if closeFn != nil {
				r.closers = append(r.closers, closeFn)
			}
		}
		r.mu.Unlock()
	}

	return &pgHandle{
		ref: ref, t: t, rl: rl, ledger: r.ledger, deps: r.deps, episodeMode: true,
		datastore: ds, audit: r.recordResolution,
		observer: &workloadObserver{ref: ref, kube: r.kube, namespace: ep.namespace, container: t.Container, callers: users},
	}, nil
}
