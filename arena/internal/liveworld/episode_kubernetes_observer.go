package liveworld

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// EpisodeKubernetesObject is one raw Kubernetes object read during an
// episode, with the instant it was read. It is exactly what
// brainview.RawKubernetesObject carries; liveworld does not import
// brainview, so the Brain-visible projection stays the caller's job and this
// package can never become a second projection path.
type EpisodeKubernetesObject struct {
	ObservedAt time.Time
	JSON       []byte
}

// episodeKubernetesObserver reads the arena-owned Kubernetes objects of one
// episode namespace.
type episodeKubernetesObserver interface {
	Observe(
		ctx context.Context,
		namespace string,
	) ([]EpisodeKubernetesObject, error)
}

// kubectlEpisodeKubernetesObserver reads Pods, Deployments and Events
// through the shared kubectl runner. It adds no Kubernetes client: it is the
// same runner, the same explicit context and the same arena-owned selector
// the readiness checker and log collector already use.
//
// It returns the objects verbatim. Nothing here decides what the Brain may
// see: the raw plane is never archived and never reaches a BrainView except
// through brainview.Build's allowlist projection.
type kubectlEpisodeKubernetesObserver struct {
	runner kubectlRunner

	contextName string
}

// episodeObservedKinds are the object kinds the Kubernetes plane projects.
// Events are read without the owned selector because Kubernetes does not
// label them; the projection keys them to arena-owned objects itself.
var episodeObservedKinds = []struct {
	resource string
	selector bool
}{
	{resource: "pods", selector: true},
	{resource: "deployments", selector: true},
	{resource: "events", selector: false},
}

type episodeKubernetesListProjection struct {
	Items []json.RawMessage `json:"items"`
}

func (o kubectlEpisodeKubernetesObserver) Observe(
	ctx context.Context,
	namespace string,
) ([]EpisodeKubernetesObject, error) {
	if ctx == nil {
		return nil, fmt.Errorf(
			"episode Kubernetes observation context is required",
		)
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf(
			"episode Kubernetes observation canceled",
		)
	}

	if o.runner == nil {
		return nil, fmt.Errorf(
			"episode Kubernetes kubectl runner is required",
		)
	}

	if o.contextName == "" ||
		strings.TrimSpace(o.contextName) != o.contextName {

		return nil, fmt.Errorf(
			"episode Kubernetes kubectl context is invalid",
		)
	}

	if namespace == "" ||
		strings.TrimSpace(namespace) != namespace {

		return nil, fmt.Errorf(
			"episode Kubernetes namespace is invalid",
		)
	}

	objects := make(
		[]EpisodeKubernetesObject,
		0,
	)

	for _, kind := range episodeObservedKinds {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf(
				"episode Kubernetes observation canceled",
			)
		}

		args := []string{
			"get",
			kind.resource,
			"-n",
			namespace,
			"-o",
			"json",
		}

		if kind.selector {
			args = append(
				args,
				"-l",
				episodeOwnedPodSelector,
			)
		}

		result, err := o.runner.Run(
			ctx,
			args...,
		)
		if err != nil {
			// Do not propagate kubectl/backend details.
			return nil, fmt.Errorf(
				"observe episode Kubernetes %s",
				kind.resource,
			)
		}

		observedAt := time.Now().UTC()

		var list episodeKubernetesListProjection

		if err := json.Unmarshal(
			result.Stdout,
			&list,
		); err != nil {
			return nil, fmt.Errorf(
				"decode episode Kubernetes %s list",
				kind.resource,
			)
		}

		for _, item := range list.Items {
			objects = append(
				objects,
				EpisodeKubernetesObject{
					ObservedAt: observedAt,
					JSON: append(
						[]byte(nil),
						item...,
					),
				},
			)
		}
	}

	return objects, nil
}
