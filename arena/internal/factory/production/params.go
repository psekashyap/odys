package production

import (
	"fmt"
	"sort"
	"time"
)

// SealedParametersSchema identifies the Gate-A sealed fault parameter file
// (decision D2). It is written once, after Gate A, from the predeclared
// ladders and the Gate-A receipts; production and canary only ever read it.
const SealedParametersSchema = "arena.factory.production-sealed-fault-parameters.v1"

// SealedFamily is one family's sealed Gate-A parameter.
type SealedFamily struct {
	Family     string           `json:"fault_family"`
	ActuatorID string           `json:"actuator_id"`
	Params     map[string]int64 `json:"params"`
	// LadderIndex is the 0-based rung of the predeclared ladder: the least
	// severe rung whose Gate-A receipt met the predeclared effect criterion.
	LadderIndex int `json:"ladder_index"`
	// ReceiptSHA256 is the passing rung's Gate-A qualification receipt;
	// CalibrationSHA256 is the full ladder calibration record.
	ReceiptSHA256     string `json:"receipt_sha256"`
	CalibrationSHA256 string `json:"calibration_sha256"`
}

// SealedParameters is the sealed Gate-A parameter set.
type SealedParameters struct {
	Schema          string `json:"schema"`
	CampaignID      string `json:"campaign_id"`
	AuthoritySHA256 string `json:"production_authority_sha256"`
	// ArenaGateSHA256 / GeneratorSHA are the build Gate A ran with: its
	// receipts are bound to that executable.
	ArenaGateSHA256 string         `json:"arena_gate_sha256"`
	GeneratorSHA    string         `json:"generator_sha"`
	KubeContext     string         `json:"kube_context"`
	ClusterUID      string         `json:"cluster_uid"`
	Families        []SealedFamily `json:"families"`
	SealedBy        string         `json:"sealed_by"`
	SealedAt        time.Time      `json:"sealed_at"`
}

// SealedParametersFile is a decoded sealed parameter file with its bytes'
// SHA-256 (what a schedule and an authorization pin).
type SealedParametersFile struct {
	Params SealedParameters
	SHA256 string
}

// DecodeSealedParameters strictly decodes and validates a sealed parameter
// file against the authority.
func DecodeSealedParameters(raw []byte, s Sealed) (SealedParametersFile, error) {
	var p SealedParameters
	if err := strictDecode(raw, &p); err != nil {
		return SealedParametersFile{}, fmt.Errorf("%w: sealed parameters: %v", ErrInvalidSelection, err)
	}
	if err := p.Validate(s); err != nil {
		return SealedParametersFile{}, err
	}

	return SealedParametersFile{Params: p, SHA256: sha256Hex(raw)}, nil
}

// Validate checks the sealed parameters against the predeclared ladders:
// every sealed value is exactly a ladder rung; nothing is tuned.
func (p SealedParameters) Validate(s Sealed) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: sealed parameters: %s", ErrInvalidSelection, fmt.Sprintf(format, args...))
	}
	if p.Schema != SealedParametersSchema || p.CampaignID != CampaignID || p.AuthoritySHA256 != s.SHA256 {
		return bad("schema %q / campaign %q / authority %q (sealed authority %s)", p.Schema, p.CampaignID, p.AuthoritySHA256, s.SHA256)
	}
	if !sha256Pattern.MatchString(p.ArenaGateSHA256) || !gitSHAPattern.MatchString(p.GeneratorSHA) || p.KubeContext == "" || p.ClusterUID == "" {
		return bad("build/environment binding incomplete")
	}
	if p.SealedBy == "" || p.SealedAt.IsZero() {
		return bad("sealed_by / sealed_at")
	}
	if !sort.SliceIsSorted(p.Families, func(i, j int) bool { return p.Families[i].Family < p.Families[j].Family }) {
		return bad("families must be sorted by family")
	}
	seen := map[string]bool{}
	for _, f := range p.Families {
		fam, ok := s.Authority.Family(f.Family)
		if !ok || seen[f.Family] || f.ActuatorID != fam.ActuatorID {
			return bad("family %q / actuator %q is not an admitted wave-1 family", f.Family, f.ActuatorID)
		}
		seen[f.Family] = true
		if f.LadderIndex < 0 || f.LadderIndex >= len(fam.Ladder) || !sameParams(f.Params, fam.Ladder[f.LadderIndex]) {
			return bad("family %s params %v are not ladder rung %d", f.Family, f.Params, f.LadderIndex)
		}
		if !sha256Pattern.MatchString(f.ReceiptSHA256) || !sha256Pattern.MatchString(f.CalibrationSHA256) {
			return bad("family %s receipt / calibration digests", f.Family)
		}
	}

	return nil
}

// For returns the sealed parameter of family, if Gate A sealed one.
func (p *SealedParametersFile) For(family string) (SealedFamily, bool) {
	if p == nil {
		return SealedFamily{}, false
	}
	for _, f := range p.Params.Families {
		if f.Family == family {
			return f, true
		}
	}

	return SealedFamily{}, false
}

func sameParams(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}

	return true
}

func cloneParams(m map[string]int64) map[string]int64 {
	if m == nil {
		return nil
	}
	out := make(map[string]int64, len(m))
	for k, v := range m {
		out[k] = v
	}

	return out
}
