package readiness

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

var errResolverFailure = errors.New(
	"service endpoint resolution failed",
)

type fakeServiceURLResolver struct {
	baseURL string
	err     error

	mu sync.Mutex

	calls      int
	namespaces []string
	entries    []string
}

func (r *fakeServiceURLResolver) Resolve(
	_ context.Context,
	namespace string,
	entryService string,
) (string, func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.calls++

	r.namespaces = append(
		r.namespaces,
		namespace,
	)

	r.entries = append(
		r.entries,
		entryService,
	)

	if r.err != nil {
		return "", nil, r.err
	}

	return r.baseURL, func() {}, nil
}

func TestGate07HTTPProberCallsExactWorkPathOnRequestedEntry(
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
				request.URL.RequestURI(),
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

	resolver := &fakeServiceURLResolver{
		baseURL: server.URL,
	}

	prober := HTTPProber{
		Client:   server.Client(),
		Resolver: resolver,
	}

	err := prober.Probe(
		context.Background(),
		"arena-episode",
		"svc-017",
	)
	if err != nil {
		t.Fatalf(
			"probe /work: %v",
			err,
		)
	}

	if resolver.calls != 1 {
		t.Fatalf(
			"resolver calls=%d want 1",
			resolver.calls,
		)
	}

	if len(resolver.namespaces) != 1 ||
		resolver.namespaces[0] != "arena-episode" {
		t.Fatalf(
			"resolver namespaces=%v want arena-episode",
			resolver.namespaces,
		)
	}

	if len(resolver.entries) != 1 ||
		resolver.entries[0] != "svc-017" {
		t.Fatalf(
			"resolver entries=%v want svc-017",
			resolver.entries,
		)
	}

	mu.Lock()
	defer mu.Unlock()

	if len(methods) != 1 ||
		methods[0] != http.MethodGet {
		t.Fatalf(
			"HTTP methods=%v want exactly GET",
			methods,
		)
	}

	if len(paths) != 1 ||
		paths[0] != "/work" {
		t.Fatalf(
			"HTTP request paths=%v want exactly /work",
			paths,
		)
	}
}

func TestGate07HTTPProberAcceptsOnlySuccessfulHTTPStatus(
	t *testing.T,
) {
	for _, status := range []int{
		http.StatusOK,
		http.StatusCreated,
		http.StatusNoContent,
	} {
		t.Run(
			fmt.Sprintf("success-%d", status),
			func(t *testing.T) {
				server := httptest.NewServer(
					http.HandlerFunc(func(
						writer http.ResponseWriter,
						_ *http.Request,
					) {
						writer.WriteHeader(status)
					}),
				)
				defer server.Close()

				prober := HTTPProber{
					Client: server.Client(),
					Resolver: &fakeServiceURLResolver{
						baseURL: server.URL,
					},
				}

				if err := prober.Probe(
					context.Background(),
					"arena-success",
					"svc-001",
				); err != nil {
					t.Fatalf(
						"2xx status %d rejected: %v",
						status,
						err,
					)
				}
			},
		)
	}

	for _, status := range []int{
		http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusBadRequest,
		http.StatusUnauthorized,
		http.StatusNotFound,
		http.StatusInternalServerError,
		http.StatusServiceUnavailable,
	} {
		t.Run(
			fmt.Sprintf("failure-%d", status),
			func(t *testing.T) {
				server := httptest.NewServer(
					http.HandlerFunc(func(
						writer http.ResponseWriter,
						_ *http.Request,
					) {
						writer.WriteHeader(status)
					}),
				)
				defer server.Close()

				prober := HTTPProber{
					Client: server.Client(),
					Resolver: &fakeServiceURLResolver{
						baseURL: server.URL,
					},
				}

				if err := prober.Probe(
					context.Background(),
					"arena-failure",
					"svc-001",
				); err == nil {
					t.Fatalf(
						"non-2xx status %d unexpectedly qualified semantic readiness",
						status,
					)
				}
			},
		)
	}
}

func TestGate07HTTPProberNeverFallsBackToReadyEndpoint(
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

	prober := HTTPProber{
		Client: server.Client(),
		Resolver: &fakeServiceURLResolver{
			baseURL: server.URL,
		},
	}

	err := prober.Probe(
		context.Background(),
		"arena-no-ready-fallback",
		"svc-001",
	)

	if err == nil {
		t.Fatal(
			"/work failure unexpectedly qualified through readiness fallback",
		)
	}

	mu.Lock()
	defer mu.Unlock()

	if len(paths) != 1 ||
		paths[0] != "/work" {
		t.Fatalf(
			"semantic probe paths=%v want only /work",
			paths,
		)
	}
}

func TestGate07HTTPProberDoesNotFollowRedirectToReady(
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
			case "/work":
				http.Redirect(
					writer,
					request,
					"/ready",
					http.StatusFound,
				)

			case "/ready":
				writer.WriteHeader(
					http.StatusOK,
				)

			default:
				writer.WriteHeader(
					http.StatusNotFound,
				)
			}
		}),
	)
	defer server.Close()

	prober := HTTPProber{
		Client: server.Client(),
		Resolver: &fakeServiceURLResolver{
			baseURL: server.URL,
		},
	}

	if err := prober.Probe(
		context.Background(),
		"arena-no-redirect",
		"svc-001",
	); err == nil {
		t.Fatal(
			"redirect from /work to /ready unexpectedly qualified semantic readiness",
		)
	}

	mu.Lock()
	defer mu.Unlock()

	if len(paths) != 1 ||
		paths[0] != "/work" {
		t.Fatalf(
			"redirect-following probe paths=%v want only /work",
			paths,
		)
	}
}

func TestGate07HTTPProberHonorsCallerContext(
	t *testing.T,
) {
	started := make(
		chan struct{},
	)

	server := httptest.NewServer(
		http.HandlerFunc(func(
			writer http.ResponseWriter,
			request *http.Request,
		) {
			close(started)

			<-request.Context().Done()

			writer.WriteHeader(
				http.StatusGatewayTimeout,
			)
		}),
	)
	defer server.Close()

	prober := HTTPProber{
		Client: server.Client(),
		Resolver: &fakeServiceURLResolver{
			baseURL: server.URL,
		},
	}

	// D9-029: the deadline must outlast the request start; 20 ms could expire
	// before the request reached the server under load ("never started").
	ctx, cancel := context.WithTimeout(
		context.Background(),
		time.Second,
	)
	defer cancel()

	errCh := make(
		chan error,
		1,
	)

	go func() {
		errCh <- prober.Probe(
			ctx,
			"arena-context",
			"svc-001",
		)
	}()

	select {
	case <-started:

	case <-time.After(
		10 * time.Second,
	):
		t.Fatal(
			"semantic HTTP request never started",
		)
	}

	err := <-errCh

	if !errors.Is(
		err,
		context.DeadlineExceeded,
	) {
		t.Fatalf(
			"probe error=%v want wrapped context.DeadlineExceeded",
			err,
		)
	}
}

func TestGate07HTTPProberResolverFailureMakesZeroHTTPRequests(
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

	prober := HTTPProber{
		Client: server.Client(),
		Resolver: &fakeServiceURLResolver{
			baseURL: server.URL,
			err:     errResolverFailure,
		},
	}

	err := prober.Probe(
		context.Background(),
		"arena-resolver-failure",
		"svc-001",
	)

	if !errors.Is(
		err,
		errResolverFailure,
	) {
		t.Fatalf(
			"probe error=%v want wrapped resolver failure",
			err,
		)
	}

	if httpCalls != 0 {
		t.Fatalf(
			"resolver failure still made HTTP calls=%d",
			httpCalls,
		)
	}
}

func TestGate07HTTPProberRejectsUnsafeResolvedBaseURLs(
	t *testing.T,
) {
	unsafe := []string{
		"",
		"svc-001:8080",
		"ftp://svc-001:8080",
		"http://user:pass@svc-001:8080",
		"http://svc-001:8080/work",
		"http://svc-001:8080/?query=true",
		"http://svc-001:8080/#fragment",
	}

	for _, resolved := range unsafe {
		t.Run(
			resolved,
			func(t *testing.T) {
				prober := HTTPProber{
					Client: http.DefaultClient,
					Resolver: &fakeServiceURLResolver{
						baseURL: resolved,
					},
				}

				err := prober.Probe(
					context.Background(),
					"arena-url-validation",
					"svc-001",
				)

				if err == nil {
					t.Fatalf(
						"unsafe resolved base URL unexpectedly accepted: %q",
						resolved,
					)
				}
			},
		)
	}
}

func TestGate07HTTPProberRejectsNilDependencies(
	t *testing.T,
) {
	validResolver := &fakeServiceURLResolver{
		baseURL: "http://127.0.0.1:8080",
	}

	tests := []HTTPProber{
		{
			Resolver: validResolver,
		},
		{
			Client: http.DefaultClient,
		},
		{},
	}

	for index, prober := range tests {
		if err := prober.Probe(
			context.Background(),
			"arena-nil",
			"svc-001",
		); err == nil {
			t.Fatalf(
				"nil dependency case %d unexpectedly accepted",
				index,
			)
		}
	}
}

func TestGate07HTTPProberErrorDoesNotLeakResolvedURLCredentialsOrQuery(
	t *testing.T,
) {
	secret := "super-secret-value"

	prober := HTTPProber{
		Client: http.DefaultClient,
		Resolver: &fakeServiceURLResolver{
			baseURL: "http://user:" +
				secret +
				"@127.0.0.1:8080?token=" +
				secret,
		},
	}

	err := prober.Probe(
		context.Background(),
		"arena-error-redaction",
		"svc-001",
	)

	if err == nil {
		t.Fatal(
			"unsafe URL unexpectedly accepted",
		)
	}

	if strings.Contains(
		err.Error(),
		secret,
	) {
		t.Fatal(
			"HTTP prober error leaked resolved URL secret material",
		)
	}
}
