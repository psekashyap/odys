package dataset

import (
	"fmt"
	"time"
)

// E4 v11 (scenario_version CausalChainScenarioVersion): the deferred-recovery
// causal chain (episodeharness compound_e4_causal.go). Its effect member's
// RECOVERY phase reads post-cause traffic only. The fields it adds
// (RecoveryAnchorAfterCauseRemoval, FaultPhases.RecoveryDeferral) exist only
// in such a manifest: validateCausalChain refuses them anywhere else, so every
// other manifest decodes, validates and re-encodes exactly as before.

// CausalChainScenarioVersion is the harness's CausalChainVersion (the
// deferred-recovery E4 causal chain).
const CausalChainScenarioVersion = 11

// LoadProfileCausalChainScenarioVersion is the harness's
// FactoryCausalChainVersion: the same chain under its world's own
// load-profile traffic plan, with the same records and the same rules.
const LoadProfileCausalChainScenarioVersion = 14

// causalChainVersion: v is the deferred-recovery E4 chain's version, at its
// tier (11) or under its world's load-profile plan (14).
func causalChainVersion(v int) bool {
	return v == CausalChainScenarioVersion || v == LoadProfileCausalChainScenarioVersion
}

// RetiredCausalChainScenarioVersion is the unreleased E4 v9 candidate's
// version (the harness's RetiredCausalChainVersion). Its record contract was
// replaced by CausalChainScenarioVersion before any release; a manifest
// claiming it is refused.
const RetiredCausalChainScenarioVersion = 9

// PostCauseOffsetNS is the harness's CausalChainPostCauseOffset (DC-1's POST
// read offset, 20 s).
const PostCauseOffsetNS = int64(20 * time.Second)

// RecoveryDeferralCauseNotRemoved is the harness's CriterionCauseNotRemoved:
// the effect member's deferred recovery read was never taken because the
// cause was not removed, or its removal was not dated, by the bound.
const RecoveryDeferralCauseNotRemoved = "DEFERRED_CAUSE_NOT_REMOVED"

// validateCausalChain binds the E4 v11 records to their version and anchor
// (review E4V9 MINOR-4):
//
//   - scenario_version 9 is refused outright;
//   - AFTER_CAUSE_REMOVAL and recovery_deferral exist only in a
//     scenario_version 11 E4 manifest, only on the effect member (the second
//     of exactly two faults);
//   - in such a manifest the cause carries neither, and the effect member's
//     recovery is bound to the cause's dated clearance: with no RECOVERY
//     phase it carries no anchor or deferral; with recovery_deferral it is
//     DEFERRED_CAUSE_NOT_REMOVED, unestablished and not RECOVERED; otherwise
//     it starts no earlier than cause clearance + PostCauseOffsetNS, exactly
//     there under AFTER_CAUSE_REMOVAL, and no other anchor than EFFECT_END
//     (the member's own established effect, later than that instant) may
//     replace it.
func (m Manifest) validateCausalChain() error {
	if m.ScenarioVersion == RetiredCausalChainScenarioVersion {
		return fmt.Errorf("scenario_version %d is the retired E4 v9 candidate (replaced by %d before any release)", RetiredCausalChainScenarioVersion, CausalChainScenarioVersion)
	}
	if m.Phases == nil {
		return nil
	}
	fs := m.Phases.Faults
	causal := causalChainVersion(m.ScenarioVersion) && m.ScenarioShape == "E4"
	for i, f := range fs {
		if f.RecoveryAnchor != RecoveryAnchorAfterCauseRemoval && f.RecoveryDeferral == "" {
			continue
		}
		switch {
		case !causal:
			return fmt.Errorf("%s anchor %q / recovery deferral %q in a scenario %s version %d manifest", f.FaultID, f.RecoveryAnchor, f.RecoveryDeferral, m.ScenarioShape, m.ScenarioVersion)
		case len(fs) != 2 || i != 1:
			return fmt.Errorf("%s anchor %q / recovery deferral %q is for the effect member of a two-fault causal chain", f.FaultID, f.RecoveryAnchor, f.RecoveryDeferral)
		}
	}
	if !causal || len(fs) == 0 {
		return nil
	}
	if len(fs) != 2 {
		return fmt.Errorf("a scenario_version %d manifest records %d faults, not a cause and an effect", m.ScenarioVersion, len(fs))
	}
	cause, f := fs[0], fs[1]
	post := cause.ClearedAt.Add(time.Duration(PostCauseOffsetNS))
	r := f.Recovery
	switch {
	case cause.RecoveryAnchor != "":
		return fmt.Errorf("%s cause recovery anchor %q (the cause keeps its planned interval and its clearance anchor)", cause.FaultID, cause.RecoveryAnchor)
	case r == nil:
		if f.RecoveryAnchor != "" || f.RecoveryDeferral != "" {
			return fmt.Errorf("%s anchor %q / recovery deferral %q without a recovery phase", f.FaultID, f.RecoveryAnchor, f.RecoveryDeferral)
		}
	case f.RecoveryDeferral != "":
		switch {
		case f.RecoveryDeferral != RecoveryDeferralCauseNotRemoved:
			return fmt.Errorf("%s recovery deferral %q is unknown", f.FaultID, f.RecoveryDeferral)
		case f.RecoveryAnchor != "" && f.RecoveryAnchor != RecoveryAnchorEffectEnd:
			return fmt.Errorf("%s deferred recovery anchored %q (no post-cause read was taken)", f.FaultID, f.RecoveryAnchor)
		case r.StopReason == "RECOVERY_ESTABLISHED" || r.Criterion == "RECOVERED" || f.RecoveryConfirmation != nil:
			return fmt.Errorf("%s recovery %s / %s credited although its read was deferred (%s)", f.FaultID, r.StopReason, r.Criterion, f.RecoveryDeferral)
		}
	case cause.ClearedAt.IsZero():
		return fmt.Errorf("%s recovery read after a cause removal that is not dated", f.FaultID)
	case f.RecoveryAnchor == RecoveryAnchorAfterCauseRemoval && !r.Start.Equal(post):
		return fmt.Errorf("%s recovery does not start %s after the cause removal %s", f.FaultID, time.Duration(PostCauseOffsetNS), cause.ClearedAt)
	case f.RecoveryAnchor != "" && f.RecoveryAnchor != RecoveryAnchorAfterCauseRemoval && f.RecoveryAnchor != RecoveryAnchorEffectEnd:
		return fmt.Errorf("%s recovery anchor %q in a scenario_version %d manifest", f.FaultID, f.RecoveryAnchor, m.ScenarioVersion)
	case r.Start.Before(post):
		return fmt.Errorf("%s recovery starts %s, before the cause removal %s + %s (anchor %q)", f.FaultID, r.Start, cause.ClearedAt, time.Duration(PostCauseOffsetNS), f.RecoveryAnchor)
	}

	return nil
}
