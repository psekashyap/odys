"""The Mission Control fault catalog must describe a committed Factory catalog and agree with it.

    python3 -I -B apps/odys-demo/test_fault_catalog_release.py

The catalog file is static product data that the same web build serves on the Brain-safe origin. So this test also holds
what may never enter it: an evaluator-only key, a remark that singles out one family, or any episode id, the cited
Factory LIVE_VERIFIED evidence episodes included (a scenario-to-episode mapping is evaluator truth).
"""
import hashlib
import json
import os
import re
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
MC = os.path.join(REPO, 'apps', 'odys-mission-control', 'web', 'src', 'data', 'fault-catalog.json')


def source_catalog():
    """(path, catalog): the committed Factory catalog the Mission Control catalog names as its source (web_copy.release_refresh),
    checked against the content sha256 the copy recorded."""
    with open(MC) as f:
        ref = json.load(f)['web_copy']['release_refresh']
    assert re.match(r'^ops/factory/v2/catalog/CATALOG-[0-9a-f]{8}\.json$', ref['from']), ref['from']
    with open(os.path.join(REPO, ref['from']), 'rb') as f:
        raw = f.read()
    assert hashlib.sha256(raw).hexdigest() == ref['catalog_sha256'], 'the Factory catalog the refresh was made from'
    return ref['from'], json.loads(raw)


def keys(v):
    if isinstance(v, dict):
        return [k for k, x in v.items() for k in [k] + keys(x)]
    return [k for x in v for k in keys(x)] if isinstance(v, list) else []


class FaultCatalogRelease(unittest.TestCase):
    def setUp(self):
        self.source, self.factory = source_catalog()
        with open(MC) as f:
            self.text = f.read()
        self.mc = json.loads(self.text)
        self.rows = self.mc['families'] + self.mc['compounds']

    def test_scope_names_the_source_catalog_revision(self):
        rev = self.factory['release']['revision']
        self.assertRegex(rev, r'^[0-9a-f]{40}$')
        self.assertEqual(self.source, 'ops/factory/v2/catalog/CATALOG-%s.json' % rev[:8])
        self.assertIn('Factory release revision %s ' % rev[:8], self.mc['release_scope'])

    def test_every_scenario_of_the_factory_catalog_is_a_row_with_its_release_status(self):
        want = {k: 'INCLUDED' if e['status'] == 'SUPPORTED' else 'EXCLUDED' for k, e in self.factory['entries'].items()}
        self.assertEqual({r['id']: r['release_status'] for r in self.rows}, want)
        self.assertEqual(len(self.rows), len(want), 'no scenario is listed twice')

    def test_a_scenario_with_preconditions_says_so_and_an_excluded_one_gives_its_reason(self):
        for r in self.rows:
            e = self.factory['entries'][r['id']]
            with self.subTest(r['id']):
                if r['release_status'] == 'EXCLUDED':
                    self.assertTrue(r.get('exclusion_reason'))
                else:
                    self.assertNotIn('exclusion_reason', r)
                    self.assertRegex(r.get('launch_readiness') or '', r'^[A-Z_]+(\s*\(.*\))?$', 'the view reads the leading code')
                    self.assertEqual((r.get('launch_readiness') or '').startswith('PRECONDITIONS'), bool(e.get('preconditions')),
                                     'a scenario is shown as needing preconditions exactly when the Factory catalog lists some')

    def test_nothing_is_qualified(self):
        self.assertEqual(self.mc['qualified_total'], 0)
        self.assertTrue(all(r['qualified'] == 0 and isinstance(r['shadow_episodes'], int) for r in self.rows))

    def test_no_evaluator_only_value_can_reach_the_brain_origin_through_this_file(self):
        self.assertEqual([k for k in keys(self.mc) if 'evaluator_only' in k and k != 'removed_keys'], [])
        self.assertNotRegex(json.dumps(self.rows), r'(?i)pilot', 'no row is singled out')
        self.assertEqual(re.findall(r'ep-[0-9a-f]{20}', self.text), [], 'no episode id, not even a cited evidence episode')
        for r in self.rows:
            lv = r['factory_live_verified']
            self.assertNotIn('episode', lv, r['id'])
            self.assertNotIn('additional_valid', lv, r['id'])
            self.assertTrue(lv.get('stage_sha256sums'), r['id'])              # the evidence stays named by its seal
        for word in ('applied_at', 'removed_at', 'injection', 'detection_delay', 'target_service'):
            self.assertNotIn(word, [k for k in keys(self.mc)], word)


if __name__ == '__main__':
    unittest.main(verbosity=0)
