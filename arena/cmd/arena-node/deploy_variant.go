package main

import (
	"github.com/psekashyap/odys/arena/internal/deployvariant"
	"github.com/psekashyap/odys/arena/internal/server"
)

// withDeployVariant installs the F-BAD-DEPLOY faulty-build variant in front of the
// (optional) runtime intervention registry. Without a variant the business
// hook is returned unchanged, so the good build is byte-for-byte the same
// request path as before.
func withDeployVariant(
	base server.BusinessIntervention,
	v deployvariant.Variant,
	set bool,
) server.BusinessIntervention {
	if !set {
		return base
	}

	return deployvariant.NewHook(v, base)
}
