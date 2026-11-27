package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/psekashyap/odys/arena/internal/factory/production"
	"github.com/psekashyap/odys/arena/internal/factory/worldidentity"
	"github.com/psekashyap/odys/arena/internal/worldgen"
)

// derive derives the sealed pilot schedule (twice, for determinism), the
// world identity of every selected world (cross-checked against the
// schedule), and dumps the selected and Day 8 worlds' bundle files for the
// independent re-implementation. Run only after the selection rule has been
// pre-registered.
func derive(args []string) error {
	fs := flag.NewFlagSet("derive", flag.ExitOnError)
	gen := fs.String("generator", "", "pilot build generator SHA (pre-registered)")
	repo := fs.String("image-repository", "registry.example.invalid/retired-project/arena-dependencies/arena-runtime", "image repository")
	digest := fs.String("image-digest", "", "image digest (not a selection input)")
	out := fs.String("out", "", "output directory")
	authority := fs.String("authority", "", "pilot authority file (default: the embedded authority); corpus files are the embedded novelty files")
	_ = fs.Parse(args)
	s, err := production.LoadPilot()
	if *authority != "" {
		raw, rerr := os.ReadFile(*authority)
		if rerr != nil {
			return rerr
		}
		s, err = production.DecodePilot(raw, production.EmbeddedNovelty)
	}
	if err != nil {
		return err
	}
	rt := production.Runtime{GeneratorSHA: *gen, ArenaImageRepository: *repo, ArenaImageDigest: *digest}
	in := production.PilotDeriveInput{Sealed: s, Runtime: rt, Epoch: 1, Judge: s.Authority.WorldJudge(rt)}
	a, err := production.DerivePilot(in)
	if err != nil {
		return err
	}
	b, err := production.DerivePilot(in)
	if err != nil {
		return err
	}
	raw, sha, err := a.Encode()
	if err != nil {
		return err
	}
	_, shaB, _ := b.Encode()
	if _, err := production.DecodePilotSchedule(raw, sha, s.Authority); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, "SCHEDULE.json"), raw, 0o444); err != nil {
		return err
	}
	distinct, ok := production.PilotDistinct(a)
	emit(map[string]any{"PILOT_SCHEDULE_SHA256": sha, "rederived_sha256": shaB, "deterministic": sha == shaB, "authority_sha256": s.SHA256,
		"generator_sha": *gen, "distinct": distinct, "all_distinct": ok})
	var ids []worldidentity.Identity
	for _, sl := range a.Slots {
		rec := map[string]any{"slot": sl.SlotIndex, "production_id": sl.ProductionID, "empty": sl.Empty, "evaluated": sl.EvaluatedCount,
			"rejected_before_selected": len(sl.RejectedBeforeSelected), "skipped": len(sl.SkippedSeeds)}
		if sl.Empty {
			emit(rec)

			continue
		}
		id, bundle, err := worldidentity.ComputeWithBundle(s, worldidentity.Input{AuthoritySHA256: s.SHA256, GeneratorSHA: *gen, Epoch: 1, Slot: sl.SlotIndex, Seed: sl.Seed})
		if err != nil {
			return err
		}
		match := id.WorldBundleSHA256 == sl.WorldBundleSHA256 && id.EpisodeID == sl.EpisodeID &&
			id.ExactTopologyFingerprint == sl.Fingerprint.ExactTopologyFingerprint && id.NormalizedTopologyFingerprint == sl.Fingerprint.NormalizedTopologyFingerprint &&
			id.WeisfeilerLehmanSHA256 == sl.Fingerprint.Features.WeisfeilerLehmanSHA
		if err := worldidentity.Verify(s, id); err != nil {
			return err
		}
		if err := dump(filepath.Join(*out, "bundles", "pilot", sl.ProductionID), bundle); err != nil {
			return err
		}
		rec["seed"], rec["world_bundle_sha256"], rec["identity_matches_schedule"], rec["identity_sha256"] = sl.Seed, sl.WorldBundleSHA256, match, id.IdentitySHA256
		rec["nearest"], rec["nearest_score"], rec["novelty_verdict"] = sl.Novelty.NearestWorld, sl.Novelty.NearestDuplicateScore, sl.Novelty.Verdict
		if sl.Fault != nil {
			rec["target_service"], rec["target_slot"], rec["eligible_targets"] = sl.Fault.TargetService, sl.Fault.TargetSlot, sl.Fault.EligibleTargets
		}
		emit(rec)
		if !match {
			return fmt.Errorf("%s: identity does not match the schedule", sl.ProductionID)
		}
		ids = append(ids, id)
	}
	idRaw, _ := json.MarshalIndent(ids, "", "  ")
	if err := os.WriteFile(filepath.Join(*out, "IDENTITIES.json"), append(idRaw, '\n'), 0o444); err != nil {
		return err
	}
	// Day 8 worlds for the independent re-implementation's corpus.
	for _, w := range []struct {
		regime string
		seed   int64
	}{{"small_sparse", 91000001}, {"small_sparse", 91000128}, {"small_dense", 91001084}, {"small_dense", 91000085}} {
		bundle, err := worldgen.Generate(worldgen.GenerationInput{Seed: w.seed, Regime: w.regime, GeneratorSHA: "4cb1e7583dfc34bf47c14712473e0c627dc2b6da",
			WorldSchemaVersion: "v1", GenerationConfigVersion: "v4", LoadProfile: worldgen.HealthyLoadProfile("HEALTHY_NORMAL"), TraceSink: true})
		if err != nil {
			return err
		}
		if err := dump(filepath.Join(*out, "bundles", "day8", fmt.Sprintf("%s-%d", w.regime, w.seed)), bundle); err != nil {
			return err
		}
	}
	emit(map[string]any{"DERIVE_DONE": true, "identities": len(ids)})

	return nil
}

func dump(dir string, b worldgen.Bundle) error {
	for path, raw := range b.Files {
		p := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, raw, 0o444); err != nil {
			return err
		}
	}

	return nil
}
