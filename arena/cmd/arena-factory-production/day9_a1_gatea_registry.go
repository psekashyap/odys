package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/gatea"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

// GateARunConfigSchema names the sealed Gate-A run configuration (D9-010).
const GateARunConfigSchema = "arena.factory.gate-a-run-config.d9.v1"

// GateARunConfig is the sealed (sha256-pinned, human-written) input that
// names the Gate-A attempt registry. The registry root is never an operator
// flag and has no default: a different root is a different sealed input.
type GateARunConfig struct {
	Schema string `json:"schema"`
	// RegistryRoot is gatea.RegistrySpec.Root.
	RegistryRoot string `json:"gate_a_registry_root"`
	// AuthoritySHA256 must equal the ladder plan's authority.
	AuthoritySHA256 string `json:"production_authority_sha256"`
	// StateRoot is the Day 9 state root: the registry must lie strictly
	// inside it (gatea.RootGuard.Within).
	StateRoot string `json:"day9_state_root"`
	// WitnessLedger is the hash-chained ledger directory that records the
	// registry head after every run (the external witness; outside the
	// registry root).
	WitnessLedger string `json:"witness_ledger_dir"`
}

// loadGateARunConfig reads the pinned configuration strictly.
func loadGateARunConfig(path, wantSHA256 string) (GateARunConfig, error) {
	var c GateARunConfig
	if path == "" || wantSHA256 == "" {
		return c, fmt.Errorf("%w: gatea-run needs -registry-config and -registry-config-sha (the registry root is a sealed input)", gatea.ErrRegistryRootUnset)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if s := sha256.Sum256(raw); hex.EncodeToString(s[:]) != wantSHA256 {
		return c, errors.New("gate-a run config sha256 does not match the pin")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return c, errors.New("gate-a run config: trailing data")
	}
	switch {
	case c.Schema != GateARunConfigSchema:
		return c, fmt.Errorf("gate-a run config schema %q", c.Schema)
	case c.RegistryRoot == "" || c.AuthoritySHA256 == "" || c.StateRoot == "" || c.WitnessLedger == "":
		return c, fmt.Errorf("%w: gate-a run config names no registry root, authority, state root or witness ledger", gatea.ErrRegistryRootUnset)
	case !filepath.IsAbs(c.WitnessLedger) || filepath.Clean(c.WitnessLedger) != c.WitnessLedger:
		return c, errors.New("witness ledger dir must be absolute and clean")
	case within(c.WitnessLedger, c.RegistryRoot) || within(c.RegistryRoot, c.WitnessLedger):
		return c, errors.New("the witness ledger must lie outside the registry root (a whole-directory deletion must not take the witness with it)")
	}

	return c, nil
}

func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)

	return err == nil && rel != ".." && (rel == "." || !filepath.IsAbs(rel) && !bytes.HasPrefix([]byte(rel), []byte(".."+string(filepath.Separator))))
}

// openWitness opens (or starts) the witness ledger and returns the last
// recorded head of authority/family (the zero head before the first run).
func openWitness(dir, authority, family string, now time.Time) (*productionrun.Ledger, *gatea.Head, error) {
	l, err := productionrun.OpenLedger(dir, productionrun.ModeLive)
	if err != nil {
		return nil, nil, err
	}
	if l.Segment() == 0 {
		if err := l.OpenSegment(1, now); err != nil {
			return nil, nil, err
		}
	}
	var last *gatea.Head
	for _, e := range l.Entries() {
		if e.Kind != productionrun.KindGateARegistryHead {
			continue
		}
		var r productionrun.GateARegistryHeadRecord
		if err := e.Decode(&r); err != nil {
			return nil, nil, fmt.Errorf("%w: witness record %d: %v", productionrun.ErrLedger, e.Seq, err)
		}
		if r.AuthoritySHA256 == authority && r.Family == family {
			last = &gatea.Head{Sequence: r.Sequence, SHA256: r.HeadSHA256}
		}
	}

	if last == nil {
		// Nothing witnessed yet: expect a registry with no attempt (a zero
		// head). A pre-existing, unwitnessed registry is refused.
		last = &gatea.Head{}
	}

	return l, last, nil
}

// runGateAWitnessed is gatea-run under D9-010: the sealed spec, the Day 9
// root guard and the external head witness.
//
//  1. The registry is opened with ExpectHead = the last witnessed head; a
//     mismatch (an entry or the whole directory deleted or replaced) refuses
//     before any probe, and nothing is recorded.
//  2. gatea.RunLadderOnceAt runs the ladder (durable START consumption, no
//     retry).
//  3. The registry is reopened, and its head is appended to the witness
//     ledger, whether the ladder succeeded or not (a failed ladder still
//     consumed its attempt).
//
// Residual: a writer with the operator's UID can rewrite the witness ledger
// too (it is consistency evidence, not an independent witness).
func runGateAWitnessed(ctx context.Context, cfg GateARunConfig, p gatea.Plan, b gatea.Build, probe gatea.Prober, qualify gatea.Qualifier, cleaner gatea.Cleaner) ([]gatea.RungResult, error) {
	if cfg.AuthoritySHA256 != p.AuthoritySHA256 {
		return nil, fmt.Errorf("%w: plan authority %s is not the sealed run config's %s", gatea.ErrRegistryRootRefused, p.AuthoritySHA256, cfg.AuthoritySHA256)
	}
	guard, err := gatea.DefaultRootGuard()
	if err != nil {
		return nil, err
	}
	guard.Within = cfg.StateRoot
	witness, expect, err := openWitness(cfg.WitnessLedger, p.AuthoritySHA256, p.Family, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	spec := gatea.RegistrySpec{Root: cfg.RegistryRoot, AuthoritySHA256: cfg.AuthoritySHA256, ExpectHead: expect}
	pre, err := gatea.OpenRegistryAt(spec, guard, p, b)
	if err != nil {
		return nil, err
	}
	pre.Close()
	results, runErr := gatea.RunLadderOnceAt(ctx, spec, guard, p, b, probe, qualify, cleaner)
	post, err := gatea.OpenRegistryAt(gatea.RegistrySpec{Root: cfg.RegistryRoot, AuthoritySHA256: cfg.AuthoritySHA256}, guard, p, b)
	if err != nil {
		return results, errors.Join(runErr, fmt.Errorf("registry head not witnessed: %w", err))
	}
	h := post.Head()
	post.Close()
	if _, err := witness.Append(productionrun.KindGateARegistryHead, 0, productionrun.GateARegistryHeadRecord{RegistryRoot: cfg.RegistryRoot,
		AuthoritySHA256: cfg.AuthoritySHA256, Family: p.Family, Sequence: h.Sequence, HeadSHA256: h.SHA256}, time.Now().UTC()); err != nil {
		return results, errors.Join(runErr, fmt.Errorf("registry head not witnessed: %w", err))
	}

	return results, runErr
}
