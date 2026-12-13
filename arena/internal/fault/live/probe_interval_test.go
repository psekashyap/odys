package live

import (
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// The Gate-A probe load model (worldgen.EvaluateGateAProbeAmplification)
// assumes this package's sequential prober interval. A change here must
// change the model, the recorded Gate-A probe bounds and the v5 driver's 4 rps ceiling.
func TestDEF028ProbeIntervalPinnedToProbeModel(t *testing.T) {
	if probeInterval != time.Duration(worldgen.GateAProbeIntervalMs)*time.Millisecond {
		t.Fatalf("probeInterval %s != worldgen.GateAProbeIntervalMs %d ms", probeInterval, worldgen.GateAProbeIntervalMs)
	}
	if got := worldgen.ProbeRPSAt(0); got != 4 {
		t.Fatalf("max probe rate %v, want 4", got)
	}
}
