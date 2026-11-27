"""make_q01c_templates.py: build the UNSIGNED arena.d9.q01c.v1 tolerance and contract templates from the signed single-family
records (read-only).

Usage: python3 -I -B make_q01c_templates.py <approved dir> <out dir>

<approved dir> is LOCAL-RESEARCH-V1/approved (C13/Q01-V3-TOLERANCES.json, C12/Q01-V2-TOLERANCES.json are read and their sha256
checked against the pins below). Every reused value is copied from the signed C13 v3 record and asserted equal to the signed C12 v2
record wherever v2 has it; every derived value is computed here by its stated rule. Writes
Q01C-TOLERANCES.TEMPLATE.UNSIGNED.json and Q01C-CONTRACT.TEMPLATE.UNSIGNED.json (deterministic bytes). The human fields
(status, preregistered_by, preregistered_at) are left for the signer; Go's q01c.ParseTolerances refuses the template as it stands.
"""
import hashlib, json, os, sys

PIN = {
    'Q01_V3_RECORD': ('approved/C13/Q01-V3-TOLERANCES.json', '14e9fc63b7a14891351ab4a1120a393513da08c14e48f4491bd2986dd6de77a5'),
    'Q01_V2_RECORD': ('approved/C12/Q01-V2-TOLERANCES.json', 'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b'),
    'SCENARIO': ('proposals/COMPOUND/SCENARIO-DC1.md', 'a720b41eae981fb13ea7ed5802490f3c681225f4fb2bcd6d112963be9469675e'),
    'DESIGN': ('proposals/COMPOUND/design/REPORT.md', 'ad9fb93e41672b7301e2c9ae874c86c465d1e98d9b29efe7e80bad06625f19d1'),
    'OPERATOR_DECISION': ('go-inputs/OPERATOR-DECISION-COMPOUND-1.verbatim.json', 'a92d4c40bdda308b22d6ba85b52e6b714ab944232705f286ca2c1d6cb2045db1'),
    'OPERATOR_DELEGATION': ('go-inputs/OPERATOR-MESSAGE-C14-DELEGATED-LIVE.verbatim.md', '75814c72d41f97032a91c0eefc8bb20d313b157739ed7c43274546481f866106'),
    'SEALED_NOISE_EVIDENCE': ('ops/factory/compound/q01c/NOISE-SEALED-E2.json (lane compound-contract)', 'e0d62ea9a76970d849c48b8837faf2f4f724ae28e42d7088b60197e79a24f0b2'),
}
V3 = 'approved/C13/Q01-V3-TOLERANCES.json (b0a354d3, signed P Operator 2026-10-25T01:24:00Z)'
V2 = 'approved/C12/Q01-V2-TOLERANCES.json (ddf3e512, signed P Operator 2026-10-23T19:30:15Z)'


def sha(path):
    return hashlib.sha256(open(path, 'rb').read()).hexdigest()


def prov(kind, cls, source, rule='', review=None):
    p = {'kind': kind, 'class': cls, 'source': source, 'flag_for_review': (kind != 'REUSED') if review is None else review}
    if rule:
        p['rule'] = rule
    return p


def main(approved, out):
    v3p, v2p = os.path.join(approved, 'C13', 'Q01-V3-TOLERANCES.json'), os.path.join(approved, 'C12', 'Q01-V2-TOLERANCES.json')
    assert sha(v3p) == PIN['Q01_V3_RECORD'][1], 'v3 record sha'
    assert sha(v2p) == PIN['Q01_V2_RECORD'][1], 'v2 record sha'
    v3, v2 = json.load(open(v3p)), json.load(open(v2p))
    assert v3['status'] == v2['status'] == 'PREREGISTERED'
    for k in ['telemetry', 'timing', 'baseline', 'pre_injection', 'post_recovery', 'recovery_observation', 'baseline_reference']:
        assert v3[k] == v2[k], k
    assert v3['families']['F-SERVICE-LATENCY'] == v2['families']['F-SERVICE-LATENCY']
    assert v3['families']['F-POD-CRASH']['effect'] == v2['families']['F-POD-CRASH']['effect']
    assert v3['families']['F-POD-CRASH']['effect_window'] == v2['families']['F-POD-CRASH']['effect_window']
    fa, fb = v3['families']['F-SERVICE-LATENCY'], v3['families']['F-POD-CRASH']
    assert len(fa['effect']) == 1 and fa['effect'][0]['metric'] == 'target_http_p95_delta_s' and fa['effect'][0]['op'] == '>='
    a_eff = fa['effect'][0]['value']
    stat = v3['pre_injection']['non2xx_abs_delta']
    anchored = dict(v3['anchored_recovery'])
    assert anchored['actuators'] == ['F-POD-CRASH']
    tol = {
        'schema': 'arena.d9.q01c-tolerances.v1', 'contract': 'arena.d9.q01c.v1', 'status': 'UNSIGNED', 'preregistered_by': '', 'preregistered_at': '',
        'campaign_id': v3['campaign_id'], 'cluster_uid': v3['cluster_uid'], 'baseline_reference': v3['baseline_reference'],
        'scenario': 'S-DEPENDENT-COMPOUND/DC-1',
        'telemetry': v3['telemetry'], 'timing': v3['timing'], 'baseline': v3['baseline'], 'pre_injection': v3['pre_injection'],
        'post_recovery': v3['post_recovery'], 'recovery_observation': v3['recovery_observation'], 'anchored_member': anchored,
        'member_a': {'actuator': 'F-SERVICE-LATENCY', 'effect_window': fa['effect_window'], 'effect': fa['effect'], 'recovery': fa['recovery']},
        'member_b': {'actuator': 'F-POD-CRASH', 'effect_window': fb['effect_window'], 'effect': fb['effect'], 'recovery': fb['recovery']},
        'compound': {
            'schedule': {'a_apply_seconds': 180, 'b_apply_seconds': 300, 'ttl_seconds': 240},
            'recovery_grace_seconds': 300,
            'caller_latency_p95_delta_s': a_eff,
            'propagation': {'min_count': 1, 'min_ratio_excess': stat},
            'user_facing': {'p95_delta_s': a_eff, 'errors': {'min_count': 1, 'min_ratio_excess': stat}},
        },
        'sources': [{'role': r, 'path': p, 'sha256': s} for r, (p, s) in sorted(PIN.items())],
        'provenance': {
            'scenario': prov('SCOPE', 'IDENTITY', 'SCENARIO-DC1.md a720b41e (pre-registered 2026-10-25, operator decision a92d4c40)', 'the only scenario q01c judges'),
            'baseline_reference': prov('REUSED', 'OBSERVATION-LOGIC', V3 + ' baseline_reference (= v2)'),
            'telemetry': prov('REUSED', 'OBSERVATION-LOGIC', V3 + ' telemetry (= v2)'),
            'timing': prov('REUSED', 'OBSERVATION-LOGIC', V3 + ' timing (= v2); min_effect_seconds also bounds the A-only, B-effect, overlap and effect-phase intersection windows'),
            'baseline': prov('REUSED', 'OBSERVATION-LOGIC', V3 + ' baseline (= v2)'),
            'pre_injection': prov('REUSED', 'EFFECT-STANDARD', V3 + ' pre_injection (= v2), judged over [a_A - 180 s, a_A)'),
            'post_recovery': prov('REUSED', 'EFFECT-STANDARD', V3 + ' post_recovery (= v2), judged over the joint recovery window RJ'),
            'recovery_observation': prov('REUSED', 'OBSERVATION-LOGIC', V3 + ' recovery_observation (= v2): RJ starts this offset after the last removal / B anchored allowance'),
            'anchored_member': prov('REUSED', 'OBSERVATION-LOGIC', V3 + ' anchored_recovery (actuators, max_effect_after_removal_seconds 90, confirmation_evidence RECORDED)',
                                    'applied to member B (F01) of the compound with C2-C15 unchanged on B\'s own fault phase', review=True),
            'member_a': prov('REUSED', 'EFFECT-STANDARD', V3 + ' families.F-SERVICE-LATENCY (= v2)'),
            'member_b': prov('REUSED', 'EFFECT-STANDARD', V3 + ' families.F-POD-CRASH (effect = v2; recovery = v3 mandatory anchored criterion target_non2xx_ratio_delta <= 0.05)'),
            'compound.schedule': prov('SCOPE', 'IDENTITY', 'SCENARIO-DC1.md timing table; go lane AUTHORITY-REV4.md compound.schedule a_apply_s 180, b_apply_s 300, ttl_s 240',
                                      'used only as lower bounds on the sealed application instants (the schedule was not compressed)'),
            'compound.recovery_grace_seconds': prov('SCOPE', 'OBSERVATION-LOGIC', 'design REPORT.md ad9fb93e section 5 O2 (compound RecoveryGrace 5 min), accepted Q2 default (operator decision a92d4c40)',
                                                    'journal recovery_deadline - deadline must equal it (the v6 compound timing); the harness recovery must end by the recovery deadline'),
            'compound.caller_latency_p95_delta_s': prov('DERIVED', 'EFFECT-STANDARD', V3 + ' families.F-SERVICE-LATENCY.effect[0].value',
                                                        'equal to member A\'s signed effect threshold; applied to the p95 of downstream_duration_seconds over X\'s callers\' call slots to X (the caller-side view of the same latency)'),
            'compound.propagation.min_count': prov('FIRST_PRINCIPLES', 'EFFECT-STANDARD', 'SEALED_NOISE_EVIDENCE e0d62ea9: 0 non-ok of 87100 caller-side calls and 0 non-2xx of 89334 responses over 24 healthy windows (3600 s) of the 12 sealed E2 stages',
                                                   'zero-reference rule: at least one failure in the judged window on a series family with exactly zero failures in the same episode\'s pre-B reference [a_A - 180 s, a_B); a reference with any failure makes the excess unattributable (MISSING)'),
            'compound.propagation.min_ratio_excess': prov('DERIVED', 'EFFECT-STANDARD', V3 + ' pre_injection.non2xx_abs_delta',
                                                          'equal to the signed largest non-2xx ratio change still judged stationary: an excess must exceed it'),
            'compound.user_facing.p95_delta_s': prov('DERIVED', 'EFFECT-STANDARD', V3 + ' families.F-SERVICE-LATENCY.effect[0].value',
                                                     'equal to member A\'s signed effect threshold; applied to the front door\'s http p95 over the overlap vs its pre-injection p95'),
            'compound.user_facing.errors.min_count': prov('FIRST_PRINCIPLES', 'EFFECT-STANDARD', 'SEALED_NOISE_EVIDENCE e0d62ea9 (as compound.propagation.min_count)',
                                                          'the zero-reference rule on the front door\'s non-2xx responses over B\'s effect window'),
            'compound.user_facing.errors.min_ratio_excess': prov('DERIVED', 'EFFECT-STANDARD', V3 + ' pre_injection.non2xx_abs_delta', 'as compound.propagation.min_ratio_excess'),
        },
    }
    os.makedirs(out, exist_ok=True)
    tpath = os.path.join(out, 'Q01C-TOLERANCES.TEMPLATE.UNSIGNED.json')
    with open(tpath, 'w') as f:
        json.dump(tol, f, indent=1, sort_keys=True)
        f.write('\n')
    contract = make_contract(sha(tpath))
    with open(os.path.join(out, 'Q01C-CONTRACT.TEMPLATE.UNSIGNED.json'), 'w') as f:
        json.dump(contract, f, indent=1, sort_keys=True)
        f.write('\n')


def clause(cid, check, rule, cls, reuse, on_fail, review=None):
    return {'id': cid, 'check': check, 'rule': rule, 'class': cls, 'reuse': reuse, 'on_failure': on_fail,
            'flag_for_review': (not reuse.startswith('DIRECT_REUSE')) if review is None else review}


def make_contract(tsha):
    D = 'DIRECT_REUSE'
    C = [
        clause('V1', 'Q01C-TOL', 'record bytes hash to the run configuration pin; PREREGISTERED, named human, RFC 3339; bound to campaign and cluster; every reused value equal to the signed v3 value and every derived value equal to its derivation (Validate)', 'IDENTITY', D + ': q01 Q01-TOL (+ derivation enforcement, NEW)', 'pin or binding mismatch FAIL; invalid record MISSING', review=True),
        clause('V2', 'Q01C-ID', 'scenario S-DEPENDENT-COMPOUND/DC-1; roots exactly A=F-SERVICE-LATENCY then B=F-POD-CRASH on two distinct services, no slot, B pod_count 1; manifest episode/seed, scenario_shape and catalogue_id E4, scenario_version 6, faults exactly [A, B] in order; both journals bound', 'IDENTITY', 'NEW (q01 Q01-ID for two faults; refuses every E2 and every other pair, order or count)', 'FAIL; unreadable MISSING'),
        clause('V3', 'Q01C-TOPOLOGY', 'proveDependent re-derived from the sealed world: X->Y synchronous call slot(s), at least one required synchronous call from X to Y in X\'s configuration, Y consumes no queue, X not in Y\'s downstream closure, neither X nor Y the front door or an entry service, X has a caller call slot, X on a synchronous path (calls and routes) from the front door; equal to the sealed compound_proof', 'IDENTITY', 'NEW (inverse of proveIndependent; the required-call clause is new: without it B cannot propagate through X by construction; the front-door path clause is new, refuse-only, after the independent contract review m3)', 'FAIL; unreadable world MISSING'),
        clause('V3N', 'Q01C-NOCASCADE', 'A alone times out no hop upstream of X (q01c.NoCascadeIndex, rule DC1_A_ALONE_NO_UPSTREAM_TIMEOUT_WORST_BRANCH_V1): on the frozen request-amplification model of the sealed world (worldgen.EvaluateRequestAmplification over every sealed service configuration, world.json traffic entries and async provider), every executable synchronous call and front-door route into X or an ancestor of X keeps WorstLatencyMs + A\'s latency added along the target\'s worst branch (latency_ms once per execution of X on it: sequential calls summed, a parallel run its waves x its largest, a route its slowest target) strictly below its timeout_ms', 'IDENTITY', 'NEW (C14 integration, independent contract review MAJOR-1 (iii): a refuse-only re-check inside q01c of the pre-registered C-NOCASCADE world rule; no free number: the frozen generator model, A\'s sealed latency_ms and the sealed timeouts; the C14 lr-preseed-go reports the same function for the scheduled world and the pre-seed gate requires it PASS)', 'FAIL; unreadable world or unevaluable model MISSING', review=True),
        clause('V4', 'Q01C-GATE-A', 'both sequential Gate-A stages QUALIFIED at the roots\' exact bindings, A before B, distinct receipts, stage verdict copies equal to the ledger', 'IDENTITY', 'NEW (two-root form of the controller admission precondition)', 'NOT_QUALIFIED or mismatch FAIL; absent MISSING'),
        clause('V5', 'Q01C-GATE-A-GAP', 'baseline start - the later Gate-A verdict >= timing.min_gate_a_gap_seconds', 'OBSERVATION-LOGIC', D + ': q01 Q01-GATE-A-GAP (from B\'s, the last, Gate-A verdict, as d9_q01.go)', 'FAIL', review=False),
        clause('V6', 'Q01C-DISPOSITION', 'TRAINABLE / ARCHIVED / COMPLETE / archive complete', 'IDENTITY', D + ': q01 Q01-DISPOSITION', 'FAIL'),
        clause('V7', 'Q01C-CAPTURE', 'final telemetry, streaming log capture and final logs complete (DQ v4 pod-identity exception)', 'OBSERVATION-LOGIC', D + ': q01 Q01-CAPTURE (code ported unchanged)', 'MISSING'),
        clause('V8', 'Q01C-WINDOWS', 'baseline < observation; a_A < a_B < r_A (B strictly after A and while A active); r_B > a_B; recoveries after removals inside the observation; minimum lengths (baseline, pre-injection, A-only, B effect, overlap, both recoveries, joint judged recovery)', 'OBSERVATION-LOGIC', 'NEW (q01 Q01-WINDOWS extended to the compound windows; the minimums are the signed timing values)', 'order FAIL; short MISSING'),
        clause('V9', 'Q01C-TELEMETRY', 'export of the episode namespace spans baseline..RJ end; http, http duration, downstream calls, downstream duration, up (+ queues) cover every judged window', 'OBSERVATION-LOGIC', 'NEW (q01 Q01-TELEMETRY + the caller-side series)', 'MISSING; foreign namespace FAIL'),
        clause('V10', 'Q01C-BASELINE', 'harness baseline within baseline tolerances', 'EFFECT-STANDARD', D + ': q01 Q01-BASELINE', 'FAIL'),
        clause('V11', 'Q01C-PRE-INJECTION', 'namespace stationarity over [a_A - 180 s, a_A) vs baseline (pre_injection)', 'EFFECT-STANDARD', 'STRICTER NON-REUSE of q01 v3 Q01-PRE-INJECTION (independent contract review m2): the signed stationarity values are reused unchanged, but v3\'s QueueDrain re-judgement (evaluate_v3.go queueDrainDrained, applied to any family when the record carries queue_drain) is NOT applied, so a world that declares queues and whose backlog drains monotonically can FAIL here where single-family v3 would PASS; never looser', 'FAIL', review=True),
        clause('ACT1', 'Q01C-APPLY-A/-B', 'journal APPLIED and = manifest within skew; applied no earlier than its pre-registered instant (t0 + 180 / 300 s - skew); harness effect criterion OBSERVED; the fault\'s own actuator read of its first window (A: A_ONLY delayed_ops; B: B_EFFECT crashed_path_ops) >= 1 with exercised >= affected', 'EFFECT-STANDARD', 'NEW (q01 Q01-APPLY per member + the sealed actuator read)', 'FAIL; unusable read MISSING'),
        clause('ACT2', 'Q01C-REMOVE-A/-B', 'journal removed_at after applied_at and = manifest cleared_at within skew', 'OBSERVATION-LOGIC', D + ': q01 Q01-REMOVE per member', 'FAIL'),
        clause('ACT3', 'Q01C-READS', 'both faults\' compound_reads and the call-slot reads exist for exactly A_ONLY [a_A, a_B), B_EFFECT [a_B, a_B + 60 s), OVERLAP [a_B, r_A), POST [max(r_A, r_B) + 20 s, window end) within skew, readable, natural, with every judged observation and every X-caller and X->Y slot', 'OBSERVATION-LOGIC', 'NEW (design finding 3: the per-window reads are sealed only in v6)', 'window mismatch FAIL; absent/unreadable MISSING'),
        clause('OVL', 'Q01C-OVERLAP', '[a_B, a_B + 60 s] inside A\'s active interval; X http p95 delta over [a_B, a_B + 60 s] >= member A\'s 0.24 s; A\'s B_EFFECT read delayed_ops == exercised_ops >= 1 (every request to X delayed throughout B\'s effect window: the latency applies to every request while present, sealed F02 Gate-A effect read 91 of 91 on lr-case-p22); the harness effect phases of A and B intersect >= timing.min_effect_seconds', 'EFFECT-STANDARD', 'NEW (member A\'s signed threshold re-applied in B\'s effect window; the full-coverage read rule is FIRST_PRINCIPLES; the intersection uses the signed minimum effect length)', 'FAIL; uncovered MISSING'),
        clause('HA', 'Q01C-EFFECT-A', 'over AJ = [a_A + 15 s, a_B): X http p95 delta >= 0.24 s (member A signed effect, its signed 15 s start offset, the window truncated at B\'s application); X\'s callers\' call-slot p95 delta >= 0.24 s; A\'s A_ONLY read delayed_ops >= 1', 'EFFECT-STANDARD', 'DIRECT_REUSE for X (window truncated at a_B: flagged); NEW for the caller-side clause', 'FAIL; uncovered MISSING', review=True),
        clause('HB', 'Q01C-EFFECT-B', 'target_pod_replaced(Y) >= 1 (q01 rule: Y\'s pods unchanged from baseline to a_B, none of them reporting in B\'s harness recovery window, one does); B\'s B_EFFECT read crashed_path_ops >= 1; X->Y call-slot read over B_EFFECT failed >= 1', 'EFFECT-STANDARD', 'DIRECT_REUSE for the pod replacement; NEW for the X->Y edge clause', 'FAIL; uncovered MISSING', review=True),
        clause('DIST', 'Q01C-DISTINCT', 'B\'s signature absent before B: B\'s A_ONLY read crashed_path_ops == 0 with calls exercised; X->Y call-slot read over A_ONLY failed == 0; Prometheus X->Y non-ok == 0 and X 502 == 0 over [a_A - 180 s, a_B); Y\'s pods unchanged before a_B', 'EFFECT-STANDARD', 'NEW (zero-reference rule, FIRST_PRINCIPLES from SEALED_NOISE_EVIDENCE)', 'FAIL; uncovered MISSING'),
        clause('HP', 'Q01C-PROPAGATION', 'over XB = [a_B, a_B + 60 s] vs the pre-B reference [a_A - 180 s, a_B): zero-reference excess (>= 1 failure, ratio excess > 0.005, reference exactly 0) on (1) X->Y downstream_calls_total non-ok, (2) X http_requests_total status 502, (3) X\'s callers\' downstream_calls_total non-ok to X; and the harness X-caller call-slot reads: failed >= 1 in B_EFFECT, 0 in A_ONLY', 'EFFECT-STANDARD', 'NEW (min_ratio_excess = signed pre_injection.non2xx_abs_delta; min_count FIRST_PRINCIPLES)', 'below threshold FAIL; non-quiet reference or uncovered MISSING'),
        clause('UF', 'Q01C-USER-FACING', 'latency arm: front door http p95 over the overlap [a_B, r_A] minus its pre-injection p95 >= 0.24 s; OR error arm: front door non-2xx zero-reference excess over XB; PASS if either arm passes, FAIL if both fail, else MISSING', 'EFFECT-STANDARD', 'NEW (member A\'s signed threshold at the user-facing entry; the zero-reference rule)', 'both arms FAIL: FAIL; else MISSING'),
        clause('R1', 'Q01C-RECOVERY-A', 'journal RECOVERY_VERIFIED / RECOVERED, harness RECOVERED, recovery class RECOVERED; journal recovery_deadline - deadline = 300 s; harness recovery ends by the recovery deadline', 'OBSERVATION-LOGIC', D + ': q01 Q01-RECOVERY for A (+ the v6 grace identity, NEW: recovery_deadline - deadline = 300 s, the compound RecoveryGrace Q2, flagged for review after the independent contract review m1, which ruled it acceptable)', 'FAIL', review=True),
        clause('R2', 'Q01C-RECOVERY-B', 'q01 agreement for B, or only where it fails the C13 v3 anchored-recovery exception C2-C15 on B\'s own fault phase, journal and Y\'s pods (marker ANCHORED_RECOVERY_EXCEPTION); grace as R1', 'OBSERVATION-LOGIC', 'DIRECT_REUSE of v3 C2-C15 (applied to a compound member: flagged)', 'FAIL', review=True),
        clause('R3', 'Q01C-DRAIN', 'O2: each fault carries drain_checks; >= 1 credited (drained, not deferred); none credited before the other fault\'s journal removal', 'OBSERVATION-LOGIC', 'NEW (consumes the go lane\'s O2 record)', 'FAIL; absent MISSING'),
        clause('R4', 'Q01C-RECOVERY-WINDOW', 'q01 v2 in-flight proof for RJ = [max(r_A, r_B, a_B + 90 s) + 20 s, later harness recovery end] against the last removal (scrape instants, duration-histogram bound)', 'OBSERVATION-LOGIC', D + ': q01 Q01-RECOVERY-WINDOW (http group; window after both removals: flagged)', 'MISSING', review=True),
        clause('R5', 'Q01C-POST-RECOVERY', 'namespace stationarity over RJ vs baseline (post_recovery), gauges over [T_clear, R end]', 'EFFECT-STANDARD', 'STRICTER NON-REUSE of q01 v3 Q01-POST-RECOVERY over the joint window (independent contract review m2): the signed post_recovery values are reused unchanged, but v3\'s QueueDrain re-judgement is NOT applied (a monotonically draining post-removal queue backlog can FAIL where single-family v3 would PASS); never looser', 'FAIL; not judged MISSING', review=True),
        clause('R6', 'Q01C-FAMILY-RECOVERY-A/-B', 'over RJ: X http p95 delta <= 0.1 s (member A signed recovery); Y non-2xx ratio delta <= 0.05 (member B signed, v3 mandatory anchored criterion)', 'EFFECT-STANDARD', D + ': q01 Q01-FAMILY-RECOVERY per member over the joint window', 'FAIL; not judged MISSING', review=True),
        clause('R7', 'Q01C-POST-READS', 'POST reads: A delayed_ops 0, B crashed_path_ops 0, both mutation_present 0 with operations exercised; X->Y call-slot read failed 0 of > 0', 'EFFECT-STANDARD', 'NEW (the v3 C11 confirmation rule applied to both members and the X->Y edge)', 'FAIL; unusable MISSING'),
    ]
    hyps = {
        'H-VALID': ['Q01C-TOL', 'Q01C-ID', 'Q01C-TOPOLOGY', 'Q01C-NOCASCADE', 'Q01C-GATE-A', 'Q01C-GATE-A-GAP', 'Q01C-DISPOSITION', 'Q01C-CAPTURE', 'Q01C-WINDOWS', 'Q01C-TELEMETRY', 'Q01C-BASELINE', 'Q01C-PRE-INJECTION'],
        'H-ACT': ['Q01C-APPLY-A', 'Q01C-APPLY-B', 'Q01C-REMOVE-A', 'Q01C-REMOVE-B', 'Q01C-READS'],
        'H-OVL': ['Q01C-OVERLAP'], 'H-A': ['Q01C-EFFECT-A'], 'H-B': ['Q01C-EFFECT-B'], 'H-DIST': ['Q01C-DISTINCT'], 'H-P': ['Q01C-PROPAGATION'],
        'H-UF': ['Q01C-USER-FACING'],
        'H-R': ['Q01C-RECOVERY-A', 'Q01C-RECOVERY-B', 'Q01C-DRAIN', 'Q01C-RECOVERY-WINDOW', 'Q01C-POST-RECOVERY', 'Q01C-FAMILY-RECOVERY-A', 'Q01C-FAMILY-RECOVERY-B', 'Q01C-POST-READS'],
    }
    return {
        'schema': 'day9.local-research.q01c-contract.v1', 'status': 'UNSIGNED', 'contract': 'arena.d9.q01c.v1', 'scenario': 'S-DEPENDENT-COMPOUND/DC-1',
        'verdict_schema': 'arena.d9.q01c-verdict.v1', 'tolerances_schema': 'arena.d9.q01c-tolerances.v1',
        'tolerances_template': {'path': 'ops/factory/compound/q01c/Q01C-TOLERANCES.TEMPLATE.UNSIGNED.json', 'sha256': tsha},
        'parents': [{'contract': 'arena.d9.q01.v3', 'record': PIN['Q01_V3_RECORD'][0], 'sha256': PIN['Q01_V3_RECORD'][1]},
                    {'contract': 'arena.d9.q01.v2', 'record': PIN['Q01_V2_RECORD'][0], 'sha256': PIN['Q01_V2_RECORD'][1]}],
        'gating': 'every hypothesis is GATING (operator delegation 75814c72: both activations, measured temporal overlap, distinct effects, caller-to-callee interaction, user-facing degradation, independently verified recovery); nothing is reported-only',
        'hypotheses': hyps,
        'outcome_rules': {'PASS': 'every required check present and PASS', 'REJECT': 'any check FAIL', 'INCONCLUSIVE': 'no FAIL, and any check MISSING (or any other non-PASS status) or any required check absent',
                          'never': 'missing evidence is never PASS; an INCONCLUSIVE or REJECT is preserved and never re-judged'},
        'clauses': C,
        'classification': {'OBSERVATION-LOGIC': 'how and over which sealed window a quantity is observed', 'EFFECT-STANDARD': 'the threshold an observed quantity must meet', 'IDENTITY': 'which episode, scenario, roots and topology are judged'},
        'disclosures': [
            'q01c is DC-1 specific: any other scenario, pair, order, relation or fault count is refused; it is not a general compound framework',
            'every reused number is the signed C13 v3 value (identical to C12 v2 wherever v2 has it); derived numbers are equalities to signed values; the two min_count values are the zero-reference rule (no free number)',
            'the zero-reference rule is justified by the sealed single-family evidence (SEALED_NOISE_EVIDENCE e0d62ea9): 0 non-ok caller-side calls of 87100 and 0 non-2xx of 89334 responses over 24 healthy windows; a reference window with any failure makes H-P (and the H-UF error arm) INCONCLUSIVE, never PASS',
            'A\'s latency can itself produce errors upstream, and at 600 ms it did in BOTH sealed F02 E2 stages, so it is the norm rather than an edge case (R1, re-cited after the independent contract review MAJOR-1): lr-case-p22 (X svc-011) had 48 non-ok of 740 caller-side calls in A\'s first 60 s (svc-007/c2 to X failed 16 of 18; the front door\'s r0 failed 16 of 37: the front door timed out and cancelled the entry service\'s calls), and lr-case-p24 (X svc-016) had 45 non-ok of 2,852. In such a world the pre-B reference is not quiet and H-P is INCONCLUSIVE; a near-threshold world could attribute A-only failures to B (review estimate <= 0.148 per episode). World selection must exclude it (pre-seed gate C-NOCASCADE, its sealed record bound by the campaign manifest), and q01c re-checks it itself (Q01C-NOCASCADE, which refuses both sealed worlds; the single-addition timeout index alone passes both)',
            'PRE-INJECTION and POST-RECOVERY reuse the signed v3 stationarity values but NOT v3\'s queue-drain re-judgement (evaluate_v3.go queueDrainDrained): stricter than v3 in a world that declares queues (a genuine compound whose post-removal queue backlog drains monotonically could REJECT where a single-family F02 would PASS); never looser (independent contract review m2). Selection may prefer a world with no queue on X\'s path; it is not required',
            'H-UF does not attribute: its latency arm can pass on A\'s effect alone (the operator requires user-facing degradation during the compound, not a B-specific one); TOPOLOGY requires X to lie on a synchronous path from the front door, so the front door observes the compound (independent contract review m3)',
            'propagation is judged on Prometheus counters and the harness call-slot reads, not on trace span pairs (trace topology is not read by any evaluator today)',
            'a failure scraped in the gap between the last scrape at or before a_B and a_B counts in B\'s window; the A-only reference proves the gap\'s series quiet up to that scrape (bounded by the scrape interval)',
            'B\'s recovery may use the C13 v3 anchored exception (DEF-033) on B\'s own phase: count every ANCHORED_RECOVERY_EXCEPTION marker',
            'the fixed 60 s onset (Q1) and the O2 deferred drain with a 5 min compound grace (Q2) are accepted defaults; q01c checks the grace in both journals',
            'compound episodes are kept out of DAY9-ML (Q9); the 8/9 individual-family score is unchanged',
        ],
        'non_retroactivity': {'rule': 'q01 (v1, v2, v3) is not modified; every sealed C12/C13 Q01 verdict replays byte-identically under q01; q01c refuses every sealed E2 stage (TestQ01CNonRetroactivity)',
                              'q01_source': 'arena/internal/factory/q01/*.go unchanged (sha256 pinned by the test)'},
        'preconditions_before_signing': [
            'independent contract review of compound-lane-contract (every clause with flag_for_review true ruled on)',
            'the go lane seals every INTERFACE.md input (compound_reads, compound_edges, drain_checks, B member semantics C13_ADAPTIVE_EFFECT_MEMBER_V1) and calls q01c.Evaluate at the compound slot',
            'the world-selection rule excludes worlds in which A\'s latency alone fails calls upstream of X (cross-lane requirement; C-NOCASCADE, independently reviewed; its sealed record for the selected world and X bound by sha256 in the immutable campaign manifest)',
            'campaign_id and cluster_uid re-confirmed; the record signed (PREREGISTERED, named human, RFC 3339) before any compound outcome exists',
        ],
    }


if __name__ == '__main__':
    main(sys.argv[1], sys.argv[2])
