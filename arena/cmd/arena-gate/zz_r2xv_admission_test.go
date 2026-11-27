package main

// R2 cross-version differential (byte identity of the archive, the dataset
// record and the early run stdout with the BRAIN_5S plane OFF). This exact
// file is compiled into the 72427b7 tree and the R2 tree; only
// r2xvEnvironment differs (zz_r2xv_shim_test.go): on 72427b7 it is the
// harness environment itself; on R2 it also answers the Brain-plane
// interfaces exactly as an OFF liveenv.Environment does (no plane, status
// "", pinned by liveenv TestR2BrainPlaneIsOffByDefault), so the runner, the
// store and the dataset admission run their R2 Brain-plane hooks.
//
// It runs one healthy episode on the deterministic stepped clock through the
// real runner, episode store and dataset admission, and one factory-run that
// stops at the read-only cluster binding, and writes every archive file,
// the dataset record and the run's stdout/stderr to $R2XV_OUT. Skipped
// without R2XV_OUT.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
)

func r2xvDump(t *testing.T, root, out, label string) []string {
	t.Helper()
	var lines []string
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		sum := sha256.Sum256(raw)
		lines = append(lines, fmt.Sprintf("%s  %d  %s/%s", hex.EncodeToString(sum[:]), len(raw), label, filepath.ToSlash(rel)))
		dst := filepath.Join(out, label, rel)
		_ = os.MkdirAll(filepath.Dir(dst), 0o700)

		return os.WriteFile(dst, raw, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}

	return lines
}

func TestR2XVArchiveRecordAndStdout(t *testing.T) {
	out := os.Getenv("R2XV_OUT")
	if out == "" {
		t.Skip("R2XV_OUT not set")
	}
	clock := harnesstest.NewSteppedClock()
	t.Cleanup(clock.Stop)
	archiveRoot, journalRoot, datasetDir := t.TempDir(), t.TempDir(), t.TempDir()
	store, err := episodestore.NewLocalStore(archiveRoot, nil)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := controlstate.NewFSStore(journalRoot, nil)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := episodeharness.NewE1()
	if err != nil {
		t.Fatal(err)
	}
	env := r2xvEnvironment(harnesstest.NewEnvironment(clock))
	r := episodeharness.Runner{Registry: fault.NewRegistry(), Journal: journal, Store: store, Env: env, Clock: clock}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	res, err := r.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-0dc2", EpisodeSeed: 7})
	if err != nil || !res.Finalized() || clock.ForcedSteps() != 0 {
		t.Fatalf("run: %v forced=%d", err, clock.ForcedSteps())
	}
	clock.Stop()
	res.Traffic = episodeharness.TrafficRealization{PlannedRPS: 10, EffectiveRPS: 10, ObservedBaselineRPS: 10}
	entry, _ := episodeharness.LookupCatalogue(episodeharness.SHealthy)
	var o, e strings.Builder
	if code := admit(admission{label: entryLabel(entry), scenario: sc, result: res, archive: store,
		cleanupState: string(episode.EnvelopeComplete), seed: 7}, datasetDir, &o, &e); code != exitOK {
		t.Fatalf("admit: %d %s", code, e.String())
	}
	lines := append(r2xvDump(t, archiveRoot, out, "archive"), r2xvDump(t, datasetDir, out, "dataset")...)
	lines = append(lines, r2xvDump(t, journalRoot, out, "journal")...)

	// A factory-run with the control unset, stopped at the read-only
	// cluster binding: its stdout and stderr.
	d, k, _ := factoryRunDeps(t, factoryWorldConfig(), nil)
	k.uid = "5e5e0007-4f50-4617-8899-aabbccddeeff"
	code, runOut, runErr := invoke(t, d, "factory-run", "E2", "ep-f-3", "7", actuator.ActuatorPodCrash)
	// The admission stdout names the (temporary) dataset directory.
	admitOut := strings.ReplaceAll(o.String(), datasetDir, "<dataset-dir>")
	run := fmt.Sprintf("exit=%d\n--- stdout\n%s--- stderr\n%s--- admit stdout\n%s--- admit stderr\n%s", code, runOut, runErr, admitOut, e.String())
	if err := os.WriteFile(filepath.Join(out, "run-output.txt"), []byte(run), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(run))
	lines = append(lines, fmt.Sprintf("%s  %d  run-output.txt", hex.EncodeToString(sum[:]), len(run)))
	sort.Strings(lines)
	if err := os.WriteFile(filepath.Join(out, "admission-files.sha256"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}
