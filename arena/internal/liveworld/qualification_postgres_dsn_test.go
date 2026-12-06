package liveworld

import (
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// D7A-GATEA-PG-001: the Gate-A DSN must address the local forwarded
// endpoint exactly, keeping the world's credentials, database and query.
func TestD7AGateAForwardedPostgresDSN(t *testing.T) {
	canonical, err := url.Parse(worldgen.PostgresDSN("ds-001"))
	if err != nil {
		t.Fatal(err)
	}
	for forwarded, want := range map[string]struct {
		host     string
		port     uint16
		hostPort string
	}{
		"http://127.0.0.1:33845": {"127.0.0.1", 33845, "127.0.0.1:33845"},
		"http://localhost:40001": {"localhost", 40001, "localhost:40001"},
		"http://[::1]:40002":     {"::1", 40002, "[::1]:40002"},
		"http://127.0.0.1:5432":  {"127.0.0.1", 5432, "127.0.0.1:5432"},
	} {
		t.Run(forwarded, func(t *testing.T) {
			dsn, err := gateAForwardedPostgresDSN(forwarded)
			if err != nil {
				t.Fatal(err)
			}
			u, err := url.Parse(dsn)
			if err != nil {
				t.Fatal(err)
			}
			if u.Host != want.hostPort || u.Scheme != canonical.Scheme || u.User.String() != canonical.User.String() ||
				u.Path != canonical.Path || u.RawQuery != canonical.RawQuery {
				t.Fatalf("dsn %s does not keep canonical semantics of %s at %s", dsn, canonical, want.hostPort)
			}
			if want.port != 5432 && strings.Contains(dsn, ":5432") {
				t.Fatalf("in-cluster port appended: %s", dsn)
			}
			cfg, err := pgconn.ParseConfig(dsn)
			if err != nil {
				t.Fatalf("pgx refuses %s: %v", dsn, err)
			}
			if cfg.Host != want.host || cfg.Port != want.port || cfg.Database != "arena" || cfg.User != "arena" {
				t.Fatalf("pgx parsed %s as %s:%d/%s user %s", dsn, cfg.Host, cfg.Port, cfg.Database, cfg.User)
			}
		})
	}
}

func TestD7AGateAForwardedPostgresDSNRejectsMalformedEndpoints(t *testing.T) {
	for _, forwarded := range []string{"", "http://", "http://127.0.0.1", "http://127.0.0.1:", "http://127.0.0.1:0", "http://127.0.0.1:65536",
		"http://127.0.0.1:abc", "http://127.0.0.1:33845:5432", "127.0.0.1:33845", "http://:33845", "::not a url"} {
		if dsn, err := gateAForwardedPostgresDSN(forwarded); err == nil {
			t.Fatalf("malformed endpoint %q accepted as %s", forwarded, dsn)
		}
	}
}

// Ordinary (non-Gate-A) callers keep the in-cluster service DSN unchanged.
func TestD7APostgresDSNForInClusterCallersUnchanged(t *testing.T) {
	if got := worldgen.PostgresDSN("ds-001"); got != "postgres://arena:arena@ds-001:5432/arena?sslmode=disable" {
		t.Fatalf("in-cluster DSN changed: %s", got)
	}
	if got := worldgen.PostgresDSN("10.244.1.7"); got != "postgres://arena:arena@10.244.1.7:5432/arena?sslmode=disable" {
		t.Fatalf("pod-IP DSN changed: %s", got)
	}
}
