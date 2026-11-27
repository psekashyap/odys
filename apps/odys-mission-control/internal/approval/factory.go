package approval

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// FACTORY_V2_EPISODE approvals (Phase H). One sealed Factory V2 episode is
// exported under its own approval record, with its own schema and signing
// domain, so a Day 9 case approval can never be read as one and the strict
// Day 9 record keeps its exact field set. The signature, the trust anchor,
// the key purposes and the validity rules are those of the Day 9 approval.
const (
	FactorySchema         = "odys.factory-episode-approval.v1"
	FactoryConsumedSchema = "odys.factory-consumed-sources.v1"
	// ExportKindFactoryEpisode is the only export kind a factory approval
	// names.
	ExportKindFactoryEpisode = "FACTORY_V2_EPISODE"
)

var arenaEpisode = regexp.MustCompile(`^ep-[0-9a-f]{20}$`)

// FactoryApproval is the signed record of one FACTORY_V2_EPISODE export. It
// binds the run directory digest (sha256 of the stage SHA256SUMS, which the
// lifecycle record names as evidence.sealed.sha256), the episode id, the
// CP6 archive digest, the dataset record digest, the digest of the ODYS
// record set that enters the Brain partition and of the evaluation record
// set that enters the evaluator partition, every consumed source, the
// destination and the export policy.
type FactoryApproval struct {
	Schema                          string         `json:"schema"`
	ApprovalID                      string         `json:"approval_id"`
	KeyID                           string         `json:"key_id"`
	Operator                        string         `json:"operator"`
	Statement                       string         `json:"statement"`
	ExportKind                      string         `json:"export_kind"`
	EpisodeID                       string         `json:"episode_id"`
	EvidenceRootAuthorizationSHA256 string         `json:"evidence_root_authorization_sha256"`
	RunDirSHA256                    string         `json:"run_dir_sha256"`
	ArchiveSHA256                   string         `json:"archive_sha256"`
	DatasetRecordSHA256             string         `json:"dataset_record_sha256"`
	ODYSRecordSetSHA256             string         `json:"odys_record_set_sha256"`
	EvaluationRecordSetSHA256       string         `json:"evaluation_record_set_sha256"`
	ConsumedSources                 []SourceDigest `json:"consumed_sources"`
	Destination                     string         `json:"destination"`
	Policy                          Policy         `json:"policy"`
	IssuedAt                        string         `json:"issued_at"`
	ExpiresAt                       string         `json:"expires_at"`
}

// Factory approval bounds (dual-cadence, SI3 decision 3). A factory approval
// binds every file the export reads. A dual-cadence episode carries one
// odys.model.features.v1 and one odys.model.score.v1 record per stream,
// service and 5 s feature window (about 12 700 files for 22 services), far
// above the Day 9 bound (maxConsumedList, sized for a case of tens of
// files), so a factory approval may list up to maxFactoryConsumed sources
// (odysrec.MaxRecordFiles plus the Factory records) in a file of at most
// maxFactoryFileBytes (maxFactoryConsumed entries at 256 bytes). The Day 9
// bounds are unchanged; nothing about what is bound changes.
const (
	maxFactoryConsumed  = 32768
	maxFactoryFileBytes = 8 << 20
)

// FactoryPlan is what odys-export --factory-episode --plan-sources prints:
// the digests the operator reviews and signs.
type FactoryPlan struct {
	Schema                    string         `json:"schema"`
	ExportKind                string         `json:"export_kind"`
	EpisodeID                 string         `json:"episode_id"`
	RunDirSHA256              string         `json:"run_dir_sha256"`
	ArchiveSHA256             string         `json:"archive_sha256"`
	DatasetRecordSHA256       string         `json:"dataset_record_sha256"`
	ODYSRecordSetSHA256       string         `json:"odys_record_set_sha256"`
	EvaluationRecordSetSHA256 string         `json:"evaluation_record_set_sha256"`
	SyntheticSignatures       []string       `json:"synthetic_signatures"`
	Sources                   []SourceDigest `json:"sources"`
}

// FactoryVerified is a signature-checked factory approval.
type FactoryVerified struct {
	Approval FactoryApproval
	Key      AnchorKey
	SHA256   string
	Raw      []byte
}

// CanonicalFactory is the signed byte form of a.
func CanonicalFactory(a FactoryApproval) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(a); err != nil {
		return nil, err
	}

	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func factoryMessage(canonical []byte) []byte { return append([]byte(FactorySchema+"\x00"), canonical...) }

func (a FactoryApproval) validate() error {
	bad := func(f string) error { return fmt.Errorf("%w: field %s", ErrInvalid, f) }
	for name, v := range map[string]string{"evidence_root_authorization_sha256": a.EvidenceRootAuthorizationSHA256, "run_dir_sha256": a.RunDirSHA256,
		"archive_sha256": a.ArchiveSHA256, "dataset_record_sha256": a.DatasetRecordSHA256, "odys_record_set_sha256": a.ODYSRecordSetSHA256,
		"evaluation_record_set_sha256": a.EvaluationRecordSetSHA256, "policy.classification_sha256": a.Policy.ClassificationSHA256} {
		if !hex64.MatchString(v) {
			return bad(name)
		}
	}
	switch {
	case a.Schema != FactorySchema:
		return bad("schema")
	case !idText.MatchString(a.ApprovalID):
		return bad("approval_id")
	case !keyID.MatchString(a.KeyID):
		return bad("key_id")
	case strings.TrimSpace(a.Operator) == "" || len(a.Operator) > 256:
		return bad("operator")
	case strings.TrimSpace(a.Statement) == "" || len(a.Statement) > 2048:
		return bad("statement")
	case a.ExportKind != ExportKindFactoryEpisode:
		return bad("export_kind")
	case !arenaEpisode.MatchString(a.EpisodeID):
		return bad("episode_id")
	case !filepath.IsAbs(a.Destination) || filepath.Clean(a.Destination) != a.Destination:
		return bad("destination (absolute, clean)")
	case a.Policy.AllowedKind != KindSealedExport:
		return bad("policy.allowed_kind")
	case !gitRev.MatchString(a.Policy.OracleArenaRevision):
		return bad("policy.oracle_arena_revision")
	}
	if err := validConsumedN(a.ConsumedSources, maxFactoryConsumed); err != nil {
		return fmt.Errorf("%w: field consumed_sources: %v", ErrInvalid, err)
	}
	issued, err1 := time.Parse(time.RFC3339, a.IssuedAt)
	expires, err2 := time.Parse(time.RFC3339, a.ExpiresAt)
	if err1 != nil || err2 != nil || !expires.After(issued) || expires.Sub(issued) > maxLifetime {
		return bad("issued_at/expires_at (RFC3339, at most 30 days)")
	}

	return nil
}

// SignFactory produces a factory approval file for a with priv.
func SignFactory(a FactoryApproval, priv ed25519.PrivateKey) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("approval: bad private key")
	}
	a.KeyID = KeyIDOf(priv.Public().(ed25519.PublicKey))
	if a.Schema == "" {
		a.Schema = FactorySchema
	}
	if err := a.validate(); err != nil {
		return nil, err
	}
	canon, err := CanonicalFactory(a)
	if err != nil {
		return nil, err
	}
	sig := ed25519.Sign(priv, factoryMessage(canon))
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(Signed{Approval: canon, Signature: base64.StdEncoding.EncodeToString(sig)}); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// ReadFactoryFile reads and verifies a factory approval at path (see
// Anchor.ReadFile for the meaning of now).
func (an *Anchor) ReadFactoryFile(path string, now time.Time) (*FactoryVerified, error) {
	raw, _, err := readBounded(path, maxFactoryFileBytes)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}

	return an.VerifyFactory(raw, now)
}

// VerifyFactoryAttestation re-verifies, at serve time, a factory approval
// that authorized a past export (the rules of VerifyAttestation).
func (an *Anchor) VerifyFactoryAttestation(raw []byte, now time.Time) (*FactoryVerified, error) {
	if now.IsZero() {
		return nil, fmt.Errorf("%w: attestation verification needs the current time", ErrInvalid)
	}
	v, err := an.VerifyFactory(raw, time.Time{})
	if err != nil {
		return nil, err
	}
	issued, _ := time.Parse(time.RFC3339, v.Approval.IssuedAt)
	expires, _ := time.Parse(time.RFC3339, v.Approval.ExpiresAt)
	switch {
	case !issued.Before(expires):
		return nil, fmt.Errorf("%w: approval validity window is empty", ErrInvalid)
	case now.Add(clockSkew).Before(issued):
		return nil, fmt.Errorf("%w: approval issued in the future (%s)", ErrInvalid, v.Approval.IssuedAt)
	}

	return v, nil
}

// VerifyFactory checks raw (a factory approval file) against the anchor.
func (an *Anchor) VerifyFactory(raw []byte, now time.Time) (*FactoryVerified, error) {
	var s Signed
	if err := strict(raw, &s); err != nil || len(s.Approval) == 0 {
		return nil, fmt.Errorf("%w: not a valid approval file", ErrInvalid)
	}
	var a FactoryApproval
	if err := strict(s.Approval, &a); err != nil {
		return nil, fmt.Errorf("%w: factory approval record: %v", ErrInvalid, err)
	}
	canon, err := CanonicalFactory(a)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, s.Approval); err != nil || !bytes.Equal(compact.Bytes(), canon) {
		return nil, fmt.Errorf("%w: the approval record is not in canonical form (field order, duplicates or escaping)", ErrInvalid)
	}
	if err := a.validate(); err != nil {
		return nil, err
	}
	var key *AnchorKey
	for i := range an.Keys {
		if an.Keys[i].KeyID == a.KeyID {
			key = &an.Keys[i]
		}
	}
	if key == nil {
		return nil, fmt.Errorf("%w: key %s is not in the trust anchor", ErrUntrustedKey, a.KeyID)
	}
	pub, _ := base64.StdEncoding.DecodeString(key.PublicKey)
	sig, err := base64.StdEncoding.DecodeString(s.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, factoryMessage(canon), sig) {
		return nil, fmt.Errorf("%w: signature does not verify with key %s", ErrInvalid, a.KeyID)
	}
	issued, _ := time.Parse(time.RFC3339, a.IssuedAt)
	expires, _ := time.Parse(time.RFC3339, a.ExpiresAt)
	keyEnd, _ := time.Parse(time.RFC3339, key.NotAfter)
	if issued.After(keyEnd) {
		return nil, fmt.Errorf("%w: key %s had expired when the approval was issued", ErrUntrustedKey, a.KeyID)
	}
	if !now.IsZero() {
		switch {
		case now.After(keyEnd):
			return nil, fmt.Errorf("%w: key %s expired at %s", ErrUntrustedKey, a.KeyID, key.NotAfter)
		case now.Add(clockSkew).Before(issued):
			return nil, fmt.Errorf("%w: approval issued in the future (%s)", ErrInvalid, a.IssuedAt)
		case now.After(expires):
			return nil, fmt.Errorf("%w: approval expired at %s", ErrInvalid, a.ExpiresAt)
		}
	}
	sum := sha256.Sum256(raw)

	return &FactoryVerified{Approval: a, Key: *key, SHA256: hex.EncodeToString(sum[:]), Raw: raw}, nil
}

// FactoryActual is what the exporter verified, compared with the approval.
type FactoryActual struct {
	EpisodeID                       string
	EvidenceRootAuthorizationSHA256 string
	RunDirSHA256                    string
	ArchiveSHA256                   string
	DatasetRecordSHA256             string
	ODYSRecordSetSHA256             string
	EvaluationRecordSetSHA256       string
	ConsumedSources                 []SourceDigest
	Destination                     string
	ClassificationSHA256            string
}

// Check compares the approval with the verified source; every mismatching
// binding is named.
func (a FactoryApproval) Check(act FactoryActual) error {
	var bad []string
	cmp := func(name, want, got string) {
		if want != got {
			bad = append(bad, name)
		}
	}
	cmp("episode_id", a.EpisodeID, act.EpisodeID)
	cmp("evidence_root_authorization_sha256", a.EvidenceRootAuthorizationSHA256, act.EvidenceRootAuthorizationSHA256)
	cmp("run_dir_sha256", a.RunDirSHA256, act.RunDirSHA256)
	cmp("archive_sha256", a.ArchiveSHA256, act.ArchiveSHA256)
	cmp("dataset_record_sha256", a.DatasetRecordSHA256, act.DatasetRecordSHA256)
	cmp("odys_record_set_sha256", a.ODYSRecordSetSHA256, act.ODYSRecordSetSHA256)
	cmp("evaluation_record_set_sha256", a.EvaluationRecordSetSHA256, act.EvaluationRecordSetSHA256)
	cmp("destination", a.Destination, act.Destination)
	cmp("policy.classification_sha256", a.Policy.ClassificationSHA256, act.ClassificationSHA256)
	if d := DiffConsumed(a.ConsumedSources, act.ConsumedSources); d != "" {
		bad = append(bad, "consumed_sources ("+d+")")
	}
	if len(bad) > 0 {
		return fmt.Errorf("%w: %s", ErrMismatch, strings.Join(bad, ", "))
	}

	return nil
}

// FactoryDraftInput names what the operator approves. FactoryDraft only
// reads the plan, the classification and the oracle record.
type FactoryDraftInput struct {
	ApprovalID, Operator, Statement string
	EvidenceRoot                    string // holds ODYS-EVIDENCE-ROOT.json
	Plan                            string // odys-export --factory-episode --plan-sources output
	Destination                     string
	Classification                  string
	OracleRecord                    string // ORACLE.json of the pinned oracle build
	OracleArenaRevision             string // used when OracleRecord is empty
	IssuedAt                        time.Time
	ValidFor                        time.Duration
}

// FactoryDraft computes an unsigned factory approval from a reviewed plan.
func FactoryDraft(in FactoryDraftInput) (FactoryApproval, error) {
	a := FactoryApproval{Schema: FactorySchema, ApprovalID: in.ApprovalID, Operator: in.Operator, Statement: in.Statement,
		ExportKind: ExportKindFactoryEpisode, Policy: Policy{AllowedKind: KindSealedExport}}
	var err error
	if a.EvidenceRootAuthorizationSHA256, err = fileSHA(filepath.Join(in.EvidenceRoot, "ODYS-EVIDENCE-ROOT.json")); err != nil {
		return a, err
	}
	raw, err := os.ReadFile(in.Plan)
	if err != nil {
		return a, err
	}
	var p FactoryPlan
	if err := strict(raw, &p); err != nil || p.Schema != FactoryConsumedSchema || p.ExportKind != ExportKindFactoryEpisode {
		return a, fmt.Errorf("%s is not a %s plan", in.Plan, FactoryConsumedSchema)
	}
	if len(p.SyntheticSignatures) > 0 {
		return a, fmt.Errorf("the plan names synthetic signatures (%s): a synthetic source is never approved as SEALED_EXPORT", strings.Join(p.SyntheticSignatures, "; "))
	}
	a.EpisodeID, a.RunDirSHA256, a.ArchiveSHA256, a.DatasetRecordSHA256 = p.EpisodeID, p.RunDirSHA256, p.ArchiveSHA256, p.DatasetRecordSHA256
	a.ODYSRecordSetSHA256, a.EvaluationRecordSetSHA256, a.ConsumedSources = p.ODYSRecordSetSHA256, p.EvaluationRecordSetSHA256, p.Sources
	if a.Policy.ClassificationSHA256, err = fileSHA(in.Classification); err != nil {
		return a, err
	}
	a.Policy.OracleArenaRevision = in.OracleArenaRevision
	if in.OracleRecord != "" {
		var or struct {
			ArenaRevision string `json:"arena_revision"`
		}
		raw, err := os.ReadFile(in.OracleRecord)
		if err != nil || json.Unmarshal(raw, &or) != nil {
			return a, fmt.Errorf("oracle record %s: %v", in.OracleRecord, err)
		}
		a.Policy.OracleArenaRevision = or.ArenaRevision
	}
	dest, err := filepath.Abs(in.Destination)
	if err != nil {
		return a, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(dest))
	if err != nil {
		return a, fmt.Errorf("destination parent: %v", err)
	}
	a.Destination = filepath.Join(parent, filepath.Base(dest))
	issued := in.IssuedAt
	if issued.IsZero() {
		issued = time.Now()
	}
	if in.ValidFor <= 0 {
		in.ValidFor = 24 * time.Hour
	}
	a.IssuedAt = issued.UTC().Format(time.RFC3339)
	a.ExpiresAt = issued.Add(in.ValidFor).UTC().Format(time.RFC3339)

	return a, nil
}

// SetDigest is the digest of a record set: sha256 over "<sha256>  <path>\n"
// lines sorted by path (the SHA256SUMS form), so the operator can recompute
// it with sha256sum.
func SetDigest(list []SourceDigest) string {
	sorted := append([]SourceDigest(nil), list...)
	for i := 1; i < len(sorted); i++ {
		for j := i; j > 0 && sorted[j].Path < sorted[j-1].Path; j-- {
			sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
		}
	}
	h := sha256.New()
	for _, s := range sorted {
		fmt.Fprintf(h, "%s  %s\n", s.SHA256, s.Path)
	}

	return hex.EncodeToString(h.Sum(nil))
}
