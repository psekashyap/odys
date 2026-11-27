package c14nr_test

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/psekashyap/odys/arena/internal/dataset"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/factory/d9live"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/productionrun"
	"github.com/psekashyap/odys/arena/internal/factory/qualsup"
	"github.com/psekashyap/odys/arena/internal/factory/slotgatea"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// C14-COMPOUND non-retroactivity (design section 12, T-NR-1/2): every sealed
// C12/C13 input re-derives byte for byte through this tree. Inputs are read
// only: C14_NR_APPROVED is LOCAL-RESEARCH-V1/approved, C14_NR_ROOTS the
// directory of the sealed LOCAL-RESEARCH-V1 case roots. Skipped without them.

func env(t *testing.T) (string, string) {
	t.Helper()
	a, r := os.Getenv("C14_NR_APPROVED"), os.Getenv("C14_NR_ROOTS")
	if a == "" || r == "" {
		t.Skip("C14_NR_APPROVED / C14_NR_ROOTS not set")
	}

	return a, r
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func jsonFiles(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(p, ".json") && info.Size() < 4<<20 {
			out = append(out, p)
		}

		return nil
	})
	sort.Strings(out)

	return out
}

func schemaOf(raw []byte) string {
	var s struct {
		Schema string `json:"schema"`
	}
	_ = json.Unmarshal(raw, &s)

	return s.Schema
}

// sameContent: the C14 types hold exactly the sealed content (no field
// dropped, added or changed).
func sameContent(t *testing.T, name string, raw []byte, v any) {
	t.Helper()
	var want, got any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	enc, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(enc, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Errorf("%s: the C14 decode/encode changes the content", name)
	}
}

type sealedSet struct {
	authorities map[string]production.PilotSealed
	configs     map[string]d9live.RunConfig
	counts      map[string]int
}

func loadApproved(t *testing.T, approved string) sealedSet {
	t.Helper()
	s := sealedSet{authorities: map[string]production.PilotSealed{}, configs: map[string]d9live.RunConfig{}, counts: map[string]int{}}
	for _, p := range jsonFiles(t, approved) {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		switch schemaOf(raw) {
		case production.PilotAuthoritySchema:
			ps, err := production.DecodePilot(raw, production.EmbeddedNovelty)
			if err != nil {
				t.Errorf("%s: sealed authority refused by C14: %v", p, err)
				continue
			}
			a := ps.Authority
			if a.IsCompound() || a.Compound != nil {
				t.Errorf("%s: a sealed authority reads as compound", p)
			}
			for _, sl := range a.Epoch.Slots {
				if sl.CompoundFamily != "" {
					t.Errorf("%s: compound_family on a sealed slot", p)
				}
			}
			if wj := a.WorldJudge(production.Runtime{}); wj.Compound {
				t.Errorf("%s: a sealed authority judges with the compound pair rule", p)
			}
			sameContent(t, p, raw, a)
			s.authorities[ps.SHA256] = ps
			s.counts["authority"]++
		case d9live.RunConfigSchema:
			var c d9live.RunConfig
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&c); err != nil {
				t.Errorf("%s: sealed run configuration refused by C14: %v", p, err)
				continue
			}
			sameContent(t, p, raw, c)
			s.configs[sha(raw)] = c
			s.counts["run_config"]++
		case productionrun.AuthorizationSchema:
			a, _, err := productionrun.DecodeAuthorization(raw, sha(raw))
			if err != nil {
				t.Errorf("%s: sealed authorization refused by C14: %v", p, err)
				continue
			}
			if len(a.CompoundPairs) != 0 {
				t.Errorf("%s: compound_pairs on a sealed authorization", p)
			}
			sameContent(t, p, raw, a)
			s.counts["authorization"]++
		}
	}

	return s
}

// T-NR-1/2 over approved/: authorities, run configurations and
// authorizations.
func TestC14NRApprovedRecords(t *testing.T) {
	approved, _ := env(t)
	s := loadApproved(t, approved)
	t.Logf("sealed records decoded unchanged: %v", s.counts)
	if s.counts["authority"] < 20 || s.counts["run_config"] < 20 || s.counts["authorization"] < 20 {
		t.Fatalf("too few sealed records found: %v", s.counts)
	}
}

type entry struct {
	Kind     string          `json:"kind"`
	Sequence int64           `json:"sequence"`
	Record   json.RawMessage `json:"record"`
}

func ledgerEntries(t *testing.T, root string) []entry {
	t.Helper()
	paths, _ := filepath.Glob(filepath.Join(root, "ledger", "*.jsonl"))
	sort.Strings(paths)
	var out []entry
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<26)
		for sc.Scan() {
			var e entry
			if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
				t.Fatal(err)
			}
			out = append(out, e)
		}
		f.Close()
	}

	return out
}

// reencode decodes a ledger record into its C14 type and requires the
// controller's encoding (json.Marshal) to be the sealed bytes.
func reencode(t *testing.T, name string, e entry) {
	t.Helper()
	var v any
	switch e.Kind {
	case productionrun.KindSlotSelected:
		v = &productionrun.SelectedRecord{}
	case productionrun.KindAuthorized:
		v = &productionrun.AuthorizedRecord{}
	case productionrun.KindPlanned:
		v = &productionrun.PlannedRecord{}
	case productionrun.KindClosed:
		v = &productionrun.ClosedRecord{}
	case productionrun.KindGateAStarted:
		v = &productionrun.GateAStartedRecord{}
	case productionrun.KindGateAVerdict, productionrun.KindGateAAdmitted:
		v = &productionrun.GateAVerdictRecord{}
	case productionrun.KindQuiescence:
		v = &productionrun.QuiescenceRecord{}
	case productionrun.KindPreflightOK, productionrun.KindObservation:
		v = &productionrun.ObservationRecord{}
	case productionrun.KindStart:
		v = &productionrun.StartRecord{}
	case productionrun.KindGateABStarted, productionrun.KindGateABVerdict, productionrun.KindGateABAdmitted:
		t.Errorf("%s: a sealed ledger carries %s", name, e.Kind)
		return
	default:
		return
	}
	if err := json.Unmarshal(e.Record, v); err != nil {
		t.Fatalf("%s %s: %v", name, e.Kind, err)
	}
	got, _ := json.Marshal(v)
	var compact bytes.Buffer
	_ = json.Compact(&compact, e.Record)
	if !bytes.Equal(got, compact.Bytes()) {
		t.Errorf("%s %s P%06d: the C14 record encoding differs:\nsealed %s\nc14    %s", name, e.Kind, e.Sequence, compact.Bytes(), got)
	}
}

// T-NR-1/2 over every sealed root: the ledger replays under the C14 state
// machine and every record re-encodes byte for byte; the sealed schedule
// decodes canonically and re-derives byte for byte with the real judge
// under its sealed runtime; every sealed plan file re-builds byte for byte;
// every dataset manifest validates and re-encodes byte for byte.
func TestC14NRSealedRoots(t *testing.T) {
	approved, roots := env(t)
	set := loadApproved(t, approved)
	dirs, _ := filepath.Glob(filepath.Join(roots, "*"))
	n := map[string]int{}
	for _, root := range dirs {
		name := filepath.Base(root)
		rawB, err := os.ReadFile(filepath.Join(root, "D9-ROOT-BINDING.json"))
		if err != nil {
			continue
		}
		var b d9live.RootBinding
		if err := json.Unmarshal(rawB, &b); err != nil {
			t.Fatal(err)
		}
		ps, ok := set.authorities[b.PilotAuthoritySHA256]
		if !ok {
			t.Errorf("%s: authority %s not among the approved records", name, b.PilotAuthoritySHA256)
			continue
		}
		cfg, cok := set.configs[b.RunConfigSHA256]
		st, _, err := productionrun.Status(root, productionrun.ModeLive)
		if err != nil {
			t.Errorf("%s: the sealed ledger does not replay under C14: %v", name, err)
			continue
		}
		es := ledgerEntries(t, root)
		for _, e := range es {
			reencode(t, name, e)
		}
		n["ledger_entries"] += len(es)
		ep, ok := st.Epochs[1]
		if !ok {
			continue
		}
		schedRaw, err := os.ReadFile(filepath.Join(root, "epochs", "E0001", "SCHEDULE.json"))
		if err != nil || sha(schedRaw) != ep.ScheduleSHA256 {
			t.Errorf("%s: sealed schedule unreadable or not the ledgered one (%v)", name, err)
			continue
		}
		sched, err := production.DecodePilotSchedule(schedRaw, ep.ScheduleSHA256, ps.Authority)
		if err != nil {
			t.Errorf("%s: sealed schedule refused by C14: %v", name, err)
			continue
		}
		// The controller derived the schedule under its run configuration's
		// MinIO image contract (d9live sets it in the process environment;
		// the materialized bundle depends on it).
		contract := ""
		if cok {
			contract = cfg.MinIOImageContract
		}
		t.Setenv(liveworld.EnvMinIOImageContract, contract)
		again, err := production.DerivePilot(production.PilotDeriveInput{Sealed: ps, Runtime: sched.Runtime, Epoch: 1, Judge: ps.Authority.WorldJudge(sched.Runtime)})
		if err != nil {
			t.Errorf("%s: re-derivation: %v", name, err)
			continue
		}
		if raw, s2, _ := again.Encode(); s2 != ep.ScheduleSHA256 || !bytes.Equal(raw, schedRaw) {
			if d := os.Getenv("C14_NR_DEBUG"); d != "" {
				_ = os.WriteFile(filepath.Join(d, name+".rederived.json"), raw, 0o600)
			}
			t.Errorf("%s: the schedule does not re-derive byte for byte (%s, sealed %s)", name, s2, ep.ScheduleSHA256)
		}
		n["schedules"]++
		for seq, g := range st.Gens {
			if g.Planned == nil {
				continue
			}
			sealedTargets, err1 := os.ReadFile(filepath.Join(root, "episodes", production.ProductionID(seq), "plan", "targets.json"))
			sealedCtx, err2 := os.ReadFile(filepath.Join(root, "episodes", production.ProductionID(seq), "plan", "context.json"))
			if err1 != nil || err2 != nil {
				t.Errorf("%s P%06d: sealed plan files: %v %v", name, seq, err1, err2)
				continue
			}
			var c factory.CampaignContext
			if err := json.Unmarshal(sealedCtx, &c); err != nil {
				t.Fatal(err)
			}
			origRoot := strings.TrimSuffix(g.Planned.RunDir, "/episodes/"+production.ProductionID(seq)+"/run")
			pp, err := production.BuildPilotSlotPlan(ps, schedRaw, ep.ScheduleSHA256, production.Layout{Root: origRoot}, seq, c.TopologyReferenceSet)
			if err != nil {
				t.Errorf("%s P%06d: plan: %v", name, seq, err)
				continue
			}
			plan := pp.Plan
			if pp.AwaitingGateA() {
				if g.GateA == nil || c.ControlledFault == nil {
					t.Errorf("%s P%06d: gated plan without a ledgered Gate-A", name, seq)
					continue
				}
				var bd *production.EpisodeBadDeploy
				if cok {
					bd, _ = d9live.EpisodeBadDeploy(cfg)
				}
				if pp.Fault.ActuatorID != "F-BAD-DEPLOY" {
					bd = nil
				}
				p2, err := pp.BindGateA(production.GateAParameters{ReceiptSHA256: c.ControlledFault.SealedParametersSHA256, Params: c.ControlledFault.Params, BadDeploy: bd})
				if err != nil {
					t.Errorf("%s P%06d: bind: %v", name, seq, err)
					continue
				}
				plan = &p2
			}
			if plan == nil || len(plan.Files) != 2 || !bytes.Equal(plan.Files[0].Raw, sealedTargets) || !bytes.Equal(plan.Files[1].Raw, sealedCtx) {
				t.Errorf("%s P%06d: the plan files do not re-build byte for byte", name, seq)
				continue
			}
			n["plans"]++
			// T-NR-6: the admitted slot receipt envelope re-admits with the
			// same verdict against its ledgered binding at the verdict time.
			if g.GateA != nil && cok {
				envRaw, err := os.ReadFile(filepath.Join(root, "episodes", production.ProductionID(seq), "gate-a-receipt-envelope.json"))
				var started productionrun.GateAStartedRecord
				var at time.Time
				for _, e := range st0Entries(t, root) {
					if e.Sequence == seq && e.Kind == productionrun.KindGateAStarted {
						_ = e.Decode(&started)
					}
					if e.Sequence == seq && e.Kind == productionrun.KindGateAVerdict {
						at = e.At
					}
				}
				pol := slotgatea.Policy{MaxAge: time.Duration(cfg.GateAPolicy.MaxAgeSeconds) * time.Second, MaxFutureSkew: time.Duration(cfg.GateAPolicy.MaxFutureSkewSeconds) * time.Second,
					AllowProviderUnverified: cfg.GateAPolicy.AllowProviderUnverified}
				if err != nil {
					t.Errorf("%s P%06d: admitted envelope: %v", name, seq, err)
				} else if v := slotgatea.Admit(envRaw, started.Binding, pol, at); string(v.State) != g.GateA.State || v.ReceiptSHA256 != g.GateA.ReceiptSHA256 {
					t.Errorf("%s P%06d: envelope re-admits %s %s (%v), ledger %s %s", name, seq, v.State, v.ReceiptSHA256, v.Reasons, g.GateA.State, g.GateA.ReceiptSHA256)
				} else {
					n["envelopes"]++
				}
			}
			ms, _ := filepath.Glob(filepath.Join(root, "episodes", production.ProductionID(seq), "run", "dataset", "*.json"))
			for _, mp := range ms {
				raw, _ := os.ReadFile(mp)
				m, err := dataset.Read(mp)
				if err != nil {
					t.Errorf("%s: sealed manifest refused by C14: %v", mp, err)
					continue
				}
				var buf bytes.Buffer
				enc := json.NewEncoder(&buf)
				enc.SetEscapeHTML(false)
				enc.SetIndent("", "  ")
				_ = enc.Encode(m)
				if !bytes.Equal(buf.Bytes(), raw) {
					t.Errorf("%s: the manifest does not re-encode byte for byte", mp)
				}
				if m.Phases != nil && (m.Phases.Compound != nil || m.Phases.CompoundEdges != nil) {
					t.Errorf("%s: compound fields in a sealed manifest", mp)
				}
				n["manifests"]++
			}
		}
		// T-NR-5 (structural): the C14 lr-inspect state of a sealed root
		// carries no compound field (all omitempty), so it encodes as C13's.
		if cs, err := (qualsup.StatusInspector{}).Inspect(root); err != nil {
			t.Errorf("%s: lr-inspect: %v", name, err)
		} else if raw, _ := json.Marshal(cs); bytes.Contains(raw, []byte("compound")) || bytes.Contains(raw, []byte("gate_a_b")) || bytes.Contains(raw, []byte("q01c")) {
			t.Errorf("%s: lr-inspect state carries compound fields", name)
		}
		n["roots"]++
	}
	t.Logf("re-derived byte for byte: %v", n)
	if n["roots"] < 15 || n["schedules"] < 15 || n["plans"] < 20 {
		t.Fatalf("too few sealed roots replayed: %v", n)
	}
}

// st0Entries are the root's ledger entries with their instants.
func st0Entries(t *testing.T, root string) []productionrun.Entry {
	t.Helper()
	_, l, err := productionrun.Status(root, productionrun.ModeLive)
	if err != nil {
		t.Fatal(err)
	}

	return l.Entries()
}
