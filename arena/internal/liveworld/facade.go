package liveworld

import (
	"context"
	"io"
)

// Run is the arena-ctl command dispatcher. cmd/arena-ctl calls exactly this
// with os.Args[1:] and ProductionDependencies(); it is the unchanged original
// run, exported so the command keeps no orchestration of its own.
func Run(ctx context.Context, args []string, dependencies Dependencies, stdout, stderr io.Writer) int {
	return run(ctx, args, dependencies, stdout, stderr)
}

// ProductionDependencies assembles the one production dependency set: the
// exec kubectl runners bound to ARENA_KUBECTL_CONTEXT, the phased deploy
// executor with Kind runtime-image preparation and build-provenance
// verification, the destroy backend, the async and traffic qualification
// verifiers, the Prometheus range client, the kubectl episode log collector,
// the port-forward service URL resolver and the 4-minute readiness budget.
//
// arena-ctl and the Gate-B live Environment both take their dependencies
// from here, so there is exactly one client/auth stack per capability.
func ProductionDependencies() Dependencies { return productionDependencies() }
