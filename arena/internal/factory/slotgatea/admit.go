package slotgatea

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// finding is one refusal reason with its class.
type finding struct {
	state  State
	reason string
}

type findings []finding

func (f *findings) add(s State, format string, a ...any) {
	*f = append(*f, finding{state: s, reason: fmt.Sprintf("%s: %s", ruleFor[s], fmt.Sprintf(format, a...))})
}

func (f findings) worst() State {
	w := GateAQualified
	for _, x := range f {
		if severity[x.state] > severity[w] {
			w = x.state
		}
	}

	return w
}

func (f findings) has(s State) bool {
	for _, x := range f {
		if x.state == s {
			return true
		}
	}

	return false
}

func (f findings) verdict(v Verdict) Verdict {
	sort.SliceStable(f, func(i, j int) bool { return severity[f[i].state] > severity[f[j].state] })
	v.State = f.worst()
	v.RuleID = ruleFor[v.State]
	v.Reasons = nil
	for _, x := range f {
		v.Reasons = append(v.Reasons, x.reason)
	}

	return v
}

// Preflight checks the wanted binding and the policy before any Gate-A run.
// A refusal here is BINDING_MISMATCH (G02): the slot is refused before
// EPISODE_START and before any Gate-A mutation. A QUALIFIED preflight means
// only "this want may be qualified", never that it is.
func Preflight(want Binding, policy Policy) Verdict {
	var f findings
	for _, r := range policy.Validate() {
		f.add(BindingMismatch, "%s", r)
	}
	for _, r := range want.Validate() {
		f.add(BindingMismatch, "%s", r)
	}
	if fam, ok := FamilyFor(want.ActuatorID); ok && fam.RegistryState == fault.ImplementedUnverified && !policy.AllowProviderUnverified {
		f.add(BindingMismatch, "%s is IMPLEMENTED_UNVERIFIED (registry-disabled); policy does not allow provider-unverified families", want.ActuatorID)
	}

	return f.verdict(Verdict{})
}

// Admit decides whether receiptBytes, a slot Gate-A receipt envelope
// (SlotReceiptSchema, built by PackSlotReceipt or LoadStageDir), admits the
// fault episode bound to want at time now.
//
// It is pure and deterministic: it reads only its arguments. Every missing
// piece of evidence is a refusal. See docs/day9/a2/C3-PORT-MAP.md for the
// mapping of each check to c3_gate_qualified.py.
func Admit(receiptBytes []byte, want Binding, policy Policy, now time.Time) Verdict {
	v := Verdict{ReceiptSHA256: sha256Hex(receiptBytes)}
	if pf := Preflight(want, policy); pf.State != GateAQualified {
		pf.ReceiptSHA256 = v.ReceiptSHA256

		return pf
	}
	var f findings
	if len(bytes.TrimSpace(receiptBytes)) == 0 {
		f.add(NotQualified, "no slot Gate-A receipt: a failed or unverifiable Gate-A run produces none")

		return f.verdict(v)
	}

	// A bare qualification receipt (canonical or projected) is not a slot
	// receipt: it names no world bundle and no target kind/service/slot.
	var probe struct {
		Schema string `json:"schema"`
	}
	if json.Unmarshal(receiptBytes, &probe) == nil && probe.Schema == qualification.ReceiptSchema {
		v.QualificationReceiptSHA256 = v.ReceiptSHA256
		checkReceiptIntegrity(&f, receiptBytes)
		if !f.has(Forged) {
			f.add(BindingMismatch, "a qualification receipt alone binds no world bundle or target; the sealed slot Gate-A stage evidence is required")
		}

		return f.verdict(v)
	}

	// Envelope: strict, canonical.
	var env envelope
	dec := json.NewDecoder(bytes.NewReader(receiptBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&env); err != nil {
		f.add(Forged, "not a slot Gate-A receipt envelope: %v", err)

		return f.verdict(v)
	}
	if dec.More() {
		f.add(Forged, "slot receipt has trailing content")

		return f.verdict(v)
	}
	if env.Schema != SlotReceiptSchema {
		f.add(Forged, "slot receipt schema %q, want %q", env.Schema, SlotReceiptSchema)

		return f.verdict(v)
	}
	if c, err := encodeEnvelope(env); err != nil || !bytes.Equal(c, receiptBytes) {
		if isCompact(receiptBytes) {
			f.add(Forged, "projection-only (compact) encoding of the slot receipt is never a credential")
		} else {
			f.add(Forged, "slot receipt is not in its canonical encoding")
		}

		return f.verdict(v)
	}

	// Document set: exactly the required documents plus one receipt.
	docs := env.Documents
	var receiptPaths []string
	for p := range docs {
		switch {
		case strings.HasPrefix(p, receiptDir+"/"):
			receiptPaths = append(receiptPaths, p)
		case contains(requiredDocs, p):
		default:
			f.add(Forged, "unexpected document %q in the slot receipt", p)
		}
	}
	sort.Strings(receiptPaths)
	for _, p := range requiredDocs {
		if _, ok := docs[p]; !ok {
			if p == DocSeal {
				f.add(NotQualified, "evidence not sealed: no %s", DocSeal)
			} else {
				f.add(NotQualified, "qualification evidence missing: %s", p)
			}
		}
	}
	switch len(receiptPaths) {
	case 0:
		f.add(NotQualified, "qualification evidence missing: no %s", ReceiptDoc(want.ActuatorID))
	case 1:
	default:
		f.add(Forged, "slot receipt carries %d qualification receipts (%s); a stage qualifies one root", len(receiptPaths), strings.Join(receiptPaths, ", "))
	}
	if f.has(Forged) {
		return f.verdict(v)
	}

	// C1: the seal covers and verifies every carried document.
	if seal, ok := docs[DocSeal]; ok {
		v.SealSHA256 = sha256Hex([]byte(seal))
		lines, err := parseSeal([]byte(seal))
		if err != nil {
			f.add(Forged, "seal unreadable: %v", err)

			return f.verdict(v)
		}
		sums := map[string]string{}
		for _, l := range lines {
			sums[l.path] = l.sum
		}
		paths := make([]string, 0, len(docs))
		for p := range docs {
			if p != DocSeal {
				paths = append(paths, p)
			}
		}
		sort.Strings(paths)
		for _, p := range paths {
			sum, ok := sums[p]
			switch {
			case !ok:
				f.add(NotQualified, "evidence not sealed: %s is not covered by %s", p, DocSeal)
			case sum != sha256Hex([]byte(docs[p])):
				f.add(Forged, "seal does not verify: %s was changed after sealing", p)
			}
		}
	}
	if f.has(Forged) || len(receiptPaths) != 1 {
		return f.verdict(v)
	}

	// Qualification receipt integrity (H27 canonical validator).
	receiptPath := receiptPaths[0]
	raw := []byte(docs[receiptPath])
	v.QualificationReceiptSHA256 = sha256Hex(raw)
	rw, ok := checkReceiptIntegrity(&f, raw)
	if !ok {
		return f.verdict(v)
	}
	if receiptPath != ReceiptDoc(rw.ActuatorID) {
		f.add(Forged, "receipt of %s is filed as %s", rw.ActuatorID, receiptPath)

		return f.verdict(v)
	}

	// Stage documents. Unreadable evidence is NOT_QUALIFIED (c3 C4).
	var (
		res   resultDoc
		steps stepsDoc
		ab    attemptDoc
		tgt   targetDoc
	)
	resOK := parseDoc(&f, docs, DocResult, &res)
	stepsOK := parseDoc(&f, docs, DocQualSteps, &steps)
	abOK := parseDoc(&f, docs, DocAttemptBinding, &ab)
	if abOK && ab.Binding == nil {
		f.add(NotQualified, "qualification evidence missing: %s has no binding", DocAttemptBinding)
		abOK = false
	}
	tgtOK := parseDoc(&f, docs, DocTarget, &tgt)
	if tgtOK && tgt.Target == nil {
		f.add(NotQualified, "qualification evidence missing: %s has no target", DocTarget)
		tgtOK = false
	}
	if abOK {
		v.AttemptID = ab.AttemptID
	}

	// C2: the stage completed cleanly.
	if resOK {
		g := res.Guard
		if res.Result != "COMPLETE" || g == nil || g.Outcome != "EXPERIMENT_EXITED" || g.CleanupVerified == nil || !*g.CleanupVerified ||
			res.NamespacePresentAfter == nil || *res.NamespacePresentAfter {
			f.add(NotQualified, "stage did not complete cleanly (result %q, guard outcome/cleanup not EXPERIMENT_EXITED/verified, or namespace not proven gone)", res.Result)
		}
	}

	// C3: the step log ends DONE/0 and hashes exactly this receipt.
	var stepWorld string
	if stepsOK {
		n := len(steps.Steps)
		if n == 0 || steps.Steps[n-1].Name != "DONE" || steps.Steps[n-1].Exit == nil || *steps.Steps[n-1].Exit != 0 {
			f.add(NotQualified, "step log does not end DONE/0")
		}
		var rsteps, wsteps []stepDoc
		for _, s := range steps.Steps {
			switch s.Name {
			case "RECEIPT":
				rsteps = append(rsteps, s)
			case "WORLD_IDENTITY":
				wsteps = append(wsteps, s)
			}
		}
		switch {
		case len(rsteps) == 0:
			f.add(NotQualified, "step log records no RECEIPT step")
		case len(rsteps) > 1:
			f.add(Forged, "step log records %d RECEIPT steps", len(rsteps))
		case rsteps[0].SHA256 != v.QualificationReceiptSHA256:
			f.add(Forged, "step log RECEIPT sha256 %q is not this receipt %s", rsteps[0].SHA256, v.QualificationReceiptSHA256)
		}
		switch {
		case len(wsteps) == 0:
			f.add(NotQualified, "step log records no WORLD_IDENTITY step: the deployed world bundle is unproven")
		case len(wsteps) > 1:
			f.add(Forged, "step log records %d WORLD_IDENTITY steps", len(wsteps))
		default:
			stepWorld = wsteps[0].WorldBundleSHA256
		}
	}

	// C5: the attempt binding qualifies exactly this root; internally
	// consistent with the receipt.
	if abOK {
		b := ab.Binding
		if !attemptPat.MatchString(ab.AttemptID) {
			f.add(Forged, "attempt id %q is not a Gate-A attempt identity", ab.AttemptID)
		}
		if ab.AttemptID != rw.EpisodeID {
			f.add(Forged, "attempt id %q is not the receipt's qualification episode %q", ab.AttemptID, rw.EpisodeID)
		}
		if b.AttemptID != ab.AttemptID {
			f.add(Forged, "attempt binding names attempt %q inside %q", b.AttemptID, ab.AttemptID)
		}
		key := string(fault.IdempotencyKeyFor(ab.AttemptID, b.ActuatorID))
		if ab.ActuatorInstance != key || b.ActuatorInstance != key {
			f.add(Forged, "actuator instance is not %s", key)
		}
		if b.TargetRef != rw.TargetRef {
			f.add(Forged, "attempt binding target ref %q is not the receipt's %q", b.TargetRef, rw.TargetRef)
		}
		if b.ActuatorID != want.ActuatorID {
			f.add(BindingMismatch, "attempt binding qualifies actuator %q, want %q", b.ActuatorID, want.ActuatorID)
		}
		if b.Family != want.Family {
			f.add(BindingMismatch, "attempt binding qualifies family %q, want %q", b.Family, want.Family)
		}
		if !sameParams(b.Params, want.Params) {
			f.add(BindingMismatch, "attempt binding params %v, want %v", b.Params, want.Params)
		}
		ti := b.TargetIdentity
		if ti.WorldBundleSHA256 != want.WorldBundleSHA256 {
			f.add(BindingMismatch, "attempt binding world bundle %q, want %q", ti.WorldBundleSHA256, want.WorldBundleSHA256)
		}
		if stepsOK && stepWorld != "" && stepWorld != ti.WorldBundleSHA256 {
			f.add(Forged, "WORLD_IDENTITY step world bundle %q differs from the attempt binding's %q", stepWorld, ti.WorldBundleSHA256)
		}
		if ti.Build.ArenaGateSHA256 != want.BuildSHA256 || ti.Build.GeneratorSHA != want.Revision ||
			ti.Build.KubeContext != want.KubeContext || ti.Build.ClusterUID != want.ClusterUID {
			f.add(BindingMismatch, "attempt binding target identity build %+v is not the wanted build/revision/context/cluster", ti.Build)
		}
	}

	// C6: the qualified target is this root's kind/service/slot.
	if tgtOK {
		t := tgt.Target
		if t.Kind != want.Target.Kind || t.Deployment != want.Target.Service || t.Slot != want.Target.Slot {
			f.add(BindingMismatch, "qualified target (%s, %s, %q) differs from the slot target (%s, %s, %q)",
				t.Kind, t.Deployment, t.Slot, want.Target.Kind, want.Target.Service, want.Target.Slot)
		}
		if tgt.Ref != rw.TargetRef {
			f.add(Forged, "target document ref %q is not the receipt's %q", tgt.Ref, rw.TargetRef)
		}
		if abOK {
			if t.Namespace != ab.Binding.Namespace {
				f.add(Forged, "target namespace %q is not the attempt binding's %q", t.Namespace, ab.Binding.Namespace)
			}
			if tgt.Identity.WorldBundleSHA256 != ab.Binding.TargetIdentity.WorldBundleSHA256 || tgt.Identity.Build != ab.Binding.TargetIdentity.Build {
				f.add(Forged, "target identity differs from the attempt binding's target identity")
			}
		}
	}

	// C7: the receipt is QUALIFIED for this actuator, params and candidate.
	if rw.ActuatorID != want.ActuatorID {
		f.add(BindingMismatch, "receipt qualifies actuator %q, want %q", rw.ActuatorID, want.ActuatorID)
	}
	if !sameParams(rw.params(), want.Params) {
		f.add(BindingMismatch, "receipt params %v, want %v", rw.params(), want.Params)
	}
	rb, wb := rw.Binding, want.QualificationBinding()
	if rb.Build.ExecutableSHA256 != wb.Build.ExecutableSHA256 {
		f.add(BindingMismatch, "receipt build %s, want %s (other build)", rb.Build.ExecutableSHA256, wb.Build.ExecutableSHA256)
	}
	if rb.Build.GoVersion != wb.Build.GoVersion {
		f.add(BindingMismatch, "receipt go version %s, want %s", rb.Build.GoVersion, wb.Build.GoVersion)
	}
	if rb.Build.VCSRevision != wb.Build.VCSRevision {
		f.add(BindingMismatch, "receipt revision %q, want %q (other revision)", rb.Build.VCSRevision, wb.Build.VCSRevision)
	}
	if rb.Build.VCSModified {
		f.add(BindingMismatch, "receipt was issued by a vcs_modified=true build")
	}
	if rb.Environment.KubeContext != wb.Environment.KubeContext {
		f.add(BindingMismatch, "receipt kube context %q, want %q", rb.Environment.KubeContext, wb.Environment.KubeContext)
	}
	if rb.Environment.ClusterUID != wb.Environment.ClusterUID {
		f.add(BindingMismatch, "receipt cluster uid %s, want %s (other cluster)", rb.Environment.ClusterUID, wb.Environment.ClusterUID)
	}

	// Age.
	switch {
	case rw.IssuedAt.After(now.Add(policy.MaxFutureSkew)):
		f.add(Forged, "receipt issued at %s, after now %s plus skew %s", rw.IssuedAt.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339), policy.MaxFutureSkew)
	case now.Sub(rw.IssuedAt) > policy.MaxAge:
		f.add(BindingMismatch, "receipt issued at %s is older than max age %s (stale)", rw.IssuedAt.UTC().Format(time.RFC3339), policy.MaxAge)
	}

	if len(f) > 0 {
		return f.verdict(v)
	}

	// Final authoritative gate: the same canonical validator and EPISODE_PLAN
	// registry admission productionrun uses (qualification.AdmitEpisodeReceipt).
	if err := qualification.AdmitEpisodeReceipt(raw, want.ActuatorID, wb); err != nil {
		if errors.Is(err, qualification.ErrBindingMismatch) {
			f.add(BindingMismatch, "EPISODE_PLAN admission refused: %v", err)
		} else {
			f.add(Forged, "EPISODE_PLAN admission refused: %v", err)
		}

		return f.verdict(v)
	}
	v.State, v.RuleID, v.Reasons = GateAQualified, RuleNone, nil

	return v
}

// receiptWire mirrors the qualification receipt encoding, only to read the
// fields the predicate compares. Validation is qualification's.
type receiptWire struct {
	Schema           string                `json:"schema"`
	ActuatorID       string                `json:"actuator_id"`
	Result           string                `json:"result"`
	ProviderKind     string                `json:"provider_kind"`
	Operation        string                `json:"operation"`
	RecoveryMode     string                `json:"recovery_mode"`
	DefinitionSHA256 string                `json:"definition_sha256"`
	TargetRef        string                `json:"target_ref"`
	EpisodeID        string                `json:"qualification_episode_id"`
	Params           []receiptParam        `json:"params"`
	Steps            json.RawMessage       `json:"steps"`
	Binding          qualification.Binding `json:"binding"`
	IssuedAt         time.Time             `json:"issued_at"`
}

type receiptParam struct {
	Name  string `json:"name"`
	Value int64  `json:"value"`
}

func (r receiptWire) params() map[string]int64 {
	m := make(map[string]int64, len(r.Params))
	for _, p := range r.Params {
		m[p.Name] = p.Value
	}

	return m
}

// checkReceiptIntegrity refuses (FORGED) a receipt that is projected,
// non-canonical, unknown or self-inconsistent, independently of any want:
// it re-validates the receipt against its own actuator ID and binding with
// qualification.ValidateReceipt (canonical encoding, current definition,
// full six-step trail, well-formed binding).
func checkReceiptIntegrity(f *findings, raw []byte) (receiptWire, bool) {
	var rw receiptWire
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rw); err != nil || dec.More() {
		f.add(Forged, "qualification receipt does not decode strictly: %v", err)

		return rw, false
	}
	if _, err := qualification.ValidateReceipt(raw, rw.ActuatorID, rw.Binding); err != nil {
		if isCompact(raw) {
			f.add(Forged, "projection-only (compact) qualification receipt is never a credential: %v", err)
		} else {
			f.add(Forged, "qualification receipt fails canonical validation: %v", err)
		}

		return rw, false
	}

	return rw, true
}

// isCompact reports whether b is valid JSON already in json.Compact form.
func isCompact(b []byte) bool {
	var c bytes.Buffer
	if json.Compact(&c, b) != nil {
		return false
	}

	return bytes.Equal(c.Bytes(), b)
}

func parseDoc(f *findings, docs map[string]string, p string, out any) bool {
	raw, ok := docs[p]
	if !ok {
		return false
	}
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		f.add(NotQualified, "qualification evidence unreadable: %s: %v", p, err)

		return false
	}

	return true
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

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}

	return false
}

// Stage documents. Unknown fields are allowed (the seal fixes the bytes);
// the fields the predicate needs are pointers where absence must be told
// apart from a zero value.
type resultDoc struct {
	Result string `json:"result"`
	Guard  *struct {
		Outcome         string `json:"outcome"`
		CleanupVerified *bool  `json:"cleanup_verified"`
	} `json:"guard"`
	NamespacePresentAfter *bool `json:"namespace_present_after"`
}

type stepsDoc struct {
	Steps []stepDoc `json:"steps"`
}

type stepDoc struct {
	Name              string `json:"name"`
	Exit              *int64 `json:"exit"`
	SHA256            string `json:"sha256"`
	WorldBundleSHA256 string `json:"world_bundle_sha256"`
}

type identityBuild struct {
	ArenaGateSHA256 string
	GeneratorSHA    string
	KubeContext     string
	ClusterUID      string
}

type targetIdentity struct {
	Build             identityBuild `json:"build"`
	WorldBundleSHA256 string        `json:"world_bundle_sha256"`
}

type attemptDoc struct {
	AttemptID        string `json:"attempt_id"`
	ActuatorInstance string `json:"actuator_instance"`
	Binding          *struct {
		Family           string           `json:"family"`
		ActuatorID       string           `json:"actuator_id"`
		TargetIdentity   targetIdentity   `json:"target_identity"`
		Namespace        string           `json:"namespace"`
		TargetRef        string           `json:"target_ref"`
		Params           map[string]int64 `json:"params"`
		AttemptID        string           `json:"attempt_id"`
		ActuatorInstance string           `json:"actuator_instance"`
	} `json:"binding"`
}

type targetDoc struct {
	Ref    string `json:"ref"`
	Target *struct {
		Kind       string `json:"kind"`
		Namespace  string `json:"namespace"`
		Deployment string `json:"deployment"`
		Slot       string `json:"slot"`
	} `json:"target"`
	Identity targetIdentity `json:"identity"`
}
