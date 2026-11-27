package main

import (
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
)

// The manifest's phase block is a faithful, validated copy of the run's
// adaptive-phase record and the policy that produced it.
func TestPhaseManifestCarriesTheAdaptiveRecord(t *testing.T) {
	t0 := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	rec := func(phase string, start time.Time, d time.Duration, reason episodeharness.PhaseStopReason) *episodeharness.PhaseRecord {
		return &episodeharness.PhaseRecord{Phase: phase, Start: start, End: start.Add(d), DurationNS: int64(d), StopReason: reason, Samples: 2, Consecutive: 2}
	}
	policy := episodeharness.DefaultPhasePolicy
	report := episodeharness.PhaseReport{
		PolicyVersion: policy.Version, PolicyDigest: policy.Digest(),
		Baseline:    rec(episodeharness.PhaseBaseline, t0, 3*time.Minute, episodeharness.StopMinimumEvidenceAndStable),
		Observation: rec(episodeharness.PhaseObservation, t0.Add(3*time.Minute), 6*time.Minute, episodeharness.StopFaultPhasesComplete),
		Faults: []episodeharness.FaultPhases{{
			FaultID: "F-SERVICE-LATENCY", AppliedAt: t0.Add(5 * time.Minute), ClearedAt: t0.Add(7 * time.Minute),
			Effect:   rec(episodeharness.PhaseEffect, t0.Add(5*time.Minute), 2*time.Minute, episodeharness.StopEffectEstablished),
			Recovery: rec(episodeharness.PhaseRecovery, t0.Add(7*time.Minute), 40*time.Second, episodeharness.StopRecoveryEstablished),
		}},
	}
	m := phaseManifest(report, episodeharness.PhasePolicy{})
	if m == nil || m.PolicyDigest != policy.Digest() || m.Policy.RecoveryConsecutive != policy.RecoveryConsecutive ||
		m.Policy.HealthyMinObservationNS != int64(policy.HealthyMinObservation) {
		t.Fatalf("policy not recorded: %+v", m)
	}
	if !m.EpisodeStart.Equal(t0) || !m.EpisodeEnd.Equal(t0.Add(9*time.Minute)) || m.EpisodeDurationNS != int64(9*time.Minute) {
		t.Fatalf("episode interval %s..%s (%d)", m.EpisodeStart, m.EpisodeEnd, m.EpisodeDurationNS)
	}
	f := m.Faults[0]
	if f.Effect.StopReason != string(episodeharness.StopEffectEstablished) || f.Recovery.StopReason != string(episodeharness.StopRecoveryEstablished) ||
		!f.AppliedAt.Equal(t0.Add(5*time.Minute)) || !f.ClearedAt.Equal(t0.Add(7*time.Minute)) {
		t.Fatalf("fault phases %+v", f)
	}
	if phaseManifest(episodeharness.PhaseReport{}, policy) != nil {
		t.Fatal("a run that never started produced a phase record")
	}
}
