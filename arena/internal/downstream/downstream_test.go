package downstream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
)

func baseSyncCall() config.CallConfig {
	return config.CallConfig{
		Target:    "svc-021",
		Path:      "/work",
		Kind:      "sync",
		TimeoutMs: 250,
		Retries: config.RetryConfig{
			Count:     0,
			BackoffMs: 10,
		},
		Required: true,
	}
}

func testClient(serverURL string) *Client {
	return New(
		config.NewSampler(1234),
		StaticResolver{
			"svc-021": serverURL,
			"svc-022": serverURL,
		},
	)
}

func TestCallSuccess(t *testing.T) {
	var requests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := testClient(server.URL)
	result := client.Call(context.Background(), "c0", baseSyncCall(), nil)

	if result.Outcome != OutcomeOK {
		t.Fatalf("outcome=%q reason=%q", result.Outcome, result.Reason)
	}
	if result.Attempts != 1 {
		t.Fatalf("attempts=%d, want 1", result.Attempts)
	}
	if requests.Load() != 1 {
		t.Fatalf("requests=%d, want 1", requests.Load())
	}
}

func TestCallTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()

	client := testClient(server.URL)
	call := baseSyncCall()
	call.TimeoutMs = 20

	result := client.Call(context.Background(), "c0", call, nil)

	if result.Outcome != OutcomeTimeout {
		t.Fatalf("outcome=%q reason=%q", result.Outcome, result.Reason)
	}
	if result.Reason != ReasonTimeout {
		t.Fatalf("reason=%q, want timeout", result.Reason)
	}
}

func TestRetryCountHonoured(t *testing.T) {
	var requests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "fail", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	client := testClient(server.URL)
	client.Sleep = func(context.Context, time.Duration) error {
		return nil
	}

	call := baseSyncCall()
	call.Retries.Count = 3

	result := client.Call(context.Background(), "c0", call, nil)

	if result.Attempts != 4 {
		t.Fatalf("attempts=%d, want 4", result.Attempts)
	}
	if requests.Load() != 4 {
		t.Fatalf("requests=%d, want 4", requests.Load())
	}
	if result.Outcome != OutcomeError || result.Reason != ReasonHTTP5xx {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestBackoffIncludesBoundedJitter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "fail", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	client := testClient(server.URL)

	var mu sync.Mutex
	var sleeps []time.Duration

	client.Sleep = func(_ context.Context, d time.Duration) error {
		mu.Lock()
		sleeps = append(sleeps, d)
		mu.Unlock()
		return nil
	}

	call := baseSyncCall()
	call.Retries.Count = 4
	call.Retries.BackoffMs = 40

	result := client.Call(context.Background(), "c0", call, nil)
	if result.Attempts != 5 {
		t.Fatalf("attempts=%d, want 5", result.Attempts)
	}

	mu.Lock()
	defer mu.Unlock()

	if len(sleeps) != 4 {
		t.Fatalf("sleep count=%d, want 4", len(sleeps))
	}

	const (
		backoff = 40 * time.Millisecond
		jitter  = 10 * time.Millisecond
	)

	sawPositiveJitter := false

	for _, d := range sleeps {
		if d < backoff || d >= backoff+jitter {
			t.Fatalf(
				"sleep %v outside bounded jitter range [%v,%v)",
				d,
				backoff,
				backoff+jitter,
			)
		}
		if d > backoff {
			sawPositiveJitter = true
		}
	}

	if !sawPositiveJitter {
		t.Fatal("deterministic retry sequence did not exercise positive jitter")
	}
}

func TestOptionalFailureDoesNotBecomeRequiredFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "fail", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	client := testClient(server.URL)
	client.Sleep = func(context.Context, time.Duration) error {
		return nil
	}

	call := baseSyncCall()
	call.Required = false

	batch := client.Execute(context.Background(), []PlannedCall{
		{
			Slot:   "c0",
			Config: call,
		},
	})

	if batch.RequiredFailed() {
		t.Fatal("optional downstream failure marked batch as required failure")
	}
	if batch.Results[0].Outcome != OutcomeError {
		t.Fatalf("expected optional call itself to fail: %+v", batch.Results[0])
	}
}

func TestRequiredFailureIsReported(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "fail", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	client := testClient(server.URL)

	batch := client.Execute(context.Background(), []PlannedCall{
		{
			Slot:   "c0",
			Config: baseSyncCall(),
		},
	})

	if !batch.RequiredFailed() {
		t.Fatal("required downstream failure was not reported")
	}
}

func TestParallelCallsActuallyOverlap(t *testing.T) {
	var current atomic.Int32
	var maximum atomic.Int32

	release := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := current.Add(1)
		defer current.Add(-1)

		for {
			old := maximum.Load()
			if now <= old || maximum.CompareAndSwap(old, now) {
				break
			}
		}

		select {
		case <-release:
		case <-r.Context().Done():
			return
		}

		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := testClient(server.URL)
	client.ParallelLimit = 2

	first := baseSyncCall()
	first.Parallel = true

	second := baseSyncCall()
	second.Target = "svc-022"
	second.Parallel = true

	done := make(chan BatchResult, 1)

	go func() {
		done <- client.Execute(context.Background(), []PlannedCall{
			{Slot: "c0", Config: first},
			{Slot: "c1", Config: second},
		})
	}()

	deadline := time.Now().Add(time.Second)
	for maximum.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	if maximum.Load() < 2 {
		close(release)
		<-done
		t.Fatalf("parallel calls never overlapped; max concurrency=%d", maximum.Load())
	}

	close(release)
	result := <-done

	if len(result.Results) != 2 {
		t.Fatalf("results=%d, want 2", len(result.Results))
	}
	for i, callResult := range result.Results {
		if callResult.Outcome != OutcomeOK {
			t.Fatalf("result[%d]=%+v", i, callResult)
		}
	}
}

func TestSequentialCallsDoNotOverlap(t *testing.T) {
	var current atomic.Int32
	var maximum atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := current.Add(1)
		defer current.Add(-1)

		for {
			old := maximum.Load()
			if now <= old || maximum.CompareAndSwap(old, now) {
				break
			}
		}

		time.Sleep(10 * time.Millisecond)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := testClient(server.URL)

	first := baseSyncCall()
	second := baseSyncCall()
	second.Target = "svc-022"

	result := client.Execute(context.Background(), []PlannedCall{
		{Slot: "c0", Config: first},
		{Slot: "c1", Config: second},
	})

	if result.RequiredFailed() {
		t.Fatal("sequential success unexpectedly failed")
	}
	if maximum.Load() != 1 {
		t.Fatalf("sequential calls overlapped; max concurrency=%d", maximum.Load())
	}
}
