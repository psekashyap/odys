//go:build linux && (amd64 || arm64) && odys_testpolicy

package brainserve

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/releasegate"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/resource"
)

func chunkPath(w *world, ep string) string {
	return filepath.Join(w.bundle, "brain", "episodes", ep, "logs-00000.json")
}

// getWithin is get with a deadline: a sealed file replaced by a FIFO must
// never make a request wait.
func getWithin(t *testing.T, srv *httptest.Server, path string, d time.Duration) (int, string) {
	t.Helper()
	type res struct {
		code int
		body string
	}
	ch := make(chan res, 1)
	go func() {
		code, body := get(t, srv, "brain.odys.test", path)
		ch <- res{code, body}
	}()
	select {
	case r := <-ch:
		return r.code, r.body
	case <-time.After(d):
		t.Fatalf("GET %s did not return within %s", path, d)
	}

	return 0, ""
}

func post(t *testing.T, srv *httptest.Server, path string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader("{}"))
	must(t, err)
	req.Host = "brain.odys.test"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://brain.odys.test")
	resp, err := srv.Client().Do(req)
	must(t, err)
	resp.Body.Close()

	return resp.StatusCode
}

// refusedEverywhere asserts the terminal state: every route refuses with
// the constant 503, the gate is invalid, and a successful re-verification
// of the authority does not bring it back.
func refusedEverywhere(t *testing.T, p *Prepared, srv *httptest.Server, ep string) {
	t.Helper()
	for _, path := range []string{"/", "/index.html", "/api/v1/meta", "/api/v1/brain/episodes",
		"/api/v1/brain/episodes/" + ep + "/spans?limit=5", "/api/v1/no-such-route", "/no/such/file"} {
		if code, body := getWithin(t, srv, path, 5*time.Second); code != 503 || !strings.Contains(body, "release_not_valid") {
			t.Errorf("%s after the integrity failure: %d %.120q, want 503 release_not_valid", path, code, body)
		}
	}
	if code := post(t, srv, "/api/v1/operator/approve"); code != 503 {
		t.Errorf("operator route after the integrity failure: %d, want 503 (not its 501)", code)
	}
	if p.Gate.Valid() {
		t.Error("gate valid after an integrity failure")
	}
	if err := p.Gate.Reload(); !errors.Is(err, releasegate.ErrNotValid) || p.Gate.Valid() {
		t.Errorf("a successful reload after an integrity failure: %v, valid %v; restart is the only recovery", err, p.Gate.Valid())
	}
}

// TestSealedChunkChangesAreTerminal (M-2): any change to a sealed chunk
// detected when it is read from disk, not only a content change, is an
// integrity failure: the request that found it returns no data, and the
// whole server refuses until restart. Each case starts an uncached server
// (one byte of chunk cache), so the changed chunk is read from disk.
func TestSealedChunkChangesAreTerminal(t *testing.T) {
	cases := map[string]func(t *testing.T, path string){
		// M2-T1
		"deleted": func(t *testing.T, path string) { must(t, os.Remove(path)) },
		// M2-T2
		"grown beyond the chunk bound": func(t *testing.T, path string) {
			must(t, os.WriteFile(path, bytes.Repeat([]byte("x"), int(brainplane.MaxChunkBytes)+1), 0o644))
		},
		"grown by one byte": func(t *testing.T, path string) {
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
			must(t, err)
			_, err = f.Write([]byte("\n"))
			must(t, errors.Join(err, f.Close()))
		},
		"truncated": func(t *testing.T, path string) { must(t, os.Truncate(path, 16)) },
		// M2-T3
		"FIFO in its place": func(t *testing.T, path string) {
			must(t, os.Remove(path))
			must(t, syscall.Mkfifo(path, 0o644))
		},
		// M2-T4
		"symlink in its place": func(t *testing.T, path string) {
			other := filepath.Join(filepath.Dir(path), "other.json")
			must(t, os.WriteFile(other, []byte(`{"records":[]}`), 0o644))
			must(t, os.Remove(path))
			must(t, os.Symlink(other, path))
		},
		// M2-T5
		"hard link to another file in its place": func(t *testing.T, path string) {
			other := filepath.Join(filepath.Dir(path), "other.json")
			must(t, os.WriteFile(other, []byte(`{"records":[]}`), 0o644))
			must(t, os.Remove(path))
			must(t, os.Link(other, path))
		},
		"a second hard link added": func(t *testing.T, path string) {
			must(t, os.Link(path, filepath.Join(filepath.Dir(path), "alias.json")))
		},
		"directory replaced by a symlink": func(t *testing.T, path string) {
			dir := filepath.Dir(path)
			must(t, os.Rename(dir, dir+".moved"))
			must(t, os.Symlink(dir+".moved", dir))
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			w := testWorld(t)
			p, err := w.prepare(func(c *Config) { c.ChunkCacheBytes = 1 })
			if err != nil {
				t.Fatal(err)
			}
			srv := w.serve(p)
			ep := episodes(t, w)[0]
			logs := "/api/v1/brain/episodes/" + ep + "/logs?limit=5"
			if code, _ := getWithin(t, srv, logs, 5*time.Second); code != 200 {
				t.Fatalf("before the change: %d", code)
			}
			mutate(t, chunkPath(w, ep))
			code, body := getWithin(t, srv, logs, 5*time.Second)
			if code == 200 || strings.Contains(body, `"records"`) {
				t.Fatalf("the request that met the change returned data: %d %.200q", code, body)
			}
			if code != 503 || !strings.Contains(body, "release_not_valid") {
				t.Fatalf("the request that met the change: %d %.120q, want the constant 503 release_not_valid", code, body)
			}
			refusedEverywhere(t, p, srv, ep)
		})
	}
}

// TestChunkMemoryLimitIsNotTampering (M2-T7): a chunk the store cannot
// reserve decode memory for is a resource refusal of that request only;
// the file is unchanged, the gate stays valid, and the chunk serves once
// memory is available.
func TestChunkMemoryLimitIsNotTampering(t *testing.T) {
	w := testWorld(t)
	p, err := w.prepare(func(c *Config) { c.ChunkCacheBytes = 1 })
	if err != nil {
		t.Fatal(err)
	}
	srv := w.serve(p)
	ep := episodes(t, w)[0]
	logs := "/api/v1/brain/episodes/" + ep + "/logs?limit=5"
	restore := resource.WithPreflightBudget(1)
	code, body := getWithin(t, srv, logs, 5*time.Second)
	restore()
	if code != 503 || !strings.Contains(body, "resource_limit") {
		t.Fatalf("under a one-byte decode budget: %d %.120q, want 503 resource_limit", code, body)
	}
	if !p.Gate.Valid() {
		t.Fatal("a memory refusal invalidated the gate as if the chunk had been tampered with")
	}
	if code, _ := getWithin(t, srv, logs, 5*time.Second); code != 200 {
		t.Fatalf("after the budget was restored: %d", code)
	}
	if code, _ := getWithin(t, srv, "/api/v1/meta", 5*time.Second); code != 200 {
		t.Fatalf("meta after a memory refusal: %d", code)
	}
}
