//go:build linux && (amd64 || arm64) && odys_testpolicy

package releasedemo

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/releasetool"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/testkit"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/trustconfig"
)

// TestOfflineReleaseWorkflowWithTestAuthority drives the release tool end to
// end with disposable TEST keys: Keyset Authority and RELEASE keys, a
// keyset, the evaluator binding of a sealed-shaped TEST FIXTURE, a release,
// a deployment pin, the installation plan, and an installation into a
// disposable root-owned directory with the plan's owners and modes. The
// tool's own verification (Production only) refuses the TEST authority, as
// a server would; the TEST policy of this tagged build then verifies what
// the servers would verify under a TEST deployment, including rollback,
// substitution and revocation refusals.
func TestOfflineReleaseWorkflowWithTestAuthority(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to create a root-owned trust directory (the gate runs this as root)")
	}
	root := testkit.ModuleRoot()
	bin := filepath.Join(t.TempDir(), "odys-release")
	build := exec.Command("go", "build", "-trimpath", "-o", bin, "./cmd/odys-release")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	tool := func(want string, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &errb
		err := cmd.Run()
		if want == "" && err != nil {
			t.Fatalf("odys-release %v: %v\n%s", args, err, errb.String())
		}
		if want != "" && (err == nil || !strings.Contains(errb.String(), want)) {
			t.Fatalf("odys-release %v: %v %q, want a refusal containing %q", args, err, errb.String(), want)
		}

		return out.String()
	}
	field := func(out, name string) string {
		t.Helper()
		m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + ` ([0-9a-f]+)$`).FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("no %s in %q", name, out)
		}
		return m[1]
	}
	now := time.Now().UTC().Truncate(time.Second)
	ts := func(d time.Duration) string { return now.Add(d).Format("2006-01-02T15:04:05Z") }

	// the operator's private key directory and staging area
	keys := filepath.Join(t.TempDir(), "keys")
	if err := os.Mkdir(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	st := filepath.Join(t.TempDir(), "staging")
	if err := os.MkdirAll(filepath.Join(st, "releases"), 0o755); err != nil {
		t.Fatal(err)
	}
	fx := testkit.SealedFixture(t, filepath.Join(t.TempDir(), "sealed"))
	anchorPath := filepath.Join(st, "approval-anchor.json")
	if err := os.WriteFile(anchorPath, fx.AnchorBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	web := filepath.Join(t.TempDir(), "web")
	for rel, body := range map[string]string{"index.html": "<!doctype html><title>odys</title>", "assets/app-1.js": "console.log('release')"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(web, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(web, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const deploy, relID = "odys-test-deploy-r5", "rel-test-0001"
	const brainOrigin, evalOrigin = "https://brain.odys.test", "https://eval.odys.test"

	// 1. keys: a Keyset Authority and a RELEASE key, both TEST authority
	ka := tool("", "ka-keygen", "--operator", "odys-test-keyset-authority", "--key-out", filepath.Join(keys, "ka.json"))
	kaFP := field(ka, "authority-fingerprint")
	tool("", "release-keygen", "--operator", "odys-test-release-authority", "--not-before", ts(-24*time.Hour), "--not-after", ts(90*24*time.Hour),
		"--key-out", filepath.Join(keys, "ra.json"), "--entry-out", filepath.Join(keys, "ra.entry.json"))
	// 2. the keyset
	ks := tool("", "keyset", "sign", "--ka-key", filepath.Join(keys, "ka.json"), "--deployment-id", deploy, "--environment", "TEST", "--sequence", "4",
		"--issued-at", ts(-time.Hour), "--expires-at", ts(30*24*time.Hour), "--key-entry", filepath.Join(keys, "ra.entry.json"), "--out", filepath.Join(st, "keyset.json"))
	// 3. the evaluator binding of the sealed bundle; first the refusals: an anchor other than the export-time one
	//    (same keys, other bytes), a provenance without oracle PASS, a provenance whose oracle results digest does
	//    not recompute (edited copies of the fixture, resealed so that every seal is valid)
	otherAnchor := filepath.Join(t.TempDir(), "anchor-other.json")
	if err := os.WriteFile(otherAnchor, append(append([]byte(nil), fx.AnchorBytes...), '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	tool("anchor other than the one given", "binding", "--bundle", fx.Dir, "--release-id", relID, "--deployment-id", deploy, "--environment", "TEST", "--anchor", otherAnchor,
		"--out", filepath.Join(t.TempDir(), "refused.eval.json"))
	editedFixture := func(name string, edit func(prov map[string]any)) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), name)
		if out, err := exec.Command("cp", "-a", fx.Dir, dir).CombinedOutput(); err != nil {
			t.Fatalf("cp: %v %s", err, out)
		}
		pp := filepath.Join(dir, "evaluator", "PROVENANCE.json")
		raw, err := os.ReadFile(pp)
		if err != nil {
			t.Fatal(err)
		}
		var prov map[string]any
		if err := json.Unmarshal(raw, &prov); err != nil {
			t.Fatal(err)
		}
		edit(prov)
		out, err := json.Marshal(prov)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pp, out, 0o644); err != nil {
			t.Fatal(err)
		}
		testkit.ResealFixture(t, dir)
		return dir
	}
	noPass := editedFixture("no-pass", func(prov map[string]any) { prov["oracle"].(map[string]any)["status"] = "NOT_RUN" })
	tool("no oracle parity PASS", "binding", "--bundle", noPass, "--release-id", relID, "--deployment-id", deploy, "--environment", "TEST", "--anchor", anchorPath,
		"--out", filepath.Join(t.TempDir(), "refused.eval.json"))
	badDigest := editedFixture("bad-digest", func(prov map[string]any) {
		prov["oracle"].(map[string]any)["results_sha256"] = strings.Repeat("ab", 32)
	})
	tool("results_sha256 is not the digest", "binding", "--bundle", badDigest, "--release-id", relID, "--deployment-id", deploy, "--environment", "TEST", "--anchor", anchorPath,
		"--out", filepath.Join(t.TempDir(), "refused.eval.json"))
	badClass := editedFixture("bad-class", func(prov map[string]any) { prov["classification_sha256"] = strings.Repeat("cd", 32) })
	tool("approves a classification other than", "binding", "--bundle", badClass, "--release-id", relID, "--deployment-id", deploy, "--environment", "TEST", "--anchor", anchorPath,
		"--out", filepath.Join(t.TempDir(), "refused.eval.json"))
	// the fixture's approval is a TEST-purpose key: a PRODUCTION deployment refuses it (as the production evaluator does)
	tool("the PRODUCTION environment requires OPERATOR", "binding", "--bundle", fx.Dir, "--release-id", relID, "--deployment-id", deploy, "--environment", "PRODUCTION", "--anchor", anchorPath,
		"--out", filepath.Join(t.TempDir(), "refused.eval.json"))
	bd := tool("", "binding", "--bundle", fx.Dir, "--release-id", relID, "--deployment-id", deploy, "--environment", "TEST", "--anchor", anchorPath,
		"--out", filepath.Join(st, "releases", relID+".eval.json"))
	commitment := field(bd, "evaluator-binding-sha256")
	// 4. the release
	rl := tool("", "release", "sign", "--key", filepath.Join(keys, "ra.json"), "--deployment-id", deploy, "--release-id", relID, "--sequence", "7",
		"--bundle", fx.Dir, "--web-dir", web, "--brain-origin", brainOrigin, "--evaluator-origin", evalOrigin,
		"--binding", filepath.Join(st, "releases", relID+".eval.json"), "--anchor", anchorPath, "--environment", "TEST", "--issued-at", ts(-time.Hour), "--not-before", ts(-time.Hour),
		"--expires-at", ts(7*24*time.Hour), "--out", filepath.Join(st, "releases", relID+".json"))
	if field(rl, "evaluator-binding-sha256") != commitment || field(rl, "bundle-id") != fx.BundleID {
		t.Fatal("the release does not commit to the binding and bundle it was given")
	}
	// 4b. a well-formed binding naming this release and deployment but stating facts that are not this bundle's
	//     (another case, another provenance) is refused by release sign: the tool re-reads the sealed records and
	//     a release commits only to facts it has matched itself
	bindRaw, err := os.ReadFile(filepath.Join(st, "releases", relID+".eval.json"))
	if err != nil {
		t.Fatal(err)
	}
	var goodBinding evalbind.Binding
	if err := release.DecodeCanonical(bindRaw, &goodBinding); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(b *evalbind.Binding){
		"another case":       func(b *evalbind.Binding) { b.CaseID = "other-case-01" },
		"another provenance": func(b *evalbind.Binding) { b.ProvenanceSHA256 = strings.Repeat("ab", 32) },
	} {
		b := goodBinding
		b.EpisodeIDs = append([]string(nil), goodBinding.EpisodeIDs...)
		mutate(&b)
		raw, err := release.Canonical(b)
		if err != nil {
			t.Fatal(err)
		}
		foreign := filepath.Join(t.TempDir(), "foreign.eval.json")
		if err := os.WriteFile(foreign, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		refused := filepath.Join(t.TempDir(), "refused.json")
		tool("the binding does not match the bundle's records", "release", "sign", "--key", filepath.Join(keys, "ra.json"), "--deployment-id", deploy, "--release-id", relID, "--sequence", "7",
			"--bundle", fx.Dir, "--web-dir", web, "--brain-origin", brainOrigin, "--evaluator-origin", evalOrigin,
			"--binding", foreign, "--anchor", anchorPath, "--environment", "TEST", "--issued-at", ts(-time.Hour), "--not-before", ts(-time.Hour),
			"--expires-at", ts(7*24*time.Hour), "--out", refused)
		if _, err := os.Lstat(refused); err == nil {
			t.Fatalf("%s: a refused release left --out", name)
		}
	}
	// 5. the deployment pin
	tool("", "pin", "--deployment-id", deploy, "--environment", "TEST", "--brain-origin", brainOrigin, "--evaluator-origin", evalOrigin,
		"--ka-fingerprint", kaFP, "--keyset", filepath.Join(st, "keyset.json"), "--min-keyset-sequence", "3",
		"--release", filepath.Join(st, "releases", relID+".json"), "--min-release-sequence", "5", "--anchor", anchorPath,
		"--clock-floor", ts(-30*24*time.Hour), "--out", filepath.Join(st, "deployment.json"))
	_ = ks
	// 6. the tool's own verification is Production only: TEST authority is refused, as a server refuses it
	tool(string(release.CodeTestAuthority), "verify", "--deployment", filepath.Join(st, "deployment.json"), "--keyset", filepath.Join(st, "keyset.json"),
		"--release", filepath.Join(st, "releases", relID+".json"), "--binding", filepath.Join(st, "releases", relID+".eval.json"),
		"--anchor", anchorPath, "--bundle", fx.Dir, "--web-dir", web)
	// 6b. the tool's verification core (releasetool.Verify, the code the command runs under Production) verifies the
	//     set under the TEST policy of this tagged build, step by step, and refuses every substitution
	readAll := func(p string) []byte {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	tool("", "keyset", "sign", "--ka-key", filepath.Join(keys, "ka.json"), "--deployment-id", deploy, "--environment", "TEST", "--sequence", "4",
		"--issued-at", ts(-2*time.Hour), "--expires-at", ts(30*24*time.Hour), "--key-entry", filepath.Join(keys, "ra.entry.json"), "--out", filepath.Join(st, "keyset-alt.json"))
	good := releasetool.VerifyInput{Deployment: readAll(filepath.Join(st, "deployment.json")), Keyset: readAll(filepath.Join(st, "keyset.json")),
		Release: readAll(filepath.Join(st, "releases", relID+".json")), Binding: readAll(filepath.Join(st, "releases", relID+".eval.json")),
		Anchor: fx.AnchorBytes, BundleDir: fx.Dir, WebDir: web}
	var steps []string
	if err := releasetool.Verify(good, release.TestOnlyPolicy(), now, func(l string) { steps = append(steps, l) }); err != nil {
		t.Fatalf("TEST verification: %v", err)
	}
	if len(steps) != 7 || !strings.HasPrefix(steps[6], "web:") {
		t.Fatalf("verification steps: %q", steps)
	}
	if err := releasetool.Verify(good, release.Production(), now, func(string) {}); release.CodeOf(err) != release.CodeTestAuthority {
		t.Fatalf("the core accepted TEST authority under Production: %v", err)
	}
	// a resealed copy of the bundle (same partitions, another descriptor), a web build with one more file
	altered := filepath.Join(t.TempDir(), "altered")
	if out, err := exec.Command("cp", "-a", fx.Dir, altered).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v %s", err, out)
	}
	ab := bytes.Replace(readAll(filepath.Join(altered, "BUNDLE.json")), []byte(`"created_by":"`), []byte(`"created_by":"altered copy; `), 1)
	if err := os.WriteFile(filepath.Join(altered, "BUNDLE.json"), ab, 0o644); err != nil {
		t.Fatal(err)
	}
	if testkit.ResealFixture(t, altered).BundleID == fx.BundleID {
		t.Fatal("the altered copy has the fixture's bundle id")
	}
	webX := filepath.Join(t.TempDir(), "webx")
	if out, err := exec.Command("cp", "-a", web, webX).CombinedOutput(); err != nil {
		t.Fatalf("cp: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(webX, "assets", "extra-1.js"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	flip := func(b []byte) []byte { c := append([]byte(nil), b...); c[len(c)/2] ^= 1; return c }
	for _, tc := range []struct {
		name string
		mut  func(in *releasetool.VerifyInput)
		want string
	}{
		{"keyset valid but not the pinned one", func(in *releasetool.VerifyInput) { in.Keyset = readAll(filepath.Join(st, "keyset-alt.json")) }, "keyset: not the keyset the deployment pins"},
		{"keyset bytes altered", func(in *releasetool.VerifyInput) { in.Keyset = append(in.Keyset, '\n') }, "keyset:"},
		{"release bytes altered", func(in *releasetool.VerifyInput) { in.Release = flip(in.Release) }, "release:"},
		{"binding bytes altered", func(in *releasetool.VerifyInput) { in.Binding = flip(in.Binding) }, "binding:"},
		{"anchor not the pinned one", func(in *releasetool.VerifyInput) { in.Anchor = append(in.Anchor, '\n') }, "anchor:"},
		{"another descriptor over the same partitions", func(in *releasetool.VerifyInput) { in.BundleDir = altered }, "bundle:"},
		{"web build changed", func(in *releasetool.VerifyInput) { in.WebDir = webX }, "web:"},
		{"bundle without its binding", func(in *releasetool.VerifyInput) { in.Binding = nil }, "--bundle needs --binding"},
		{"bundle without the anchor", func(in *releasetool.VerifyInput) { in.Anchor = nil }, "--bundle needs --anchor"},
	} {
		in := good
		tc.mut(&in)
		err := releasetool.Verify(in, release.TestOnlyPolicy(), now, func(string) {})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: %v (want %q)", tc.name, err, tc.want)
		}
	}
	// 7. the installation plan writes nothing; this test performs it on a disposable root-owned directory
	trust, err := os.MkdirTemp("/var/lib", "odys-releasedemo-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if strings.HasPrefix(trust, "/var/lib/odys-releasedemo-test-") {
			_ = os.RemoveAll(trust)
		}
	})
	plan := tool("", "install-plan", "--staging", st, "--trust-dir", trust, "--eval-group", "990")
	if !strings.Contains(plan, "install -m 0640 -o root -g 990") || !strings.Contains(plan, relID+".eval.json") {
		t.Fatalf("plan: %s", plan)
	}
	install := func() {
		t.Helper()
		if err := os.Chmod(trust, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(trust, "releases"), 0o755); err != nil {
			t.Fatal(err)
		}
		put := func(rel string, mode os.FileMode, gid int) {
			b, err := os.ReadFile(filepath.Join(st, rel))
			if err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(trust, rel)
			_ = os.Remove(p)
			if err := os.WriteFile(p, b, mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(p, 0, gid); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p, mode); err != nil {
				t.Fatal(err)
			}
		}
		put("releases/"+relID+".json", 0o644, 0)
		put("releases/"+relID+".eval.json", 0o640, 990)
		put("keyset.json", 0o644, 0)
		put("approval-anchor.json", 0o640, 990)
		put("deployment.json", 0o644, 0)
	}
	install()
	// 8. the dry run a server would make, under Production: TEST authority refused
	tool(string(release.CodeTestAuthority), "check-installed", "--trust-dir", trust, "--role", "evaluator", "--uid", "65534", "--gids", "65534,990")
	// 9. under the TEST policy (tagged builds only) the installation verifies for both roles, and the
	//    binding matches the fixture's facts
	brain := trustconfig.ServerIdentity{UID: 65534, GIDs: []uint32{65534}}
	eval := trustconfig.ServerIdentity{UID: 65534, GIDs: []uint32{65534, 990}}
	if _, err := trustconfig.Load(trust, trustconfig.RoleBrain, brain, release.TestOnlyPolicy(), now); err != nil {
		t.Fatalf("Brain role: %v", err)
	}
	a, err := trustconfig.Load(trust, trustconfig.RoleEvaluator, eval, release.TestOnlyPolicy(), now)
	if err != nil {
		t.Fatalf("evaluator role: %v", err)
	}
	// the dry-run core the command runs under Production, here under the TEST policy, for both identities
	for _, id := range []struct {
		role trustconfig.Role
		id   trustconfig.ServerIdentity
	}{{trustconfig.RoleBrain, brain}, {trustconfig.RoleEvaluator, eval}} {
		var lines []string
		if _, err := releasetool.CheckInstalled(trust, id.role, id.id, release.TestOnlyPolicy(), now, func(l string) { lines = append(lines, l) }); err != nil {
			t.Fatalf("check-installed core, %v: %v", id.role, err)
		}
		if want := map[trustconfig.Role]int{trustconfig.RoleBrain: 1, trustconfig.RoleEvaluator: 2}[id.role]; len(lines) != want {
			t.Fatalf("check-installed core, %v: %q", id.role, lines)
		}
	}
	if _, err := releasetool.CheckInstalled(trust, trustconfig.RoleEvaluator, eval, release.Production(), now, func(string) {}); release.CodeOf(err) != release.CodeTestAuthority {
		t.Fatalf("the dry-run core accepted TEST authority under Production: %v", err)
	}
	// a pinned binding with one byte changed (seal-valid files, but not the binding the release commits to)
	bp := filepath.Join(trust, "releases", relID+".eval.json")
	bb, err := os.ReadFile(bp)
	if err != nil {
		t.Fatal(err)
	}
	bb[len(bb)/2] ^= 1
	if err := os.WriteFile(bp, bb, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := releasetool.CheckInstalled(trust, trustconfig.RoleEvaluator, eval, release.TestOnlyPolicy(), now, func(string) {}); err == nil {
		t.Fatal("dry run accepted a tampered pinned binding")
	}
	install()
	if err := a.Release().BindBundle(fx.DescriptorBytes, fx.Descriptor.BundleKind, fx.Descriptor.Partitions.Brain, fx.Descriptor.Partitions.Evaluator); err != nil {
		t.Fatal(err)
	}
	_, digest, err := release.WebAssetsDigest(os.DirFS(web))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Release().BindWebAssets(digest); err != nil {
		t.Fatal(err)
	}
	braw, err := a.ReadPinned(trustconfig.PinnedEvaluatorBinding)
	if err != nil {
		t.Fatal(err)
	}
	vb, err := evalbind.Verify(braw, a.Release())
	if err != nil {
		t.Fatal(err)
	}
	if err := evalbind.Check(vb.Binding(), fx.Facts); err != nil {
		t.Fatal(err)
	}
	araw, err := a.ReadPinned(trustconfig.PinnedApprovalAnchor)
	if err != nil || !bytes.Equal(araw, fx.AnchorBytes) {
		t.Fatalf("pinned anchor: %v", err)
	}
	// 10. a second, validly signed release (sequence 8, its own binding) installed under the pinned name is
	//     refused: substitution. The tool itself refuses to sign a release over another release's binding.
	tool("names another release", "release", "sign", "--key", filepath.Join(keys, "ra.json"), "--deployment-id", deploy, "--release-id", "rel-test-0002", "--sequence", "8",
		"--supersedes", relID, "--bundle", fx.Dir, "--web-dir", web, "--brain-origin", brainOrigin, "--evaluator-origin", evalOrigin,
		"--binding", filepath.Join(st, "releases", relID+".eval.json"), "--anchor", anchorPath, "--environment", "TEST", "--issued-at", ts(-time.Hour), "--not-before", ts(-time.Hour),
		"--expires-at", ts(7*24*time.Hour), "--out", filepath.Join(st, "releases", "rel-test-0002.refused.json"))
	tool("", "binding", "--bundle", fx.Dir, "--release-id", "rel-test-0002", "--deployment-id", deploy, "--environment", "TEST", "--anchor", anchorPath,
		"--out", filepath.Join(st, "releases", "rel-test-0002.eval.json"))
	tool("", "release", "sign", "--key", filepath.Join(keys, "ra.json"), "--deployment-id", deploy, "--release-id", "rel-test-0002", "--sequence", "8",
		"--supersedes", relID, "--bundle", fx.Dir, "--web-dir", web, "--brain-origin", brainOrigin, "--evaluator-origin", evalOrigin,
		"--binding", filepath.Join(st, "releases", "rel-test-0002.eval.json"), "--anchor", anchorPath, "--environment", "TEST", "--issued-at", ts(-time.Hour), "--not-before", ts(-time.Hour),
		"--expires-at", ts(7*24*time.Hour), "--out", filepath.Join(st, "releases", "rel-test-0002.json"))
	b2, _ := os.ReadFile(filepath.Join(st, "releases", "rel-test-0002.json"))
	if err := os.WriteFile(filepath.Join(trust, "releases", relID+".json"), b2, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := trustconfig.Load(trust, trustconfig.RoleEvaluator, eval, release.TestOnlyPolicy(), now); release.CodeOf(err) != release.CodeReleasePin {
		t.Fatalf("validly signed release B under A's name: %v", err)
	}
	if _, err := releasetool.CheckInstalled(trust, trustconfig.RoleEvaluator, eval, release.TestOnlyPolicy(), now, func(string) {}); release.CodeOf(err) != release.CodeReleasePin {
		t.Fatalf("dry run with release B under A's name: %v", err)
	}
	install()
	// 11. a rollback pin (sequence below the minimum) is refused
	pin2 := tool("", "pin", "--deployment-id", deploy, "--environment", "TEST", "--brain-origin", brainOrigin, "--evaluator-origin", evalOrigin,
		"--ka-fingerprint", kaFP, "--keyset", filepath.Join(st, "keyset.json"), "--min-keyset-sequence", "3",
		"--release", filepath.Join(st, "releases", relID+".json"), "--min-release-sequence", "8", "--anchor", anchorPath,
		"--clock-floor", ts(-30*24*time.Hour), "--out", filepath.Join(st, "deployment-rollback.json"))
	_ = pin2
	dr, _ := os.ReadFile(filepath.Join(st, "deployment-rollback.json"))
	if err := os.WriteFile(filepath.Join(trust, "deployment.json"), dr, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := trustconfig.Load(trust, trustconfig.RoleEvaluator, eval, release.TestOnlyPolicy(), now); err == nil {
		t.Fatal("a pin below its own minimum sequence was accepted")
	}
	install()
	// 12. revocation: a new keyset listing the key REVOKED, pinned, refuses the release
	tool("", "keyset", "sign", "--ka-key", filepath.Join(keys, "ka.json"), "--deployment-id", deploy, "--environment", "TEST", "--sequence", "5",
		"--issued-at", ts(-time.Hour), "--expires-at", ts(30*24*time.Hour), "--key-entry", filepath.Join(keys, "ra.entry.json"),
		"--revoke", field(rl, "key-id")+"="+ts(-time.Minute), "--out", filepath.Join(st, "keyset-revoked.json"))
	tool("", "pin", "--deployment-id", deploy, "--environment", "TEST", "--brain-origin", brainOrigin, "--evaluator-origin", evalOrigin,
		"--ka-fingerprint", kaFP, "--keyset", filepath.Join(st, "keyset-revoked.json"), "--min-keyset-sequence", "5",
		"--release", filepath.Join(st, "releases", relID+".json"), "--min-release-sequence", "5", "--anchor", anchorPath,
		"--clock-floor", ts(-30*24*time.Hour), "--out", filepath.Join(st, "deployment-revoked.json"))
	kr, _ := os.ReadFile(filepath.Join(st, "keyset-revoked.json"))
	dv, _ := os.ReadFile(filepath.Join(st, "deployment-revoked.json"))
	if err := os.WriteFile(filepath.Join(trust, "keyset.json"), kr, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trust, "deployment.json"), dv, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := trustconfig.Load(trust, trustconfig.RoleEvaluator, eval, release.TestOnlyPolicy(), now); release.CodeOf(err) != release.CodeRevoked {
		t.Fatalf("revoked key: %v", err)
	}
	// the keys never left the private directory, and nothing was written to the staging area's parents
	ents, _ := os.ReadDir(keys)
	if len(ents) != 3 {
		t.Fatalf("key directory holds %d entries", len(ents))
	}
	_ = sha256.Sum256
	_ = hex.EncodeToString
}
