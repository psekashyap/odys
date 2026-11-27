package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/canary"
)

func writeConfig(t *testing.T, mutate func(*Config)) (string, Config) {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(src, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.go"), []byte("package a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, _ := sha256File(filepath.Join(src, "a.go"))
	manifest := filepath.Join(dir, "SOURCE-MANIFEST.txt")
	if err := os.WriteFile(manifest, []byte(sum+"  a.go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	limits := canary.DefaultLimits()
	cfg := Config{
		Schema: ConfigSchema, SourceRoot: src, SourceManifestPath: manifest,
		KubeContext: "kind-none", WorldNamespaceRE: "^arena-(d6|ep)-",
		LatchPath: filepath.Join(dir, "STOP"), LedgerPath: filepath.Join(dir, "ledger.jsonl"),
		ArenaGatePath: filepath.Join(dir, "missing-gate"), ArenaCtlPath: filepath.Join(dir, "missing-ctl"),
		RuntimeImageRef: "arena-runtime:none", OldCampaignPausedMarker: filepath.Join(dir, "PAUSED"),
		Limits: limits,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	raw, _ := json.Marshal(cfg)
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	return path, cfg
}

func TestConfigRefusesUnsafeLimits(t *testing.T) {
	for name, m := range map[string]func(*Config){
		"two worlds":  func(c *Config) { c.Limits.MaxConcurrentWorlds = 2 },
		"no duration": func(c *Config) { c.Limits.MaxEpisodeDuration = 0 },
		"no latch":    func(c *Config) { c.LatchPath = "" },
		"bad regex":   func(c *Config) { c.WorldNamespaceRE = "(" },
		"schema":      func(c *Config) { c.Schema = "x" },
	} {
		path, _ := writeConfig(t, m)
		if _, err := loadConfig(path); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}

func TestRunNeedsHumanAuthorization(t *testing.T) {
	path, _ := writeConfig(t, nil)
	var out bytes.Buffer
	err := run(context.Background(), []string{"run", "-config", path, "-plan", "/nonexistent"}, &out)
	if err == nil || !strings.Contains(err.Error(), "authorized-by") {
		t.Fatalf("run without authorization: %v", err)
	}
}

// Without a reachable cluster, binaries or image, a check fails closed.
func TestCheckFailsClosedWhenItCannotObserve(t *testing.T) {
	path, _ := writeConfig(t, nil)
	var out bytes.Buffer
	if err := run(context.Background(), []string{"check", "-config", path}, &out); err == nil {
		t.Fatalf("an unobservable environment passed:\n%s", out.String())
	}
	if !strings.Contains(out.String(), canary.ViolationObservationFailed) {
		t.Fatalf("no OBSERVATION_FAILED in\n%s", out.String())
	}
}

func TestSourceMutationAndMissingEvidenceAreDetected(t *testing.T) {
	_, cfg := writeConfig(t, nil)
	p := &hostProbe{cfg: cfg}
	if bad := p.verifySource(); bad != "" {
		t.Fatalf("clean source reported %q", bad)
	}
	if err := os.WriteFile(filepath.Join(cfg.SourceRoot, "a.go"), []byte("package b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if bad := p.verifySource(); bad != "a.go" {
		t.Fatalf("mutated source reported %q", bad)
	}

	ev := p.evidence(canary.Candidate{EpisodeID: "ep-x", RunDir: t.TempDir(), ContextPath: "/nonexistent"})
	o := canary.Observation{At: time.Now(), Phase: canary.PhasePostflight, Evidence: ev}
	vs := canary.Evaluate(canary.Authority{}, canary.DefaultLimits(), o)
	have := map[string]bool{}
	for _, v := range vs {
		have[v.Code] = true
	}
	if !have[canary.ViolationArchiveFinalization] || !have[canary.ViolationSidecarProduction] {
		t.Fatalf("missing evidence not flagged: %v", vs)
	}
}

// D7-FV4-009: arena-gate's private world-artifact recorder creates only
// <ARENA_WORLD_ARTIFACT_ROOT>/worlds, never its parents (as do the
// telemetry, log and proof recorders under their roots). The repaired
// Phase-0 canary's first episode failed with "record private world artifact
// failed" because the runner created only the run directory. The fake gate
// creates each recorder's subdirectory without parents, as the recorders do.
func TestGateRunnerCreatesTheEvidenceRootsArenaGateWritesUnder(t *testing.T) {
	dir := t.TempDir()
	gate := filepath.Join(dir, "arena-gate")
	script := "#!/bin/sh\nset -e\n" +
		"for r in \"$ARENA_WORLD_ARTIFACT_ROOT\" \"$ARENA_EPISODE_TELEMETRY_ROOT\" \"$ARENA_EPISODE_LOG_ROOT\" \"$ARENA_EPISODE_PROOF_ROOT\"; do\n" +
		"  test -n \"$r\"\n  mkdir \"$r/sub\"\ndone\n"
	if err := os.WriteFile(gate, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	r := &gateRunner{cfg: Config{ArenaGatePath: gate, KubeContext: "kind-test", PrometheusURL: "http://127.0.0.1:1",
		Limits: canary.Limits{CleanupGrace: time.Second}}}
	cand := canary.Candidate{ID: "C1", EpisodeID: "ep-0123456789abcdef0123", Scenario: "E1", Seed: 1,
		TargetsPath: filepath.Join(dir, "targets.json"), ContextPath: filepath.Join(dir, "ctx.json"), RunDir: filepath.Join(dir, "run")}
	if err := r.Run(context.Background(), cand); err != nil {
		log, _ := os.ReadFile(filepath.Join(cand.RunDir, "arena-gate-run.log"))
		t.Fatalf("the gate could not write under its evidence roots: %v: %s", err, log)
	}
	for _, root := range []string{"world-artifacts", "telemetry", "logs", "proof"} {
		if info, err := os.Stat(filepath.Join(cand.RunDir, root)); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Fatalf("evidence root %s: %v %v", root, info, err)
		}
	}

	// A run directory is still never reused.
	if err := r.Run(context.Background(), cand); err == nil || !strings.Contains(err.Error(), "must not exist yet") {
		t.Fatalf("a reused run dir was accepted: %v", err)
	}
}
