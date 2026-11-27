package d9livetest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// DQ is a SYNTHETIC stand-in for the pinned dq_v4 validator and
// eligibility tool behind externaldq.CommandInvoker. It re-binds the real
// v4 outputs on Day 8 content in the Day 9 layout (externaldq testdata:
// the healthy E1 or the fault E2 stage, by kind) to the slot's identities,
// exactly as the tools would write them for this stage.
// Ineligible makes the eligibility tool refuse with a reason.
type DQ struct {
	Repo       string
	Ineligible bool
	// AfterJudging, when set, runs on the stage directory once the verdict
	// is written (a test edits the judged stage with it).
	AfterJudging func(stageDir string)

	mu    sync.Mutex
	Calls [][]string
}

func argAfter(argv []string, flag string) string {
	for i := range argv {
		if argv[i] == flag && i+1 < len(argv) {
			return argv[i+1]
		}
	}

	return ""
}

func (d *DQ) template(kind, name string) (map[string]any, error) {
	dir := "v4-D9-S1-H0-healthy-E1"
	if kind == "fault" {
		dir = "v4-D9-S1-E1-fault-E2"
	}
	raw, err := os.ReadFile(filepath.Join(d.Repo, "arena", "internal", "factory", "externaldq", "testdata", dir, name))
	if err != nil {
		return nil, err
	}
	var m map[string]any

	return m, json.Unmarshal(raw, &m)
}

// Handles reports whether argv is a dq_v4 tool run.
func (d *DQ) Handles(argv []string) bool {
	return len(argv) > 3 && (strings.HasSuffix(argv[3], "stage_evidence_dq_v4.py") || strings.HasSuffix(argv[3], "c4_training_eligibility_v4.py"))
}

// Run is the externaldq.ProcessRunner of the two tools.
func (d *DQ) Run(_ context.Context, argv []string) ([]byte, []byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.Calls = append(d.Calls, append([]string(nil), argv...))
	if strings.HasSuffix(argv[3], "stage_evidence_dq_v4.py") {
		out := argAfter(argv, "--out")
		// The eligibility tool re-runs the validator with the same argv
		// (lines 30-33); the stand-in writes the bound report there.
		return nil, nil, os.WriteFile(out, []byte(`{"SYNTHETIC":"pending eligibility binding"}`), 0o600)
	}
	// eligibility: py -I -B tool STAGE STAGE_DIR KIND OUT --dq-tool T ...
	if len(argv) < 8 {
		return nil, []byte("argv"), exitErr(1)
	}
	out := argv[7]
	dqOut := filepath.Join(filepath.Dir(out), "dq.json")
	// The stand-in judges nothing, but it refuses a stage without the
	// launcher-v2 evidence the real validator requires (LW-2), so an
	// end-to-end ELIGIBLE proves the producer wrote it.
	layout := launcherEvidence(argv[5], argAfter(argv, "--expect-scenario"))
	sealRaw, err := os.ReadFile(argAfter(argv, "--seal-file"))
	if err != nil {
		return nil, []byte(err.Error()), exitErr(1)
	}
	ids := map[string]any{"episode_id": argAfter(argv, "--expect-episode-id"), "world_bundle_sha256": argAfter(argv, "--expect-bundle"),
		"cluster_uid": argAfter(argv, "--expect-cluster-uid"), "gate_sha256": argAfter(argv, "--expect-gate-sha"),
		"source_revision": argAfter(argv, "--expect-source"), "runtime_image_digest": argAfter(argv, "--expect-image"),
		"sha256sums_sha256": strings.TrimSpace(string(sealRaw)), "expected_scenario": argAfter(argv, "--expect-scenario")}
	kind := argv[6]
	dq, err := d.template(kind, "dq.json")
	if err != nil {
		return nil, []byte(err.Error()), exitErr(1)
	}
	for k, v := range dq["identities"].(map[string]any) {
		if _, set := ids[k]; !set {
			ids[k] = v
		}
	}
	dq["identities"] = ids
	dqRaw, _ := json.MarshalIndent(dq, "", " ")
	if err := os.WriteFile(dqOut, dqRaw, 0o600); err != nil {
		return nil, []byte(err.Error()), exitErr(1)
	}
	el, err := d.template(kind, "eligibility.json")
	if err != nil {
		return nil, []byte(err.Error()), exitErr(1)
	}
	el["identities"] = ids
	el["expected_identity"] = map[string]any{"episode_id": ids["episode_id"], "bundle": ids["world_bundle_sha256"], "source": ids["source_revision"],
		"gate": ids["gate_sha256"], "image": ids["runtime_image_digest"], "scenario": ids["expected_scenario"], "cluster_uid": ids["cluster_uid"],
		"actuator": argAfter(argv, "--expect-actuator")}
	el["stage_seal_sha256"] = ids["sha256sums_sha256"]
	val := el["validator"].(map[string]any)
	vargv := val["argv"].([]any)
	for i := range vargv {
		if vargv[i] == "--expect-cluster-uid" && i+1 < len(vargv) {
			vargv[i+1] = ids["cluster_uid"]
		}
	}
	val["output_sha256"] = hx(dqRaw)
	if d.Ineligible || layout != nil {
		el["training_eligibility"] = "INELIGIBLE"
		el["reasons"] = []any{"SYNTHETIC_EXTERNAL_REFUSAL"}
		if layout != nil {
			el["reasons"] = []any{"SYNTHETIC_STAGE_LAYOUT: " + layout.Error()}
		}
	}
	elRaw, _ := json.MarshalIndent(el, "", " ")
	if err := os.WriteFile(out, elRaw, 0o600); err != nil {
		return nil, []byte(err.Error()), exitErr(1)
	}
	if d.AfterJudging != nil {
		d.AfterJudging(argv[5])
	}

	return nil, nil, nil
}

// Process dispatches the fixture's child processes: custody commands to the
// store, dq_v4 tools to dq.
func (f *Fixture) Process(dq *DQ) func(ctx context.Context, argv []string) ([]byte, []byte, error) {
	return func(ctx context.Context, argv []string) ([]byte, []byte, error) {
		if dq != nil && dq.Handles(argv) {
			return dq.Run(ctx, argv)
		}
		if len(argv) > 0 && (argv[0] == f.Store.WriterBin || argv[0] == f.Store.ReaderBin) {
			return f.Store.Run(ctx, argv)
		}

		return nil, []byte(fmt.Sprintf("SYNTHETIC: no stand-in for %v", argv)), exitErr(2)
	}
}

// launcherEvidence is the part of the real validator's episode check that
// the producer's stage layout decides (EP_EXPERIMENT_LOG, EP_LAUNCH,
// EP_ADMISSION, EP_RECEIPTS, ID_SCENARIO's launched command, SEAL): the
// stage is the sealed episode directory with the launcher's evidence.
func launcherEvidence(stage, scenario string) error {
	logRaw, err := os.ReadFile(filepath.Join(stage, "state", "experiment.log"))
	if err != nil {
		return fmt.Errorf("no state/experiment.log: %v", err)
	}
	var launched, ready map[string]any
	for _, ln := range strings.Split(string(logRaw), "\n") {
		for prefix, dst := range map[string]*map[string]any{"LAUNCH_V2_ADMITTED ": &launched, "RECEIPT_BUNDLE_READY ": &ready} {
			if strings.HasPrefix(ln, prefix) {
				if err := json.Unmarshal([]byte(strings.TrimPrefix(ln, prefix)), dst); err != nil {
					return err
				}
			}
		}
	}
	if launched == nil || ready == nil {
		return fmt.Errorf("the experiment log lacks LAUNCH_V2_ADMITTED / RECEIPT_BUNDLE_READY")
	}
	argv, _ := launched["argv"].([]any)
	if len(argv) < 2 || argv[0] != "run" || argv[1] != scenario {
		return fmt.Errorf("launched command %v is not run %s", argv, scenario)
	}
	receipts, _ := ready["receipts"].(map[string]any)
	for id, want := range receipts {
		b, err := os.ReadFile(filepath.Join(stage, "receipts", id+".json"))
		if err != nil || hx(b) != want {
			return fmt.Errorf("receipts/%s.json is not the bundle the launcher made", id)
		}
	}
	for _, p := range []string{"ADMISSION-SPEC.json", "SHA256SUMS", "RUNNER-START-TIME", "state/RESULT.json", "state/GUARD-LEDGER.jsonl", "config/LAUNCH.json"} {
		if _, err := os.Stat(filepath.Join(stage, p)); err != nil {
			return fmt.Errorf("stage lacks %s", p)
		}
	}

	return nil
}
