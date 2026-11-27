package main

import (
	"fmt"

	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/kubectl"
	"github.com/psekashyap/odys/arena/internal/remediation"
)

// remediationController builds the run's FACTORY_AUTO_REMEDIATION
// controller from remediation.EnvMode (set by d9live only when the sealed
// run configuration names factory_auto_remediation). Unset or empty: nil,
// today's run. Anything but "true" / "false" is refused. The executor acts
// through the run's explicit kube context and only in this episode's own
// world namespace (arena-<episode-id>).
//
// remediation.EnvCatalogue explicitly selects the catalogue version (v1 when
// unset); a value without a mode is refused, so a selection is never
// silently ignored.
func remediationController(getenv func(string) string, episodeID string) (*remediation.Controller, error) {
	raw, catalogue := getenv(remediation.EnvMode), getenv(remediation.EnvCatalogue)
	if raw == "" {
		if catalogue != "" {
			return nil, fmt.Errorf("%w: %s=%q without %s", remediation.ErrUnknownCatalogue, remediation.EnvCatalogue, catalogue, remediation.EnvMode)
		}

		return nil, nil
	}
	mode, err := remediation.ParseMode(raw)
	if err != nil {
		return nil, err
	}
	if catalogue == "" {
		catalogue = remediation.CatalogueVersion
	}
	exec := remediation.KubectlExecutor{
		Runner:    kubectl.ExecRunner{Binary: getenv(live.EnvKubectl), ContextName: getenv(live.EnvKubeContext), RequireExplicitContext: true},
		Namespace: "arena-" + episodeID,
	}

	return remediation.NewControllerWithCatalogue(mode, exec, catalogue)
}

// sealRemediationCatalogue seals an explicitly selected catalogue version
// into the scenario (its digest and plan ID); with no selection the
// scenario is returned unchanged, byte for byte.
func sealRemediationCatalogue(sc episodeharness.Scenario, getenv func(string) string) (episodeharness.Scenario, error) {
	if getenv(remediation.EnvCatalogue) == "" {
		return sc, nil
	}

	return sc.WithRemediationCatalogue(getenv(remediation.EnvCatalogue))
}
