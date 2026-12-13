package liveworld

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

const (
	minIOAccessKeySecretKey = "access-key"
	minIOSecretKeySecretKey = "secret-key"
)

var minIOCredentialObjectNamePattern = regexp.MustCompile(
	`^[a-z0-9](?:[-a-z0-9]*[a-z0-9])?$`,
)

type minIOCredentialRequirement struct {
	Namespace    string
	SecretName   string
	RequiredKeys []string
}

type minIOCredentialProvisioner interface {
	Provision(
		ctx context.Context,
		namespaceManifest []byte,
		requirements []minIOCredentialRequirement,
	) error
}

type kubectlMinIOCredentialProvisioner struct {
	reader  kubectlRunner
	creator kubectlStdinRunner
	applier manifestApplier
	random  io.Reader
}

func cloneMinIOCredentialRequirements(
	source []minIOCredentialRequirement,
) []minIOCredentialRequirement {
	if len(source) == 0 {
		return nil
	}

	cloned := make(
		[]minIOCredentialRequirement,
		len(source),
	)

	for index, requirement := range source {
		cloned[index] = minIOCredentialRequirement{
			Namespace:  requirement.Namespace,
			SecretName: requirement.SecretName,
			RequiredKeys: append(
				[]string(nil),
				requirement.RequiredKeys...,
			),
		}
	}

	return cloned
}

func minIOCredentialContractSHA256(
	requirements []minIOCredentialRequirement,
) (string, error) {
	canonical := cloneMinIOCredentialRequirements(
		requirements,
	)

	for _, requirement := range canonical {
		if err := validateMinIOCredentialRequirement(
			requirement,
		); err != nil {
			return "", err
		}
	}

	sort.Slice(
		canonical,
		func(i, j int) bool {
			return canonical[i].SecretName <
				canonical[j].SecretName
		},
	)

	raw, err := json.Marshal(
		canonical,
	)
	if err != nil {
		return "", fmt.Errorf(
			"marshal MinIO credential contract: %w",
			err,
		)
	}

	sum := sha256.Sum256(raw)

	return hex.EncodeToString(
		sum[:],
	), nil
}

func minIOCredentialRequirements(
	world worldgen.WorldSpec,
	namespace string,
) []minIOCredentialRequirement {
	requirements := make(
		[]minIOCredentialRequirement,
		0,
	)

	for _, datastore := range world.Datastores {
		if datastore.Kind != "minio" {
			continue
		}

		requirements = append(
			requirements,
			minIOCredentialRequirement{
				Namespace: namespace,
				SecretName: datastore.Name +
					"-credentials",
				RequiredKeys: []string{
					minIOAccessKeySecretKey,
					minIOSecretKeySecretKey,
				},
			},
		)
	}

	sort.Slice(
		requirements,
		func(i, j int) bool {
			return requirements[i].SecretName <
				requirements[j].SecretName
		},
	)

	return requirements
}

func (p kubectlMinIOCredentialProvisioner) Provision(
	ctx context.Context,
	namespaceManifest []byte,
	requirements []minIOCredentialRequirement,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"MinIO credential provision context is required",
		)
	}

	if len(requirements) == 0 {
		return nil
	}

	if p.reader == nil {
		return fmt.Errorf(
			"MinIO credential kubectl reader is required",
		)
	}

	if p.creator == nil {
		return fmt.Errorf(
			"MinIO credential kubectl creator is required",
		)
	}

	if p.applier == nil {
		return fmt.Errorf(
			"MinIO namespace applier is required",
		)
	}

	random := p.random
	if random == nil {
		random = rand.Reader
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf(
			"MinIO credential provisioning canceled before namespace preparation: %w",
			err,
		)
	}

	// Namespace is required before a namespaced Secret can exist.
	// The normal baseline later reapplies the exact same bound
	// namespace manifest; no alternate namespace identity is created.
	if err := p.applier.Apply(
		ctx,
		namespaceManifest,
	); err != nil {
		return fmt.Errorf(
			"prepare MinIO credential namespace failed",
		)
	}

	for _, requirement := range requirements {
		if err := validateMinIOCredentialRequirement(
			requirement,
		); err != nil {
			return err
		}

		exists, err := p.secretExists(
			ctx,
			requirement,
		)
		if err != nil {
			return err
		}

		if exists {
			if err := p.validateExistingSecret(
				ctx,
				requirement,
			); err != nil {
				return err
			}

			continue
		}

		accessKey, err := randomCredentialText(
			random,
			10,
		)
		if err != nil {
			return fmt.Errorf(
				"generate MinIO access credential failed",
			)
		}

		secretKey, err := randomCredentialText(
			random,
			24,
		)
		if err != nil {
			return fmt.Errorf(
				"generate MinIO secret credential failed",
			)
		}

		manifest := renderMinIOCredentialSecret(
			requirement,
			accessKey,
			secretKey,
		)

		_, createErr := p.creator.RunWithStdin(
			ctx,
			manifest,
			"-n",
			requirement.Namespace,
			"create",
			"-f",
			"-",
		)

		if createErr == nil {
			continue
		}

		// A concurrent creator may have won after our absence check.
		// Re-read the resulting object without exposing diagnostics.
		exists, err = p.secretExists(
			ctx,
			requirement,
		)
		if err != nil {
			return err
		}

		if !exists {
			return fmt.Errorf(
				"create MinIO credential Secret failed",
			)
		}

		if err := p.validateExistingSecret(
			ctx,
			requirement,
		); err != nil {
			return err
		}
	}

	return nil
}

func validateMinIOCredentialRequirement(
	requirement minIOCredentialRequirement,
) error {
	if !validMinIOCredentialObjectName(
		requirement.Namespace,
	) {
		return fmt.Errorf(
			"MinIO credential namespace is invalid",
		)
	}

	if !validMinIOCredentialObjectName(
		requirement.SecretName,
	) {
		return fmt.Errorf(
			"MinIO credential Secret name is invalid",
		)
	}

	want := []string{
		minIOAccessKeySecretKey,
		minIOSecretKeySecretKey,
	}

	if len(requirement.RequiredKeys) != len(want) {
		return fmt.Errorf(
			"MinIO credential key contract is invalid",
		)
	}

	for index := range want {
		if requirement.RequiredKeys[index] != want[index] {
			return fmt.Errorf(
				"MinIO credential key contract is invalid",
			)
		}
	}

	return nil
}

func validMinIOCredentialObjectName(
	value string,
) bool {
	return value != "" &&
		len(value) <= 63 &&
		strings.TrimSpace(value) == value &&
		minIOCredentialObjectNamePattern.MatchString(value)
}

func (p kubectlMinIOCredentialProvisioner) secretExists(
	ctx context.Context,
	requirement minIOCredentialRequirement,
) (bool, error) {
	result, err := p.reader.Run(
		ctx,
		"-n",
		requirement.Namespace,
		"get",
		"secret",
		requirement.SecretName,
		"--ignore-not-found",
		"-o",
		"name",
	)
	if err != nil {
		return false, fmt.Errorf(
			"query MinIO credential Secret failed",
		)
	}

	return strings.TrimSpace(
		string(result.Stdout),
	) != "", nil
}

func (p kubectlMinIOCredentialProvisioner) validateExistingSecret(
	ctx context.Context,
	requirement minIOCredentialRequirement,
) error {
	result, err := p.reader.Run(
		ctx,
		"-n",
		requirement.Namespace,
		"get",
		"secret",
		requirement.SecretName,
		"-o",
		`go-template={{range $key, $value := .data}}{{$key}}={{len $value}}{{"\n"}}{{end}}`,
	)
	if err != nil {
		return fmt.Errorf(
			"inspect MinIO credential Secret failed",
		)
	}

	lengths := make(
		map[string]int,
	)

	for _, line := range strings.Split(
		string(result.Stdout),
		"\n",
	) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		key, rawLength, found :=
			strings.Cut(line, "=")
		if !found {
			return fmt.Errorf(
				"existing MinIO credential Secret has invalid key metadata",
			)
		}

		length, err := strconv.Atoi(
			rawLength,
		)
		if err != nil || length <= 0 {
			return fmt.Errorf(
				"existing MinIO credential Secret has empty or invalid required data",
			)
		}

		lengths[key] = length
	}

	for _, required := range requirement.RequiredKeys {
		if lengths[required] <= 0 {
			return fmt.Errorf(
				"existing MinIO credential Secret is missing required keys",
			)
		}
	}

	return nil
}

func randomCredentialText(
	reader io.Reader,
	randomByteCount int,
) (string, error) {
	raw := make(
		[]byte,
		randomByteCount,
	)

	if _, err := io.ReadFull(
		reader,
		raw,
	); err != nil {
		return "", err
	}

	// Hex encoding guarantees printable ASCII suitable for
	// process environment variables while retaining cryptographic
	// entropy from crypto/rand.
	return hex.EncodeToString(raw), nil
}

func renderMinIOCredentialSecret(
	requirement minIOCredentialRequirement,
	accessKey string,
	secretKey string,
) []byte {
	accessEncoded :=
		base64.StdEncoding.EncodeToString(
			[]byte(accessKey),
		)

	secretEncoded :=
		base64.StdEncoding.EncodeToString(
			[]byte(secretKey),
		)

	return []byte(
		"apiVersion: v1\n" +
			"kind: Secret\n" +
			"metadata:\n" +
			"  name: " +
			requirement.SecretName +
			"\n" +
			"  namespace: " +
			requirement.Namespace +
			"\n" +
			"  labels:\n" +
			"    arena.aiops/owned: \"true\"\n" +
			"    app.kubernetes.io/managed-by: arena-ctl\n" +
			"type: Opaque\n" +
			"data:\n" +
			"  access-key: " +
			accessEncoded +
			"\n" +
			"  secret-key: " +
			secretEncoded +
			"\n",
	)
}
