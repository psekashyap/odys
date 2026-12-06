package calibration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/psekashyap/odys/arena/internal/datastore"
	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/intervention"
	"github.com/psekashyap/odys/arena/internal/kubectl"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Observer performs only private reads; no create, deploy, inject or teardown.
type Observer struct {
	Kube kubectl.Runner
	HTTP *http.Client
}

type stateRaw struct {
	Worlds            []string                       `json:"worlds"`
	NamespaceUID      string                         `json:"namespace_uid"`
	PodUID            string                         `json:"pod_uid"`
	WorldBundleSHA256 string                         `json:"world_bundle_sha256"`
	Inventory         *[]intervention.InventoryEntry `json:"inventory,omitempty"`
	Postgres          *pgState                       `json:"postgres,omitempty"`
}
type pgState struct {
	LastAppliedAt time.Time `json:"last_applied_at"`
	Active        int       `json:"active"`
	RowPresent    bool      `json:"row_present"`
	KeyHeld       bool      `json:"key_held"`
	KeyApplied    bool      `json:"key_applied"`
	KeyReleased   bool      `json:"key_released"`
}

func (o Observer) get(ctx context.Context, args []string, v any) error {
	res, err := o.Kube.Run(ctx, args...)
	if err != nil {
		return err
	}
	return json.Unmarshal(res.Stdout, v)
}

// identify binds the namespace UID, sole pod and EVERY generated service
// config (including caller timeouts) to the immutable NORMAL world.
func (o Observer) identify(ctx context.Context, p Plan) (string, string, error) {
	var ns struct {
		Metadata struct {
			UID string `json:"uid"`
		} `json:"metadata"`
	}
	if err := o.get(ctx, []string{"get", "namespace", p.Target.Target.Namespace, "-o", "json"}, &ns); err != nil {
		return "", "", err
	}
	if ns.Metadata.UID != p.Target.Identity.NamespaceUID {
		return "", "", fmt.Errorf("%w: namespace replaced", ErrGateA)
	}
	s, _ := production.Load()
	i := p.Target.Identity
	bundle, err := worldgen.Generate(production.GenerationInput(s.Authority, production.Runtime{GeneratorSHA: i.Build.GeneratorSHA}, i.Regime, i.Seed, "HEALTHY_NORMAL"))
	if err != nil {
		return "", "", err
	}
	if bundle.WorldBundleSHA256 != i.WorldBundleSHA256 {
		return "", "", fmt.Errorf("%w: regenerated world differs from target identity", ErrGateA)
	}
	if err = i.BuildProvenance.check(i); err != nil {
		return "", "", err
	}
	identities, err := expectedServiceDeployIdentities(bundle, i.RuntimeImage, i.Build.GeneratorSHA)
	if err != nil {
		return "", "", err
	}
	if err = checkRecordedDeployIdentities(identities, i.ServiceDeploySHA); err != nil {
		return "", "", err
	}
	var cms struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Data map[string]string `json:"data"`
		} `json:"items"`
	}
	if err = o.get(ctx, []string{"get", "configmaps", "-n", p.Target.Target.Namespace, "-o", "json"}, &cms); err != nil {
		return "", "", err
	}
	live := map[string]map[string]string{}
	for _, cm := range cms.Items {
		live[cm.Metadata.Name] = cm.Data
	}
	// Live configs carry the materialized per-service deploy identity, not
	// the generator placeholder; it is derived and checked, never dropped.
	if err = checkLiveServiceConfigs(identities, i.ServiceDeploySHA, p.Target.Target.Namespace, live); err != nil {
		return "", "", err
	}
	a, err := kubectl.New(o.Kube)
	if err != nil {
		return "", "", err
	}
	d, err := a.GetDeployment(ctx, p.Target.Target.Namespace, p.Target.Target.Deployment)
	if err != nil {
		return "", "", err
	}
	pods, err := a.ListPods(ctx, p.Target.Target.Namespace, d.Selector)
	if err != nil {
		return "", "", err
	}
	var names []string
	uids := map[string]string{}
	for _, pod := range pods {
		if pod.Ready && !pod.Terminating {
			names = append(names, pod.Name)
			uids[pod.Name] = pod.UID
		}
	}
	if d.Images[p.Target.Target.Container] != i.RuntimeImage {
		return "", "", fmt.Errorf("%w: deployment image differs from target identity", ErrGateA)
	}
	for _, pod := range pods {
		if pod.Ready && !pod.Terminating && pod.Images[p.Target.Target.Container] != i.RuntimeImage {
			return "", "", fmt.Errorf("%w: pod runtime image differs", ErrGateA)
		}
	}
	if len(names) != 1 || p.Target.Target.Pod != "" && p.Target.Target.Pod != names[0] || uids[names[0]] == "" {
		return "", "", fmt.Errorf("%w: qualification pod ambiguous/replaced", ErrGateA)
	}
	return names[0], uids[names[0]], nil
}

func (o Observer) datastore(p Plan) (string, error) {
	s, _ := production.Load()
	i := p.Target.Identity
	bundle, err := worldgen.Generate(production.GenerationInput(s.Authority, production.Runtime{GeneratorSHA: i.Build.GeneratorSHA}, i.Regime, i.Seed, "HEALTHY_NORMAL"))
	if err != nil {
		return "", err
	}
	slots, err := production.ServiceSlots(bundle)
	if err != nil {
		return "", err
	}
	name := slots[i.Fact.Service].Datastores[i.Fact.Slot]
	if name == "" {
		return "", fmt.Errorf("%w: missing generated datastore", ErrGateA)
	}
	return name, nil
}
func (o Observer) postgres(ctx context.Context, p Plan) (*datastore.PostgresBackend, func(), error) {
	name, err := o.datastore(p)
	if err != nil {
		return nil, nil, err
	}
	dsn, release, err := liveworld.GateAPostgresDSN(ctx, p.Target.Identity.Build.KubeContext, p.Target.Target.Namespace, name)
	if err != nil {
		return nil, nil, err
	}
	db, err := datastore.AttachPostgres(ctx, dsn, 4)
	if err != nil {
		release()
		return nil, nil, err
	}
	return db, func() { db.Close(); release() }, nil
}

func (o Observer) State(ctx context.Context, p Plan, idx int) (StateObservation, error) {
	b := p.Binding(idx)
	start := time.Now().UTC()
	pod, uid, err := o.identify(ctx, p)
	if err != nil {
		return StateObservation{}, err
	}
	worlds, err := o.Worlds(ctx)
	if err != nil {
		return StateObservation{}, err
	}
	if len(worlds) != 1 || worlds[0] != b.Namespace {
		return StateObservation{}, fmt.Errorf("%w: exactly one bound qualification world required", ErrGateA)
	}
	raw := stateRaw{Worlds: worlds, NamespaceUID: b.Identity.NamespaceUID, PodUID: uid, WorldBundleSHA256: b.Identity.WorldBundleSHA256}
	active := 0
	if p.Family == "DB_LOCK_CONTENTION" {
		db, release, err := o.postgres(ctx, p)
		if err != nil {
			return StateObservation{}, err
		}
		defer release()
		st := &pgState{}
		st.Active, st.RowPresent, st.LastAppliedAt, err = db.GateALockScope(ctx)
		if err != nil {
			return StateObservation{}, err
		}
		st.KeyHeld, err = db.RowLockHeld(ctx, b.ActuatorInstance)
		if err != nil {
			return StateObservation{}, err
		}
		st.KeyApplied, st.KeyReleased, err = db.RowLockJournal(ctx, b.ActuatorInstance)
		if err != nil {
			return StateObservation{}, err
		}
		if !st.RowPresent {
			return StateObservation{}, fmt.Errorf("%w: target row absent", ErrGateA)
		}
		raw.Postgres = st
		active = st.Active
	} else {
		a, err := kubectl.New(o.Kube)
		if err != nil {
			return StateObservation{}, err
		}
		out, err := a.ExecIn(ctx, b.Namespace, pod, p.Target.Target.Container, "/arena-node", "control", "inventory", "{}")
		if err != nil {
			return StateObservation{}, err
		}
		var resp intervention.Response
		if err = json.Unmarshal(out, &resp); err != nil || resp.Error != nil || resp.Inventory == nil {
			return StateObservation{}, fmt.Errorf("%w: private runtime inventory unavailable", ErrGateA)
		}
		raw.Inventory = resp.Inventory
		for _, entry := range *raw.Inventory {
			if entry.Status.Active {
				active++
			}
		}
	}
	encoded, _ := json.Marshal(raw)
	return StateObservation{Binding: b, StartedAt: start, EndedAt: time.Now().UTC(), NamespaceUID: raw.NamespaceUID, PodUID: uid, WorldBundleSHA256: raw.WorldBundleSHA256, TelemetryHealthy: true, ActiveActuators: &active, LeftoverState: &active, Raw: encoded}, nil
}

func (o Observer) Prober(n int) Prober {
	return func(ctx context.Context, p Plan, idx int) (Baseline, error) {
		before, err := o.State(ctx, p, idx)
		if err != nil {
			return Baseline{}, err
		}
		if err = before.Check(p.Binding(idx)); err != nil {
			return Baseline{}, err
		}
		var b Baseline
		if p.Family == "DB_LOCK_CONTENTION" {
			db, release, err := o.postgres(ctx, p)
			if err != nil {
				return Baseline{}, err
			}
			defer release()
			start := time.Now()
			tick := time.NewTicker(500 * time.Millisecond)
			defer tick.Stop()
			for j := 0; j < n; j++ {
				select {
				case <-ctx.Done():
					return Baseline{}, ctx.Err()
				case <-tick.C:
				}
				c, err := db.ContendRowLock(ctx, 1, 2*time.Second)
				b.Requests++
				if err != nil {
					b.TransportErrors++
				}
				if err != nil || !c.Acquired {
					b.Errors++
				}
			}
			b.Schema = BaselineSchema
			b.Family = p.Family
			b.LadderIndex = idx
			b.TargetRef = p.Target.Ref
			b.DurationSeconds = time.Since(start).Seconds()
		} else {
			pod, uid, err := o.identify(ctx, p)
			if err != nil {
				return Baseline{}, err
			}
			if uid != before.PodUID {
				return Baseline{}, fmt.Errorf("%w: baseline pod changed", ErrGateA)
			}
			url, release, err := liveworld.GateAProbeURL(ctx, p.Target.Identity.Build.KubeContext, p.Target.Target.Namespace, pod)
			if err != nil {
				return Baseline{}, err
			}
			defer release()
			probePlan := p
			probePlan.Target.Target.ProbeURL = url
			b, err = HTTPProber(o.HTTP, n)(ctx, probePlan, idx)
			if err != nil {
				return Baseline{}, err
			}
		}
		after, err := o.State(ctx, p, idx)
		if err != nil {
			return Baseline{}, err
		}
		if after.PodUID != before.PodUID {
			return Baseline{}, fmt.Errorf("%w: baseline pod changed", ErrGateA)
		}
		b.StateBefore = before
		b.StateAfter = after
		b.ObservedAt = time.Now().UTC()
		return b, nil
	}
}

func (o Observer) Worlds(ctx context.Context) ([]string, error) {
	var ns struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := o.get(ctx, []string{"get", "namespaces", "-o", "json"}, &ns); err != nil {
		return nil, err
	}
	out := []string{}
	for _, n := range ns.Items {
		if n.Metadata.Labels["arena.aiops/owned"] == "true" || strings.HasPrefix(n.Metadata.Name, "arena-ep-") || strings.HasPrefix(n.Metadata.Name, "arena-d6-") {
			out = append(out, n.Metadata.Name)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (o Observer) Cleaner() Cleaner {
	return func(ctx context.Context, p Plan, idx int, r RungResult) (CleanupProof, error) {
		state, err := o.State(ctx, p, idx)
		if err != nil {
			return CleanupProof{}, err
		}
		if err = state.Check(p.Binding(idx)); err != nil {
			return CleanupProof{}, err
		}
		worlds, err := o.Worlds(ctx)
		if err != nil {
			return CleanupProof{}, err
		}
		active := false
		return CleanupProof{Schema: CleanupSchema, Binding: p.Binding(idx), ActuatorActive: &active, TargetRestored: true, RestorationSHA256: r.AttemptReceiptSHA256, WorldsAfter: worlds, ObservedAt: time.Now().UTC(), ObservedBy: "private-gatea-observer", State: &state}, nil
	}
}

// FinalCleanup observes zero worlds after the human tears the qualification
// world down. The earlier exact-instance state is preserved by digest binding.
func (o Observer) FinalCleanup(ctx context.Context, p Plan, r RungResult) (CleanupProof, error) {
	checked := EvaluateRung(p, p.Target.Identity.Build, r.Index, r.Baseline, r.ReceiptRaw)
	if !checked.RestorationOK || r.ReceiptSHA256 != checked.ReceiptSHA256 || r.AttemptReceiptSHA256 != checked.AttemptReceiptSHA256 || r.Cleanup == nil || r.Cleanup.check(p.Binding(r.Index), checked.RestoredAt, false) != nil {
		return CleanupProof{}, fmt.Errorf("%w: restoration/cleanup missing", ErrGateA)
	}
	worlds, err := o.Worlds(ctx)
	if err != nil {
		return CleanupProof{}, err
	}
	active := false
	return CleanupProof{Schema: CleanupSchema, Binding: p.Binding(r.Index), ActuatorActive: &active, TargetRestored: true, RestorationSHA256: r.AttemptReceiptSHA256, WorldsAfter: worlds, PreviousCleanupSHA256: digest(r.Cleanup), Final: true, WorldCleanupComplete: len(worlds) == 0, ObservedAt: time.Now().UTC(), ObservedBy: "private-gatea-observer"}, nil
}
