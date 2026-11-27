package main

import (
	"errors"
	"testing"

	"github.com/psekashyap/odys/arena/internal/remediation"
)

// V2: unset or empty ARENA_FACTORY_AUTO_REMEDIATION is no controller
// (today's run); "true" / "false" build one with exactly that mode; any
// other value is refused before anything runs.
func TestV2RemediationControllerFromEnvironment(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		nil_ bool
		mode remediation.Mode
		err  bool
	}{
		{"", true, false, false}, {"true", false, true, false}, {"false", false, false, false},
		{"TRUE", true, false, true}, {"1", true, false, true}, {"on", true, false, true},
	} {
		env := map[string]string{remediation.EnvMode: tc.raw, "ARENA_QUALIFY_KUBE_CONTEXT": "kind-x"}
		c, err := remediationController(func(k string) string { return env[k] }, "ep-0123456789abcdef0123")
		if tc.err != (err != nil) || (tc.err && !errors.Is(err, remediation.ErrInvalidMode)) {
			t.Fatalf("%q: err %v", tc.raw, err)
		}
		if (c == nil) != tc.nil_ || (c != nil && c.Mode() != tc.mode) {
			t.Fatalf("%q: controller %+v", tc.raw, c)
		}
	}
}
