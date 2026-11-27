package releasegate

import (
	"fmt"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/trustconfig"
)

func refuse(format string, args ...any) error { return fmt.Errorf("releasegate: "+format, args...) }

// GrantOf is the validity a verified authority grants: until the earliest
// of the release's expiry, its signing key's not_after and the keyset's
// expiry.
func GrantOf(a *trustconfig.Authority) (Grant, error) {
	rel, ks := a.Release(), a.Keyset().Keyset()
	deadline, err := earliestDeadline(rel.ExpiresAt(), rel.Key().NotAfter, ks.ExpiresAt)
	if err != nil {
		return Grant{}, err
	}

	return Grant{Deadline: deadline, ReleaseSeq: rel.Release().Sequence, KeysetSeq: ks.Sequence, ReleaseID: rel.Release().ReleaseID}, nil
}

// earliestDeadline is the end of an authority's validity: the earliest of
// the release's expiry and each further RFC 3339 expiry (its signing key's
// not_after, the keyset's expires_at). Each one ends the authority on its
// own; none is ever skipped.
func earliestDeadline(releaseExpiry time.Time, expiries ...string) (time.Time, error) {
	deadline := releaseExpiry
	for _, s := range expiries {
		t, ok := release.ParseTime(s)
		if !ok {
			return time.Time{}, refuse("unparseable expiry %q in verified authority", s)
		}
		if t.Before(deadline) {
			deadline = t
		}
	}

	return deadline, nil
}
