// Package retrybudget bounds retry amplification across a call graph
// (DBLV-001).
//
// Every hop of a generated world retries a failed required call. When the
// failure is correlated across attempts (a dependency that keeps failing),
// independent per-hop retries multiply: a request at depth d of a chain
// whose leaf fails causes 2^d leaf attempts. DIAG-02 observed one entry
// trace cause 5045 requests in 31 s.
//
// The rule is the standard "do not retry inside a retry": a retry attempt,
// and everything it causes downstream, runs inside a retry subtree in which
// no call is retried again. The first-attempt path keeps its configured
// retries, so each hop still retries once, but amplification grows linearly
// with depth (at most d+1 requests reach depth d) instead of exponentially.
//
// The subtree crosses process boundaries in the Header request header. It
// carries no fault, evaluator or episode information: it only says "this
// request descends from a retry".
package retrybudget

import (
	"context"
	"net/http"
)

// Header marks an HTTP request that is a retry attempt or descends from one.
const Header = "X-Arena-Retry-Subtree"

type subtreeKey struct{}

// WithinRetrySubtree marks ctx as running inside a retry subtree.
func WithinRetrySubtree(ctx context.Context) context.Context {
	return context.WithValue(ctx, subtreeKey{}, true)
}

// InRetrySubtree reports whether ctx runs inside a retry subtree.
func InRetrySubtree(ctx context.Context) bool {
	v, _ := ctx.Value(subtreeKey{}).(bool)

	return v
}

// FromRequest returns the request's context, marked as a retry subtree when
// the caller said so.
func FromRequest(r *http.Request) context.Context {
	if r.Header.Get(Header) == "1" {
		return WithinRetrySubtree(r.Context())
	}

	return r.Context()
}

// Mark sets the header on an outgoing request.
func Mark(req *http.Request) {
	req.Header.Set(Header, "1")
}

// Retries is the retry count a call may use in ctx: its configured count on
// the first-attempt path, zero inside a retry subtree.
func Retries(ctx context.Context, configured int) int {
	if InRetrySubtree(ctx) {
		return 0
	}

	return configured
}
