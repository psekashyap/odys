package liveworld

import "testing"

func TestD6BLK1MinIOWorldUsesProjectOwnedImmutableImage(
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
			"effective MinIO deployment profile: %v",
			err,
		)
	}

	const want = "registry.example.invalid/retired-project/" +
		"arena-dependencies/minio@sha256:" +
		"7e3c18326421c9d4c72cdc6ff566d462af0dd8f950e6fe55dee032d0e45b0c74"

	if got.MinIOImage != want {
		t.Fatalf(
			"D6-BLK-1 MinIO image=%q want project-owned "+
				"immutable reference %q",
			got.MinIOImage,
			want,
		)
	}
}
