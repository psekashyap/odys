// Package evalbind is the evaluator-only half of a release
// (odys.bundle-release.evaluator.v1): the case, episodes, provenance,
// approval and oracle identity that a released bundle must carry. The
// signed release commits to it with a hiding hash (a random nonce is part
// of the binding), so the Brain server verifies the release without ever
// seeing these identifiers. The Brain server must never import this
// package.
package evalbind

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"sort"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
)

// Schema is the binding's schema and commitment domain.
const Schema = "odys.bundle-release.evaluator.v1"

// ParityPass is the only oracle parity status a release can carry.
const ParityPass = "PASS"

// Binding is the evaluator-only record a release commits to.
type Binding struct {
	Schema               string   `json:"schema"`
	ReleaseID            string   `json:"release_id"`
	DeploymentID         string   `json:"deployment_id"`
	Nonce                string   `json:"nonce"`
	CaseID               string   `json:"case_id"`
	EpisodeIDs           []string `json:"episode_ids"`
	ProvenanceSHA256     string   `json:"provenance_sha256"`
	ApprovalSHA256       string   `json:"approval_sha256"`
	ApprovalID           string   `json:"approval_id"`
	ApprovalKeyID        string   `json:"approval_key_id"`
	ApprovalAnchorSHA256 string   `json:"approval_anchor_sha256"`
	ClassificationSHA256 string   `json:"classification_sha256"`
	Oracle               Oracle   `json:"oracle"`
}

// Oracle is the identity of the pinned oracle build and its parity result.
type Oracle struct {
	ArenaRevision        string `json:"arena_revision"`
	ArenaTree            string `json:"arena_tree"`
	OracleRecordSHA256   string `json:"oracle_record_sha256"`
	EpisodeInspectSHA256 string `json:"episode_inspect_sha256"`
	EpisodeArchiveSHA256 string `json:"episode_archive_sha256"`
	ParityStatus         string `json:"parity_status"`
	ParityResultSHA256   string `json:"parity_result_sha256"`
}

var (
	caseIDPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	episodeIDPattern = regexp.MustCompile(`^ep-[0-9a-f]{20}$`)
	// approvalIDPattern is internal/approval's own approval_id pattern, so
	// every valid approval can be bound.
	approvalIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	keyIDPattern      = regexp.MustCompile(`^[0-9a-f]{16}$`)
	gitObjectPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Commitment is sha256(Schema + "\x00" + Canonical(b)), the value a release
// carries as evaluator_binding_sha256.
func Commitment(b Binding) (string, error) {
	canon, err := release.Canonical(b)
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(append([]byte(Schema+"\x00"), canon...))

	return hex.EncodeToString(s[:]), nil
}

// VerifiedBinding is a binding that passed Verify. Its state is private so
// that only this package can produce one.
type VerifiedBinding struct {
	b      Binding
	sha256 string
}

// Binding is a copy of the verified binding; changing it changes nothing
// that was verified.
func (v *VerifiedBinding) Binding() Binding {
	b := v.b
	b.EpisodeIDs = append([]string(nil), v.b.EpisodeIDs...)

	return b
}

// SHA256 is the sha256 of the binding file bytes that were verified.
func (v *VerifiedBinding) SHA256() string { return v.sha256 }

// Verified reports whether v came from Verify.
func (v *VerifiedBinding) Verified() bool { return v != nil && v.sha256 != "" }

// Verify decodes a binding file and checks it against a verified release:
// its canonical commitment must equal the release's
// evaluator_binding_sha256 and it must name the same release and
// deployment, so a binding cannot be moved to another release.
func Verify(raw []byte, rel *release.VerifiedRelease) (*VerifiedBinding, error) {
	if !rel.Verified() {
		return nil, release.Refuse(release.CodePolicy, "release not verified")
	}
	var b Binding
	if err := release.DecodeCanonical(raw, &b); err != nil {
		return nil, err
	}
	if b.Schema != Schema {
		return nil, release.Refuse(release.CodeSchema, "binding schema %q", b.Schema)
	}
	if err := b.formats(); err != nil {
		return nil, err
	}
	r := rel.Release()
	c, err := Commitment(b)
	if err != nil {
		return nil, err
	}
	switch {
	case c != r.EvaluatorBindingSHA256:
		return nil, release.Refuse(release.CodeBinding, "binding is not the one the release commits to")
	case b.ReleaseID != r.ReleaseID || b.DeploymentID != r.DeploymentID:
		return nil, release.Refuse(release.CodeBinding, "binding names another release or deployment")
	}
	sum := sha256.Sum256(raw)
	vb := &VerifiedBinding{b: b, sha256: hex.EncodeToString(sum[:])}
	vb.b.EpisodeIDs = append([]string(nil), b.EpisodeIDs...)

	return vb, nil
}

func (b Binding) formats() error {
	bad := func(f string) error { return release.Refuse(release.CodeMalformed, "binding field %s", f) }
	switch {
	case !release.IsID(b.ReleaseID):
		return bad("release_id")
	case !release.IsID(b.DeploymentID):
		return bad("deployment_id")
	case !release.IsSHA256(b.Nonce):
		return bad("nonce (32 random bytes, hex)")
	case !caseIDPattern.MatchString(b.CaseID):
		return bad("case_id")
	case len(b.EpisodeIDs) == 0 || !sort.StringsAreSorted(b.EpisodeIDs):
		return bad("episode_ids (non-empty, sorted)")
	case !release.IsSHA256(b.ProvenanceSHA256):
		return bad("provenance_sha256")
	case !release.IsSHA256(b.ApprovalSHA256):
		return bad("approval_sha256")
	case !approvalIDPattern.MatchString(b.ApprovalID):
		return bad("approval_id")
	case !keyIDPattern.MatchString(b.ApprovalKeyID):
		return bad("approval_key_id")
	case !release.IsSHA256(b.ApprovalAnchorSHA256):
		return bad("approval_anchor_sha256")
	case !release.IsSHA256(b.ClassificationSHA256):
		return bad("classification_sha256")
	case !gitObjectPattern.MatchString(b.Oracle.ArenaRevision):
		return bad("oracle.arena_revision")
	case !gitObjectPattern.MatchString(b.Oracle.ArenaTree):
		return bad("oracle.arena_tree")
	case !release.IsSHA256(b.Oracle.OracleRecordSHA256):
		return bad("oracle.oracle_record_sha256")
	case !release.IsSHA256(b.Oracle.EpisodeInspectSHA256):
		return bad("oracle.episode_inspect_sha256")
	case !release.IsSHA256(b.Oracle.EpisodeArchiveSHA256):
		return bad("oracle.episode_archive_sha256")
	case b.Oracle.ParityStatus != ParityPass:
		return bad("oracle.parity_status")
	case !release.IsSHA256(b.Oracle.ParityResultSHA256):
		return bad("oracle.parity_result_sha256")
	}
	for i, e := range b.EpisodeIDs {
		if !episodeIDPattern.MatchString(e) || (i > 0 && b.EpisodeIDs[i-1] == e) {
			return bad("episode_ids (pattern, unique)")
		}
	}

	return nil
}
