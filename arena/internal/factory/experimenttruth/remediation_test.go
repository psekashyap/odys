package experimenttruth

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// V2 FACTORY_AUTO_REMEDIATION: absent keeps today's record byte-for-byte
// (no key, NO / EXPERIMENT_RESTORATION); "true" / "false" record the mode
// and its role; anything else and any mismatched pair is refused.
func TestRemediationModeSelectsRestorationRoles(t *testing.T) {
	for _, tc := range []struct {
		mode, role string
	}{
		{"", HarnessRecoveryRole},
		{"true", HarnessRecoveryRoleFactoryRemediation},
		{"false", HarnessRecoveryRoleBrainValidation},
	} {
		in := cfInput()
		in.FactoryAutoRemediation = tc.mode
		r, err := Build(in)
		if err != nil {
			t.Fatalf("mode %q: %v", tc.mode, err)
		}
		if r.BrainRemediationUnderTest != BrainRemediationUnderTest || r.HarnessRecoveryRole != tc.role || r.FactoryAutoRemediation != tc.mode {
			t.Fatalf("mode %q: %q / %q / %q", tc.mode, r.BrainRemediationUnderTest, r.HarnessRecoveryRole, r.FactoryAutoRemediation)
		}
		raw, _ := json.Marshal(r)
		if has := strings.Contains(string(raw), `"factory_auto_remediation"`); has != (tc.mode != "") {
			t.Fatalf("mode %q: key present=%v in %s", tc.mode, has, raw)
		}
	}
	in := cfInput()
	in.FactoryAutoRemediation = "TRUE"
	if _, err := Build(in); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mode TRUE accepted: %v", err)
	}
	r, err := Build(cfInput())
	if err != nil {
		t.Fatal(err)
	}
	r.HarnessRecoveryRole = HarnessRecoveryRoleFactoryRemediation // role without the mode
	if err := r.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mismatched role accepted: %v", err)
	}
	r.FactoryAutoRemediation = "false" // mode with another mode's role
	if err := r.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mismatched role accepted: %v", err)
	}
}
