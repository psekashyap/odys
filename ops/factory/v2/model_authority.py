#!/usr/bin/env python3
"""Earned model authority, the evaluator side (evaluator plane; nothing here is a Brain input except the levels file it writes).

Each model stream version (M1, M3, M4: the streams the Brain fuses) holds one level:
  SHADOW   recorded only;
  ADVISE   raises confidence and appears in explanations, reports and root-cause ranking; never acts alone (the default);
  ACT_LOW  may trigger a LOW action on its own, inside every policy limit. No model ever triggers a HIGH action.

evaluate() computes the levels from verified campaign scorecards (decision_eval: <work root>/<campaign>/run/<ep>/SCORECARD.json
bound to its sealed intake and evaluation record, which carries the per-stream window scoring) and writes:
  <work root>/MODEL-AUTHORITY.json           odys.model-authority.v1: {stream, model_version, level} only (the Brain reads
                                             it once per campaign through a pinned copy; odys_brain/authority.py);
  <work root>/MODEL-AUTHORITY-CHANGES.jsonl  one stamped odys.model-authority-change.v1 entry per stream per evaluation:
                                             old/new level, model version, reason, thresholds, metrics, training-world
                                             declaration and the evidence (campaign ids, scorecard paths and sha256).

Rules (thresholds: policy/model-authority-policy.json, tighten-only):
  * a model version the levels file does not name starts at SHADOW (NEW_VERSION); scorecards of another version never count;
  * at most one step per evaluation, and each promotion needs a campaign the version's previous change did not cite;
  * promotion counts only episodes whose world (scorecard world_bundle_sha256) is outside the version's declared training
    worlds (SIX-STREAM-INVENTORY.json `training_worlds`, odys_models/inventory.py); an episode of unknown world never counts;
    a version with no valid declaration is never promoted (TRAINING_WORLDS_UNDECLARED);
  * demotion counts every episode of the version except those proven to be training worlds, and needs no declaration:
    MODEL_HEALTH -> SHADOW, DRIFT -> one step down, WORSE_SCORECARD -> one step down. Promotion needs the interval bounds to
    pass, demotion needs the point estimates to fail, so a version between the two holds.
No human approval exists, and no command adopts, approves or overrides a level.

  python3 -I -B ops/factory/v2/model_authority.py evaluate --work-root <dir> --inventory <model root>/research/manifests/SIX-STREAM-INVENTORY.json
  python3 -I -B ops/factory/v2/model_authority.py default --inventory <...>/SIX-STREAM-INVENTORY.json [--out apps/odys-models/MODEL-AUTHORITY.json]
"""
if __name__ == '__main__' and not __package__:      # script mode: run the package module (one module identity)
    import os as _os
    import sys as _sys
    _sys.path.insert(0, _os.path.dirname(_os.path.dirname(_os.path.abspath(__file__))))
    from v2 import model_authority as _ma  # noqa: E402
    _sys.exit(_ma.main())

import argparse  # noqa: E402
import hashlib  # noqa: E402
import json  # noqa: E402
import math  # noqa: E402
import os  # noqa: E402
import statistics  # noqa: E402
import sys  # noqa: E402
import time  # noqa: E402

from . import common, decision_eval as de  # noqa: E402

oc = de.oc
REPO = de.gv.REPO
STREAMS = ('M1', 'M3', 'M4')
LEVELS = ('SHADOW', 'ADVISE', 'ACT_LOW')
RUNTIME_NAME = 'MODEL-AUTHORITY.json'
CHANGES_NAME = 'MODEL-AUTHORITY-CHANGES.jsonl'
CHANGE_SCHEMA = 'odys.model-authority-change.v1'
POLICY_SCHEMA = 'odys.model-authority-policy.v1'
POLICY_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'policy', 'model-authority-policy.json')
DEFAULT_PATH = os.path.join(REPO, 'apps', 'odys-models', 'MODEL-AUTHORITY.json')
Z95 = 1.959963984540054          # the 95% Wilson interval
ALPHA = 0.05                     # the exact (Garwood) 95% Poisson interval: upper end where P(X <= k) = ALPHA / 2
# (key, kind, loosest allowed, strictest allowed): a value may only be stricter than the default
POLICY_LIMITS = (('min_fault_episodes', int, 30, 100000), ('min_healthy_episodes', int, 30, 100000),
                 ('precision_wilson_lower_min', float, 0.9, 0.999),
                 ('false_incidents_per_healthy_hour_upper_max', float, 0.5, 0.0),
                 ('max_abstention_share', float, 0.5, 0.0),
                 # DRIFT: demote one step when more than this share of healthy (PRE_FAULT) windows is scored ANOMALOUS. 0.10 is
                 # the integrator's default, awaiting the owner's confirmation (the owner named drift, not its threshold).
                 ('max_healthy_anomaly_rate', float, 0.1, 0.0))
STATEMENT = ('Earned model authority, written only by the evaluator (ops/factory/v2/model_authority.py) from verified campaign '
             'scorecards: one level per stream and model version (SHADOW recorded only, ADVISE raises confidence, ACT_LOW may '
             'trigger a LOW action alone; no model triggers a HIGH action). A version not named here is SHADOW. Metrics and '
             'evidence are in MODEL-AUTHORITY-CHANGES.jsonl beside this file, never here.')


# ------------------------------------------------------------------------------------------------------------ statistics
def wilson_lower(k, n, z=Z95):
    """Lower end of the Wilson score interval of k successes in n trials (0.0 when n is 0)."""
    if n <= 0:
        return 0.0
    p = k / n
    den = 1 + z * z / n
    return round((p + z * z / (2 * n) - z * math.sqrt(p * (1 - p) / n + z * z / (4 * n * n))) / den, 6)


def _poisson_cdf(k, lam):
    term = total = math.exp(-lam)
    for i in range(1, k + 1):
        term *= lam / i
        total += term
    return total


def poisson_upper(k, alpha=ALPHA):
    """Upper end of the exact (Garwood) 1 - alpha interval of a Poisson mean after observing k events."""
    lo, hi = 0.0, max(10.0, 4.0 * (k + 1))
    while _poisson_cdf(k, hi) > alpha / 2:
        hi *= 2
    for _ in range(200):
        mid = (lo + hi) / 2
        if _poisson_cdf(k, mid) > alpha / 2:
            lo = mid
        else:
            hi = mid
    return round(hi, 6)


# ------------------------------------------------------------------------------------------------------------ policy
def policy_problems(doc):
    if not isinstance(doc, dict) or doc.get('schema') != POLICY_SCHEMA:
        return ['the policy schema must be %s' % POLICY_SCHEMA]
    keys = {k for k, *_ in POLICY_LIMITS}
    p = ['unknown key %r' % k for k in sorted(set(doc) - keys - {'schema', 'description'})]
    for k, kind, loose, strict in POLICY_LIMITS:
        v = doc.get(k)
        ok = isinstance(v, (int, float)) and not isinstance(v, bool) and (kind is float or isinstance(v, int))
        if not ok or not min(loose, strict) <= v <= max(loose, strict):
            p.append('%s must be a number between %s (the default, loosest) and %s (may only be made stricter)' % (k, loose, strict))
    return p


def load_policy(path=POLICY_PATH):
    try:
        with open(path, 'rb') as fh:
            raw = fh.read()
        doc = json.loads(raw)
    except (OSError, ValueError) as e:
        raise de.Refused('POLICY_UNREADABLE', 'model authority policy %s: %s' % (path, e))
    p = policy_problems(doc)
    if p:
        raise de.Refused('POLICY_INVALID', '; '.join(p))
    return dict({k: doc[k] for k, *_ in POLICY_LIMITS}, policy_sha256=hashlib.sha256(raw).hexdigest())


# ------------------------------------------------------------------------------------------------------------ inputs
def load_inventory(path):
    """{stream: StreamSpec} through the model runtime's own metadata loader (apps/odys-models/odys_models/inventory.py)."""
    sys.path.insert(0, os.path.join(REPO, 'apps', 'odys-models'))
    try:
        from odys_models import inventory
    finally:
        sys.path.pop(0)
    try:
        return inventory.load(path)
    except Exception as e:  # noqa: BLE001 - an unreadable bundle is a refusal, whatever the reason
        raise de.Refused('INVENTORY_UNREADABLE', 'model inventory %s: %s: %s' % (path, type(e).__name__, e))


def installed_inventory():
    """The bundle inventory of the model root the models score from (odys_models.common.model_root(): $ODYS_MODEL_ROOT, else
    the research checkout, else ~/.odys/models), read at call time."""
    sys.path.insert(0, os.path.join(REPO, 'apps', 'odys-models'))
    try:
        from odys_models import common as models_common
    finally:
        sys.path.pop(0)
    return os.path.join(models_common.model_root(), 'research', 'manifests', 'SIX-STREAM-INVENTORY.json')


def campaign_runs(root):
    """[(campaign id, run dir)] of <root>/<campaign>/run directories (no symlinks), sorted."""
    out = []
    for name in sorted(os.listdir(root)):
        d = os.path.join(root, name)
        run = os.path.join(d, 'run')
        if os.path.isdir(d) and not os.path.islink(d) and os.path.isdir(run) and not os.path.islink(run):
            out.append((name, run))
    return out


def episodes(root):
    """(rows, refused): one row per verified scorecard under root (decision_eval.scorecard_problems, then its evaluation record
    by file sha256), with the episode's world, the rules' detection delay and the per-stream window scoring."""
    rows, refused = [], []
    for cid, run in campaign_runs(root):
        for p in de.find_scorecards(run):
            rel = os.path.relpath(p, root)
            epd = os.path.dirname(p)
            try:
                card = common.read_json(p)
            except (OSError, ValueError):
                refused.append({'path': rel, 'reason': 'unreadable'})
                continue
            why = de.scorecard_problems(card, epd)
            ref = ((card.get('records') or {}).get('evaluation') or {}) if isinstance(card, dict) else {}
            ev = None
            if not why:
                ep = os.path.join(epd, ref.get('path') or '')
                try:
                    ev = common.read_json(ep) if ref and not os.path.islink(ep) else None
                except (OSError, ValueError):
                    ev = None
                if not isinstance(ev, dict) or not common.verify_stamp(ev) or ev.get('content_sha256') != ref.get('content_sha256'):
                    why = ['its evaluation record does not verify']
            if why:
                refused.append({'path': rel, 'reason': '; '.join(why)})
                continue
            rows.append({'campaign': cid, 'path': rel, 'sha256': common.sha256_file(p), 'episode_id': card.get('episode_id'),
                         'evaluation_path': ref['path'], 'evaluation_sha256': ref['file_sha256'],
                         'world_bundle_sha256': card.get('world_bundle_sha256'),
                         'manifested': (ev.get('truth') or {}).get('fault_manifestation') == 'OBSERVED',
                         'rules_delay_s': (card.get('timings') or {}).get('mttd_s'),
                         'streams': ((ev.get('model_streams') or {}).get('streams') or {})})
    return rows, refused


# ------------------------------------------------------------------------------------------------------------ metrics
def _inf(x):
    return float(x) if isinstance(x, (int, float)) else math.inf


def metrics(eps, sid, policy):
    """The scorecard metrics of one stream version over episode rows (each carrying its own stream entry)."""
    c = {'TP': 0, 'FP': 0, 'TN': 0, 'FN': 0}
    fault, healthy, incidents, span = [], 0, 0, 0.0
    for e in eps:
        st = e['streams'][sid]
        for k in c:
            c[k] += int((st.get('confusion') or {}).get(k) or 0)
        cf = st.get('confusion') or {}
        if e['manifested'] and (cf.get('TP') or 0) + (cf.get('FN') or 0) > 0:
            fault.append(e)
        pre = st.get('pre_fault') or {}
        if (pre.get('instants') or 0) > 0 and (pre.get('span_s') or 0) > 0:
            healthy += 1
            incidents += int(pre.get('false_incidents') or 0)
            span += float(pre['span_s'])
    hours = span / 3600.0
    fi_ub = round(poisson_upper(incidents) / hours, 6) if hours > 0 else None
    md = statistics.median([_inf(e['streams'][sid].get('fault_detection_delay_s')) for e in fault]) if fault else None
    rd = statistics.median([_inf(e['rules_delay_s']) for e in fault]) if fault else None
    fin = (lambda x: None if x is None or math.isinf(x) else round(x, 3))
    return {'episodes': len(eps), 'fault_episodes': len(fault), 'healthy_episodes': healthy, 'confusion': c,
            'precision': round(c['TP'] / (c['TP'] + c['FP']), 6) if c['TP'] + c['FP'] else None,
            'precision_wilson_lower': wilson_lower(c['TP'], c['TP'] + c['FP']),
            'false_incidents': incidents, 'healthy_hours': round(hours, 6),
            'false_incidents_per_healthy_hour': round(incidents / hours, 6) if hours > 0 else None,
            'false_incidents_per_healthy_hour_upper': fi_ub,
            'median_detection_delay_s': fin(md), 'rules_median_detection_delay_s': fin(rd),
            'median_detection_delay_missed': md is not None and math.isinf(md),
            'detection_no_worse_than_rules': md is not None and md <= rd,
            'sufficient': len(fault) >= policy['min_fault_episodes'] and healthy >= policy['min_healthy_episodes']}


def health(eps, sid, policy):
    """(failed, detail) of model health over every episode of the version, and the healthy-window anomaly rate (drift)."""
    rec = inv = unj = ab = fp = tn = 0
    for e in eps:
        st = e['streams'][sid]
        rec += int(st.get('records') or 0)
        inv += int(st.get('invalid') or 0)
        unj += int(st.get('unjoined') or 0)
        ab += int(st.get('abstained') or 0)
        fp += int((st.get('confusion') or {}).get('FP') or 0)
        tn += int((st.get('confusion') or {}).get('TN') or 0)
    share = round(ab / rec, 6) if rec else 0.0
    rate = round(fp / (fp + tn), 6) if fp + tn else 0.0
    why = (['%d invalid score record(s)' % inv] if inv else []) + (['%d unjoined score record(s)' % unj] if unj else []) + \
          (['abstention share %s > %s' % (share, policy['max_abstention_share'])] if share > policy['max_abstention_share'] else [])
    return {'records': rec, 'invalid': inv, 'unjoined': unj, 'abstention_share': share, 'healthy_anomaly_rate': rate,
            'failed': bool(why), 'detail': '; '.join(why),
            'drift': rate > policy['max_healthy_anomaly_rate']}


def promotion_failures(m, policy):
    out = []
    if m['precision_wilson_lower'] < policy['precision_wilson_lower_min']:
        out.append('precision Wilson lower bound %s < %s' % (m['precision_wilson_lower'], policy['precision_wilson_lower_min']))
    ub = m['false_incidents_per_healthy_hour_upper']
    if ub is None or ub > policy['false_incidents_per_healthy_hour_upper_max']:
        out.append('false_incidents per healthy hour upper bound %s > %s' % (ub, policy['false_incidents_per_healthy_hour_upper_max']))
    if not m['detection_no_worse_than_rules']:
        out.append('detection_delay median %s s is worse than the rules\' %s s' % (m['median_detection_delay_s'],
                                                                                   m['rules_median_detection_delay_s']))
    return out


def worse_failures(m, policy):
    out = []
    if m['precision'] is not None and m['precision'] < policy['precision_wilson_lower_min']:
        out.append('precision %s < %s' % (m['precision'], policy['precision_wilson_lower_min']))
    r = m['false_incidents_per_healthy_hour']
    if r is not None and r > policy['false_incidents_per_healthy_hour_upper_max']:
        out.append('false_incidents per healthy hour %s > %s' % (r, policy['false_incidents_per_healthy_hour_upper_max']))
    return out


def _down(level):
    return LEVELS[max(0, LEVELS.index(level) - 1)]


def _up(level):
    return LEVELS[min(len(LEVELS) - 1, LEVELS.index(level) + 1)]


def assess(sid, spec, level, rows, policy, cited):
    """(new level, reason, detail, metrics, evidence scorecards) for one stream version at `level`. `cited`: the campaigns the
    version's previous change cited (a promotion needs another one)."""
    version = spec.candidate_name
    mine = [e for e in rows if sid in e['streams'] and (e['streams'][sid].get('model_versions') or []) == [version]]
    promo, demo, excluded, refs = [], [], {}, []
    for e in mine:
        unseen = spec.unseen_world(e['world_bundle_sha256'])
        why = None if unseen else 'TRAINING_WORLD' if unseen is False else \
            'UNKNOWN_WORLD' if spec.training_worlds_status == 'DECLARED' else 'TRAINING_WORLDS_UNDECLARED'
        if unseen:
            promo.append(e)
        else:
            excluded[why] = excluded.get(why, 0) + 1
        if unseen is not False:
            demo.append(e)
        refs.append({k: e[k] for k in ('campaign', 'path', 'sha256', 'episode_id', 'world_bundle_sha256', 'evaluation_path',
                                       'evaluation_sha256')} | {'counted': bool(unseen), 'excluded_reason': why})
    h = health(mine, sid, policy)
    pm, dm = metrics(promo, sid, policy), metrics(demo, sid, policy)
    pm['excluded'] = excluded
    out = {'promotion': pm, 'demotion': dm, 'health': h}

    def r(new, reason, detail):
        return new, reason, detail, out, refs
    if h['failed']:
        return r('SHADOW', 'MODEL_HEALTH', h['detail'])
    if h['drift']:
        return r(_down(level), 'DRIFT', 'healthy-window anomaly rate %s > %s' % (h['healthy_anomaly_rate'],
                                                                               policy['max_healthy_anomaly_rate']))
    worse = worse_failures(dm, policy) if dm['sufficient'] else []
    if worse and level != 'SHADOW':
        return r(_down(level), 'WORSE_SCORECARD', '; '.join(worse))
    if level == 'ACT_LOW':
        return r(level, 'HOLD_AT_TOP', 'ACT_LOW is the highest level a model can hold')
    if spec.training_worlds_status != 'DECLARED':
        return r(level, 'TRAINING_WORLDS_UNDECLARED', 'no promotion: %s (status %s); the bundle must declare training_worlds'
                 % (spec.training_worlds_reason, spec.training_worlds_status))
    if not pm['sufficient']:
        return r(level, 'HOLD_INSUFFICIENT_EPISODES', '%d fault and %d healthy episode(s) on unseen worlds; %d and %d needed' % (
            pm['fault_episodes'], pm['healthy_episodes'], policy['min_fault_episodes'], policy['min_healthy_episodes']))
    fail = promotion_failures(pm, policy)
    if fail:
        return r(level, 'HOLD_THRESHOLDS_NOT_MET', '; '.join(fail))
    if not {e['campaign'] for e in promo} - set(cited):
        return r(level, 'HOLD_NO_NEW_EVIDENCE', 'every counted campaign was already cited by this version\'s previous change')
    return r(_up(level), 'PROMOTED', 'every threshold met on %d unseen-world episode(s)' % pm['episodes'])


# ------------------------------------------------------------------------------------------------------------ files
def _levels_doc(levels):
    return {'schema': oc.AUTHORITY_SCHEMA, 'statement': STATEMENT,
            'streams': [{'stream': s, 'model_version': v, 'level': lv} for s, (v, lv) in sorted(levels.items())]}


def _atomic_write(path, doc):
    raw = (json.dumps(doc, indent=1, sort_keys=True) + '\n').encode()
    p = oc.authority_problems(doc) if doc.get('schema') == oc.AUTHORITY_SCHEMA else []
    if p:
        raise de.Refused('AUTHORITY_INVALID', '; '.join(p))
    tmp = '%s.tmp-%d' % (path, os.getpid())
    with open(tmp, 'wb') as f:
        f.write(raw)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, path)
    return hashlib.sha256(raw).hexdigest()


def _read_levels(path):
    try:
        doc = common.read_json(path)
        return oc.authority_levels(doc), common.sha256_file(path)
    except (OSError, ValueError) as e:
        raise de.Refused('AUTHORITY_UNREADABLE', 'model authority %s: %s' % (path, e))


def _history(path):
    out = []
    if os.path.isfile(path):
        with open(path) as fh:
            for line in fh:
                if line.strip():
                    rec = json.loads(line)
                    if rec.get('schema') == CHANGE_SCHEMA and common.verify_stamp(rec):
                        out.append(rec)
    return out


def evaluate(work_root, inventory_path, policy_path=POLICY_PATH, now=None):
    """Assess every fused stream once, write the levels file and append one change-log entry per stream. Returns the entries."""
    de._assert_evaluator_path(work_root)
    root = os.path.abspath(work_root)
    policy = load_policy(policy_path)
    specs = load_inventory(inventory_path)
    inv_sha = common.sha256_file(inventory_path)
    rt = os.path.join(root, RUNTIME_NAME)
    levels, before = _read_levels(rt if os.path.isfile(rt) else DEFAULT_PATH)
    rows, refused = episodes(root)
    log = os.path.join(root, CHANGES_NAME)
    hist = _history(log)
    at = now or time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())
    new, entries = dict(levels), []
    for sid in STREAMS:
        spec = specs[sid]
        version = spec.candidate_name
        prev_v, prev_l = levels.get(sid, (None, None))
        base = {'schema': CHANGE_SCHEMA, 'evaluated_at': at, 'stream': sid, 'model_version': version,
                'thresholds': policy, 'inventory_sha256': inv_sha, 'authority_before_sha256': before,
                'training_worlds': {'status': spec.training_worlds_status, 'count': len(spec.training_worlds),
                                    'reason': spec.training_worlds_reason}}
        if prev_v != version:
            new[sid] = (version, 'SHADOW')
            entries.append(dict(base, old_level='SHADOW', new_level='SHADOW', changed=True, reason='NEW_VERSION',
                                detail='a new model version starts at SHADOW', previous={'model_version': prev_v, 'level': prev_l}
                                if prev_v else None, metrics=None, evidence={'campaigns': [], 'scorecards': [],
                                                                             'refused_scorecards': refused}))
            continue
        last = [h for h in hist if h['stream'] == sid and h['model_version'] == version and h['changed']]
        cited = (last[-1]['evidence']['campaigns'] if last else [])
        lvl, reason, detail, m, refs = assess(sid, spec, prev_l, rows, policy, cited)
        new[sid] = (version, lvl)
        entries.append(dict(base, old_level=prev_l, new_level=lvl, changed=lvl != prev_l, reason=reason, detail=detail,
                            previous=None, metrics=m,
                            evidence={'campaigns': sorted({x['campaign'] for x in refs if x['counted']}), 'scorecards': refs,
                                      'refused_scorecards': refused}))
    after = _atomic_write(rt, _levels_doc(new))
    with open(log, 'a') as fh:
        for e in entries:
            fh.write(json.dumps(common.stamp(dict(e, authority_after_sha256=after)), sort_keys=True) + '\n')
        fh.flush()
        os.fsync(fh.fileno())
    return _history(log)[-len(entries):]


def write_default(inventory_path, out=DEFAULT_PATH):
    """The committed default: every fused stream of the bundle at ADVISE, under its current model version."""
    specs = load_inventory(inventory_path)
    doc = _levels_doc({sid: (specs[sid].candidate_name, 'ADVISE') for sid in STREAMS})
    doc['statement'] = ('Earned model authority, the committed default: every stream of the current model bundle that the Brain '
                        'consumes (M1, M3, M4) at ADVISE (raises confidence, appears in explanations, reports and root-cause '
                        'ranking; never acts alone). M2 and the M5 formulas are scored and recorded, but the Brain never fuses '
                        'them (contracts FUSED_STREAMS), so no level applies to them. A version this file does not name is '
                        'SHADOW. Only the evaluator changes levels, in <work root>/MODEL-AUTHORITY.json '
                        '(ops/factory/v2/model_authority.py); no human approval is involved. Generated by '
                        '`model_authority.py default` from the bundle inventory (sha256 %s).' % common.sha256_file(inventory_path))
    return _atomic_write(out, doc)


def main(argv=None):
    ap = argparse.ArgumentParser(description='earned model authority (evaluator plane)')
    sub = ap.add_subparsers(dest='cmd', required=True)
    e = sub.add_parser('evaluate', help='assess every fused stream from the verified scorecards under the work root')
    e.add_argument('--work-root', required=True)
    e.add_argument('--inventory', help='the bundle inventory (default: the installed one, installed_inventory())')
    e.add_argument('--policy', default=POLICY_PATH)
    d = sub.add_parser('default', help='write the committed default (every current stream at ADVISE)')
    d.add_argument('--inventory', required=True)
    d.add_argument('--out', default=DEFAULT_PATH)
    a = ap.parse_args(argv)
    try:
        if a.cmd == 'default':
            print(json.dumps({'out': a.out, 'file_sha256': write_default(a.inventory, a.out)}))
            return 0
        for x in evaluate(a.work_root, a.inventory or installed_inventory(), a.policy):
            print(json.dumps({k: x[k] for k in ('stream', 'model_version', 'old_level', 'new_level', 'reason', 'detail')}))
    except de.Refused as x:
        print(json.dumps({'refused': x.code, 'detail': x.detail}))
        return 3
    return 0
