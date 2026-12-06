package d9live_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/externaldq"
)

func dqTools(t *testing.T, generation string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "tools", "data-quality", generation))
	if err != nil {
		t.Fatal(err)
	}

	return p
}

// The run configuration that selects a generation is the decision: v4 and
// the C14-COMPOUND v4c resolve AUTHORITATIVE with no adoption record (Rule 4)
// and record the measured sha256 of the tool files they found (never a hash
// kept in source: Rule 6). Every other name, the other generation's files
// and a missing file refuse.
func TestResolveDQAuthorityMeasuresTheTools(t *testing.T) {
	v4, err := d9live.ResolveDQAuthority(d9live.DQAuthorityV4, dqTools(t, "v4"))
	if err != nil || v4.Status != externaldq.StatusAuthoritative || v4.Name != d9live.DQAuthorityV4 || v4.CompoundBound {
		t.Fatalf("v4 %+v %v", v4, err)
	}
	v4c, err := d9live.ResolveDQAuthority(d9live.DQAuthorityV4C, dqTools(t, "v4c"))
	if err != nil || v4c.Status != externaldq.StatusAuthoritative || v4c.Name != d9live.DQAuthorityV4C || !v4c.CompoundBound {
		t.Fatalf("v4c %+v %v", v4c, err)
	}
	for _, c := range []struct{ name, dir string }{
		{d9live.DQAuthorityV4, "v4c"}, {d9live.DQAuthorityV4C, "v4"},
		{d9live.DQAuthorityV3, "v3"}, {externaldq.AuthorityV1().Name, "v1"}, {externaldq.AuthorityV2Proposed().Name, "v2"}, {"", "v4"},
	} {
		a, err := d9live.ResolveDQAuthority(c.name, dqTools(t, c.dir))
		if !errors.Is(err, d9live.ErrDQAuthority) || a.Status == externaldq.StatusAuthoritative {
			t.Errorf("%q over %s: %+v %v", c.name, c.dir, a, err)
		}
	}
	// Edited tools are measured and recorded as they are; a missing tool refuses (X02).
	bad := t.TempDir()
	for _, f := range []string{"stage_evidence_dq_v4c.py", "c4_training_eligibility_v4c.py", "c4_corpus_build_v4c.py"} {
		b, err := os.ReadFile(filepath.Join(dqTools(t, "v4c"), f))
		if err != nil {
			t.Fatal(err)
		}
		if f == "c4_corpus_build_v4c.py" {
			b = append(b, '\n')
		}
		if err := os.WriteFile(filepath.Join(bad, f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	edited, err := d9live.ResolveDQAuthority(d9live.DQAuthorityV4C, bad)
	if err != nil || edited.Tools[externaldq.ToolCorpusBuild] == v4c.Tools[externaldq.ToolCorpusBuild] ||
		edited.Tools[externaldq.ToolDQ] != v4c.Tools[externaldq.ToolDQ] {
		t.Errorf("edited v4c tools are not measured: %+v %v", edited.Tools, err)
	}
	if err := os.Remove(filepath.Join(bad, "c4_corpus_build_v4c.py")); err != nil {
		t.Fatal(err)
	}
	if _, err := d9live.ResolveDQAuthority(d9live.DQAuthorityV4C, bad); !errors.Is(err, d9live.ErrDQAuthority) {
		t.Errorf("a missing v4c tool: %v", err)
	}
}
