// Package testkit is shared test support: labeled synthetic bundles in a
// temporary directory, the OpenAPI response validator and the canary leak
// scanner. It is imported only by _test.go files.
package testkit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/httpx"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/leakscan"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
)

// ModuleRoot is the apps/odys-mission-control directory.
func ModuleRoot() string {
	_, file, _, _ := runtime.Caller(0)

	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// Hosts is the host policy of in-process handlers under test: httptest
// requests carry Host example.com unless a test sets another.
var Hosts = httpx.MustHostPolicy("http://example.com")

// RepoRoot is the repository root.
func RepoRoot() string { return filepath.Clean(filepath.Join(ModuleRoot(), "..", "..")) }

// Bundle writes the synthetic bundle o into a fresh temp dir.
func Bundle(t testing.TB, o synth.Options) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), o.Name)
	if _, err := synth.WriteBundle(dir, o); err != nil {
		t.Fatal(err)
	}

	return dir
}

var (
	specOnce sync.Once
	spec     *jsonschema.Compiler
	specErr  error
	compiled sync.Map
)

func compiler() (*jsonschema.Compiler, error) {
	specOnce.Do(func() {
		raw, err := os.ReadFile(filepath.Join(ModuleRoot(), "api", "openapi.yaml"))
		if err != nil {
			specErr = err
			return
		}
		var doc any
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			specErr = err
			return
		}
		// round-trip through JSON so every map is map[string]any
		j, err := json.Marshal(normalize(doc))
		if err != nil {
			specErr = err
			return
		}
		parsed, err := jsonschema.UnmarshalJSON(bytes.NewReader(j))
		if err != nil {
			specErr = err
			return
		}
		c := jsonschema.NewCompiler()
		c.DefaultDraft(jsonschema.Draft2020)
		if err := c.AddResource("file:///openapi.json", parsed); err != nil {
			specErr = err
			return
		}
		spec = c
	})

	return spec, specErr
}

func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = normalize(e)
		}
		return x
	case map[any]any:
		m := map[string]any{}
		for k, e := range x {
			m[fmt.Sprint(k)] = normalize(e)
		}
		return m
	case []any:
		for i, e := range x {
			x[i] = normalize(e)
		}
		return x
	default:
		return v
	}
}

// ValidateSchema validates body against components/schemas/<name>.
func ValidateSchema(t testing.TB, name string, body []byte) {
	t.Helper()
	c, err := compiler()
	if err != nil {
		t.Fatalf("openapi: %v", err)
	}
	var sch *jsonschema.Schema
	if v, ok := compiled.Load(name); ok {
		sch = v.(*jsonschema.Schema)
	} else {
		sch, err = c.Compile("file:///openapi.json#/components/schemas/" + name)
		if err != nil {
			t.Fatalf("compile %s: %v", name, err)
		}
		compiled.Store(name, sch)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("%s: response is not JSON: %v", name, err)
	}
	if err := sch.Validate(inst); err != nil {
		t.Fatalf("%s: response does not conform:\n%v\nbody: %.400s", name, err, body)
	}
}

// Get performs a GET against h with optional cookie and returns status and body.
func Get(t testing.TB, h http.Handler, path, cookie string) (int, []byte) {
	t.Helper()

	return Do(t, h, http.MethodGet, path, cookie, nil)
}

// Do performs a request against h.
func Do(t testing.TB, h http.Handler, method, path, cookie string, body []byte) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	if cookie != "" {
		req.Header.Set("Cookie", "odys_session="+cookie)
	}
	if method == http.MethodPost {
		// what a browser sends for a same-origin fetch from the app
		req.Header.Set("Origin", "http://"+req.Host)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
	}

	return Serve(h, req)
}

// Serve runs req against h and returns status and body.
func Serve(h http.Handler, req *http.Request) (int, []byte) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	return rec.Code, rec.Body.Bytes()
}

// LeakForms expands a token to every spelling the leak scan searches.
func LeakForms(tok string) []string { return leakscan.Forms(tok) }

// ScanLeaks returns every canary token (in any spelling) found in corpus.
func ScanLeaks(corpus []byte, tokens []string) []string { return leakscan.Scan(corpus, tokens) }
