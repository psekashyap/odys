package liveworld

import (
	"context"
	"fmt"
	"strings"
)

type kubernetesClusterIdentity struct {
	KubectlContext    string
	KubernetesCluster string
	KubeSystemUID     string
}

func (i kubernetesClusterIdentity) isZero() bool {
	return i.KubectlContext == "" &&
		i.KubernetesCluster == "" &&
		i.KubeSystemUID == ""
}

func validateKubernetesClusterIdentity(
	identity kubernetesClusterIdentity,
) error {
	fields := []struct {
		name  string
		value string
	}{
		{
			name:  "kubectl context",
			value: identity.KubectlContext,
		},
		{
			name:  "Kubernetes cluster",
			value: identity.KubernetesCluster,
		},
		{
			name:  "kube-system UID",
			value: identity.KubeSystemUID,
		},
	}

	for _, field := range fields {
		if field.value == "" {
			return fmt.Errorf(
				"%s is required",
				field.name,
			)
		}

		if strings.TrimSpace(
			field.value,
		) != field.value {
			return fmt.Errorf(
				"%s must not contain surrounding whitespace",
				field.name,
			)
		}
	}

	return nil
}

func validateOptionalKubernetesClusterIdentity(
	identity kubernetesClusterIdentity,
) error {
	if identity.isZero() {
		return nil
	}

	return validateKubernetesClusterIdentity(
		identity,
	)
}

func sameKubernetesClusterIdentity(
	left kubernetesClusterIdentity,
	right kubernetesClusterIdentity,
) bool {
	return left == right
}

type clusterIdentityObserver interface {
	Observe(
		context.Context,
	) (kubernetesClusterIdentity, error)
}

type kubectlClusterIdentityObserver struct {
	runner      kubectlRunner
	contextName string
}

func (o kubectlClusterIdentityObserver) Observe(
	ctx context.Context,
) (kubernetesClusterIdentity, error) {
	if ctx == nil {
		return kubernetesClusterIdentity{},
			fmt.Errorf(
				"cluster identity context is required",
			)
	}

	if o.runner == nil {
		return kubernetesClusterIdentity{},
			fmt.Errorf(
				"kubectl runner is required for cluster identity",
			)
	}

	if o.contextName == "" ||
		strings.TrimSpace(
			o.contextName,
		) != o.contextName {
		return kubernetesClusterIdentity{},
			fmt.Errorf(
				"explicit kubectl context is required for cluster identity",
			)
	}

	clusterResult, err := o.runner.Run(
		ctx,
		"config",
		"view",
		"--minify",
		"--output",
		"jsonpath={.contexts[0].context.cluster}",
	)
	if err != nil {
		return kubernetesClusterIdentity{},
			fmt.Errorf(
				"observe kubeconfig cluster identity: %w",
				err,
			)
	}

	clusterName := strings.TrimSpace(
		string(
			clusterResult.Stdout,
		),
	)

	if clusterName == "" {
		return kubernetesClusterIdentity{},
			fmt.Errorf(
				"kubeconfig cluster identity is empty",
			)
	}

	uidResult, err := o.runner.Run(
		ctx,
		"get",
		"namespace",
		"kube-system",
		"--output",
		"jsonpath={.metadata.uid}",
	)
	if err != nil {
		return kubernetesClusterIdentity{},
			fmt.Errorf(
				"observe live Kubernetes cluster identity: %w",
				err,
			)
	}

	identity := kubernetesClusterIdentity{
		KubectlContext:    o.contextName,
		KubernetesCluster: clusterName,
		KubeSystemUID: strings.TrimSpace(
			string(
				uidResult.Stdout,
			),
		),
	}

	if err :=
		validateKubernetesClusterIdentity(
			identity,
		); err != nil {
		return kubernetesClusterIdentity{},
			fmt.Errorf(
				"validate Kubernetes cluster identity: %w",
				err,
			)
	}

	return identity, nil
}

func observeRequiredKubernetesClusterIdentity(
	ctx context.Context,
	observer clusterIdentityObserver,
	required bool,
) (kubernetesClusterIdentity, error) {
	if observer == nil {
		if required {
			return kubernetesClusterIdentity{},
				fmt.Errorf(
					"cluster identity observer is required",
				)
		}

		return kubernetesClusterIdentity{},
			nil
	}

	identity, err := observer.Observe(
		ctx,
	)
	if err != nil {
		return kubernetesClusterIdentity{},
			err
	}

	if err :=
		validateKubernetesClusterIdentity(
			identity,
		); err != nil {
		return kubernetesClusterIdentity{},
			err
	}

	return identity, nil
}

func verifyKubernetesClusterBinding(
	ctx context.Context,
	observer clusterIdentityObserver,
	expected kubernetesClusterIdentity,
) error {
	if observer == nil {
		return fmt.Errorf(
			"cluster identity observer is required",
		)
	}

	if err :=
		validateKubernetesClusterIdentity(
			expected,
		); err != nil {
		return fmt.Errorf(
			"expected Kubernetes cluster identity: %w",
			err,
		)
	}

	observed, err := observer.Observe(
		ctx,
	)
	if err != nil {
		return fmt.Errorf(
			"observe Kubernetes cluster identity: %w",
			err,
		)
	}

	if !sameKubernetesClusterIdentity(
		expected,
		observed,
	) {
		return fmt.Errorf(
			"Kubernetes cluster identity changed since prepare",
		)
	}

	return nil
}

func buildKubectlPortForwardArgs(
	contextName string,
	namespace string,
	service string,
	remotePort int,
) ([]string, error) {
	if contextName == "" ||
		strings.TrimSpace(
			contextName,
		) != contextName {
		return nil, fmt.Errorf(
			"explicit kubectl context is required for port-forward",
		)
	}

	return []string{
		"--context",
		contextName,
		"port-forward",
		"--namespace",
		namespace,
		"--address",
		"127.0.0.1",
		"service/" + service,
		fmt.Sprintf(
			":%d",
			remotePort,
		),
	}, nil
}
