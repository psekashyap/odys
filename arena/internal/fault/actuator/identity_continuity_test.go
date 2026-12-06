package actuator

import "testing"

// R3. Qualification holds every answer to the identity captured at the
// Apply boundary. An unknown boundary identity fails closed on evidence from
// any instance; a known-empty one is a durable mutation, which instance-bound
// providers never report (the live handles refuse to answer without an
// identity instead).
func TestR3MutationIdentityChanged(t *testing.T) {
	for name, tc := range map[string]struct {
		boundary string
		known    bool
		observed string
		want     bool
	}{
		"same instance":                    {"uid-1", true, "uid-1", false},
		"replaced instance":                {"uid-1", true, "uid-2", true},
		"durable mutation":                 {"", true, "", false},
		"unknown boundary, any instance":   {"", false, "uid-1", true},
		"unknown boundary, durable answer": {"", false, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := mutationIdentityChanged(tc.boundary, tc.known, tc.observed); got != tc.want {
				t.Fatalf("changed=%v want %v", got, tc.want)
			}
		})
	}
}
