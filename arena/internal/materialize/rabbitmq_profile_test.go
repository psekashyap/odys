package materialize

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func r6AImmutableImage() string {
	return "example.com/arena/test@sha256:" +
		strings.Repeat("a", 64)
}

func r6ABaseProfile() DeploymentProfile {
	image := r6AImmutableImage()

	return DeploymentProfile{
		Resources: ExecutionResourceProfile{
			ArenaNode: PodResourceRequest{
				CPUMilli:  100,
				MemoryMiB: 128,
			},
			Traffic: PodResourceRequest{
				CPUMilli:  50,
				MemoryMiB: 64,
			},
			Redis: PodResourceRequest{
				CPUMilli:  100,
				MemoryMiB: 128,
			},
			Postgres: PodResourceRequest{
				CPUMilli:  200,
				MemoryMiB: 256,
			},
			OTelCollector: PodResourceRequest{
				CPUMilli:  100,
				MemoryMiB: 128,
			},
		},
		ClusterCapacity: ClusterCapacitySpec{
			CPUMilli:  10000,
			MemoryMiB: 16384,
			Pods:      100,
		},
		Name:               "r6a-test",
		ArenaNodeImage:     image,
		TrafficImage:       image,
		RedisImage:         image,
		PostgresImage:      image,
		OTelCollectorImage: image,
	}
}

func TestB05R6AHistoricalProfileBytesRemainRabbitFree(
	t *testing.T,
) {
	profile := r6ABaseProfile()

	if err := profile.Validate(); err != nil {
		t.Fatalf(
			"historical profile rejected: %v",
			err,
		)
	}

	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}

	for _, forbidden := range [][]byte{
		[]byte(`"rabbitmq"`),
		[]byte(`"rabbitmq_image"`),
	} {
		if bytes.Contains(raw, forbidden) {
			t.Fatalf(
				"historical profile acquired Rabbit field: %s",
				raw,
			)
		}
	}
}

func TestB05R6ARabbitProfileRequiresAtomicPair(
	t *testing.T,
) {
	t.Run(
		"image_only",
		func(t *testing.T) {
			profile := r6ABaseProfile()
			profile.RabbitMQImage =
				r6AImmutableImage()

			if err := profile.Validate(); err == nil {
				t.Fatal(
					"Rabbit image without resources accepted",
				)
			}
		},
	)

	t.Run(
		"resources_only",
		func(t *testing.T) {
			profile := r6ABaseProfile()
			profile.Resources.RabbitMQ =
				&PodResourceRequest{
					CPUMilli:  250,
					MemoryMiB: 512,
				}

			if err := profile.Validate(); err == nil {
				t.Fatal(
					"Rabbit resources without image accepted",
				)
			}
		},
	)
}

func TestB05R6ARabbitProfileDispatchIsComplete(
	t *testing.T,
) {
	profile := r6ABaseProfile()

	profile.RabbitMQImage =
		r6AImmutableImage()

	profile.Resources.RabbitMQ =
		&PodResourceRequest{
			CPUMilli:  250,
			MemoryMiB: 512,
		}

	if err := profile.Validate(); err != nil {
		t.Fatalf(
			"Rabbit profile rejected: %v",
			err,
		)
	}

	resource, cpu, memory, err :=
		resourceMaterializationForKey(
			profile.Resources,
			"rabbitmq",
		)
	if err != nil {
		t.Fatal(err)
	}

	if resource.CPUMilli != 250 ||
		resource.MemoryMiB != 512 {
		t.Fatalf(
			"Rabbit resources=%#v",
			resource,
		)
	}

	if cpu != logicalRabbitMQCPU ||
		memory != logicalRabbitMQMemory {
		t.Fatalf(
			"Rabbit resource placeholders cpu=%q memory=%q",
			cpu,
			memory,
		)
	}

	if got := imagePlaceholderForKey(
		"rabbitmq",
	); got != logicalRabbitMQImage {
		t.Fatalf(
			"Rabbit image placeholder=%q want=%q",
			got,
			logicalRabbitMQImage,
		)
	}
}
