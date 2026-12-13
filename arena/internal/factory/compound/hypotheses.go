package compound

// Hypothesis ids. Every hypothesis is GATING: the verdict is PASS only when
// every one of them is PASS. (Operator message 75814c72: the scenario must
// prove both fault activations, measured temporal overlap, distinct fault
// effects, caller-to-callee dependency interaction, user-facing degradation
// and independently verified recovery; a missing or unprovable compound
// effect is a STOP.)
const (
	// HValid: the episode is the pre-registered DC-1 episode and its evidence
	// is valid (record, identity, topology, both Gate-As, capture, windows,
	// telemetry, baseline, pre-injection stationarity, disposition).
	HValid = "H-VALID"
	// HActivation: both faults actuated (journal + harness + actuator reads).
	HActivation = "H-ACT"
	// HOverlap: the two faults' effects measurably intersect in time.
	HOverlap = "H-OVL"
	// HA: A's latency effect on X and at X's callers in the A-only window.
	HA = "H-A"
	// HB: B's crash effect: Y's pod replaced, X->Y calls failing at B's
	// application.
	HB = "H-B"
	// HDistinct: the two effects are distinguishable: B's signature is
	// absent before B, A's is present before B.
	HDistinct = "H-DIST"
	// HP: B's effect propagates through X to X's callers during the overlap.
	HP = "H-P"
	// HUserFacing: user-facing degradation at the front door.
	HUserFacing = "H-UF"
	// HR: recovery of both targets and the namespace after both removals.
	HR = "H-R"
)

// Hypotheses are every hypothesis in verdict order, each with its gating
// checks. A hypothesis is PASS only when each of its checks is present and
// PASS.
var Hypotheses = []struct {
	ID     string
	Checks []string
}{
	{HValid, []string{"Q01C-TOL", "Q01C-ID", "Q01C-TOPOLOGY", "Q01C-NOCASCADE", "Q01C-GATE-A", "Q01C-GATE-A-GAP", "Q01C-DISPOSITION", "Q01C-CAPTURE",
		"Q01C-WINDOWS", "Q01C-TELEMETRY", "Q01C-BASELINE", "Q01C-PRE-INJECTION"}},
	{HActivation, []string{"Q01C-APPLY-A", "Q01C-APPLY-B", "Q01C-REMOVE-A", "Q01C-REMOVE-B", "Q01C-READS"}},
	{HOverlap, []string{"Q01C-OVERLAP"}},
	{HA, []string{"Q01C-EFFECT-A"}},
	{HB, []string{"Q01C-EFFECT-B"}},
	{HDistinct, []string{"Q01C-DISTINCT"}},
	{HP, []string{"Q01C-PROPAGATION"}},
	{HUserFacing, []string{"Q01C-USER-FACING"}},
	{HR, []string{"Q01C-RECOVERY-A", "Q01C-RECOVERY-B", "Q01C-DRAIN", "Q01C-RECOVERY-WINDOW", "Q01C-POST-RECOVERY",
		"Q01C-FAMILY-RECOVERY-A", "Q01C-FAMILY-RECOVERY-B", "Q01C-POST-READS"}},
}

// RequiredChecks are every gating check id, in hypothesis order.
func RequiredChecks() []string {
	var out []string
	for _, h := range Hypotheses {
		out = append(out, h.Checks...)
	}

	return out
}
