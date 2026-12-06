package materialize

import (
	"strings"
	"testing"
)

func TestA09bDeploymentProfileRejectsInvalidClusterCapacity(
	t *testing.T,
) {
	tests := []struct {
		name   string
		mutate func(*ClusterCapacitySpec)
		want   string
	}{
		{
			name: "zero_cpu",
			mutate: func(capacity *ClusterCapacitySpec) {
				capacity.CPUMilli = 0
			},
			want: "cpu_milli",
		},
		{
			name: "negative_cpu",
			mutate: func(capacity *ClusterCapacitySpec) {
				capacity.CPUMilli = -1
			},
			want: "cpu_milli",
		},
		{
			name: "zero_memory",
			mutate: func(capacity *ClusterCapacitySpec) {
				capacity.MemoryMiB = 0
			},
			want: "memory_mib",
		},
		{
			name: "negative_memory",
			mutate: func(capacity *ClusterCapacitySpec) {
				capacity.MemoryMiB = -1
			},
			want: "memory_mib",
		},
		{
			name: "zero_pods",
			mutate: func(capacity *ClusterCapacitySpec) {
				capacity.Pods = 0
			},
			want: "pods",
		},
		{
			name: "negative_pods",
			mutate: func(capacity *ClusterCapacitySpec) {
				capacity.Pods = -1
			},
			want: "pods",
		},
	}

	for _, test := range tests {
		t.Run(
			test.name,
			func(t *testing.T) {
				profile := gate02Profile()
				test.mutate(
					&profile.ClusterCapacity,
				)

				err := profile.Validate()
				if err == nil {
					t.Fatal(
						"invalid cluster capacity unexpectedly validated",
					)
				}

				if !strings.Contains(
					err.Error(),
					test.want,
				) {
					t.Fatalf(
						"error=%q missing field %q",
						err,
						test.want,
					)
				}
			},
		)
	}
}
