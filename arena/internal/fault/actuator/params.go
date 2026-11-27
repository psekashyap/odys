package actuator

import (
	"fmt"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// DefinitionFor returns the registered Definition of the actuator with the
// exact ID id, from the CONTRACT_VERIFIED registrations (F1-F6) or the
// IMPLEMENTED_UNVERIFIED ones. It is the registry's own declaration, never
// a copy.
func DefinitionFor(id string) (Definition, bool) {
	if d, ok := definitionFor(id); ok {
		return d, true
	}

	return unverifiedDefinitionFor(id)
}

// ValidateParams applies, before anything is touched, exactly the parameter
// checks Prepare applies to a FaultSpec of actuator id: the generic
// provider.ValidateParams of FaultSpec.Validate, then checkParams over the
// registered Definition (every declared parameter present, none unknown,
// each inside its declared inclusive bound). It is the same code over the
// same Definition, so an early refusal and Prepare cannot disagree. Prepare
// still re-checks (defence in depth); ValidateParams only moves the refusal
// before any mutation.
func ValidateParams(id string, p map[string]int64) error {
	def, ok := DefinitionFor(id)
	if !ok {
		return fmt.Errorf("unknown actuator %q", id)
	}
	if err := provider.ValidateParams(p); err != nil {
		return fmt.Errorf("actuator %s: %w", id, err)
	}
	if err := newImpl(def, Env{}).checkParams(p); err != nil {
		return fmt.Errorf("actuator %s: %w", id, err)
	}

	return nil
}
