package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

var loopFixture = filepath.Join("..", "..", "internal", "odysrec", "testdata", "liveloop-test-fixture")

// TestLiveLoopRouteConforms: the live loop's records of a campaign (the odysrec TEST FIXTURE: an ended episode with an
// executed restart, a running one) are served LIVE_NOT_VERIFIED in the shape openapi.yaml declares, the executed
// decision labelled LIVE from the verified connector journal of --connector-state, and nothing else served LIVE.
func TestLiveLoopRouteConforms(t *testing.T) {
	store, err := brainplane.Open(testkit.Bundle(t, synth.Default), true)
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(store, nil, httpx.DefaultLimits, testkit.Hosts)
	l, err := liveObservations(filepath.Join(loopFixture, "live"), false)
	if err != nil || l == nil {
		t.Fatal(err)
	}
	store.SetLiveObservations(l)
	state, _ := filepath.Abs(filepath.Join(loopFixture, "connector-state"))
	lr, err := liveRemediation("", state, false, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	store.SetLiveRemediation(lr)
	e := getODYS(t, h, "/api/v1/brain/odys/live", "EnvODYSLive")
	var set brainplane.LiveSet
	if err := json.Unmarshal(e.Data, &set); err != nil || e.State != "LIVE_NOT_VERIFIED" || len(set.Episodes) != 2 || len(set.Observations) != 4 {
		t.Fatalf("%s %+v %v", e.State, set, err)
	}
	var labels []string
	for _, o := range set.Observations {
		if o.Execution != nil {
			labels = append(labels, o.EpisodeRef+"/"+o.Execution.Label)
		}
	}
	if strings.Join(labels, ",") != "ep-0a0a0a0a0a0a0a0a0a0a/LIVE" {
		t.Fatalf("execution labels %v", labels)
	}
	if _, err := liveObservations(filepath.Join(loopFixture, "live"), true); err == nil {
		t.Fatal("--live-observations accepted in release mode")
	}
}

// A campaign's live root that the live loop has not written yet (`odys ui` started before the first episode) is
// accepted when the campaign directory exists; a path whose parent does not exist is refused.
func TestLiveObservationsFlagAcceptsALiveRootNotWrittenYet(t *testing.T) {
	campaign := t.TempDir()
	l, err := liveObservations(filepath.Join(campaign, "live"), false)
	if err != nil || l == nil || len(l.Set().Observations) != 0 {
		t.Fatalf("%+v %v", l, err)
	}
	err = run([]string{"--bundle", testkit.Bundle(t, synth.Default), "--allow-synthetic", "--addr", "127.0.0.1:0",
		"--live-observations", filepath.Join(campaign, "absent", "live")}, &discard{})
	if err == nil || !strings.Contains(err.Error(), "parent") {
		t.Fatalf("a live root without its campaign: %v", err)
	}
}

// writeProducer writes a stand-in for the odys entry point: `govern operations --state S --out O` copies the
// liveops TEST FIXTURE to O (or fails when the file "fail" exists beside it) and counts its runs.
func writeProducer(t *testing.T) (program, dir string) {
	t.Helper()
	dir = t.TempDir()
	fixture, _ := filepath.Abs(filepath.Join("..", "..", "internal", "odysrec", "testdata", "liveops-test-fixture"))
	program = filepath.Join(dir, "odys")
	script := `#!/bin/sh
set -eu
[ "$1 $2 $3" = "govern operations --state" ] && [ "$5" = --out ] || exit 64
echo run >> "` + dir + `/runs"
[ ! -e "` + dir + `/fail" ] || { echo "REFUSED: the ledger does not verify" >&2; exit 3; }
[ ! -e "$6" ] || { echo "REFUSED: $6 exists: a projection is written once, to a new directory" >&2; exit 3; }
mkdir "$6" && cp -R "` + fixture + `/." "$6/"
`
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return program, dir
}

func runs(t *testing.T, dir string) int {
	b, _ := os.ReadFile(filepath.Join(dir, "runs"))
	return strings.Count(string(b), "run")
}

// The operations of the persistent live governance state are produced while the route is asked, at most once per
// interval, verified like --live-operations, and a failed produce keeps the latest verified output.
func TestLiveOperationsAreProducedAgainWhileTheEpisodeRuns(t *testing.T) {
	program, dir := writeProducer(t)
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, governanceLedger), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(t.TempDir(), "ops")
	// a projection an earlier server left behind is not this server's
	if err := os.MkdirAll(filepath.Join(work, "ops-000001"), 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(work, "ops-000001", "LIVE-OPERATIONS.jsonl"), []byte("stale\n"), 0o600)
	src, err := liveOperations(liveOpsConfig{state: state, producer: program, work: work})
	if err != nil {
		t.Fatal(err)
	}
	p := src.(*opsProducer)
	now := time.Now()
	p.now = func() time.Time { return now }
	set, err := p.Current()
	if err != nil || len(set.Operations) != 2 || runs(t, dir) != 1 {
		t.Fatalf("the first projection: %+v %v (%d runs)", set, err, runs(t, dir))
	}
	// within the interval nothing runs again
	if _, err := p.Current(); err != nil || runs(t, dir) != 1 {
		t.Fatalf("ran within the interval: %d", runs(t, dir))
	}
	now = now.Add(opsRefreshEvery)
	_, _ = p.Current()
	p.wait()
	if runs(t, dir) != 2 {
		t.Fatalf("not produced again: %d", runs(t, dir))
	}
	if ents, _ := os.ReadDir(work); len(ents) != 1 || ents[0].Name() != "ops-000002" {
		t.Fatalf("the earlier projection is kept: %v", ents)
	}
	// a produce that fails keeps the latest verified output
	_ = os.WriteFile(filepath.Join(dir, "fail"), nil, 0o600)
	now = now.Add(opsRefreshEvery)
	_, _ = p.Current()
	p.wait()
	set, err = p.Current()
	if err != nil || len(set.Operations) != 2 || runs(t, dir) != 3 {
		t.Fatalf("after a failed produce: %+v %v", set, err)
	}

	// served through the route, conforming to openapi.yaml
	store, err := brainplane.Open(testkit.Bundle(t, synth.Default), true)
	if err != nil {
		t.Fatal(err)
	}
	store.SetLiveOperationsSource(p)
	e := getODYS(t, Handler(store, nil, httpx.DefaultLimits, testkit.Hosts), "/api/v1/brain/odys/live-operations", "EnvODYSLiveOperations")
	var got providers.LiveOperationSet
	if err := json.Unmarshal(e.Data, &got); err != nil || e.State != "LIVE_NOT_VERIFIED" || len(got.Operations) != 2 {
		t.Fatalf("%s %+v %v", e.State, got, err)
	}
}

// A governance state that has governed nothing yet holds no operations (the producer is not run); a producer that
// never succeeds leaves the route UNAVAILABLE; the configurations that cannot be one source are refused.
func TestLiveOperationsStateConfiguration(t *testing.T) {
	program, dir := writeProducer(t)
	src, err := liveOperations(liveOpsConfig{state: t.TempDir(), producer: program, work: filepath.Join(t.TempDir(), "w")})
	if err != nil {
		t.Fatal(err)
	}
	if set, err := src.Current(); err != nil || len(set.Operations) != 0 || runs(t, dir) != 0 {
		t.Fatalf("no ledger yet: %+v %v %d", set, err, runs(t, dir))
	}

	_ = os.WriteFile(filepath.Join(dir, "fail"), nil, 0o600)
	state := t.TempDir()
	_ = os.WriteFile(filepath.Join(state, governanceLedger), []byte("{}\n"), 0o600)
	src, err = liveOperations(liveOpsConfig{state: state, producer: program, work: filepath.Join(t.TempDir(), "w")})
	if err != nil {
		t.Fatal(err)
	}
	store, _ := brainplane.Open(testkit.Bundle(t, synth.Default), true)
	store.SetLiveOperationsSource(src)
	e := getODYS(t, Handler(store, nil, httpx.DefaultLimits, testkit.Hosts), "/api/v1/brain/odys/live-operations", "EnvODYSLiveOperations")
	if e.State != "UNAVAILABLE" {
		t.Fatalf("never produced: %s", e.State)
	}

	fixture := filepath.Join("..", "..", "internal", "odysrec", "testdata", "liveops-test-fixture")
	for name, c := range map[string]liveOpsConfig{
		"release":          {state: state, producer: program, release: true},
		"both sources":     {static: fixture, state: state, producer: program},
		"no producer":      {state: state},
		"producer alone":   {producer: program},
		"relative state":   {state: "relative", producer: program},
		"absent state":     {state: filepath.Join(t.TempDir(), "absent"), producer: program},
		"not a program":    {state: state, producer: state},
		"static, release":  {static: fixture, release: true},
		"relative program": {state: state, producer: "odys"},
	} {
		if _, err := liveOperations(c); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if s, err := liveOperations(liveOpsConfig{static: fixture}); err != nil || s == nil {
		t.Fatalf("a fixed output: %v", err)
	}
}
