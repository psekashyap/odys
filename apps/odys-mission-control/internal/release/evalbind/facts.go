package evalbind

import (
	"sort"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
)

// Facts is what a verifier established about the bundle itself,
// independently of any release: the case and episodes the evaluator
// partition names, the digests of the provenance and approval records it
// carries, the approval's identity, the anchor the verifier is pinned to,
// the classification digest and the oracle identity the provenance records.
// Check compares a binding against them field by field.
type Facts struct {
	CaseID               string
	EpisodeIDs           []string // sorted, unique
	ProvenanceSHA256     string   // sha256 of evaluator/PROVENANCE.json
	ApprovalSHA256       string   // sha256 of evaluator/APPROVAL.json
	ApprovalID           string
	ApprovalKeyID        string
	ApprovalAnchorSHA256 string // the deployment-pinned approval anchor
	ClassificationSHA256 string
	Oracle               Oracle
}

// Check refuses a binding whose fields differ from the facts in any way.
// The refusal (CodeBinding) names the first differing field. It is pure:
// the evaluator server and the release tool run the same comparison.
func Check(b Binding, f Facts) error {
	bad := func(field string) error {
		return release.Refuse(release.CodeBinding, "binding %s does not match the bundle", field)
	}
	ids := append([]string(nil), f.EpisodeIDs...)
	sort.Strings(ids)
	switch {
	case b.CaseID != f.CaseID:
		return bad("case_id")
	case len(b.EpisodeIDs) != len(ids):
		return bad("episode_ids")
	case b.ProvenanceSHA256 != f.ProvenanceSHA256:
		return bad("provenance_sha256")
	case b.ApprovalSHA256 != f.ApprovalSHA256:
		return bad("approval_sha256")
	case b.ApprovalID != f.ApprovalID:
		return bad("approval_id")
	case b.ApprovalKeyID != f.ApprovalKeyID:
		return bad("approval_key_id")
	case b.ApprovalAnchorSHA256 != f.ApprovalAnchorSHA256:
		return bad("approval_anchor_sha256")
	case b.ClassificationSHA256 != f.ClassificationSHA256:
		return bad("classification_sha256")
	case b.Oracle.ArenaRevision != f.Oracle.ArenaRevision:
		return bad("oracle.arena_revision")
	case b.Oracle.ArenaTree != f.Oracle.ArenaTree:
		return bad("oracle.arena_tree")
	case b.Oracle.OracleRecordSHA256 != f.Oracle.OracleRecordSHA256:
		return bad("oracle.oracle_record_sha256")
	case b.Oracle.EpisodeInspectSHA256 != f.Oracle.EpisodeInspectSHA256:
		return bad("oracle.episode_inspect_sha256")
	case b.Oracle.EpisodeArchiveSHA256 != f.Oracle.EpisodeArchiveSHA256:
		return bad("oracle.episode_archive_sha256")
	case b.Oracle.ParityStatus != f.Oracle.ParityStatus:
		return bad("oracle.parity_status")
	case b.Oracle.ParityResultSHA256 != f.Oracle.ParityResultSHA256:
		return bad("oracle.parity_result_sha256")
	}
	for i, e := range ids {
		if b.EpisodeIDs[i] != e || (i > 0 && ids[i-1] == e) {
			return bad("episode_ids")
		}
	}

	return nil
}
