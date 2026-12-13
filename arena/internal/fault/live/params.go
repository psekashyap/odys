package live

import (
	"fmt"
	"sort"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
)

// ValidateQualificationParams is the early pre-flight of a Gate-A
// qualification configuration, run before anything is deployed or touched:
//
//   - every qualify entry names a registered actuator, and the parameter set
//     it would run with (QualificationParams: live default + override)
//     passes that actuator's own registered check (actuator.ValidateParams,
//     the same checkParams Prepare runs), and its target is of the
//     provider kind the actuator's Definition requires;
//   - every params override names an actuator this configuration qualifies
//     (an override for any other ID would be silently ignored, so it is a
//     mismatch, never a no-op).
//
// It is deliberately not part of Config.Validate: Validate's behaviour for
// arena-gate and episode configurations is unchanged. Prepare keeps its own
// check (defence in depth).
func (c Config) ValidateQualificationParams() error {
	ids := make([]string, 0, len(c.Qualify))
	for id := range c.Qualify {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if err := actuator.ValidateParams(id, c.QualificationParams(id)); err != nil {
			return fmt.Errorf("qualify %s: %w", id, err)
		}
		// Prepare refuses a handle of another provider kind (ContractProviderMismatch).
		def, _ := actuator.DefinitionFor(id)
		if t := c.Targets[c.Qualify[id]]; t.Kind != def.Requirements.Provider {
			return fmt.Errorf("qualify %s: target %q is kind %q, the actuator needs %q", id, c.Qualify[id], t.Kind, def.Requirements.Provider)
		}
	}
	over := make([]string, 0, len(c.Params))
	for id := range c.Params {
		over = append(over, id)
	}
	sort.Strings(over)
	for _, id := range over {
		if _, ok := c.Qualify[id]; !ok {
			return fmt.Errorf("params for %q, which this configuration does not qualify", id)
		}
	}

	return nil
}
