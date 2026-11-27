package productionrun

// LOCAL-RESEARCH-1 (C11). A D9 run in local-research mode is the canonical
// pipeline unchanged (authority, Gate-A, guard, DQ, external DQ v4, Q01,
// seals, cleanup) except two things: custody is a local copy on this VM
// under fixed principals that say so, and a slot every canonical gate would
// have closed INCLUDE is closed REVIEW_CONTINUE with LocalResearchWithheld.
// No canonical INCLUDE (and so no canonical admission) is ever recorded in
// this mode; the separate local-research classification is computed from
// the same ledger evidence (qualsup).

// Local-research identities.
const (
	LocalResearchSchemaV1 = "arena.d9.local-research.v1"
	// LocalResearchNotice must be restated verbatim by the run
	// configuration: the operator's acknowledgement of what the mode is.
	LocalResearchNotice = "LOCAL RESEARCH: custody is a local copy on this VM, NOT independent off-VM custody; no episode can be canonically admitted"
	// LocalUploaderPrincipal / LocalReaderPrincipal are the only custody
	// principals of the mode; a canonical run may not use them.
	LocalUploaderPrincipal = "LOCAL-RESEARCH-WRITER (not independent off-VM custody)"
	LocalReaderPrincipal   = "LOCAL-RESEARCH-READER (not independent off-VM custody)"
	LocalPrincipalPrefix   = "LOCAL-RESEARCH-"
	// LocalResearchWithheld is the closing reason of a slot whose canonical
	// INCLUDE was withheld (every canonical gate passed).
	LocalResearchWithheld = "LOCAL_RESEARCH_WITHHELD_CANONICAL_INCLUDE: every canonical gate passed; canonical admission needs independent off-VM custody (" + LocalResearchSchemaV1 + ")"
)

// LocalResearch marks a D9 run in local-research mode.
type LocalResearch struct {
	Schema string
	Notice string
}

func (l *LocalResearch) valid() bool {
	return l != nil && l.Schema == LocalResearchSchemaV1 && l.Notice == LocalResearchNotice
}

func withoutReason(rs []string, drop string) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		if r != drop {
			out = append(out, r)
		}
	}

	return out
}
