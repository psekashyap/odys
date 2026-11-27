package liveworld

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/psekashyap/odys/arena/internal/destroy"
)

type kubectlNamespaceClient struct {
	runner kubectlRunner
}

type namespaceDestroyProjection struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`

	Spec struct {
		Finalizers []string `json:"finalizers"`
	} `json:"spec"`
}

func (c kubectlNamespaceClient) GetNamespace(
	ctx context.Context,
	name string,
) (destroy.Namespace, error) {
	if ctx == nil {
		return destroy.Namespace{}, fmt.Errorf(
			"Kubernetes namespace context is required",
		)
	}

	if c.runner == nil {
		return destroy.Namespace{}, fmt.Errorf(
			"kubectl runner is required for namespace lookup",
		)
	}

	result, err := c.runner.Run(
		ctx,
		"get",
		"namespace",
		name,
		"--ignore-not-found=true",
		"--output",
		"json",
	)
	if err != nil {
		return destroy.Namespace{}, fmt.Errorf(
			"query Kubernetes namespace %s: %w",
			name,
			err,
		)
	}

	raw := bytes.TrimSpace(
		result.Stdout,
	)

	if len(raw) == 0 {
		return destroy.Namespace{}, destroy.ErrNotFound
	}

	var projection namespaceDestroyProjection

	decoder := json.NewDecoder(
		bytes.NewReader(raw),
	)

	if err := decoder.Decode(
		&projection,
	); err != nil {
		return destroy.Namespace{}, fmt.Errorf(
			"decode Kubernetes namespace projection for %s: %w",
			name,
			err,
		)
	}

	var trailing any

	if err := decoder.Decode(
		&trailing,
	); err != io.EOF {
		if err == nil {
			return destroy.Namespace{}, fmt.Errorf(
				"Kubernetes namespace projection for %s contains trailing JSON",
				name,
			)
		}

		return destroy.Namespace{}, fmt.Errorf(
			"decode trailing Kubernetes namespace projection for %s: %w",
			name,
			err,
		)
	}

	var labels map[string]string

	if value, exists := projection.Metadata.Labels[destroy.OwnershipLabel]; exists {
		labels = map[string]string{
			destroy.OwnershipLabel: value,
		}
	}

	return destroy.Namespace{
		Name:   projection.Metadata.Name,
		Labels: labels,
		Finalizers: append(
			[]string(nil),
			projection.Spec.Finalizers...,
		),
	}, nil
}

func (c kubectlNamespaceClient) DeleteNamespace(
	ctx context.Context,
	name string,
) error {
	if ctx == nil {
		return fmt.Errorf(
			"Kubernetes namespace context is required",
		)
	}

	if c.runner == nil {
		return fmt.Errorf(
			"kubectl runner is required for namespace deletion",
		)
	}

	_, err := c.runner.Run(
		ctx,
		"delete",
		"namespace",
		name,
		"--ignore-not-found=true",
		"--wait=false",
	)
	if err != nil {
		return fmt.Errorf(
			"delete Kubernetes namespace %s: %w",
			name,
			err,
		)
	}

	return nil
}
