package release

import (
	"strings"
	"time"
)

// Environments a keyset or deployment declares.
const (
	EnvProduction = "PRODUCTION"
	EnvTest       = "TEST"
)

// TestOperatorPrefix names every TEST-authority operator. Production
// verification refuses it whatever else a document claims.
const TestOperatorPrefix = "odys-test"

// Provisional engineering bounds, enforced by every policy now. They are
// structural limits only: the operational lifetimes and rotation intervals
// (decision D-4) await separate approval and may only tighten them.
const (
	clockSkew          = 2 * time.Minute          // tolerance for a document issued slightly in the future
	maxReleaseLifetime = 31 * 24 * time.Hour      // issued_at to expires_at of a release
	maxKeysetLifetime  = 400 * 24 * time.Hour     // issued_at to expires_at of a keyset
	maxKeyLifetime     = 3 * 365 * 24 * time.Hour // not_before to not_after of a RELEASE key
)

// Policy is the verifier's expected environment. Production is the only
// exported constructor: there is no runtime switch, flag or field through
// which a caller could make production verification accept TEST authority.
// A zero Policy verifies nothing.
type Policy struct {
	environment string
}

// Production is the policy every server uses: PRODUCTION keysets and
// deployments only, no operator in the TEST namespace.
func Production() Policy { return Policy{environment: EnvProduction} }

// check refuses a zero or unknown policy and a missing clock.
func (p Policy) check(now time.Time) error {
	if p.environment != EnvProduction && p.environment != EnvTest {
		return Refuse(CodePolicy, "no verification policy")
	}
	if now.IsZero() {
		return Refuse(CodeNoClock, "verification needs the current time")
	}

	return nil
}

// environmentOK refuses a document of another environment than the
// policy's: TEST authority under Production, and the reverse.
func (p Policy) environmentOK(env string) error {
	if env != p.environment {
		return Refuse(CodeTestAuthority, "environment %q under a %s policy", env, p.environment)
	}

	return nil
}

// operatorOK keeps the TEST operator namespace and production apart.
func (p Policy) operatorOK(operator string) error {
	test := strings.HasPrefix(strings.ToLower(operator), TestOperatorPrefix) // the namespace is case-insensitive
	if test != (p.environment == EnvTest) {
		return Refuse(CodeTestAuthority, "operator %q under a %s policy", operator, p.environment)
	}

	return nil
}
