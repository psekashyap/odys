package liveenv

// DUAL-CADENCE CANDIDATE: the environment says why it has no Brain plane
// for a window (BrainPlane5sStatus), and says nothing when the Brain plane
// is disabled.

import (
	"context"
	"testing"

	"github.com/psekashyap/odys/arena/internal/brainview"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

func TestDCEnvironmentBrainPlaneStatus(t *testing.T) {
	collect := func(s session, fake *fakeSession, opts Options) *Environment {
		env := dcEnv(t, s, fake, opts)
		if _, err := env.Collect(context.Background(), window()); err != nil {
			t.Fatal(err)
		}
		return env
	}

	fake := healthySession()
	env := collect(&dcDualSession{fakeSession: fake, brain: dcBrain()}, fake, Options{BrainMetricStep: BrainMetricStep})
	if s := env.BrainPlane5sStatus(window()); s != "" {
		t.Fatalf("read plane: status %q", s)
	}
	other := window()
	other.End = other.End.Add(1)
	if s := env.BrainPlane5sStatus(other); s != brainview.Plane5sNotRead {
		t.Fatalf("another window: status %q", s)
	}

	fake = healthySession()
	if s := collect(&dcDualSession{fakeSession: fake, brain: dcBrain()}, fake, Options{BrainMetricStep: -1}).BrainPlane5sStatus(window()); s != "" {
		t.Fatalf("disabled Brain plane: status %q (must record nothing)", s)
	}

	fake = healthySession()
	legacy := collect(fake, fake, Options{BrainMetricStep: BrainMetricStep})
	if _, _, ok := legacy.BrainPlane5s(window()); ok || legacy.BrainPlane5sStatus(window()) != brainview.Plane5sNotRead {
		t.Fatalf("a session without the dual-cadence read: status %q", legacy.BrainPlane5sStatus(window()))
	}

	fake = healthySession()
	if s := collect(&dcDualSession{fakeSession: fake}, fake, Options{BrainMetricStep: BrainMetricStep}).BrainPlane5sStatus(window()); s != brainview.Plane5sNotRead {
		t.Fatalf("a dual session that returned no plane: status %q", s)
	}

	for _, want := range []brainview.Plane5sStatus{brainview.Plane5sReadFailed, brainview.Plane5sThinMismatch, brainview.Plane5sNotRead} {
		fake = healthySession()
		e := collect(&dcDualSession{fakeSession: fake, brain: &liveworld.EpisodeBrainMetrics{Status: want}}, fake, Options{BrainMetricStep: BrainMetricStep})
		if _, _, ok := e.BrainPlane5s(window()); ok {
			t.Fatalf("%s: a Brain plane was handed out", want)
		}
		if s := e.BrainPlane5sStatus(window()); s != want {
			t.Fatalf("finalizer status %q became %q", want, s)
		}
	}

	// Before the observation window was read there is no plane yet.
	fake = healthySession()
	fresh := dcEnv(t, &dcDualSession{fakeSession: fake, brain: dcBrain()}, fake, Options{BrainMetricStep: BrainMetricStep})
	if s := fresh.BrainPlane5sStatus(window()); s != brainview.Plane5sNotRead {
		t.Fatalf("unread window: status %q", s)
	}
}
