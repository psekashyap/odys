package factory

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/dataset"
)

// DQ contract v1 -> v2 (Repair4) is an intentional cohort boundary, not a
// migration: v2 makes world-workload CPU/memory required evidence (the
// sidecar's resource_usage record, RESOURCE_TELEMETRY_MISSING when absent)
// and stops clamping observed CPU/memory limit saturation at 1. A v1
// sidecar was judged without that evidence, so it is never re-read as v2,
// never mixed into a v2 corpus review, and never upgraded in place.

// v1Shaped returns raw as a v1 sidecar: contract v1 on the sidecar and its
// load record, and no resource_usage (v1 had no CPU/memory collector).
func v1Shaped(t *testing.T, raw []byte, episodeID string) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["dataset_quality_contract"] = "v1"
	m["episode_id"] = episodeID
	delete(m, "resource_usage")
	m["load_profile"].(map[string]any)["dataset_quality_contract"] = "v1"
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func TestDQContractVersionIsPinnedToV2(t *testing.T) {
	if DatasetQualityContract != "v2" {
		t.Fatalf("DatasetQualityContract = %q: a contract change is a new cohort boundary and needs its own tests and authority", DatasetQualityContract)
	}
	// The sidecar schema id is unchanged; the contract field is what
	// separates the cohorts.
	if DQSidecarSchema != "arena.factory.dq_sidecar.v1" {
		t.Fatalf("DQSidecarSchema = %q", DQSidecarSchema)
	}
	f := newDQFixture(t)
	s, err := EvaluateDQ(f.input(dataset.Trainable))
	if err != nil {
		t.Fatal(err)
	}
	if s.DatasetQualityContract != "v2" || s.LoadProfile == nil || s.LoadProfile.Contract != "v2" || s.ResourceUsage == nil {
		t.Fatalf("sidecar contract %q, load record %+v, resource_usage %v", s.DatasetQualityContract, s.LoadProfile, s.ResourceUsage != nil)
	}
	review, err := ReviewCorpus([]DQSidecar{s}, map[string]dataset.Disposition{s.EpisodeID: dataset.Trainable})
	if err != nil || review.DatasetQualityContract != "v2" {
		t.Fatalf("review contract %q: %v", review.DatasetQualityContract, err)
	}
}

func TestDQContractV1SidecarIsRefusedAsAnotherCohort(t *testing.T) {
	f := newDQFixture(t)
	s, err := EvaluateDQ(f.input(dataset.Trainable))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(s)

	// A genuine v1-shaped sidecar (Repair3 cohort) is refused by name.
	_, err = DecodeDQSidecar(v1Shaped(t, raw, s.EpisodeID))
	if !errors.Is(err, ErrInvalidDQSidecar) || !strings.Contains(err.Error(), `contract "v1"`) {
		t.Fatalf("v1 sidecar: %v", err)
	}
	// Relabelling a v2 sidecar as v1 (or as any other contract) is refused
	// the same way: the contract is never inferred from the shape.
	for _, c := range []string{"v1", "v3", ""} {
		relabelled := s
		relabelled.DatasetQualityContract = c
		if err := relabelled.Validate(); !errors.Is(err, ErrInvalidDQSidecar) {
			t.Fatalf("contract %q validated: %v", c, err)
		}
	}
	// A v1 load record is refused inside v2 qualification.
	load := *s.LoadProfile
	load.Contract = "v1"
	if err := load.Validate(); !errors.Is(err, ErrInvalidLoadRecord) {
		t.Fatalf("v1 load record validated: %v", err)
	}
}

func TestDQContractCohortsAreNeverMixedInOneReview(t *testing.T) {
	f := newDQFixture(t)
	v2, err := EvaluateDQ(f.input(dataset.Trainable))
	if err != nil {
		t.Fatal(err)
	}
	v1 := v2
	v1.EpisodeID = "ep-0002"
	v1.DatasetQualityContract = "v1"
	v1.ResourceUsage = nil
	verdicts := map[string]dataset.Disposition{v2.EpisodeID: dataset.Trainable, v1.EpisodeID: dataset.Trainable}
	for _, corpus := range [][]DQSidecar{{v2, v1}, {v1, v2}, {v1}} {
		if _, err := ReviewCorpus(corpus, verdicts); !errors.Is(err, ErrInvalidDQSidecar) {
			t.Fatalf("a corpus holding a v1 sidecar was reviewed under v2: %v", err)
		}
	}
}
