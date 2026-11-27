package liveworld

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

var errA15DestroyBackend = errors.New(
	"destroy backend failure",
)

type a15DestroyBackend struct {
	calls     int
	namespace string
	result    DestroyResult
	err       error
}

func (b *a15DestroyBackend) Destroy(
	_ context.Context,
	namespace string,
) (DestroyResult, error) {
	b.calls++
	b.namespace = namespace

	return b.result, b.err
}

func TestA15DestroyCLIRequiresExactlyOneNamespace(
	t *testing.T,
) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
	}{
		{
			name: "missing",
			args: []string{"destroy"},
		},
		{
			name: "extra",
			args: []string{
				"destroy",
				"arena-one",
				"arena-two",
			},
		},
	}

	for _, tc := range tests {
		tc := tc

		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			backend := &a15DestroyBackend{}

			var stderr bytes.Buffer

			code := run(
				context.Background(),
				tc.args,
				Dependencies{
					DestroyBackend: backend,
				},
				nil,
				&stderr,
			)

			if code != 2 {
				t.Fatalf(
					"exit=%d want 2",
					code,
				)
			}

			if backend.calls != 0 {
				t.Fatalf(
					"backend calls=%d want 0",
					backend.calls,
				)
			}

			if !strings.Contains(
				stderr.String(),
				"exactly one namespace argument is required",
			) {
				t.Fatalf(
					"stderr=%q missing argument rejection",
					stderr.String(),
				)
			}
		})
	}
}

func TestA15DestroyCLIRequiresBackend(
	t *testing.T,
) {
	t.Parallel()

	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"destroy",
			"arena-target",
		},
		Dependencies{},
		nil,
		&stderr,
	)

	if code != 2 {
		t.Fatalf(
			"exit=%d want 2",
			code,
		)
	}

	if !strings.Contains(
		stderr.String(),
		"destroy backend is required",
	) {
		t.Fatalf(
			"stderr=%q missing backend rejection",
			stderr.String(),
		)
	}
}

func TestA15DestroyCLISuccess(
	t *testing.T,
) {
	t.Parallel()

	backend := &a15DestroyBackend{
		result: DestroyResult{
			DeleteRequested: true,
			VerifiedGone:    true,
		},
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"destroy",
			"arena-target",
		},
		Dependencies{
			DestroyBackend: backend,
		},
		&stdout,
		&stderr,
	)

	if code != 0 {
		t.Fatalf(
			"exit=%d stderr=%q want 0",
			code,
			stderr.String(),
		)
	}

	if backend.calls != 1 {
		t.Fatalf(
			"backend calls=%d want 1",
			backend.calls,
		)
	}

	if backend.namespace != "arena-target" {
		t.Fatalf(
			"namespace=%q want arena-target",
			backend.namespace,
		)
	}

	if !strings.Contains(
		stdout.String(),
		"destroyed and verified gone",
	) {
		t.Fatalf(
			"stdout=%q missing verified result",
			stdout.String(),
		)
	}
}

func TestA15DestroyCLIAlreadyAbsentIsSuccess(
	t *testing.T,
) {
	t.Parallel()

	backend := &a15DestroyBackend{
		result: DestroyResult{
			VerifiedGone:  true,
			AlreadyAbsent: true,
		},
	}

	var stdout bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"destroy",
			"arena-already-gone",
		},
		Dependencies{
			DestroyBackend: backend,
		},
		&stdout,
		nil,
	)

	if code != 0 {
		t.Fatalf(
			"exit=%d want 0",
			code,
		)
	}

	if !strings.Contains(
		stdout.String(),
		"already absent",
	) {
		t.Fatalf(
			"stdout=%q missing idempotent result",
			stdout.String(),
		)
	}
}

func TestA15DestroyCLIPropagatesBackendFailure(
	t *testing.T,
) {
	t.Parallel()

	backend := &a15DestroyBackend{
		err: errA15DestroyBackend,
	}

	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"destroy",
			"arena-target",
		},
		Dependencies{
			DestroyBackend: backend,
		},
		nil,
		&stderr,
	)

	if code != 1 {
		t.Fatalf(
			"exit=%d want 1",
			code,
		)
	}

	if backend.calls != 1 {
		t.Fatalf(
			"backend calls=%d want 1",
			backend.calls,
		)
	}

	if !strings.Contains(
		stderr.String(),
		errA15DestroyBackend.Error(),
	) {
		t.Fatalf(
			"stderr=%q missing backend failure",
			stderr.String(),
		)
	}
}

func TestA15DestroyCLIRejectsUnverifiedSuccess(
	t *testing.T,
) {
	t.Parallel()

	backend := &a15DestroyBackend{
		result: DestroyResult{
			DeleteRequested: true,
		},
	}

	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"destroy",
			"arena-target",
		},
		Dependencies{
			DestroyBackend: backend,
		},
		nil,
		&stderr,
	)

	if code != 1 {
		t.Fatalf(
			"exit=%d want 1",
			code,
		)
	}

	if !strings.Contains(
		stderr.String(),
		"without verified disappearance",
	) {
		t.Fatalf(
			"stderr=%q missing fail-closed result",
			stderr.String(),
		)
	}
}

func TestA15ProductionDependenciesWireDestroyBackend(
	t *testing.T,
) {
	t.Parallel()

	dependencies := productionDependencies()

	if dependencies.DestroyBackend == nil {
		t.Fatal(
			"production destroy backend is nil",
		)
	}
}
