package liveworld

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/psekashyap/odys/arena/internal/safefs"
)

type fileWorldArtifactRecorder struct {
	root string
}

func (r fileWorldArtifactRecorder) Record(
	ctx context.Context,
	artifact controlPlaneWorldArtifact,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"artifact recorder context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"artifact recording canceled: %w",
			err,
		)
	}

	root := r.root

	if root == "" {
		return fmt.Errorf(
			"world artifact root is required",
		)
	}

	if strings.TrimSpace(root) != root {
		return fmt.Errorf(
			"world artifact root must not contain surrounding whitespace",
		)
	}

	if !filepath.IsAbs(root) {
		return fmt.Errorf(
			"world artifact root must be absolute",
		)
	}

	if err := validateMaterializedArtifactSHA256(
		artifact.MaterializedBundleSHA256,
	); err != nil {
		return err
	}

	if artifact.ExecutionBundleSHA256 != "" {
		if err := validateMaterializedArtifactSHA256(
			artifact.ExecutionBundleSHA256,
		); err != nil {
			return fmt.Errorf(
				"invalid execution bundle SHA-256: %w",
				err,
			)
		}
	}

	artifactClusterIdentity :=
		kubernetesClusterIdentity{
			KubectlContext:    artifact.KubectlContext,
			KubernetesCluster: artifact.KubernetesCluster,
			KubeSystemUID:     artifact.KubeSystemUID,
		}

	if err :=
		validateOptionalKubernetesClusterIdentity(
			artifactClusterIdentity,
		); err != nil {
		return fmt.Errorf(
			"invalid Kubernetes cluster identity: %w",
			err,
		)
	}

	if len(artifact.MinIOCredentialRequirements) > 0 {
		if artifact.MinIOCredentialContractSHA256 == "" {
			return fmt.Errorf(
				"MinIO credential contract SHA-256 is required",
			)
		}

		actualContractSHA, err :=
			minIOCredentialContractSHA256(
				artifact.MinIOCredentialRequirements,
			)
		if err != nil {
			return fmt.Errorf(
				"validate MinIO credential contract: %w",
				err,
			)
		}

		if actualContractSHA !=
			artifact.MinIOCredentialContractSHA256 {
			return fmt.Errorf(
				"MinIO credential contract SHA-256 mismatch",
			)
		}
	} else if artifact.MinIOCredentialContractSHA256 != "" {
		return fmt.Errorf(
			"MinIO credential contract SHA-256 present without requirements",
		)
	}

	raw, err := json.Marshal(artifact)
	if err != nil {
		return fmt.Errorf(
			"marshal private world artifact: %w",
			err,
		)
	}

	worlds, err := ensurePrivateWorldsDirectory(
		root,
	)
	if err != nil {
		return err
	}
	defer func() {
		_ = worlds.Close()
	}()

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"artifact recording canceled before durable write: %w",
			err,
		)
	}

	name :=
		"materialized-" +
			artifact.MaterializedBundleSHA256 +
			".json"

	err = safefs.AtomicCreate(
		worlds,
		name,
		raw,
		0o600,
		-1,
		-1,
	)
	if err == nil {
		return nil
	}

	if errors.Is(
		err,
		safefs.ErrDestinationExists,
	) {
		return requireIdenticalExistingArtifact(
			worlds,
			name,
			raw,
		)
	}

	return fmt.Errorf(
		"atomically publish private world artifact: %w",
		err,
	)
}

func validateMaterializedArtifactSHA256(
	value string,
) error {
	if len(value) != 64 {
		return fmt.Errorf(
			"materialized bundle sha256 must contain 64 lowercase hexadecimal characters",
		)
	}

	if value != strings.ToLower(value) {
		return fmt.Errorf(
			"materialized bundle sha256 must be lowercase hexadecimal",
		)
	}

	decoded, err := hex.DecodeString(value)
	if err != nil ||
		len(decoded) != 32 {
		return fmt.Errorf(
			"materialized bundle sha256 must contain 64 lowercase hexadecimal characters",
		)
	}

	return nil
}

func ensurePrivateWorldsDirectory(
	root string,
) (*os.File, error) {
	worlds := filepath.Join(
		root,
		"worlds",
	)

	directory, err := safefs.EnsureDirectory(
		worlds,
		0o700,
		-1,
		-1,
		false,
	)
	if err != nil {
		return nil, fmt.Errorf(
			"prepare private worlds directory securely: %w",
			err,
		)
	}

	return directory, nil
}

func requireIdenticalExistingArtifact(
	directory *os.File,
	name string,
	want []byte,
) error {
	got, mode, err := safefs.ReadRegularFile(
		directory,
		name,
	)
	if err != nil {
		return fmt.Errorf(
			"read existing private world artifact securely: %w",
			err,
		)
	}

	if mode.Perm() != 0o600 {
		return fmt.Errorf(
			"existing private world artifact has unsafe mode %#o",
			mode.Perm(),
		)
	}

	if !bytes.Equal(
		got,
		want,
	) {
		return fmt.Errorf(
			"private world artifact identity collision",
		)
	}

	return nil
}
