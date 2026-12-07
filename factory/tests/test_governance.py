"""Governance (factory/governance.py) under the one remediation policy: every rule refuses with an explanation; limits
(token buckets, cooldowns per target and global, dedup, blast radius, TTLs) come from the policy file; HIGH actions need an
approval bound to their decision hash (or --approve-high auto, recorded as campaign configuration); observe never executes;
hash-chained, flocked ledger and learning store; and the governed live path through the one connector Engine.

  nice -n 19 python3 -I -B factory/tests/test_governance.py
Offline: no cluster, no kubectl. TEST FIXTURES, SIMULATED EXECUTION: every connector config, policy copy, approval and lane
view is written into a temporary directory; every cluster read is FakeClusterView and every executor is FakeExecutor.
"""
import contextlib
import copy
import datetime
import hashlib
import importlib.util
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from factory import common, governance as gv, learning  # noqa: E402
from factory.connector import approvals as appr, engine as eng, executor as ex, policy as pol, schemas  # noqa: E402

oc = gv.oc
REPO = gv.REPO
with open(os.path.join(REPO, 'contracts', 'examples', 'decision.json')) as _f:
    EXAMPLE = json.load(_f)
with open(os.path.join(REPO, 'contracts', 'examples', 'investigation-trace.json')) as _f:
    TRACE = json.load(_f)
T_DEC = oc.ts_epoch(EXAMPLE['decided_at'])
# The fixture incident opens 100 s before the example decision (the example's own 40 s gap is shorter than the policy's
# min_effect_observed_s, 90 s): an action of a fixture decision is weighed after its effect has been observed long enough.
OPENED_AT = schemas.iso(T_DEC - 100)
GOV_PY = os.path.join(REPO, 'factory', 'governance.py')


def _connector_tests():
    spec = importlib.util.spec_from_file_location('odys_test_connector_fixtures', os.path.join(HERE, 'test_connector.py'))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


tc = _connector_tests()  # the connector suite's environment and workload builders (reused, not copied)


def rd(path):
    with open(path) as f:
        return f.read()


def fit_bundle(d):
    """Keep the example's explanation.bundle true to a decision derived from it: the confidence, the scores it names and the
    rollout evidence of a selected rollback (for the workload it targets)."""
    b = d['explanation'].get('bundle')
    if b is None:
        return d
    c = b['confidence']
    c['contributions'] = [x for x in c['contributions'] if x['score_sha256'] in [None] + d['inputs']['score_sha256s']]
    c.update(value=d['confidence']['value'], evidence_part=d['confidence']['value'])
    act = gv.selected_action(d)
    b['expected_effect'].update(action_id=act['action_id'] if act else None, kind=act['kind'] if act else None)
    if not act or act['kind'] == 'escalate':     # earned model authority: no basis without a selected non-escalate action
        b['action_basis'] = {'basis': 'NONE', 'stream_ids': [], 'reason': 'no non-escalate action is selected'}
    if act and act['kind'] == 'rollback':
        b['deploy_risk']['workload'] = gv.target_service(act['target'])
    cut = d.get('data_cutoff')
    if cut is not None:      # the bundle's times sit at or before the cutoff; the evaluation starts at it
        t = oc.ts_epoch(cut)
        b['evidence_window']['to'] = cut
        for o, k in ((b['evidence_window'], 'onset'), (b['deploy_risk'], 'rollout_at')):
            if o[k] is not None and oc.ts_epoch(o[k]) > t:
                o[k] = cut
        b['evaluation_window'].update({'from': cut, 'to': datetime.datetime.fromtimestamp(
            t + 360, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')})
    return d


def mk(kind='restart', target='deployment/svc-001', incident='inc-1', did='dec-0001', decided_at=None, services=1, pods=1,
       mode='SHADOW', outcome='RECOMMEND', params=None):
    """A contract-valid sealed decision derived from the contracts example (no trace binding is checked without a trace)."""
    d = copy.deepcopy(EXAMPLE)
    d.update(decision_id=did, mode=mode, decided_at=decided_at or EXAMPLE['decided_at'])
    d['incident']['incident_id'] = incident
    d['incident']['opened_at'] = OPENED_AT
    if outcome == 'RECOMMEND':
        d['candidate_actions'] = [{'action_id': 'a-1', 'kind': kind, 'target': target,
                                   'params': params if params is not None else ({'severity': 'ticket', 'summary': 'look'}
                                                                                if kind == 'escalate' else {}),
                                   'addresses_hypothesis_ids': ['h-deploy'], 'blast_radius': {'services': services, 'pods': pods},
                                   'reversible': True, 'status': 'SELECTED', 'rejection_reason': None}]
        d['outcome'] = {'kind': 'RECOMMEND', 'selected_action_id': 'a-1', 'refusal_reason': None}
    else:
        d['candidate_actions'] = []
        d['outcome'] = {'kind': outcome, 'selected_action_id': None,
                        'refusal_reason': None if outcome == 'NO_ACTION_NEEDED' else 'insufficient'}
    return oc.seal(fit_bundle(d))


def widen_policy_limits(case):
    """Test-only: the loader's tighten-only bounds (policy.GLOBAL_LIMITS / ACTION_LIMITS: a policy may never loosen a shipped
    safety value) widened for this test, so the governance mechanisms (cooldown arithmetic, token buckets, dedup windows, blast
    radius) can be driven with values beyond the shipped ones. Nothing outside tests widens them; test_remediation_policy holds
    the tighten-only rule itself."""
    def wide(t):
        return {k: wide(v) if isinstance(v, dict) else (0 if k not in ('max_actions_per_episode', 'ttl_s') else 1, 10 ** 6)
                for k, v in t.items()}
    for name, table in (('GLOBAL_LIMITS', pol.GLOBAL_LIMITS), ('ACTION_LIMITS', pol.ACTION_LIMITS)):
        p = mock.patch.object(pol, name, wide(table))
        p.start()
        case.addCleanup(p.stop)


class Clock:
    def __init__(self, t):
        self.t = t

    def __call__(self):
        return self.t


class Base(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='gov-')
        self.clock = Clock(T_DEC + 5)
        self.calls0 = gv.NoExecutor.calls
        self.govs = []
        self.policy_path = os.path.join(self.d, 'remediation-policy.json')
        widen_policy_limits(self)
        self.edit_policy()
        # the one approvals root (approvals.default_root): governance, pending/approve/deny and the Engine all read it
        self.approvals_root = os.path.join(self.d, 'approvals')
        p = mock.patch.dict(os.environ, {appr.ROOT_ENV: self.approvals_root})
        p.start()
        self.addCleanup(p.stop)

    def tearDown(self):
        for g in self.govs:
            g.close()
        shutil.rmtree(self.d, ignore_errors=True)
        self.assertEqual(gv.NoExecutor.calls, self.calls0, 'an executor factory was invoked')

    def edit_policy(self, fn=None, cooldown=None):
        """Write the test's policy file: the committed policy, edited by fn(doc); cooldown sets every cooldown_s."""
        doc = pol.load(pol.DEFAULT_PATH)
        if cooldown is not None:
            doc['global']['cooldown_s'] = cooldown
            for a in doc['actions'].values():
                a['cooldown_s'] = cooldown
        if fn:
            fn(doc)
        tc.wj(self.policy_path, doc)
        return doc

    def gov(self, env=None, state='state', config=None, **kw):
        cfg = dict(copy.deepcopy(gv.DEFAULT_CONFIG), policy_path=self.policy_path, **(config or {}))
        g = gv.Governor(os.path.join(self.d, state), cfg, clock=self.clock, env=dict({appr.ROOT_ENV: self.approvals_root}, **(env or {})),
                        **kw)
        self.govs.append(g)
        return g

    def refused(self, v, rule):
        self.assertEqual(v['result'], 'REFUSED')
        r = [x for x in v['refusals'] if x['rule'] == rule]
        self.assertTrue(r, 'expected %s in %s' % (rule, [x['rule'] for x in v['refusals']]))
        self.assertTrue(r[0]['detail'] and r[0]['detail'] != 'ok')
        return r[0]


class Rules(Base):
    def test_allowed_restart_is_explained_and_assessed_in_shadow(self):
        out = self.gov().govern(mk())
        v, c = out['verdict'], out['connector']
        self.assertEqual((v['result'], v['effective_mode']), ('ALLOWED', 'SHADOW'))
        self.assertTrue(all(r['detail'] for r in v['rules']))
        req = v['connector_request']
        self.assertEqual((req['ttl_s'], req['effect_observed_at'], req['target']['namespace']),
                         (300, OPENED_AT, 'arena-example-episode'))
        self.assertEqual(v['decision_hash'], appr.decision_hash(req))
        self.assertEqual(v['policy']['policy_sha256'], pol.sha256(pol.load(self.policy_path)))
        self.assertEqual((c['mode'], c['executed'], c['executor_factory_calls']), ('SHADOW', False, 0))

    def test_contract_invalid_is_refused(self):
        d = mk()
        d['candidate_actions'][0]['kind'] = 'reboot'
        self.refused(self.gov().evaluate(d), 'CONTRACT_VALID')

    def test_trace_binding_is_checked_when_given(self):
        self.refused(self.gov().evaluate(mk(), trace=TRACE), 'CONTRACT_VALID')

    def test_ttl_and_future_decisions_come_from_the_policy(self):
        g = self.gov()
        self.clock.t = T_DEC + 601
        self.assertIn('expired', self.refused(g.evaluate(mk()), 'DECISION_TTL')['detail'])
        self.clock.t = T_DEC - 61
        self.assertIn('future', self.refused(g.evaluate(mk(did='dec-f')), 'DECISION_TTL')['detail'])

    def test_dedup_same_incident_action_target(self):
        self.edit_policy(cooldown=0)
        g = self.gov()
        self.assertEqual(g.evaluate(mk(did='dec-a'))['result'], 'ALLOWED')
        self.refused(g.evaluate(mk(did='dec-b')), 'ACTION_DEDUP')
        self.assertEqual(g.evaluate(mk(did='dec-c', incident='inc-2'))['result'], 'ALLOWED')

    def test_same_decision_is_idempotent(self):
        g = self.gov()
        v = g.govern(mk())['verdict']
        again = g.govern(mk())
        self.assertTrue(again['verdict']['idempotent_replay'])
        self.assertEqual(again['verdict']['ledger'], v['ledger'])
        self.assertIsNone(again['connector'])

    def test_cooldown_per_target_and_global(self):
        self.edit_policy(lambda doc: doc['global'].update(cooldown_s=0))
        g = self.gov()
        g.evaluate(mk(did='dec-a'))
        self.clock.t += 60
        r = self.refused(g.evaluate(mk(did='dec-b', kind='scale', params={'replicas': 2})), 'COOLDOWN')
        self.assertEqual(r['values']['cooldown_s'], 600)
        self.edit_policy()  # the committed policy: global cooldown 120 s, an edit applies at the next evaluation
        r = self.refused(g.evaluate(mk(did='dec-c', target='deployment/svc-002', incident='inc-3')), 'COOLDOWN_GLOBAL')
        self.assertEqual(r['values']['cooldown_s'], 120)
        self.clock.t += 61
        self.assertEqual(g.evaluate(mk(did='dec-d', target='deployment/svc-002', incident='inc-3'))['result'], 'ALLOWED')

    def test_escalation_is_not_cooled_down(self):
        g = self.gov()
        g.evaluate(mk(did='dec-a'))
        self.assertEqual(g.evaluate(mk(did='dec-b', kind='escalate', target='svc-001'))['result'], 'ALLOWED')

    def test_blast_radius_budget_and_declaration(self):
        self.edit_policy(lambda doc: doc['global']['blast_radius'].update(max_services=1), cooldown=0)
        g = self.gov()
        g.evaluate(mk(did='dec-a'))
        self.refused(g.evaluate(mk(did='dec-b', target='deployment/svc-002', incident='inc-2')), 'BLAST_RADIUS')
        self.assertIn('at least 1 service', self.refused(g.evaluate(mk(did='dec-c', services=0, incident='inc-3')),
                                                         'BLAST_RADIUS')['detail'])

    def test_an_action_the_policy_does_not_allow_is_refused(self):
        self.edit_policy(lambda doc: doc['actions'].pop('scale'))
        self.refused(self.gov().evaluate(mk(kind='scale', params={'replicas': 2})), 'ACTION_ALLOWED')

    def test_an_unusable_policy_refuses_everything(self):
        self.edit_policy(lambda doc: doc['actions']['rollback'].update(tier='LOW'))  # below the floor
        v = self.gov().evaluate(mk())
        self.assertIn('must stay HIGH', self.refused(v, 'POLICY_VALID')['detail'])
        self.assertIsNone(v['connector_request'])

    def test_no_action_decision_has_nothing_to_govern(self):
        out = self.gov().govern(mk(outcome='NO_ACTION_NEEDED'))
        self.assertEqual((out['verdict']['result'], out['verdict']['action'], out['connector']), ('ALLOWED', None, None))

    def test_refusal_lists_every_failed_rule(self):
        self.edit_policy(lambda doc: doc['global']['blast_radius'].update(max_services=1))
        g = self.gov()
        g.evaluate(mk(did='dec-a'))
        v = g.evaluate(mk(did='dec-b', kind='rollback', target='deployment/svc-002', incident='inc-2'))
        self.assertEqual({r['rule'] for r in v['refusals']}, {'BLAST_RADIUS', 'COOLDOWN_GLOBAL', 'APPROVAL_REQUIRED'})
        self.assertIsNone(v.get('approval_request'))  # nobody is asked to approve what would be refused anyway

    def test_mission_control_projection_shapes(self):
        v = self.gov().evaluate(mk())
        mc = v['mission_control']
        self.assertEqual(set(mc['odys.policy.evaluation.v1']), {'decision_id', 'policy_id', 'rules', 'blast_radius_budget'})
        self.assertEqual([b['scope'] for b in mc['odys.safety.budget.v1']], ['blast_radius.services', 'blast_radius.pods'])


class RolloutEvidence(Base):
    """ROLLOUT_EVIDENCE: a rollback is refused without the decision's own rollout evidence for its workload."""

    def changed(self, change):
        d = {k: v for k, v in copy.deepcopy(mk(kind='rollback')).items() if k != 'seal'}
        change(d['explanation'])
        return oc.seal(d)

    def rollback(self, change=None, target='deployment/svc-001'):
        d = mk(kind='rollback', target=target)
        if change is not None:
            d = {k: v for k, v in copy.deepcopy(d).items() if k != 'seal'}
            change(d['explanation'])
            d = oc.seal(d)
        return self.gov().evaluate(d)

    def test_a_rollback_with_rollout_evidence_passes_the_gate(self):
        v = self.rollback()
        r = next(x for x in v['rules'] if x['rule'] == 'ROLLOUT_EVIDENCE')
        self.assertEqual((r['result'], r['values']['deploy_risk'], r['values']['workload']), ('PASS', 'MEDIUM', 'svc-001'))
        self.assertEqual([x['rule'] for x in v['refusals']], ['APPROVAL_REQUIRED'])   # the tier and approval flow are unchanged

    def test_a_rollback_without_a_bundle_is_refused_and_nobody_is_asked(self):
        v = self.rollback(lambda e: e.pop('bundle'))
        self.assertIn('no explanation.bundle', self.refused(v, 'ROLLOUT_EVIDENCE')['detail'])
        self.assertIsNone(v.get('approval_request'))

    def test_a_rollback_without_a_preceding_rollout_is_refused(self):
        def none(e):
            e['bundle']['deploy_risk'].update(level='NONE', score=0.0, evidence_ids=[], reason='no rollout observed')
            e['bundle']['gates'][2].update(result='FAIL', reason='a rollback needs rollout evidence')
        d = mk(kind='rollback')
        d = {k: v for k, v in copy.deepcopy(d).items() if k != 'seal'}
        none(d['explanation'])
        # a Brain never selects a rollback past a failed ROLLOUT gate; such a record is refused as a contract violation
        self.assertTrue(oc.problems(oc.seal(d)))
        low = self.changed(lambda e: e['bundle']['deploy_risk'].update(level='LOW', score=0.2))
        self.refused(self.gov().evaluate(low), 'CONTRACT_VALID')        # ROLLOUT PASS beside deploy risk LOW
        ok, why, _ = gv.rollout_evidence(low, 'deployment/svc-001')
        self.assertFalse(ok)
        self.assertIn('deploy risk LOW', why)

    def test_a_rollout_label_without_cited_rollout_evidence_is_refused(self):
        gov = self.gov()
        for change, why in ((lambda r, g: r.update(evidence_ids=[]), 'cites no rollout evidence'),
                            (lambda r, g: g.update(evidence_ids=[]), 'cites no rollout evidence'),
                            (lambda r, g: r.update(rollout_at=None), 'no rollout_at'),
                            (lambda r, g: (r.update(evidence_ids=['ev-99']), g.update(evidence_ids=['ev-99'])),
                             'cites evidence the decision does not carry: ev-99')):
            d = self.changed(lambda e: change(e['bundle']['deploy_risk'], e['bundle']['gates'][2]))
            self.refused(gov.evaluate(d), 'CONTRACT_VALID')
            ok, detail, _ = gv.rollout_evidence(d, 'deployment/svc-001')   # and the rule itself fails closed
            self.assertFalse(ok)
            self.assertIn(why, detail)

    def test_rollout_evidence_for_another_workload_does_not_count(self):
        v = self.rollback(lambda e: e['bundle']['deploy_risk'].update(workload='svc-009'))
        self.assertIn('for workload svc-009', self.refused(v, 'ROLLOUT_EVIDENCE')['detail'])

    def test_other_actions_need_no_rollout_evidence(self):
        v = self.gov().evaluate(mk(kind='restart'))
        r = next(x for x in v['rules'] if x['rule'] == 'ROLLOUT_EVIDENCE')
        self.assertEqual(r['result'], 'NOT_APPLICABLE')
        self.assertEqual(v['result'], 'ALLOWED')


CAMPAIGN_ID = 'campaign-20270101T000000Z'
# a hand-written ACT_LOW levels file: what a campaign pin holds in these tests (governance reads only its bytes' sha256)
CAPPED = 'capped at ADVISE in v1'      # the ACTION_BASIS refusal of a MODEL_AUTHORITY basis whose provenance is valid
ACT_LOW_DOC = {'schema': oc.AUTHORITY_SCHEMA, 'statement': 'hand-written test authority',
               'streams': [{'stream': 'M1', 'model_version': 'M1-EXAMPLE', 'level': 'ACT_LOW'}]}


def make_campaign(root, status='PINNED', cid=CAMPAIGN_ID, pin_doc=ACT_LOW_DOC, record=None, **authority):
    """A local_env campaign as `odys run` leaves it: <root>/store/campaigns/<cid>/CAMPAIGN.json (schema odys.local.v1.campaign)
    whose authority names the campaign's own pin <root>/ps/<cid>/MODEL-AUTHORITY.campaign.json (0444). Returns
    (record path, pin path, pin sha256). record: fields that replace the record's own."""
    psr = os.path.join(root, 'ps')
    pin = os.path.join(psr, cid, 'MODEL-AUTHORITY.campaign.json')
    os.makedirs(os.path.dirname(pin), exist_ok=True)
    raw = (json.dumps(pin_doc, indent=1, sort_keys=True) + '\n').encode()
    with open(pin, 'wb') as fh:
        fh.write(raw)
    os.chmod(pin, 0o444)
    sha = hashlib.sha256(raw).hexdigest()
    au = {'status': 'PINNED', 'pin': pin, 'file_sha256': sha, 'reused': False, 'source': 'EVALUATOR'} if status == 'PINNED' \
        else None if status is None else {'status': status, 'pin': None, 'reason': 'test'}
    if au is not None:
        au.update(authority)
    rec = os.path.join(root, 'store', 'campaigns', cid, 'CAMPAIGN.json')
    os.makedirs(os.path.dirname(rec), exist_ok=True)
    tc.wj(rec, dict({'schema': 'odys.local.v1.campaign', 'campaign_id': cid, 'post_seal_root': psr,
                     'post_seal_dir': os.path.join(psr, cid), 'authority': au}, **(record or {})))
    return rec, pin, sha


def on_model_authority(d, authority_sha256=None):
    """mk()'s restart, re-sealed as resting on earned model authority: WEAK rule evidence, one healthy ACT_LOW model (M1).
    authority_sha256: the authority file the decision names (default: the example's)."""
    d = {k: v for k, v in copy.deepcopy(d).items() if k != 'seal'}
    b = d['explanation']['bundle']
    c = b['confidence']
    c.update(basis='EVIDENCE_AND_MODELS', model_part=1.0, model_weight=0.3, evidence_only_reason=None, evidence_part=0.42,
             value=0.594, contributions=[dict(c['contributions'][0], weight=0.7),
                                         {'source': 'M1', 'score_sha256': d['inputs']['score_sha256s'][0], 'verdict': 'ANOMALOUS',
                                          'counted': True, 'weight': 0.3, 'reason': 'healthy', 'level': 'ACT_LOW',
                                          'model_version': 'M1-EXAMPLE'}])
    d['confidence'].update(value=0.594, evidence_grade='WEAK')
    b['model_health'].update(status='CORROBORATES', healthy=1, abstaining=0, counted=1)
    b['authority']['streams'] = [{'stream': 'M1', 'model_version': 'M1-EXAMPLE', 'level': 'ACT_LOW'}]
    if authority_sha256:
        b['authority']['file_sha256'] = authority_sha256
    b['action_basis'] = {'basis': 'MODEL_AUTHORITY', 'stream_ids': ['M1'], 'reason': 'M1 at ACT_LOW scores svc-001 ANOMALOUS'}
    return oc.seal(d)


class ActionBasis(Base):
    """ACTION_BASIS: an automatic action rests on rule evidence. v1 caps every model stream at ADVISE, so a MODEL_AUTHORITY
    basis (which needs ACT_LOW) is refused even when the campaign's own pin records ACT_LOW; its provenance is still checked
    first, so a refusal names a provenance defect when there is one."""

    def basis_rule(self, v):
        return next(x for x in v['rules'] if x['rule'] == 'ACTION_BASIS')

    def test_rule_evidence_passes(self):
        v = self.gov().evaluate(mk(kind='restart'))
        r = self.basis_rule(v)
        self.assertEqual((r['result'], r['values']['basis']), ('PASS', 'RULE_EVIDENCE'))
        self.assertEqual(v['result'], 'ALLOWED')

    def campaign(self, status='PINNED', **kw):
        return make_campaign(tempfile.mkdtemp(dir=self.d), status, **kw)

    def basis(self, d, **kw):
        return self.basis_rule(self.gov(state='s-%d' % len(self.govs), **kw).evaluate(d))

    def test_a_pinned_act_low_record_is_capped_at_advise_and_never_acts(self):
        """The campaign's own pin records M1 at ACT_LOW and the decision rests on it (provenance valid): v1 treats the stream
        as ADVISE, so the model is not the basis of the action and nothing is allowed."""
        rec, pin, sha = self.campaign()
        d = on_model_authority(mk(kind='restart'), sha)
        self.assertEqual(oc.problems(d), [])
        v = self.gov(campaign_record=rec, authority_file=pin).evaluate(d)
        r = self.basis_rule(v)
        self.assertEqual((r['result'], r['values']['basis'], r['values']['tier']), ('FAIL', 'MODEL_AUTHORITY', 'LOW'))
        self.assertIn(CAPPED, r['detail'])
        self.assertEqual(r['values']['campaign_authority_sha256'], sha)
        self.assertEqual(r['values']['level_cap'], 'ADVISE')
        self.assertEqual(r['values']['stream_levels'], [{'stream': 'M1', 'recorded_level': 'ACT_LOW', 'effective_level': 'ADVISE'}])
        self.assertNotEqual(v['result'], 'ALLOWED')
        self.assertEqual(gv.MODEL_LEVEL_CAP, 'ADVISE')

    def test_model_authority_needs_the_campaigns_pinned_file(self):
        """No override flag: a MODEL_AUTHORITY basis counts only when the decision's authority file is the campaign's pin
        (CAMPAIGN.json authority.file_sha256). A Brain run on any other --authority file still decides, governance refuses it."""
        d = on_model_authority(mk(kind='restart'))
        rec, pin, _ = self.campaign()
        shadow, _, _ = self.campaign('SHADOW')
        default, _, _ = self.campaign('COMMITTED_DEFAULT')
        none, _, _ = self.campaign(None)
        cases = (({}, 'no campaign record'),
                 ({'campaign_record': rec, 'authority_file': pin}, 'not the campaign'),
                 ({'campaign_record': shadow}, 'SHADOW'),
                 ({'campaign_record': default}, 'not the campaign'),
                 ({'campaign_record': none}, 'no authority record'))
        for kw, why in cases:
            r = self.basis(d, **kw)
            self.assertEqual(r['result'], 'FAIL', why)
            self.assertIn(why, r['detail'], why)
        with open(rec, 'w') as fh:
            fh.write('{')
        self.assertIn('unreadable', self.basis(d, campaign_record=rec, authority_file=pin)['detail'])

    def test_the_record_must_be_a_campaigns_own_record_naming_its_own_read_only_pin(self):
        """run-seq --campaign-record counts only as the CAMPAIGN.json of a local_env campaign directory whose PINNED authority is
        the bytes of that campaign's own pin <post-seal root>/<campaign>/MODEL-AUTHORITY.campaign.json (regular, read-only, no
        symlink), and only when the Brain's --authority was that very file. Anything else: MODEL_AUTHORITY refused."""
        root = tempfile.mkdtemp(dir=self.d)
        rec, pin, sha = make_campaign(root)
        d = on_model_authority(mk(kind='restart'), sha)
        r = self.basis(d, campaign_record=rec, authority_file=pin)
        self.assertEqual(r['result'], 'FAIL')
        self.assertIn(CAPPED, r['detail'], 'provenance valid: only the v1 cap refuses it')

        def refused(why, **kw):
            r = self.basis(d, **kw)
            self.assertEqual(r['result'], 'FAIL', (why, r))
            self.assertIn(why, r['detail'], why)
        loose = os.path.join(self.d, 'CAMPAIGN.json')                 # the same bytes outside a campaign directory
        shutil.copy(rec, loose)
        refused('campaign directory', campaign_record=loose, authority_file=pin)
        other = os.path.join(os.path.dirname(os.path.dirname(rec)), 'campaign-20270202T000000Z', 'CAMPAIGN.json')
        os.makedirs(os.path.dirname(other))
        shutil.copy(rec, other)                                       # another campaign's directory
        refused('campaign directory', campaign_record=other, authority_file=pin)
        linked = os.path.join(os.path.dirname(os.path.dirname(rec)), 'campaign-20270303T000000Z')
        os.makedirs(linked)
        os.symlink(rec, os.path.join(linked, 'CAMPAIGN.json'))
        refused('unreadable', campaign_record=os.path.join(linked, 'CAMPAIGN.json'), authority_file=pin)
        refused('--authority', campaign_record=rec)                   # the Brain read the default or ran SHADOW
        copied = os.path.join(self.d, 'pin-copy.json')                # the same bytes, another file
        shutil.copy(pin, copied)
        refused('--authority', campaign_record=rec, authority_file=copied)
        alias = os.path.join(self.d, 'pin-alias.json')
        os.symlink(pin, alias)
        refused('--authority', campaign_record=rec, authority_file=alias)
        os.chmod(pin, 0o644)
        refused('read-only', campaign_record=rec, authority_file=pin)
        os.chmod(pin, 0o444)
        # the record names other bytes, another pin path, or is not a local_env campaign record
        for kw, why in (({'file_sha256': 'e' * 64}, 'sha256'), ({'pin': copied}, 'pin')):
            r2, p2, _ = make_campaign(tempfile.mkdtemp(dir=self.d), **kw)
            d2 = on_model_authority(mk(kind='restart'), kw.get('file_sha256', sha))
            r = self.basis(d2, campaign_record=r2, authority_file=p2)
            self.assertEqual(r['result'], 'FAIL', why)
            self.assertIn(why, r['detail'], why)
        for over, why in (({'schema': 'odys.something-else'}, 'schema'), ({'post_seal_root': 'relative/ps'}, 'post_seal_root'),
                          ({'post_seal_dir': '/elsewhere'}, 'post_seal_dir')):
            r2, p2, s2 = make_campaign(tempfile.mkdtemp(dir=self.d), record=over)
            r = self.basis(on_model_authority(mk(kind='restart'), s2), campaign_record=r2, authority_file=p2)
            self.assertEqual(r['result'], 'FAIL', why)
            self.assertIn(why, r['detail'], why)
        os.remove(pin)                                                # the pin replaced by a symlink to the same bytes
        os.symlink(copied, pin)
        refused('regular file', campaign_record=rec, authority_file=pin)
        # rule evidence is unaffected by any of it
        v = self.gov(state='rule', campaign_record=loose, authority_file=copied).evaluate(mk(kind='restart'))
        self.assertEqual((self.basis_rule(v)['result'], v['result']), ('PASS', 'ALLOWED'))

    def test_a_committed_default_campaign_accepts_the_default_file_only(self):
        with open(gv.DEFAULT_AUTHORITY_PATH, 'rb') as fh:
            default_sha = hashlib.sha256(fh.read()).hexdigest()
        d = on_model_authority(mk(kind='restart'), default_sha)
        root = tempfile.mkdtemp(dir=self.d)
        rec, pin, _ = make_campaign(root, 'COMMITTED_DEFAULT')
        r = self.basis(d, campaign_record=rec)
        self.assertEqual(r['result'], 'FAIL')
        self.assertIn(CAPPED, r['detail'], 'provenance valid: only the v1 cap refuses it')
        self.assertEqual(self.basis(d, campaign_record=rec, authority_file=pin)['result'], 'FAIL',
                         'a COMMITTED_DEFAULT campaign\'s Brain reads the committed default, never a pin')
        with open(os.path.join(root, 'ps', 'MODEL-AUTHORITY-CHANGES.jsonl'), 'w') as fh:
            fh.write('')
        r = self.basis(d, campaign_record=rec)
        self.assertEqual(r['result'], 'FAIL', 'evaluator state exists: the committed default cannot be the campaign\'s')
        self.assertIn('evaluator', r['detail'])

    def test_rule_evidence_needs_no_campaign_record(self):
        v = self.gov().evaluate(mk(kind='restart'))
        self.assertEqual(self.basis_rule(v)['result'], 'PASS')

    def test_models_never_trigger_a_high_action(self):
        """A policy that makes restart HIGH: model authority no longer suffices (and the approval flow is not reached)."""
        self.edit_policy(lambda doc: doc['actions']['restart'].update(tier='HIGH'))
        rec, pin, sha = self.campaign()
        d = on_model_authority(mk(kind='restart'), sha)
        v = self.gov(campaign_record=rec, authority_file=pin).evaluate(d)
        self.assertIn('never', self.refused(v, 'ACTION_BASIS')['detail'])
        self.assertIsNone(v.get('approval_request'))

    def test_no_bundle_means_no_basis(self):
        d = {k: v for k, v in copy.deepcopy(mk(kind='restart')).items() if k != 'seal'}
        d['explanation'].pop('bundle')
        self.assertIn('no explanation.bundle', self.refused(self.gov().evaluate(oc.seal(d)), 'ACTION_BASIS')['detail'])

    def test_an_escalation_needs_no_basis(self):
        self.assertEqual(self.basis_rule(self.gov().evaluate(mk(kind='escalate', target='oncall', services=0, pods=0)))['result'],
                         'NOT_APPLICABLE')


class Modes(Base):
    def test_observe_policy_records_and_never_executes(self):
        self.edit_policy(lambda doc: doc.update(mode='observe'))
        out = self.gov().govern(mk())
        self.assertEqual((out['verdict']['effective_mode'], out['connector']['final_outcome']), ('OBSERVE', 'RECORDED_OBSERVE_ONLY'))

    def test_the_mode_override_and_an_unusable_override(self):
        out = self.gov(env={'ODYS_REMEDIATION_MODE': 'observe'}).govern(mk())
        self.assertEqual(out['verdict']['effective_mode'], 'OBSERVE')
        v = self.gov(env={'ODYS_REMEDIATION_MODE': 'live'}, state='s2').evaluate(mk())
        self.refused(v, 'POLICY_VALID')

    def test_an_observe_decision_stays_observe(self):
        self.assertEqual(self.gov().govern(mk(mode='OBSERVE'))['verdict']['effective_mode'], 'OBSERVE')

    def test_a_decision_never_asks_for_execution(self):
        d = mk()
        d['mode'] = 'AUTO_RECOVER'
        v = self.gov().govern(oc.seal(d))
        self.assertIn('the remediation policy decides', self.refused(v['verdict'], 'MODE_ALLOWED')['detail'])
        self.assertIsNone(v['connector'])

    def test_a_request_above_shadow_needs_a_verified_live_authority(self):
        d = mk()
        g = self.gov()
        with self.assertRaises(gv.GovernanceRefused):
            gv.brain_request(d, gv.selected_action(d), 'AUTO_RECOVER', self.clock(), g.cfg, pol.load(self.policy_path))
        v = g.evaluate(d)
        forged = dict(v, connector_request=dict(v['connector_request'], requested_mode='AUTO_RECOVER'))
        with self.assertRaises(gv.GovernanceRefused):
            g.submit(forged)

    def test_the_governance_config_holds_no_limits_or_mode(self):
        for extra in ({'mode': 'SHADOW'}, {'token_buckets': {}}, {'cooldown_s': 0}, {'approval': {'approvers': ['x']}}):
            with self.assertRaises(gv.GovernanceRefused):
                gv.Governor(os.path.join(self.d, 'x'), dict(gv.DEFAULT_CONFIG, **extra), clock=self.clock)

    def test_module_never_reads_wall_clock_or_builds_executors(self):
        src = rd(os.path.join(REPO, 'factory', 'governance.py'))
        for s in ('time.time', 'KubectlRemediationExecutor', 'FakeExecutor', 'executor_from_config'):
            self.assertNotIn(s, src)


class Buckets(Base):
    CFG = {'capacity': 2, 'refill_tokens': 1, 'refill_interval_s': 100}

    def test_refill_is_integer_and_deterministic(self):
        s = {'tokens': 0, 'last_ts': 1000.0}
        self.assertEqual(gv.bucket_refill(s, self.CFG, 1099.999), (0, 1000.0))
        self.assertEqual(gv.bucket_refill(s, self.CFG, 1100.0), (1, 1100.0))
        self.assertEqual(gv.bucket_refill(s, self.CFG, 1250.0), (2, 1250.0))   # capped: no banked time
        self.assertEqual(gv.bucket_refill(s, self.CFG, 900.0), (0, 1000.0))    # clock went backwards: nothing
        self.assertEqual(gv.bucket_refill(None, self.CFG, 5.0), (2, 5.0))

    def one_restart_per_300s(self, doc):
        doc['actions']['restart']['token_bucket'] = {'capacity': 1, 'refill_tokens': 1, 'refill_interval_s': 300}
        doc['global'].update(dedup_window_s=1, decision_ttl_s=86400)

    def test_the_action_bucket_empties_and_refills(self):
        self.edit_policy(self.one_restart_per_300s, cooldown=0)
        g = self.gov()
        self.assertEqual(g.evaluate(mk(did='dec-a', target='deployment/a'))['result'], 'ALLOWED')
        self.clock.t += 299
        self.assertIn('empty', self.refused(g.evaluate(mk(did='dec-b', target='deployment/b')), 'TOKEN_BUCKET_ACTION')['detail'])
        self.clock.t += 1
        self.assertEqual(g.evaluate(mk(did='dec-c', target='deployment/c'))['result'], 'ALLOWED')

    def test_the_global_bucket(self):
        self.edit_policy(lambda doc: doc['global'].update(token_bucket={'capacity': 1, 'refill_tokens': 1, 'refill_interval_s': 3600}))
        g = self.gov()
        g.evaluate(mk(did='dec-a', kind='escalate', target='svc-001'))
        self.refused(g.evaluate(mk(did='dec-b', kind='restart', target='deployment/x', incident='inc-2')), 'TOKEN_BUCKET_GLOBAL')

    def test_state_survives_reopen(self):
        self.edit_policy(self.one_restart_per_300s, cooldown=0)
        g = self.gov()
        g.evaluate(mk(did='dec-a', target='deployment/a'))
        g.close()
        self.govs.remove(g)
        self.refused(self.gov().evaluate(mk(did='dec-b', target='deployment/b')), 'TOKEN_BUCKET_ACTION')


class Approvals(Base):
    def rollback(self, g, did='dec-r', target='deployment/svc-001', incident='inc-1'):
        return g.evaluate(mk(kind='rollback', did=did, target=target, incident=incident))

    def cli(self, *args):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            rc = gv.main(list(args))
        return rc, out.getvalue(), err.getvalue()

    def test_the_cli_refuses_a_relative_or_foreign_approvals_root(self):
        with mock.patch.dict(os.environ, {appr.ROOT_ENV: 'relative/approvals'}):
            rc, _, err = self.cli('pending')
        self.assertEqual(rc, 3)
        self.assertIn('not an absolute path', err)
        g = self.gov()
        h = self.rollback(g)['decision_hash']
        os.chmod(g.approvals.root, 0o770)
        try:
            with mock.patch.object(eng, 'now', lambda: self.clock()):
                for args in (('pending',), ('approve', h)):
                    rc, _, err = self.cli(*args)
                    self.assertEqual(rc, 3, args)
                    self.assertIn(appr.UNAVAILABLE, err)
        finally:
            os.chmod(g.approvals.root, 0o700)

    def test_a_high_action_opens_one_request_and_an_approval_of_its_hash_admits_it(self):
        g = self.gov()
        v = self.rollback(g)
        r = self.refused(v, 'APPROVAL_REQUIRED')
        h = v['decision_hash']
        self.assertIn('./odys approve %s' % h, r['detail'])
        self.assertEqual((v['approval_request']['new'], v['approval_request']['status']), (True, 'PENDING_APPROVAL'))
        self.assertFalse(self.rollback(g, did='dec-r2')['approval_request']['new'])  # asked again: the same open request
        with mock.patch.object(eng, 'now', lambda: self.clock()):
            rc, out, _ = self.cli('pending')
        self.assertEqual((rc, [p['decision_hash'] for p in json.loads(out)['pending']]), (0, [h]))
        with mock.patch.object(eng, 'now', lambda: self.clock()):
            rc, out, err = self.cli('approve', h, '--reason', 'restores the previous image')
        self.assertEqual(rc, 0, err)
        rec = json.loads(out)
        self.assertEqual((rec['approver'], rec['approver_kind'], rec['decision_hash']), (appr.local_user(), 'local_user', h))
        v = self.rollback(g, did='dec-r3')
        self.assertEqual(v['result'], 'ALLOWED', v['refusals'])
        ap = next(r for r in v['rules'] if r['rule'] == 'APPROVAL_REQUIRED')
        self.assertEqual((ap['values']['approver'], ap['values']['decision_hash']), (appr.local_user(), h))
        self.assertEqual(v['approval_sha256'], appr.Approvals(g.approvals.root).history(h)[0]['decision_sha256'])

    def test_an_approval_of_another_hash_does_not_authorize_this_one(self):
        g = self.gov()
        other = self.rollback(g, did='dec-o', target='deployment/svc-002', incident='inc-o')
        g.approvals.approve(other['decision_hash'], self.clock())
        v = self.rollback(g)
        self.refused(v, 'APPROVAL_REQUIRED')
        self.assertNotEqual(v['decision_hash'], other['decision_hash'])

    def test_an_expired_approval_cannot_be_used(self):
        self.edit_policy(lambda doc: doc['global'].update(decision_ttl_s=86400))
        g = self.gov()
        h = self.rollback(g)['decision_hash']
        g.approvals.approve(h, self.clock())
        self.clock.t += 901  # the rollback ttl_s
        v = self.rollback(g, did='dec-late', incident='inc-1')
        self.assertEqual(v['result'], 'REFUSED')
        self.assertEqual((v['approval_request']['round'], v['approval_request']['status']), (2, 'PENDING_APPROVAL'))

    def test_a_denial_stands_for_the_proposal(self):
        g = self.gov()
        h = self.rollback(g)['decision_hash']
        with mock.patch.object(eng, 'now', lambda: self.clock()):
            self.assertEqual(self.cli('deny', h, '--reason', 'not now')[0], 0)
        v = self.rollback(g, did='dec-r2')
        self.assertIn('DENIED', self.refused(v, 'APPROVAL_REQUIRED')['detail'])
        self.assertEqual(v['approval_request']['status'], 'DENIED')

    def test_the_cli_refuses_what_it_cannot_answer(self):
        self.assertEqual(self.cli('approve', 'not-a-hash')[0], 3)
        self.assertIn('nothing is pending', self.cli('approve', 'a' * 64)[2])

    def test_approve_high_auto_records_campaign_configuration_and_its_source(self):
        # the explicit run flag is the only source of approve_high auto
        source = '--approve-high flag'
        g = self.gov(state='opt', approve_high='auto')
        v = self.rollback(g, target='deployment/svc-opt')
        self.assertEqual(v['result'], 'ALLOWED', v['refusals'])
        self.assertEqual((v['approval_request']['status'], v['approval_request']['source']), ('AUTO_APPROVED', source))
        [rnd] = g.approvals.history(v['decision_hash'])
        self.assertEqual((rnd['decision']['approver'], rnd['decision']['approver_kind'], rnd['decision']['reason'],
                          rnd['decision']['source'], rnd['decision']['decision_hash']),
                         ('campaign configuration', 'campaign_configuration',
                          'auto-approved by campaign configuration (source: %s)' % source, source, v['decision_hash']))
        rule = next(r for r in v['rules'] if r['rule'] == 'APPROVAL_REQUIRED')
        self.assertEqual((rule['values']['approve_high'], rule['values']['approve_high_source']), ('auto', source))

    def test_approve_high_auto_in_the_environment_changes_nothing(self):
        g = self.gov(env={'ODYS_APPROVE_HIGH': 'auto'}, state='env')
        v = self.rollback(g, target='deployment/svc-env')
        self.assertEqual(v['approval_request']['status'], 'PENDING_APPROVAL')
        [rnd] = g.approvals.history(v['decision_hash'])
        self.assertIsNone(rnd['decision'], 'no auto-approval record from the environment')
        rule = next(r for r in v['rules'] if r['rule'] == 'APPROVAL_REQUIRED')
        self.assertEqual(rule['values']['approve_high'], 'manual')

    def test_a_policy_carrying_approve_high_is_refused(self):
        self.edit_policy(lambda doc: doc.update(approve_high='auto'))
        v = self.rollback(self.gov(state='pol'), target='deployment/svc-pol')
        self.assertEqual(v['result'], 'REFUSED')
        self.assertIn('approve_high is not a policy setting', json.dumps(v['refusals']))
        self.assertNotEqual((v.get('approval_request') or {}).get('status'), 'AUTO_APPROVED')

    def test_observe_mode_writes_the_request_and_never_an_auto_approval(self):
        for kw, env, state in (({'approve_high': 'auto'}, {'ODYS_REMEDIATION_MODE': 'observe'}, 'o1'),
                               ({}, {'ODYS_APPROVE_HIGH': 'auto', 'ODYS_REMEDIATION_MODE': 'observe'}, 'o2')):
            g = self.gov(env=env, state=state, **kw)
            v = self.rollback(g, target='deployment/svc-%s' % state)
            self.assertEqual(v['approval_request']['status'], 'PENDING_APPROVAL')
            [rnd] = g.approvals.history(v['decision_hash'])
            self.assertIsNone(rnd['decision'], 'observe: only the pending request, no auto-approval record')
            self.assertEqual([p['decision_hash'] for p in g.approvals.pending(self.clock())].count(v['decision_hash']), 1)
        with self.assertRaises(gv.GovernanceRefused):
            self.gov(state='bad', approve_high='always')


class Ledger(Base):
    def test_hash_chain_verifies_and_tamper_is_refused(self):
        g = self.gov()
        g.govern(mk())
        g.evaluate(mk(kind='rollback', did='dec-r', incident='inc-r'))
        g.close()
        self.govs.remove(g)
        path = os.path.join(self.d, 'state', gv.LEDGER)
        self.assertTrue(eng.verify_audit(path)['ok'])
        lines = rd(path).splitlines()
        e = json.loads(lines[0])
        e['verdict']['result'] = 'REFUSED'
        lines[0] = json.dumps(e, sort_keys=True)
        tc.wt(path, '\n'.join(lines) + '\n')
        with self.assertRaises(gv.GovernanceRefused):
            self.gov()

    def test_every_decision_verdict_and_action_is_appended_to_the_learning_store(self):
        g = self.gov()
        g.govern(mk())
        g.govern(mk(kind='rollback', did='dec-r', incident='inc-r'))
        kinds = [e['kind'] for e in g.learning.entries()]
        self.assertEqual(kinds, ['DECISION', 'VERDICT', 'ACTION', 'DECISION', 'VERDICT'])
        act = g.learning.entries('action')[0]['record']
        self.assertEqual((act['mode'], act['executed']), ('SHADOW', False))
        path = os.path.join(self.d, 'state', learning.STORE)
        self.assertTrue(eng.verify_audit(path)['ok'])
        with self.assertRaises(learning.LearningRefused):
            g.learning.append('rumour', 0, {})

    def test_single_writer_flock(self):
        self.gov()
        with self.assertRaises(gv.GovernanceRefused):
            gv.Governor(os.path.join(self.d, 'state'), None, clock=self.clock)
        code = ('import fcntl,sys\nf=open(sys.argv[1],"a")\ntry:\n fcntl.flock(f,fcntl.LOCK_EX|fcntl.LOCK_NB)\nexcept OSError:\n'
                ' sys.exit(7)\nsys.exit(0)\n')
        p = subprocess.run([sys.executable, '-I', '-c', code, os.path.join(self.d, 'state', gv.LOCK)])
        self.assertEqual(p.returncode, 7)

    def test_clock_is_required(self):
        with self.assertRaises(gv.GovernanceRefused):
            gv.Governor(os.path.join(self.d, 'state2'), None)


# ------------------------------------------------------------------------------------------------ governed live path
NS = 'arena-shop'
OBS = {}  # decision content sha256 -> the exact bytes of the sealed BrainView it binds (test fixture)
LANE = {'root': None}


def brainview(end, workload='checkout'):
    v = {'schema_version': 'arena.brainview.v1', 'window': {'start': schemas.iso(int(gv.ts(end)) - 600), 'end': end},
         'completeness': {}, 'logs': [], 'metrics': [], 'traces': [],
         'kubernetes': {'pods': [], 'events': [], 'deployments': [{'observed_at': end, 'workload': workload, 'ready_replicas': 1,
                                                                   'available_replicas': 1, 'updated_replicas': 1,
                                                                   'unavailable_replicas': 0}]}}
    return json.dumps(v, sort_keys=True).encode()


def lane_write(root, episode, raw):
    """Append raw as the next view of <root>/<episode> exactly as the Arena live lane does (test fixture)."""
    ep = os.path.join(root, episode)
    os.makedirs(ep, mode=0o750, exist_ok=True)
    idx = os.path.join(ep, 'LIVE-INDEX.jsonl')
    lines = [json.loads(x) for x in rd(idx).splitlines()] if os.path.exists(idx) else []
    sha = hashlib.sha256(raw).hexdigest()
    if any(x['sha256'] == sha for x in lines):
        return ep
    seq = len(lines) + 1
    name = 'live-%04d.brainview.json' % seq
    w = json.loads(raw.decode())['window']
    with open(os.path.join(ep, name), 'xb') as f:
        f.write(raw)
    os.chmod(os.path.join(ep, name), 0o444)
    with open(idx, 'a') as f:
        f.write(json.dumps({'seq': seq, 'window': {'start': w['start'], 'end': w['end']}, 'file': name, 'sha256': sha}) + '\n')
    os.chmod(idx, 0o640)
    return ep


def obs(d):
    return lane_write(LANE['root'], str(d['incident']['episode_ref']), OBS[d['seal']['content_sha256']])


def live_pair(kind='restart', target='deployment/checkout', did='dec-live-0001', incident='inc-live-1', episode='shop',
              data_state='LIVE', params=None, key=False):
    """key: the selected action carries its revision-2 idempotency_key (the Brain's action_key: the same for every decision
    of the incident that proposes this action)."""
    t = copy.deepcopy(TRACE)
    t.update(decision_id=did, incident_id=incident, data_state=data_state)
    t = oc.seal(t)
    d = mk(kind=kind, target=target, incident=incident, did=did, params=params)
    if key:
        d['candidate_actions'][0]['idempotency_key'] = oc.action_key(incident, kind, target)
    d['data_state'] = data_state
    d['incident']['episode_ref'] = episode
    d['investigation']['trace_sha256'] = t['seal']['content_sha256']
    raw = brainview(d['decided_at'], workload=target.split('/')[-1])
    d['inputs']['brainview_sha256'] = hashlib.sha256(raw).hexdigest()
    d = oc.seal(d)
    OBS[d['seal']['content_sha256']] = raw
    return d, t


class CountingFactory:
    def __init__(self, executor):
        self.executor, self.calls = executor, 0

    def __call__(self, cfg, escalation_dir):
        self.calls += 1
        return self.executor


class CrashingExecutor:
    calls = 0

    def execute(self, op, decision_id, timeout_s, **kw):
        CrashingExecutor.calls += 1
        raise RuntimeError('simulated crash during execution')


class LiveBase(Base):
    def setUp(self):
        super().setUp()
        self.op = os.path.join(self.d, 'connector')
        os.makedirs(self.op)
        self.fake = ex.FakeExecutor(os.path.join(self.op, 'escalations'), clock=self.clock)
        self.factory = CountingFactory(self.fake)
        self.locks = {}
        self.cluster = ex.FakeClusterView({NS: copy.deepcopy(tc.OWNED)},
                                          {NS + '/deployment/checkout': tc.wl(), NS + '/deployment/cart': tc.wl(3)})
        self.env_path = os.path.join(self.op, 'ENV.json')
        tc.wj(self.env_path, tc.env(now=int(self.clock())))
        self.kubeconfig = os.path.join(self.op, 'kubeconfig')
        tc.wt(self.kubeconfig, tc.token_kubeconfig(iat=T_DEC))  # test fixture (the executor's token kubeconfig), no cluster
        os.chmod(self.kubeconfig, 0o600)
        self.kubectl_bin = os.path.join(self.op, 'kubectl')  # test fixture: pinned by sha256, never run (FakeExecutor)
        tc.wt(self.kubectl_bin, '#!/bin/sh\nexit 99\n')
        os.chmod(self.kubectl_bin, 0o755)
        self.lane = os.path.join(self.d, 'lane')
        os.makedirs(self.lane)
        os.chmod(self.lane, 0o750)
        LANE['root'] = self.lane
        self.approvals_dir = self.approvals_root
        self.cfg_path = os.path.join(self.op, 'connector.json')
        self.write_connector_cfg()

    def write_connector_cfg(self, **over):
        if os.path.exists(self.cfg_path):
            os.chmod(self.cfg_path, 0o600)
        c = {'schema': eng.CONFIG_SCHEMA, 'principal': 'odys-brain', 'policy_path': self.policy_path,
             'environment_path': self.env_path,
             'executor': {'kind': 'kubectl', 'context': 'kind-test-fixture', 'kubeconfig': self.kubeconfig,
                          'kubeconfig_sha256': common.sha256_file(self.kubeconfig), 'kubectl': self.kubectl_bin,
                          'kubectl_sha256': common.sha256_file(self.kubectl_bin)},
             'factory_store': os.path.join(self.op, 'factory-store')}
        c.update(over)
        if c.get('factory_store'):
            os.makedirs(c['factory_store'], mode=0o700, exist_ok=True)   # a real store exists: its ACTION.lock lives there
        tc.wj(self.cfg_path, c)
        os.chmod(self.cfg_path, 0o600)

    def binding(self, factory=None):
        conflicts = eng.Conflicts(v1_lock='/fixture/v1/WRITER.lock', v2_lock='/fixture/v2/WRITER.lock',
                                  v2_store=os.path.join(self.op, 'v2store'), lock_holders=lambda p: self.locks.get(p, []))
        return gv.ConnectorBinding(os.path.join(self.op, 'state'), self.cfg_path, cluster=self.cluster,
                                   executor_factory=factory or self.factory, measure=lambda req, plan, xr: None,
                                   conflicts=conflicts)

    def live_gov(self, factory=None, env=None, **kw):
        cfg = dict(copy.deepcopy(gv.DEFAULT_CONFIG), policy_path=self.policy_path,
                   live={'lane_root': self.lane, 'max_evidence_age_s': 300})
        g = gv.Governor(os.path.join(self.d, 'state'), cfg, clock=self.clock, connector=self.binding(factory),
                        env=dict({appr.ROOT_ENV: self.approvals_root}, **(env or {})), **kw)
        self.govs.append(g)
        return g

    def connector_audit(self):
        p = os.path.join(self.op, 'state', 'AUDIT.jsonl')
        self.assertTrue(eng.verify_audit(p)['ok'])
        return [json.loads(x) for x in rd(p).splitlines()]

    def ledger(self, g):
        return [json.loads(x) for x in rd(os.path.join(g.state_dir, gv.LEDGER)).splitlines()]

    def no_ops(self):
        self.assertEqual(self.fake.ops, [], 'the simulated executor received an operation')


class GovernedLive(LiveBase):
    def test_a_low_action_executes_once_through_the_connector_with_a_bound_receipt(self):
        d, t = live_pair()
        g = self.live_gov()
        out = g.govern(d, trace=t, live_dir=obs(d))
        v, c = out['verdict'], out['connector']
        self.assertEqual((v['result'], v['effective_mode']), ('ALLOWED', 'AUTO_RECOVER'), v['refusals'])
        la = v['live_authority']
        self.assertEqual((la['connector_config_sha256'], la['trace_sha256'], la['namespace']),
                         (common.sha256_file(self.cfg_path), t['seal']['content_sha256'], NS))
        self.assertEqual(self.fake.ops, [{'op': 'rollout_restart', 'kind': 'deployment', 'name': 'checkout', 'namespace': NS}])
        audit = self.connector_audit()
        checks = {x['check']: x['ok'] for x in next(e for e in audit if e['kind'] == 'CHECKS')['checks']}
        for n in ('POLICY_VALID', 'WORLD_NAMESPACE', 'EFFECT_OBSERVED', 'ONE_ACTION_PER_EPISODE', 'NAMESPACE_OWNED',
                  'FACTORY_WRITER_LOCK_FREE', 'BLAST_RADIUS', 'NO_ROLLOUT_IN_PROGRESS'):
            self.assertTrue(checks[n], n)
        self.assertEqual((c['mode'], c['status'], c['final_outcome'], c['executed']), ('AUTO_RECOVER', 'ACCEPTED',
                                                                                    'PENDING_MEASUREMENT', True))
        done = next(e for e in audit if e['kind'] == 'EXECUTION')
        self.assertEqual(c['execution_receipt']['audit'], {'seq': done['seq'], 'sha256': done['sha256']})
        pre = os.path.join(self.op, 'state', 'interventions', 'gov:dec-live-0001'.replace(':', '_'), ex.PRE_INTERVENTION)
        self.assertEqual(common.read_json(pre)['authority']['tier'], 'LOW')
        [led] = [e for e in self.ledger(g) if e['kind'] == 'CONNECTOR']
        self.assertEqual((led['verdict_ref'], led['connector']), (v['ledger'], c))
        act = g.learning.entries('action')[-1]['record']
        self.assertEqual((act['executed'], act['execution_receipt_sha256']), (True, c['execution_receipt']['sha256']))

    def test_repeated_submission_does_not_execute_twice(self):
        d, t = live_pair()
        g = self.live_gov()
        g.govern(d, trace=t, live_dir=obs(d))
        self.assertTrue(g.govern(d, trace=t, live_dir=obs(d))['verdict'].get('idempotent_replay'))
        self.assertEqual(len(self.fake.ops), 1)

    def test_observe_never_executes(self):
        self.edit_policy(lambda doc: doc.update(mode='observe'))
        d, t = live_pair()
        out = self.live_gov().govern(d, trace=t, live_dir=obs(d))
        self.assertEqual(out['verdict']['effective_mode'], 'OBSERVE')
        self.assertEqual(out['connector']['final_outcome'], 'RECORDED_OBSERVE_ONLY')
        self.no_ops()
        self.assertEqual(self.live_gov_env_observe()['verdict']['effective_mode'], 'OBSERVE')
        self.no_ops()

    def live_gov_env_observe(self):
        self.edit_policy()
        d, t = live_pair(did='dec-live-0002', incident='inc-live-2')
        for g in self.govs:
            g.close()
        self.govs.clear()
        return self.live_gov(env={'ODYS_REMEDIATION_MODE': 'observe'}).govern(d, trace=t, live_dir=obs(d))

    def test_synthetic_and_replay_records_never_act(self):
        for i, state in enumerate(('SYNTHETIC', 'REPLAY')):
            d, t = live_pair(data_state=state, did='dec-syn-%04d' % i, incident='inc-syn-%d' % i)
            out = self.live_gov().govern(d, trace=t, live_dir=obs(d))
            self.assertNotEqual(out['verdict']['effective_mode'], 'AUTO_RECOVER')
            self.govs.pop().close()
        self.no_ops()

    def test_a_high_action_waits_for_the_approval_of_its_hash_then_executes(self):
        d, t = live_pair(kind='rollback')
        g = self.live_gov()
        v = g.govern(d, trace=t, live_dir=obs(d))['verdict']
        self.refused(v, 'APPROVAL_REQUIRED')
        self.no_ops()
        self.assertEqual(g.approvals.root, os.path.realpath(self.approvals_dir))  # the connector's approvals: one record
        appr.Approvals(self.approvals_dir).approve(v['decision_hash'], self.clock())   # `./odys approve <hash>`
        out = g.govern(d, trace=t, live_dir=obs(d))
        self.assertEqual((out['verdict']['result'], out['connector']['executed']), ('ALLOWED', True), out['verdict']['refusals'])
        self.assertEqual(self.fake.ops[-1]['op'], 'rollout_undo')
        pre = common.read_json(os.path.join(self.op, 'state', 'interventions', 'gov_dec-live-0001', ex.PRE_INTERVENTION))
        self.assertEqual((pre['authority']['decision_hash'], pre['authority']['approval']['approver_kind']),
                         (v['decision_hash'], 'local_user'))

    def test_one_approvals_root_round_trip_request_pending_approve_execute_once(self):
        # governance, `pending`/`approve` (the CLI, no flag: the one root ODYS_APPROVALS_DIR) and the Engine read one place
        d, t = live_pair(kind='rollback')
        g = self.live_gov()
        v = g.govern(d, trace=t, live_dir=obs(d))['verdict']
        self.refused(v, 'APPROVAL_REQUIRED')
        h = v['decision_hash']
        self.assertEqual(g.approvals.root, self.approvals_root)

        def cli(*args):
            out, err = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err), mock.patch.object(eng, 'now', self.clock):
                return gv.main(list(args)), out.getvalue(), err.getvalue()
        rc, out, _ = cli('approvals-root')
        self.assertEqual((rc, out.strip()), (0, self.approvals_root))
        rc, out, _ = cli('pending')
        self.assertEqual((rc, json.loads(out)['approvals_dir'], [p['decision_hash'] for p in json.loads(out)['pending']]),
                         (0, self.approvals_root, [h]), 'pending lists the request governance wrote')
        rc, out, err = cli('approve', h, '--reason', 'roll back the bad image')
        self.assertEqual(rc, 0, err)
        self.assertEqual((json.loads(out)['approver'], json.loads(out)['decision_hash']), (appr.local_user(), h))
        _, approval = appr.Approvals(self.approvals_root).check(h, self.clock())
        out = g.govern(d, trace=t, live_dir=obs(d))
        self.assertEqual((out['verdict']['result'], out['connector']['executed']), ('ALLOWED', True), out['verdict']['refusals'])
        self.assertEqual([o['op'] for o in self.fake.ops], ['rollout_undo'], 'the Engine executed once')
        started = [e for e in self.connector_audit() if e['kind'] == 'EXECUTION_STARTED']
        self.assertEqual([e['approval_sha256'] for e in started], [approval['sha256']])
        self.assertEqual(json.loads(cli('pending')[1])['pending'], [])
        # a second use of the same approval: refused by governance and by the Engine's own check
        d2, t2 = live_pair(kind='rollback', did='dec-live-0002')
        self.clock.t += 1
        v2 = g.evaluate(d2, t2, live_dir=obs(d2))
        self.assertEqual((v2['decision_hash'], v2['result']), (h, 'REFUSED'))
        self.assertIn('used', ' '.join(appr.Approvals(self.approvals_root).check(h, self.clock(), {approval['sha256']})[0]))
        self.assertEqual(len(self.fake.ops), 1, 'never a second execution')

    def test_approve_high_auto_executes_a_high_action_recorded_as_campaign_configuration(self):
        d, t = live_pair(kind='rollback')
        out = self.live_gov(approve_high='auto').govern(d, trace=t, live_dir=obs(d))
        self.assertEqual(out['connector']['executed'], True, out['verdict']['refusals'])
        pre = common.read_json(os.path.join(self.op, 'state', 'interventions', 'gov_dec-live-0001', ex.PRE_INTERVENTION))
        self.assertEqual((pre['authority']['approval']['approver'], pre['authority']['approval']['source']),
                         (appr.CAMPAIGN, '--approve-high flag'), 'the intervention record names where the auto-approval came from')

    def test_stale_or_foreign_evidence_never_executes(self):
        d, t = live_pair()
        g = self.live_gov()
        self.clock.t += 400
        v = g.evaluate(d, t, live_dir=obs(d))
        self.assertIn('stale', self.refused(v, 'LIVE_AUTHORITY')['detail'])
        self.clock.t -= 400
        d2, t2 = live_pair(did='dec-live-0002', incident='inc-live-2')
        v = g.evaluate(d2, t2, live_dir=os.path.join(self.d, 'elsewhere', 'shop'))
        self.assertIn('lane root', self.refused(v, 'LIVE_AUTHORITY')['detail'])
        self.no_ops()

    def test_a_forged_or_elevated_verdict_is_refused(self):
        d, t = live_pair()
        g = self.live_gov()
        self.edit_policy(lambda doc: doc.update(mode='observe'))
        v = g.evaluate(d, t, live_dir=obs(d))
        forged = dict(v, effective_mode='AUTO_RECOVER', live_authority={'verified': True},
                      connector_request=dict(v['connector_request'], requested_mode='AUTO_RECOVER'))
        with self.assertRaises(gv.GovernanceRefused):
            g.submit(forged)
        self.no_ops()

    def test_a_connector_config_changed_after_the_binding_never_executes(self):
        d, t = live_pair()
        g = self.live_gov()
        self.write_connector_cfg(principal='odys-brain', factory_store=os.path.join(self.op, 'other-store'))
        self.refused(g.evaluate(d, t, live_dir=obs(d)), 'LIVE_AUTHORITY')
        self.no_ops()

    def test_the_connector_rechecks_stop_ownership_and_the_one_action_cap(self):
        def edit(doc):  # governance lets every attempt through: the connector must stop them itself
            doc['actions']['restart']['token_bucket']['capacity'] = 10
            doc['global']['blast_radius'].update(max_services=10, max_pods=20)
        self.edit_policy(edit, cooldown=0)
        g = self.live_gov()
        os.makedirs(os.path.join(self.op, 'factory-store'), exist_ok=True)
        tc.wt(os.path.join(self.op, 'factory-store', 'STOP'), 'stop\n')
        d, t = live_pair()
        self.assertIn('OPERATOR_STOP', g.govern(d, trace=t, live_dir=obs(d))['connector']['reasons'])
        os.unlink(os.path.join(self.op, 'factory-store', 'STOP'))
        self.cluster.namespaces[NS]['labels'] = {}
        d, t = live_pair(did='dec-live-0002', incident='inc-live-2')
        self.assertIn('NAMESPACE_OWNED', g.govern(d, trace=t, live_dir=obs(d))['connector']['reasons'])
        self.cluster.namespaces[NS] = copy.deepcopy(tc.OWNED)
        d, t = live_pair(did='dec-live-0003', incident='inc-live-3')
        self.assertTrue(g.govern(d, trace=t, live_dir=obs(d))['connector']['executed'])
        d, t = live_pair(did='dec-live-0004', incident='inc-live-4', target='deployment/cart')
        self.assertIn('ONE_ACTION_PER_EPISODE', g.govern(d, trace=t, live_dir=obs(d))['connector']['reasons'])
        self.assertEqual(len(self.fake.ops), 1)

    def test_an_effect_not_yet_observed_is_refused_before_the_connector_and_never_poisons_the_action(self):
        # The Engine BLOCKs an action whose effect was observed less than min_effect_observed_s ago and then answers every
        # later request with the same idempotency key from that stored answer: governance holds it back (REFUSED, nothing
        # consumed, nothing submitted) so the same action of a later decision of the incident still executes once.
        def young(did, age):
            d, t = live_pair(did=did)
            raw = OBS[d['seal']['content_sha256']]
            u = {k: v for k, v in d.items() if k != 'seal'}
            u['incident'] = dict(u['incident'], opened_at=schemas.iso(int(gv.ts(d['decided_at'])) - age))
            d = oc.seal(u)
            OBS[d['seal']['content_sha256']] = raw
            return d, t
        g = self.live_gov()
        d, t = young('dec-live-0001', 10)
        out = g.govern(d, trace=t, live_dir=obs(d))
        r = self.refused(out['verdict'], 'EFFECT_OBSERVED')
        self.assertEqual((r['values']['min_effect_observed_s'], r['values']['age_s']), (90, 15.0))
        self.assertEqual([x['rule'] for x in out['verdict']['refusals']], ['EFFECT_OBSERVED'])
        self.assertIsNone(out['connector'])
        self.assertEqual(self.connector_audit() if os.path.exists(os.path.join(self.op, 'state', 'AUDIT.jsonl')) else [], [])
        self.assertEqual(g.buckets, {}, 'a refused verdict consumes no token')
        self.clock.t += 80
        d2, t2 = young('dec-live-0002', 10 + 80)
        out = g.govern(d2, trace=t2, live_dir=obs(d2))
        self.assertEqual((out['verdict']['result'], out['connector']['executed']), ('ALLOWED', True), out['verdict']['refusals'])
        self.assertEqual(len(self.fake.ops), 1)
        # escalate is a notification: never held (the Engine does not weigh the effect for it either)
        d3, t3 = live_pair(kind='escalate', did='dec-live-0003', incident='inc-live-3')
        rules = {x['rule']: x['result'] for x in g.evaluate(d3, t3, live_dir=obs(d3))['rules']}
        self.assertEqual(rules['EFFECT_OBSERVED'], 'NOT_APPLICABLE')

    def test_a_brain_opened_at_with_milliseconds_reaches_the_connector_rounded_up(self):
        # the Brain writes millisecond instants; the request schema takes whole seconds. The effect instant is rounded UP
        # (never earlier than observed), so the connector still weighs it instead of finding no effect at all
        d = mk()
        u = {k: v for k, v in d.items() if k != 'seal'}
        u['incident'] = dict(u['incident'], opened_at='2026-11-14T10:11:15.250Z')
        v = self.gov().evaluate(oc.seal(u))
        self.assertEqual(v['connector_request']['effect_observed_at'], '2026-11-14T10:11:16Z')
        self.assertEqual(gv.effect_observed_at({'incident': {'opened_at': '2026-11-14T10:11:15Z'}}), '2026-11-14T10:11:15Z')
        self.assertIsNone(gv.effect_observed_at({'incident': {'opened_at': 'later'}}))

    def test_without_a_connector_binding_the_effect_is_not_governance_s(self):
        d = mk()
        u = {k: v for k, v in d.items() if k != 'seal'}
        u['incident'] = dict(u['incident'], opened_at=d['decided_at'])
        rules = [x['rule'] for x in self.gov().evaluate(oc.seal(u))['rules']]
        self.assertNotIn('EFFECT_OBSERVED', rules)

    def test_an_indeterminate_execution_is_never_retried(self):
        d, t = live_pair()
        g = self.live_gov(factory=CountingFactory(CrashingExecutor()))
        before = CrashingExecutor.calls
        c = g.govern(d, trace=t, live_dir=obs(d))['connector']
        self.assertEqual(c['final_outcome'], 'EXECUTION_INDETERMINATE')
        g.govern(d, trace=t, live_dir=obs(d))
        self.assertEqual(CrashingExecutor.calls - before, 1)

    def test_a_lost_connector_record_is_reconciled_and_never_resubmitted(self):
        d, t = live_pair()
        g = self.live_gov()
        real = g.ledger.append

        def dies(k, *a, **kw):
            if k == 'CONNECTOR':
                raise SystemExit('simulated process death')
            return real(k, *a, **kw)
        with mock.patch.object(g.ledger, 'append', dies), self.assertRaises(SystemExit):
            g.govern(d, trace=t, live_dir=obs(d))
        g.close()
        self.govs.remove(g)
        g = self.live_gov()
        c = g.govern(d, trace=t, live_dir=obs(d))['connector']
        self.assertEqual((c['executed'], c['final_outcome']), (True, 'PENDING_MEASUREMENT'))
        self.assertIs(self.ledger(g)[-1]['reconciled_from_connector_audit'], True)
        self.assertEqual(len(self.fake.ops), 1)

    def test_an_outcome_is_recorded_once_and_appended_to_the_learning_store(self):
        d, t = live_pair()
        g = self.live_gov()
        v = g.govern(d, trace=t, live_dir=obs(d))['verdict']
        rec = g.record_outcome(v, {'outcome': 'RECOVERED', 'ref': 'executed-recovery:test', 'sha256': 'b' * 64,
                                   'time_to_recovery_s': 42.0})
        self.assertEqual(rec['final_outcome'], 'RECOVERED')
        out = g.learning.entries('outcome')[-1]['record']
        self.assertEqual((out['final_outcome'], out['time_to_recovery_s']), ('RECOVERED', 42.0))
        with self.assertRaises(gv.GovernanceRefused):
            g.record_outcome(v, {'outcome': 'RECOVERED', 'ref': 'executed-recovery:test'})

    def test_a_live_lane_and_a_binding_go_together(self):
        with self.assertRaises(gv.GovernanceRefused):
            gv.Governor(os.path.join(self.d, 'x'), dict(gv.DEFAULT_CONFIG, live={'lane_root': self.lane, 'max_evidence_age_s': 300}),
                        clock=self.clock)
        with self.assertRaises(gv.GovernanceRefused):
            gv.Governor(os.path.join(self.d, 'y'), None, clock=self.clock, connector=self.binding())

    def test_one_engine_writer(self):
        e = eng.Engine(os.path.join(self.op, 'state'), self.cfg_path, cluster=self.cluster, executor_factory=self.factory,
                       clock=self.clock, env={})
        try:
            d, t = live_pair()
            with self.assertRaises(gv.GovernanceRefused):
                self.live_gov().govern(d, trace=t, live_dir=obs(d))
        finally:
            e.close()
        self.no_ops()


class WorldCooldown(Base):
    """COOLDOWN is per target in its world: the key is (world namespace, target), and every world reuses the same workload
    names. The global cooldown, token buckets and blast-radius budget stay global."""

    def in_world(self, d, episode):
        u = copy.deepcopy({k: v for k, v in d.items() if k != 'seal'})
        u['incident']['episode_ref'] = episode
        return oc.seal(u)

    def test_a_same_named_target_in_the_next_world_is_not_cooling_down(self):
        self.edit_policy(lambda doc: doc['global'].update(cooldown_s=0))
        g = self.gov()
        self.assertEqual(g.evaluate(self.in_world(mk(did='dec-a'), 'ep-1'))['result'], 'ALLOWED')
        self.clock.t += 60
        v = g.evaluate(self.in_world(mk(did='dec-b', incident='inc-2'), 'ep-2'))
        self.assertEqual(v['result'], 'ALLOWED', v['refusals'])
        cd = next(r for r in v['rules'] if r['rule'] == 'COOLDOWN')
        self.assertEqual((cd['result'], cd['values']['namespace'], cd['values']['target']),
                         ('PASS', 'arena-ep-2', 'deployment/svc-001'))
        r = self.refused(g.evaluate(self.in_world(mk(did='dec-c', incident='inc-3'), 'ep-1')), 'COOLDOWN')   # its own world
        self.assertEqual((r['values']['namespace'], r['values']['cooldown_s']), ('arena-ep-1', 600))
        self.assertIn('arena-ep-1', r['detail'])

    def test_the_global_cooldown_stays_global(self):
        g = self.gov()
        g.evaluate(self.in_world(mk(did='dec-a'), 'ep-1'))
        self.clock.t += 60
        self.refused(g.evaluate(self.in_world(mk(did='dec-b', incident='inc-2'), 'ep-2')), 'COOLDOWN_GLOBAL')

    def test_the_world_of_a_recorded_action_is_its_verdict_s_own_and_survives_reopen(self):
        self.edit_policy(lambda doc: doc['global'].update(cooldown_s=0))
        g = self.gov()
        v = g.evaluate(self.in_world(mk(did='dec-a'), 'ep-1'))
        self.assertEqual(gv.verdict_namespace(v), 'arena-ep-1')
        g.close()
        self.govs.remove(g)
        g = self.gov()
        self.assertEqual([(a['namespace'], a['target']) for a in g.allowed], [('arena-ep-1', 'deployment/svc-001')])
        self.clock.t += 60
        self.refused(g.evaluate(self.in_world(mk(did='dec-b', incident='inc-2'), 'ep-1')), 'COOLDOWN')
        self.assertEqual(g.evaluate(self.in_world(mk(did='dec-c', incident='inc-3'), 'ep-3'))['result'], 'ALLOWED')

    def test_a_recorded_action_that_names_no_world_never_matches_a_new_one(self):
        # a verdict without its connector request (none was recorded) names no world: an unknown one, never a new one's
        self.assertIsNone(gv.verdict_namespace({'action': {'kind': 'restart', 'target': 'deployment/svc-001'}}))
        self.assertIsNone(gv.verdict_namespace({'connector_request': {'target': None}}))
        self.edit_policy(lambda doc: doc['global'].update(cooldown_s=0))
        g = self.gov()
        g.evaluate(self.in_world(mk(did='dec-a'), 'ep-1'))
        g.allowed[0]['namespace'] = None
        self.clock.t += 60
        v = g.evaluate(self.in_world(mk(did='dec-b', incident='inc-2'), 'ep-1'))
        self.assertEqual(v['result'], 'ALLOWED', v['refusals'])


class ReleaseBlocked(LiveBase):
    """A connector BLOCKED answer releases the live verdict (RELEASED in the ledger): its tokens come back, its approval is
    not used, it holds no cooldown, dedup or blast radius, and a later decision of the incident (or the same one again) is
    governed afresh and submitted under an attempt-suffixed idempotency key: at most MAX_LIVE_ATTEMPTS submissions per
    decision hash, RESUBMIT_AFTER_S apart, within the first request's TTL. The Engine's one-action cap and every safety
    check stay its own; an executed or indeterminate action is never released or resubmitted."""

    def rollout(self, moving, name='checkout'):
        self.cluster.workloads[NS + '/deployment/' + name]['rollout_in_progress'] = moving

    def released(self, g):
        return [e for e in self.ledger(g) if e['kind'] == 'RELEASED']

    def tokens(self, g):
        return {k: b['tokens'] for k, b in g.buckets.items()}

    def test_an_action_blocked_by_a_rollout_is_executed_once_the_rollout_finishes(self):
        self.rollout(True)
        g = self.live_gov()
        d, t = live_pair(key=True)
        out = g.govern(d, trace=t, live_dir=obs(d))
        v, c = out['verdict'], out['connector']
        self.assertEqual((v['result'], c['status'], c['executed']), ('ALLOWED', 'BLOCKED', False), v['refusals'])
        self.assertEqual(c['reasons'], ['NO_ROLLOUT_IN_PROGRESS'])
        [rel] = self.released(g)
        self.assertEqual((rel['verdict_ref'], rel['attempt'], rel['decision_hash'], rel['reasons']),
                         (v['ledger'], 1, v['decision_hash'], ['NO_ROLLOUT_IN_PROGRESS']))
        self.assertEqual(c['released']['attempt'], 1)
        self.assertEqual([e['kind'] for e in self.ledger(g)][-2:], ['CONNECTOR', 'RELEASED'])
        self.assertEqual((g.allowed, self.tokens(g)), ([], {'action:restart': 2, 'global': 6}), 'nothing stays consumed')
        self.no_ops()
        self.clock.t += gv.RESUBMIT_AFTER_S
        self.rollout(False)                                      # the rollout finished: the blocking condition cleared
        d2, t2 = live_pair(did='dec-live-0002', key=True)
        out = g.govern(d2, trace=t2, live_dir=obs(d2))
        v2, c2 = out['verdict'], out['connector']
        self.assertEqual((v2['result'], v2['disposition'], c2['executed']), ('ALLOWED', 'ACTION_ALLOWED', True), v2['refusals'])
        req = v2['connector_request']
        self.assertEqual((req['decision_id'], req['idempotency_key'], v2['decision_hash']),
                         ('gov:dec-live-0002:a2', v['connector_request']['idempotency_key'] + '-a2', v['decision_hash']))
        self.assertEqual(next(r for r in v2['rules'] if r['rule'] == 'RESUBMISSION')['values']['attempt'], 2)
        self.assertEqual(self.fake.ops, [{'op': 'rollout_restart', 'kind': 'deployment', 'name': 'checkout', 'namespace': NS}])
        self.assertEqual(self.tokens(g), {'action:restart': 1, 'global': 5}, 'the executed attempt consumed once')
        # executed: never released; the next decision of the incident is a duplicate of it
        d3, t3 = live_pair(did='dec-live-0003', key=True)
        self.clock.t += gv.RESUBMIT_AFTER_S
        self.assertEqual(g.govern(d3, trace=t3, live_dir=obs(d3))['verdict']['disposition'], 'DUPLICATE_OF_ALLOWED')
        self.assertEqual((len(self.released(g)), len(self.fake.ops)), (1, 1))

    def test_the_same_decision_is_governed_again_after_its_release_and_replayed_once_executed(self):
        self.rollout(True)
        g = self.live_gov()
        d, t = live_pair()
        self.assertEqual(g.govern(d, trace=t, live_dir=obs(d))['connector']['status'], 'BLOCKED')
        self.rollout(False)
        self.clock.t += gv.RESUBMIT_AFTER_S
        out = g.govern(d, trace=t, live_dir=obs(d))
        self.assertFalse(out['verdict'].get('idempotent_replay'))
        self.assertEqual((out['verdict']['connector_request']['decision_id'], out['connector']['executed']),
                         ('gov:dec-live-0001:a2', True), out['verdict']['refusals'])
        self.assertTrue(g.govern(d, trace=t, live_dir=obs(d))['verdict'].get('idempotent_replay'))
        self.assertEqual(len(self.fake.ops), 1)

    def test_resubmission_is_bounded_per_decision_hash(self):
        self.rollout(True)
        g = self.live_gov()
        for i in range(gv.MAX_LIVE_ATTEMPTS):
            d, t = live_pair(did='dec-live-%04d' % (i + 1), key=True)
            self.assertEqual(g.govern(d, trace=t, live_dir=obs(d))['connector']['status'], 'BLOCKED')
            self.clock.t += gv.RESUBMIT_AFTER_S
        self.rollout(False)
        d, t = live_pair(did='dec-live-0099', key=True)
        out = g.govern(d, trace=t, live_dir=obs(d))
        r = self.refused(out['verdict'], 'RESUBMISSION')
        self.assertEqual(r['values']['attempt'], gv.MAX_LIVE_ATTEMPTS + 1)
        self.assertIsNone(out['connector'])
        self.assertEqual(len(self.released(g)), gv.MAX_LIVE_ATTEMPTS)
        self.no_ops()

    def test_a_resubmission_waits_its_spacing_and_holds_only_within_the_first_request_ttl(self):
        self.rollout(True)
        g = self.live_gov()
        d, t = live_pair(key=True)
        first = g.govern(d, trace=t, live_dir=obs(d))['verdict']
        self.rollout(False)
        self.clock.t += 1
        d2, t2 = live_pair(did='dec-live-0002', key=True)
        out = g.govern(d2, trace=t2, live_dir=obs(d2))
        self.assertEqual([x['rule'] for x in out['verdict']['refusals']], ['RESUBMISSION'])
        self.assertIsNone(out['connector'])
        self.assertEqual(self.tokens(g), {'action:restart': 2, 'global': 6}, 'a refused resubmission consumes nothing')
        until = gv.ts(first['connector_request']['issued_at']) + first['connector_request']['ttl_s']
        self.clock.t = until
        d3, t3 = live_pair(did='dec-live-0003', key=True)
        r = self.refused(g.evaluate(d3, t3, live_dir=obs(d3)), 'RESUBMISSION')
        self.assertEqual(r['values']['until'], schemas.iso(int(until)))
        self.no_ops()

    def test_a_blocked_high_action_keeps_its_approval_for_the_resubmission(self):
        self.rollout(True)
        g = self.live_gov()
        d, t = live_pair(kind='rollback', key=True)
        v = g.govern(d, trace=t, live_dir=obs(d))['verdict']
        self.refused(v, 'APPROVAL_REQUIRED')
        appr.Approvals(self.approvals_dir).approve(v['decision_hash'], self.clock())
        out = g.govern(d, trace=t, live_dir=obs(d))
        self.assertEqual(out['connector']['status'], 'BLOCKED', out['verdict']['refusals'])
        sha = out['verdict']['approval_sha256']
        self.assertTrue(sha)
        self.assertNotIn(sha, g.used_approvals)
        self.rollout(False)
        self.clock.t += gv.RESUBMIT_AFTER_S
        d2, t2 = live_pair(kind='rollback', did='dec-live-0002', key=True)
        out = g.govern(d2, trace=t2, live_dir=obs(d2))
        self.assertEqual((out['verdict']['approval_sha256'], out['connector']['executed']), (sha, True),
                         out['verdict']['refusals'])
        started = [e for e in self.connector_audit() if e['kind'] == 'EXECUTION_STARTED']
        self.assertEqual([e['approval_sha256'] for e in started], [sha], 'one approval, one execution')

    def test_a_release_is_rebuilt_from_the_ledger(self):
        self.rollout(True)
        g = self.live_gov()
        d, t = live_pair(key=True)
        v = g.govern(d, trace=t, live_dir=obs(d))['verdict']
        buckets = copy.deepcopy(g.buckets)
        g.close()
        self.govs.remove(g)
        g = self.live_gov()
        self.assertEqual((g.allowed, g.buckets), ([], buckets))
        self.assertEqual(g.attempts[v['decision_hash']]['released'], 1)
        self.rollout(False)
        self.clock.t += gv.RESUBMIT_AFTER_S
        d2, t2 = live_pair(did='dec-live-0002', key=True)
        out = g.govern(d2, trace=t2, live_dir=obs(d2))
        self.assertEqual((out['verdict']['connector_request']['decision_id'], out['connector']['executed']),
                         ('gov:dec-live-0002:a2', True), out['verdict']['refusals'])

    def test_a_block_that_cannot_clear_is_not_released(self):
        def edit(doc):
            doc['actions']['restart']['token_bucket']['capacity'] = 10
            doc['global']['blast_radius'].update(max_services=10, max_pods=20)
        self.edit_policy(edit, cooldown=0)
        g = self.live_gov()
        d, t = live_pair()
        self.assertTrue(g.govern(d, trace=t, live_dir=obs(d))['connector']['executed'])
        d2, t2 = live_pair(did='dec-live-0002', incident='inc-live-2', target='deployment/cart')
        c = g.govern(d2, trace=t2, live_dir=obs(d2))['connector']
        self.assertEqual((c['status'], c['reasons'], c.get('released')), ('BLOCKED', ['ONE_ACTION_PER_EPISODE'], None))
        self.assertEqual(self.released(g), [])

    def test_an_executed_or_indeterminate_action_is_never_released(self):
        d, t = live_pair()
        g = self.live_gov(factory=CountingFactory(CrashingExecutor()))
        c = g.govern(d, trace=t, live_dir=obs(d))['connector']
        self.assertEqual((c['final_outcome'], c.get('released')), ('EXECUTION_INDETERMINATE', None))
        self.assertEqual(self.released(g), [])


class TheShellNeverNamesTheCampaign(LiveBase):
    """ODYS_CAMPAIGN_RECORD in the caller's shell (or in an env handed to governance) never makes a MODEL_AUTHORITY basis
    count: only pipeline run-seq hands governance a campaign record, by argument. Proven through every entry that governs
    without one: Governor(env=None), `governance.py govern` (replay and the live lane) and `govern-sequences` (the latter in
    test_governance_sequence.py; live_observer in apps/odys-cli/test_live_observer.py)."""

    def setUp(self):
        super().setUp()
        self.rec, self.pin, self.sha = make_campaign(os.path.join(self.d, 'camp'))
        self.shell = mock.patch.dict(os.environ, {'ODYS_CAMPAIGN_RECORD': self.rec})

    def basis(self, v):
        return next(x for x in v['rules'] if x['rule'] == 'ACTION_BASIS')

    def test_the_record_itself_is_valid_when_handed_by_argument(self):
        """By argument the record passes every provenance check; only the v1 cap (ADVISE) refuses the model basis."""
        d = on_model_authority(mk(kind='restart'), self.sha)
        v = self.gov(campaign_record=self.rec, authority_file=self.pin).evaluate(d)
        self.assertEqual(self.basis(v)['result'], 'FAIL')
        self.assertIn(CAPPED, self.basis(v)['detail'])

    def test_the_governor_never_reads_it_from_the_shell_or_an_env(self):
        d = on_model_authority(mk(kind='restart'), self.sha)
        cfg = dict(copy.deepcopy(gv.DEFAULT_CONFIG), policy_path=self.policy_path)
        with self.shell:
            g = gv.Governor(os.path.join(self.d, 'shell'), cfg, clock=self.clock)
            self.govs.append(g)
            v = g.evaluate(d)
        self.assertIn('no campaign record', self.refused(v, 'ACTION_BASIS')['detail'])
        v = self.gov(env={'ODYS_CAMPAIGN_RECORD': self.rec}, state='env').evaluate(d)
        self.assertIn('no campaign record', self.refused(v, 'ACTION_BASIS')['detail'])

    def cli(self, *args):
        out, err = io.StringIO(), io.StringIO()
        with self.shell, contextlib.redirect_stdout(out), contextlib.redirect_stderr(err), \
                mock.patch.object(eng, 'now', self.clock), mock.patch.object(gv, 'operator_binding', lambda s, c: self.binding()):
            rc = gv.main(list(args))
        return rc, out.getvalue(), err.getvalue()

    def test_govern_cli_refuses_model_authority(self):
        d = on_model_authority(mk(kind='restart'), self.sha)
        dp, cp = os.path.join(self.d, 'decision.json'), os.path.join(self.d, 'cfg.json')
        tc.wj(dp, d)
        tc.wj(cp, dict(copy.deepcopy(gv.DEFAULT_CONFIG), policy_path=self.policy_path))
        rc, out, err = self.cli('govern', '--state', os.path.join(self.d, 'cli'), '--decision', dp, '--config', cp)
        self.assertEqual(rc, 4, err)
        refusals = dict((r, why) for r, why in json.loads(out)['refusals'])
        self.assertIn('no campaign record', refusals.get('ACTION_BASIS', ''), out)

    def test_govern_cli_live_lane_refuses_model_authority(self):
        d0, t = live_pair()
        d = on_model_authority(d0, self.sha)
        OBS[d['seal']['content_sha256']] = OBS[d0['seal']['content_sha256']]
        dp, tp, cp = (os.path.join(self.d, n) for n in ('live-decision.json', 'live-trace.json', 'live-cfg.json'))
        tc.wj(dp, d)
        tc.wj(tp, t)
        tc.wj(cp, dict(copy.deepcopy(gv.DEFAULT_CONFIG), policy_path=self.policy_path,
                       live={'lane_root': self.lane, 'max_evidence_age_s': 300}))
        rc, out, err = self.cli('govern', '--state', os.path.join(self.d, 'state'), '--decision', dp, '--trace', tp,
                                '--config', cp, '--connector-state', os.path.join(self.op, 'state'),
                                '--connector-config', self.cfg_path, '--live-dir', obs(d))
        self.assertEqual(rc, 4, err + out)
        refusals = dict((r, why) for r, why in json.loads(out)['refusals'])
        self.assertIn('no campaign record', refusals.get('ACTION_BASIS', ''), out)
        self.no_ops()

    def test_governance_holds_no_campaign_record_environment_name(self):
        with open(GOV_PY) as fh:
            self.assertNotIn('ODYS_CAMPAIGN_RECORD', fh.read())


if __name__ == '__main__':
    unittest.main()
