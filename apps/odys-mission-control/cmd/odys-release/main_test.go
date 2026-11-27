package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/trustconfig"
)

// These tests use disposable TEST keys only, written to private temporary
// directories and never to a repository. They prove the tool's refusals and
// its canonical output; the end-to-end TEST demonstration is the tagged
// demo_linux_test.go.

func runOK(t *testing.T, args ...string) string {
	t.Helper()
	var out, errb bytes.Buffer
	if err := run(args, &out, &errb); err != nil {
		t.Fatalf("%v: %v\n%s", args, err, errb.String())
	}

	return out.String()
}

func runErr(t *testing.T, want string, args ...string) {
	t.Helper()
	var out, errb bytes.Buffer
	err := run(args, &out, &errb)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%v: %v, want an error containing %q", args, err, want)
	}
}

// privateDir is a 0700 directory outside any git checkout.
func privateDir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "keys")
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}

	return d
}

func field(t *testing.T, out, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + ` ([0-9a-f]+)$`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no %s in %q", name, out)
	}

	return m[1]
}

func TestKeygenRefusesUnsafePaths(t *testing.T) {
	git := t.TempDir()
	if err := os.Mkdir(filepath.Join(git, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	runErr(t, "git checkout", "ka-keygen", "--operator", "odys-test-ka", "--key-out", filepath.Join(git, "ka.json"))
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.Mkdir(shared, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777); err != nil { // umask-proof
		t.Fatal(err)
	}
	runErr(t, "writable by group or others", "ka-keygen", "--operator", "odys-test-ka", "--key-out", filepath.Join(shared, "ka.json"))
	runErr(t, "--key-out is required", "release-keygen", "--operator", "odys-test-ra")
	d := privateDir(t)
	runOK(t, "ka-keygen", "--operator", "odys-test-ka", "--key-out", filepath.Join(d, "ka.json"))
	runErr(t, "exists", "ka-keygen", "--operator", "odys-test-ka", "--key-out", filepath.Join(d, "ka.json"))
	fi, err := os.Stat(filepath.Join(d, "ka.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v %v", fi.Mode(), err)
	}
}

func TestKeyFileCustody(t *testing.T) {
	d := privateDir(t)
	kp := filepath.Join(d, "ra.json")
	now := time.Now().UTC().Truncate(time.Second)
	runOK(t, "release-keygen", "--operator", "odys-test-ra", "--not-before", ts(now.Add(-time.Hour)), "--not-after", ts(now.Add(24*time.Hour)),
		"--key-out", kp, "--entry-out", filepath.Join(d, "ra.entry.json"))
	if _, _, err := loadKey(kp, RoleRelease); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadKey(kp, RoleKeysetAuthority); err == nil {
		t.Fatal("a RELEASE key loaded as a Keyset Authority key")
	}
	if err := os.Chmod(kp, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadKey(kp, RoleRelease); err == nil {
		t.Fatal("a group-readable key was accepted")
	}
	// the entry is canonical and names the key
	raw, _ := os.ReadFile(filepath.Join(d, "ra.entry.json"))
	var e release.Key
	if err := release.DecodeCanonical(raw, &e); err != nil || e.Purpose != release.PurposeRelease || e.Status != release.StatusActive {
		t.Fatalf("entry: %v %+v", err, e)
	}
}

func TestKeysetSignRefusals(t *testing.T) {
	d := privateDir(t)
	now := time.Now().UTC().Truncate(time.Second)
	ka := filepath.Join(d, "ka.json")
	runOK(t, "ka-keygen", "--operator", "odys-test-ka", "--key-out", ka)
	entry := filepath.Join(d, "ra.entry.json")
	runOK(t, "release-keygen", "--operator", "odys-test-ra", "--not-before", ts(now.Add(-time.Hour)), "--not-after", ts(now.Add(24*time.Hour)),
		"--key-out", filepath.Join(d, "ra.json"), "--entry-out", entry)
	common := []string{"keyset", "sign", "--ka-key", ka, "--deployment-id", "odys-test-deploy-a", "--sequence", "1",
		"--issued-at", ts(now.Add(-time.Hour)), "--expires-at", ts(now.Add(24 * time.Hour)), "--key-entry", entry}
	// a TEST authority cannot sign a PRODUCTION keyset: the operator namespace
	runErr(t, "does not belong to the PRODUCTION environment", append(common, "--environment", "PRODUCTION", "--out", filepath.Join(d, "ks1.json"))...)
	runErr(t, "--environment must be", append(common, "--environment", "STAGING", "--out", filepath.Join(d, "ks2.json"))...)
	runErr(t, "not a UTC timestamp", "keyset", "sign", "--ka-key", ka, "--deployment-id", "odys-test-deploy-a", "--sequence", "1",
		"--issued-at", "2026-10-29T12:00:00+01:00", "--expires-at", ts(now.Add(24*time.Hour)), "--key-entry", entry, "--environment", "TEST", "--out", filepath.Join(d, "ks3.json"))
	runErr(t, "not in the keyset", append(common, "--environment", "TEST", "--revoke", "0123456789abcdef="+ts(now), "--out", filepath.Join(d, "ks4.json"))...)
	out := runOK(t, append(common, "--environment", "TEST", "--out", filepath.Join(d, "ks.json"))...)
	raw, _ := os.ReadFile(filepath.Join(d, "ks.json"))
	var sk release.SignedKeyset
	if err := release.DecodeCanonical(raw, &sk); err != nil || sk.Keyset.Environment != release.EnvTest || len(sk.Keyset.Keys) != 1 {
		t.Fatalf("keyset not canonical: %v", err)
	}
	if field(t, out, "keyset-sha256") != shaHex(raw) {
		t.Fatal("printed digest differs from the file")
	}
	// Production verification refuses TEST authority: the tool has no other policy
	dep := trustconfig.Deployment{Schema: trustconfig.DeploymentSchema, DeploymentID: "odys-test-deploy-a", Environment: release.EnvTest,
		Origins:              release.Origins{Brain: "https://brain.odys.test", Evaluator: "https://eval.odys.test"},
		Keyset:               trustconfig.KeysetPin{SHA256: shaHex(raw), MinSequence: 1, AuthorityFingerprints: []string{field(t, out, "authority-fingerprint")}},
		ApprovalAnchorSHA256: strings.Repeat("0", 64), Expected: trustconfig.Expected{ReleaseID: "rel-test-0001", BundleID: strings.Repeat("1", 64), Sequence: 1},
		MinReleaseSequence: 1, ClockFloor: ts(now.Add(-time.Hour))}
	depRaw, _ := release.Canonical(dep)
	if err := os.WriteFile(filepath.Join(d, "deployment.json"), depRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "rel.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	runErr(t, string(release.CodeTestAuthority), "verify", "--deployment", filepath.Join(d, "deployment.json"), "--keyset", filepath.Join(d, "ks.json"), "--release", filepath.Join(d, "rel.json"))
}

func TestInstallPlanWritesNothing(t *testing.T) {
	st := t.TempDir()
	for _, n := range []string{"deployment.json", "keyset.json", "approval-anchor.json"} {
		if err := os.WriteFile(filepath.Join(st, n), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(st, "releases"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"rel-test-0001.json", "rel-test-0001.eval.json"} {
		if err := os.WriteFile(filepath.Join(st, "releases", n), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	trust := filepath.Join(t.TempDir(), "etc", "odys")
	out := runOK(t, "install-plan", "--staging", st, "--trust-dir", trust)
	if _, err := os.Stat(trust); !os.IsNotExist(err) {
		t.Fatal("install-plan wrote to the trust directory")
	}
	for _, want := range []string{"0640 -o root -g odys-eval", "rel-test-0001.eval.json", "deployment.json", "the pin goes last", "check-installed", "kill -HUP"} {
		if !strings.Contains(out, want) {
			t.Errorf("plan lacks %q:\n%s", want, out)
		}
	}
	runErr(t, "absolute", "install-plan", "--staging", st, "--trust-dir", "etc/odys")
	runErr(t, "staging", "install-plan", "--staging", t.TempDir(), "--trust-dir", trust)
}

func TestCheckInstalledNeedsIdentity(t *testing.T) {
	runErr(t, "--uid", "check-installed", "--trust-dir", "/etc/odys", "--role", "brain", "--gids", "1")
	runErr(t, "--role", "check-installed", "--trust-dir", "/etc/odys", "--role", "both", "--uid", "1000", "--gids", "1")
	// a trust directory that does not exist is refused by custody, never read elsewhere
	runErr(t, "", "check-installed", "--trust-dir", filepath.Join(t.TempDir(), "absent"), "--role", "evaluator", "--uid", "1000", "--gids", "1,2")
}

func TestUsage(t *testing.T) {
	runErr(t, "usage")
	runErr(t, "unknown subcommand", "frobnicate")
	runErr(t, "usage", "keyset")
	runErr(t, "usage", "release", "verify")
}

func TestBindingNeedsSealedBundle(t *testing.T) {
	d := privateDir(t)
	anchor := filepath.Join(d, "anchor.json")
	if err := os.WriteFile(anchor, []byte(`{"schema":"odys.trust-anchor.v1","keys":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// a synthetic bundle is never released
	var desc bytes.Buffer
	_ = json.NewEncoder(&desc).Encode(map[string]any{"schema": "odys.bundle.v1", "bundle_kind": "SYNTHETIC_TEST", "synthetic": true,
		"created_by": "x", "partitions": map[string]string{"brain": strings.Repeat("1", 64), "evaluator": strings.Repeat("2", 64)}})
	b := filepath.Join(t.TempDir(), "bundle")
	if err := os.MkdirAll(b, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b, "BUNDLE.json"), desc.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	runErr(t, "only a SEALED_EXPORT can be released", "binding", "--bundle", b, "--release-id", "rel-test-0001", "--deployment-id", "odys-test-deploy-a", "--environment", "TEST",
		"--anchor", anchor, "--out", filepath.Join(d, "b.json"))
}
