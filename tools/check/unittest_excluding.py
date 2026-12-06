#!/usr/bin/env python3
"""Run one unittest file without the tests a check profile declares UNAVAILABLE (stdlib).

  python3 -I -B tools/check/unittest_excluding.py --exclude MODULE.Class.test [--exclude ...] [--durations N] FILE

fast_check.py uses it for an item's `unittest` command when the chosen profile declares some of that file's tests
UNAVAILABLE (they need private lab evidence, the lab store or a Git history that an export does not hold). The file runs
exactly as `python3 -I -B FILE` runs it, as __main__ with its own main block (which may set up sys.path or the
environment first), except that its call of unittest.main() builds the suite, removes exactly the declared ids and runs
the rest with the standard text runner, whose summary ("Ran N tests in", "OK (skipped=N)") the check parses as for the
file run on its own. An id is MODULE.Class.test, MODULE being FILE without its directory and `.py` (where the file run
on its own reports __main__.Class.test). A removed test is not run and is not a skip.

It refuses (exit 2) when a declared id names no test of the file, printing one line
"UNAVAILABLE DECLARATION MATCHES NO TEST: <id>" for each and running no test, so that a declaration cannot outlive its
test; when every test of the file is declared (the command is then what is UNAVAILABLE); and when the file does not run
its tests through unittest.main(), since then none could be removed.
Exit: as unittest.main: 0 every remaining test passed | 1 a test failed | 5 no test ran; 2 refused.
"""
import argparse
import os
import runpy
import sys
import types
import unittest

STALE = 'UNAVAILABLE DECLARATION MATCHES NO TEST: %s'


class Done(Exception):
    def __init__(self, code):
        super().__init__(code)
        self.code = code


def flatten(suite):
    for t in suite:
        if isinstance(t, unittest.TestSuite):
            yield from flatten(t)
        else:
            yield t


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--exclude', action='append', default=[], metavar='ID')
    ap.add_argument('--durations', type=int, metavar='N', help='list the N slowest tests, as unittest --durations (Python 3.12+)')
    ap.add_argument('file')
    a = ap.parse_args(argv)
    name = os.path.splitext(os.path.basename(a.file))[0]
    gone = set(a.exclude)
    other = sorted(x for x in gone if x.split('.')[0] != name)
    if other:
        for x in other:
            print(STALE % x)
        print('refused: the ids are not tests of module %s' % name)
        return 2
    called = []                                 # the result of each unittest.main() call of the file

    def excluding_main(module='__main__', defaultTest=None, argv=None, testRunner=None, testLoader=unittest.defaultTestLoader,
                       exit=True, verbosity=1, failfast=None, catchbreak=None, buffer=None, warnings=None, **_):
        if defaultTest is not None or (argv is not None and len(argv) > 1) or testRunner is not None:
            print('refused: %s calls unittest.main() with a test selection or runner of its own: declared tests cannot be removed' % a.file)
            raise Done(2)
        mod = sys.modules[module] if isinstance(module, str) else module
        tests = list(flatten(testLoader.loadTestsFromModule(mod)))
        public = {t: name + t.id()[len('__main__'):] if t.id().startswith('__main__.') else t.id() for t in tests}
        stale = sorted(gone - set(public.values()))
        if stale:
            for x in stale:
                print(STALE % x)
            print('refused: %d declared UNAVAILABLE test(s) are not tests of %s; no test was run' % (len(stale), a.file))
            raise Done(2)
        if tests and not set(public.values()) - gone:
            print('refused: every test of %s is declared UNAVAILABLE: declare its command UNAVAILABLE instead' % a.file)
            raise Done(2)
        for x in sorted(gone):
            print('UNAVAILABLE, not run: %s' % x)
        sys.stdout.flush()
        if warnings is None and not sys.warnoptions:
            warnings = 'default'                # as unittest.main
        extra = {'durations': a.durations} if a.durations is not None else {}
        runner = unittest.TextTestRunner(verbosity=verbosity, failfast=failfast, buffer=buffer, warnings=warnings, **extra)
        result = runner.run(unittest.TestSuite(t for t in tests if public[t] not in gone))
        called.append(result)
        if not exit:
            return types.SimpleNamespace(result=result)
        raise Done(5 if result.testsRun == 0 and not result.skipped else 0 if result.wasSuccessful() else 1)

    sys.argv = [a.file]                         # what the file sees when it runs on its own
    unittest.main = excluding_main
    try:
        runpy.run_path(a.file, run_name='__main__')
    except Done as d:
        return d.code
    if not called:
        print('refused: %s does not run its tests through unittest.main(): declared tests cannot be removed' % a.file)
        return 2
    return 0 if all(r.wasSuccessful() for r in called) else 1


if __name__ == '__main__':
    sys.exit(main())
