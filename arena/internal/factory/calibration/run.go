package calibration

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync/atomic"
	"time"

	"github.com/psekashyap/odys/arena/internal/fault/live"
	"github.com/psekashyap/odys/arena/internal/fault/provider"
	"github.com/psekashyap/odys/arena/internal/kubectl"
	"github.com/psekashyap/odys/arena/internal/liveworld"
)

// Prober takes one rung's baseline receipt (no fault present).
type Prober func(ctx context.Context, p Plan, idx int) (Baseline, error)

// Qualifier runs the unchanged arena-gate exact-ID qualification of one
// rung and returns its receipt bytes.
type Qualifier func(ctx context.Context, p Plan, idx int) ([]byte, error)

// Cleaner collects exact-instance restoration state before the next rung.
// Final world teardown is a separate human step; Calibrate requires its
// later bound zero-world observation as well.
type Cleaner func(context.Context, Plan, int, RungResult) (CleanupProof, error)

type permitKey struct{}
type attemptPermit struct {
	registry *Registry
	binding  AttemptBinding
	used     atomic.Bool
}

// RunLadder evaluates a predeclared ladder with explicit evidence collectors.
// The live CLI always uses RunLadderOnce, which adds durable START consumption.
func RunLadder(ctx context.Context, p Plan, b Build, probe Prober, qualify Qualifier, cleaners ...Cleaner) ([]RungResult, error) {
	return runLadder(ctx, p, b, probe, qualify, nil, cleaners...)
}

func runLadder(ctx context.Context, p Plan, b Build, probe Prober, qualify Qualifier, registry *Registry, cleaners ...Cleaner) ([]RungResult, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if b != p.Target.Identity.Build || probe == nil || qualify == nil || len(cleaners) != 1 || cleaners[0] == nil {
		return nil, fmt.Errorf("%w: bound build and cleanup collector required", ErrGateA)
	}
	var out []RungResult
	start := 0
	if registry != nil {
		var err error
		start, err = registry.Next()
		if err != nil {
			return nil, err
		}
		for _, ev := range registry.Events {
			if ev.State == "CLEANED" && ev.Result != nil {
				out = append(out, *ev.Result)
			}
		}
	}
	for i := start; i < len(p.Rungs); i++ {
		if registry != nil {
			if len(registry.Events) == 0 || registry.Events[len(registry.Events)-1].State != "PLANNED" {
				if err := registry.Append("PLANNED", i, nil); err != nil {
					return out, err
				}
			}
			if err := registry.Append("STARTED", i, nil); err != nil {
				return out, err
			}
		}
		// START is durable before even the baseline. Any interruption consumes it.
		base, err := probe(ctx, p, i)
		var bp *Baseline
		if err == nil {
			bp = &base
		}
		var receipt []byte
		pre := EvaluateRung(p, b, i, bp, nil)
		if pre.BaselineOK {
			qualificationCtx := ctx
			if registry != nil {
				qualificationCtx = context.WithValue(ctx, permitKey{}, &attemptPermit{registry: registry, binding: p.Binding(i)})
			}
			receipt, err = qualify(qualificationCtx, p, i)
		}
		result := EvaluateRung(p, b, i, bp, receipt)
		if err != nil {
			result.Failures = append(result.Failures, err.Error())
			result.Passed = false
		}
		if registry != nil {
			state := "FAIL"
			if result.Passed {
				state = "PASS"
			}
			if err := registry.Append(state, i, &result); err != nil {
				return out, err
			}
		}
		if !result.BaselineOK || !result.InjectionOK || !result.RestorationOK {
			out = append(out, result)
			return out, fmt.Errorf("%w: rung %d lacks baseline, injection or restoration proof", ErrGateA, i)
		}
		if registry != nil {
			if err := registry.Append("RESTORED", i, &result); err != nil {
				return out, err
			}
		}
		cleanup, err := cleaners[0](ctx, p, i, result)
		if err != nil {
			return append(out, result), err
		}
		if err = cleanup.check(p.Binding(i), result.RestoredAt, false); err != nil {
			return append(out, result), err
		}
		if cleanup.State == nil || result.Baseline == nil || cleanup.State.PodUID != result.Baseline.StateBefore.PodUID || cleanup.RestorationSHA256 != result.AttemptReceiptSHA256 {
			return append(out, result), fmt.Errorf("%w: cleanup restoration digest mismatch", ErrGateA)
		}
		result.Cleanup = &cleanup
		if registry != nil {
			if err := registry.Append("CLEANED", i, &result); err != nil {
				return out, err
			}
		}
		out = append(out, result)
		if result.Passed {
			return out, nil
		}
	}
	return out, nil
}

// RunLadderOnce is the historical entry point that used the compiled-in Day 7
// registry root. That root is protected historical state (D9-010), so this
// entry point now always fails closed with ErrRegistryRootUnset before any
// probe, qualification or filesystem write. Callers must use
// RunLadderOnceAt with a sealed RegistrySpec. There is no compatibility mode.
func RunLadderOnce(ctx context.Context, p Plan, b Build, probe Prober, qualify Qualifier, cleaners ...Cleaner) ([]RungResult, error) {
	return nil, ErrRegistryRootUnset
}

// RunLadderOnceAt runs the ladder with durable START consumption in the
// attempt registry named by the sealed spec, checked by guard. There is no
// live retry and no alternate-root flag: the root is part of the sealed input.
func RunLadderOnceAt(ctx context.Context, spec RegistrySpec, guard RootGuard, p Plan, b Build, probe Prober, qualify Qualifier, cleaners ...Cleaner) ([]RungResult, error) {
	registry, err := OpenRegistryAt(spec, guard, p, b)
	if err != nil {
		return nil, err
	}
	defer registry.Close()
	return runLadder(ctx, p, b, probe, qualify, registry, cleaners...)
}

// HTTPProber is the live baseline: n GETs of the target's ordinary
// business probe URL at a fixed 2 requests/second, no fault present.
func HTTPProber(client *http.Client, n int) Prober {
	return func(ctx context.Context, p Plan, idx int) (Baseline, error) {
		url := p.Target.Target.ProbeURL
		if url == "" {
			return Baseline{}, fmt.Errorf("%w: target has no probe url", ErrGateA)
		}
		b := Baseline{Schema: BaselineSchema, Family: p.Family, LadderIndex: idx, TargetRef: p.Target.Ref}
		var lat []float64
		start := time.Now()
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for i := 0; i < n; i++ {
			select {
			case <-ctx.Done():
				return Baseline{}, ctx.Err()
			case <-tick.C:
			}
			req, requestErr := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if requestErr != nil {
				return Baseline{}, requestErr
			}
			t := time.Now()
			resp, err := client.Do(req)
			b.Requests++
			if err != nil || resp == nil {
				b.TransportErrors++
			}
			if err != nil || resp == nil || resp.StatusCode >= 400 {
				b.Errors++
			}
			if resp != nil {
				resp.Body.Close()
			}
			lat = append(lat, float64(time.Since(t).Milliseconds()))
		}
		b.DurationSeconds = time.Since(start).Seconds()
		sort.Float64s(lat)
		if len(lat) > 0 {
			b.P50LatencyMs, b.P95LatencyMs = lat[len(lat)/2], lat[len(lat)*95/100]
		}
		b.ObservedAt = time.Now().UTC()

		return b, nil
	}
}

// ArenaGateQualifier runs `arena-gate qualify <actuator> <receipt-dir>`
// with the rung's targets file, exactly as an operator would.
func ArenaGateQualifier(gate, kubeContext, workDir string) Qualifier {
	return func(ctx context.Context, p Plan, idx int) ([]byte, error) {
		if idx < 0 || idx >= len(p.Rungs) {
			return nil, fmt.Errorf("%w: qualification rung outside plan", ErrGateA)
		}
		permit, ok := ctx.Value(permitKey{}).(*attemptPermit)
		if !ok || permit.registry == nil || permit.registry.lock == nil || !sameBinding(permit.binding, p.Binding(idx)) ||
			len(permit.registry.Events) == 0 || permit.registry.Events[len(permit.registry.Events)-1].State != "STARTED" || !sameBinding(permit.registry.Events[len(permit.registry.Events)-1].Binding, p.Binding(idx)) || !permit.used.CompareAndSwap(false, true) {
			return nil, fmt.Errorf("%w: live qualification requires one owned durable START permit", ErrGateA)
		}
		r := p.Rungs[idx]
		rawBinary, err := os.ReadFile(gate)
		if err != nil {
			return nil, err
		}
		info, err := buildinfo.ReadFile(gate)
		if err != nil {
			return nil, err
		}
		revision := ""
		modified := true
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				revision = setting.Value
			}
			if setting.Key == "vcs.modified" {
				modified = setting.Value != "false"
			}
		}
		if hexDigest(rawBinary) != p.Target.Identity.Build.ArenaGateSHA256 || revision != p.Target.Identity.Build.GeneratorSHA || modified || kubeContext != p.Target.Identity.Build.KubeContext {
			return nil, fmt.Errorf("%w: arena-gate executable differs from predeclared build", ErrGateA)
		}
		cfg, err := live.LoadConfig(bytes.NewReader(r.Targets))
		if err != nil {
			return nil, err
		}
		observer := Observer{Kube: kubectl.ExecRunner{ContextName: kubeContext, RequireExplicitContext: true}}
		pod, podUID, err := observer.identify(ctx, p)
		if err != nil {
			return nil, err
		}
		pgEnv := ""
		if p.Family != "DB_LOCK_CONTENTION" {
			url, release, err := liveworld.GateAProbeURL(ctx, kubeContext, p.Target.Target.Namespace, pod)
			if err != nil {
				return nil, err
			}
			defer release()
			target := cfg.Targets[provider.Ref(p.Target.Ref)]
			target.Pod = pod
			target.ProbeURL = url
			cfg.Targets[provider.Ref(p.Target.Ref)] = target
		}
		if p.Family == "DB_LOCK_CONTENTION" {
			name, err := observer.datastore(p)
			if err != nil {
				return nil, err
			}
			dsn, release, err := liveworld.GateAPostgresDSN(ctx, kubeContext, p.Target.Target.Namespace, name)
			if err != nil {
				return nil, err
			}
			defer release()
			pgEnv = p.Target.Target.PostgresDSNEnv + "=" + dsn
		}
		rawTargets, _ := json.Marshal(cfg)
		targets := filepath.Join(workDir, fmt.Sprintf("%s-rung-%d-targets.json", p.Family, idx))
		if err := os.WriteFile(targets, rawTargets, 0o400); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(r.ReceiptDir, 0o700); err != nil {
			return nil, err
		}
		log, err := os.Create(filepath.Join(workDir, fmt.Sprintf("%s-rung-%d-qualify.log", p.Family, idx)))
		if err != nil {
			return nil, err
		}
		defer log.Close()
		// The one shared process-execution stack (liveworld), as every
		// other arena-gate invocation.
		started := time.Now().UTC()
		env := []string{"ARENA_QUALIFY_TARGETS=" + targets, "ARENA_QUALIFY_KUBE_CONTEXT=" + kubeContext, "ARENA_KUBECTL_CONTEXT=" + kubeContext}
		if pgEnv != "" {
			env = append(env, pgEnv)
		}
		if err := liveworld.RunArenaGateProcess(ctx, gate, []string{"qualify", p.ActuatorID, r.ReceiptDir}, env, log, time.Duration(3*p.Target.PhaseSec+120)*time.Second); err != nil {
			// A failed qualification can still contain proof of restoration.
			// Its result is evaluated, never converted into a successful rung.
			if raw, readErr := os.ReadFile(filepath.Join(r.ReceiptDir, p.ActuatorID+".json")); readErr == nil {
				return wrapReceipt(p, idx, started, raw, rawTargets, podUID), nil
			}
			return nil, fmt.Errorf("arena-gate qualify %s rung %d: %w", p.ActuatorID, idx, err)
		}

		raw, err := os.ReadFile(filepath.Join(r.ReceiptDir, p.ActuatorID+".json"))
		if err != nil {
			return nil, err
		}
		return wrapReceipt(p, idx, started, raw, rawTargets, podUID), nil
	}
}

func wrapReceipt(p Plan, idx int, started time.Time, raw, targets []byte, podUID string) []byte {
	out, _ := json.Marshal(AttemptReceipt{TargetConfig: targets, TargetPodUID: podUID, Binding: p.Binding(idx), StartedAt: started, EndedAt: time.Now().UTC(), Receipt: raw})
	return out
}
