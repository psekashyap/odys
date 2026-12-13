package production

import (
	"fmt"
	"sort"
	"strings"
)

// Nine-family admission. A revision-3 pilot authority may
// admit any of the nine actuator families, and only through a binding this
// file fully validates. It admits nothing by itself: admission is the
// pilot_admitted flag of the human-signed authority. Revision 2 is
// unchanged (pilotAdmitted, exactly).
//
// wave1 (config.go) already binds LATENCY_DEGRADATION, SERVICE_ERROR,
// DB_LOCK_CONTENTION and REDIS_SLOW; validateFamilyBinding validates them
// unchanged. wave1NF binds the five families that had neither a static
// target rule nor a wave binding before the nine-family target rules.

// nfParamBound is an inclusive bound on one actuator parameter (the
// actuator.ParamBound of the actuator's Definition).
type nfParamBound struct{ min, max int64 }

// nfBinding is one non-pilot family's admissible schedule binding. The
// actuator fields (operation, parameter names and bounds, affected signal)
// are the actuator Definition's; a test pins them to
// actuator.Registrations() / actuator.UnverifiedRegistrations(), so this
// package does not import the actuator package at run time.
type nfBinding struct {
	actuator  string
	kind      string
	rule      string
	operation string
	// condition is the family's expected_experimental_condition. It contains
	// the family name, so the authority-independent evaluator vocabulary
	// (externaldq.StaticVocabulary, which names all nine families) already
	// catches it in any BrainView.
	condition      string
	params         map[string]nfParamBound
	affectedSignal string
	// single: exactly one predeclared rung (the parameter does not grade
	// severity). Otherwise a ladder of at least two strictly increasing
	// rungs.
	single bool
	// latencyParam, when set, is a client-path latency that every rung keeps
	// below the generated worlds' call-timeout boundary (as
	// LATENCY_DEGRADATION), and the binding states its timeout boundary.
	latencyParam string
}

// wave1NF are the wave-1 bindings of the five nine-family target-rule families.
var wave1NF = map[string]nfBinding{
	"POD_CRASH_RESTART": {
		actuator: "F-POD-CRASH", kind: "kubernetes", rule: TargetRuleSyncCalledSingleReplica, operation: "kubernetes.pod_crash",
		condition: "POD_CRASH_RESTART", params: map[string]nfParamBound{"pod_count": {1, 1}},
		affectedSignal: "crashed_path_ops", single: true,
	},
	"BAD_DEPLOY": {
		actuator: "F-BAD-DEPLOY", kind: "kubernetes", rule: TargetRuleSyncCalledSingleReplica, operation: "kubernetes.image_swap",
		condition: "BAD_DEPLOY_IMAGE_REGRESSION", params: map[string]nfParamBound{"bad_variant": {1, 16}, "restore_on_recover": {1, 1}},
		affectedSignal: "bad_image_ops", single: true,
	},
	"KAFKA_CONSUMER_SLOWDOWN": {
		actuator: "F-KAFKA-CONSUMER-SLOWDOWN", kind: "kafka", rule: TargetRuleKafkaConsumer, operation: "kafka.fetch_pause",
		condition: "KAFKA_CONSUMER_SLOWDOWN_FETCH_PAUSE", params: map[string]nfParamBound{"partition": {-1, 1 << 20}},
		affectedSignal: "fetch_held_polls", single: true,
	},
	"RABBIT_CONSUMER_SLOWDOWN": {
		actuator: "F-RABBIT-CONSUMER-SLOWDOWN", kind: "rabbitmq", rule: TargetRuleRabbitConsumer, operation: "rabbitmq.consumer_slowdown",
		condition: "RABBIT_CONSUMER_SLOWDOWN_HANDLER_DELAY", params: map[string]nfParamBound{"delay_ms": {1, 10000}},
		affectedSignal: "consumer_delayed_messages",
	},
	"MINIO_LATENCY": {
		actuator: "F-MINIO-LATENCY", kind: "minio", rule: TargetRuleMinIOSlotExercised, operation: "minio.latency",
		condition: "MINIO_LATENCY_CLIENT_PATH", params: map[string]nfParamBound{"latency_ms": {1, 10000}},
		affectedSignal: "client_path_delayed_ops", latencyParam: "latency_ms",
	},
}

// validateNFBinding checks one admitted NF family's schedule binding against
// its wave1NF entry: identity (family, wave 1, actuator, provider kind,
// target rule, operation, expected condition), the predeclared rungs (exact
// parameter names, declared bounds, single rung or strictly increasing
// ladder, latency below the call-timeout boundary), no undefined selection
// contract, and the effect criterion on the actuator's affected signal.
func validateNFBinding(f FaultFamily, b nfBinding) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: d9 pilot revision 3: %s", ErrInvalidAuthority, fmt.Sprintf(format, args...))
	}
	if strings.TrimSpace(f.Operation) == "" || strings.TrimSpace(f.ExpectedCondition) == "" {
		return bad("family %s binding has no operation or expected condition", f.Family)
	}
	if f.Wave != 1 || f.ActuatorID != b.actuator || f.ProviderKind != b.kind || f.TargetRule != b.rule || f.Operation != b.operation || f.ExpectedCondition != b.condition {
		return bad("family %s binding %s/%s/%s/%s/%s (wave %d); the admissible binding is %s/%s/%s/%s/%s (wave 1)", f.Family,
			f.ActuatorID, f.ProviderKind, f.TargetRule, f.Operation, f.ExpectedCondition, f.Wave, b.actuator, b.kind, b.rule, b.operation, b.condition)
	}
	if f.SelectionUnit != "" || f.ParameterSemantics != "" || f.RetryAmplificationExpected {
		return bad("family %s declares an undefined selection contract", f.Family)
	}
	switch {
	case len(f.Ladder) == 0:
		return bad("family %s has no predeclared rung", f.Family)
	case b.single && len(f.Ladder) != 1:
		return bad("family %s takes exactly one predeclared rung (its parameter does not grade severity), got %d", f.Family, len(f.Ladder))
	case !b.single && len(f.Ladder) < 2:
		return bad("family %s needs a predeclared parameter ladder of at least two rungs", f.Family)
	}
	names := make([]string, 0, len(b.params))
	for k := range b.params {
		names = append(names, k)
	}
	sort.Strings(names)
	for i, rung := range f.Ladder {
		if len(rung) != len(b.params) {
			return bad("family %s rung %d %v: the parameters are exactly %v", f.Family, i, rung, names)
		}
		for _, k := range names {
			v, ok := rung[k]
			if !ok {
				return bad("family %s rung %d %v lacks %s (the parameters are exactly %v)", f.Family, i, rung, k, names)
			}
			if p := b.params[k]; v < p.min || v > p.max {
				return bad("family %s rung %d %s=%d outside the actuator bound [%d,%d]", f.Family, i, k, v, p.min, p.max)
			}
		}
		if i > 0 && !moreSevere(f.Ladder[i-1], rung) {
			return bad("family %s ladder must be strictly increasing in severity at rung %d", f.Family, i)
		}
		if b.latencyParam != "" && rung[b.latencyParam] >= CallTimeoutBoundaryMs {
			return bad("family %s rung %d %s=%d is not below the %d ms call-timeout boundary", f.Family, i, b.latencyParam, rung[b.latencyParam], CallTimeoutBoundaryMs)
		}
	}
	if b.latencyParam != "" && strings.TrimSpace(f.TimeoutBoundary) == "" {
		return bad("family %s must state its timeout boundary", f.Family)
	}
	r := f.EffectReceipt
	if r.AffectedSignal != b.affectedSignal || r.MinAffectedOps < 1 || r.MinAffectedFraction <= 0 || r.MinAffectedFraction > 1 {
		return bad("family %s effect receipt %+v (affected signal must be the actuator's %s)", f.Family, r, b.affectedSignal)
	}

	return nil
}

// WorldJudge is the pilot's production judge. A revision-3 authority judges
// with the nine-family target facts (nine-family target rules), so an admitted NF
// family has targets; a revision-2 authority judges exactly as before
// (wave-1 TargetFacts).
func (a PilotAuthority) WorldJudge(r Runtime) WorldJudge {
	// Revision 4 (compound) judges as revision 3 and also records the
	// world's private slot truth for the DC-1 pair rule.
	return WorldJudge{Authority: a.JudgeAuthority(), Runtime: r,
		NineFamily: a.AuthorityRevision == PilotAuthorityRevisionCasePartitioned || a.compoundAuthority(), Compound: a.compoundAuthority()}
}
