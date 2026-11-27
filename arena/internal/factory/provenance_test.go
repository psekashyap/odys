package factory

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/worldgen"
)

func TestProvenanceV2RecordsEveryRequiredField(t *testing.T) {
	w := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, nil).World
	p, err := NewProvenanceV2(validCampaign(), w)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{
		"provenance_schema", "program", "campaign_origin", "campaign_generation", "selection_mode",
		"qualification_mode", "generator_sha", "generator_config_version", "world_schema_version",
		"campaign_authority_sha256", "runtime_cohort_id",
	} {
		if _, ok := keys[k]; !ok {
			t.Errorf("provenance does not record %s", k)
		}
	}
	if len(keys) != 11 {
		t.Errorf("provenance records %d fields, want exactly the 11 allowlisted ones", len(keys))
	}
	if p.GeneratorSHA != w.GeneratorSHA || p.GeneratorConfigVersion != "v4" || p.WorldSchemaVersion != w.WorldSchemaVersion {
		t.Fatalf("generator identity not taken from the world: %+v", p)
	}
	if !p.IsCampaignSample() {
		t.Fatal("ordinary campaign sample not recognised")
	}
}

func TestProvenanceV2MissingFieldsFailClosed(t *testing.T) {
	w := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, nil).World
	for name, mutate := range map[string]func(*CampaignProvenance){
		"program":            func(c *CampaignProvenance) { c.Program = "" },
		"campaign_origin":    func(c *CampaignProvenance) { c.CampaignOrigin = "" },
		"campaign_gen nil":   func(c *CampaignProvenance) { c.CampaignGeneration = nil },
		"campaign_gen neg":   func(c *CampaignProvenance) { c.CampaignGeneration = i64(-1) },
		"selection_mode":     func(c *CampaignProvenance) { c.SelectionMode = "" },
		"selection unknown":  func(c *CampaignProvenance) { c.SelectionMode = "RANDOM" },
		"qualification_mode": func(c *CampaignProvenance) { c.QualificationMode = "" },
		"qualification unk":  func(c *CampaignProvenance) { c.QualificationMode = "MAYBE" },
		"authority":          func(c *CampaignProvenance) { c.CampaignAuthoritySHA256 = "" },
		"authority upper": func(c *CampaignProvenance) {
			c.CampaignAuthoritySHA256 = strings.ToUpper(validCampaign().CampaignAuthoritySHA256)
		},
		"cohort":       func(c *CampaignProvenance) { c.RuntimeCohortID = "" },
		"cohort space": func(c *CampaignProvenance) { c.RuntimeCohortID = "cohort 1" },
	} {
		c := validCampaign()
		mutate(&c)
		if _, err := NewProvenanceV2(c, w); !errors.Is(err, ErrInvalidProvenance) {
			t.Errorf("%s: err=%v want ErrInvalidProvenance", name, err)
		}
	}

	// Generation 0 is a real generation, not a missing one.
	c := validCampaign()
	c.CampaignGeneration = i64(0)
	if _, err := NewProvenanceV2(c, w); err != nil {
		t.Fatalf("generation 0 refused: %v", err)
	}
}

func TestProvenanceV2QualificationIsDistinguishableFromCampaignSampling(t *testing.T) {
	w := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, nil).World
	for _, tc := range []struct {
		sel    SelectionMode
		qual   QualificationMode
		valid  bool
		sample bool
	}{
		{SelectionCampaignSampling, QualificationNone, true, true},
		{SelectionCampaignSampling, QualificationLive, false, false},
		{SelectionCampaignSampling, QualificationCanary, false, false},
		{SelectionQualificationTarget, QualificationLive, true, false},
		{SelectionQualificationTarget, QualificationCanary, true, false},
		{SelectionQualificationTarget, QualificationNone, false, false},
		{SelectionOperatorPinned, QualificationLive, true, false},
		{SelectionOperatorPinned, QualificationNone, false, false},
	} {
		c := validCampaign()
		c.SelectionMode, c.QualificationMode = tc.sel, tc.qual
		p, err := NewProvenanceV2(c, w)
		if (err == nil) != tc.valid {
			t.Fatalf("%s/%s: err=%v want valid=%t", tc.sel, tc.qual, err, tc.valid)
		}
		if err == nil && p.IsCampaignSample() != tc.sample {
			t.Fatalf("%s/%s: IsCampaignSample=%t", tc.sel, tc.qual, p.IsCampaignSample())
		}
	}
}

func TestProvenanceV2RefusesHistoricalAndForeignWorlds(t *testing.T) {
	if _, err := NewProvenanceV2(validCampaign(), historicalV3World(t)); !errors.Is(err, ErrInvalidProvenance) {
		t.Fatalf("v3 world accepted as Factory-v4 provenance: %v", err)
	}

	w := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, nil).World
	p, err := NewProvenanceV2(validCampaign(), w)
	if err != nil {
		t.Fatal(err)
	}
	other := w
	other.GeneratorSHA = strings.Repeat("f", 40)
	if err := p.ValidateAgainst(other); !errors.Is(err, ErrInvalidProvenance) {
		t.Fatalf("provenance validated against a world of another generator: %v", err)
	}
}

func TestProvenanceV2StrictDecode(t *testing.T) {
	w := generateWorld(t, 41001, "small_sparse", worldgen.LoadProfileHealthyNormal, nil).World
	p, err := NewProvenanceV2(validCampaign(), w)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(p)
	back, err := DecodeProvenanceV2(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, p) {
		t.Fatalf("round trip %+v != %+v", back, p)
	}

	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	m["seed"] = 41001
	withSeed, _ := json.Marshal(m)
	if _, err := DecodeProvenanceV2(withSeed); !errors.Is(err, ErrInvalidProvenance) {
		t.Fatalf("unknown field accepted: %v", err)
	}
	delete(m, "seed")
	delete(m, "campaign_generation")
	noGen, _ := json.Marshal(m)
	if _, err := DecodeProvenanceV2(noGen); !errors.Is(err, ErrInvalidProvenance) {
		t.Fatalf("missing campaign_generation accepted: %v", err)
	}
	if _, err := DecodeProvenanceV2(append(raw, []byte(" {}")...)); !errors.Is(err, ErrInvalidProvenance) {
		t.Fatalf("trailing data accepted: %v", err)
	}
}

// Campaign/runtime provenance and runtime observations never enter
// deterministic generation identity or the serialized world.
func TestProvenanceAndObservationsStayOutOfGenerationIdentity(t *testing.T) {
	banned := []string{
		"program", "campaign", "selection", "qualification", "authority", "cohort", "runtime",
		"observed", "pressure", "coverage", "ingestion", "concurrency_observed",
	}
	for _, typ := range []reflect.Type{reflect.TypeOf(worldgen.GenerationInput{}), reflect.TypeOf(worldgen.WorldSpec{})} {
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name := strings.ToLower(f.Name + " " + f.Tag.Get("json"))
			for _, b := range banned {
				if strings.Contains(name, b) {
					t.Errorf("%s.%s (%s) carries campaign/runtime material %q", typ.Name(), f.Name, f.Tag.Get("json"), b)
				}
			}
		}
	}
}
