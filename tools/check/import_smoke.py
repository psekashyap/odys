"""Import smoke for `odys check`: every Python source of the product compiles, and every entry module imports (stdlib).

  python3 -I -B tools/check/import_smoke.py stdlib      # control plane, evaluators, post-seal tools, Brain, incident reports, contracts
  <models venv python> -I -B tools/check/import_smoke.py models   # the model-runtime modules, which need the pinned packages

It imports; it runs nothing. A module that starts work at import time, or that no longer imports after an integration, is a
defect this catches in seconds. Every module imports with the standard library alone (the model modules load their pinned
packages lazily); the `models` group re-imports the model modules under the pinned runtime itself.
"""
import glob
import importlib
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
COMPILE = ('ops/factory/v2', 'apps/odys-demo', 'apps/odys-brain', 'apps/odys-models', 'apps/odys-reports', 'contracts', 'tools/check',
           'tools/integration')


def modules(directory, package=None):
    names = sorted(os.path.basename(p)[:-3] for p in glob.glob(os.path.join(REPO, directory, '*.py')))
    return [(package + '.' + n if package else n) for n in names if n != '__init__' and not n.startswith('test_')]


def main(argv):
    group = argv[1] if len(argv) > 1 else 'stdlib'
    if group not in ('stdlib', 'models'):
        print('usage: import_smoke.py stdlib|models')
        return 2
    bad, compiled = [], 0
    if group == 'stdlib':
        for d in COMPILE:
            for root, dirs, files in os.walk(os.path.join(REPO, d)):
                dirs[:] = [x for x in dirs if x not in ('__pycache__', 'node_modules')]
                for f in files:
                    if f.endswith('.py'):
                        p = os.path.join(root, f)
                        try:
                            with open(p, 'rb') as fh:
                                compile(fh.read(), p, 'exec')
                            compiled += 1
                        except SyntaxError as e:
                            bad.append('%s does not compile: %s' % (os.path.relpath(p, REPO), e))
    for p in ('ops/factory', 'contracts', 'apps/odys-demo', 'apps/odys-brain', 'apps/odys-models', 'apps/odys-reports'):
        sys.path.insert(0, os.path.join(REPO, p))
    want = modules('ops/factory/v2', 'v2') + modules('ops/factory/v2/tools', 'v2.tools') + modules('ops/factory/v2/evaluator', 'v2.evaluator') \
        + modules('contracts') + modules('apps/odys-demo') + modules('apps/odys-brain') + modules('apps/odys-brain/odys_brain', 'odys_brain') \
        + modules('apps/odys-models/odys_models', 'odys_models') + modules('apps/odys-reports')
    if group == 'models':
        want = modules('apps/odys-models/odys_models', 'odys_models')
    argv_before = list(sys.argv)
    sys.argv = [sys.argv[0]]                       # a module that parses arguments at import time fails loudly here
    imported = 0
    for name in want:
        try:
            importlib.import_module(name)
            imported += 1
        except BaseException as e:                 # noqa: BLE001 - SystemExit at import time is a finding too
            bad.append('%s does not import: %s: %s' % (name, type(e).__name__, str(e)[:200]))
    sys.argv = argv_before
    for b in bad:
        print('IMPORT SMOKE FAILED: %s' % b)
    print('import smoke (%s): %d source file(s) compiled, %d of %d module(s) imported, %d problem(s)' % (group, compiled, imported, len(want), len(bad)))
    return 1 if bad or not imported else 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
