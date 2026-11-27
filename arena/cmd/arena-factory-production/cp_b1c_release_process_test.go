package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/campaignrun"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// These tests execute the release controller's actual CLI and original gate
// processes. Every infrastructure command is replaced inside the networkless
// disposable container; no production path is mounted or used as an output.
func cpB1CInputs(t *testing.T) (string, string) {
	t.Helper()
	base := os.Getenv("ARENA_CP_B1C_EVIDENCE")
	if base == "" {
		t.Skip("CP-B1C clean release fixture not supplied")
	}
	if os.Getenv("ARENA_CP_B1C_ISOLATED") != "1" {
		t.Fatal("release process tests require isolated runner")
	}
	if _, err := os.Stat("/var/run/docker.sock"); !os.IsNotExist(err) {
		t.Fatal("host Docker socket must be absent")
	}
	controller := filepath.Join(base, "build-a", "arena-factory-production")
	b, err := qualification.ExecutableBuild(controller)
	if err != nil {
		t.Fatal(err)
	}
	var source struct {
		Commit string `json:"source_commit"`
	}
	if err := json.Unmarshal(cpB1BRead(t, filepath.Join(base, "SOURCE-IDENTITY.json")), &source); err != nil {
		t.Fatal(err)
	}
	if b.VCSModified || b.VCSRevision != source.Commit || b.GoVersion != "go1.22.12" || b.VCSRevision == "046c0d82ac2904d63b0921e0694a1d8327a0ab84" {
		t.Fatalf("controller is not the clean distinct release source: %+v commit=%s", b, source.Commit)
	}
	gate, err := qualification.ExecutableBuild(filepath.Join(base, "inputs", "bin", "arena-gate"))
	if err != nil || gate.ExecutableSHA256 != cpB1BGateSHA || gate.VCSModified || gate.VCSRevision != "046c0d82ac2904d63b0921e0694a1d8327a0ab84" {
		t.Fatalf("original gate identity changed: %+v %v", gate, err)
	}
	t.Logf("actual clean controller %+v; unchanged original gate %+v", b, gate)
	return base, controller
}

func cpB1CMockCommands(t *testing.T, base string, rc RunConfig) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "commands.log")
	nodes := `{"items":[{"metadata":{"name":"arena-day6-control-plane"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"arena-day6-worker"},"status":{"conditions":[{"type":"Ready","status":"True"}]}},{"metadata":{"name":"arena-day6-worker2"},"status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`
	image := fmt.Sprintf(`[{"Id":%q,"Config":{"Labels":{"org.opencontainers.image.revision":"046c0d82ac2904d63b0921e0694a1d8327a0ab84"}},"RepoDigests":[%q]}]`, rc.Runtime.ArenaImageDigest, rc.Host.RuntimeImageRef)
	script := fmt.Sprintf(`#!/bin/sh
parent=$(/usr/bin/tr '\000' '\n' < "/proc/$PPID/cmdline" | /usr/bin/head -n 1)
printf '%%s parent=%%s %%s\n' "${0##*/}" "$parent" "$*" >> '%s'
case "${0##*/}:$*" in
 'kubectl:--context kind-arena-day6 get namespaces -o json') printf '%%s' '{"items":[]}' ;;
 'kubectl:--context kind-arena-day6 get nodes -o json') printf '%%s' '%s' ;;
 'kubectl:--context kind-arena-day6 get namespace kube-system -o jsonpath={.metadata.uid}')
   if [ "${parent##*/}" = arena-gate ]; then /bin/cat "/proc/$PPID/cmdline" > '%s.gate-argv'; fi
   printf '%%s' '%s' ;;
 'docker:exec arena-day6-'*' cat /proc/sys/fs/inotify/max_user_instances') printf '1024\n' ;;
 'docker:exec arena-day6-'*' ctr -n k8s.io images list') printf '%%s TYPE %%s\n' '%s' '%s' ;;
 'docker:image inspect '* )
   if [ "${parent##*/}" = arena-gate ]; then printf 'OFFLINE_POST_ADMISSION_BARRIER\n' >> '%s'; exit 73; fi
   printf '%%s' '%s' ;;
 *) printf 'OFFLINE_DENIED\n' >> '%s'; exit 73 ;;
esac
`, log, nodes, log, cpB1BUID, rc.Host.RuntimeImageRef, rc.Runtime.ArenaImageDigest, log, image, log)
	for _, name := range []string{"kubectl", "docker", "kind", "helm"} {
		cpB1BWrite(t, filepath.Join(dir, name), []byte(script), 0700)
	}
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	t.Setenv("ARENA_QUALIFY_KUBECTL", filepath.Join(dir, "kubectl"))
	t.Setenv("KUBECONFIG", filepath.Join(dir, "absent-kubeconfig"))
	return log
}

func cpB1CFixture(t *testing.T, base, controller string) (RunConfig, productionrun.Authorization, production.Sealed, *production.SealedParametersFile) {
	t.Helper()
	s, err := production.Load()
	if err != nil {
		t.Fatal(err)
	}
	var rc RunConfig
	if err := json.Unmarshal(cpB1BRead(t, filepath.Join(base, "inputs", "ORIGINAL-RUN-CONFIG.json")), &rc); err != nil {
		t.Fatal(err)
	}
	var auth productionrun.Authorization
	if err := json.Unmarshal(cpB1BRead(t, filepath.Join(base, "..", "day8-b1-h27", "binding-v2", "PRODUCTION-AUTHORIZATION-v2.DRAFT.json")), &auth); err != nil {
		t.Fatal(err)
	}
	rc.Root = filepath.Join(t.TempDir(), "OFFLINE-LIVE-MODE-FIXTURE")
	rc.ParamsPath = filepath.Join(base, "inputs", "SEALED-PARAMETERS.json")
	rc.ReceiptDir = filepath.Join(base, "inputs", "canonical-credentials")
	rc.Binaries.ArenaProductionSHA256 = cpB1BSHA(cpB1BRead(t, controller))
	auth.Binaries = rc.Binaries
	auth.AuthorizedBy, auth.AuthorizedAt = "CP-B1C OFFLINE PROCESS FIXTURE ONLY", time.Now().UTC()
	rc.Host.ArenaGatePath, rc.Host.ArenaCtlPath = filepath.Join(base, "inputs", "bin", "arena-gate"), filepath.Join(base, "inputs", "bin", "arena-ctl")
	rc.Host.SourceRoot, rc.Host.SourceManifestPath = filepath.Join(base, "inputs", "r4-source"), filepath.Join(base, "inputs", "SOURCE-MANIFEST-R4.txt")
	// Only disposable frozen-dataset and paused-marker observations are mocked.
	// The proposed release config retains the original full frozen authority.
	frozen := t.TempDir()
	frozenRaw := []byte("CP-B1C disposable frozen observation fixture\n")
	cpB1BWrite(t, filepath.Join(frozen, "marker"), frozenRaw, 0400)
	rc.Host.FrozenDatasetDirs = map[string]string{"offline-fixture": frozen}
	rc.Authority.FrozenDatasets = map[string]map[string]string{"offline-fixture": {"marker": cpB1BSHA(frozenRaw)}}
	rc.Host.OldCampaignPausedMarker = filepath.Join(t.TempDir(), "STOP")
	cpB1BWrite(t, rc.Host.OldCampaignPausedMarker, []byte("OFFLINE PAUSED\n"), 0400)
	rc.Host.OldCampaignDir, rc.Host.ProtectedRoots = "", nil
	rc.Host.DiskPath = "/src"
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(ready.Close)
	rc.Host.PrometheusURL = ready.URL
	params, err := production.DecodeSealedParameters(cpB1BRead(t, rc.ParamsPath), s)
	if err != nil {
		t.Fatal(err)
	}
	return rc, auth, s, &params
}

func cpB1CRunProcess(t *testing.T, base, controller, label string, rc RunConfig, auth productionrun.Authorization) ([]byte, error) {
	t.Helper()
	rcRaw, _ := json.Marshal(rc)
	authRaw, _ := json.Marshal(auth)
	input := t.TempDir()
	cpB1BWrite(t, filepath.Join(input, "config.json"), rcRaw, 0400)
	cpB1BWrite(t, filepath.Join(input, "auth.json"), authRaw, 0400)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, controller, "run", "-config", filepath.Join(input, "config.json"), "-authorization", filepath.Join(input, "auth.json"), "-authorization-sha", cpB1BSHA(authRaw), "-authorized-by", auth.AuthorizedBy)
	out, err := cmd.CombinedOutput()
	cpB1BWrite(t, filepath.Join(base, "logs", label+"-controller.log"), out, 0600)
	cpB1BWrite(t, filepath.Join(base, "fixtures", label, "MOCK-CONFIG.json"), rcRaw, 0600)
	cpB1BWrite(t, filepath.Join(base, "fixtures", label, "MOCK-AUTHORIZATION.json"), authRaw, 0600)
	return out, err
}

func TestCPB1CCleanControllerOriginalGateProcesses(t *testing.T) {
	for _, family := range []string{"LATENCY_DEGRADATION", "SERVICE_ERROR", "DB_LOCK_CONTENTION", "REDIS_SLOW"} {
		t.Run(family, func(t *testing.T) {
			base, controller := cpB1CInputs(t)
			rc, auth, s, params := cpB1CFixture(t, base, controller)
			commands := cpB1CMockCommands(t, base, rc)
			raw := cpB1BRead(t, filepath.Join(base, "..", "day8-cp-b1b", "inputs", "SCHEDULE-R4-E0001.json"))
			sched, err := production.DecodeSchedule(raw, cpB1BSHA(raw))
			if err != nil {
				t.Fatal(err)
			}
			var seq int64
			for _, sl := range sched.Slots {
				if sl.Runnable() && sl.Fault != nil && sl.Fault.Family == family {
					seq = sl.Sequence
					break
				}
			}
			// Prior slots are created solely by the mock Sim. Its local LIVE-mode
			// ledger lets the actual CLI run exactly the target family next.
			sim := productionrun.NewSim(s, rc.Runtime, rc.Authority)
			sim.Roots = map[string]string{}
			build, err := qualification.ExecutableBuild(rc.Host.ArenaGatePath)
			if err != nil {
				t.Fatal(err)
			}
			prefix := &productionrun.Controller{Cfg: productionrun.Config{Root: rc.Root, Mode: productionrun.ModeLive,
				Sealed: s, Runtime: rc.Runtime, Params: params, Binaries: rc.Binaries, Canary: rc.Authority, Reference: rc.Reference,
				ReceiptDir: rc.ReceiptDir, GateBuild: build, Judge: production.WorldJudge{Authority: s.Authority, Runtime: rc.Runtime}, Disk: sim.Disk,
				PID: os.Getpid(), Host: "OFFLINE FIXTURE", Now: sim.Clock.Now, After: sim.After,
				Alive: func(campaignrun.LockInfo) bool { return false }, StopAfter: int(seq - 1)}, Observer: sim, Runner: sim, Evidence: sim}
			authRaw, _ := json.Marshal(auth)
			if _, err := prefix.Run(context.Background(), auth, cpB1BSHA(authRaw)); err != nil {
				t.Fatal("mock prefix", err)
			}
			auth.FirstSequence = seq
			out, err := cpB1CRunProcess(t, base, controller, family, rc, auth)
			if err == nil || !bytes.Contains(out, []byte("H27 EPISODE_RUNNER_FAILED")) {
				t.Fatalf("expected post-admission mock barrier: %v\n%s", err, out)
			}
			plan, err := production.BuildSlotPlan(s, sched, cpB1BSHA(raw), production.Layout{Root: rc.Root}, seq, factory.QualificationNone, rc.Reference)
			if err != nil {
				t.Fatal(err)
			}
			gateOut := cpB1BRead(t, filepath.Join(plan.RunDir, "arena-gate-run.log"))
			calls := cpB1BRead(t, commands)
			if !bytes.Contains(gateOut, []byte("PRODUCTION_EPISODE_VERIFIED")) || !bytes.Contains(gateOut, []byte("PREFLIGHT_ADMITTED")) ||
				!bytes.Contains(gateOut, []byte("state: FAILED\n")) || !bytes.Contains(gateOut, []byte("materialize:")) ||
				bytes.Contains(gateOut, []byte("QUALIFICATION_REJECTED")) || !bytes.Contains(calls, []byte("OFFLINE_POST_ADMISSION_BARRIER")) {
				t.Fatalf("original gate failed compatibility before the required boundary:\n%s\n%s", gateOut, calls)
			}
			argv := strings.Split(strings.TrimSuffix(string(cpB1BRead(t, commands+".gate-argv")), "\x00"), "\x00")
			want := []string{rc.Host.ArenaGatePath, "run", plan.ScenarioID, rc.ReceiptDir, plan.EpisodeID, strconv.FormatInt(plan.Seed, 10), plan.FaultIDs[0]}
			if strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
				t.Fatalf("wrong gate handoff argv: %q", argv)
			}
			st, _, err := productionrun.Status(rc.Root, productionrun.ModeLive)
			if err != nil || st.Gen(seq) == nil || !st.Gen(seq).Closed || st.Unresolved == nil || st.Unresolved.Rule != "H27" {
				t.Fatalf("mock barrier ledger state mismatch: %v %+v", err, st)
			}
			cpB1BWrite(t, filepath.Join(base, "logs", family+"-gate.log"), gateOut, 0600)
			cpB1BWrite(t, filepath.Join(base, "logs", family+"-commands.log"), calls, 0600)
			argvJSON, _ := json.MarshalIndent(argv, "", "  ")
			cpB1BWrite(t, filepath.Join(base, "fixtures", family, "ACTUAL-GATE-ARGV.json"), argvJSON, 0600)
			cpB1BWrite(t, filepath.Join(base, "fixtures", family, "MOCK-LEDGER.jsonl"), cpB1BRead(t, filepath.Join(rc.Root, "ledger", "E0001.jsonl")), 0600)
			t.Logf("PASS actual clean controller CLI -> unchanged R4 gate -> %s credential and EPISODE_PLAN admission -> mock preparation barrier at P%06d", family, seq)
		})
	}
}

func TestCPB1CReleaseIdentityInvariantsFailClosed(t *testing.T) {
	for _, name := range []string{"historical-stop", "new-root-first-four", "wrong-controller-pin", "wrong-runtime", "unsigned-draft"} {
		t.Run(name, func(t *testing.T) {
			base, controller := cpB1CInputs(t)
			rc, auth, _, _ := cpB1CFixture(t, base, controller)
			commands := cpB1CMockCommands(t, base, rc)
			want := ""
			switch name {
			case "historical-stop":
				cpB1BWrite(t, filepath.Join(rc.Root, "control", "STOP"), cpB1BRead(t, filepath.Join(base, "inputs", "ORIGINAL-STOP.json")), 0444)
				cpB1BWrite(t, filepath.Join(rc.Root, "ledger", "E0001.jsonl"), cpB1BRead(t, filepath.Join(base, "inputs", "ORIGINAL-LEDGER-E0001.jsonl")), 0444)
				want = "STOP latch"
			case "new-root-first-four":
				auth.FirstSequence = 4
				want = "a new authorization starts at the next slot P000001, not P000004"
			case "wrong-controller-pin":
				auth.Binaries.ArenaProductionSHA256 = strings.Repeat("0", 64)
				want = "binaries"
			case "wrong-runtime":
				auth.Runtime.GeneratorSHA = strings.Repeat("0", 40)
				want = "runtime"
			case "unsigned-draft":
				auth.AuthorizedBy, auth.AuthorizedAt = "", time.Time{}
				want = "run needs -authorized-by"
			}
			out, err := cpB1CRunProcess(t, base, controller, name, rc, auth)
			if err == nil || !bytes.Contains(out, []byte(want)) {
				t.Fatalf("invariant not refused: %v want %q\n%s", err, want, out)
			}
			if raw, err := os.ReadFile(commands); err == nil && bytes.Contains(raw, []byte("parent="+rc.Host.ArenaGatePath)) {
				t.Fatal("invalid authorization invoked original gate")
			}
			if ledger, err := os.ReadFile(filepath.Join(rc.Root, "ledger", "E0001.jsonl")); err == nil && name != "historical-stop" && bytes.Contains(ledger, []byte(`"kind":"EPISODE_START"`)) {
				t.Fatal("invalid authorization consumed a slot")
			}
			t.Logf("PASS preserved invariant: %s: %s", name, out)
		})
	}
}
