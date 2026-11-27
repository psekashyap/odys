package episodeharness_test

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/episodeharness"
	"github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// untouched asserts a rejected run touched nothing at all.
func untouched(t *testing.T, r *rig) {
	t.Helper()
	if calls := r.env.Calls(); len(calls) != 0 {
		t.Fatalf("environment stages ran: %v", calls)
	}
	if recs := r.journalRecords(); len(recs) != 0 {
		t.Fatalf("journal records: %+v", recs)
	}
	if dirs := r.episodeDirs(); len(dirs) != 0 {
		t.Fatalf("archives: %v", dirs)
	}
}

func TestContractVerifiedActuatorsAreRejectedUntilQualified(t *testing.T) {
	// The production registration: F1-F6 CONTRACT_VERIFIED, nothing QUALIFIED.
	for _, id := range allF {
		for name, sc := range map[string]episodeharness.Scenario{
			"E2": e2(t, id),
			"E5": e5(t, id),
		} {
			r := newRig(t)
			res, err := r.run(sc, "ep-0adm")
			if !errors.Is(err, fault.ErrQualificationRejected) || res.State != "" {
				t.Fatalf("%s with CONTRACT_VERIFIED %s: err %v state %s", name, id, err, res.State)
			}
			untouched(t, r)
		}
	}
	// A compound plan fails closed if any one fault is not QUALIFIED.
	for name, sc := range map[string]episodeharness.Scenario{"E3": e3(t, f1, f5), "E4": e4(t, f4, f2)} {
		r := newRig(t, sc.Plan.Faults[0].FaultID) // only the first is QUALIFIED
		if _, err := r.run(sc, "ep-0adm-mixed"); !errors.Is(err, fault.ErrQualificationRejected) {
			t.Fatalf("%s with one unqualified fault: %v", name, err)
		}
		untouched(t, r)
	}
}

func TestUnverifiedActuatorsAreNotSelectableByEpisodePlan(t *testing.T) {
	r := newRig(t, allF...)
	for _, id := range unverified {
		d, err := r.reg.Descriptor(id)
		if err != nil || d.Qualification != fault.ImplementedUnverified {
			t.Fatalf("%s descriptor %+v %v", id, d, err)
		}
		plan := episode.EpisodePlan{
			ID: "ep-0unv", Arm: episode.ArmFaulted, ObservationWindow: 12 * time.Minute,
			Traffic: trafficprofile.Profile{Kind: trafficprofile.Normal, BaseRPS: 10},
			Faults:  []episode.FaultSchedule{{FaultID: id, Offset: time.Minute, TTL: time.Minute, Expected: episode.ExpectedRequired}},
		}
		if _, err := r.reg.AdmitPlan(plan); !errors.Is(err, fault.ErrQualificationRejected) {
			t.Fatalf("AdmitPlan admitted %s: %v", id, err)
		}
		if _, err := r.reg.SelectForEpisode(id); !errors.Is(err, fault.ErrQualificationRejected) {
			t.Fatalf("SelectForEpisode admitted %s: %v", id, err)
		}
		// A hand-built scenario naming it never runs: it is refused as an
		// invalid scenario or, when well-formed, at admission.
		sc := e2(t, f5)
		sc.Plan.Faults[0].FaultID = id
		sc.Faults[0].FaultID = id
		if _, err := r.run(sc, "ep-0unv"); !errors.Is(err, episodeharness.ErrInvalidScenario) && !errors.Is(err, fault.ErrQualificationRejected) {
			t.Fatalf("run with %s: %v", id, err)
		}
	}
	untouched(t, r)
}

func TestQualificationPathsStaySeparate(t *testing.T) {
	r := newRig(t)
	// Exact-ID qualification harness: CONTRACT_VERIFIED resolves ...
	if _, err := r.reg.ResolveForQualification(f5); err != nil {
		t.Fatal(err)
	}
	// ... while the same actuator is refused by the episode path.
	if _, err := r.run(e2(t, f5), "ep-0sep"); !errors.Is(err, fault.ErrQualificationRejected) {
		t.Fatalf("episode path admitted a CONTRACT_VERIFIED actuator: %v", err)
	}
	// Provider qualification resolves an unverified actuator only with the
	// exact opt-in, and never through the ordinary qualification harness.
	kafka := actuator.ActuatorKafkaConsumerSlowdown
	optIn, err := fault.NewOperatorOptIn("operator.test", kafka)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.reg.ResolveForProviderQualification(kafka, optIn); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reg.ResolveForQualification(kafka); !errors.Is(err, fault.ErrQualificationRejected) {
		t.Fatalf("qualification harness resolved %s: %v", kafka, err)
	}
	if _, err := r.reg.SelectForEpisode(kafka); !errors.Is(err, fault.ErrQualificationRejected) {
		t.Fatalf("episode path resolved %s: %v", kafka, err)
	}
	untouched(t, r)
}

func TestHealthyEpisodeNeedsNoActuatorAtAll(t *testing.T) {
	clock := harnesstest.NewScaledClock(scale)
	env := harnesstest.NewEnvironment(clock)
	r := newRigWith(t, clock, env, fault.NewRegistry()) // empty registry
	sc := e1(t)
	res, err := r.run(sc, "ep-0e1-empty")
	archived(t, r, sc, res, err)
}

func TestRunnerRejectsBadInput(t *testing.T) {
	r := newRig(t, f5)
	if _, err := (episodeharness.Runner{}).Run(context.Background(), e1(t), episodeharness.RunInput{EpisodeID: "ep-x"}); !errors.Is(err, episodeharness.ErrRunner) {
		t.Fatalf("empty runner: %v", err)
	}
	if _, err := r.run(e1(t), "bad id/with slash"); !errors.Is(err, episodeharness.ErrRunner) {
		t.Fatalf("bad episode id: %v", err)
	}
	untouched(t, r)
}

// ---- structural pins ----

func parseDir(t *testing.T, dir string) map[string]*ast.File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	out := map[string]*ast.File{}
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(dir, n), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Join(dir, n)] = f
	}

	return out
}

// TestHarnessHasNoAdmissionBackdoor pins that no harness source (including
// the fake environment) can register, qualify or resolve an actuator outside
// the EPISODE_PLAN gate. Its only registry calls are AdmitPlan and
// SelectForEpisode.
func TestHarnessHasNoAdmissionBackdoor(t *testing.T) {
	banned := map[string]bool{
		"Register": true, "RegisterAll": true, "RegisterUnverified": true, "Registrations": false,
		"Qualified": true, "ContractVerified": true, "ImplementedUnverified": true,
		"ResolveForQualification": true, "ResolveForProviderQualification": true,
		"NewOperatorOptIn": true, "OperatorOptIn": true, "Qualify": true, "QualifyProviderUnverified": true,
		"NewRegistry": true, "Descriptor": false,
	}
	files := parseDir(t, ".")
	for p, f := range parseDir(t, "harnesstest") {
		files[p] = f
	}
	if len(files) < 6 {
		t.Fatalf("parsed %d files", len(files))
	}
	for name, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if banned[n.Sel.Name] {
					t.Errorf("%s uses %s", name, n.Sel.Name)
				}
			case *ast.Ident:
				if banned[n.Name] {
					t.Errorf("%s names %s", name, n.Name)
				}
			}

			return true
		})
	}
}

// TestHarnessTestIsImportedByTestsOnly pins that the fake environment is
// never linked into a command or production package.
func TestHarnessTestIsImportedByTestsOnly(t *testing.T) {
	const pkg = "github.com/psekashyap/odys/arena/internal/episodeharness/harnesstest"
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			if v, _ := strconv.Unquote(imp.Path.Value); v == pkg {
				t.Errorf("%s imports harnesstest", p)
			}
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
