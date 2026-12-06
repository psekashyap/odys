package materialize

import (
	"bytes"
	"encoding/json"
	"testing"
)

const k5AKafkaImage = "apache/kafka@sha256:" +
	"77e3df9054047a88b520d0cc46e16696d3b22022e1d580aeccd2632df6532837"

func TestB09K5AHistoricalProfileBytesRemainKafkaFree(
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
		[]byte(`"kafka"`),
		[]byte(`"kafka_image"`),
	} {
		if bytes.Contains(
			raw,
			forbidden,
		) {
			t.Fatalf(
				"historical profile acquired Kafka field: %s",
				raw,
			)
		}
	}
}

func TestB09K5AKafkaProfileRequiresAtomicPair(
	t *testing.T,
) {
	t.Run(
		"image_only",
		func(t *testing.T) {
			profile := r6ABaseProfile()

			profile.KafkaImage =
				k5AKafkaImage

			if err := profile.Validate(); err == nil {
				t.Fatal(
					"Kafka image without resources accepted",
				)
			}
		},
	)

	t.Run(
		"resources_only",
		func(t *testing.T) {
			profile := r6ABaseProfile()

			profile.Resources.Kafka =
				&PodResourceRequest{
					CPUMilli:  500,
					MemoryMiB: 1024,
				}

			if err := profile.Validate(); err == nil {
				t.Fatal(
					"Kafka resources without image accepted",
				)
			}
		},
	)
}

func TestB09K5AKafkaProfileCompletePairValidates(
	t *testing.T,
) {
	profile := r6ABaseProfile()

	profile.KafkaImage =
		k5AKafkaImage

	profile.Resources.Kafka =
		&PodResourceRequest{
			CPUMilli:  500,
			MemoryMiB: 1024,
		}

	if err := profile.Validate(); err != nil {
		t.Fatalf(
			"complete Kafka profile rejected: %v",
			err,
		)
	}

	if _, err := ProfileSHA256(
		profile,
	); err != nil {
		t.Fatalf(
			"hash complete Kafka profile: %v",
			err,
		)
	}
}

func TestB09K5AKafkaResourcesStillUsePositiveValidation(
	t *testing.T,
) {
	profile := r6ABaseProfile()

	profile.KafkaImage =
		k5AKafkaImage

	profile.Resources.Kafka =
		&PodResourceRequest{
			CPUMilli:  0,
			MemoryMiB: 1024,
		}

	if err := profile.Validate(); err == nil {
		t.Fatal(
			"Kafka zero CPU resources accepted",
		)
	}
}
