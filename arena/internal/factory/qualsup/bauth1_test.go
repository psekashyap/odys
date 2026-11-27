package qualsup

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/d9live/d9livetest"
	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// authSpec is one case's pilot authority: revision 2 (the embedded bytes,
// plus pad trailing newlines to give distinct bytes) or a revision-3 case.
type authSpec struct {
	rev3         bool
	id           string
	index, count int
	pad          int
	edit         func(map[string]any)
}

func authRaw(t *testing.T, s authSpec) []byte {
	t.Helper()
	raw := d9livetest.PreregisteredPilotRaw(t, false)
	if s.rev3 {
		raw = d9livetest.CasePilotRaw(t, raw, s.id, s.index, s.count)
	}
	if s.edit != nil {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		s.edit(m)
		raw, _ = json.MarshalIndent(m, "", "  ")
	}

	return append(raw, []byte(strings.Repeat("\n", s.pad))...)
}

// casesWith points each case's run configuration at its own authority file
// (or at a shared one when two specs are the same pointer).
func casesWith(t *testing.T, dir string, m *Manifest, specs ...*authSpec) {
	t.Helper()
	files := map[*authSpec]d9live.FileRef{}
	for i, c := range m.Cases {
		f, ok := files[specs[i]]
		if !ok {
			f = ref(t, dir, fmt.Sprintf("authority/%d-%s.json", i, c.CaseID), string(authRaw(t, *specs[i])))
			files[specs[i]] = f
		}
		raw, _ := json.Marshal(map[string]any{"root": c.Root, "pilot_authority": f})
		m.Cases[i].Config = ref(t, dir, "cfg-b/"+c.CaseID+".json", string(raw))
	}
}

func problemsWith(bad []string, p string) []string {
	var out []string
	for _, x := range bad {
		if strings.Contains(x, p) {
			out = append(out, x)
		}
	}

	return out
}

// B-AUTH-1 revision 3: distinct cases of one revision-3 case partition may
// share the campaign; every other sharing is refused.
func TestPreflightRevision3CasePartitionsAreAllowed(t *testing.T) {
	for _, n := range []int{2, 3} {
		dir := t.TempDir()
		ids := []string{"C-1", "C-2", "C-3"}[:n]
		m := testManifest(t, dir, ids...)
		var specs []*authSpec
		for i := range ids {
			specs = append(specs, &authSpec{rev3: true, id: fmt.Sprintf("nf-c%d", i+1), index: i, count: n})
		}
		casesWith(t, dir, &m, specs...)
		if bad := Preflight(m, nil); len(bad) != 0 {
			t.Fatalf("%d distinct cases of one revision-3 partition refused: %v", n, bad)
		}
	}
}

func TestPreflightRevision3StillRefusesSharedSeeds(t *testing.T) {
	r3 := func(id string, index, count int) *authSpec {
		return &authSpec{rev3: true, id: id, index: index, count: count}
	}
	shared := r3("nf-c1", 0, 2)
	cases := []struct {
		name string
		a, b *authSpec
		want string
	}{
		{"one revision-3 authority in two roots", shared, shared, "name the same pilot authority"},
		{"two revision-2 authorities (distinct bytes, one campaign)", &authSpec{}, &authSpec{pad: 1}, "not both revision-3"},
		{"revision 2 and revision 3", &authSpec{}, r3("nf-c2", 1, 2), "not both revision-3"},
		{"same case index", r3("nf-c1", 0, 2), r3("nf-c2", 0, 2), "the same sub-domain"},
		{"different case counts", r3("nf-c1", 0, 2), r3("nf-c2", 1, 3), "case counts 2 and 3 differ"},
		{"same case id", r3("nf-c1", 0, 2), r3("nf-c1", 1, 2), `both are case "nf-c1"`},
		{"different seed domains", r3("nf-c1", 0, 2), &authSpec{rev3: true, id: "nf-c2", index: 1, count: 2, edit: func(m map[string]any) {
			m["seed_domain"].(map[string]any)["size"] = 300000000
		}}, "different seed domains"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			m := testManifest(t, dir, "C-1", "C-2")
			casesWith(t, dir, &m, tc.a, tc.b)
			bad := Preflight(m, nil)
			if got := problemsWith(bad, "B-AUTH-1"); len(got) != 1 || !strings.Contains(got[0], tc.want) {
				t.Fatalf("want one B-AUTH-1 refusal %q, got %v", tc.want, bad)
			}
		})
	}
}

// Every case's authority must verify, decode and be bound to the campaign
// cluster (a stale cohort is refused before any case runs).
func TestPreflightRefusesUnverifiedOrStaleAuthorities(t *testing.T) {
	for name, edit := range map[string]func(t *testing.T, dir string, m *Manifest){
		"unreadable authority": func(t *testing.T, dir string, m *Manifest) {
			raw, _ := json.Marshal(map[string]any{"root": m.Cases[0].Root, "pilot_authority": map[string]string{"path": "/a", "sha256": strings.Repeat("0", 64)}})
			m.Cases[0].Config = ref(t, dir, "cfg-x/C-1.json", string(raw))
		},
		"authority does not decode": func(t *testing.T, dir string, m *Manifest) {
			f := ref(t, dir, "authority/bad.json", `{"schema":"x"}`)
			raw, _ := json.Marshal(map[string]any{"root": m.Cases[0].Root, "pilot_authority": f})
			m.Cases[0].Config = ref(t, dir, "cfg-x/C-1.json", string(raw))
		},
		"authority bound to another cluster": func(t *testing.T, dir string, m *Manifest) {
			m.Cluster.ClusterUID = "5e5e0004-0000-4000-8000-5e5e00000004"
		},
		"authority bound to another context": func(t *testing.T, dir string, m *Manifest) {
			m.Cluster.KubeContext = "kind-arena-day9"
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			m := testManifest(t, dir, "C-1", "C-2")
			casesWith(t, dir, &m, &authSpec{rev3: true, id: "nf-c1", index: 0, count: 2}, &authSpec{rev3: true, id: "nf-c2", index: 1, count: 2})
			edit(t, dir, &m)
			if bad := Preflight(m, nil); len(problemsWith(bad, "C-1: pilot_authority")) == 0 {
				t.Fatalf("not refused: %v", bad)
			}
		})
	}
}

// Distinct roots are part of the rule (the manifest already requires them;
// the pair rule refuses a shared root on its own).
func TestPartitionConflictRefusesASharedRoot(t *testing.T) {
	a := production.PilotAuthority{CampaignID: production.PilotCampaignID, AuthorityRevision: production.PilotAuthorityRevisionCasePartitioned,
		SeedDomain: production.SeedDomain{Start: 1200000000, Size: 600000000}, CasePartition: &production.CasePartition{CaseID: "a", CaseIndex: 0, CaseCount: 2}}
	b := a
	b.CasePartition = &production.CasePartition{CaseID: "b", CaseIndex: 1, CaseCount: 2}
	root := filepath.Join(t.TempDir(), "r")
	if why := partitionConflict(caseAuthority{caseID: "C-1", root: root, a: &a}, caseAuthority{caseID: "C-2", root: root, a: &b}); !strings.Contains(why, "root") {
		t.Fatalf("shared root: %q", why)
	}
	if why := partitionConflict(caseAuthority{caseID: "C-1", root: root + "1", a: &a}, caseAuthority{caseID: "C-2", root: root + "2", a: &b}); why != "" {
		t.Fatalf("distinct cases refused: %q", why)
	}
}
