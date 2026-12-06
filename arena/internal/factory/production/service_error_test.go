package production

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// D7A-SCI-001: SERVICE_ERROR's error_ppm is a TRACE selection probability,
// declared explicitly and refused when missing or misdescribed.
func TestD7AServiceErrorTraceSelectionContract(t *testing.T) {
	s, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	f, ok := s.Authority.Family("SERVICE_ERROR")
	if !ok || f.SelectionUnit != "TRACE" || !f.RetryAmplificationExpected ||
		!strings.Contains(f.ParameterSemantics, "NOT the expected fraction of individual attempts or operations") {
		t.Fatalf("SERVICE_ERROR contract not explicit: %+v", f)
	}
	for _, other := range []string{"LATENCY_DEGRADATION", "DB_LOCK_CONTENTION", "REDIS_SLOW"} {
		g, _ := s.Authority.Family(other)
		if g.SelectionUnit != "" || g.ParameterSemantics != "" || g.RetryAmplificationExpected {
			t.Fatalf("%s carries an undefined selection contract", other)
		}
	}
}

func TestD7AServiceErrorContractIsRequired(t *testing.T) {
	raw, err := sealedFS.ReadFile("configs/" + CampaignID + ".json")
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) ([]byte, error) { return sealedFS.ReadFile("novelty/" + name) }
	{ // control: the unmodified authority re-encoded the same way still decodes
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(doc)
		if _, err := Decode(buf.Bytes(), read); err != nil {
			t.Fatalf("control re-encode refused: %v", err)
		}
	}
	for name, mutate := range map[string]func(f map[string]any){
		"missing selection unit":    func(f map[string]any) { delete(f, "selection_unit") },
		"operation selection unit":  func(f map[string]any) { f["selection_unit"] = "OPERATION" },
		"no retry amplification":    func(f map[string]any) { delete(f, "retry_amplification_expected") },
		"operation-level semantics": func(f map[string]any) { f["parameter_semantics"] = "error_ppm is the operation error rate" },
		"missing semantics":         func(f map[string]any) { delete(f, "parameter_semantics") },
	} {
		t.Run(name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}
			for _, x := range doc["fault_families"].([]any) {
				if f := x.(map[string]any); f["family"] == "SERVICE_ERROR" {
					mutate(f)
				}
			}
			var buf bytes.Buffer
			_ = json.NewEncoder(&buf).Encode(doc)
			if _, err := Decode(buf.Bytes(), read); err == nil {
				t.Fatal("authority without explicit SERVICE_ERROR trace semantics accepted")
			}
		})
	}
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	for _, x := range doc["fault_families"].([]any) {
		if f := x.(map[string]any); f["family"] == "REDIS_SLOW" {
			f["selection_unit"] = "TRACE"
		}
	}
	var buf bytes.Buffer
	_ = json.NewEncoder(&buf).Encode(doc)
	if _, err := Decode(buf.Bytes(), read); err == nil {
		t.Fatal("undefined selection contract on another family accepted")
	}
}
