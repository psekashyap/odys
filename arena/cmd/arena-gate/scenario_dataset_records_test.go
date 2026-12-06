package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

// A malformed catalogue request, or one missing any durable root including
// the dataset directory, is refused before any cluster access.
func TestScenarioCommandValidatesBeforeTouchingAnything(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "receipts")
	for name, c := range map[string]struct {
		args []string
		deps func(*bool) deps
		want string
	}{
		"unknown scenario":   {[]string{"scenario", "S-NOPE", dir, "ep-1", "1"}, func(b *bool) deps { return gateBDeps(t, b) }, "unknown catalogue scenario"},
		"reference id":       {[]string{"scenario", "E1", dir, "ep-1", "1"}, func(b *bool) deps { return gateBDeps(t, b) }, "unknown catalogue scenario"},
		"bad seed":           {[]string{"scenario", "S-HEALTHY", dir, "ep-1", "x"}, func(b *bool) deps { return gateBDeps(t, b) }, "seed"},
		"no dataset dir":     {[]string{"scenario", "S-HEALTHY", dir, "ep-1", "1"}, func(b *bool) deps { return testDeps(t, b) }, EnvDatasetDir},
		"run no dataset dir": {[]string{"run", "E1", dir, "ep-1", "1"}, func(b *bool) deps { return testDeps(t, b) }, EnvDatasetDir},
	} {
		var called bool
		code, out, errOut := invoke(t, c.deps(&called), c.args...)
		if code != exitUsage || out != "" || called || !strings.Contains(errOut, c.want) {
			t.Errorf("%s: exit %d stdout %q stderr %q resolver %v", name, code, out, errOut, called)
		}
	}
	for _, args := range [][]string{{"scenario"}, {"scenario", "S-HEALTHY", dir, "ep-1"}, {"corpus"}, {"corpus", "a", "b"}} {
		var called bool
		if code, out, _ := invoke(t, testDeps(t, &called), args...); code != exitUsage || out != "" || called {
			t.Errorf("%v: exit %d stdout %q", args, code, out)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("receipt directory created for a refused request")
	}
}

func TestEarlyFailuresAreDurableNotTrainableRecords(t *testing.T) {
	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}

	p := episodeharness.DefaultPhasePolicy
	start := time.Date(2026, 9, 26, 20, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Second)

	cases := []struct {
		id, reason string
	}{
		{"ep-capacity", "capacity rejection before materialization"},
		{"ep-readiness", "semantic readiness timeout"},
		{"ep-async", "async qualification failed: HTTP 503"},
	}

	for _, tc := range cases {
		dir := t.TempDir()

		a := admission{
			label: label{
				catalogueID:      "S-HEALTHY",
				catalogueVersion: 1,
				healthy:          true,
			},
			scenario: sc,
			result: episodeharness.Result{
				State: episode.EpisodeFailed,
				Phases: episodeharness.PhaseReport{
					PolicyVersion: p.Version,
					PolicyDigest:  p.Digest(),
				},
			},
			runErr:       errors.New(tc.reason),
			cleanupState: cleanupDestroyedNoEnvelope,
			seed:         3,
			episodeID:    tc.id,
			attemptStart: start,
			attemptEnd:   end,
			phases:       p,
		}

		var out, errOut strings.Builder
		if code := admit(a, dir, &out, &errOut); code != exitOK {
			t.Fatalf("%s: admit=%d stderr=%q", tc.id, code, errOut.String())
		}

		path := filepath.Join(dir, tc.id+".json")
		m, err := dataset.Read(path)
		if err != nil {
			t.Fatal(err)
		}

		if m.EpisodeID != tc.id ||
			m.Decision.Disposition != dataset.NotTrainable {
			t.Fatalf("%s: manifest=%+v", tc.id, m)
		}

		if m.Phases == nil ||
			!m.Phases.EpisodeStart.Equal(start) ||
			!m.Phases.EpisodeEnd.Equal(end) ||
			m.Phases.EpisodeDurationNS != int64(end.Sub(start)) {
			t.Fatalf("%s: terminal interval=%+v", tc.id, m.Phases)
		}

		if m.Phases.Baseline != nil ||
			m.Phases.Observation != nil ||
			len(m.Phases.Faults) != 0 {
			t.Fatalf("%s: fabricated scientific phases=%+v", tc.id, m.Phases)
		}

		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		if !strings.Contains(string(raw), tc.reason) {
			t.Fatalf("%s: failure reason missing", tc.id)
		}
	}
}

// An unfinalized run (here: refused before any stage) is recorded
// NOT_TRAINABLE with reasons, and the corpus never lists it.
func TestUnarchivedRunIsRecordedNotTrainable(t *testing.T) {
	dir := t.TempDir()
	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	a := admission{
		label:    label{catalogueID: "S-HEALTHY", catalogueVersion: 1, healthy: true},
		scenario: sc, result: episodeharness.Result{EpisodeID: "ep-0c0c", State: episode.EpisodeFailed},
		runErr: episodeharness.ErrRunner, cleanupState: cleanupDestroyedNoEnvelope, seed: 3,
	}
	var o, e strings.Builder
	if code := admit(a, dir, &o, &e); code != exitOK {
		t.Fatalf("admit: %d %s", code, e.String())
	}
	if !strings.Contains(o.String(), "dataset\tNOT_TRAINABLE") || !strings.Contains(o.String(), string(dataset.ReasonArchiveIncomplete)) {
		t.Fatalf("stdout %q", o.String())
	}
	m, err := dataset.Read(filepath.Join(dir, "ep-0c0c.json"))
	if err != nil || m.Decision.Disposition != dataset.NotTrainable || m.CleanupState != cleanupDestroyedNoEnvelope || m.EpisodeSeed != 3 {
		t.Fatalf("manifest %+v %v", m, err)
	}
	o.Reset()
	if code := corpus(dir, t.TempDir(), &o, &e); code != exitOK || !strings.Contains(o.String(), "corpus\ttrainable=0\texcluded=1") ||
		strings.Contains(o.String(), "trainable\tep-0c0c") {
		t.Fatalf("corpus %d %q", code, o.String())
	}
}
