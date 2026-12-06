package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

// The failed live runs did not persist their adaptive phase records because
// manifest validation failed first. These fixtures retain their archived
// Brain-visible bounds and recorded fault lifecycle instants; adaptive stop
// instants are reconstructed according to the runner's phase contract.
func TestCBL001LiveDerivedPhaseManifests(t *testing.T) {
	instant := func(s string) time.Time {
		t.Helper()
		v, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	record := func(phase string, start, end time.Time, stop episodeharness.PhaseStopReason, criterion string, samples, consecutive int) *episodeharness.PhaseRecord {
		return &episodeharness.PhaseRecord{Phase: phase, Start: start, End: end,
			DurationNS: int64(end.Sub(start)), StopReason: stop, Criterion: criterion,
			Samples: samples, Consecutive: consecutive}
	}
	policy := episodeharness.DefaultPhasePolicy
	tests := []struct {
		name, baselineCapture, windowStart, windowEnd string
		fault                                         *episodeharness.FaultPhases
		observationEnd                                string
		observationStop                               episodeharness.PhaseStopReason
	}{
		{
			name: "healthy", baselineCapture: "2026-09-23T18:43:57.323756676Z",
			windowStart: "2026-09-23T18:46:29.413655918Z", windowEnd: "2026-09-23T18:58:29.413655918Z",
			observationEnd: "2026-09-23T18:48:29.413655918Z", observationStop: episodeharness.StopMinimumEvidenceAndStable,
		},
		{
			name: "rabbit backlog", baselineCapture: "2026-09-23T19:55:57.998487891Z",
			windowStart: "2026-09-23T19:58:34.819406916Z", windowEnd: "2026-09-23T20:10:34.819406916Z",
			observationEnd: "2026-09-23T20:06:30Z", observationStop: episodeharness.StopFaultPhasesComplete,
			fault: &episodeharness.FaultPhases{
				FaultID:   "F-RABBIT-CONSUMER-SLOWDOWN",
				AppliedAt: instant("2026-09-23T20:01:45.50019448Z"), ClearedAt: instant("2026-09-23T20:05:44.819406916Z"),
				Effect: record("EFFECT", instant("2026-09-23T20:01:45.50019448Z"), instant("2026-09-23T20:04:45.50019448Z"),
					episodeharness.StopEffectEstablished, "OBSERVED", 2, 2),
				Recovery: record("RECOVERY", instant("2026-09-23T20:05:44.819406916Z"), instant("2026-09-23T20:06:30Z"),
					episodeharness.StopRecoveryEstablished, "RECOVERED", 3, 3),
			},
		},
		{
			name: "pod replacement", baselineCapture: "2026-09-23T20:26:34.476673513Z",
			windowStart: "2026-09-23T20:29:11.621234414Z", windowEnd: "2026-09-23T20:41:11.621234414Z",
			observationEnd: "2026-09-23T20:34:49Z", observationStop: episodeharness.StopFaultPhasesComplete,
			fault: &episodeharness.FaultPhases{
				FaultID: "F-POD-CRASH", AppliedAt: instant("2026-09-23T20:32:47.163610686Z"),
				ClearedAt: instant("2026-09-23T20:32:49Z"),
				Effect: record("EFFECT", instant("2026-09-23T20:32:47.163610686Z"), instant("2026-09-23T20:32:49Z"),
					episodeharness.StopTargetCleared, "OBSERVED", 1, 0),
				Recovery: record("RECOVERY", instant("2026-09-23T20:32:49Z"), instant("2026-09-23T20:34:49Z"),
					episodeharness.StopPhaseTimeout, "RECOVERY_NOT_OBSERVED", 3, 0),
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			start, end := instant(tc.windowStart), instant(tc.windowEnd)
			if end.Sub(start) != 720*time.Second {
				t.Fatal("the archived Brain-visible window changed")
			}
			report := episodeharness.PhaseReport{
				PolicyVersion: policy.Version, PolicyDigest: policy.Digest(),
				Baseline: record("BASELINE", instant(tc.baselineCapture), start,
					episodeharness.StopMinimumEvidenceAndStable, "ADMITTED", 1, 1),
				Observation: record("OBSERVATION", start, instant(tc.observationEnd),
					tc.observationStop, string(tc.observationStop), 0, 0),
			}
			if tc.fault != nil {
				report.Faults = []episodeharness.FaultPhases{*tc.fault}
			}
			m := dataset.Manifest{
				Schema: dataset.ManifestSchema, EpisodeID: "ep-cbl001-" + strings.ReplaceAll(tc.name, " ", "-"),
				WindowStart: start, WindowEnd: end, Phases: phaseManifest(report, policy),
				ArchiveComplete: true, BrainViewSHA256: "brain", TruthSeal: "truth", ArchiveSHA256: "archive",
				Decision: dataset.Decision{Disposition: dataset.Trainable, RecoveryClass: dataset.RecoveryNone},
			}
			if tc.fault != nil {
				m.Decision.RecoveryClass = dataset.RecoveryComplete
				if tc.name == "pod replacement" {
					m.Decision.RecoveryClass = dataset.RecoveryIncomplete
				}
			}
			path, err := dataset.Write(t.TempDir(), m)
			if err != nil {
				t.Fatal(err)
			}
			back, err := dataset.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			if back.Phases.Observation.End.Sub(back.Phases.Observation.Start) >= end.Sub(start) ||
				!back.WindowEnd.Equal(end) || back.Phases.PolicyDigest != policy.Digest() {
				t.Fatalf("fixed capture or adaptive phase changed in %s", filepath.Base(path))
			}
		})
	}
}
