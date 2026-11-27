// Package pilotgate is arena-gate's D9_MULTISEED_PILOT_V1 production-claim
// admission: it loads the pilot authority (the embedded revision-2 anchor,
// or the human-pinned external authority the Day 9 controller names with
// EnvPilotAuthority / EnvPilotAuthoritySHA256), verifies the claim
// against the sealed pilot schedule (production.VerifyPilotEpisode) and, for
// a CONTROLLED_FAULT slot, attests the fault parameter with the slot's own
// world-bound Gate-A receipt envelope through A2's slotgatea.Admit.
//
// It reads only the files it is told about (the schedule and the receipt
// envelope); it touches no cluster. cmd/arena-gate/factory.go calls Verify.
package pilotgate

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
	"github.com/psekashyap/odys/arena/internal/fault/qualification"
)

// Environment variables a pilot CONTROLLED_FAULT run reads (set by the
// controller after its per-slot Gate-A sub-phase).
const (
	// EnvSlotGateAReceipt is the path of the slot Gate-A receipt envelope
	// (slotgatea.SlotReceiptSchema) whose sha256 the context pins in
	// controlled_fault.sealed_parameters_sha256.
	EnvSlotGateAReceipt = "ARENA_D9_SLOT_GATE_A_RECEIPT"
	// EnvSlotGateAReceiptB (C14-COMPOUND) is member B's slot Gate-A
	// receipt envelope (the gate-a-b stage), pinned by the context's
	// controlled_fault_b.sealed_parameters_sha256. Only a compound slot
	// reads it; set for any other slot it is refused.
	EnvSlotGateAReceiptB = "ARENA_D9_SLOT_GATE_A_RECEIPT_B"
	// EnvClusterUID is the cluster (kube-system namespace UID) the receipt
	// must be bound to.
	EnvClusterUID = "ARENA_D9_CLUSTER_UID"
)

// NF-GATE environment variables, set only by the Day 9 controller (d9live
// StageRunner) in a d9-run episode stage. Each pair is all-or-nothing: a
// partially set pair is refused, never defaulted.
const (
	// EnvPilotAuthority / EnvPilotAuthoritySHA256 name the human-pinned
	// pilot authority file (the run configuration's pilot_authority, the
	// one d9-gatea and the controller loaded) and its sha256. Both unset:
	// the embedded revision-2 authority (LoadPilot), unchanged. Both set:
	// the file is loaded with the full DecodePilot validation and admitted
	// only when its sha256 is the passed one AND the episode context's
	// campaign_authority_sha256, it is a revision >= 3 (case-partitioned)
	// authority of the Day 9 pilot campaign (revision 2 is only ever the
	// embedded anchor), and its cohort is the kube context (and declared
	// cluster) this run acts on.
	EnvPilotAuthority       = "ARENA_D9_PILOT_AUTHORITY"
	EnvPilotAuthoritySHA256 = "ARENA_D9_PILOT_AUTHORITY_SHA256"
	// EnvAllowProviderUnverified / EnvProviderQualifyOperator carry the run
	// configuration's human provider opt-in (gate_a_policy.
	// allow_provider_unverified with a named stage.provider_qualify_operator,
	// the opt-in d9-gatea's Gate-A ran under). Only "true" plus a named
	// operator admits an IMPLEMENTED_UNVERIFIED (Kafka, RabbitMQ, MinIO)
	// slot receipt; both unset keeps slotgatea.DefaultPolicy (refused).
	EnvAllowProviderUnverified = "ARENA_D9_ALLOW_PROVIDER_UNVERIFIED"
	EnvProviderQualifyOperator = "ARENA_D9_PROVIDER_QUALIFY_OPERATOR"
)

// Authority sources (Admission.AuthoritySource).
const (
	AuthorityEmbedded = "EMBEDDED"
	AuthorityExternal = "EXTERNAL"
)

// Refusal reasons of the NF-GATE inputs.
const (
	RefuseAuthorityInvalid = "AUTHORITY_INVALID"
	RefuseProviderOptInBad = "PROVIDER_OPT_IN_INVALID"
)

// LoadAuthority returns the pilot authority a claim is verified against
// and its source: the embedded authority when neither EnvPilotAuthority nor
// EnvPilotAuthoritySHA256 is set, otherwise the external file under the
// rules of EnvPilotAuthority. contextSHA256 is the episode context's
// campaign_authority_sha256; kubeContext and clusterUID are what this run
// acts on (clusterUID may be empty when not declared).
func LoadAuthority(getenv func(string) string, contextSHA256, kubeContext, clusterUID string) (production.PilotSealed, string, error) {
	path, sum := "", ""
	if getenv != nil {
		path, sum = getenv(EnvPilotAuthority), getenv(EnvPilotAuthoritySHA256)
	}
	if path == "" && sum == "" {
		s, err := production.LoadPilot()

		return s, AuthorityEmbedded, err
	}
	bad := func(format string, args ...any) (production.PilotSealed, string, error) {
		return production.PilotSealed{}, AuthorityExternal, fmt.Errorf("external pilot authority: %s", fmt.Sprintf(format, args...))
	}
	if path == "" || sum == "" {
		return bad("%s and %s must both be set or both unset (got path %q, sha256 %q)", EnvPilotAuthority, EnvPilotAuthoritySHA256, path, sum)
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !hex64.MatchString(sum) {
		return bad("%q is not an absolute clean path or %q is not a sha256", path, sum)
	}
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() {
		return bad("%s is not a regular file (%v)", path, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return bad("%v", err)
	}
	got := sha256.Sum256(raw)
	if h := hex.EncodeToString(got[:]); h != sum || h != contextSHA256 {
		return bad("%s sha256 %s, pinned %s, episode context campaign authority %s", path, h, sum, contextSHA256)
	}
	s, err := production.DecodePilot(raw, production.EmbeddedNovelty)
	if err != nil {
		return bad("%v", err)
	}
	a := s.Authority
	if a.CampaignID != production.PilotCampaignID {
		return bad("campaign %q is not the Day 9 pilot %s", a.CampaignID, production.PilotCampaignID)
	}
	if a.AuthorityRevision < production.PilotAuthorityRevisionCasePartitioned {
		return bad("revision %d: a revision-2 pilot authority is only ever the embedded anchor", a.AuthorityRevision)
	}
	if a.Cohort.KubeContext == "" || a.Cohort.KubeContext != kubeContext {
		return bad("authority cohort kube context %q is not this run's %q", a.Cohort.KubeContext, kubeContext)
	}
	if clusterUID != "" && a.Cohort.KubeSystemUID != clusterUID {
		return bad("authority cohort cluster %s is not the declared %s", a.Cohort.KubeSystemUID, clusterUID)
	}

	return s, AuthorityExternal, nil
}

// ProviderPolicy is the slot Gate-A admission policy of an episode:
// slotgatea.DefaultPolicy, with AllowProviderUnverified only under the
// complete human opt-in (EnvAllowProviderUnverified == "true" and a named
// EnvProviderQualifyOperator). It returns the operator ("" without the
// opt-in). Anything else is refused.
func ProviderPolicy(getenv func(string) string) (slotgatea.Policy, string, error) {
	p := slotgatea.DefaultPolicy()
	if getenv == nil {
		return p, "", nil
	}
	allow, op := getenv(EnvAllowProviderUnverified), getenv(EnvProviderQualifyOperator)
	switch {
	case allow == "" && op == "":
		return p, "", nil
	case allow == "true" && strings.TrimSpace(op) != "" && strings.TrimSpace(op) == op:
		p.AllowProviderUnverified = true

		return p, op, nil
	}

	return p, "", fmt.Errorf("provider opt-in: %s=%q needs exactly \"true\" with a named %s (got %q); a partial opt-in is refused", EnvAllowProviderUnverified, allow, EnvProviderQualifyOperator, op)
}

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ReceiptAttestor admits one slot Gate-A receipt envelope against the
// episode's binding with slotgatea.Admit.
type ReceiptAttestor struct {
	Receipt     []byte
	Build       qualification.BuildIdentity
	KubeContext string
	ClusterUID  string
	Policy      slotgatea.Policy
	Now         func() time.Time
}

// AttestPilotGateA implements production.PilotGateAAttestor.
func (r ReceiptAttestor) AttestPilotGateA(b production.PilotFaultBinding) error {
	sum := sha256.Sum256(r.Receipt)
	if got := hex.EncodeToString(sum[:]); got != b.ReceiptSHA256 {
		return fmt.Errorf("slot Gate-A receipt sha256 %s is not the context's pinned %s", got, b.ReceiptSHA256)
	}
	if r.Now == nil {
		return errors.New("no clock")
	}
	v := slotgatea.Admit(r.Receipt, slotgatea.Binding{
		BuildSHA256: r.Build.ExecutableSHA256, GoVersion: r.Build.GoVersion, Revision: r.Build.VCSRevision, VCSModified: r.Build.VCSModified,
		KubeContext: r.KubeContext, ClusterUID: r.ClusterUID, WorldBundleSHA256: b.WorldBundleSHA256,
		ActuatorID: b.ActuatorID, Family: b.Family,
		Target: slotgatea.Target{Kind: b.TargetKind, Service: b.TargetService, Slot: b.TargetSlot},
		Params: b.Params,
	}, r.Policy, r.Now())
	if !v.Admitted() {
		return fmt.Errorf("slot Gate-A %s %s: %s", v.RuleID, v.State, strings.Join(v.Reasons, "; "))
	}

	return nil
}

// Refusal reasons added by the observed-cluster admission.
const (
	RefuseClusterUIDUndeclared = "CLUSTER_UID_UNDECLARED"
	RefuseClusterUIDMismatch   = "CLUSTER_UID_MISMATCH"
	RefuseReceiptStoreMismatch = "RECEIPT_STORE_MISMATCH"
)

// pinAttestor is the pre-cluster half of the Gate-A attestation: it checks
// the envelope digest against the context's pin and records the binding.
// The admission itself needs the observed cluster and runs in Pending.
type pinAttestor struct {
	receipt []byte
	got     *production.PilotFaultBinding
}

func (p *pinAttestor) AttestPilotGateA(b production.PilotFaultBinding) error {
	sum := sha256.Sum256(p.receipt)
	if got := hex.EncodeToString(sum[:]); got != b.ReceiptSHA256 {
		return fmt.Errorf("slot Gate-A receipt sha256 %s is not the context's pinned %s", got, b.ReceiptSHA256)
	}
	bb := b
	p.got = &bb

	return nil
}

// Pending is a verified pilot CONTROLLED_FAULT claim whose slot Gate-A
// receipt still has to be admitted against the OBSERVED cluster. arena-gate
// calls AdmitObserved right after ObserveEnvironment and before anything is
// deployed or mutated.
type Pending struct {
	Receipt            []byte
	Binding            production.PilotFaultBinding
	DeclaredClusterUID string
	Policy             slotgatea.Policy
	Now                func() time.Time
}

// ActuatorID is the actuator whose qualification receipt the store must hold.
func (p *Pending) ActuatorID() string { return p.Binding.ActuatorID }

// AdmitObserved admits the slot Gate-A receipt against the observed cluster:
// the observed kube-system UID must equal the declared one; slotgatea.Admit
// runs with the OBSERVED context and UID and the running build; and the
// receipt store's qualification receipt for the actuator (storeReceipt, the
// exact bytes arena-gate's episode registry will load) must be the one the
// envelope embeds. It returns the refusal reason and error, or the verdict.
func (p *Pending) AdmitObserved(observed qualification.EnvironmentIdentity, build qualification.BuildIdentity, storeReceipt []byte, storeErr error) (slotgatea.Verdict, string, error) {
	if p.DeclaredClusterUID == "" {
		return slotgatea.Verdict{}, RefuseClusterUIDUndeclared, fmt.Errorf("%s is not set", EnvClusterUID)
	}
	if observed.ClusterUID == "" || observed.ClusterUID != p.DeclaredClusterUID {
		return slotgatea.Verdict{}, RefuseClusterUIDMismatch, fmt.Errorf("observed cluster %q is not the declared %q", observed.ClusterUID, p.DeclaredClusterUID)
	}
	now := p.Now
	if now == nil {
		now = time.Now
	}
	v := slotgatea.Admit(p.Receipt, slotgatea.Binding{
		BuildSHA256: build.ExecutableSHA256, GoVersion: build.GoVersion, Revision: build.VCSRevision, VCSModified: build.VCSModified,
		KubeContext: observed.KubeContext, ClusterUID: observed.ClusterUID, WorldBundleSHA256: p.Binding.WorldBundleSHA256,
		ActuatorID: p.Binding.ActuatorID, Family: p.Binding.Family,
		Target: slotgatea.Target{Kind: p.Binding.TargetKind, Service: p.Binding.TargetService, Slot: p.Binding.TargetSlot},
		Params: p.Binding.Params,
	}, p.Policy, now())
	if !v.Admitted() {
		return v, production.RefuseGateAAttestationRejected, fmt.Errorf("slot Gate-A %s %s: %s", v.RuleID, v.State, strings.Join(v.Reasons, "; "))
	}
	if storeErr != nil {
		return v, RefuseReceiptStoreMismatch, fmt.Errorf("receipt store: %v", storeErr)
	}
	sum := sha256.Sum256(storeReceipt)
	if got := hex.EncodeToString(sum[:]); got != v.QualificationReceiptSHA256 {
		return v, RefuseReceiptStoreMismatch, fmt.Errorf("receipt store holds %s for %s, the admitted envelope embeds %s", got, p.Binding.ActuatorID, v.QualificationReceiptSHA256)
	}

	return v, "", nil
}

// Input is everything Verify reads.
type Input struct {
	Context factory.CampaignContext
	Claim   production.EpisodeClaim // ScheduleRaw is filled by Verify
	// Build and KubeContext are informational here: the Gate-A admission
	// uses the running build and the OBSERVED cluster (Pending.AdmitObserved).
	Build       qualification.BuildIdentity
	KubeContext string
	Getenv      func(string) string
	Now         func() time.Time
	// Judge is nil in arena-gate (production.WorldJudge); tests inject fakes.
	Judge production.Judge
	// Sealed overrides the embedded pilot authority (tests only).
	Sealed *production.PilotSealed
}

// Verify admits a D9 pilot production claim before any cluster access. It
// returns the verified slot, or the refusal reason and error. A
// CONTROLLED_FAULT claim without a readable receipt envelope is refused
// GATE_A_ATTESTATION_MISSING; with one, its digest must be the context's pin
// and the returned Pending must be admitted with AdmitObserved against the
// observed cluster before anything is deployed.
func Verify(in Input) (production.Slot, string, error) {
	sl, _, reason, err := VerifyPending(in)

	return sl, reason, err
}

// VerifyPending is Verify plus the pending observed-cluster admission (nil
// for a HEALTHY slot).
func VerifyPending(in Input) (production.Slot, *Pending, string, error) {
	a, reason, err := VerifyAdmission(in)

	return a.Slot, a.Pending, reason, err
}

// Admission is a verified pilot claim and what it was verified under (for
// arena-gate's record).
type Admission struct {
	Slot    production.Slot
	Pending *Pending
	// AuthoritySource is AuthorityEmbedded or AuthorityExternal ("" when
	// the test seam Input.Sealed supplied it); AuthoritySHA256 its digest.
	AuthoritySource string
	AuthoritySHA256 string
	// ProviderQualifyOperator is the named human provider opt-in the slot
	// Gate-A admission runs under ("" without one).
	ProviderQualifyOperator string
	// PendingB (C14-COMPOUND) is member B's pending observed-cluster
	// admission of a compound slot (nil otherwise).
	PendingB *Pending
}

// VerifyAdmission is VerifyPending with the record of the authority and
// the provider opt-in it ran under.
func VerifyAdmission(in Input) (Admission, string, error) {
	var adm Admission
	var s production.PilotSealed
	if in.Sealed != nil {
		s = *in.Sealed
	} else {
		declared := ""
		if in.Getenv != nil {
			declared = in.Getenv(EnvClusterUID)
		}
		var err error
		if s, adm.AuthoritySource, err = LoadAuthority(in.Getenv, in.Context.CampaignAuthoritySHA256, in.KubeContext, declared); err != nil {
			return Admission{}, RefuseAuthorityInvalid, err
		}
	}
	adm.AuthoritySHA256 = s.SHA256
	policy, operator, err := ProviderPolicy(in.Getenv)
	if err != nil {
		return Admission{}, RefuseProviderOptInBad, err
	}
	adm.ProviderQualifyOperator = operator
	slot, pending, pendingB, reason, err := verifyPendingMembers(in, s, policy)
	if err != nil {
		return Admission{}, reason, err
	}
	adm.Slot, adm.Pending, adm.PendingB = slot, pending, pendingB

	return adm, "", nil
}

func verifyPending(in Input, s production.PilotSealed, policy slotgatea.Policy) (production.Slot, *Pending, string, error) {
	if in.Context.ControlledFaultB != nil || (in.Getenv != nil && in.Getenv(EnvSlotGateAReceiptB) != "") {
		return production.Slot{}, nil, production.RefuseCompoundMismatch, errors.New("a compound claim is verified with verifyPendingMembers")
	}
	sel := in.Context.ProductionSelection
	if sel == nil {
		return production.Slot{}, nil, production.RefuseContextMismatch, errors.New("no production_selection")
	}
	raw, err := os.ReadFile(sel.SchedulePath)
	if err != nil {
		return production.Slot{}, nil, production.RefuseScheduleInvalid, err
	}
	claim := in.Claim
	claim.Context, claim.ScheduleRaw = in.Context, raw
	var att *pinAttestor
	var pending *Pending
	if in.Context.EpisodeMode == factory.EpisodeModeControlledFault && in.Getenv != nil {
		if p := in.Getenv(EnvSlotGateAReceipt); p != "" {
			receipt, err := os.ReadFile(p)
			if err != nil {
				return production.Slot{}, nil, production.RefuseGateAAttestationMissing, err
			}
			att = &pinAttestor{receipt: receipt}
			pending = &Pending{Receipt: receipt, DeclaredClusterUID: in.Getenv(EnvClusterUID), Policy: policy, Now: in.Now}
		}
	}
	var a production.PilotGateAAttestor
	if att != nil {
		a = att
	}
	slot, _, err := production.VerifyPilotEpisode(s, claim, in.Judge, a)
	if err != nil {
		reason := "UNKNOWN"
		var r *production.Refusal
		if errors.As(err, &r) {
			reason = r.Reason
		}

		return production.Slot{}, nil, reason, err
	}
	if pending != nil {
		if att.got == nil {
			return production.Slot{}, nil, production.RefuseGateAAttestationMissing, errors.New("fault slot verified without its attestation binding")
		}
		pending.Binding = *att.got
		if pending.DeclaredClusterUID == "" {
			return production.Slot{}, nil, RefuseClusterUIDUndeclared, fmt.Errorf("%s is not set", EnvClusterUID)
		}
	}

	return slot, pending, "", nil
}

// verifyPendingMembers is verifyPending for every pilot claim: the unchanged
// single path, or (C14-COMPOUND) a compound claim whose two members are
// attested each against its own receipt envelope, A's from
// EnvSlotGateAReceipt and B's from EnvSlotGateAReceiptB, returning one
// pending observed-cluster admission per member.
func verifyPendingMembers(in Input, s production.PilotSealed, policy slotgatea.Policy) (production.Slot, *Pending, *Pending, string, error) {
	pathB := ""
	if in.Getenv != nil {
		pathB = in.Getenv(EnvSlotGateAReceiptB)
	}
	if in.Context.ControlledFaultB == nil && pathB == "" {
		slot, pending, reason, err := verifyPending(in, s, policy)

		return slot, pending, nil, reason, err
	}
	cf, cb := in.Context.ControlledFault, in.Context.ControlledFaultB
	if cf == nil || cb == nil || in.Context.EpisodeMode != factory.EpisodeModeControlledFault || in.Getenv == nil {
		return production.Slot{}, nil, nil, production.RefuseCompoundMismatch, fmt.Errorf("%s set without a compound controlled-fault context", EnvSlotGateAReceiptB)
	}
	sel := in.Context.ProductionSelection
	if sel == nil {
		return production.Slot{}, nil, nil, production.RefuseContextMismatch, errors.New("no production_selection")
	}
	raw, err := os.ReadFile(sel.SchedulePath)
	if err != nil {
		return production.Slot{}, nil, nil, production.RefuseScheduleInvalid, err
	}
	pathA := in.Getenv(EnvSlotGateAReceipt)
	if pathA == "" || pathB == "" {
		return production.Slot{}, nil, nil, production.RefuseGateAAttestationMissing, fmt.Errorf("a compound slot needs both %s and %s", EnvSlotGateAReceipt, EnvSlotGateAReceiptB)
	}
	if filepath.Clean(pathA) == filepath.Clean(pathB) {
		return production.Slot{}, nil, nil, production.RefuseGateAAttestationRejected, errors.New("one receipt envelope named for both members")
	}
	recA, err := os.ReadFile(pathA)
	if err != nil {
		return production.Slot{}, nil, nil, production.RefuseGateAAttestationMissing, err
	}
	recB, err := os.ReadFile(pathB)
	if err != nil {
		return production.Slot{}, nil, nil, production.RefuseGateAAttestationMissing, err
	}
	att := &memberAttestor{receipts: map[string][]byte{cf.ActuatorID: recA, cb.ActuatorID: recB}, got: map[string]production.PilotFaultBinding{}}
	claim := in.Claim
	claim.Context, claim.ScheduleRaw = in.Context, raw
	slot, _, err := production.VerifyPilotEpisode(s, claim, in.Judge, att)
	if err != nil {
		reason := "UNKNOWN"
		var r *production.Refusal
		if errors.As(err, &r) {
			reason = r.Reason
		}

		return production.Slot{}, nil, nil, reason, err
	}
	ba, okA := att.got[cf.ActuatorID]
	bb, okB := att.got[cb.ActuatorID]
	if !slot.IsCompound() || !okA || !okB || len(att.got) != 2 {
		return production.Slot{}, nil, nil, production.RefuseGateAAttestationMissing, errors.New("compound slot verified without both members' attestation bindings")
	}
	declared := in.Getenv(EnvClusterUID)
	if declared == "" {
		return production.Slot{}, nil, nil, RefuseClusterUIDUndeclared, fmt.Errorf("%s is not set", EnvClusterUID)
	}
	pa := &Pending{Receipt: recA, Binding: ba, DeclaredClusterUID: declared, Policy: policy, Now: in.Now}
	pb := &Pending{Receipt: recB, Binding: bb, DeclaredClusterUID: declared, Policy: policy, Now: in.Now}

	return slot, pa, pb, "", nil
}

// memberAttestor is pinAttestor per member: each binding's receipt digest
// is checked against that member's own envelope (by actuator), so a
// receipt can never attest the other member.
type memberAttestor struct {
	receipts map[string][]byte
	got      map[string]production.PilotFaultBinding
}

func (m *memberAttestor) AttestPilotGateA(b production.PilotFaultBinding) error {
	r, ok := m.receipts[b.ActuatorID]
	if !ok {
		return fmt.Errorf("no slot Gate-A receipt envelope for %s", b.ActuatorID)
	}
	if _, dup := m.got[b.ActuatorID]; dup {
		return fmt.Errorf("member %s attested twice", b.ActuatorID)
	}
	sum := sha256.Sum256(r)
	if got := hex.EncodeToString(sum[:]); got != b.ReceiptSHA256 {
		return fmt.Errorf("slot Gate-A receipt sha256 %s of %s is not the context's pinned %s", got, b.ActuatorID, b.ReceiptSHA256)
	}
	m.got[b.ActuatorID] = b

	return nil
}
