// Package releasetool holds the verification cores of cmd/odys-release:
// the facts a binding commits to (read from a bundle's own sealed records),
// the independent verification of a release set, and the dry run of what a
// server would accept from an installed trust directory. The policy is a
// parameter so that the tool passes release.Production() only, while the
// tagged TEST-authority demonstration (internal/releasedemo) exercises the
// same code under the TEST policy. Nothing here signs or installs.
package releasetool

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/evalplane"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/trustconfig"
)

// SHAHex is the lowercase hex sha256 of b.
func SHAHex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

// BundleFacts reads the sealed evaluator partition of the bundle at dir and
// returns the facts a binding commits to, given the approval anchor the
// deployment pins (its exact bytes) and the deployment's environment, with
// the bundle's descriptor and the exact descriptor bytes. A
// FACTORY_V2_EPISODE bundle (one Factory V2 episode, no case) is handled by
// factoryFacts. It refuses everything the evaluator server refuses at
// open: anything but a non-synthetic SEALED_EXPORT with exactly one case
// (or exactly one Factory episode); an approval that does
// not verify against this anchor, was verified at export time against
// another anchor, carries a key purpose other than the one the environment
// requires (PRODUCTION: OPERATOR, TEST: TEST), differs from the identity the
// provenance records, approves another classification, oracle revision or
// case, or binds other archives or consumed sources; and a provenance
// without an oracle parity PASS whose results digest recomputes.
func BundleFacts(dir string, anchorRaw []byte, now time.Time, environment string) (evalbind.Facts, bundle.Descriptor, []byte, error) {
	var f evalbind.Facts
	root, err := os.OpenRoot(dir)
	if err != nil {
		return f, bundle.Descriptor{}, nil, err
	}
	defer root.Close()
	d, _, raw, err := bundle.ReadDescriptorAt(root)
	if err != nil {
		return f, d, nil, err
	}
	if d.BundleKind != release.KindSealedExport || d.Synthetic {
		return f, d, raw, fmt.Errorf("%s is %s: only a SEALED_EXPORT can be released", dir, d.BundleKind)
	}
	bp, err := bundle.OpenPartitionAt(root, bundle.PartitionBrain, d)
	if err != nil {
		return f, d, raw, err
	}
	bm, err := bundle.ReadBrainManifest(bp)
	bp.Close()
	if err != nil {
		return f, d, raw, err
	}
	ep, err := bundle.OpenPartitionAt(root, bundle.PartitionEvaluator, d)
	if err != nil {
		return f, d, raw, err
	}
	defer ep.Close()
	mraw, _, err := ep.Read("EVAL-MANIFEST.json")
	if err != nil {
		return f, d, raw, err
	}
	var m evalplane.Manifest
	if err := bundle.StrictJSON(mraw, &m); err != nil {
		return f, d, raw, err
	}
	praw, psha, err := ep.Read("PROVENANCE.json")
	if err != nil {
		return f, d, raw, err
	}
	var prov evalplane.ExportProvenance
	if err := bundle.StrictJSON(praw, &prov); err != nil {
		return f, d, raw, err
	}
	// the export kind is decided by all three records together: a
	// FACTORY_V2_EPISODE bundle is one in the Brain manifest, the evaluator
	// manifest and the provenance; anything in between is refused
	factory := bm.ExportKind == bundle.ExportKindFactoryEpisode
	switch {
	case factory != (m.ExportKind == bundle.ExportKindFactoryEpisode) || factory != (prov.ExportKind == bundle.ExportKindFactoryEpisode) ||
		factory != (m.Factory != nil) || (!factory && (bm.ExportKind != "" || m.ExportKind != "" || prov.ExportKind != "")):
		return f, d, raw, errors.New("the Brain manifest, the evaluator manifest and the provenance disagree on the export kind")
	case prov.BundleKind != d.BundleKind || len(prov.SyntheticSignatures) != 0:
		return f, d, raw, errors.New("PROVENANCE.json does not record a signature-free SEALED_EXPORT")
	case factory:
		if want := evalplane.FactoryEpisodeIDs(m.Factory); len(m.Cases) != 0 || bm.Episode5s != m.Factory.EpisodeID5s || strings.Join(bm.Episodes, ",") != strings.Join(want, ",") {
			return f, d, raw, errors.New("a FACTORY_V2_EPISODE bundle must place exactly its one episode and no case (a dual-cadence bundle: the two projections of that episode)")
		}
	case len(m.Cases) != 1:
		return f, d, raw, fmt.Errorf("the bundle has %d cases; a release binds exactly one", len(m.Cases))
	}
	araw, asha, err := ep.Read("APPROVAL.json")
	if err != nil {
		return f, d, raw, fmt.Errorf("APPROVAL.json: %w", err)
	}
	anchorSHA := SHAHex(anchorRaw)
	anchor, _, err := approval.ParseAnchor(anchorRaw, anchorSHA)
	if err != nil {
		return f, d, raw, err
	}
	required, err := approval.PurposeForEnvironment(environment)
	if err != nil {
		return f, d, raw, err
	}
	if factory {
		f, err = factoryFacts(ep, m.Factory, &prov, psha, araw, asha, anchor, anchorSHA, required, environment, now)

		return f, d, raw, err
	}
	v, err := anchor.VerifyAttestation(araw, now)
	if err != nil {
		return f, d, raw, fmt.Errorf("APPROVAL.json does not verify against the anchor: %w", err)
	}
	switch {
	case v.Key.Purpose != required:
		return f, d, raw, fmt.Errorf("the approval key purpose is %s; the %s environment requires %s", v.Key.Purpose, environment, required)
	case prov.Approval.Status != "VERIFIED" || prov.Approval.ApprovalSHA256 != asha || prov.Approval.KeyID != v.Key.KeyID ||
		prov.Approval.KeyPurpose != v.Key.Purpose || prov.Approval.ApprovalID != v.Approval.ApprovalID ||
		prov.Approval.Operator != v.Approval.Operator || prov.Approval.ExpiresAt != v.Approval.ExpiresAt:
		return f, d, raw, errors.New("PROVENANCE.json does not record this approval as verified with this identity (key, purpose, id, operator, expiry)")
	case prov.Approval.TrustAnchorSHA256 != anchorSHA:
		return f, d, raw, errors.New("the approval was verified at export time against an anchor other than the one given; a release needs the same anchor")
	case prov.Oracle.Status != "PASS":
		return f, d, raw, errors.New("the provenance records no oracle parity PASS; a SEALED_EXPORT without it cannot be released")
	case v.Approval.Policy.ClassificationSHA256 != prov.ClassificationSHA:
		return f, d, raw, errors.New("the approval approves a classification other than the one the export used")
	case v.Approval.Policy.OracleArenaRevision != prov.Oracle.ArenaRevision:
		return f, d, raw, errors.New("the approval approves an oracle arena revision other than the one recorded")
	case v.Approval.CaseID != m.Cases[0].CaseID:
		return f, d, raw, errors.New("the approval approves a case other than the bundle's")
	}
	archives := map[string]bool{}
	for _, a := range prov.Archives {
		archives[a.ArchiveSHA256] = true
	}
	if len(v.Approval.Slots) != len(archives) {
		return f, d, raw, errors.New("the approval binds a different set of archives than the provenance records")
	}
	for _, sl := range v.Approval.Slots {
		if !archives[sl.ArchiveSHA256] {
			return f, d, raw, errors.New("the approval binds an archive the bundle does not contain")
		}
	}
	recorded := make([]approval.SourceDigest, 0, len(prov.Sources))
	for _, r := range prov.Sources {
		recorded = append(recorded, approval.SourceDigest{Path: r.Path, SHA256: r.SHA256})
	}
	if diff := approval.DiffConsumed(v.Approval.ConsumedSources, recorded); diff != "" {
		return f, d, raw, errors.New("the approval binds consumed sources other than the provenance records: " + diff)
	}
	want, err := evalplane.OracleResultsSHA256(prov.Oracle.Results)
	if err != nil || prov.Oracle.ResultsSHA256 != want {
		return f, d, raw, errors.New("PROVENANCE.json oracle results_sha256 is not the digest of its results")
	}
	ids := append([]string(nil), bm.Episodes...)
	sort.Strings(ids)
	o := prov.Oracle
	f = evalbind.Facts{CaseID: m.Cases[0].CaseID, EpisodeIDs: ids, ProvenanceSHA256: psha, ApprovalSHA256: asha,
		ApprovalID: v.Approval.ApprovalID, ApprovalKeyID: v.Key.KeyID, ApprovalAnchorSHA256: anchorSHA, ClassificationSHA256: prov.ClassificationSHA,
		Oracle: evalbind.Oracle{ArenaRevision: o.ArenaRevision, ArenaTree: o.ArenaTree, OracleRecordSHA256: o.RecordSHA256,
			EpisodeInspectSHA256: o.Binaries["episode-inspect"], EpisodeArchiveSHA256: o.Binaries["episode-archive"],
			ParityStatus: o.Status, ParityResultSHA256: o.ResultsSHA256}}

	return f, d, raw, nil
}

// factoryFacts is BundleFacts for a FACTORY_V2_EPISODE bundle. The approval
// is an odys.factory-episode-approval.v1 attestation, verified in its own
// signing domain (a Day 9 approval is never read as one, nor the reverse),
// under the key purpose the environment requires; it must be the approval
// the provenance records as verified against this anchor, approve the
// classification, the oracle revision (an oracle parity PASS is required
// unconditionally), the episode, the archive, the run directory (the sealed
// stage SHA256SUMS) and the dataset record the evaluator partition holds,
// and bind exactly the consumed sources the provenance records. These are
// the checks of the evaluator plane's verifyFactoryApproval; the facts are
// those of evalplane.(*Store).factoryFacts: the case id is the arena
// episode id the approval binds (a Factory V2 episode has no case), the
// episode ids the Brain partition's one opaque id.
func factoryFacts(ep *bundle.Partition, fm *evalplane.FactoryManifest, prov *evalplane.ExportProvenance, psha string, araw []byte, asha string,
	anchor *approval.Anchor, anchorSHA, required, environment string, now time.Time) (evalbind.Facts, error) {
	var f evalbind.Facts
	v, err := anchor.VerifyFactoryAttestation(araw, now)
	if err != nil {
		return f, fmt.Errorf("APPROVAL.json does not verify against the anchor as a %s approval: %w", approval.FactorySchema, err)
	}
	a := prov.Approval
	switch {
	case v.Key.Purpose != required:
		return f, fmt.Errorf("the approval key purpose is %s; the %s environment requires %s", v.Key.Purpose, environment, required)
	case a.Status != "VERIFIED" || a.ApprovalSHA256 != asha || a.KeyID != v.Key.KeyID || a.KeyPurpose != v.Key.Purpose ||
		a.ApprovalID != v.Approval.ApprovalID || a.Operator != v.Approval.Operator || a.ExpiresAt != v.Approval.ExpiresAt:
		return f, errors.New("PROVENANCE.json does not record this approval as verified with this identity (key, purpose, id, operator, expiry)")
	case a.TrustAnchorSHA256 != anchorSHA:
		return f, errors.New("the approval was verified at export time against an anchor other than the one given; a release needs the same anchor")
	case prov.Oracle.Status != "PASS":
		return f, errors.New("the provenance records no oracle parity PASS; a SEALED_EXPORT without it cannot be released")
	case v.Approval.Policy.ClassificationSHA256 != prov.ClassificationSHA:
		return f, errors.New("the approval approves a classification other than the one the export used")
	case v.Approval.Policy.OracleArenaRevision != prov.Oracle.ArenaRevision:
		return f, errors.New("the approval approves an oracle arena revision other than the one recorded")
	case v.Approval.EpisodeID != fm.ArenaEpisodeID:
		return f, errors.New("the approval approves an episode other than the bundle's")
	case v.Approval.ArchiveSHA256 != fm.ArchiveSHA256 || len(prov.Archives) != 1 || prov.Archives[0].ArchiveSHA256 != fm.ArchiveSHA256 ||
		prov.Archives[0].EpisodeID != fm.EpisodeID:
		return f, errors.New("the approval, the evaluator manifest and the provenance do not name exactly the same one archive")
	case fm.Sources["stage_sums"] == "" || v.Approval.RunDirSHA256 != ep.Sealed(fm.Sources["stage_sums"]):
		return f, errors.New("the approval approves a run directory other than the sealed stage SHA256SUMS of the bundle")
	case fm.Sources["dataset"] == "" || v.Approval.DatasetRecordSHA256 != ep.Sealed(fm.Sources["dataset"]):
		return f, errors.New("the approval approves a dataset record other than the bundle's")
	}
	recorded := make([]approval.SourceDigest, 0, len(prov.Sources))
	for _, r := range prov.Sources {
		recorded = append(recorded, approval.SourceDigest{Path: r.Path, SHA256: r.SHA256})
	}
	if diff := approval.DiffConsumed(v.Approval.ConsumedSources, recorded); diff != "" {
		return f, errors.New("the approval binds consumed sources other than the provenance records: " + diff)
	}
	want, err := evalplane.OracleResultsSHA256(prov.Oracle.Results)
	if err != nil || prov.Oracle.ResultsSHA256 != want {
		return f, errors.New("PROVENANCE.json oracle results_sha256 is not the digest of its results")
	}
	o := prov.Oracle

	return evalbind.Facts{CaseID: fm.ArenaEpisodeID, EpisodeIDs: evalplane.FactoryEpisodeIDs(fm), ProvenanceSHA256: psha, ApprovalSHA256: asha,
		ApprovalID: v.Approval.ApprovalID, ApprovalKeyID: v.Key.KeyID, ApprovalAnchorSHA256: anchorSHA, ClassificationSHA256: prov.ClassificationSHA,
		Oracle: evalbind.Oracle{ArenaRevision: o.ArenaRevision, ArenaTree: o.ArenaTree, OracleRecordSHA256: o.RecordSHA256,
			EpisodeInspectSHA256: o.Binaries["episode-inspect"], EpisodeArchiveSHA256: o.Binaries["episode-archive"],
			ParityStatus: o.Status, ParityResultSHA256: o.ResultsSHA256}}, nil
}

// VerifyInput is a release set to verify independently: the exact bytes of
// the deployment pin, the keyset and the release, optionally the evaluator
// binding and the approval anchor, and optionally the bundle and web
// directories to bind.
type VerifyInput struct {
	Deployment, Keyset, Release []byte
	Binding, Anchor             []byte
	BundleDir, WebDir           string
}

// Verify performs, under policy, every verification a server performs:
// the keyset against the pin, the release against the pin, the binding
// against the release, the anchor against the pin, the descriptor bytes
// and seals, the binding's fields against the bundle's records, and the
// web digest. report receives one line per passed step.
func Verify(in VerifyInput, policy release.Policy, now time.Time, report func(string)) error {
	var dep trustconfig.Deployment
	if err := release.DecodeCanonical(in.Deployment, &dep); err != nil {
		return fmt.Errorf("deployment: %w", err)
	}
	if SHAHex(in.Keyset) != dep.Keyset.SHA256 {
		return errors.New("keyset: not the keyset the deployment pins")
	}
	ks, err := release.VerifyKeyset(in.Keyset, release.KeysetPin{DeploymentID: dep.DeploymentID, AuthorityFingerprints: dep.Keyset.AuthorityFingerprints,
		MinSequence: dep.Keyset.MinSequence}, policy, now)
	if err != nil {
		return fmt.Errorf("keyset: %w", err)
	}
	report(fmt.Sprintf("keyset: verified (sequence %d, %d keys, authority %s)", ks.Keyset().Sequence, len(ks.Keyset().Keys), ks.AuthorityFingerprint()))
	rel, err := release.VerifyRelease(in.Release, ks, release.Pin{DeploymentID: dep.DeploymentID, ReleaseID: dep.Expected.ReleaseID, BundleID: dep.Expected.BundleID,
		Sequence: dep.Expected.Sequence, MinSequence: dep.MinReleaseSequence, Origins: dep.Origins}, policy, now)
	if err != nil {
		return fmt.Errorf("release: %w", err)
	}
	report(fmt.Sprintf("release: verified (%s, sequence %d, key %s, valid until %s)", rel.Release().ReleaseID, rel.Release().Sequence, rel.Key().KeyID, rel.ExpiresAt().Format(time.RFC3339)))
	var vb *evalbind.VerifiedBinding
	if in.Binding != nil {
		if vb, err = evalbind.Verify(in.Binding, rel); err != nil {
			return fmt.Errorf("binding: %w", err)
		}
		report("binding: verified against the release")
	}
	switch {
	case in.Anchor != nil:
		if _, _, err := approval.ParseAnchor(in.Anchor, dep.ApprovalAnchorSHA256); err != nil {
			return fmt.Errorf("anchor: %w", err)
		}
		report("anchor: the deployment-pinned approval anchor")
		if in.BundleDir != "" {
			f, d, raw, err := BundleFacts(in.BundleDir, in.Anchor, now, dep.Environment)
			if err != nil {
				return fmt.Errorf("bundle: %w", err)
			}
			if err := rel.BindBundle(raw, d.BundleKind, d.Partitions.Brain, d.Partitions.Evaluator); err != nil {
				return fmt.Errorf("bundle: %w", err)
			}
			report("bundle: descriptor bytes, kind and seals bound")
			if vb == nil {
				return errors.New("--bundle needs --binding to compare the bundle's facts")
			}
			if err := evalbind.Check(vb.Binding(), f); err != nil {
				return fmt.Errorf("bundle: %w", err)
			}
			report("bundle: every binding field matches the bundle's records")
		}
	case in.BundleDir != "":
		return errors.New("--bundle needs --anchor (the deployment-pinned approval anchor)")
	}
	if in.WebDir != "" {
		_, digest, err := release.WebAssetsDigest(os.DirFS(in.WebDir))
		if err != nil {
			return err
		}
		if err := rel.BindWebAssets(digest); err != nil {
			return fmt.Errorf("web: %w", err)
		}
		report("web: assets digest bound")
	}

	return nil
}

// CheckInstalled performs, under policy, exactly what a server with
// identity id and role would do at startup on the installed trust
// directory, plus the evaluator's pinned anchor and binding reads. It
// installs and changes nothing.
func CheckInstalled(trust string, role trustconfig.Role, id trustconfig.ServerIdentity, policy release.Policy, now time.Time, report func(string)) (*trustconfig.Authority, error) {
	a, err := trustconfig.Load(trust, role, id, policy, now)
	if err != nil {
		return nil, err
	}
	report(fmt.Sprintf("deployment %s, release %s (sequence %d), bundle %s, valid until %s", a.Deployment().DeploymentID,
		a.Release().Release().ReleaseID, a.Release().Release().Sequence, a.Release().Release().Bundle.BundleID, a.Release().ExpiresAt().Format(time.RFC3339)))
	if role == trustconfig.RoleEvaluator {
		anchorRaw, err := a.ReadPinned(trustconfig.PinnedApprovalAnchor)
		if err != nil {
			return nil, err
		}
		if _, _, err := approval.ParseAnchor(anchorRaw, a.Deployment().ApprovalAnchorSHA256); err != nil {
			return nil, err
		}
		braw, err := a.ReadPinned(trustconfig.PinnedEvaluatorBinding)
		if err != nil {
			return nil, err
		}
		if _, err := evalbind.Verify(braw, a.Release()); err != nil {
			return nil, err
		}
		report("evaluator: pinned approval anchor and evaluator binding verified")
	}

	return a, nil
}
