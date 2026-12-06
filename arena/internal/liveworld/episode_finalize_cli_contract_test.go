package liveworld

import (
	"bytes"
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

type d4Found019EpisodeFinalizeBackend struct {
	calls int
	args  []string

	artifact episodeTelemetryArtifact
	err      error
}

func (b *d4Found019EpisodeFinalizeBackend) Finalize(
	_ context.Context,
	args []string,
) (episodeTelemetryArtifact, error) {
	b.calls++

	b.args = append(
		[]string(nil),
		args...,
	)

	return b.artifact, b.err
}

type d4Found019DestroyBackend struct {
	calls int
}

func (b *d4Found019DestroyBackend) Destroy(
	_ context.Context,
	_ string,
) (DestroyResult, error) {
	b.calls++

	return DestroyResult{
		VerifiedGone:  true,
		AlreadyAbsent: true,
	}, nil
}

func TestD4Found019EpisodeFinalizeCLIForwardsExactArgs(
	t *testing.T,
) {
	args := []string{
		"--episode-id",
		"episode-001",
		"--namespace",
		"arena-episode-001",
	}

	backend :=
		&d4Found019EpisodeFinalizeBackend{
			artifact: episodeTelemetryArtifact{
				CaptureStatus: "telemetry_complete",
				Identity: episodeTelemetryIdentity{
					EpisodeID: "episode-001",
				},
			},
		}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	rc := runEpisodeFinalize(
		context.Background(),
		args,
		Dependencies{
			EpisodeFinalizeBackend: backend,
		},
		&stdout,
		&stderr,
	)

	if rc != 0 {
		t.Fatalf(
			"return code=%d want 0 stderr=%q",
			rc,
			stderr.String(),
		)
	}

	if backend.calls != 1 {
		t.Fatalf(
			"backend calls=%d want 1",
			backend.calls,
		)
	}

	if !reflect.DeepEqual(
		backend.args,
		args,
	) {
		t.Fatalf(
			"backend args=%v want %v",
			backend.args,
			args,
		)
	}

	if !strings.Contains(
		stdout.String(),
		"telemetry_complete",
	) {
		t.Fatalf(
			"stdout=%q missing telemetry_complete",
			stdout.String(),
		)
	}

	if !strings.Contains(
		stdout.String(),
		"episode-001",
	) {
		t.Fatalf(
			"stdout=%q missing episode identity",
			stdout.String(),
		)
	}

	if stderr.Len() != 0 {
		t.Fatalf(
			"unexpected stderr=%q",
			stderr.String(),
		)
	}
}

func TestD4Found019EpisodeFinalizeCLIMissingBackendIsConfigurationError(
	t *testing.T,
) {
	var stdout bytes.Buffer
	var stderr bytes.Buffer

	rc := runEpisodeFinalize(
		context.Background(),
		nil,
		Dependencies{},
		&stdout,
		&stderr,
	)

	if rc != 2 {
		t.Fatalf(
			"return code=%d want 2",
			rc,
		)
	}

	if !strings.Contains(
		stderr.String(),
		"configuration error",
	) {
		t.Fatalf(
			"stderr=%q missing configuration error",
			stderr.String(),
		)
	}

	if stdout.Len() != 0 {
		t.Fatalf(
			"unexpected stdout=%q",
			stdout.String(),
		)
	}
}

func TestD4Found019EpisodeFinalizeCLIIncompleteIsBoundedAndSecretSafe(
	t *testing.T,
) {
	const secret = "D4FOUND019-CLI-BACKEND-SECRET-MUST-NOT-LEAK"

	backend :=
		&d4Found019EpisodeFinalizeBackend{
			artifact: episodeTelemetryArtifact{
				CaptureStatus: "telemetry_incomplete",
				Identity: episodeTelemetryIdentity{
					EpisodeID: "episode-001",
				},
			},

			err: errors.Join(
				ErrTelemetryIncomplete,
				errors.New(secret),
			),
		}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	rc := runEpisodeFinalize(
		context.Background(),
		[]string{
			"--episode-id",
			"episode-001",
		},
		Dependencies{
			EpisodeFinalizeBackend: backend,
		},
		&stdout,
		&stderr,
	)

	if rc != 1 {
		t.Fatalf(
			"return code=%d want 1",
			rc,
		)
	}

	combined :=
		stdout.String() +
			stderr.String()

	if strings.Contains(
		combined,
		secret,
	) {
		t.Fatal(
			"raw backend error leaked through CLI boundary",
		)
	}

	if !strings.Contains(
		combined,
		"telemetry_incomplete",
	) {
		t.Fatalf(
			"output=%q missing telemetry_incomplete",
			combined,
		)
	}
}

func TestD4Found019EpisodeFinalizeRequestParsesImmutableIdentityAndWindow(
	t *testing.T,
) {
	args := []string{
		"--episode-id",
		"episode-001",

		"--world-bundle-sha256",
		strings.Repeat("a", 64),

		"--materialized-bundle-sha256",
		strings.Repeat("b", 64),

		"--execution-bundle-sha256",
		strings.Repeat("c", 64),

		"--namespace",
		"arena-episode-001",

		"--kubectl-context",
		"kind-arena-test",

		"--kubernetes-cluster",
		"arena-test",

		"--kube-system-uid",
		"11111111-1111-1111-1111-111111111111",

		"--start",
		"2026-09-17T12:00:00Z",

		"--end",
		"2026-09-17T12:05:00Z",

		"--step",
		"15s",
	}

	request, err :=
		parseEpisodeFinalizeRequest(
			args,
		)

	if err != nil {
		t.Fatalf(
			"parseEpisodeFinalizeRequest: %v",
			err,
		)
	}

	if request.Identity !=
		d4Found019Identity() {

		t.Fatalf(
			"identity=%+v want %+v",
			request.Identity,
			d4Found019Identity(),
		)
	}

	wantStart :=
		time.Date(
			2026,
			9,
			17,
			12,
			0,
			0,
			0,
			time.UTC,
		)

	wantEnd :=
		time.Date(
			2026,
			9,
			17,
			12,
			5,
			0,
			0,
			time.UTC,
		)

	if !request.Start.Equal(
		wantStart,
	) {
		t.Fatalf(
			"start=%s want %s",
			request.Start,
			wantStart,
		)
	}

	if !request.End.Equal(
		wantEnd,
	) {
		t.Fatalf(
			"end=%s want %s",
			request.End,
			wantEnd,
		)
	}

	if request.Step !=
		15*time.Second {

		t.Fatalf(
			"step=%s want 15s",
			request.Step,
		)
	}

	if request.Query == "" {
		t.Fatal(
			"bounded production telemetry query is empty",
		)
	}

	for _, required := range []string{
		`namespace="arena-episode-001"`,
		"http_requests_total",
		"queue_depth",
		"datastore_ops_total",
		"up",
	} {
		if !strings.Contains(
			request.Query,
			required,
		) {
			t.Fatalf(
				"query=%q missing %q",
				request.Query,
				required,
			)
		}
	}

	if strings.Contains(
		request.Query,
		"episode_id",
	) ||
		strings.Contains(
			request.Query,
			"fault_id",
		) {
		t.Fatalf(
			"query introduces forbidden truth label: %q",
			request.Query,
		)
	}
}

func TestD4Found019EpisodeFinalizeRouterIsExplicitlyWired(
	t *testing.T,
) {
	// The router moved verbatim from cmd/arena-ctl/main.go to cli.go when
	// package main was extracted into liveworld; the pin is unchanged.
	raw, err :=
		os.ReadFile(
			"cli.go",
		)
	if err != nil {
		t.Fatalf(
			"read cli.go: %v",
			err,
		)
	}

	source := string(raw)

	if !strings.Contains(
		source,
		`case "episode-finalize":`,
	) {
		t.Fatal(
			"main router lacks explicit episode-finalize case",
		)
	}

	if !strings.Contains(
		source,
		"runEpisodeFinalize(",
	) {
		t.Fatal(
			"main router does not call runEpisodeFinalize",
		)
	}
}

func TestD4Found019DestroyRemainsIndependentOfEpisodeFinalization(
	t *testing.T,
) {
	destroyBackend :=
		&d4Found019DestroyBackend{}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	rc := runDestroy(
		context.Background(),
		[]string{
			"arena-cleanup-test",
		},
		Dependencies{
			DestroyBackend: destroyBackend,
		},
		&stdout,
		&stderr,
	)

	if rc != 0 {
		t.Fatalf(
			"destroy rc=%d stderr=%q",
			rc,
			stderr.String(),
		)
	}

	if destroyBackend.calls != 1 {
		t.Fatalf(
			"destroy backend calls=%d want 1",
			destroyBackend.calls,
		)
	}

	if stderr.Len() != 0 {
		t.Fatalf(
			"unexpected destroy stderr=%q",
			stderr.String(),
		)
	}
}
