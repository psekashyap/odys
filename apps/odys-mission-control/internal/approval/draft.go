package approval

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// DraftInput names the files an operator approves. Draft only reads them.
type DraftInput struct {
	ApprovalID     string
	Operator       string
	Statement      string
	EvidenceRoot   string // holds ODYS-EVIDENCE-ROOT.json
	CaseRoot       string // holds episodes/P*/SHA256SUMS and the CP6 archives
	CaseResult     string
	Disclosure     string // optional
	Destination    string // the bundle directory the export will create
	Classification string // CLASSIFICATION.json the export will use
	OracleRecord   string // ORACLE.json of the pinned oracle build
	// ConsumedSources is the manifest printed by odys-export --plan-sources.
	ConsumedSources string
	// OracleArenaRevision is used instead of OracleRecord when that is empty.
	OracleArenaRevision string
	IssuedAt            time.Time
	ValidFor            time.Duration
}

func fileSHA(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// Draft computes the bindings of an approval from the files the operator
// intends to approve. The result is unsigned.
func Draft(in DraftInput) (Approval, error) {
	a := Approval{Schema: Schema, ApprovalID: in.ApprovalID, Operator: in.Operator, Statement: in.Statement,
		Policy: Policy{AllowedKind: KindSealedExport}}
	var err error
	if a.EvidenceRootAuthorizationSHA256, err = fileSHA(filepath.Join(in.EvidenceRoot, "ODYS-EVIDENCE-ROOT.json")); err != nil {
		return a, err
	}
	crRaw, err := os.ReadFile(in.CaseResult)
	if err != nil {
		return a, err
	}
	var cr struct {
		CaseID string `json:"case_id"`
	}
	if err := json.Unmarshal(crRaw, &cr); err != nil || cr.CaseID == "" {
		return a, fmt.Errorf("%s has no case_id", in.CaseResult)
	}
	a.CaseID = cr.CaseID
	s := sha256.Sum256(crRaw)
	a.CaseResultSHA256 = hex.EncodeToString(s[:])
	if in.Disclosure != "" {
		if a.DisclosureSHA256, err = fileSHA(in.Disclosure); err != nil {
			return a, err
		}
	}
	sums, _ := filepath.Glob(filepath.Join(in.CaseRoot, "episodes", "P*", "SHA256SUMS"))
	sort.Strings(sums)
	for _, sum := range sums {
		slotDir := filepath.Dir(sum)
		archives, _ := filepath.Glob(filepath.Join(slotDir, "run", "archive", "episodes", "*", "archive.tar.zst"))
		if len(archives) != 1 {
			return a, fmt.Errorf("%s: expected exactly one CP6 archive, found %d", slotDir, len(archives))
		}
		b := SlotBinding{Slot: filepath.Base(slotDir)}
		if b.StageSHA256SumsSHA256, err = fileSHA(sum); err != nil {
			return a, err
		}
		if b.ArchiveSHA256, err = fileSHA(archives[0]); err != nil {
			return a, err
		}
		a.Slots = append(a.Slots, b)
	}
	if in.ConsumedSources == "" {
		return a, fmt.Errorf("the consumed-source manifest (odys-export --plan-sources) is required")
	}
	raw, err := os.ReadFile(in.ConsumedSources)
	if err != nil {
		return a, err
	}
	var c Consumed
	if err := strict(raw, &c); err != nil || c.Schema != ConsumedSchema {
		return a, fmt.Errorf("%s is not a %s manifest", in.ConsumedSources, ConsumedSchema)
	}
	if c.CaseID != a.CaseID {
		return a, fmt.Errorf("the consumed-source manifest is for case %q, not %q", c.CaseID, a.CaseID)
	}
	a.ConsumedSources = c.Sources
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
