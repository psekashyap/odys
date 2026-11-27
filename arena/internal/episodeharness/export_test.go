package episodeharness

import "time"

// EnableRecoveryAnchorForTest opens the anchor gate for this package's tests
// only (test builds); the returned func closes it again.
func EnableRecoveryAnchorForTest() func() {
	recoveryAnchorTestOverride = true

	return func() { recoveryAnchorTestOverride = false }
}

// OnsetShiftForTest is the run's deterministic onset shift (test builds).
func OnsetShiftForTest(sc Scenario, in RunInput) time.Duration { return onsetShift(sc, in) }

// SetAuditBudgetForTest shortens the intervention-audit write bound.
func SetAuditBudgetForTest(d time.Duration) func() {
	old := auditBudget
	auditBudget = d

	return func() { auditBudget = old }
}
