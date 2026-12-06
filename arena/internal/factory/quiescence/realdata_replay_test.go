package quiescence

import (
	"bytes"
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"
)

// TestRealDataReplay re-evaluates one real sealed E2 stage (C12). With
// Q01_REPLAY_WANT it is the v1 non-retroactivity proof: the verdict must be
// byte-identical to the sealed one. Without it the verdict is only
// reported (e.g. the stage under a v2 record, for the impact assessment;
// such a verdict is analysis, never the episode's verdict). Inputs:
// Q01_REPLAY_STAGE, _TOLERANCES, _TOLERANCES_SHA256, _GATE_A_END (RFC
// 3339), _EPISODE, _SEED, _ACTUATOR, _TARGET, _SLOT, _QUEUES (true/false),
// _CAMPAIGN, _CLUSTER. Skipped otherwise.
func TestRealDataReplay(t *testing.T) {
	env := func(k string) string { return os.Getenv("Q01_REPLAY_" + k) }
	if env("STAGE") == "" || env("TOLERANCES") == "" {
		t.Skip("Q01_REPLAY_STAGE / Q01_REPLAY_TOLERANCES not set")
	}
	raw, err := os.ReadFile(env("TOLERANCES"))
	if err != nil {
		t.Fatal(err)
	}
	tol, err := ParseTolerances(raw)
	if err != nil {
		t.Fatal(err)
	}
	end, err := time.Parse(time.RFC3339Nano, env("GATE_A_END"))
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := strconv.ParseInt(env("SEED"), 10, 64)
	v := Evaluate(Input{StageDir: env("STAGE"), GateAEnd: end, EpisodeID: env("EPISODE"), Seed: seed, ActuatorID: env("ACTUATOR"),
		TargetService: env("TARGET"), TargetSlot: env("SLOT"), QueuesDeclared: env("QUEUES") == "true", CampaignID: env("CAMPAIGN"),
		ClusterUID: env("CLUSTER"), Tolerances: tol, TolerancesSHA256: env("TOLERANCES_SHA256")})
	got, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if p := env("WANT"); p != "" {
		wantRaw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, wantRaw) {
			t.Fatalf("re-evaluation differs from the sealed verdict %s:\n%s", p, got)
		}
		t.Logf("byte-identical to the sealed verdict (%d bytes), outcome %s", len(got), v.Outcome)
		return
	}
	t.Logf("%s", got)
}
