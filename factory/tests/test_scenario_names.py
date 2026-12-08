"""Tests of the plain scenario names (factory/scenario_names.py): the one name <-> code table, its Mission Control copy and
the documents that list it.

    python3 -I -B factory/tests/test_scenario_names.py

The table covers exactly the 14 scenarios `odys run --all` runs (planner.OFFERED), in that order, then the 3 healthy
controls (planner.OFFERED_CONTROLS, kind control, run by name only); a name and its code resolve to the same code both
ways, anything else to nothing. The names are display and input only: the family registry's
pinned digest does not change, and the Mission Control copy is byte-identical to what the module generates.
"""
import json
import os
import re
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, REPO)
from factory import families, planner, scenario_names as sn  # noqa: E402

# the owner's names (lead's table), exactly
EXPECTED = {'F01': 'pod-crash', 'F02': 'service-latency', 'F03': 'service-errors', 'F04': 'postgres-lock-contention',
            'F05': 'redis-latency', 'F06': 'bad-deploy', 'F07': 'kafka-consumer-lag', 'F08': 'rabbitmq-consumer-lag',
            'F09': 'object-store-latency', 'DC-1v2': 'chained-latency-pod-crash', 'DC-2v2': 'chained-errors-pod-crash',
            'QW-1v2': 'chained-kafka-lag-pod-crash', 'IC-1': 'errors-plus-bad-deploy', 'IC-2v2': 'errors-plus-pod-crash',
            'HC-1': 'healthy', 'HC-2': 'healthy-harmless-deploy', 'HC-3': 'healthy-traffic-surge'}


class Table(unittest.TestCase):
    def test_covers_exactly_the_fourteen_offered_scenarios_then_the_controls_in_order(self):
        self.assertEqual(sn.CODES, tuple(planner.OFFERED) + tuple(planner.OFFERED_CONTROLS))
        self.assertEqual(sn.CODES, tuple(planner.RUNNABLE))
        self.assertEqual(len(sn.SCENARIOS), 17)
        self.assertEqual(sn.NAME_OF, EXPECTED)
        self.assertEqual(sn.CONTROL_CODES, ('HC-1', 'HC-2', 'HC-3'))

    def test_names_are_unique_plain_and_carry_no_version(self):
        self.assertEqual(len(set(sn.NAMES)), 17)
        self.assertFalse(set(sn.NAMES) & set(sn.CODES))
        for n in sn.NAMES:
            self.assertRegex(n, r'^[a-z][a-z0-9]*(-[a-z0-9]+)*$')
            self.assertNotRegex(n, r'v[0-9]')
            self.assertLessEqual(len(n), 48, 'the odys entry point takes a scenario argument of at most 48 characters')

    def test_kinds_and_members_follow_the_planner(self):
        for name, code, kind, members, injects, remediation, tier in sn.SCENARIOS:
            with self.subTest(code):
                if code in planner.OFFERED_FAMILIES:
                    self.assertEqual((kind, members), ('family', (code,)))
                    self.assertIn(code, families.FAMILIES)
                elif code in planner.OFFERED_CONTROLS:
                    self.assertEqual((kind, members), ('control', ()))
                    self.assertIn(code, planner.CONTROLS)
                    self.assertNotIn(code, families.FAMILIES)
                else:
                    self.assertEqual(kind, 'compound')
                    self.assertEqual(members, tuple(planner.COMPOUNDS[code]['members']))
                    self.assertEqual(sn.COMPOUND_IDS[code], planner.COMPOUNDS[code]['id'])
                self.assertTrue(injects and remediation and tier)
        self.assertEqual(sorted(sn.COMPOUND_IDS), sorted(planner.OFFERED_COMPOUNDS))

    def test_alias_resolution_both_ways(self):
        for code, name in EXPECTED.items():
            with self.subTest(code):
                self.assertEqual(sn.resolve(name), code)
                self.assertEqual(sn.resolve(code), code)
                self.assertEqual(sn.name_of(code), name)
                self.assertEqual(sn.name_of(name), name)
                self.assertEqual(sn.label(code), name)
                self.assertEqual(sn.entry(name), sn.entry(code))
                self.assertEqual(sn.entry(code)['alias'], code)
        self.assertEqual(sn.name_of('V2-DC-1:F02>F01/v2'), 'chained-latency-pod-crash')
        self.assertEqual(sn.name_of('V2-IC-1:F03+F06/v1'), 'errors-plus-bad-deploy')

    def test_unknown_names_are_refused(self):
        for bad in ('', None, 3, 'f01', 'F10', 'POD-CRASH', 'pod_crash', 'pod-crash ', 'DC-1', 'IC-2', 'DC-2', 'QW-1',
                    'chained-latency', 'V2-DC-1:F02>F01/v2', 'E4/v11'):
            with self.subTest(bad):
                self.assertIsNone(sn.resolve(bad))
                self.assertIsNone(sn.entry(bad))
        # a superseded v1 compound and its id keep no name: they are records, not offered scenarios
        self.assertIsNone(sn.name_of('V2-DC-1:F02>F01/v1'))
        self.assertEqual(sn.label('V2-DC-2:F03>F01/v1'), 'V2-DC-2:F03>F01/v1')
        self.assertEqual(sn.label('E4/v11'), 'E4/v11')

    def test_the_names_are_outside_every_hashed_registry(self):
        """The names live in an unhashed table: the family registry and the planner's compound table hold no name."""
        blob = json.dumps({'families': families.FAMILIES, 'compound': families.COMPOUND_CLASSES,
                           'planner': planner.COMPOUNDS, 'controls': planner.CONTROLS}, sort_keys=True, default=str)
        for n in sn.NAMES:
            self.assertNotIn('"%s"' % n, blob)


class MissionControlCopy(unittest.TestCase):
    def test_the_mission_control_copy_is_the_generated_table(self):
        with open(sn.MC_JSON) as f:
            text = f.read()
        self.assertEqual(text, sn.mc_text(), 'regenerate: python3 -I -B factory/scenario_names.py --mc-json')
        copy = json.loads(text)
        self.assertEqual([(e['alias'], e['name']) for e in copy['scenarios']], [(c, EXPECTED[c]) for c in planner.RUNNABLE])
        self.assertEqual([e['kind'] for e in copy['scenarios']][-3:], ['control'] * 3)
        self.assertEqual(copy['compound_ids'], sn.COMPOUND_IDS)


class Documents(unittest.TestCase):
    def read(self, *p):
        with open(os.path.join(REPO, *p)) as f:
            return f.read()

    def test_scenarios_md_lists_every_name_with_its_alias(self):
        doc = self.read('docs', 'SCENARIOS.md')
        for name, code, kind, _m, injects, remediation, tier in sn.SCENARIOS:
            with self.subTest(name):
                row = '| `%s` | `%s` | %s | %s | %s |' % (name, code, injects, remediation, tier)
                self.assertIn(row, doc.splitlines(), 'docs/SCENARIOS.md: the names table has no row %s' % row)

    def test_the_odys_help_lists_every_name(self):
        head = self.read('odys').split('\nset -euo pipefail\n')[0]
        listed = re.search(r'odys scenarios \[--json\].*?Names:(.*?)\n#   odys status', head, re.S).group(1)
        self.assertEqual(re.findall(r'[a-z][a-z0-9-]+', listed), list(sn.NAMES))

    def test_no_version_suffix_in_the_readme_and_the_user_docs(self):
        for p in (('README.md',), ('docs', 'QUICKSTART.md')):
            with self.subTest(p):
                self.assertEqual(re.findall(r'\b(?:DC-1v2|DC-2v2|IC-2v2|QW-1v2)\b', self.read(*p)), [])
        # SCENARIOS.md names the codes only in its alias column
        doc = self.read('docs', 'SCENARIOS.md')
        rows = [ln for ln in doc.splitlines() if re.search(r'\b(?:DC-1v2|DC-2v2|IC-2v2|QW-1v2)\b', ln)]
        self.assertEqual(len(rows), 4, rows)
        self.assertTrue(all(ln.startswith('| `') for ln in rows), rows)


if __name__ == '__main__':
    unittest.main(verbosity=2)
