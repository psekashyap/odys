package episode

// Read-only views of the frozen per-fault tables for packages that persist
// or drive fault lifecycles outside this package (the fault control-state
// journal and fault controller). They expose the tables; they never alter
// them.

// ValidFaultID reports whether id matches the structural fault ID format
// that EpisodePlan.Validate enforces.
func ValidFaultID(id string) bool { return faultIDPattern.MatchString(id) }

// Valid reports whether s is a known per-fault lifecycle state.
func (s FaultState) Valid() bool { return faultTransitions.known(s) }

// Terminal reports whether s is a terminal per-fault lifecycle state.
func (s FaultState) Terminal() bool { return faultTransitions.terminal(s) }

// FaultTransitionAllowed reports whether from -> to is an edge of the frozen
// per-fault legal-transition table.
func FaultTransitionAllowed(from, to FaultState) bool {
	return faultTransitions.allows(from, to)
}
