package main

// R2 M3: the explicit operator control of the DUAL-CADENCE BRAIN_5S plane.
//
// The Brain plane is OFF by default: unset, empty or "off" is exactly the
// 72427b7 behaviour (no Brain-step read, no Brain-plane archive member, no
// brainview_5s_* dataset field and no new stdout line, so experiment.log is
// unchanged too). Only "on" enables it. Any other value refuses the run
// before anything touches a cluster.
//
// It is an environment variable because that is the existing pass-through
// from the Factory control plane to this binary: the guarded runner execs
// the experiment with dict(os.environ, **experiment_env) and the startup
// barrier execs arena-gate with dict(os.environ), so a variable exported in
// the shell that runs `odys factory campaign` reaches every episode of the
// campaign. The control plane's own experiment_env never names it.

import (
	"fmt"
	"io"
)

// EnvBrainPlane5s enables the BRAIN_5S Brain plane ("on"); unset, empty or
// "off" is OFF.
const EnvBrainPlane5s = "ARENA_BRAIN_PLANE_5S"

// brainPlane5sRequested parses EnvBrainPlane5s strictly.
func brainPlane5sRequested(getenv func(string) string) (bool, error) {
	switch v := getenv(EnvBrainPlane5s); v {
	case "", "off":
		return false, nil
	case "on":
		return true, nil
	default:
		return false, fmt.Errorf("%s=%q is not a Brain-plane setting: use on or off (unset is off)", EnvBrainPlane5s, v)
	}
}

// brainPlane5sEnvironment is the narrow seam of *liveenv.Environment the
// control needs.
type brainPlane5sEnvironment interface {
	EnableBrainPlane5s()
	BrainPlane5sEnabled() bool
}

// applyBrainPlane5s enables the Brain plane on the episode's environment
// when it was requested, and records that in the run's stdout (the sealed
// experiment.log). Not requested, it does nothing and prints nothing.
func applyBrainPlane5s(requested bool, env brainPlane5sEnvironment, stdout io.Writer) {
	if !requested {
		return
	}
	env.EnableBrainPlane5s()
	fmt.Fprintf(stdout, "brain_plane_5s\tENABLED\t%s=on\tenabled=%v\n", EnvBrainPlane5s, env.BrainPlane5sEnabled())
}
