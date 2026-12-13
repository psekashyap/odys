package testkit

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
)

// CrawlBrain walks every Brain route a handler serves: meta, the episode
// list, every episode route (logs and spans followed page by page, every
// trace), every capability, every ODYS record route and, from their
// answers, every ODYS detail route (decisions/{id}, sequences/{id},
// replays/{episode}/world). It returns the concatenated response bodies
// and the number of requests. cookie is sent as given ("" for none).
func CrawlBrain(t testing.TB, h http.Handler, cookie string) ([]byte, int) {
	t.Helper()

	return CrawlBrainTraces(t, h, cookie, 0)
}

// CrawlBrainTraces is CrawlBrain requesting at most maxTraces trace routes
// (0: all; the first in id order). Every span is still read through the
// span pages; a large genuine episode has tens of thousands of traces.
func CrawlBrainTraces(t testing.TB, h http.Handler, cookie string, maxTraces int) ([]byte, int) {
	t.Helper()
	var corpus bytes.Buffer
	n := 0
	get := func(p string) []byte {
		t.Helper()
		code, b := Get(t, h, p, cookie)
		if code != 200 && code != 404 && code != 501 {
			t.Fatalf("%s: %d %.200s", p, code, b)
		}
		n++
		corpus.Write(b)
		corpus.WriteByte('\n')

		return b
	}
	data := func(b []byte) json.RawMessage {
		var e struct {
			Data json.RawMessage `json:"data"`
		}
		_ = json.Unmarshal(b, &e)

		return e.Data
	}
	get("/api/v1/meta")
	var list brainplane.EpisodeList
	_ = json.Unmarshal(data(get("/api/v1/brain/episodes")), &list)
	for _, e := range list.Episodes {
		base := "/api/v1/brain/episodes/" + e.EpisodeID
		for _, r := range []string{"/summary", "/topology", "/health", "/quality", "/metrics", "/kubernetes"} {
			get(base + r)
		}
		for q := "/logs"; q != ""; {
			var page brainplane.LogPage
			_ = json.Unmarshal(data(get(base+q)), &page)
			q = ""
			if page.NextCursor != "" {
				q = "/logs?cursor=" + page.NextCursor
			}
		}
		traces := map[string]bool{}
		for q := "/spans"; q != ""; {
			var page brainplane.SpanPage
			_ = json.Unmarshal(data(get(base+q)), &page)
			for _, s := range page.Spans {
				traces[s.TraceID] = true
			}
			q = ""
			if page.NextCursor != "" {
				q = "/spans?cursor=" + page.NextCursor
			}
		}
		ids := make([]string, 0, len(traces))
		for tr := range traces {
			ids = append(ids, tr)
		}
		sort.Strings(ids)
		if maxTraces > 0 && len(ids) > maxTraces {
			ids = ids[:maxTraces]
		}
		for _, tr := range ids {
			get(base + "/traces/" + tr)
		}
	}
	for _, c := range brainplane.Capabilities {
		get("/api/v1/brain/" + c.Route)
	}
	ids := map[string]map[string]bool{"decision_id": {}, "sequence_id": {}, "episode_id": {}}
	for _, c := range brainplane.ODYSRoutes {
		var v any
		_ = json.Unmarshal(get("/api/v1/brain/"+c.Route), &v)
		collectIDs(v, ids)
	}
	detail := func(prefix, key, suffix string) {
		keys := make([]string, 0, len(ids[key]))
		for id := range ids[key] {
			keys = append(keys, id)
		}
		sort.Strings(keys)
		for _, id := range keys {
			get(prefix + url.PathEscape(id) + suffix)
		}
	}
	detail("/api/v1/brain/odys/decisions/", "decision_id", "")
	detail("/api/v1/brain/odys/sequences/", "sequence_id", "")
	detail("/api/v1/brain/odys/replays/", "episode_id", "/world")
	get("/api/v1/evaluator/episodes")
	get("/api/v1/operator/launch-world")

	return corpus.Bytes(), n
}

func collectIDs(v any, ids map[string]map[string]bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if s, ok := e.(string); ok && ids[k] != nil && s != "" {
				ids[k][s] = true
			}
			collectIDs(e, ids)
		}
	case []any:
		for _, e := range x {
			collectIDs(e, ids)
		}
	}
}
