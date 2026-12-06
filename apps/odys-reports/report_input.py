"""The Brain-safe input of an incident report (stdlib).

Exactly these files of a post-seal output directory are read, per episode <ep> and decision dNNN (BRAIN_SAFE):

  run/<ep>/brain/sequence.json                  odys.decision.sequence.v1  written by the Brain (brain.py investigate), sealed
  run/<ep>/brain/dNNN/decision.json             odys.decision.v2           written by the Brain, sealed; it holds the
                                                                           explanation bundle (explanation.bundle) and the
                                                                           policy verdict the Brain recorded (policy)
  run/<ep>/governance-seq/dNNN/VERDICT.json     odys.governance.verdict.v1 written by governance.govern_sequences, stamped
  run/<ep>/governance-seq/dNNN/CONNECTOR.json   the connector's answer to that verdict (governance), when there is one

None of them is evaluator output: the evaluator (ops/factory/v2/decision_eval.py) writes run/<ep>/SCORECARD.json,
run/CAMPAIGN-SCORECARD.json and run/evaluator/; the pipeline writes run/<ep>/APPENDED.json (which names the scorecard);
the evaluator's truth is evidence/evaluator/. read_brain_safe() opens nothing whose post-seal-relative path does not
match BRAIN_SAFE, so those files cannot be read here. The measured outcome is what ODYS itself observed after the
decision: the connector's answer and the Brain's own later decisions of the same sealed sequence (their cutoffs and
outcomes, and the sequence's final reason). Never the evaluator's recovery verdict.

Every decision is verified with the contracts' own rules (odys_contracts.problems: schema, cross-field rules, seal) and
against its sequence (sequence_problems); a verdict is used only when its stamp verifies and it names this decision's seal.

build_bundle() projects one decision into the report input (odys.incident-report.input.v1): the facts the template and
the LLM may state, with no path, hash, JSON pointer, source identity, host or user name. Floats are rounded once, here,
to 3 decimals (ROUND_HALF_EVEN), so the text can copy them exactly. Two citable pseudo-evidence ids are added:
governance:verdict and recovery:outcome.
"""
import datetime
import decimal
import hashlib
import json
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, os.path.join(REPO, 'contracts'))
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
import odys_contracts as oc  # noqa: E402
from v2.governance import sequence_problems_by_decision  # noqa: E402  (governance's own rule: a problem naming no decision applies to all)

SCHEMA = 'odys.incident-report.input.v1'
EP = r'[A-Za-z0-9][A-Za-z0-9._-]{0,127}'
BRAIN_SAFE = re.compile(r'^run/%s/(brain/sequence\.json|brain/d[0-9]{3}/decision\.json|governance-seq/d[0-9]{3}/(VERDICT|CONNECTOR)\.json)$'
                        % EP)
VERDICT_SCHEMA = 'odys.governance.verdict.v1'
VERDICT_UNSTAMPED = ('content_sha256', 'ledger', 'idempotent_replay')   # added after common.stamp
MAX_BYTES = 32 << 20
GOVERNANCE_ID, RECOVERY_ID = 'governance:verdict', 'recovery:outcome'


class NotBrainSafe(Exception):
    pass


class NoDecisions(Exception):
    pass


def brain_safe(rel):
    return isinstance(rel, str) and bool(BRAIN_SAFE.match(rel)) and '..' not in rel.split('/')


def read_brain_safe(root, rel):
    """(object, sha256 of the bytes) of one Brain-safe file, or (None, None) when it does not exist. The only reader here."""
    if not brain_safe(rel):
        raise NotBrainSafe('%s is not a Brain-safe input of an incident report' % rel)
    path = os.path.join(root, *rel.split('/'))
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
    except FileNotFoundError:
        return None, None
    with os.fdopen(fd, 'rb') as f:
        raw = f.read(MAX_BYTES + 1)
    if len(raw) > MAX_BYTES:
        raise ValueError('%s is larger than %d bytes' % (rel, MAX_BYTES))
    return json.loads(raw.decode()), hashlib.sha256(raw).hexdigest()


def episodes(root):
    """The episodes of a post-seal directory that have a Brain sequence."""
    run = os.path.join(root, 'run')
    try:
        names = sorted(os.listdir(run))
    except OSError:
        return []
    return [n for n in names if re.fullmatch(EP, n) and os.path.isfile(os.path.join(run, n, 'brain', 'sequence.json'))]


def _verdict_problems(v, decision_sha):
    if not isinstance(v, dict) or v.get('schema') != VERDICT_SCHEMA:
        return 'the governance verdict is not a %s record' % VERDICT_SCHEMA
    if v.get('content_sha256') != oc.sha256_obj({k: x for k, x in v.items() if k not in VERDICT_UNSTAMPED}):
        return 'the governance verdict stamp does not verify'
    if v.get('decision_sha256') != decision_sha:
        return 'the governance verdict names another decision'
    return None


def load_episode(root, ep):
    """[{index, decision, sequence, verdict, connector, inputs, problems, notes}] of one episode, in sequence order.
    problems: why the decision is not reported; notes: what is missing but does not stop the report."""
    base = 'run/%s/' % ep
    seq, seq_sha = read_brain_safe(root, base + 'brain/sequence.json')
    if not isinstance(seq, dict):
        raise NoDecisions('%s has no Brain sequence (run/%s/brain/sequence.json)' % (ep, ep))
    rows = seq.get('decisions') if isinstance(seq.get('decisions'), list) else []
    decs, items = [], []
    for i in range(len(rows)):
        rel = base + 'brain/d%03d/decision.json' % i
        d, d_sha = read_brain_safe(root, rel)
        decs.append(d)
        items.append({'index': i, 'decision': d, 'sequence': seq, 'verdict': None, 'connector': None, 'notes': [],
                      'inputs': [{'file': base + 'brain/sequence.json', 'schema': seq.get('schema'), 'sha256': seq_sha},
                                 {'file': rel, 'schema': (d or {}).get('schema'), 'sha256': d_sha}],
                      'problems': [] if isinstance(d, dict) else ['the decision record %s is missing' % rel]})
    seq_probs = sequence_problems_by_decision(seq, decs) if all(isinstance(d, dict) for d in decs) else \
        {i: ['the sequence cannot be checked: a decision record is missing'] for i in range(len(decs))}
    for it in items:
        d = it['decision']
        if not isinstance(d, dict):
            continue
        it['problems'] += oc.problems(d) + ['the sequence does not verify: %s' % p for p in seq_probs.get(it['index'], [])]
        seal = (d.get('seal') or {}).get('content_sha256')
        for name in ('VERDICT', 'CONNECTOR'):
            rel = base + 'governance-seq/d%03d/%s.json' % (it['index'], name)
            obj, sha = read_brain_safe(root, rel)
            if obj is None:
                continue
            if name == 'VERDICT':
                why = _verdict_problems(obj, seal)
                if why:
                    it['notes'].append('%s: not used' % why)
                    continue
                it['verdict'] = obj
            elif it['verdict'] is None:
                continue
            else:
                it['connector'] = obj
            it['inputs'].append({'file': rel, 'schema': obj.get('schema', 'governance CONNECTOR record') if isinstance(obj, dict) else None,
                                 'sha256': sha})
        if it['verdict'] is None and not any('verdict' in n for n in it['notes']):
            it['notes'].append('no governance verdict was recorded for this decision')
    return items


def rounded(v):
    if isinstance(v, bool) or not isinstance(v, (float, dict, list)):
        return v
    if isinstance(v, float):
        return float(decimal.Decimal(repr(v)).quantize(decimal.Decimal('0.001'), rounding=decimal.ROUND_HALF_EVEN))
    if isinstance(v, dict):
        return {k: rounded(x) for k, x in v.items()}
    return [rounded(x) for x in v]


def digest(bundle):
    return oc.sha256_obj(bundle)


def _seconds(a, b):
    if not a or not b:
        return None
    s = oc.ts_epoch(b) - oc.ts_epoch(a)
    return int(s) if float(s).is_integer() else s


def _pick(d, *keys):
    return {k: d.get(k) for k in keys} if isinstance(d, dict) else None


def build_bundle(item):
    """The report input of one verified decision."""
    d, seq, v, c = item['decision'], item['sequence'], item['verdict'], item['connector']
    exp = d.get('explanation') or {}
    b = exp.get('bundle')
    if isinstance(b, dict):
        b = json.loads(json.dumps(b))
        for x in (b.get('confidence') or {}).get('contributions') or []:
            x.pop('score_sha256', None)
    ew = (b or {}).get('evidence_window') or {}
    s = d.get('sequence') or {}
    evidence = [{'id': e['evidence_id'], 'kind': e['kind'], 'summary': e['summary']} for e in d.get('evidence') or []]
    gov = None
    if v:
        act = v.get('action') or {}
        gov = {'result': v.get('result'), 'disposition': v.get('disposition'), 'effective_mode': v.get('effective_mode'),
               'action': _pick(act, 'action_id', 'kind', 'target') if act else None,
               'refusals': [{'rule': r.get('rule'), 'detail': r.get('detail')} for r in v.get('refusals') or []],
               'approval_requested': bool(v.get('approval_request')), 'execution': v.get('execution')}
        evidence.append({'id': GOVERNANCE_ID, 'kind': 'GOVERNANCE_VERDICT',
                         'summary': 'governance verdict %s (%s)' % (v.get('result'), v.get('disposition') or 'no disposition')})
    later = [_pick(x, 'index', 'data_cutoff', 'outcome', 'trigger') for x in seq.get('decisions') or []
             if isinstance(x, dict) and x.get('index', -1) > item['index']]
    recovery = {'connector': _pick(c, 'mode', 'status', 'final_outcome', 'executed', 'reasons') if isinstance(c, dict) else None,
                'sequence': {'final_reason': seq.get('final_reason'), 'later_decisions': later}}
    evidence.append({'id': RECOVERY_ID, 'kind': 'RECOVERY_OUTCOME',
                     'summary': 'what ODYS observed after this decision: connector %s; sequence final reason %s' % (
                         (recovery['connector'] or {}).get('status') or 'not submitted', seq.get('final_reason'))})
    inc = d.get('incident') or {}
    bundle = {
        'schema': SCHEMA,
        'episode_ref': inc.get('episode_ref'),
        'incident': _pick(inc, 'incident_id', 'opened_at', 'trigger_evidence_ids'),
        'decision': {'decision_id': d.get('decision_id'), 'index': s.get('index', item['index']), 'trigger': s.get('trigger'),
                     'final': s.get('final'), 'final_reason': s.get('final_reason'), 'mode': d.get('mode'),
                     'data_state': d.get('data_state'), 'decided_at': d.get('decided_at'), 'data_cutoff': d.get('data_cutoff'),
                     'outcome': _pick(d.get('outcome'), 'kind', 'selected_action_id', 'refusal_reason'),
                     'confidence': _pick(d.get('confidence'), 'value', 'evidence_grade'),
                     'policy': _pick(d.get('policy'), 'result', 'reasons'),
                     'summary': exp.get('summary'), 'claims': exp.get('claims') or [],
                     'changes': (s.get('changes') or {}).get('reasons') or []},
        'evidence': evidence,
        'hypotheses': [{'id': h.get('hypothesis_id'), 'statement': h.get('statement'), 'mechanism': h.get('mechanism'),
                        'component': h.get('suspected_component'), 'prior': h.get('prior'), 'posterior': h.get('posterior'),
                        'status': h.get('status'), 'supporting': h.get('supporting_evidence_ids') or [],
                        'contradicting': h.get('contradicting_evidence_ids') or []} for h in d.get('hypotheses') or []],
        'investigation': _pick(d.get('investigation'), 'rounds', 'queries', 'termination'),
        'actions': [{'id': a.get('action_id'), 'kind': a.get('kind'), 'target': a.get('target'), 'status': a.get('status'),
                     'rejection_reason': a.get('rejection_reason'), 'reversible': a.get('reversible'),
                     'blast_radius': a.get('blast_radius'), 'addresses': a.get('addresses_hypothesis_ids') or []}
                    for a in d.get('candidate_actions') or []],
        'rejected_scores': len((d.get('inputs') or {}).get('rejected_scores') or []),
        'explanation_bundle': b,
        'derived': {'evidence_window_s': _seconds(ew.get('from'), ew.get('to')),
                    'onset_to_cutoff_s': _seconds(ew.get('onset') or inc.get('opened_at'), d.get('data_cutoff')),
                    'cutoff_to_decided_s': _seconds(d.get('data_cutoff'), d.get('decided_at'))},
        'governance': gov,
        'recovery': recovery,
    }
    return rounded(bundle)


def explanation_bundle_sha256(item):
    b = ((item['decision'] or {}).get('explanation') or {}).get('bundle')
    return oc.sha256_obj(b) if isinstance(b, dict) else None


def now_iso():
    return datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
