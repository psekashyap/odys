package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

func testDeps(t *testing.T, resolverCalled *bool) deps {
	return deps{
		getenv: func(string) string { return "" },
		build: func() (qualification.BuildIdentity, error) {
			return qualification.BuildIdentity{ExecutableSHA256: strings.Repeat("ab", 32), GoVersion: "go1.22.12"}, nil
		},
		resolver: func(getenv func(string) string) (*live.Resolver, error) {
			*resolverCalled = true

			return live.NewResolverFromEnv(getenv)
		},
		timeout: time.Minute,
	}
}

func invoke(t *testing.T, d deps, args ...string) (int, string, string) {
	t.Helper()
	var o, e bytes.Buffer
	code := run(args, &o, &e, d)

	return code, o.String(), e.String()
}

func TestOnlyTheThreeGateCommandsExist(t *testing.T) {
	var called bool
	for _, args := range [][]string{nil, {"qualify"}, {"qualify", actuator.ActuatorRedisLatency}, {"qualified"},
		{"record", "F-REDIS-LATENCY", "dir"}, {"promote", "F-REDIS-LATENCY"}, {"write-receipt", "x", "y"},
		{"qualify", "F-REDIS-LATENCY", "dir", "--force"},
		// Gate B takes a scenario, a receipt directory, a fresh episode id
		// and a seed; anything shorter is not a run.
		{"run"}, {"run", "E1"}, {"run", "E1", "dir"}, {"run", "E1", "dir", "ep-1"},
		{"run-all", "dir", "ep-1", "1"}} {
		if code, out, _ := invoke(t, testDeps(t, &called), args...); code != exitUsage || out != "" {
			t.Errorf("%v: exit %d stdout %q", args, code, out)
		}
	}
	if called {
		t.Fatal("a bad command line reached the live environment")
	}
}

func TestQualifyRefusesNonProvisionalIDsBeforeTouchingAnything(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "receipts")
	for _, id := range []string{"F-UNKNOWN", "f-redis-latency"} {
		var called bool
		code, out, errOut := invoke(t, testDeps(t, &called), "qualify", id, dir)
		if code != exitUsage || out != "" || !strings.Contains(errOut, "not an F1-F6 or provider actuator") || called {
			t.Errorf("%s: exit %d stdout %q stderr %q resolver %v", id, code, out, errOut, called)
		}
	}
	// A provider actuator is refused without the operator's explicit opt-in,
	// before anything is touched.
	for _, id := range []string{actuator.ActuatorKafkaConsumerSlowdown, actuator.ActuatorRabbitConsumerSlowdown,
		actuator.ActuatorMinIOLatency} {
		var called bool
		code, out, errOut := invoke(t, testDeps(t, &called), "qualify", id, dir)
		if code != exitUsage || out != "" || !strings.Contains(errOut, EnvProviderOperator) || called {
			t.Errorf("%s: exit %d stdout %q stderr %q resolver %v", id, code, out, errOut, called)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("receipt directory created for a refused actuator")
	}
}

func TestUnconfiguredGateWritesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "receipts")
	for _, args := range [][]string{{"qualify", actuator.ActuatorPodCrash, dir}, {"qualified", dir}} {
		var called bool
		code, out, errOut := invoke(t, testDeps(t, &called), args...)
		if code != exitUsage || out != "" || !strings.Contains(errOut, "not_configured") || !called {
			t.Errorf("%v: exit %d stdout %q stderr %q", args, code, out, errOut)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("receipt directory created without configuration")
	}

	var called bool
	d := testDeps(t, &called)
	d.build = func() (qualification.BuildIdentity, error) {
		return qualification.BuildIdentity{}, errors.New("no build info")
	}
	if code, _, _ := invoke(t, d, "qualify", actuator.ActuatorPodCrash, dir); code != exitFailed || called {
		t.Fatalf("missing build identity: exit %d resolver %v", code, called)
	}
}

func TestCurrentBuildIsTheExecutableDigest(t *testing.T) {
	b, err := qualification.CurrentBuild()
	if err != nil {
		t.Fatal(err)
	}
	if len(b.ExecutableSHA256) != 64 || !strings.HasPrefix(b.GoVersion, "go") {
		t.Fatalf("build identity %+v", b)
	}
}

// The command writes receipts only through live.RecordQualification /
// live.RecordProviderQualification and builds registries only through
// qualification.NewEpisodeRegistry. Its only opt-in is the operator's own
// ARENA_PROVIDER_QUALIFY_OPERATOR, passed to RecordProviderQualification.
func TestCommandHasNoReceiptOrQualificationShortcut(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			switch s.Sel.Name {
			case "Issue", "Record", "Register", "RegisterAll", "Qualified", "WriteFile", "Publish", "ResolveForQualification",
				"ResolveForProviderQualification", "Qualify", "QualifyProviderUnverified":
				t.Errorf("command uses %s", s.Sel.Name)
			}
		}

		return true
	})
}
