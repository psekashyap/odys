package qualification_test

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/episodestore"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

var (
	f1, f2, f5 = actuator.ActuatorPodCrash, actuator.ActuatorServiceLatency, actuator.ActuatorRedisLatency

	binding = qualification.Binding{
		Build: qualification.BuildIdentity{ExecutableSHA256: strings.Repeat("ab", 32), GoVersion: "go1.22.12",
			VCSRevision: strings.Repeat("c", 40)},
		Environment: qualification.EnvironmentIdentity{KubeContext: "kind-arena", ClusterUID: "5e5e0001-0000-4000-8000-5e5e00000001"},
	}
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// run is the existing fake-backed exact-ID qualification harness
// (actuator.Qualify / QualifyProviderUnverified over provider.Fake). pass
// controls whether traffic reaches the target, i.e. whether the run passes.
func run(t *testing.T, id string, pass bool) actuator.QualificationReport {
	t.Helper()
	c := &clock{t: time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)}
	f := provider.NewFake(c.now)
	var kind provider.Kind
	unverified := false
	for _, r := range actuator.Registrations() {
		if r.Definition.ID == id {
			kind = r.Definition.Requirements.Provider
		}
	}
	for _, r := range actuator.UnverifiedRegistrations() {
		if r.Definition.ID == id {
			kind, unverified = r.Definition.Requirements.Provider, true
		}
	}
	ref := provider.Ref("target/" + strings.ToLower(id))
	if err := f.AddTarget(ref, kind); err != nil {
		t.Fatal(err)
	}
	reg := fault.NewRegistry()
	env := actuator.Env{Resolver: f, Now: c.now}
	if err := actuator.RegisterAll(reg, env); err != nil {
		t.Fatal(err)
	}
	if err := actuator.RegisterUnverified(reg, env); err != nil {
		t.Fatal(err)
	}
	qenv := actuator.QualificationEnv{Registry: reg, Resolver: f, Ref: ref, Now: c.now, EpisodeID: "ep-qualify",
		Traffic: func(context.Context, actuator.Phase) error {
			if pass {
				f.Exercise(ref, 5)
			}
			c.add(time.Second)

			return nil
		}}
	var rep actuator.QualificationReport
	var err error
	if unverified {
		optIn, oerr := fault.NewOperatorOptIn("operator.test", id)
		if oerr != nil {
			t.Fatal(oerr)
		}
		rep, err = actuator.QualifyProviderUnverified(context.Background(), id, optIn, qenv)
	} else {
		rep, err = actuator.Qualify(context.Background(), id, qenv)
	}
	if pass && (err != nil || !rep.Passed) {
		t.Fatalf("%s: %v", id, err)
	}

	return rep
}

func issue(t *testing.T, id string) qualification.Receipt {
	t.Helper()
	att, ok := run(t, id, true).Attestation()
	if !ok {
		t.Fatalf("%s: passed run has no attestation", id)
	}
	r, err := qualification.Issue(att, binding, time.Date(2026, 9, 2, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}

	return r
}

func store(t *testing.T) (*qualification.Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := qualification.OpenStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	return s, dir
}

func record(t *testing.T, s *qualification.Store, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := s.Record(issue(t, id)); err != nil {
			t.Fatal(err)
		}
	}
}

func load(t *testing.T, s *qualification.Store, b qualification.Binding) qualification.Loaded {
	t.Helper()
	l, err := s.Load(b)
	if err != nil {
		t.Fatal(err)
	}

	return l
}

func rejectedWith(l qualification.Loaded, target error) bool {
	for _, r := range l.Rejected {
		if errors.Is(r.Reason, target) {
			return true
		}
	}

	return false
}

func TestPassedQualificationIssuesAValidReceipt(t *testing.T) {
	s, dir := store(t)
	var ids []string
	for _, r := range actuator.Registrations() {
		ids = append(ids, r.Definition.ID)
	}
	record(t, s, ids...)
	l := load(t, s, binding)
	if got := l.QualifiedIDs(); strings.Join(got, ",") != strings.Join(sortedCopy(ids), ",") || len(l.Rejected) != 0 {
		t.Fatalf("qualified %v rejected %+v", got, l.Rejected)
	}
	b, err := os.ReadFile(filepath.Join(dir, f5+".json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"result": "QUALIFIED"`, `"definition_sha256"`, `"executable_sha256"`, `"cluster_uid"`,
		`"name": "verify_recovery"`, `"status": "RECOVERED"`} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("receipt lacks %s", want)
		}
	}
	if r, ok := l.Qualified[f5]; !ok || r.Binding() != binding || r.ActuatorID() != f5 {
		t.Fatalf("receipt %+v", r)
	}
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}

	return out
}

func TestFailedQualificationCreatesNoQualifiedEntry(t *testing.T) {
	rep := run(t, f5, false)
	if rep.Passed {
		t.Fatal("run without traffic passed")
	}
	if _, ok := rep.Attestation(); ok {
		t.Fatal("failed run carries an attestation")
	}
	if _, err := qualification.Issue(actuator.Attestation{}, binding, time.Now()); !errors.Is(err, qualification.ErrNotIssued) {
		t.Fatalf("zero attestation issued: %v", err)
	}
	if err := (&qualification.Store{}).Record(qualification.Receipt{}); !errors.Is(err, qualification.ErrNotIssued) {
		t.Fatalf("zero receipt recorded: %v", err)
	}
	s, _ := store(t)
	reg, l, err := qualification.NewEpisodeRegistry(s, binding, actuator.Env{Resolver: provider.NewFake(time.Now), Now: time.Now})
	if err != nil || len(l.Qualified) != 0 || len(reg.QualifiedIDs()) != 0 {
		t.Fatalf("empty store qualified %v: %v", reg.QualifiedIDs(), err)
	}
}

// rewrite writes a copy of src's receipt bytes, edited by fn, under name.
func rewrite(t *testing.T, dir, src, name string, fn func(string) string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, src+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(fn(string(b))), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestUnknownAndForgedProviderReceiptsCannotQualify(t *testing.T) {
	// A passed provider-qualification run (operator opt-in gate) carries an
	// attestation; a failed one does not.
	for _, r := range actuator.UnverifiedRegistrations() {
		if rep := run(t, r.Definition.ID, true); !rep.Passed {
			t.Fatalf("%s did not pass on the fake", r.Definition.ID)
		} else if att, ok := rep.Attestation(); !ok || att.ActuatorID() != r.Definition.ID {
			t.Fatalf("%s passed without its own attestation", r.Definition.ID)
		}
		if _, ok := run(t, r.Definition.ID, false).Attestation(); ok {
			t.Fatalf("%s failed run carries an attestation", r.Definition.ID)
		}
	}
	// Forged artifacts naming them (an F5 receipt relabelled: wrong
	// definition, provider and evidence) or an unknown ID are rejected.
	s, dir := store(t)
	record(t, s, f5)
	for _, id := range []string{"F-UNKNOWN-ACTUATOR", actuator.ActuatorKafkaConsumerSlowdown, actuator.ActuatorRabbitConsumerSlowdown, actuator.ActuatorMinIOLatency} {
		rewrite(t, dir, f5, id+".json", func(b string) string {
			return strings.Replace(b, `"actuator_id": "`+f5+`"`, `"actuator_id": "`+id+`"`, 1)
		})
	}
	l := load(t, s, binding)
	if got := l.QualifiedIDs(); len(got) != 1 || got[0] != f5 || len(l.Rejected) != 4 ||
		!rejectedWith(l, qualification.ErrNotQualifiable) || !rejectedWith(l, qualification.ErrInvalidReceipt) {
		t.Fatalf("qualified %v rejected %+v", got, l.Rejected)
	}
}

func TestReceiptForOneActuatorNeverQualifiesAnother(t *testing.T) {
	s, dir := store(t)
	record(t, s, f1)
	// Same receipt filed under F2's name.
	rewrite(t, dir, f1, f2+".json", func(b string) string { return b })
	l := load(t, s, binding)
	if _, ok := l.Qualified[f2]; ok || !rejectedWith(l, qualification.ErrInvalidReceipt) {
		t.Fatalf("F1 receipt qualified F2: %v %+v", l.QualifiedIDs(), l.Rejected)
	}
	// Relabelled to F2 inside: F1's definition, evidence and target do not match F2.
	if err := os.Remove(filepath.Join(dir, f2+".json")); err != nil {
		t.Fatal(err)
	}
	rewrite(t, dir, f1, f2+".json", func(b string) string { return strings.ReplaceAll(b, f1, f2) })
	l = load(t, s, binding)
	if _, ok := l.Qualified[f2]; ok || len(l.Rejected) != 1 {
		t.Fatalf("relabelled F1 receipt qualified F2: %v %+v", l.QualifiedIDs(), l.Rejected)
	}
	if _, ok := l.Qualified[f1]; !ok {
		t.Fatal("F1 lost its own qualification")
	}
}

func TestDuplicateIsIdempotentAndConflictIsRefused(t *testing.T) {
	s, dir := store(t)
	r := issue(t, f5)
	if err := s.Record(r); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, f5+".json"))
	if err := s.Record(r); err != nil {
		t.Fatalf("identical receipt: %v", err)
	}
	// A second, different passing run for the same actuator conflicts.
	att, _ := run(t, f5, true).Attestation()
	other, err := qualification.Issue(att, binding, time.Date(2026, 9, 3, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Record(other); !errors.Is(err, qualification.ErrConflictingReceipt) {
		t.Fatalf("conflicting receipt: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, f5+".json"))
	if !bytes.Equal(before, after) {
		t.Fatal("a refused receipt changed the artifact")
	}
}

func TestMismatchedBindingIsRejected(t *testing.T) {
	s, _ := store(t)
	record(t, s, f5)
	for name, mutate := range map[string]func(*qualification.Binding){
		"other binary":  func(b *qualification.Binding) { b.Build.ExecutableSHA256 = strings.Repeat("cd", 32) },
		"other cluster": func(b *qualification.Binding) { b.Environment.ClusterUID = "11111111-2222-3333-4444-555555555555" },
		"other context": func(b *qualification.Binding) { b.Environment.KubeContext = "kind-other" },
		"other source":  func(b *qualification.Binding) { b.Build.VCSRevision = strings.Repeat("d", 40) },
	} {
		b := binding
		mutate(&b)
		l := load(t, s, b)
		if len(l.Qualified) != 0 || !rejectedWith(l, qualification.ErrBindingMismatch) {
			t.Errorf("%s: qualified %v", name, l.QualifiedIDs())
		}
	}
}

func TestTamperedReceiptsAreRejected(t *testing.T) {
	for name, edit := range map[string]func(string) string{
		"status": func(b string) string {
			return strings.Replace(b, `"status": "OBSERVED"`, `"status": "NOT_OBSERVED"`, 1)
		},
		"result":        func(b string) string { return strings.Replace(b, `"result": "QUALIFIED"`, `"result": "FAILED"`, 1) },
		"non-canonical": func(b string) string { return strings.Replace(b, "{\n", "{ \n", 1) },
		"evidence key": func(b string) string {
			return strings.Replace(b, `"idempotency_key": "ep-qualify/`, `"idempotency_key": "ep-other/`, 1)
		},
		"definition": func(b string) string {
			return strings.Replace(b, `"recovery_mode": "TARGET_NATIVE_TTL"`, `"recovery_mode": "CONTROLLER_RECONCILE"`, 1)
		},
		"param bound":   func(b string) string { return strings.Replace(b, `"value": 1`, `"value": 999999`, 1) },
		"unknown field": func(b string) string { return strings.Replace(b, "{\n", "{\n  \"qualified_by\": \"operator\",\n", 1) },
		"dropped step": func(b string) string {
			i := strings.Index(b, `    {`+"\n"+`      "name": "recover"`)
			return b[:i] + b[strings.Index(b[i:], "},\n")+i+3:]
		},
		"schema version": func(b string) string { return strings.Replace(b, "receipt.v1", "receipt.v2", 1) },
	} {
		s, dir := store(t)
		record(t, s, f5)
		path := filepath.Join(dir, f5+".json")
		b, _ := os.ReadFile(path)
		edited := edit(string(b))
		if edited == string(b) {
			t.Fatalf("%s: edit did not apply", name)
		}
		if err := os.WriteFile(path, []byte(edited), 0o600); err != nil {
			t.Fatal(err)
		}
		if l := load(t, s, binding); len(l.Qualified) != 0 || len(l.Rejected) != 1 {
			t.Errorf("%s: qualified %v", name, l.QualifiedIDs())
		}
	}
}

func faultedPlan(id string) episode.EpisodePlan {
	return episode.EpisodePlan{
		ID: "ep-gateb", Arm: episode.ArmFaulted, ObservationWindow: 12 * time.Minute,
		Traffic: trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10},
		Faults:  []episode.FaultSchedule{{FaultID: id, Offset: time.Minute, TTL: time.Minute, Expected: episode.ExpectedRequired}},
	}
}

func TestGateBRegistryAdmitsOnlyPassedActuatorsAndDeletionRevokes(t *testing.T) {
	s, dir := store(t)
	record(t, s, f1, f5)
	env := actuator.Env{Resolver: provider.NewFake(time.Now), Now: time.Now}
	reg, _, err := qualification.NewEpisodeRegistry(s, binding, env)
	if err != nil {
		t.Fatal(err)
	}
	if got := reg.QualifiedIDs(); strings.Join(got, ",") != f1+","+f5 {
		t.Fatalf("QUALIFIED %v", got)
	}
	// Normal CP3 admission, unchanged: QUALIFIED only.
	if _, err := reg.AdmitPlan(faultedPlan(f5)); err != nil {
		t.Fatalf("qualified F5 refused: %v", err)
	}
	for _, id := range []string{f2, actuator.ActuatorKafkaConsumerSlowdown} {
		if _, err := reg.AdmitPlan(faultedPlan(id)); !errors.Is(err, fault.ErrQualificationRejected) {
			t.Fatalf("%s admitted: %v", id, err)
		}
	}
	if d, _ := reg.Descriptor(actuator.ActuatorMinIOLatency); d.Qualification != fault.ImplementedUnverified {
		t.Fatalf("CP4B state %s", d.Qualification)
	}

	// Deleting the artifact revokes the qualification.
	if err := os.Remove(filepath.Join(dir, f5+".json")); err != nil {
		t.Fatal(err)
	}
	reg, _, err = qualification.NewEpisodeRegistry(s, binding, env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.AdmitPlan(faultedPlan(f5)); !errors.Is(err, fault.ErrQualificationRejected) {
		t.Fatalf("F5 still admitted after its receipt was deleted: %v", err)
	}
	if d, _ := reg.Descriptor(f5); d.Qualification != fault.ContractVerified {
		t.Fatalf("F5 state %s", d.Qualification)
	}
}

// Gate A receipts feed the unchanged Gate B episode path: the harness runs
// E2 with the registry built from receipts, and refuses an actuator that has
// none.
func TestReceiptRegistryDrivesTheEpisodeHarness(t *testing.T) {
	s, _ := store(t)
	record(t, s, f5)
	clock := harnesstest.NewScaledClock(250)
	henv := harnesstest.NewEnvironment(clock)
	reg, _, err := qualification.NewEpisodeRegistry(s, binding, actuator.Env{Resolver: henv.Resolver(), Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	journal, err := controlstate.NewFSStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := episodestore.NewLocalStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	runner := episodeharness.Runner{Registry: reg, Journal: journal, Store: archive, Env: henv, Clock: clock}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	sc, err := episodeharness.NewE2(harnesstest.Choice(f5))
	if err != nil {
		t.Fatal(err)
	}
	res, err := runner.Run(ctx, sc, episodeharness.RunInput{EpisodeID: "ep-gateb-0001", EpisodeSeed: 1})
	if err != nil || !res.Finalized() {
		t.Fatalf("E2 with a receipted actuator: %v", err)
	}
	if err := episodeharness.Verify(archive, sc, res); err != nil {
		t.Fatal(err)
	}
	sc2, err := episodeharness.NewE2(harnesstest.Choice(f2))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Run(ctx, sc2, episodeharness.RunInput{EpisodeID: "ep-gateb-0002", EpisodeSeed: 1}); !errors.Is(err, fault.ErrQualificationRejected) {
		t.Fatalf("E2 with an unreceipted actuator: %v", err)
	}
}

// TestNoOtherPathRegistersQualified pins that, in all non-test source, only
// the CP3 registry itself and NewEpisodeRegistry name the QUALIFIED state.
// There is no flag, list or command that promotes an actuator by name.
func TestNoOtherPathRegistersQualified(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	allowed := map[string]bool{
		filepath.Join(root, "internal", "fault", "registry.go"):               true,
		filepath.Join(root, "internal", "fault", "qualification", "store.go"): true,
	}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			var name string
			switch n := n.(type) {
			case *ast.SelectorExpr:
				name = n.Sel.Name
			case *ast.Ident:
				name = n.Name
			}
			if name == "Qualified" && !allowed[p] {
				t.Errorf("%s names the QUALIFIED state", p)
			}

			return true
		})

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
