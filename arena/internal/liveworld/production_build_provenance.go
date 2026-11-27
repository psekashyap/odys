package liveworld

import (
	"context"
	"fmt"
	"strings"
)

const arenaRuntimeSourceRepository = "https://github.com/psekashyap/odys"

type executableBuildIdentity struct {
	Revision string
	Modified bool
}

type executableBuildIdentitySource interface {
	Read(
		ctx context.Context,
	) (executableBuildIdentity, error)
}

type inspectedRuntimeImage struct {
	RequestedReference string

	ImageID     string
	RepoDigests []string

	OCIRevision string
	OCISource   string
}

type runtimeImageInspector interface {
	Inspect(
		ctx context.Context,
		reference string,
	) (inspectedRuntimeImage, error)
}

type productionBuildProvenanceVerifier struct {
	buildIdentitySource executableBuildIdentitySource
	imageInspector      runtimeImageInspector
}

func (v productionBuildProvenanceVerifier) Verify(
	ctx context.Context,
	request buildProvenanceRequest,
) (verifiedBuildProvenance, error) {
	if ctx == nil {
		return verifiedBuildProvenance{}, fmt.Errorf(
			"build provenance context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return verifiedBuildProvenance{}, fmt.Errorf(
			"build provenance verification canceled",
		)
	}

	if v.buildIdentitySource == nil {
		return verifiedBuildProvenance{}, fmt.Errorf(
			"executable build identity source is required",
		)
	}

	if v.imageInspector == nil {
		return verifiedBuildProvenance{}, fmt.Errorf(
			"runtime image inspector is required",
		)
	}

	if err := validateBuildProvenanceRevision(
		request.ClaimedGeneratorRevision,
	); err != nil {
		return verifiedBuildProvenance{}, fmt.Errorf(
			"invalid claimed generator revision: %w",
			err,
		)
	}

	requestedDigest, err :=
		immutableImageDigest(
			request.RuntimeImageReference,
		)
	if err != nil {
		return verifiedBuildProvenance{}, fmt.Errorf(
			"invalid requested runtime image: %w",
			err,
		)
	}

	identity, err :=
		v.buildIdentitySource.Read(ctx)
	if err != nil {
		// Build-reader diagnostics are deliberately collapsed.
		return verifiedBuildProvenance{}, fmt.Errorf(
			"read executable build identity failed",
		)
	}

	if identity.Modified {
		return verifiedBuildProvenance{}, fmt.Errorf(
			"executable build identity is modified",
		)
	}

	if err := validateBuildProvenanceRevision(
		identity.Revision,
	); err != nil {
		return verifiedBuildProvenance{}, fmt.Errorf(
			"executable build revision is unavailable or invalid",
		)
	}

	image, err :=
		v.imageInspector.Inspect(
			ctx,
			request.RuntimeImageReference,
		)
	if err != nil {
		// Image-inspector diagnostics are deliberately collapsed.
		return verifiedBuildProvenance{}, fmt.Errorf(
			"inspect runtime image failed",
		)
	}

	if image.RequestedReference !=
		request.RuntimeImageReference {

		return verifiedBuildProvenance{}, fmt.Errorf(
			"inspected runtime image reference does not match request",
		)
	}

	if image.ImageID != requestedDigest {
		return verifiedBuildProvenance{}, fmt.Errorf(
			"runtime image ID does not match requested immutable digest",
		)
	}

	repoDigestMatched := false

	for _, repoDigest := range image.RepoDigests {

		if strings.HasSuffix(
			repoDigest,
			"@"+requestedDigest,
		) {
			repoDigestMatched = true
			break
		}
	}

	if !repoDigestMatched {
		return verifiedBuildProvenance{}, fmt.Errorf(
			"requested immutable digest is absent from runtime RepoDigests",
		)
	}

	if err := validateBuildProvenanceRevision(
		image.OCIRevision,
	); err != nil {
		return verifiedBuildProvenance{}, fmt.Errorf(
			"runtime OCI revision is unavailable or invalid",
		)
	}

	if image.OCIRevision != identity.Revision {
		return verifiedBuildProvenance{}, fmt.Errorf(
			"runtime OCI revision does not match executable build revision",
		)
	}

	if image.OCISource !=
		arenaRuntimeSourceRepository {

		return verifiedBuildProvenance{}, fmt.Errorf(
			"runtime OCI source does not match Arena source repository",
		)
	}

	result := verifiedBuildProvenance{
		SchemaVersion: buildProvenanceSchemaVersion,

		GeneratorRevision: identity.Revision,

		RuntimeRevision: image.OCIRevision,

		RuntimeImageReference: request.RuntimeImageReference,

		RuntimeImageDigest: requestedDigest,

		RuntimeImageSource: image.OCISource,

		VerificationStatus: "verified",
	}

	if err := validateVerifiedBuildProvenance(
		request,
		result,
	); err != nil {
		return verifiedBuildProvenance{}, fmt.Errorf(
			"verified production provenance is internally inconsistent: %w",
			err,
		)
	}

	return result, nil
}
