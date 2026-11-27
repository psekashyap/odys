package live

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// Prober issues one ordinary observation against a target and reports
// whether it was degraded (failed, slow, or blocked).
type Prober interface {
	Probe(ctx context.Context) (degraded bool, err error)
}

type probeSample struct {
	at       time.Time
	degraded bool
}

// Ledger records probe outcomes per target Ref so a fresh Handle can answer
// Sample for any window. It lives on the Resolver, which outlives handles.
type Ledger struct {
	mu      sync.Mutex
	samples map[provider.Ref][]probeSample
}

func newLedger() *Ledger { return &Ledger{samples: map[provider.Ref][]probeSample{}} }

func (l *Ledger) record(ref provider.Ref, at time.Time, degraded bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.samples[ref] = append(l.samples[ref], probeSample{at: at, degraded: degraded})
}

// sample counts probes in [from, to).
func (l *Ledger) sample(ref provider.Ref, from, to time.Time) provider.Sample {
	l.mu.Lock()
	defer l.mu.Unlock()

	var s provider.Sample
	for _, p := range l.samples[ref] {
		if p.at.Before(from) || !p.at.Before(to) {
			continue
		}
		s.Exercised++
		if p.degraded {
			s.Affected++
		}
	}

	return s
}

// windowStats is the per-probe detail of one window, for fail-path
// diagnostics only. Offsets are from the window start.
type windowStats struct {
	total, degraded             int
	firstDegraded, lastDegraded time.Duration
}

// stats describes the probes in [from, to), the same window sample counts.
func (l *Ledger) stats(ref provider.Ref, from, to time.Time) windowStats {
	l.mu.Lock()
	defer l.mu.Unlock()

	var s windowStats
	for _, p := range l.samples[ref] {
		if p.at.Before(from) || !p.at.Before(to) {
			continue
		}
		s.total++
		if p.degraded {
			if s.degraded == 0 {
				s.firstDegraded = p.at.Sub(from)
			}
			s.lastDegraded = p.at.Sub(from)
			s.degraded++
		}
	}

	return s
}

// HTTPProber drives one ordinary business endpoint. A probe is degraded when
// the request fails, returns 5xx, or is slower than SlowAfter.
type HTTPProber struct {
	URL       string
	SlowAfter time.Duration
	Client    *http.Client
	Now       func() time.Time
}

func (p HTTPProber) Probe(ctx context.Context) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
	if err != nil {
		return false, err
	}

	c := p.Client
	if c == nil {
		c = &http.Client{Timeout: 10 * time.Second}
	}
	now := p.Now
	if now == nil {
		now = time.Now
	}

	start := now()
	res, err := c.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}

		return true, nil
	}
	_ = res.Body.Close()

	slow := p.SlowAfter > 0 && now().Sub(start) > p.SlowAfter

	return res.StatusCode >= 500 || slow, nil
}

// Drive issues probes every interval for duration d, recording each into the
// ledger under ref.
//
// Drive is qualification-only. It refuses an episode-scoped target and a
// resolver bound to an episode: an episode's effect evidence must come from
// the episode's own workload, never from probes the harness injected.
func (r *Resolver) Drive(ctx context.Context, ref provider.Ref, d, interval time.Duration) error {
	if t, ok := r.cfg.Targets[ref]; ok && t.Scope == ScopeEpisode {
		return fmt.Errorf("target %q is episode-scoped: qualification probes are never driven against an episode", ref)
	}
	if r.boundEpisode() != nil {
		return fmt.Errorf("the resolver is bound to an episode: qualification probes are never driven against an episode")
	}

	pr, err := r.prober(ref)
	if err != nil {
		return err
	}

	end := r.deps.Now().Add(d)
	for r.deps.Now().Before(end) {
		if err := ctx.Err(); err != nil {
			return err
		}

		at := r.deps.Now()
		degraded, err := pr.Probe(ctx)
		if err != nil {
			return err
		}
		r.ledger.record(ref, at, degraded)

		if err := r.deps.Sleep(ctx, interval); err != nil {
			return err
		}
	}

	return nil
}
