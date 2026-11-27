package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/remediation"
)

func TestInterventionAuditControlsFailClosedAndWriteOnce(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0o750); err != nil {
		t.Fatal(err)
	}
	mk := func(name string) string {
		p := filepath.Join(base, name)
		if err := os.Mkdir(p, 0o750); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ho, live, aud := mk("handoff"), mk("live"), mk("audit")
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if a, err := interventionAudit(env(nil), "ep-1", "", ""); a != nil || err != nil {
		t.Fatalf("off: %v %v", a, err)
	}
	for name, tc := range map[string]struct {
		m             map[string]string
		handoff, live string
		want          string
	}{
		"audit without handoff": {map[string]string{EnvInterventionAudit: aud}, "", "", "without"},
		"handoff without audit": {nil, ho, "", "needs"},
		"relative":              {map[string]string{EnvInterventionAudit: "audit"}, ho, "", "clean absolute"},
		"inside the handoff":    {map[string]string{EnvInterventionAudit: ho}, ho, "", "overlaps"},
		"holding the live lane": {map[string]string{EnvInterventionAudit: base}, ho, live, "overlaps"},
	} {
		if _, err := interventionAudit(env(tc.m), "ep-1", tc.handoff, tc.live); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	a, err := interventionAudit(env(map[string]string{EnvInterventionAudit: aud}), "ep-1", ho, live)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := interventionAudit(env(map[string]string{EnvInterventionAudit: aud}), "ep-1", ho, live); err == nil {
		t.Fatal("an episode's audit directory was reused")
	}
	now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	sum, err := a.Before(remediation.PreIntervention{Schema: remediation.PreInterventionSchema, EpisodeID: "ep-1", Action: remediation.ActionRestartWorkload, RecordedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(aud, "ep-1", preInterventionFile)
	b, _ := os.ReadFile(p)
	h := sha256.Sum256(b)
	if hex.EncodeToString(h[:]) != sum {
		t.Fatal("the returned sha256 is not the persisted bytes'")
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o444 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if _, err := a.Before(remediation.PreIntervention{Schema: remediation.PreInterventionSchema}); err == nil {
		t.Fatal("a second pre-intervention record was written")
	}
	if err := a.After(remediation.InterventionOutcome{Schema: remediation.InterventionOutcomeSchema, PreSHA256: sum, Outcome: remediation.OutcomeSucceeded}); err != nil {
		t.Fatal(err)
	}
	if err := a.After(remediation.InterventionOutcome{}); err == nil {
		t.Fatal("a second outcome was written")
	}
	if fi, _ := os.Stat(filepath.Join(aud, "ep-1")); fi.Mode().Perm() != 0o700 {
		t.Fatalf("episode audit dir mode %v", fi.Mode())
	}
}

// Overlap is judged on resolved paths: a symlinked parent cannot put the audit
// inside the handoff or live-lane directory (or them inside it); an
// unresolvable path refuses.
func TestInterventionAuditRefusesSymlinkOverlap(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0o750); err != nil {
		t.Fatal(err)
	}
	mk := func(p string) string {
		if err := os.MkdirAll(p, 0o750); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ho, live := mk(filepath.Join(base, "handoff")), mk(filepath.Join(base, "live"))
	mk(filepath.Join(ho, "audit"))              // a real directory inside the handoff dir
	viaLink := filepath.Join(base, "elsewhere") // a link that leads there
	if err := os.Symlink(ho, viaLink); err != nil {
		t.Fatal(err)
	}
	liveLink := filepath.Join(base, "live-link") // the live lane named through a link to a dir holding the audit
	auditTop := mk(filepath.Join(base, "top", "audit"))
	if err := os.Symlink(filepath.Join(base, "top"), liveLink); err != nil {
		t.Fatal(err)
	}
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for name, tc := range map[string]struct{ audit, handoff, live, want string }{
		"audit under a link into the handoff dir":         {filepath.Join(viaLink, "audit"), ho, live, "overlaps"},
		"live lane named through a link around the audit": {auditTop, ho, liveLink, "overlaps"},
		"unresolvable handoff dir":                        {auditTop, filepath.Join(base, "missing"), live, "cannot be resolved"},
	} {
		if _, err := interventionAudit(env(map[string]string{EnvInterventionAudit: tc.audit}), "ep-1", tc.handoff, tc.live); err == nil ||
			!strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	// apart, and reached through a link: accepted, and written at the resolved place
	other := mk(filepath.Join(base, "evidence", "audit"))
	link := filepath.Join(base, "audit-link")
	if err := os.Symlink(filepath.Join(base, "evidence"), link); err != nil {
		t.Fatal(err)
	}
	a, err := interventionAudit(env(map[string]string{EnvInterventionAudit: filepath.Join(link, "audit")}), "ep-1", ho, live)
	if err != nil || a == nil {
		t.Fatalf("apart: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(other, "ep-1")); err != nil || !fi.IsDir() {
		t.Fatalf("not created at the resolved directory: %v", err)
	}
}
