package snapshot

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/production"
)

func TestSnapshotRefusesCorruptExistingBrainStore(t *testing.T) {
	w := runProduction(t, 3, nil, nil)
	first, err := w.snapshot(t, "S1")
	if err != nil {
		t.Fatal(err)
	}
	if first.Record.TrainingContract == "" || first.Record.Stats.ModeByLoadProfile["CONTROLLED_FAULT/HEALTHY_LOW"]+first.Record.Stats.ModeByLoadProfile["CONTROLLED_FAULT/HEALTHY_NORMAL"]+first.Record.Stats.ModeByLoadProfile["CONTROLLED_FAULT/HEALTHY_HIGH"] != 1 {
		t.Fatal("profile policy missing")
	}
	objects, err := filepath.Glob(filepath.Join(w.out, "brain-store", "*.zst"))
	if err != nil || len(objects) == 0 {
		t.Fatal("no store objects")
	}
	if err := os.Chmod(objects[0], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(objects[0], []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := w.snapshot(t, "S2")
	if !errors.Is(err, ErrRefused) || second.Published {
		t.Fatalf("corrupt store published: %v", err)
	}
}

func TestSnapshotTrainingContractRequiresStratification(t *testing.T) {
	w := runProduction(t, 3, nil, nil)
	res, err := w.snapshot(t, "S")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Record.TrainingContract, production.TrainingStratification) {
		t.Fatal("training stratification omitted")
	}
}
