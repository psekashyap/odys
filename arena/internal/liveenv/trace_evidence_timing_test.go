package liveenv

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/tracesink"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// D6-TR-01: the trace sink is sized in worldgen for the readback this
// package performs. The evidence timing it is sized for must be exactly the
// harness's: the longest window read back (the observation window; the
// baseline window is the shorter warm window), the settle collection waits
// out and the bounded horizon wait after it. A harness change that
// lengthens any of them without resizing the sink fails here instead of
// evicting the window's start before readback.
func TestD6TR01SinkEvidenceTimingIsTheHarnessReadback(t *testing.T) {
	if worldgen.TraceEvidenceWindow != episodeharness.ObservationWindow {
		t.Errorf("sink evidence window %s, observation window %s", worldgen.TraceEvidenceWindow, episodeharness.ObservationWindow)
	}
	if DefaultWarm > worldgen.TraceEvidenceWindow {
		t.Errorf("baseline window %s is longer than the sized evidence window %s", DefaultWarm, worldgen.TraceEvidenceWindow)
	}
	if worldgen.TraceEvidenceSettle != DefaultTraceSettle || DefaultTraceSettle != tracesink.DefaultHorizonSettle {
		t.Errorf("sink evidence settle %s, collection settle %s", worldgen.TraceEvidenceSettle, DefaultTraceSettle)
	}
	if worldgen.TraceEvidenceHorizonWait != DefaultTraceHorizonTimeout {
		t.Errorf("sink evidence horizon wait %s, collection horizon timeout %s", worldgen.TraceEvidenceHorizonWait, DefaultTraceHorizonTimeout)
	}
	if worldgen.TraceEvidenceReadbackBudget <= 0 {
		t.Error("no readback budget is reserved")
	}
}
