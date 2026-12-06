package factory_test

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

// C14-COMPOUND awareness (design section 1): every non-test reader of the
// single-fault fields (Slot.Fault, ControlledFault, FaultIDs,
// len(...Faults|FaultIDs) == 1, EpisodeModeControlledFault) in the D9
// pipeline is classified: COMPOUND_HANDLED (member B is handled there or
// beside it), COMPOUND_REFUSED (a compound input is refused there) or
// SINGLE_ONLY_UNREACHABLE (a path no compound slot can reach: D7, the
// targeted canary, the q01 single contract). A new, unclassified reader --
// or a classified one that disappeared -- fails the test, so member B can
// never be ignored silently. Keys are file#function#pattern.

type awareness struct{ class, note string }

var compoundAwareness = map[string]awareness{
	"cmd/arena-gate/factory.go#finalizeFactoryV4#ControlledFault":                                                               {"COMPOUND_HANDLED", "compound branch beside the single-fault one (productionClaim FaultB, NewDC1Factory overlay, compound load/truth, lr-plan compound_fault)"},
	"cmd/arena-gate/factory.go#finalizeFactoryV4#EpisodeModeControlledFault":                                                    {"COMPOUND_HANDLED", "compound branch beside the single-fault one (productionClaim FaultB, NewDC1Factory overlay, compound load/truth, lr-plan compound_fault)"},
	"cmd/arena-gate/factory.go#finalizeFactoryV4#len1":                                                                          {"COMPOUND_HANDLED", "compound branch beside the single-fault one (productionClaim FaultB, NewDC1Factory overlay, compound load/truth, lr-plan compound_fault)"},
	"cmd/arena-gate/factory.go#prepareFactoryV4#EpisodeModeControlledFault":                                                     {"COMPOUND_HANDLED", "compound branch beside the single-fault one (productionClaim FaultB, NewDC1Factory overlay, compound load/truth, lr-plan compound_fault)"},
	"cmd/arena-gate/factory.go#productionClaim#FaultIDs":                                                                        {"COMPOUND_HANDLED", "compound branch beside the single-fault one (productionClaim FaultB, NewDC1Factory overlay, compound load/truth, lr-plan compound_fault)"},
	"cmd/arena-gate/factory.go#writeExperimentTruth#EpisodeModeControlledFault":                                                 {"COMPOUND_HANDLED", "compound branch beside the single-fault one (productionClaim FaultB, NewDC1Factory overlay, compound load/truth, lr-plan compound_fault)"},
	"cmd/arena-gate/factory.go#writeExperimentTruth#Fault":                                                                      {"COMPOUND_HANDLED", "compound branch beside the single-fault one (productionClaim FaultB, NewDC1Factory overlay, compound load/truth, lr-plan compound_fault)"},
	"cmd/arena-gate/factory.go#writeExperimentTruth#len1":                                                                       {"COMPOUND_HANDLED", "compound branch beside the single-fault one (productionClaim FaultB, NewDC1Factory overlay, compound load/truth, lr-plan compound_fault)"},
	"internal/factory/production/config.go#Authority.validateEpoch#ControlledFault":                                             {"SINGLE_ONLY_UNREACHABLE", "D7 production authority epoch (no compound slot exists there)"},
	"internal/factory/production/pilot_authority.go#PilotAuthority.validateEpoch#EpisodeModeControlledFault":                    {"COMPOUND_HANDLED", "compound_family allowed only on a revision-4 compound slot"},
	"internal/factory/production/compound.go#PilotAuthority.validateCompound#EpisodeModeControlledFault":                        {"COMPOUND_HANDLED", "C14-COMPOUND code"},
	"internal/factory/production/compound_independent.go#PilotAuthority.validateIndependentCompound#EpisodeModeControlledFault": {"COMPOUND_HANDLED", "E3 independent compound (rev-5 IC path): validates both members of a compound authority"},
	"internal/factory/production/compound_independent.go#icPending#Fault":                                                       {"COMPOUND_HANDLED", "E3 independent compound: member A read beside FaultB and the independence proof"},
	"internal/factory/production/compound_independent.go#verifyICWorld#Fault":                                                   {"COMPOUND_HANDLED", "E3 independent compound: both member targets verified against the sealed world"},
	"internal/factory/production/compound_plan.go#PilotSlotPlan.BindGateACompound#Fault":                                        {"COMPOUND_HANDLED", "C14-COMPOUND code"},
	"internal/factory/production/compound_plan.go#compoundPending#Fault":                                                        {"COMPOUND_HANDLED", "C14-COMPOUND code"},
	"internal/factory/production/compound_plan.go#verifyCompoundClaim#ControlledFault":                                          {"COMPOUND_HANDLED", "C14-COMPOUND code"},
	"internal/factory/production/compound_plan.go#verifyCompoundClaim#Fault":                                                    {"COMPOUND_HANDLED", "C14-COMPOUND code"},
	"internal/factory/production/compound_plan.go#verifyCompoundClaim#FaultIDs":                                                 {"COMPOUND_HANDLED", "C14-COMPOUND code"},
	"internal/factory/production/compound_plan.go#verifyCompoundWorld#Fault":                                                    {"COMPOUND_HANDLED", "C14-COMPOUND code"},
	"internal/factory/production/pilot_plan.go#BuildPilotSlotPlan#EpisodeModeControlledFault":                                   {"COMPOUND_HANDLED", "member A read; member B handled by the compound branch (compoundPending / verifyCompoundClaim / verifyCompoundWorld)"},
	"internal/factory/production/pilot_plan.go#BuildPilotSlotPlan#Fault":                                                        {"COMPOUND_HANDLED", "member A read; member B handled by the compound branch (compoundPending / verifyCompoundClaim / verifyCompoundWorld)"},
	"internal/factory/production/pilot_plan.go#PilotSlotPlan.AwaitingGateA#Fault":                                               {"COMPOUND_HANDLED", "member A read; member B handled by the compound branch (compoundPending / verifyCompoundClaim / verifyCompoundWorld)"},
	"internal/factory/production/pilot_plan.go#PilotSlotPlan.BindGateA#Fault":                                                   {"COMPOUND_REFUSED", "a compound slot is refused (BindGateACompound only)"},
	"internal/factory/production/pilot_plan.go#VerifyPilotEpisode#ControlledFault":                                              {"COMPOUND_HANDLED", "member A read; member B handled by the compound branch (compoundPending / verifyCompoundClaim / verifyCompoundWorld)"},
	"internal/factory/production/pilot_plan.go#VerifyPilotEpisode#EpisodeModeControlledFault":                                   {"COMPOUND_HANDLED", "member A read; member B handled by the compound branch (compoundPending / verifyCompoundClaim / verifyCompoundWorld)"},
	"internal/factory/production/pilot_plan.go#VerifyPilotEpisode#Fault":                                                        {"COMPOUND_HANDLED", "member A read; member B handled by the compound branch (compoundPending / verifyCompoundClaim / verifyCompoundWorld)"},
	"internal/factory/production/pilot_plan.go#VerifyPilotEpisode#FaultIDs":                                                     {"COMPOUND_HANDLED", "member A read; member B handled by the compound branch (compoundPending / verifyCompoundClaim / verifyCompoundWorld)"},
	"internal/factory/production/pilot_plan.go#VerifyPilotEpisode#len1":                                                         {"COMPOUND_HANDLED", "member A read; member B handled by the compound branch (compoundPending / verifyCompoundClaim / verifyCompoundWorld)"},
	"internal/factory/production/pilot_schedule.go#DecodePilotSchedule#Fault":                                                   {"COMPOUND_HANDLED", "member-B params / compound fields checked"},
	"internal/factory/production/episode_target.go#PilotSlotPlan.CheckEpisodeTarget#Fault":                                      {"COMPOUND_HANDLED", "member A checked (compoundGateA); member B F-POD-CRASH needs no episode target field"},
	"internal/factory/production/pilotgate/pilotgate.go#verifyPending#EpisodeModeControlledFault":                               {"COMPOUND_REFUSED", "a compound context or B envelope is refused (verifyPendingMembers only)"},
	"internal/factory/production/pilotgate/pilotgate.go#verifyPendingMembers#ControlledFault":                                   {"COMPOUND_HANDLED", "one attestation and pending admission per member"},
	"internal/factory/production/pilotgate/pilotgate.go#verifyPendingMembers#EpisodeModeControlledFault":                        {"COMPOUND_HANDLED", "one attestation and pending admission per member"},
	"internal/factory/production/plan.go#BuildSlotPlan#Fault":                                                                   {"SINGLE_ONLY_UNREACHABLE", "D7 plan builder (no compound slot)"},
	"internal/factory/production/plan.go#assemblePlanMembers#ControlledFault":                                                   {"COMPOUND_HANDLED", "member B binding, target and context plan"},
	"internal/factory/production/plan.go#assemblePlanMembers#FaultIDs":                                                          {"COMPOUND_HANDLED", "member B binding, target and context plan"},
	"internal/factory/production/schedule.go#Slot.Runnable#Fault":                                                               {"COMPOUND_HANDLED", "compound pair rule / FaultB not single-runnable"},
	"internal/factory/production/schedule.go#slotSelector.selectSlot#EpisodeModeControlledFault":                                {"COMPOUND_HANDLED", "compound pair rule / FaultB not single-runnable"},
	"internal/factory/production/schedule.go#slotSelector.selectSlot#Fault":                                                     {"COMPOUND_HANDLED", "compound pair rule / FaultB not single-runnable"},
	"internal/factory/production/targeted_canary.go#SelectCanaryTargets#EpisodeModeControlledFault":                             {"SINGLE_ONLY_UNREACHABLE", "D7 targeted canary (no compound slot)"},
	"internal/factory/production/targeted_canary.go#SelectCanaryTargets#Fault":                                                  {"SINGLE_ONLY_UNREACHABLE", "D7 targeted canary (no compound slot)"},
	"internal/factory/production/targeted_canary.go#VerifyTargetedCanaryEpisode#ControlledFault":                                {"SINGLE_ONLY_UNREACHABLE", "D7 targeted canary (no compound slot)"},
	"internal/factory/production/template.go#Authority.Template#EpisodeModeControlledFault":                                     {"SINGLE_ONLY_UNREACHABLE", "D7 production template (no compound slot)"},
	"internal/factory/production/verify.go#VerifyEpisode#ControlledFault":                                                       {"SINGLE_ONLY_UNREACHABLE", "D7 claim admission; arena-gate refuses a compound context on the non-pilot path"},
	"internal/factory/production/verify.go#VerifyEpisode#EpisodeModeControlledFault":                                            {"SINGLE_ONLY_UNREACHABLE", "D7 claim admission; arena-gate refuses a compound context on the non-pilot path"},
	"internal/factory/production/verify.go#VerifyEpisode#Fault":                                                                 {"SINGLE_ONLY_UNREACHABLE", "D7 claim admission; arena-gate refuses a compound context on the non-pilot path"},
	"internal/factory/production/verify.go#VerifyEpisode#FaultIDs":                                                              {"SINGLE_ONLY_UNREACHABLE", "D7 claim admission; arena-gate refuses a compound context on the non-pilot path"},
	"internal/factory/production/verify.go#VerifyEpisode#len1":                                                                  {"SINGLE_ONLY_UNREACHABLE", "D7 claim admission; arena-gate refuses a compound context on the non-pilot path"},
}

var awarenessDirs = []string{"internal/factory/production", "internal/factory/production/pilotgate", "cmd/arena-gate"}

func singleFaultReaders(t *testing.T, root string) map[string]bool {
	t.Helper()
	keys := map[string]bool{}
	for _, d := range awarenessDirs {
		files, err := filepath.Glob(filepath.Join(root, d, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			rel, _ := filepath.Rel(root, f)
			af, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range af.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				name := fd.Name.Name
				if fd.Recv != nil && len(fd.Recv.List) > 0 {
					rt := fd.Recv.List[0].Type
					if s, ok := rt.(*ast.StarExpr); ok {
						rt = s.X
					}
					if id, ok := rt.(*ast.Ident); ok {
						name = id.Name + "." + name
					}
				}
				ast.Inspect(fd, func(n ast.Node) bool {
					switch x := n.(type) {
					case *ast.SelectorExpr:
						switch x.Sel.Name {
						case "Fault", "ControlledFault", "FaultIDs", "EpisodeModeControlledFault":
							keys[filepath.ToSlash(rel)+"#"+name+"#"+x.Sel.Name] = true
						}
					case *ast.BinaryExpr:
						if c, ok := x.X.(*ast.CallExpr); ok {
							if id, ok := c.Fun.(*ast.Ident); ok && id.Name == "len" && len(c.Args) == 1 {
								if s, ok := c.Args[0].(*ast.SelectorExpr); ok && (s.Sel.Name == "Faults" || s.Sel.Name == "FaultIDs") {
									if l, ok := x.Y.(*ast.BasicLit); ok && l.Value == "1" {
										keys[filepath.ToSlash(rel)+"#"+name+"#len1"] = true
									}
								}
							}
						}
					}

					return true
				})
			}
		}
	}

	return keys
}

func TestC14EverySingleFaultReaderIsCompoundAware(t *testing.T) {
	root, _ := filepath.Abs(filepath.Join("..", ".."))
	found := singleFaultReaders(t, root)
	var missing, stale []string
	for k := range found {
		a, ok := compoundAwareness[k]
		if !ok {
			missing = append(missing, k)
		} else if a.class != "COMPOUND_HANDLED" && a.class != "COMPOUND_REFUSED" && a.class != "SINGLE_ONLY_UNREACHABLE" || a.note == "" {
			t.Errorf("%s: class %q note %q", k, a.class, a.note)
		}
	}
	for k := range compoundAwareness {
		if !found[k] {
			stale = append(stale, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	if len(missing) > 0 || len(stale) > 0 {
		t.Fatalf("unclassified single-fault readers %v; classified readers that no longer exist %v", missing, stale)
	}
	t.Logf("%d single-fault readers classified", len(found))
}

// Adversarial: a new reader (here a synthetic one) is detected and would be
// unclassified.
func TestC14AwarenessDetectsANewReader(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "internal", "factory", "production")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	src := "package production\n\nfunc ignoresB(s struct{ Fault *int; FaultIDs []string }) bool { return s.Fault != nil && len(s.FaultIDs) == 1 }\n"
	if err := os.WriteFile(filepath.Join(dir, "new.go"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	found := singleFaultReaders(t, root)
	for _, k := range []string{"internal/factory/production/new.go#ignoresB#Fault", "internal/factory/production/new.go#ignoresB#len1"} {
		if !found[k] {
			t.Fatalf("%s not detected (%v)", k, found)
		}
		if _, ok := compoundAwareness[k]; ok {
			t.Fatalf("%s pre-classified", k)
		}
	}
}
