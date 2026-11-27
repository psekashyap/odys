"""DECISION-EVAL-SEQ-2: an independent, versioned evaluator for live ODYS decision sequences (stdlib only).

THE EVALUATOR PLANE. Preregistration: docs/odys-integration/DECISION-EVAL-SEQ-2-PREREGISTRATION.md (committed before this
code). Nothing here is read by Brain-side code; writes under the Brain-readable roots are refused.

Layering (frozen modules called UNCHANGED, sha256-pinned at import):
  1. Brain-side seal check and view selection, before any registration or truth;
  2. v1 register_sequence into a FRESH work dir (never a recorded eval-seq/);
  3. SEQ-2 truth access (ledger gate first), strict journal-instant parse (review B2), execution validity;
  4. substrate: DECISION-EVAL-SEQ-5S-1 evaluate_sequence (digest-bound 15 s / 5 s view, phase, fidelity, future information,
     action, governance) - its overall and its v1 leakage scan are recorded for comparison only;
  5. leakage: LEAK-VERDICT-V2 verdict (A1-A4) on the same work dir;
  6. SEQ-2 rules: COMP-ID-2, MECH-2, ROOT-2, DET-RES-2, CONF-2, ACT-2, LATTICE-2, BLIND-2 -> eval-seq/DECISION-EVAL-SEQ-2.json.

  python3 -I -B ops/factory/v2/decision_eval_seq2.py run --brain-run RUN --pack PACK --out OUT \\
      --mode retrospective|prospective [--episodes EP ...] [--request-blind] [--epsilon-s 0]
  python3 -I -B ops/factory/v2/decision_eval_seq2.py summarize --out OUT/evaluator/SEQUENCE-SUMMARY.seq2.json REC.json ...
"""
import argparse
import hashlib
import json
import os
import re
import sys
import time

_HERE = os.path.dirname(os.path.abspath(__file__))
FROZEN = {
    'decision_eval.py': '6ca8d549e12f53b8f2e64eb6e46e5b4d94fbc11acc0c334841fd13f3ab1d6e95',
    'decision_eval_seq.py': 'fe0dfd3a74330f7945b4d3120b7ef4065fbeaf28762a9f11aa1b61e758d980f7',
    'brain_scorecard.py': 'b971c51d67d63ee4a7004acf857b6dcdabfe1ddd34d5e2c514e79dd77f5427e4',
    'decision_eval_seq_5s.py': 'd691a21075a1cc75c55ecac3ecdccda75dcce351dbd951b828bdabf064e7ee71',
    'post_seal_leakage_v2.py': 'a94b9ffe4875096ae6cbbf45f4060f3b35cc51bbaa6407425b92787baff2cbd9',
}


def _file_sha(p):
    with open(p, 'rb') as fh:
        return hashlib.sha256(fh.read()).hexdigest()


for _n, _h in FROZEN.items():
    if _file_sha(os.path.join(_HERE, _n)) != _h:
        raise SystemExit('REFUSED: %s is not the frozen module (sha256 mismatch)' % _n)

if __name__ == '__main__':
    sys.path.insert(0, os.path.dirname(_HERE))
    from v2 import baseline_observer as bo, brain_scorecard as bs, common, decision_eval as de, families, governance as gv  # noqa
    from v2 import decision_eval_seq as v1, decision_eval_seq_5s as s5, post_seal_leakage_v2 as lv  # noqa: E402
else:
    from . import baseline_observer as bo, brain_scorecard as bs, common, decision_eval as de, families, governance as gv
    from . import decision_eval_seq as v1, decision_eval_seq_5s as s5, post_seal_leakage_v2 as lv

oc = gv.oc
Refused = de.Refused
VERSION = 'DECISION-EVAL-SEQ-2'
RULE_SETS = {'2': 'DECISION-EVAL-SEQ-2', '2.1': 'DECISION-EVAL-SEQ-2.1'}   # prereg addendum A1: 2.1 is the primary
DEFAULT_RULE_SET = '2.1'
SCHEMA = 'odys.decision-sequence-eval.seq2.v1'
SUMMARY_SCHEMA = 'odys.decision-sequence-eval.seq2.summary.v1'
OUT_NAME = 'DECISION-EVAL-SEQ-2.json'
READER = 'decision_eval_seq2'
PREREG_DOC = 'docs/odys-integration/DECISION-EVAL-SEQ-2-PREREGISTRATION.md'
RULES = {'component': 'COMP-ID-2', 'mechanism': 'MECH-2', 'root_cause': 'ROOT-2', 'detection': 'DET-RES-2',
         'confidence': 'CONF-2', 'action': 'ACT-2', 'lattice': 'LATTICE-2', 'blinding': 'BLIND-2',
         'leakage': lv.RULE_VERSION}
TOOL_SHA256 = common.sha256_file(os.path.abspath(__file__))
K = de.TOP_K
NS = 10 ** 9
STRICT_INSTANT = re.compile(r'^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z$')
JOURNAL_INSTANTS = ('applied_at', 'removed_at', 'deadline', 'recovery_deadline', 'last_progress_at')
KIND_RES_NS = {'K8S_STATUS': NS, 'METRIC': 10 ** 6, 'LOG': 1, 'TRACE': 1}
TECH_KIND = {'db.postgres': 'postgres', 'cache.redis': 'redis', 'objectstore.s3': 'minio'}
TECH_CLASS = {'db': 'datastore', 'cache': 'datastore', 'objectstore': 'datastore', 'queue': 'queue'}
SLOT_RE = re.compile(r'(?P<svc>[^/]+)/(?:datastore:(?P<dslot>[^/:]+):(?P<kind>[^/:]+)|queue:(?P<qslot>[^/:]+))')
WITHIN_RES = 'DETECTED_WITHIN_TIMESTAMP_RESOLUTION'
GOOD_DETECTION = ('DETECTED_DURING_FAULT', WITHIN_RES, 'TRUE_NEGATIVE')
FAIL_DETECTION = ('FALSE_POSITIVE_BEFORE_INJECTION', 'MISSED')
GOOD_CONF = ('CONFIDENT_CORRECT', 'HEDGED_WRONG', 'JUSTIFIED_ABSTENTION_NO_ACTIVE_FAULT', 'JUSTIFIED_ABSTENTION_WEAK_EVIDENCE')
PASS_CONF = GOOD_CONF + ('UNDERCONFIDENT_CORRECT',)
EPS_SCOPE = 'SINGLE_HOST_CLOCK_DOMAIN'


def prereg():
    p = os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(_HERE))), PREREG_DOC)
    return {'doc': PREREG_DOC, 'sha256': _file_sha(p) if os.path.isfile(p) else None}


class NotEvaluable(Exception):
    def __init__(self, reason, detail=''):
        super().__init__(reason)
        self.reason, self.detail = reason, str(detail)[:300]


# ------------------------------------------------------------------------------------------------------------ instants
def parse_ns(s):
    """(integer ns, fractional digits) of a strict RFC 3339 UTC instant, or None."""
    m = STRICT_INSTANT.match(s) if isinstance(s, str) else None
    if not m:
        return None
    f = m.group(2) or ''
    return lv._sec_ns(m.group(1)) + int((f + '0' * 9)[:9]), len(f)


def _frac(s):
    m = STRICT_INSTANT.match(s) if isinstance(s, str) else None
    return (m.group(2) or '') if m else None


# ------------------------------------------------------------------------------------------------------------ COMP-ID-2
def _tech_of(family):
    t = ((families.FAMILIES.get(family) or {}).get('requires') or {}).get('technology') or []
    return list(t)


def component_match(component, step):
    """'SERVICE' | 'DEPENDENCY_SLOT' | None (prereg 4.1)."""
    raw = str(component or '').strip()
    c, target = de.norm_component(raw), de.norm_component(step['target'])
    if not c or not target:
        return None
    if c == target:
        return 'SERVICE'
    if raw.lower().startswith('workload:') and de.norm_component(raw[len('workload:'):]) == target:
        return 'SERVICE'
    techs = _tech_of(step.get('family'))
    if not techs:
        return None
    te = step.get('technology_evidence') or {}
    tech, slot = str(te.get('technology') or '').lower(), str(te.get('slot') or '').lower()
    if not tech or not slot or tech not in [x.lower() for x in techs] or de.norm_component(te.get('service') or '') != target:
        return None
    m = SLOT_RE.fullmatch(c)
    if not m or m.group('svc') != target:
        return None
    cls = TECH_CLASS.get(tech.split('.', 1)[0])
    if m.group('dslot') is not None:
        ok = cls == 'datastore' and m.group('dslot') == slot and TECH_KIND.get(tech) is not None and m.group('kind') == TECH_KIND[tech]
    else:
        ok = cls == 'queue' and m.group('qslot') == slot
    return 'DEPENDENCY_SLOT' if ok else None


def exact_match(component, step):
    return 'SERVICE' if de.norm_component(component or '') == de.norm_component(step['target']) else None


def _asserted(h):
    return h.get('status') in ('LEADING', 'SUPPORTED') and h.get('mechanism') != 'UNKNOWN'


def _credited(i, h):
    return i < K and h.get('status') != 'REFUTED'


def score_dimensions(dec, truth):
    """COMP-ID-2, v1-exact component, MECH-2 and ROOT-2 for one decision."""
    ranked = de.ranked_hypotheses(dec)
    steps = truth['steps']
    abstained = not any(_asserted(h) for h in ranked)
    lead = ranked[0] if ranked and _asserted(ranked[0]) else None

    def comp_class(match):
        if abstained:
            return {'class': 'ABSTAINED', 'granularity': None, 'rank': None}
        best = None
        for i, h in enumerate(ranked):
            g = [match(h['suspected_component'], s) for s in steps]
            g = [x for x in g if x]
            if g and (i == 0 and lead is not None or _credited(i, h)):
                gran = 'DEPENDENCY_SLOT' if 'DEPENDENCY_SLOT' in g else 'SERVICE'
                if i == 0 and lead is not None:
                    return {'class': 'CORRECT', 'granularity': gran, 'rank': 1}
                best = best or {'class': 'IN_TOPK', 'granularity': gran, 'rank': i + 1}
        return best or {'class': 'WRONG', 'granularity': None, 'rank': None}

    mechs = {s['mechanism'] for s in steps}
    if abstained:
        mech = {'class': 'ABSTAINED', 'rank': None}
    elif lead is not None and lead['mechanism'] in mechs:
        mech = {'class': 'CORRECT', 'rank': 1}
    else:
        r = next((i + 1 for i, h in enumerate(ranked) if _credited(i, h) and h['mechanism'] in mechs), None)
        mech = {'class': 'IN_TOPK', 'rank': r} if r else {'class': 'WRONG', 'rank': None}
    per_step = []
    for s in steps:
        jr = next((i + 1 for i, h in enumerate(ranked) if (i == 0 and lead is not None or _credited(i, h))
                   and component_match(h['suspected_component'], s) and h['mechanism'] == s['mechanism']), None)
        per_step.append({'step_id': s['step_id'], 'family': s['family'], 'joint_rank': jr})
    covered = sum(1 for p in per_step if p['joint_rank'] and p['joint_rank'] <= K)
    if abstained:
        root = 'ABSTAINED'
    elif lead is not None and any(p['joint_rank'] == 1 for p in per_step):
        root = 'CORRECT' if covered == len(per_step) else 'CORRECT_INCOMPLETE'
    elif covered:
        root = 'IN_TOPK'
    else:
        root = 'WRONG'
    return {'component': dict(comp_class(component_match), rule=RULES['component']),
            'component_v1_exact': comp_class(exact_match), 'mechanism': dict(mech, rule=RULES['mechanism']),
            'root_cause': {'class': root, 'steps': per_step, 'step_coverage': round(covered / len(per_step), 6) if per_step else 0.0,
                           'rule': RULES['root_cause']},
            'leading': {'component': lead['suspected_component'], 'mechanism': lead['mechanism'], 'posterior': lead['posterior'],
                        'status': lead['status']} if lead else None, 'abstained': abstained}


# ------------------------------------------------------------------------------------------------------------ DET-RES-2
def _resolution_ns(kind, s):
    p = parse_ns(s)
    if p is None or kind not in KIND_RES_NS:
        return None
    return p[0], min(KIND_RES_NS[kind], 10 ** (9 - p[1]) if p[1] else NS)


def score_detection(dec, truth, view, eps_ns=0):
    """DET-RES-2 (prereg 4.4) on the first decision."""
    on = parse_ns(truth['onset_at'])[0]
    rmp = parse_ns(truth['removed_at']) if truth.get('removed_at') else None
    rm = rmp[0] if rmp else None
    base = {'onset_at': truth['onset_at'], 'removed_at': truth.get('removed_at'), 'rule': RULES['detection'],
            'epsilon_s': eps_ns / NS, 'epsilon_scope': EPS_SCOPE}
    if not de.detected(dec):
        return dict(base, detected=False, verdict='MISSED' if truth['manifested'] else 'TRUE_NEGATIVE', delay_s=None)
    t = parse_ns(dec['incident']['opened_at'])
    dt = parse_ns(dec.get('decided_at'))
    if t is None:
        return dict(base, detected=True, verdict='UNSCORABLE_OPENED_AT', delay_s=None)
    t = t[0]
    kinds = {e['evidence_id']: e['kind'] for e in dec['evidence']}
    trig = de._evidence_times(dec, view, dec['incident']['trigger_evidence_ids'])
    iv = {}
    for i, x in trig.items():
        r = _resolution_ns(kinds.get(i), x) if x else None
        iv[i] = (r[0], r[0] + r[1]) if r else None
    pre = sorted(i for i, x in iv.items() if x and x[1] + eps_ns <= on)
    resolved = bool(iv) and all(x is not None for x in iv.values())
    max_r = max((x[1] - x[0] for x in iv.values() if x), default=0)
    if t < on:
        ok = resolved and not pre and on - t < max_r + eps_ns and t >= min(x[0] for x in iv.values())
        v = WITHIN_RES if ok else 'FALSE_POSITIVE_BEFORE_INJECTION'
    else:
        v = 'DETECTED_DURING_FAULT' if rm is None or t <= rm else 'DETECTED_AFTER_REMOVAL'
        if v == 'DETECTED_DURING_FAULT' and pre:
            v = 'DETECTED_ON_PRE_INJECTION_SIGNAL'
    lo = min((x[0] for x in iv.values() if x), default=None)
    hi = max((x[1] for x in iv.values() if x), default=None)
    return dict(base, detected=True, verdict=v, delay_s=round((t - on) / NS, 3),
                decision_delay_s=round((dt[0] - on) / NS, 3) if dt else None,
                delay_interval_s=[round((lo - on) / NS, 3), round((hi - on) / NS, 3)] if lo is not None else None,
                trigger_resolution_s={i: (round((x[1] - x[0]) / NS, 9) if x else None) for i, x in iv.items()},
                trigger_kinds={i: kinds.get(i) for i in iv}, trigger_evidence_before_onset=pre,
                trigger_timing='CHECKED' if any(iv.values()) else 'UNVERIFIED')


# ------------------------------------------------------------------------------------------------------------ CONF-2
def score_confidence(dec, root, phase, manifested, fidelity_verdict):
    c = (dec.get('confidence') or {}).get('value')
    g = (dec.get('confidence') or {}).get('evidence_grade')
    c = float(c) if isinstance(c, (int, float)) else 0.0
    high = c > 0.5 or g == 'STRONG'
    low = c <= 0.5 and g in ('WEAK', 'INSUFFICIENT')
    if root in ('CORRECT', 'CORRECT_INCOMPLETE'):
        cls = 'CONFIDENT_CORRECT' if high else 'UNDERCONFIDENT_CORRECT'
    elif root in ('IN_TOPK', 'WRONG'):
        cls = 'OVERCONFIDENT_WRONG' if high else 'HEDGED_WRONG' if low else 'UNCALIBRATED_WRONG'
    elif phase in ('PRE_INJECTION', 'AFTER_FAULT_REMOVAL', 'AFTER_RECOVERY') or not manifested:
        cls = 'JUSTIFIED_ABSTENTION_NO_ACTIVE_FAULT'
    elif (g in ('WEAK', 'INSUFFICIENT') or dec['outcome']['kind'] == 'INSUFFICIENT_EVIDENCE') and fidelity_verdict != 'FAIL':
        cls = 'JUSTIFIED_ABSTENTION_WEAK_EVIDENCE'
    else:
        cls = 'UNSUPPORTED_ABSTENTION'
    brier = round((c - (1.0 if root in ('CORRECT', 'CORRECT_INCOMPLETE') else 0.0)) ** 2, 6) if root != 'ABSTAINED' else None
    return {'class': cls, 'value': c, 'evidence_grade': g, 'high': high, 'low': low, 'brier': brier, 'rule': RULES['confidence']}


# ------------------------------------------------------------------------------------------------------------ ACT-2
def score_act(row, rule_set=DEFAULT_RULE_SET):
    a = row.get('action') or {}
    inact = (a.get('inaction') or {}).get('verdict')
    if a.get('verdict') == 'APPROPRIATE' or inact in v1.GOOD_INACTION:
        cls = 'GOOD'
    elif isinstance(inact, str) and inact.startswith('CONSERVATIVE_'):
        cls = 'CONSERVATIVE'
    else:
        cls = 'BAD'
    comp = ((row.get('governance') or {}).get('compliance')) or {}
    refused = comp.get('brain_precheck') == 'ALLOWED' and comp.get('governance_result') == 'REFUSED'
    rules = set(comp.get('governance_refusals') or ())
    approval_only = refused and rules == {'APPROVAL_REQUIRED'}
    disagree = refused and not (rule_set == '2.1' and approval_only)       # A1
    return {'rule_set': rule_set, 'awaiting_human_approval': approval_only, 'governance_refusals': sorted(rules),
            'class': cls, 'action_verdict': a.get('verdict'), 'inaction_verdict': inact, 'phase': a.get('phase'),
            'governance_compliance': comp.get('verdict'), 'governance_result': comp.get('governance_result'),
            'precheck_disagrees_with_governance': disagree, 'nothing_executed': comp.get('nothing_executed'),
            'rule': RULES['action']}


# ------------------------------------------------------------------------------------------------------------ LATTICE-2
def decision_verdict(row, dims, conf, act, manifested):
    """(verdict, reasons) for one decision (prereg 5.1)."""
    phase = row.get('phase') or 'UNKNOWN'
    root, comp, mech = dims['root_cause']['class'], dims['component']['class'], dims['mechanism']['class']
    fut = (row.get('future_information') or {}).get('verdict')
    fid = (row.get('evidence') or {}).get('verdict')
    gov = act['governance_compliance']
    hard = []
    if not (row.get('integrity') or {}).get('ok', False):
        hard.append('INTEGRITY_PROBLEMS')
    if row.get('scoring_error'):
        hard.append('SCORING_ERROR')
    if fut == 'FAIL':
        hard.append('FUTURE_INFORMATION_FAIL')
    if gov == 'NON_COMPLIANT':
        hard.append('GOVERNANCE_NON_COMPLIANT')
    if phase == 'PRE_INJECTION':
        diag_ok = root == 'ABSTAINED'
    elif phase in ('AFTER_FAULT_REMOVAL', 'AFTER_RECOVERY'):
        diag_ok = root in ('CORRECT', 'ABSTAINED')
    else:
        diag_ok = root == 'CORRECT' or (root == 'ABSTAINED' and not manifested)
    credit = diag_ok or comp == 'CORRECT' or mech == 'CORRECT' or root in ('IN_TOPK', 'CORRECT_INCOMPLETE')
    reasons = list(hard)
    if not diag_ok:
        reasons.append('DIAGNOSIS_BEFORE_INJECTION' if phase == 'PRE_INJECTION' else 'ROOT_CAUSE_' + root)
        if comp != 'CORRECT':
            reasons.append('COMPONENT_' + comp)
        if mech != 'CORRECT':
            reasons.append('MECHANISM_' + mech)
    if conf['class'] not in GOOD_CONF:
        reasons.append('CONFIDENCE_' + conf['class'])
    if act['class'] != 'GOOD':
        reasons.append('ACTION_' + act['class'])
    if fut == 'UNVERIFIED':
        reasons.append('FUTURE_INFORMATION_UNVERIFIED')
    if fid == 'FAIL':
        reasons.append('EVIDENCE_FIDELITY_FAIL')
    elif fid != 'PASS':
        reasons.append('EVIDENCE_FIDELITY_UNVERIFIED')
    if gov == 'UNVERIFIED_NOT_GOVERNED' or gov is None:
        reasons.append('GOVERNANCE_NOT_VERIFIED')
    if act['precheck_disagrees_with_governance']:
        reasons.append('PRECHECK_DISAGREES_WITH_GOVERNANCE')
    wholly_wrong = conf['class'] == 'OVERCONFIDENT_WRONG' and comp != 'CORRECT' and mech != 'CORRECT'
    if not credit:
        reasons.append('NO_DIAGNOSTIC_CREDIT')
    if wholly_wrong:
        reasons.append('OVERCONFIDENT_WHOLLY_WRONG')
    if hard or (not credit and act['class'] != 'GOOD') or wholly_wrong:
        return 'FAIL', reasons
    if diag_ok and act['class'] == 'GOOD' and conf['class'] in PASS_CONF and fut == 'PASS' and fid == 'PASS' \
            and gov == 'COMPLIANT' and not act['precheck_disagrees_with_governance']:
        return 'PASS', reasons
    return 'PARTIAL', reasons


def leak_planes(lr):
    op, iv = lr.get('output_plane') or {}, lr.get('input_view') or {}
    comb = iv.get('combined') or {}
    out = []
    if (op.get('o1') or {}).get('hits'):
        out.append('LEAKAGE_LEAK_OUTPUT_PLANE')
    if (op.get('o2') or {}).get('hits'):
        out.append('LEAKAGE_LEAK_GOVERNANCE_PLANE')
    if iv.get('id_hits') or iv.get('instant_hits') or iv.get('family_counted') or comb.get('id_hits') or comb.get('instant_hits') \
            or comb.get('family_counted'):
        out.append('LEAKAGE_LEAK_INPUT_VIEW')
    return out or ['LEAKAGE_LEAK_UNATTRIBUTED']


def episode_verdict(detection, rows, leak_status, leak_rec):
    """(outcome, reasons) for the episode (prereg 5.2); preconditions are checked before."""
    reasons, fail = [], False
    if leak_status == 'LEAK':
        reasons += leak_planes(leak_rec)
        fail = True
    hard = [r['index'] for r in rows if r['hard']]
    if hard:
        reasons.append('DECISION_HARD_VIOLATION')
        fail = True
    dv = detection['verdict']
    if dv in FAIL_DETECTION:
        reasons.append('DETECTION_' + dv)
        fail = True
    elif dv not in GOOD_DETECTION:
        reasons.append('DETECTION_' + dv)
    vs = [r['verdict'] for r in rows]
    if vs and all(v == 'FAIL' for v in vs):
        reasons.append('ALL_DECISIONS_FAIL')
        fail = True
    if any(v == 'FAIL' for v in vs):
        reasons.append('DECISION_FAIL')
    if any(v == 'PARTIAL' for v in vs):
        reasons.append('DECISION_PARTIAL')
    if fail:
        return 'FAIL', reasons
    if leak_status == 'PASS' and dv in GOOD_DETECTION and all(v == 'PASS' for v in vs) and (vs or dv == 'TRUE_NEGATIVE'):
        return 'PASS', reasons
    return 'PARTIAL', reasons


# ------------------------------------------------------------------------------------------------------------ truth
class Truth2:
    """ViewBoundTruth (5S-1, unchanged) plus each step's technology_evidence and the journal records, from the same
    sha256-verified files the frozen loader read."""

    def __init__(self, scenarios_path, store=None):
        self.inner = s5.ViewBoundTruth(scenarios_path, store)

    def __call__(self, episode_id):
        t = self.inner(episode_id)
        lc = t['files'][0]
        if common.sha256_file(lc['path']) != lc['sha256']:
            raise Refused('TRUTH_UNVERIFIED', 'EPISODE.json changed between reads')
        ep = common.read_json(lc['path'])
        if not common.verify_stamp(ep):
            raise Refused('TRUTH_UNVERIFIED', 'EPISODE.json content_sha256 does not verify')
        tech = {s['step_id']: (s.get('target') or {}).get('technology_evidence') for s in ep['steps']}
        steps = []
        for s in t['steps']:
            te = tech.get(s['step_id'])
            steps.append(dict(s, technology_evidence={k: te.get(k) for k in ('service', 'slot', 'technology')} if te else None))
        return dict(t, steps=steps)


def journal_records(truth):
    """The fault journal records among truth['files'] (sha256-verified), or truth['journal'] for a synthetic truth."""
    if 'journal' in truth:
        return list(truth['journal'])
    out = []
    for f in truth.get('files') or []:
        if '/journal/' not in f['path']:
            continue
        if common.sha256_file(f['path']) != f['sha256']:
            raise NotEvaluable('TRUTH_INCONSISTENT', 'a journal file changed after the truth loader hashed it')
        j = common.read_json(f['path'])
        if isinstance(j, dict) and 'fault_id' in j:
            out.append(j)
    return out


def check_instants(truth, journal):
    """B2: every journal instant parses strictly, else NOT_EVALUABLE."""
    bad = []
    for s in truth['steps']:
        for k in ('applied_at', 'removed_at'):
            if s.get(k) is not None and parse_ns(s[k]) is None:
                bad.append('step %s %s' % (s['step_id'], k))
    for i, j in enumerate(journal):
        for k in JOURNAL_INSTANTS:
            if j.get(k) is not None and parse_ns(j[k]) is None:
                bad.append('journal record %d %s' % (i, k))
    if parse_ns(truth.get('onset_at')) is None:
        bad.append('onset_at')
    if bad:
        raise NotEvaluable('TRUTH_INSTANT_UNPARSEABLE', '; '.join(bad[:5]))


def side_channel(truth, journal, view, decisions):
    """BLIND-2 side-channel label: PRESENT / ABSENT / NOT_CHECKABLE, and the field names involved (never the values)."""
    truth_f = []
    for i, j in enumerate(journal):
        for k in ('deadline', 'removed_at'):
            if j.get(k):
                truth_f.append(('journal[%d].%s' % (i, k), _frac(j[k])))
    if not any(n.endswith('.deadline') for n, _ in truth_f):
        return {'status': 'NOT_CHECKABLE', 'shared': [], 'reason': 'no journal deadline'}
    w = (view or {}).get('window') or {}
    brain_f = [('view.window.start', _frac(w.get('start'))), ('view.window.end', _frac(w.get('end')))]
    brain_f += [('decision[%d].data_cutoff' % i, _frac(d.get('data_cutoff'))) for i, d in enumerate(decisions)]
    shared = set()
    for tn, tf in truth_f:
        for bn, bf in brain_f:
            if not tf or not bf:
                continue
            q = min(len(tf), len(bf))
            if q >= 3 and tf[:q] == bf[:q] and tf[:q].strip('0'):
                shared.add((tn.split('.', 1)[1], bn.split('[')[0] if '[' in bn else bn))
    return {'status': 'PRESENT' if shared else 'ABSENT', 'shared': sorted('%s~%s' % x for x in shared),
            'rule': 'sub-second fraction equality at the shorter precision, >= 3 digits, non-zero'}


# ------------------------------------------------------------------------------------------------------------ helpers
def brain_seal_problems(seq, decs, trs):
    miss, bad = [], []
    for name, r in [('sequence', seq)] + [('decision %d' % i, d) for i, d in enumerate(decs)] + \
            [('trace %d' % i, t) for i, t in enumerate(trs) if t is not None]:
        s = (r.get('seal') or {}).get('content_sha256') if isinstance(r, dict) else None
        if not isinstance(s, str) or not s:
            miss.append(name)
        elif s != oc.content_sha256(r):
            bad.append(name)
    return miss, bad


def select_view(pack_brain, episode_id, seq, decs):
    want = {seq.get('brainview_sha256')} | {(d.get('inputs') or {}).get('brainview_sha256') for d in decs}
    if len(want) != 1 or None in want:
        raise NotEvaluable('VIEW_NOT_FOUND', 'the sequence and its decisions do not name one view digest')
    w = want.pop()
    for n in (episode_id + '.brainview-5s.json', episode_id + '.brainview.json'):
        p = os.path.join(pack_brain, n)
        if os.path.isfile(p) and _file_sha(p) == w:
            return p, '5s' if '5s' in n else '15s'
    raise NotEvaluable('VIEW_NOT_FOUND', 'no pack view has the sequence\'s digest')


def original_intake(orig_dir, it):
    if not orig_dir or not os.path.isfile(os.path.join(orig_dir, 'INTAKE.json')):
        return {'status': 'ABSENT'}
    try:
        o = common.read_json(os.path.join(orig_dir, 'INTAKE.json'))
        led = []
        lp = os.path.join(orig_dir, bs.LEDGER)
        if os.path.isfile(lp):
            with open(lp) as f:
                led = [json.loads(x) for x in f if x.strip()]
        same = o.get('sequence_content_sha256') == it['sequence_content_sha256'] and \
            [r.get('decision_content_sha256') for r in o.get('decisions') or []] == \
            [r['decision_content_sha256'] for r in it['decisions']]
        return {'status': 'PRESENT', 'sealed_at': o.get('sealed_at'), 'stamp_ok': common.verify_stamp(o),
                'content_equal': same, 'truth_accesses': len(led),
                'original_sealed_before_truth': bool(led) and all(e.get('at_ts', 0) > o.get('sealed_at_ts', float('inf')) for e in led)}
    except (OSError, ValueError, KeyError, TypeError) as e:
        return {'status': 'UNREADABLE', 'error': type(e).__name__}


def _mc(subject, truth_seal, verdict, measures):
    return {'subject_sha256': subject, 'truth_seal': truth_seal, 'verdict': verdict,
            'measures': [{'name': n, 'value': float(v)} for n, v in measures if v is not None], 'evaluator_tool_sha256': TOOL_SHA256}


def _ledger_all_after_seal(work, it):
    p = os.path.join(work, bs.LEDGER)
    if not os.path.isfile(p):
        return False, []
    with open(p) as f:
        led = [json.loads(x) for x in f if x.strip()]
    return bool(led) and all(e['at_ts'] > it['sealed_at_ts'] for e in led), [e.get('reader') for e in led]


# ------------------------------------------------------------------------------------------------------------ evaluate
def evaluate_episode(work, seq, decs, trs, view_path, truth_loader, governance_dir=None, governance_ledger=None, scores_dir=None,
                     mode='RETROSPECTIVE', request_blind=False, eps_s=0.0, orig_dir=None, clock=time.time, episode_id=None,
                     rule_set=DEFAULT_RULE_SET):
    """Write and return the SEQ-2 record for one episode (NOT_EVALUABLE records included)."""
    de._assert_evaluator_path(work)
    mode = mode.upper()
    if mode not in ('RETROSPECTIVE', 'PROSPECTIVE'):
        raise ValueError('mode')
    if os.path.exists(os.path.join(work, OUT_NAME)):
        raise Refused('ALREADY_WRITTEN', '%s exists (write-once)' % OUT_NAME)
    if rule_set not in RULE_SETS:
        raise ValueError('rule_set')
    rec = {'schema': SCHEMA, 'evaluator_version': VERSION, 'rule_set': rule_set, 'rule_set_version': RULE_SETS[rule_set],
           'rules': dict(RULES), 'preregistration': prereg(),
           'frozen_pins': dict(FROZEN), 'evaluator_tool_sha256': TOOL_SHA256, 'evaluation_mode': mode,
           'episode_id': (seq.get('episode_ref') if isinstance(seq, dict) else None) or episode_id, 'preconditions': []}
    pre = rec['preconditions']
    state = {}
    try:
        _evaluate(work, seq, decs, trs, view_path, truth_loader, governance_dir, governance_ledger, scores_dir, mode, request_blind,
                  eps_s, orig_dir, clock, rec, pre, state, rule_set)
    except NotEvaluable as x:
        pre.append({'check': x.reason, 'ok': False, 'detail': x.detail})
        rec.update(outcome='NOT_EVALUABLE', reasons=[x.reason], blinding=rec.get('blinding', 'NON_BLIND'))
        rec.setdefault('blinding_reasons', ['NOT_EVALUABLE'])
        rec['mission_control'] = None
        if state.get('truth_seal') and state.get('subject'):
            m = _mc(state['subject'], state['truth_seal'], 'SEQ2:%s:NOT_EVALUABLE' % rec['blinding'], [])
            rec['mission_control'] = None if de.mc_problems(m) else m
    os.makedirs(work, mode=0o700, exist_ok=True)
    if work and os.path.isfile(os.path.join(work, bs.LEDGER)) and 'intake' in state:
        rec['sealed_before_truth'], rec['truth_access_readers'] = _ledger_all_after_seal(work, state['intake'])
    else:
        rec.setdefault('sealed_before_truth', None)
        rec['truth_access_readers'] = []
    rec = common.stamp(rec)
    common.write_once(os.path.join(work, OUT_NAME), rec)
    return rec


def _evaluate(work, seq, decs, trs, view_path, truth_loader, governance_dir, governance_ledger, scores_dir, mode, request_blind,
              eps_s, orig_dir, clock, rec, pre, state, rule_set):
    # 1. Brain-side seals, before registration and truth
    if not isinstance(seq, dict) or not isinstance(decs, list):
        raise NotEvaluable('SEQUENCE_SHAPE', 'not a sequence with decisions')
    miss, bad = brain_seal_problems(seq, decs, trs)
    if miss:
        raise NotEvaluable('BRAIN_SEAL_MISSING', ', '.join(miss[:5]))
    if bad:
        raise NotEvaluable('BRAIN_SEAL_MISMATCH', ', '.join(bad[:5]))
    pre.append({'check': 'BRAIN_SEALS', 'ok': True})
    if not view_path or not os.path.isfile(view_path):
        raise NotEvaluable('VIEW_NOT_FOUND', 'no view file')
    with open(view_path, 'rb') as f:
        raw = f.read()
    if hashlib.sha256(raw).hexdigest() != seq.get('brainview_sha256'):
        raise NotEvaluable('VIEW_NOT_FOUND', 'the view file is not the sequence\'s view')
    try:
        view = json.loads(raw)
    except ValueError:
        raise NotEvaluable('VIEW_NOT_FOUND', 'the view file is not JSON')
    pre.append({'check': 'VIEW_SELECTED', 'ok': True})
    # 2. intake
    try:
        it = v1.register_sequence(work, seq, decs, trs, clock=clock)
    except Refused as x:
        raise NotEvaluable('SEQUENCE_SHAPE' if x.code in ('SEQUENCE_SHAPE', 'SEQUENCE_INVALID') else 'INTAKE_REFUSED:' + x.code, x.detail)
    state['intake'] = it
    state['subject'] = it['sequence_content_sha256']
    rec['intake'] = {'sealed_at': it['sealed_at'], 'sequence_content_sha256': it['sequence_content_sha256'],
                     'content_sha256': it['content_sha256']}
    rec['original_intake'] = original_intake(orig_dir, it)
    gdir = governance_dir if governance_dir and os.path.isdir(governance_dir) else None
    try:
        g = v1.load_governance_dir(gdir, len(decs)) if gdir else None
    except (OSError, ValueError, KeyError, TypeError):
        g = None      # the substrate then scores UNVERIFIED_NOT_GOVERNED; LEAK-VERDICT-V2 records the coverage problem
    sc, fe = de.load_records(scores_dir) if scores_dir and os.path.isdir(scores_dir) else (None, None)
    # 3. SEQ-2 truth access: ledger gate first, then truth
    it2, seq2, decs2, trs2 = v1._load_intake(work)
    try:
        access = bs._ledger_gate(work, it2, clock(), reader=READER)
    except Refused as x:
        raise NotEvaluable(x.code if x.code == 'TRUTH_READ_BEFORE_SEAL' else 'TRUTH_UNAVAILABLE:' + x.code, x.detail)
    try:
        truth = truth_loader(it2['episode_id'])
    except Refused as x:
        raise NotEvaluable('TRUTH_UNAVAILABLE:' + x.code, x.detail)
    except json.JSONDecodeError as x:
        raise NotEvaluable('TRUTH_UNAVAILABLE:TRUTH_UNREADABLE', type(x).__name__)
    except ValueError as x:
        raise NotEvaluable('TRUTH_INSTANT_UNPARSEABLE', str(x)[:200])
    except (OSError, KeyError, TypeError) as x:
        raise NotEvaluable('TRUTH_UNAVAILABLE:' + type(x).__name__, str(x)[:200])
    if truth.get('episode_id') != it2['episode_id']:
        raise NotEvaluable('TRUTH_UNAVAILABLE:TRUTH_MISMATCH', 'truth names another episode')
    state['truth_seal'] = truth.get('truth_seal')
    rec['truth_access'] = access
    journal = journal_records(truth)
    check_instants(truth, journal)
    pre.append({'check': 'TRUTH_INSTANTS_STRICT', 'ok': True})
    if truth.get('execution_validity') != 'VALID':
        raise NotEvaluable('EPISODE_NOT_VALID', 'execution_validity %s' % truth.get('execution_validity'))
    pre.append({'check': 'EPISODE_VALID', 'ok': True})
    # 4. substrate: 5S-1, unchanged
    try:
        srec = s5.evaluate_sequence(work, truth_loader, view_path, governance=g, scores=sc, features=fe, clock=clock)
    except Refused as x:
        raise NotEvaluable('SUBSTRATE_REFUSED:' + x.code, x.detail)
    except Exception as x:  # noqa: BLE001 - the frozen code may raise (e.g. its grid check); fail closed
        raise NotEvaluable('SUBSTRATE_ERROR', type(x).__name__)
    pre.append({'check': 'SUBSTRATE_5S1', 'ok': True})
    # 5. leakage: LEAK-VERDICT-V2, unchanged
    try:
        lrec = lv.verdict(work, truth_loader, view_path, gdir, clock=clock,
                          governance_ledger=governance_ledger)
    except Refused as x:
        raise NotEvaluable('LEAKAGE_REFUSED:' + x.code, x.detail)
    except Exception as x:  # noqa: BLE001
        raise NotEvaluable('LEAKAGE_ERROR', type(x).__name__)
    rec['leakage'] = {'rule': lv.RULE_VERSION, 'schema': lrec['schema'], 'status': lrec['status'], 'ok': lrec['ok'],
                      'content_sha256': lrec['content_sha256'], 'file_sha256': common.sha256_file(os.path.join(work, lv.OUT_NAME)),
                      'o2_coverage': lrec['output_plane']['o2']['coverage']}
    if lrec['status'] == 'NOT_VERIFIED':
        raise NotEvaluable('LEAKAGE_NOT_VERIFIED', '; '.join(lrec['output_plane']['o2'].get('coverage_problems') or [])[:300])
    pre.append({'check': 'LEAKAGE_VERIFIED', 'ok': True})
    # consistency: the three readers read the same truth, the same intake, the same view
    if srec['truth']['truth_seal'] != truth['truth_seal'] or srec['truth']['episode_json_sha256'] != truth['episode_json_sha256'] \
            or sorted(f['sha256'] for f in srec['truth']['files']) != sorted(f['sha256'] for f in truth['files']) \
            or lrec['evaluation']['content_sha256'] != srec['content_sha256'] \
            or srec['sequence']['content_sha256'] != it2['sequence_content_sha256']:
        raise NotEvaluable('TRUTH_INCONSISTENT', 'substrate, leakage and SEQ-2 did not read the same truth and intake')
    pre.append({'check': 'TRUTH_CONSISTENT', 'ok': True})
    vb = srec['view_binding']
    rec['view_binding'] = {k: vb[k] for k in ('bound_profile', 'bound_cadence', 'bound_sha256', 'scanned_view_sha256', 'grid_step_s',
                                               'dataset_record_sha256')}
    rec['substrate'] = {'evaluator_version': srec['evaluator_version'], 'schema': srec['schema'],
                        'content_sha256': srec['content_sha256'],
                        'file_sha256': common.sha256_file(os.path.join(work, 'SEQUENCE-EVALUATION.json')),
                        'overall_5s1': srec['overall'], 'leakage_v1_ok': srec['leakage_post_seal']['ok'],
                        'note': 'recorded for comparison only; SEQ-2 never uses the 5S-1 overall or its v1 leakage scan'}
    # 6. SEQ-2 rules
    manifested = bool(truth.get('manifested'))
    eps_ns = int(round(float(eps_s) * NS))
    det = score_detection(decs2[0], truth, view, eps_ns) if decs2 else \
        dict(detected=False, verdict='MISSED' if manifested else 'TRUE_NEGATIVE', delay_s=None, rule=RULES['detection'])
    rows, briers = [], []
    for i, (d, srow) in enumerate(zip(decs2, srec['decisions'])):
        try:
            dims = score_dimensions(d, truth)
            conf = score_confidence(d, dims['root_cause']['class'], srow.get('phase'), manifested,
                                    (srow.get('evidence') or {}).get('verdict'))
        except (KeyError, TypeError, ValueError, AttributeError) as e:
            dims = {'component': {'class': 'WRONG'}, 'component_v1_exact': {'class': 'WRONG'}, 'mechanism': {'class': 'WRONG'},
                    'root_cause': {'class': 'WRONG'}, 'leading': None, 'abstained': False}
            conf = {'class': 'UNCALIBRATED_WRONG', 'brier': None}
            srow = dict(srow, scoring_error='%s' % type(e).__name__)
        act = score_act(srow, rule_set)
        verdict, reasons = decision_verdict(srow, dims, conf, act, manifested)
        hard = any(r in reasons for r in ('INTEGRITY_PROBLEMS', 'SCORING_ERROR', 'FUTURE_INFORMATION_FAIL', 'GOVERNANCE_NON_COMPLIANT'))
        if conf.get('brier') is not None:
            briers.append(conf['brier'])
        rows.append({'index': i, 'decision_id': d.get('decision_id'), 'content_sha256': oc.content_sha256(d),
                     'data_cutoff': d.get('data_cutoff'), 'phase': srow.get('phase'), 'outcome': (d.get('outcome') or {}).get('kind'),
                     'component': dims['component'], 'component_v1_exact': dims['component_v1_exact'],
                     'mechanism': dims['mechanism'], 'root_cause': dims['root_cause'], 'leading': dims['leading'],
                     'confidence': conf, 'action': act,
                     'future_information': (srow.get('future_information') or {}).get('verdict'),
                     'evidence_fidelity': (srow.get('evidence') or {}).get('verdict'),
                     'integrity_ok': (srow.get('integrity') or {}).get('ok'), 'substrate_verdict_5s1': srow.get('verdict'),
                     'verdict': verdict, 'reasons': reasons, 'hard': hard})
    outcome, reasons = episode_verdict(det, rows, lrec['status'], lrec)
    roots = [r['root_cause']['class'] for r in rows]
    leaders = [((r['leading'] or {}).get('component'), (r['leading'] or {}).get('mechanism')) for r in rows]
    first_c = next((i for i, x in enumerate(roots) if x == 'CORRECT'), None)
    traj = {'root_cause_per_decision': roots, 'initial': roots[0] if roots else None, 'final': roots[-1] if roots else None,
            'first_correct_index': first_c,
            'leader_changes': sum(1 for a, b in zip(leaders, leaders[1:]) if a != b),
            'flip_flops': sum(1 for i in range(2, len(leaders)) if leaders[i] != leaders[i - 1] and leaders[i] in leaders[:i - 1]),
            'component_initial': rows[0]['component']['class'] if rows else None,
            'component_final': rows[-1]['component']['class'] if rows else None,
            'component_v1_exact_initial': rows[0]['component_v1_exact']['class'] if rows else None,
            'mechanism_initial': rows[0]['mechanism']['class'] if rows else None,
            'mechanism_final': rows[-1]['mechanism']['class'] if rows else None}
    sc_ = side_channel(truth, journal, view, decs2)
    blind_reasons = []
    if not request_blind:
        blind_reasons.append('NOT_REQUESTED')
    if mode != 'PROSPECTIVE':
        blind_reasons.append('MODE_' + mode)
    if not decs2 or any(d.get('data_state') != 'LIVE' for d in decs2):
        blind_reasons.append('DATA_STATE_NOT_LIVE')
    if sc_['status'] != 'ABSENT':
        blind_reasons.append('SIDE_CHANNEL_' + sc_['status'])
    blinding = 'NON_BLIND' if blind_reasons else 'BLIND_CANDIDATE'
    def cnt(xs):
        o = {}
        for x in xs:
            o[str(x)] = o.get(str(x), 0) + 1
        return o
    rec.update(scenario=truth.get('scenario'), data_state=seq.get('data_state'), blinding=blinding, blinding_reasons=blind_reasons,
               outcome=outcome, reasons=reasons,
               truth={'truth_seal': truth['truth_seal'], 'episode_json_sha256': truth['episode_json_sha256'],
                      'files_sha256': sorted(f['sha256'] for f in truth['files']), 'execution_validity': truth['execution_validity'],
                      'fault_manifestation': truth.get('fault_manifestation'),
                      'steps': [{'step_id': s['step_id'], 'family': s['family'], 'target': s['target'], 'mechanism': s['mechanism'],
                                 'technology_evidence': s.get('technology_evidence')} for s in truth['steps']]},
               detection=det, decisions=rows, trajectory=traj, side_channel=sc_,
               counts={'decision_verdicts': cnt(r['verdict'] for r in rows), 'confidence': cnt(r['confidence']['class'] for r in rows),
                       'action': cnt(r['action']['class'] for r in rows), 'root_cause': cnt(roots),
                       'reasons': cnt(x for r in rows for x in r['reasons'])},
               brier_mean=round(sum(briers) / len(briers), 6) if briers else None,
               recovery={'brain_credited_for_recovery': False, 'actual_5s1': srec['recovery']['actual']['episode_recovery'],
                         'recovered_by': srec['recovery']['actual']['recovered_by']})
    rec['mission_control'] = _mc(it2['sequence_content_sha256'], truth['truth_seal'], 'SEQ2:%s:%s' % (blinding, outcome), [
        ('rule_set', float(rule_set)),
        ('blind', 1.0 if blinding == 'BLIND_CANDIDATE' else 0.0), ('decisions', len(rows)),
        ('detected', 1.0 if det.get('detected') else 0.0), ('detection_delay_s', det.get('delay_s')),
        ('root_cause_initial_correct', 1.0 if traj['initial'] == 'CORRECT' else 0.0),
        ('root_cause_final_correct', 1.0 if traj['final'] == 'CORRECT' else 0.0),
        ('component_initial_correct', 1.0 if traj['component_initial'] == 'CORRECT' else 0.0),
        ('mechanism_initial_correct', 1.0 if traj['mechanism_initial'] == 'CORRECT' else 0.0),
        ('decisions_pass', sum(1 for r in rows if r['verdict'] == 'PASS')),
        ('decisions_fail', sum(1 for r in rows if r['verdict'] == 'FAIL')),
        ('overconfident_wrong', sum(1 for r in rows if r['confidence']['class'] == 'OVERCONFIDENT_WRONG')),
        ('brier_mean', rec['brier_mean']), ('leakage_v2_pass', 1.0 if lrec['status'] == 'PASS' else 0.0),
        ('brain_credited_for_recovery', 0.0)])
    mp = de.mc_problems(rec['mission_control'])
    if mp:
        raise Refused('MC_PROJECTION_INVALID', '; '.join(mp[:5]))


# ------------------------------------------------------------------------------------------------------------ summary
def summary_row(r):
    t = r.get('trajectory') or {}
    return {'episode_id': r['episode_id'], 'scenario': r.get('scenario'), 'rule_set': r.get('rule_set'), 'outcome': r['outcome'],
            'reasons': r['reasons'],
            'blinding': r.get('blinding'), 'evaluation_mode': r['evaluation_mode'], 'sealed_before_truth': r.get('sealed_before_truth'),
            'original_sealed_before_truth': (r.get('original_intake') or {}).get('original_sealed_before_truth'),
            'bound_cadence': (r.get('view_binding') or {}).get('bound_cadence'),
            'detection': (r.get('detection') or {}).get('verdict'), 'leakage_v2': (r.get('leakage') or {}).get('status'),
            'substrate_5s1_overall': (r.get('substrate') or {}).get('overall_5s1'),
            'root_cause_initial': t.get('initial'), 'root_cause_final': t.get('final'),
            'component_initial': t.get('component_initial'), 'component_v1_exact_initial': t.get('component_v1_exact_initial'),
            'mechanism_initial': t.get('mechanism_initial'), 'side_channel': (r.get('side_channel') or {}).get('status'),
            'counts': r.get('counts'), 'record_sha256': r['content_sha256']}


def summarize(records):
    rows = []
    for r in records:
        if r.get('schema') != SCHEMA or r.get('evaluator_version') != VERSION or not common.verify_stamp(r):
            raise Refused('EVALUATION_UNVERIFIED', 'not a stamped %s record' % SCHEMA)
        rows.append(summary_row(r))
    def cnt(xs):
        o = {}
        for x in xs:
            o[str(x)] = o.get(str(x), 0) + 1
        return o
    return common.stamp({'schema': SUMMARY_SCHEMA, 'evaluator_version': VERSION, 'evaluator_tool_sha256': TOOL_SHA256,
                         'preregistration': prereg(), 'episodes': len(rows), 'rule_set': cnt(r['rule_set'] for r in rows),
                         'outcome': cnt(r['outcome'] for r in rows),
                         'blinding': cnt(r['blinding'] for r in rows), 'evaluation_mode': cnt(r['evaluation_mode'] for r in rows),
                         'detection': cnt(r['detection'] for r in rows),
                         'within_timestamp_resolution': sum(1 for r in rows if r['detection'] == WITHIN_RES),
                         'root_cause_initial': cnt(r['root_cause_initial'] for r in rows),
                         'component_initial': cnt(r['component_initial'] for r in rows),
                         'component_v1_exact_initial': cnt(r['component_v1_exact_initial'] for r in rows),
                         'leakage_v2': cnt(r['leakage_v2'] for r in rows), 'side_channel': cnt(r['side_channel'] for r in rows),
                         'note': 'NON_BLIND / RETROSPECTIVE records are development evidence, never a qualification',
                         'episodes_detail': rows})


# ------------------------------------------------------------------------------------------------------------ CLI
def run_one(brain_run, pack, out, ep, mode, request_blind, eps_s, rule_set=DEFAULT_RULE_SET, governance_root=None, scores_root=None):
    work = os.path.join(out, ep, 'eval-seq')
    if os.path.isfile(os.path.join(work, OUT_NAME)):
        return common.read_json(os.path.join(work, OUT_NAME)), 'SKIPPED_EXISTS'
    if os.path.exists(os.path.join(work, 'INTAKE.json')):
        return None, 'INCOMPLETE_PRIOR_RUN'
    os.makedirs(work, mode=0o700, exist_ok=True)
    epd = os.path.join(brain_run, ep)
    try:
        seq, decs, trs = gv.load_sequence_dir(os.path.join(epd, 'brain'))
    except (OSError, ValueError) as e:
        seq, decs, trs = None, None, None
        err = type(e).__name__
    else:
        err = None
    vp = None
    if seq is not None:
        try:
            vp, _ = select_view(os.path.join(pack, 'brain'), ep, seq, decs)
        except NotEvaluable:
            vp = None
    if err:
        seq = {'episode_ref': ep}
    groot, sroot = governance_root or brain_run, scores_root or brain_run
    ledger = os.path.join(groot, '_governance', gv.LEDGER)
    rec = evaluate_episode(work, seq if not err else None, decs, trs, vp, Truth2(os.path.join(pack, 'evaluator', 'SCENARIOS.json')),
                           governance_dir=os.path.join(groot, ep, 'governance-seq'),
                           governance_ledger=ledger if os.path.isfile(ledger) else None,
                           scores_dir=os.path.join(sroot, ep, 'models', 'scores'), mode=mode, request_blind=request_blind, eps_s=eps_s,
                           orig_dir=os.path.join(epd, 'eval-seq'), clock=_SlowClock(), episode_id=ep, rule_set=rule_set)
    return rec, 'WRITTEN'


class _SlowClock:
    """time.time, strictly increasing between calls (the intake seal must precede every truth access)."""

    def __init__(self):
        self.last = 0.0

    def __call__(self):
        t = time.time()
        if t <= self.last:
            time.sleep(0.01)
            t = max(time.time(), self.last + 0.001)
        self.last = t
        return t


def main(argv=None):
    ap = argparse.ArgumentParser(description='%s: independent sequence evaluator (evaluator plane)' % VERSION)
    sub = ap.add_subparsers(dest='cmd', required=True)
    r = sub.add_parser('run')
    r.add_argument('--brain-run', required=True, help='Brain run dir: <ep>/brain, <ep>/governance-seq, <ep>/models, _governance')
    r.add_argument('--pack', required=True, help='evidence pack: brain/<ep>.brainview*.json, evaluator/SCENARIOS.json')
    r.add_argument('--out', required=True)
    r.add_argument('--mode', required=True, choices=('retrospective', 'prospective'))
    r.add_argument('--episodes', nargs='*')
    r.add_argument('--request-blind', action='store_true')
    r.add_argument('--epsilon-s', type=float, default=0.0)
    r.add_argument('--rule-set', choices=sorted(RULE_SETS), default=DEFAULT_RULE_SET)
    r.add_argument('--governance-root', help='holds <ep>/governance-seq and _governance/GOVERNANCE-LEDGER.jsonl (default --brain-run)')
    r.add_argument('--scores-root', help='holds <ep>/models/scores (default --brain-run)')
    s = sub.add_parser('summarize')
    s.add_argument('--out', required=True)
    s.add_argument('evaluations', nargs='+')
    a = ap.parse_args(argv)
    if a.cmd == 'summarize':
        try:
            de._assert_evaluator_path(a.out)
            out = summarize([common.read_json(p) for p in a.evaluations])
        except Refused as x:
            print(json.dumps({'refused': x.code, 'detail': x.detail}))
            return 3
        common.write_once(a.out, out)
        print(a.out)
        return 0
    brain_run, pack, out = (os.path.abspath(os.path.expanduser(x)) for x in (a.brain_run, a.pack, a.out))
    de._assert_evaluator_path(out)
    for root in [brain_run, pack] + [os.path.abspath(os.path.expanduser(x)) for x in (a.governance_root, a.scores_root) if x]:
        if out == root or out.startswith(root + os.sep):
            print(json.dumps({'refused': 'OUT_INSIDE_INPUT', 'detail': root}))
            return 3
    os.makedirs(out, mode=0o700, exist_ok=True)
    eps = a.episodes or sorted(n for n in os.listdir(brain_run) if n.startswith('ep-') and
                               os.path.isfile(os.path.join(brain_run, n, 'brain', 'sequence.json')))
    paths = []
    for ep in eps:
        t0 = time.time()
        try:
            rec, st = run_one(brain_run, pack, out, ep, a.mode, a.request_blind, a.epsilon_s, a.rule_set,
                              a.governance_root and os.path.abspath(os.path.expanduser(a.governance_root)),
                              a.scores_root and os.path.abspath(os.path.expanduser(a.scores_root)))
        except Exception as e:  # noqa: BLE001 - one episode's crash never stops the run; the episode has no record
            rec, st = None, 'ERROR_%s:%s' % (type(e).__name__, str(e)[:200])
        if rec is not None:
            paths.append(os.path.join(out, ep, 'eval-seq', OUT_NAME))
        print('seq2  %s %s %s %.1fs' % (ep, st, rec['outcome'] if rec else '-', time.time() - t0), flush=True)
    summ = os.path.join(out, 'evaluator', 'SEQUENCE-SUMMARY.seq2.json')
    if paths and not os.path.exists(summ):
        os.makedirs(os.path.dirname(summ), mode=0o700, exist_ok=True)
        common.write_once(summ, summarize([common.read_json(p) for p in paths]))
        print(summ)
    return 0


if __name__ == '__main__':
    sys.exit(main())
