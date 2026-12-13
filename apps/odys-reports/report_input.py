"""The Brain-safe input of an incident report (stdlib).

Exactly these files of a post-seal output directory are read, per episode <ep> and decision dNNN (BRAIN_SAFE):

  run/<ep>/brain/sequence.json                  odys.decision.sequence.v1  written by the Brain (brain.py investigate), sealed
  run/<ep>/brain/dNNN/decision.json             odys.decision.v2           written by the Brain, sealed; it holds the
                                                                           explanation bundle (explanation.bundle) and the
                                                                           policy verdict the Brain recorded (policy)
  run/<ep>/governance-seq/dNNN/VERDICT.json     odys.governance.verdict.v1 written by governance.govern_sequences, stamped
  run/<ep>/governance-seq/dNNN/CONNECTOR.json   the connector's answer to that verdict (governance), when there is one
  live/<ep>/LIVE-LOOP.json                      odys.live-loop.v1          written by the live loop of `odys run` during the
                                                                           episode: what ODYS decided, executed and was
                                                                           answered live (load_live; one per episode)

None of them is evaluator output: the evaluator (factory/decision_eval.py) writes run/<ep>/SCORECARD.json,
run/CAMPAIGN-SCORECARD.json and run/evaluator/; the pipeline writes run/<ep>/APPENDED.json (which names the scorecard);
the evaluator's truth is evidence/evaluator/. read_brain_safe() opens nothing whose post-seal-relative path does not
match BRAIN_SAFE, so those files cannot be read here. The measured outcome is what ODYS itself observed after the
decision: the connector's answer and the Brain's own later decisions of the same sealed sequence (their cutoffs and
outcomes, and the sequence's final reason). Never the evaluator's recovery verdict.

Every decision is verified with the contracts' own rules (odys_contracts.problems: schema, cross-field rules, seal) and
against its sequence (sequence_problems); a verdict is used only when its stamp verifies and it names this decision's seal,
and a connector record only when it is the connector's answer to that verdict's own request, with the known shape
(_connector_problems). Every file is opened one path component at a time (openat, O_NOFOLLOW, O_DIRECTORY): a symlink or
a non-regular file anywhere below the post-seal root is refused, so a linked directory cannot lead into evaluator output.

build_bundle() projects one decision into the report input (odys.incident-report.input.v1): the facts the template and
the LLM may state, with no path, hash, JSON pointer, source identity, host or user name. Floats are rounded once, here,
to 3 decimals (ROUND_HALF_EVEN), so the text can copy them exactly. Three citable pseudo-evidence ids are added:
decision:record (the sealed decision itself: its trigger, outcome, confidence, cutoff and decision time), governance:verdict
and recovery:outcome.
"""
import datetime
import decimal
import hashlib
import json
import os
import re
import stat
import sys
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, os.path.join(REPO, 'contracts'))
sys.path.insert(0, REPO)
import odys_contracts as oc  # noqa: E402
from factory.governance import sequence_problems_by_decision  # noqa: E402  (governance's own rule: a problem naming no decision applies to all)
from factory.connector import schemas as connector_schemas  # noqa: E402
from factory.connector.approvals import decision_hash as connector_decision_hash  # noqa: E402  (the connector's identity of a request)

SCHEMA = 'odys.incident-report.input.v1'
EP = r'[A-Za-z0-9][A-Za-z0-9._-]{0,127}'
BRAIN_SAFE = re.compile(r'^(run/%s/(brain/sequence\.json|brain/d[0-9]{3}/decision\.json|governance-seq/d[0-9]{3}/(VERDICT|CONNECTOR)\.json)'
                        r'|live/%s/LIVE-LOOP\.json)$' % (EP, EP))
LIVE_SCHEMA = 'odys.live-loop.v1'
LIVE_ID = 'live:loop'                    # the citable pseudo-evidence id of what the live loop did during the episode
VERDICT_SCHEMA = 'odys.governance.verdict.v1'
VERDICT_UNSTAMPED = ('content_sha256', 'ledger', 'idempotent_replay')   # added after common.stamp
MAX_BYTES = 32 << 20
DECISION_ID, GOVERNANCE_ID, RECOVERY_ID = 'decision:record', 'governance:verdict', 'recovery:outcome'
LIVE_MODE = 'AUTO_RECOVER'
CODE = re.compile(r'^[A-Z][A-Z0-9_]{0,63}$')
_CLOEXEC = getattr(os, 'O_CLOEXEC', 0)
_DIR = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | _CLOEXEC


class NotBrainSafe(Exception):
    pass


class NoDecisions(Exception):
    pass


def brain_safe(rel):
    return isinstance(rel, str) and bool(BRAIN_SAFE.match(rel)) and '..' not in rel.split('/')


def _open_beneath(root, parts, rel):
    """A read-only fd of root/<parts>, opened one component at a time relative to its parent (openat) with O_NOFOLLOW, every
    directory with O_DIRECTORY: a symlink or a non-directory anywhere under root refuses (NotBrainSafe), so the path read
    is the path checked, never a link into evaluator output. None when a component does not exist."""
    try:
        fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY | _CLOEXEC)
    except FileNotFoundError:
        return None
    try:
        for name in parts[:-1]:
            try:
                nfd = os.open(name, _DIR, dir_fd=fd)
            except FileNotFoundError:
                return None
            except OSError as e:   # ELOOP / ENOTDIR: a symlink or not a directory
                raise NotBrainSafe('%s: %s is not a real directory (%s)' % (rel, name, e.strerror))
            os.close(fd)
            fd = nfd
        try:
            ffd = os.open(parts[-1], os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | _CLOEXEC, dir_fd=fd)
        except FileNotFoundError:
            return None
        except OSError as e:
            raise NotBrainSafe('%s is not a regular file (%s)' % (rel, e.strerror))
    finally:
        os.close(fd)
    if not stat.S_ISREG(os.fstat(ffd).st_mode):
        os.close(ffd)
        raise NotBrainSafe('%s is not a regular file' % rel)
    return ffd


def read_brain_safe(root, rel):
    """(object, sha256 of the bytes) of one Brain-safe file, or (None, None) when it does not exist. The only reader here."""
    if not brain_safe(rel):
        raise NotBrainSafe('%s is not a Brain-safe input of an incident report' % rel)
    fd = _open_beneath(root, rel.split('/'), rel)
    if fd is None:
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


def _connector_problems(c, v):
    """Why a CONNECTOR record is not the connector's answer to the verified verdict v's own request, or None. Governance
    submits only an ALLOWED verdict's connector_request (Governor.submit); the answer names that request by the connector's
    decision hash (approvals.decision_hash) and, for a LIVE submission, by its decision id, idempotency key and request hash.
    A LIVE answer the connector refused before it computed the decision hash (decision_hash None, an early REJECTED) is tied
    to the request by those three alone."""
    req = v.get('connector_request')
    if v.get('result') != 'ALLOWED' or not isinstance(req, dict):
        return 'the verified verdict made no connector request'
    if not isinstance(c, dict):
        return 'the connector record is not an object'
    if c.get('mode') not in connector_schemas.MODES or c.get('status') not in connector_schemas.STATUSES:
        return 'the connector record has no known mode and status'
    if c.get('final_outcome') is not None and c.get('final_outcome') not in connector_schemas.OUTCOMES:
        return 'the connector record has an unknown final outcome'
    if not isinstance(c.get('executed'), bool) or c.get('would_execute') not in (None, True, False):
        return 'the connector record has no boolean executed'
    rs = c.get('reasons')
    if not isinstance(rs, list) or len(rs) > 32 or not all(isinstance(r, str) and CODE.match(r) for r in rs):
        return 'the connector record reasons are not a list of codes'
    live = v.get('effective_mode') == LIVE_MODE or req.get('requested_mode') == LIVE_MODE
    if c['mode'] != (LIVE_MODE if live else req.get('requested_mode')):
        return 'the connector record answers another mode than the verdict requested'
    try:
        dh = connector_decision_hash(req)
    except (KeyError, TypeError, AttributeError):
        return 'the verdict connector request has no identity'
    names = live and c.get('connector_decision_id') == req.get('decision_id') and \
        c.get('idempotency_key') == req.get('idempotency_key') and c.get('request_sha256') == oc.sha256_obj(req)
    if c.get('decision_hash') is None and names:
        return None                       # an early refusal of this very LIVE request: named by its ids, before any hash
    if c.get('decision_hash') != dh:
        return 'the connector record answers another request'
    if live and not names:
        return 'the connector record does not name the verdict request'
    return None


def _target_text(t):
    if not isinstance(t, dict):
        return None
    w = t.get('workload') if isinstance(t.get('workload'), dict) else None
    if w:
        return '%s/%s' % (w.get('kind') or 'deployment', w.get('name'))
    return 'dependency/%s' % t['dependency'] if t.get('dependency') else None


def load_live(root, ep):
    """(projection, input entry, note) of the live loop's record of one episode (live/<ep>/LIVE-LOOP.json, odys.live-loop.v1:
    written by the live loop during the episode, never by the evaluator): what ODYS itself decided, executed and was
    answered live. The projection holds no path, hash or host: the mode, how the loop ended, the counts of its decisions,
    and per execution and approval its action, target, outcome or answer and their times. (None, None, None) when the
    episode has no live record; (None, entry, why) when the record is not this episode's."""
    rel = 'live/%s/LIVE-LOOP.json' % ep
    if not os.path.lexists(os.path.join(root, 'live')):     # no live loop ran: nothing is opened
        return None, None, None
    rec, sha = read_brain_safe(root, rel)
    if rec is None:
        return None, None, None
    entry = {'file': rel, 'schema': rec.get('schema') if isinstance(rec, dict) else None, 'sha256': sha}
    if not isinstance(rec, dict) or rec.get('schema') != LIVE_SCHEMA or rec.get('episode_id') != ep:
        return None, entry, 'the live record is not the %s record of this episode: not used' % LIVE_SCHEMA
    decs = [d for d in rec.get('decisions') or [] if isinstance(d, dict)]
    live = {'mode': rec.get('mode'), 'ended_reason': rec.get('ended_reason'), 'started_at': rec.get('started_at'),
            'ended_at': rec.get('ended_at'), 'decisions': len(decs), 'decisions_executed': sum(1 for d in decs if d.get('executed')),
            'high_decisions': sum(1 for d in decs if d.get('tier') == 'HIGH'),
            'executions': [{'action': x.get('action'), 'target': _target_text(x.get('target')), 'outcome': x.get('outcome'),
                            'started_at': x.get('started_at'), 'finished_at': x.get('finished_at')}
                           for x in rec.get('executions') or [] if isinstance(x, dict)],
            'approvals': [{'answer': a.get('answer'), 'requested_at': a.get('requested_at'), 'answered_at': a.get('answered_at')}
                          for a in rec.get('approvals') or [] if isinstance(a, dict)]}
    return live, entry, None


def load_episode(root, ep):
    """[{index, decision, sequence, verdict, connector, inputs, problems, notes, live}] of one episode, in sequence order.
    problems: why the decision is not reported; notes: what is missing but does not stop the report; live: the projection
    of the live loop's record of the episode (load_live), the same for every decision, or None."""
    items = _load_episode(root, ep)
    live, entry, note = load_live(root, ep)
    for it in items:
        it['live'] = live
        if entry is not None:
            it['inputs'].append(entry)
        if note:
            it['notes'].append(note)
    return items


def _load_episode(root, ep):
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
                it['connector_untied'] = True         # a record with no verified verdict to tie it to
                continue
            else:
                why = _connector_problems(obj, it['verdict'])
                if why:
                    it['notes'].append('%s: the connector record is not used' % why)
                    it['connector_untied'] = True     # there is a record: the report must not say nothing was submitted
                    continue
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
        if isinstance(b.get('authority'), dict):   # the levels and versions stay; the pinned file's hash is a pointer
            b['authority'].pop('file_sha256', None)
    ew = (b or {}).get('evidence_window') or {}
    s = d.get('sequence') or {}
    evidence = [{'id': e['evidence_id'], 'kind': e['kind'], 'summary': e['summary']} for e in d.get('evidence') or []]
    conf, inc = d.get('confidence') or {}, d.get('incident') or {}
    evidence.append({'id': DECISION_ID, 'kind': 'DECISION_RECORD',
                     'summary': 'decision %s of episode %s, trigger %s, outcome %s, confidence %s (%s), data cutoff %s, decided at %s' % (
                         s.get('index', item['index']), inc.get('episode_ref'), s.get('trigger'), (d.get('outcome') or {}).get('kind'),
                         rounded(conf.get('value')), conf.get('evidence_grade'), d.get('data_cutoff'), d.get('decided_at'))})
    gov = None
    if v:
        act = v.get('action') or {}
        gov = {'result': v.get('result'), 'disposition': v.get('disposition'), 'effective_mode': v.get('effective_mode'),
               'action': _pick(act, 'action_id', 'kind', 'target') if act else None,
               'refusals': [{'rule': r.get('rule'), 'detail': r.get('detail')} for r in v.get('refusals') or []],
               'approval_requested': bool(v.get('approval_request')), 'execution': v.get('execution')}
        evidence.append({'id': GOVERNANCE_ID, 'kind': 'GOVERNANCE_VERDICT',
                         'summary': 'governance verdict %s, disposition %s' % (v.get('result'), v.get('disposition') or 'none')})
    later = [_pick(x, 'index', 'data_cutoff', 'outcome', 'trigger') for x in seq.get('decisions') or []
             if isinstance(x, dict) and x.get('index', -1) > item['index']]
    untied = not isinstance(c, dict) and bool(item.get('connector_untied'))
    recovery = {'connector': _pick(c, 'mode', 'status', 'final_outcome', 'executed', 'reasons') if isinstance(c, dict) else None,
                'connector_record_untied': untied,
                'sequence': {'final_reason': seq.get('final_reason'), 'later_decisions': later}}
    evidence.append({'id': RECOVERY_ID, 'kind': 'RECOVERY_OUTCOME',
                     'summary': 'connector %s, sequence final reason %s, as ODYS observed after this decision' % (
                         (recovery['connector'] or {}).get('status') or
                         ('record could not be tied to this request' if untied else 'not submitted'), seq.get('final_reason'))})
    live = item.get('live')
    if live:
        evidence.append({'id': LIVE_ID, 'kind': 'LIVE_LOOP',
                         'summary': 'during the episode the live loop (mode %s) governed %d decisions and executed %d actions; '
                                    '%d approval requests were answered %s; it ended with %s' % (
                                        live['mode'], live['decisions'], len(live['executions']), len(live['approvals']),
                                        ', '.join(str(a['answer']) for a in live['approvals']) or 'none', live['ended_reason'])})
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
    if live:
        bundle['live'] = live
    return rounded(bundle)


def explanation_bundle_sha256(item):
    b = ((item['decision'] or {}).get('explanation') or {}).get('bundle')
    return oc.sha256_obj(b) if isinstance(b, dict) else None


def now_iso(clock=time.time):
    """The UTC time of clock() (seconds since the epoch) as YYYY-MM-DDTHH:MM:SSZ."""
    return datetime.datetime.fromtimestamp(clock(), datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
