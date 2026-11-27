package production

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const (
	supersededV1 = "5ffb2c420f72f387152c94c69e7ae3bb79b72270db9393adb1a0e56554872158"
	supersededV2 = "59bbfa0665529d6f0db1ceed103e570aaf0d19d3f32b0325d751bd61e5579f2d"
	supersededV3 = "bc876a9a70b90d7baa129d1923fbb830a86e814c3a84dffe18ca971a00db0409"
)

// The embedded authority is a new version with its own SHA-256 (a fresh
// Gate-A registry scope); it names the scopes it supersedes and inherits
// none of their qualifications.
func TestAuthorityQualificationLineageSupersedesWithoutInheritance(t *testing.T) {
	s := mustLoad(t)
	l := s.Authority.QualificationLineage
	if l.AuthorityRevision != AuthorityRevision || l.InheritsGateAQualifications {
		t.Fatalf("lineage %+v", l)
	}
	if strings.Join(l.SupersededAuthoritySHA256s, ",") != supersededV1+","+supersededV2+","+supersededV3 {
		t.Fatalf("superseded %v", l.SupersededAuthoritySHA256s)
	}
	for _, h := range l.SupersededAuthoritySHA256s {
		if s.SHA256 == h {
			t.Fatalf("authority %s reuses a superseded registry scope", s.SHA256)
		}
	}
}

// Sealed parameters of a superseded authority never validate against this
// version, whatever build they claim.
func TestSupersededSealedParametersAreRefused(t *testing.T) {
	s := mustLoad(t)
	rt := Runtime{GeneratorSHA: strings.Repeat("a", 40), ArenaImageRepository: "repo/arena-runtime", ArenaImageDigest: "sha256:" + strings.Repeat("b", 64)}
	p := sealedParams(t, s, rt, 0)
	for _, h := range s.Authority.QualificationLineage.SupersededAuthoritySHA256s {
		old := p.Params
		old.AuthoritySHA256 = h
		if err := old.Validate(s); !errors.Is(err, ErrInvalidSelection) {
			t.Fatalf("sealed parameters of superseded authority %s accepted: %v", h, err)
		}
	}
}

func TestQualificationLineageTamperingIsRefused(t *testing.T) {
	s := mustLoad(t)
	read := func(name string) ([]byte, error) { return sealedFS.ReadFile("novelty/" + name) }
	lin := func(m map[string]any) map[string]any { return m["qualification_lineage"].(map[string]any) }
	for name, mut := range map[string]func(m map[string]any){
		"missing":       func(m map[string]any) { delete(m, "qualification_lineage") },
		"inherits":      func(m map[string]any) { lin(m)["inherits_gate_a_qualifications"] = true },
		"revision 3":    func(m map[string]any) { lin(m)["authority_revision"] = 3.0 },
		"no superseded": func(m map[string]any) { lin(m)["superseded_production_authority_sha256s"] = []any{} },
		"duplicate": func(m map[string]any) {
			lin(m)["superseded_production_authority_sha256s"] = []any{supersededV2, supersededV2}
		},
		"malformed sha":       func(m map[string]any) { lin(m)["superseded_production_authority_sha256s"] = []any{"59bbfa06"} },
		"empty basis":         func(m map[string]any) { lin(m)["basis"] = " " },
		"unknown inner field": func(m map[string]any) { lin(m)["inherited_receipts"] = []any{} },
	} {
		var m map[string]any
		if err := json.Unmarshal(s.Raw, &m); err != nil {
			t.Fatal(err)
		}
		mut(m)
		raw, _ := json.Marshal(m)
		if _, err := Decode(raw, read); !errors.Is(err, ErrInvalidAuthority) {
			t.Errorf("%s accepted: %v", name, err)
		}
	}
}
