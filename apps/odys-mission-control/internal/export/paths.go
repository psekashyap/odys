package export

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
)

// AuthorizationFile is the operator's explicit authorization of an
// isolated evidence-copy root. Its presence, not any directory name, is
// what makes a root acceptable.
const AuthorizationFile = "ODYS-EVIDENCE-ROOT.json"

// AuthorizationSchema is the schema of AuthorizationFile.
const AuthorizationSchema = "odys.evidence-root.v1"

// Authorization is the operator record in AuthorizationFile.
type Authorization struct {
	Schema       string `json:"schema"`
	AuthorizedBy string `json:"authorized_by"`
	Statement    string `json:"statement"`
	CopyOf       string `json:"copy_of"`
}

// day9Names are refused as an extra safeguard; they never authorize.
var day9Names = []string{"day9-live-roots", "day9-ops", "LOCAL-RESEARCH-V1", "autonomous-historical-lab-vm-2"}

// physical resolves p to an absolute path with every symlink resolved.
func physical(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}

	return filepath.EvalSymlinks(abs)
}

// within reports whether p is root or lies inside it (both physical).
func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)

	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func overlap(a, b string) bool { return within(a, b) || within(b, a) }

// paths are the authorized, physically resolved locations of one export.
type paths struct {
	root, caseRoot, caseResult, disclosure, out string
	caseRel, caseResultRel, disclosureRel       string
	auth                                        Authorization
	authSHA                                     string
	// approval is the signature-verified operator approval (nil without
	// --approval); its bindings are checked against the source in Run.
	approval  *approval.Verified
	anchorSHA string
}

// repoRoot walks up from dir to the nearest directory holding .git.
func repoRoot(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return ""
		}
	}
}

// evidenceRoot is an authorized evidence-copy root and the protected
// roots every input and output is checked against.
type evidenceRoot struct {
	root      string
	auth      Authorization
	authSHA   string
	protected []string
}

// authorizeRoot resolves the evidence root, reads its operator
// authorization and refuses Day 9 locations and protected overlaps.
func authorizeRoot(evidence string, protectedRoots []string) (evidenceRoot, error) {
	var er evidenceRoot
	if evidence == "" {
		return er, fail(EProtectedSource, "--evidence-root is required: name the operator-authorized isolated evidence copy")
	}
	root, err := physical(evidence)
	if err != nil {
		return er, fail(EProtectedSource, "evidence root: %v", err)
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() || root == string(filepath.Separator) {
		return er, fail(EProtectedSource, "evidence root %s is not a directory", root)
	}
	for _, n := range day9Names {
		if strings.Contains(root, n) {
			return er, fail(EProtectedSource, "evidence root %s looks like a Day 9 production location (%s); export only from an isolated copy", root, n)
		}
	}
	raw, err := os.ReadFile(filepath.Join(root, AuthorizationFile))
	if err != nil {
		return er, fail(EProtectedSource, "evidence root carries no %s: the operator has not authorized it as an isolated copy", AuthorizationFile)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&er.auth); err != nil || er.auth.Schema != AuthorizationSchema || strings.TrimSpace(er.auth.AuthorizedBy) == "" ||
		strings.TrimSpace(er.auth.Statement) == "" {
		return er, fail(EProtectedSource, "%s is not a valid %s record", AuthorizationFile, AuthorizationSchema)
	}
	er.authSHA = sha256Hex(raw)
	er.root = root

	er.protected = append([]string(nil), protectedRoots...)
	if cwd, err := os.Getwd(); err == nil {
		if r := repoRoot(cwd); r != "" {
			er.protected = append(er.protected, r)
		}
	}
	for _, pr := range er.protected {
		pp, err := physical(pr)
		if err != nil {
			continue
		}
		if overlap(pp, root) {
			return er, fail(EProtectedSource, "evidence root %s overlaps protected root %s", root, pp)
		}
	}

	return er, nil
}

// resolveIn resolves v physically and requires it strictly inside the
// root; it returns the physical path and its root-relative form.
func (er evidenceRoot) resolveIn(what, v string) (string, string, error) {
	pp, err := physical(v)
	if err != nil {
		return "", "", fail(EProtectedSource, "%s: %v", what, err)
	}
	if !within(er.root, pp) || pp == er.root {
		return "", "", fail(EProtectedSource, "%s %s resolves outside the authorized evidence root", what, pp)
	}
	rel, _ := filepath.Rel(er.root, pp)

	return pp, filepath.ToSlash(rel), nil
}

func authorize(o Options) (paths, error) {
	var p paths
	er, err := authorizeRoot(o.EvidenceRoot, o.ProtectedRoots)
	if err != nil {
		return p, err
	}
	root, protected := er.root, er.protected
	p.auth, p.authSHA, p.root = er.auth, er.authSHA, er.root
	resolveIn := er.resolveIn
	if p.caseRoot, p.caseRel, err = resolveIn("case root", o.CaseRoot); err != nil {
		return p, err
	}
	if p.caseResult, p.caseResultRel, err = resolveIn("case result", o.CaseResult); err != nil {
		return p, err
	}
	if o.Disclosure != "" {
		if p.disclosure, p.disclosureRel, err = resolveIn("disclosure", o.Disclosure); err != nil {
			return p, err
		}
	}

	if o.PlanSources {
		// a plan writes nothing and needs no approval
		return p, nil
	}
	out, err := resolveOut(o.Out, append(protected, root))
	if err != nil {
		return p, err
	}
	p.out = out

	switch {
	case o.Approval == "" && o.TrustAnchor == "":
	case o.Approval == "" || o.TrustAnchor == "":
		return p, fail(EApprovalInvalid, "--approval and --trust-anchor must be given together")
	default:
		// The anchor must be held apart from everything the operator
		// approves: an anchor inside the evidence copy would vouch for it.
		forbidden := append([]string{root, out}, protected...)
		an, sha, err := approval.LoadAnchor(o.TrustAnchor, forbidden, o.TrustAnchorSHA256)
		if err != nil {
			return p, approvalFail(err)
		}
		now := time.Now()
		if o.Now != nil {
			now = o.Now()
		}
		v, err := an.ReadFile(o.Approval, now)
		if err != nil {
			return p, approvalFail(err)
		}
		p.approval, p.anchorSHA = v, sha
	}

	return p, nil
}

// approvalFail maps an approval refusal to its export code.
func approvalFail(err error) *Error {
	code := EApprovalInvalid
	switch {
	case errors.Is(err, approval.ErrUntrustedKey):
		code = EUntrustedKey
	case errors.Is(err, approval.ErrMismatch):
		code = EApprovalMismatch
	}

	return &Error{Code: code, Detail: err.Error(), Cause: err}
}

func describe(p paths) string {
	return fmt.Sprintf("evidence root authorized by %q (%s)", p.auth.AuthorizedBy, p.authSHA[:12])
}

// resolveOut resolves and checks the output directory: it must not exist
// or be empty, and must not overlap any of the given roots.
func resolveOut(o string, roots []string) (string, error) {
	if o == "" {
		return "", fail(EOutputOverlap, "--out is required")
	}
	outAbs, err := filepath.Abs(o)
	if err != nil {
		return "", fail(EOutputOverlap, "%v", err)
	}
	parent, err := physical(filepath.Dir(outAbs))
	if err != nil {
		return "", fail(EOutputOverlap, "output parent: %v", err)
	}
	out := filepath.Join(parent, filepath.Base(outAbs))
	if info, err := os.Lstat(out); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", fail(EOutputOverlap, "output %s exists and is not a directory", out)
		}
		entries, _ := os.ReadDir(out)
		if len(entries) != 0 {
			return "", fail(EOutputOverlap, "output %s is not empty", out)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", fail(EOutputOverlap, "output: %v", err)
	}
	for _, pr := range roots {
		pp, err := physical(pr)
		if err != nil {
			continue
		}
		if overlap(pp, out) {
			return "", fail(EOutputOverlap, "output %s overlaps %s (source, evidence root or protected root)", out, pp)
		}
	}

	return out, nil
}
