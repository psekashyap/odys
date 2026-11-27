package liveenv

import (
	"fmt"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// liveSession adapts *liveworld.EpisodeSession to the narrow session seam.
// It exists only because the seam names the trace document by alias; every
// method forwards unchanged.
type liveSession struct{ *liveworld.EpisodeSession }

var _ session = liveSession{}

// NewProduction builds the live environment for one episode from the single
// production dependency set: the same kubectl runners, deploy executor,
// readiness budget, qualification verifiers, Prometheus client, log
// collector and destroy backend arena-ctl uses.
//
// It opens no client of its own, so there is exactly one stack per
// capability in the process.
//
// bind late-binds the resolver's episode-scoped targets to the world once it
// is materialized; it is required, because a production episode's fault
// targets do not exist before its world does.
func NewProduction(
	spec liveworld.EpisodeSpec,
	resolver provider.Resolver,
	clock episodeharness.Clock,
	bind func(namespace string, world episodeharness.World) error,
) (*Environment, error) {
	if bind == nil {
		return nil, fmt.Errorf("%w: a world binder is required", ErrEnvironment)
	}
	s, err := liveworld.NewEpisodeSession(liveworld.ProductionDependencies(), spec)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrEnvironment, err)
	}

	// R2 M3: no Brain-plane field is set, so the BRAIN_5S plane is OFF (the
	// 72427b7 capture) unless the caller then calls EnableBrainPlane5s.
	return New(Options{Session: liveSession{s}, Resolver: resolver, Clock: clock, BindWorld: bind})
}
