package liveworld

import (
	"context"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
)

func TestA09cKubectlClusterCapacityVerifierUsesEligibleAllocatableNodes(
	t *testing.T,
) {
	runner := &fakeKubectlRunner{
		stdout: []byte(`
{
  "items": [
    {
      "metadata": {"name": "node-a"},
      "spec": {},
      "status": {
        "allocatable": {
          "cpu": "4500m",
          "memory": "8Gi",
          "pods": "80"
        }
      }
    },
    {
      "metadata": {"name": "node-b"},
      "spec": {},
      "status": {
        "allocatable": {
          "cpu": "6",
          "memory": "8388608Ki",
          "pods": "70"
        }
      }
    },
    {
      "metadata": {"name": "node-soft-taint"},
      "spec": {
        "taints": [
          {"effect": "PreferNoSchedule"}
        ]
      },
      "status": {
        "allocatable": {
          "cpu": "1",
          "memory": "1Gi",
          "pods": "10"
        }
      }
    },
    {
      "metadata": {"name": "node-unschedulable"},
      "spec": {
        "unschedulable": true
      },
      "status": {
        "allocatable": {
          "cpu": "100",
          "memory": "100Gi",
          "pods": "1000"
        }
      }
    },
    {
      "metadata": {"name": "node-hard-taint"},
      "spec": {
        "taints": [
          {"effect": "NoSchedule"}
        ]
      },
      "status": {
        "allocatable": {
          "cpu": "100",
          "memory": "100Gi",
          "pods": "1000"
        }
      }
    }
  ]
}
`),
	}

	verifier := kubectlClusterCapacityVerifier{
		runner: runner,
	}

	err := verifier.Verify(
		context.Background(),
		materialize.ClusterCapacitySpec{
			CPUMilli:  11500,
			MemoryMiB: 17408,
			Pods:      160,
		},
	)
	if err != nil {
		t.Fatalf(
			"Verify eligible allocatable capacity: %v",
			err,
		)
	}

	if len(runner.calls) != 1 {
		t.Fatalf(
			"kubectl calls=%d want=1",
			len(runner.calls),
		)
	}

	want := []string{
		"get",
		"nodes",
		"--output",
		"json",
	}

	got := runner.calls[0]
	if len(got) != len(want) {
		t.Fatalf(
			"kubectl args=%v want=%v",
			got,
			want,
		)
	}

	for i := range want {
		if got[i] != want[i] {
			t.Fatalf(
				"kubectl args=%v want=%v",
				got,
				want,
			)
		}
	}
}

func TestA09cKubectlClusterCapacityVerifierRejectsInsufficientDimension(
	t *testing.T,
) {
	raw := []byte(`
{
  "items": [
    {
      "metadata": {"name": "node-a"},
      "spec": {},
      "status": {
        "allocatable": {
          "cpu": "4",
          "memory": "8Gi",
          "pods": "50"
        }
      }
    }
  ]
}
`)

	tests := []struct {
		name     string
		capacity materialize.ClusterCapacitySpec
		want     string
	}{
		{
			name: "cpu",
			capacity: materialize.ClusterCapacitySpec{
				CPUMilli:  4001,
				MemoryMiB: 8192,
				Pods:      50,
			},
			want: "cpu_milli",
		},
		{
			name: "memory",
			capacity: materialize.ClusterCapacitySpec{
				CPUMilli:  4000,
				MemoryMiB: 8193,
				Pods:      50,
			},
			want: "memory_mib",
		},
		{
			name: "pods",
			capacity: materialize.ClusterCapacitySpec{
				CPUMilli:  4000,
				MemoryMiB: 8192,
				Pods:      51,
			},
			want: "pods",
		},
	}

	for _, test := range tests {
		t.Run(
			test.name,
			func(t *testing.T) {
				runner := &fakeKubectlRunner{
					stdout: raw,
				}

				err := (kubectlClusterCapacityVerifier{
					runner: runner,
				}).Verify(
					context.Background(),
					test.capacity,
				)

				if err == nil {
					t.Fatal(
						"insufficient real cluster capacity unexpectedly accepted",
					)
				}

				if !strings.Contains(
					err.Error(),
					"real cluster capacity insufficient",
				) {
					t.Fatalf(
						"error=%q missing insufficiency classification",
						err,
					)
				}

				if !strings.Contains(
					err.Error(),
					test.want,
				) {
					t.Fatalf(
						"error=%q missing dimension %q",
						err,
						test.want,
					)
				}
			},
		)
	}
}

func TestA09cKubectlClusterCapacityVerifierRejectsMalformedObservation(
	t *testing.T,
) {
	tests := []struct {
		name string
		raw  string
	}{
		{
			name: "malformed_json",
			raw:  `{"items":[`,
		},
		{
			name: "trailing_json",
			raw: `{
			  "items": []
			}
			{"unexpected":true}`,
		},
		{
			name: "bad_cpu",
			raw: `{
			  "items": [{
			    "metadata":{"name":"node-a"},
			    "spec":{},
			    "status":{"allocatable":{
			      "cpu":"not-cpu",
			      "memory":"8Gi",
			      "pods":"50"
			    }}
			  }]
			}`,
		},
		{
			name: "bad_memory",
			raw: `{
			  "items": [{
			    "metadata":{"name":"node-a"},
			    "spec":{},
			    "status":{"allocatable":{
			      "cpu":"4",
			      "memory":"not-memory",
			      "pods":"50"
			    }}
			  }]
			}`,
		},
		{
			name: "bad_pods",
			raw: `{
			  "items": [{
			    "metadata":{"name":"node-a"},
			    "spec":{},
			    "status":{"allocatable":{
			      "cpu":"4",
			      "memory":"8Gi",
			      "pods":"many"
			    }}
			  }]
			}`,
		},
	}

	for _, test := range tests {
		t.Run(
			test.name,
			func(t *testing.T) {
				runner := &fakeKubectlRunner{
					stdout: []byte(test.raw),
				}

				err := (kubectlClusterCapacityVerifier{
					runner: runner,
				}).Verify(
					context.Background(),
					materialize.ClusterCapacitySpec{
						CPUMilli:  1,
						MemoryMiB: 1,
						Pods:      1,
					},
				)

				if err == nil {
					t.Fatal(
						"malformed cluster observation unexpectedly accepted",
					)
				}
			},
		)
	}
}
