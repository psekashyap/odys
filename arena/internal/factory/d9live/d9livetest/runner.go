package d9livetest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// Runner is a SYNTHETIC stand-in for runner.py (d9live.ExecFunc). It reads
// the runner configuration exactly as runner.py does (sha pin, operator GO
// for this step and config), then writes what runner.py, guard v4 and the
// Gate-A driver write: state/RUNNER-LEDGER.jsonl, PIDS.json,
// experiment.log, GUARD-HEARTBEAT, a hash-chained GUARD-LEDGER.jsonl,
// GUARD-RESULT.json and RESULT.json; for a Gate-A experiment also
// qual/QUAL-STEPS.json, qual/live-ATTEMPT-BINDING.json, qual/live-TARGET.json
// and a canonical qualification receipt issued by the qualification
// package over provider.Fake; for an episode experiment (launch_v2.py) it
// does what launch_v2.py does before its execv (launchV2). Nothing touches
// a cluster.
type Runner struct {
	Now func() time.Time
	// Mode: "" clean pass; "abort" guard ceiling abort; "runner-fail" the
	// runner exits 1 with no guard; "wrong-world" the driver deploys
	// another bundle; "cleanup" the guard cannot verify cleanup;
	// "empty-dirs" the stage leaves empty directories; "no-go" the GO
	// record is ignored (to prove the check happens).
	Mode string
	// GoVersion is the arena-gate Go version the receipt binds.
	GoVersion string
	// Episode, when set, produces an arena-gate run's content (the
	// offline end-to-end test drives the productionrun Sim with it).
	Episode func(ctx context.Context) error

	mu    sync.Mutex
	Calls []RunnerCall
}

// GuardPID is the SYNTHETIC guard pid recorded in PIDS.json: above any
// pid_max, so it never names a live process (tests may set it to a live one).
var GuardPID = 2147483647

// RunnerCall records one runner invocation.
type RunnerCall struct {
	Binary string
	Args   []string
	Config map[string]any
}

// at is the stage timeline: t0 plus k seconds, never past the clock (a
// frozen offline clock keeps every record at t0).
func (r *Runner) at(t0 time.Time, k int) time.Time {
	t := t0.Add(time.Duration(k) * time.Second)
	if now := r.now(); t.After(now) {
		return now
	}

	return t
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}

	return time.Now().UTC()
}

func jsonLine(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)

	return buf.Bytes()
}

func writeJSON(p string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}

	return os.WriteFile(p, append(raw, '\n'), 0o600)
}

// chain is a day8-live02 hash-chained ledger.
type chain struct {
	schema, step string
	prev         string
	seq          int
	buf          bytes.Buffer
}

func (c *chain) add(at time.Time, stage string, data map[string]any) {
	c.seq++
	line := jsonLine(map[string]any{"schema": c.schema, "step": c.step, "seq": c.seq, "previous_sha256": c.prev, "at": at.Format(time.RFC3339Nano),
		"stage": stage, "data": data})
	c.prev = hx(line)
	c.buf.Write(line)
}

// Exec is the d9live.ExecFunc.
func (r *Runner) Exec(ctx context.Context, binary string, args, _ []string, out io.Writer, _ time.Duration) error {
	if len(args) != 5 || args[0] != "-I" || args[1] != "-B" || filepath.Base(args[2]) != "runner.py" {
		return fmt.Errorf("SYNTHETIC runner: unexpected argv %v", args)
	}
	cfgRaw, err := os.ReadFile(args[3])
	if err != nil || hx(cfgRaw) != args[4] {
		return errors.New("SYNTHETIC runner: config hash mismatch")
	}
	var cfg map[string]any
	if err := json.Unmarshal(cfgRaw, &cfg); err != nil {
		return err
	}
	r.mu.Lock()
	r.Calls = append(r.Calls, RunnerCall{Binary: binary, Args: args, Config: cfg})
	r.mu.Unlock()
	step, _ := cfg["step"].(string)
	ns, _ := cfg["namespace"].(string)
	state, _ := cfg["state_dir"].(string)
	if err := os.MkdirAll(state, 0o700); err != nil {
		return err
	}
	if r.Mode != "no-go" {
		goPath, _ := cfg["operator_go"].(string)
		var g map[string]any
		raw, err := os.ReadFile(goPath)
		if err != nil || json.Unmarshal(raw, &g) != nil || g["config_sha256"] != args[4] || g["step"] != step {
			return errors.New("SYNTHETIC runner: no operator GO for this exact step config (runner.py asserts it)")
		}
	}
	argv := toStrings(cfg["experiment_argv"])
	stageDir := filepath.Dir(state)
	t0 := r.now()
	rl := &chain{schema: "day8-live02.runner-ledger.v1", step: step}
	rl.add(t0, "PREFLIGHT", map[string]any{})
	rl.add(t0, "EXPERIMENT_STARTED", map[string]any{"argv": argv, "pgid": 4242})
	_ = writeJSON(filepath.Join(state, "PIDS.json"), map[string]any{"runner": 2147483645, "gate": 2147483646, "guard": GuardPID})
	expLog := "SYNTHETIC experiment " + strings.Join(argv, " ") + "\n"
	expExit := 0
	if len(argv) == 4 && strings.Contains(argv[2], "qual_driver") {
		if err := r.gateExperiment(argv[3], cfg, stageDir); err != nil {
			expLog += "DRIVER_REFUSED " + err.Error() + "\n"
			expExit = 4
		}
	} else if len(argv) == 5 && filepath.Base(argv[3]) == "launch_v2.py" {
		// LW-2: the episode experiment is the Day 8 launcher.
		log, err := r.launchV2(argv[4])
		expLog += log
		switch {
		case err != nil:
			expLog += "LAUNCH_V2_REFUSED: " + err.Error() + "\n"
			expExit = 4
		case r.Episode != nil:
			if err := r.Episode(ctx); err != nil {
				expLog += "ARENA_GATE_FAILED " + err.Error() + "\n"
				expExit = 1
			}
		}
	} else {
		// Neither a Gate-A driver nor the episode launcher: the stand-in
		// knows no such experiment, and says so (never a silent COMPLETE).
		expLog += "SYNTHETIC: unknown experiment argv\n"
		expExit = 127
	}
	if r.Mode == "runner-fail" {
		_ = os.WriteFile(filepath.Join(state, "experiment.log"), []byte(expLog), 0o600)
		_ = writeJSON(filepath.Join(state, "RESULT.json"), map[string]any{"schema": "day8-live02.step-result.v1", "step": step, "namespace": ns,
			"classification": "DIAGNOSTIC/UNQUALIFIED", "config_sha256": args[4], "result": "STOPPED", "error": "SYNTHETIC preflight failure"})
		fmt.Fprintln(out, "SYNTHETIC runner failed")

		return exitError(1)
	}
	if r.Mode == "empty-dirs" {
		// What a real arena-gate run leaves (LW-3), inside its run tree.
		base := stageDir
		if fi, err := os.Stat(filepath.Join(stageDir, "run")); err == nil && fi.IsDir() {
			base = filepath.Join(stageDir, "run")
		}
		_ = os.MkdirAll(filepath.Join(base, "archive", "staging", "ep-synthetic"), 0o700)
		_ = os.MkdirAll(filepath.Join(base, "journal"), 0o700)
	}
	// Guard v4 ledger.
	gl := &chain{schema: "day8-live02.guard-ledger.v1", step: step}
	gl.add(t0, "GUARD_STARTED", map[string]any{"config_sha256": args[4], "consecutive": cfg["consecutive"], "interval_s": cfg["interval_s"], "pid": 4243,
		"thresholds": cfg["thresholds"]})
	gl.add(r.at(t0, 1), "TICK", map[string]any{"breaching": map[string]any{}, "observed": map[string]any{"worlds": []string{ns}}, "phase": "RUNNING", "streak": map[string]any{}})
	outcome, cleanup := "EXPERIMENT_EXITED", r.Mode != "cleanup"
	result := map[string]any{"schema": "day8-live02.guard-result.v1", "step": step, "namespace": ns}
	if r.Mode == "abort" {
		br := map[string]any{"internal_http_rps": map[string]any{"observed": 900, "max": 300}}
		gl.add(r.at(t0, 2), "TICK", map[string]any{"breaching": br, "observed": map[string]any{}, "phase": "RUNNING", "streak": map[string]any{"internal_http_rps": 2}})
		gl.add(r.at(t0, 2), "ABORT_DECIDED", map[string]any{"breaches": br})
		_ = writeJSON(filepath.Join(state, "ABORT.json"), map[string]any{"schema": "day8-live02.abort.v1", "step": step, "at": t0.Format(time.RFC3339),
			"breaches": br, "observed": map[string]any{}, "policy": map[string]any{"interval_s": 15, "consecutive": 2}})
		outcome = "ABORTED"
		result["breaches"], result["experiment_stop"] = br, "unwound"
		expExit = 143
	} else {
		gl.add(r.at(t0, 2), "EXPERIMENT_EXITED", map[string]any{"phase": "RUNNING"})
	}
	if cleanup {
		gl.add(r.at(t0, 3), "CLEANUP_VERIFIED", map[string]any{"namespace": ns, "present": false, "via": "experiment"})
	}
	result["outcome"], result["cleanup_verified"], result["ledger_head_sha256"] = outcome, cleanup, gl.prev
	fin := map[string]any{}
	for k, v := range result {
		if k != "schema" {
			fin[k] = v
		}
	}
	gl.add(r.at(t0, 4), "GUARD_FINISHED", fin)
	if err := os.WriteFile(filepath.Join(state, "GUARD-LEDGER.jsonl"), gl.buf.Bytes(), 0o600); err != nil {
		return err
	}
	_ = writeJSON(filepath.Join(state, "GUARD-RESULT.json"), result)
	_ = os.WriteFile(filepath.Join(state, "GUARD-HEARTBEAT"), []byte(t0.Format(time.RFC3339)), 0o600)
	_ = os.WriteFile(filepath.Join(state, "experiment.log"), []byte(expLog), 0o600)
	rl.add(r.at(t0, 5), "EXPERIMENT_RETURNED", map[string]any{"exit": expExit})
	_ = os.WriteFile(filepath.Join(state, "RUNNER-LEDGER.jsonl"), rl.buf.Bytes(), 0o600)
	ok := expExit == 0 && outcome == "EXPERIMENT_EXITED" && cleanup
	res := map[string]any{"schema": "day8-live02.step-result.v1", "step": step, "namespace": ns, "classification": "DIAGNOSTIC/UNQUALIFIED",
		"config_sha256": args[4], "experiment_exit": expExit, "guard": result, "namespace_present_after": false, "aborted": r.Mode == "abort",
		"result":             map[bool]string{true: "COMPLETE", false: map[bool]string{true: "ABORTED", false: "STOPPED"}[r.Mode == "abort"]}[ok],
		"ledger_head_sha256": rl.prev}
	_ = writeJSON(filepath.Join(state, "RESULT.json"), res)
	if !ok {
		return exitError(1)
	}

	return ctx.Err()
}

type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitError) ExitCode() int { return int(e) }

func toStrings(v any) []string {
	xs, _ := v.([]any)
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		s, _ := x.(string)
		out = append(out, s)
	}

	return out
}

// gateExperiment writes what the Gate-A driver writes, from its config.
func (r *Runner) gateExperiment(qpath string, rc map[string]any, stageDir string) error {
	raw, err := os.ReadFile(qpath)
	if err != nil {
		return err
	}
	var q struct {
		Actuator          string           `json:"actuator"`
		ArenaGateSHA256   string           `json:"arena_gate_sha256"`
		CandidateRevision string           `json:"candidate_revision"`
		KubeContext       string           `json:"kube_context"`
		ClusterUID        string           `json:"cluster_uid"`
		ExpectedBundle    string           `json:"expected_world_bundle_sha256"`
		Family            string           `json:"family"`
		Namespace         string           `json:"namespace"`
		TargetRef         string           `json:"target_ref"`
		TargetDeployment  string           `json:"target_deployment"`
		TargetSlot        string           `json:"target_slot"`
		TargetKind        string           `json:"target_kind"`
		Params            map[string]int64 `json:"params"`
		OutDir            string           `json:"out_dir"`
		ReceiptDir        string           `json:"receipt_dir"`
		Regime            string           `json:"regime"`
		ImageDigest       string           `json:"image_digest"`
	}
	if err := json.Unmarshal(raw, &q); err != nil {
		return err
	}
	fam, ok := slotgatea.FamilyFor(q.Actuator)
	if !ok {
		return fmt.Errorf("unknown actuator %s", q.Actuator)
	}
	kind := q.TargetKind
	if kind == "" {
		kind = fam.TargetKind
	}
	world := q.ExpectedBundle
	if r.Mode == "wrong-world" {
		world = hx([]byte("another world"))
	}
	gv := r.GoVersion
	if gv == "" {
		gv = "go1.22.12"
	}
	b := slotgatea.Binding{BuildSHA256: q.ArenaGateSHA256, GoVersion: gv, Revision: q.CandidateRevision, KubeContext: q.KubeContext,
		ClusterUID: q.ClusterUID, WorldBundleSHA256: world, ActuatorID: q.Actuator, Family: q.Family,
		Target: slotgatea.Target{Kind: kind, Service: q.TargetDeployment, Slot: q.TargetSlot}, Params: q.Params}
	att := "gatea-" + hx([]byte(q.Actuator+"|"+q.TargetDeployment+"|"+world+"|"+q.Namespace))
	receipt, err := synReceipt(b, att, q.TargetRef, r.now())
	if err != nil {
		return err
	}
	build := map[string]string{"ArenaGateSHA256": b.BuildSHA256, "GeneratorSHA": b.Revision, "KubeContext": b.KubeContext, "ClusterUID": b.ClusterUID}
	identity := map[string]any{"build": build, "world_bundle_sha256": world, "regime": q.Regime}
	inst := string(fault.IdempotencyKeyFor(att, q.Actuator))
	docs := map[string]any{
		"QUAL-STEPS.json": map[string]any{"schema": "SYNTHETIC qual steps", "steps": []map[string]any{
			{"name": "WORLD_IDENTITY", "world_bundle_sha256": world, "namespace": q.Namespace, "image_digest": q.ImageDigest, "generator_revision": q.CandidateRevision},
			{"name": "QUALIFY_RETURNED", "exit": 0}, {"name": "RECEIPT", "sha256": hx(receipt), "result": "QUALIFIED"}, {"name": "DONE", "exit": 0}}},
		"live-ATTEMPT-BINDING.json": map[string]any{"attempt_id": att, "actuator_instance": inst, "binding": map[string]any{
			"family": q.Family, "actuator_id": q.Actuator, "target_identity": identity, "namespace": q.Namespace, "target_ref": q.TargetRef,
			"params": q.Params, "attempt_id": att, "actuator_instance": inst}},
		"live-TARGET.json": map[string]any{"ref": q.TargetRef, "target": map[string]any{"kind": kind, "namespace": q.Namespace,
			"deployment": q.TargetDeployment, "slot": q.TargetSlot, "container": "arena-node"}, "identity": identity},
	}
	names := make([]string, 0, len(docs))
	for n := range docs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if err := writeJSON(filepath.Join(q.OutDir, n), docs[n]); err != nil {
			return err
		}
	}
	for _, l := range []string{"deploy.log", "qualify.log", "destroy.log"} {
		if err := os.WriteFile(filepath.Join(q.OutDir, l), []byte("SYNTHETIC "+l+"\n"), 0o600); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(q.ReceiptDir, 0o700); err != nil {
		return err
	}

	return os.WriteFile(filepath.Join(q.ReceiptDir, q.Actuator+".json"), receipt, 0o400)
}

// synReceipt issues a canonical qualification receipt for b over
// provider.Fake (the qualification package's own builders).
func synReceipt(b slotgatea.Binding, episodeID, ref string, issuedAt time.Time) ([]byte, error) {
	now := issuedAt.Add(-5 * time.Minute)
	clock := func() time.Time { return now }
	f := provider.NewFake(clock)
	fam, ok := slotgatea.FamilyFor(b.ActuatorID)
	if !ok {
		return nil, fmt.Errorf("unknown actuator %s", b.ActuatorID)
	}
	pref := provider.Ref(ref)
	if err := f.AddTarget(pref, fam.ProviderKind); err != nil {
		return nil, err
	}
	reg := fault.NewRegistry()
	env := actuator.Env{Resolver: f, Now: clock}
	if err := actuator.RegisterAll(reg, env); err != nil {
		return nil, err
	}
	rep, err := actuator.Qualify(context.Background(), b.ActuatorID, actuator.QualificationEnv{Registry: reg, Resolver: f, Ref: pref, Now: clock,
		EpisodeID: episodeID, Params: b.Params, Traffic: func(context.Context, actuator.Phase) error {
			f.Exercise(pref, 5)
			now = now.Add(time.Second)
			return nil
		}})
	if err != nil || !rep.Passed {
		return nil, fmt.Errorf("SYNTHETIC qualification did not pass: %v", err)
	}
	att, ok := rep.Attestation()
	if !ok {
		return nil, errors.New("no attestation")
	}
	rc, err := qualification.Issue(att, b.QualificationBinding(), issuedAt)
	if err != nil {
		return nil, err
	}

	return rc.Canonical()
}
