// Command arena-gate is the operator entry point for the manual gates.
//
//	arena-gate qualify   <actuator-id> <receipt-dir>
//	arena-gate qualified <receipt-dir>
//	arena-gate run       <E1|E2|E3|E4|E5> <receipt-dir> <episode-id> <episode-seed> [fault-id ...]
//	arena-gate factory-run <E1|E2|E3|E4|E5> <episode-id> <episode-seed> [fault-id ...]
//	arena-gate scenario  <catalogue-id> <receipt-dir> <episode-id> <episode-seed>
//	arena-gate corpus    <dataset-dir>
//
// A provider actuator (Kafka, RabbitMQ, MinIO) is qualified by the same
// qualify command, but only through the provider-qualification gate and only
// with the operator's explicit opt-in ARENA_PROVIDER_QUALIFY_OPERATOR; its
// receipt then promotes it to QUALIFIED exactly like F1-F6.
//
// scenario runs one scenario-catalogue entry (episodeharness.Catalogue): the
// entry fixes the reference shape, the actuator, the traffic tier and the
// signals the class must produce; the operator configuration supplies only
// the real target. Every run and scenario ends with dataset admission: a
// TRAINABLE / NOT_TRAINABLE manifest in ARENA_DATASET_DIR. corpus lists the
// training corpus, which is exactly the TRAINABLE manifests whose referenced
// evidence bundle verifies against ARENA_EPISODE_ARCHIVE_DIR.
//
// qualify is Gate A for one exact F1-F6 actuator ID: it runs the exact-ID
// qualification harness against the configured provisional environment
// (live.RecordQualification: ARENA_QUALIFY_TARGETS, ARENA_QUALIFY_KUBE_CONTEXT)
// and writes the receipt <receipt-dir>/<actuator-id>.json only if every step
// passed. A failed or unverifiable run writes nothing. There is no way to
// write, edit or claim a receipt from the command line.
//
// run is Gate B for one explicit scenario. It loads the receipts, builds the
// QUALIFIED-only production registry, creates the real production
// Environment over the live-world control plane, executes exactly the one
// requested scenario with a fresh caller-supplied opaque episode ID,
// finalizes the archive and then runs the separate RunEnvelope cleanup.
// There is no "run all": one command, one scenario, one unambiguous failure.
//
// qualified builds the normal episode registry exactly as a Gate B run would
// (qualification.NewEpisodeRegistry) for this binary and the configured
// cluster, and prints each actuator's resulting qualification state and every
// rejected artifact. Gate A and Gate B must use the same arena-gate binary:
// receipts are bound to its executable SHA-256.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

const (
	exitOK     = 0
	exitFailed = 1
	exitUsage  = 2
)

const usage = "usage: arena-gate qualify <actuator-id> <receipt-dir>\n" +
	"       arena-gate qualified <receipt-dir>\n" +
	"       arena-gate run <E1|E2|E3|E4|E5> <receipt-dir> <episode-id> <episode-seed> [fault-id ...]\n" +
	"       arena-gate factory-run <E1|E2|E3|E4|E5> <episode-id> <episode-seed> [fault-id ...]\n" +
	"       arena-gate scenario <catalogue-id> <receipt-dir> <episode-id> <episode-seed>\n" +
	"       arena-gate corpus <dataset-dir>"

// deps are the process-level inputs; tests substitute them.
type deps struct {
	getenv   func(string) string
	build    func() (qualification.BuildIdentity, error)
	resolver func(getenv func(string) string) (*live.Resolver, error)
	timeout  time.Duration
	// signals installs the operator interrupt handler. Tests substitute it;
	// production installs the real one.
	signals func(context.Context) (context.Context, func())
}

// interruptible cancels the returned context on the first SIGINT or SIGTERM
// and then restores the default handler, so a second signal kills the
// process outright.
//
// Without it a signalled run simply died: the audit found a Gate-A F6
// SIGTERM leaving a bad image on the workload indefinitely, and a Gate-B
// SIGTERM leaving a whole world, its traffic and an ACTIVE journal record
// behind. Cancellation is what makes every stage unwind through its own
// cleanup path, each of which runs on a context detached from this one
// (DB5-005).
func interruptible(parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-ch:
			// The next signal gets the default action: an operator who
			// insists is never trapped by cleanup.
			signal.Stop(ch)
			cancel()
		case <-ctx.Done():
			signal.Stop(ch)
		}
	}()

	return ctx, func() {
		signal.Stop(ch)
		cancel()
	}
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, deps{
		getenv: os.Getenv, build: qualification.CurrentBuild, resolver: live.NewResolverFromEnv,
		timeout: 45 * time.Minute, signals: interruptible,
	}))
}

func run(args []string, stdout, stderr io.Writer, d deps) int {
	switch {
	case len(args) == 3 && args[0] == "qualify":
		return qualify(args[1], args[2], stdout, stderr, d)
	case len(args) == 2 && args[0] == "qualified":
		return qualified(args[1], stdout, stderr, d)
	// run takes a scenario, a receipt directory, a fresh episode id and an
	// episode seed, then zero or more fault ids.
	case len(args) >= 5 && args[0] == "run":
		return runEpisode(args[1:], stdout, stderr, d)
	// factory-run takes a scenario, a fresh episode id and an episode seed,
	// then zero or more fault ids; it has no receipt directory.
	case len(args) >= 4 && args[0] == "factory-run":
		return runFactoryEpisode(args[1:], stdout, stderr, d)
	case len(args) == 5 && args[0] == "scenario":
		return runScenario(args[1:], stdout, stderr, d)
	case len(args) == 2 && args[0] == "corpus":
		return corpus(args[1], d.getenv(live.EnvEpisodeArchive), stdout, stderr)
	default:
		fmt.Fprintf(stderr, "arena-gate: bad_arguments\n%s\n", usage)

		return exitUsage
	}
}

// runContext is the context every gate runs under: bounded by the run
// timeout and cancelled by an operator interrupt.
func runContext(parent context.Context, d deps, timeout time.Duration) (context.Context, func()) {
	ctx, cancelTimeout := context.WithTimeout(parent, timeout)
	if d.signals == nil {
		return ctx, cancelTimeout
	}
	ctx, stop := d.signals(ctx)

	return ctx, func() {
		stop()
		cancelTimeout()
	}
}

func provisional(id string) bool {
	_, ok := actuator.DefinitionSHA256(id)

	return ok
}

func setup(dir string, stderr io.Writer, d deps) (*live.Resolver, *qualification.Store, qualification.BuildIdentity, int) {
	build, err := d.build()
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: build identity unavailable: %v\n", err)

		return nil, nil, build, exitFailed
	}
	r, err := d.resolver(d.getenv)
	if errors.Is(err, live.ErrNotConfigured) {
		fmt.Fprintf(stderr, "arena-gate: not_configured: set %s and %s\n", live.EnvTargets, live.EnvKubeContext)

		return nil, nil, build, exitUsage
	}
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: live configuration: %v\n", err)

		return nil, nil, build, exitFailed
	}
	store, err := qualification.OpenStore(dir, nil)
	if err != nil {
		_ = r.Close()
		fmt.Fprintf(stderr, "arena-gate: receipt directory: %v\n", err)

		return nil, nil, build, exitFailed
	}

	return r, store, build, exitOK
}

func qualify(id, dir string, stdout, stderr io.Writer, d deps) int {
	// A provider actuator (Kafka, RabbitMQ, MinIO) is qualified only through
	// the provider-qualification gate, and only with the operator's explicit
	// opt-in for that exact ID; without it nothing is touched.
	var optIn *fault.OperatorOptIn
	switch {
	case provisional(id):
	case actuator.IsProviderActuator(id):
		operator := d.getenv(EnvProviderOperator)
		o, err := fault.NewOperatorOptIn(operator, id)
		if operator == "" || err != nil {
			fmt.Fprintf(stderr, "arena-gate: %s is IMPLEMENTED_UNVERIFIED; provider qualification needs the operator opt-in %s\n", id, EnvProviderOperator)

			return exitUsage
		}
		optIn = &o
	default:
		fmt.Fprintf(stderr, "arena-gate: %s is not an F1-F6 or provider actuator; unknown actuators are never qualified by receipt\n", id)

		return exitUsage
	}
	r, store, build, code := setup(dir, stderr, d)
	if code != exitOK {
		return code
	}
	defer r.Close()

	ctx, cancel := runContext(context.Background(), d, d.timeout)
	defer cancel()
	var (
		rep actuator.QualificationReport
		err error
	)
	if optIn != nil {
		fmt.Fprintf(stdout, "provider_qualification_opt_in: %s\n", optIn.Operator())
		rep, err = live.RecordProviderQualification(ctx, id, *optIn, r, store, build)
	} else {
		rep, err = live.RecordQualification(ctx, id, r, store, build)
	}
	for _, s := range rep.Steps {
		fmt.Fprintf(stdout, "%s: %s\n", s.Name, s.Status)
	}
	for _, dg := range rep.Diagnostics {
		fmt.Fprintf(stdout, "diagnostic: %s\n", dg)
	}
	if err != nil {
		fmt.Fprintf(stdout, "result: NOT_QUALIFIED\n")
		fmt.Fprintf(stderr, "arena-gate: %s: %v\n", id, err)

		return exitFailed
	}
	fmt.Fprintf(stdout, "result: QUALIFIED\nreceipt: %s\n", store.Path(id))

	return exitOK
}

func qualified(dir string, stdout, stderr io.Writer, d deps) int {
	r, store, build, code := setup(dir, stderr, d)
	if code != exitOK {
		return code
	}
	defer r.Close()

	ctx, cancel := runContext(context.Background(), d, time.Minute)
	defer cancel()
	env, err := r.ObserveEnvironment(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: %v\n", err)

		return exitFailed
	}
	reg, loaded, err := qualification.NewEpisodeRegistry(store, qualification.Binding{Build: build, Environment: env},
		actuator.Env{Resolver: r, Now: time.Now})
	if err != nil {
		fmt.Fprintf(stderr, "arena-gate: %v\n", err)

		return exitFailed
	}
	regs := append(actuator.Registrations(), actuator.UnverifiedRegistrations()...)
	for _, reg1 := range regs {
		desc, err := reg.Descriptor(reg1.Definition.ID)
		if err != nil {
			fmt.Fprintf(stderr, "arena-gate: %v\n", err)

			return exitFailed
		}
		fmt.Fprintf(stdout, "%s\t%s\n", desc.ID, desc.Qualification)
	}
	for _, rj := range loaded.Rejected {
		fmt.Fprintf(stdout, "rejected\t%s\t%v\n", rj.File, rj.Reason)
	}

	return exitOK
}
