package release

import "testing"

// TestTestOperatorNamespaceIsCaseInsensitive: a mis-cased odys-test operator
// is TEST authority too, so it is refused under PRODUCTION and accepted
// under TEST like the lowercase spelling.
func TestTestOperatorNamespaceIsCaseInsensitive(t *testing.T) {
	for _, op := range []string{"odys-test-x", "ODYS-TEST-x", "Odys-Test-x"} {
		if err := Production().operatorOK(op); err == nil {
			t.Errorf("%q accepted under PRODUCTION", op)
		}
		if err := (Policy{environment: EnvTest}).operatorOK(op); err != nil {
			t.Errorf("%q refused under TEST: %v", op, err)
		}
	}
	if err := Production().operatorOK("release-authority"); err != nil {
		t.Errorf("production operator refused: %v", err)
	}
}
