package main

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/targetedcanary"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/liveenv"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

// scenarioArity is how many fault IDs each scenario takes, in scenario
// order. There is deliberately no "run all": one command runs one scenario,
// so a failure names exactly one run.
var scenarioArity = map[episodeharness.ID]int{
	episodeharness.E1: 0,
	episodeharness.E2: 1,
	episodeharness.E3: 2,
	episodeharness.E4: 2, // cause, then effect
	episodeharness.E5: 1,
}

// buildScenario constructs the requested scenario with each fault bound to
// its real target from the operator's episode configuration. Binding never
// qualifies anything: admission is still the unchanged EPISODE_PLAN gate.
func buildScenario(id episodeharness.ID, faultIDs []string, cfg live.Config) (episodeharness.Scenario, error) {
	choices := make([]episodeharness.FaultChoice, 0, len(faultIDs))
	for _, faultID := range faultIDs {
		target, params, err := cfg.EpisodeBinding(faultID)
		if err != nil {
			return episodeharness.Scenario{}, err
		}
		choices = append(choices, episodeharness.FaultChoice{
			FaultID: faultID,
			Target:  target,
			Params:  params,
		})
	}

	switch id {
	case episodeharness.E1:
		return episodeharness.NewE1()
	case episodeharness.E2:
		return episodeharness.NewE2(choices[0])
	case episodeharness.E3:
		return episodeharness.NewE3(choices[0], choices[1])
	case episodeharness.E4:
		return episodeharness.NewE4(choices[0], choices[1])
	case episodeharness.E5:
		return episodeharness.NewE5(choices[0])
	default:
		return episodeharness.Scenario{}, fmt.Errorf("unknown scenario %q", id)
	}
}

// runEpisode is Gate B for one explicit scenario:
//
//	arena-gate run <E1|E2|E3|E4|E5> <receipt-dir> <episode-id> <episode-seed> [fault-id ...]
//
// It loads the receipts, builds the QUALIFIED-only production registry,
// creates the real production Environment, executes the one requested
// scenario, finalizes the archive and then runs the separate RunEnvelope
// cleanup. It returns non-zero for any unsafe or incomplete execution: an
// admission refusal, a failed or aborted episode, an INVALID episode (which
// archives nothing), an unfinalized archive, or a failed cleanup.
func runEpisode(args []string, stdout, stderr io.Writer, d deps) int {
	if len(args) < 4 {
		fmt.Fprintf(stderr, "arena-gate: run needs a scenario, a receipt directory, an episode id and an episode seed\n")

		return exitUsage
	}
	id := episodeharness.ID(args[0])
	arity, known := scenarioArity[id]
	if !known {
		fmt.Fprintf(stderr, "arena-gate: unknown scenario %q; one of E1 E2 E3 E4 E5\n", args[0])

		return exitUsage
	}
	receiptDir, episodeID, seedRaw := args[1], args[2], args[3]
	faultIDs := args[4:]
	if len(faultIDs) != arity {
		fmt.Fprintf(stderr, "arena-gate: %s takes exactly %d fault id(s), got %d\n", id, arity, len(faultIDs))

		return exitUsage
	}
	for _, faultID := range faultIDs {
		if !selectable(faultID) {
			fmt.Fprintf(stderr, "arena-gate: %s is not an F1-F6 or provider actuator; unknown actuators are never episode-selectable\n", faultID)

			return exitUsage
		}
	}
	seed, episodeID, code := runIdentity(episodeID, seedRaw, stderr, d)
	if code != exitOK {
		return code
	}

	r, store, build, code := setup(receiptDir, stderr, d)
	if code != exitOK {
		return code
	}
	defer r.Close()

	scenario, err := buildScenario(id, faultIDs, r.Config())
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: scenario %s: %v\n", id, err)

		return exitUsage
	}

	return execute(scenario, label{catalogueID: string(id), healthy: id == episodeharness.E1},
		r, store, build, episodeID, seed, stdout, stderr, d, nil)
}

// runIdentity validates the run's seed and episode ID and that every durable
// root a Gate-B run owns is configured, before anything is touched.
func runIdentity(episodeID, seedRaw string, stderr io.Writer, d deps) (int64, string, int) {
	seed, err := strconv.ParseInt(seedRaw, 10, 64)
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: episode seed must be an integer\n")

		return 0, "", exitUsage
	}
	if !controlstate.ValidEpisodeID(episodeID) {
		fmt.Fprintf(stderr, "arena-gate: episode id must be fresh and opaque\n")

		return 0, "", exitUsage
	}
	journalDir, archiveDir, datasetDir := d.getenv(live.EnvEpisodeJournal), d.getenv(live.EnvEpisodeArchive), d.getenv(EnvDatasetDir)
	if journalDir == "" || archiveDir == "" || datasetDir == "" {
		fmt.Fprintf(stderr, "arena-gate: not_configured: set %s, %s and %s\n", live.EnvEpisodeJournal, live.EnvEpisodeArchive, EnvDatasetDir)

		return 0, "", exitUsage
	}

	return seed, episodeID, exitOK
}

// pilotAdmissionHook is a test seam between the D9 observed-cluster
// admission and the episode registry's store read; nil in production.
var pilotAdmissionHook func()

// execute runs one scenario as one Gate-B episode (factory == nil: the
// registry from receipts) or one FACTORY episode (factory-run: no receipt
// store, the receipt-free FACTORY_EPISODE registry, the environment binding
// checked right after observation), then the production environment, the
// runner, the separate cleanup, and the dataset admission decision over the
// finished run.
func execute(
	scenario episodeharness.Scenario,
	lbl label,
	r *live.Resolver,
	store *qualification.Store,
	build qualification.BuildIdentity,
	episodeID string,
	seed int64,
	stdout, stderr io.Writer,
	d deps,
	factory *factoryAdmission,
) int {
	// The run-level pre-injection gate is a factory-run control: Gate B
	// (`run`), catalogue runs and every Factory-v4 context refuse it before
	// anything touches a cluster, rather than silently running unscreened.
	if factory == nil && gateRequested(d.getenv) {
		fmt.Fprintf(stderr, "arena-gate: refused: %s is a factory-run control (E2 / E4/v11 F02 only); this command has no pre-injection gate\n", EnvFactoryPreInjectionGate)

		return exitUsage
	}
	// V2 FACTORY_AUTO_REMEDIATION: parsed strictly before anything touches
	// a cluster; unset is no controller (today's run).
	remediator, err := remediationController(d.getenv, episodeID)
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: %v\n", err)

		return exitUsage
	}
	// R2 M3: the BRAIN_5S plane control, parsed strictly before anything
	// touches a cluster; unset, empty or off is the 72427b7 run.
	brain5s, err := brainPlane5sRequested(d.getenv)
	if err != nil {
		// factory-run uses the executor-refusal prefix the campaign
		// treats as terminal (ops/factory/v2 campaign.py
		// EXECUTOR_REFUSAL_PREFIX): a bad value stops the campaign rather
		// than costing one seed per episode.
		refused := "refused"
		if factory != nil {
			refused = "factory-run refused"
		}
		fmt.Fprintf(stderr, "arena-gate: %s: %v\n", refused, err)

		return exitUsage
	}
	// odys-live-v1: the live observation lane control, parsed strictly
	// before anything touches a cluster; unset is the run without it.
	liveDir, liveCadence, err := brainLiveRequested(d.getenv)
	if err != nil {
		refused := "refused"
		if factory != nil {
			refused = "factory-run refused"
		}
		fmt.Fprintf(stderr, "arena-gate: %s: %v\n", refused, err)

		return exitUsage
	}
	// A Factory-v4 run is validated and its load profile's capacity checked
	// before anything touches a cluster: an inadmissible healthy profile is
	// refused here, before its workload could ever be driven.
	frun, scenario, lbl, code := prepareFactoryV4(scenario, lbl, r.Config(), d, gateRun{episodeID: episodeID, seed: seed, build: build}, stdout, stderr)
	if code != exitOK {
		return code
	}
	if factory != nil && frun != nil {
		fmt.Fprintf(stderr, "arena-gate: factory-run refused: a Factory-v4 / D9 context needs its historical pilot authority; FACTORY episodes run without it\n")

		return exitUsage
	}
	if brain5s && frun != nil {
		// Like the V2 experiment options (review m-1): a historical
		// Factory-v4 / D9 context keeps its exact pinned archive shape.
		fmt.Fprintf(stderr, "arena-gate: refused: %s=on is not available in a Factory-v4 / D9 context\n", EnvBrainPlane5s)

		return exitUsage
	}
	// V2 WP1 experiment options (sealed by digest; unset: today's scenario).
	// Every Factory-v4 context refuses them (frun != nil, review m-1).
	var optionsSHA256 string
	if scenario, optionsSHA256, err = applyExperimentOptions(scenario, r.Config(), factoryContext(frun), d.getenv); err == nil && optionsSHA256 != "" {
		err = checkExperimentRun(scenario, lbl, d.timeout)
		// Refused before any cluster call: neither the screen nor the
		// declared drain criterion can be read without Prometheus.
		if x := scenario.Experiment; err == nil && (x.PreInjectionScreen != nil || x.DrainPolicy != nil) && d.getenv(EnvPrometheusURL) == "" {
			err = fmt.Errorf("a pre-injection screen / declared drain policy needs %s", EnvPrometheusURL)
		}
	}
	if err == nil && factory != nil {
		// FACTORY: sealed V2 options may add the pre-injection screen,
		// drain policy and phase timing; the world itself is the expected
		// bundle (overrides live in the targets world and are pinned by it).
		err = factoryOptionsProblem(scenario, factory)
	}
	if err != nil {
		fmt.Fprintf(stdout, "factory_v4\tREFUSED\tV2_EXPERIMENT_OPTIONS_REFUSED\n")
		fmt.Fprintf(stderr, "arena-gate: v2 experiment options: %v\n", err)

		return exitUsage
	}
	// The phase policy the options declare (none: the zero value, i.e.
	// DefaultPhasePolicy, exactly as before); the runner refuses any other.
	var phases episodeharness.PhasePolicy
	if p, declared := scenario.ExperimentPhasePolicy(); declared {
		phases = p
	}
	// Likewise the drain criterion (zero: drainprobe.DefaultPolicy).
	drain, _ := scenario.ExperimentDrainPolicy()
	if optionsSHA256 != "" {
		fmt.Fprintf(stdout, "factory_v4\tV2_EXPERIMENT_OPTIONS\tsha256=%s\tscenario_version=%d\n", optionsSHA256, scenario.Version)
		b, _ := scenario.ExperimentBudget()
		p, _ := scenario.ExperimentPhasePolicy()
		fmt.Fprintf(stdout, "factory_v4\tV2_EXPERIMENT_BUDGET\tschema=%s\tphase_policy_sha256=%s\twall_clock_s=%d\tin_run_context_s=%d\tfront_door=%s\n",
			scenario.Experiment.Schema, p.Digest(), int(b.Total/time.Second), int(b.InRunContext/time.Second), scenario.Plan.Traffic.Kind)
	}
	// An explicitly selected remediation catalogue is sealed into the
	// scenario after every other override, so the controller and the plan
	// name the same catalogue (the runner refuses any other pairing).
	if scenario, err = sealRemediationCatalogue(scenario, d.getenv); err != nil {
		fmt.Fprintf(stderr, "arena-gate: %v\n", err)

		return exitUsage
	}
	if frun != nil && frun.canonicalReceipts != nil {
		for id, ref := range frun.canonicalReceipts {
			if _, err := targetedcanary.ReadPinned(production.ArtifactRef{Path: store.Path(id), SHA256: ref.SHA256}); err != nil {
				fmt.Fprintf(stderr, "arena-gate: canary episode receipt store is not its pinned original qualification: %v\n", err)
				return exitUsage
			}
		}
	}

	id := scenario.ID
	journalDir, archiveDir := d.getenv(live.EnvEpisodeJournal), d.getenv(live.EnvEpisodeArchive)
	ctx, cancel := runContext(context.Background(), d, d.timeout)
	defer cancel()

	env, err := r.ObserveEnvironment(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: %v\n", err)

		return exitFailed
	}
	if factory != nil && env != factory.environment {
		fmt.Fprintf(stderr, "arena-gate: factory-run refused: observed environment %s/%s, expected %s/%s; nothing was deployed\n",
			env.KubeContext, env.ClusterUID, factory.environment.KubeContext, factory.environment.ClusterUID)

		return exitUsage
	}
	// D9 pilot fault slot: admit its slot Gate-A receipt against the
	// observed cluster before anything is deployed (no-op otherwise).
	if frun != nil && frun.pilotGateA != nil {
		if code := admitPilotGateAObserved(frun, env, build, store.Path(frun.pilotGateA.ActuatorID()), stdout, stderr); code != exitOK {
			return code
		}
		// C14-COMPOUND: member B's own receipt, same observed cluster.
		if frun.pilotGateAB != nil {
			if code := admitPilotGateABObserved(frun, env, build, store.Path(frun.pilotGateAB.ActuatorID()), stdout, stderr); code != exitOK {
				return code
			}
		}
		if pilotAdmissionHook != nil {
			pilotAdmissionHook()
		}
	}
	// A D9 pilot fault slot's registry reads the admitted receipt bytes
	// (pinned), never a second copy from disk (A7-P3-F2).
	var registry *fault.Registry
	if factory != nil {
		// FACTORY: no receipt is read; GateFactoryEpisode admits only the
		// F1-F6 actuators factory-run already checked directly.
		if registry, err = qualification.NewFactoryEpisodeRegistry(actuator.Env{Resolver: r, Now: time.Now}, factory.optIns...); err != nil {
			fmt.Fprintf(stderr, "arena-gate: %v\n", err)

			return exitFailed
		}
	} else {
		regStore, err := pilotRegistryStore(frun, store)
		if err != nil {
			fmt.Fprintf(stderr, "arena-gate: %v\n", err)

			return exitFailed
		}
		reg, loaded, err := qualification.NewEpisodeRegistry(regStore, qualification.Binding{Build: build, Environment: env},
			actuator.Env{Resolver: r, Now: time.Now})
		if err != nil {
			fmt.Fprintf(stderr, "arena-gate: %v\n", err)

			return exitFailed
		}
		for _, rj := range loaded.Rejected {
			fmt.Fprintf(stdout, "rejected\t%s\t%v\n", rj.File, rj.Reason)
		}
		registry = reg
	}

	journal, err := controlstate.NewFSStore(journalDir, nil)
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: control-state journal: %v\n", err)

		return exitFailed
	}
	archive, err := episodestore.NewLocalStore(archiveDir, nil)
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: episode archive: %v\n", err)

		return exitFailed
	}

	cfg := r.Config()
	if cfg.Episode == nil {
		fmt.Fprintf(stderr, "arena-gate: %v\n", live.ErrNoEpisodeConfig)

		return exitUsage
	}
	// An optioned V2 episode drives the world's own load profile, exactly
	// as a Factory-v4 episode does (v2FrontDoor made it the plan).
	spec, err := episodeSpec(cfg.Episode.World, scenario, episodeID, frun != nil || optionsSHA256 != "")
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: %v\n", err)

		return exitFailed
	}
	queues := &boundQueues{}
	bind := worldBinder(r)
	environment, err := liveenv.NewProduction(spec, r, episodeharness.WallClock{}, func(namespace string, world episodeharness.World) error {
		queues.record(world)

		return bind(namespace, world)
	})
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: live environment: %v\n", err)

		return exitFailed
	}
	if frun != nil {
		// Factory-v4 DQ evidence: the world workloads' CPU/memory across
		// the observation window, evaluator-only.
		environment.EnableResourceSampling()
	}
	// odys-live-v1: the ODYS recovery handoff, parsed strictly before
	// anything touches a cluster; unset is the run without it.
	handoff, err := brainHandoff(d.getenv, episodeID, remediator)
	if err != nil {
		refused := "refused"
		if factory != nil {
			refused = "factory-run refused"
		}
		fmt.Fprintf(stderr, "arena-gate: %s: %v\n", refused, err)

		return exitUsage
	}
	var audit remediation.InterventionAudit
	if err == nil {
		hroot := ""
		if handoff != nil {
			hroot = d.getenv(EnvBrainHandoffDir)
		}
		audit, err = interventionAudit(d.getenv, episodeID, hroot, liveDir)
	}
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: refused: %v\n", err)

		return exitUsage
	}
	if handoff != nil {
		fmt.Fprintf(stdout, "brain_handoff\tENABLED\t%s\n", EnvBrainHandoffDir)
	}
	// R2 M3: only ARENA_BRAIN_PLANE_5S=on enables the Brain plane (and
	// prints its one line); otherwise nothing here runs.
	applyBrainPlane5s(brain5s, environment, stdout)

	live, err := newLiveDirSink(liveDir, episodeID, stdout)
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: live lane: %v\n", err)

		return exitFailed
	}
	live.Cadence = liveCadence

	attemptStart := time.Now()

	result, runErr := episodeharness.Runner{
		Live:     live,
		Registry: registry,
		Journal:  journal,
		Store:    archive,
		Env:      environment,
		Clock:    episodeharness.WallClock{},
		Drain:    drainCheck(d.getenv(EnvPrometheusURL), episodeID, stdout, queues.any, drain),
		Phases:   phases,
		Screen:   screenProbe(d.getenv(EnvPrometheusURL), episodeID, stdout),
		// nil unless factory-run admitted the run-level pre-injection gate.
		PreInjectionGate: factoryGate(factory),
		// nil unless the episode stage carried remediation.EnvMode.
		Remediation: remediator,
		// nil unless ARENA_BRAIN_HANDOFF_DIR (with the controller on).
		Handoff: handoff,
		// required with the handoff (ARENA_FACTORY_INTERVENTION_AUDIT_DIR).
		Audit: audit,
	}.Run(ctx, scenario, episodeharness.RunInput{EpisodeID: episodeID, EpisodeSeed: seed})
	notes := operatorNotes(result, environment.TraceCaptures())
	for _, n := range notes {
		fmt.Fprintln(stdout, n)
	}

	attemptEnd := time.Now()

	if s := result.Screen; s != nil {
		fmt.Fprintf(stdout, "factory_v4\t%s\tbaseline_median_internal_rps=%.3f\tamplification=%g\tstress=%g\tprojected_rps=%.3f\tceiling_rps=%g\n",
			s.Verdict, s.BaselineMedianB, s.Amplification, s.Stress, s.ProjectedRPS, s.CeilingRPS)
	}
	report(stdout, id, result)
	reportResolutions(stdout, r.Resolutions())

	exit := exitOK
	if runErr != nil {
		fmt.Fprintf(stderr, "arena-gate: episode %s: %v\n", id, runErr)
		exit = exitFailed
	} else if !result.Finalized() {
		// An INVALID episode is a legitimate terminal outcome with no
		// archive; for Gate B it is still an incomplete execution.
		fmt.Fprintf(stderr, "arena-gate: episode %s produced no finalized archive (state %s)\n", id, result.State)
		exit = exitFailed
	}

	// Cleanup runs on a context detached from the run's: an interrupted or
	// timed-out run is exactly when the world, its traffic and any landed
	// mutation must still be removed (DB5-005).
	cleanupCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancelCleanup()
	cleanupState, cleanupCode := cleanup(cleanupCtx, archive, result, environment, stdout, stderr)
	if cleanupCode != exitOK {
		exit = cleanupCode
	}

	// Dataset admission runs last, over the finished run: every run gets a
	// TRAINABLE / NOT_TRAINABLE manifest, and a failure to decide or record
	// one fails the run, so no episode can reach the corpus undecided.
	manifestPath, code := admitRecorded(admission{
		factory: factory != nil, label: lbl, scenario: scenario, result: result, runErr: runErr, archive: archive,
		cleanupState: cleanupState, build: build, cfg: cfg, cluster: env.ClusterUID, notes: notes,
		seed: seed, configSHA256: configDigest(d.getenv),
		episodeID: episodeID, attemptStart: attemptStart, attemptEnd: attemptEnd, phases: phases,
		gate: gateManifest(factory, result.Screen),
	}, d.getenv(EnvDatasetDir), stdout, stderr)
	if code != exitOK {
		exit = code
	}

	// Factory-v4 DQ evaluation runs strictly after scientific admission,
	// over the manifest admission wrote: it reads the verdict and never
	// writes it. No manifest, no sidecar.
	if frun != nil {
		if code != exitOK {
			fmt.Fprintf(stdout, "factory_v4\tNO_SIDECAR\tNO_SCIENTIFIC_MANIFEST\n")
			exit = exitFailed
		} else {
			var brainView []byte
			if result.Finalized() {
				if raw, _, err := episodeharness.ArchivedViews(archive, scenario, result); err == nil {
					brainView = raw
				}
			}
			if code := finalizeFactoryV4(frun, factoryEpisode{
				episodeID: episodeID, manifestPath: manifestPath, env: environment, brainView: brainView,
				scenario: scenario, result: result,
			}, stdout, stderr); code != exitOK {
				exit = code
			}
		}
	}

	return exit
}

// episodeSpec is the deploy spec of the episode's world.
//
// A Factory-v4 episode drives its world's own requested load profile
// exactly, steady or burst-shaped, at exact thousandths of a request per
// second: its plan rate is fractional by design (D7-FV4-008), and the live
// environment checks the plan against the world's load profile instead.
//
// Any other episode deploys its world for this scenario's traffic plan: a
// steady arrival process at the plan's whole-number rate, which the world's
// own async capacity then clamps (DB5-003, DB5-009).
func episodeSpec(world live.EpisodeWorld, scenario episodeharness.Scenario, episodeID string, factoryV4 bool) (liveworld.EpisodeSpec, error) {
	if factoryV4 {
		return world.LoadProfileSpec(episodeID), nil
	}
	plannedRPS := int(scenario.Plan.Traffic.BaseRPS)
	if float64(plannedRPS) != scenario.Plan.Traffic.BaseRPS || plannedRPS < 1 {
		return liveworld.EpisodeSpec{}, fmt.Errorf("scenario %s traffic rate %g is not a whole number of requests per second",
			scenario.ID, scenario.Plan.Traffic.BaseRPS)
	}

	return world.Spec(episodeID, plannedRPS), nil
}

// cleanupTimeout bounds the detached cleanup: long enough to destroy a
// namespace and verify it is gone, short enough that an operator who
// interrupted a run is not held indefinitely.
const cleanupTimeout = 5 * time.Minute

// cleanup runs the RunEnvelope for a sealed episode, or destroys the world
// directly when nothing was sealed. A cleanup failure never changes the
// episode's validity or its archive: it is recorded as FAILED_CLEANUP on the
// envelope and reported here.
//
// It returns the cleanup state for the dataset manifest: the envelope's
// final state, DESTROYED_NO_ENVELOPE, or DESTROY_FAILED_NO_ENVELOPE.
func cleanup(
	ctx context.Context,
	archive *episodestore.LocalStore,
	result episodeharness.Result,
	environment *liveenv.Environment,
	stdout, stderr io.Writer,
) (string, int) {
	if result.Sealed.ID() == "" {
		// No sealed episode, so by CP1 there is no RunEnvelope to record.
		// The world is still destroyed, and a failure to destroy it is
		// reported rather than swallowed.
		if err := environment.Destroy(ctx); err != nil {
			fmt.Fprintf(stderr, "arena-gate: destroy (no run envelope, episode was not sealed): %v\n", err)

			return cleanupDestroyFailedNoEnvelope, exitFailed
		}
		fmt.Fprintf(stdout, "cleanup: DESTROYED (no run envelope)\n")

		return cleanupDestroyedNoEnvelope, exitOK
	}

	record, err := episodeharness.Cleanup(ctx, archive, result.Sealed, environment.Destroy)
	fmt.Fprintf(stdout, "cleanup: %s\n", record.State)
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: cleanup: %v\n", err)

		return string(record.State), exitFailed
	}

	return string(record.State), exitOK
}

// Cleanup states of an episode that was never sealed (no RunEnvelope).
const (
	cleanupDestroyedNoEnvelope     = "DESTROYED_NO_ENVELOPE"
	cleanupDestroyFailedNoEnvelope = "DESTROY_FAILED_NO_ENVELOPE"
)

// worldBinder late-binds the resolver's episode-scoped targets to the world
// the run just materialized: its namespace and, for observing a service's
// in-world callers, the private call slot mapping. Both are evaluator
// material; neither reaches the BrainView.
func worldBinder(r *live.Resolver) func(string, episodeharness.World) error {
	return func(namespace string, world episodeharness.World) error {
		calls := make(map[string]map[string]string, len(world.Slots))
		datastores := make(map[string]map[string]string, len(world.Slots))
		for service, truth := range world.Slots {
			calls[service] = copyStrings(truth.Calls)
			datastores[service] = copyStrings(truth.Datastores)
		}
		reachable := make(map[string]bool, len(world.ContentionReachable))
		for ds, ok := range world.ContentionReachable {
			reachable[ds] = ok
		}

		return r.BindEpisode(live.BoundWorld{
			Namespace: namespace, Calls: calls, Datastores: datastores,
			ContentionReachable: reachable,
			DatastoreAddresses:  copyStrings(world.DatastoreAddresses),
		})
	}
}

func copyStrings(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}

	return out
}

// reportResolutions prints every late binding so the operator can audit
// which pod each episode fault was pointed at. It is operator output only.
func reportResolutions(stdout io.Writer, resolutions []live.Resolution) {
	for _, res := range resolutions {
		fmt.Fprintf(stdout, "resolved\t%s\t%s\t%s/%s\t%s\t%s\tcandidates=%d\tdatastore=%s\n",
			res.Key, res.Ref, res.Namespace, res.Service, res.Pod, res.PodUID, res.Candidates, res.Datastore)
	}
}

func report(stdout io.Writer, id episodeharness.ID, result episodeharness.Result) {
	fmt.Fprintf(stdout, "scenario: %s\n", id)
	fmt.Fprintf(stdout, "scenario_digest: %s\n", result.ScenarioDigest)
	fmt.Fprintf(stdout, "episode: %s\n", result.EpisodeID)
	fmt.Fprintf(stdout, "state: %s\n", result.State)
	if t := result.Traffic; t.PlannedRPS == 0 && t.PlannedMilliRPS > 0 {
		// A fractional load-profile episode's rates are exact thousandths
		// of a request per second.
		fmt.Fprintf(stdout, "traffic\tplanned_milli=%d\teffective_milli=%d\tprofile=%s\tobserved_baseline=%.3f\t%s\n",
			t.PlannedMilliRPS, t.EffectiveMilliRPS, t.Profile, t.ObservedBaselineRPS, t.Reason)
	}
	if t := result.Traffic; t.PlannedRPS > 0 {
		// planned / effective / observed are three different numbers and are
		// never collapsed into one (DB5-009).
		fmt.Fprintf(stdout, "traffic\tplanned=%d\teffective=%d\tprofile=%s\tobserved_baseline=%.2f\tworld=%d/%s\tlimited_by=%s\t%s\n",
			t.PlannedRPS, t.EffectiveRPS, t.Profile, t.ObservedBaselineRPS,
			t.WorldRequestedRPS, t.WorldProfile, t.LimitingQueue, t.Reason)
	}
	if result.Verdict.Validity != "" {
		fmt.Fprintf(stdout, "validity: %s\n", result.Verdict.Validity)
	}
	for _, key := range result.ForeignJournalRecords {
		// Another episode's unfinished record in the shared journal. This
		// run never touches it (DB5-006); it is reported so the operator
		// can reconcile it deliberately.
		fmt.Fprintf(stdout, "foreign_journal_record\t%s\n", key)
	}
	for _, f := range result.Faults {
		fmt.Fprintf(stdout, "fault\t%s\t%s\t%s\t%s\t%s\n",
			f.FaultID, f.RecoveryMode, f.Outcome.Actuation, f.Outcome.Effect, f.Outcome.Recovery)
		if f.ActuationError != "" {
			// EP-ERR-LOST-1: the provider's refusal, on its own line so the
			// "fault\t" contract above is unchanged.
			fmt.Fprintf(stdout, "fault_error\t%s\t%s\n", f.FaultID, oneLine(f.ActuationError))
		}
	}
	if result.Finalized() {
		fmt.Fprintf(stdout, "archive_sha256: %s\n", result.Archive.ArchiveSHA256)
	}
}

// oneLine flattens an error text onto one tab-free line of the run output.
func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
