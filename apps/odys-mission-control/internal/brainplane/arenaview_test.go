package brainplane_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive/archivetest"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
)

func TestProjectArenaViewStepGrid(t *testing.T) {
	v := archivetest.View()
	ep, err := brainplane.ProjectArenaView(v, strings.Repeat("a", 64), "SYNTHETIC_FIXTURE")
	if err != nil || ep.Window.StepS != brainplane.StepS || ep.Window.DurationS != 60 {
		t.Fatalf("on-grid view: %v", err)
	}
	if ep.EpisodeID != brainplane.OpaqueEpisodeID(strings.Repeat("a", 64)) || !brainplane.EpisodeIDPattern.MatchString(ep.EpisodeID) {
		t.Fatal("opaque id")
	}
	v.Metrics[0].Samples[2].At = v.Metrics[0].Samples[2].At.Add(7 * time.Second)
	if _, err := brainplane.ProjectArenaView(v, strings.Repeat("a", 64), "SYNTHETIC_FIXTURE"); !errors.Is(err, brainplane.ErrStepIrregular) {
		t.Fatalf("off-grid sample accepted: %v", err)
	}
}

func TestDecodeArenaViewRoundTrip(t *testing.T) {
	b, err := brainplane.MarshalArenaView(archivetest.View())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := brainplane.DecodeArenaView(b); err != nil {
		t.Fatal(err)
	}
	if _, err := brainplane.DecodeArenaView(append(b, '\n')); !errors.Is(err, brainplane.ErrArenaViewInvalid) {
		t.Fatalf("non-canonical bytes accepted: %v", err)
	}
}
