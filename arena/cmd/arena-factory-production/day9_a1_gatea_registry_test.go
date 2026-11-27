package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/factory/gatea"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
)

func writeRunConfig(t *testing.T, c GateARunConfig, extra string) (string, string) {
	t.Helper()
	raw, _ := json.Marshal(c)
	if extra != "" {
		raw = append(raw[:len(raw)-1], []byte(","+extra+"}")...)
	}
	p := filepath.Join(t.TempDir(), "gate-a-run-config.json")
	if err := os.WriteFile(p, raw, 0o400); err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(raw)

	return p, hex.EncodeToString(s[:])
}

func goodRunConfig(t *testing.T) GateARunConfig {
	state := t.TempDir()
	return GateARunConfig{Schema: GateARunConfigSchema, RegistryRoot: filepath.Join(state, "gate-a-registry"), AuthoritySHA256: strings.Repeat("a", 64),
		StateRoot: state, WitnessLedger: filepath.Join(t.TempDir(), "witness")}
}

// D9-010: the registry root is a sealed, pinned input; never a flag, never
// a default, and the witness lives outside the registry.
func TestDay9A1GateARunConfigIsSealed(t *testing.T) {
	if _, err := loadGateARunConfig("", ""); !errors.Is(err, gatea.ErrRegistryRootUnset) {
		t.Fatalf("unset config: %v", err)
	}
	c := goodRunConfig(t)
	p, sha := writeRunConfig(t, c, "")
	if got, err := loadGateARunConfig(p, sha); err != nil || got != c {
		t.Fatalf("good config: %v %+v", err, got)
	}
	if _, err := loadGateARunConfig(p, strings.Repeat("0", 64)); err == nil {
		t.Fatal("unpinned config accepted")
	}
	pu, su := writeRunConfig(t, c, `"operator_override":"/tmp/x"`)
	if _, err := loadGateARunConfig(pu, su); err == nil {
		t.Fatal("unknown field accepted")
	}
	inside := c
	inside.WitnessLedger = filepath.Join(c.RegistryRoot, "witness")
	pi, si := writeRunConfig(t, inside, "")
	if _, err := loadGateARunConfig(pi, si); err == nil {
		t.Fatal("witness inside the registry root accepted")
	}
	empty := c
	empty.RegistryRoot = ""
	pe, se := writeRunConfig(t, empty, "")
	if _, err := loadGateARunConfig(pe, se); !errors.Is(err, gatea.ErrRegistryRootUnset) {
		t.Fatalf("empty root: %v", err)
	}
}

// The guard is wired with Within = the Day 9 state root: a root outside it,
// a historical-state component, or an authority other than the plan's is
// refused before any registry file, probe or witness record exists.
func TestDay9A1GateARunGuardRefusesBeforeAnything(t *testing.T) {
	for name, mutate := range map[string]func(*GateARunConfig){
		"outside-state-root": func(c *GateARunConfig) { c.RegistryRoot = filepath.Join(t.TempDir(), "elsewhere") },
		"historical-state":   func(c *GateARunConfig) { c.RegistryRoot = filepath.Join(c.StateRoot, "arena-day7-state", "registry") },
		"d7-registry-name": func(c *GateARunConfig) {
			c.RegistryRoot = filepath.Join(c.StateRoot, "factory-v4-gate-a-attempt-registry-v1")
		},
		"authority-mismatch": func(c *GateARunConfig) { c.AuthoritySHA256 = strings.Repeat("b", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			c := goodRunConfig(t)
			mutate(&c)
			p := gatea.Plan{AuthoritySHA256: strings.Repeat("a", 64), Family: "LATENCY_DEGRADATION"}
			_, err := runGateAWitnessed(context.Background(), c, p, gatea.Build{}, nil, nil, nil)
			if !errors.Is(err, gatea.ErrRegistryRootRefused) {
				t.Fatalf("%s accepted: %v", name, err)
			}
			if _, err := os.Stat(c.RegistryRoot); !os.IsNotExist(err) {
				t.Fatalf("%s created the registry root", name)
			}
			if l, err := productionrun.OpenLedger(c.WitnessLedger, productionrun.ModeLive); err == nil && l.Len() > 1 {
				t.Fatalf("%s recorded a witness head", name)
			}
		})
	}
}

// The witness ledger returns the last head of exactly this authority and
// family, and the zero head ("no attempt yet") before the first record.
func TestDay9A1GateARunWitnessRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "witness")
	now := time.Date(2026, 10, 15, 12, 0, 0, 0, time.UTC)
	l, h, err := openWitness(dir, "auth", "LATENCY_DEGRADATION", now)
	if err != nil || h == nil || *h != (gatea.Head{}) {
		t.Fatalf("fresh witness: %v %+v", err, h)
	}
	for _, r := range []productionrun.GateARegistryHeadRecord{
		{AuthoritySHA256: "auth", Family: "LATENCY_DEGRADATION", Sequence: 2, HeadSHA256: "h2"},
		{AuthoritySHA256: "auth", Family: "REDIS_SLOW", Sequence: 9, HeadSHA256: "other"},
		{AuthoritySHA256: "auth", Family: "LATENCY_DEGRADATION", Sequence: 3, HeadSHA256: "h3"},
	} {
		if _, err := l.Append(productionrun.KindGateARegistryHead, 0, r, now); err != nil {
			t.Fatal(err)
		}
	}
	_, h, err = openWitness(dir, "auth", "LATENCY_DEGRADATION", now)
	if err != nil || h == nil || *h != (gatea.Head{Sequence: 3, SHA256: "h3"}) {
		t.Fatalf("witnessed head: %v %+v", err, h)
	}
	// The witness ledger is a ledger: replay accepts its records.
	l2, err := productionrun.OpenLedger(dir, productionrun.ModeLive)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := productionrun.DeriveState(l2.Entries()); err != nil {
		t.Fatalf("witness ledger replay: %v", err)
	}
}
