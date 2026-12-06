package externaldq

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"sort"
	"strings"
)

// MaxOutputBytes bounds every file this package reads.
const MaxOutputBytes = 16 << 20

// External verdict values written by c4_training_eligibility*.py.
const (
	ExternalEligible      = "ELIGIBLE"
	ExternalIneligible    = "INELIGIBLE"
	ExternalNotApplicable = "NOT_APPLICABLE"
)

// Internal (arena-gate dataset manifest) dispositions.
const (
	InternalTrainable    = "TRAINABLE"
	InternalNotTrainable = "NOT_TRAINABLE"
)

// Expectation is what the slot itself knows about the episode the external
// tools judged. Every field is required: an expectation the caller cannot
// state is a refusal (X01), never a wildcard.
type Expectation struct {
	EpisodeID         string `json:"episode_id"`
	WorldBundleSHA256 string `json:"world_bundle_sha256"`
	SourceRevision    string `json:"source_revision"`
	GateSHA256        string `json:"gate_sha256"`
	ImageDigest       string `json:"image_digest"`
	ClusterUID        string `json:"cluster_uid"`
	// StageSealSHA256 is the sha256 of the stage's SHA256SUMS, the pin the
	// controller wrote into the seal file it handed the tools.
	StageSealSHA256 string `json:"stage_seal_sha256"`
	// Scenario is the slot's contract scenario (the plan's arena-gate
	// scenario). A scenario-bound authority (v4, LW-2) requires it for the
	// arm kinds and binds the verdict to it.
	Scenario string `json:"scenario,omitempty"`
}

func (e Expectation) missing() []string {
	var out []string
	for name, v := range map[string]string{
		"episode_id": e.EpisodeID, "world_bundle_sha256": e.WorldBundleSHA256, "source_revision": e.SourceRevision,
		"gate_sha256": e.GateSHA256, "image_digest": e.ImageDigest, "cluster_uid": e.ClusterUID, "stage_seal_sha256": e.StageSealSHA256,
	} {
		if strings.TrimSpace(v) == "" {
			out = append(out, name)
		}
	}
	sort.Strings(out)

	return out
}

// Input is everything Evaluate reads. Paths are read; nothing else is.
type Input struct {
	Authority Authority
	// ToolPaths are the tool files that actually ran. DQ and eligibility
	// are required; the corpus builder is verified when given.
	ToolPaths map[Tool]string
	// DQOutputPath is the validator report (--out of the DQ tool, run with
	// the same argv the eligibility tool used: its bytes are deterministic
	// and must equal the eligibility record's validator.output_sha256).
	DQOutputPath string
	// EligibilityOutputPath is the eligibility tool's OUT.json.
	EligibilityOutputPath string
	Expect                Expectation
	// InternalDisposition is the arena-gate manifest disposition the
	// controller recorded (ADMISSION_RECORDED). It never decides.
	InternalDisposition string
	// ExpectActuators / ExpectCompound / ExpectPair (C14-COMPOUND, a
	// CompoundBound authority's compound episode only): the eligibility
	// record's expected_identity must carry exactly these (refuse-only).
	ExpectActuators []string
	ExpectCompound  string
	ExpectPair      []string
}

// Verdict is the typed external admission verdict for one slot.
type Verdict struct {
	// Eligible is true only for an external ELIGIBLE verdict that is
	// verified end to end under an AUTHORITATIVE pin set, with RuleID
	// either empty or X03 (external wins over the internal disposition).
	Eligible bool   `json:"eligible"`
	RuleID   string `json:"rule_id"`
	// ExternalVerdict is the eligibility record's verdict as written
	// (empty when the record is unreadable). It is reported even when the
	// verdict is refused, so offline comparisons (v1 vs v2) can read it.
	ExternalVerdict     string            `json:"external_verdict"`
	InternalDisposition string            `json:"internal_disposition"`
	Authority           string            `json:"authority"`
	AuthorityStatus     AuthorityStatus   `json:"authority_status"`
	DQSHA256            string            `json:"dq_sha256"`
	EligibilitySHA256   string            `json:"eligibility_sha256"`
	ToolSHA256s         map[string]string `json:"tool_sha256s"`
	// Reasons are this package's machine reasons, sorted.
	Reasons []string `json:"reasons"`
	// ExternalReasons are the eligibility record's own reasons, verbatim.
	ExternalReasons []string `json:"external_reasons"`
}

// Canonical is the verdict's deterministic encoding (sorted map keys).
func (v Verdict) Canonical() []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only strings, bools and maps of strings
	}

	return b
}

// SHA256 is the digest of Canonical, for the controller's ledger.
func (v Verdict) SHA256() string {
	s := sha256.Sum256(v.Canonical())

	return hex.EncodeToString(s[:])
}

// dqReport is the subset of the validator report Evaluate reads.
type dqReport struct {
	Schema               string                   `json:"schema"`
	ToolSHA256           *string                  `json:"tool_sha256"`
	Kind                 string                   `json:"kind"`
	SealOK               *bool                    `json:"seal_ok"`
	Identities           map[string]any           `json:"identities"`
	ArenaGateDisposition *string                  `json:"arena_gate_disposition"`
	EvidenceComplete     *bool                    `json:"evidence_complete"`
	TelemetryIntegrity   *string                  `json:"telemetry_integrity"`
	Trainability         *string                  `json:"trainability"`
	Halt                 []string                 `json:"halt"`
	ExitCode             *int                     `json:"exit_code"`
	Requirements         map[string]dqRequirement `json:"requirements"`
	ToolError            *string                  `json:"tool_error"`
}

type dqRequirement struct {
	Status   string   `json:"status"`
	Category string   `json:"category"`
	Reasons  []string `json:"reasons"`
}

// eligibilityRecord is the subset of the eligibility record Evaluate reads.
type eligibilityRecord struct {
	Schema              string            `json:"schema"`
	Authoritative       *bool             `json:"authoritative"`
	Kind                string            `json:"kind"`
	StageSealSHA256     *string           `json:"stage_seal_sha256"`
	TrainingEligibility string            `json:"training_eligibility"`
	Reasons             []string          `json:"reasons"`
	Halt                []string          `json:"halt"`
	Outcomes            map[string]any    `json:"outcomes"`
	Validator           *validatorBinding `json:"validator"`
	// ExpectedIdentity values are strings, except (v4c) actuator and pair,
	// which are lists; identity keys are read with idStr.
	ExpectedIdentity map[string]any `json:"expected_identity"`
	Identities       map[string]any `json:"identities"`
}

type validatorBinding struct {
	SHA256       string   `json:"sha256"`
	Exit         *int     `json:"exit"`
	OutputSHA256 string   `json:"output_sha256"`
	Argv         []string `json:"argv"`
}

type collector struct {
	reasons map[string]bool
	rules   map[string]bool
}

func (c *collector) add(rule, format string, args ...any) {
	c.reasons[fmt.Sprintf(format, args...)] = true
	c.rules[rule] = true
}

// rule is the highest-precedence rule fired: X02 (ABORT) > X01 > X03.
func (c *collector) rule() string {
	for _, r := range []string{RuleX02, RuleX01, RuleX03} {
		if c.rules[r] {
			return r
		}
	}

	return RuleNone
}

func readBounded(path string) ([]byte, error) {
	if path == "" {
		return nil, errors.New("no path")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxOutputBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > MaxOutputBytes {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, MaxOutputBytes)
	}

	return b, nil
}

func sumHex(b []byte) string {
	s := sha256.Sum256(b)

	return hex.EncodeToString(s[:])
}

// decodeOne decodes exactly one JSON object (no trailing data).
func decodeOne(b []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("trailing data after the JSON object")
	}

	return nil
}

func argAfter(argv []string, flag string) (string, bool) {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == flag {
			return argv[i+1], true
		}
	}

	return "", false
}

func str(m map[string]any, k string) (string, bool) {
	v, ok := m[k]
	if !ok {
		return "", false
	}
	s, ok := v.(string)

	return s, ok
}

// Evaluate is the pure verdict function: it reads only in's paths.
func Evaluate(in Input) Verdict {
	c := &collector{reasons: map[string]bool{}, rules: map[string]bool{}}
	v := Verdict{
		InternalDisposition: in.InternalDisposition, Authority: in.Authority.Name, AuthorityStatus: in.Authority.Status,
		ToolSHA256s: map[string]string{}, Reasons: []string{}, ExternalReasons: []string{},
	}
	finish := func() Verdict {
		for r := range c.reasons {
			v.Reasons = append(v.Reasons, r)
		}
		sort.Strings(v.Reasons)
		v.RuleID = c.rule()
		v.Eligible = v.ExternalVerdict == ExternalEligible && (v.RuleID == RuleNone || v.RuleID == RuleX03)

		return v
	}

	// 1. Authority and tool identity (X02).
	authOK := true
	if err := in.Authority.Validate(); err != nil {
		c.add(RuleX02, "AUTHORITY_INVALID: %v", err)
		authOK = false
	} else if in.Authority.Status != StatusAuthoritative {
		c.add(RuleX02, "AUTHORITY_NOT_ADOPTED: %s is %s (not resolved AUTHORITATIVE over its measured tool files)", in.Authority.Name, in.Authority.Status)
	}
	for _, t := range []Tool{ToolDQ, ToolEligibility, ToolCorpusBuild} {
		p, given := in.ToolPaths[t]
		if !given {
			if t == ToolCorpusBuild {
				continue
			}
			c.add(RuleX02, "TOOL_PATH_MISSING: %s", t)

			continue
		}
		b, err := readBounded(p)
		if err != nil {
			c.add(RuleX02, "TOOL_UNREADABLE: %s: %v", t, err)

			continue
		}
		got := sumHex(b)
		v.ToolSHA256s[string(t)] = got
		if authOK && got != in.Authority.Tools[t] {
			c.add(RuleX02, "TOOL_SHA256_MISMATCH: %s %s != measured %s", t, got, in.Authority.Tools[t])
		}
	}

	// 2. Expectations (a wildcard is never assumed).
	if in.Authority.ScenarioBound && strings.TrimSpace(in.Expect.Scenario) == "" {
		c.add(RuleX01, "EXPECTATION_MISSING: scenario (a scenario-bound authority judges the slot's contract scenario)")
	}
	if miss := in.Expect.missing(); len(miss) > 0 {
		c.add(RuleX01, "EXPECTATION_MISSING: %s", strings.Join(miss, ","))
	}

	// 3. The two outputs exist and parse (X01).
	dqBytes, dqErr := readBounded(in.DQOutputPath)
	elBytes, elErr := readBounded(in.EligibilityOutputPath)
	if dqErr != nil {
		c.add(RuleX01, "DQ_OUTPUT_MISSING: %v", dqErr)
	} else {
		v.DQSHA256 = sumHex(dqBytes)
	}
	if elErr != nil {
		c.add(RuleX01, "ELIGIBILITY_OUTPUT_MISSING: %v", elErr)
	} else {
		v.EligibilitySHA256 = sumHex(elBytes)
	}
	var dq dqReport
	var el eligibilityRecord
	dqOK, elOK := dqErr == nil, elErr == nil
	if dqOK {
		if err := decodeOne(dqBytes, &dq); err != nil {
			c.add(RuleX01, "DQ_OUTPUT_UNPARSEABLE: %v", err)
			dqOK = false
		}
	}
	if elOK {
		if err := decodeOne(elBytes, &el); err != nil {
			c.add(RuleX01, "ELIGIBILITY_OUTPUT_UNPARSEABLE: %v", err)
			elOK = false
		} else {
			v.ExternalVerdict = el.TrainingEligibility
			if el.Reasons != nil {
				v.ExternalReasons = append(v.ExternalReasons, el.Reasons...)
			}
		}
	}
	if !dqOK || !elOK {
		return finish()
	}

	// 4. Generation and validator identity inside the outputs (X02).
	if authOK {
		if dq.Schema != in.Authority.DQSchema {
			c.add(RuleX02, "DQ_SCHEMA: %q is not %q", dq.Schema, in.Authority.DQSchema)
		}
		if el.Schema != in.Authority.EligibilitySchema {
			c.add(RuleX02, "ELIGIBILITY_SCHEMA: %q is not %q", el.Schema, in.Authority.EligibilitySchema)
		}
		if dq.ToolSHA256 == nil || *dq.ToolSHA256 != in.Authority.Tools[ToolDQ] {
			c.add(RuleX02, "DQ_REPORT_TOOL_SHA256: %v is not the measured validator", deref(dq.ToolSHA256))
		}
		if el.Validator == nil || el.Validator.SHA256 != in.Authority.Tools[ToolDQ] {
			c.add(RuleX02, "ELIGIBILITY_VALIDATOR_SHA256: the record names another validator")
		}
	}
	if dq.ToolError != nil {
		c.add(RuleX01, "DQ_TOOL_ERROR: %s", *dq.ToolError)
	}

	// 5. Binding: the DQ report is the one the eligibility verdict read.
	if el.Validator == nil {
		c.add(RuleX01, "ELIGIBILITY_VALIDATOR_BINDING_MISSING")
	} else {
		if el.Validator.OutputSHA256 != v.DQSHA256 {
			c.add(RuleX01, "DQ_OUTPUT_NOT_BOUND: eligibility read %q, DQ output is %s", el.Validator.OutputSHA256, v.DQSHA256)
		}
		if el.Validator.Exit == nil || dq.ExitCode == nil || *el.Validator.Exit != *dq.ExitCode {
			c.add(RuleX01, "VERDICT_INCONSISTENT: validator exit %v vs report exit_code %v", derefInt(el.Validator.Exit), derefInt(dq.ExitCode))
		}
		if got, ok := argAfter(el.Validator.Argv, "--expect-cluster-uid"); !ok || got != in.Expect.ClusterUID {
			c.add(RuleX01, "IDENTITY_MISMATCH: validator ran with cluster %q, slot cluster %q", got, in.Expect.ClusterUID)
		}
		if _, ok := argAfter(el.Validator.Argv, "--seal-file"); !ok {
			c.add(RuleX01, "SEAL_PIN_NOT_GIVEN: validator ran without --seal-file")
		}
	}
	if el.Authoritative == nil || !*el.Authoritative {
		c.add(RuleX01, "ELIGIBILITY_NOT_AUTHORITATIVE")
	}
	if el.Kind != "episode" || (dq.Kind != "episode" && dq.Kind != "healthy" && dq.Kind != "fault") {
		c.add(RuleX01, "KIND: eligibility %q, report %q (a slot verdict needs an episode verdict)", el.Kind, dq.Kind)
	}
	if !reflect.DeepEqual(el.Identities, dq.Identities) {
		c.add(RuleX01, "VERDICT_INCONSISTENT: eligibility identities differ from the DQ report's")
	}

	// 6. Identity: the verdict is about this slot's episode (X01).
	checkIdentities(c, in.Expect, in.Authority.ScenarioBound, el, dq)
	if in.Authority.CompoundBound && in.ExpectCompound != "" {
		checkCompoundIdentity(c, in, el)
	}

	// 7. Re-derive the external rule; a record claiming more than its
	//    report supports is inconsistent (X01), never trusted.
	checkConsistency(c, el, dq)

	// 8. Internal vs external (X03; external wins).
	checkInternal(c, in.InternalDisposition, el, dq)

	return finish()
}

// idStr reads a string identity of expected_identity ("" and false for an
// absent, null or non-string value).
func idStr(m map[string]any, k string) (string, bool) {
	s, ok := m[k].(string)

	return s, ok
}

func idList(m map[string]any, k string) []string {
	l, ok := m[k].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(l))
	for _, v := range l {
		s, ok := v.(string)
		if !ok {
			return nil
		}
		out = append(out, s)
	}

	return out
}

// checkCompoundIdentity (C14-COMPOUND, refuse-only): the v4c verdict was
// computed for exactly this compound episode's actuators (in order), the
// compound DC-1 and the sealed pair.
func checkCompoundIdentity(c *collector, in Input, el eligibilityRecord) {
	if got := idList(el.ExpectedIdentity, "actuator"); !reflect.DeepEqual(got, in.ExpectActuators) {
		c.add(RuleX01, "IDENTITY_MISMATCH: eligibility expected_identity.actuator=%v, slot %v", got, in.ExpectActuators)
	}
	if got, _ := idStr(el.ExpectedIdentity, "compound"); got != in.ExpectCompound {
		c.add(RuleX01, "IDENTITY_MISMATCH: eligibility expected_identity.compound=%q, slot %q", got, in.ExpectCompound)
	}
	if got := idList(el.ExpectedIdentity, "pair"); !reflect.DeepEqual(got, in.ExpectPair) {
		c.add(RuleX01, "IDENTITY_MISMATCH: eligibility expected_identity.pair=%v, slot %v", got, in.ExpectPair)
	}
}

func checkIdentities(c *collector, x Expectation, scenarioBound bool, el eligibilityRecord, dq dqReport) {
	want := map[string]string{
		"episode_id": x.EpisodeID, "world_bundle_sha256": x.WorldBundleSHA256, "cluster_uid": x.ClusterUID,
		"gate_sha256": x.GateSHA256, "source_revision": x.SourceRevision, "runtime_image_digest": x.ImageDigest,
		"sha256sums_sha256": x.StageSealSHA256,
	}
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		got, ok := str(dq.Identities, k)
		if !ok || got != want[k] {
			c.add(RuleX01, "IDENTITY_MISMATCH: report %s=%q, slot %q", k, got, want[k])
		}
	}
	for k, w := range map[string]string{
		"episode_id": x.EpisodeID, "bundle": x.WorldBundleSHA256, "source": x.SourceRevision, "gate": x.GateSHA256, "image": x.ImageDigest,
	} {
		if got, ok := idStr(el.ExpectedIdentity, k); !ok || got != w {
			c.add(RuleX01, "IDENTITY_MISMATCH: eligibility expected_identity.%s=%q, slot %q", k, got, w)
		}
	}
	if scenarioBound {
		// LW-2 (v4 V4-2/E4-1): the verdict is about the slot's contract scenario.
		if got, ok := str(dq.Identities, "expected_scenario"); !ok || got != x.Scenario {
			c.add(RuleX01, "IDENTITY_MISMATCH: report expected_scenario=%q, slot %q", got, x.Scenario)
		}
		if got, _ := idStr(el.ExpectedIdentity, "scenario"); got != x.Scenario {
			c.add(RuleX01, "IDENTITY_MISMATCH: eligibility expected_identity.scenario=%q, slot %q", got, x.Scenario)
		}
		// Absent is never a pass: an ELIGIBLE record needs the evaluated
		// scenario binding.
		if r, ok := dq.Requirements["ID_SCENARIO"]; (!ok || r.Status != "PASS") && el.TrainingEligibility == ExternalEligible {
			c.add(RuleX01, "SCENARIO_NOT_VERIFIED: requirement ID_SCENARIO is %q", r.Status)
		}
	}
	if el.StageSealSHA256 == nil || *el.StageSealSHA256 != x.StageSealSHA256 {
		c.add(RuleX01, "IDENTITY_MISMATCH: eligibility stage_seal_sha256 %q, slot %q", deref(el.StageSealSHA256), x.StageSealSHA256)
	}
}

func checkConsistency(c *collector, el eligibilityRecord, dq dqReport) {
	var fails []string
	for k, r := range dq.Requirements {
		if r.Status == "FAIL" {
			fails = append(fails, k)
		}
	}
	sort.Strings(fails)
	supported := dq.ExitCode != nil && *dq.ExitCode == 0 &&
		dq.Trainability != nil && *dq.Trainability == InternalTrainable &&
		dq.ArenaGateDisposition != nil && *dq.ArenaGateDisposition == InternalTrainable &&
		dq.SealOK != nil && *dq.SealOK &&
		dq.EvidenceComplete != nil && *dq.EvidenceComplete &&
		dq.TelemetryIntegrity != nil && *dq.TelemetryIntegrity == "OK" &&
		len(dq.Halt) == 0 && len(fails) == 0
	// A missing external seal pin is WARN in the validator (seal_ok stays
	// true); here it is missing evidence, so it never supports ELIGIBLE.
	if pin, ok := dq.Requirements["SEAL_PIN"]; !ok || pin.Status != "PASS" {
		supported = false
		if el.TrainingEligibility == ExternalEligible {
			c.add(RuleX01, "SEAL_PIN_NOT_VERIFIED: requirement SEAL_PIN is %q", pin.Status)
		}
	}
	switch el.TrainingEligibility {
	case ExternalEligible:
		if !supported {
			c.add(RuleX01, "VERDICT_INCONSISTENT: ELIGIBLE but the report has exit %v trainability %v embedded %v seal_ok %v evidence %v telemetry %v halt %v FAIL %v",
				derefInt(dq.ExitCode), deref(dq.Trainability), deref(dq.ArenaGateDisposition), derefBool(dq.SealOK),
				derefBool(dq.EvidenceComplete), deref(dq.TelemetryIntegrity), dq.Halt, fails)
		}
		if len(el.Reasons) != 0 || len(el.Halt) != 0 {
			c.add(RuleX01, "VERDICT_INCONSISTENT: ELIGIBLE with reasons %v halt %v", el.Reasons, el.Halt)
		}
	case ExternalIneligible:
		if len(el.Reasons) == 0 {
			c.add(RuleX01, "VERDICT_INCONSISTENT: INELIGIBLE without a reason")
		}
	default:
		c.add(RuleX01, "EXTERNAL_VERDICT_UNKNOWN: %q", el.TrainingEligibility)
	}
	for k, dv := range map[string]any{
		"validator_trainability":          deref(dq.Trainability),
		"embedded_arena_gate_disposition": deref(dq.ArenaGateDisposition),
		"telemetry_integrity":             deref(dq.TelemetryIntegrity),
	} {
		if ev, ok := el.Outcomes[k]; !ok || ev != dv {
			c.add(RuleX01, "VERDICT_INCONSISTENT: outcomes.%s %v vs report %v", k, ev, dv)
		}
	}
	if ev, ok := el.Outcomes["evidence_complete"].(bool); !ok || dq.EvidenceComplete == nil || ev != *dq.EvidenceComplete {
		c.add(RuleX01, "VERDICT_INCONSISTENT: outcomes.evidence_complete %v vs report %v", el.Outcomes["evidence_complete"], derefBool(dq.EvidenceComplete))
	}
}

func checkInternal(c *collector, internal string, el eligibilityRecord, dq dqReport) {
	switch internal {
	case InternalTrainable, InternalNotTrainable:
	case "":
		c.add(RuleX03, "INTERNAL_DISPOSITION_MISSING")

		return
	default:
		c.add(RuleX03, "INTERNAL_DISPOSITION_UNKNOWN: %q", internal)

		return
	}
	if e := deref(dq.ArenaGateDisposition); e != internal {
		c.add(RuleX03, "EMBEDDED_DISPOSITION_DIFFERS: external tools judged an embedded %q, controller recorded %q", e, internal)
	}
	switch {
	case internal == InternalTrainable && el.TrainingEligibility == ExternalIneligible:
		c.add(RuleX03, "INTERNAL_EXTERNAL_DISAGREE: internal TRAINABLE, external INELIGIBLE (external wins)")
	case internal == InternalNotTrainable && el.TrainingEligibility == ExternalEligible:
		c.add(RuleX03, "INTERNAL_EXTERNAL_DISAGREE: internal NOT_TRAINABLE, external ELIGIBLE (external wins)")
	}
}

func deref(s *string) string {
	if s == nil {
		return "<missing>"
	}

	return *s
}

func derefInt(i *int) string {
	if i == nil {
		return "<missing>"
	}

	return fmt.Sprint(*i)
}

func derefBool(b *bool) string {
	if b == nil {
		return "<missing>"
	}

	return fmt.Sprint(*b)
}
