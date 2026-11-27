package brainplane

import "math"

// SetLimits shrinks the writer and page bounds for a test and returns a
// function restoring them.
func SetLimits(records, run, scan int) (restore func()) {
	r, b, u, s := chunkRecords, chunkBytes, runSpans, maxScan
	chunkRecords, runSpans, maxScan = records, run, scan

	return func() { chunkRecords, chunkBytes, runSpans, maxScan = r, b, u, s }
}

// legacyStepOf is the attribution rule before the millisecond-truncation
// fix (a sample within 1e-6 s of a step, either side), kept as the
// differential reference of TestDerivationDifferential.
func legacyStepOf(t float64, w Window, n int) (int, bool) {
	i := int(math.Round(t / w.StepS))
	if i < 0 || i >= n || math.Abs(float64(i)*w.StepS-t) > 1e-6 {
		return 0, false
	}

	return i, true
}

// LegacyHealth and LegacyQuality derive ep with the previous rules: the
// symmetric 1e-6 s attribution, every step expected, no lattice check.
func LegacyHealth(ep Episode) Health { return healthBy(ep.Window, ep.Metrics, legacyStepOf) }

func LegacyQuality(ep Episode) Quality {
	always := func(float64, Window, int) (int, bool) { return 0, true }

	return deriveWhole(ep).qualityBy(ep.Completeness, bins(ep.Window), always)
}

// SamplePhase exposes the episode's sample phase.
func SamplePhase(ep Episode) (float64, bool) { return samplePhase(ep.Window, ep.Metrics) }

// StepOf exposes the sample-to-step attribution.
func StepOf(t float64, w Window, n int) (int, bool) { return stepOf(t, w, n) }
