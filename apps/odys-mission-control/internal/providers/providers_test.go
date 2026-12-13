package providers_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/providers"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

var records = map[string]any{
	"odys.model.descriptor.v1":          providers.ModelDescriptor{},
	"odys.model.health.v1":              providers.ModelHealth{},
	"odys.model.inference.telemetry.v1": providers.InferenceTelemetry{},
	"odys.inference.record.v1":          providers.InferenceRecord{},
	"odys.anomaly.score.dist.v1":        providers.ScoreDistribution{},
	"odys.incident.v1":                  providers.Incident{},
	"odys.incident.cluster.v1":          providers.IncidentCluster{},
	"odys.rca.hypothesis.v1":            providers.RCAHypothesis{},
	"odys.explanation.v1":               providers.Explanation{},
	"odys.decision.v1":                  providers.Decision{},
	"odys.policy.evaluation.v1":         providers.PolicyEvaluation{},
	"odys.safety.budget.v1":             providers.SafetyBudget{},
	"odys.approval.v1":                  providers.Approval{},
	"odys.recovery.evaluation.v1":       providers.RecoveryObservation{},
}

type schema struct {
	Type       string            `json:"type"`
	Properties map[string]schema `json:"properties"`
	Items      *schema           `json:"items"`
}

func fieldNames(tp reflect.Type) map[string]reflect.Type {
	out := map[string]reflect.Type{}
	for i := range tp.NumField() {
		f := tp.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name != "" && name != "-" {
			out[name] = f.Type
		}
	}

	return out
}

// mirror compares a Go type with a schema object, recursively.
func mirror(t *testing.T, where string, tp reflect.Type, s schema) {
	t.Helper()
	switch {
	case s.Type == "object":
		if tp.Kind() != reflect.Struct {
			t.Errorf("%s: schema object, Go %s", where, tp)
			return
		}
		got := fieldNames(tp)
		var gk, sk []string
		for k := range got {
			gk = append(gk, k)
		}
		for k := range s.Properties {
			sk = append(sk, k)
		}
		sort.Strings(gk)
		sort.Strings(sk)
		if !slices.Equal(gk, sk) {
			t.Errorf("%s: Go fields %v, schema properties %v", where, gk, sk)
			return
		}
		for k, sub := range s.Properties {
			mirror(t, where+"."+k, got[k], sub)
		}
	case s.Type == "array":
		if tp.Kind() != reflect.Slice || s.Items == nil {
			t.Errorf("%s: schema array, Go %s", where, tp)
			return
		}
		mirror(t, where+"[]", tp.Elem(), *s.Items)
	}
}

// TestRecordsMirrorSchemas pins every provider record to its contract.
func TestRecordsMirrorSchemas(t *testing.T) {
	for id, rec := range records {
		raw, err := os.ReadFile(filepath.Join(testkit.ModuleRoot(), "api", "schemas", id+".schema.json"))
		if err != nil {
			t.Fatal(err)
		}
		var s schema
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		mirror(t, id, reflect.TypeOf(rec), s)
	}
}

// TestNoTruthFields: Brain-plane records carry no evaluator truth, and no
// open-ended field that could carry it.
func TestNoTruthFields(t *testing.T) {
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type, string)
	walk = func(tp reflect.Type, path string) {
		if seen[tp] {
			return
		}
		seen[tp] = true
		switch tp.Kind() {
		case reflect.Interface, reflect.Map:
			t.Errorf("%s: open-ended %s", path, tp)
		case reflect.Slice, reflect.Pointer:
			walk(tp.Elem(), path+"[]")
		case reflect.Struct:
			for name := range fieldNames(tp) {
				for _, bad := range []string{"truth", "fault", "family", "actuator", "case_id", "slot", "seed"} {
					if strings.Contains(name, bad) {
						t.Errorf("%s.%s names evaluator vocabulary", path, name)
					}
				}
			}
			for i := range tp.NumField() {
				walk(tp.Field(i).Type, path+"."+tp.Field(i).Name)
			}
		}
	}
	for id, rec := range records {
		walk(reflect.TypeOf(rec), id)
	}
}

// TestDefaultsAreValueFree: with no authorized producer, every provider
// answers NOT_IMPLEMENTED with a contract that exists, and no items.
func TestDefaultsAreValueFree(t *testing.T) {
	r := providers.Default()
	ctx, q := context.Background(), providers.Query{}
	check := func(name string, abs *providers.Availability, n int) {
		if abs == nil || abs.State != providers.StateNotImplemented || n != 0 {
			t.Errorf("%s: %+v, %d items", name, abs, n)
			return
		}
		if _, ok := records[abs.Contract]; !ok {
			t.Errorf("%s: contract %q has no record type", name, abs.Contract)
		}
	}
	a := func(res any) (*providers.Availability, int) {
		v := reflect.ValueOf(res)

		return v.FieldByName("Absent").Interface().(*providers.Availability), v.FieldByName("Items").Len()
	}
	for name, res := range map[string]any{
		"models": r.Models.Models(ctx), "health": r.Health.Health(ctx, q), "telemetry": r.Health.Telemetry(ctx, q),
		"detections": r.Detections.Detections(ctx, q), "scores": r.Detections.ScoreDistributions(ctx, q),
		"incidents": r.Incidents.Incidents(ctx, q), "clusters": r.Incidents.Clusters(ctx, q), "rca": r.RCA.Hypotheses(ctx, q),
		"explanations": r.Explanation.Explanations(ctx, q), "decisions": r.Decisions.Decisions(ctx, q),
		"policy": r.Decisions.PolicyEvaluations(ctx, q), "budgets": r.Safety.Budgets(ctx, q), "approvals": r.Safety.Approvals(ctx, q),
		"recoveries": r.Safety.Recoveries(ctx, q),
	} {
		abs, n := a(res)
		check(name, abs, n)
	}
}
