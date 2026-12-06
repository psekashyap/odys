package materialize

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestA10BrainObservationDoesNotPassThroughUnapprovedTemplateFields(
	t *testing.T,
) {
	source := gate02Bundle(t)

	raw, ok := source.Files["observation_template.json"]
	if !ok {
		t.Fatal("source observation_template.json missing")
	}

	var observation map[string]any
	if err := json.Unmarshal(raw, &observation); err != nil {
		t.Fatalf("decode observation template: %v", err)
	}

	const sentinel = "A10_PRIVATE_TOPOLOGY_SENTINEL_DO_NOT_EXPOSE"

	observation["motif_instances"] = []any{
		map[string]any{
			"id": sentinel,
		},
	}
	observation["service_domains"] = []any{sentinel}
	observation["components"] = []any{sentinel}
	observation["bindings"] = []any{sentinel}
	observation["provider_resolution"] = map[string]any{
		"resource": sentinel,
	}
	observation["slot_map"] = map[string]any{
		"slot": sentinel,
	}
	observation["world_truth"] = map[string]any{
		"truth": sentinel,
	}

	poisoned, err := json.Marshal(observation)
	if err != nil {
		t.Fatalf("encode poisoned observation template: %v", err)
	}

	source.Files["observation_template.json"] = poisoned

	result, err := Materialize(
		source,
		"ep-a10-leak",
		gate02Profile(),
	)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	materialized, ok := result.Files["observation.json"]
	if !ok {
		t.Fatal("materialized observation.json missing")
	}

	text := string(materialized)

	for _, forbidden := range []string{
		"motif_instances",
		"service_domains",
		"components",
		"bindings",
		"provider_resolution",
		"slot_map",
		"world_truth",
	} {
		if strings.Contains(text, `"`+forbidden+`"`) {
			t.Fatalf(
				"brain-visible observation passed through forbidden field %q:\n%s",
				forbidden,
				text,
			)
		}
	}

	if strings.Contains(text, sentinel) {
		t.Fatalf(
			"brain-visible observation leaked private sentinel %q:\n%s",
			sentinel,
			text,
		)
	}
}
