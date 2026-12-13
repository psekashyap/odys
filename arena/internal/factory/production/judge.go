package production

import (
	"bytes"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/psekashyap/odys/arena/internal/config"
	"github.com/psekashyap/odys/arena/internal/dc1"
	"github.com/psekashyap/odys/arena/internal/factory"
	"github.com/psekashyap/odys/arena/internal/liveworld"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// Non-eligible judgment verdicts (the unchanged Factory-v4 rule).
const (
	VerdictWorldFailClosed        = "WORLD_FAIL_CLOSED"
	VerdictWorldNotCapacitySafe   = "WORLD_NOT_CAPACITY_SAFE"
	VerdictProfileIneligible      = "PROFILE_INELIGIBLE"
	VerdictProfileNotApplicable   = "PROFILE_NOT_APPLICABLE"
	VerdictProfileCapacityRefused = "PROFILE_CAPACITY_NOT_ADMITTED"
	VerdictDeployAdmissionRefused = "DEPLOY_STATIC_ADMISSION_REFUSED"
)

// WorldJudge is the production Judge: the deploy path's own cluster-free
// generation, qualification and static admission. It reads nothing but the
// generator.
type WorldJudge struct {
	Authority Authority
	Runtime   Runtime
	// NineFamily judges with NineFamilyTargetFacts instead of TargetFacts
	// (nine-family admission: a revision-3 pilot authority, PilotAuthority.WorldJudge).
	// The zero value is the unchanged wave-1 judge.
	NineFamily bool
	// Compound (a revision-4 pilot authority) also fills the
	// judgment's private slot truth and entry services for the DC-1 pair
	// rule. They are never encoded.
	Compound bool
	// Overrides are the world's sealed world inputs (worldgen.WorldOverrides,
	// e.g. the F04 bounded-lock lock_timeouts and edge_policies). The judge
	// generates, admits and fingerprints exactly the world the executor
	// deploys, overrides included, so its world bundle digest is the
	// executor's expected one. Nil (the zero value) is the unchanged judge.
	Overrides *worldgen.WorldOverrides
}

// EpisodeSpec is the targets-file episode world of a candidate: exactly what
// arena-gate generates and deploys (the Factory-v4 healthy load-profile
// traffic in both modes).
func EpisodeSpec(a Authority, r Runtime, regime string, seed int64, profile, episodeID string) liveworld.EpisodeSpec {
	return liveworld.EpisodeSpec{
		Seed: seed, Regime: regime, GeneratorSHA: r.GeneratorSHA, EpisodeID: episodeID,
		WorldSchemaVersion: a.Contracts.WorldSchemaVersion, GenerationConfigVersion: a.Contracts.GenerationConfigVersion,
		LoadProfile: profile, ProfileName: a.Deployment.ProfileName,
		ArenaImageRepository: r.ArenaImageRepository, ArenaImageDigest: r.ArenaImageDigest,
		ClusterCPUMilli: a.Deployment.ClusterCPUMilli, ClusterMemoryMiB: a.Deployment.ClusterMemoryMiB,
		ClusterPods: a.Deployment.ClusterPods, TraceSink: true, LoadProfileTraffic: true,
	}
}

// Judge applies the Factory-v4 eligibility rule and records the world's
// static facts.
func (w WorldJudge) Judge(regime string, seed int64, profile, episodeID string) (Judgment, error) {
	q, err := factory.QualifyWorld(factory.RegimeQualificationConfig{GeneratorSHA: w.Runtime.GeneratorSHA, WorldSchemaVersion: w.Authority.Contracts.WorldSchemaVersion}, regime, seed)
	if err != nil {
		return Judgment{}, err
	}
	j := Judgment{SafePeakMilliRPS: q.SafePeakMilliRPS, ServiceCount: q.ServiceCount, AsyncProvider: q.AsyncTopo}
	if q.Outcome != factory.WorldEmitted {
		j.Verdict, j.Detail = VerdictWorldFailClosed, q.FailClosedClass

		return j, nil
	}
	var v *factory.ProfileVerdict
	for i := range q.Profiles {
		if q.Profiles[i].Profile == profile {
			v = &q.Profiles[i]
		}
	}
	switch {
	case v == nil:
		j.Verdict, j.Detail = VerdictProfileIneligible, "profile not qualified"

		return j, nil
	case !q.CapacitySafe:
		j.Verdict, j.Detail = VerdictWorldNotCapacitySafe, trim(fmt.Sprint(q.CapacityViolations))

		return j, nil
	case v.Status == factory.ProfileStatusNotApplicable:
		j.Verdict, j.Detail = VerdictProfileNotApplicable, v.Reason

		return j, nil
	case v.Status != factory.ProfileStatusEligible:
		j.Verdict, j.Detail = VerdictProfileIneligible, v.Reason

		return j, nil
	case !v.CapacityAdmitted:
		j.Verdict = VerdictProfileCapacityRefused

		return j, nil
	}
	j.TargetMilliRPS, j.TargetPeakMilliRPS = v.TargetMilliRPS, v.TargetPeakMilliRPS
	spec := EpisodeSpec(w.Authority, w.Runtime, regime, seed, profile, episodeID)
	spec.WorldOverrides = w.Overrides
	adm, err := spec.StaticAdmission()
	if err != nil {
		j.Verdict, j.Detail = VerdictDeployAdmissionRefused, trim(err.Error())

		return j, nil
	}
	in := GenerationInput(w.Authority, w.Runtime, regime, seed, profile)
	in.Overrides = w.Overrides
	bundle, err := worldgen.Generate(in)
	if err != nil {
		return Judgment{}, fmt.Errorf("production: generate %s seed %d: %w", regime, seed, err)
	}
	if bundle.WorldBundleSHA256 != adm.WorldBundleSHA256 {
		return Judgment{}, fmt.Errorf("production: judged world %s is not the deployed world %s", bundle.WorldBundleSHA256, adm.WorldBundleSHA256)
	}
	fp, err := factory.FingerprintTopology(bundle.World)
	if err != nil {
		return Judgment{}, err
	}
	facts := TargetFacts
	if w.NineFamily {
		facts = NineFamilyTargetFacts
	}
	targets, err := facts(bundle)
	if err != nil {
		return Judgment{}, err
	}
	j.Verdict = VerdictEligible
	j.WorldBundleSHA256, j.MaterializedBundleSHA256 = adm.WorldBundleSHA256, adm.MaterializedBundleSHA256
	j.Fingerprint, j.Targets = &fp, targets
	if w.Compound {
		slots, err := ServiceSlots(bundle)
		if err != nil {
			return Judgment{}, err
		}
		cfgs, err := ServiceConfigs(bundle)
		if err != nil {
			return Judgment{}, err
		}
		judgeSlots(&j, slots, bundle.World.EntryServices)
		j.RequiredCalls = dc1.RequiredCallSlots(cfgs)
	}

	return j, nil
}

// GenerationInput is exactly the generation input arena-gate deploys.
func GenerationInput(a Authority, r Runtime, regime string, seed int64, profile string) worldgen.GenerationInput {
	return worldgen.GenerationInput{
		Seed: seed, Regime: regime, GeneratorSHA: r.GeneratorSHA,
		WorldSchemaVersion: a.Contracts.WorldSchemaVersion, GenerationConfigVersion: a.Contracts.GenerationConfigVersion,
		LoadProfile: worldgen.HealthyLoadProfile(profile), TraceSink: true,
	}
}

// ServiceConfigs are the world's rendered service configurations, in path
// order (compound slots: the required-call clause of the DC-1 pair rule).
func ServiceConfigs(b worldgen.Bundle) ([]config.Config, error) {
	paths := make([]string, 0, len(b.Files))
	for path := range b.Files {
		if strings.HasPrefix(path, "configs/") {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	out := make([]config.Config, 0, len(paths))
	for _, path := range paths {
		cfg, err := config.Load(bytes.NewReader(b.Files[path]))
		if err != nil {
			return nil, fmt.Errorf("production: world config %s: %w", path, err)
		}
		out = append(out, cfg)
	}

	return out, nil
}

// ServiceSlots derives each service's private slot ground truth exactly as
// the live executor does (config.AssignSlots over the rendered configs).
func ServiceSlots(b worldgen.Bundle) (map[string]config.SlotGroundTruth, error) {
	out := map[string]config.SlotGroundTruth{}
	for path, raw := range b.Files {
		if !strings.HasPrefix(path, "configs/") {
			continue
		}
		cfg, err := config.Load(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("production: world config %s: %w", path, err)
		}
		out[cfg.Service.Name] = config.AssignSlots(cfg).GroundTruth()
	}

	return out, nil
}

// wave1Families are the families TargetFacts has always emitted. Its output
// is a sealed contract (recorded target facts, Gate-A targets, D9 schedule
// judgments), so the nine-family rules never enter it.
var wave1Families = map[string]bool{"LATENCY_DEGRADATION": true, "SERVICE_ERROR": true, "DB_LOCK_CONTENTION": true, "REDIS_SLOW": true}

// TargetFacts derives a world's static fault-target facts for every wave-1
// family from the deployed world alone: the request-amplification model at
// the world's requested load, the private slot truth, the datastore kinds and
// the static contention reachability.
func TargetFacts(b worldgen.Bundle) ([]TargetFact, error) {
	all, err := NineFamilyTargetFacts(b)
	if err != nil {
		return nil, err
	}
	out := all[:0:0]
	for _, f := range all {
		if wave1Families[f.Family] {
			out = append(out, f)
		}
	}

	return out, nil
}

// NineFamilyTargetFacts is TargetFacts plus the nine-family target rules for the five
// families that had none (POD_CRASH_RESTART, BAD_DEPLOY, KAFKA/RABBIT
// consumer slowdown, MINIO_LATENCY). It feeds diagnostic planning only; a
// scientific use needs a human-approved contract change.
func NineFamilyTargetFacts(b worldgen.Bundle) ([]TargetFact, error) {
	w := b.World
	if w.LoadProfile == nil {
		return nil, fmt.Errorf("production: world has no v4 load profile")
	}
	amp, err := worldgen.EvaluateWorldRequestAmplification(w)
	if err != nil {
		return nil, err
	}
	slots, err := ServiceSlots(b)
	if err != nil {
		return nil, err
	}
	ingress := float64(w.LoadProfile.TargetMilliRPS) / 1000
	kind := map[string]string{}
	for _, d := range w.Datastores {
		kind[d.Name] = d.Kind
	}
	entry := map[string]bool{}
	for _, e := range w.EntryServices {
		entry[e] = true
	}
	minTimeout, worst := map[string]int{}, map[string]float64{}
	for _, c := range amp.Calls {
		if c.TimeoutMs <= 0 {
			continue
		}
		if t, ok := minTimeout[c.Target]; !ok || c.TimeoutMs < t {
			minTimeout[c.Target] = c.TimeoutMs
		}
		worst[c.Target] = math.Max(worst[c.Target], c.WorstLatencyMs)
	}
	reachable := worldgen.ContentionReachable(w, w.LoadProfile.TargetMilliRPS)

	services := make([]string, 0, len(w.Services))
	primary := map[string]string{}
	for _, s := range w.Services {
		services = append(services, s.Name)
		if len(s.Datastores) > 0 {
			primary[s.Name] = s.Datastores[0]
		}
	}
	provider := ""
	if w.AsyncTransport != nil {
		provider = w.AsyncTransport.Provider
	}
	consumes := map[string][]string{}
	for _, q := range w.Queues {
		consumes[q.Consumer] = append(consumes[q.Consumer], q.Name)
	}
	sort.Strings(services)
	var out []TargetFact
	for _, svc := range services {
		rps := round6(ingress * amp.HTTPMultiplicity[svc])
		base := TargetFact{Service: svc, ExpectedRPS: rps, MinCallerTimeoutMs: minTimeout[svc], WorstCallLatencyMs: round6(worst[svc])}
		// LATENCY_DEGRADATION: a non-entry service with in-world sync callers.
		if !entry[svc] && minTimeout[svc] > 0 {
			f := base
			f.Family = "LATENCY_DEGRADATION"
			out = append(out, f)
		}
		// SERVICE_ERROR: any exercised service.
		f := base
		f.Family = "SERVICE_ERROR"
		out = append(out, f)
		ds := slots[svc].Datastores
		keys := make([]string, 0, len(ds))
		for k := range ds {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, slot := range keys {
			name := ds[slot]
			switch {
			case kind[name] == "postgres" && reachable[name] && primary[svc] == name:
				f := base
				f.Family, f.Slot = "DB_LOCK_CONTENTION", slot
				out = append(out, f)
			case kind[name] == "redis" && !entry[svc] && minTimeout[svc] > 0:
				f := base
				f.Family, f.Slot = "REDIS_SLOW", slot
				out = append(out, f)
			case kind[name] == "minio" && !entry[svc] && minTimeout[svc] > 0:
				// TargetRuleMinIOSlotExercised: the REDIS_SLOW rule for an
				// object-store slot.
				f := base
				f.Family, f.Slot = "MINIO_LATENCY", slot
				out = append(out, f)
			}
		}
		// TargetRuleSyncCalledSingleReplica: a crashed or badly deployed
		// pod is the service's only serving pod (worldgen renders every
		// service Deployment with replicas: 1) and its in-world sync
		// callers observe the outage or regression.
		if !entry[svc] && minTimeout[svc] > 0 {
			for _, fam := range []string{"POD_CRASH_RESTART", "BAD_DEPLOY"} {
				f := base
				f.Family = fam
				out = append(out, f)
			}
		}
		// TargetRuleKafkaConsumer / TargetRuleRabbitConsumer: the consumer
		// of a world queue, at the consumer's queue slot qN (Kafka: the
		// topic is that queue).
		fam := map[string]string{"kafka": "KAFKA_CONSUMER_SLOWDOWN", "rabbitmq": "RABBIT_CONSUMER_SLOWDOWN"}[provider]
		if fam != "" && len(consumes[svc]) > 0 {
			qs := slots[svc].Queues
			qkeys := make([]string, 0, len(qs))
			for k := range qs {
				qkeys = append(qkeys, k)
			}
			sort.Strings(qkeys)
			for _, slot := range qkeys {
				for _, name := range consumes[svc] {
					if qs[slot] == name {
						f := base
						f.Family, f.Slot = fam, slot
						out = append(out, f)
					}
				}
			}
		}
	}

	return out, nil
}
