package live

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

var testBuild = qualification.BuildIdentity{
	ExecutableSHA256: strings.Repeat("ab", 32), GoVersion: "go1.22.12", VCSRevision: strings.Repeat("c", 40),
}

func testBinding() qualification.Binding {
	return qualification.Binding{Build: testBuild,
		Environment: qualification.EnvironmentIdentity{KubeContext: "kind-arena-test", ClusterUID: testClusterUID}}
}

func receiptStore(t *testing.T) (*qualification.Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := qualification.OpenStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	return s, dir
}

func files(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}

	return out
}

// The Gate A path over the real Resolver (only kubectl and pgx simulated)
// records a receipt for every F1-F6 actuator whose harness passed, bound to
// the environment it observed, and the Gate B loader keeps exactly those.
func TestRecordQualificationRecordsEveryPassedActuator(t *testing.T) {
	store, dir := receiptStore(t)
	for _, id := range allActuators {
		w := newWorld()
		rep, err := RecordQualification(context.Background(), id, w.resolver(), store, testBuild)
		if err != nil || !rep.Passed {
			t.Fatalf("%s: %v %+v", id, err, rep)
		}
	}
	if got := files(t, dir); len(got) != len(allActuators) {
		t.Fatalf("receipts %v", got)
	}
	loaded, err := store.Load(testBinding())
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Qualified) != len(allActuators) || len(loaded.Rejected) != 0 {
		t.Fatalf("qualified %v rejected %+v", loaded.QualifiedIDs(), loaded.Rejected)
	}
	for _, name := range files(t, dir) {
		b, err := os.ReadFile(dir + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"dsn-supplied-by-environment", "ARENA_PG_DSN_TEST", "password", "token", "secret"} {
			if strings.Contains(strings.ToLower(string(b)), strings.ToLower(secret)) {
				t.Fatalf("%s holds %q", name, secret)
			}
		}
	}
}

func TestRecordQualificationRecordsNothingUnlessEveryStepPassed(t *testing.T) {
	store, dir := receiptStore(t)

	// Runtime control disabled: F2 is unreachable, the run fails.
	w := newWorld()
	w.k.disableControl()
	if rep, err := RecordQualification(context.Background(), actuator.ActuatorServiceLatency, w.resolver(), store, testBuild); err == nil || rep.Passed {
		t.Fatalf("failed run recorded: %v %+v", err, rep)
	}

	// An IMPLEMENTED_UNVERIFIED actuator cannot reach the Gate A path.
	w = newWorld()
	if _, err := RecordQualification(context.Background(), actuator.ActuatorRabbitConsumerSlowdown, w.resolver(), store, testBuild); err == nil {
		t.Fatal("CP4B actuator recorded")
	}

	// No readable cluster identity: nothing runs, nothing is recorded.
	w = newWorld()
	w.k.clusterUID = ""
	if _, err := RecordQualification(context.Background(), actuator.ActuatorPodCrash, w.resolver(), store, testBuild); err == nil {
		t.Fatal("recorded without an environment identity")
	}
	if calls := w.k.countCalls("delete pod"); calls != 0 {
		t.Fatalf("qualification ran without an environment identity (%d deletes)", calls)
	}

	if got := files(t, dir); len(got) != 0 {
		t.Fatalf("receipts written: %v", got)
	}
}
