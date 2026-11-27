package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/canary"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

const cpB1BGateSHA = "7b7e5f9536c0e375a5c34e87acf4077ccbc4ab9a9dc1d703d8efe6e12b8e41f9"
const cpB1BUID = "5e5e0006-0000-4000-8000-5e5e00000006"

// This opt-in executes only an exact archived binary, in the networkless
// container supplied by tools/day8/cp-b1b-checks.sh. No gate is compiled here.
func cpB1BInputs(t *testing.T) (string, string) {
	t.Helper()
	base := os.Getenv("ARENA_CP_B1B_EVIDENCE")
	if base == "" {
		t.Skip("CP-B1B archived-binary fixture not supplied")
	}
	if os.Getenv("ARENA_CP_B1B_ISOLATED") != "1" {
		t.Fatal("archived-binary tests require the isolated offline runner")
	}
	if _, err := os.Stat("/var/run/docker.sock"); !os.IsNotExist(err) {
		t.Fatal("Docker socket must be absent")
	}
	gate := filepath.Join(base, "inputs", "bin", "arena-gate")
	b, err := qualification.ExecutableBuild(gate)
	if err != nil {
		t.Fatal(err)
	}
	want := qualification.BuildIdentity{ExecutableSHA256: cpB1BGateSHA, GoVersion: "go1.22.12", VCSRevision: "046c0d82ac2904d63b0921e0694a1d8327a0ab84"}
	if b != want {
		t.Fatalf("archived gate replaced or rebound: %+v", b)
	}
	t.Logf("executing unchanged original gate: %+v; archived environment binding context=kind-arena-day6 UID=%s", b, cpB1BUID)
	return base, gate
}

func cpB1BSHA(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func cpB1BRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func cpB1BWrite(t *testing.T, path string, b []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, mode); err != nil {
		t.Fatal(err)
	}
}

// Every external operation is intercepted. Only the exact read-only UID
// observation succeeds. Docker/image preparation and every other kubectl
// operation fail at a recorded barrier, before deployment or fault actuation.
func cpB1BMocks(t *testing.T, uid string) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "commands.log")
	body := fmt.Sprintf(`#!/bin/sh
printf '%%s %%s\n' "$0" "$*" >> '%s'
case "$*" in
  '--context kind-arena-day6 get namespace kube-system -o jsonpath={.metadata.uid}')
    /bin/cat "/proc/$PPID/cmdline" > '%s.argv'
    printf '%%s' '%s'
    exit 0 ;;
esac
printf 'OFFLINE_ADMISSION_BARRIER\n' >> '%s'
exit 73
`, log, log, uid, log)
	for _, name := range []string{"kubectl", "docker", "kind", "helm"} {
		cpB1BWrite(t, filepath.Join(dir, name), []byte(body), 0700)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	t.Setenv("ARENA_QUALIFY_KUBECTL", filepath.Join(dir, "kubectl"))
	t.Setenv("KUBECONFIG", filepath.Join(dir, "absent-kubeconfig"))
	return log
}

func cpB1BCredentials(t *testing.T, variant string) string {
	t.Helper()
	dir := t.TempDir()
	if variant == "empty" {
		return dir
	}
	for _, id := range []string{"F-SERVICE-LATENCY", "F-ERROR-RATE", "F-PG-LOCK-CONTENTION", "F-REDIS-LATENCY"} {
		b := cpB1BRead(t, filepath.Join("..", "..", "internal", "factory", "productionrun", "testdata", "r4", id+".json"))
		if variant == "projection" {
			var compact bytes.Buffer
			if err := json.Compact(&compact, b); err != nil {
				t.Fatal(err)
			}
			b = compact.Bytes()
		}
		cpB1BWrite(t, filepath.Join(dir, id+".json"), b, 0400)
	}
	return dir
}

func TestCPB1BOriginalBinaryQualifiedDirectory(t *testing.T) {
	for _, variant := range []string{"canonical", "projection", "empty", "wrong-environment"} {
		t.Run(variant, func(t *testing.T) {
			base, gate := cpB1BInputs(t)
			uid := cpB1BUID
			if variant == "wrong-environment" {
				uid = "00000000-0000-0000-0000-000000000000"
			}
			commands := cpB1BMocks(t, uid)
			receipts := cpB1BCredentials(t, variant)
			targets := filepath.Join(t.TempDir(), "targets.json")
			cpB1BWrite(t, targets, []byte(`{"targets":{},"qualify":{}}`), 0400)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, gate, "qualified", receipts)
			cmd.Env = append(os.Environ(), "ARENA_QUALIFY_TARGETS="+targets, "ARENA_QUALIFY_KUBE_CONTEXT=kind-arena-day6")
			out, err := cmd.CombinedOutput()
			cpB1BWrite(t, filepath.Join(base, "logs", "qualified-"+variant+".log"), out, 0600)
			if err != nil {
				t.Fatalf("qualified failed: %v\n%s", err, out)
			}
			for _, id := range []string{"F-SERVICE-LATENCY", "F-ERROR-RATE", "F-PG-LOCK-CONTENTION", "F-REDIS-LATENCY"} {
				qualified := strings.Contains(string(out), id+"\tQUALIFIED\n")
				if qualified != (variant == "canonical") {
					t.Fatalf("%s %s admission mismatch: %s", variant, id, out)
				}
			}
			calls := cpB1BRead(t, commands)
			if strings.Contains(string(calls), "OFFLINE_ADMISSION_BARRIER") || bytes.Count(calls, []byte("get namespace kube-system")) != 1 {
				t.Fatalf("qualified must only observe mocked identity: %s", calls)
			}
			cpB1BWrite(t, filepath.Join(base, "logs", "qualified-"+variant+"-commands.log"), calls, 0600)
			t.Logf("original executable inspected exact directory %s: %s", receipts, out)
		})
	}
}

type cpB1BHandoff struct {
	t       *testing.T
	base    string
	family  string
	gate    *gateRunner
	sim     *productionrun.Sim
	called  bool
	plan    production.SlotPlan
	gateLog []byte
}

func (r *cpB1BHandoff) Run(ctx context.Context, p production.SlotPlan) error {
	if p.Context.ControlledFault == nil || p.Context.ControlledFault.Family != r.family {
		return r.sim.Run(ctx, p)
	}
	r.called, r.plan = true, p
	err := r.gate.Run(ctx, p) // the real controller-to-original-executable handoff
	r.gateLog = cpB1BRead(r.t, filepath.Join(p.RunDir, "arena-gate-run.log"))
	cpB1BWrite(r.t, filepath.Join(r.base, "logs", "handoff-"+r.family+".log"), r.gateLog, 0600)
	return err
}

func TestCPB1BControllerToOriginalGateHandoff(t *testing.T) {
	for _, family := range []string{"LATENCY_DEGRADATION", "SERVICE_ERROR", "DB_LOCK_CONTENTION", "REDIS_SLOW"} {
		t.Run(family, func(t *testing.T) {
			base, gate := cpB1BInputs(t)
			commands := cpB1BMocks(t, cpB1BUID)
			s, err := production.Load()
			if err != nil {
				t.Fatal(err)
			}
			var auth productionrun.Authorization
			draft := cpB1BRead(t, filepath.Join(base, "..", "day8-b1-h27", "binding-v2", "PRODUCTION-AUTHORIZATION-v2.DRAFT.json"))
			if err := json.Unmarshal(draft, &auth); err != nil {
				t.Fatal(err)
			}
			// Only disposable mock authorization fields change. The historical
			// draft, sealed scientific authority and R4 gate/runtime remain frozen.
			auth.Mode, auth.AuthorizedBy, auth.AuthorizedAt = productionrun.ModeDryRun, "CP-B1B OFFLINE MOCK ONLY", time.Now().UTC()
			controller := cpB1BRead(t, filepath.Join(base, "..", "day8-b1-h27", "bin", "arena-factory-production"))
			auth.Binaries.ArenaProductionSHA256 = cpB1BSHA(controller)
			paramsRaw := cpB1BRead(t, filepath.Join("..", "..", "internal", "factory", "productionrun", "testdata", "r4", "SEALED-PARAMETERS.json"))
			params, err := production.DecodeSealedParameters(paramsRaw, s)
			if err != nil {
				t.Fatal(err)
			}
			build, err := qualification.ExecutableBuild(gate)
			if err != nil {
				t.Fatal(err)
			}
			cohort := canary.Authority{SourceManifestSHA256: strings.Repeat("a", 64), ArenaGateSHA256: cpB1BGateSHA,
				ArenaCtlSHA256: auth.Binaries.ArenaCtlSHA256, RuntimeImageID: auth.Runtime.ArenaImageDigest,
				FrozenDatasets: map[string]map[string]string{"offline-frozen-dataset": {"SHA256SUMS": "mock-unchanged"}}}
			sim := productionrun.NewSim(s, auth.Runtime, cohort)
			receipts := cpB1BCredentials(t, "canonical")
			runner := &cpB1BHandoff{t: t, base: base, family: family, sim: sim,
				gate: &gateRunner{gate: gate, kube: params.Params.KubeContext, prometheus: "http://127.0.0.1:1", grace: time.Second}}
			root := filepath.Join(t.TempDir(), "production-mock")
			c := &productionrun.Controller{Cfg: productionrun.Config{Root: root, Mode: productionrun.ModeDryRun, Sealed: s,
				Runtime: auth.Runtime, Params: &params, Binaries: auth.Binaries, Canary: cohort,
				Reference: factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty}, ReceiptDir: receipts, GateBuild: build,
				Judge: production.WorldJudge{Authority: s.Authority, Runtime: auth.Runtime}, Disk: sim.Disk, PID: os.Getpid(), Host: "CP-B1B-OFFLINE",
				Now: time.Now, After: time.After, Alive: func(campaignrun.LockInfo) bool { return false }, StopAfter: 24},
				Observer: sim, Runner: runner, Evidence: sim}
			raw, err := json.Marshal(auth)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			_, runErr := c.Run(ctx, auth, cpB1BSHA(raw))
			if runErr == nil || !runner.called {
				t.Fatalf("expected isolated gate barrier after controller admission: %v called=%t", runErr, runner.called)
			}
			out := string(runner.gateLog)
			if !strings.Contains(out, "PRODUCTION_EPISODE_VERIFIED") || !strings.Contains(out, "PREFLIGHT_ADMITTED") ||
				!strings.Contains(out, "state: FAILED\n") || !strings.Contains(out, "materialize:") ||
				strings.Contains(out, "QUALIFICATION_REJECTED") || strings.Contains(out, "rejected\t") {
				t.Fatalf("gate interface or canonical admission failed: %v\n%s", runErr, out)
			}
			calls := cpB1BRead(t, commands)
			if !strings.Contains(string(calls), "OFFLINE_ADMISSION_BARRIER") || bytes.Count(calls, []byte("get namespace kube-system")) != 1 {
				t.Fatalf("gate never reached the post-admission external-operation barrier: %s\n%s", calls, out)
			}
			argvRaw := cpB1BRead(t, commands+".argv")
			argv := strings.Split(strings.TrimSuffix(string(argvRaw), "\x00"), "\x00")
			credDir := productionrun.CredentialDir(runner.plan.RunDir)
			want := []string{gate, "run", runner.plan.ScenarioID, credDir, runner.plan.EpisodeID, fmt.Sprint(runner.plan.Seed), runner.plan.FaultIDs[0]}
			// A7-F4: the gate was handed the per-slot copy of exactly the pinned credential.
			id := runner.plan.FaultIDs[0]
			handed := cpB1BRead(t, filepath.Join(credDir, id+".json"))
			if cpB1BSHA(handed) != auth.QualificationReceipts[id] || !bytes.Equal(handed, cpB1BRead(t, filepath.Join(receipts, id+".json"))) {
				t.Fatalf("gate was not handed the pinned credential bytes for %s", id)
			}
			if entries, _ := os.ReadDir(credDir); len(entries) != 1 {
				t.Fatalf("per-slot credential dir holds %d files, want exactly the admitted one", len(entries))
			}
			if fmt.Sprint(argv) != fmt.Sprint(want) {
				t.Fatalf("actual original gate argv differs from handoff: %q want %q", argv, want)
			}
			argvJSON, _ := json.MarshalIndent(argv, "", "  ")
			cpB1BWrite(t, filepath.Join(base, "handoff", family, "ACTUAL-GATE-ARGV.json"), argvJSON, 0600)
			// Compare the derived controller schedule with the exact R4 epoch.
			generated := cpB1BRead(t, runner.plan.Context.ProductionSelection.SchedulePath)
			archived := cpB1BRead(t, filepath.Join(base, "inputs", "SCHEDULE-R4-E0001.json"))
			if !bytes.Equal(generated, archived) {
				t.Fatal("controller changed the executed R4 scientific schedule")
			}
			state, _, err := productionrun.Status(root, productionrun.ModeDryRun)
			if err != nil {
				t.Fatal(err)
			}
			if g := state.Gen(runner.plan.Sequence); g == nil || !g.Closed {
				t.Fatal("controller did not record the deliberately stopped mock handoff")
			}
			cpB1BWrite(t, filepath.Join(base, "logs", "handoff-"+family+"-commands.log"), calls, 0600)
			for _, f := range runner.plan.Files {
				cpB1BWrite(t, filepath.Join(base, "handoff", family, filepath.Base(f.Path)), f.Raw, 0600)
			}
			cpB1BWrite(t, filepath.Join(base, "handoff", family, "MOCK-AUTHORIZATION.json"), raw, 0600)
			cpB1BWrite(t, filepath.Join(base, "handoff", family, "ledger.jsonl"), cpB1BRead(t, filepath.Join(root, "ledger", "E0001.jsonl")), 0600)
			t.Logf("PASS: controller preflight -> original gate argv/targets/context -> exact R4 schedule -> %s EPISODE_PLAN admitted -> offline preparation barrier; %v", family, runErr)
		})
	}
}

// A projection can pass the original hash-only handoff, but cannot pass the
// unchanged executable's EPISODE_PLAN gate. Exercise that executable gate,
// not merely the qualified-directory inspector or the repaired validator.
func TestCPB1BOriginalGateRejectsProjectionPlans(t *testing.T) {
	for _, family := range []string{"LATENCY_DEGRADATION", "SERVICE_ERROR", "DB_LOCK_CONTENTION", "REDIS_SLOW"} {
		t.Run(family, func(t *testing.T) {
			base, gate := cpB1BInputs(t)
			commands := cpB1BMocks(t, cpB1BUID)
			s, err := production.Load()
			if err != nil {
				t.Fatal(err)
			}
			raw := cpB1BRead(t, filepath.Join(base, "inputs", "SCHEDULE-R4-E0001.json"))
			sched, err := production.DecodeSchedule(raw, cpB1BSHA(raw))
			if err != nil {
				t.Fatal(err)
			}
			var seq int64
			for _, slot := range sched.Slots {
				if slot.Fault != nil && slot.Fault.Family == family && slot.Runnable() {
					seq = slot.Sequence
					break
				}
			}
			layout := production.Layout{Root: t.TempDir()}
			cpB1BWrite(t, layout.SchedulePath(sched.Epoch), raw, 0400)
			plan, err := production.BuildSlotPlan(s, sched, cpB1BSHA(raw), layout, seq, factory.QualificationNone, factory.ReferenceSetSelection{Mode: factory.ReferenceSetEmpty})
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range plan.Files {
				cpB1BWrite(t, f.Path, f.Raw, 0400)
			}
			for _, dir := range []string{plan.DQSidecarRoot, plan.ExperimentTruthRoot} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			// The gate loads the per-slot credential directory (A7-F4); put the
			// projections there, as a forged copy would be.
			projections := cpB1BCredentials(t, "projection")
			for _, id := range []string{"F-SERVICE-LATENCY", "F-ERROR-RATE", "F-PG-LOCK-CONTENTION", "F-REDIS-LATENCY"} {
				cpB1BWrite(t, filepath.Join(productionrun.CredentialDir(plan.RunDir), id+".json"), cpB1BRead(t, filepath.Join(projections, id+".json")), 0400)
			}
			runner := &gateRunner{gate: gate, kube: "kind-arena-day6", prometheus: "http://127.0.0.1:1", grace: time.Second}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := runner.Run(ctx, plan); err == nil {
				t.Fatal("original gate admitted compact evidence as an executable credential")
			}
			out := cpB1BRead(t, filepath.Join(plan.RunDir, "arena-gate-run.log"))
			calls := cpB1BRead(t, commands)
			if !bytes.Contains(out, []byte("QUALIFICATION_REJECTED")) || bytes.Contains(calls, []byte("docker image inspect")) {
				t.Fatalf("projection plan did not fail before world preparation:\n%s\n%s", out, calls)
			}
			cpB1BWrite(t, filepath.Join(base, "logs", "projection-plan-"+family+".log"), out, 0600)
			cpB1BWrite(t, filepath.Join(base, "logs", "projection-plan-"+family+"-commands.log"), calls, 0600)
			t.Logf("PASS: original executable EPISODE_PLAN rejects %s projection before world preparation", family)
		})
	}
}
