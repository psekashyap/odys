package liveworld

import (
	"errors"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
)

// The cluster-free deploy admission admits an executable load-profile
// world deterministically, and refuses exactly what the deploy path
// refuses before contacting a cluster: an unparseable spec, and a world
// whose requests exceed the declared cluster's safe limit.
func TestStaticAdmissionIsTheDeployPathWithoutACluster(t *testing.T) {
	spec := day5EpisodeSpec()
	spec.SteadyRPS, spec.LoadProfileTraffic = 0, true
	spec.ClusterCPUMilli, spec.ClusterMemoryMiB, spec.ClusterPods = 12000, 48128, 165
	var adm StaticAdmission
	var err error
	for seed := int64(47001); seed < 47101; seed++ {
		spec.Seed = seed
		if adm, err = spec.StaticAdmission(); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("no admitted world: %v", err)
	}
	ns, _ := materialize.EpisodeNamespace(spec.EpisodeID)
	if adm.Namespace != ns || adm.WorldBundleSHA256 == "" || adm.MaterializedBundleSHA256 == "" ||
		adm.RequestedPods == 0 || adm.RequestedCPUMilli > adm.SafeCPUMilli || adm.SafeCPUMilli != 12000*85/100 {
		t.Fatalf("admission %+v", adm)
	}
	again, err := spec.StaticAdmission()
	if err != nil || again != adm {
		t.Fatalf("not deterministic: %+v vs %+v (%v)", again, adm, err)
	}

	tight := spec
	tight.ClusterCPUMilli = 1000
	if _, err := tight.StaticAdmission(); err == nil || !strings.Contains(err.Error(), "cluster capacity") {
		t.Fatalf("over-capacity world admitted: %v", err)
	}
	bad := spec
	bad.LoadProfile = "HEALTHY_FAST"
	if _, err := bad.StaticAdmission(); !errors.Is(err, ErrEpisodeSpec) {
		t.Fatalf("invalid spec: %v", err)
	}
}
