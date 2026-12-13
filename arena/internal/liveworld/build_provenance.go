package liveworld

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
)

const buildProvenanceSchemaVersion = "arena.build.provenance.v1"

type buildProvenanceRequest struct {
	ClaimedGeneratorRevision string
	RuntimeImageReference    string
}

type verifiedBuildProvenance struct {
	SchemaVersion string `json:"schema_version"`

	// GeneratorRevision is the historical v1 field name for the
	// verified executable source revision. It is independent from
	// GenerationInput.GeneratorSHA, which identifies world generation.
	GeneratorRevision string `json:"generator_revision"`
	RuntimeRevision   string `json:"runtime_revision"`

	RuntimeImageReference string `json:"runtime_image_reference"`
	RuntimeImageDigest    string `json:"runtime_image_digest"`
	RuntimeImageSource    string `json:"runtime_image_source,omitempty"`

	VerificationStatus string `json:"verification_status"`
}

type buildProvenanceVerifier interface {
	Verify(
		ctx context.Context,
		request buildProvenanceRequest,
	) (verifiedBuildProvenance, error)
}

func validateBuildProvenanceRevision(
	value string,
) error {
	if strings.TrimSpace(value) != value ||
		len(value) != 40 ||
		value != strings.ToLower(value) {

		return fmt.Errorf(
			"build provenance revision must be exactly 40 lowercase hexadecimal characters",
		)
	}

	decoded, err := hex.DecodeString(value)
	if err != nil || len(decoded) != 20 {
		return fmt.Errorf(
			"build provenance revision must be exactly 40 lowercase hexadecimal characters",
		)
	}

	return nil
}

func immutableImageDigest(
	reference string,
) (string, error) {
	if strings.TrimSpace(reference) != reference ||
		reference == "" {

		return "", fmt.Errorf(
			"runtime image reference is required",
		)
	}

	const separator = "@sha256:"

	if strings.Count(
		reference,
		separator,
	) != 1 {
		return "", fmt.Errorf(
			"runtime image must contain exactly one immutable sha256 digest",
		)
	}

	index := strings.LastIndex(
		reference,
		separator,
	)

	if index <= 0 {
		return "", fmt.Errorf(
			"runtime image repository is required",
		)
	}

	rawDigest :=
		reference[index+len(separator):]

	if len(rawDigest) != 64 ||
		rawDigest != strings.ToLower(rawDigest) {

		return "", fmt.Errorf(
			"runtime image digest must contain 64 lowercase hexadecimal characters",
		)
	}

	decoded, err :=
		hex.DecodeString(
			rawDigest,
		)

	if err != nil ||
		len(decoded) != 32 {

		return "", fmt.Errorf(
			"runtime image digest must contain 64 lowercase hexadecimal characters",
		)
	}

	return "sha256:" + rawDigest, nil
}

func validateVerifiedBuildProvenance(
	request buildProvenanceRequest,
	provenance verifiedBuildProvenance,
) error {
	if err := validateBuildProvenanceRevision(
		request.ClaimedGeneratorRevision,
	); err != nil {
		return fmt.Errorf(
			"invalid claimed generator revision: %w",
			err,
		)
	}

	expectedDigest, err :=
		immutableImageDigest(
			request.RuntimeImageReference,
		)

	if err != nil {
		return fmt.Errorf(
			"invalid requested runtime image: %w",
			err,
		)
	}

	if provenance.SchemaVersion !=
		buildProvenanceSchemaVersion {

		return fmt.Errorf(
			"unsupported build provenance schema",
		)
	}

	if err := validateBuildProvenanceRevision(
		provenance.GeneratorRevision,
	); err != nil {
		return fmt.Errorf(
			"invalid observed executable source revision: %w",
			err,
		)
	}

	if err := validateBuildProvenanceRevision(
		provenance.RuntimeRevision,
	); err != nil {
		return fmt.Errorf(
			"invalid observed runtime revision: %w",
			err,
		)
	}

	if provenance.RuntimeRevision !=
		provenance.GeneratorRevision {

		return fmt.Errorf(
			"runtime revision does not match executable source revision",
		)
	}

	if provenance.RuntimeImageReference !=
		request.RuntimeImageReference {

		return fmt.Errorf(
			"verified runtime image reference does not match requested image",
		)
	}

	if provenance.RuntimeImageDigest !=
		expectedDigest {

		return fmt.Errorf(
			"verified runtime image digest does not match requested image",
		)
	}

	if provenance.VerificationStatus !=
		"verified" {

		return fmt.Errorf(
			"build provenance verification status is not verified",
		)
	}

	return nil
}
