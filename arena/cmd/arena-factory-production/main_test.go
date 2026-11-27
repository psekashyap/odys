package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDryRunRefusesNonPositiveCountsBeforeCreatingRoot(t *testing.T) {
	for _, count := range []string{"0", "-1"} {
		root := filepath.Join(t.TempDir(), "must-not-exist")
		var out bytes.Buffer
		if err := run(context.Background(), []string{"dryrun", "-root", root, "-slots", count}, &out); err == nil {
			t.Fatalf("count %s accepted", count)
		}
		if _, err := os.Stat(root); !os.IsNotExist(err) {
			t.Fatalf("count %s created a scratch root", count)
		}
	}
}

func TestOfflineCommandsRefuseProtectedRootsAndLiveSteps(t *testing.T) {
	var out bytes.Buffer
	for name, args := range map[string][]string{
		"preview into the freeze": {"epoch-preview", "-generator-sha", strings.Repeat("a", 40), "-image-repository", "r/x", "-image-digest", "sha256:" + strings.Repeat("b", 64),
			"-out", "/home/odys/arena-day7-state/factory-v4-g1-g36-corpus-freeze-v1/x"},
		"preview into the bounded campaign": {"epoch-preview", "-generator-sha", strings.Repeat("a", 40), "-image-repository", "r/x", "-image-digest", "sha256:" + strings.Repeat("b", 64),
			"-out", "/home/odys/arena-day7-state/factory-v4-campaign-16vcpu-v1/x"},
		"preview into day7b": {"epoch-preview", "-generator-sha", strings.Repeat("a", 40), "-image-repository", "r/x", "-image-digest", "sha256:" + strings.Repeat("b", 64),
			"-out", "/home/odys/arena-day7-state/day7b/x"},
		"dryrun under arena-day7-state": {"dryrun", "-root", "/home/odys/arena-day7-state/scratch-dryrun"},
		"gatea-run without -live":       {"gatea-run", "-plan", "/nonexistent"},
		"run without a human":           {"run", "-config", "/nonexistent"},
	} {
		if err := run(context.Background(), args, &out); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestAuthorityAndDryRun(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{"authority"}, &out); err != nil || !strings.Contains(out.String(), `"controlled_fault_slots": 10`) {
		t.Fatalf("%v %s", err, out.String())
	}
	if testing.Short() {
		t.Skip("real world generation")
	}
	out.Reset()
	root := filepath.Join(t.TempDir(), "dryrun")
	if err := run(context.Background(), []string{"dryrun", "-root", root, "-slots", "26"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "closed=26") || !strings.Contains(out.String(), "segments=2") {
		t.Fatal(out.String())
	}
	out.Reset()
	if err := run(context.Background(), []string{"status", "-root", root, "-mode", "DRY_RUN"}, &out); err != nil || !strings.Contains(out.String(), `"next_sequence": 27`) {
		t.Fatalf("%v %s", err, out.String())
	}
}
