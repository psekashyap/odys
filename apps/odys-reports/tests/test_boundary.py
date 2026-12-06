"""The incident reports are never in the decision path: the Brain, the remediation policy and governance, the executor
(the connector) and the evaluator never import the report modules or read what they write (stdlib only, static).

    python3 -I -B apps/odys-reports/tests/test_boundary.py

The import graph is followed from every module of apps/odys-brain, ops/factory/v2/connector, ops/factory/v2/governance.py
and ops/factory/v2/decision_eval.py through every repository module they import (absolute, `v2.`, and relative imports;
contracts/; the Brain package) or load dynamically (importlib.util.spec_from_file_location, SourceFileLoader and the
other loaders, importlib.import_module, __import__, runpy): a dynamic load is followed to the file its string arguments
name (through module-level names and parameter defaults), and one whose target cannot be named that way fails the
test, except the pinned F01 screening load of the gate file its caller names (DYNAMIC). No module reached is under apps/odys-reports. None names what the reports write (their
files and schemas) or the report modules (a dynamic load or a read would have to name them). One exception, pinned to one
line: ops/factory/v2/local_env.py (reached through connector/approvals.py, which takes its home paths) names the report
tool as the path of a child that post_seal launches after the evaluator; it never imports the tool and reads nothing the
reports write.

NOTE: limits of this static check (known, not covered): exec() or compile() of a file's text (exec(open(path).read()))
is not followed as a load; getattr(importlib, 'import_module')(...) and other loaders reached through getattr or an
alias the AST cannot resolve are not seen; and a runtime basename collision (a module of the same name earlier on
sys.path at run time, e.g. a stray grounding.py) is not modelled, since the graph resolves names against the repository.
"""
import ast
import glob
import os
import tempfile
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
# the one dynamic load reached whose target is a run-time argument: the F01 screening tool loads the C12 gate file its
# caller names on the command line (its sha pinned in the screening record); the decision path never names a report there
DYNAMIC = [('ops/factory/records/lr_f01_visibility.py',
            "s = importlib.util.spec_from_file_location('f01v_gate_%s' % sha(gate_path)[:12], gate_path)")]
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


BY_PATH = {'spec_from_file_location', 'SourceFileLoader', 'SourcelessFileLoader', 'ExtensionFileLoader', 'load_source',
           'run_path'}
BY_NAME = {'import_module', '__import__', 'run_module', 'find_spec'}


def _callee(n):
    f = n.func
    return f.attr if isinstance(f, ast.Attribute) else f.id if isinstance(f, ast.Name) else None


def _names(tree):
    """What a bare name stands for in a module: its module-level assignments and the defaults of function parameters."""
    out = {}
    for n in tree.body:
        if isinstance(n, ast.Assign):
            out.update((t.id, n.value) for t in n.targets if isinstance(t, ast.Name))
    for f in ast.walk(tree):
        if isinstance(f, (ast.FunctionDef, ast.AsyncFunctionDef)):
            pos = f.args.posonlyargs + f.args.args
            out.update((a.arg, d) for a, d in zip(pos[len(pos) - len(f.args.defaults):], f.args.defaults))
            out.update((a.arg, d) for a, d in zip(f.args.kwonlyargs, f.args.kw_defaults) if d is not None)
    return out


def _strings(nodes, names=None, depth=0):
    """The string constants of the nodes, in order, a bare name replaced by what it stands for (a few levels deep)."""
    out = []
    for x in nodes:
        for c in ast.walk(x):
            if isinstance(c, ast.Constant) and isinstance(c.value, str):
                out.append(c.value)
            elif isinstance(c, ast.Name) and names and c.id in names and depth < 4 and names[c.id] is not x:
                out.extend(_strings([names[c.id]], names, depth + 1))
    return out


def _dynamic(n, here, names=None):
    """None for a call that loads nothing; else (named, files): whether its string arguments name its target, and the
    repository files they name (a module name outside the repository, the stdlib, names no file)."""
    name = _callee(n)
    if name in BY_PATH:
        args = n.args[1:] if name not in ('run_path',) else n.args[:1]
        parts = [x for s in _strings(args + [k.value for k in n.keywords if k.arg in ('location', 'path', 'path_name')], names)
                 for x in s.split('/') if x]
        found = []
        for base in [here] + SEARCH + [REPO]:
            for i in range(len(parts)):
                cand = os.path.join(base, *parts[i:])
                if parts and parts[-1].endswith('.py') and os.path.isfile(cand):
                    found.append(os.path.realpath(cand))
        return bool(found), found
    if name in BY_NAME:
        mods = _strings(n.args[:1] + [k.value for k in n.keywords if k.arg == 'name'], names)
        return bool(mods), [p for p in (_resolve(m.lstrip('.'), here, 0) for m in mods) if p]
    return None


def unresolved(path):
    """The dynamic loads of a module whose target no string argument names: their source lines."""
    with open(path) as f:
        src = f.read()
    tree, lines = ast.parse(src, path), src.splitlines()
    names = _names(tree)
    return [lines[n.lineno - 1].strip() for n in ast.walk(tree)
            if isinstance(n, ast.Call) and (_dynamic(n, os.path.dirname(path), names) or (True,))[0] is False]


def imports(path):
    with open(path) as f:
        tree = ast.parse(f.read(), path)
    here = os.path.dirname(path)
    names = _names(tree)
    out = set()
    for n in ast.walk(tree):
        if isinstance(n, ast.Call):
            out.update((_dynamic(n, here, names) or (None, ()))[1])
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

    def test_a_module_loaded_from_a_file_path_or_by_name_is_followed(self):
        with tempfile.TemporaryDirectory() as d:
            mod = os.path.join(d, 'loader.py')
            with open(os.path.join(d, 'sibling.py'), 'w') as f:
                f.write('')
            with open(mod, 'w') as f:
                f.write("""import importlib, importlib.util, os, runpy
from importlib.machinery import SourceFileLoader
REPO = os.environ['R']
importlib.util.spec_from_file_location('g', os.path.join(REPO, 'apps', 'odys-reports', 'grounding.py'))
SourceFileLoader('s', os.path.join(os.path.dirname(__file__), 'sibling.py'))
importlib.import_module('report_input')
runpy.run_path(os.path.join(REPO, 'apps', 'odys-reports', 'template.py'))
__import__('providers')
""")
            got = {os.path.relpath(p, REPO) if p.startswith(os.path.realpath(REPO)) else os.path.basename(p) for p in imports(mod)}
        self.assertTrue({'apps/odys-reports/grounding.py', 'sibling.py', 'apps/odys-reports/report_input.py',
                         'apps/odys-reports/template.py', 'apps/odys-reports/providers.py'} <= got, got)

    def test_every_dynamic_load_in_the_decision_path_resolves_to_a_file(self):
        """A load whose target cannot be named statically could reach anything: none is allowed in the decision path."""
        found = [(os.path.relpath(p, REPO), line) for p in sorted(self.reached) for line in unresolved(p)]
        self.assertIn(found, ([], DYNAMIC), 'only the pinned run-time gate load cannot be named statically')
        rel = {os.path.relpath(p, REPO) for p in self.reached}
        if 'ops/factory/v2/world_images.py' in rel:
            self.assertIn('ops/factory/v2/f06_image_verify.py', rel, 'world_images.py loads it from a file path')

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
