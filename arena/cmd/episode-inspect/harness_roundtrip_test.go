package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

// harnessEpisode runs one scenario through the E1-E5 harness into a fresh
// store and returns the store root. The listed actuators are registered
// QUALIFIED here, test-only.
func harnessEpisode(t *testing.T, build func() (episodeharness.Scenario, error), episodeID string, qualified ...string) (string, episodeharness.Result) {
	t.Helper()
	clock := harnesstest.NewScaledClock(250)
	env := harnesstest.NewEnvironment(clock)
	reg := fault.NewRegistry()
	aenv := actuator.Env{Resolver: env.Resolver(), Now: clock.Now}
	for _, r := range actuator.Registrations() {
		d := r.Descriptor()
		for _, q := range qualified {
			if d.ID == q {
				d.Qualification = fault.Qualified
			}
		}
		if err := reg.Register(d, r.New(aenv)); err != nil {
			t.Fatal(err)
		}
	}
	journal, err := controlstate.NewFSStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	store, err := episodestore.NewLocalStore(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := build()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	res, err := episodeharness.Runner{Registry: reg, Journal: journal, Store: store, Env: env, Clock: clock}.
		Run(ctx, sc, episodeharness.RunInput{EpisodeID: episodeID, EpisodeSeed: 820000002})
	if err != nil {
		t.Fatal(err)
	}
	if err := episodeharness.Verify(store, sc, res); err != nil {
		t.Fatal(err)
	}

	return root, res
}

func TestHarnessEpisodeInspectRoundTrip(t *testing.T) {
	f1, f5 := actuator.ActuatorPodCrash, actuator.ActuatorRedisLatency
	for name, tc := range map[string]struct {
		build     func() (episodeharness.Scenario, error)
		qualified []string
	}{
		"E1": {episodeharness.NewE1, nil},
		"E3": {func() (episodeharness.Scenario, error) {
			return episodeharness.NewE3(harnesstest.Choice(f1), harnesstest.Choice(f5))
		}, []string{f1, f5}},
		"E5": {func() (episodeharness.Scenario, error) { return episodeharness.NewE5(harnesstest.Choice(f5)) }, []string{f5}},
	} {
		tc := tc
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			id := "ep-rt-" + strings.ToLower(name)
			root, res := harnessEpisode(t, tc.build, id, tc.qualified...)

			// Brain-safe: exactly {mode, episode_id, brain_view}, and the view
			// is byte-identical to the archived BrainView.
			code, out, errOut := invoke("--brain-safe", root, id)
			if code != exitOK || errOut != "" {
				t.Fatalf("brain-safe exit %d stderr %q", code, errOut)
			}
			var brain map[string]json.RawMessage
			if err := json.Unmarshal([]byte(out), &brain); err != nil || len(brain) != 3 {
				t.Fatalf("brain-safe output keys %v: %v", keys(brain), err)
			}
			if string(brain["mode"]) != `"brain-safe"` || string(brain["episode_id"]) != `"`+id+`"` {
				t.Fatalf("brain-safe header %s %s", brain["mode"], brain["episode_id"])
			}
			store, err := episodestore.NewLocalStore(root, nil)
			if err != nil {
				t.Fatal(err)
			}
			b, err := store.OpenBrain(id)
			if err != nil {
				t.Fatal(err)
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, brain["brain_view"]); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(compact.Bytes(), b.BrainViewJSON()) {
				t.Fatal("brain-safe view differs from the archived BrainView")
			}
			for _, banned := range []string{`"truth":`, `"truth_seal":`, `"validity":`, `"manifest":`, `"observations":`, `"archive_sha256":`,
				res.TruthSeal.String(), f1, f5, "HEALTHY", "FAULTED", "independent", "recovery_not_observed"} {
				if strings.Contains(out, banned) {
					t.Fatalf("brain-safe output holds %q", banned)
				}
			}

			// Evaluator: the privileged surface, with the run's seal, SHA and
			// truth.
			code, out, errOut = invoke("--evaluator", root, id)
			if code != exitOK || errOut != "" {
				t.Fatalf("evaluator exit %d stderr %q", code, errOut)
			}
			var ev evaluatorOutput
			if err := json.Unmarshal([]byte(out), &ev); err != nil {
				t.Fatal(err)
			}
			if ev.Mode != "evaluator" || ev.EpisodeID != id || ev.TruthSeal != res.TruthSeal.String() ||
				ev.ArchiveSHA256 != res.Archive.ArchiveSHA256 || ev.Meta.State != "ARCHIVED" {
				t.Fatalf("evaluator header %+v", ev)
			}
			var truth struct {
				Arm          string `json:"arm"`
				Relationship string `json:"relationship"`
				Faults       []struct {
					FaultID string `json:"fault_id"`
				} `json:"faults"`
			}
			if err := json.Unmarshal(ev.Truth, &truth); err != nil {
				t.Fatal(err)
			}
			if len(truth.Faults) != len(res.Faults) {
				t.Fatalf("truth holds %d fault(s), run %d", len(truth.Faults), len(res.Faults))
			}
			if name == "E3" && truth.Relationship != "independent" {
				t.Fatalf("truth relationship %q", truth.Relationship)
			}
			if len(ev.Observations.Logs) == 0 || len(ev.Observations.Traces) == 0 || len(ev.Observations.Kubernetes) == 0 {
				t.Fatal("evaluator output lacks the archived observation planes")
			}

			// Same bytes on a second invocation.
			if _, again, _ := invoke("--evaluator", root, id); again != out {
				t.Fatal("evaluator output is not byte-stable")
			}
		})
	}
}
