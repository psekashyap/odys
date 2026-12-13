#!/usr/bin/env python3
"""Earned model authority, the evaluator side (evaluator plane; nothing here is a Brain input except the levels file it writes).

Each model stream version (M1, M3, M4: the streams the Brain fuses) holds one level:
  SHADOW   recorded only;
  ADVISE   raises confidence and appears in explanations, reports and root-cause ranking; never acts alone (the default);
  ACT_LOW  defined by the contract, but in v1 no consumer honours it: the Brain and governance cap every stream at ADVISE
           (contracts AUTHORITY_CAP), so no model stream is ever the basis of an action. No model ever triggers a HIGH action.

v1 is REPORT-ONLY for promotions. evaluate() computes every transition from verified campaign scorecards (decision_eval:
<work root>/<campaign>/run/<ep>/SCORECARD.json bound to its sealed intake and evaluation record, which carries the per-stream
window scoring), but a promotion is never written into the levels file: it is recorded as WOULD_PROMOTE (from, to, the
counted episodes and the metrics that justify it) in the change log. Demotions (MODEL_HEALTH -> SHADOW, DRIFT, WORSE_SCORECARD)
and a new model version starting at SHADOW still apply: they only lower authority. It writes:
  <work root>/MODEL-AUTHORITY.json           odys.model-authority.v1: {stream, model_version, level} only (the Brain reads
                                             it once per campaign through a pinned copy; odys_brain/authority.py);
  <work root>/MODEL-AUTHORITY-CHANGES.jsonl  one stamped odys.model-authority-change.v1 entry per stream per evaluation:
                                             old/new level, model version, reason (WOULD_PROMOTE with its from/to), thresholds,
                                             metrics, training-world declaration and the evidence (campaign ids, scorecard
                                             paths and sha256, the episodes counted).

Rules (thresholds: policy/model-authority-policy.json, tighten-only):
  * a model version the levels file does not name starts at SHADOW (NEW_VERSION); scorecards of another version never count;
  * at most one step per evaluation, and every verdict rests on evidence no earlier verdict of the version (WOULD_PROMOTE,
    PROMOTED from older logs, MODEL_HEALTH, DRIFT, WORSE_SCORECARD; evidence.cited) rested on: each episode counts ONCE.
    An episode is its episode_id (assigned when the episode ran; the scorecard's path, its bytes and its world record are
    not part of it, so a re-evaluated scorecard, a copied campaign directory or a changed world digest is the same
    episode): seen before, it is CITED_BEFORE; seen twice in one evaluation, DUPLICATE_EPISODE; without an id,
    EPISODE_UNIDENTIFIED; never counted again;
  * FRESH evidence for a (would-be) promotion: an episode counts toward a version only when (a) its world was generated after
    the version was frozen (scorecard world_generated_at later than the inventory stream's frozen_at), (b) its world (scorecard
    world_bundle_sha256) is outside the version's declared training worlds (SIX-STREAM-INVENTORY.json `training_worlds`,
    odys_models/inventory.py) and (c) it was never counted before. Neither time is invented: when either is missing or
    malformed the episode is FRESHNESS_UNKNOWN, a world generated at or before the freeze is WORLD_BEFORE_FREEZE, and neither
    counts. Today the bundle records no freeze time for M1/M3/M4 and no scorecard records its world's generation time
    (writing both, with training_worlds, at packaging is phase 2), so no episode counts toward a promotion yet. A version
    with no valid training-world declaration is never (would never be) promoted (TRAINING_WORLDS_UNDECLARED). Each
    promotion step meets EVERY threshold (>= 30 fault and >= 30 healthy episodes, the Wilson and Poisson bounds, the
    detection delay) on its own episodes;
  * demotion counts every fresh (never counted) episode of the version except those proven to be training worlds, and needs
    no declaration and no times: MODEL_HEALTH -> SHADOW, DRIFT -> one step down, WORSE_SCORECARD (precision, false
    incidents or a detection delay worse than the rules') -> one step down. Promotion needs the interval bounds to pass,
    demotion needs the point estimates to fail, so a version between the two holds. One bad campaign demotes once (never
    again on the same evidence).
Provenance: an evaluation appends its change entries (each with authority_after_sha256, the sha256 of the levels file it is
about to write) durably FIRST, then replaces the levels file atomically. A levels file is valid only while its sha256 equals
the last entry's authority_after_sha256 (or neither file exists: the committed default); anything else, and a torn or
unstamped change-log line, is refused and never guessed (verified_state). The Brain's pin checks the same before a campaign
uses the file (odys_brain/authority.pin, every line verified the same way).
The evaluator writes only where the Brain's input guard can read (odys_brain/guard.py). A whole evaluation runs under an
exclusive flock on <work root>/MODEL-AUTHORITY.lock (the pin reads under it shared; each waits at most LOCK_WAIT_S, then
refuses), so concurrent evaluations serialize and a pin never reads between the append and the replace.
No human approval exists, and no command adopts, approves or overrides a level.

Threat model: the change-log stamp is an unkeyed content hash. It detects torn, edited and hand-written records, not a
deliberate forger: a process with the same uid and write access to the work root can write a matching levels file and log
entry. That is equivalent to editing ODYS code and is out of scope (no keys, no signatures); stronger pin provenance checks
are a phase-2 item. Whatever a file says, v1 caps every stream at ADVISE, so no file lets a model act.

  python3 -I -B factory/model_authority.py evaluate --work-root <dir> --inventory <model root>/research/manifests/SIX-STREAM-INVENTORY.json
  python3 -I -B factory/model_authority.py default --inventory <...>/SIX-STREAM-INVENTORY.json [--out apps/odys-models/MODEL-AUTHORITY.json]
"""
if __name__ == '__main__' and not __package__:      # script mode: run the package module (one module identity)
    import os as _os
    import sys as _sys
    _sys.path.insert(0, _os.path.dirname(_os.path.dirname(_os.path.abspath(__file__))))
    from factory import model_authority as _ma  # noqa: E402
    _sys.exit(_ma.main())

import argparse  # noqa: E402
import calendar  # noqa: E402
import contextlib  # noqa: E402
import fcntl  # noqa: E402
import hashlib  # noqa: E402
import stat  # noqa: E402
import json  # noqa: E402
import math  # noqa: E402
import os  # noqa: E402
import re  # noqa: E402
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
LOCK_NAME = 'MODEL-AUTHORITY.lock'     # held exclusively across an evaluation; the Brain's pin reads under it shared
LOCK_WAIT_S = 30.0                     # an evaluation waits at most this long for another one (or a pin), then refuses
SHA_RE = re.compile(r'^[0-9a-f]{64}$')
# the verdicts that rest on evidence: their cited episodes are spent for every later verdict of the same version (PROMOTED:
# change logs written before promotions became report-only)
CONSUMING = ('WOULD_PROMOTE', 'PROMOTED', 'MODEL_HEALTH', 'DRIFT', 'WORSE_SCORECARD')
TIME_RE = re.compile(r'^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$')     # a UTC time as the records write it (common.utcnow)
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
                 # DRIFT: demote one step when more than this share of healthy (PRE_FAULT) windows is scored ANOMALOUS (0.10,
                 # accepted by the owner).
                 ('max_healthy_anomaly_rate', float, 0.1, 0.0))
STATEMENT = ('Earned model authority, written only by the evaluator (factory/model_authority.py) from verified campaign '
             'scorecards: one level per stream and model version (SHADOW recorded only, ADVISE raises confidence; v1 caps every '
             'stream at ADVISE, so no model acts alone and no model triggers a HIGH action). Promotions are report-only '
             '(WOULD_PROMOTE in the change log); only demotions change a level here. A version not named here is SHADOW. Metrics '
             'and evidence are in MODEL-AUTHORITY-CHANGES.jsonl beside this file, never here.')


# ------------------------------------------------------------------------------------------------------------ statistics
def wilson_lower(k, n, z=Z95):
    """Lower end of the Wilson score interval of k successes in n trials (0.0 when n is 0)."""
    if n <= 0:
        return 0.0
    p = k / n
    den = 1 + z * z / n
    return round((p + z * z / (2 * n) - z * math.sqrt(p * (1 - p) / n + z * z / (4 * n * n))) / den, 6)


def _poisson_cdf(k, lam):
    """P(X <= k) for X ~ Poisson(lam), summed in log space (exp(-lam) alone underflows near lam 745)."""
    if lam <= 0:
        return 1.0
    ll = math.log(lam)
    logs = [-lam + i * ll - math.lgamma(i + 1) for i in range(k + 1)]
    top = max(logs)
    return min(1.0, math.exp(top) * sum(math.exp(x - top) for x in logs))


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
                         'world_generated_at': card.get('world_generated_at'),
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
    if m['fault_episodes'] and not m['detection_no_worse_than_rules']:
        out.append('detection_delay median %s s is worse than the rules\' %s s' % (m['median_detection_delay_s'],
                                                                                   m['rules_median_detection_delay_s']))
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


def identity(e):
    """The identity keys of one episode row (or evidence reference): the episode itself, its episode_id (assigned when the
    episode ran). Never its path, its scorecard bytes or its world digest: a copied campaign directory, a re-evaluated
    scorecard or a changed world record is the same episode. Empty for a row without an id (EPISODE_UNIDENTIFIED)."""
    ep = e.get('episode_id')
    return {('EPISODE', ep)} if isinstance(ep, str) and ep else set()


def spent(hist, sid, version):
    """The identity keys (identity()) of the episodes an earlier verdict of this stream version rested on (CONSUMING reasons).
    A cited path whose reference is missing from its entry, or names no episode, is spent by path (never guessed fresh)."""
    out = set()
    for h in hist:
        if h.get('stream') != sid or h.get('model_version') != version or h.get('reason') not in CONSUMING:
            continue
        ev = h.get('evidence') or {}
        refs = {r.get('path'): r for r in ev.get('scorecards') or [] if isinstance(r, dict)}
        for p in ev.get('cited') or []:
            out |= (identity(refs[p]) if p in refs else set()) or {('PATH', p)}
    return out


def _epoch(t):
    """Seconds of a UTC time written as common.utcnow() writes it, else None (missing or malformed: never guessed)."""
    if not (isinstance(t, str) and TIME_RE.match(t)):
        return None
    try:
        return calendar.timegm(time.strptime(t, '%Y-%m-%dT%H:%M:%SZ'))
    except ValueError:
        return None


def freshness(spec, row):
    """None when the episode's world was generated after the version was frozen (scorecard world_generated_at later than the
    inventory stream's frozen_at), else why not: FRESHNESS_UNKNOWN (either time missing or malformed) or WORLD_BEFORE_FREEZE."""
    frozen, made = _epoch(spec.raw.get('frozen_at')), _epoch(row.get('world_generated_at'))
    if frozen is None or made is None:
        return 'FRESHNESS_UNKNOWN'
    return None if made > frozen else 'WORLD_BEFORE_FREEZE'


def assess(sid, spec, level, rows, policy, used):
    """(new level, reason, detail, metrics, evidence scorecards, cited paths) for one stream version at `level`. `used`: the
    identity keys of the episodes earlier verdicts of the version rested on (spent()); only the others are judged, each
    episode once: a row whose episode an earlier row of this evaluation already has is a DUPLICATE_EPISODE, never counted.
    A promotion is computed but never applied: it returns `level` with reason WOULD_PROMOTE (metrics['would_promote'])."""
    version = spec.candidate_name
    mine = [e for e in rows if sid in e['streams'] and (e['streams'][sid].get('model_versions') or []) == [version]]
    fresh, promo, demo, excluded, refs, seen = [], [], [], {}, [], set()
    for e in mine:
        unseen = spec.unseen_world(e['world_bundle_sha256'])
        keys = identity(e)
        cited, dup = bool(keys & used or ('PATH', e['path']) in used), bool(keys & seen)
        seen |= keys
        new = bool(keys) and not cited and not dup
        why = 'CITED_BEFORE' if cited else 'DUPLICATE_EPISODE' if dup else 'EPISODE_UNIDENTIFIED' if not keys else \
            ('TRAINING_WORLD' if unseen is False else 'UNKNOWN_WORLD' if spec.training_worlds_status == 'DECLARED'
             else 'TRAINING_WORLDS_UNDECLARED') if not unseen else freshness(spec, e)
        counted = new and why is None
        if new:
            fresh.append(e)
            if counted:
                promo.append(e)
            if unseen is not False:
                demo.append(e)
        if why:
            excluded[why] = excluded.get(why, 0) + 1
        refs.append({k: e[k] for k in ('campaign', 'path', 'sha256', 'episode_id', 'world_bundle_sha256', 'world_generated_at',
                                       'evaluation_path', 'evaluation_sha256')} | {'fresh': new, 'counted': counted,
                                                                                   'excluded_reason': why})
    h = health(fresh, sid, policy)
    pm, dm = metrics(promo, sid, policy), metrics(demo, sid, policy)
    pm['excluded'] = excluded
    out = {'promotion': pm, 'demotion': dm, 'health': h}

    def r(new, reason, detail, cited=()):
        return new, reason, detail, out, refs, sorted(e['path'] for e in cited)
    if mine and not fresh:
        return r(level, 'HOLD_NO_NEW_EVIDENCE', 'no scorecard of this version is new: each was cited by an earlier verdict, is a duplicate episode or has no episode id')
    if h['failed']:
        return r('SHADOW', 'MODEL_HEALTH', h['detail'], fresh)
    if h['drift']:
        return r(_down(level), 'DRIFT', 'healthy-window anomaly rate %s > %s' % (h['healthy_anomaly_rate'],
                                                                               policy['max_healthy_anomaly_rate']), fresh)
    worse = worse_failures(dm, policy) if dm['sufficient'] else []
    if worse and level != 'SHADOW':
        return r(_down(level), 'WORSE_SCORECARD', '; '.join(worse), demo)
    if level == 'ACT_LOW':
        return r(level, 'HOLD_AT_TOP', 'ACT_LOW is the highest level a model can hold')
    if spec.training_worlds_status != 'DECLARED':
        return r(level, 'TRAINING_WORLDS_UNDECLARED', 'no promotion: %s (status %s); the bundle must declare training_worlds'
                 % (spec.training_worlds_reason, spec.training_worlds_status))
    if not pm['sufficient']:
        return r(level, 'HOLD_INSUFFICIENT_EPISODES', '%d fault and %d healthy fresh episode(s) of worlds generated after the '
                 'version was frozen and outside its training worlds; %d and %d needed (an episode counts once)' % (
                     pm['fault_episodes'], pm['healthy_episodes'], policy['min_fault_episodes'], policy['min_healthy_episodes']))
    fail = promotion_failures(pm, policy)
    if fail:
        return r(level, 'HOLD_THRESHOLDS_NOT_MET', '; '.join(fail))
    out['would_promote'] = {'from': level, 'to': _up(level), 'episode_ids': sorted(e['episode_id'] for e in promo)}
    return r(level, 'WOULD_PROMOTE', 'every threshold met on %d fresh episode(s): would promote %s -> %s; v1 promotions are '
             'report-only, the level is unchanged' % (pm['episodes'], level, _up(level)), promo)


# ------------------------------------------------------------------------------------------------------------ files
def _levels_doc(levels):
    return {'schema': oc.AUTHORITY_SCHEMA, 'statement': STATEMENT,
            'streams': [{'stream': s, 'model_version': v, 'level': lv} for s, (v, lv) in sorted(levels.items())]}


def _serialize(doc):
    """(bytes, sha256) of a levels document; Refused unless it is exactly odys.model-authority.v1."""
    raw = (json.dumps(doc, indent=1, sort_keys=True) + '\n').encode()
    p = oc.authority_problems(doc) if doc.get('schema') == oc.AUTHORITY_SCHEMA else []
    if p:
        raise de.Refused('AUTHORITY_INVALID', '; '.join(p))
    return raw, hashlib.sha256(raw).hexdigest()


def _replace(path, raw):
    tmp = '%s.tmp-%d' % (path, os.getpid())
    with open(tmp, 'wb') as f:
        f.write(raw)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, path)


def _atomic_write(path, doc):
    raw, sha = _serialize(doc)
    _replace(path, raw)
    return sha


def _read_levels(path):
    try:
        if os.path.islink(path) or not os.path.isfile(path):
            raise OSError('not a regular file')
        doc = common.read_json(path)
        return oc.authority_levels(doc), common.sha256_file(path)
    except (OSError, ValueError, KeyError, TypeError) as e:
        raise de.Refused('AUTHORITY_UNREADABLE', 'model authority %s: %s' % (path, e))


def _history(path):
    """Every change entry, in order. Refused (never guessed) when the last line is torn (an interrupted append) or any line is
    not a stamped odys.model-authority-change.v1 entry naming the authority_after_sha256 it was written for."""
    if not os.path.lexists(path):
        return []
    try:
        if os.path.islink(path):
            raise OSError('a symlink')
        with open(path, 'rb') as fh:
            raw = fh.read()
    except OSError as e:
        raise de.Refused('CHANGE_LOG_INVALID', 'model authority change log %s: %s' % (path, e))
    if raw and not raw.endswith(b'\n'):
        raise de.Refused('CHANGE_LOG_TORN', 'the last line of %s is incomplete (an interrupted append); it is never guessed or '
                         'skipped, and the levels it would have recorded are not used' % path)
    out = []
    for n, line in enumerate(raw.split(b'\n')[:-1], 1):
        try:
            rec = json.loads(line)
        except ValueError:
            rec = None
        if not isinstance(rec, dict) or rec.get('schema') != CHANGE_SCHEMA or not common.verify_stamp(rec) or \
                not SHA_RE.fullmatch(str(rec.get('authority_after_sha256'))):
            raise de.Refused('CHANGE_LOG_INVALID', '%s line %d is not a stamped %s entry with authority_after_sha256'
                             % (path, n, CHANGE_SCHEMA))
        out.append(rec)
    return out


def verified_state(root):
    """(levels, sha256 of the levels file, change history) of a work root, with its provenance checked: neither file (the
    committed default), or a levels file whose sha256 is the last change entry's authority_after_sha256. Refused otherwise:
    a hand-written or edited levels file, a levels file without its entry or an entry without its levels file (an
    interrupted evaluation), a torn or invalid change log."""
    rt, log = os.path.join(root, RUNTIME_NAME), os.path.join(root, CHANGES_NAME)
    hist = _history(log)
    if not os.path.lexists(rt) and not hist:
        if os.path.lexists(log):
            raise de.Refused('AUTHORITY_PROVENANCE', 'the change log %s is empty but exists' % log)
        levels, sha = _read_levels(DEFAULT_PATH)
        return levels, sha, hist
    if not os.path.lexists(rt) or not hist:
        raise de.Refused('AUTHORITY_PROVENANCE', 'model authority %s and its change log %s must both exist or both be absent '
                         '(an interrupted evaluation or a hand-placed file); refused, never guessed' % (rt, log))
    levels, sha = _read_levels(rt)
    want = hist[-1]['authority_after_sha256']
    if sha != want:
        raise de.Refused('AUTHORITY_PROVENANCE', 'model authority %s has sha256 %s, but the last change entry was written for '
                         '%s: not the evaluator\'s file (edited, hand-written or an interrupted evaluation)' % (rt, sha, want))
    return levels, sha, hist


def brain_readable(path):
    """Refused unless the Brain's input guard would read `path` as authority (odys_brain/guard.py, the same rule)."""
    sys.path.insert(0, os.path.join(REPO, 'apps', 'odys-brain'))
    try:
        from odys_brain import guard
    finally:
        sys.path.pop(0)
    try:
        guard.check(path, 'authority')
    except Exception as e:  # noqa: BLE001 - odys_brain's own Refused
        raise de.Refused('AUTHORITY_PATH_NOT_BRAIN_READABLE', 'the evaluator never writes model authority where the Brain '
                         'cannot read it: %s' % e)


@contextlib.contextmanager
def evaluator_lock(root, wait_s=None):
    """The exclusive flock on <root>/MODEL-AUTHORITY.lock for one whole evaluation (read state, append, replace): concurrent
    evaluations serialize, and the Brain's pin (a shared lock) never reads between the append and the replace. Waits at
    most LOCK_WAIT_S, then Refused (AUTHORITY_LOCKED)."""
    path = os.path.join(root, LOCK_NAME)
    try:
        fd = os.open(path, os.O_RDWR | os.O_CREAT | os.O_NOFOLLOW | os.O_CLOEXEC, 0o644)
    except OSError as e:
        raise de.Refused('AUTHORITY_LOCKED', 'the model authority lock %s cannot be opened: %s' % (path, e))
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            raise de.Refused('AUTHORITY_LOCKED', 'the model authority lock %s is not a regular file' % path)
        deadline = time.monotonic() + (LOCK_WAIT_S if wait_s is None else wait_s)
        while True:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if time.monotonic() >= deadline:
                    raise de.Refused('AUTHORITY_LOCKED', 'another evaluation (or a campaign pin) held %s for more than %s s'
                                     % (path, LOCK_WAIT_S if wait_s is None else wait_s))
                time.sleep(0.05)
        yield
    finally:
        os.close(fd)


def evaluate(work_root, inventory_path, policy_path=POLICY_PATH, now=None):
    """Assess every fused stream once, write the levels file and append one change-log entry per stream. Returns the entries.
    The whole evaluation (state read, append, replace) runs under evaluator_lock."""
    de._assert_evaluator_path(work_root)
    root = os.path.abspath(work_root)
    rt, log = os.path.join(root, RUNTIME_NAME), os.path.join(root, CHANGES_NAME)
    brain_readable(rt)
    policy = load_policy(policy_path)
    specs = load_inventory(inventory_path)
    inv_sha = common.sha256_file(inventory_path)
    with evaluator_lock(root):
        return _evaluate_locked(root, rt, log, policy, specs, inv_sha, now)


def _evaluate_locked(root, rt, log, policy, specs, inv_sha, now):
    levels, before, hist = verified_state(root)
    rows, refused = episodes(root)
    at = now or time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())
    new, entries = dict(levels), []
    for sid in STREAMS:
        spec = specs[sid]
        version = spec.candidate_name
        prev_v, prev_l = levels.get(sid, (None, None))
        base = {'schema': CHANGE_SCHEMA, 'evaluated_at': at, 'stream': sid, 'model_version': version,
                'thresholds': policy, 'inventory_sha256': inv_sha, 'authority_before_sha256': before,
                'training_worlds': {'status': spec.training_worlds_status, 'count': len(spec.training_worlds),
                                    'reason': spec.training_worlds_reason},
                'frozen_at': spec.raw.get('frozen_at')}
        if prev_v != version:
            new[sid] = (version, 'SHADOW')
            entries.append(dict(base, old_level='SHADOW', new_level='SHADOW', changed=True, reason='NEW_VERSION',
                                detail='a new model version starts at SHADOW', previous={'model_version': prev_v, 'level': prev_l}
                                if prev_v else None, metrics=None, evidence={'campaigns': [], 'cited': [], 'scorecards': [],
                                                                             'refused_scorecards': refused}))
            continue
        lvl, reason, detail, m, refs, cited = assess(sid, spec, prev_l, rows, policy, spent(hist, sid, version))
        new[sid] = (version, lvl)
        camps = {x['path']: x['campaign'] for x in refs}
        extra = {'would_promote': m.pop('would_promote')} if 'would_promote' in m else {}
        entries.append(dict(base, old_level=prev_l, new_level=lvl, changed=lvl != prev_l, reason=reason, detail=detail,
                            previous=None, metrics=m, **extra,
                            evidence={'campaigns': sorted({camps[p] for p in cited}), 'cited': cited, 'scorecards': refs,
                                      'refused_scorecards': refused}))
    raw, after = _serialize(_levels_doc(new))
    stamped = [common.stamp(dict(e, authority_after_sha256=after)) for e in entries]
    with open(log, 'a') as fh:          # the record first, durably: a crash before the replace is refused, never lost
        for e in stamped:
            fh.write(json.dumps(e, sort_keys=True) + '\n')
        fh.flush()
        os.fsync(fh.fileno())
    _replace(rt, raw)
    return stamped


def write_default(inventory_path, out=DEFAULT_PATH):
    """The committed default: every fused stream of the bundle at ADVISE, under its current model version."""
    specs = load_inventory(inventory_path)
    doc = _levels_doc({sid: (specs[sid].candidate_name, 'ADVISE') for sid in STREAMS})
    doc['statement'] = ('Earned model authority, the committed default: every stream of the current model bundle that the Brain '
                        'consumes (M1, M3, M4) at ADVISE (raises confidence, appears in explanations, reports and root-cause '
                        'ranking; never acts alone). M2 and the M5 formulas are scored and recorded, but the Brain never fuses '
                        'them (contracts FUSED_STREAMS), so no level applies to them. A version this file does not name is '
                        'SHADOW. v1 honours no level above ADVISE (the Brain and governance cap every stream at '
                        'ADVISE). Only the evaluator changes levels, in <work root>/MODEL-AUTHORITY.json '
                        '(factory/model_authority.py): promotions are report-only, demotions apply; no human approval is '
                        'involved. Generated by '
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
