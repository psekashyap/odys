package worldgen

import "fmt"

func validateBinding(
	binding BindingSpec,
	actors map[string]struct{},
	resources map[string]struct{},
	logicalResources map[string]struct{},
) error {
	if binding.Source.Name == "" {
		return fmt.Errorf("binding source name is empty")
	}

	if binding.Target.Name == "" {
		return fmt.Errorf("binding target name is empty")
	}

	if binding.Source.Kind != TargetKindActor {
		return fmt.Errorf(
			"binding %q source kind=%q want %q",
			binding.Kind,
			binding.Source.Kind,
			TargetKindActor,
		)
	}

	if _, ok := actors[binding.Source.Name]; !ok {
		return fmt.Errorf(
			"binding %q references unknown source actor %q",
			binding.Kind,
			binding.Source.Name,
		)
	}

	var wantTargetKind TargetKind

	switch binding.Kind {
	case BindingKindCalls,
		BindingKindBalancesTo,
		BindingKindRoutesTo:
		wantTargetKind = TargetKindActor

	case BindingKindReads,
		BindingKindWrites:
		wantTargetKind = TargetKindResource

	case BindingKindProduces,
		BindingKindConsumes:
		wantTargetKind = TargetKindLogicalResource

	default:
		return fmt.Errorf(
			"unknown binding kind %q",
			binding.Kind,
		)
	}

	if binding.Target.Kind != wantTargetKind {
		return fmt.Errorf(
			"binding %q target kind=%q want %q",
			binding.Kind,
			binding.Target.Kind,
			wantTargetKind,
		)
	}

	switch wantTargetKind {
	case TargetKindActor:
		if _, ok := actors[binding.Target.Name]; !ok {
			return fmt.Errorf(
				"binding %q references unknown target actor %q",
				binding.Kind,
				binding.Target.Name,
			)
		}

	case TargetKindResource:
		if _, ok := resources[binding.Target.Name]; !ok {
			return fmt.Errorf(
				"binding %q references unknown physical resource %q",
				binding.Kind,
				binding.Target.Name,
			)
		}

	case TargetKindLogicalResource:
		if _, ok := logicalResources[binding.Target.Name]; !ok {
			return fmt.Errorf(
				"binding %q references unknown logical resource %q",
				binding.Kind,
				binding.Target.Name,
			)
		}
	}

	return nil
}
