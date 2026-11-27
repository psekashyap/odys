package d9live_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
)

func v4cAdoption(t *testing.T, dir string, edit func(m map[string]any)) *d9live.FileRef {
	t.Helper()
	a := externaldq.AuthorityV4CProposed()
	m := map[string]any{"schema": d9live.AdoptionV4CSchema, "decision": "ADOPT", "adopts": a.Name, "status": "ADOPTED", "release": "C14-COMPOUND",
		"revision": strings.Repeat("a", 40), "tools": a.Tools, "file_names": a.FileNames, "dq_schema": a.DQSchema, "eligibility_schema": a.EligibilitySchema,
		"residuals_accepted": []string{"ACCEPTED (delegated): the v4 residuals restated for v4c"}, "first_stage_validation_required": true,
		"rule": "v4c", "dq_v4_unchanged": map[string]string{"sha256": "982973ef58ae813399bf53afba72e8d4787685dcdd3806856e5faa7812bdee4b"},
		"adopted_by": "the delegating operator", "adopted_at": time.Date(2026, 10, 25, 14, 0, 0, 0, time.UTC), "approver_is_human": true,
		"approval_nature": d9live.DelegationNature, "approver_disclosure": "DELEGATED: approved_by names the delegating operator",
		"delegation": map[string]string{"path": "go-inputs/OPERATOR-MESSAGE-C14-DELEGATED-LIVE.verbatim.md", "sha256": d9live.C14DelegationSHA},
		"go_record":  "GO-C14-RELEASE.json"}
	if edit != nil {
		edit(m)
	}
	raw, _ := json.MarshalIndent(m, "", " ")
	p := filepath.Join(dir, "DQ-V4C-ADOPTION.json")
	_ = os.Remove(p)
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	return &d9live.FileRef{Path: p, SHA256: sha(raw)}
}

// C14 integration (item 3 / G6): day9-dq-v4c resolves AUTHORITATIVE only
// from its own disclosed delegated adoption over the pinned dq4c files;
// v4 is unchanged and the v4 adoption never adopts v4c.
func TestC14ResolveDQV4C(t *testing.T) {
	tools, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "tools", "day9", "dq4c"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	a, sha, err := d9live.ResolveDQAuthority(d9live.DQAuthorityV4C, v4cAdoption(t, dir, nil), tools)
	if err != nil || a.Status != externaldq.StatusAuthoritative || a.Name != d9live.DQAuthorityV4C || !a.CompoundBound || sha == "" {
		t.Fatalf("v4c %+v %q %v", a, sha, err)
	}
	for name, edit := range map[string]func(map[string]any){
		"v4 adoption schema":   func(m map[string]any) { m["schema"] = d9live.AdoptionSchema },
		"adopts v4":            func(m map[string]any) { m["adopts"] = "day9-dq-v4-PROPOSED" },
		"undisclosed approval": func(m map[string]any) { delete(m, "approver_disclosure") },
		"another delegation": func(m map[string]any) {
			m["delegation"] = map[string]string{"path": "x", "sha256": strings.Repeat("0", 64)}
		},
		"not delegated":             func(m map[string]any) { m["approval_nature"] = "HUMAN" },
		"other pins":                func(m map[string]any) { m["tools"] = externaldq.AuthorityV4Proposed().Tools },
		"no residuals":              func(m map[string]any) { m["residuals_accepted"] = []string{} },
		"no first-stage validation": func(m map[string]any) { m["first_stage_validation_required"] = false },
		"draft":                     func(m map[string]any) { m["status"] = "UNSIGNED_DRAFT" },
		"unknown field":             func(m map[string]any) { m["extra"] = 1 },
	} {
		if _, _, err := d9live.ResolveDQAuthority(d9live.DQAuthorityV4C, v4cAdoption(t, dir, edit), tools); err == nil {
			t.Errorf("%s: v4c adopted", name)
		}
	}
	if _, _, err := d9live.ResolveDQAuthority(d9live.DQAuthorityV4C, nil, tools); err == nil {
		t.Error("v4c without an adoption")
	}
	// Tampered tools refuse (X02).
	bad := t.TempDir()
	for _, f := range []string{"stage_evidence_dq_v4c.py", "c4_training_eligibility_v4c.py", "c4_corpus_build_v4c.py"} {
		b, _ := os.ReadFile(filepath.Join(tools, f))
		if f == "c4_corpus_build_v4c.py" {
			b = append(b, '\n')
		}
		_ = os.WriteFile(filepath.Join(bad, f), b, 0o600)
	}
	if _, _, err := d9live.ResolveDQAuthority(d9live.DQAuthorityV4C, v4cAdoption(t, dir, nil), bad); err == nil {
		t.Error("tampered v4c tools accepted")
	}
}
