"""Unified catalog + standing catalog authorization (catalog.py; docs/factory-v2/UNIFIED-CATALOG-DESIGN.md). Offline, SYNTHETIC.

Each test builds a scratch store with read-only copies of the installed f38adc38 candidate, the adopted policy, the F06
bad-image records and the consumed F04 lift-use records from ~/factory-store, plus SYNTHETIC release-authorization and
lab-scope records with a future expiry, and a SYNTHETIC catalog authorization from the generator. ~/factory-store is only read.
"""
import glob
import hashlib
import importlib.util
import json
import os
import shutil
import sys
import tempfile
import time
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from v2 import catalog, common, family_inputs as fi, planner as pl  # noqa: E402

REAL = os.path.expanduser('~/factory-store')
R2 = 'f38adc3806a9a6f25007f8bdfbb67881e1d225ad'
IMG = 'sha256:77e2d64f3413be641d585d9b6c257f431f078ca73e83baf13a7cd0dc672b6a1e'
UID = 'synthetic-uid-0001'
GEN = os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'operator', 'tools', 'make_catalog_authorization_proposal.py')
_spec = importlib.util.spec_from_file_location('make_catalog_authorization_proposal', GEN)
gen = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(gen)


def iso(d):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(time.time() + d))


def w444(path, doc):
    with open(path, 'w') as f:
        json.dump(doc, f)
    os.chmod(path, 0o444)


@unittest.skipUnless(os.path.exists(os.path.join(REAL, 'releases', 'CANDIDATE.json')), 'needs the lab store (read-only)')
class Catalog(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix='cat-test-')
        s = self.s = os.path.join(self.tmp, 'store')
        for d in ('approved', 'releases', 'proposals', 'reports', 'runs', 'f06', 'lift-uses'):
            os.makedirs(os.path.join(s, d))
        shutil.copy(os.path.join(REAL, 'releases', 'CANDIDATE.json'), os.path.join(s, 'releases'))
        for p in glob.glob(os.path.join(REAL, 'approved', 'POLICY-*.ADOPTED.json')) + \
                glob.glob(os.path.join(REAL, 'approved', 'LAB-RELEASE-f38adc3*.json')):
            shutil.copy(p, os.path.join(s, 'approved'))
        for p in glob.glob(os.path.join(REAL, 'f06', '*.json')):
            shutil.copy(p, os.path.join(s, 'f06'))
        for p in glob.glob(os.path.join(REAL, 'lift-uses', '*.json')):
            shutil.copy(p, os.path.join(s, 'lift-uses'))
        raw = catalog._read(os.path.join(s, 'releases', 'CANDIDATE.json'))
        self.cand = json.loads(raw)
        w444(os.path.join(s, 'approved', 'LAB-RELEASE-%s-SYNTHETIC.json' % self.cand['release_id']),
             {'operator_is_human': True, 'operator': 'testoperator', 'expires_at': iso(6 * 3600),
              'release': {'release_id': self.cand['release_id'], 'candidate_sha256': hashlib.sha256(raw).hexdigest()},
              'cluster': {'context': 'kind-odys-factory', 'kube_system_uid': UID}})
        self.scope = os.path.join(s, 'approved', 'LAB-SCOPE-99.json')
        self.write_scope(IMG)

    def tearDown(self):
        for root, dirs, files in os.walk(self.tmp):
            for n in dirs + files:
                os.chmod(os.path.join(root, n), 0o700)
        shutil.rmtree(self.tmp)

    def write_scope(self, img):
        if os.path.exists(self.scope):
            os.chmod(self.scope, 0o600)
            os.unlink(self.scope)
        w444(self.scope, {'decision': 'APPROVE_LAB_INFRA', 'operator_is_human': True, 'operator': 'testoperator',
                          'expires_at': iso(5 * 3600), 'runtime_image': {'repository': 'localhost/arena-runtime', 'digest': img}})
        t = time.time() + 1000   # the newest scope by mtime (factory_cli.lab_context's rule)
        os.utime(self.scope, (t, t), follow_symlinks=True)

    def authorize(self, n=1, scenarios=None, **over):
        sc = scenarios or {'F04': (2, 0), 'IC-2v2': (1, 0), 'QW-1v2': (1, 0), 'F03': (3, 0)}
        doc = json.loads(gen.proposal(self.s, n, sc))
        doc.pop('proposal_note')
        doc.update(approver='testoperator', approved_at=iso(-60), valid_from=iso(-60), valid_until=iso(3600),
                   decision_text='SYNTHETIC', recorded_by='SYNTHETIC test')
        for k, v in over.items():
            doc[k] = v
        p = os.path.join(self.s, 'approved', 'CATALOG-AUTH-%d.json' % n)
        w444(p, doc)
        return p

    def plan(self, name, ep='ep-00000000000000000001'):
        d = os.path.join(self.s, 'runs', name)
        os.makedirs(d)
        p = os.path.join(d, 'PLAN.json')
        common.write_once(p, {'expected_episode': {'episode_id': ep}}, mode=0o444)
        return p

    def go(self, key, spec, name, uid=UID):
        r, why = catalog.go_problems(self.s, spec, {'cluster': {'uid': uid}})
        self.assertEqual(why, [])
        self.assertEqual(r['state'], catalog.GOVERNED)
        return catalog.record_use(self.s, r, self.plan(name), spec, {'cluster': {'uid': uid}})

    # ------------------------------------------------------------------ the catalog itself
    def test_catalog_file_is_generated_from_the_tables_and_has_14_entries(self):
        self.assertEqual(catalog.validate(R2), [])
        doc = catalog.load(R2)
        self.assertEqual(sorted(doc['entries']), sorted(catalog.SCENARIOS))
        self.assertEqual(len(doc['entries']), 14)
        st = {k: e['status'] for k, e in doc['entries'].items()}
        self.assertEqual(sorted(k for k, v in st.items() if v != catalog.SUPPORTED), ['F06', 'IC-1'])
        self.assertEqual({k: doc['entries'][k]['release']['binding'] for k in ('IC-2v2', 'DC-2v2', 'QW-1v2', 'DC-1v2', 'F02')},
                         {'IC-2v2': 'CATALOG', 'DC-2v2': 'CATALOG', 'QW-1v2': 'CATALOG', 'DC-1v2': 'CATALOG', 'F02': 'TABLE'})
        self.assertEqual(doc['entries']['F04']['rule_sha256'], pl.f04_bounded_lock.RULE_SHA256)
        self.assertNotIn('f38adc3806a9a6f25007f8bdfbb67881e1d225ad', fi.RELEASE_SCENARIO_TOKENS)   # tables untouched

    def test_a_drifted_table_or_edited_file_fails_validation(self):
        with mock.patch.dict(pl.FAMILIES['F03']['params'], {'error_ppm': 500001}):
            self.assertTrue(catalog.validate(R2))
        alt = os.path.join(self.tmp, 'cat')
        os.makedirs(alt)
        data = catalog._read(catalog.catalog_path(R2)).replace(b'SUPPORTED"', b'SUPPORTED" ', 1)
        with open(os.path.join(alt, os.path.basename(catalog.catalog_path(R2))), 'wb') as f:
            f.write(data)
        with mock.patch.object(catalog, 'CATALOG_DIR', alt):
            self.assertIn('not the one the tables generate', ' '.join(catalog.validate(R2)))

    # ------------------------------------------------------------------ no authorization: unchanged behaviour
    def test_without_an_authorization_every_route_is_NONE_and_F04_activation_is_the_lift_route(self):
        for k in catalog.SCENARIOS:
            self.assertEqual(catalog.route(self.s, k)['state'], catalog.NONE)
        ap = os.path.join(self.s, 'approved')
        self.assertEqual(fi.f04_activation(ap), fi.f04_lift_activation(ap))
        self.assertIn('RELEASE_NOT_INSTALLED', pl.offer_problem('IC-2v2', None, self.s))
        self.assertIn('HOLD_IN_FORCE F04-BOUNDED-LOCK', pl.offer_problem('F04', None, self.s))
        self.assertEqual(catalog.go_problems(self.s, {'steps': [{'family': 'F04'}]}, {'cluster': {'uid': UID}}), (None, []))

    # ------------------------------------------------------------------ adopted -> admit within limits
    def test_adopted_authorization_admits_listed_scenarios_within_limits(self):
        self.authorize()
        self.assertEqual(catalog.governing(self.s)[1], [])
        for k in ('F04', 'IC-2v2', 'QW-1v2', 'F03'):
            self.assertEqual(catalog.route(self.s, k)['state'], catalog.GOVERNED, k)
        self.assertIsNone(pl.offer_problem('F04', None, self.s))
        self.assertIsNone(pl.offer_problem('IC-2v2', None, self.s))
        self.assertIsNone(pl.offer_problem('F03', None, self.s))
        self.assertEqual(fi.f04_activation(os.path.join(self.s, 'approved')), ('testoperator', []))
        self.assertIsNone(catalog.token_problem(self.s, 'E3/v10', ['F-ERROR-RATE', 'F-POD-CRASH'], R2, UID))
        # not listed: DC-2v2 keeps its RELEASE_NOT_INSTALLED refusal; the token table itself is unchanged
        self.assertIn('RELEASE_NOT_INSTALLED', pl.offer_problem('DC-2v2', None, self.s))
        self.assertIn('NOT_LISTED', pl.offer_problem('DC-2v2', None, self.s))
        self.assertIsNotNone(fi.release_token_problem('E3/v10', R2))

    def test_budget_exhausted_and_plan_only_never_counts(self):
        self.authorize()
        for _ in range(5):   # plan-only: offer / route / token checks write nothing
            pl.offer_problem('IC-2v2', None, self.s)
            catalog.route(self.s, 'F04')
        self.assertFalse(os.path.exists(os.path.join(self.s, catalog.USES_DIR)))
        spec = {'steps': [{'family': 'F03'}, {'family': 'F01'}], 'executor_scenario': 'E3/v10'}
        u = self.go('IC-2v2', spec, 'a1')
        self.assertEqual((u['scenario'], u['slot']), ('IC-2v2', 1))
        r = catalog.route(self.s, 'IC-2v2')
        self.assertEqual(r['state'], catalog.REFUSED)
        self.assertIn('launch budget', ' '.join(r['problems']))
        self.assertIn('refused by the catalog authorization', pl.offer_problem('IC-2v2', None, self.s))
        self.assertIn('launch budget', ' '.join(catalog.go_problems(self.s, spec, {'cluster': {'uid': UID}})[1]))
        self.assertTrue(fi.release_token_problem('E3/v10', R2))
        with self.assertRaises(ValueError):   # the slot cap holds even if a caller skipped the route check
            catalog.record_use(self.s, dict(r, budget=1), self.plan('a2'), spec, {'cluster': {'uid': UID}})
        # the lifecycle re-check of the run that used it does not count its own use (own_run)
        self.assertEqual(catalog.route(self.s, 'IC-2v2', own_run=os.path.join(self.s, 'runs', 'a1'))['state'], catalog.GOVERNED)

    def test_ledger_is_hash_chained_and_a_tampered_use_refuses(self):
        self.authorize()
        f04 = {'steps': [{'family': 'F04'}]}
        a = self.go('F04', f04, 'b1')
        b = self.go('F03', {'steps': [{'family': 'F03'}]}, 'b2')
        uses, why = catalog.read_uses(self.s, catalog.governing(self.s)[0]['sha256'])
        self.assertEqual(why, [])
        self.assertEqual([u['seq'] for u in uses], [1, 2])
        self.assertEqual(uses[1]['prev_sha256'], a['sha256'])
        os.chmod(b['path'], 0o600)
        d = common.read_json(b['path'])
        d['prev_sha256'] = '0' * 64
        with open(b['path'], 'w') as f:
            json.dump(d, f)
        self.assertIn('ledger is broken', ' '.join(catalog.route(self.s, 'F04')['problems']))

    def test_cooldown_active(self):
        self.authorize(scenarios={'F03': (3, 600)})
        self.go('F03', {'steps': [{'family': 'F03'}]}, 'c1')
        r = catalog.route(self.s, 'F03')
        self.assertEqual(r['state'], catalog.REFUSED)
        self.assertIn('cooldown active', ' '.join(r['problems']))
        self.assertEqual(catalog.route(self.s, 'F03', now=time.time() + 601)['state'], catalog.GOVERNED)

    # ------------------------------------------------------------------ record-level refusals
    def assertNotInForce(self, needle):
        r = catalog.route(self.s, 'F04')
        self.assertEqual(r['state'], catalog.NOT_IN_FORCE)
        self.assertIn(needle, ' '.join(r['problems']))
        self.assertIn('HOLD_IN_FORCE F04-BOUNDED-LOCK', pl.offer_problem('F04', None, self.s))   # F04 refused again
        self.assertTrue(fi.f04_activation(os.path.join(self.s, 'approved'))[1])
        self.assertIn('RELEASE_NOT_INSTALLED', pl.offer_problem('IC-2v2', None, self.s))
        self.assertIn('needs the catalog route', ' '.join(catalog.go_problems(self.s, {'steps': [{'family': 'F04'}]},
                                                                             {'cluster': {'uid': UID}})[1]))

    def test_expired(self):
        self.authorize(valid_from=iso(-7200), valid_until=iso(-60))
        self.assertNotInForce('expired at')

    def test_not_yet_valid(self):
        self.authorize(valid_from=iso(600))
        self.assertNotInForce('not yet valid')

    def test_outlives_the_lab_scope(self):
        self.authorize(valid_until=iso(5 * 3600 + 600))
        self.assertNotInForce('at or after the lab scope expiry')

    def test_wrong_release_never_governs(self):
        p = self.authorize()
        d = common.read_json(p)
        os.chmod(p, 0o600)
        os.unlink(p)
        d['release'] = dict(d['release'], revision='72427b77eb70b2c86df32ba21b2e254eab12db0c')
        w444(p, d)
        self.assertEqual(catalog.route(self.s, 'F04')['state'], catalog.NONE)
        self.assertIn('HOLD_IN_FORCE', pl.offer_problem('F04', None, self.s))

    def test_wrong_candidate_of_the_same_revision(self):
        p = self.authorize()
        d = common.read_json(p)
        os.chmod(p, 0o600)
        os.unlink(p)
        d['release'] = dict(d['release'], candidate_sha256='0' * 64)
        w444(p, d)
        self.assertNotInForce('the installed release is')

    def test_wrong_image(self):
        self.authorize()
        self.write_scope('sha256:85a3c4d40c8be62f11491373070f7ea2a9dc20dea65ab3978f6cae54a1938c6c')
        self.assertNotInForce('runtime image')

    def test_wrong_cluster(self):
        self.authorize()
        r = catalog.route(self.s, 'F04', cluster_uid='another-uid')
        self.assertEqual(r['state'], catalog.REFUSED)
        why = catalog.go_problems(self.s, {'steps': [{'family': 'F04'}]}, {'cluster': {'uid': 'another-uid'}})[1]
        self.assertIn('is not the authorized', ' '.join(why))
        self.assertIsNotNone(catalog.token_problem(self.s, 'E3/v10', ['F-ERROR-RATE', 'F-POD-CRASH'], R2, 'another-uid'))

    def test_revoked(self):
        p = self.authorize()
        w444(catalog.revocation_path(self.s, catalog._sha_file(p)), {'schema': catalog.REVOCATION_SCHEMA})
        self.assertNotInForce('REVOKED')

    def test_stop_set(self):
        self.authorize()
        open(os.path.join(self.s, 'STOP'), 'w').close()
        self.assertNotInForce('STOP latch present')

    def test_tampered_catalog_sha(self):
        self.authorize(catalog={'path': 'x', 'sha256': '0' * 64, 'release_revision': R2})
        self.assertNotInForce('binds catalog')

    def test_writable_record_refused(self):
        p = self.authorize()
        os.chmod(p, 0o644)
        self.assertNotInForce('0444')

    def test_other_policy_refused(self):
        self.authorize(policy={'path': 'x', 'sha256': '1' * 64})
        self.assertNotInForce('binds policy')

    # ------------------------------------------------------------------ review r1 fixes (negative controls)
    def test_r1_M2_token_plan_prepared_under_a_record_is_refused_at_GO_once_the_record_is_gone(self):
        p = self.authorize()
        spec = {'steps': [{'family': 'F03'}, {'family': 'F01'}], 'executor_scenario': 'E3/v10'}
        self.assertIsNone(catalog.token_problem(self.s, 'E3/v10', ['F-ERROR-RATE', 'F-POD-CRASH'], R2, UID))   # prepare passes
        os.chmod(p, 0o600)
        os.rename(p, p + '.gone')   # the record disappears between prepare and GO (state NONE)
        r, why = catalog.go_problems(self.s, spec, {'cluster': {'uid': UID}})
        self.assertIsNone(r)
        self.assertIn('needs the catalog route', ' '.join(why))
        self.assertIn('RELEASE_NOT_INSTALLED', ' '.join(why))
        # same for every non-in-force state: revoked
        os.rename(p + '.gone', p)
        os.chmod(p, 0o444)
        w444(catalog.revocation_path(self.s, catalog._sha_file(p)), {'schema': catalog.REVOCATION_SCHEMA})
        self.assertIn('RELEASE_NOT_INSTALLED', ' '.join(catalog.go_problems(self.s, spec, {'cluster': {'uid': UID}})[1]))
        # a token the table implements (none on f38adc38) or a one-step spec is unaffected in state NONE
        self.assertEqual(catalog.go_problems(self.s, {'steps': [{'family': 'F03'}]}, {'cluster': {'uid': UID}}), (None, []))

    def test_r1_minor1_record_use_is_complete_or_absent(self):
        self.authorize()
        spec = {'steps': [{'family': 'F03'}]}
        r, _ = catalog.go_problems(self.s, spec, {'cluster': {'uid': UID}})
        with mock.patch.object(catalog.os, 'link', side_effect=OSError('crash between write and link')):
            with self.assertRaises(OSError):
                catalog.record_use(self.s, r, self.plan('t1'), spec, {'cluster': {'uid': UID}})
        d = catalog.uses_dir(self.s, r['auth']['sha256'])
        self.assertEqual(os.listdir(d), [])                          # no slot file, no temp file left
        self.assertEqual(catalog.route(self.s, 'F03')['used'], 0)
        open(os.path.join(d, catalog.TMP_PREFIX + 'F03.1.999'), 'w').close()   # a crash leftover is never a use
        self.assertEqual(catalog.read_uses(self.s, r['auth']['sha256']), ([], []))
        open(os.path.join(d, 'stray.txt'), 'w').close()                         # anything else fails closed
        self.assertIn('unexpected file', ' '.join(catalog.read_uses(self.s, r['auth']['sha256'])[1]))

    def test_r1_minor3_malformed_records_refuse_precisely(self):
        p = os.path.join(self.s, 'approved', 'CATALOG-AUTH-1.json')
        w444(p, ['not', 'an', 'object'])
        rec, why = catalog.governing(self.s)
        self.assertEqual(why, ['the authorization is not a JSON object (list)'])
        self.assertEqual(catalog.route(self.s, 'F04')['state'], catalog.NOT_IN_FORCE)
        os.chmod(p, 0o600)
        os.unlink(p)
        w444(p, {'schema': catalog.AUTH_SCHEMA, 'release': 'f38adc38'})
        why = catalog.governing(self.s)[1]
        self.assertIn('field release is missing or not a dict', why)
        self.assertIn('field scenarios is missing or not a dict', why)
        self.assertFalse(any('could not be verified' in w for w in why))

    def test_r1_minor7_valid_until_at_the_scope_expiry_is_refused(self):
        self.authorize(valid_until=common.read_json(self.scope)['expires_at'])
        self.assertNotInForce('at or after the lab scope expiry')

    def test_r1_minor6_duplicate_or_wrong_schema_lines_never_make_a_sample(self):
        self.authorize()
        spec = {'steps': [{'family': 'F03'}]}
        for n, ep in (('e1', 'ep-00000000000000000021'), ('e2', 'ep-00000000000000000022'), ('e3', 'ep-00000000000000000023')):
            r, _ = catalog.go_problems(self.s, spec, {'cluster': {'uid': UID}})
            catalog.record_use(self.s, r, self.plan(n, ep), spec, {'cluster': {'uid': UID}})
        sch = catalog.EPISODE_SCIENCE['schema']
        sci = os.path.join(self.tmp, 'S.jsonl')
        rows = [{'schema': sch, 'episode_id': 'ep-00000000000000000021', 'q1': {'verdict': 'INVALID'}, 'q2': {'verdict': 'REFUSE'}},
                {'schema': sch, 'episode_id': 'ep-00000000000000000021', 'q1': {'verdict': 'VALID'}, 'q2': {'verdict': 'ADMIT'}},
                {'schema': 'other', 'episode_id': 'ep-00000000000000000022', 'q1': {'verdict': 'VALID'}, 'q2': {'verdict': 'ADMIT'}},
                {'schema': sch, 'episode_id': 'ep-00000000000000000023', 'q1': {'verdict': 'VALID'}, 'q2': {'verdict': 'ADMIT'}}]
        with open(sci, 'w') as f:
            f.write(''.join(json.dumps(x) + '\n' for x in rows))
        f03 = catalog.usage(self.s, [sci])['authorizations'][0]['scenarios']['F03']
        self.assertEqual((f03['launches'], f03['science_samples']), (3, 1))
        self.assertEqual(f03['not_sampled'], ['ep-00000000000000000021', 'ep-00000000000000000022'])

    def test_port_minor2_a_replaced_authorization_is_refused(self):
        p = self.authorize()
        self.go('F03', {'steps': [{'family': 'F03'}]}, 'rp1')
        old = catalog._sha_file(p)
        d = common.read_json(p)
        os.chmod(p, 0o600)
        os.unlink(p)
        d['decision_text'] = 'REPLACED (same name, new bytes: the budget would silently restart)'
        w444(p, d)
        rec, why = catalog.governing(self.s)
        self.assertNotEqual(rec['sha256'], old)
        self.assertIn('was replaced after use', ' '.join(why))
        self.assertEqual(catalog.route(self.s, 'F03')['state'], catalog.NOT_IN_FORCE)

    def test_port_minor2_b_stray_file_in_another_ledger_does_not_void_but_unreadable_use_does(self):
        self.authorize()
        other = os.path.join(self.s, catalog.USES_DIR, 'f' * 64)
        os.makedirs(other)
        with open(os.path.join(other, '.DS_Store'), 'w') as f:
            f.write('junk')
        self.assertEqual(catalog.route(self.s, 'F03')['state'], catalog.GOVERNED)      # stray non-use name: ignored
        with open(os.path.join(other, 'F03.1.json'), 'w') as f:
            f.write('{not json')
        _, why = catalog.governing(self.s)
        self.assertIn('unreadable entries', ' '.join(why))                              # use-named but unreadable: fail closed
        self.assertEqual(catalog.route(self.s, 'F03')['state'], catalog.NOT_IN_FORCE)

    # ------------------------------------------------------------------ scenario rules kept
    def test_missing_provider_consent_still_refuses(self):
        self.authorize()
        self.assertEqual(catalog.route(self.s, 'QW-1v2')['state'], catalog.GOVERNED)
        self.assertIn('--provider-opt-in', pl.offer_problem('QW-1v2', None, self.s))
        self.assertIsNone(pl.offer_problem('QW-1v2', 'testoperator', self.s))
        self.assertIn('not an operator name', pl.offer_problem('QW-1v2', 'Not An Operator', self.s))

    def test_F06_is_never_catalog_supported_and_its_image_rule_stands(self):
        with self.assertRaises(gen.Refused):
            gen.proposal(self.s, 1, {'F06': (1, 0)})
        p = self.authorize(n=2, scenarios={'F03': (1, 0)})   # hand-craft a record that lists F06 anyway
        d = common.read_json(p)
        os.chmod(p, 0o600)
        os.unlink(p)
        d['scenarios']['F06'] = {'launch_budget': 1, 'cooldown_s': 0}
        d['scenarios']['IC-1'] = {'launch_budget': 1, 'cooldown_s': 0}
        w444(p, d)
        self.assertIn('UNSUPPORTED_ON_RELEASE', ' '.join(catalog.route(self.s, 'F06')['problems']))
        self.assertIn('refused by the catalog authorization', pl.offer_problem('F06', None, self.s))
        self.assertIn('refused by the catalog authorization', pl.offer_problem('IC-1', None, self.s))
        _, fp = pl.f06_problems(self.s, runtime_image='localhost/arena-runtime@' + IMG, revision=R2)
        self.assertTrue(any('is not the release revision' in x for x in fp))   # the bad-image rule is untouched

    def test_DC1v2_and_F02_listable_but_refused_by_their_own_activation_until_readoption(self):
        # rebind branch: both are SUPPORTED on f38adc38; an authorization may list them, but the Path A / D-2 activation (the
        # hash-pinned LIFT-F02-MTA-1 conditions) still refuses them until the operator re-adopts the lift for the new shas
        self.authorize(scenarios={'F02': (1, 0), 'DC-1v2': (1, 0)})
        self.assertEqual(catalog.route(self.s, 'F02')['state'], catalog.GOVERNED)
        self.assertIsNone(catalog.token_problem(self.s, 'E4/v11', ['F-SERVICE-LATENCY', 'F-POD-CRASH'], R2, UID))
        self.assertIn('F02-MTA-1', pl.offer_problem('F02', None, self.s))
        self.assertIsNotNone(pl.offer_problem('DC-1v2', None, self.s))

    def test_consumed_old_lift_is_not_reactivated(self):
        ap = os.path.join(self.s, 'approved')
        before = {p: catalog._sha_file(p) for p in glob.glob(os.path.join(self.s, 'lift-uses', '*'))}
        self.assertTrue(before, 'the consumed F04 lift uses are copied')
        lift = fi.f04_lift_activation(ap)[1]
        self.authorize(scenarios={'F03': (1, 0)})   # F04 not listed: nothing activates it
        self.assertEqual(fi.f04_activation(ap)[0], None)
        self.authorize(n=2)                          # F04 listed: the catalog route, counted from zero
        self.assertEqual(catalog.route(self.s, 'F04')['used'], 0)
        self.assertEqual(fi.f04_lift_activation(ap)[1], lift)   # the lift route still refuses exactly as before
        self.assertEqual({p: catalog._sha_file(p) for p in glob.glob(os.path.join(self.s, 'lift-uses', '*'))}, before)

    def test_invalid_episode_never_counts_as_a_science_sample(self):
        self.authorize()
        r, _ = catalog.go_problems(self.s, {'steps': [{'family': 'F03'}]}, {'cluster': {'uid': UID}})
        catalog.record_use(self.s, r, self.plan('d1', 'ep-00000000000000000011'), {'steps': [{'family': 'F03'}]}, {'cluster': {'uid': UID}})
        r, _ = catalog.go_problems(self.s, {'steps': [{'family': 'F03'}]}, {'cluster': {'uid': UID}})
        catalog.record_use(self.s, r, self.plan('d2', 'ep-00000000000000000012'), {'steps': [{'family': 'F03'}]}, {'cluster': {'uid': UID}})
        sci = os.path.join(self.tmp, 'EPISODE-SCIENCE-RECORDS.jsonl')
        with open(sci, 'w') as f:
            f.write(json.dumps({'schema': catalog.EPISODE_SCIENCE['schema'], 'episode_id': 'ep-00000000000000000011',
                                'q1': {'verdict': 'VALID'}, 'q2': {'verdict': 'ADMIT'}}) + '\n')
            f.write(json.dumps({'episode_id': 'ep-00000000000000000012', 'q1': {'verdict': 'INVALID'}, 'q2': {'verdict': 'REFUSE'}}) + '\n')
        u = catalog.usage(self.s, [sci])
        f03 = u['authorizations'][0]['scenarios']['F03']
        self.assertEqual((f03['launches'], f03['science_samples'], f03['not_sampled']), (2, 1, ['ep-00000000000000000012']))
        self.assertEqual(u['science_records'][0]['sha256'], catalog._sha_file(sci))


class GoBoundary(unittest.TestCase):
    """factory_episode._authorize_locked with a catalog route (synthetic GO fixture of test_v2_runner_go): the use is written at
    the GO only, before the GO file; a refused route writes neither; without a catalog the GO is unchanged."""

    def setUp(self):
        import test_v2_runner_go as rg
        self.rg = rg

        class F(rg.GoFixture):
            def runTest(s):
                pass
        self.f = F()
        self.f.setUp()
        self.key = catalog.spec_scenario(self.f.spec)
        self.assertIn(self.key, catalog.FAMILY_KEYS)

    def tearDown(self):
        self.f.tearDown()

    def fake_route(self, state, problems=()):
        auth = {'path': os.path.join(self.f.store, 'approved', 'CATALOG-AUTH-1.json'), 'sha256': 'a' * 64,
                'doc': {'approver': 'testoperator', 'catalog': {'sha256': 'b' * 64}}}
        return {'state': state, 'auth': auth, 'entry': {}, 'problems': list(problems), 'used': 0, 'budget': 1}

    def test_governed_go_records_one_use_before_the_go_file(self):
        from v2 import factory_episode as fe
        with mock.patch.object(catalog, 'route', return_value=self.fake_route(catalog.GOVERNED)):
            path = self.f.authorize(self.f.authz(expires_at=self.rg.FUTURE))
        go = common.read_json(path)
        use = go['catalog_use']
        self.assertEqual((use['scenario'], use['slot']), (self.key, 1))
        u = common.read_json(use['path'])
        self.assertEqual((u['seq'], u['prev_sha256'], u['authorization_sha256']), (1, None, 'a' * 64))
        self.assertEqual(oct(os.stat(use['path']).st_mode & 0o777), '0o444')
        self.assertEqual(os.path.dirname(fe.__file__), os.path.dirname(catalog.__file__))

    def test_refused_route_writes_no_go_and_no_use(self):
        from v2 import factory_episode as fe
        with mock.patch.object(catalog, 'route', return_value=self.fake_route(catalog.REFUSED, ['budget used'])):
            with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'catalog .*budget used'):
                self.f.authorize(self.f.authz(expires_at=self.rg.FUTURE))
        self.assertFalse(os.path.exists(self.f.go))
        self.assertFalse(os.path.exists(os.path.join(self.f.store, catalog.USES_DIR)))

    def test_r1_M1_F04_lift_use_is_recorded_even_if_the_lift_lapses_after_the_GO_checks(self):
        from v2 import f04_governance as f4g, family_inputs as fi_
        calls = {'n': 0}

        def lift(*a, **k):   # verifies at the first read; any later wall-clock read would see it expired
            calls['n'] += 1
            return ('testoperator', []) if calls['n'] == 1 else (None, ['release authorization expired'])
        rec = mock.Mock(return_value={'path': '/x', 'sha256': 'c' * 64})
        with mock.patch.object(f4g, 'is_f04', return_value=True), mock.patch.object(f4g, 'go_problems', return_value=[]), \
                mock.patch.object(fi_, 'f04_lift_activation', side_effect=lift), mock.patch.object(f4g, 'record_use', rec), \
                mock.patch.object(catalog, 'go_problems', return_value=(None, [])):
            path = self.f.authorize(self.f.authz(expires_at=self.rg.FUTURE))
        self.assertEqual(rec.call_count, 1)                      # never a GO without its lift use
        self.assertEqual(common.read_json(path)['f04_lift_use']['sha256'], 'c' * 64)
        self.assertEqual(calls['n'], 1)                          # the lift state was read once

    def test_r1_M1_no_lift_and_no_catalog_route_refuses_the_GO(self):
        from v2 import f04_governance as f4g, family_inputs as fi_
        with mock.patch.object(f4g, 'is_f04', return_value=True), mock.patch.object(f4g, 'go_problems', return_value=[]), \
                mock.patch.object(fi_, 'f04_lift_activation', return_value=(None, ['no lift'])), \
                mock.patch.object(f4g, 'record_use', side_effect=OSError('no lift record')), \
                mock.patch.object(catalog, 'go_problems', return_value=(None, [])):
            with self.assertRaisesRegex(self.rg.fe.FactoryEpisodeRefused, 'F04 lift use could not be recorded'):
                self.f.authorize(self.f.authz(expires_at=self.rg.FUTURE))
        self.assertFalse(os.path.exists(self.f.go))

    def test_r1_minor9_F04_catalog_route_GO_writes_no_lift_use_and_checks_the_lane_as_the_approver(self):
        from v2 import f04_governance as f4g, family_inputs as fi_
        seen = {}

        def launch(plan_path, spec, operator, cand):
            seen['operator'] = operator
            return []
        rec = mock.Mock()
        with mock.patch.object(f4g, 'is_f04', return_value=True), \
                mock.patch.object(fi_, 'f04_lift_activation', return_value=(None, ['HOLD_IN_FORCE: no lift'])), \
                mock.patch.object(catalog, 'route', return_value=self.fake_route(catalog.GOVERNED)), \
                mock.patch.object(catalog, 'spec_scenario', return_value='F04'), \
                mock.patch.object(f4g, 'installed_release', return_value=({'source': {'revision': 'x'}}, 'y' * 64)), \
                mock.patch.object(f4g, 'authority_problems', return_value=[]), \
                mock.patch.object(f4g, 'launch_problems', side_effect=launch), mock.patch.object(f4g, 'record_use', rec):
            path = self.f.authorize(self.f.authz(expires_at=self.rg.FUTURE))
        go = common.read_json(path)
        self.assertEqual(seen['operator'], 'testoperator')      # the lane exactness check runs with operator = approver
        rec.assert_not_called()                                  # no lift-use record on the catalog route
        self.assertNotIn('f04_lift_use', go)
        self.assertEqual((go['catalog_use']['scenario'], go['catalog_use']['slot']), ('F04', 1))

    def test_without_a_catalog_the_go_is_unchanged(self):
        path = self.f.authorize(self.f.authz(expires_at=self.rg.FUTURE))
        self.assertNotIn('catalog_use', common.read_json(path))
        self.assertFalse(os.path.exists(os.path.join(self.f.store, catalog.USES_DIR)))


if __name__ == '__main__':
    unittest.main()
