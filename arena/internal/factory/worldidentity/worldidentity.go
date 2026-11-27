// Package worldidentity is the deterministic world identity of a
// D9_MULTISEED_PILOT_V1 slot: a pure function from
//
//	(authority SHA-256, generator SHA, epoch, slot, seed)
//
// to the world's identity record (world bundle SHA-256 and topology
// fingerprints exactly as production.WorldJudge and factory.FingerprintTopology
// compute them). It opens no file, reads no ledger and no outcome, and calls
// no cluster: the world is generated in process by worldgen.
//
// The identity deliberately carries neither episode mode nor fault family
// (evaluator truth); the world-group split key (E7) is WorldBundleSHA256.
package worldidentity

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Schema identifies an identity record.
const Schema = "arena.factory.world-identity.v1"

// ErrRefused reports an input that has no pilot world identity (fail closed).
var ErrRefused = errors.New("worldidentity: refused")

var gitSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Input is everything an identity is a function of (with the sealed
// authority whose SHA-256 it names).
type Input struct {
	AuthoritySHA256 string `json:"production_authority_sha256"`
	GeneratorSHA    string `json:"generator_sha"`
	Epoch           int64  `json:"epoch"`
	Slot            int    `json:"slot"`
	Seed            int64  `json:"seed"`
}

// Identity is one slot world's identity record.
type Identity struct {
	Schema                        string `json:"schema"`
	CampaignID                    string `json:"campaign_id"`
	SelectorVersion               string `json:"selector_version"`
	AuthoritySHA256               string `json:"production_authority_sha256"`
	GeneratorSHA                  string `json:"generator_sha"`
	Epoch                         int64  `json:"epoch"`
	Slot                          int    `json:"slot"`
	Sequence                      int64  `json:"sequence"`
	ProductionID                  string `json:"production_id"`
	Seed                          int64  `json:"seed"`
	Regime                        string `json:"regime"`
	LoadProfile                   string `json:"load_profile"`
	CandidateID                   string `json:"candidate_id"`
	EpisodeID                     string `json:"episode_id"`
	WorldBundleSHA256             string `json:"world_bundle_sha256"`
	WorldJSONSHA256               string `json:"world_json_sha256"`
	ExactTopologyFingerprint      string `json:"exact_topology_fingerprint"`
	NormalizedTopologyFingerprint string `json:"normalized_topology_fingerprint"`
	WeisfeilerLehmanSHA256        string `json:"weisfeiler_lehman_sha256"`
	// GroupKey is the world-group split key (E7) = WorldBundleSHA256.
	GroupKey       string                      `json:"group_key"`
	Fingerprint    factory.TopologyFingerprint `json:"fingerprint"`
	IdentitySHA256 string                      `json:"identity_sha256"`
}

// Compute returns the identity of the pilot world at (epoch, slot, seed)
// under the sealed authority s, for the build generatorSHA.
func Compute(s production.PilotSealed, in Input) (Identity, error) {
	id, _, err := ComputeWithBundle(s, in)

	return id, err
}

// ComputeWithBundle is Compute plus the generated bundle (for offline
// independent re-hashing of its files). It writes nothing.
func ComputeWithBundle(s production.PilotSealed, in Input) (Identity, worldgen.Bundle, error) {
	refuse := func(format string, args ...any) (Identity, worldgen.Bundle, error) {
		return Identity{}, worldgen.Bundle{}, fmt.Errorf("%w: %s", ErrRefused, fmt.Sprintf(format, args...))
	}
	sum := sha256.Sum256(s.Raw)
	if hex.EncodeToString(sum[:]) != s.SHA256 || s.SHA256 != in.AuthoritySHA256 {
		return refuse("authority %s is not the sealed authority %s", in.AuthoritySHA256, s.SHA256)
	}
	a := s.Authority
	if err := a.Validate(); err != nil {
		return Identity{}, worldgen.Bundle{}, err
	}
	if !gitSHA.MatchString(in.GeneratorSHA) {
		return refuse("generator sha %q", in.GeneratorSHA)
	}
	tpl, err := a.Template(in.Epoch)
	if err != nil {
		return refuse("%v", err)
	}
	if in.Slot < 0 || in.Slot >= len(tpl) {
		return refuse("slot %d not in the %d-slot template", in.Slot, len(tpl))
	}
	if d := a.CaseSeedDomain(); !d.Contains(in.Seed) {
		return refuse("seed %d outside the pilot domain [%d,%d)", in.Seed, d.Start, d.Start+d.Size)
	}
	for _, r := range a.ForbiddenSeedRanges {
		if in.Seed >= r.Start && in.Seed < r.End {
			return refuse("seed %d in forbidden range [%d,%d) (%s)", in.Seed, r.Start, r.End, r.Basis)
		}
	}
	for _, x := range a.ExcludedSeeds {
		if x == in.Seed {
			return refuse("seed %d is excluded", in.Seed)
		}
	}
	t := tpl[in.Slot]
	rt := production.Runtime{GeneratorSHA: in.GeneratorSHA}
	b, err := worldgen.Generate(production.GenerationInput(a.JudgeAuthority(), rt, t.Regime, in.Seed, t.LoadProfile))
	if err != nil {
		return Identity{}, worldgen.Bundle{}, fmt.Errorf("worldidentity: generate %s seed %d: %w", t.Regime, in.Seed, err)
	}
	fp, err := factory.FingerprintTopology(b.World)
	if err != nil {
		return Identity{}, worldgen.Bundle{}, err
	}
	cid, eid, _ := production.PilotCandidateKeys(a, rt, t.Sequence, t.Regime, in.Seed, t.LoadProfile)
	wj := sha256.Sum256(b.Files["world.json"])
	id := Identity{
		Schema: Schema, CampaignID: a.CampaignID, SelectorVersion: a.SelectorVersion, AuthoritySHA256: s.SHA256, GeneratorSHA: in.GeneratorSHA,
		Epoch: in.Epoch, Slot: in.Slot, Sequence: t.Sequence, ProductionID: production.ProductionID(t.Sequence), Seed: in.Seed,
		Regime: t.Regime, LoadProfile: t.LoadProfile, CandidateID: cid, EpisodeID: eid,
		WorldBundleSHA256: b.WorldBundleSHA256, WorldJSONSHA256: hex.EncodeToString(wj[:]),
		ExactTopologyFingerprint: fp.ExactTopologyFingerprint, NormalizedTopologyFingerprint: fp.NormalizedTopologyFingerprint,
		WeisfeilerLehmanSHA256: fp.Features.WeisfeilerLehmanSHA, GroupKey: b.WorldBundleSHA256, Fingerprint: fp,
	}
	id.IdentitySHA256, err = Digest(id)
	if err != nil {
		return Identity{}, worldgen.Bundle{}, err
	}

	return id, b, nil
}

// Digest is the SHA-256 of the record's canonical JSON with IdentitySHA256
// empty.
func Digest(id Identity) (string, error) {
	id.IdentitySHA256 = ""
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(id); err != nil {
		return "", err
	}
	sum := sha256.Sum256(buf.Bytes())

	return hex.EncodeToString(sum[:]), nil
}

// Verify recomputes an identity from its own inputs and refuses any field
// that differs.
func Verify(s production.PilotSealed, id Identity) error {
	got, err := Compute(s, Input{AuthoritySHA256: id.AuthoritySHA256, GeneratorSHA: id.GeneratorSHA, Epoch: id.Epoch, Slot: id.Slot, Seed: id.Seed})
	if err != nil {
		return err
	}
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(id)
	if !bytes.Equal(a, b) {
		return fmt.Errorf("%w: identity of %s seed %d does not reproduce", ErrRefused, id.ProductionID, id.Seed)
	}

	return nil
}
