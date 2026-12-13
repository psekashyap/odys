// Command odys-release is the offline release workflow of odys.bundle-release.v1:
// Keyset Authority and RELEASE keys, canonical keysets and releases, the
// evaluator binding, the deployment pin, strict independent verification, an
// installation plan and a dry run of what a server would accept. It signs
// only with keys the operator holds; it never installs anything, and it
// verifies with release.Production() only, so TEST authority is refused by
// this tool exactly as a server refuses it.
//
//	odys-release ka-keygen        --operator <name> --key-out <file>
//	odys-release release-keygen   --operator <name> --not-before <t> --not-after <t> --key-out <file> --entry-out <file>
//	odys-release keyset sign      --ka-key <file> --deployment-id <id> --environment <env> --sequence <n>
//	                              --issued-at <t> --expires-at <t> --key-entry <file>... [--revoke <key_id>=<t>]... --out <file>
//	odys-release binding          --bundle <dir> --release-id <id> --deployment-id <id> --anchor <file> --out <file>
//	odys-release release sign     --key <file> --deployment-id <id> --release-id <id> --sequence <n> [--supersedes <id>]
//	                              --bundle <dir> --web-dir <dir> --brain-origin <o> --evaluator-origin <o> --binding <file>
//	                              --issued-at <t> --not-before <t> --expires-at <t> --out <file>
//	odys-release pin              --deployment-id <id> --environment <env> --brain-origin <o> --evaluator-origin <o>
//	                              --ka-fingerprint <hex>... --keyset <file> --min-keyset-sequence <n> --release <file>
//	                              --min-release-sequence <n> --anchor <file> --clock-floor <t> --out <file>
//	odys-release verify           --deployment <file> --keyset <file> --release <file> [--binding <file> --anchor <file>]
//	                              [--bundle <dir> --web-dir <dir>]
//	odys-release install-plan     --staging <dir> --trust-dir </etc/odys> [--eval-group odys-eval]
//	odys-release check-installed  --trust-dir </etc/odys> --role brain|evaluator --uid <n> --gids <n,...>
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/releasetool"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/trustconfig"
)

// KeySchema is the signing-key file (never inside a git checkout, 0600).
const KeySchema = "odys.release-signing-key.v1"

// policy is the only release policy this tool has (as in both servers):
// release.Production, so TEST authority is refused by the tool exactly as a
// server refuses it. The TEST policy exists only in tagged tests.
var policy = release.Production

// Key roles.
const (
	RoleKeysetAuthority = "KEYSET_AUTHORITY"
	RoleRelease         = "RELEASE"
)

// signingKey is the key file. The seed is the 32-byte Ed25519 seed.
type signingKey struct {
	Schema      string `json:"schema"`
	Role        string `json:"role"`
	ID          string `json:"id"` // fingerprint (KEYSET_AUTHORITY) or key_id (RELEASE)
	Operator    string `json:"operator"`
	Ed25519Seed string `json:"ed25519_seed"`
	CreatedAt   string `json:"created_at"`
}

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "odys-release:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: odys-release (ka-keygen|release-keygen|keyset sign|binding|release sign|pin|verify|install-plan|check-installed) ...")
	}
	switch args[0] {
	case "ka-keygen":
		return kaKeygen(args[1:], stdout, stderr)
	case "release-keygen":
		return releaseKeygen(args[1:], stdout, stderr)
	case "keyset":
		if len(args) < 2 || args[1] != "sign" {
			return errors.New("usage: odys-release keyset sign ...")
		}
		return keysetSign(args[2:], stdout, stderr)
	case "binding":
		return bindingCmd(args[1:], stdout, stderr)
	case "release":
		if len(args) < 2 || args[1] != "sign" {
			return errors.New("usage: odys-release release sign ...")
		}
		return releaseSign(args[2:], stdout, stderr)
	case "pin":
		return pinCmd(args[1:], stdout, stderr)
	case "verify":
		return verifyCmd(args[1:], stdout, stderr)
	case "install-plan":
		return installPlan(args[1:], stdout, stderr)
	case "check-installed":
		return checkInstalled(args[1:], stdout, stderr)
	}

	return fmt.Errorf("unknown subcommand %q", args[0])
}

// ---- helpers ----

func flags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)

	return fs
}

// insideGit reports whether p (or its nearest existing parent) lies inside
// a git checkout.
func insideGit(p string) bool {
	abs, err := filepath.Abs(p)
	if err != nil {
		return true
	}
	for d := filepath.Dir(abs); ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return true
		}
		if filepath.Dir(d) == d {
			return false
		}
	}
}

// keyPathOK refuses a key file inside a git checkout or under a directory
// writable by group or others (a shared temporary directory).
func keyPathOK(p string) error {
	if p == "" {
		return errors.New("--key-out is required")
	}
	if insideGit(p) {
		return fmt.Errorf("%s lies inside a git checkout; signing keys never enter a repository", p)
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(filepath.Dir(abs))
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s: the key's directory must not be writable by group or others", filepath.Dir(abs))
	}

	return nil
}

// create writes b to a new file (never overwriting).
func create(path string, b []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}

	return f.Close()
}

func readSmall(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > release.MaxDocumentBytes {
		return nil, fmt.Errorf("%s: not a regular file of at most %d bytes", path, release.MaxDocumentBytes)
	}

	return os.ReadFile(path)
}

func loadKey(path, role string) (signingKey, ed25519.PrivateKey, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return signingKey{}, nil, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 {
		return signingKey{}, nil, fmt.Errorf("%s: a signing key must be a regular file readable by its owner only", path)
	}
	raw, err := readSmall(path)
	if err != nil {
		return signingKey{}, nil, err
	}
	var k signingKey
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&k); err != nil || k.Schema != KeySchema || k.Role != role {
		return signingKey{}, nil, fmt.Errorf("%s: not a %s %s key", path, KeySchema, role)
	}
	seed, err := base64.StdEncoding.DecodeString(k.Ed25519Seed)
	if err != nil || len(seed) != ed25519.SeedSize {
		return signingKey{}, nil, fmt.Errorf("%s: malformed seed", path)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	want := release.Fingerprint(pub)
	if role == RoleRelease {
		want = release.KeyIDOf(pub)
	}
	if k.ID != want {
		return signingKey{}, nil, fmt.Errorf("%s: the key's id is not its own", path)
	}

	return k, priv, nil
}

func newKey(operator, role string) (signingKey, ed25519.PrivateKey, error) {
	if strings.TrimSpace(operator) == "" || len(operator) > 128 {
		return signingKey{}, nil, errors.New("--operator is required (1-128 characters)")
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return signingKey{}, nil, err
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	id := release.Fingerprint(pub)
	if role == RoleRelease {
		id = release.KeyIDOf(pub)
	}

	return signingKey{Schema: KeySchema, Role: role, ID: id, Operator: operator, Ed25519Seed: base64.StdEncoding.EncodeToString(seed),
		CreatedAt: ts(time.Now())}, priv, nil
}

func ts(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

func parseTS(name, s string) (string, error) {
	if s == "" {
		return "", fmt.Errorf("%s is required (YYYY-MM-DDTHH:MM:SSZ)", name)
	}
	if _, ok := release.ParseTime(s); !ok {
		return "", fmt.Errorf("%s: %q is not a UTC timestamp in whole seconds (YYYY-MM-DDTHH:MM:SSZ)", name, s)
	}

	return s, nil
}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func shaHex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

func sign(k ed25519.PrivateKey, domain string, v any) (string, error) {
	c, err := release.Canonical(v)
	if err != nil {
		return "", err
	}

	return b64(ed25519.Sign(k, append([]byte(domain+"\x00"), c...))), nil
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func environmentOK(env string) error {
	if env != release.EnvProduction && env != release.EnvTest {
		return fmt.Errorf("--environment must be %s or %s", release.EnvProduction, release.EnvTest)
	}

	return nil
}

// operatorOK keeps the TEST operator namespace and production apart, as
// the verifier does.
func operatorOK(env, operator string) error {
	test := strings.HasPrefix(strings.ToLower(operator), release.TestOperatorPrefix)
	if test != (env == release.EnvTest) {
		return fmt.Errorf("operator %q does not belong to the %s environment (the %s* namespace is TEST only)", operator, env, release.TestOperatorPrefix)
	}

	return nil
}

// ---- key generation ----

func kaKeygen(args []string, stdout, stderr io.Writer) error {
	fs := flags("ka-keygen", stderr)
	operator := fs.String("operator", "", "the Keyset Authority (odys-test* for TEST authority)")
	out := fs.String("key-out", "", "key file to create (0600; never inside a git checkout)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := keyPathOK(*out); err != nil {
		return err
	}
	k, _, err := newKey(*operator, RoleKeysetAuthority)
	if err != nil {
		return err
	}
	b, _ := json.MarshalIndent(k, "", " ")
	if err := create(*out, b, 0o600); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "keyset authority key written: %s\nauthority-fingerprint %s\n", *out, k.ID)

	return nil
}

func releaseKeygen(args []string, stdout, stderr io.Writer) error {
	fs := flags("release-keygen", stderr)
	operator := fs.String("operator", "", "the release operator (odys-test* for TEST authority)")
	notBefore := fs.String("not-before", "", "key validity start (YYYY-MM-DDTHH:MM:SSZ)")
	notAfter := fs.String("not-after", "", "key validity end")
	out := fs.String("key-out", "", "key file to create (0600; never inside a git checkout)")
	entryOut := fs.String("entry-out", "", "keyset entry (odys.release-keyset.v1 key record) to create")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := keyPathOK(*out); err != nil {
		return err
	}
	nb, err := parseTS("--not-before", *notBefore)
	if err != nil {
		return err
	}
	na, err := parseTS("--not-after", *notAfter)
	if err != nil {
		return err
	}
	if *entryOut == "" {
		return errors.New("--entry-out is required")
	}
	k, priv, err := newKey(*operator, RoleRelease)
	if err != nil {
		return err
	}
	entry := release.Key{KeyID: k.ID, Purpose: release.PurposeRelease, Operator: *operator, PublicKey: b64(priv.Public().(ed25519.PublicKey)),
		NotBefore: nb, NotAfter: na, Status: release.StatusActive, RevokedAt: ""}
	eb, err := release.Canonical(entry)
	if err != nil {
		return err
	}
	kb, _ := json.MarshalIndent(k, "", " ")
	if err := create(*out, kb, 0o600); err != nil {
		return err
	}
	if err := create(*entryOut, eb, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "release key written: %s\nkey-id %s\nkeyset entry: %s\n", *out, k.ID, *entryOut)

	return nil
}

// ---- keyset ----

func keysetSign(args []string, stdout, stderr io.Writer) error {
	fs := flags("keyset sign", stderr)
	kaKey := fs.String("ka-key", "", "Keyset Authority key file")
	deployment := fs.String("deployment-id", "", "deployment id")
	env := fs.String("environment", "", "PRODUCTION or TEST")
	seq := fs.Uint64("sequence", 0, "keyset sequence (monotonic)")
	issued := fs.String("issued-at", "", "issue time")
	expires := fs.String("expires-at", "", "expiry")
	var entries, revokes multi
	fs.Var(&entries, "key-entry", "keyset entry file from release-keygen (repeatable)")
	fs.Var(&revokes, "revoke", "key_id=<time>: list the key as REVOKED at that time (repeatable)")
	out := fs.String("out", "", "signed keyset to create (canonical bytes)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := environmentOK(*env); err != nil {
		return err
	}
	ia, err := parseTS("--issued-at", *issued)
	if err != nil {
		return err
	}
	ea, err := parseTS("--expires-at", *expires)
	if err != nil {
		return err
	}
	if *out == "" || *deployment == "" || *seq == 0 || len(entries) == 0 {
		return errors.New("--out, --deployment-id, --sequence and at least one --key-entry are required")
	}
	k, priv, err := loadKey(*kaKey, RoleKeysetAuthority)
	if err != nil {
		return err
	}
	if err := operatorOK(*env, k.Operator); err != nil {
		return fmt.Errorf("keyset authority: %w", err)
	}
	ks := release.Keyset{Schema: release.KeysetSchema, DeploymentID: *deployment, Environment: *env, Sequence: *seq, IssuedAt: ia, ExpiresAt: ea}
	revoked := map[string]string{}
	for _, r := range revokes {
		id, at, ok := strings.Cut(r, "=")
		if !ok {
			return fmt.Errorf("--revoke %q: want key_id=<time>", r)
		}
		if _, err := parseTS("--revoke time", at); err != nil {
			return err
		}
		revoked[id] = at
	}
	for _, p := range entries {
		raw, err := readSmall(p)
		if err != nil {
			return err
		}
		var e release.Key
		if err := release.DecodeCanonical(raw, &e); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if err := operatorOK(*env, e.Operator); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		if at, ok := revoked[e.KeyID]; ok {
			e.Status, e.RevokedAt = release.StatusRevoked, at
			delete(revoked, e.KeyID)
		}
		ks.Keys = append(ks.Keys, e)
	}
	if len(revoked) > 0 {
		return fmt.Errorf("--revoke names keys that are not in the keyset: %v", revoked)
	}
	sig, err := sign(priv, release.KeysetSchema, ks)
	if err != nil {
		return err
	}
	raw, err := release.Canonical(release.SignedKeyset{Keyset: ks, AuthorityPub: b64(priv.Public().(ed25519.PublicKey)), Signature: sig})
	if err != nil {
		return err
	}
	// independent verification of what was just signed: Production policy
	// for a PRODUCTION keyset; a TEST keyset is verifiable only by tagged
	// test builds, so only its structure is re-decoded here
	if *env == release.EnvProduction {
		if _, err := release.VerifyKeyset(raw, release.KeysetPin{DeploymentID: *deployment, AuthorityFingerprints: []string{k.ID}, MinSequence: *seq},
			policy(), time.Now()); err != nil {
			return fmt.Errorf("the signed keyset does not verify: %w", err)
		}
	} else if err := release.DecodeCanonical(raw, new(release.SignedKeyset)); err != nil {
		return err
	}
	if err := create(*out, raw, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "keyset written: %s\nkeyset-sha256 %s\nauthority-fingerprint %s\nkeys %d, sequence %d, environment %s\n", *out, shaHex(raw), k.ID, len(ks.Keys), *seq, *env)

	return nil
}

func bindingCmd(args []string, stdout, stderr io.Writer) error {
	fs := flags("binding", stderr)
	dir := fs.String("bundle", "", "the final SEALED_EXPORT bundle directory")
	releaseID := fs.String("release-id", "", "release id the binding belongs to")
	deployment := fs.String("deployment-id", "", "deployment id")
	anchor := fs.String("anchor", "", "the approval anchor the deployment will pin (approval-anchor.json)")
	env := fs.String("environment", "", "the deployment's environment (PRODUCTION requires an OPERATOR approval, TEST a TEST one)")
	out := fs.String("out", "", "binding file to create (canonical bytes; evaluator-only)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" || *releaseID == "" || *deployment == "" || *anchor == "" || *env == "" || *out == "" {
		return errors.New("--bundle, --release-id, --deployment-id, --anchor, --environment and --out are required")
	}
	if err := environmentOK(*env); err != nil {
		return err
	}
	anchorRaw, err := readSmall(*anchor)
	if err != nil {
		return err
	}
	f, _, _, err := releasetool.BundleFacts(*dir, anchorRaw, time.Now(), *env)
	if err != nil {
		return err
	}
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	b := evalbind.Binding{Schema: evalbind.Schema, ReleaseID: *releaseID, DeploymentID: *deployment, Nonce: hex.EncodeToString(nonce[:]),
		CaseID: f.CaseID, EpisodeIDs: f.EpisodeIDs, ProvenanceSHA256: f.ProvenanceSHA256, ApprovalSHA256: f.ApprovalSHA256,
		ApprovalID: f.ApprovalID, ApprovalKeyID: f.ApprovalKeyID, ApprovalAnchorSHA256: f.ApprovalAnchorSHA256,
		ClassificationSHA256: f.ClassificationSHA256, Oracle: f.Oracle}
	if err := evalbind.Check(b, f); err != nil {
		return err
	}
	raw, err := release.Canonical(b)
	if err != nil {
		return err
	}
	if err := release.DecodeCanonical(raw, new(evalbind.Binding)); err != nil {
		return err
	}
	c, err := evalbind.Commitment(b)
	if err != nil {
		return err
	}
	if err := create(*out, raw, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "evaluator binding written: %s (evaluator-only; install as releases/%s.eval.json, root:<evaluator group> 0640)\nevaluator-binding-sha256 %s\ncase %s, %d episodes\n",
		*out, *releaseID, c, f.CaseID, len(f.EpisodeIDs))

	return nil
}

// ---- release ----

func releaseSign(args []string, stdout, stderr io.Writer) error {
	fs := flags("release sign", stderr)
	key := fs.String("key", "", "RELEASE key file")
	deployment := fs.String("deployment-id", "", "deployment id")
	releaseID := fs.String("release-id", "", "release id")
	seq := fs.Uint64("sequence", 0, "release sequence (monotonic per deployment)")
	supersedes := fs.String("supersedes", "", "release id this one replaces (optional)")
	dir := fs.String("bundle", "", "the final SEALED_EXPORT bundle directory")
	webDir := fs.String("web-dir", "", "the built web application to release (web/dist)")
	brainOrigin := fs.String("brain-origin", "", "public Brain origin (https)")
	evalOrigin := fs.String("evaluator-origin", "", "public evaluator origin (https, distinct credential host)")
	binding := fs.String("binding", "", "evaluator binding file from `odys-release binding`")
	anchor := fs.String("anchor", "", "the approval anchor the deployment will pin: the binding is re-checked against the bundle's records before signing")
	env := fs.String("environment", "", "the deployment's environment (PRODUCTION or TEST)")
	issued := fs.String("issued-at", "", "issue time")
	notBefore := fs.String("not-before", "", "validity start")
	expires := fs.String("expires-at", "", "expiry (at most 31 days after issue)")
	out := fs.String("out", "", "signed release to create (canonical bytes)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *key == "" || *deployment == "" || *releaseID == "" || *seq == 0 || *dir == "" || *webDir == "" || *brainOrigin == "" ||
		*evalOrigin == "" || *binding == "" || *anchor == "" || *env == "" || *out == "" {
		return errors.New("--key, --deployment-id, --release-id, --sequence, --bundle, --web-dir, --brain-origin, --evaluator-origin, --binding, --anchor, --environment and --out are required")
	}
	if err := environmentOK(*env); err != nil {
		return err
	}
	ia, err := parseTS("--issued-at", *issued)
	if err != nil {
		return err
	}
	nb, err := parseTS("--not-before", *notBefore)
	if err != nil {
		return err
	}
	ea, err := parseTS("--expires-at", *expires)
	if err != nil {
		return err
	}
	k, priv, err := loadKey(*key, RoleRelease)
	if err != nil {
		return err
	}
	// the bundle's own records, exactly as the evaluator server will read
	// them; a release is never signed over a binding that does not match them
	anchorRaw, err := readSmall(*anchor)
	if err != nil {
		return err
	}
	facts, d, raw, err := releasetool.BundleFacts(*dir, anchorRaw, time.Now(), *env)
	if err != nil {
		return err
	}
	_, webDigest, err := release.WebAssetsDigest(os.DirFS(*webDir))
	if err != nil {
		return err
	}
	braw, err := readSmall(*binding)
	if err != nil {
		return err
	}
	var b evalbind.Binding
	if err := release.DecodeCanonical(braw, &b); err != nil {
		return fmt.Errorf("%s: %w", *binding, err)
	}
	if b.ReleaseID != *releaseID || b.DeploymentID != *deployment {
		return errors.New("the binding names another release or deployment")
	}
	if err := evalbind.Check(b, facts); err != nil {
		return fmt.Errorf("the binding does not match the bundle's records: %w", err)
	}
	commitment, err := evalbind.Commitment(b)
	if err != nil {
		return err
	}
	origins := release.Origins{Brain: *brainOrigin, Evaluator: *evalOrigin}
	if err := origins.Check(); err != nil {
		return err
	}
	r := release.Release{Schema: release.ReleaseSchema, ReleaseID: *releaseID, DeploymentID: *deployment, Sequence: *seq, Supersedes: *supersedes,
		Bundle:  release.BundleBinding{BundleID: shaHex(raw), BundleKind: d.BundleKind, BrainSeal: d.Partitions.Brain, EvaluatorSeal: d.Partitions.Evaluator},
		Origins: origins, WebAssetsSHA256: webDigest, EvaluatorBindingSHA256: commitment,
		Validity: release.Validity{IssuedAt: ia, NotBefore: nb, ExpiresAt: ea}, KeyID: k.ID}
	sig, err := sign(priv, release.ReleaseSchema, r)
	if err != nil {
		return err
	}
	sraw, err := release.Canonical(release.SignedRelease{Release: r, Signature: sig})
	if err != nil {
		return err
	}
	if err := release.DecodeCanonical(sraw, new(release.SignedRelease)); err != nil {
		return err
	}
	if err := create(*out, sraw, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "release written: %s\nrelease-sha256 %s\nbundle-id %s\nweb-assets-sha256 %s\nevaluator-binding-sha256 %s\nkey-id %s\nsequence %d\n",
		*out, shaHex(sraw), r.Bundle.BundleID, webDigest, commitment, k.ID, *seq)

	return nil
}

// ---- deployment pin ----

func pinCmd(args []string, stdout, stderr io.Writer) error {
	fs := flags("pin", stderr)
	deployment := fs.String("deployment-id", "", "deployment id")
	env := fs.String("environment", "", "PRODUCTION or TEST")
	brainOrigin := fs.String("brain-origin", "", "public Brain origin")
	evalOrigin := fs.String("evaluator-origin", "", "public evaluator origin")
	var fps multi
	fs.Var(&fps, "ka-fingerprint", "Keyset Authority fingerprint to trust (repeatable)")
	keyset := fs.String("keyset", "", "the signed keyset to pin")
	minKS := fs.Uint64("min-keyset-sequence", 0, "lowest keyset sequence accepted")
	rel := fs.String("release", "", "the signed release to pin")
	minRel := fs.Uint64("min-release-sequence", 0, "lowest release sequence accepted")
	anchor := fs.String("anchor", "", "the approval anchor to pin (approval-anchor.json)")
	floor := fs.String("clock-floor", "", "earliest acceptable server clock")
	out := fs.String("out", "", "deployment.json to create (canonical bytes)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := environmentOK(*env); err != nil {
		return err
	}
	if *deployment == "" || *brainOrigin == "" || *evalOrigin == "" || len(fps) == 0 || *keyset == "" || *minKS == 0 || *rel == "" || *minRel == 0 || *anchor == "" || *out == "" {
		return errors.New("--deployment-id, --environment, both origins, --ka-fingerprint, --keyset, --min-keyset-sequence, --release, --min-release-sequence, --anchor, --clock-floor and --out are required")
	}
	cf, err := parseTS("--clock-floor", *floor)
	if err != nil {
		return err
	}
	ksRaw, err := readSmall(*keyset)
	if err != nil {
		return err
	}
	relRaw, err := readSmall(*rel)
	if err != nil {
		return err
	}
	var sr release.SignedRelease
	if err := release.DecodeCanonical(relRaw, &sr); err != nil {
		return fmt.Errorf("%s: %w", *rel, err)
	}
	anchorRaw, err := readSmall(*anchor)
	if err != nil {
		return err
	}
	if _, _, err := approval.ParseAnchor(anchorRaw, shaHex(anchorRaw)); err != nil {
		return err
	}
	dep := trustconfig.Deployment{Schema: trustconfig.DeploymentSchema, DeploymentID: *deployment, Environment: *env,
		Origins:              release.Origins{Brain: *brainOrigin, Evaluator: *evalOrigin},
		Keyset:               trustconfig.KeysetPin{SHA256: shaHex(ksRaw), MinSequence: *minKS, AuthorityFingerprints: fps},
		ApprovalAnchorSHA256: shaHex(anchorRaw),
		Expected:             trustconfig.Expected{ReleaseID: sr.Release.ReleaseID, BundleID: sr.Release.Bundle.BundleID, Sequence: sr.Release.Sequence},
		MinReleaseSequence:   *minRel, ClockFloor: cf}
	if sr.Release.DeploymentID != *deployment || sr.Release.Origins != dep.Origins {
		return errors.New("the release names another deployment or other origins than the pin")
	}
	raw, err := release.Canonical(dep)
	if err != nil {
		return err
	}
	if err := release.DecodeCanonical(raw, new(trustconfig.Deployment)); err != nil {
		return err
	}
	if err := create(*out, raw, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "deployment pin written: %s\ndeployment-sha256 %s\nexpected release %s (sequence %d), bundle %s\nkeyset-sha256 %s, approval-anchor-sha256 %s\n",
		*out, shaHex(raw), dep.Expected.ReleaseID, dep.Expected.Sequence, dep.Expected.BundleID, dep.Keyset.SHA256, dep.ApprovalAnchorSHA256)

	return nil
}

// ---- verification ----

func verifyCmd(args []string, stdout, stderr io.Writer) error {
	fs := flags("verify", stderr)
	depPath := fs.String("deployment", "", "deployment.json")
	ksPath := fs.String("keyset", "", "signed keyset")
	relPath := fs.String("release", "", "signed release")
	bindPath := fs.String("binding", "", "evaluator binding (optional)")
	anchorPath := fs.String("anchor", "", "approval anchor (optional; required with --bundle)")
	dir := fs.String("bundle", "", "bundle directory to bind (optional)")
	webDir := fs.String("web-dir", "", "web application to bind (optional)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *depPath == "" || *ksPath == "" || *relPath == "" {
		return errors.New("--deployment, --keyset and --release are required")
	}
	in := releasetool.VerifyInput{BundleDir: *dir, WebDir: *webDir}
	for _, x := range []struct {
		dst  *[]byte
		path string
	}{{&in.Deployment, *depPath}, {&in.Keyset, *ksPath}, {&in.Release, *relPath}, {&in.Binding, *bindPath}, {&in.Anchor, *anchorPath}} {
		if x.path == "" {
			continue
		}
		b, err := readSmall(x.path)
		if err != nil {
			return err
		}
		*x.dst = b
	}
	// Production is the only policy this tool has: TEST authority is refused
	// here exactly as a server refuses it (releasetool.Verify is the shared
	// core; the tagged demonstration runs it under the TEST policy)
	if err := releasetool.Verify(in, policy(), time.Now(), func(line string) { fmt.Fprintln(stdout, line) }); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "VERIFIED under release.Production()")

	return nil
}

// ---- installation ----

func installPlan(args []string, stdout, stderr io.Writer) error {
	fs := flags("install-plan", stderr)
	staging := fs.String("staging", "", "directory holding deployment.json, keyset.json, approval-anchor.json and releases/")
	trust := fs.String("trust-dir", "/etc/odys", "the root-owned trust directory")
	group := fs.String("eval-group", "odys-eval", "the evaluator account's group (reads the evaluator-only files)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *staging == "" || !filepath.IsAbs(*trust) {
		return errors.New("--staging is required and --trust-dir must be absolute")
	}
	must := []string{trustconfig.FileDeployment, trustconfig.FileKeyset, trustconfig.FileApprovalAnchor}
	for _, n := range must {
		if _, err := readSmall(filepath.Join(*staging, n)); err != nil {
			return fmt.Errorf("staging: %w", err)
		}
	}
	rels, err := os.ReadDir(filepath.Join(*staging, trustconfig.DirReleases))
	if err != nil {
		return fmt.Errorf("staging: %w", err)
	}
	fmt.Fprintf(stdout, "# Installation plan for %s (nothing has been written). Run as root, in this order.\n", *trust)
	fmt.Fprintf(stdout, "# Every directory on the path to %s must be root-owned and not writable by group or others (no /tmp).\n", *trust)
	fmt.Fprintf(stdout, "install -d -m 0755 -o root -g root %s %s/%s\n", *trust, *trust, trustconfig.DirReleases)
	var evalOnly []string
	for _, e := range rels {
		n := e.Name()
		src, dst := filepath.Join(*staging, trustconfig.DirReleases, n), filepath.Join(*trust, trustconfig.DirReleases, n)
		if strings.HasSuffix(n, ".eval.json") {
			evalOnly = append(evalOnly, n)
			fmt.Fprintf(stdout, "install -m 0640 -o root -g %s %s %s.tmp && mv -f %s.tmp %s   # evaluator-only binding\n", *group, src, dst, dst, dst)
			continue
		}
		fmt.Fprintf(stdout, "install -m 0644 -o root -g root %s %s.tmp && mv -f %s.tmp %s\n", src, dst, dst, dst)
	}
	fmt.Fprintf(stdout, "install -m 0644 -o root -g root %s %s.tmp && mv -f %s.tmp %s\n", filepath.Join(*staging, trustconfig.FileKeyset), filepath.Join(*trust, trustconfig.FileKeyset), filepath.Join(*trust, trustconfig.FileKeyset), filepath.Join(*trust, trustconfig.FileKeyset))
	fmt.Fprintf(stdout, "install -m 0640 -o root -g %s %s %s.tmp && mv -f %s.tmp %s   # evaluator-only anchor\n", *group, filepath.Join(*staging, trustconfig.FileApprovalAnchor), filepath.Join(*trust, trustconfig.FileApprovalAnchor), filepath.Join(*trust, trustconfig.FileApprovalAnchor), filepath.Join(*trust, trustconfig.FileApprovalAnchor))
	fmt.Fprintf(stdout, "install -m 0644 -o root -g root %s %s.tmp && mv -f %s.tmp %s   # the pin goes last: it names what the servers will accept\n", filepath.Join(*staging, trustconfig.FileDeployment), filepath.Join(*trust, trustconfig.FileDeployment), filepath.Join(*trust, trustconfig.FileDeployment), filepath.Join(*trust, trustconfig.FileDeployment))
	fmt.Fprintf(stdout, "odys-release check-installed --trust-dir %s --role brain --uid <odys-brain uid> --gids <odys-brainread gid>\n", *trust)
	fmt.Fprintf(stdout, "odys-release check-installed --trust-dir %s --role evaluator --uid <odys-eval uid> --gids <odys-eval gid>,<odys-brainread gid>\n", *trust)
	fmt.Fprintf(stdout, "kill -HUP <odys-brain-server pid> <odys-eval-server pid>   # re-verify at once; otherwise within the provisional interval\n")
	fmt.Fprintf(stdout, "# %d evaluator-only files; nothing here is installed by this tool.\n", len(evalOnly)+1)

	return nil
}

func checkInstalled(args []string, stdout, stderr io.Writer) error {
	fs := flags("check-installed", stderr)
	trust := fs.String("trust-dir", "", "the installed trust directory")
	role := fs.String("role", "", "brain or evaluator")
	uid := fs.Uint("uid", 0, "the server account's uid")
	gids := fs.String("gids", "", "the server account's gids, comma separated")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *trust == "" || *uid == 0 || *gids == "" {
		return errors.New("--trust-dir, --uid (non-root) and --gids are required")
	}
	var r trustconfig.Role
	switch *role {
	case "brain":
		r = trustconfig.RoleBrain
	case "evaluator":
		r = trustconfig.RoleEvaluator
	default:
		return errors.New("--role must be brain or evaluator")
	}
	id := trustconfig.ServerIdentity{UID: uint32(*uid)}
	for _, g := range strings.Split(*gids, ",") {
		n, err := strconv.ParseUint(strings.TrimSpace(g), 10, 32)
		if err != nil {
			return fmt.Errorf("--gids: %w", err)
		}
		id.GIDs = append(id.GIDs, uint32(n))
	}
	// exactly what a server does at startup, under Production, as that
	// identity; the tool itself installs and changes nothing
	if _, err := releasetool.CheckInstalled(*trust, r, id, policy(), time.Now(), func(line string) { fmt.Fprintf(stdout, "%s: %s\n", *role, line) }); err != nil {
		return err
	}
	fmt.Fprintln(stdout, "ACCEPTED: a server with this identity would serve under release.Production()")

	return nil
}
