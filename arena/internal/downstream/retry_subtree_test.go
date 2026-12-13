package downstream

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/retrybudget"
)

type mapResolver map[string]string

func (m mapResolver) Resolve(target string) (string, error) {
	u, ok := m[target]
	if !ok {
		return "", fmt.Errorf("unknown %s", target)
	}
	return u, nil
}

type attemptSpy struct {
	mu                       sync.Mutex
	first, retry, suppressed int
}

func (s *attemptSpy) Attempt(_ string, retry bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if retry {
		s.retry++
	} else {
		s.first++
	}
}

func (s *attemptSpy) RetrySuppressed(string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.suppressed++
}

// chain builds hop-1 .. hop-depth, each calling the next with one retry
// (the generated worlds' retries.count=1), and a leaf that always fails: a
// correlated dependency failure, which is what a trace-keyed fault produced
// in DIAG-02. It returns the entry URL and the leaf request counter.
func chain(t *testing.T, depth int, client *Client, honourSubtree bool) (*int64, func(ctx context.Context) Result) {
	t.Helper()
	var leafHits, retryMarkedLeafHits int64
	urls := mapResolver{}
	leaf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&leafHits, 1)
		if r.Header.Get(retrybudget.Header) == "1" {
			atomic.AddInt64(&retryMarkedLeafHits, 1)
		}
		http.Error(w, "internal work error", http.StatusInternalServerError)
	}))
	t.Cleanup(leaf.Close)
	urls["leaf"] = leaf.URL
	call := func(target string) config.CallConfig {
		return config.CallConfig{Target: target, Path: "/work", Kind: "sync", TimeoutMs: 2000,
			Retries: config.RetryConfig{Count: 1, BackoffMs: 0}, Required: true}
	}
	next := "leaf"
	for i := depth; i >= 1; i-- {
		target := next
		hop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			if honourSubtree {
				ctx = retrybudget.FromRequest(r)
			}
			if res := client.Call(ctx, "c0", call(target), nil); res.Outcome != OutcomeOK {
				http.Error(w, "required dependency failure", http.StatusBadGateway)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(hop.Close)
		name := fmt.Sprintf("hop-%d", i)
		urls[name] = hop.URL
		next = name
	}
	client.Resolver = urls
	entry := next

	return &leafHits, func(ctx context.Context) Result { return client.Call(ctx, "r0", call(entry), nil) }
}

func dblvClient() *Client {
	c := New(config.NewSampler(1), nil)
	c.Sleep = func(context.Context, time.Duration) error { return nil }
	return c
}

// DBLV-001: per-hop retries of a correlated failure multiplied: with every
// hop retrying once, a failing leaf under a d-hop chain saw 2^(d+1)
// attempts (DIAG-02: one entry trace caused 5045 requests in 31 s). With
// "no retry inside a retry" the leaf sees at most d+2: linear in depth.
func TestDBLV001RetryAmplificationIsLinearInDepth(t *testing.T) {
	const depth = 8
	spy := &attemptSpy{}
	c := dblvClient()
	c.Retries = spy
	hits, entry := chain(t, depth, c, true)
	if res := entry(context.Background()); res.Outcome == OutcomeOK {
		t.Fatal("a failing leaf succeeded")
	}
	if got, bound := atomic.LoadInt64(hits), int64(depth+2); got > bound {
		t.Fatalf("leaf saw %d attempts, want <= %d (linear); unbounded per-hop retry gives %d", got, bound, 1<<(depth+1))
	}
	if spy.retry == 0 || spy.suppressed == 0 {
		t.Fatalf("attempts not separated: first=%d retry=%d suppressed=%d", spy.first, spy.retry, spy.suppressed)
	}
	if spy.retry > depth+1 {
		t.Fatalf("%d retries for a %d-hop chain", spy.retry, depth)
	}
}

// The same chain without the subtree rule reproduces the DIAG-02 shape, so
// the bound above is the fix and not the fixture.
func TestDBLV001WithoutSubtreeRuleAmplificationIsExponential(t *testing.T) {
	const depth = 8
	hits, entry := chain(t, depth, dblvClient(), false)
	entry(context.Background())
	if got, want := atomic.LoadInt64(hits), int64(1<<(depth+1)); got != want {
		t.Fatalf("leaf saw %d attempts, want the exponential %d", got, want)
	}
}

// A healthy first-attempt path keeps its configured retry: one transient
// failure is still retried once and succeeds.
func TestDBLV001FirstAttemptPathKeepsItsRetry(t *testing.T) {
	var n int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt64(&n, 1) == 1 {
			http.Error(w, "x", http.StatusInternalServerError)
			return
		}
		if r.Header.Get(retrybudget.Header) != "1" {
			t.Error("the retry attempt is not marked as a retry subtree")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	c := dblvClient()
	c.Resolver = mapResolver{"svc": srv.URL}
	res := c.Call(context.Background(), "c0", config.CallConfig{Target: "svc", Path: "/work", Kind: "sync", TimeoutMs: 2000,
		Retries: config.RetryConfig{Count: 1}, Required: true}, nil)
	if res.Outcome != OutcomeOK || res.Attempts != 2 {
		t.Fatalf("outcome %s attempts %d", res.Outcome, res.Attempts)
	}
	// Inside a retry subtree the same call is attempted once.
	atomic.StoreInt64(&n, 0)
	res = c.Call(retrybudget.WithinRetrySubtree(context.Background()), "c0", config.CallConfig{Target: "svc", Path: "/work", Kind: "sync", TimeoutMs: 2000,
		Retries: config.RetryConfig{Count: 1}, Required: true}, nil)
	if res.Outcome == OutcomeOK || res.Attempts != 1 {
		t.Fatalf("subtree call retried: outcome %s attempts %d", res.Outcome, res.Attempts)
	}
}
