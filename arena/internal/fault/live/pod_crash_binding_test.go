package live

// G3-attempt-1 (a recorded Gate-A attempt) failed closed at inject with
//
//	provider INVALID_MUTATION (ref "target/g3-gatea"): pod crash targets exactly one configured pod
//
// because the Gate-A qualify config (qual_driver_v4) named no pod for the fixed kubernetes target.
// These tests drive the REAL provider (kubeHandle.Apply over the simulated kubectl) with
//   - the exact qualify configs the drivers produce (testdata/pod-crash-binding/qualify-targets-*.json,
//     regenerated and compared byte for byte by an external test script, not part of this repository), and
//   - the shared case table testdata/pod-crash-binding/provider_contract_cases.json that the Python fake's
//     provider rule (an external script, not part of this repository) must also satisfy,
// so the fake and the provider are proved to agree. Nothing here changes provider behaviour.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

const def026Ref provider.Ref = "target/g3-gatea"

func def026Config(t *testing.T, name string) Config {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "pod-crash-binding", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cfg, err := LoadConfig(f) // the real validator the drivers' qualification-tool validate also runs
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return cfg
}

// def026World is the simulated world with the driver's config and exactly one Ready pod of the given name.
func def026World(cfg Config, pod string) *world {
	w := newWorld()
	w.cfg = cfg
	w.k.pods = nil
	w.k.addPod(pod, true)
	return w
}

func def026Deletes(w *world) []string {
	var out []string
	for _, c := range w.k.calls {
		if len(c) > 0 && c[0] == "delete" {
			out = append(out, strings.Join(c, " "))
		}
	}
	return out
}

func TestDEF026V4ConfigReproducesG3Attempt1Refusal(t *testing.T) {
	cfg := def026Config(t, "qualify-targets-unbound-pod.json")
	if cfg.Targets[def026Ref].Pod != "" || cfg.Targets[def026Ref].Scope != "" {
		t.Fatalf("fixture is not the v4 fixed target without a pod: %+v", cfg.Targets[def026Ref])
	}
	w := def026World(cfg, "svc-003-5d8f7c9b6-g0001")
	ctx := context.Background()
	h, err := w.resolver().Resolve(ctx, def026Ref)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h.Apply(ctx, podCrashMutation(cfg.QualificationAttemptID+"/F-POD-CRASH"))
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Kind != provider.ErrorInvalidMutation {
		t.Fatalf("want INVALID_MUTATION, got %v", err)
	}
	const g3 = `provider INVALID_MUTATION (ref "target/g3-gatea"): pod crash targets exactly one configured pod`
	if err.Error() != g3 {
		t.Fatalf("not the G3-attempt-1 error:\n got %s\nwant %s", err, g3)
	}
	if d := def026Deletes(w); len(d) != 0 || len(w.k.annotations) != 0 {
		t.Fatalf("refusal mutated the target: deletes=%v annotations=%v", d, w.k.annotations)
	}
}

func TestDEF026V5ConfigCrashesExactlyTheBoundPod(t *testing.T) {
	cfg := def026Config(t, "qualify-targets-bound-pod.json")
	tg := cfg.Targets[def026Ref]
	if tg.Pod == "" || tg.Scope != "" || tg.Kind != provider.KindKubernetes || tg.Deployment != "svc-003" {
		t.Fatalf("fixture is not the v5 fixed target naming a pod: %+v", tg)
	}
	w := def026World(cfg, tg.Pod)
	ctx := context.Background()
	h, err := w.resolver().Resolve(ctx, def026Ref)
	if err != nil {
		t.Fatal(err)
	}
	m := podCrashMutation(cfg.QualificationAttemptID + "/F-POD-CRASH")
	res, err := h.Apply(ctx, m)
	if err != nil || !res.Created || !res.TargetIdentityKnown {
		t.Fatalf("apply: %+v %v", res, err)
	}
	want := fmt.Sprintf("delete pod %s -n %s --wait=false", tg.Pod, tg.Namespace)
	if d := def026Deletes(w); len(d) != 1 || d[0] != want {
		t.Fatalf("deletes %v, want exactly [%s]", d, want)
	}
	if in, _ := h.Inspect(ctx, m.Key); in.Presence != provider.Present || !in.Applied {
		t.Fatalf("crash not present: %+v", in)
	}
	// The replacement (a new pod, new UID) is verified and restoration is recorded.
	if r, err := h.Revert(ctx, m.Key); err != nil || !r.Removed {
		t.Fatalf("revert: %+v %v", r, err)
	}
	if r, err := h.Apply(ctx, m); err != nil || r.Created || len(def026Deletes(w)) != 1 {
		t.Fatalf("a retried inject crashed again: %+v %v", r, err)
	}
}

type def026Case struct {
	Name   string           `json:"name"`
	Pod    string           `json:"pod"`
	Params map[string]int64 `json:"params"`
	Pods   []struct {
		Name        string `json:"name"`
		Ready       bool   `json:"ready"`
		Terminating bool   `json:"terminating"`
	} `json:"pods"`
	Expect  string `json:"expect"`
	Detail  string `json:"detail"`
	Deleted string `json:"deleted"`
}

func TestDEF026ProviderAgreesWithSharedContractTable(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "pod-crash-binding", "provider_contract_cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Cases []def026Case `json:"cases"`
	}
	if err := json.Unmarshal(raw, &table); err != nil || len(table.Cases) == 0 {
		t.Fatalf("case table: %v", err)
	}
	for _, c := range table.Cases {
		t.Run(c.Name, func(t *testing.T) {
			w := newWorld()
			w.k.pods = nil
			for _, p := range c.Pods {
				sp := w.k.addPod(p.Name, p.Ready)
				sp.terminating = p.Terminating
			}
			tg := w.cfg.Targets[refKube]
			tg.Pod = c.Pod
			w.cfg.Targets[refKube] = tg
			ctx := context.Background()
			h, err := w.resolver().Resolve(ctx, refKube)
			if err != nil {
				t.Fatal(err)
			}
			params := c.Params
			if params == nil {
				params = map[string]int64{}
			}
			m := podCrashMutation("def026/" + c.Name)
			m.Params = params
			_, err = h.Apply(ctx, m)
			switch c.Expect {
			case "APPLIED":
				want := fmt.Sprintf("delete pod %s -n %s --wait=false", c.Deleted, testNS)
				if d := def026Deletes(w); err != nil || len(d) != 1 || d[0] != want {
					t.Fatalf("err=%v deletes=%v, want exactly [%s]", err, d, want)
				}
			case "INVALID_MUTATION":
				var pe *provider.Error
				if !errors.As(err, &pe) || pe.Kind != provider.ErrorInvalidMutation || pe.Detail != c.Detail {
					t.Fatalf("got %v, want INVALID_MUTATION %q", err, c.Detail)
				}
				if d := def026Deletes(w); len(d) != 0 {
					t.Fatalf("refused but deleted %v", d)
				}
			default:
				t.Fatalf("unknown expectation %q", c.Expect)
			}
		})
	}
}
