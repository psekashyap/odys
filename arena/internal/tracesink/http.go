package tracesink

import (
	"errors"
	"net/http"
	"time"
)

// Readback paths. QueryPath answers one observation window; HealthPath is
// what the sink's Kubernetes readiness probe uses.
const (
	QueryPath  = "/v1/spans"
	HealthPath = "/healthz"
)

// ErrBadRange reports an unusable start/end pair.
var ErrBadRange = errors.New("tracesink: start and end must be RFC3339 with start <= end")

// Handler serves the readback endpoint over a store. It is read-only: there
// is no ingest, delete or configuration route, so the only way into the sink
// is the OTLP receiver.
func Handler(s *Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(HealthPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)

			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc(QueryPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)

			return
		}
		start, end, err := ParseRange(r.URL.Query().Get("start"), r.URL.Query().Get("end"))
		if err != nil {
			http.Error(w, "bad range", http.StatusBadRequest)

			return
		}
		asOf, err := ParseBarrier(r.URL.Query().Get("as_of"))
		if err != nil {
			http.Error(w, "bad barrier", http.StatusBadRequest)

			return
		}
		doc, err := s.QueryBounded(start, end, MaxQuerySpans, asOf)
		if errors.Is(err, ErrBarrierInFuture) {
			http.Error(w, "barrier not reached", http.StatusBadRequest)

			return
		}
		if errors.Is(err, ErrWindowTooLarge) {
			// The reader narrows the window; the sink never builds an
			// unbounded response.
			http.Error(w, "window too large", http.StatusRequestEntityTooLarge)

			return
		}
		if err != nil {
			http.Error(w, "query failed", http.StatusInternalServerError)

			return
		}
		body, err := Marshal(doc)
		if err != nil {
			http.Error(w, "encode failed", http.StatusInternalServerError)

			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})

	return mux
}

// ParseBarrier decodes the optional delivery barrier; empty is none.
func ParseBarrier(raw string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, nil
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || at.IsZero() {
		return time.Time{}, ErrBadRange
	}

	return at.UTC(), nil
}

// ParseRange decodes the query window. Both bounds are required so a
// readback can never silently return an unbounded history.
func ParseRange(rawStart, rawEnd string) (time.Time, time.Time, error) {
	if rawStart == "" || rawEnd == "" {
		return time.Time{}, time.Time{}, ErrBadRange
	}
	start, err := time.Parse(time.RFC3339Nano, rawStart)
	if err != nil {
		return time.Time{}, time.Time{}, ErrBadRange
	}
	end, err := time.Parse(time.RFC3339Nano, rawEnd)
	if err != nil {
		return time.Time{}, time.Time{}, ErrBadRange
	}
	if end.Before(start) {
		return time.Time{}, time.Time{}, ErrBadRange
	}

	return start.UTC(), end.UTC(), nil
}
