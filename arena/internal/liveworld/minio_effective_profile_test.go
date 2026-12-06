package liveworld

import (
	"testing"

	"github.com/psekashyap/odys/arena/internal/materialize"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func b11P6MinIOWorld(
	t *testing.T,
) worldgen.WorldSpec {
	t.Helper()

	request := gate07DeployRequest()

	for seed := int64(52000); seed < 52128; seed++ {
		input := request.GenerationInput
		input.Seed = seed
		input.Regime = "medium_mixed"

		bundle, err := worldgen.Generate(input)
		if err != nil {
			t.Fatalf(
				"generate seed=%d: %v",
				seed,
				err,
			)
		}

		for _, datastore := range bundle.World.Datastores {
			if datastore.Kind == "minio" {
				return bundle.World
			}
		}
	}

	t.Fatal(
		"no ordinary MinIO world found in qualification seed range",
	)

	return worldgen.WorldSpec{}
}

func TestB11P6MinIOWorldGetsPinnedDefaultProfile(
	t *testing.T,
) {
	request := gate07DeployRequest()
	world := b11P6MinIOWorld(t)

	got, err := effectiveDeploymentProfileForWorld(
		world,
		request.Profile,
	)
	if err != nil {
		t.Fatalf(
			"effective profile: %v",
			err,
		)
	}

	if got.MinIOImage != currentMinIOImage {
		t.Fatalf(
			"MinIO image=%q want=%q",
			got.MinIOImage,
			currentMinIOImage,
		)
	}

	if got.Resources.MinIO == nil {
		t.Fatal(
			"MinIO execution resources were not injected",
		)
	}

	want := defaultMinIOResourceRequest()

	if *got.Resources.MinIO != want {
		t.Fatalf(
			"MinIO resources=%+v want=%+v",
			*got.Resources.MinIO,
			want,
		)
	}
}

func TestB11P6PreconfiguredMinIOProfileIsPreserved(
	t *testing.T,
) {
	request := gate07DeployRequest()
	world := b11P6MinIOWorld(t)

	custom := materialize.PodResourceRequest{
		CPUMilli:  333,
		MemoryMiB: 444,
	}

	request.Profile.MinIOImage = currentMinIOImage
	request.Profile.Resources.MinIO = &custom

	got, err := effectiveDeploymentProfileForWorld(
		world,
		request.Profile,
	)
	if err != nil {
		t.Fatalf(
			"effective profile: %v",
			err,
		)
	}

	if got.MinIOImage != currentMinIOImage {
		t.Fatalf(
			"MinIO image=%q want=%q",
			got.MinIOImage,
			currentMinIOImage,
		)
	}

	if got.Resources.MinIO == nil {
		t.Fatal(
			"preconfigured MinIO resources disappeared",
		)
	}

	if *got.Resources.MinIO != custom {
		t.Fatalf(
			"MinIO resources=%+v want=%+v",
			*got.Resources.MinIO,
			custom,
		)
	}
}

func TestB11P6PartialMinIOProfileFailsClosed(
	t *testing.T,
) {
	world := b11P6MinIOWorld(t)

	t.Run("image_only", func(t *testing.T) {
		request := gate07DeployRequest()
		request.Profile.MinIOImage = currentMinIOImage

		_, err := effectiveDeploymentProfileForWorld(
			world,
			request.Profile,
		)

		if err == nil {
			t.Fatal(
				"image-only MinIO profile accepted",
			)
		}
	})

	t.Run("resources_only", func(t *testing.T) {
		request := gate07DeployRequest()

		resources := defaultMinIOResourceRequest()
		request.Profile.Resources.MinIO = &resources

		_, err := effectiveDeploymentProfileForWorld(
			world,
			request.Profile,
		)

		if err == nil {
			t.Fatal(
				"resources-only MinIO profile accepted",
			)
		}
	})
}

func TestB11P6NonMinIOWorldDoesNotGainMinIODefaults(
	t *testing.T,
) {
	request := gate07DeployRequest()

	got, err := effectiveDeploymentProfileForWorld(
		worldgen.WorldSpec{},
		request.Profile,
	)
	if err != nil {
		t.Fatalf(
			"effective non-MinIO profile: %v",
			err,
		)
	}

	if got.MinIOImage != "" {
		t.Fatalf(
			"non-MinIO world gained image %q",
			got.MinIOImage,
		)
	}

	if got.Resources.MinIO != nil {
		t.Fatal(
			"non-MinIO world gained MinIO resources",
		)
	}
}
