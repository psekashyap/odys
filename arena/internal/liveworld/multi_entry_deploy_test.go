package liveworld

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

func TestGate07ArenaCTLDeploySemanticallyQualifiesEveryWorldEntry(
	t *testing.T,
) {
	var (
		mu    sync.Mutex
		paths []string
	)

	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			request *http.Request,
		) {
			mu.Lock()

			paths = append(
				paths,
				request.URL.Path,
			)

			mu.Unlock()

			writer.WriteHeader(
				http.StatusOK,
			)
		}),
	)
	defer server.Close()

	resolver := &fakeDeployResolver{
		baseURL: server.URL,
	}

	deps := Dependencies{
		DeployBackend: &fakeDeployBackend{
			world: DeployedWorld{
				Namespace: "arena-multi-command",

				EntryServices: []string{
					"svc-011",
					"svc-037",
				},

				ExpectedWorkloads: []string{
					"svc-011",
					"svc-037",
					"redis",
					"postgres",
					"otel-collector",
					"arena-traffic",
				},
			},
		},

		KubernetesChecker: &fakeDeployKubernetesChecker{
			status: readiness.KubernetesStatus{
				// The production checker always verifies Service routes (D6-PCR-03).
				RoutesVerified:    true,
				ExpectedWorkloads: 6,
				ReadyWorkloads:    6,
			},
		},

		ServiceURLResolver: resolver,

		HTTPClient: server.Client(),

		ReadinessOptions: readiness.Options{
			Timeout:      5 * time.Second,
			PollInterval: time.Millisecond,
			ProbeTimeout: 500 * time.Millisecond,
		},
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"deploy",
		},
		deps,
		&stdout,
		&stderr,
	)

	if code != 0 {
		t.Fatalf(
			"deploy exit=%d stderr=%q",
			code,
			stderr.String(),
		)
	}

	resolver.mu.Lock()
	defer resolver.mu.Unlock()

	wantEntries := []string{
		"svc-011",
		"svc-037",
	}

	if !reflect.DeepEqual(
		resolver.entries,
		wantEntries,
	) {
		t.Fatalf(
			"semantic resolver entries=%v want every component entry %v",
			resolver.entries,
			wantEntries,
		)
	}

	if len(paths) != len(
		wantEntries,
	) {
		t.Fatalf(
			"HTTP semantic request count=%d want %d",
			len(paths),
			len(wantEntries),
		)
	}

	for _, path := range paths {
		if path != "/work" {
			t.Fatalf(
				"semantic path=%q want /work",
				path,
			)
		}
	}
}

func TestGate07ArenaCTLRejectsEntryAbsentFromExpectedWorld(
	t *testing.T,
) {
	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			writer.WriteHeader(
				http.StatusOK,
			)
		}),
	)
	defer server.Close()

	checker := &fakeDeployKubernetesChecker{
		status: readiness.KubernetesStatus{
			// The production checker always verifies Service routes (D6-PCR-03).
			RoutesVerified:    true,
			ExpectedWorkloads: 2,
			ReadyWorkloads:    2,
		},
	}

	deps := Dependencies{
		DeployBackend: &fakeDeployBackend{
			world: DeployedWorld{
				Namespace: "arena-bad-entry",

				EntryServices: []string{
					"svc-001",
					"svc-099",
				},

				ExpectedWorkloads: []string{
					"svc-001",
					"redis",
				},
			},
		},

		KubernetesChecker: checker,

		ServiceURLResolver: &fakeDeployResolver{
			baseURL: server.URL,
		},

		HTTPClient: server.Client(),

		ReadinessOptions: readiness.Options{
			Timeout:      20 * time.Millisecond,
			PollInterval: time.Millisecond,
			ProbeTimeout: 5 * time.Millisecond,
		},
	}

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"deploy",
		},
		deps,
		&stdout,
		&stderr,
	)

	if code == 0 {
		t.Fatal(
			"entry outside expected world unexpectedly accepted",
		)
	}

	if checker.calls != 0 {
		t.Fatalf(
			"invalid multi-entry world reached checker calls=%d want 0",
			checker.calls,
		)
	}
}
