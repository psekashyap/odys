// Command odys-approve is the operator's offline approval tool. It runs on
// operator-controlled compute; the signing key it creates never belongs in
// a repository or in a cloud session (keygen refuses a path inside a git
// checkout). The trust anchor it writes holds only public keys.
//
//	odys-approve keygen --operator <name> --key-out <private> --anchor-out <anchor> [--not-after RFC3339] [--purpose OPERATOR]
//	odys-approve sign   --key <private> --out <approval> --approval-id <id> --statement <text>
//	                    --evidence-root <copy> --case <copy>/case --case-result <f> [--disclosure <f>]
//	                    --consumed-sources <odys-export --plan-sources output>
//	                    --destination <bundle dir> --classification <CLASSIFICATION.json> --oracle-record <ORACLE.json>
//	                    [--valid-for 24h]
//	odys-approve verify --approval <f> --trust-anchor <anchor> --trust-anchor-sha256 <pinned>
//	odys-approve sign-factory --key <private OPERATOR key> --out <approval> --approval-id <id> --statement <text>
//	                    --evidence-root <copy> --plan <odys-export --factory-episode --plan-sources output>
//	                    --destination <bundle dir> --classification <CLASSIFICATION.json> --oracle-record <ORACLE.json>
//	                    --trust-anchor <anchor> --trust-anchor-sha256 <pinned> [--valid-for 24h]
//	odys-approve verify-factory --approval <f> --trust-anchor <anchor> --trust-anchor-sha256 <pinned>
//
// sign-factory signs an odys.factory-episode-approval.v1 (FACTORY_V2_EPISODE)
// approval with an OPERATOR key only: the pinned trust anchor must list the
// key with purpose OPERATOR (the key file's own purpose is self-declared and
// must agree), and the signed file is verified against that anchor before
// it is written. A TEST key is refused: TEST-authority factory approvals
// exist only in tests (approval.SignFactory). A synthetic plan is refused
// (approval.FactoryDraft).
//
// keygen prints the anchor's sha256: record it in operator configuration,
// apart from the anchor file, and pass it as --trust-anchor-sha256.
//
// A signed approval is an attestation by the operator, checked by
// signature. It never establishes by itself that the evidence is genuine.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "odys-approve:", err)
		os.Exit(1)
	}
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

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: odys-approve (keygen|sign|verify|sign-factory|verify-factory) ...")
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	switch args[0] {
	case "keygen":
		operator := fs.String("operator", "", "operator name")
		purpose := fs.String("purpose", approval.PurposeOperator, "OPERATOR (authorizes SEALED_EXPORT) or TEST")
		notAfter := fs.String("not-after", time.Now().AddDate(1, 0, 0).UTC().Format(time.RFC3339), "key expiry (RFC3339)")
		keyOut := fs.String("key-out", "", "private key file to create (0600, never inside a git checkout)")
		anchorOut := fs.String("anchor-out", "", "trust anchor file to create (public key only)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *operator == "" || *keyOut == "" || *anchorOut == "" {
			return errors.New("--operator, --key-out and --anchor-out are required")
		}
		if insideGit(*keyOut) {
			return fmt.Errorf("refusing to write a signing key inside a git checkout (%s)", *keyOut)
		}
		na, err := time.Parse(time.RFC3339, *notAfter)
		if err != nil {
			return err
		}
		sk, ak, err := approval.GenerateKey(*operator, *purpose, na)
		if err != nil {
			return err
		}
		kb, _ := approval.MarshalSigningKey(sk)
		ab, _ := approval.MarshalAnchor(ak)
		if err := create(*keyOut, kb, 0o600); err != nil {
			return err
		}
		if err := create(*anchorOut, ab, 0o644); err != nil {
			return err
		}
		sum := sha256.Sum256(ab)
		fmt.Fprintf(stdout, "key %s (%s, %s) written; anchor %s\ntrust-anchor-sha256 %s\n", ak.KeyID, ak.Purpose, ak.Operator, *anchorOut, hex.EncodeToString(sum[:]))

		return nil
	case "sign":
		var in approval.DraftInput
		key := fs.String("key", "", "private key file")
		out := fs.String("out", "", "approval file to create")
		fs.StringVar(&in.ApprovalID, "approval-id", "", "approval id")
		fs.StringVar(&in.Statement, "statement", "", "what the operator approves, in words")
		fs.StringVar(&in.EvidenceRoot, "evidence-root", "", "isolated evidence copy root")
		fs.StringVar(&in.CaseRoot, "case", "", "case root inside the copy")
		fs.StringVar(&in.CaseResult, "case-result", "", "CASE-RESULT.json inside the copy")
		fs.StringVar(&in.Disclosure, "disclosure", "", "selection disclosure inside the copy (optional)")
		fs.StringVar(&in.Destination, "destination", "", "bundle directory the export will create")
		fs.StringVar(&in.Classification, "classification", "", "CLASSIFICATION.json the export will use")
		fs.StringVar(&in.OracleRecord, "oracle-record", "", "ORACLE.json of the pinned oracle build")
		fs.StringVar(&in.ConsumedSources, "consumed-sources", "", "consumed-source manifest printed by odys-export --plan-sources")
		fs.DurationVar(&in.ValidFor, "valid-for", 24*time.Hour, "approval lifetime (at most 720h)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *key == "" || *out == "" || in.OracleRecord == "" {
			return errors.New("--key, --out and --oracle-record are required")
		}
		sk, priv, err := approval.LoadSigningKey(*key)
		if err != nil {
			return err
		}
		in.Operator = sk.Operator
		a, err := approval.Draft(in)
		if err != nil {
			return err
		}
		b, err := approval.Sign(a, priv)
		if err != nil {
			return err
		}
		if err := create(*out, b, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "approval %s for case %s signed with key %s (%s)\n", a.ApprovalID, a.CaseID, sk.KeyID, sk.Purpose)

		return nil
	case "sign-factory":
		return signFactory(fs, args[1:], stdout)
	case "verify-factory":
		ap := fs.String("approval", "", "factory approval file")
		anchor := fs.String("trust-anchor", "", "trust anchor file")
		pinned := fs.String("trust-anchor-sha256", "", "pinned sha256 of the trust anchor")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		an, sha, err := approval.LoadAnchor(*anchor, nil, *pinned)
		if err != nil {
			return err
		}
		v, err := an.ReadFactoryFile(*ap, time.Now())
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "VERIFIED %s factory episode %s key %s (%s) anchor %s expires %s\n%s\n", v.Approval.ApprovalID, v.Approval.EpisodeID,
			v.Key.KeyID, v.Key.Purpose, sha[:16], v.Approval.ExpiresAt, approval.Statement)

		return nil
	case "verify":
		ap := fs.String("approval", "", "approval file")
		anchor := fs.String("trust-anchor", "", "trust anchor file")
		pinned := fs.String("trust-anchor-sha256", "", "pinned sha256 of the trust anchor")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		an, sha, err := approval.LoadAnchor(*anchor, nil, *pinned)
		if err != nil {
			return err
		}
		v, err := an.ReadFile(*ap, time.Now())
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "VERIFIED %s case %s key %s (%s) anchor %s expires %s\n%s\n", v.Approval.ApprovalID, v.Approval.CaseID,
			v.Key.KeyID, v.Key.Purpose, sha[:16], v.Approval.ExpiresAt, approval.Statement)

		return nil
	}

	return fmt.Errorf("unknown subcommand %q", args[0])
}

// signFactory is the sign-factory subcommand.
func signFactory(fs *flag.FlagSet, args []string, stdout io.Writer) error {
	var in approval.FactoryDraftInput
	key := fs.String("key", "", "private OPERATOR key file")
	out := fs.String("out", "", "factory approval file to create")
	anchor := fs.String("trust-anchor", "", "trust anchor file listing the key as OPERATOR")
	pinned := fs.String("trust-anchor-sha256", "", "pinned sha256 of the trust anchor")
	fs.StringVar(&in.ApprovalID, "approval-id", "", "approval id")
	fs.StringVar(&in.Statement, "statement", "", "what the operator approves, in words")
	fs.StringVar(&in.EvidenceRoot, "evidence-root", "", "isolated evidence copy root (holds ODYS-EVIDENCE-ROOT.json)")
	fs.StringVar(&in.Plan, "plan", "", "consumed-source plan printed by odys-export --factory-episode --plan-sources")
	fs.StringVar(&in.Destination, "destination", "", "bundle directory the export will create")
	fs.StringVar(&in.Classification, "classification", "", "CLASSIFICATION.json the export will use")
	fs.StringVar(&in.OracleRecord, "oracle-record", "", "ORACLE.json of the pinned oracle build")
	fs.DurationVar(&in.ValidFor, "valid-for", 24*time.Hour, "approval lifetime (at most 720h)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *key == "" || *out == "" || in.OracleRecord == "" || in.Plan == "" || *anchor == "" || *pinned == "" {
		return errors.New("--key, --out, --plan, --oracle-record, --trust-anchor and --trust-anchor-sha256 are required")
	}
	sk, priv, err := approval.LoadSigningKey(*key)
	if err != nil {
		return err
	}
	an, _, err := approval.LoadAnchor(*anchor, nil, *pinned)
	if err != nil {
		return err
	}
	var listed *approval.AnchorKey
	for i := range an.Keys {
		if an.Keys[i].KeyID == sk.KeyID {
			listed = &an.Keys[i]
		}
	}
	switch {
	case listed == nil:
		return fmt.Errorf("key %s is not in the pinned trust anchor", sk.KeyID)
	case listed.Purpose != approval.PurposeOperator || sk.Purpose != approval.PurposeOperator:
		return fmt.Errorf("sign-factory signs with an OPERATOR key only (anchor purpose %s, key file purpose %s); TEST-authority factory approvals exist only in tests",
			listed.Purpose, sk.Purpose)
	}
	in.Operator = sk.Operator
	a, err := approval.FactoryDraft(in)
	if err != nil {
		return err
	}
	b, err := approval.SignFactory(a, priv)
	if err != nil {
		return err
	}
	v, err := an.VerifyFactory(b, time.Now())
	if err != nil {
		return fmt.Errorf("the signed approval does not verify against the pinned anchor: %w", err)
	}
	if v.Key.Purpose != approval.PurposeOperator {
		return fmt.Errorf("the signed approval verifies with purpose %s, not OPERATOR", v.Key.Purpose)
	}
	if err := create(*out, b, 0o644); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "factory approval %s for episode %s signed with key %s (%s), verified against the pinned anchor\n", a.ApprovalID, a.EpisodeID, v.Key.KeyID, v.Key.Purpose)

	return nil
}
