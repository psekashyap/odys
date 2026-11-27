package qualification_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

var providerActuators = []string{
	actuator.ActuatorKafkaConsumerSlowdown, actuator.ActuatorRabbitConsumerSlowdown, actuator.ActuatorMinIOLatency,
}

// Provider-promotion support audit (offline; no authoritative receipt is
// produced outside t.TempDir): for EACH provider actuator, a missing receipt
// leaves it IMPLEMENTED_UNVERIFIED and unselectable; its own receipt under
// the exact binding promotes exactly it; the same receipt under another
// build, source, cluster or context promotes nothing; and a receipt filed
// under another provider's name promotes nothing.
func TestProviderAuditEachProviderNeedsItsOwnBoundReceipt(t *testing.T) {
	env := actuator.Env{Resolver: provider.NewFake(time.Now), Now: time.Now}
	for _, id := range providerActuators {
		t.Run(id, func(t *testing.T) {
			empty, _ := store(t)
			reg, l, err := qualification.NewEpisodeRegistry(empty, binding, env)
			if err != nil || len(l.Qualified) != 0 {
				t.Fatalf("missing receipt: %v %v", l.QualifiedIDs(), err)
			}
			if _, err := reg.SelectForEpisode(id); err == nil {
				t.Fatal("unqualified provider selectable without a receipt")
			}

			s, dir := store(t)
			record(t, s, id)
			reg, l, err = qualification.NewEpisodeRegistry(s, binding, env)
			if err != nil || len(l.Qualified) != 1 || l.QualifiedIDs()[0] != id {
				t.Fatalf("own receipt: %v %v", l.QualifiedIDs(), err)
			}
			for _, other := range append(providerActuators, actuator.ActuatorPodCrash) {
				d, _ := reg.Descriptor(other)
				if (d.Qualification == fault.Qualified) != (other == id) {
					t.Errorf("%s receipt left %s %s", id, other, d.Qualification)
				}
			}

			for name, mutate := range map[string]func(*qualification.Binding){
				"other build":   func(b *qualification.Binding) { b.Build.ExecutableSHA256 = strings.Repeat("0", 64) },
				"other source":  func(b *qualification.Binding) { b.Build.VCSRevision = strings.Repeat("e", 40) },
				"dirty source":  func(b *qualification.Binding) { b.Build.VCSModified = !b.Build.VCSModified },
				"other cluster": func(b *qualification.Binding) { b.Environment.ClusterUID = "11111111-2222-3333-4444-555555555555" },
				"other context": func(b *qualification.Binding) { b.Environment.KubeContext = "kind-other" },
			} {
				b := binding
				mutate(&b)
				if l := load(t, s, b); len(l.Qualified) != 0 || !rejectedWith(l, qualification.ErrBindingMismatch) {
					t.Errorf("%s: promoted %v", name, l.QualifiedIDs())
				}
			}

			// Filed under another provider's name: never that provider.
			other := providerActuators[(indexOf(id)+1)%len(providerActuators)]
			if err := os.Rename(filepath.Join(dir, id+".json"), filepath.Join(dir, other+".json")); err != nil {
				t.Fatal(err)
			}
			if l := load(t, s, binding); len(l.Qualified) != 0 || !rejectedWith(l, qualification.ErrInvalidReceipt) {
				t.Errorf("a %s receipt filed as %s promoted %v", id, other, l.QualifiedIDs())
			}
		})
	}
}

func indexOf(id string) int {
	for i, p := range providerActuators {
		if p == id {
			return i
		}
	}

	return -1
}
