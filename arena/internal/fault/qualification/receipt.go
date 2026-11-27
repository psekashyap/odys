// Package qualification is the Gate A -> Gate B handoff: the local receipts
// that record successful real exact-ID qualifications, and the one place that
// turns them into QUALIFIED registrations for normal episode admission.
//
//	exact-ID Gate A run (actuator.Qualify via live.RecordQualification)
//	  -> actuator.Attestation (only a passed harness run constructs one)
//	  -> Issue -> Receipt bound to build + environment identity
//	  -> Store (one durable file per actuator)
//	  -> NewEpisodeRegistry: QUALIFIED only for a receipt that re-validates
//	     against the current definitions, build and environment
//
// A receipt names nothing it did not observe. It holds no credential, DSN,
// connection string, Secret value or token: identities are opaque refs,
// numeric params, hex digests and a kubectl context name.
//
// Receipts are integrity-checked, not signed: the loader re-derives every
// check from the file (canonical encoding, the full six-step evidence trail,
// the current actuator definition, the binding), so naming an actuator is
// never enough, but a local writer able to forge a complete evidence trail
// for this exact build and cluster is outside this package's threat model.
package qualification

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault"
	"github.com/psekashyap/odys/arena/internal/fault/actuator"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
)

// ReceiptSchema identifies the receipt encoding.
const ReceiptSchema = "arena.fault.qualification.receipt.v1"

// ResultQualified is the only result a receipt can carry. Failed and
// unverifiable runs produce no receipt at all.
const ResultQualified = "QUALIFIED"

var (
	ErrInvalidReceipt     = errors.New("qualification: invalid receipt")
	ErrNotQualifiable     = errors.New("qualification: actuator cannot be qualified by receipt")
	ErrBindingMismatch    = errors.New("qualification: receipt is bound to a different build or environment")
	ErrConflictingReceipt = errors.New("qualification: a different receipt is already recorded for this actuator")
	ErrNotIssued          = errors.New("qualification: receipt was not issued from a qualification run")
)

// BuildIdentity is the frozen identity of the binary that ran the
// qualification. Gate B must run the same binary.
type BuildIdentity struct {
	ExecutableSHA256 string `json:"executable_sha256"`
	GoVersion        string `json:"go_version"`
	VCSRevision      string `json:"vcs_revision"`
	VCSModified      bool   `json:"vcs_modified"`
}

// EnvironmentIdentity is the qualification world: the explicit kubectl
// context and the cluster's own identity (the kube-system namespace UID).
type EnvironmentIdentity struct {
	KubeContext string `json:"kube_context"`
	ClusterUID  string `json:"cluster_uid"`
}

// Binding is what a receipt is valid for.
type Binding struct {
	Build       BuildIdentity       `json:"build"`
	Environment EnvironmentIdentity `json:"environment"`
}

var (
	hex64Pattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	revisionPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})?$`)
	goVersion       = regexp.MustCompile(`^go[0-9][0-9A-Za-z.+-]{0,31}$`)
	contextPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,127}$`)
	uidPattern      = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

func (b Binding) Validate() error {
	bad := func(what string) error { return fmt.Errorf("%w: binding %s", ErrInvalidReceipt, what) }
	switch {
	case !hex64Pattern.MatchString(b.Build.ExecutableSHA256):
		return bad("executable sha256")
	case !goVersion.MatchString(b.Build.GoVersion):
		return bad("go version")
	case !revisionPattern.MatchString(b.Build.VCSRevision):
		return bad("vcs revision")
	case !contextPattern.MatchString(b.Environment.KubeContext) || provider.ContainsSecretMarker(b.Environment.KubeContext):
		return bad("kube context")
	case !uidPattern.MatchString(b.Environment.ClusterUID):
		return bad("cluster uid")
	}

	return nil
}

// Receipt is one recorded successful exact-ID qualification. Its fields are
// unexported: a Receipt is obtained only from Issue (a passed attestation) or
// from Store.Load (a file that re-validated).
type Receipt struct {
	w      wireReceipt
	issued bool
}

func (r Receipt) ActuatorID() string { return r.w.ActuatorID }
func (r Receipt) Binding() Binding   { return r.w.Binding }
func (r Receipt) IssuedAt() time.Time {
	return r.w.IssuedAt
}

// Canonical is the exact persisted encoding.
func (r Receipt) Canonical() ([]byte, error) { return canonical(r.w) }

// ValidateReceipt checks original credential bytes using the same contracts as
// Store.Load. Evidence projections are never executable credentials.
func ValidateReceipt(data []byte, id string, expect Binding) (Receipt, error) {
	if err := expect.Validate(); err != nil {
		return Receipt{}, err
	}
	w, err := decode(data)
	if err != nil {
		return Receipt{}, err
	}
	if w.ActuatorID != id {
		return Receipt{}, fmt.Errorf("%w: expected %s, receipt names %s", ErrInvalidReceipt, id, w.ActuatorID)
	}
	if err := check(w); err != nil {
		return Receipt{}, err
	}
	if w.Binding != expect {
		return Receipt{}, ErrBindingMismatch
	}
	return Receipt{w: w, issued: true}, nil
}

type wireReceipt struct {
	Schema           string        `json:"schema"`
	ActuatorID       string        `json:"actuator_id"`
	Result           string        `json:"result"`
	ProviderKind     provider.Kind `json:"provider_kind"`
	Operation        string        `json:"operation"`
	RecoveryMode     string        `json:"recovery_mode"`
	DefinitionSHA256 string        `json:"definition_sha256"`
	TargetRef        provider.Ref  `json:"target_ref"`
	EpisodeID        string        `json:"qualification_episode_id"`
	Params           []wireParam   `json:"params"`
	Steps            []wireStep    `json:"steps"`
	Binding          Binding       `json:"binding"`
	IssuedAt         time.Time     `json:"issued_at"`
}

type wireParam struct {
	Name  string `json:"name"`
	Value int64  `json:"value"`
}

type wireStep struct {
	Name     string        `json:"name"`
	Status   string        `json:"status"`
	Evidence *wireEvidence `json:"evidence"`
}

type wireEvidence struct {
	Kind           string            `json:"kind"`
	FaultID        string            `json:"fault_id"`
	IdempotencyKey string            `json:"idempotency_key"`
	ObservedAt     time.Time         `json:"observed_at"`
	WindowStart    time.Time         `json:"window_start"`
	WindowEnd      time.Time         `json:"window_end"`
	Observations   []wireObservation `json:"observations"`
}

type wireObservation struct {
	Signal string `json:"signal"`
	Value  int64  `json:"value"`
	Unit   string `json:"unit"`
}

// requiredSteps is the only passing trail: every contract step, in order,
// with its passing status and, where the step observes, its evidence kind.
var requiredSteps = []struct {
	name, status string
	evidence     fault.EvidenceKind
}{
	{actuator.StepPrepare, "OK", ""},
	{actuator.StepInject, string(episode.ActuationApplied), ""},
	{actuator.StepObserveActuation, string(episode.ActuationApplied), fault.EvidenceActuation},
	{actuator.StepObserveEffect, string(episode.EffectObserved), fault.EvidenceEffect},
	{actuator.StepRecover, "OK", ""},
	{actuator.StepVerifyRecovery, string(episode.RecoveryRecovered), fault.EvidenceRecovery},
}

// Issue records a passed exact-ID run as a receipt bound to b. It is reached
// only from the Gate A qualification path with the harness's own
// attestation; an attestation cannot be built by naming an actuator.
func Issue(att actuator.Attestation, b Binding, issuedAt time.Time) (Receipt, error) {
	if !att.Valid() {
		return Receipt{}, fmt.Errorf("%w: no attestation of a passed exact-ID run", ErrNotIssued)
	}
	params := make([]wireParam, 0)
	for k, v := range att.Params() {
		params = append(params, wireParam{Name: k, Value: v})
	}
	sort.Slice(params, func(i, j int) bool { return params[i].Name < params[j].Name })
	w := wireReceipt{
		Schema: ReceiptSchema, ActuatorID: att.ActuatorID(), Result: ResultQualified,
		ProviderKind: att.Provider(), Operation: string(att.Operation()), RecoveryMode: string(att.RecoveryMode()),
		DefinitionSHA256: att.DefinitionSHA256(), TargetRef: att.TargetRef(), EpisodeID: att.EpisodeID(),
		Params: params, Binding: b, IssuedAt: issuedAt.UTC(),
	}
	for _, s := range att.Steps() {
		ws := wireStep{Name: s.Name, Status: s.Status}
		if ev := s.Evidence; ev != nil {
			we := &wireEvidence{Kind: string(ev.Kind), FaultID: ev.FaultID, IdempotencyKey: string(ev.IdempotencyKey),
				ObservedAt: ev.ObservedAt.UTC(), WindowStart: ev.Window.Start.UTC(), WindowEnd: ev.Window.End.UTC(),
				Observations: []wireObservation{}}
			if ev.Window.Start.IsZero() {
				we.WindowStart, we.WindowEnd = time.Time{}, time.Time{}
			}
			for _, o := range ev.Observations {
				we.Observations = append(we.Observations, wireObservation{Signal: o.Signal, Value: o.Value, Unit: string(o.Unit)})
			}
			ws.Evidence = we
		}
		w.Steps = append(w.Steps, ws)
	}
	if err := check(w); err != nil {
		return Receipt{}, err
	}

	return Receipt{w: w, issued: true}, nil
}

// check validates a receipt against the current source: F1-F6 or a provider
// actuator, the
// current definition of that exact actuator, the full passing evidence trail
// and a well-formed binding.
func check(w wireReceipt) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s: %s", ErrInvalidReceipt, w.ActuatorID, fmt.Sprintf(format, args...))
	}
	if w.Schema != ReceiptSchema {
		return bad("schema %q", w.Schema)
	}
	def, digest, ok := actuator.ReceiptDefinitionSHA256(w.ActuatorID)
	if !ok {
		return fmt.Errorf("%w: %q is not a qualifiable actuator", ErrNotQualifiable, w.ActuatorID)
	}
	if w.Result != ResultQualified {
		return bad("result %q", w.Result)
	}
	if w.DefinitionSHA256 != digest || w.ProviderKind != def.Requirements.Provider ||
		w.Operation != string(def.Requirements.Operation) || w.RecoveryMode != string(def.RecoveryMode) {
		return bad("does not match the current actuator definition")
	}
	if err := provider.ValidateRef(w.TargetRef); err != nil {
		return bad("target ref: %v", err)
	}
	if !episode.ValidFaultID(w.ActuatorID) || w.EpisodeID == "" {
		return bad("identity")
	}
	params := map[string]int64{}
	for i, p := range w.Params {
		if i > 0 && w.Params[i-1].Name >= p.Name {
			return bad("params not canonical")
		}
		params[p.Name] = p.Value
	}
	if err := provider.ValidateParams(params); err != nil || len(params) != len(def.Requirements.Params) {
		return bad("params")
	}
	for n, b := range def.Requirements.Params {
		if v, ok := params[n]; !ok || v < b.Min || v > b.Max {
			return bad("param %q outside its declared bound", n)
		}
	}
	if len(w.Steps) != len(requiredSteps) {
		return bad("%d step(s), a passing run has %d", len(w.Steps), len(requiredSteps))
	}
	key := fault.IdempotencyKeyFor(w.EpisodeID, w.ActuatorID)
	for i, want := range requiredSteps {
		s := w.Steps[i]
		if s.Name != want.name || s.Status != want.status {
			return bad("step %d is %s/%s, a passing run has %s/%s", i, s.Name, s.Status, want.name, want.status)
		}
		if (want.evidence == "") != (s.Evidence == nil) {
			return bad("step %s evidence presence", s.Name)
		}
		if s.Evidence == nil {
			continue
		}
		ev := fault.Evidence{
			Kind: fault.EvidenceKind(s.Evidence.Kind), FaultID: s.Evidence.FaultID,
			IdempotencyKey: provider.MutationKey(s.Evidence.IdempotencyKey), ObservedAt: s.Evidence.ObservedAt,
			Window: fault.ObservationWindow{Start: s.Evidence.WindowStart, End: s.Evidence.WindowEnd},
		}
		for _, o := range s.Evidence.Observations {
			ev.Observations = append(ev.Observations, fault.Observation{Signal: o.Signal, Value: o.Value, Unit: fault.Unit(o.Unit)})
		}
		if ev.Kind != want.evidence || ev.FaultID != w.ActuatorID || ev.IdempotencyKey != key {
			return bad("step %s evidence is not this run's", s.Name)
		}
		if err := ev.Validate(); err != nil {
			return bad("step %s evidence: %v", s.Name, err)
		}
	}
	if err := w.Binding.Validate(); err != nil {
		return err
	}
	if w.IssuedAt.IsZero() {
		return bad("issued_at")
	}

	return nil
}

func canonical(w wireReceipt) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(w); err != nil {
		return nil, err
	}

	return buf.Bytes(), nil
}

// decode strictly parses one receipt file and requires it to be in its
// canonical encoding, so any hand edit is visible.
func decode(data []byte) (wireReceipt, error) {
	var w wireReceipt
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return wireReceipt{}, fmt.Errorf("%w: %v", ErrInvalidReceipt, err)
	}
	if dec.More() {
		return wireReceipt{}, fmt.Errorf("%w: trailing content", ErrInvalidReceipt)
	}
	c, err := canonical(w)
	if err != nil || !bytes.Equal(c, data) {
		return wireReceipt{}, fmt.Errorf("%w: not the canonical receipt encoding", ErrInvalidReceipt)
	}

	return w, nil
}
