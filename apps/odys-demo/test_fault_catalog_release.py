"""The Mission Control fault catalog must describe a committed Factory catalog and agree with it.

    python3 -I -B apps/odys-demo/test_fault_catalog_release.py

The catalog file is static product data that the same web build serves on the Brain-safe origin. So this test also holds
what may never enter it: an evaluator-only key, a remark that singles out one family, or any episode id, the cited
Factory LIVE_VERIFIED evidence episodes included (a scenario-to-episode mapping is evaluator truth).
"""
import json
import os
import re
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
MC = os.path.join(REPO, 'apps', 'odys-mission-control', 'web', 'src', 'data', 'fault-catalog.json')


def pinned_revision():
    """The Factory catalog revision the Mission Control catalog describes (no release pin file exists: `odys setup` builds
    this checkout); it must be one of the committed Factory catalogs."""
    with open(MC) as f:
        m = re.search(r'Factory release revision ([0-9a-f]{8}) ', json.load(f)['release_scope'])
    assert m, 'the Mission Control catalog names no Factory release revision'
    with open(os.path.join(REPO, 'ops', 'factory', 'v2', 'catalog', 'CATALOG-%s.json' % m.group(1))) as f:
        rev = json.load(f)['release']['revision']
    assert re.match(r'^[0-9a-f]{40}$', rev), rev
    return rev


def keys(v):
    if isinstance(v, dict):
        return [k for k, x in v.items() for k in [k] + keys(x)]
    return [k for x in v for k in keys(x)] if isinstance(v, list) else []


class FaultCatalogRelease(unittest.TestCase):
    def setUp(self):
        self.rev = pinned_revision()
        with open(MC) as f:
            self.text = f.read()
        self.mc = json.loads(self.text)
        with open(os.path.join(REPO, 'ops', 'factory', 'v2', 'catalog', 'CATALOG-%s.json' % self.rev[:8])) as f:
            self.factory = json.load(f)
        self.rows = self.mc['families'] + self.mc['compounds']

    def test_names_the_pinned_release(self):
        self.assertEqual(self.factory['release']['revision'], self.rev)
        self.assertIn('Factory release revision %s ' % self.rev[:8], self.mc['release_scope'])
        self.assertNotIn('f38adc38', self.mc['release_scope'], 'the superseded release is not the scope')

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

    def test_the_refresh_names_its_source(self):
        ref = self.mc['web_copy']['release_refresh']
        import hashlib
        with open(os.path.join(REPO, ref['from']), 'rb') as f:
            self.assertEqual(hashlib.sha256(f.read()).hexdigest(), ref['catalog_sha256'], 'the Factory catalog the refresh was made from')
        self.assertEqual(ref['from'], 'ops/factory/v2/catalog/CATALOG-%s.json' % self.rev[:8])


if __name__ == '__main__':
    unittest.main(verbosity=0)
