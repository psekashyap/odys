package export_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/archive/archivetest"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/brainplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/export"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/resource"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/synth"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
)

// Approval tests run on LABELLED SYNTHETIC evidence with generated TEST
// keys. They exercise every refusal of the approval chain; a TEST key can
// never authorize SEALED_EXPORT, so no test produces a sealed export.

const pinnedRev = "614ed667c29a4ca94f823b64965d1bf25f6b3009"

type signer struct {
	priv       []byte
	anchorPath string
	anchorSHA  string // pinned in operator configuration
	anchor     *approval.Anchor
}

func testSigner(t *testing.T) signer {
	t.Helper()
	sk, ak, err := approval.GenerateKey("TEST OPERATOR (synthetic verification only)", approval.PurposeTest, time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir() // held apart from the evidence copy and the output
	kp := filepath.Join(dir, "key.json")
	kb, _ := approval.MarshalSigningKey(sk)
	ab, _ := approval.MarshalAnchor(ak)
	ap := filepath.Join(dir, "anchor.json")
	if os.WriteFile(kp, kb, 0o600) != nil || os.WriteFile(ap, ab, 0o644) != nil {
		t.Fatal("write key")
	}
	_, priv, err := approval.LoadSigningKey(kp)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(ab)
	pinned := hex.EncodeToString(sum[:])
	an, _, err := approval.LoadAnchor(ap, nil, pinned)
	if err != nil {
		t.Fatal(err)
	}

	return signer{priv: priv, anchorPath: ap, anchorSHA: pinned, anchor: an}
}

// plan runs odys-export --plan-sources on ev and stores the manifest.
func plan(t *testing.T, ev synth.Evidence) string {
	t.Helper()
	o := opts(ev, "")
	o.PlanSources = true
	res, err := export.Run(o)
	if err != nil || res.Plan == nil {
		t.Fatalf("plan: %v", err)
	}
	b, _ := json.Marshal(res.Plan)
	p := filepath.Join(t.TempDir(), "consumed.json")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}

	return p
}

func draft(t *testing.T, ev synth.Evidence, out string) approval.Approval {
	t.Helper()
	a, err := approval.Draft(approval.DraftInput{ApprovalID: "test-approval-001", Operator: "TEST OPERATOR", ConsumedSources: plan(t, ev),
		Statement: "TEST FIXTURE: synthetic verification only, not an evidence approval", EvidenceRoot: ev.Root, CaseRoot: ev.CaseRoot,
		CaseResult: ev.CaseResult, Destination: out, Classification: filepath.Join(testkit.ModuleRoot(), "CLASSIFICATION.json"),
		OracleArenaRevision: pinnedRev, ValidFor: time.Hour})
	if err != nil {
		t.Fatal(err)
	}

	return a
}

func (s signer) write(t *testing.T, a approval.Approval) string {
	t.Helper()
	b, err := approval.Sign(a, s.priv)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "approval.json")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}

	return p
}

func TestApprovedSyntheticExportStaysSynthetic(t *testing.T) {
	ev := evidence(t, synth.Default)
	out := filepath.Join(t.TempDir(), "bundle")
	s := testSigner(t)
	o := opts(ev, out)
	o.Approval, o.TrustAnchor, o.TrustAnchorSHA256 = s.write(t, draft(t, ev, out)), s.anchorPath, s.anchorSHA
	res, err := export.Run(o)
	if err != nil {
		t.Fatal(err)
	}
	ap := res.Provenance.Approval
	if res.Kind != bundle.KindSyntheticTest || ap.Status != "VERIFIED" || ap.KeyPurpose != approval.PurposeTest || ap.Statement != approval.Statement {
		t.Fatalf("approved synthetic export: kind %s, approval %+v", res.Kind, ap)
	}
	raw, _ := os.ReadFile(o.Approval)
	if got, err := os.ReadFile(filepath.Join(out, "evaluator", export.ApprovalMember)); err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("evaluator/APPROVAL.json is not the signed approval byte for byte: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "brain", export.ApprovalMember)); err == nil {
		t.Fatal("the approval reached the Brain partition")
	}
	// the evaluator plane re-verifies it against the anchor ...
	if _, err := evalplane.Open(evalplane.Options{BundleDir: out, AllowSynthetic: true, TrustAnchor: s.anchor}); err != nil {
		t.Fatalf("evaluator plane refused a verified approval: %v", err)
	}
	// ... and refuses it against an anchor that does not hold the key
	if _, err := evalplane.Open(evalplane.Options{BundleDir: out, AllowSynthetic: true, TrustAnchor: testSigner(t).anchor}); err == nil {
		t.Fatal("evaluator plane accepted an approval its trust anchor cannot verify")
	}
}

func TestApprovalRefusals(t *testing.T) {
	s := testSigner(t)
	stranger := testSigner(t)
	type setup struct {
		ev  synth.Evidence
		out string
		o   export.Options
	}
	fresh := func() setup {
		ev := evidence(t, synth.Default)
		out := filepath.Join(t.TempDir(), "bundle")

		return setup{ev, out, opts(ev, out)}
	}
	cases := []struct {
		name string
		mk   func() export.Options
		code string
	}{
		{"approval without trust anchor", func() export.Options {
			x := fresh()
			x.o.Approval = s.write(t, draft(t, x.ev, x.out))

			return x.o
		}, export.EApprovalInvalid},
		{"flipped byte in the signed approval", func() export.Options {
			x := fresh()
			p := s.write(t, draft(t, x.ev, x.out))
			b, _ := os.ReadFile(p)
			_ = os.WriteFile(p, bytes.Replace(b, []byte("test-approval-001"), []byte("test-approval-002"), 1), 0o644)
			x.o.Approval, x.o.TrustAnchor, x.o.TrustAnchorSHA256 = p, s.anchorPath, s.anchorSHA

			return x.o
		}, export.EApprovalInvalid},
		{"signed by a key outside the trust anchor", func() export.Options {
			x := fresh()
			x.o.Approval, x.o.TrustAnchor, x.o.TrustAnchorSHA256 = stranger.write(t, draft(t, x.ev, x.out)), s.anchorPath, s.anchorSHA

			return x.o
		}, export.EUntrustedKey},
		{"expired approval", func() export.Options {
			x := fresh()
			a := draft(t, x.ev, x.out)
			a.IssuedAt, a.ExpiresAt = time.Now().Add(-3*time.Hour).UTC().Format(time.RFC3339), time.Now().Add(-2*time.Hour).UTC().Format(time.RFC3339)
			x.o.Approval, x.o.TrustAnchor, x.o.TrustAnchorSHA256 = s.write(t, a), s.anchorPath, s.anchorSHA

			return x.o
		}, export.EApprovalInvalid},
		{"approval for another case id", func() export.Options {
			x := fresh()
			a := draft(t, x.ev, x.out)
			a.CaseID = "another-case"
			x.o.Approval, x.o.TrustAnchor, x.o.TrustAnchorSHA256 = s.write(t, a), s.anchorPath, s.anchorSHA

			return x.o
		}, export.EApprovalMismatch},
		{"substituted evidence: approval of one copy, export of another", func() export.Options {
			x := fresh()
			other := evidence(t, synth.CanaryOptions)
			x.o.Approval, x.o.TrustAnchor, x.o.TrustAnchorSHA256 = s.write(t, draft(t, other, x.out)), s.anchorPath, s.anchorSHA

			return x.o
		}, export.EApprovalMismatch},
		{"substituted CASE-RESULT after approval", func() export.Options {
			x := fresh()
			x.o.Approval, x.o.TrustAnchor, x.o.TrustAnchorSHA256 = s.write(t, draft(t, x.ev, x.out)), s.anchorPath, s.anchorSHA
			b, _ := os.ReadFile(x.ev.CaseResult)
			_ = os.WriteFile(x.ev.CaseResult, append(b, '\n'), 0o644)

			return x.o
		}, export.EApprovalMismatch},
		{"altered evidence-root authorization after approval", func() export.Options {
			x := fresh()
			x.o.Approval, x.o.TrustAnchor, x.o.TrustAnchorSHA256 = s.write(t, draft(t, x.ev, x.out)), s.anchorPath, s.anchorSHA
			p := filepath.Join(x.ev.Root, export.AuthorizationFile)
			b, _ := os.ReadFile(p)
			_ = os.WriteFile(p, bytes.Replace(b, []byte(`"statement": "`), []byte(`"statement": "ALTERED `), 1), 0o644)

			return x.o
		}, export.EApprovalMismatch},
		{"different destination", func() export.Options {
			x := fresh()
			x.o.Approval, x.o.TrustAnchor, x.o.TrustAnchorSHA256 = s.write(t, draft(t, x.ev, x.out)), s.anchorPath, s.anchorSHA
			x.o.Out = filepath.Join(t.TempDir(), "elsewhere")

			return x.o
		}, export.EApprovalMismatch},
		{"trust anchor inside the evidence copy", func() export.Options {
			x := fresh()
			b, _ := os.ReadFile(s.anchorPath)
			inside := filepath.Join(x.ev.Root, "anchor.json")
			_ = os.WriteFile(inside, b, 0o644)
			x.o.Approval, x.o.TrustAnchor, x.o.TrustAnchorSHA256 = s.write(t, draft(t, x.ev, x.out)), inside, s.anchorSHA

			return x.o
		}, export.EApprovalInvalid},
		{"trust anchor and approval both replaced (attacker's key)", func() export.Options {
			x := fresh()
			x.o.Approval, x.o.TrustAnchor, x.o.TrustAnchorSHA256 = stranger.write(t, draft(t, x.ev, x.out)), stranger.anchorPath, s.anchorSHA

			return x.o
		}, export.EApprovalInvalid},
		{"trust anchor replaced, approval kept", func() export.Options {
			x := fresh()
			x.o.Approval, x.o.TrustAnchor, x.o.TrustAnchorSHA256 = s.write(t, draft(t, x.ev, x.out)), stranger.anchorPath, s.anchorSHA

			return x.o
		}, export.EApprovalInvalid},
		{"no pinned trust-anchor identity", func() export.Options {
			x := fresh()
			x.o.Approval, x.o.TrustAnchor = s.write(t, draft(t, x.ev, x.out)), s.anchorPath

			return x.o
		}, export.EApprovalInvalid},
		{"approval without a signature", func() export.Options {
			x := fresh()
			p := s.write(t, draft(t, x.ev, x.out))
			var sg approval.Signed
			b, _ := os.ReadFile(p)
			_ = json.Unmarshal(b, &sg)
			sg.Signature = ""
			b, _ = json.Marshal(sg)
			_ = os.WriteFile(p, b, 0o644)
			x.o.Approval, x.o.TrustAnchor, x.o.TrustAnchorSHA256 = p, s.anchorPath, s.anchorSHA

			return x.o
		}, export.EApprovalInvalid},
		{"evaluator-private record (no stage seal) changed after approval", func() export.Options {
			x := fresh()
			x.o.Approval, x.o.TrustAnchor, x.o.TrustAnchorSHA256 = s.write(t, draft(t, x.ev, x.out)), s.anchorPath, s.anchorSHA
			// eligibility.json is bound by no stage seal and no other record:
			// without the approval's consumed-source manifest this change
			// would pass every other check
			el := filepath.Join(x.ev.CaseRoot, "evaluator-private", "P000001", "external-dq", "out", "eligibility.json")
			b, err := os.ReadFile(el)
			if err != nil {
				t.Fatal(err)
			}
			_ = os.WriteFile(el, append(b, ' '), 0o644)

			return x.o
		}, export.EApprovalMismatch},
	}
	for _, c := range cases {
		o := c.mk()
		_, err := export.Run(o)
		if export.CodeOf(err) != c.code {
			t.Errorf("%s: got %v, want %s", c.name, err, c.code)
		}
		t.Logf("%s: %v", c.name, err)
		if _, err := os.Stat(filepath.Join(o.Out, "BUNDLE.json")); err == nil {
			t.Errorf("%s: a refused export wrote a bundle", c.name)
		}
	}
}

func TestExportDeadline(t *testing.T) {
	ev := evidence(t, synth.Default)
	out := filepath.Join(t.TempDir(), "bundle")
	o := opts(ev, out)
	o.Timeout = time.Nanosecond
	_, err := export.Run(o)
	if export.CodeOf(err) != export.EResourceLimit || !strings.Contains(err.Error(), "max_export_duration") {
		t.Fatalf("expired export: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "BUNDLE.json")); err == nil {
		t.Fatal("an expired export wrote a bundle")
	}
}

func TestServerDecodePreflight(t *testing.T) {
	ev := evidence(t, synth.Default)
	out := filepath.Join(t.TempDir(), "bundle")
	if _, err := export.Run(opts(ev, out)); err != nil {
		t.Fatal(err)
	}
	restore := resource.WithPreflightBudget(64 << 10) // far below one episode x 16
	defer restore()
	if _, err := brainplane.Open(out, true); !errors.Is(err, resource.ErrLimit) {
		t.Fatalf("Brain plane decoded beyond its memory budget: %v", err)
	}
	if _, err := evalplane.Open(evalplane.Options{BundleDir: out, AllowSynthetic: true}); !errors.Is(err, resource.ErrLimit) {
		t.Fatalf("evaluator plane decoded beyond its memory budget: %v", err)
	}
	restore()
	if _, err := brainplane.Open(out, true); err != nil {
		t.Fatalf("within budget: %v", err)
	}
}

// TestPlanSources: the plan verifies the source, writes nothing and lists
// every consumed file, including evaluator-private records that no stage
// seal covers.
func TestPlanSources(t *testing.T) {
	ev := evidence(t, synth.Default)
	before, _ := archivetest.TreeState(ev.Root)
	o := opts(ev, "")
	o.PlanSources = true
	res, err := export.Run(o)
	if err != nil || res.Plan == nil {
		t.Fatal(err)
	}
	if after, _ := archivetest.TreeState(ev.Root); after != before {
		t.Fatal("planning changed the source")
	}
	var private, seals int
	for _, s := range res.Plan.Sources {
		if strings.Contains(s.Path, "/evaluator-private/") {
			private++
		}
		if strings.HasSuffix(s.Path, "/SHA256SUMS") {
			seals++
		}
	}
	if private < 5 || seals != 2 || len(res.Plan.SyntheticSignatures) == 0 || res.Plan.CaseID == "" {
		t.Fatalf("plan: %d private, %d seals, %d sources, signatures %v", private, seals, len(res.Plan.Sources), res.Plan.SyntheticSignatures)
	}
}

// TestStreamingExportIsBoundedByElement: the BrainView is verified and
// projected element by element, so a decode budget far below the two views
// (the G3 whole-view refusal) no longer refuses the export; one element
// above the element budget is a RESOURCE_LIMIT.
func TestStreamingExportIsBoundedByElement(t *testing.T) {
	ev := evidence(t, synth.Default)
	var sizes []int64
	stores, _ := filepath.Glob(filepath.Join(ev.CaseRoot, "episodes", "P*", "run", "archive"))
	for _, st := range stores {
		ids, _ := filepath.Glob(filepath.Join(st, "episodes", "*"))
		r, err := os.OpenRoot(st)
		if err != nil || len(ids) != 1 {
			t.Fatalf("%s: %v", st, err)
		}
		v, err := archive.Open(r, filepath.Base(ids[0]), archive.Options{Limits: archive.Limits{}.Normalize()})
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, v.BrainViewSize)
	}
	if len(sizes) != 2 {
		t.Fatalf("slots: %v", sizes)
	}
	budget := (max(sizes[0], sizes[1]) + min(sizes[0], sizes[1])/2) * resource.Amplification
	restore := resource.WithPreflightBudget(budget)
	_, err := export.Run(opts(ev, filepath.Join(t.TempDir(), "bundle")))
	restore()
	if err != nil {
		t.Fatalf("streaming export under a budget below two whole views: %v", err)
	}
	o := opts(ev, filepath.Join(t.TempDir(), "bundle"))
	o.Limits.MaxElementBytes = 256
	_, err = export.Run(o)
	if export.CodeOf(err) != export.EResourceLimit || !strings.Contains(err.Error(), "max_element_bytes") {
		t.Fatalf("element above the element budget: %v", err)
	}
	if _, err := os.Stat(filepath.Join(o.Out, "BUNDLE.json")); err == nil {
		t.Fatal("a refused export wrote a bundle")
	}
}
