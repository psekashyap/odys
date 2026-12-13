package main

// factory-run is the FACTORY episode entry point (ODYS Factory V2):
//
//	arena-gate factory-run <E1|E1/v15|E1/v16|E1/v17|E2|E3|E3/v10|E4|E4/v11|E5> <episode-id> <episode-seed> [fault-id ...]
//
// E1/v15, E1/v16 and E1/v17 are the healthy controls (episodeharness
// FactoryHealthyVersion, FactoryHarmlessDeployVersion,
// FactoryTrafficSurgeVersion): the E1 shape with zero faults under the
// world's own load-profile plan on the fixed Factory timing, with no action
// (v15), a harmless rollout of the world's first entry service (v16) or a
// front-door traffic surge (v17) at the instant a fault would be injected.
// They take no fault id.
//
// E3/v10 is the independent compound with an F01 member
// (episodeharness.IndependentF01MemberVersion, NewE3IndependentF01Member):
// E3's schedule and relation rule with the anchored-confirmation member rule for its
// F-POD-CRASH second member. E4/v11 is the deferred-recovery causal chain
// (episodeharness.CausalChainVersion, NewE4DeferredEffectRecovery): E4's
// schedule and relation rule with an F-POD-CRASH effect member whose
// recovery is read on post-cause traffic. Bare IDs stay their built-in
// version-4 scenarios; any other "<id>/v<n>" (the retired E4/v9 included)
// is refused before the resolver or any cluster call.
//
// Traffic: without V2 experiment options the bare E2 and the compounds drive
// their world's own load-profile plan, never the 10 rps tier. The bare E2
// runs as the FactoryFaultVersion backstop overlay; the compounds
// (COMPOUND-LP) as their load-profile overlays -- E3 as
// FactoryIndependentCompoundVersion (7), E3/v10 as
// FactoryIndependentF01MemberVersion (13), E4/v11 as FactoryCausalChainVersion
// (14) -- with their schedules, timing and rules unchanged. The token (and so
// the manifest catalogue_id) stays the one typed; the bare E4 keeps its tier.
//
// It runs one scenario as one episode exactly as `run` (Gate B) does: the same
// scenario builder, production environment, runner, fault controller,
// recovery verification, RunEnvelope cleanup and dataset admission. Only the
// actuator admission differs. Gate B admits an actuator only with a QUALIFIED
// Gate-A receipt (research qualification). factory-run takes no receipt
// directory and reads no receipt; it admits a fault only through these direct
// checks, all made before the resolver or the cluster is touched, except the
// environment binding, which is made right after the read-only cluster
// observation and before anything is deployed:
//
//   - capability: the fault is one of the F1-F6 actuators with a registered,
//     pinned Definition (actuator.DefinitionSHA256), or a provider actuator
//     (Kafka, RabbitMQ, MinIO: IMPLEMENTED_UNVERIFIED in this source). Their
//     mechanisms are bounded and confined to the episode world (a Kafka fetch
//     pause only Recover resumes; RabbitMQ / MinIO arena-node delays that
//     self-expire), and a FACTORY episode makes no qualification claim, so
//     they are admitted on the same direct checks as every other actuator.
//     F-PG-LOCK-CONTENTION (F04) runs only on the bounded-lock lane: a world
//     lock_timeout override on every PostgreSQL datastore the target uses
//     (without it the drain under the fixed hold is unbounded);
//   - provider presence: the episode world realizes the provider the actuator
//     acts on (the async transport for Kafka / RabbitMQ with the target as a
//     queue consumer; a datastore of that kind used by the target for Redis,
//     PostgreSQL and MinIO);
//   - compound relationship: E3 (independent) faults target distinct
//     services; E4 (causal chain) has the effect on the cause's service or a
//     direct callee of it (a world edge cause -> effect);
//   - parameters: actuator.ValidateParams, the same bounds Prepare enforces;
//   - target: the bound target's provider kind is the actuator's declared
//     provider, and its service is a service of the world the seed generates;
//   - world: that world's bundle SHA-256 is the expected one;
//   - build: this executable's SHA-256 and VCS revision are the expected
//     release (and not modified);
//   - environment: the observed kube context and cluster UID are the expected
//     ones;
//   - duration: the scenario's fault timeline plus recovery fits inside the
//     declared maximum run, which also bounds the run context;
//   - no Factory-v4/D9 context and no V2 experiment options (they change
//     the world or need research authority). The executor itself never
//     remediates: governed remediation is the ODYS connector executor's.
//   - F-SERVICE-LATENCY (F02): the measured pre-injection traffic screen,
//     either from sealed V2 options (version 8, Path B) or from the sealed
//     run-level pre-injection gate (release candidate Path A,
//     pre_injection_gate.go), which leaves E2 version 4 and E4 version 11
//     unchanged and is admitted only for `E2 F02` and `E4/v11 F02 F01`.
//
// The registry is qualification.NewFactoryEpisodeRegistry (GateFactoryEpisode):
// nothing is promoted to QUALIFIED and the run makes no qualification claim.
// Execution-time safety is the executor's own: the fault controller's bounded
// TTL and recovery deadline, the recovery verification, the detached cleanup,
// and, outside this process, the guard, the startup barrier and the operator's
// STOP latch.

import (
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/healthycontrol"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// The FACTORY expectations. Every one is required; the guarded launch derives
// them from the approved release, the discovered environment, the targets
// document and the adopted policy.
const (
	EnvFactoryExpectExecutable  = "ARENA_FACTORY_EXPECT_EXECUTABLE_SHA256"
	EnvFactoryExpectRevision    = "ARENA_FACTORY_EXPECT_VCS_REVISION"
	EnvFactoryExpectKubeContext = "ARENA_FACTORY_EXPECT_KUBE_CONTEXT"
	EnvFactoryExpectClusterUID  = "ARENA_FACTORY_EXPECT_CLUSTER_UID"
	EnvFactoryExpectWorld       = "ARENA_FACTORY_EXPECT_WORLD_BUNDLE_SHA256"
	EnvFactoryMaxRunSeconds     = "ARENA_FACTORY_MAX_RUN_S"
)

// f04Unbounded is why F04 is refused without the bounded-lock lane.
const f04Unbounded = "F04 PostgreSQL lock contention: under the fixed hold the drain (the work queued behind the lock) is unbounded"

// maxFactoryRun is the absolute ceiling of a declared maximum run.
const maxFactoryRun = 24 * time.Hour

var (
	hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)
	hex40 = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// factoryAdmission is what factory-run verified before the run; execute
// re-checks the environment binding once the cluster is observed.
type factoryAdmission struct {
	environment qualification.EnvironmentIdentity
	worldBundle string
	maxRun      time.Duration
	// needsScreen: an F02 fault is scheduled, so the sealed options must
	// carry the F02-MTA-1 L2 pre-injection screen, or the run carries the
	// run-level pre-injection gate.
	needsScreen bool
	// gate is the run-level pre-injection gate (pre_injection_gate.go) and
	// gateSHA256 its sealed file's pin; nil without one.
	gate       *episodeharness.PreInjectionGate
	gateSHA256 string
}

func runFactoryEpisode(args []string, stdout, stderr io.Writer, d deps) int {
	refuse := func(code int, format string, a ...any) int {
		fmt.Fprintf(stderr, "arena-gate: factory-run refused: "+format+"\n", a...)

		return code
	}
	if len(args) < 3 {
		return refuse(exitUsage, "needs a scenario, an episode id and an episode seed")
	}
	id, version, ok := factoryScenarioToken(args[0])
	if !ok {
		return refuse(exitUsage, "unknown scenario or scenario version %q; one of E1 %s E2 E3 %s E4 %s E5", args[0],
			strings.Join(factoryHealthyControlTokens(), " "), factoryE3MemberToken, factoryCausalChainToken)
	}
	arity := scenarioArity[id]
	episodeID, seedRaw, faultIDs := args[1], args[2], args[3:]
	if len(faultIDs) != arity {
		return refuse(exitUsage, "%s takes exactly %d fault id(s), got %d", id, arity, len(faultIDs))
	}
	seen := map[string]bool{}
	for _, faultID := range faultIDs {
		if seen[faultID] {
			return refuse(exitUsage, "%s is scheduled twice; a compound needs two distinct actuators", faultID)
		}
		seen[faultID] = true
		if !provisional(faultID) && !actuator.IsProviderActuator(faultID) {
			return refuse(exitUsage, "%s is not an F1-F6 or provider actuator with a registered definition", faultID)
		}
	}
	needsScreen := slices.Contains(faultIDs, actuator.ActuatorServiceLatency)
	// Release candidate Path A: the run-level pre-injection gate, admitted
	// only for `E2 F02` and `E4/v11 F02 F01` (pre_injection_gate.go).
	gate, gateSHA256, err := admitPreInjectionGate(args[0], faultIDs, d.getenv)
	if err != nil {
		return refuse(exitUsage, "%v", err)
	}
	if needsScreen && gate == nil && (d.getenv(EnvV2ExperimentOptions) == "" || d.getenv(EnvV2ExperimentOptionsSHA256) == "") {
		return refuse(exitUsage, "%s (F02) runs only behind the measured pre-injection traffic screen: set sealed V2 experiment options (%s, %s) carrying pre_injection_screen from F02-MTA-1", actuator.ActuatorServiceLatency, EnvV2ExperimentOptions, EnvV2ExperimentOptionsSHA256)
	}
	seed, episodeID, code := runIdentity(episodeID, seedRaw, stderr, d)
	if code != exitOK {
		return code
	}
	expect, problems := factoryExpectations(d.getenv)
	if len(problems) > 0 {
		return refuse(exitUsage, "%s", strings.Join(problems, "; "))
	}

	build, err := d.build()
	if err != nil {
		return refuse(exitFailed, "build identity unavailable: %v", err)
	}
	if build.ExecutableSHA256 != expect.executable || build.VCSRevision != expect.revision || build.VCSModified {
		return refuse(exitUsage, "this executable is %s at %s (modified=%v), the expected release is %s at %s",
			build.ExecutableSHA256, build.VCSRevision, build.VCSModified, expect.executable, expect.revision)
	}

	r, err := d.resolver(d.getenv)
	if err != nil {
		return refuse(exitUsage, "live configuration: %v", err)
	}
	defer r.Close()
	cfg := r.Config()
	if cfg.Episode == nil {
		return refuse(exitUsage, "%v", live.ErrNoEpisodeConfig)
	}
	scenario, err := buildScenario(id, faultIDs, cfg)
	if err == nil {
		// The same operator bindings, at the token's exact version.
		scenario, err = factoryVersioned(scenario, version)
	}
	if err != nil {
		return refuse(exitUsage, "scenario %s: %v", args[0], err)
	}
	bundle, err := worldgen.Generate(cfg.Episode.World.GenerationInput())
	if err != nil {
		return refuse(exitUsage, "world generation: %v", err)
	}
	if bundle.WorldBundleSHA256 != expect.world {
		return refuse(exitUsage, "the seed generates world %s, the expected world is %s", bundle.WorldBundleSHA256, expect.world)
	}
	if version == 0 && id == episodeharness.E2 && !optionsRequested(d.getenv) {
		// The fixed Factory timing (INTERFACES section 6): the bare
		// single-fault E2 runs as the FactoryFaultVersion overlay of the
		// world's own load-profile plan -- the plan this run's world drives
		// (episodeSpec) --, so its fault is held to the 600 s backstop in a
		// 17 min window instead of being removed once its effect is
		// established. With experiment options the options' timing applies
		// (v2FrontDoor makes the same overlay first).
		if scenario, err = factoryBackstopScenario(scenario, bundle.World); err != nil {
			return refuse(exitUsage, "scenario %s: %v", args[0], err)
		}
	}
	if episodeharness.IsHealthyControlVersion(version) {
		// The healthy controls run their world's own load-profile plan
		// (never the 10 rps tier); the rollout control's service is the
		// world's first entry service. No experiment options: a control
		// is the fixed Factory timing only.
		if optionsRequested(d.getenv) {
			return refuse(exitUsage, "scenario %s takes no V2 experiment options", args[0])
		}
		if scenario, err = factoryHealthyControlScenario(version, bundle.World); err != nil {
			return refuse(exitUsage, "scenario %s: %v", args[0], err)
		}
	}
	if factoryCompoundOverlay(id, version) && !optionsRequested(d.getenv) {
		// COMPOUND-LP: the compounds run their world's own load-profile
		// plan, as the bare E2 does, never the 10 rps tier clamped to the
		// world's safe peak: E3 as FactoryIndependentCompoundVersion, E3/v10
		// as FactoryIndependentF01MemberVersion, E4/v11 as
		// FactoryCausalChainVersion (schedule, timing and rules unchanged). A
		// world whose plan peaks above the guard's ingress ceiling is refused.
		if scenario, err = factoryCompoundLoadScenario(scenario, bundle.World); err != nil {
			return refuse(exitUsage, "scenario %s: %v", args[0], err)
		}
	}
	if problems := append(factoryFaultProblems(scenario, bundle.World), factoryRelationProblems(scenario, bundle.World)...); len(problems) > 0 {
		return refuse(exitUsage, "%s", strings.Join(problems, "; "))
	}
	if gate != nil {
		// The built scenario is one the gate applies to; the E4/v11
		// compound gets its failure-retry bound K from the expected world.
		if err := bindGateWorld(gate, scenario, bundle.World); err != nil {
			return refuse(exitUsage, "%v", err)
		}
	}
	bound := factoryTimeline(scenario) + cleanupTimeout
	if bound > expect.maxRun {
		return refuse(exitUsage, "the fault timeline, recovery and cleanup need %s, more than the declared maximum run %s", bound, expect.maxRun)
	}

	fmt.Fprintf(stdout, "factory\tADMITTED\tgate=FACTORY_EPISODE\tqualification=NOT_CLAIMED\tscenario=%s\tepisode=%s\tseed=%d\tworld=%s\tmax_run_s=%d\n",
		args[0], episodeID, seed, bundle.WorldBundleSHA256, int(expect.maxRun/time.Second))
	if c := scenario.Control; c != nil {
		fmt.Fprintf(stdout, "factory\tCONTROL\tkind=%s\tservice=%s\toffset_s=%d\tduration_s=%d\n",
			c.Kind, c.Service, int(c.Offset/time.Second), int(c.Duration/time.Second))
	}
	for _, c := range scenario.Faults {
		def, _ := actuator.DefinitionSHA256(c.FaultID)
		fmt.Fprintf(stdout, "factory\tFAULT\t%s\tdefinition_sha256=%s\tservice=%s\tslot=%s\tparams=%s\n",
			c.FaultID, def, c.Target.Service, c.Target.Slot, paramString(c.Params))
	}
	if gate != nil {
		x := gate.Screen
		fmt.Fprintf(stdout, "factory\tPRE_INJECTION_GATE\tsha256=%s\tschema=%s\tmetric=%s\tamplification=%g\tstress=%g\tceiling_rps=%g\tretry_bound=%d\n",
			gateSHA256, episodeharness.PreInjectionGateSchema, x.Metric, x.Amplification, x.Stress, x.CeilingRPS, gate.RetryBound)
	}
	if run := expect.maxRun - cleanupTimeout; run < d.timeout {
		d.timeout = run
	}

	// The label carries the exact token: bare IDs are byte-identical to
	// before; a versioned run's catalogue label (manifest catalogue_id) and
	// so any key derived from it names its version (E3/v10, E4/v11).
	return execute(scenario, label{catalogueID: args[0], healthy: id == episodeharness.E1},
		r, nil, build, episodeID, seed, stdout, stderr, d,
		&factoryAdmission{environment: expect.environment, worldBundle: expect.world, maxRun: expect.maxRun, needsScreen: needsScreen,
			gate: gate, gateSHA256: gateSHA256})
}

// The versioned scenarios on the factory-run command line, exactly:
// factoryE3MemberToken is the E3 F01-member compound
// (episodeharness.IndependentF01MemberVersion), factoryCausalChainToken the
// deferred-recovery E4 causal chain (episodeharness.CausalChainVersion).
var (
	factoryE3MemberToken    = fmt.Sprintf("%s/v%d", episodeharness.E3, episodeharness.IndependentF01MemberVersion)
	factoryCausalChainToken = fmt.Sprintf("%s/v%d", episodeharness.E4, episodeharness.CausalChainVersion)
)

// factoryHealthyControlTokens are the healthy controls' tokens, E1/v15,
// E1/v16 and E1/v17.
func factoryHealthyControlTokens() []string {
	out := []string{}
	for _, v := range []int{episodeharness.FactoryHealthyVersion, episodeharness.FactoryHarmlessDeployVersion,
		episodeharness.FactoryTrafficSurgeVersion} {
		out = append(out, fmt.Sprintf("%s/v%d", episodeharness.E1, v))
	}

	return out
}

// factoryScenarioToken parses factory-run's scenario argument: a bare
// scenario ID (version 0: its built-in version), or exactly E3/v10, E4/v11,
// E1/v15, E1/v16 or E1/v17. Every other token, including any other version
// suffix (the retired E4/v9 among them), is unknown.
func factoryScenarioToken(arg string) (episodeharness.ID, int, bool) {
	switch arg {
	case factoryE3MemberToken:
		return episodeharness.E3, episodeharness.IndependentF01MemberVersion, true
	case factoryCausalChainToken:
		return episodeharness.E4, episodeharness.CausalChainVersion, true
	}
	for i, tok := range factoryHealthyControlTokens() {
		if arg == tok {
			return episodeharness.E1, []int{episodeharness.FactoryHealthyVersion, episodeharness.FactoryHarmlessDeployVersion,
				episodeharness.FactoryTrafficSurgeVersion}[i], true
		}
	}
	id := episodeharness.ID(arg)
	_, known := scenarioArity[id]

	return id, 0, known
}

// factoryVersioned rebuilds the bare scenario's bindings at the token's
// version (0: unchanged). The constructors refuse a binding the version does
// not define (an effect or second member that is not F-POD-CRASH).
func factoryVersioned(sc episodeharness.Scenario, version int) (episodeharness.Scenario, error) {
	switch version {
	case 0:
		return sc, nil
	case episodeharness.FactoryHealthyVersion, episodeharness.FactoryHarmlessDeployVersion, episodeharness.FactoryTrafficSurgeVersion:
		// Built from the expected world once it is generated
		// (factoryHealthyControlScenario); the bare E1 binds nothing.
		return sc, nil
	case episodeharness.IndependentF01MemberVersion:
		return episodeharness.NewE3IndependentF01Member(sc.Faults[0], sc.Faults[1])
	case episodeharness.CausalChainVersion:
		return episodeharness.NewE4DeferredEffectRecovery(sc.Faults[0], sc.Faults[1])
	}

	return episodeharness.Scenario{}, fmt.Errorf("scenario version %d is not a factory-run version", version)
}

type factoryExpect struct {
	executable, revision, world string
	environment                 qualification.EnvironmentIdentity
	maxRun                      time.Duration
}

func factoryExpectations(getenv func(string) string) (factoryExpect, []string) {
	e := factoryExpect{
		executable: getenv(EnvFactoryExpectExecutable), revision: getenv(EnvFactoryExpectRevision), world: getenv(EnvFactoryExpectWorld),
		environment: qualification.EnvironmentIdentity{KubeContext: getenv(EnvFactoryExpectKubeContext), ClusterUID: getenv(EnvFactoryExpectClusterUID)},
	}
	var problems []string
	if !hex64.MatchString(e.executable) {
		problems = append(problems, EnvFactoryExpectExecutable+" must be the approved arena-gate sha256")
	}
	if !hex40.MatchString(e.revision) {
		problems = append(problems, EnvFactoryExpectRevision+" must be the approved 40-hex source revision")
	}
	if !hex64.MatchString(e.world) {
		problems = append(problems, EnvFactoryExpectWorld+" must be the expected world bundle sha256")
	}
	if e.environment.KubeContext == "" || e.environment.ClusterUID == "" {
		problems = append(problems, EnvFactoryExpectKubeContext+" and "+EnvFactoryExpectClusterUID+" are required")
	}
	s, err := strconv.Atoi(getenv(EnvFactoryMaxRunSeconds))
	if err != nil || s <= 0 || time.Duration(s)*time.Second > maxFactoryRun {
		problems = append(problems, EnvFactoryMaxRunSeconds+" must be a positive number of seconds (at most 86400) from the adopted policy")
	}
	e.maxRun = time.Duration(s) * time.Second

	return e, problems
}

// factoryFaultProblems are the direct parameter and target checks for every
// scheduled fault of the scenario.
func factoryFaultProblems(sc episodeharness.Scenario, world worldgen.WorldSpec) []string {
	services := map[string]bool{}
	for _, s := range world.Services {
		services[s.Name] = true
	}
	var problems []string
	for _, c := range sc.Faults {
		def, ok := actuator.DefinitionFor(c.FaultID)
		if !ok {
			problems = append(problems, c.FaultID+": no registered definition")

			continue
		}
		if err := actuator.ValidateParams(c.FaultID, c.Params); err != nil {
			problems = append(problems, fmt.Sprintf("%s: parameters %s: %v", c.FaultID, paramString(c.Params), err))
		}
		if c.Target.ProviderKind != def.Requirements.Provider {
			problems = append(problems, fmt.Sprintf("%s: target %s is a %s provider, the actuator acts on %s", c.FaultID, c.Target.ProviderRef, c.Target.ProviderKind, def.Requirements.Provider))
		}
		if !services[c.Target.Service] {
			problems = append(problems, fmt.Sprintf("%s: target service %q is not a service of the episode world", c.FaultID, c.Target.Service))
		} else if why := providerPresence(def.Requirements.Provider, c.Target.Service, world); why != "" {
			problems = append(problems, fmt.Sprintf("%s: %s", c.FaultID, why))
		} else if c.FaultID == actuator.ActuatorPostgresLock {
			if why := boundedLockLane(c.Target.Service, world); why != "" {
				problems = append(problems, fmt.Sprintf("%s: %s", c.FaultID, why))
			}
		}
	}

	return problems
}

// providerPresence: does the world realize the provider kind the actuator
// acts on, for the target service? "" = yes. Kubernetes / workload-control
// actuators act on the service itself (checked by the caller).
func providerPresence(kind provider.Kind, service string, w worldgen.WorldSpec) string {
	switch kind {
	case actuator.KindKafka, actuator.KindRabbitMQ:
		if w.AsyncTransport == nil || provider.Kind(w.AsyncTransport.Provider) != kind {
			return fmt.Sprintf("the episode world has no %s async transport", kind)
		}
		for _, q := range w.Queues {
			if q.Consumer == service {
				return ""
			}
		}

		return fmt.Sprintf("target service %q consumes no queue of the world's %s transport", service, kind)
	case provider.KindRedis, provider.KindPostgreSQL, actuator.KindMinIO:
		dsKind := string(kind)
		if kind == provider.KindPostgreSQL {
			dsKind = "postgres" // worldgen's datastore kind for PostgreSQL
		}
		for _, ds := range w.Datastores {
			if ds.Kind == dsKind {
				for _, s := range ds.Services {
					if s == service {
						return ""
					}
				}
			}
		}

		return fmt.Sprintf("target service %q uses no %s datastore of the episode world", service, kind)
	}

	return ""
}

// factoryOptionsProblem checks a FACTORY scenario after the sealed options
// applied: an F02 episode must carry the pre-injection screen (B x A x
// stress < ceiling, refused on missing telemetry, never above the guard's
// internal ceiling; episodeharness.screen), and a declared experiment budget
// plus cleanup must still fit the maximum run.
func factoryOptionsProblem(sc episodeharness.Scenario, f *factoryAdmission) error {
	if f.gate != nil {
		// The run-level gate is the screen (Path A); options never join it.
		if sc.Experiment != nil {
			return fmt.Errorf("factory-run: the pre-injection gate and V2 experiment options are exclusive")
		}

		return nil
	}
	if f.needsScreen && (sc.Experiment == nil || sc.Experiment.PreInjectionScreen == nil) {
		return fmt.Errorf("factory-run: F02 needs the pre-injection screen in its sealed options; none declared")
	}
	if b, ok := sc.ExperimentBudget(); ok && b.Total+cleanupTimeout > f.maxRun {
		return fmt.Errorf("factory-run: the options' wall-clock budget %s plus cleanup exceeds the maximum run %s", b.Total, f.maxRun)
	}

	return nil
}

// boundedLockLane: F04 runs only when every PostgreSQL datastore the target
// uses carries a world lock_timeout override (worldgen bounds it strictly
// inside (MinLockTimeoutMs, MaxLockTimeoutMs)), so a request contending the
// held rows gives up within that bound and the drain after the release is
// bounded by it. The override is part of the generation input, so the
// expected world bundle pins it. "" = bounded.
func boundedLockLane(service string, w worldgen.WorldSpec) string {
	bound := map[string]int{}
	if w.Overrides != nil {
		for _, lt := range w.Overrides.LockTimeouts {
			bound[lt.Datastore] = lt.LockTimeoutMs
		}
	}
	var locks []worldgen.LockTimeoutOverride
	for _, ds := range w.Datastores {
		if ds.Kind != "postgres" || !slices.Contains(ds.Services, service) {
			continue
		}
		ms := bound[ds.Name]
		if ms <= worldgen.MinLockTimeoutMs || ms >= worldgen.MaxLockTimeoutMs {
			return fmt.Sprintf("%s: datastore %s has no bounded lock_timeout override (the drain would be unbounded)", f04Unbounded, ds.Name)
		}
		locks = append(locks, worldgen.LockTimeoutOverride{Datastore: ds.Name, LockTimeoutMs: ms})
	}
	if len(locks) == 0 {
		return fmt.Sprintf("target service %q uses no postgres datastore", service)
	}
	// Edge-policy release candidate: no sync edge on a path to a user of a
	// locked datastore may retry. A retried failure re-enters the lock wait
	// (up to 2 x lock_timeout per attempt) and lets every caller upstream
	// time out before it sees the counted failure. Front-door routes never
	// retry (server.executeRouting). The world's edges already carry its
	// edge_policies (worldgen applies them), so this reads the effective
	// values.
	lane := worldgen.LockLaneServices(w, locks)
	for _, e := range w.Edges {
		if e.Kind == "sync" && lane[e.To] && e.RetryCount != 0 {
			return fmt.Sprintf("%s: sync edge %s -> %s retries %d time(s) on a path to the locked datastore (a retry re-enters the lock wait); "+
				"the world needs an edge_policies retry_count 0 for it", f04Unbounded, e.From, e.To, e.RetryCount)
		}
	}

	return ""
}

// factoryRelationProblems: the compound target relationship the scenario
// declares (E3 independent: distinct services; E4 causal chain: the effect on
// the cause's service or a direct callee of it).
func factoryRelationProblems(sc episodeharness.Scenario, w worldgen.WorldSpec) []string {
	if len(sc.Faults) != 2 {
		return nil
	}
	a, b := sc.Faults[0].Target.Service, sc.Faults[1].Target.Service
	switch sc.ID {
	case episodeharness.E3:
		if a == b {
			return []string{fmt.Sprintf("E3 (independent) targets one service %q twice; independent faults need distinct services", a)}
		}
	case episodeharness.E4:
		if a == b {
			return nil
		}
		for _, e := range w.Edges {
			if e.From == a && e.To == b {
				return nil
			}
		}

		return []string{fmt.Sprintf("E4 (causal chain): effect service %q is neither the cause service %q nor a direct callee of it", b, a)}
	}

	return nil
}

// factoryBackstopScenario is sc (a single-fault E2) as the
// FactoryFaultVersion overlay of world's load-profile plan.
func factoryBackstopScenario(sc episodeharness.Scenario, world worldgen.WorldSpec) (episodeharness.Scenario, error) {
	if world.LoadProfile == nil {
		return sc, fmt.Errorf("the episode world has no load profile")
	}
	plan, err := world.LoadProfile.TrafficProfile()
	if err != nil {
		return sc, fmt.Errorf("episode world load profile has no traffic plan: %w", err)
	}

	return sc.WithFactoryLoadTraffic(plan)
}

// factoryHealthyControlScenario is the healthy control of the version on
// world: its own load-profile plan, and for the harmless rollout the world's
// first entry service.
func factoryHealthyControlScenario(version int, world worldgen.WorldSpec) (episodeharness.Scenario, error) {
	if world.LoadProfile == nil {
		return episodeharness.Scenario{}, fmt.Errorf("the episode world has no load profile")
	}
	plan, err := world.LoadProfile.TrafficProfile()
	if err != nil {
		return episodeharness.Scenario{}, fmt.Errorf("episode world load profile has no traffic plan: %w", err)
	}
	kind, service := healthycontrol.KindNone, ""
	switch version {
	case episodeharness.FactoryHarmlessDeployVersion:
		kind = healthycontrol.KindHarmlessRollout
		if len(world.EntryServices) == 0 {
			return episodeharness.Scenario{}, fmt.Errorf("the episode world has no entry service to roll out")
		}
		service = world.EntryServices[0]
	case episodeharness.FactoryTrafficSurgeVersion:
		kind = healthycontrol.KindTrafficSurge
	}

	return episodeharness.NewFactoryHealthyControl(kind, plan, service)
}

// factoryCompoundOverlay: factory-run runs this token as a compound
// load-profile overlay (factoryCompoundLoadScenario): the bare E3 (IC-1),
// E3/v10 and E4/v11. The bare E4 (the not-offered v1 compounds) keeps its
// built-in version and tier.
func factoryCompoundOverlay(id episodeharness.ID, version int) bool {
	switch {
	case id == episodeharness.E3 && (version == 0 || version == episodeharness.IndependentF01MemberVersion):
		return true
	case id == episodeharness.E4 && version == episodeharness.CausalChainVersion:
		return true
	}

	return false
}

// factoryCompoundLoadScenario is sc (an E3 v4 / v10 or E4 v11 compound) as
// the load-profile overlay of world's plan (episodeharness.CompoundLoadTraffic:
// the plan factory-plan reports to the planner).
func factoryCompoundLoadScenario(sc episodeharness.Scenario, world worldgen.WorldSpec) (episodeharness.Scenario, error) {
	plan, err := episodeharness.CompoundLoadTraffic(world)
	if err != nil {
		return sc, err
	}

	return sc.WithFactoryLoadTraffic(plan)
}

// factoryTimeline is the scenario's planned in-run duration: the observation
// window (or the latest fault end, if later) plus the recovery grace and the
// recovery observation.
func factoryTimeline(sc episodeharness.Scenario) time.Duration {
	end := sc.Plan.ObservationWindow
	for _, f := range sc.Plan.Faults {
		if e := f.Offset + f.TTL; e > end {
			end = e
		}
	}

	return end + sc.Timing.RecoveryGrace + sc.Timing.RecoveryObservation
}

func paramString(p map[string]int64) string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, p[k]))
	}

	return strings.Join(parts, ",")
}
