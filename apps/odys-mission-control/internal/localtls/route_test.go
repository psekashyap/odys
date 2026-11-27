package localtls

import (
	"errors"
	"net/url"
	"testing"
)

func TestParseRoute(t *testing.T) {
	for s, backend := range map[string]string{
		"eval.odys.test=http://127.0.0.2:8741": "127.0.0.2:8741",
		"brain.odys.test=http://[::1]:8740":    "[::1]:8740",
		"a.test=http://127.0.0.1":              "127.0.0.1:80",
		"b.test=http://127.255.0.9:1":          "127.255.0.9:1",
	} {
		r, err := ParseRoute(s)
		if err != nil {
			t.Errorf("%q: %v", s, err)
			continue
		}
		if backendKey(r.Backend) != backend {
			t.Errorf("%q: backend %s", s, backendKey(r.Backend))
		}
	}
	for _, s := range []string{
		"eval.odys.test", "=http://127.0.0.1:1", "eval.odys.test=", "Eval.odys.test=http://127.0.0.1:1", "eval.odys.example=http://127.0.0.1:1",
		"eval.odys.test=https://127.0.0.1:8741", "eval.odys.test=http://localhost:8741", "eval.odys.test=http://10.0.0.1:1", "eval.odys.test=http://0.0.0.0:1",
		"eval.odys.test=http://eval.odys.test:1", "eval.odys.test=http://127.0.0.1:1/x", "eval.odys.test=http://127.0.0.1:1?q", "eval.odys.test=http://u@127.0.0.1:1",
		"eval.odys.test=http://127.0.0.1:0", "eval.odys.test=http://127.0.0.1:070", "eval.odys.test=http://127.0.0.1:65536", "eval.odys.test=http://127.0.0.1:1#f",
		"eval.odys.test=http://[fe80::1]:1", "eval.odys.test=127.0.0.1:1",
	} {
		if _, err := ParseRoute(s); !errors.Is(err, ErrRoute) {
			t.Errorf("%q accepted: %v", s, err)
		}
	}
	if _, err := ParseRoute("eval.odys.test=http://10.0.0.1:1"); !errors.Is(err, ErrBackendNotLoopback) {
		t.Errorf("non-loopback backend: %v", err)
	}
}

func route(t *testing.T, s string) Route {
	t.Helper()
	r, err := ParseRoute(s)
	if err != nil {
		t.Fatal(err)
	}

	return r
}

func TestCheckRoutes(t *testing.T) {
	a := route(t, "eval.odys.test=http://127.0.0.2:8741")
	b := route(t, "brain.odys.test=http://127.0.0.1:8740")
	if err := CheckRoutes([]Route{a, b}); err != nil {
		t.Error(err)
	}
	for name, rs := range map[string][]Route{
		"none":            {},
		"same host":       {a, route(t, "eval.odys.test=http://127.0.0.1:1")},
		"same backend":    {a, route(t, "other.odys.test=http://127.0.0.2:8741")},
		"default port":    {route(t, "a.test=http://127.0.0.1"), route(t, "b.test=http://127.0.0.1:80")},
		"hand-built bad":  {{Host: "a.test", Backend: &url.URL{Scheme: "http", Host: "10.0.0.1:1"}}},
		"hand-built nil":  {{Host: "a.test"}},
		"hand-built host": {{Host: "A.test", Backend: a.Backend}},
	} {
		if err := CheckRoutes(rs); !errors.Is(err, ErrRoute) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
}
