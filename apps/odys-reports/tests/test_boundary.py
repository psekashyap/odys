"""The incident reports are never in the decision path: the Brain, the remediation policy and governance, the executor
(the connector) and the evaluator never import the report modules or read what they write (stdlib only, static).

    python3 -I -B apps/odys-reports/tests/test_boundary.py

The import graph is followed from every module of apps/odys-brain, ops/factory/v2/connector, ops/factory/v2/governance.py
and ops/factory/v2/decision_eval.py through every repository module they import (absolute, `v2.`, and relative imports;
contracts/; the Brain package). No module reached is under apps/odys-reports. None names what the reports write (their
files and schemas) or the report modules (a dynamic load or a read would have to name them). One exception, pinned to one
line: ops/factory/v2/local_env.py (reached through connector/approvals.py, which takes its home paths) names the report
tool as the path of a child that post_seal launches after the evaluator; it never imports the tool and reads nothing the
reports write.
"""
import ast
import glob
import os
import unittest

TESTS = os.path.dirname(os.path.abspath(__file__))
APP = os.path.dirname(TESTS)
REPO = os.path.dirname(os.path.dirname(APP))
V2 = os.path.join(REPO, 'ops', 'factory', 'v2')
ROOTS = (sorted(glob.glob(os.path.join(REPO, 'apps', 'odys-brain', '**', '*.py'), recursive=True))
         + sorted(glob.glob(os.path.join(V2, 'connector', '*.py')))
         + [os.path.join(V2, 'governance.py'), os.path.join(V2, 'decision_eval.py')])
SEARCH = [os.path.join(REPO, 'ops', 'factory'), os.path.join(REPO, 'contracts'), os.path.join(REPO, 'apps', 'odys-brain'), APP]
OUTPUT_NAMES = ('INCIDENT-REPORT', 'REPORT-STEP', 'odys.incident-report', 'report_input', 'grounding.check', 'incident-report')
TOOL_NAMES = ('odys-reports', 'incident_report')
LAUNCHER = ('ops/factory/v2/local_env.py',
            "REPORTS = os.path.join(lab_env.REPO, 'apps', 'odys-reports', 'incident_report.py')     # launched as a child, never imported")


def _resolve(name, here, level):
    """The repository file a module name refers to, or None (stdlib, third party)."""
    parts = name.split('.') if name else []
    bases = [here] if level else SEARCH + [here]
    if level:
        for _ in range(level - 1):
            bases = [os.path.dirname(b) for b in bases]
    for b in bases:
        p = os.path.join(b, *parts)
        for cand in (p + '.py', os.path.join(p, '__init__.py')):
            if parts and os.path.isfile(cand):
                return os.path.realpath(cand)
    return None


def imports(path):
    tree = ast.parse(open(path).read(), path)
    here = os.path.dirname(path)
    out = set()
    for n in ast.walk(tree):
        if isinstance(n, ast.Import):
            for a in n.names:
                out.add(_resolve(a.name, here, 0))
        elif isinstance(n, ast.ImportFrom):
            base = _resolve(n.module or '', here, n.level) if n.module else None
            out.add(base)
            for a in n.names:
                out.add(_resolve(((n.module + '.') if n.module else '') + a.name, here, n.level))
    return {p for p in out if p}


def closure():
    seen, todo = set(), [os.path.realpath(p) for p in ROOTS]
    while todo:
        p = todo.pop()
        if p in seen:
            continue
        seen.add(p)
        todo.extend(imports(p) - seen)
    return seen


class Boundary(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.reached = closure()

    def test_the_graph_is_followed(self):
        rel = {os.path.relpath(p, REPO) for p in self.reached}
        for must in ('ops/factory/v2/governance.py', 'ops/factory/v2/connector/engine.py', 'contracts/odys_contracts.py',
                     'ops/factory/v2/decision_eval.py', 'ops/factory/v2/common.py'):
            self.assertIn(must, rel)
        self.assertTrue(any(r.startswith('apps/odys-brain/odys_brain/') for r in rel))

    def test_no_decision_path_module_imports_a_report_module(self):
        app = os.path.realpath(APP) + os.sep
        self.assertEqual(sorted(os.path.relpath(p, REPO) for p in self.reached if p.startswith(app)), [])

    def test_no_decision_path_module_names_what_the_reports_write(self):
        for p in sorted(self.reached):
            with open(p) as f:
                text = f.read()
            for name in OUTPUT_NAMES:
                self.assertNotIn(name, text, os.path.relpath(p, REPO))

    def test_only_the_post_seal_launcher_line_names_the_report_tool(self):
        hits = []
        for p in sorted(self.reached):
            with open(p) as f:
                for line in f:
                    if any(n in line for n in TOOL_NAMES):
                        hits.append((os.path.relpath(p, REPO), line.strip()))
        self.assertIn(hits, ([], [LAUNCHER]))
        with open(os.path.join(REPO, LAUNCHER[0])) as f:
            tree = ast.parse(f.read())
        uses = [n for n in ast.walk(tree) if isinstance(n, ast.Name) and n.id == 'REPORTS' and isinstance(n.ctx, ast.Load)]
        self.assertEqual(len(uses), 1, 'REPORTS is used once: the argv of the report child')


if __name__ == '__main__':
    unittest.main()
