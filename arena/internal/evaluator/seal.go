package evaluator

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/episode"
	"github.com/psekashyap/odys/arena/internal/fault/controlstate"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/trafficprofile"
)

// sealDomain separates the truth digest from every other SHA-256 in the
// system (world bundle, archive sidecar, ...).
const sealDomain = "arena.evaluator.truth.seal.v1\x00"

const sealPrefix = "sha256:"

var (
	ErrSealMismatch     = errors.New("evaluator: truth seal mismatch")
	ErrNonCanonical     = errors.New("evaluator: truth bytes are not canonical")
	ErrInvalidTruthSeal = errors.New("evaluator: invalid truth seal")
)

// TruthSeal is an opaque integrity value over the canonical truth bytes:
// SHA-256(sealDomain || canonical). It is deterministic (same semantic truth,
// same seal) and carries no truth field. It is an integrity and
// reproducibility value, not a hiding commitment: like the truth payload it
// stays evaluator-side and is not part of BrainView or normal telemetry.
type TruthSeal struct {
	digest [sha256.Size]byte
	set    bool
}

func (s TruthSeal) IsZero() bool { return !s.set }

func (s TruthSeal) String() string {
	if !s.set {
		return ""
	}

	return sealPrefix + hex.EncodeToString(s.digest[:])
}

func (s TruthSeal) Equal(o TruthSeal) bool {
	return s.set && o.set && subtle.ConstantTimeCompare(s.digest[:], o.digest[:]) == 1
}

func (s TruthSeal) MarshalText() ([]byte, error) {
	if !s.set {
		return nil, ErrInvalidTruthSeal
	}

	return []byte(s.String()), nil
}

func (s *TruthSeal) UnmarshalText(b []byte) error {
	parsed, err := ParseTruthSeal(string(b))
	if err != nil {
		return err
	}
	*s = parsed

	return nil
}

func ParseTruthSeal(v string) (TruthSeal, error) {
	h, ok := strings.CutPrefix(v, sealPrefix)
	if !ok || !sha256HexPattern.MatchString(h) {
		return TruthSeal{}, ErrInvalidTruthSeal
	}
	var s TruthSeal
	if _, err := hex.Decode(s.digest[:], []byte(h)); err != nil {
		return TruthSeal{}, ErrInvalidTruthSeal
	}
	s.set = true

	return s, nil
}

func sealOf(canonical []byte) TruthSeal {
	h := sha256.New()
	h.Write([]byte(sealDomain))
	h.Write(canonical)
	var s TruthSeal
	copy(s.digest[:], h.Sum(nil))
	s.set = true

	return s
}

// SealedTruth is an EvaluatorTruth fixed at TRUTH_SEALED together with its
// canonical bytes and seal. Episode-store archive finalization persists Canonical()
// and Seal() and re-checks them with VerifySealedTruth; it never re-derives
// the truth from anything else.
type SealedTruth struct {
	truth     EvaluatorTruth
	canonical []byte
	seal      TruthSeal
}

// Seal validates, canonicalizes and seals a truth.
func Seal(t EvaluatorTruth) (SealedTruth, error) {
	t = t.normalized()
	if err := t.Validate(); err != nil {
		return SealedTruth{}, err
	}
	canonical, err := canonicalBytes(t)
	if err != nil {
		return SealedTruth{}, err
	}

	return SealedTruth{truth: t.normalized(), canonical: canonical, seal: sealOf(canonical)}, nil
}

func (s SealedTruth) Seal() TruthSeal { return s.seal }

// Canonical returns a copy of the canonical truth bytes.
func (s SealedTruth) Canonical() []byte { return append([]byte(nil), s.canonical...) }

// Truth returns a deep copy of the sealed truth.
func (s SealedTruth) Truth() EvaluatorTruth { return s.truth.normalized() }

// VerifySealedTruth decodes persisted canonical bytes strictly, checks they
// are exactly the canonical form of a valid truth and that they match the
// expected seal.
func VerifySealedTruth(canonical []byte, want TruthSeal) (SealedTruth, error) {
	if want.IsZero() {
		return SealedTruth{}, ErrInvalidTruthSeal
	}
	dec := json.NewDecoder(bytes.NewReader(canonical))
	dec.DisallowUnknownFields()
	var c canonicalTruth
	if err := dec.Decode(&c); err != nil {
		return SealedTruth{}, fmt.Errorf("%w: %v", ErrNonCanonical, err)
	}
	if dec.More() {
		return SealedTruth{}, ErrNonCanonical
	}
	if c.SchemaVersion != TruthSchemaVersion {
		return SealedTruth{}, fmt.Errorf("%w: schema %q", ErrNonCanonical, c.SchemaVersion)
	}

	sealed, err := Seal(c.truth())
	if err != nil {
		return SealedTruth{}, err
	}
	if !bytes.Equal(sealed.canonical, canonical) {
		return SealedTruth{}, ErrNonCanonical
	}
	if !sealed.seal.Equal(want) {
		return SealedTruth{}, ErrSealMismatch
	}

	return sealed, nil
}

// canonicalTruth is the explicit wire form. Field order is fixed by the
// struct, durations are integer nanoseconds, there are no maps and no
// runtime timestamps.
type canonicalTruth struct {
	SchemaVersion       string                 `json:"schema_version"`
	EpisodeID           string                 `json:"episode_id"`
	PlanID              string                 `json:"plan_id"`
	Arm                 string                 `json:"arm"`
	Variant             string                 `json:"variant"`
	Traffic             canonicalTraffic       `json:"traffic"`
	ObservationWindowNS int64                  `json:"observation_window_ns"`
	Relationship        string                 `json:"relationship"`
	Faults              []canonicalFault       `json:"faults"`
	Seeds               canonicalSeeds         `json:"seeds"`
	World               canonicalWorld         `json:"world"`
	SlotMappings        []canonicalSlotMapping `json:"slot_mappings"`
}

type canonicalTraffic struct {
	Kind            string  `json:"kind"`
	BaseRPS         float64 `json:"base_rps"`
	PeakRPS         float64 `json:"peak_rps"`
	BurstDurationNS int64   `json:"burst_duration_ns"`
	BurstPeriodNS   int64   `json:"burst_period_ns"`
	RampDurationNS  int64   `json:"ramp_duration_ns"`
}

type canonicalFault struct {
	FaultID      string           `json:"fault_id"`
	OffsetNS     int64            `json:"offset_ns"`
	TTLNS        int64            `json:"ttl_ns"`
	Expected     string           `json:"expected"`
	Target       canonicalTarget  `json:"target"`
	RecoveryMode string           `json:"recovery_mode"`
	Params       []canonicalParam `json:"params"`
}

type canonicalTarget struct {
	Service      string `json:"service"`
	Slot         string `json:"slot"`
	ProviderKind string `json:"provider_kind"`
	ProviderRef  string `json:"provider_ref"`
}

type canonicalParam struct {
	Name  string `json:"name"`
	Value int64  `json:"value"`
}

type canonicalSeeds struct {
	World   int64 `json:"world"`
	Episode int64 `json:"episode"`
}

type canonicalWorld struct {
	WorldBundleSHA256 string `json:"world_bundle_sha256"`
	WorldTruthSHA256  string `json:"world_truth_sha256"`
	GeneratorSHA      string `json:"generator_sha"`
}

type canonicalSlotMapping struct {
	Service string                 `json:"service"`
	Slots   []canonicalSlotBinding `json:"slots"`
}

type canonicalSlotBinding struct {
	Slot    string   `json:"slot"`
	Targets []string `json:"targets"`
}

func canonicalBytes(t EvaluatorTruth) ([]byte, error) {
	c := canonicalTruth{
		SchemaVersion: TruthSchemaVersion,
		EpisodeID:     t.EpisodeID,
		PlanID:        t.PlanID,
		Arm:           string(t.Arm),
		Variant:       string(t.Variant),
		Traffic: canonicalTraffic{
			Kind:            string(t.Traffic.Kind),
			BaseRPS:         t.Traffic.BaseRPS,
			PeakRPS:         t.Traffic.PeakRPS,
			BurstDurationNS: int64(t.Traffic.BurstDuration),
			BurstPeriodNS:   int64(t.Traffic.BurstPeriod),
			RampDurationNS:  int64(t.Traffic.RampDuration),
		},
		ObservationWindowNS: int64(t.ObservationWindow),
		Relationship:        string(t.Relationship),
		Faults:              []canonicalFault{},
		Seeds:               canonicalSeeds{World: t.Seeds.World, Episode: t.Seeds.Episode},
		World: canonicalWorld{
			WorldBundleSHA256: t.World.WorldBundleSHA256,
			WorldTruthSHA256:  t.World.WorldTruthSHA256,
			GeneratorSHA:      t.World.GeneratorSHA,
		},
		SlotMappings: []canonicalSlotMapping{},
	}
	for _, f := range t.Faults {
		cf := canonicalFault{
			FaultID:  f.FaultID,
			OffsetNS: int64(f.Offset),
			TTLNS:    int64(f.TTL),
			Expected: string(f.Expected),
			Target: canonicalTarget{
				Service:      f.Target.Service,
				Slot:         f.Target.Slot,
				ProviderKind: string(f.Target.ProviderKind),
				ProviderRef:  string(f.Target.ProviderRef),
			},
			RecoveryMode: string(f.RecoveryMode),
			Params:       []canonicalParam{},
		}
		for _, p := range f.Params {
			cf.Params = append(cf.Params, canonicalParam{Name: p.Name, Value: p.Value})
		}
		c.Faults = append(c.Faults, cf)
	}
	for _, m := range t.SlotMappings {
		cm := canonicalSlotMapping{Service: m.Service, Slots: []canonicalSlotBinding{}}
		for _, s := range m.Slots {
			cm.Slots = append(cm.Slots, canonicalSlotBinding{Slot: s.Slot, Targets: append([]string{}, s.Targets...)})
		}
		c.SlotMappings = append(c.SlotMappings, cm)
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(c); err != nil {
		return nil, err
	}

	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func (c canonicalTruth) truth() EvaluatorTruth {
	t := EvaluatorTruth{
		EpisodeID: c.EpisodeID,
		PlanID:    c.PlanID,
		Arm:       episode.EpisodeArm(c.Arm),
		Variant:   episode.HealthyVariant(c.Variant),
		Traffic: trafficprofile.Profile{
			Kind:          trafficprofile.Kind(c.Traffic.Kind),
			BaseRPS:       c.Traffic.BaseRPS,
			PeakRPS:       c.Traffic.PeakRPS,
			BurstDuration: time.Duration(c.Traffic.BurstDurationNS),
			BurstPeriod:   time.Duration(c.Traffic.BurstPeriodNS),
			RampDuration:  time.Duration(c.Traffic.RampDurationNS),
		},
		ObservationWindow: time.Duration(c.ObservationWindowNS),
		Relationship:      episode.CompoundRelationship(c.Relationship),
		Seeds:             Seeds{World: c.Seeds.World, Episode: c.Seeds.Episode},
		World: WorldIdentity{
			WorldBundleSHA256: c.World.WorldBundleSHA256,
			WorldTruthSHA256:  c.World.WorldTruthSHA256,
			GeneratorSHA:      c.World.GeneratorSHA,
		},
	}
	for _, f := range c.Faults {
		ft := FaultTruth{
			FaultID:  f.FaultID,
			Offset:   time.Duration(f.OffsetNS),
			TTL:      time.Duration(f.TTLNS),
			Expected: episode.ExpectedEffect(f.Expected),
			Target: FaultTarget{
				Service:      f.Target.Service,
				Slot:         f.Target.Slot,
				ProviderKind: provider.Kind(f.Target.ProviderKind),
				ProviderRef:  provider.Ref(f.Target.ProviderRef),
			},
			RecoveryMode: controlstate.RecoveryMode(f.RecoveryMode),
		}
		for _, p := range f.Params {
			ft.Params = append(ft.Params, Param{Name: p.Name, Value: p.Value})
		}
		t.Faults = append(t.Faults, ft)
	}
	for _, m := range c.SlotMappings {
		sm := ServiceSlotMapping{Service: m.Service}
		for _, s := range m.Slots {
			sm.Slots = append(sm.Slots, SlotBinding{Slot: s.Slot, Targets: append([]string(nil), s.Targets...)})
		}
		t.SlotMappings = append(t.SlotMappings, sm)
	}

	return t
}
