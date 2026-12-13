package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
)

// serveLatency measures the Brain server's chunk-serving latency (G4
// closure, P0.1) on LABELLED SYNTHETIC bundles. The real odys-brain-server
// binary runs as its own process on loopback with its default API limits
// (never raised); every request is timed by the client from send to the
// last body byte, and every request counts: a 429, 503 or any other
// non-200 is recorded and fails the run, never retried or dropped.
//
//	go run ./testsrc/measure serve-latency <scratch-dir> <bundle-dir>...
//
// Workload per episode, from deterministic anchors spread over the window
// (the UI's own page size of 400):
//
//	log-anchored   logs?limit=400&at_s=X
//	log-cursor     3 pages forward on next_cursor, 3 back on prev_cursor (order=desc)
//	span-anchored  spans?limit=400&at_s=X
//	span-cursor    as log-cursor, for spans
//	trace          traces/{id} for ids from the span page
//	filtered       logs by service, logs by event, spans status=ERROR, logs q=<endpoint text>
//	bounded-scan   logs q=<text no record holds> over the whole window: each
//	               request examines up to MaxScan records or reaches the end
//
// Passes: cold (a fresh server process: every first touch of a chunk is a
// decoded-chunk cache miss), warm (the same requests again on that
// process), and concurrent (a fresh process, 4 clients). Single clients are
// paced at 40 requests/s and the 4 concurrent clients at 20 requests/s
// each, under the default 100 requests/s per client (all requests come
// from one loopback address, so they share one bucket).
const (
	latencyPage    = 400
	latencyAnchors = 50 // per episode: every class gets at least minSamples requests per pass
	singleRPS      = 40
	concurrentRPS  = 20
	concurrency    = 4
	gateP95Ms      = 50.0
	minSamples     = 100
	workloadSeed   = 0x0D751A7E
)

type latencyReq struct {
	class string
	url   string // path and query
	// follow-up requests built from this response (cursor pages, traces)
	follow func(body []byte) []latencyReq
}

type latencySample struct {
	class  string
	url    string
	at     time.Time
	ms     float64
	bytes  int
	status int
}

type latencyStats struct {
	N        int            `json:"n"`
	P50Ms    float64        `json:"p50_ms"`
	P95Ms    float64        `json:"p95_ms"`
	P99Ms    float64        `json:"p99_ms"`
	MaxMs    float64        `json:"max_ms"`
	BytesP50 int            `json:"bytes_p50"`
	BytesP95 int            `json:"bytes_p95"`
	BytesMax int            `json:"bytes_max"`
	Status   map[string]int `json:"status"`
	Enough   bool           `json:"at_least_100_samples"`
	Pass     bool           `json:"pass"`
}

type latencyPass struct {
	Pass    string                   `json:"pass"`
	Classes map[string]*latencyStats `json:"classes"`
	All     *latencyStats            `json:"all"`
	// decoded-chunk cache activity of the same request sequence replayed
	// in-process on the same bundle (the server does not expose it)
	Cache map[string]int `json:"cache_replay"`
}

type latencyFixture struct {
	Bundle   string        `json:"bundle"`
	Episodes int           `json:"episodes"`
	Logs     int           `json:"log_records"`
	Spans    int           `json:"spans"`
	LoadS    float64       `json:"server_load_seconds"`
	Passes   []latencyPass `json:"passes"`
}

type latencyReport struct {
	Schema     string           `json:"schema"`
	Fixtures   string           `json:"fixtures"`
	Conditions map[string]any   `json:"conditions"`
	Results    []latencyFixture `json:"results"`
	Gate       string           `json:"gate"`
	Pass       bool             `json:"pass"`
}

func serveLatency(dir string, bundles []string) latencyReport {
	bin := filepath.Join(dir, "bin")
	must(run(exec.Command("go", "build", "-trimpath", "-o", filepath.Join(bin, "odys-brain-server"), "./cmd/odys-brain-server")))
	gv, _ := exec.Command("go", "env", "GOVERSION").Output()
	rep := latencyReport{
		Schema:   "odys.server-latency.v1",
		Fixtures: "LABELLED SYNTHETIC TEST FIXTURES ONLY",
		Conditions: map[string]any{
			"server":                "odys-brain-server process on 127.0.0.1, default API limits",
			"limits":                httpx.DefaultLimits,
			"chunk_cache_bytes":     brainplane.DefaultChunkCacheBytes,
			"max_scan":              brainplane.MaxScan,
			"page_limit":            latencyPage,
			"client_pacing":         fmt.Sprintf("single client %d req/s; concurrent %d clients x %d req/s", singleRPS, concurrency, concurrentRPS),
			"timing":                "client wall clock from request send to last body byte (includes JSON encoding and loopback transfer)",
			"cpus":                  runtime.NumCPU(),
			"go":                    string(trimNL(gv)),
			"os_page_cache":         "warm: the server hashes every sealed file at open, so cold means a decoded-chunk cache miss, not a disk read",
			"retries":               "none: every response is recorded",
			"gate_p95_ms_per_class": gateP95Ms,
			"min_samples_per_class": minSamples,
			"workload_seed":         workloadSeed,
			"samples_file":          "SERVER-LATENCY-SAMPLES.ndjson (every request: fixture, pass, class, path, start, status, bytes, ms)",
		},
		Gate: fmt.Sprintf("for every class of every pass on every fixture: at least %d requests, p95 < %.0f ms, and every response 200", minSamples, gateP95Ms),
		Pass: true,
	}
	raw, err := os.Create(filepath.Join(dir, "SERVER-LATENCY-SAMPLES.ndjson"))
	must(err)
	defer raw.Close()
	enc := json.NewEncoder(raw)
	for _, b := range bundles {
		fx := latencyFixture{Bundle: filepath.Base(b)}
		// the workload is planned on its own process, so the measured cold
		// process starts with an empty decoded-chunk cache
		plan, info := planWorkload(bin, b)
		fx.Episodes, fx.Logs, fx.Spans = info.episodes, info.logs, info.spans

		base, stop, load := startBrain(bin, b)
		fx.LoadS = load.Seconds()
		cold := runPass(base, [][]latencyReq{plan}, singleRPS)
		warm := runPass(base, [][]latencyReq{plan}, singleRPS)
		stop()
		base, stop, _ = startBrain(bin, b)
		conc := runPass(base, split(plan, concurrency), concurrentRPS)
		stop()

		replay := cacheReplay(b, plan)
		for i, p := range []struct {
			name string
			s    []latencySample
		}{{"cold", cold}, {"warm", warm}, {"concurrent (4 clients, fresh process)", conc}} {
			for _, x := range p.s {
				must(enc.Encode(map[string]any{"fixture": fx.Bundle, "pass": p.name, "class": x.class, "path": x.url, "start": x.at.UTC().Format(time.RFC3339Nano),
					"status": x.status, "bytes": x.bytes, "ms": x.ms}))
			}
			lp := summarise(p.name, p.s)
			// cold and the concurrent pass start from an empty cache; warm
			// repeats on a filled one
			lp.Cache = replay[0]
			if i == 1 {
				lp.Cache = replay[1]
			}
			for _, st := range lp.Classes {
				rep.Pass = rep.Pass && st.Pass
			}
			rep.Pass = rep.Pass && lp.All.Pass
			fx.Passes = append(fx.Passes, lp)
			for _, c := range sortedKeys(lp.Classes) {
				st := lp.Classes[c]
				fmt.Fprintf(os.Stderr, "LATENCY %s %s %-14s n=%4d p50 %6.2f p95 %6.2f p99 %6.2f max %7.2f ms  bytes p95 %7d  status %v\n",
					fx.Bundle, p.name, c, st.N, st.P50Ms, st.P95Ms, st.P99Ms, st.MaxMs, st.BytesP95, st.Status)
			}
		}
		rep.Results = append(rep.Results, fx)
	}

	return rep
}

func trimNL(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}

	return b
}

func startBrain(bin, bundle string) (string, func(), time.Duration) {
	addr := freePort()
	cmd := exec.Command(filepath.Join(bin, "odys-brain-server"), "--bundle", bundle, "--allow-synthetic", "--addr", addr)
	cmd.Stderr = os.Stderr
	t := time.Now()
	must(cmd.Start())
	base := "http://" + addr
	for {
		resp, err := http.Get(base + "/api/v1/meta")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				break
			}
		}
		if time.Since(t) > 5*time.Minute {
			panic("odys-brain-server did not start on " + bundle)
		}
		time.Sleep(20 * time.Millisecond)
	}
	load := time.Since(t)

	return base, func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
	}, load
}

type workloadInfo struct{ episodes, logs, spans int }

type pageBody struct {
	Data struct {
		Records    []brainplane.LogRecord `json:"records"`
		Spans      []brainplane.Span      `json:"spans"`
		NextCursor string                 `json:"next_cursor"`
		PrevCursor string                 `json:"prev_cursor"`
		Total      int                    `json:"total"`
	} `json:"data"`
}

// planWorkload builds the deterministic request list. Cursor pages and
// trace lookups are follow-ups of the responses they come from, so they
// resume exactly where the measured pass is.
func planWorkload(bin, bundle string) ([]latencyReq, workloadInfo) {
	base, stop, _ := startBrain(bin, bundle)
	defer stop()
	var list struct {
		Data struct {
			Episodes []brainplane.EpisodeRef `json:"episodes"`
		} `json:"data"`
	}
	must(getJSON(base+"/api/v1/brain/episodes", &list))
	rng := rand.New(rand.NewPCG(workloadSeed, workloadSeed))
	var plan []latencyReq
	info := workloadInfo{episodes: len(list.Data.Episodes)}
	for _, ep := range list.Data.Episodes {
		root := "/api/v1/brain/episodes/" + ep.EpisodeID
		var sum brainplane.Summary
		var env struct {
			Data brainplane.Summary `json:"data"`
		}
		must(getJSON(base+root+"/summary", &env))
		sum = env.Data
		info.logs += sum.LogRecords
		info.spans += sum.Spans
		dur := ep.Window.DurationS
		for a := 0; a < latencyAnchors; a++ {
			at := (float64(a) + rng.Float64()) * dur / latencyAnchors
			svc := sum.Services[rng.IntN(len(sum.Services))]
			ats := strconv.FormatFloat(at, 'f', 3, 64)
			pageQ := fmt.Sprintf("?limit=%d&at_s=%s", latencyPage, ats)
			plan = append(plan,
				latencyReq{class: "log-anchored", url: root + "/logs" + pageQ, follow: cursorPages("log-cursor", root+"/logs", 3)},
				latencyReq{class: "span-anchored", url: root + "/spans" + pageQ, follow: func(b []byte) []latencyReq {
					out := cursorPages("span-cursor", root+"/spans", 3)(b)
					var pg pageBody
					must(json.Unmarshal(b, &pg))
					seen := map[string]bool{}
					for _, sp := range pg.Data.Spans {
						if len(seen) == 3 {
							break
						}
						if !seen[sp.TraceID] {
							seen[sp.TraceID] = true
							out = append(out, latencyReq{class: "trace", url: root + "/traces/" + sp.TraceID})
						}
					}
					return out
				}},
				latencyReq{class: "filtered", url: root + "/logs" + pageQ + "&service=" + url.QueryEscape(svc)},
				latencyReq{class: "filtered", url: root + "/logs" + pageQ + "&event=downstream_call"},
				latencyReq{class: "filtered", url: root + "/spans" + pageQ + "&status=ERROR"},
				latencyReq{class: "filtered", url: root + "/logs" + pageQ + "&q=" + url.QueryEscape("/api/leaf")},
				// no record holds this text: the request scans until MaxScan or the window's end
				latencyReq{class: "bounded-scan", url: root + "/logs" + pageQ + "&q=" + url.QueryEscape("zz-no-record-holds-this")},
			)
		}
	}

	return plan, info
}

// cursorPages follows n pages forward (next_cursor) and n back
// (prev_cursor, order=desc) from an anchored page.
func cursorPages(class, path string, n int) func([]byte) []latencyReq {
	return func(b []byte) []latencyReq {
		var pg pageBody
		must(json.Unmarshal(b, &pg))
		var out []latencyReq
		if c := pg.Data.NextCursor; c != "" {
			out = append(out, chain(class, path, "", c, n))
		}
		if c := pg.Data.PrevCursor; c != "" {
			out = append(out, chain(class, path, "&order=desc", c, n))
		}
		return out
	}
}

func chain(class, path, order, cursor string, left int) latencyReq {
	return latencyReq{class: class, url: fmt.Sprintf("%s?limit=%d%s&cursor=%s", path, latencyPage, order, url.QueryEscape(cursor)), follow: func(b []byte) []latencyReq {
		var pg pageBody
		must(json.Unmarshal(b, &pg))
		if left <= 1 || pg.Data.NextCursor == "" {
			return nil
		}
		return []latencyReq{chain(class, path, order, pg.Data.NextCursor, left-1)}
	}}
}

// split deals the plan to n clients round-robin.
func split(plan []latencyReq, n int) [][]latencyReq {
	out := make([][]latencyReq, n)
	for i, r := range plan {
		out[i%n] = append(out[i%n], r)
	}

	return out
}

// runPass runs each client's requests (and their follow-ups) in order,
// each client paced at rps, and returns every sample.
func runPass(base string, clients [][]latencyReq, rps int) []latencySample {
	var mu sync.Mutex
	var all []latencySample
	var wg sync.WaitGroup
	tr := &http.Transport{MaxIdleConnsPerHost: len(clients) + 1}
	hc := &http.Client{Transport: tr, Timeout: 60 * time.Second}
	defer tr.CloseIdleConnections()
	for _, reqs := range clients {
		wg.Add(1)
		go func(queue []latencyReq) {
			defer wg.Done()
			gap := time.Second / time.Duration(rps)
			next := time.Now()
			for len(queue) > 0 {
				r := queue[0]
				queue = queue[1:]
				if d := time.Until(next); d > 0 {
					time.Sleep(d)
				}
				next = time.Now().Add(gap)
				t := time.Now()
				resp, err := hc.Get(base + r.url)
				if err != nil {
					panic(err)
				}
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				ms := float64(time.Since(t).Microseconds()) / 1000
				if err != nil {
					panic(err)
				}
				mu.Lock()
				all = append(all, latencySample{class: r.class, url: r.url, at: t, ms: ms, bytes: len(body), status: resp.StatusCode})
				mu.Unlock()
				if resp.StatusCode == 200 && r.follow != nil {
					queue = append(r.follow(body), queue...)
				}
			}
		}(append([]latencyReq(nil), reqs...))
	}
	wg.Wait()

	return all
}

func summarise(name string, s []latencySample) latencyPass {
	by := map[string][]latencySample{}
	for _, x := range s {
		by[x.class] = append(by[x.class], x)
	}
	lp := latencyPass{Pass: name, Classes: map[string]*latencyStats{}, All: stats(s)}
	for c, xs := range by {
		lp.Classes[c] = stats(xs)
	}

	return lp
}

func stats(s []latencySample) *latencyStats {
	ms := make([]float64, len(s))
	by := make([]int, len(s))
	st := &latencyStats{N: len(s), Status: map[string]int{}}
	ok := true
	for i, x := range s {
		ms[i], by[i] = x.ms, x.bytes
		st.Status[strconv.Itoa(x.status)]++
		ok = ok && x.status == 200
	}
	sort.Float64s(ms)
	sort.Ints(by)
	q := func(p float64) int { return min(len(s)-1, int(p*float64(len(s)))) }
	if len(s) > 0 {
		st.P50Ms, st.P95Ms, st.P99Ms, st.MaxMs = ms[q(0.5)], ms[q(0.95)], ms[q(0.99)], ms[len(ms)-1]
		st.BytesP50, st.BytesP95, st.BytesMax = by[q(0.5)], by[q(0.95)], by[len(by)-1]
	}
	st.Enough = len(s) >= minSamples
	st.Pass = ok && st.Enough && st.P95Ms < gateP95Ms

	return st
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)

	return out
}

// cacheReplay replays the cold and warm sequences in-process on the same
// bundle and reports the decoded-chunk cache's hits, misses and evictions
// for each (the HTTP server keeps them internal).
func cacheReplay(bundle string, plan []latencyReq) []map[string]int {
	s, err := brainplane.Open(bundle, true)
	must(err)
	defer s.Close()
	mux := http.NewServeMux()
	s.Register(mux)
	h := httptest.NewServer(mux)
	defer h.Close()
	var out []map[string]int
	for range 2 {
		_, _, _, h0, m0, e0 := s.CacheStats()
		queue := append([]latencyReq(nil), plan...)
		for len(queue) > 0 {
			r := queue[0]
			queue = queue[1:]
			resp, err := http.Get(h.URL + r.url)
			must(err)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == 200 && r.follow != nil {
				queue = append(r.follow(body), queue...)
			}
		}
		used, capacity, entries, h1, m1, e1 := s.CacheStats()
		out = append(out, map[string]int{"hits": h1 - h0, "misses": m1 - m0, "evictions": e1 - e0, "entries": entries,
			"used_mib": int(used >> 20), "capacity_mib": int(capacity >> 20)})
	}

	return out
}
