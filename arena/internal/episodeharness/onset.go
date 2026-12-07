package episodeharness

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strconv"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
)

// Fault onset scheduling.
//
// A built-in scenario's schedule is fixed: E2's fault was always injected at
// exactly +3:00 of every episode's observation window. The onset is
// therefore inferable from the window alone, with no telemetry at all, which
// is a temporal shortcut a future Brain could learn instead of learning to
// read the observation planes (DB5-012).
//
// Each run now shifts its scenario's whole schedule by an onset offset
// derived from the run's own identity (its episode id and episode seed).
// The shift is:
//
//   - deterministic: the same episode id and seed always produce the same
//     schedule, so a run is exactly reproducible and the evaluator's truth
//     is exact. Nothing here reads a wall clock or a global random source;
//   - bounded: it never eats into the baseline the episode needs before the
//     first onset, and never pushes the last recovery observation out of the
//     observation window;
//   - relative: every fault of a compound scenario moves by the same amount,
//     so causal order and overlap are exactly as the scenario declared them;
//   - private: it lives in the plan, which is evaluator material. The
//     BrainView carries observations and window bounds only, so the onset is
//     visible to the Brain only where it belongs, in what the world did.
const (
	// MinBaselineBeforeOnset is how much of the observation window must
	// precede the first fault, so every episode has a comparable in-window
	// baseline whatever its onset.
	MinBaselineBeforeOnset = 2 * time.Minute
	// MinRecoveryTailAfterFaults is how much of the window must follow the
	// last fault's recovery observation, so a slow removal still leaves the
	// recovery observable inside the window.
	MinRecoveryTailAfterFaults = 2 * time.Minute
	// OnsetResolution is the granularity of the shift. One second is finer
	// than any observation the planes carry.
	OnsetResolution = time.Second
	// ScheduleHorizon is the span every built-in fault schedule is declared
	// and shifted within, except a FactoryFaultVersion backstop schedule and
	// the recovery-beyond-window edge, which are declared against the whole
	// ObservationWindow. It is the 12 min observation window those schedules
	// were declared for: the 22 min capture window only adds healthy
	// observation after it, so no other schedule or onset range moves (DC-1
	// keeps its exactly-60 s shift, dc1.OnsetShift).
	ScheduleHorizon = 12 * time.Minute

	onsetDomain = "arena.episodeharness.onset.v1"
)

// onsetShift is the deterministic schedule shift of one run. It is zero for
// a scenario with no faults, and zero when the scenario's own schedule
// leaves no room to move.
func onsetShift(sc Scenario, in RunInput) time.Duration {
	low, high, ok := onsetBounds(sc)
	if !ok {
		return 0
	}

	steps := int64((high-low)/OnsetResolution) + 1

	return low + time.Duration(onsetDraw(in, steps))*OnsetResolution
}

// onsetBounds is the inclusive range the whole schedule may be shifted by.
func onsetBounds(sc Scenario) (low, high time.Duration, ok bool) {
	if len(sc.Plan.Faults) == 0 {
		return 0, 0, false
	}

	// A V2 experiment scenario declares its onset range explicitly:
	// [0, onset_jitter_s], already proven to keep the baseline and the
	// recovery observation inside the window (checkExperiment).
	if sc.Version == ExperimentVersion && sc.Experiment != nil && sc.Experiment.Timing != nil {
		j := secs(sc.Experiment.Timing.OnsetJitterS)

		return 0, j, j > 0
	}

	earliest := sc.Plan.Faults[0].Offset
	var latestEnd time.Duration
	for _, f := range sc.Plan.Faults {
		if f.Offset < earliest {
			earliest = f.Offset
		}
		if end := f.Offset + f.TTL; end > latestEnd {
			latestEnd = end
		}
	}

	low = minPreInjection(sc) - earliest
	high = scheduleHorizon(sc) - MinRecoveryTailAfterFaults - sc.Timing.RecoveryObservation - latestEnd
	if sc.Version == FactoryFaultVersion {
		// The onset is drawn in [180 s, 240 s] whatever room the window
		// leaves (with the 900 s backstop the two bounds coincide).
		high = min(high, FactoryFaultMaxPreInjection-earliest)
	}

	// E5 keeps its end at the window edge by changing TTL with onset. Keep
	// at least four minutes of fault exposure and a two-minute baseline.
	if sc.Edge == EdgeRecoveryBeyondWindow {
		return MinBaselineBeforeOnset - earliest,
			sc.Plan.ObservationWindow - 4*time.Minute - earliest, true
	}
	if high < low {
		return 0, 0, false
	}

	return low, high, true
}

// scheduleHorizon is the span sc's schedule is shifted within: the whole
// ObservationWindow for a FactoryFaultVersion scenario, ScheduleHorizon
// (never more than the window) for every other.
func scheduleHorizon(sc Scenario) time.Duration {
	if sc.Version == FactoryFaultVersion {
		return sc.Plan.ObservationWindow
	}

	return min(ScheduleHorizon, sc.Plan.ObservationWindow)
}

// minPreInjection is the in-window baseline a scenario keeps before its
// first fault: MinBaselineBeforeOnset, or FactoryFaultMinPreInjection for a
// Factory-v4 fault overlay (FactoryFaultVersion) and for the C14 DC-1
// compound (FactoryCompoundVersion), whose one admissible shift is then 60 s.
func minPreInjection(sc Scenario) time.Duration {
	if sc.Version == FactoryFaultVersion || sc.Version == FactoryCompoundVersion {
		return FactoryFaultMinPreInjection
	}
	if sc.Version == ExperimentVersion && sc.Experiment != nil && sc.Experiment.Timing != nil {
		return secs(sc.Experiment.Timing.BaselineS)
	}

	return MinBaselineBeforeOnset
}

// onsetDraw is a uniform value in [0, steps) derived from the run identity.
// It is a hash, not a PRNG: no state, no wall clock, no global source, and
// the same inputs always give the same answer.
func onsetDraw(in RunInput, steps int64) int64 {
	if steps <= 1 {
		return 0
	}
	sum := sha256.Sum256([]byte(
		onsetDomain + "\x00" + in.EpisodeID + "\x00" + strconv.FormatInt(in.EpisodeSeed, 10),
	))

	return int64(binary.BigEndian.Uint64(sum[:8]) % uint64(steps))
}

// shiftSchedule returns the plan's faults with every offset moved by shift.
func shiftSchedule(faults []episode.FaultSchedule, shift time.Duration) []episode.FaultSchedule {
	out := make([]episode.FaultSchedule, 0, len(faults))
	for _, f := range faults {
		f.Offset += shift
		out = append(out, f)
	}

	return out
}

func shiftScenarioSchedule(sc Scenario, shift time.Duration) []episode.FaultSchedule {
	out := shiftSchedule(sc.Plan.Faults, shift)
	if sc.Edge == EdgeRecoveryBeyondWindow && len(out) == 1 {
		out[0].TTL = sc.Plan.ObservationWindow - out[0].Offset
	}
	return out
}

// checkOnset is the fail-closed guard on the shifted schedule: whatever the
// draw, the episode must still have its baseline before the first onset and
// its recovery observation inside the window.
func checkOnset(sc Scenario, faults []episode.FaultSchedule) error {
	if len(faults) == 0 {
		return nil
	}
	// The recovery-beyond-window edge always ends exactly at the window
	// end, though its onset and exposure duration vary by run.
	if sc.Edge == EdgeRecoveryBeyondWindow {
		f := faults[0]
		if f.Offset < MinBaselineBeforeOnset || f.TTL < 4*time.Minute || f.Offset+f.TTL != sc.Plan.ObservationWindow {
			return fmt.Errorf("%w: recovery edge lost its baseline, exposure, or window end", ErrRunner)
		}
		return nil
	}
	for _, f := range faults {
		if min := minPreInjection(sc); f.Offset < min {
			return fmt.Errorf(
				"%w: fault %s would start %s into the window, before the %s baseline",
				ErrRunner, f.FaultID, f.Offset, min,
			)
		}
		if end := f.Offset + f.TTL + sc.Timing.RecoveryObservation; end > sc.Plan.ObservationWindow {
			return fmt.Errorf(
				"%w: fault %s would leave its recovery observation %s outside the window",
				ErrRunner, f.FaultID, end-sc.Plan.ObservationWindow,
			)
		}
		if sc.Version == FactoryFaultVersion {
			// The fixed Factory timing: onset in [180 s, 240 s], the 900 s
			// backstop, then its recovery observation and the recovery tail
			// inside the window.
			if f.Offset > FactoryFaultMaxPreInjection || f.TTL != FactoryFaultTTL ||
				f.Offset+f.TTL+sc.Timing.RecoveryObservation+MinRecoveryTailAfterFaults > sc.Plan.ObservationWindow {
				return fmt.Errorf("%w: fault %s schedule %s+%s leaves the fixed Factory timing", ErrRunner, f.FaultID, f.Offset, f.TTL)
			}
		}
	}

	return nil
}

// alignObservationStart is the first whole second at or after now (BLIND-2):
// the Brain-visible window and every fault instant derived from it then carry
// no sub-second fraction of the wall clock.
func alignObservationStart(now time.Time) time.Time {
	t := now.Truncate(OnsetResolution)
	if t.Before(now) {
		t = t.Add(OnsetResolution)
	}

	// now.Add keeps now's monotonic reading (Truncate strips it), so every
	// later SleepUntil(t0 + offset) stays on the monotonic clock.
	return now.Add(t.Sub(now))
}
