package productionrun

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
)

// AuthorizationSchema names the production authorization record. It is
// separate from, and refuses, every bounded-campaign authorization.
const AuthorizationSchema = "arena.factory.production-authorization.v2"

// ErrAuthorization reports an unusable or out-of-boundary authorization.
var ErrAuthorization = errors.New("productionrun: authorization refused")

// Binaries pins the build the production runs.
type Binaries struct {
	ArenaGateSHA256       string `json:"arena_gate_sha256"`
	ArenaCtlSHA256        string `json:"arena_ctl_sha256"`
	ArenaProductionSHA256 string `json:"arena_factory_production_sha256"`
}

// Authorization is the one human authorization of a production. It is
// written by a human, never by the controller, and pinned by SHA-256. It
// has no last generation: the production continues until a human STOP, a
// human dataset-sufficiency decision or a hard stop.
type Authorization struct {
	Schema                    string             `json:"schema"`
	Mode                      string             `json:"mode"`
	CampaignID                string             `json:"campaign_id"`
	ProductionAuthoritySHA256 string             `json:"production_authority_sha256"`
	Runtime                   production.Runtime `json:"runtime"`
	Binaries                  Binaries           `json:"binaries"`
	// SealedParametersSHA256 pins the Gate-A sealed fault parameters (the
	// schedules derive from them); GateAReceipts pins the compact evidence
	// projections. QualificationReceipts separately pins original canonical
	// credential bytes. A projection hash never authorizes credential bytes.
	SealedParametersSHA256 string                `json:"sealed_parameters_sha256"`
	GateAReceipts          map[string]string     `json:"gate_a_receipts"`
	QualificationReceipts  map[string]string     `json:"qualification_receipts"`
	EpisodeModes           []factory.EpisodeMode `json:"episode_modes_authorized"`
	FaultFamilies          []string              `json:"fault_families_authorized"`
	// CompoundPairs (C14-COMPOUND, pilot authority revision 4 only) admits
	// the compound slot: exactly production.CompoundPair ("A+B").
	CompoundPairs []string `json:"compound_pairs,omitempty"`
	// ControlledFaultSlotPolicy says what a CONTROLLED_FAULT slot this
	// authorization does not admit does: PAUSE (stop at it) or
	// SKIP_RECORDED (record it skipped and continue).
	ControlledFaultSlotPolicy string    `json:"controlled_fault_slot_policy"`
	CanaryReviewRef           string    `json:"canary_review_ref,omitempty"`
	QualificationMode         string    `json:"qualification_mode"`
	FirstSequence             int64     `json:"first_sequence"`
	AuthorizedBy              string    `json:"authorized_by"`
	AuthorizedAt              time.Time `json:"authorized_at"`
}

// authorizesMode reports whether the authorization names mode.
func (a Authorization) authorizesMode(mode factory.EpisodeMode) bool {
	for _, m := range a.EpisodeModes {
		if m == mode {
			return true
		}
	}

	return false
}

// LoadAuthorization reads a pinned authorization strictly.
func LoadAuthorization(path, wantSHA256 string) (Authorization, string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Authorization{}, "", fmt.Errorf("%w: %v", ErrAuthorization, err)
	}

	return DecodeAuthorization(raw, wantSHA256)
}

// DecodeAuthorization decodes pinned authorization bytes strictly.
func DecodeAuthorization(raw []byte, wantSHA256 string) (Authorization, string, error) {
	sum := sha256.Sum256(raw)
	got := hex.EncodeToString(sum[:])
	if got != wantSHA256 {
		return Authorization{}, "", fmt.Errorf("%w: authorization sha256 %s, pinned %s", ErrAuthorization, got, wantSHA256)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var a Authorization
	if err := dec.Decode(&a); err != nil {
		return Authorization{}, "", fmt.Errorf("%w: %v", ErrAuthorization, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return Authorization{}, "", fmt.Errorf("%w: trailing data", ErrAuthorization)
	}

	return a, got, nil
}

// AuthorizationContext is what an authorization is checked against.
type AuthorizationContext struct {
	Sealed   production.Sealed
	Runtime  production.Runtime
	Params   *production.SealedParametersFile
	Binaries Binaries
	Mode     string
	// SHA256 is the authorization file's digest (refused when it is a
	// historical campaign authorization's).
	SHA256 string
	// D9: the Day 9 pilot. There is no sealed Gate-A parameter file and no
	// global receipt pin: every fault slot is bound by its own Gate-A.
	D9 bool
	// Compound (C14-COMPOUND): the pilot authority is a revision-4
	// compound authority.
	Compound bool
}

// Validate checks an authorization against the sealed authority, the
// running build, the sealed parameters and the ledger-derived state.
func (a Authorization) Validate(c AuthorizationContext, st *State) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrAuthorization, fmt.Sprintf(format, args...))
	}
	au := c.Sealed.Authority
	for _, h := range au.HistoricalRefusals.AuthorizationSHA256s {
		if c.SHA256 == h {
			return bad("authorization %s is a historical bounded-campaign authorization (PILOT_B1/MAIN_B2); it never authorizes production", h)
		}
	}
	for _, id := range au.HistoricalRefusals.CampaignIDs {
		if a.CampaignID == id {
			return bad("campaign %s is a historical bounded campaign; production runs only %s", id, au.CampaignID)
		}
	}
	if a.Schema != AuthorizationSchema || a.Mode != c.Mode {
		return bad("schema %q / mode %q (controller mode %s)", a.Schema, a.Mode, c.Mode)
	}
	if a.CampaignID != au.CampaignID || a.ProductionAuthoritySHA256 != c.Sealed.SHA256 {
		return bad("authorization is for %s/%s, the sealed authority is %s/%s", a.CampaignID, a.ProductionAuthoritySHA256, au.CampaignID, c.Sealed.SHA256)
	}
	if a.Runtime != c.Runtime {
		return bad("runtime %+v is not the running build's %+v", a.Runtime, c.Runtime)
	}
	if a.Binaries != c.Binaries {
		return bad("binaries %+v are not the running build's %+v", a.Binaries, c.Binaries)
	}
	if strings.TrimSpace(a.AuthorizedBy) == "" || a.AuthorizedAt.IsZero() {
		return bad("an authorization names the human who authorized it and when")
	}
	switch {
	case c.D9:
		if a.SealedParametersSHA256 != "" || len(a.GateAReceipts) != 0 || len(a.QualificationReceipts) != 0 || c.Params != nil {
			return bad("a D9 pilot authorization names no sealed Gate-A parameters or receipts (fresh per-slot Gate-A; inherits_gate_a_qualifications=false)")
		}
	case c.Params == nil || a.SealedParametersSHA256 != c.Params.SHA256:
		return bad("sealed Gate-A parameters %q are not the controller's", a.SealedParametersSHA256)
	}
	if a.QualificationMode != string(factory.QualificationNone) {
		return bad("qualification mode %q", a.QualificationMode)
	}
	modes := map[factory.EpisodeMode]bool{}
	for _, m := range a.EpisodeModes {
		if m != factory.EpisodeModeHealthy && m != factory.EpisodeModeControlledFault {
			return bad("episode mode %q", m)
		}
		modes[m] = true
	}
	if !modes[factory.EpisodeModeHealthy] {
		return bad("a production authorization authorizes HEALTHY")
	}
	if a.ControlledFaultSlotPolicy != production.SlotPolicyPause && a.ControlledFaultSlotPolicy != production.SlotPolicySkipRecorded {
		return bad("controlled_fault_slot_policy %q", a.ControlledFaultSlotPolicy)
	}
	if !sort.StringsAreSorted(a.FaultFamilies) {
		return bad("fault families must be sorted")
	}
	if modes[factory.EpisodeModeControlledFault] {
		if len(a.FaultFamilies) == 0 || strings.TrimSpace(a.CanaryReviewRef) == "" {
			return bad("CONTROLLED_FAULT needs its families and the fault-canary review reference")
		}
	} else if len(a.FaultFamilies) != 0 || len(a.GateAReceipts) != 0 || len(a.QualificationReceipts) != 0 {
		return bad("a HEALTHY-only authorization names no fault family or receipt")
	}
	for _, f := range a.FaultFamilies {
		fam, ok := au.Family(f)
		if !ok {
			return bad("family %q is not an admitted wave-1 family", f)
		}
		if c.D9 {
			continue // admitted pilot family; bound per slot by Gate-A
		}
		sealed, ok := c.Params.For(f)
		if !ok {
			return bad("family %s has no sealed Gate-A parameter", f)
		}
		if a.GateAReceipts[fam.ActuatorID] != sealed.ReceiptSHA256 {
			return bad("family %s Gate-A receipt %q is not the sealed calibration's %s", f, a.GateAReceipts[fam.ActuatorID], sealed.ReceiptSHA256)
		}
		pin := a.QualificationReceipts[fam.ActuatorID]
		decoded, err := hex.DecodeString(pin)
		if err != nil || len(decoded) != sha256.Size || pin != strings.ToLower(pin) || pin == sealed.ReceiptSHA256 {
			return bad("family %s needs a distinct canonical qualification receipt sha256", f)
		}
	}
	if err := a.validateCompoundPairs(c); err != nil {
		return err
	}
	if !c.D9 && (len(a.GateAReceipts) != len(a.FaultFamilies) || len(a.QualificationReceipts) != len(a.FaultFamilies)) {
		return bad("receipts %v for families %v", a.GateAReceipts, a.FaultFamilies)
	}
	if st.Aborted {
		return bad("the production is ABORTED (%s); it never resumes under this authority", st.AbortStop.Rule)
	}
	if st.Terminated {
		return bad("the production ended by %s; a new production authority is required", st.TerminalStop.Rule)
	}
	if a.FirstSequence < 1 {
		return bad("first_sequence %d", a.FirstSequence)
	}
	for _, r := range st.Authorizations {
		if r.AuthorizationSHA256 == c.SHA256 {
			return nil // already recorded: re-validating the same record
		}
	}
	if a.FirstSequence != st.NextSequence() {
		return bad("a new authorization starts at the next slot P%06d, not P%06d", st.NextSequence(), a.FirstSequence)
	}

	return nil
}

// validateCompoundPairs (C14-COMPOUND): compound_pairs exists only for a D9
// pilot revision-4 authority, is exactly [production.CompoundPair] and comes
// with exactly the two member families and CONTROLLED_FAULT.
func (a Authorization) validateCompoundPairs(c AuthorizationContext) error {
	if len(a.CompoundPairs) == 0 {
		return nil
	}
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrAuthorization, fmt.Sprintf(format, args...))
	}
	if !c.D9 || !c.Compound {
		return bad("compound_pairs %v on a non-compound authority (only a pilot revision-4 compound authority admits a compound slot)", a.CompoundPairs)
	}
	if len(a.CompoundPairs) != 1 || a.CompoundPairs[0] != production.CompoundPair || !a.authorizesMode(factory.EpisodeModeControlledFault) ||
		len(a.FaultFamilies) != 2 || a.FaultFamilies[0] != production.CompoundFamilyA || a.FaultFamilies[1] != production.CompoundFamilyB {
		return bad("compound_pairs %v / families %v: a compound authorization names exactly [%s] with families [%s %s] and CONTROLLED_FAULT",
			a.CompoundPairs, a.FaultFamilies, production.CompoundPair, production.CompoundFamilyA, production.CompoundFamilyB)
	}

	return nil
}

// admitsSlot reports whether an authorization runs a template slot: a
// compound slot (compoundFamily set) only through its compound_pairs entry
// and both member families; every other slot exactly as admits.
func (r AuthorizedRecord) admitsSlot(mode factory.EpisodeMode, family, compoundFamily string) bool {
	if compoundFamily == "" {
		return r.admits(mode, family)
	}
	pair := false
	for _, p := range r.CompoundPairs {
		pair = pair || p == family+"+"+compoundFamily
	}

	return pair && r.admits(mode, family) && r.admits(mode, compoundFamily)
}

// admits reports whether an authorization runs a slot.
func (r AuthorizedRecord) admits(mode factory.EpisodeMode, family string) bool {
	if mode == factory.EpisodeModeHealthy {
		return true
	}
	ok := false
	for _, m := range r.EpisodeModes {
		ok = ok || m == factory.EpisodeModeControlledFault
	}
	if !ok {
		return false
	}
	for _, f := range r.FaultFamilies {
		if f == family {
			return true
		}
	}

	return false
}
