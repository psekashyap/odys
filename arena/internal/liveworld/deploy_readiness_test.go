package liveworld

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/readiness"
)

var errDeployBackendFailure = errors.New(
	"deploy backend failure",
)

type fakeDeployBackend struct {
	world DeployedWorld
	err   error

	calls int
	args  [][]string
}

func (f *fakeDeployBackend) Deploy(
	_ context.Context,
	args []string,
) (DeployedWorld, error) {
	f.calls++

	copied := append(
		[]string(nil),
		args...,
	)

	f.args = append(
		f.args,
		copied,
	)

	if f.err != nil {
		return DeployedWorld{}, f.err
	}

	return f.world, nil
}

func (f *fakeDeployBackend) Prepare(
	ctx context.Context,
	args []string,
) (PreparedDeployment, error) {
	world, err := f.Deploy(
		ctx,
		args,
	)
	if err != nil {
		return PreparedDeployment{}, err
	}

	// Legacy readiness tests are not traffic-lifecycle tests. Keeping the
	// two worlds equal preserves their original single-readiness-cycle
	// assertions while the historical-world regressions exercise real phasing.
	return PreparedDeployment{
		BaselineWorld: cloneDeployedWorld(
			world,
		),
		CompleteWorld: cloneDeployedWorld(
			world,
		),
	}, nil
}

func (f *fakeDeployBackend) ActivateTraffic(
	_ context.Context,
	_ PreparedDeployment,
) error {
	return nil
}

type fakeDeployKubernetesChecker struct {
	status readiness.KubernetesStatus
	err    error

	calls int
}

func (f *fakeDeployKubernetesChecker) CheckWorld(
	_ context.Context,
	_ DeployedWorld,
) (readiness.KubernetesStatus, error) {
	f.calls++

	if f.err != nil {
		return readiness.KubernetesStatus{}, f.err
	}

	return f.status, nil
}

type fakeDeployResolver struct {
	baseURL string
	err     error

	mu sync.Mutex

	calls      int
	namespaces []string
	entries    []string
}

func (f *fakeDeployResolver) Resolve(
	_ context.Context,
	namespace string,
	entryService string,
) (string, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++

	f.namespaces = append(
		f.namespaces,
		namespace,
	)

	f.entries = append(
		f.entries,
		entryService,
	)

	if f.err != nil {
		return "", nil, f.err
	}

	return f.baseURL, func() {}, nil
}

func gate07DeployDependencies(
	server *httptest.Server,
) Dependencies {
	return Dependencies{
		DeployBackend: &fakeDeployBackend{
			world: DeployedWorld{
				Namespace:     "arena-command",
				EntryServices: []string{"svc-001"},
				ExpectedWorkloads: []string{
					"svc-001",
					"redis",
					"postgres",
					"otel-collector",
				},
			},
		},
		KubernetesChecker: &fakeDeployKubernetesChecker{
			status: readiness.KubernetesStatus{
				// The production checker always verifies Service routes.
				RoutesVerified:    true,
				ExpectedWorkloads: 4,
				ReadyWorkloads:    4,
				FailedWorkloads:   0,
			},
		},
		ServiceURLResolver: &fakeDeployResolver{
			baseURL: server.URL,
		},
		HTTPClient: server.Client(),
		ReadinessOptions: readiness.Options{
			Timeout:      5 * time.Second,
			PollInterval: time.Millisecond,
			ProbeTimeout: 500 * time.Millisecond,
		},
	}
}

func TestGate07ArenaCTLDeployUsesConcreteWorkSemanticProbe(
	t *testing.T,
) {
	var (
		mu      sync.Mutex
		methods []string
		paths   []string
	)

	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			request *http.Request,
		) {
			mu.Lock()

			methods = append(
				methods,
				request.Method,
			)

			paths = append(
				paths,
				request.URL.Path,
			)

			mu.Unlock()

			writer.WriteHeader(
				http.StatusOK,
			)

			_, _ = writer.Write(
				[]byte("ok"),
			)
		}),
	)
	defer server.Close()

	deps := gate07DeployDependencies(
		server,
	)

	var stdout bytes.Buffer
	var stderr bytes.Buffer

	code := run(
		context.Background(),
		[]string{
			"deploy",
			"--test-sentinel",
		},
		deps,
		&stdout,
		&stderr,
	)

	if code != 0 {
		t.Fatalf(
			"arena-ctl deploy exit=%d stderr=%q",
			code,
			stderr.String(),
		)
	}

	backend, ok := deps.DeployBackend.(*fakeDeployBackend)
	if !ok {
		t.Fatal(
			"unexpected deploy backend type",
		)
	}

	if backend.calls != 1 {
		t.Fatalf(
			"deploy backend calls=%d want 1",
			backend.calls,
		)
	}

	if len(backend.args) != 1 ||
		len(backend.args[0]) != 1 ||
		backend.args[0][0] != "--test-sentinel" {
		t.Fatalf(
			"deploy backend args=%v want sentinel forwarded exactly",
			backend.args,
		)
	}

	mu.Lock()
	defer mu.Unlock()

	if len(methods) != 1 ||
		methods[0] != http.MethodGet {
		t.Fatalf(
			"semantic methods=%v want GET",
			methods,
		)
	}

	if len(paths) != 1 ||
		paths[0] != "/work" {
		t.Fatalf(
			"semantic paths=%v want exactly /work",
			paths,
		)
	}

	if !strings.Contains(
		stdout.String(),
		"arena-command",
	) {
		t.Fatalf(
			"successful deploy output=%q does not identify namespace",
			stdout.String(),
		)
	}
}

func TestGate07ArenaCTLDeployCannotQualifyThroughReadyFallback(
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

			switch request.URL.Path {
			case "/ready":
				writer.WriteHeader(
					http.StatusOK,
				)

			case "/work":
				writer.WriteHeader(
					http.StatusServiceUnavailable,
				)

			default:
				writer.WriteHeader(
					http.StatusNotFound,
				)
			}
		}),
	)
	defer server.Close()

	deps := gate07DeployDependencies(
		server,
	)

	// /work always fails, so the budget only has to let a loaded 4-CPU runner reach the first probe (15 ms / 5 ms did not).
	deps.ReadinessOptions = readiness.Options{
		Timeout:      2 * time.Second,
		PollInterval: time.Millisecond,
		ProbeTimeout: 500 * time.Millisecond,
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
		t.Fatalf(
			"deploy unexpectedly succeeded with /work failing; stdout=%q stderr=%q",
			stdout.String(),
			stderr.String(),
		)
	}

	mu.Lock()
	defer mu.Unlock()

	if len(paths) == 0 {
		t.Fatal(
			"deploy never exercised semantic /work probe",
		)
	}

	for _, path := range paths {
		if path != "/work" {
			t.Fatalf(
				"deploy semantic path=%q want only /work",
				path,
			)
		}
	}
}

func TestGate07ArenaCTLDeployBackendFailureCannotReachReadiness(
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

	deps := gate07DeployDependencies(
		server,
	)

	deps.DeployBackend = &fakeDeployBackend{
		err: errDeployBackendFailure,
	}

	kube := deps.KubernetesChecker.(*fakeDeployKubernetesChecker)
	resolver := deps.ServiceURLResolver.(*fakeDeployResolver)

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
			"deploy backend failure unexpectedly returned success",
		)
	}

	if kube.calls != 0 {
		t.Fatalf(
			"failed deployment reached Kubernetes readiness calls=%d want 0",
			kube.calls,
		)
	}

	resolver.mu.Lock()
	defer resolver.mu.Unlock()

	if resolver.calls != 0 {
		t.Fatalf(
			"failed deployment reached semantic resolver calls=%d want 0",
			resolver.calls,
		)
	}
}

func TestGate07ArenaCTLDeployPartialWorldCannotReachSemanticProbe(
	t *testing.T,
) {
	httpCalls := 0

	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			_ *http.Request,
		) {
			httpCalls++

			writer.WriteHeader(
				http.StatusOK,
			)
		}),
	)
	defer server.Close()

	deps := gate07DeployDependencies(
		server,
	)

	deps.KubernetesChecker = &fakeDeployKubernetesChecker{
		status: readiness.KubernetesStatus{
			// The production checker always verifies Service routes.
			RoutesVerified:    true,
			ExpectedWorkloads: 4,
			ReadyWorkloads:    3,
			FailedWorkloads:   0,
		},
	}

	deps.ReadinessOptions = readiness.Options{
		Timeout:      15 * time.Millisecond,
		PollInterval: time.Millisecond,
		ProbeTimeout: 5 * time.Millisecond,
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
			"partial Kubernetes world unexpectedly qualified deploy readiness",
		)
	}

	if httpCalls != 0 {
		t.Fatalf(
			"partial Kubernetes world reached semantic HTTP calls=%d want 0",
			httpCalls,
		)
	}
}

func TestGate07ArenaCTLDeployUsesReturnedNamespaceAndEntryIdentity(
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

	deps := gate07DeployDependencies(
		server,
	)

	deps.DeployBackend = &fakeDeployBackend{
		world: DeployedWorld{
			Namespace:     "arena-identity",
			EntryServices: []string{"svc-042"},
			ExpectedWorkloads: []string{
				"svc-042",
				"redis",
				"postgres",
				"otel-collector",
			},
		},
	}

	resolver := deps.ServiceURLResolver.(*fakeDeployResolver)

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

	if len(resolver.namespaces) != 1 ||
		resolver.namespaces[0] != "arena-identity" {
		t.Fatalf(
			"semantic resolver namespaces=%v want arena-identity",
			resolver.namespaces,
		)
	}

	if len(resolver.entries) != 1 ||
		resolver.entries[0] != "svc-042" {
		t.Fatalf(
			"semantic resolver entries=%v want svc-042",
			resolver.entries,
		)
	}
}

func TestGate07ArenaCTLCommandSurfaceIsExactlyFrozenSet(
	t *testing.T,
) {
	got := commandNames()

	want := []string{
		"generate",
		"validate",
		"deploy",
		"destroy",
	}

	if len(got) != len(want) {
		t.Fatalf(
			"command surface=%v want exactly %v",
			got,
			want,
		)
	}

	for index := range want {
		if got[index] != want[index] {
			t.Fatalf(
				"command surface=%v want exactly %v",
				got,
				want,
			)
		}
	}
}
