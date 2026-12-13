package evalplane

import (
	"fmt"
	"net/http"
	"sort"

	"github.com/psekashyap/odys/apps/odys-mission-control/internal/approval"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/authz"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/bundle"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/envelope"
	"github.com/psekashyap/odys/apps/odys-mission-control/internal/release/evalbind"
)

// loadedRecord is one verified scientific record file.
type loadedRecord struct {
	data   any
	schema string
	sha    string
}

// loadRecords reads and checks every record EVAL-MANIFEST names, the case
// records and the export provenance. A SEALED_EXPORT bundle must carry
// provenance that justifies its kind: no synthetic signature, oracle PASS.
func (s *Store) loadRecords(ep *bundle.Partition) error {
	s.records = map[string]map[string]loadedRecord{}
	s.caseRecs = map[string]loadedRecord{}
	for _, c := range s.manifest.Cases {
		if c.HasRecord {
			var cr CaseRecord
			raw, sha, err := ep.Read("cases/" + c.CaseID + ".json")
			if err != nil {
				return fmt.Errorf("%w: case record %s: %w", bundle.ErrInvalid, c.CaseID, err)
			}
			if err := bundle.StrictJSON(raw, &cr); err != nil || cr.Schema != CaseSchema || cr.CaseID != c.CaseID {
				return fmt.Errorf("%w: case record %s", bundle.ErrInvalid, c.CaseID)
			}
			s.caseRecs[c.CaseID] = loadedRecord{data: cr, schema: CaseSchema, sha: sha}
		}
		for _, ce := range c.Episodes {
			for _, kind := range ce.Records {
				schema, ok := RecordSchemas[kind]
				if !ok {
					return fmt.Errorf("%w: unknown record kind %q", bundle.ErrInvalid, kind)
				}
				raw, sha, err := ep.Read("records/" + ce.EpisodeID + "/" + kind + ".json")
				if err != nil {
					return fmt.Errorf("%w: record %s/%s: %w", bundle.ErrInvalid, ce.EpisodeID, kind, err)
				}
				v, err := decodeRecord(kind, raw)
				if err != nil {
					return err
				}
				if s.records[ce.EpisodeID] == nil {
					s.records[ce.EpisodeID] = map[string]loadedRecord{}
				}
				s.records[ce.EpisodeID][kind] = loadedRecord{data: v, schema: schema, sha: sha}
			}
		}
	}
	raw, sha, err := ep.Read("PROVENANCE.json")
	switch {
	case err == nil:
		var p ExportProvenance
		if err := bundle.StrictJSON(raw, &p); err != nil || p.Schema != ProvenanceSchema || p.BundleKind != s.Descriptor.BundleKind {
			return fmt.Errorf("%w: PROVENANCE.json", bundle.ErrInvalid)
		}
		s.export, s.exportSHA = &p, sha
	case len(s.records) > 0 || s.Descriptor.BundleKind == bundle.KindSealedExport:
		return fmt.Errorf("%w: an exported bundle must carry PROVENANCE.json", bundle.ErrInvalid)
	}
	if s.Descriptor.BundleKind == bundle.KindSealedExport {
		if s.export == nil || len(s.export.SyntheticSignatures) != 0 || s.export.Oracle.Status != "PASS" {
			return fmt.Errorf("%w: SEALED_EXPORT without a verified, signature-free, oracle-checked provenance", bundle.ErrInvalid)
		}
		if s.anchor == nil {
			return fmt.Errorf("%w: a SEALED_EXPORT bundle is served only with the operator trust anchor", bundle.ErrInvalid)
		}
		if s.export.Approval.Status != "VERIFIED" || s.export.Approval.KeyPurpose != s.purpose {
			return fmt.Errorf("%w: SEALED_EXPORT without a verified %s approval", bundle.ErrInvalid, s.purpose)
		}
		// the parity results digest a release binding commits to must be
		// the digest of the results actually recorded
		want, err := OracleResultsSHA256(s.export.Oracle.Results)
		if err != nil || s.export.Oracle.ResultsSHA256 != want {
			return fmt.Errorf("%w: PROVENANCE.json oracle results_sha256 is not the digest of its results", bundle.ErrInvalid)
		}
	}
	if s.export != nil && s.export.Approval.Status == "VERIFIED" {
		if s.manifest.ExportKind == bundle.ExportKindFactoryEpisode {
			if s.export.ExportKind != bundle.ExportKindFactoryEpisode {
				return fmt.Errorf("%w: PROVENANCE.json export kind", bundle.ErrInvalid)
			}
			return s.verifyFactoryApproval(ep)
		}
		return s.verifyApproval(ep)
	}

	return nil
}

// crossCheck (release mode) requires the bundle's own records to be exactly
// what the deployment's evaluator binding commits to: one case, the
// episodes, the provenance and approval digests, the approval's identity,
// the pinned anchor, the classification and the oracle identity. The
// export-time anchor must be the deployment-pinned one (fail closed; an
// anchor rotation protocol does not exist).
func (s *Store) crossCheck() error {
	bad := func(why string) error { return fmt.Errorf("%w: release binding: %s", bundle.ErrInvalid, why) }
	switch {
	case s.export == nil || (s.approved == nil && s.factoryApproved == nil):
		return bad("the bundle carries no verified approval and provenance")
	case s.factory == nil && len(s.manifest.Cases) != 1:
		return bad(fmt.Sprintf("the manifest has %d cases; a release binds exactly one", len(s.manifest.Cases)))
	case s.export.Approval.TrustAnchorSHA256 != s.anchorSHA:
		return bad("the approval was verified at export time against an anchor other than the deployment-pinned one")
	}
	facts, err := s.Facts()
	if err != nil {
		return err
	}
	if err := evalbind.Check(s.binding.Binding(), facts); err != nil {
		return fmt.Errorf("%w: %w", bundle.ErrInvalid, err)
	}

	return nil
}

// Facts is what the loaded bundle establishes for a release binding
// (evalbind.Facts): available once provenance and a verified approval are
// loaded. The anchor digest is the one this store was given (in release
// mode the deployment's pin).
func (s *Store) Facts() (evalbind.Facts, error) {
	if s.factory != nil {
		return s.factoryFacts()
	}
	if s.export == nil || s.approved == nil || len(s.manifest.Cases) != 1 {
		return evalbind.Facts{}, fmt.Errorf("%w: facts need provenance, a verified approval and exactly one case", bundle.ErrInvalid)
	}
	ids := make([]string, 0, len(s.eps))
	for id := range s.eps {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	o := s.export.Oracle

	return evalbind.Facts{CaseID: s.manifest.Cases[0].CaseID, EpisodeIDs: ids, ProvenanceSHA256: s.exportSHA,
		ApprovalSHA256: s.approved.SHA256, ApprovalID: s.approved.Approval.ApprovalID, ApprovalKeyID: s.approved.Key.KeyID,
		ApprovalAnchorSHA256: s.anchorSHA, ClassificationSHA256: s.export.ClassificationSHA,
		Oracle: evalbind.Oracle{ArenaRevision: o.ArenaRevision, ArenaTree: o.ArenaTree, OracleRecordSHA256: o.RecordSHA256,
			EpisodeInspectSHA256: o.Binaries["episode-inspect"], EpisodeArchiveSHA256: o.Binaries["episode-archive"],
			ParityStatus: o.Status, ParityResultSHA256: o.ResultsSHA256}}, nil
}

// verifyApproval re-checks the copied approval: its bytes must be the ones
// the exporter verified and, when the trust anchor is configured, its
// signature must verify and it must bind exactly the archives the
// provenance records.
func (s *Store) verifyApproval(ep *bundle.Partition) error {
	bad := func(why string) error { return fmt.Errorf("%w: APPROVAL.json %s", bundle.ErrInvalid, why) }
	raw, sha, err := ep.Read("APPROVAL.json")
	if err != nil {
		return bad("missing")
	}
	if sha != s.export.Approval.ApprovalSHA256 {
		return bad("differs from the approval the exporter verified")
	}
	if s.anchor == nil {
		return nil
	}
	// an export-time attestation: signature, key present and valid at
	// issue, a well-formed window not issued in the future; serving
	// lifetime is the release's, never the approval's 24 h window
	v, err := s.anchor.VerifyAttestation(raw, s.now())
	if err != nil {
		return bad("does not verify against the trust anchor: " + err.Error())
	}
	a := s.export.Approval
	if v.Key.KeyID != a.KeyID || v.Key.Purpose != a.KeyPurpose || v.Approval.ApprovalID != a.ApprovalID ||
		v.Approval.Operator != a.Operator || v.Approval.ExpiresAt != a.ExpiresAt {
		return bad("identity differs from the recorded approval (key, purpose, id, operator or expiry)")
	}
	if v.Approval.Policy.ClassificationSHA256 != s.export.ClassificationSHA {
		return bad("approves a classification other than the one the export used")
	}
	if s.export.Oracle.Status == "PASS" && v.Approval.Policy.OracleArenaRevision != s.export.Oracle.ArenaRevision {
		return bad("approves an oracle arena revision other than the one recorded")
	}
	caseOK := false
	for _, c := range s.manifest.Cases {
		caseOK = caseOK || c.CaseID == v.Approval.CaseID
	}
	if !caseOK {
		return bad("approves a case the bundle does not contain")
	}
	want := map[string]bool{}
	for _, a := range s.export.Archives {
		want[a.ArchiveSHA256] = true
	}
	if len(v.Approval.Slots) != len(want) {
		return bad("binds a different set of archives")
	}
	for _, sl := range v.Approval.Slots {
		if !want[sl.ArchiveSHA256] {
			return bad("binds an archive the bundle does not contain")
		}
	}
	recorded := make([]approval.SourceDigest, 0, len(s.export.Sources))
	for _, r := range s.export.Sources {
		recorded = append(recorded, approval.SourceDigest{Path: r.Path, SHA256: r.SHA256})
	}
	if d := approval.DiffConsumed(v.Approval.ConsumedSources, recorded); d != "" {
		return bad("binds consumed sources other than the provenance records: " + d)
	}
	s.approved = v

	return nil
}

func decodeRecord(kind string, raw []byte) (any, error) {
	bad := func() error { return fmt.Errorf("%w: %s record", bundle.ErrInvalid, kind) }
	switch kind {
	case RecordQ01:
		var r Q01Record
		if bundle.StrictJSON(raw, &r) != nil || r.Schema != Q01Schema {
			return nil, bad()
		}
		return r, nil
	case RecordDQ:
		var r DQRecord
		if bundle.StrictJSON(raw, &r) != nil || r.Schema != DQSchema {
			return nil, bad()
		}
		return r, nil
	case RecordPhases:
		var r PhasesRecord
		if bundle.StrictJSON(raw, &r) != nil || r.Schema != PhasesSchema {
			return nil, bad()
		}
		for _, f := range r.Faults {
			if f.RecoveryLabel != RestorationLabel {
				return nil, bad()
			}
		}
		return r, nil
	case RecordMetrics:
		var r MetricsRecord
		if bundle.StrictJSON(raw, &r) != nil || r.Schema != MetricsSchema {
			return nil, bad()
		}
		return r, nil
	case RecordGuard:
		var r GuardRecord
		if bundle.StrictJSON(raw, &r) != nil || r.Schema != GuardSchema {
			return nil, bad()
		}
		return r, nil
	}

	return nil, bad()
}

// record answers one scientific record route. A bundle without G2 records
// (the G1 synthetic fixtures) keeps answering REQUIRES_SEALED_EVIDENCE; an
// exported bundle answers NOT_RECORDED_FOR_EPISODE when the record does not
// exist for this episode (for example Q01 of a HEALTHY episode).
func (s *Store) record(kind string) func(http.ResponseWriter, *http.Request, *evalEpisode) {
	return func(w http.ResponseWriter, _ *http.Request, e *evalEpisode) {
		r, ok := s.records[e.ep.EpisodeID][kind]
		switch {
		case s.factory != nil && (kind == RecordQ01 || kind == RecordDQ):
			envelope.Write(w, http.StatusOK, envelope.Unavailable(ReasonDay9Construct))
		case s.factory != nil && !ok:
			envelope.Write(w, http.StatusOK, envelope.Unavailable(ReasonNotExported))
		case ok:
			envelope.Write(w, http.StatusOK, envelope.OK(s.state(), envelope.Source{Kind: s.src(), Schema: r.schema, SHA256: r.sha}, r.data))
		case s.export == nil:
			envelope.Write(w, http.StatusOK, envelope.Unavailable("REQUIRES_SEALED_EVIDENCE"))
		default:
			envelope.Write(w, http.StatusOK, envelope.Unavailable("NOT_RECORDED_FOR_EPISODE"))
		}
	}
}

func (s *Store) caseRecord(w http.ResponseWriter, r *http.Request, _ authz.Principal) {
	rec, ok := s.caseRecs[r.PathValue("case")]
	if !ok {
		if s.export == nil {
			envelope.Write(w, http.StatusOK, envelope.Unavailable("REQUIRES_SEALED_EVIDENCE"))

			return
		}
		envelope.WriteError(w, http.StatusNotFound, "not_found")

		return
	}
	envelope.Write(w, http.StatusOK, envelope.OK(s.state(), envelope.Source{Kind: s.src(), Schema: rec.schema, SHA256: rec.sha}, rec.data))
}
