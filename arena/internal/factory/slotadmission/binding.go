package slotadmission

import (
	"fmt"
	"regexp"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// State is the outcome of admitting one slot's Gate-A evidence.
type State string

const (
	// GateAQualified: the evidence is a sealed, canonical, QUALIFIED Gate-A stage
	// bound to exactly the wanted Binding. The only admitting state.
	GateAQualified State = "QUALIFIED"
	// NotQualified (G01): the Gate-A stage did not qualify (or produced no
	// usable evidence). The slot closes GATE_A_NOT_QUALIFIED, consumed, no
	// retry, no substitute world.
	NotQualified State = "NOT_QUALIFIED"
	// BindingMismatch (G02): the evidence is stale or bound to something
	// other than the wanted Binding. Refused before EPISODE_START.
	BindingMismatch State = "BINDING_MISMATCH"
	// Forged (G03): non-canonical, tampered, projection-only or
	// self-inconsistent evidence.
	Forged State = "FORGED"
)

// Reserved rule IDs (DAY9-INTERFACE-CONTRACT.md §2).
const (
	RuleNone            = ""
	RuleNotQualified    = "G01"
	RuleBindingMismatch = "G02"
	RuleForged          = "G03"
)

var ruleFor = map[State]string{GateAQualified: RuleNone, NotQualified: RuleNotQualified, BindingMismatch: RuleBindingMismatch, Forged: RuleForged}

// severity orders the refusal states: a forged input outranks a binding
// mismatch, which outranks a plain NOT_QUALIFIED.
var severity = map[State]int{GateAQualified: 0, NotQualified: 1, BindingMismatch: 2, Forged: 3}

// Verdict is the typed result of Admit. It never carries a productionrun
// Stop; the production controller maps RuleID to its stop rule.
type Verdict struct {
	State  State
	RuleID string
	// ReceiptSHA256 is the sha256 of the exact receiptBytes Admit was given
	// (the slot receipt envelope); it is set for every verdict, including
	// refusals, so the ledger can name what was refused.
	ReceiptSHA256 string
	// QualificationReceiptSHA256 is the sha256 of the embedded
	// arena.fault.qualification.receipt.v1 bytes, when present.
	QualificationReceiptSHA256 string
	// SealSHA256 is the sha256 of the embedded SHA256SUMS document.
	SealSHA256 string
	// AttemptID is the Gate-A attempt identity, when readable.
	AttemptID string
	// Reasons lists every finding, worst first. A QUALIFIED verdict has none.
	Reasons []string
}

// Admitted reports whether the verdict admits the slot's fault episode.
func (v Verdict) Admitted() bool {
	return v.State == GateAQualified && v.RuleID == RuleNone && len(v.Reasons) == 0
}

// Target is the slot's fault target inside its world.
type Target struct {
	// Kind is the live target kind (live-TARGET.json target.kind), equal to
	// the family's provider kind, for example "workload_control" or "redis".
	Kind string
	// Service is the world service (the target deployment), for example
	// "svc-020".
	Service string
	// Slot is the service-local slot (dN, qN) or "" for a whole workload.
	Slot string
}

// Binding is everything one slot's Gate-A evidence must be bound to.
//
// BuildSHA256 is the sha256 of the arena-gate executable that ran Gate A
// and will run the episode. GoVersion is that executable's Go version; it is
// part of the qualification receipt binding (qualification.BuildIdentity), so
// it is required here too. Params must name every parameter the family
// declares and nothing else: a missing parameter is refused, never filled
// from a default.
type Binding struct {
	BuildSHA256       string
	GoVersion         string
	Revision          string
	VCSModified       bool
	KubeContext       string
	ClusterUID        string
	WorldBundleSHA256 string
	ActuatorID        string
	Family            string
	Target            Target
	Params            map[string]int64
}

// QualificationBinding is the qualification-package binding the embedded
// receipt must carry.
func (b Binding) QualificationBinding() qualification.Binding {
	return qualification.Binding{
		Build: qualification.BuildIdentity{ExecutableSHA256: b.BuildSHA256, GoVersion: b.GoVersion,
			VCSRevision: b.Revision, VCSModified: b.VCSModified},
		Environment: qualification.EnvironmentIdentity{KubeContext: b.KubeContext, ClusterUID: b.ClusterUID},
	}
}

var (
	hex64      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	rev40      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	servicePat = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	dSlot      = regexp.MustCompile(`^d[0-9]{1,3}$`)
	qSlot      = regexp.MustCompile(`^q[0-9]{1,3}$`)
	attemptPat = regexp.MustCompile(`^gatea-[0-9a-f]{64}$`)
)

// Validate checks that b is a complete, admissible want. It returns every
// problem found. A dirty (VCSModified) candidate is never admissible.
func (b Binding) Validate() []string {
	var bad []string
	add := func(f string, a ...any) { bad = append(bad, fmt.Sprintf(f, a...)) }
	if err := b.QualificationBinding().Validate(); err != nil {
		add("want build/environment binding invalid: %v", err)
	}
	if !hex64.MatchString(b.BuildSHA256) {
		add("want build_sha256 must be 64 lowercase hex")
	}
	if !rev40.MatchString(b.Revision) {
		add("want revision must be a 40-hex VCS revision (an unstamped build is not admissible)")
	}
	if b.VCSModified {
		add("want vcs_modified=true: a dirty candidate build is never admissible")
	}
	if !hex64.MatchString(b.WorldBundleSHA256) {
		add("want world_bundle_sha256 must be 64 lowercase hex")
	}
	fam, ok := FamilyFor(b.ActuatorID)
	if !ok {
		add("want actuator %q is not one of the nine families", b.ActuatorID)

		return bad
	}
	if b.Family != fam.Family {
		add("want family %q is not the family of %s (%s)", b.Family, b.ActuatorID, fam.Family)
	}
	if b.Target.Kind != fam.TargetKind {
		add("want target kind %q, %s targets kind %q", b.Target.Kind, b.ActuatorID, fam.TargetKind)
	}
	if !servicePat.MatchString(b.Target.Service) {
		add("want target service %q invalid", b.Target.Service)
	}
	switch fam.Slot {
	case SlotNone:
		if b.Target.Slot != "" {
			add("want target slot %q: %s targets a whole workload", b.Target.Slot, b.ActuatorID)
		}
	case SlotDatastore:
		if !dSlot.MatchString(b.Target.Slot) {
			add("want target slot %q: %s needs a datastore slot dN", b.Target.Slot, b.ActuatorID)
		}
	case SlotQueue:
		if !qSlot.MatchString(b.Target.Slot) {
			add("want target slot %q: %s needs a queue slot qN", b.Target.Slot, b.ActuatorID)
		}
	case SlotQueueOptional:
		if b.Target.Slot != "" && !qSlot.MatchString(b.Target.Slot) {
			add("want target slot %q: %s takes no slot or a queue slot qN", b.Target.Slot, b.ActuatorID)
		}
	}
	for _, n := range fam.ParamNames() {
		v, ok := b.Params[n]
		if !ok {
			add("want params missing declared param %q of %s: no default is applied", n, b.ActuatorID)

			continue
		}
		if bd := fam.Params[n]; v < bd.Min || v > bd.Max {
			add("want param %q=%d outside its declared bound [%d,%d]", n, v, bd.Min, bd.Max)
		}
	}
	extra := make([]string, 0)
	for n := range b.Params {
		if _, ok := fam.Params[n]; !ok {
			extra = append(extra, n)
		}
	}
	sort.Strings(extra)
	for _, n := range extra {
		add("want params name %q, which %s does not declare", n, b.ActuatorID)
	}

	return bad
}

// Policy is the admission policy. It can only add restrictions: every
// Binding field is always required, and there is no switch that relaxes the
// canonical, seal or binding checks.
type Policy struct {
	// MaxAge bounds now - issued_at of the qualification receipt. Required (> 0).
	MaxAge time.Duration
	// MaxFutureSkew is how far issued_at may lie after now (clock skew).
	// A receipt issued later than now+MaxFutureSkew is refused as forged.
	MaxFutureSkew time.Duration
	// AllowProviderUnverified admits a QUALIFIED receipt for an
	// IMPLEMENTED_UNVERIFIED family. It defaults to false, so the three
	// registry-disabled families stay NOT_QUALIFIED for live use unless an
	// operator decision sets it.
	AllowProviderUnverified bool
}

// DefaultPolicy is the default: a receipt is at most 2 h old (the
// Gate-A sub-phase runs immediately before the episode in the same slot;
// c5 GATE_MAX is 4200 s), 60 s of clock skew, unverified families refused.
func DefaultPolicy() Policy {
	return Policy{MaxAge: 2 * time.Hour, MaxFutureSkew: 60 * time.Second}
}

// Validate checks the policy itself.
func (p Policy) Validate() []string {
	var bad []string
	if p.MaxAge <= 0 {
		bad = append(bad, "policy max_age must be > 0")
	}
	if p.MaxFutureSkew < 0 || p.MaxFutureSkew > 10*time.Minute {
		bad = append(bad, "policy max_future_skew must be within [0, 10m]")
	}

	return bad
}
