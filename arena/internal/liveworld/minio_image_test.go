package liveworld

import "testing"

func TestMinIOWorldUsesPinnedPublicImage(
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

	const want = "cgr.dev/chainguard/minio@sha256:" +
		"ad134b2dd572ae0d989d6807c3e45516cc75a34883a8021db2ff04be5d1d496a"

	if got.MinIOImage != want {
		t.Fatalf(
			"MinIO image=%q want the pinned public "+
				"digest reference %q",
			got.MinIOImage,
			want,
		)
	}
}
