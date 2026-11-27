package liveworld

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const (
	d22VerifierRevision = "1111111111111111111111111111111111111111"

	d22VerifierOtherRevision = "2222222222222222222222222222222222222222"

	d22VerifierDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

type d22BuildIdentitySource struct {
	revision string
	modified bool
	err      error
}

func (s d22BuildIdentitySource) Read(
	_ context.Context,
) (executableBuildIdentity, error) {
	if s.err != nil {
		return executableBuildIdentity{}, s.err
	}

	return executableBuildIdentity{
		Revision: s.revision,
		Modified: s.modified,
	}, nil
}

type d22ImageInspector struct {
	calls int

	result inspectedRuntimeImage
	err    error
}

func (i *d22ImageInspector) Inspect(
	_ context.Context,
	reference string,
) (inspectedRuntimeImage, error) {
	i.calls++

	if i.err != nil {
		return inspectedRuntimeImage{}, i.err
	}

	result := i.result
	result.RequestedReference = reference

	return result, nil
}

func d22VerifierRequest() buildProvenanceRequest {
	return buildProvenanceRequest{
		ClaimedGeneratorRevision: d22VerifierRevision,

		RuntimeImageReference: "docker.io/library/arena-runtime@" +
			d22VerifierDigest,
	}
}

func d22ValidInspectedImage() inspectedRuntimeImage {
	return inspectedRuntimeImage{
		ImageID: d22VerifierDigest,

		RepoDigests: []string{
			"arena-runtime@" +
				d22VerifierDigest,
		},

		OCIRevision: d22VerifierRevision,

		OCISource: "https://github.com/psekashyap/odys",
	}
}

func d22ProductionVerifier(
	build executableBuildIdentitySource,
	image runtimeImageInspector,
) productionBuildProvenanceVerifier {
	return productionBuildProvenanceVerifier{
		buildIdentitySource: build,
		imageInspector:      image,
	}
}

func TestD4Found022ProductionVerifierRejectsUntrustedExecutableIdentity(
	t *testing.T,
) {
	request := d22VerifierRequest()

	cases := []struct {
		name     string
		revision string
		modified bool
	}{
		{
			name:     "missing revision",
			revision: "",
		},
		{
			name:     "modified executable",
			revision: d22VerifierRevision,
			modified: true,
		},
	}

	for _, tc := range cases {
		t.Run(
			tc.name,
			func(t *testing.T) {
				inspector := &d22ImageInspector{
					result: d22ValidInspectedImage(),
				}

				verifier := d22ProductionVerifier(
					d22BuildIdentitySource{
						revision: tc.revision,
						modified: tc.modified,
					},
					inspector,
				)

				_, err := verifier.Verify(
					context.Background(),
					request,
				)

				if err == nil {
					t.Fatal(
						"Verify accepted untrusted executable identity",
					)
				}

				if inspector.calls != 0 {
					t.Fatalf(
						"image inspector calls=%d want 0",
						inspector.calls,
					)
				}
			},
		)
	}
}

func TestD4Found022ProductionVerifierAllowsIndependentWorldGeneratorRevision(
	t *testing.T,
) {
	request := d22VerifierRequest()

	image := d22ValidInspectedImage()
	image.OCIRevision = d22VerifierOtherRevision

	inspector := &d22ImageInspector{
		result: image,
	}

	verifier := d22ProductionVerifier(
		d22BuildIdentitySource{
			revision: d22VerifierOtherRevision,
		},
		inspector,
	)

	got, err := verifier.Verify(
		context.Background(),
		request,
	)
	if err != nil {
		t.Fatalf(
			"Verify rejected independent world-generator and execution revisions: %v",
			err,
		)
	}

	if inspector.calls != 1 {
		t.Fatalf(
			"image inspector calls=%d want 1",
			inspector.calls,
		)
	}

	if got.GeneratorRevision !=
		d22VerifierOtherRevision {

		t.Fatalf(
			"execution revision=%q want %q",
			got.GeneratorRevision,
			d22VerifierOtherRevision,
		)
	}

	if got.RuntimeRevision !=
		d22VerifierOtherRevision {

		t.Fatalf(
			"runtime revision=%q want execution revision %q",
			got.RuntimeRevision,
			d22VerifierOtherRevision,
		)
	}

	if got.GeneratorRevision ==
		request.ClaimedGeneratorRevision {

		t.Fatal(
			"world-generator identity collapsed into execution identity",
		)
	}
}

func TestD4Found022ProductionVerifierImageInspectionFailureDoesNotLeak(
	t *testing.T,
) {
	const secret = "D4FOUND022-DOCKER-INSPECT-PRIVATE-DETAIL"

	request := d22VerifierRequest()

	inspector := &d22ImageInspector{
		err: errors.New(secret),
	}

	verifier := d22ProductionVerifier(
		d22BuildIdentitySource{
			revision: d22VerifierRevision,
		},
		inspector,
	)

	_, err := verifier.Verify(
		context.Background(),
		request,
	)

	if err == nil {
		t.Fatal(
			"Verify succeeded despite image inspection failure",
		)
	}

	if strings.Contains(
		err.Error(),
		secret,
	) {
		t.Fatalf(
			"image inspection backend detail leaked: %v",
			err,
		)
	}

	if inspector.calls != 1 {
		t.Fatalf(
			"image inspector calls=%d want 1",
			inspector.calls,
		)
	}
}

func TestD4Found022ProductionVerifierRejectsImmutableImageIdentityMismatch(
	t *testing.T,
) {
	request := d22VerifierRequest()

	t.Run(
		"image ID differs from requested digest",
		func(t *testing.T) {
			image := d22ValidInspectedImage()

			image.ImageID =
				"sha256:" +
					strings.Repeat(
						"b",
						64,
					)

			inspector := &d22ImageInspector{
				result: image,
			}

			verifier := d22ProductionVerifier(
				d22BuildIdentitySource{
					revision: d22VerifierRevision,
				},
				inspector,
			)

			_, err := verifier.Verify(
				context.Background(),
				request,
			)

			if err == nil {
				t.Fatal(
					"Verify accepted image ID different from requested immutable digest",
				)
			}

			if inspector.calls != 1 {
				t.Fatalf(
					"image inspector calls=%d want 1",
					inspector.calls,
				)
			}
		},
	)

	t.Run(
		"requested digest absent from repo digests",
		func(t *testing.T) {
			image := d22ValidInspectedImage()

			image.RepoDigests = []string{
				"arena-runtime@sha256:" +
					strings.Repeat(
						"c",
						64,
					),
			}

			inspector := &d22ImageInspector{
				result: image,
			}

			verifier := d22ProductionVerifier(
				d22BuildIdentitySource{
					revision: d22VerifierRevision,
				},
				inspector,
			)

			_, err := verifier.Verify(
				context.Background(),
				request,
			)

			if err == nil {
				t.Fatal(
					"Verify accepted image without requested immutable RepoDigest",
				)
			}

			if inspector.calls != 1 {
				t.Fatalf(
					"image inspector calls=%d want 1",
					inspector.calls,
				)
			}
		},
	)
}

const d22VerifierSource = "https://github.com/psekashyap/odys"

func TestD4Found022ProductionVerifierRejectsUntrustedOCIMetadata(
	t *testing.T,
) {
	request := d22VerifierRequest()

	cases := []struct {
		name     string
		revision string
		source   string
	}{
		{
			name:     "missing OCI revision",
			revision: "",
			source:   d22VerifierSource,
		},
		{
			name:     "mismatched OCI revision",
			revision: d22VerifierOtherRevision,
			source:   d22VerifierSource,
		},
		{
			name:     "missing OCI source",
			revision: d22VerifierRevision,
			source:   "",
		},
		{
			name:     "wrong OCI source",
			revision: d22VerifierRevision,
			source:   "https://example.invalid/not-arena",
		},
	}

	for _, tc := range cases {
		t.Run(
			tc.name,
			func(t *testing.T) {
				image := d22ValidInspectedImage()
				image.OCIRevision = tc.revision
				image.OCISource = tc.source

				inspector := &d22ImageInspector{
					result: image,
				}

				verifier := d22ProductionVerifier(
					d22BuildIdentitySource{
						revision: d22VerifierRevision,
					},
					inspector,
				)

				_, err := verifier.Verify(
					context.Background(),
					request,
				)

				if err == nil {
					t.Fatal(
						"Verify accepted untrusted OCI build metadata",
					)
				}

				if inspector.calls != 1 {
					t.Fatalf(
						"image inspector calls=%d want 1",
						inspector.calls,
					)
				}
			},
		)
	}
}

func TestD4Found022ProductionVerifierAcceptsBoundIdentity(
	t *testing.T,
) {
	request := d22VerifierRequest()

	inspector := &d22ImageInspector{
		result: d22ValidInspectedImage(),
	}

	verifier := d22ProductionVerifier(
		d22BuildIdentitySource{
			revision: d22VerifierRevision,
		},
		inspector,
	)

	got, err := verifier.Verify(
		context.Background(),
		request,
	)

	if err != nil {
		t.Fatalf(
			"Verify: %v",
			err,
		)
	}

	if inspector.calls != 1 {
		t.Fatalf(
			"image inspector calls=%d want 1",
			inspector.calls,
		)
	}

	if got.SchemaVersion !=
		buildProvenanceSchemaVersion {

		t.Fatalf(
			"schema version=%q want %q",
			got.SchemaVersion,
			buildProvenanceSchemaVersion,
		)
	}

	if got.GeneratorRevision !=
		d22VerifierRevision {

		t.Fatalf(
			"generator revision=%q want %q",
			got.GeneratorRevision,
			d22VerifierRevision,
		)
	}

	if got.RuntimeRevision !=
		d22VerifierRevision {

		t.Fatalf(
			"runtime revision=%q want %q",
			got.RuntimeRevision,
			d22VerifierRevision,
		)
	}

	if got.RuntimeImageReference !=
		request.RuntimeImageReference {

		t.Fatalf(
			"runtime image reference=%q want %q",
			got.RuntimeImageReference,
			request.RuntimeImageReference,
		)
	}

	if got.RuntimeImageDigest !=
		d22VerifierDigest {

		t.Fatalf(
			"runtime image digest=%q want %q",
			got.RuntimeImageDigest,
			d22VerifierDigest,
		)
	}

	if got.RuntimeImageSource !=
		d22VerifierSource {

		t.Fatalf(
			"runtime image source=%q want %q",
			got.RuntimeImageSource,
			d22VerifierSource,
		)
	}

	if got.VerificationStatus !=
		"verified" {

		t.Fatalf(
			"verification status=%q want verified",
			got.VerificationStatus,
		)
	}
}
