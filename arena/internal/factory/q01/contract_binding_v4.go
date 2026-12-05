package q01

// The v4 contract binding of quiescence-eval -contract, exported for reuse (D: q01c
// binds its compound contract the same way instead of forking it). Moved
// verbatim from arena/cmd/quiescence-eval/main.go; behaviour unchanged. Entry
// points: ReadContractV4, (*ContractBinding).Check, ContractScientificSHA256.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// ContractSchemaV2 is the frozen experiment contract's schema (I4,
// ops/factory/v2/iface/contract.py SCHEMA).
const ContractSchemaV2 = "odys.factory.v2.experiment-contract.v2"

// scientificDrop are the keys contract.scientific_view leaves out (besides
// lifecycle.admission): contract.POST_FREEZE_KEYS.
var scientificDrop = []string{"status", "effective", "executor", "injection_at", "content_sha256", "scientific_sha256"}

// contractCheck is the part of an I4 acceptance check a v4 criterion must
// state identically.
type contractCheck struct {
	ID        string `json:"id"`
	Metric    string `json:"metric"`
	H0        string `json:"h0"`
	H1        string `json:"h1"`
	Direction string `json:"direction"`
	Criterion struct {
		Op    string  `json:"op"`
		Value float64 `json:"value"`
	} `json:"criterion"`
	Alpha struct {
		HolmFamily  string  `json:"holm_family"`
		FamilyAlpha float64 `json:"family_alpha"`
		M           int     `json:"m"`
		DesignAlpha float64 `json:"design_alpha"`
		RankRule    string  `json:"rank_rule"`
	} `json:"alpha_allocated"`
	NRequired struct {
		Value int64  `json:"value"`
		Unit  string `json:"unit"`
	} `json:"n_required"`
	NEffectiveRule struct {
		Inflation float64 `json:"inflation"`
	} `json:"n_effective_rule"`
	Role         string `json:"role"`
	ToleranceRef string `json:"tolerance_ref"`
	Guard        bool   `json:"guard"`
	OnFail       string `json:"on_fail"`
	// DispositionRules is read as raw keys: encoding/json matches field
	// names case-insensitively, and the prose key "INCONCLUSIVE" must not be
	// taken for the structured "inconclusive" (I4 1.7).
	DispositionRules    map[string]json.RawMessage `json:"disposition_rules"`
	HistogramResolution struct {
		Applies bool      `json:"applies"`
		BoundsS []float64 `json:"bounds_s"`
	} `json:"histogram_resolution"`
}

// sameRule compares rank rules by class (Bonferroni / Holm).
func sameRule(a, b string) bool {
	ra, oka := RankRuleOf(a)
	rb, okb := RankRuleOf(b)

	return oka && okb && ra == rb
}

func contractInflation(v float64) float64 {
	if v == 0 {
		return 1
	}

	return v
}

// ContractBinding is what a frozen contract pins about its tolerances.
type ContractBinding struct {
	path, sha256, schema, derivationSHA256, policySHA256, freezeAt string
	scientificSHA256                                               string
	checks                                                         map[string]contractCheck
}

// TolerancesPath is the tolerances record path the contract pins.
func (b *ContractBinding) TolerancesPath() string { return b.path }

// TolerancesSHA256 is the tolerances record sha256 the contract pins.
func (b *ContractBinding) TolerancesSHA256() string { return b.sha256 }

// ScientificSHA256 is the contract's verified scientific_sha256 (its identity).
func (b *ContractBinding) ScientificSHA256() string { return b.scientificSHA256 }

// Schema is the tolerances schema the contract pins.
func (b *ContractBinding) Schema() string { return b.schema }

// CheckIDs are the ids of the contract's acceptance checks, sorted.
func (b *ContractBinding) CheckIDs() []string {
	ids := make([]string, 0, len(b.checks))
	for id := range b.checks {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	return ids
}

// ReadContractV4 reads the contract at path and returns its acceptance
// binding. It verifies the contract's stamp (content_sha256) and its
// scientific_sha256 (the contract identity every interface pins as
// contract_sha256) over the canonical bytes, and, when pin is non-empty,
// that the scientific_sha256 is pin.
func ReadContractV4(path, pin string) (*ContractBinding, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c struct {
		Schema           string          `json:"schema"`
		Status           string          `json:"status"`
		FreezeAt         string          `json:"freeze_at"`
		ScientificSHA256 string          `json:"scientific_sha256"`
		Lifecycle        json.RawMessage `json:"lifecycle"`
		Acceptance       *struct {
			Tolerances *struct {
				Path             string `json:"path"`
				SHA256           string `json:"sha256"`
				Schema           string `json:"schema"`
				DerivationSHA256 string `json:"derivation_sha256"`
				PolicySHA256     string `json:"policy_sha256"`
			} `json:"tolerances"`
			Checks []contractCheck `json:"checks"`
		} `json:"acceptance"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if c.Schema != ContractSchemaV2 {
		return nil, fmt.Errorf("%s: schema %q, want %s", path, c.Schema, ContractSchemaV2)
	}
	if c.Status != "FROZEN" && c.Status != "ADMITTED" {
		return nil, fmt.Errorf("%s: status %q: only a FROZEN or ADMITTED contract governs an evaluation", path, c.Status)
	}
	if err := VerifyStamp(raw, "content_sha256"); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	sci, err := ContractScientificSHA256(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if sci != c.ScientificSHA256 {
		return nil, fmt.Errorf("%s: scientific_sha256 %s is not the sha256 %s of the scientific view", path, c.ScientificSHA256, sci)
	}
	if pin != "" && sci != pin {
		return nil, fmt.Errorf("%s: scientific_sha256 %s, pinned %s", path, sci, pin)
	}
	if c.Acceptance == nil || c.Acceptance.Tolerances == nil {
		return nil, fmt.Errorf("%s: no acceptance.tolerances", path)
	}
	t := c.Acceptance.Tolerances
	for name, v := range map[string]string{"sha256": t.SHA256, "derivation_sha256": t.DerivationSHA256, "policy_sha256": t.PolicySHA256} {
		if len(v) != 64 {
			return nil, fmt.Errorf("%s: acceptance.tolerances.%s %q is not a sha256", path, name, v)
		}
	}
	p := t.Path
	if p != "" && filepath.IsAbs(p) {
		return nil, fmt.Errorf("%s: acceptance.tolerances.path %q must be relative (I4 1.3)", path, p)
	}
	if p != "" {
		p = filepath.Join(filepath.Dir(path), p)
	}
	if err := i4Rules(raw, c.FreezeAt); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := adoptionRule(raw, c.Status, c.FreezeAt); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	b := &ContractBinding{path: p, sha256: t.SHA256, schema: t.Schema, derivationSHA256: t.DerivationSHA256, policySHA256: t.PolicySHA256,
		freezeAt: c.FreezeAt, scientificSHA256: sci, checks: map[string]contractCheck{}}
	for _, ck := range c.Acceptance.Checks {
		b.checks[ck.ID] = ck
	}

	return b, nil
}

// i4Rules are the I4 rules -contract checks beyond adoptionRule (review
// MINOR-1): lifecycle.freeze.at is freeze_at; acceptance.family_wise is
// present; every check states a rank_rule; each holm_family has exactly m
// checks, all stating that m.
func i4Rules(raw []byte, freezeAt string) error {
	var c struct {
		Lifecycle struct {
			Freeze *struct {
				At string `json:"at"`
			} `json:"freeze"`
		} `json:"lifecycle"`
		Acceptance struct {
			FamilyWise *struct {
				Method string `json:"method"`
			} `json:"family_wise"`
			Checks []struct {
				ID    string `json:"id"`
				Alpha struct {
					HolmFamily string `json:"holm_family"`
					M          int    `json:"m"`
					RankRule   string `json:"rank_rule"`
				} `json:"alpha_allocated"`
			} `json:"checks"`
		} `json:"acceptance"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return err
	}
	fz := c.Lifecycle.Freeze
	if fz == nil {
		return fmt.Errorf("lifecycle.freeze is missing")
	}
	a, err1 := time.Parse(time.RFC3339Nano, fz.At)
	b, err2 := time.Parse(time.RFC3339Nano, freezeAt)
	if err1 != nil || err2 != nil || !a.Equal(b) {
		return fmt.Errorf("lifecycle.freeze.at %q is not freeze_at %q", fz.At, freezeAt)
	}
	if c.Acceptance.FamilyWise == nil {
		return fmt.Errorf("acceptance.family_wise is missing")
	}
	if len(c.Acceptance.Checks) == 0 {
		return fmt.Errorf("acceptance.checks is empty")
	}
	size, ms := map[string]int{}, map[string]int{}
	for _, ck := range c.Acceptance.Checks {
		if ck.Alpha.RankRule == "" {
			return fmt.Errorf("check %s states no rank_rule", ck.ID)
		}
		size[ck.Alpha.HolmFamily]++
		if m, seen := ms[ck.Alpha.HolmFamily]; seen && m != ck.Alpha.M {
			return fmt.Errorf("holm_family %s states different m", ck.Alpha.HolmFamily)
		}
		ms[ck.Alpha.HolmFamily] = ck.Alpha.M
	}
	for f, n := range size {
		if ms[f] != n {
			return fmt.Errorf("holm_family %s has %d checks, m = %d", f, n, ms[f])
		}
	}

	return nil
}

// adoptionRule is I4 rev 1.3's policy-adoption and measurement-seal rule
// (review REVIEW-STATISTICAL-GEN-A r6r1 item 4):
//   - measurement_seal.sealed_at is strictly before freeze_at (any status)
//     and not after lifecycle.derivation.at;
//   - FROZEN / ADMITTED need policy_adoption and measurement_seal, the
//     policy ADOPTED with its adoption_record and decided_at, decided_at
//     strictly before freeze_at;
//   - policy_adoption.policy_sha256 is acceptance.tolerances.policy_sha256;
//   - acceptance.family_wise.method is holm or bonferroni; a bonferroni
//     family holds only bonferroni checks, and under holm each holm_family
//     states a single rank rule.
func adoptionRule(raw []byte, status, freezeAt string) error {
	var c struct {
		PolicyAdoption *struct {
			PolicySHA256 string `json:"policy_sha256"`
			Status       string `json:"status"`
			Proposal     *struct {
				ID     string `json:"id"`
				SHA256 string `json:"sha256"`
			} `json:"proposal"`
			AdoptionRecord *struct {
				Schema string `json:"schema"`
				SHA256 string `json:"sha256"`
			} `json:"adoption_record"`
			DecidedAt string `json:"decided_at"`
		} `json:"policy_adoption"`
		MeasurementSeal *struct {
			SealedAt        string `json:"sealed_at"`
			StageSumsSHA256 string `json:"stage_sums_sha256"`
		} `json:"measurement_seal"`
		Lifecycle struct {
			Derivation *struct {
				At string `json:"at"`
			} `json:"derivation"`
		} `json:"lifecycle"`
		Acceptance struct {
			Tolerances struct {
				PolicySHA256 string `json:"policy_sha256"`
			} `json:"tolerances"`
			FamilyWise *struct {
				Method string `json:"method"`
			} `json:"family_wise"`
			Checks []struct {
				ID    string `json:"id"`
				Alpha struct {
					RankRule   string `json:"rank_rule"`
					HolmFamily string `json:"holm_family"`
				} `json:"alpha_allocated"`
			} `json:"checks"`
		} `json:"acceptance"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return err
	}
	ts := func(name, v string) (time.Time, error) {
		t, err := time.Parse(time.RFC3339Nano, v)
		if err != nil {
			return t, fmt.Errorf("%s %q is not an RFC 3339 instant", name, v)
		}

		return t, nil
	}
	freeze, err := ts("freeze_at", freezeAt)
	if err != nil {
		return err
	}
	frozen := status == "FROZEN" || status == "ADMITTED"
	if ms := c.MeasurementSeal; ms != nil {
		if len(ms.StageSumsSHA256) != 64 {
			return fmt.Errorf("measurement_seal.stage_sums_sha256 is not a sha256")
		}
		sa, err := ts("measurement_seal.sealed_at", ms.SealedAt)
		if err != nil {
			return err
		}
		if !sa.Before(freeze) {
			return fmt.Errorf("measurement_seal.sealed_at %s must be strictly before freeze_at %s", ms.SealedAt, freezeAt)
		}
		if d := c.Lifecycle.Derivation; d != nil {
			da, err := ts("lifecycle.derivation.at", d.At)
			if err != nil {
				return err
			}
			if sa.After(da) {
				return fmt.Errorf("measurement_seal.sealed_at %s is after lifecycle.derivation.at %s", ms.SealedAt, d.At)
			}
		}
	} else if frozen {
		return fmt.Errorf("status %s requires measurement_seal", status)
	}
	pa := c.PolicyAdoption
	switch {
	case pa == nil && frozen:
		return fmt.Errorf("status %s requires policy_adoption", status)
	case pa != nil:
		if pa.Status != "PROPOSED" && pa.Status != "ADOPTED" {
			return fmt.Errorf("policy_adoption.status %q", pa.Status)
		}
		if pa.Proposal == nil || pa.Proposal.ID == "" || len(pa.Proposal.SHA256) != 64 {
			return fmt.Errorf("policy_adoption.proposal {id, sha256} is required")
		}
		if pa.PolicySHA256 != c.Acceptance.Tolerances.PolicySHA256 {
			return fmt.Errorf("policy_adoption.policy_sha256 %s is not acceptance.tolerances.policy_sha256 %s", pa.PolicySHA256, c.Acceptance.Tolerances.PolicySHA256)
		}
		if frozen {
			if pa.Status != "ADOPTED" || pa.AdoptionRecord == nil || len(pa.AdoptionRecord.SHA256) != 64 || pa.DecidedAt == "" {
				return fmt.Errorf("status %s requires an ADOPTED policy with its adoption_record and decided_at", status)
			}
			dec, err := ts("policy_adoption.decided_at", pa.DecidedAt)
			if err != nil {
				return err
			}
			if !dec.Before(freeze) {
				return fmt.Errorf("policy_adoption.decided_at %s must be strictly before freeze_at %s", pa.DecidedAt, freezeAt)
			}
		}
	}
	if fw := c.Acceptance.FamilyWise; fw != nil {
		switch fw.Method {
		case "holm":
			rule := map[string]string{}
			for _, ck := range c.Acceptance.Checks {
				r, ok := RankRuleOf(ck.Alpha.RankRule)
				if !ok {
					return fmt.Errorf("check %s rank_rule %q", ck.ID, ck.Alpha.RankRule)
				}
				if prev, seen := rule[ck.Alpha.HolmFamily]; seen && prev != r {
					return fmt.Errorf("family_wise holm: holm_family %s states more than one rank rule", ck.Alpha.HolmFamily)
				}
				rule[ck.Alpha.HolmFamily] = r
			}
		case "bonferroni":
			for _, ck := range c.Acceptance.Checks {
				if r, ok := RankRuleOf(ck.Alpha.RankRule); !ok || r != RankRuleBonferroni {
					return fmt.Errorf("family_wise bonferroni: check %s states rank_rule %q", ck.ID, ck.Alpha.RankRule)
				}
			}
		default:
			return fmt.Errorf("acceptance.family_wise.method %q, want holm or bonferroni", fw.Method)
		}
	}

	return nil
}

// scientificSHA256 is contract.scientific_sha256: the canonical sha256 of
// the record without the post-freeze keys, lifecycle.admission and
// acceptance.tolerances.path.
func ContractScientificSHA256(raw []byte) (string, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return "", err
	}
	for _, k := range scientificDrop {
		delete(top, k)
	}
	if lc, ok := top["lifecycle"]; ok {
		var l map[string]json.RawMessage
		if err := json.Unmarshal(lc, &l); err == nil {
			delete(l, "admission")
			if top["lifecycle"], err = json.Marshal(l); err != nil {
				return "", err
			}
		}
	}
	// I4 rev 1.3 (M-10): acceptance.tolerances.path is not science (the
	// tolerances are bound by sha only).
	if ac, ok := top["acceptance"]; ok {
		var a map[string]json.RawMessage
		if err := json.Unmarshal(ac, &a); err == nil {
			if tl, ok := a["tolerances"]; ok {
				var tol map[string]json.RawMessage
				if err := json.Unmarshal(tl, &tol); err == nil {
					delete(tol, "path")
					if a["tolerances"], err = json.Marshal(tol); err != nil {
						return "", err
					}
					if top["acceptance"], err = json.Marshal(a); err != nil {
						return "", err
					}
				}
			}
		}
	}
	view, err := json.Marshal(top)
	if err != nil {
		return "", err
	}

	return CanonicalSHA256(view)
}

// check refuses a record the contract cannot govern: anything but v4, a v4
// record of another schema, derivation, policy or freeze, or a criterion
// whose statistical statement is not the contract check of the same id.
func (b *ContractBinding) Check(t Tolerances) error {
	if t.Contract != ContractV4 {
		return fmt.Errorf("the contract's tolerances record is %s; only a %s record can govern a V2 experiment (a V1 record is never the governing input)", t.Contract, ContractV4)
	}
	if b.schema != t.Schema {
		return fmt.Errorf("acceptance.tolerances.schema %q, the record is %q", b.schema, t.Schema)
	}
	d := t.Derivation
	if d == nil || d.DerivationSHA256 != b.derivationSHA256 || d.PolicySHA256 != b.policySHA256 {
		return fmt.Errorf("the record's derivation block does not carry the contract's derivation_sha256 %s and policy_sha256 %s", b.derivationSHA256, b.policySHA256)
	}
	fa, err1 := time.Parse(time.RFC3339Nano, d.FrozenAt)
	fc, err2 := time.Parse(time.RFC3339Nano, b.freezeAt)
	if err1 != nil || err2 != nil || !fa.Equal(fc) {
		return fmt.Errorf("the record's derivation.frozen_at %q is not the contract's freeze_at %q", d.FrozenAt, b.freezeAt)
	}
	ids := make([]string, 0, len(t.Families))
	for id := range t.Families {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	inRecord := map[string]bool{}
	for _, id := range ids {
		f := t.Families[id]
		for gi, c := range append(append([]Criterion{}, f.Effect...), f.Recovery...) {
			role := "effect"
			if gi >= len(f.Effect) {
				role = "recovery"
			}
			k := c.Check
			ck, ok := b.checks[k.ID]
			if !ok {
				return fmt.Errorf("families.%s check %s is not a check of the contract (acceptance.checks)", id, k.ID)
			}
			inRecord[k.ID] = true
			if err := b.bindCheck(t, k, ck); err != nil {
				return err
			}
			if ck.Role != "" && ck.Role != role {
				return fmt.Errorf("families.%s check %s is a record %s criterion, the contract check's role is %s", id, k.ID, role, ck.Role)
			}
			var hr HistogramResolution
			if k.HistogramResolution != nil {
				hr = *k.HistogramResolution
			}
			if ck.HistogramResolution.Applies != hr.Applies || (hr.Applies && !sameFloats(ck.HistogramResolution.BoundsS, hr.BoundsS)) {
				return fmt.Errorf("families.%s check %s: histogram_resolution differs from the contract check's", id, k.ID)
			}
			same := ck.Metric == c.Metric && ck.H0 == k.H0 && ck.H1 == k.H1 && ck.Direction == k.Direction &&
				ck.Criterion.Op == c.Op && ck.Criterion.Value == c.Value &&
				ck.Alpha.HolmFamily == k.Alpha.HolmFamily && ck.Alpha.FamilyAlpha == k.Alpha.FamilyAlpha && ck.Alpha.M == k.Alpha.M &&
				ck.Alpha.DesignAlpha == k.Alpha.DesignAlpha && ck.NRequired.Value == k.NRequired.Value && ck.NRequired.Unit == k.NRequired.Unit &&
				contractInflation(ck.NEffectiveRule.Inflation) == contractInflation(k.NEffectiveInflation) && sameRule(ck.Alpha.RankRule, k.Alpha.RankRule)
			if !same {
				return fmt.Errorf("families.%s check %s states other metric, H0/H1, direction, criterion, alpha_allocated or n_required than the contract check", id, k.ID)
			}
		}
	}
	// The other way (review MINOR-2): every effect / recovery check of the
	// contract is a criterion of the record. Baseline and stationarity
	// checks are the record's stationarity sections (and guard checks), not
	// family criteria. mde_ref and member are derivation inputs, not
	// evaluation inputs, and are not bound here.
	// I4 1.7 guards: every contract guard is a record guard check and every
	// record guard check is a contract guard (role baseline only, D-STAT-2).
	for _, c := range t.GuardChecks {
		k := c.Check
		ck, ok := b.checks[k.ID]
		// I4 1.7 amended (D-STAT-2): a guard is a pre-injection baseline check.
		if !ok || !ck.Guard || ck.Role != "baseline" {
			return fmt.Errorf("guard_checks %s is not a contract guard check (role baseline, guard true)", k.ID)
		}
		if ck.Metric != c.Metric || ck.H0 != k.H0 || ck.H1 != k.H1 || ck.Criterion.Op != c.Op || ck.Criterion.Value != c.Value ||
			ck.Alpha.HolmFamily != k.Alpha.HolmFamily || ck.Alpha.DesignAlpha != k.Alpha.DesignAlpha || ck.Alpha.M != k.Alpha.M ||
			ck.NRequired.Value != k.NRequired.Value || ck.NRequired.Unit != k.NRequired.Unit || ck.ToleranceRef != k.ToleranceRef {
			return fmt.Errorf("guard_checks %s states other metric, H0/H1, criterion, alpha_allocated, n_required or tolerance_ref than the contract check", k.ID)
		}
		if err := b.bindCheck(t, k, ck); err != nil {
			return err
		}
		inRecord[k.ID] = true
	}
	// Non-guard baseline / stationarity checks <-> record stationarity_checks
	// (review delta-2 MINOR), both ways.
	for _, c := range t.StationarityChecks {
		k := c.Check
		ck, ok := b.checks[k.ID]
		if !ok || ck.Guard || ck.Role != k.Role || (ck.Role != "baseline" && ck.Role != "stationarity") {
			return fmt.Errorf("stationarity_checks %s is not a contract non-guard %s check", k.ID, k.Role)
		}
		if ck.Metric != c.Metric || ck.H0 != k.H0 || ck.H1 != k.H1 || ck.Direction != k.Direction || ck.Criterion.Op != c.Op || ck.Criterion.Value != c.Value ||
			ck.Alpha.HolmFamily != k.Alpha.HolmFamily || ck.Alpha.FamilyAlpha != k.Alpha.FamilyAlpha || ck.Alpha.DesignAlpha != k.Alpha.DesignAlpha ||
			ck.Alpha.M != k.Alpha.M || !sameRule(ck.Alpha.RankRule, k.Alpha.RankRule) || ck.NRequired.Value != k.NRequired.Value ||
			ck.NRequired.Unit != k.NRequired.Unit || contractInflation(ck.NEffectiveRule.Inflation) != contractInflation(k.NEffectiveInflation) {
			return fmt.Errorf("stationarity_checks %s states other fields than the contract check", k.ID)
		}
		if err := b.bindCheck(t, k, ck); err != nil {
			return err
		}
		inRecord[k.ID] = true
	}
	for id, ck := range b.checks {
		if (ck.Role == "baseline" || ck.Role == "stationarity") && !ck.Guard && !inRecord[id] {
			return fmt.Errorf("contract %s check %s is not a stationarity check of the record", ck.Role, id)
		}
		if (ck.Role == "effect" || ck.Role == "recovery") && !inRecord[id] {
			return fmt.Errorf("contract check %s (role %s) is not a criterion of the record", id, ck.Role)
		}
		if ck.Guard && !inRecord[id] {
			return fmt.Errorf("contract guard check %s is not a guard check of the record", id)
		}
	}

	return nil
}

// bindCheck binds a record check's guard, on_fail (absent defaults applied)
// and the contract check's structured disposition_rules.inconclusive (I4
// 1.7) to what this evaluator implements.
func (b *ContractBinding) bindCheck(t Tolerances, k *CheckSpec, ck contractCheck) error {
	of := func(v string) string {
		if v == "" {
			return OnFailReject
		}

		return v
	}
	if !ck.Guard && of(ck.OnFail) == OnFailInconclusive {
		return fmt.Errorf("check %s: on_fail INCONCLUSIVE is allowed only on a guard check (I4 1.8)", k.ID)
	}
	if ck.Guard != k.Guard || of(ck.OnFail) != of(k.OnFail) {
		return fmt.Errorf("check %s: guard / on_fail (%v / %s) differ from the contract check's (%v / %s)", k.ID, k.Guard, of(k.OnFail), ck.Guard, of(ck.OnFail))
	}
	var in *struct {
		NBelow     string   `json:"n_below"`
		MaxGapS    *float64 `json:"max_gap_s"`
		Resolution string   `json:"resolution"`
	}
	if raw, ok := ck.DispositionRules["inconclusive"]; ok {
		if err := json.Unmarshal(raw, &in); err != nil {
			return fmt.Errorf("check %s: disposition_rules.inconclusive: %w", k.ID, err)
		}
	}
	if in != nil {
		if in.NBelow != "" && in.NBelow != "n_required_x_inflation" {
			return fmt.Errorf("check %s: disposition_rules.inconclusive.n_below %q is not implemented", k.ID, in.NBelow)
		}
		if in.MaxGapS != nil && *in.MaxGapS != t.Telemetry.MaxGapSeconds {
			return fmt.Errorf("check %s: disposition_rules.inconclusive.max_gap_s %v is not the record's telemetry.max_gap_seconds %v (a per-check gap is not supported)",
				k.ID, *in.MaxGapS, t.Telemetry.MaxGapSeconds)
		}
		if in.Resolution != "" && (in.Resolution != "bucket_width" || k.HistogramResolution == nil || !k.HistogramResolution.Applies) {
			return fmt.Errorf("check %s: disposition_rules.inconclusive.resolution %q needs the check's histogram_resolution to apply", k.ID, in.Resolution)
		}
	}

	return nil
}

func sameFloats(a, b []float64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}

	return true
}
