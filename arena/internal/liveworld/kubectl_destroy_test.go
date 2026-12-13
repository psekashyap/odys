package liveworld

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/destroy"
)

type a15KubectlDestroyRunner struct {
	calls   [][]string
	results []kubectlResult
	errs    []error
}

func (r *a15KubectlDestroyRunner) Run(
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

	index := len(r.calls) - 1

	var result kubectlResult
	var err error

	if index < len(r.results) {
		result = r.results[index]
	}

	if index < len(r.errs) {
		err = r.errs[index]
	}

	return result, err
}

func TestA15KubectlNamespaceGetProjectsOnlyDestroyFields(
	t *testing.T,
) {
	t.Parallel()

	runner := &a15KubectlDestroyRunner{
		results: []kubectlResult{
			{
				Stdout: []byte(`{
					"metadata": {
						"name": "arena-target",
						"labels": {
							"arena.aiops/owned": "true",
							"secret.example/value": "must-not-project"
						}
					},
					"spec": {
						"finalizers": [
							"kubernetes"
						]
					}
				}`),
			},
		},
	}

	client := kubectlNamespaceClient{
		runner: runner,
	}

	namespace, err := client.GetNamespace(
		context.Background(),
		"arena-target",
	)
	if err != nil {
		t.Fatalf(
			"GetNamespace: %v",
			err,
		)
	}

	if namespace.Name != "arena-target" {
		t.Fatalf(
			"name=%q want arena-target",
			namespace.Name,
		)
	}

	expectedLabels := map[string]string{
		destroy.OwnershipLabel: destroy.OwnershipValue,
	}

	if !reflect.DeepEqual(
		namespace.Labels,
		expectedLabels,
	) {
		t.Fatalf(
			"labels=%v want %v",
			namespace.Labels,
			expectedLabels,
		)
	}

	if !reflect.DeepEqual(
		namespace.Finalizers,
		[]string{"kubernetes"},
	) {
		t.Fatalf(
			"finalizers=%v",
			namespace.Finalizers,
		)
	}

	expectedCall := []string{
		"get",
		"namespace",
		"arena-target",
		"--ignore-not-found=true",
		"--output",
		"json",
	}

	if !reflect.DeepEqual(
		runner.calls[0],
		expectedCall,
	) {
		t.Fatalf(
			"kubectl args=%v want %v",
			runner.calls[0],
			expectedCall,
		)
	}
}

func TestA15KubectlNamespaceGetMapsEmptyOutputToNotFound(
	t *testing.T,
) {
	t.Parallel()

	runner := &a15KubectlDestroyRunner{
		results: []kubectlResult{
			{
				Stdout: nil,
			},
		},
	}

	client := kubectlNamespaceClient{
		runner: runner,
	}

	_, err := client.GetNamespace(
		context.Background(),
		"arena-absent",
	)

	if !errors.Is(
		err,
		destroy.ErrNotFound,
	) {
		t.Fatalf(
			"error=%v want destroy.ErrNotFound",
			err,
		)
	}
}

func TestA15KubectlNamespaceDeleteIsSingleBoundedCommand(
	t *testing.T,
) {
	t.Parallel()

	runner := &a15KubectlDestroyRunner{}

	client := kubectlNamespaceClient{
		runner: runner,
	}

	err := client.DeleteNamespace(
		context.Background(),
		"arena-target",
	)
	if err != nil {
		t.Fatalf(
			"DeleteNamespace: %v",
			err,
		)
	}

	if len(runner.calls) != 1 {
		t.Fatalf(
			"calls=%d want 1",
			len(runner.calls),
		)
	}

	expected := []string{
		"delete",
		"namespace",
		"arena-target",
		"--ignore-not-found=true",
		"--wait=false",
	}

	if !reflect.DeepEqual(
		runner.calls[0],
		expected,
	) {
		t.Fatalf(
			"kubectl args=%v want %v",
			runner.calls[0],
			expected,
		)
	}
}

func TestA15KubectlNamespaceErrorsDoNotLeakStderr(
	t *testing.T,
) {
	t.Parallel()

	const secret = "private-namespace-metadata"

	runner := &a15KubectlDestroyRunner{
		results: []kubectlResult{
			{
				Stderr: []byte(secret),
			},
		},
		errs: []error{
			errors.New("exit status 1"),
		},
	}

	client := kubectlNamespaceClient{
		runner: runner,
	}

	_, err := client.GetNamespace(
		context.Background(),
		"arena-target",
	)
	if err == nil {
		t.Fatal(
			"expected Kubernetes lookup failure",
		)
	}

	if strings.Contains(
		err.Error(),
		secret,
	) {
		t.Fatalf(
			"error leaked kubectl stderr: %v",
			err,
		)
	}
}
