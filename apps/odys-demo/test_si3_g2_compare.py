"""The SI3 G2 comparator on synthetic trees (stdlib only).

    python3 -I -B -m unittest discover -s apps/odys-demo -p 'test_*.py'
"""
import copy
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import si3_g2_compare as g  # noqa: E402


def _json(p):
    with open(p) as f:
        return json.load(f)

H = [__import__('hashlib').sha256(str(i).encode()).hexdigest() for i in range(1, 9)]
EP = 'ep-000000000000000000a1'


def tree(root, seal=H[0], verdict='PASS', produced='2026-11-15T00:00:00Z', view=H[5], extra=None, summary_extra=None):
    os.makedirs(os.path.join(root, EP, 'eval-seq'))
    os.makedirs(os.path.join(root, EP, 'brain'))
    files = {
        EP + '/brain/sequence.json': {'seal': {'content_sha256': seal}, 'decisions': [{'decision_sha256': seal}], 'brainview_sha256': view,
                                      'brain': {'source_git_sha': produced[:4]}, 'sequence_id': 'seq-' + seal[:24]},
        EP + '/eval-seq/SEQUENCE-EVALUATION.json': {'overall': verdict, 'sequence': {'content_sha256': seal, 'sealed_at': produced},
                                                    'truth_access': {'at': produced, 'at_ts': 1.0, 'reader': 'x'}, 'path': root + '/x'},
        EP + '/eval-seq/TRUTH-ACCESS.jsonl': None,
        'SUMMARY.brain.json': dict({'episodes': [{'episode_id': EP, 'brainview_sha256': view, 'brain_wall_s': 1.0}]}, **(summary_extra or {})),
    }
    for rel, obj in files.items():
        with open(os.path.join(root, rel), 'w') as f:
            if rel.endswith('.jsonl'):
                f.write(json.dumps({'episode_id': EP, 'at': produced, 'at_ts': 2.0}) + '\n')
            else:
                json.dump(obj, f)
    if extra:
        with open(os.path.join(root, extra), 'w') as f:
            json.dump({}, f)
    return root


class Comparator(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='g2cmp-')

    def tearDown(self):
        shutil.rmtree(self.d)

    def cmp(self, **kw):
        a = tree(os.path.join(self.d, 'rec'))
        b = tree(os.path.join(self.d, 'new'), **kw)
        r = g.compare(a, b)
        shutil.rmtree(a)
        shutil.rmtree(b)
        return r

    def test_volatile_paths_and_consistent_rehash_are_identical(self):
        r = self.cmp(seal=H[1], produced='2027-01-01T00:00:00Z')
        self.assertEqual(r['result'], 'IDENTICAL', r['differences'])
        self.assertEqual(r['rehashed_values'], 2)              # the 64-hex seal and the seq- id derived from it

    def test_verdict_change_is_a_difference(self):
        r = self.cmp(verdict='FAIL')
        self.assertEqual(r['result'], 'DIFFERENT')
        self.assertEqual(r['n_verdict_fields_differ'], 1)

    def test_must_equal_hash_and_file_sets(self):
        self.assertEqual(self.cmp(view=H[6])['result'], 'DIFFERENT')
        r = self.cmp(extra=EP + '/brain/extra.json')
        self.assertEqual((r['result'], r['only_new']), ('DIFFERENT', [EP + '/brain/extra.json']))

    def test_inconsistent_rehash_is_a_difference(self):
        a = tree(os.path.join(self.d, 'rec'))
        b = tree(os.path.join(self.d, 'new'), seal=H[1])
        p = os.path.join(b, EP, 'brain', 'sequence.json')
        s = _json(p)
        s['decisions'][0]['decision_sha256'] = H[2]
        with open(p, 'w') as f:
            json.dump(s, f)
        self.assertEqual(g.compare(a, b)['result'], 'DIFFERENT')

    def test_s2_additive_views(self):
        ok = {'views': {EP: {'used': '15s', 'cadence': '15s', 'used_sha256': H[5], 'brainview_sha256_15s': H[5],
                             'brainview_5s_status': 'NO_5S_ENTRY'}}}
        self.assertEqual(self.cmp(summary_extra=ok)['result'], 'IDENTICAL')
        bad = copy.deepcopy(ok)
        bad['views'][EP]['used'] = '5s'
        r = self.cmp(summary_extra=bad)
        self.assertEqual(r['result'], 'DIFFERENT')
        self.assertEqual(r['differences'][-1]['kind'], 'S2_ADDITIVE_UNEXPECTED')

    def test_hash_keyed_dicts_follow_the_bijection(self):
        c = g.Cmp([])
        c.walk({'a_used': [H[0]], 'by': {H[0]: 1}}, {'a_used': [H[1]], 'by': {H[1]: 1}}, 'f')   # values first (sorted keys)
        self.assertEqual(c.diffs, [])
        c = g.Cmp([])
        c.walk({'by': {H[0]: 1}}, {'by': {H[1]: 1}}, 'f')                 # never paired by a value: a difference
        self.assertEqual(c.diffs[0]['kind'], 'KEYS')
        c = g.Cmp([])
        c.walk({'a_used': [H[0]], 'by': {H[0]: 1}}, {'a_used': [H[1]], 'by': {H[1]: 2}}, 'f')
        self.assertEqual(c.diffs[0]['kind'], 'VALUE')

    def test_embedded_hash_tokens_follow_the_bijection(self):
        d0, d1 = 'dec-' + H[0][:24], 'dec-' + H[1][:24]
        c = g.Cmp([])
        c.walk({'a': d0, 'b': 'gov:' + d0, 'c': 'allowed by decision %s (ledger seq 1)' % d0},
               {'a': d1, 'b': 'gov:' + d1, 'c': 'allowed by decision %s (ledger seq 1)' % d1}, 'f')
        self.assertEqual(c.diffs, [])
        c = g.Cmp([])
        c.walk({'a': d0, 'b': 'gov:' + d0}, {'a': d1, 'b': 'gov:dec-' + H[2][:24]}, 'f')   # inconsistent with the mapping
        self.assertEqual(c.diffs[0]['kind'], 'HASH_MAPPING_INCONSISTENT')
        c = g.Cmp([])
        c.walk({'c': 'allowed by %s (seq 1)' % d0}, {'c': 'refused by %s (seq 1)' % d1}, 'f')     # the text differs
        self.assertEqual(c.diffs[0]['kind'], 'VALUE')

    def test_hash_tree(self):
        a = tree(os.path.join(self.d, 'rec'))
        h1 = g.hash_tree([a])[os.path.realpath(a)]
        h2 = g.hash_tree([a])[os.path.realpath(a)]
        self.assertEqual(h1['tree_sha256'], h2['tree_sha256'])
        self.assertEqual(h1['files'], 4)


if __name__ == '__main__':
    unittest.main()
