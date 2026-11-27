package materialize

import (
	"bytes"
	"encoding/json"
	"testing"
)

const b10MinIOImage = "minio/minio@sha256:14cea493d9a34af32f524e538b8346cf79f3321eff8e708c1e2960462bd8936e"

func TestB10I2AHistoricalProfileBytesRemainMinIOFree(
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
		[]byte(`"minio"`),
		[]byte(`"minio_image"`),
	} {
		if bytes.Contains(
			raw,
			forbidden,
		) {
			t.Fatalf(
				"historical profile acquired MinIO field: %s",
				raw,
			)
		}
	}
}

func TestB10I2AMinIOProfileRequiresAtomicPair(
	t *testing.T,
) {
	t.Run(
		"image_only",
		func(t *testing.T) {
			profile := r6ABaseProfile()

			profile.MinIOImage =
				b10MinIOImage

			if err := profile.Validate(); err == nil {
				t.Fatal(
					"MinIO image without resources accepted",
				)
			}
		},
	)

	t.Run(
		"resources_only",
		func(t *testing.T) {
			profile := r6ABaseProfile()

			profile.Resources.MinIO =
				&PodResourceRequest{
					CPUMilli:  250,
					MemoryMiB: 256,
				}

			if err := profile.Validate(); err == nil {
				t.Fatal(
					"MinIO resources without image accepted",
				)
			}
		},
	)
}

func TestB10I2AMinIOCompletePairValidates(
	t *testing.T,
) {
	profile := r6ABaseProfile()

	profile.MinIOImage =
		b10MinIOImage

	profile.Resources.MinIO =
		&PodResourceRequest{
			CPUMilli:  250,
			MemoryMiB: 256,
		}

	if err := profile.Validate(); err != nil {
		t.Fatalf(
			"complete MinIO profile rejected: %v",
			err,
		)
	}

	if _, err := ProfileSHA256(
		profile,
	); err != nil {
		t.Fatalf(
			"hash MinIO profile: %v",
			err,
		)
	}
}

func TestB10I2AMinIOResourcesRemainPositive(
	t *testing.T,
) {
	profile := r6ABaseProfile()

	profile.MinIOImage =
		b10MinIOImage

	profile.Resources.MinIO =
		&PodResourceRequest{
			CPUMilli:  0,
			MemoryMiB: 256,
		}

	if err := profile.Validate(); err == nil {
		t.Fatal(
			"MinIO zero CPU resources accepted",
		)
	}
}

func TestB10I2AMinIOResourceMaterializationDispatch(
	t *testing.T,
) {
	profile := r6ABaseProfile()

	profile.MinIOImage =
		b10MinIOImage

	profile.Resources.MinIO =
		&PodResourceRequest{
			CPUMilli:  250,
			MemoryMiB: 256,
		}

	resource, cpu, memory, err :=
		resourceMaterializationForKey(
			profile.Resources,
			"minio",
		)

	if err != nil {
		t.Fatal(err)
	}

	if resource.CPUMilli != 250 ||
		resource.MemoryMiB != 256 {
		t.Fatalf(
			"MinIO resources=%#v",
			resource,
		)
	}

	if cpu != logicalMinIOCPU ||
		memory != logicalMinIOMemory {
		t.Fatalf(
			"MinIO placeholders cpu=%q memory=%q",
			cpu,
			memory,
		)
	}

	if got := imagePlaceholderForKey(
		"minio",
	); got != logicalMinIOImage {
		t.Fatalf(
			"MinIO image placeholder=%q want=%q",
			got,
			logicalMinIOImage,
		)
	}
}

func TestB10I2AMinIOResourceDispatchFailsClosedWithoutResources(
	t *testing.T,
) {
	profile := r6ABaseProfile()

	if _, _, _, err :=
		resourceMaterializationForKey(
			profile.Resources,
			"minio",
		); err == nil {
		t.Fatal(
			"MinIO resource dispatch accepted missing resources",
		)
	}
}
