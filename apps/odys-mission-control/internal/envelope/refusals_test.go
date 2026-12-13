package envelope

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRefusalCounterCountsOnlyFixedCodesPerWindow(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 5, 0, time.UTC)
	c := NewRefusalCounter(time.Minute, 3, func() time.Time { return now })
	for _, code := range []string{"unauthorized", "unauthorized", "rate_limited", "bad_request", "not_found", "Unauthorized", ""} {
		c.Note(code)
	}
	now = now.Add(time.Minute)
	c.Note("forbidden_origin")
	s := c.Snapshot("eval")
	if s.Schema != RefusalSchema || s.Server != "eval" || s.WindowS != 60 || len(s.Windows) != 2 {
		t.Fatalf("%+v", s)
	}
	if w := s.Windows[0]; w.Start != "2026-12-04T10:00:00Z" || len(w.Counts) != 2 || w.Counts["unauthorized"] != 2 || w.Counts["rate_limited"] != 1 {
		t.Fatalf("first window %+v", w)
	}
	if w := s.Windows[1]; w.Start != "2026-12-04T10:01:00Z" || len(w.Counts) != 1 || w.Counts["forbidden_origin"] != 1 {
		t.Fatalf("second window %+v", w)
	}
}

func TestRefusalCounterKeepsABoundedNumberOfWindows(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	c := NewRefusalCounter(time.Minute, 3, func() time.Time { return now })
	for i := 0; i < 500; i++ {
		for j := 0; j < 100; j++ {
			c.Note("rate_limited")
		}
		now = now.Add(time.Minute)
	}
	s := c.Snapshot("brain")
	if len(s.Windows) != 3 || s.Windows[2].Start != "2026-12-04T18:19:00Z" || s.Windows[2].Counts["rate_limited"] != 100 {
		t.Fatalf("%+v", s.Windows)
	}
	if len(c.wins) != 3 {
		t.Fatalf("the counter holds %d windows", len(c.wins))
	}
}

// A refused request is counted by its reason code alone: no token, path,
// address or body reaches the counter or its file.
func TestRefusalsKeepNoRequestContent(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	c := NewRefusalCounter(time.Minute, 60, func() time.Time { return now })
	CountRefusals(c)
	defer CountRefusals(nil)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			WriteError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	ok := httptest.NewRecorder()
	h.ServeHTTP(ok, httptest.NewRequest("GET", "/api/v1/meta", nil))
	req := httptest.NewRequest("POST", "/api/v1/secret-route-xyz?q=secret-query", strings.NewReader("secret-body"))
	req.Header.Set("Authorization", "Bearer secret-token-xyz")
	req.RemoteAddr = "203.0.113.7:4242"
	h.ServeHTTP(httptest.NewRecorder(), req)
	p := filepath.Join(t.TempDir(), "eval-REFUSALS.json")
	if err := c.WriteFile(p, "eval"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	for _, secret := range []string{"secret-token-xyz", "secret-route-xyz", "secret-query", "secret-body", "203.0.113.7", "Bearer"} {
		if strings.Contains(string(b), secret) {
			t.Fatalf("the refusal file holds %q: %s", secret, b)
		}
	}
	var s RefusalSnapshot
	if json.Unmarshal(b, &s) != nil || len(s.Windows) != 1 || s.Windows[0].Counts["unauthorized"] != 1 || len(s.Windows[0].Counts) != 1 {
		t.Fatalf("%s", b)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
}

func TestWriteErrorWithoutACounterCountsNothing(t *testing.T) {
	CountRefusals(nil)
	WriteError(httptest.NewRecorder(), http.StatusTooManyRequests, "rate_limited")
}
