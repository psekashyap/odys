"""ODYS live evaluation: the evaluator consumes the time-bound Brain decisions made DURING an episode (stdlib).

THE EVALUATOR PLANE, post-seal only. Input: the live observer's records (live_observer.py: LIVE-OBSERVER.jsonl, one
OBSERVATION.json per live view, each with the Brain's sealed decision and trace) and the executor's live lane directory
(LIVE-INDEX.jsonl and the write-once views). Nothing new is scored here: every decision goes through the existing independent
evaluator, ops/factory/v2/decision_eval.py, unchanged: register (decision and trace sealed before any truth read) ->
ledger-gated truth access -> detection, diagnosis, trajectory, XAI fidelity, action or justified inaction, recovery, and the
post-seal leakage scan of the decision, the trace and the live view.

  1. intake, before truth: every observation re-hashes to its log line; its decision re-hashes to the record; the decision is
     LIVE, names the live view it was made on (the BRAIN_5S view when the observer used one, else the Factory-step view), and
     that view re-hashes to the executor's index line of the same sequence; the Brain decided at or after the view's data
     cutoff (window end). A record that fails any check is refused, not scored.
  2. the sealed episode's truth (decision_eval.FactoryTruth over SCENARIOS.json). Its sealed-view binding is replaced by the
     live-index binding proven in step 1 (each live decision names a live view, never the sealed one); everything else of
     the truth gate stands.
  3. LIVE-EVALUATION.json keeps six results apart; none implies another:
       episode_validity   the sealed execution validity            (truth)
       fault_evidence     the measured within-episode manifestation (truth)
       detection          the first live decision that detected, or the first decision's MISSED / TRUE_NEGATIVE
       action             every live decision's action or inaction verdict, plus the executor's sealed remediation record
                          when given (--remediation) and its intervention audit (--intervention-audit: the pre-intervention
                          record sealed before the action and the outcome bound to it): ODYS proposing is not the executor
                          acting. An intervened episode is NOT_QUALIFIED and NOT_TRAINABLE (INTERVENED), and every decision
                          made at or after the action is phase AFTER_INTERVENTION
       qualification      only a Q1/Q2 record's Q2 verdict (--science); QUALIFIED only on Q2 ADMIT, never derived here
       training           only that record's training_use; NOT_TRAINABLE without one

  python3 -I -B apps/odys-demo/live_eval.py --observations OBS --live-dir LANE/<episode-id> --scenarios PACK/evaluator/SCENARIOS.json
      --out OUT [--store STORE] [--science Q1Q2.json] [--remediation REMEDIATION.json] [--intervention-audit AUDIT/<episode-id>]
"""
import argparse
import calendar
import datetime
import hashlib
import json
import os
import re
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))
sys.path.insert(0, HERE)
import protected_paths  # noqa: E402
from v2 import common, decision_eval as de, eval_rules_r2 as r2  # noqa: E402
from v2.connector import engine as eng  # noqa: E402

SCHEMA = 'odys.live-evaluation.v2'
R2_SCHEMA = 'odys.live-evaluation.r2-candidate.v1'
# ODYS-EVAL-R2 prospective adoption (docs/odys-integration/ODYS-EVAL-R2-PREREGISTRATION.md, "Adoption"): a human-written,
# committed record. R2 verdicts are of record only for an episode whose every live window starts at or after the record's
# effective_from, and only while the rules module and this evaluator are the bytes the record names. Anything else leaves
# them candidates. A historical episode is never re-graded.
R2_ADOPTION = os.path.join(REPO, 'docs', 'odys-integration', 'ODYS-EVAL-R2-ADOPTION.json')
R2_ADOPTION_SCHEMA = 'odys.eval-r2-adoption.v1'
R2_RECORD_SCHEMA = 'odys.live-evaluation.r2.v1'
R2_FILES = {True: 'LIVE-EVALUATION.R2.json', False: 'LIVE-EVALUATION.R2-CANDIDATE.json'}
R2_EVALUATOR_PINS = os.path.join(HERE, 'seq2_2_pins.sha256')
# No episode whose live data begins before this instant is ever graded under an R2 adoption, whatever a record says: it
# follows every live episode that existed when the adoption mechanism was written (the pilot launched 2026-11-25T08:31Z).
R2_EFFECTIVE_FLOOR = '2026-11-25T16:00:00Z'
_UTC = re.compile(r'[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?Z')
OBS_LOG, LIVE_INDEX = 'LIVE-OBSERVER.jsonl', 'LIVE-INDEX.jsonl'
GOV_LEDGER = os.path.join('_governance', 'GOVERNANCE-LEDGER.jsonl')
CONNECTOR_AUDIT = os.path.join('_governance', 'connector', 'observe', 'state', 'AUDIT.jsonl')


class Refused(Exception):
    pass


def _sha(p):
    with open(p, 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


def _t(s):
    return datetime.datetime.strptime(str(s).rstrip('Z').split('.')[0], '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc)


def _jsonl(p):
    with open(p) as f:
        return [json.loads(x) for x in f if x.strip()]


def _utc_ns(s):
    """The exact instant (ns since the epoch) of a strict UTC RFC 3339 string; ValueError for anything else."""
    if not isinstance(s, str) or not _UTC.fullmatch(s):
        raise ValueError('%r is not YYYY-MM-DDTHH:MM:SS[.fraction]Z' % (s,))
    base, _, frac = s[:-1].partition('.')
    whole = calendar.timegm(datetime.datetime.strptime(base, '%Y-%m-%dT%H:%M:%S').timetuple())
    return whole * 10 ** 9 + int((frac + '0' * 9)[:9])


def _ns_utc(ns):
    return datetime.datetime.fromtimestamp(ns // 10 ** 9, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S') + (
        '.%09dZ' % (ns % 10 ** 9) if ns % 10 ** 9 else 'Z')


def _committed_at(path):
    """The committer instant (ns) of the record's last commit when its bytes are exactly the HEAD blob of its own checkout;
    None otherwise (an uncommitted, modified or untracked record, or a tree without git, never adopts anything)."""
    d, n = os.path.dirname(path), os.path.basename(path)
    env = {k: v for k, v in os.environ.items() if not k.startswith('GIT_')}     # this checkout, never an inherited one
    try:
        def git(*a):
            return subprocess.run(['git', '-C', d] + list(a), capture_output=True, text=True, timeout=30, env=env)
        head = git('rev-parse', '--verify', '-q', 'HEAD:./%s' % n)
        here = git('hash-object', '--no-filters', '--', n)
        if head.returncode or here.returncode or head.stdout.strip() != here.stdout.strip():
            return None
        r = git('log', '-1', '--format=%ct', '--', n)
        return int(r.stdout.strip()) * 10 ** 9 if r.returncode == 0 and r.stdout.strip().isdigit() else None
    except (OSError, subprocess.SubprocessError, ValueError):
        return None


def _pins_verify():
    """Problems with the frozen evaluator pin list (seq2_2_pins.sha256, repo-relative `<sha256>  <path>` lines): the
    decision_eval / brain_scorecard bytes the R2 verdicts build on."""
    out = []
    try:
        with open(R2_EVALUATOR_PINS) as f:
            lines = [x.split() for x in f if x.strip() and not x.startswith('#')]
        if len(lines) < 8 or not {'ops/factory/v2/decision_eval.py', 'ops/factory/v2/brain_scorecard.py'} <= {x[1] for x in lines}:
            out.append('%s lacks the frozen evaluator entries' % os.path.relpath(R2_EVALUATOR_PINS, REPO))
        for h, rel in lines:
            if _sha(os.path.join(REPO, rel)) != h:
                out.append('%s does not match %s' % (rel, os.path.relpath(R2_EVALUATOR_PINS, REPO)))
    except (OSError, ValueError) as e:
        out.append('%s unreadable: %s' % (os.path.relpath(R2_EVALUATOR_PINS, REPO), type(e).__name__))
    return out


def _data_from(live):
    """The earliest data instant (ns) of every live view of the episode: each executor LIVE-INDEX window start and, for a
    BRAIN_5S view, its window.metrics_from (15 s earlier). ValueError when any is missing or malformed."""
    lines = _jsonl(os.path.join(live, LIVE_INDEX))
    if not lines:
        raise ValueError('no live window')
    ts = []
    for x in lines:
        ts.append(_utc_ns((x.get('window') or {}).get('start')))
        if x.get('brain_5s'):
            ts.append(_utc_ns((common.read_json(os.path.join(live, str(x['brain_5s'].get('file')))).get('window') or {})
                              .get('metrics_from')))
    return min(ts)


def r2_adoption(live, path=None):
    """(adopted, detail). adopted only when the adoption record is committed and unmodified, valid, pins the running rules
    module and evaluator, the frozen evaluator pins verify, and the episode's earliest live data instant is at or after
    the effective instant = max(effective_from, the record's commit, R2_EFFECTIVE_FLOOR): an adoption is never
    retroactive, however its fields are written. Missing, invalid or out of scope: False with the reason, never an error."""
    path = os.path.abspath(path or R2_ADOPTION)
    if not os.path.exists(path):
        return False, {'status': 'NOT_ADOPTED', 'reason': 'no adoption record (%s)' % os.path.relpath(path, REPO)}
    try:
        with open(path, 'rb') as f:
            raw = f.read()
        rsha, a = hashlib.sha256(raw).hexdigest(), json.loads(raw)
    except (OSError, ValueError, RecursionError) as e:
        return False, {'status': 'ADOPTION_RECORD_INVALID', 'problems': ['unreadable: %s' % type(e).__name__]}
    problems = []
    if not isinstance(a, dict):
        a, problems = {}, ['not a JSON object']
    for k, want in (('schema', R2_ADOPTION_SCHEMA), ('rules', r2.VERSION), ('module_sha256', _sha(r2.__file__)),
                    ('evaluator_sha256', _sha(os.path.abspath(__file__)))):
        if a.get(k) != want:
            problems.append('%s is %r, not %r' % (k, a.get(k), want))
    for k in ('adopted_by', 'independent_review'):
        if not isinstance(a.get(k), str) or not a[k].strip():
            problems.append('%s is missing' % k)
    eff = None
    try:
        eff, at = _utc_ns(a.get('effective_from')), _utc_ns(a.get('adopted_at'))
        if eff < at:
            problems.append('effective_from precedes adopted_at: an adoption is never retroactive')
    except ValueError as e:
        problems.append('effective_from / adopted_at: %s' % e)
    committed = _committed_at(path)
    if committed is None:
        problems.append('the record is not committed, or differs from its commit')
    problems += _pins_verify()
    if problems:
        return False, {'status': 'ADOPTION_RECORD_INVALID', 'record_sha256': rsha, 'problems': problems}
    start = max(eff, committed, _utc_ns(R2_EFFECTIVE_FLOOR))
    detail = {'record': os.path.relpath(path, REPO), 'record_sha256': rsha, 'effective_from': a['effective_from'],
              'record_committed_at': _ns_utc(committed), 'floor': R2_EFFECTIVE_FLOOR, 'effective_instant': _ns_utc(start),
              'adopted_by': a['adopted_by'], 'adopted_at': a['adopted_at'], 'independent_review': a['independent_review']}
    try:
        first = _data_from(live)
    except (OSError, ValueError, TypeError, AttributeError, RecursionError) as e:
        return False, dict(detail, status='NOT_IN_SCOPE', reason='the episode\'s live data instants are unreadable (%s): '
                           'it is not shown to be prospective; R2 verdicts stay candidates' % type(e).__name__)
    if first < start:
        return False, dict(detail, status='NOT_IN_SCOPE', first_data_at=_ns_utc(first),
                           reason='the episode\'s live data begins before the effective instant: not prospective under '
                                  'this record; R2 verdicts stay candidates')
    return True, dict(detail, status='ADOPTED', first_data_at=_ns_utc(first))


def view_accounting(obs, live):
    """Which view each window's models and Brain read: the live 5 s view, or a 15 s fallback and why."""
    acc = {'windows': 0, '5s': 0, '15s': 0, 'not_processed': 0, 'fallback_reasons': {}}
    index = {x.get('seq'): x for x in _jsonl(os.path.join(live, LIVE_INDEX))}
    for line in _jsonl(os.path.join(obs, OBS_LOG)):
        acc['windows'] += 1
        try:
            rec = common.read_json(os.path.join(obs, '%04d' % line.get('seq'), 'OBSERVATION.json'))
        except (OSError, ValueError, TypeError):
            rec = {}
        used = rec.get('view_used') or ('15s' if rec.get('status') == 'OK' else None)   # records from before the 5 s lane
        if used not in ('5s', '15s'):
            acc['not_processed'] += 1
            continue
        acc[used] += 1
        if used == '15s':
            r5 = rec.get('view_5s') or {}
            why = r5.get('reason') or r5.get('status') or ('OFF' if not (index.get(line.get('seq')) or {}).get('brain_5s') else '?')
            acc['fallback_reasons'][why] = acc['fallback_reasons'].get(why, 0) + 1
    return acc


def intake(obs, live):
    """[(seq, decision, trace, view path, observation)] verified before any truth; refusals listed, never scored."""
    index = {x.get('seq'): x for x in _jsonl(os.path.join(live, LIVE_INDEX))}
    ok, refused = [], []
    for line in _jsonl(os.path.join(obs, OBS_LOG)):
        seq = line.get('seq')
        try:
            if line.get('status') != 'OK':
                raise Refused('observation status %s' % line.get('status'))
            p = os.path.join(obs, '%04d' % seq, 'OBSERVATION.json')
            if line.get('observation') != os.path.relpath(p, obs) or _sha(p) != line.get('sha256'):
                raise Refused('observation does not re-hash to its log line')
            rec = common.read_json(p)
            dp, tp = os.path.join(obs, '%04d' % seq, 'brain', 'decision.json'), os.path.join(obs, '%04d' % seq, 'brain', 'trace.json')
            if _sha(dp) != (rec.get('brain') or {}).get('decision_sha256'):
                raise Refused('decision does not re-hash to the observation')
            dec, tr = common.read_json(dp), common.read_json(tp)
            il = index.get(seq) or {}
            used = rec.get('view_used', '15s')
            if used == '5s':        # the BRAIN_5S view the models and the Brain read: bound to the same index line
                v5 = il.get('brain_5s') or {}
                r5 = rec.get('view_5s') or {}
                if r5.get('status') != 'USED' or not v5 or (r5.get('file'), r5.get('sha256')) != (v5.get('file'), v5.get('sha256')):
                    raise Refused('the 5 s view the observation used is not the executor index line %s' % seq)
                vfile, vsum = v5.get('file'), v5.get('sha256')
            elif used == '15s':
                vfile, vsum = il.get('file'), il.get('sha256')
            else:
                raise Refused('view_used %r is neither 5s nor 15s' % used)
            vp = os.path.join(live, str(vfile))
            ep = os.path.basename(os.path.normpath(live))
            if rec.get('episode_ref') != ep or (dec.get('incident') or {}).get('episode_ref') != ep:
                raise Refused('episode binding: lane %s, observation %r, decision %r' % (
                    ep, rec.get('episode_ref'), (dec.get('incident') or {}).get('episode_ref')))
            if dec.get('data_state') != 'LIVE':
                raise Refused('decision data_state %r is not LIVE' % dec.get('data_state'))
            if not il or (rec.get('view') or {}).get('sha256') != il.get('sha256') or _sha(vp) != vsum:
                raise Refused('the live view does not re-hash to the executor index line %s' % seq)
            view = common.read_json(vp)
            vsha = hashlib.sha256(de.bo.canonical_view_bytes(view)).hexdigest()
            if used == '5s':
                bad = source_consistency(common.read_json(os.path.join(live, str(il.get('file')))), view)
                if bad:
                    raise Refused('the 5 s view is not the 5 s read of the window\'s source telemetry: %s (%d problem(s))'
                                  % (bad[0], len(bad)))
            if (dec.get('inputs') or {}).get('brainview_sha256') != vsha:
                raise Refused('the decision names another view than live view %s' % seq)
            end = (il.get('window') or {}).get('end')
            if rec.get('window') != il.get('window') or _t(dec['decided_at']) < _t(end):
                raise Refused('the decision precedes its data cutoff %s' % end)
            if _t((dec.get('incident') or {}).get('opened_at') or end) > _t(end):
                raise Refused('the decision opens its incident after its data cutoff %s (future information)' % end)
            ok.append((seq, dec, tr, vp, rec))
        except (Refused, OSError, ValueError, KeyError, TypeError) as e:
            refused.append({'seq': seq, 'refusal': str(e) if isinstance(e, Refused) else type(e).__name__})
    return ok, refused


def _instant(s):
    """An RFC 3339 instant to integer milliseconds (Prometheus instants are whole milliseconds)."""
    base, _, frac = str(s).rstrip('Z').partition('.')
    t = datetime.datetime.strptime(base, '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc)
    return int(t.timestamp()) * 1000 + int((frac + '000')[:3] or 0)


def source_consistency(view15, view5):
    """Problems ([] = none) with the claim that a live BRAIN_5S view is the 5 s read of the same source telemetry as the
    window's Factory-step view: every 5 s sample lies in [metrics_from, window end] on the 5 s grid from metrics_from, and
    every Factory-step sample appears unchanged, at the same instant, in a 5 s series with the same labels (the executor
    keeps a 5 s read only if thinning it reproduces the step read exactly). Nothing is interpolated in either view."""
    w = view5.get('window') or {}
    if not w.get('metrics_from') or w.get('start') != (view15.get('window') or {}).get('start') or \
            w.get('end') != (view15.get('window') or {}).get('end'):
        return ['the 5 s view does not carry the Factory-step view\'s window with a metrics_from']
    lo, end = _instant(w['metrics_from']), _instant(w['end'])
    key = lambda m: json.dumps({k: v for k, v in m.items() if k != 'samples'}, sort_keys=True)  # noqa: E731
    five, probs = {}, []
    for m in view5.get('metrics') or []:
        pts = {}
        for x in m.get('samples') or []:
            t = _instant(x['at'])
            if t < lo or t > end or (t - lo) % 5000:
                probs.append('5 s sample %s of %s is off the grid or outside the window' % (x['at'], m.get('name')))
            pts[t] = x.get('value')
        five.setdefault(key(m), []).append(pts)
    for m in view15.get('metrics') or []:
        cands = five.get(key(m)) or []
        for x in m.get('samples') or []:
            if not any(p.get(_instant(x['at']), object()) == x.get('value') for p in cands):
                probs.append('Factory-step sample %s of %s is not in the 5 s view' % (x['at'], m.get('name')))
    return probs


def _view_services(view):
    return {m.get('service') for m in view.get('metrics') or [] if isinstance(m, dict) and m.get('service')}


def model_evidence(seq_dir, dec, vsha, cutoff, episode, view):
    """(scores, features, account): the live observer's SHADOW score and feature records of one view, each verified before it
    reaches the evaluator: schema and contract, seal recomputed, bound to this episode, this exact view (sha256), a service of
    that view and an observation that ends at or before the decision's data cutoff; a score's feature record must itself be
    verified. Anything else is rejected with its reason and never scored. NOT_SCOREABLE records are kept: abstentions are
    results. Read before any truth (Brain-safe inputs only)."""
    acc = {'offered': {'scores': 0, 'features': 0}, 'accepted': {'scores': 0, 'features': 0}, 'rejected': {},
           'abstentions': {}, 'scored': 0, 'declared_by_decision': len(dec['inputs']['score_sha256s']),
           'declared_missing': [], 'cited_model_evidence': 0}
    c = r2.ts(cutoff)                  # exact instant: a sub-second overrun is future data
    services = _view_services(view)

    def bad(kind, why):
        acc['rejected'][why] = acc['rejected'].get(why, 0) + 1

    def check(r, kind):
        if kind == 'features':      # odys.model.features.v1 binds through source / subject / window
            src = r.get('source') or {}
            b = {'episode_ref': src.get('episode_ref'), 'brainview_sha256': src.get('sha256'), 'subject': r.get('subject'),
                 'observed_through': src.get('observed_through'), 'window': r.get('window')}
        else:                       # odys.model.score.v1
            b = r.get('binding') or {}
        if (r.get('seal') or {}).get('content_sha256') != de.oc.content_sha256(r):
            return 'SEAL_MISMATCH'
        if de.oc.problems(r):
            return 'CONTRACT_INVALID'
        if r.get('data_state') != 'LIVE':
            return 'NOT_LIVE'
        if b.get('episode_ref') != episode:
            return 'OTHER_EPISODE'
        if b.get('brainview_sha256') != vsha:
            return 'OTHER_VIEW'
        if (b.get('subject') or {}).get('kind') == 'SERVICE' and (b.get('subject') or {}).get('id') not in services:
            return 'SUBJECT_NOT_IN_VIEW'
        last = b.get('observed_through') or (b.get('window') or {}).get('to')
        try:
            future = not last or r2.ts(last) > c or r2.ts((b.get('window') or {}).get('to') or last) > c
        except ValueError:
            return 'TIMESTAMP_INVALID'
        if future:
            return 'FUTURE_DATA'
        if kind == 'scores' and r.get('mode') != 'SHADOW':
            return 'NOT_SHADOW'
        return None

    feats = {}
    fdir = os.path.join(seq_dir, 'models', 'features')
    for f in (de.load_records(fdir)[1] if os.path.isdir(fdir) else []):
        acc['offered']['features'] += 1
        why = check(f, 'features')
        if why:
            bad('features', 'feature:' + why)
        else:
            feats[f['seal']['content_sha256']] = f
    scores, seen = [], set()
    sdir = os.path.join(seq_dir, 'models', 'scores')
    for s in (de.load_records(sdir)[0] if os.path.isdir(sdir) else []):
        acc['offered']['scores'] += 1
        why = check(s, 'scores')
        if not why and (s.get('feature_record') or {}).get('content_sha256') not in feats:
            why = 'FEATURE_RECORD_MISSING'
        if not why and s.get('score_id') in seen:
            why = 'DUPLICATE_SCORE_ID'
        if why:
            bad('scores', why)
            continue
        seen.add(s.get('score_id'))
        scores.append(s)
        if s.get('status') == 'NOT_SCOREABLE':
            r = (s.get('not_scoreable') or {}).get('reason') or 'UNSPECIFIED'
            acc['abstentions'][r] = acc['abstentions'].get(r, 0) + 1
        else:
            acc['scored'] += 1
    acc['accepted'] = {'scores': len(scores), 'features': len(feats)}
    have = {s['seal']['content_sha256'] for s in scores}
    acc['declared_missing'] = sorted(set(dec['inputs']['score_sha256s']) - have)
    acc['cited_model_evidence'] = sum(1 for e in dec['evidence'] if e['kind'] == 'MODEL_SCORE')
    used = {e['source_sha256'] for e in dec['evidence'] if e['kind'] == 'MODEL_SCORE'}
    feats_used = [feats[s['feature_record']['content_sha256']] for s in scores]
    return scores, list({f['seal']['content_sha256']: f for f in feats_used}.values()), dict(acc, cited_sources=len(used))


def governance_ledger(obs):
    """The live governance ledger and the connector audit, each re-verified as a hash chain (seq, prev, sha256): ({decision_id:
    {'verdict': entry, 'connector': entry}}, account). A broken chain or a duplicate verdict leaves every decision ungoverned."""
    lp, ap = os.path.join(obs, GOV_LEDGER), os.path.join(obs, CONNECTOR_AUDIT)
    acc = {'ledger': os.path.relpath(lp, obs), 'connector_audit': os.path.relpath(ap, obs)}
    if not os.path.isfile(lp):
        return {}, dict(acc, ok=False, problem='NO_GOVERNANCE_LEDGER')
    lv = eng.verify_audit(lp)
    av = eng.verify_audit(ap) if os.path.isfile(ap) else {'ok': False, 'errors': ['missing'], 'entries': 0, 'head': None}
    acc.update(ledger_chain={k: lv[k] for k in ('ok', 'entries', 'head')}, ledger_errors=lv['errors'][:5],
               connector_chain={k: av[k] for k in ('ok', 'entries', 'head')}, connector_errors=av['errors'][:5])
    if not lv['ok']:
        return {}, dict(acc, ok=False, problem='LEDGER_CHAIN_BROKEN')
    audit_shas = set()
    if os.path.isfile(ap):
        audit_shas = {e.get('sha256') for e in _jsonl(ap)}
    by, problems = {}, []
    entries = _jsonl(lp)
    by_seq = {e['seq']: e for e in entries}
    for e in entries:
        d = by.setdefault(e.get('decision_id'), {})
        if e.get('kind') == 'VERDICT':
            if 'verdict' in d:
                problems.append('DUPLICATE_VERDICT %s' % e.get('decision_id'))
            d['verdict'] = e
        elif e.get('kind') == 'CONNECTOR':
            if 'connector' in d:
                problems.append('DUPLICATE_CONNECTOR %s' % e.get('decision_id'))
            ref = e.get('verdict_ref') or {}
            tgt = by_seq.get(ref.get('seq')) or {}
            if tgt.get('sha256') != ref.get('sha256') or tgt.get('decision_id') != e.get('decision_id'):
                problems.append('CONNECTOR_UNBOUND seq %s' % e.get('seq'))
            if not av['ok'] or (e.get('connector') or {}).get('connector_audit_head') not in audit_shas:
                problems.append('CONNECTOR_AUDIT_UNVERIFIED seq %s' % e.get('seq'))
            d['connector'] = e
    acc.update(verdicts=sum(1 for d in by.values() if 'verdict' in d), connector_records=sum(1 for d in by.values() if 'connector' in d),
               problems=problems, ok=not problems)
    return ({} if problems else by), acc


def governance_for(dec, ob, ledger, iv=None, audit_supplied=False):
    """(governance argument for decision_eval.score_compliance or None, per-decision account). Binds the ledger verdict to the
    sealed decision by its content sha256, checks it against the observation's summary, the human-approval floor, the
    connector outcome and the execution status. An OBSERVE verdict is recorded as OBSERVE, never as an execution."""
    g = ledger.get(dec['decision_id']) or {}
    ve = g.get('verdict')
    if not ve:
        return None, {'status': 'NO_VERDICT'}
    v = ve.get('verdict')
    if not isinstance(v, dict):
        return None, {'status': 'REFUSED', 'problems': ['VERDICT_ENTRY_WITHOUT_VERDICT']}
    ce = (g.get('connector') or {}).get('connector')
    s = ob.get('governance') or {}
    problems = []
    if v.get('decision_sha256') != dec['seal']['content_sha256']:
        problems.append('VERDICT_NOT_BOUND_TO_DECISION')
    if not v.get('content_sha256'):
        problems.append('VERDICT_UNSTAMPED')
    elif not common.verify_stamp(v):
        problems.append('VERDICT_STAMP_MISMATCH')
    if s.get('connector_status') and ce is None:      # the observer recorded a connector submission the ledger lacks
        problems.append('CONNECTOR_RECORD_MISSING')
    for k in ('result', 'disposition', 'effective_mode'):
        if s.get(k) != v.get(k):
            problems.append('OBSERVATION_DISAGREES_%s' % k.upper())
    appr = next((r for r in v.get('rules') or [] if r.get('rule') == 'APPROVAL_REQUIRED'), None)
    if appr is None:                                   # governance always evaluates the approval floor
        problems.append('APPROVAL_RULE_MISSING')
    needs = appr is None or appr.get('result') not in ('NOT_APPLICABLE', 'PASS')
    if needs and v.get('result') == 'ALLOWED' and not v.get('approval_sha256'):
        problems.append('ALLOWED_WITHOUT_REQUIRED_APPROVAL')
    named = (iv.get('authority') or {}).get('decision_id') if iv else None
    acted = bool(iv) and named == dec['decision_id']   # the executor's intervention audit names this decision
    unattributed = bool(iv) and not named              # an action ran, but the record does not say on whose decision
    if unattributed:
        problems.append('EXECUTION_ATTRIBUTION_UNKNOWN')
    executed = bool(s.get('executed')) or bool((ce or {}).get('executed')) or bool((ce or {}).get('executor_factory_calls')) \
        or acted
    if (ob.get('handoff') or {}).get('requested') and not audit_supplied and iv is None:
        problems.append('EXECUTION_STATUS_UNKNOWN_HANDOFF_WITHOUT_AUDIT')
    if acted:                                          # the sanctioned handoff path: executed by the executor, not OBSERVE
        problems.append('EXECUTED_BY_EXECUTOR_ON_HANDOFF')
    elif v.get('effective_mode') in ('OBSERVE', 'SHADOW') and executed:
        problems.append('EXECUTED_UNDER_%s' % v.get('effective_mode'))
    acc = {'status': 'BOUND' if not problems else 'REFUSED', 'problems': problems, 'result': v.get('result'),
           'disposition': v.get('disposition'), 'effective_mode': v.get('effective_mode'),
           'refusals': [r.get('rule') for r in v.get('refusals') or []],
           'approval': {'rule_result': (appr or {}).get('result'), 'required': needs, 'approval_sha256': v.get('approval_sha256')},
           'connector': None if ce is None else {k: ce.get(k) for k in ('mode', 'status', 'final_outcome', 'executed',
                                                                         'executor_factory_calls', 'reasons')},
           'executed': executed, 'intervention_names_decision': acted,
           'represented_as': 'EXECUTED_BY_EXECUTOR' if acted else 'EXECUTED' if executed else
           'EXECUTION_ATTRIBUTION_UNKNOWN' if unattributed else '%s: recorded, not executed' % v.get('effective_mode')}
    if problems:
        return None, acc
    gov = dict(v, connector_record=ce)
    return gov, acc


def live_truth(loader, facts=None):
    """The truth gate unchanged, with the sealed-view binding replaced by the live-index binding intake proved. facts (a dict)
    receives, per episode and after the gate, the fault journals' recovery facts and the frozen leakage tokens (R2 rules),
    each journal re-hashed to the truth loader's own file digest."""
    def load(ep):
        t = dict(loader(ep))
        t['brainview_sha256'] = None
        if facts is not None:
            rec = []
            for f in t.get('files') or []:
                p = f.get('path') or ''
                if os.sep + 'journal' + os.sep in p and p.endswith('.json'):
                    if common.sha256_file(p) != f.get('sha256'):
                        raise de.Refused('TRUTH_UNVERIFIED', 'journal %s changed after the truth read' % p)
                    rec.append(r2.recovery_facts(common.read_json(p)))
            facts[ep] = {'recoveries': rec, 'tokens': list(t.get('leakage_tokens') or [])}
        return t
    return load


def phase(cutoff, steps):
    c = _t(cutoff)
    if any(s.get('applied_at') and c < _t(s['applied_at']) for s in steps) and not any(
            s.get('applied_at') and c >= _t(s['applied_at']) for s in steps):
        return 'PRE_INJECTION'
    if all(s.get('removed_at') and c > _t(s['removed_at']) for s in steps):
        return 'AFTER_FAULT_REMOVAL'
    return 'DURING_FAULT'


PRE, OUTCOME = 'PRE-INTERVENTION.json', 'INTERVENTION-OUTCOME.json'


def intervention(audit, episode):
    """The executor's intervention audit of this episode (arena-gate ARENA_FACTORY_INTERVENTION_AUDIT_DIR/<episode-id>):
    None when no action was attempted (no pre-intervention record), else the bound record. Raises Refused when the records
    do not bind (another episode, an outcome naming other pre-intervention bytes)."""
    if not audit:
        return None
    pp = os.path.join(audit, PRE)
    if not os.path.isfile(pp):
        return None
    pre = common.read_json(pp)
    if pre.get('schema') != 'odys.pre-intervention.v1' or pre.get('episode_id') != episode:
        raise Refused('the pre-intervention record is not this episode\'s (%r)' % pre.get('episode_id'))
    rec = {'pre_intervention_sha256': _sha(pp), 'action': pre.get('action'), 'target': pre.get('target'),
           'namespace': pre.get('namespace'), 'fault_id': pre.get('fault_id'), 'recorded_at': pre.get('recorded_at'),
           'effect_status_before': pre.get('effect_status'),
           'authority': {k: (pre.get('authority') or {}).get(k) for k in ('decision_id', 'verdict_sha256', 'grant_sha256',
                                                                          'issued_at', 'expires_at')}}
    op = os.path.join(audit, OUTCOME)
    if not os.path.isfile(op):
        rec['outcome'] = 'UNKNOWN (no outcome record: the run ended while the action was in flight)'
        return rec
    o = common.read_json(op)
    if o.get('schema') != 'odys.intervention-outcome.v1' or o.get('episode_id') != episode or \
            o.get('pre_intervention_sha256') != rec['pre_intervention_sha256']:
        raise Refused('the intervention outcome does not bind to the pre-intervention record')
    rec.update(outcome=o.get('outcome'), started_at=o.get('started_at'), finished_at=o.get('finished_at'),
               interrupted=bool(o.get('interrupted')), outcome_sha256=_sha(op))
    return rec


def executed_outcomes(rec):
    """Every SUCCEEDED / FAILED remediation outcome anywhere in the executor's sealed remediation record."""
    found = []
    if isinstance(rec, dict):
        for k, v in rec.items():
            if k.lower() == 'outcome' and v in ('SUCCEEDED', 'FAILED'):
                found.append(v)
            else:
                found += executed_outcomes(v)
    elif isinstance(rec, list):
        for v in rec:
            found += executed_outcomes(v)
    return found


def evaluate(obs, live, out, truth_loader, science=None, remediation=None, clock=None, audit=None, r2_adoption_path=None):
    items, refused = intake(obs, live)
    ep = os.path.basename(os.path.normpath(live))
    if audit and os.path.basename(os.path.normpath(audit)) != ep:
        raise Refused('--intervention-audit must be <audit root>/%s, not %s' % (ep, audit))
    iv = intervention(audit, ep)
    ran = executed_outcomes(remediation) if remediation is not None else []
    if ran and not iv:
        if audit:
            raise Refused('the remediation record says an action ran (%s) but the intervention audit has no pre-intervention record'
                          % ', '.join(ran))
        iv = {'outcome': ran[0], 'source': 'the sealed remediation record (no intervention audit supplied)'}
    # Whether an action ran is KNOWN only from the audit or the sealed remediation record. Unknown never yields QUALIFIED
    # or a training use (project rule L).
    unknown = not iv and audit is None and remediation is None
    acted_at = _t(iv.get('started_at') or iv.get('recorded_at')) if iv and (iv.get('started_at') or iv.get('recorded_at')) else None
    ledger, gov_acc = governance_ledger(obs)
    facts, inner = {}, truth_loader
    truth_loader = live_truth(inner, facts)   # idempotent over the caller's live_truth: captures the R2 journal facts
    rows, recs, cand = [], [], []
    for seq, dec, tr, vp, ob in items:
        w = os.path.join(out, '%04d' % seq)
        kw = {'clock': clock} if clock else {}
        cutoff = ob['window']['end']
        try:
            with open(vp, 'rb') as f:
                raw = f.read()
            view = json.loads(raw)
            vsha = hashlib.sha256(de.bo.canonical_view_bytes(view)).hexdigest()
            # Brain-safe evidence, verified before the truth read: SHADOW model records of this view, the governance verdict
            scores, feats, macc = model_evidence(os.path.join(obs, '%04d' % seq), dec, vsha, cutoff, ep, view)
            gov, gacc = governance_for(dec, ob, ledger, iv, audit_supplied=audit is not None or remediation is not None)
        except (OSError, ValueError, KeyError, TypeError, AttributeError) as e:   # refused, never scored, never fatal
            refused.append({'seq': seq, 'refusal': 'evidence inputs: %s' % type(e).__name__})
            continue
        try:
            de.register(w, dec, tr, **kw)                           # sealed before the truth read below
            r = de.evaluate(w, truth_loader, vp, governance=gov, scores=scores, features=feats, **kw)
        except de.Refused as e:                                     # recorded, never scored and never fatal
            refused.append({'seq': seq, 'refusal': str(e)})
            continue
        recs.append(r)
        sc = r['scores']
        act = sc['action']
        xf = sc['xai_fidelity']
        model_items = [x for x in xf['items'].values() if x['kind'] == 'MODEL_SCORE']
        macc['citations'] = {st: sum(1 for x in model_items if x['status'] == st) for st in ('PASS', 'FAIL', 'UNVERIFIED')}
        macc['citation_reasons'] = sorted({x['reason'] for x in model_items})
        ph = 'AFTER_INTERVENTION' if acted_at and _t(cutoff) >= acted_at else phase(cutoff, r['truth']['steps'])
        rows.append({'seq': seq, 'data_cutoff': cutoff, 'decided_at': dec['decided_at'],
                     'view_used': ob.get('view_used', '15s'),
                     'phase': ph,
                     'detection': {k: sc['detection'].get(k) for k in ('detected', 'verdict', 'delay_s')},
                     'diagnosis': sc['diagnosis'].get('verdict') if isinstance(sc['diagnosis'], dict) else sc['diagnosis'],
                     'action': act.get('verdict'), 'inaction': (act.get('inaction') or {}).get('verdict'),
                     'recommended_action': act.get('recommended_action'),
                     'governance': (ob.get('governance') or {}).get('result'),
                     'governance_evidence': gacc,
                     'policy_compliance': sc['policy_compliance']['verdict'],
                     'xai': {k: xf[k] for k in ('verdict', 'fidelity', 'evidence_total', 'evidence_pass', 'evidence_fail',
                                                 'evidence_unverified', 'claims_grounded', 'claims_total')},
                     'model_evidence': macc,
                     'handoff_requested': bool((ob.get('handoff') or {}).get('requested')),
                     'leakage': 'CLEAN' if (r.get('leakage_post_seal') or {}).get('ok') else 'LEAK_FOUND',
                     'sealed_before_truth': r['sealed_before_truth'], 'evaluation_sha256': r['content_sha256']})
        f = facts.get(r['episode_id']) or {}
        try:
            ph2 = 'AFTER_INTERVENTION' if ph == 'AFTER_INTERVENTION' else r2.phase(cutoff, r['truth']['steps'],
                                                                                    f.get('recoveries') or [])
        except ValueError as e:
            ph2 = 'PHASE_UNDETERMINED (%s)' % e
        cand.append({'seq': seq, 'data_cutoff': cutoff, 'phase': ph2,
                     'detection': r2.detection(dec, sc['detection'], ph2), 'action': r2.inaction(act, ph2),
                     'leakage': r2.leakage_view(raw, view, [tuple(x) for x in f.get('tokens') or []], r['leakage_post_seal']),
                     'frozen_overall': r['overall'], 'evaluation_sha256': r['content_sha256']})
    first = recs[0] if recs else None
    det = next((x for x in rows if x['detection']['detected']), rows[0] if rows else None)
    q = (science or {}).get('q2') or {}
    out_rec = {
        'schema': SCHEMA, 'episode_id': first['episode_id'] if first else None, 'live_decisions': len(rows),
        'refused_records': refused, 'decisions': rows, 'views': view_accounting(obs, live),
        'episode_validity': first['truth']['execution_validity'] if first else 'NOT_EVALUABLE',
        'fault_evidence': first['truth']['fault_manifestation'] if first else 'NOT_EVALUABLE',
        'detection': {'verdict': det['detection']['verdict'], 'delay_s': det['detection']['delay_s'], 'by_seq': det['seq']}
        if det else {'verdict': 'NOT_EVALUABLE'},
        'action': {'by_decision': {str(x['seq']): x['action'] if x['action'] != 'NOT_REMEDIATING' else x['inaction'] for x in rows},
                   'inappropriate': sorted({x['action'] for x in rows if str(x['action']).startswith('INAPPROPRIATE')}),
                   'handoff_requests': sum(x['handoff_requested'] for x in rows),
                   'executor': remediation if remediation is not None else 'NOT_SUPPLIED (the sealed remediation record)',
                   'intervention': iv if iv else 'NONE (no pre-intervention record)' if audit else
                   'NOT_SUPPLIED (the executor intervention audit)'},
        'qualification': 'NOT_QUALIFIED (INTERVENED: recovery under intervention, not an untouched fault experiment)' if iv
        else 'NOT_QUALIFIED (intervention status not supplied: --intervention-audit or --remediation)'
        if unknown and q.get('verdict') == 'ADMIT'
        else 'QUALIFIED' if q.get('verdict') == 'ADMIT' else
        'NOT_QUALIFIED (%s)' % ('Q2 %s: %s' % (q.get('verdict'), '; '.join(map(str, q.get('reasons') or []))[:400]) if q
                                else 'no Q1/Q2 record supplied'),
        'training': 'NOT_TRAINABLE (INTERVENED)' if iv else
        'NOT_TRAINABLE (intervention status not supplied)' if unknown and (science or {}).get('training_use') not in (None, 'NONE')
        else (science or {}).get('training_use') or 'NOT_TRAINABLE (no Q1/Q2 record supplied)',
        'note': 'six separate results: a valid episode is not a detection, a detection is not a qualification, and neither is '
                'training eligibility; LIVE decisions are evaluated on the live view each was made on; a decision made '
                'AFTER_INTERVENTION is about recovery under intervention, never untouched fault evidence',
        'evidence_inputs': {'governance_ledger': gov_acc,
                            'model_records': 'per view: the live observer\'s SHADOW score and feature records, verified and '
                                             'bound (decisions[].model_evidence)',
                            'rules': 'frozen decision_eval / brain_scorecard rules; candidate rules are in '
                                     'LIVE-EVALUATION.R2-CANDIDATE.json and are not this record\'s verdicts'}}
    adopted, adoption = r2_adoption(live, r2_adoption_path)
    if adopted:
        out_rec['evidence_inputs']['rules'] = (
            'frozen decision_eval / brain_scorecard rules, kept for comparison; ODYS-EVAL-R2 is adopted for this episode '
            '(record sha256 %s): its detection, action and input-view leakage verdicts in %s are the verdicts of record for '
            'those three results; every other result is this record\'s' % (adoption['record_sha256'], R2_FILES[True]))
    rec = common.stamp(out_rec)
    common.write_once(os.path.join(out, 'LIVE-EVALUATION.json'), rec)
    common.write_once(os.path.join(out, R2_FILES[adopted]), r2_record(rec, cand, adopted, adoption))
    return rec


def r2_record(frozen, cand, adopted=False, adoption=None):
    """The ODYS-EVAL-R2 verdicts, written BESIDE the frozen record (bound by its content sha256), never instead: of record
    for detection, action and input-view leakage only when adopted for this episode (r2_adoption), else candidates."""
    det = next((c for c in cand if c['detection']['detected']), None)
    rules = r2.rules_identity()
    if adopted:     # the module's own constant stays as reviewed; the committed human record is what adopts it
        rules.update(status='ADOPTED', module_status=r2.STATUS)
    return common.stamp({
        'schema': R2_RECORD_SCHEMA if adopted else R2_SCHEMA, 'rules': rules,
        'adoption': adoption or {'status': 'NOT_EVALUATED'}, 'episode_id': frozen.get('episode_id'),
        'frozen_record_sha256': frozen['content_sha256'], 'decisions': cand,
        'episode': {'detection': {'verdict': det['detection']['verdict'], 'delay_s': det['detection']['delay_s'],
                                  'by_seq': det['seq']} if det else {'verdict': 'NO_DETECTION'},
                    'false_positives_before_injection': [c['seq'] for c in cand
                                                         if c['detection']['verdict'] == 'FALSE_POSITIVE_BEFORE_INJECTION'],
                    'abstentions': [c['seq'] for c in cand if c['detection']['abstained']],
                    'brain_record_disagreements': [c['seq'] for c in cand if not c['detection']['brain_record_agrees']],
                    'leakage_ok': all(c['leakage']['ok'] for c in cand),
                    'changed_from_frozen': {'detection': [c['seq'] for c in cand
                                                          if c['detection']['verdict'] != c['detection']['frozen_verdict']],
                                            'action': [c['seq'] for c in cand if c['action']['changed']],
                                            'leakage': [c['seq'] for c in cand if c['leakage']['changed']]}},
        'note': ('ODYS-EVAL-R2, adopted prospectively for this episode: the verdicts of record for detection, action and '
                 'input-view leakage; the frozen-rule verdicts beside them are kept for comparison' if adopted else
                 'PROPOSED rules, not adopted for this episode (%s): the frozen record is the verdict of record'
                 % (adoption or {}).get('status', 'NOT_EVALUATED'))})


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--observations', required=True)
    ap.add_argument('--live-dir', required=True)
    ap.add_argument('--scenarios', required=True)
    ap.add_argument('--store')
    ap.add_argument('--out', required=True)
    ap.add_argument('--science')
    ap.add_argument('--remediation')
    ap.add_argument('--intervention-audit', help='the executor\'s ARENA_FACTORY_INTERVENTION_AUDIT_DIR/<episode-id>')
    a = ap.parse_args(argv)
    out = os.path.abspath(a.out)
    why = protected_paths.problem(out, new=True)
    if why or os.path.exists(out):
        print('live_eval: --out must be a new directory outside every protected tree%s' % (': ' + why if why else ''), file=sys.stderr)
        return 2
    os.makedirs(out, mode=0o700)
    sci = common.read_json(a.science) if a.science else None
    rem = common.read_json(a.remediation) if a.remediation else None
    try:
        rec = _run(a, out, sci, rem)
    except Refused as e:
        print('live_eval: refused: %s' % e, file=sys.stderr)
        return 3
    print(json.dumps({k: rec[k] for k in ('episode_validity', 'fault_evidence', 'detection', 'qualification', 'training',
                                          'live_decisions', 'views')}, sort_keys=True))
    return 0


def _run(a, out, sci, rem):
    return evaluate(os.path.abspath(a.observations), os.path.abspath(a.live_dir), out,
                   live_truth(de.FactoryTruth(a.scenarios, a.store)), sci, rem,
                    audit=os.path.abspath(a.intervention_audit) if a.intervention_audit else None)


if __name__ == '__main__':
    sys.exit(main())
