package qualification_test

import (
	"errors"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// A provider-qualification receipt is the only thing that promotes a
// provider actuator, it promotes exactly that actuator, and only under the
// binding it was issued for.
func TestProviderReceiptPromotesExactlyThatProvider(t *testing.T) {
	kafka := actuator.ActuatorKafkaConsumerSlowdown
	s, _ := store(t)
	record(t, s, kafka)

	env := actuator.Env{Resolver: provider.NewFake(time.Now), Now: time.Now}
	reg, l, err := qualification.NewEpisodeRegistry(s, binding, env)
	if err != nil {
		t.Fatal(err)
	}
	if got := l.QualifiedIDs(); len(got) != 1 || got[0] != kafka {
		t.Fatalf("qualified %v", got)
	}
	for _, r := range actuator.UnverifiedRegistrations() {
		d, err := reg.Descriptor(r.Definition.ID)
		if err != nil {
			t.Fatal(err)
		}
		want := fault.ImplementedUnverified
		if r.Definition.ID == kafka {
			want = fault.Qualified
		}
		if d.Qualification != want {
			t.Errorf("%s is %s, want %s", r.Definition.ID, d.Qualification, want)
		}
	}
	if _, err := reg.SelectForEpisode(kafka); err != nil {
		t.Fatalf("QUALIFIED provider not selectable: %v", err)
	}
	if _, err := reg.SelectForEpisode(actuator.ActuatorMinIOLatency); !errors.Is(err, fault.ErrQualificationRejected) {
		t.Fatalf("unqualified provider selectable: %v", err)
	}

	// Under another build the same receipt promotes nothing.
	other := binding
	other.Build.ExecutableSHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
	reg, l, err = qualification.NewEpisodeRegistry(s, other, env)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Qualified) != 0 || !rejectedWith(l, qualification.ErrBindingMismatch) {
		t.Fatalf("receipt promoted under a foreign binding: %v %+v", l.QualifiedIDs(), l.Rejected)
	}
	if _, err := reg.SelectForEpisode(kafka); !errors.Is(err, fault.ErrQualificationRejected) {
		t.Fatalf("provider selectable without a bound receipt: %v", err)
	}
}
