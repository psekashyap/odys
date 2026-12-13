package materialize

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

type a09bCapacityValues struct {
	CPUMilli  int `json:"cpu_milli"`
	MemoryMiB int `json:"memory_mib"`
	Pods      int `json:"pods"`
}

type a09bHeadroomPercent struct {
	CPU    int `json:"cpu"`
	Memory int `json:"memory"`
	Pods   int `json:"pods"`
}

type a09bWorkloadCounts struct {
	ArenaNode     int `json:"arena_node"`
	Traffic       int `json:"traffic"`
	Redis         int `json:"redis"`
	Postgres      int `json:"postgres"`
	OTelCollector int `json:"otel_collector"`
}

type a09bClusterCapacityReport struct {
	Capacity        a09bCapacityValues  `json:"capacity"`
	Requested       a09bCapacityValues  `json:"requested"`
	SafeLimit       a09bCapacityValues  `json:"safe_limit"`
	HeadroomPercent a09bHeadroomPercent `json:"headroom_percent"`
	WorkloadCounts  a09bWorkloadCounts  `json:"workload_counts"`
	RequestedPVCs   int                 `json:"requested_pvcs"`
	WithinCapacity  bool                `json:"within_capacity"`
}

func TestA09bDeploymentProfileOwnsClusterCapacity(
	t *testing.T,
) {
	profile := gate02Profile()

	profile.ClusterCapacity = ClusterCapacitySpec{
		CPUMilli:  10000,
		MemoryMiB: 20000,
		Pods:      100,
	}

	if err := profile.Validate(); err != nil {
		t.Fatalf(
			"validate cluster-capacity profile: %v",
			err,
		)
	}

	first, err := ProfileSHA256(profile)
	if err != nil {
		t.Fatalf(
			"hash first cluster-capacity profile: %v",
			err,
		)
	}

	changed := profile
	changed.ClusterCapacity.CPUMilli++

	second, err := ProfileSHA256(changed)
	if err != nil {
		t.Fatalf(
			"hash changed cluster-capacity profile: %v",
			err,
		)
	}

	if first == second {
		t.Fatal(
			"DeploymentProfile cluster capacity does not affect ProfileSHA256",
		)
	}
}

func TestA09bMaterializeReportsExactClusterDemand(
	t *testing.T,
) {
	source := gate02Bundle(t)
	profile := gate02Profile()

	expected := a09bExpectedClusterDemand(
		source,
		profile,
	)

	profile.ClusterCapacity = ClusterCapacitySpec{
		CPUMilli:  expected.CPUMilli + 10000,
		MemoryMiB: expected.MemoryMiB + 20000,
		Pods:      expected.Pods + 100,
	}

	first, err := Materialize(
		source,
		"ep-a09b-capacity",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"materialize safe cluster-capacity profile: %v",
			err,
		)
	}

	raw, ok := first.Files["private/cluster_capacity.json"]
	if !ok {
		t.Fatal(
			"materialization missing private/cluster_capacity.json",
		)
	}

	var report a09bClusterCapacityReport
	if err := json.Unmarshal(
		raw,
		&report,
	); err != nil {
		t.Fatalf(
			"decode cluster-capacity report: %v",
			err,
		)
	}

	if report.Capacity != (a09bCapacityValues{
		CPUMilli:  profile.ClusterCapacity.CPUMilli,
		MemoryMiB: profile.ClusterCapacity.MemoryMiB,
		Pods:      profile.ClusterCapacity.Pods,
	}) {
		t.Fatalf(
			"capacity=%+v want profile=%+v",
			report.Capacity,
			profile.ClusterCapacity,
		)
	}

	if report.Requested != expected {
		t.Fatalf(
			"requested=%+v want=%+v",
			report.Requested,
			expected,
		)
	}

	wantSafe := a09bCapacityValues{
		CPUMilli: profile.ClusterCapacity.CPUMilli *
			85 / 100,
		MemoryMiB: profile.ClusterCapacity.MemoryMiB *
			85 / 100,
		Pods: profile.ClusterCapacity.Pods *
			90 / 100,
	}

	if report.SafeLimit != wantSafe {
		t.Fatalf(
			"safe_limit=%+v want=%+v",
			report.SafeLimit,
			wantSafe,
		)
	}

	if report.HeadroomPercent != (a09bHeadroomPercent{
		CPU:    15,
		Memory: 15,
		Pods:   10,
	}) {
		t.Fatalf(
			"headroom_percent=%+v want cpu=15 memory=15 pods=10",
			report.HeadroomPercent,
		)
	}

	wantCounts := a09bExpectedWorkloadCounts(source)

	if report.WorkloadCounts != wantCounts {
		t.Fatalf(
			"workload_counts=%+v want=%+v",
			report.WorkloadCounts,
			wantCounts,
		)
	}

	if !report.WithinCapacity {
		t.Fatal(
			"safe materialization report says within_capacity=false",
		)
	}

	if report.RequestedPVCs != a09bExpectedPVCCount(source) {
		t.Fatalf(
			"requested_pvcs=%d want=%d",
			report.RequestedPVCs,
			a09bExpectedPVCCount(source),
		)
	}

	// The private report must already exist when the materialized
	// bundle hash is computed.
	if got := independentFilesSHA256(
		first.Files,
	); got != first.MaterializedBundleSHA256 {
		t.Fatalf(
			"materialized hash=%q independent hash including cluster report=%q",
			first.MaterializedBundleSHA256,
			got,
		)
	}

	second, err := Materialize(
		source,
		"ep-a09b-capacity",
		profile,
	)
	if err != nil {
		t.Fatalf(
			"repeat materialize cluster capacity: %v",
			err,
		)
	}

	if !bytes.Equal(
		first.Files["private/cluster_capacity.json"],
		second.Files["private/cluster_capacity.json"],
	) {
		t.Fatal(
			"private/cluster_capacity.json is not deterministic",
		)
	}
}

func TestA09bUnsafeClusterCapacityIsRejected(
	t *testing.T,
) {
	source := gate02Bundle(t)
	base := gate02Profile()

	demand := a09bExpectedClusterDemand(
		source,
		base,
	)

	safe := ClusterCapacitySpec{
		CPUMilli:  demand.CPUMilli*100/85 + 100,
		MemoryMiB: demand.MemoryMiB*100/85 + 100,
		Pods:      demand.Pods*100/90 + 10,
	}

	tests := []struct {
		name   string
		mutate func(*ClusterCapacitySpec)
		want   string
	}{
		{
			name: "cpu",
			mutate: func(capacity *ClusterCapacitySpec) {
				capacity.CPUMilli =
					demand.CPUMilli
			},
			want: "cpu_milli",
		},
		{
			name: "memory",
			mutate: func(capacity *ClusterCapacitySpec) {
				capacity.MemoryMiB =
					demand.MemoryMiB
			},
			want: "memory_mib",
		},
		{
			name: "pods",
			mutate: func(capacity *ClusterCapacitySpec) {
				capacity.Pods =
					demand.Pods
			},
			want: "pods",
		},
	}

	for _, test := range tests {
		t.Run(
			test.name,
			func(t *testing.T) {
				profile := base
				profile.ClusterCapacity = safe
				test.mutate(
					&profile.ClusterCapacity,
				)

				_, err := Materialize(
					source,
					"ep-a09b-"+test.name,
					profile,
				)
				if err == nil {
					t.Fatal(
						"unsafe cluster capacity unexpectedly materialized",
					)
				}

				if !strings.Contains(
					err.Error(),
					"cluster capacity unsafe",
				) {
					t.Fatalf(
						"error=%q missing cluster capacity unsafe",
						err,
					)
				}

				if !strings.Contains(
					err.Error(),
					test.want,
				) {
					t.Fatalf(
						"error=%q missing limiting dimension %q",
						err,
						test.want,
					)
				}
			},
		)
	}
}

func a09bExpectedClusterDemand(
	source worldgen.Bundle,
	profile DeploymentProfile,
) a09bCapacityValues {
	counts := a09bExpectedWorkloadCounts(
		source,
	)

	return a09bCapacityValues{
		CPUMilli: counts.ArenaNode*
			profile.Resources.ArenaNode.CPUMilli +
			counts.Traffic*
				profile.Resources.Traffic.CPUMilli +
			counts.Redis*
				profile.Resources.Redis.CPUMilli +
			counts.Postgres*
				profile.Resources.Postgres.CPUMilli +
			counts.OTelCollector*
				profile.Resources.OTelCollector.CPUMilli,

		MemoryMiB: counts.ArenaNode*
			profile.Resources.ArenaNode.MemoryMiB +
			counts.Traffic*
				profile.Resources.Traffic.MemoryMiB +
			counts.Redis*
				profile.Resources.Redis.MemoryMiB +
			counts.Postgres*
				profile.Resources.Postgres.MemoryMiB +
			counts.OTelCollector*
				profile.Resources.OTelCollector.MemoryMiB,

		Pods: counts.ArenaNode +
			counts.Traffic +
			counts.Redis +
			counts.Postgres +
			counts.OTelCollector,
	}
}

func a09bExpectedWorkloadCounts(
	source worldgen.Bundle,
) a09bWorkloadCounts {
	counts := a09bWorkloadCounts{
		ArenaNode:     len(source.World.Services),
		Traffic:       1,
		OTelCollector: 1,
	}

	for _, resource := range source.World.Datastores {
		switch resource.Kind {
		case "redis":
			counts.Redis++
		case "postgres":
			counts.Postgres++
		}
	}

	return counts
}

func a09bExpectedPVCCount(
	source worldgen.Bundle,
) int {
	count := 0

	for path, raw := range source.Files {
		if !strings.HasPrefix(
			path,
			"manifests/",
		) {
			continue
		}

		if strings.Contains(
			string(raw),
			"kind: PersistentVolumeClaim",
		) {
			count++
		}
	}

	return count
}
