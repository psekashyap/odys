"""ODYS learning loop, offline and evaluator-side: learning episodes and a SHADOW-only tally recommender.

export     one content-addressed learning episode (odys.learning-episode.v1) per governed decision of a governance state, in
           ledger order: the sealed decision, its governance verdict, what the connector did (executed or not: inaction is an
           episode too), and, for an executed action, its measured outcome and executed-action evaluation
           (odys.decision-eval.executed.v1). Every joined record is verified against the identity the governance ledger
           recorded: the decision by its seal and the verdict's decision_sha256; the execution and measurement through
           governance.live_operations (receipt and measurement re-verified there); the evaluation by its stamp and its bindings
           (decision, verdict ledger reference, execution receipt, measurement). Anything that does not bind refuses the
           whole export. The bundle is written once, by content address (EP-<sha256>.json + the stamped EPISODES.json), holds
           no export time, and the same inputs give the same bytes.
recommend  a deterministic tally per Brain-stated incident class (the decision's LEADING hypothesis mechanism; not evaluator
           truth) and action: how many episodes, executions, measurements, and how often a recovery followed the action
           where the evaluator did not exclude it (recovered before the action, experiment cleanup). An action is suggested only
           with at least min_samples measured episodes, else INSUFFICIENT_EVIDENCE. The output is SHADOW only: it carries no
           live authority, is never adopted automatically and claims no causation. Nothing is retrained.

store      the append-only learning store of a governance state (Store, LEARNING.jsonl, hash-chained like the governance
           ledger): governance appends every decision, verdict, connector action, measured outcome and executed-action
           evaluation as it happens, so nothing is lost between exports.

export and recommend write on the evaluator plane only (decision_eval._assert_evaluator_path) and never into the governance state.
  python3 -I -B ops/factory/v2/learning.py export --state DIR --decisions DIR [--evaluations DIR] --out NEWDIR
  python3 -I -B ops/factory/v2/learning.py recommend --episodes DIR --out NEWFILE [--min-samples N]
"""
import argparse
import json
import os
import sys

if __name__ == '__main__':
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2 import common, decision_eval as de, decision_eval_executed as dx, governance as gv  # noqa: E402
    from v2.connector import engine as eng  # noqa: E402
else:
    from . import common, decision_eval as de, decision_eval_executed as dx, governance as gv
    from .connector import engine as eng

EPISODE_SCHEMA = 'odys.learning-episode.v1'
MANIFEST_SCHEMA = 'odys.learning-episodes.v1'
RECOMMENDATION_SCHEMA = 'odys.policy-recommendation.v1'
TOOL_SHA256 = common.sha256_file(os.path.abspath(__file__))
MANIFEST = 'EPISODES.json'
DEFAULT_MIN_SAMPLES = 5
EXCLUDED = ('EXCLUDED_RECOVERED_BEFORE_ACTION', 'EXCLUDED_EXPERIMENT_CLEANUP')
EPISODE_STATEMENT = ('what was decided, governed, executed and measured; a recovery measured after an action is not proof '
                     'that the action caused it')
RECOMMENDATION_STATEMENT = ('how often a recovery followed each action in governed, measured episodes of the same Brain-stated '
                            'incident class: an association, not a causal estimate; recoveries before the action and by experiment '
                            'cleanup are not counted')
ADOPTION = 'NONE: never adopted automatically; a person may edit the remediation policy file from it'


STORE = 'LEARNING.jsonl'
STORE_KINDS = ('decision', 'verdict', 'action', 'outcome', 'evaluation')


class LearningRefused(RuntimeError):
    pass


class Store:
    """The append-only learning store: one hash-chained JSONL line per decision, verdict, connector action, outcome and
    evaluation (engine.AuditLog: seq, prev, sha256; verified on open, never rewritten). The governance writer holds the lock."""

    def __init__(self, path):
        try:
            self.log = eng.AuditLog(path)
        except eng.EngineRefused as e:
            raise LearningRefused('the learning store does not verify: %s' % e)

    def append(self, kind, ts, record):
        if kind not in STORE_KINDS:
            raise LearningRefused('kind %r is not one of %s' % (kind, list(STORE_KINDS)))
        return self.log.append(kind.upper(), ts, record=record)

    def entries(self, kind=None):
        return [e for e in self.log.entries if kind is None or e['kind'] == kind.upper()]


def _json_files(d, prefix=''):
    if d is None:
        return []
    if not os.path.isdir(d) or os.path.islink(d):
        raise LearningRefused('%s is not a directory' % d)
    out = []
    for n in sorted(os.listdir(d)):
        p = os.path.join(d, n)
        if n.startswith(prefix) and n.endswith('.json') and os.path.isfile(p) and not os.path.islink(p):
            try:
                out.append((p, common.read_json(p)))
            except (OSError, ValueError):
                raise LearningRefused('%s is not readable JSON' % p)
    return out


def _decisions(d):
    by = {}
    for p, rec in _json_files(d):
        why = gv.oc.problems(rec) if isinstance(rec, dict) else ['not a record']
        if why:
            raise LearningRefused('the decision %s does not verify: %s' % (p, '; '.join(why[:3])))
        by[rec['seal']['content_sha256']] = rec
    return by


def _evaluations(d):
    by = {}
    for p, rec in _json_files(d, 'EXECUTED-EVAL-'):
        if not (isinstance(rec, dict) and rec.get('schema') == dx.SCHEMA and common.verify_stamp(rec)):
            raise LearningRefused('the evaluation %s is not an intact %s record' % (p, dx.SCHEMA))
        ref = (rec.get('bindings') or {}).get('verdict_ledger') or {}
        by.setdefault((ref.get('seq'), ref.get('sha256')), []).append(rec)
    return by


def _mechanism(decision):
    lead = [h for h in decision.get('hypotheses') or [] if h.get('status') == 'LEADING']
    return lead[0].get('mechanism') if len(lead) == 1 else 'NO_LEADING_HYPOTHESIS'


def _evaluation(evals, v, op):
    if not evals:
        return None
    for e in evals:
        b, want_meas = e['bindings'], (op or {}).get('outcome', {}).get('measurement_sha256')
        pending = e['outcome'].get('status') == 'PENDING_MEASUREMENT' and (op or {}).get('outcome', {}).get('state') == 'PENDING'
        if op is None or b.get('decision_sha256') != v['decision_sha256'] \
                or b.get('execution_receipt_sha256') != op['execution']['execution_receipt_sha256'] \
                or not (b.get('measurement_sha256') == want_meas or pending):
            raise LearningRefused('the evaluation %s is not of the execution and measurement that governance recorded for %s'
                                  % (e['content_sha256'][:12], v['decision_id']))
    if len(evals) != 1:
        raise LearningRefused('%d evaluations of the one execution of %s' % (len(evals), v['decision_id']))
    e = evals[0]
    return {'eval_sha256': e['content_sha256'], 'measurement_sha256': e['bindings']['measurement_sha256'],
            'outcome_status': 'MEASURED' if e['outcome']['status'] == 'MEASURED' else e['outcome']['status'],
            'outcome': e['outcome']['outcome'], 'time_to_recovery_s': e['outcome']['time_to_recovery_s'],
            'attribution': e['attribution']['verdict'], 'recovery_followed_action': e['attribution']['recovery_followed_action'],
            'brain_credited_for_recovery': False, 'compliance': e['compliance']['verdict'],
            'appropriateness': e['appropriateness']['verdict']}


def episodes(state_dir, decisions_dir, evaluations_dir=None):
    """(episodes, sources) of a governance state, every joined record verified; LearningRefused otherwise."""
    try:
        entries = gv.verified_ledger(state_dir)
        ops = {(o['governance']['ledger']['seq'], o['governance']['ledger']['sha256']): o for o in gv.live_operations(state_dir)}
    except (gv.GovernanceRefused, OSError, ValueError) as e:
        raise LearningRefused('the governance state does not verify: %s' % e)
    decisions, evals = _decisions(decisions_dir), _evaluations(evaluations_dir)
    later = {}
    for e in entries:
        r = e.get('verdict_ref')
        if e['kind'] != 'VERDICT' and isinstance(r, dict):
            later.setdefault((r.get('seq'), r.get('sha256')), []).append(e)
    out, used_d, used_e = [], set(), set()
    for e in entries:
        if e['kind'] != 'VERDICT':
            continue
        v, ref = e['verdict'], {'seq': e['seq'], 'sha256': e['sha256']}
        key = (e['seq'], e['sha256'])
        d = decisions.get(v['decision_sha256'])
        if d is None or d['decision_id'] != v['decision_id']:
            raise LearningRefused('no sealed decision with the decision_sha256 governance judged for %s' % v['decision_id'])
        used_d.add(v['decision_sha256'])
        op = ops.get(key)
        if op is not None:
            x = op['execution']
            state = 'EXECUTED' if x['executed'] is True else 'INDETERMINATE' if x['executed'] is None else 'NOT_EXECUTED'
            execution = {'state': state, 'connector': x['state'], 'status': x['status'], 'final_outcome': x['final_outcome'],
                         'execution_receipt_sha256': x['execution_receipt_sha256']}
        else:
            conn = [c['connector'] for c in later.get(key, []) if c['kind'] == 'CONNECTOR']
            c = conn[0] if conn else {}
            if any(x.get('executed') for x in conn):
                raise LearningRefused('ledger seq %d: an execution outside a governed LIVE authority' % e['seq'])
            execution = {'state': 'NOT_EXECUTED', 'connector': 'ANSWERED' if conn else 'NOT_SUBMITTED', 'status': c.get('status'),
                         'final_outcome': c.get('final_outcome'), 'execution_receipt_sha256': None}
        ev = _evaluation(evals.get(key), v, op)
        if ev:
            used_e.add(ev['eval_sha256'])
        act = v.get('action')
        out.append(common.stamp({
            'schema': EPISODE_SCHEMA, 'statement': EPISODE_STATEMENT,
            'decision': {'decision_id': v['decision_id'], 'decision_sha256': v['decision_sha256'], 'incident_id': v.get('incident_id'),
                         'episode_ref': d['incident']['episode_ref'], 'data_state': d.get('data_state'),
                         'outcome_kind': d['outcome']['kind'], 'brain_leading_mechanism': _mechanism(d)},
            'action': {'kind': act.get('kind'), 'target': act.get('target')} if act else None,
            'governance': {'verdict_sha256': v['content_sha256'], 'ledger': ref, 'result': v['result'],
                           'effective_mode': v['effective_mode'], 'refused_rules': sorted({r['rule'] for r in v.get('refusals') or []})},
            'execution': execution, 'evaluation': ev}))
    unbound = [k for k, es in evals.items() if not any(x['content_sha256'] in used_e for x in es)]
    if unbound:
        raise LearningRefused('%d evaluation(s) name no verdict of this governance state' % len(unbound))
    sources = {'governance_ledger': {'entries': len(entries), 'head': entries[-1]['sha256'] if entries else None},
               'decisions': sorted(used_d), 'evaluations': sorted(used_e)}
    return out, sources


def _out_place(out, state_dir=None):
    de._assert_evaluator_path(out)
    if os.path.lexists(out):
        raise LearningRefused('%s exists: learning output is written once' % out)
    real = os.path.realpath(out)
    if state_dir is not None:
        st = os.path.realpath(state_dir)
        if real == st or real.startswith(st + os.sep):
            raise LearningRefused('learning output is never written into the governance state')


def export(state_dir, decisions_dir, evaluations_dir, out):
    """Write the bundle into the new directory `out` (evaluator plane) and return its stamped manifest."""
    _out_place(out, state_dir)
    eps, sources = episodes(state_dir, decisions_dir, evaluations_dir)
    manifest = common.stamp({'schema': MANIFEST_SCHEMA, 'tool_sha256': TOOL_SHA256, 'statement': EPISODE_STATEMENT,
                             'sources': sources, 'episodes': [e['content_sha256'] for e in eps]})
    tmp = '%s.partial-%d' % (out, os.getpid())
    os.makedirs(tmp, mode=0o750)
    for e in eps:
        common.write_once(os.path.join(tmp, 'EP-%s.json' % e['content_sha256']), e)
    common.write_once(os.path.join(tmp, MANIFEST), manifest)
    os.rename(tmp, out)
    return manifest


def load_bundle(d):
    """The episodes of a bundle in manifest order; LearningRefused unless the manifest and every episode verify."""
    try:
        m = common.read_json(os.path.join(d, MANIFEST))
    except (OSError, ValueError):
        raise LearningRefused('%s holds no readable %s' % (d, MANIFEST))
    if not (isinstance(m, dict) and m.get('schema') == MANIFEST_SCHEMA and common.verify_stamp(m)):
        raise LearningRefused('%s is not an intact %s manifest' % (d, MANIFEST_SCHEMA))
    out = []
    for sha in m['episodes']:
        p = os.path.join(d, 'EP-%s.json' % sha)
        try:
            e = common.read_json(p) if os.path.isfile(p) and not os.path.islink(p) else None
        except (OSError, ValueError):
            e = None
        if not (isinstance(e, dict) and e.get('schema') == EPISODE_SCHEMA and common.verify_stamp(e) and e['content_sha256'] == sha):
            raise LearningRefused('episode %s does not verify against its content address' % sha[:12])
        out.append(e)
    return out


def recommend(eps, bundle_sha256, min_samples=DEFAULT_MIN_SAMPLES):
    """The stamped SHADOW-only odys.policy-recommendation.v1 tally of verified episodes (order does not matter)."""
    if not isinstance(min_samples, int) or isinstance(min_samples, bool) or min_samples < 1:
        raise LearningRefused('min_samples is a whole number of at least 1')
    classes = {}
    for e in eps:
        if not (isinstance(e, dict) and common.verify_stamp(e)):
            raise LearningRefused('an episode is not intact')
        c = classes.setdefault(e['decision']['brain_leading_mechanism'], {'n_episodes': 0, 'n_not_executed': 0, 'actions': {}})
        c['n_episodes'] += 1
        executed = e['execution']['state'] == 'EXECUTED'
        c['n_not_executed'] += 0 if executed else 1
        if not e.get('action'):
            continue
        a = c['actions'].setdefault(e['action']['kind'], {
            'n_decided': 0, 'n_executed': 0, 'n_measured': 0, 'outcomes': {'RECOVERED': 0, 'NOT_RECOVERED': 0, 'INCONCLUSIVE': 0},
            'excluded': {k: 0 for k in EXCLUDED}, 'followed_by_recovery': 0, 'episodes': []})
        a['n_decided'] += 1
        a['n_executed'] += 1 if executed else 0
        a['episodes'].append(e['content_sha256'])
        ev = e.get('evaluation')
        if executed and ev and ev.get('outcome_status') == 'MEASURED':
            a['n_measured'] += 1
            if ev.get('outcome') in a['outcomes']:
                a['outcomes'][ev['outcome']] += 1
            if ev.get('attribution') in EXCLUDED:
                a['excluded'][ev['attribution']] += 1
            elif ev.get('outcome') == 'RECOVERED':
                a['followed_by_recovery'] += 1
    out = []
    for name in sorted(classes):
        c, actions = classes[name], []
        for kind in sorted(c['actions']):
            a = c['actions'][kind]
            a['episodes'].sort()
            rate = round(a['followed_by_recovery'] / a['n_measured'], 6) if a['n_measured'] else None
            actions.append(dict(a, action=kind, followed_by_recovery_rate=rate))
        eligible = sorted((a for a in actions if a['n_measured'] >= min_samples), key=lambda a: (-a['followed_by_recovery_rate'], a['action']))
        if not eligible:
            r = {'status': 'INSUFFICIENT_EVIDENCE', 'action': None,
                 'why': 'no action of this class has %d measured executed episodes' % min_samples}
        elif eligible[0]['followed_by_recovery_rate'] == 0:
            r = {'status': 'NO_SUGGESTION', 'action': None,
                 'why': 'no counted recovery followed any action with enough measured episodes'}
        else:
            b = eligible[0]
            r = {'status': 'SHADOW_SUGGESTION', 'action': b['action'],
                 'why': 'a counted recovery followed %d of %d measured executions (an association, not a causal estimate)'
                        % (b['followed_by_recovery'], b['n_measured'])}
        out.append({'incident_class': name, 'n_episodes': c['n_episodes'], 'n_not_executed': c['n_not_executed'],
                    'actions': actions, 'recommendation': r})
    return common.stamp({'schema': RECOMMENDATION_SCHEMA, 'mode': 'SHADOW', 'live_authority': None, 'adoption': ADOPTION,
                         'statement': RECOMMENDATION_STATEMENT, 'min_samples': min_samples,
                         'incident_class_source': 'the decision\'s LEADING hypothesis mechanism (the Brain\'s, not evaluator truth)',
                         'source': {'bundle_sha256': bundle_sha256, 'episodes': len(eps)}, 'classes': out})


def main(argv=None):
    ap = argparse.ArgumentParser(description='ODYS learning loop (offline, evaluator side, SHADOW only)', allow_abbrev=False)
    sub = ap.add_subparsers(dest='cmd', required=True)
    x = sub.add_parser('export', allow_abbrev=False)
    x.add_argument('--state', required=True)
    x.add_argument('--decisions', required=True, help='a directory of the sealed decision.v2 files governance judged')
    x.add_argument('--evaluations', help='the evaluator directory of EXECUTED-EVAL-*.json records')
    x.add_argument('--out', required=True, help='a new directory (evaluator plane)')
    r = sub.add_parser('recommend', allow_abbrev=False)
    r.add_argument('--episodes', required=True)
    r.add_argument('--out', required=True, help='a new file (evaluator plane)')
    r.add_argument('--min-samples', type=int, default=DEFAULT_MIN_SAMPLES)
    a = ap.parse_args(argv)
    try:
        if a.cmd == 'export':
            m = export(a.state, a.decisions, a.evaluations, a.out)
            print(json.dumps({'bundle': a.out, 'bundle_sha256': m['content_sha256'], 'episodes': len(m['episodes'])},
                             indent=1, sort_keys=True))
            return 0
        _out_place(a.out)
        m = common.read_json(os.path.join(a.episodes, MANIFEST)) if os.path.isfile(os.path.join(a.episodes, MANIFEST)) else {}
        rec = recommend(load_bundle(a.episodes), m.get('content_sha256'), a.min_samples)
        common.write_once(a.out, rec)
        print(json.dumps({'recommendation': a.out, 'mode': rec['mode'], 'classes': {
            c['incident_class']: c['recommendation']['status'] for c in rec['classes']}}, indent=1, sort_keys=True))
        return 0
    except (LearningRefused, de.Refused) as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3


if __name__ == '__main__':
    sys.exit(main())
