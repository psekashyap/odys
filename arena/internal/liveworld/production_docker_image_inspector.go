package liveworld

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
)

const dockerImageInspectMaxBytes int64 = 256 * 1024

type dockerImageInspectRunner interface {
	Inspect(
		ctx context.Context,
		reference string,
		maxBytes int64,
	) ([]byte, error)
}

type dockerRuntimeImageInspector struct {
	runner dockerImageInspectRunner
}

type dockerImageInspectDocument struct {
	ID          string   `json:"Id"`
	RepoDigests []string `json:"RepoDigests"`

	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
}

func (i dockerRuntimeImageInspector) Inspect(
	ctx context.Context,
	reference string,
) (inspectedRuntimeImage, error) {
	if ctx == nil {
		return inspectedRuntimeImage{}, fmt.Errorf(
			"docker image inspect context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return inspectedRuntimeImage{}, fmt.Errorf(
			"docker image inspection canceled",
		)
	}

	if i.runner == nil {
		return inspectedRuntimeImage{}, fmt.Errorf(
			"docker image inspect runner is required",
		)
	}

	raw, err := i.runner.Inspect(
		ctx,
		reference,
		dockerImageInspectMaxBytes,
	)
	if err != nil {
		// Runner diagnostics are deliberately collapsed.
		return inspectedRuntimeImage{}, fmt.Errorf(
			"docker image inspection failed",
		)
	}

	if int64(len(raw)) > dockerImageInspectMaxBytes {
		return inspectedRuntimeImage{}, fmt.Errorf(
			"docker image inspection output exceeds bound",
		)
	}

	decoder := json.NewDecoder(
		bytes.NewReader(raw),
	)

	var documents []dockerImageInspectDocument

	if err := decoder.Decode(&documents); err != nil {
		return inspectedRuntimeImage{}, fmt.Errorf(
			"docker image inspection returned invalid JSON",
		)
	}

	var trailing any

	err = decoder.Decode(&trailing)

	if err != io.EOF {
		return inspectedRuntimeImage{}, fmt.Errorf(
			"docker image inspection returned multiple JSON documents",
		)
	}

	if len(documents) != 1 {
		return inspectedRuntimeImage{}, fmt.Errorf(
			"docker image inspection must return exactly one image",
		)
	}

	document := documents[0]

	repoDigests := append(
		[]string(nil),
		document.RepoDigests...,
	)

	var (
		ociRevision string
		ociSource   string
	)

	if document.Config.Labels != nil {
		ociRevision =
			document.Config.Labels["org.opencontainers.image.revision"]

		ociSource =
			document.Config.Labels["org.opencontainers.image.source"]
	}

	return inspectedRuntimeImage{
		RequestedReference: reference,
		ImageID:            document.ID,
		RepoDigests:        repoDigests,
		OCIRevision:        ociRevision,
		OCISource:          ociSource,
	}, nil
}
