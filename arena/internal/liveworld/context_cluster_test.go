package liveworld

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

type d4Found008Runner struct {
	outputs [][]byte
	errs    []error
	calls   [][]string
	index   int
}

func (r *d4Found008Runner) Run(
	_ context.Context,
	args ...string,
) (kubectlResult, error) {
	r.calls = append(
		r.calls,
		append(
			[]string(nil),
			args...,
		),
	)

	index := r.index
	r.index++

	var stdout []byte
	if index < len(r.outputs) {
		stdout = r.outputs[index]
	}

	var err error
	if index < len(r.errs) {
		err = r.errs[index]
	}

	return kubectlResult{
		Stdout: append(
			[]byte(nil),
			stdout...,
		),
	}, err
}

type d4Found008IdentityObserver struct {
	identity kubernetesClusterIdentity
	err      error
	calls    int
}

func (o *d4Found008IdentityObserver) Observe(
	_ context.Context,
) (kubernetesClusterIdentity, error) {
	o.calls++

	if o.err != nil {
		return kubernetesClusterIdentity{},
			o.err
	}

	return o.identity, nil
}

func TestD4Found008PortForwardArgsAreExplicitlyBound(
	t *testing.T,
) {
	got, err :=
		buildKubectlPortForwardArgs(
			"kind-arena-hetero-b11",
			"arena-test",
			"svc-001",
			8080,
		)
	if err != nil {
		t.Fatalf(
			"build port-forward args: %v",
			err,
		)
	}

	want := []string{
		"--context",
		"kind-arena-hetero-b11",
		"port-forward",
		"--namespace",
		"arena-test",
		"--address",
		"127.0.0.1",
		"service/svc-001",
		":8080",
	}

	if !reflect.DeepEqual(
		got,
		want,
	) {
		t.Fatalf(
			"args=%v want=%v",
			got,
			want,
		)
	}
}

func TestD4Found008PortForwardRejectsAmbientContext(
	t *testing.T,
) {
	for _, value := range []string{
		"",
		"   ",
		" ctx ",
	} {
		if _, err :=
			buildKubectlPortForwardArgs(
				value,
				"arena-test",
				"svc-001",
				8080,
			); err == nil {
			t.Fatalf(
				"context %q accepted",
				value,
			)
		}
	}
}

func TestD4Found008ClusterObserverCapturesTarget(
	t *testing.T,
) {
	runner := &d4Found008Runner{
		outputs: [][]byte{
			[]byte(
				"kind-arena-hetero-b11\n",
			),
			[]byte(
				"5e5e0003-0000-4000-8000-5e5e00000003\n",
			),
		},
	}

	observer :=
		kubectlClusterIdentityObserver{
			runner:      runner,
			contextName: "kind-arena-hetero-b11",
		}

	got, err := observer.Observe(
		context.Background(),
	)
	if err != nil {
		t.Fatalf(
			"Observe: %v",
			err,
		)
	}

	want := kubernetesClusterIdentity{
		KubectlContext:    "kind-arena-hetero-b11",
		KubernetesCluster: "kind-arena-hetero-b11",
		KubeSystemUID:     "5e5e0003-0000-4000-8000-5e5e00000003",
	}

	if got != want {
		t.Fatalf(
			"identity=%+v want=%+v",
			got,
			want,
		)
	}

	if len(runner.calls) != 2 {
		t.Fatalf(
			"calls=%d want=2",
			len(runner.calls),
		)
	}

	for _, call := range runner.calls {
		if strings.Contains(
			strings.Join(
				call,
				" ",
			),
			"current-context",
		) {
			t.Fatal(
				"ambient current-context used",
			)
		}
	}
}

func TestD4Found008ClusterBindingRejectsChangedUID(
	t *testing.T,
) {
	expected := kubernetesClusterIdentity{
		KubectlContext:    "ctx",
		KubernetesCluster: "cluster",
		KubeSystemUID:     "uid-before",
	}

	observer :=
		&d4Found008IdentityObserver{
			identity: kubernetesClusterIdentity{
				KubectlContext:    "ctx",
				KubernetesCluster: "cluster",
				KubeSystemUID:     "uid-after",
			},
		}

	err := verifyKubernetesClusterBinding(
		context.Background(),
		observer,
		expected,
	)

	if err == nil {
		t.Fatal(
			"changed cluster UID accepted",
		)
	}

	if observer.calls != 1 {
		t.Fatalf(
			"observer calls=%d want=1",
			observer.calls,
		)
	}
}

func TestD4Found008ClusterBindingAcceptsStableTarget(
	t *testing.T,
) {
	expected := kubernetesClusterIdentity{
		KubectlContext:    "ctx",
		KubernetesCluster: "cluster",
		KubeSystemUID:     "uid-stable",
	}

	observer :=
		&d4Found008IdentityObserver{
			identity: expected,
		}

	if err :=
		verifyKubernetesClusterBinding(
			context.Background(),
			observer,
			expected,
		); err != nil {
		t.Fatalf(
			"stable target rejected: %v",
			err,
		)
	}
}

func TestD4Found008PreparedClonePreservesClusterBinding(
	t *testing.T,
) {
	identity := kubernetesClusterIdentity{
		KubectlContext:    "ctx",
		KubernetesCluster: "cluster",
		KubeSystemUID:     "uid",
	}

	clone := clonePreparedDeployment(
		PreparedDeployment{
			clusterIdentity: identity,
		},
	)

	if clone.clusterIdentity != identity {
		t.Fatalf(
			"clone identity=%+v want=%+v",
			clone.clusterIdentity,
			identity,
		)
	}
}

func TestD4Found008PreparedBindingRejectsPartialClusterIdentity(
	t *testing.T,
) {
	baseline := []byte(
		"baseline",
	)

	prepared := PreparedDeployment{
		baselineManifestBytes: baseline,
		executionBundleSHA256: executionBundleSHA256(
			baseline,
			nil,
		),
		clusterIdentity: kubernetesClusterIdentity{
			KubectlContext: "ctx",
		},
	}

	if err :=
		validatePreparedExecutionBinding(
			prepared,
		); err == nil {
		t.Fatal(
			"partial cluster identity accepted",
		)
	}
}
