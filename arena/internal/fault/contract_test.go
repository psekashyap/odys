package fault

import (
	"context"
	"testing"
)

func runContractSuite(t *testing.T, s ContractSubject) {
	t.Helper()

	for _, c := range ContractCases(s) {
		c := c
		t.Run(c.Name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()

			if err := c.Run(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestContractSuiteReferenceActuator applies the generic suite, unmodified,
// to the reference actuator under every declared RecoveryMode.
func TestContractSuiteReferenceActuator(t *testing.T) {
	for _, mode := range []RecoveryMode{TargetNativeTTL, ExternalLeaseTTL, ControllerReconcile} {
		mode := mode
		t.Run(string(mode), func(t *testing.T) {
			runContractSuite(t, refSubject("F-CONTRACT-REFERENCE", mode, flawNone))
		})
	}
}

func TestContractSuiteCoversEveryRequiredCase(t *testing.T) {
	want := []string{
		CaseDuplicateInject, CaseDuplicateRecover, CaseRestartInjectRecov, CaseRestartEveryCall,
		CaseLegalReporting, CaseRecoveryModeBranch, CaseCASConflict, CasePersistedDeadlines,
	}
	got := map[string]bool{}
	for _, c := range ContractCases(refSubject("F-X", ControllerReconcile, flawNone)) {
		got[c.Name] = true
	}
	for _, name := range want {
		if !got[name] {
			t.Errorf("suite lacks case %s", name)
		}
	}
	if len(got) != len(want) {
		t.Errorf("suite has %d cases, want %d", len(got), len(want))
	}
}

// TestContractSuiteHasTeeth proves each suite case rejects the specific
// contract violation it exists for.
func TestContractSuiteHasTeeth(t *testing.T) {
	tests := []struct {
		flaw  flaw
		mode  RecoveryMode
		fails []string
	}{
		{flawFreshKeyPerInject, ControllerReconcile, []string{CaseDuplicateInject}},
		{flawInMemoryHandle, ControllerReconcile, []string{CaseRestartEveryCall, CaseRestartInjectRecov, CaseDuplicateRecover, CaseRecoveryModeBranch}},
		{flawIgnoresExpiry, TargetNativeTTL, []string{CaseRecoveryModeBranch, CaseRestartInjectRecov}},
		{flawIgnoresExpiry, ExternalLeaseTTL, []string{CaseRecoveryModeBranch, CaseRestartInjectRecov}},
		{flawMutationIsEffect, ControllerReconcile, []string{CaseLegalReporting}},
		{flawRecoverFailsIfGone, ControllerReconcile, []string{CaseDuplicateRecover}},
		{flawLiesAboutMode, ControllerReconcile, []string{CaseDuplicateInject, CaseLegalReporting, CaseRecoveryModeBranch}},
		{flawLiesAboutMode, TargetNativeTTL, []string{CaseDuplicateInject, CaseLegalReporting, CaseRecoveryModeBranch}},
		{flawPrepareMutates, ControllerReconcile, []string{CaseLegalReporting}},
		{flawUnreachableIsAbsent, ControllerReconcile, []string{CaseLegalReporting}},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(string(tt.flaw)+"/"+string(tt.mode), func(t *testing.T) {
			results := map[string]error{}
			for _, c := range ContractCases(refSubject("F-CONTRACT-FLAWED", tt.mode, tt.flaw)) {
				ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
				results[c.Name] = c.Run(ctx)
				cancel()
			}
			for _, name := range tt.fails {
				if results[name] == nil {
					t.Errorf("case %s accepted an actuator with flaw %s", name, tt.flaw)
				} else {
					t.Logf("%s rejected: %v", name, results[name])
				}
			}
		})
	}
}
