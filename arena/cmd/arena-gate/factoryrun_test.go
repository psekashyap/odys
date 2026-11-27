package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/evaluator"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/kubectl"
	"github.com/psekashyap/odys/arena/internal/remediation"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

const (
	fxExec     = "abababababababababababababababababababababababababababababababab"
	fxRevision = "0123456789abcdef0123456789abcdef01234567"
	fxContext  = "kind-factory"
	fxUID      = "0b1c2d3e-4f50-4617-8899-aabbccddeeff"
)

// factoryWorldConfig is day5EpisodeConfig with the pod-crash target bound to
// svc-002, a service of the world its seed generates.
func factoryWorldConfig() live.Config {
	cfg := day5EpisodeConfig()
	cfg.Targets["kubernetes/svc-002"] = live.Target{Kind: "kubernetes", Scope: live.ScopeEpisode, Deployment: "svc-002", Container: "arena-node"}
	b := cfg.Episode.Faults[actuator.ActuatorPodCrash]
	b.Ref, b.Service = "kubernetes/svc-002", "svc-002"
	cfg.Episode.Faults[actuator.ActuatorPodCrash] = b

	return cfg
}

// recordingKubectl answers only the read-only cluster-identity lookup and
// records every call; any other call fails, so nothing can be deployed.
type recordingKubectl struct {
	mu    sync.Mutex
	uid   string
	calls [][]string
}

func (k *recordingKubectl) Run(_ context.Context, args ...string) (kubectl.Result, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls = append(k.calls, append([]string(nil), args...))
	if strings.Join(args, " ") == "get namespace kube-system -o jsonpath={.metadata.uid}" {
		return kubectl.Result{Stdout: []byte(k.uid)}, nil
	}

	return kubectl.Result{}, errors.New("recordingKubectl: refused (offline test)")
}

func worldBundleOf(t *testing.T, cfg live.Config) string {
	t.Helper()
	b, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		t.Fatalf("world: %v", err)
	}

	return b.WorldBundleSHA256
}

// factoryRunDeps: the Gate-B roots, every FACTORY expectation (matching the
// day5 config's world), a test resolver over cfg and a recording kubectl.
func factoryRunDeps(t *testing.T, cfg live.Config, env map[string]string) (deps, *recordingKubectl, *bool) {
	t.Helper()
	called := new(bool)
	d := gateBDeps(t, called)
	base := d.getenv
	vals := map[string]string{
		EnvFactoryExpectExecutable: fxExec, EnvFactoryExpectRevision: fxRevision,
		EnvFactoryExpectKubeContext: fxContext, EnvFactoryExpectClusterUID: fxUID,
		EnvFactoryExpectWorld: worldBundleOf(t, cfg), EnvFactoryMaxRunSeconds: "3600",
		live.EnvKubeContext: fxContext,
	}
	for k, v := range env {
		vals[k] = v
	}
	d.getenv = func(k string) string {
		if v, ok := vals[k]; ok {
			return v
		}

		return base(k)
	}
	d.build = func() (qualification.BuildIdentity, error) {
		return qualification.BuildIdentity{ExecutableSHA256: fxExec, GoVersion: "go1.22.12", VCSRevision: fxRevision}, nil
	}
	k := &recordingKubectl{uid: fxUID}
	d.resolver = func(getenv func(string) string) (*live.Resolver, error) {
		*called = true

		return live.NewResolver(cfg, live.Deps{Kubectl: k, Now: time.Now, Getenv: getenv,
			Sleep: func(context.Context, time.Duration) error { return nil }})
	}

	return d, k, called
}

// TestFactoryRunRefusesBeforeTouchingAnything (D): an unsupported actuator, a
// missing or malformed expectation, application remediation or a foreign
// build is refused before the resolver (and so any cluster) is reached.
func TestFactoryRunRefusesBeforeTouchingAnything(t *testing.T) {
	cfg := factoryWorldConfig()
	cases := map[string]struct {
		args []string
		env  map[string]string
		want string
	}{
		"provider actuator":   {[]string{actuator.ActuatorKafkaConsumerSlowdown}, nil, EnvFactoryProviderOptIn},
		"unknown actuator":    {[]string{"F-UNKNOWN"}, nil, "not an F1-F6 or provider actuator"},
		"no expected build":   {[]string{actuator.ActuatorPodCrash}, map[string]string{EnvFactoryExpectExecutable: ""}, EnvFactoryExpectExecutable},
		"no expected world":   {[]string{actuator.ActuatorPodCrash}, map[string]string{EnvFactoryExpectWorld: "x"}, EnvFactoryExpectWorld},
		"no cluster uid":      {[]string{actuator.ActuatorPodCrash}, map[string]string{EnvFactoryExpectClusterUID: ""}, EnvFactoryExpectClusterUID},
		"no max run":          {[]string{actuator.ActuatorPodCrash}, map[string]string{EnvFactoryMaxRunSeconds: ""}, EnvFactoryMaxRunSeconds},
		"unbounded max run":   {[]string{actuator.ActuatorPodCrash}, map[string]string{EnvFactoryMaxRunSeconds: "999999"}, EnvFactoryMaxRunSeconds},
		"remediation on":      {[]string{actuator.ActuatorPodCrash}, map[string]string{remediation.EnvMode: "true"}, "application remediation"},
		"recovery handoff on": {[]string{actuator.ActuatorPodCrash}, map[string]string{EnvBrainHandoffDir: "/tmp"}, "recovery handoff is application remediation"},
		"another build":       {[]string{actuator.ActuatorPodCrash}, map[string]string{EnvFactoryExpectExecutable: strings.Repeat("cd", 32)}, "expected release"},
		"another revision":    {[]string{actuator.ActuatorPodCrash}, map[string]string{EnvFactoryExpectRevision: strings.Repeat("1", 40)}, "expected release"},
		"E2 with two faults":  {[]string{actuator.ActuatorPodCrash, actuator.ActuatorRedisLatency}, nil, "exactly 1"},
		"receipt dir smuggle": {[]string{"/tmp/receipts", actuator.ActuatorPodCrash}, nil, "exactly 1"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			d, k, called := factoryRunDeps(t, cfg, tc.env)
			code, out, errOut := invoke(t, d, append([]string{"factory-run", "E2", "ep-f-1", "7"}, tc.args...)...)
			if code == exitOK || out != "" || !strings.Contains(errOut, tc.want) {
				t.Fatalf("exit=%d stdout=%q stderr=%q (want %q)", code, out, errOut, tc.want)
			}
			if *called || len(k.calls) != 0 {
				t.Fatalf("refused run reached the resolver (%v) or kubectl %v", *called, k.calls)
			}
		})
	}
	d, k, called := factoryRunDeps(t, cfg, nil)
	if code, _, _ := invoke(t, d, "factory-run", "E2", "ep-f-1", "7", actuator.ActuatorKafkaConsumerSlowdown); code == exitOK || *called || len(k.calls) != 0 {
		t.Fatal("a provider actuator reached the resolver")
	}
}

// TestFactoryRunRefusesUnsafeParamsTargetsWorldAndDuration (D, G): the direct
// parameter, target, world and duration checks refuse with no kubectl call.
func TestFactoryRunRefusesUnsafeParamsTargetsWorldAndDuration(t *testing.T) {
	crash := actuator.ActuatorPodCrash
	mut := map[string]struct {
		edit func(*live.Config)
		env  map[string]string
		want string
	}{
		"out-of-bound parameter": {func(c *live.Config) {
			b := c.Episode.Faults[crash]
			b.Params = map[string]int64{"pod_count": 1 << 40}
			c.Episode.Faults[crash] = b
		}, nil, "param"},
		"unknown parameter": {func(c *live.Config) {
			b := c.Episode.Faults[crash]
			b.Params = map[string]int64{"pod_count": 1, "blast": 9}
			c.Episode.Faults[crash] = b
		}, nil, "param"},
		"service not in world": {func(c *live.Config) {
			c.Targets["kubernetes/svc-nowhere"] = live.Target{Kind: "kubernetes", Scope: live.ScopeEpisode, Deployment: "svc-nowhere", Container: "arena-node"}
			b := c.Episode.Faults[crash]
			b.Ref, b.Service = "kubernetes/svc-nowhere", "svc-nowhere"
			c.Episode.Faults[crash] = b
		}, nil, "not a service of the episode world"},
		"wrong provider kind": {func(c *live.Config) {
			c.Targets["redis/svc-002"] = live.Target{Kind: "redis", Scope: live.ScopeEpisode, Deployment: "svc-002", Container: "arena-node", Slot: "d0"}
			b := c.Episode.Faults[crash]
			b.Ref, b.Slot = "redis/svc-002", "d0"
			c.Episode.Faults[crash] = b
		}, nil, "refused"},
		"another world": {func(*live.Config) {}, map[string]string{EnvFactoryExpectWorld: strings.Repeat("e", 64)}, "expected world"},
		"run too short": {func(*live.Config) {}, map[string]string{EnvFactoryMaxRunSeconds: "60"}, "declared maximum run"},
	}
	for name, tc := range mut {
		t.Run(name, func(t *testing.T) {
			cfg := factoryWorldConfig()
			want := worldBundleOf(t, cfg)
			tc.edit(&cfg)
			env := map[string]string{EnvFactoryExpectWorld: want}
			for k, v := range tc.env {
				env[k] = v
			}
			d, k, _ := factoryRunDeps(t, cfg, env)
			code, out, errOut := invoke(t, d, "factory-run", "E2", "ep-f-2", "7", crash)
			if code == exitOK || out != "" || !strings.Contains(errOut, tc.want) {
				t.Fatalf("exit=%d stdout=%q stderr=%q (want %q)", code, out, errOut, tc.want)
			}
			if len(k.calls) != 0 {
				t.Fatalf("kubectl was called: %v", k.calls)
			}
		})
	}
}

// TestFactoryRunRefusesAnotherClusterAfterOnlyAReadOnlyLookup (C, G): with no
// receipt anywhere the run is admitted (the ADMITTED line), observes the
// cluster read-only and refuses a cluster that is not the expected one before
// any registry, journal, world or fault exists.
func TestFactoryRunRefusesAnotherClusterAfterOnlyAReadOnlyLookup(t *testing.T) {
	cfg := factoryWorldConfig()
	d, k, _ := factoryRunDeps(t, cfg, nil)
	k.uid = "5e5e0007-4f50-4617-8899-aabbccddeeff"
	code, out, errOut := invoke(t, d, "factory-run", "E2", "ep-f-3", "7", actuator.ActuatorPodCrash)
	if code != exitUsage || !strings.Contains(errOut, "nothing was deployed") {
		t.Fatalf("exit=%d stderr=%q", code, errOut)
	}
	if !strings.Contains(out, "factory\tADMITTED\tgate=FACTORY_EPISODE\tqualification=NOT_CLAIMED") ||
		!strings.Contains(out, "factory\tFAULT\t"+actuator.ActuatorPodCrash) {
		t.Fatalf("stdout %q", out)
	}
	if len(k.calls) != 1 || strings.Join(k.calls[0], " ") != "get namespace kube-system -o jsonpath={.metadata.uid}" {
		t.Fatalf("kubectl calls %v: only the read-only identity lookup is allowed", k.calls)
	}
}

// TestFactoryAdmitsTheRealScenarioPlanWithoutAnyReceipt (A, B): the exact plan
// factory-run builds is admitted by the FACTORY registry with no receipt,
// marked FACTORY_EPISODE and still CONTRACT_VERIFIED; the Gate-B registry over
// an empty receipt store refuses the same plan.
func TestFactoryAdmitsTheRealScenarioPlanWithoutAnyReceipt(t *testing.T) {
	cfg := day5EpisodeConfig()
	for _, tc := range []struct {
		id     episodeharness.ID
		faults []string
	}{
		{episodeharness.E2, []string{actuator.ActuatorPodCrash}},
		{episodeharness.E3, []string{actuator.ActuatorPodCrash, actuator.ActuatorRedisLatency}},
		{episodeharness.E5, []string{actuator.ActuatorRedisLatency}},
	} {
		sc, err := buildScenario(tc.id, tc.faults, cfg)
		if err != nil {
			t.Fatal(err)
		}
		reg, err := qualification.NewFactoryEpisodeRegistry(actuator.Env{})
		if err != nil {
			t.Fatal(err)
		}
		admitted, err := reg.AdmitPlan(sc.Plan)
		if err != nil {
			t.Fatalf("%s: FACTORY admission: %v", tc.id, err)
		}
		for _, f := range tc.faults {
			res, _ := admitted.Actuator(f)
			if res.Gate() != fault.GateFactoryEpisode || res.Descriptor().Qualification != fault.ContractVerified {
				t.Fatalf("%s %s: gate %s state %s", tc.id, f, res.Gate(), res.Descriptor().Qualification)
			}
		}
		store, err := qualification.OpenStore(t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		gateB, _, err := qualification.NewEpisodeRegistry(store, qualification.Binding{
			Build:       qualification.BuildIdentity{ExecutableSHA256: fxExec, GoVersion: "go1.22.12", VCSRevision: fxRevision},
			Environment: qualification.EnvironmentIdentity{KubeContext: fxContext, ClusterUID: fxUID},
		}, actuator.Env{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := gateB.AdmitPlan(sc.Plan); err == nil {
			t.Fatalf("%s: QUALIFY / Gate B admitted a plan with no receipt", tc.id)
		}
	}
}

// TestFactoryExecuteChecksTheBindingBeforeAnyRegistryOrWorld pins the order
// inside execute: the FACTORY environment check precedes the registry, the
// journal, the world spec and the production environment, and the receipt
// registry is only built when factory == nil.
func TestFactoryExecuteChecksTheBindingBeforeAnyRegistryOrWorld(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "run.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var execute *ast.FuncDecl
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "execute" {
			execute = fn
		}
	}
	if execute == nil {
		t.Fatal("no execute")
	}
	first := map[string]token.Pos{}
	var envCheck token.Pos
	ast.Inspect(execute.Body, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "environment" {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "factory" && envCheck == token.NoPos {
				envCheck = sel.Pos()
			}
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if _, seen := first[sel.Sel.Name]; !seen {
					first[sel.Sel.Name] = call.Pos()
				}
			}
		}

		return true
	})
	if envCheck == token.NoPos {
		t.Fatal("execute never checks the FACTORY environment binding")
	}
	for _, name := range []string{"ObserveEnvironment"} {
		if first[name] == token.NoPos || first[name] > envCheck {
			t.Fatalf("%s must precede the binding check", name)
		}
	}
	for _, name := range []string{"NewFactoryEpisodeRegistry", "NewEpisodeRegistry", "NewFSStore", "NewLocalStore", "NewProduction"} {
		if first[name] == token.NoPos || first[name] < envCheck {
			t.Fatalf("%s at %v must follow the FACTORY binding check at %v", name, fset.Position(first[name]), fset.Position(envCheck))
		}
	}
}

// TestFactoryRunRefusesF04AndUnoptedProvidersButAcceptsAnOptIn (D): F04 is
// refused with its hazard; a provider actuator needs the exact opt-in, and
// with it passes the capability gate (and then needs its episode binding).
func TestFactoryRunRefusesF04AndUnoptedProvidersButAcceptsAnOptIn(t *testing.T) {
	cfg := factoryWorldConfig()
	d, k, called := factoryRunDeps(t, cfg, nil)
	code, _, errOut := invoke(t, d, "factory-run", "E2", "ep-f-4", "7", actuator.ActuatorPostgresLock)
	if code != exitUsage || !strings.Contains(errOut, "drain") || *called || len(k.calls) != 0 {
		t.Fatalf("F04: exit=%d stderr=%q", code, errOut)
	}
	code, _, errOut = invoke(t, d, "factory-run", "E2", "ep-f-4", "7", actuator.ActuatorMinIOLatency)
	if code != exitUsage || !strings.Contains(errOut, EnvFactoryProviderOptIn) || *called {
		t.Fatalf("no opt-in: exit=%d stderr=%q", code, errOut)
	}
	d2, k2, _ := factoryRunDeps(t, cfg, map[string]string{EnvFactoryProviderOptIn: "operator.alice"})
	code, out, errOut := invoke(t, d2, "factory-run", "E2", "ep-f-4", "7", actuator.ActuatorMinIOLatency)
	if code == exitOK || out != "" || strings.Contains(errOut, EnvFactoryProviderOptIn) || !strings.Contains(errOut, "no episode binding") {
		t.Fatalf("opted in: exit=%d stdout=%q stderr=%q", code, out, errOut)
	}
	if len(k2.calls) != 0 {
		t.Fatalf("kubectl called: %v", k2.calls)
	}
	if code, _, errOut := invoke(t, d2, "factory-run", "E3", "ep-f-4", "7", actuator.ActuatorPodCrash, actuator.ActuatorPodCrash); code != exitUsage || !strings.Contains(errOut, "twice") {
		t.Fatalf("duplicate: exit=%d stderr=%q", code, errOut)
	}
}

// TestFactoryProviderPresenceAndCompoundRelations (D, G): the world must
// realize the provider for the target, and compound targets must have the
// declared relationship.
func TestFactoryProviderPresenceAndCompoundRelations(t *testing.T) {
	w := worldgen.WorldSpec{
		AsyncTransport: &worldgen.AsyncTransportRealization{Provider: "kafka"},
		Queues:         []worldgen.QueueSpec{{Name: "q", Producer: "svc-001", Consumer: "svc-002"}},
		Datastores:     []worldgen.DatastoreResourceSpec{{Name: "ds-1", Kind: "minio", Services: []string{"svc-003"}}, {Name: "ds-2", Kind: "postgres", Services: []string{"svc-004"}}},
		Edges:          []worldgen.EdgeSpec{{From: "svc-001", To: "svc-002", Kind: "sync"}},
	}
	for _, tc := range []struct {
		kind    provider.Kind
		service string
		ok      bool
	}{
		{actuator.KindKafka, "svc-002", true}, {actuator.KindKafka, "svc-001", false}, {actuator.KindRabbitMQ, "svc-002", false},
		{actuator.KindMinIO, "svc-003", true}, {actuator.KindMinIO, "svc-004", false}, {provider.KindPostgreSQL, "svc-004", true},
		{provider.KindRedis, "svc-003", false}, {provider.KindKubernetes, "svc-009", true},
	} {
		if got := providerPresence(tc.kind, tc.service, w) == ""; got != tc.ok {
			t.Errorf("%s on %s: present=%v want %v", tc.kind, tc.service, got, tc.ok)
		}
	}
	sc := func(id episodeharness.ID, a, b string) episodeharness.Scenario {
		return episodeharness.Scenario{ID: id, Faults: []episodeharness.FaultChoice{
			{FaultID: actuator.ActuatorServiceLatency, Target: evaluatorTarget(a)}, {FaultID: actuator.ActuatorPodCrash, Target: evaluatorTarget(b)}}}
	}
	for _, tc := range []struct {
		s  episodeharness.Scenario
		ok bool
	}{
		{sc(episodeharness.E3, "svc-001", "svc-002"), true}, {sc(episodeharness.E3, "svc-001", "svc-001"), false},
		{sc(episodeharness.E4, "svc-001", "svc-002"), true}, {sc(episodeharness.E4, "svc-002", "svc-001"), false},
		{sc(episodeharness.E4, "svc-002", "svc-002"), true}, {sc(episodeharness.E4, "svc-001", "svc-009"), false},
	} {
		if got := len(factoryRelationProblems(tc.s, w)) == 0; got != tc.ok {
			t.Errorf("%s %s->%s: ok=%v want %v", tc.s.ID, tc.s.Faults[0].Target.Service, tc.s.Faults[1].Target.Service, got, tc.ok)
		}
	}
}

func evaluatorTarget(service string) evaluator.FaultTarget {
	return evaluator.FaultTarget{Service: service}
}

// TestF04RunsOnlyOnTheBoundedLockLane: F04 needs the operator approval AND a
// world lock_timeout on every PostgreSQL datastore the target uses.
func TestF04RunsOnlyOnTheBoundedLockLane(t *testing.T) {
	cfg := factoryWorldConfig()
	d, k, _ := factoryRunDeps(t, cfg, map[string]string{EnvFactoryF04BoundedLockApproval: "not an operator!"})
	if code, _, errOut := invoke(t, d, "factory-run", "E2", "ep-f-5", "7", actuator.ActuatorPostgresLock); code != exitUsage || !strings.Contains(errOut, "bounded-lock lane") || len(k.calls) != 0 {
		t.Fatalf("bad approval: exit=%d stderr=%q", code, errOut)
	}
	w := worldgen.WorldSpec{Datastores: []worldgen.DatastoreResourceSpec{{Name: "ds-1", Kind: "postgres", Services: []string{"svc-001"}},
		{Name: "ds-2", Kind: "postgres", Services: []string{"svc-001", "svc-002"}}}}
	if why := boundedLockLane("svc-001", w); !strings.Contains(why, "no bounded lock_timeout") {
		t.Fatalf("no override: %q", why)
	}
	w.Overrides = &worldgen.WorldOverrides{LockTimeouts: []worldgen.LockTimeoutOverride{{Datastore: "ds-1", LockTimeoutMs: 500}}}
	if why := boundedLockLane("svc-001", w); !strings.Contains(why, "ds-2") {
		t.Fatalf("one datastore unbounded: %q", why)
	}
	w.Overrides.LockTimeouts = append(w.Overrides.LockTimeouts, worldgen.LockTimeoutOverride{Datastore: "ds-2", LockTimeoutMs: worldgen.MaxLockTimeoutMs})
	if why := boundedLockLane("svc-001", w); why == "" {
		t.Fatal("an out-of-range lock_timeout was accepted")
	}
	w.Overrides.LockTimeouts[1].LockTimeoutMs = 750
	if why := boundedLockLane("svc-001", w); why != "" {
		t.Fatalf("bounded lane refused: %q", why)
	}
	if why := boundedLockLane("svc-009", w); !strings.Contains(why, "no postgres datastore") {
		t.Fatalf("no datastore: %q", why)
	}
}

// TestF02RunsOnlyBehindThePreInjectionScreen: F02 is refused before the
// resolver without sealed options, and after the options apply without a
// screen; a screen-bearing scenario passes the FACTORY options check.
func TestF02RunsOnlyBehindThePreInjectionScreen(t *testing.T) {
	cfg := factoryWorldConfig()
	d, k, called := factoryRunDeps(t, cfg, nil)
	code, _, errOut := invoke(t, d, "factory-run", "E2", "ep-f-6", "7", actuator.ActuatorServiceLatency)
	if code != exitUsage || !strings.Contains(errOut, "pre-injection traffic screen") || *called || len(k.calls) != 0 {
		t.Fatalf("no options: exit=%d stderr=%q", code, errOut)
	}
	f := &factoryAdmission{needsScreen: true, maxRun: time.Hour}
	if err := factoryOptionsProblem(episodeharness.Scenario{}, f); err == nil {
		t.Fatal("F02 without a screen passed")
	}
	sc := episodeharness.Scenario{Experiment: &episodeharness.ExperimentOptions{PreInjectionScreen: &episodeharness.ExperimentScreen{
		Metric: episodeharness.ScreenMetric, Amplification: 6.43, Stress: 1.25, CeilingRPS: 300}}}
	if err := factoryOptionsProblem(sc, f); err != nil {
		t.Fatalf("screened F02 refused: %v", err)
	}
	if err := factoryOptionsProblem(episodeharness.Scenario{}, &factoryAdmission{maxRun: time.Hour}); err != nil {
		t.Fatalf("a non-F02 scenario needs no screen: %v", err)
	}
	// Release candidate Path A: the run-level pre-injection gate is the
	// other admitted screen (zz_patha_pre_injection_gate_test.go).
	f02GateScreenChecks(t)
}
