package episodestore

// R2 review R2-3: every reference to a 5 s archive member, its plane
// constant or one of its accessors, anywhere in a non-test Go file under
// arena/, must sit in an allowlisted declaration. The scan walks every node
// of every file (package-level function literals, method values, constants,
// struct fields and string literals included), not only call expressions in
// function bodies.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// r2Scan5sNames are the identifiers that name a 5 s member, its plane or an
// accessor (declarations and uses, qualified or not).
var r2Scan5sNames = map[string]bool{
	// members and the plane constant
	"EntryBrainView5s": true, "EntryObsBrainMetrics5s": true, "PlaneBrainMetrics5s": true, "brain5sEntry": true,
	// the raw record's bytes on the write side
	"BrainMetrics5s": true,
	// accessors and readers
	"BrainView5sJSON": true, "AuthorizedBrainView5sJSON": true, "VerifyBrainView5s": true, "ArchivedBrainView5s": true,
	"ReadBrainView5s": true, "ReadBrainView5sForRecord": true, "Plane5sAuthorizationOf": true, "readBrainMember": true,
}

// r2Scan5sLiteral reports a string literal naming a 5 s member.
func r2Scan5sLiteral(v string) bool {
	return strings.Contains(v, "brainview-5s") || strings.Contains(v, "brain-metrics-5s")
}

// r2Scan5s returns "<file> <declaration> <name>" for every reference under
// root (test files, testdata and vendor excluded).
func r2Scan5s(t *testing.T, root string) map[string]bool {
	t.Helper()
	got := map[string]bool{}
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if n := info.Name(); n == "testdata" || n == "vendor" || (strings.HasPrefix(n, ".") && len(n) > 1 && n != "..") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		for _, d := range f.Decls {
			decl := r2DeclName(d)
			ast.Inspect(d, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.Ident:
					if r2Scan5sNames[x.Name] {
						got[rel+" "+decl+" "+x.Name] = true
					}
				case *ast.BasicLit:
					if x.Kind == token.STRING && r2Scan5sLiteral(x.Value) {
						got[rel+" "+decl+" "+x.Value] = true
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return got
}

func r2DeclName(d ast.Decl) string {
	switch x := d.(type) {
	case *ast.FuncDecl:
		if x.Recv != nil && len(x.Recv.List) == 1 {
			typ := x.Recv.List[0].Type
			if s, ok := typ.(*ast.StarExpr); ok {
				typ = s.X
			}
			if id, ok := typ.(*ast.Ident); ok {
				return id.Name + "." + x.Name.Name
			}
		}
		return x.Name.Name
	case *ast.GenDecl:
		var names []string
		for _, s := range x.Specs {
			switch sp := s.(type) {
			case *ast.ValueSpec:
				for _, n := range sp.Names {
					names = append(names, n.Name)
				}
			case *ast.TypeSpec:
				names = append(names, sp.Name.Name)
			}
		}
		return x.Tok.String() + "(" + strings.Join(names, ",") + ")"
	}

	return "?"
}

// r2Scan5sAllowed is every reference in the tree, with its class.
var r2Scan5sAllowed = map[string]string{
	"cmd/arena-gate/brain_live.go liveDirSink.WriteLiveViews \"live-%04d.brainview-5s.json\"":                                                            "live lane file name (odys-live-v1): the write-once name of a live BRAIN_5S view built in memory from the live read; not an archive member, nothing is read from the archive",
	"cmd/arena-gate/dataset.go bundleVerifier \"brainview-5s: %w\"":                                                                                      "record-authorized (corpus bundle verifier)",
	"cmd/arena-gate/dataset.go bundleVerifier AuthorizedBrainView5sJSON":                                                                                 "record-authorized (corpus bundle verifier)",
	"cmd/arena-gate/dataset_dual_cadence.go brainView5sDigest \"brainview-5s withheld: \"":                                                               "pre-record authorization (dataset admission)",
	"cmd/arena-gate/dataset_dual_cadence.go brainView5sDigest \"brainview-5s withheld: keys: \"":                                                         "pre-record authorization (dataset admission)",
	"cmd/arena-gate/dataset_dual_cadence.go brainView5sDigest \"brainview-5s withheld: privileged values or forbidden keys in the 5 s view\"":            "pre-record authorization (dataset admission)",
	"cmd/arena-gate/dataset_dual_cadence.go brainView5sDigest ArchivedBrainView5s":                                                                       "pre-record authorization (dataset admission)",
	"cmd/arena-gate/dataset_dual_cadence.go brainView5sRecordConsistent \"brainview-5s named without a brainview_5s_status\"":                            "record status rule (no view read)",
	"internal/brainexport/brainexport.go Plane5sAuthorizationOf Plane5sAuthorizationOf":                                                                  "Brain export: record-authorized",
	"internal/brainexport/brainexport.go ReadBrainView readBrainMember":                                                                                  "15 s view through the shared extractor",
	"internal/brainexport/brainexport.go ReadBrainView5s ReadBrainView5s":                                                                                "Brain export: record-authorized",
	"internal/brainexport/brainexport.go ReadBrainView5s brain5sEntry":                                                                                   "Brain export: record-authorized",
	"internal/brainexport/brainexport.go ReadBrainView5s readBrainMember":                                                                                "Brain export: record-authorized",
	"internal/brainexport/brainexport.go const(brainEntry,brain5sEntry,manifestEntry,classBrain,archiveSchema,markerSchema) \"brain/brainview-5s.json\"": "member name",
	"internal/brainexport/brainexport.go const(brainEntry,brain5sEntry,manifestEntry,classBrain,archiveSchema,markerSchema) brain5sEntry":                "member name",
	"internal/brainexport/brainexport.go readBrainMember brain5sEntry":                                                                                   "Brain export: record-authorized",
	"internal/brainexport/brainexport.go readBrainMember readBrainMember":                                                                                "Brain export: record-authorized",
	"internal/dataset/brainview5s.go ReadBrainView5sForRecord Plane5sAuthorizationOf":                                                                    "record-authorized (strict dataset record)",
	"internal/dataset/brainview5s.go ReadBrainView5sForRecord ReadBrainView5s":                                                                           "record-authorized (strict dataset record)",
	"internal/dataset/brainview5s.go ReadBrainView5sForRecord ReadBrainView5sForRecord":                                                                  "record-authorized (strict dataset record)",
	"internal/episodeharness/dual_cadence.go ArchivedBrainView5s ArchivedBrainView5s":                                                                    "pre-record authorization (evaluator-side verification)",
	"internal/episodeharness/dual_cadence.go ArchivedBrainView5s BrainView5sJSON":                                                                        "pre-record authorization (evaluator-side verification)",
	"internal/episodeharness/dual_cadence.go ArchivedBrainView5s VerifyBrainView5s":                                                                      "pre-record authorization (evaluator-side verification)",
	"internal/episodeharness/dual_cadence.go VerifyBrainView5s \"brain plane: brainview-5s present %v, raw record present %v\"":                          "pre-record authorization (evaluator-side verification)",
	"internal/episodeharness/dual_cadence.go VerifyBrainView5s BrainView5sJSON":                                                                          "pre-record authorization (evaluator-side verification)",
	"internal/episodeharness/dual_cadence.go VerifyBrainView5s PlaneBrainMetrics5s":                                                                      "pre-record authorization (evaluator-side verification)",
	"internal/episodeharness/dual_cadence.go VerifyBrainView5s VerifyBrainView5s":                                                                        "pre-record authorization (evaluator-side verification)",
	"internal/episodeharness/dual_cadence.go const(rawBrainMetrics5sSchema) \"arena.episodeharness.observation.brain-metrics-5s.v1\"":                    "pre-record authorization (evaluator-side verification)",
	"internal/episodeharness/dual_cadence.go verifyBrainPlane5s \"brain-metrics-5s: %w\"":                                                                "pre-record authorization (evaluator-side verification)",
	"internal/episodeharness/dual_cadence.go verifyBrainPlane5s \"brain-metrics-5s: schema %q profile %q\"":                                              "pre-record authorization (evaluator-side verification)",
	"internal/episodeharness/dual_cadence.go verifyBrainPlane5s \"brain-metrics-5s: the view's metric plane is not the projection of its raw record\"":   "pre-record authorization (evaluator-side verification)",
	"internal/episodeharness/dual_cadence.go verifyBrainPlane5s \"brain-metrics-5s: window is not the view's\"":                                          "pre-record authorization (evaluator-side verification)",
	"internal/episodeharness/runner.go episodeRun.execute BrainMetrics5s":                                                                                "writer (runner hands the raw record to the store)",
	"internal/episodestore/archive.go const(EntryManifest,EntryMeta,EntryBrainView,EntryTruth,EntryTruthSeal,EntryOutcome,EntryObsLogs,EntryObsMetrics,EntryObsTraces,EntryObsKubernet,EntryBrainView5s,EntryObsBrainMetrics5s) \"brain/brainview-5s.json\"":           "closed member table",
	"internal/episodestore/archive.go const(EntryManifest,EntryMeta,EntryBrainView,EntryTruth,EntryTruthSeal,EntryOutcome,EntryObsLogs,EntryObsMetrics,EntryObsTraces,EntryObsKubernet,EntryBrainView5s,EntryObsBrainMetrics5s) \"observation/brain-metrics-5s.json\"": "closed member table",
	"internal/episodestore/archive.go const(EntryManifest,EntryMeta,EntryBrainView,EntryTruth,EntryTruthSeal,EntryOutcome,EntryObsLogs,EntryObsMetrics,EntryObsTraces,EntryObsKubernet,EntryBrainView5s,EntryObsBrainMetrics5s) EntryBrainView5s":                      "closed member table",
	"internal/episodestore/archive.go const(EntryManifest,EntryMeta,EntryBrainView,EntryTruth,EntryTruthSeal,EntryOutcome,EntryObsLogs,EntryObsMetrics,EntryObsTraces,EntryObsKubernet,EntryBrainView5s,EntryObsBrainMetrics5s) EntryObsBrainMetrics5s":                "closed member table",
	"internal/episodestore/archive.go var(entryTable) EntryBrainView5s":                                                                                 "closed member table",
	"internal/episodestore/archive.go var(entryTable) EntryObsBrainMetrics5s":                                                                           "closed member table",
	"internal/episodestore/store.go const(PlaneLogs,PlaneMetrics,PlaneTraces,PlaneKubernetes,PlaneBrainMetrics5s) \"brain-metrics-5s\"":                 "plane table (evaluator Observation accessor)",
	"internal/episodestore/store.go const(PlaneLogs,PlaneMetrics,PlaneTraces,PlaneKubernetes,PlaneBrainMetrics5s) PlaneBrainMetrics5s":                  "plane table (evaluator Observation accessor)",
	"internal/episodestore/store.go retainForReaders EntryBrainView5s":                                                                                  "reader retention rule (nothing held)",
	"internal/episodestore/store.go retainForReaders EntryObsBrainMetrics5s":                                                                            "reader retention rule (nothing held)",
	"internal/episodestore/store.go retainNothing EntryBrainView5s":                                                                                     "reader retention rule (nothing held)",
	"internal/episodestore/store.go type(Observations) BrainMetrics5s":                                                                                  "writer input",
	"internal/episodestore/store.go var(planeEntries) EntryObsBrainMetrics5s":                                                                           "plane table (evaluator Observation accessor)",
	"internal/episodestore/store.go var(planeEntries) PlaneBrainMetrics5s":                                                                              "plane table (evaluator Observation accessor)",
	"internal/episodestore/store_dual_cadence.go EvaluatorArchive.AuthorizedBrainView5sJSON \"%w: brainview-5s sha256 %s, the record names %s\"":        "record-authorized (evaluator)",
	"internal/episodestore/store_dual_cadence.go EvaluatorArchive.AuthorizedBrainView5sJSON AuthorizedBrainView5sJSON":                                  "record-authorized (evaluator)",
	"internal/episodestore/store_dual_cadence.go EvaluatorArchive.AuthorizedBrainView5sJSON BrainView5sJSON":                                            "record-authorized (evaluator)",
	"internal/episodestore/store_dual_cadence.go EvaluatorArchive.BrainView5sJSON BrainView5sJSON":                                                      "pre-record reader (authorization only)",
	"internal/episodestore/store_dual_cadence.go EvaluatorArchive.BrainView5sJSON EntryBrainView5s":                                                     "pre-record reader (authorization only)",
	"internal/episodestore/store_dual_cadence.go addBrainPlane5s BrainMetrics5s":                                                                        "writer (store: add, offer, drop)",
	"internal/episodestore/store_dual_cadence.go addBrainPlane5s EntryBrainView5s":                                                                      "writer (store: add, offer, drop)",
	"internal/episodestore/store_dual_cadence.go addBrainPlane5s EntryObsBrainMetrics5s":                                                                "writer (store: add, offer, drop)",
	"internal/episodestore/store_dual_cadence.go brainPlane5sOffered EntryBrainView5s":                                                                  "writer (store: add, offer, drop)",
	"internal/episodestore/store_dual_cadence.go dropBrainPlane5s EntryBrainView5s":                                                                     "writer (store: add, offer, drop)",
	"internal/episodestore/store_dual_cadence.go dropBrainPlane5s EntryObsBrainMetrics5s":                                                               "writer (store: add, offer, drop)",
	"internal/episodestore/store_dual_cadence.go verified.checkBrainPlane5s \"brain plane: brainview-5s and its raw record must be archived together\"": "pairing and validity check (digest only for readers)",
	"internal/episodestore/store_dual_cadence.go verified.checkBrainPlane5s \"brainview-5s: %v\"":                                                       "pairing and validity check (digest only for readers)",
	"internal/episodestore/store_dual_cadence.go verified.checkBrainPlane5s EntryBrainView5s":                                                           "pairing and validity check (digest only for readers)",
	"internal/episodestore/store_dual_cadence.go verified.checkBrainPlane5s EntryObsBrainMetrics5s":                                                     "pairing and validity check (digest only for readers)",
}

func TestR2Scan5sReferencesAreAllowlisted(t *testing.T) {
	got := r2Scan5s(t, filepath.Join("..", ".."))
	var extra, missing []string
	for k := range got {
		if _, ok := r2Scan5sAllowed[k]; !ok {
			extra = append(extra, k)
		}
	}
	for k := range r2Scan5sAllowed {
		if !got[k] {
			missing = append(missing, k)
		}
	}
	sort.Strings(extra)
	sort.Strings(missing)
	if len(extra)+len(missing) > 0 {
		t.Fatalf("5 s references changed:\n unclassified:\n  %s\n no longer present:\n  %s", strings.Join(extra, "\n  "), strings.Join(missing, "\n  "))
	}
}

// The R2 review's three planted forms (probes/zzrvscan/leak.go, verbatim
// below), which the earlier call-only scan let through: each is flagged.
const r2PlantedLeak = `package zzrvscan

import "github.com/psekashyap/odys/arena/internal/episodestore"

// A package-level function literal (not a FuncDecl body).
var Leak1 = func(ev *episodestore.EvaluatorArchive) []byte { b, _ := ev.BrainView5sJSON(); return b }

// A method value (no call expression names the method).
func Leak2(ev *episodestore.EvaluatorArchive) []byte {
	read := ev.BrainView5sJSON
	b, _ := read()
	return b
}

// The raw 5 s record through the generic plane accessor.
func Leak3(ev *episodestore.EvaluatorArchive) []byte {
	b, _ := ev.Observation(episodestore.PlaneBrainMetrics5s)
	return b
}
`

func TestR2Scan5sFlagsThePlantedForms(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "internal", "zzrvscan")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "leak.go"), []byte(r2PlantedLeak), 0o600); err != nil {
		t.Fatal(err)
	}
	got := r2Scan5s(t, root)
	want := map[string]bool{
		"internal/zzrvscan/leak.go var(Leak1) BrainView5sJSON": true,
		"internal/zzrvscan/leak.go Leak2 BrainView5sJSON":      true,
		"internal/zzrvscan/leak.go Leak3 PlaneBrainMetrics5s":  true,
	}
	for k := range want {
		if !got[k] {
			t.Errorf("planted form not flagged: %s (got %v)", k, got)
		}
		if _, ok := r2Scan5sAllowed[k]; ok {
			t.Errorf("planted form is allowlisted: %s", k)
		}
	}
	if len(got) != len(want) {
		t.Errorf("flagged %v, want exactly %v", got, want)
	}
	// And the same files added to a copy of the tree's verdict: the tree
	// test's set difference would list each one as unclassified.
	for k := range got {
		if _, ok := r2Scan5sAllowed[k]; ok {
			t.Errorf("%s would pass the tree scan", k)
		}
	}
}
