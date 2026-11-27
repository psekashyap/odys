"""Governance over decision sequences (governance.govern_sequences): idempotency-key dedup, expires_at TTL, approval expiry,
global and per-service budgets, cooldown, blast radius, action-spam prevention, F06 rollback refused at every reassessment.

  nice -n 19 python3 -I -B ops/factory/v2/tests/test_v2_governance_sequence.py
Offline and SYNTHETIC: sequences are built from the contracts example decision/trace and sealed with contracts.seal. The connector
runs in-process with its executor disabled; NoExecutor.calls must not move.
"""
import copy
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import common, governance as gv  # noqa: E402
from v2.connector import policy as pol, schemas  # noqa: E402

oc = gv.oc
REPO = gv.REPO
with open(os.path.join(REPO, 'contracts', 'examples', 'decision.json')) as _f:
    EXAMPLE = json.load(_f)
with open(os.path.join(REPO, 'contracts', 'examples', 'investigation-trace.json')) as _f:
    TRACE = json.load(_f)
T0 = oc.ts_epoch(EXAMPLE['incident']['opened_at'])   # 2026-11-14T10:11:15Z
GIT = 'a' * 40


def iso(t):
    return schemas.iso(int(t))


def _trace_for(dec_id, idx, cutoff_t, view_sha):
    t = copy.deepcopy(TRACE)
    t.update(decision_id=dec_id, trace_id='tr-seq-%03d' % idx, started_at=iso(cutoff_t + 1), ended_at=iso(cutoff_t + 3))
    for r in t['rounds']:
        r['started_at'] = iso(cutoff_t + 1)
        for q in r['queries']:
            q['result_sha256'] = view_sha
    return oc.seal(t)


def build_sequence(specs, episode='example-episode', incident='inc-example-0001', view_sha=None, final_reason='END_OF_OBSERVATION',
                   data_state='SYNTHETIC', ttl_s=300, base=None, t0=T0):
    """A contract-valid SYNTHETIC revision-2 sequence. specs: one dict per decision with
      dt        seconds after T0 (the detection cutoff is dt of spec 0, normally 0)
      action    (kind, target) for RECOMMEND, or None
      outcome   default RECOMMEND when action else NO_ACTION_NEEDED
      leading   'h-deploy' (BAD_DEPLOY svc-001) or 'h-db' (DB_LOCK_CONTENTION datastore d0) or None
      evidence  optional evidence list replacing the example's (ids ev-1..ev-4 must stay resolvable for hypotheses/claims)
      scores    optional inputs.score_sha256s;  rejected optional inputs.rejected_scores
      hyps      optional {hypothesis_id: {field: value}} overrides
      decided   seconds after the cutoff the decision is made (default 4)
    Returns (sequence, [decisions], [traces])."""
    base = copy.deepcopy(base or EXAMPLE)
    view_sha = view_sha or base['inputs']['brainview_sha256']
    decs, trs = [], []
    prev = None
    for i, sp in enumerate(specs):
        cut = t0 + sp.get('dt', 0)
        d = copy.deepcopy(base)
        did = 'dec-seq-%03d' % i
        d.update(decision_id=did, data_state=data_state, decided_at=iso(cut + sp.get('decided', 4)), data_cutoff=iso(cut))
        d['incident'].update(episode_ref=episode, incident_id=incident, opened_at=iso(t0))
        d['inputs']['brainview_sha256'] = view_sha
        d['inputs']['score_sha256s'] = list(sp.get('scores', []))
        if sp.get('rejected'):
            d['inputs']['rejected_scores'] = sp['rejected']
        if 'evidence' in sp:
            d['evidence'] = sp['evidence']
        for e in d['evidence']:
            if e['kind'] != 'MODEL_SCORE':
                e['source_sha256'] = view_sha
        lead = sp.get('leading', 'h-deploy')
        for h in d['hypotheses']:
            h['status'] = 'LEADING' if h['hypothesis_id'] == lead else 'SUPPORTED' if lead and h['hypothesis_id'] == 'h-deploy' else \
                'REFUTED' if h['hypothesis_id'] == 'h-db' else 'UNRESOLVED'
            h.update((sp.get('hyps') or {}).get(h['hypothesis_id'], {}))
        act = sp.get('action')
        kind = sp.get('outcome', 'RECOMMEND' if act else 'NO_ACTION_NEEDED')
        if act:
            k, tgt = act
            d['candidate_actions'] = [{'action_id': 'a-%s' % k, 'kind': k, 'target': tgt,
                                       'params': {'severity': 'ticket', 'summary': 'look'} if k == 'escalate' else
                                       {'replicas': 2} if k == 'scale' else {},
                                       'addresses_hypothesis_ids': ['h-deploy'], 'blast_radius': {'services': 1, 'pods': 1},
                                       'reversible': True, 'status': 'SELECTED', 'rejection_reason': None,
                                       'idempotency_key': oc.action_key(incident, k, tgt)}]
            d['outcome'] = {'kind': 'RECOMMEND', 'selected_action_id': 'a-%s' % k, 'refusal_reason': None}
        else:
            d['candidate_actions'] = []
            d['outcome'] = {'kind': kind, 'selected_action_id': None,
                            'refusal_reason': None if kind == 'NO_ACTION_NEEDED' else 'evidence does not separate the hypotheses'}
            if kind == 'INSUFFICIENT_EVIDENCE':
                d['confidence'] = {'value': 0.2, 'evidence_grade': 'INSUFFICIENT'}
        d['expires_at'] = iso(oc.ts_epoch(d['decided_at']) + ttl_s) if d['outcome']['kind'] == 'RECOMMEND' else None
        sel = d['candidate_actions'][0]['idempotency_key'] if act else None
        lead_after = next((h['hypothesis_id'] for h in d['hypotheses'] if h['status'] == 'LEADING'), None)
        pc = prev['sequence']['changes'] if prev else None
        lb, ob, ab = (pc['leading_after'], pc['outcome_after'], pc['action_after']) if pc else (None, None, None)
        changed = i > 0 and (lb != lead_after or ob != d['outcome']['kind'] or ab != sel)
        d['sequence'] = {'index': i, 'previous_decision_sha256': prev['seal']['content_sha256'] if prev else None,
                         'trigger': 'DETECTION' if i == 0 else 'SCHEDULED_REASSESSMENT', 'final': i == len(specs) - 1,
                         'final_reason': final_reason if i == len(specs) - 1 else None,
                         'changes': {'leading_before': lb, 'leading_after': lead_after, 'diagnosis_changed': i > 0 and lb != lead_after,
                                     'outcome_before': ob, 'outcome_after': d['outcome']['kind'], 'action_before': ab,
                                     'action_after': sel,
                                     'reasons': [{'text': 'reassessed at the next cutoff', 'evidence_ids': ['ev-1']}] if changed else []}}
        t = _trace_for(did, i, cut, view_sha)
        d['investigation'].update(trace_id=t['trace_id'], trace_sha256=t['seal']['content_sha256'])
        d = oc.seal(d)
        decs.append(d)
        trs.append(t)
        prev = d
    seq = {'schema': 'odys.decision.sequence.v1', 'sequence_id': 'seq-%s' % episode, 'data_state': data_state, 'mode': base['mode'],
           'episode_ref': episode, 'brainview_sha256': view_sha, 'incident_id': incident if specs else None,
           'schedule': {'detection': 'EVERY_OBSERVED_SAMPLE_INSTANT', 'reassess_every_s': 30, 'max_reassessments': 8,
                        'horizon_s': 600, 'resolution_rule': 'synthetic test schedule', 'policy_sha256': '5' * 64},
           'decisions': [{'index': i, 'decision_id': d['decision_id'], 'decision_sha256': d['seal']['content_sha256'],
                          'trace_sha256': d['investigation']['trace_sha256'], 'data_cutoff': d['data_cutoff'],
                          'trigger': d['sequence']['trigger'], 'outcome': d['outcome']['kind'],
                          'leading_hypothesis_id': d['sequence']['changes']['leading_after'],
                          'selected_action_key': d['sequence']['changes']['action_after']} for i, d in enumerate(decs)],
           'final_reason': final_reason if specs else 'NO_INCIDENT', 'brain': base['brain']}
    return oc.seal(seq), decs, trs


def write_sequence_dir(root, seq, decs, trs):
    os.makedirs(root, exist_ok=True)
    with open(os.path.join(root, 'sequence.json'), 'w') as f:
        json.dump(seq, f)
    for i, (d, t) in enumerate(zip(decs, trs)):
        sub = os.path.join(root, 'd%03d' % i)
        os.makedirs(sub, exist_ok=True)
        for n, x in (('decision.json', d), ('trace.json', t)):
            with open(os.path.join(sub, n), 'w') as f:
                json.dump(x, f)
    return root


def every(n, action, step=30, **kw):
    return [dict(dt=i * step, action=action, **kw) for i in range(n)]


class Base(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='govseq-')
        self.calls0 = gv.NoExecutor.calls

    def tearDown(self):
        shutil.rmtree(self.d, ignore_errors=True)
        self.assertEqual(gv.NoExecutor.calls, self.calls0, 'an executor factory was invoked')

    def cfg(self, **kw):
        c = copy.deepcopy(gv.SEQUENCE_CONFIG)
        for k, v in kw.items():
            c[k] = v
        return c

    def run_seqs(self, *seqs, config=None, approvals=None, state='state', write_root=None):
        items = [{'sequence': s, 'decisions': d, 'traces': t} for s, d, t in seqs]
        res = gv.govern_sequences(os.path.join(self.d, state), items, config, approvals, write_root)
        self.assertEqual(res['executor_factory_calls'], 0)
        return res

    def approvals_dir(self):
        ad = os.path.join(self.d, 'approvals')
        os.makedirs(ad, exist_ok=True)
        return ad

    def approve(self, ad, ref, decision, cfg, expires_in=600, at=None):
        act = gv.selected_action(decision)
        now = at if at is not None else oc.ts_epoch(decision['decided_at']) + 1
        req = gv.brain_request(decision, act, 'SHADOW', now, cfg)
        p = os.path.join(ad, ref + '.json')
        with open(p, 'w') as f:
            json.dump({'schema': pol.APPROVAL_SCHEMA, 'approval_ref': ref, 'approver': 'alice', 'decision_id': req['decision_id'],
                       'action_type': act['kind'], 'target': req['target'], 'expires_at': iso(now + expires_in)}, f)
        os.chmod(p, 0o600)


class Dedup(Base):
    def test_same_action_reaffirmed_is_one_action_one_token_one_request(self):
        seq = build_sequence(every(5, ('restart', 'deployment/svc-001')))
        r = self.run_seqs(seq)['episodes']['example-episode']
        disp = [x['disposition'] for x in r['decisions']]
        self.assertEqual(disp, ['ACTION_ALLOWED'] + ['DUPLICATE_OF_ALLOWED'] * 4)
        self.assertEqual([x['result'] for x in r['decisions']], ['ALLOWED'] * 5)
        c = r['counts']
        self.assertEqual((c['recommendations'], c['distinct_actions'], c['tokens_consumed'], c['connector_submissions'],
                          c['duplicates_collapsed']), (5, 1, 1, 1, 4))
        for x in r['decisions'][1:]:
            self.assertEqual(x['duplicate_of']['ledger_seq'], r['decisions'][0]['ledger']['seq'])
            self.assertIsNone(x['connector'])
        self.assertEqual(len(r['actions']), 1)
        self.assertEqual(r['actions'][0]['recommended_by'], [0, 1, 2, 3, 4])
        self.assertTrue(common.verify_stamp(r))

    def test_duplicates_consume_no_token_and_survive_ledger_reopen(self):
        _, decs, trs = build_sequence(every(4, ('restart', 'deployment/svc-001')))
        st = os.path.join(self.d, 'st')
        clock = [0.0]
        with gv.Governor(st, gv.SEQUENCE_CONFIG, clock=lambda: clock[0]) as g:
            for d, t in zip(decs[:2], trs[:2]):
                clock[0] = oc.ts_epoch(d['decided_at']) + 1
                g.govern(d, t)
            buckets, allowed = copy.deepcopy(g.buckets), len(g.allowed)
        self.assertEqual(allowed, 1)
        with gv.Governor(st, gv.SEQUENCE_CONFIG, clock=lambda: clock[0]) as g:   # rebuilt from the hash-chained ledger
            self.assertEqual((g.buckets, len(g.allowed)), (buckets, 1))
            for d, t in zip(decs[2:], trs[2:]):
                clock[0] = oc.ts_epoch(d['decided_at']) + 1
                out = g.govern(d, t)
                self.assertEqual(out['verdict']['disposition'], 'DUPLICATE_OF_ALLOWED')
                self.assertIsNone(out['connector'])
            self.assertEqual((g.buckets, len(g.allowed)), (buckets, 1))

    def test_changed_action_is_a_new_key(self):
        specs = [dict(dt=0, action=('restart', 'deployment/svc-001')), dict(dt=30, action=('scale', 'deployment/svc-001')),
                 dict(dt=60, action=('restart', 'deployment/svc-001'))]
        r = self.run_seqs(build_sequence(specs), config=self.cfg(cooldown_s=0))['episodes']['example-episode']
        self.assertEqual([x['disposition'] for x in r['decisions']], ['ACTION_ALLOWED', 'ACTION_ALLOWED', 'DUPLICATE_OF_ALLOWED'])
        self.assertEqual(r['counts']['distinct_actions'], 2)
        self.assertEqual(r['counts']['tokens_consumed'], 2)
        keys = [x['action']['idempotency_key'] for x in r['decisions']]
        self.assertEqual(keys[0], keys[2])
        self.assertNotEqual(keys[0], keys[1])

    def test_stable_connector_identity_from_the_action_key(self):
        _, decs, _ = build_sequence(every(2, ('restart', 'deployment/svc-001')))
        a0, a1 = gv.selected_action(decs[0]), gv.selected_action(decs[1])
        r0 = gv.brain_request(decs[0], a0, 'SHADOW', T0, gv.SEQUENCE_CONFIG)
        r1 = gv.brain_request(decs[1], a1, 'SHADOW', T0 + 30, gv.SEQUENCE_CONFIG)
        self.assertEqual(r0['idempotency_key'], r1['idempotency_key'])
        self.assertEqual(r0['idempotency_key'], 'idem-act-' + a0['idempotency_key'])
        self.assertEqual(schemas.validate_request(r0), [])


class Approval(Base):
    def test_f06_rollback_refused_at_every_reassessment_without_approval(self):
        seq = build_sequence(every(6, ('rollback', 'deployment/svc-001')))
        r = self.run_seqs(seq)['episodes']['example-episode']
        self.assertEqual([x['result'] for x in r['decisions']], ['REFUSED'] * 6)
        for x in r['decisions']:
            self.assertIn('APPROVAL_REQUIRED', x['refusals'])
            self.assertIsNone(x['connector'])
        self.assertEqual([x['disposition'] for x in r['decisions']], ['ACTION_REFUSED'] + ['REPEAT_OF_REFUSED'] * 5)
        ar = [x['approval_request'] for x in r['decisions']]
        self.assertEqual([a['new'] for a in ar], [True] + [False] * 5)       # one approval request, not six
        self.assertEqual({a['first_decision_id'] for a in ar}, {'dec-seq-000'})
        c = r['counts']
        self.assertEqual((c['tokens_consumed'], c['connector_submissions'], c['approval_requests_opened']), (0, 0, 1))
        self.assertEqual(r['actions'][0]['final_result'], 'REFUSED')

    def test_valid_approval_admits_once_then_reaffirmations_are_duplicates(self):
        ad = self.approvals_dir()
        cfg = self.cfg(approval={'required': ['rollback', 'load_shed'], 'approvers': ['alice'], 'approvals_dir': ad})
        seq = build_sequence(every(4, ('rollback', 'deployment/svc-001')))
        self.approve(ad, 'appr-seq-1', seq[1][1], cfg)
        r = self.run_seqs(seq, config=cfg, approvals={'dec-seq-001': 'appr-seq-1'})['episodes']['example-episode']
        self.assertEqual([x['disposition'] for x in r['decisions']],
                         ['ACTION_REFUSED', 'ACTION_ALLOWED', 'DUPLICATE_OF_ALLOWED', 'DUPLICATE_OF_ALLOWED'])
        self.assertEqual(r['counts']['tokens_consumed'], 1)
        self.assertEqual(r['counts']['connector_submissions'], 1)

    def test_expired_approval_refuses(self):
        ad = self.approvals_dir()
        cfg = self.cfg(approval={'required': ['rollback', 'load_shed'], 'approvers': ['alice'], 'approvals_dir': ad})
        seq = build_sequence(every(2, ('rollback', 'deployment/svc-001')))
        d1 = seq[1][1]
        self.approve(ad, 'appr-old', d1, cfg, expires_in=-5)
        r = self.run_seqs(seq, config=cfg, approvals={'dec-seq-001': 'appr-old'})['episodes']['example-episode']
        x = r['decisions'][1]
        self.assertEqual(x['result'], 'REFUSED')
        self.assertTrue(any('approval expired' in s for s in x['refusal_details']), x['refusal_details'])

    def test_approval_for_another_decision_does_not_transfer(self):
        ad = self.approvals_dir()
        cfg = self.cfg(approval={'required': ['rollback', 'load_shed'], 'approvers': ['alice'], 'approvals_dir': ad})
        seq = build_sequence(every(2, ('rollback', 'deployment/svc-001')))
        self.approve(ad, 'appr-d0', seq[1][0], cfg)
        key = seq[1][0]['candidate_actions'][0]['idempotency_key']
        r = self.run_seqs(seq, config=cfg, approvals={key: 'appr-d0'})['episodes']['example-episode']
        self.assertEqual([x['result'] for x in r['decisions']], ['ALLOWED', 'ALLOWED'])
        self.assertEqual(r['decisions'][1]['disposition'], 'DUPLICATE_OF_ALLOWED')  # allowed once; d1 needs no approval of its own


class Expiry(Base):
    def test_expires_at_refuses_inside_decision_ttl(self):
        _, decs, trs = build_sequence([dict(dt=0, action=('restart', 'deployment/svc-001'))], ttl_s=30)
        d = decs[0]
        t = oc.ts_epoch(d['decided_at']) + 60          # within decision_ttl_s (600) but after expires_at (+30)
        with gv.Governor(os.path.join(self.d, 's'), gv.SEQUENCE_CONFIG, clock=lambda: t) as g:
            v = g.evaluate(d, trs[0])
        self.assertEqual(v['result'], 'REFUSED')
        self.assertEqual([r['rule'] for r in v['refusals']], ['DECISION_EXPIRES_AT'])
        self.assertEqual(v['disposition'], 'ACTION_REFUSED')

    def test_decision_ttl_still_applies(self):
        _, decs, trs = build_sequence([dict(dt=0, action=('restart', 'deployment/svc-001'))], ttl_s=7200)
        t = oc.ts_epoch(decs[0]['decided_at']) + 601
        with gv.Governor(os.path.join(self.d, 's'), gv.SEQUENCE_CONFIG, clock=lambda: t) as g:
            v = g.evaluate(decs[0], trs[0])
        self.assertEqual([r['rule'] for r in v['refusals']], ['DECISION_TTL'])


class Budgets(Base):
    def test_action_spam_with_new_keys_is_bounded(self):
        tg = ['deployment/svc-%03d' % i for i in range(1, 9)]
        specs = [dict(dt=i * 30, action=('restart' if i % 2 == 0 else 'scale', t)) for i, t in enumerate(tg)]
        r = self.run_seqs(build_sequence(specs))['episodes']['example-episode']
        allowed = [x for x in r['decisions'] if x['disposition'] == 'ACTION_ALLOWED']
        self.assertEqual(r['counts']['distinct_actions'], 8)
        self.assertLessEqual(len(allowed), gv.SEQUENCE_CONFIG['blast_radius']['max_services'])
        rules = {rule for x in r['decisions'] for rule in x['refusals']}
        self.assertTrue(rules & {'TOKEN_BUCKET_ACTION', 'BLAST_RADIUS'}, rules)
        self.assertEqual(r['counts']['tokens_consumed'], len(allowed))

    def test_per_action_token_bucket(self):
        specs = [dict(dt=i * 30, action=('restart', 'deployment/svc-%03d' % (i + 1))) for i in range(3)]
        r = self.run_seqs(build_sequence(specs))['episodes']['example-episode']
        self.assertEqual([x['result'] for x in r['decisions']], ['ALLOWED', 'ALLOWED', 'REFUSED'])
        self.assertEqual(r['decisions'][2]['refusals'], ['TOKEN_BUCKET_ACTION'])

    def test_global_token_bucket(self):
        cfg = self.cfg(blast_radius={'window_s': 3600, 'max_services': 100, 'max_pods': 100})
        cfg['token_buckets']['global'] = {'capacity': 2, 'refill_tokens': 1, 'refill_interval_s': 3600}
        specs = [dict(dt=0, action=('restart', 'deployment/svc-001')), dict(dt=30, action=('scale', 'deployment/svc-002')),
                 dict(dt=60, action=('escalate', 'svc-003'))]
        r = self.run_seqs(build_sequence(specs), config=cfg)['episodes']['example-episode']
        self.assertEqual(r['decisions'][2]['refusals'], ['TOKEN_BUCKET_GLOBAL'])

    def test_per_service_budget(self):
        cfg = self.cfg(cooldown_s=0)
        specs = [dict(dt=0, action=('restart', 'deployment/svc-001')), dict(dt=30, action=('scale', 'deployment/svc-001')),
                 dict(dt=60, action=('restart', 'svc-001'))]   # same service, a third distinct key
        r = self.run_seqs(build_sequence(specs), config=cfg)['episodes']['example-episode']
        self.assertEqual([x['result'] for x in r['decisions']], ['ALLOWED', 'ALLOWED', 'REFUSED'])
        self.assertEqual(r['decisions'][2]['refusals'], ['SERVICE_BUDGET'])

    def test_cooldown_on_same_target(self):
        specs = [dict(dt=0, action=('restart', 'deployment/svc-001')), dict(dt=30, action=('scale', 'deployment/svc-001'))]
        r = self.run_seqs(build_sequence(specs))['episodes']['example-episode']
        self.assertEqual(r['decisions'][1]['refusals'], ['COOLDOWN'])

    def test_blast_radius(self):
        cfg = self.cfg(blast_radius={'window_s': 3600, 'max_services': 1, 'max_pods': 6})
        specs = [dict(dt=0, action=('restart', 'deployment/svc-001')), dict(dt=30, action=('scale', 'deployment/svc-002'))]
        r = self.run_seqs(build_sequence(specs), config=cfg)['episodes']['example-episode']
        self.assertEqual(r['decisions'][1]['refusals'], ['BLAST_RADIUS'])


class Integrity(Base):
    def test_rewritten_decision_breaks_the_chain_and_refuses(self):
        seq, decs, trs = build_sequence(every(3, ('restart', 'deployment/svc-001')))
        d1 = copy.deepcopy(decs[1])
        d1['explanation']['summary'] = 'rewritten after sealing'
        decs = [decs[0], oc.seal(d1), decs[2]]          # validly re-sealed, but no longer the decision the sequence names
        r = self.run_seqs((seq, decs, trs))['episodes']['example-episode']
        self.assertEqual(r['decisions'][0]['disposition'], 'ACTION_ALLOWED')
        self.assertIn('SEQUENCE_VALID', r['decisions'][1]['refusals'])
        self.assertIn('SEQUENCE_VALID', r['decisions'][2]['refusals'])   # its predecessor hash no longer matches

    def test_global_order_across_episodes_one_ledger(self):
        a = build_sequence(every(3, ('restart', 'deployment/svc-001')), episode='ep-a', incident='inc-a')
        b = build_sequence([dict(dt=i * 30 + 10, action=('escalate', 'svc-002')) for i in range(3)], episode='ep-b',
                           incident='inc-b')
        res = self.run_seqs(a, b)
        self.assertEqual(set(res['episodes']), {'ep-a', 'ep-b'})
        with open(os.path.join(self.d, 'state', gv.LEDGER)) as f:
            ents = [json.loads(x) for x in f if x.strip()]
        tsv = [e['ts'] for e in ents if e['kind'] == 'VERDICT']
        self.assertEqual(tsv, sorted(tsv))
        self.assertEqual(len(tsv), 6)

    def test_auto_recover_config_is_refused(self):
        with self.assertRaises(gv.GovernanceRefused):
            self.run_seqs(build_sequence(every(1, ('restart', 'deployment/svc-001'))), config=self.cfg(mode='AUTO_RECOVER'))

    def test_revision1_decision_unchanged(self):
        with gv.Governor(os.path.join(self.d, 's'), None, clock=lambda: oc.ts_epoch(EXAMPLE['decided_at']) + 1) as g:
            v = g.evaluate(EXAMPLE, TRACE)
        self.assertNotIn('disposition', v)
        self.assertEqual([r['rule'] for r in v['rules']], ['CONTRACT_VALID', 'MODE_ALLOWED', 'DECISION_TTL', 'TARGET_RESOLVABLE',
                                                          'ACTION_DEDUP', 'TOKEN_BUCKET_ACTION', 'TOKEN_BUCKET_GLOBAL',
                                                          'BLAST_RADIUS', 'COOLDOWN', 'APPROVAL_REQUIRED'])

    def test_no_action_decisions_and_cli(self):
        seq = build_sequence([dict(dt=0, action=('restart', 'deployment/svc-001')), dict(dt=30, action=None),
                              dict(dt=60, action=None, outcome='INSUFFICIENT_EVIDENCE', leading=None)])
        sd = write_sequence_dir(os.path.join(self.d, 'run', 'example-episode', 'brain'), *seq)
        wr = os.path.join(self.d, 'run')
        p = subprocess.run([sys.executable, '-I', '-B', os.path.join(REPO, 'ops', 'factory', 'v2', 'governance.py'), 'govern-sequences',
                            '--state', os.path.join(self.d, 'cli-state'), '--sequence-dir', sd, '--write-root', wr],
                           capture_output=True, text=True)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn('executor_factory_calls 0', p.stdout)
        rec = common.read_json(os.path.join(wr, 'example-episode', 'governance-seq', 'SEQUENCE-GOVERNANCE.json'))
        self.assertEqual([x['disposition'] for x in rec['decisions']], ['ACTION_ALLOWED', 'NO_ACTION', 'NO_ACTION'])
        for i in range(3):
            self.assertTrue(os.path.isfile(os.path.join(wr, 'example-episode', 'governance-seq', 'd%03d' % i, 'VERDICT.json')))
        self.assertTrue(os.path.isfile(os.path.join(wr, 'example-episode', 'governance-seq', 'd000', 'CONNECTOR.json')))


if __name__ == '__main__':
    unittest.main()
