#!/usr/bin/env python3
"""The Go test selection of a check profile, for a caller that runs `go test` itself (stdlib).

The release builder (tools/day9/release/portable-check.sh) runs the Go tests of the frozen arena module inside the pinned
image, where `odys check` cannot run them. So that there is ONE list of the tests a public export cannot run, the builder
takes it from the same place as `odys check --profile export`: the UNAVAILABLE declarations of the item in
tools/check/manifest.json, read and judged by the functions of tools/check/fast_check.py (declaration_problem,
go_listing, go_selection). This file holds no test name and no package name.

  select  --manifest FILE --profile P --item ID --cwd DIR --go-test 'ARGS' --listing FILE --out DIR
      FILE of --listing is the output of `go test -count=1 -json -list '.*' <packages>`: every top-level test there is.
      Refused (exit 2, nothing written): a malformed manifest or declaration; an item that is absent, declared
      UNAVAILABLE as a whole or by command, or whose only command is not `go test ARGS` in DIR (the declarations are
      then about another set of packages); a declaration that matches no listed test (stale) or is not a Go test; a
      skip pattern that would remove an undeclared test of the same name in another package; an empty listing; a
      selection that leaves no test. Writes DIR/selection.json and DIR/skip-pattern (the exact `-skip` value, empty
      when nothing is declared) and prints one GO_TEST_UNAVAILABLE line per declared test, with its reason, and
      GO_TEST_SELECTION listed=N unavailable=U eligible=E.

  ran     --selection DIR --events FILE --rc N
      FILE is the output of `go test -count=1 -json [-skip PATTERN] <packages>`, N the exit status of that command.
      Exit 0 only if N is 0 and EVERY eligible test of the selection reached pass or skip, none failed, no declared
      UNAVAILABLE test ran, no test outside the listing ran, and the number of skipped tests and subtests is the one
      the manifest declares for the item (the rule of `odys check`). A test that did not run is named. Prints
      GO_TEST_RAN eligible=E passed=P failed=F self_skipped=S skipped_with_subtests=K declared_skips=D unavailable_not_run=U.

Nothing here runs Go, a container or a network call.
"""
import argparse
import hashlib
import json
import os
import re
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import fast_check as fc  # noqa: E402

SCHEMA = 'odys.check.go-selection.v1'
PATTERN = re.compile(r'^\^\([A-Za-z0-9_]+(\|[A-Za-z0-9_]+)*\)\$$')


class Refused(Exception):
    pass


def item_of(man, profile, item_id):
    """(item, {(package directory, test): reason}) of a profile, judged as fast_check.main judges a manifest."""
    if not isinstance(man, dict) or not isinstance(man.get('items'), list) or not isinstance(man.get('profiles'), dict):
        raise Refused('the manifest has no items or no profiles')
    prof = man['profiles'].get(profile)
    if not isinstance(prof, dict):
        raise Refused('the manifest has no profile %r' % profile)
    excluded, unavailable = prof.get('exclude') or {}, prof.get('unavailable') or {}
    replace, add = prof.get('replace') or {}, prof.get('add') or []
    if not isinstance(add, list) or any(not isinstance(i, dict) or 'id' not in i for i in add):
        raise Refused('profile %s: add must be a list of items' % profile)
    items = man['items'] + add
    ids = [i.get('id') for i in items if isinstance(i, dict)]
    if len(ids) != len(items) or len(set(ids)) != len(ids):
        raise Refused('item ids must be present and unique')
    why = fc.declaration_problem(items, profile, unavailable, replace, excluded)
    if why:
        raise Refused(why)
    items = [dict(i, **replace[i['id']]) if i['id'] in replace else i for i in items]
    found = [i for i in items if i['id'] == item_id]
    if not found:
        raise Refused('profile %s has no item %s' % (profile, item_id))
    if item_id in excluded:
        raise Refused('profile %s excludes item %s: nothing may be selected from an item that does not run' % (profile, item_id))
    decl = unavailable.get(item_id) or {}
    if 'reason' in decl or decl.get('commands'):
        raise Refused('profile %s declares item %s, or a command of it, UNAVAILABLE as a whole: only single tests may be left out here' % (profile, item_id))
    tests = decl.get('tests') or {}
    not_go = sorted(t for t in tests if ':' not in t)
    if not_go:
        raise Refused('item %s declares tests that are not Go tests: %s' % (item_id, ', '.join(not_go)))
    return found[0], {tuple(t.split(':')): r for t, r in tests.items()}


def select(a):
    with open(a.manifest, 'rb') as f:
        raw = f.read()
    try:
        man = json.loads(raw)
    except ValueError as e:
        raise Refused('the manifest is not JSON (%s)' % e)
    item, go_tests = item_of(man, a.profile, a.item)
    cmds = item.get('commands') or []
    if len(cmds) != 1 or cmds[0].get('go_test') != a.go_test.split() or cmds[0].get('cwd', '') != a.cwd or cmds[0].get('run'):
        raise Refused('item %s does not run exactly `go test %s` in %s: its declarations are about other packages' % (a.item, a.go_test, a.cwd))
    with open(a.listing, encoding='utf-8', errors='replace') as f:
        listed = fc.go_listing(f.read())
    if not listed:
        raise Refused('the listing names no test')
    skip, mine, collateral = fc.go_selection(go_tests, listed)
    stale = sorted('%s:%s' % t for t in set(go_tests) - mine)
    if stale:
        raise Refused('UNAVAILABLE declaration(s) match no Go test of the item (stale): %s' % ', '.join(stale))
    if collateral:
        raise Refused('the skip pattern of the UNAVAILABLE Go tests would also remove the undeclared %s' % ', '.join(collateral))
    gone = {(pkg, t): d for pkg, t in listed for d in go_tests if d[1] == t and (pkg == d[0] or pkg.endswith('/' + d[0]))}
    if len(gone) != len(go_tests):
        raise Refused('%d declaration(s) select %d listed test(s): each declaration must select exactly one' % (len(go_tests), len(gone)))
    eligible = sorted(listed - set(gone))
    if not eligible:
        raise Refused('the selection leaves no test to run')
    pattern = '^(%s)$' % '|'.join(skip) if skip else ''
    if pattern and not PATTERN.match(pattern):
        raise Refused('the skip pattern %r is not a plain alternation of test names' % pattern)
    os.makedirs(a.out, exist_ok=True)
    doc = {'schema': SCHEMA, 'manifest_sha256': hashlib.sha256(raw).hexdigest(), 'profile': a.profile, 'item': a.item,
           'go_test': a.go_test.split(), 'cwd': a.cwd, 'skip_pattern': pattern,
           'declared_skips': (item.get('declared_skips') or {}).get('count', 0),
           'unavailable': [{'package': p, 'test': t, 'declared': '%s:%s' % d, 'reason': go_tests[d]} for (p, t), d in sorted(gone.items())],
           'eligible': [list(x) for x in eligible]}
    for name, body in (('selection.json', json.dumps(doc, indent=1, sort_keys=True) + '\n'), ('skip-pattern', pattern + '\n')):
        with open(os.path.join(a.out, name), 'x') as f:
            f.write(body)
    for u in doc['unavailable']:
        print('GO_TEST_UNAVAILABLE %s -- %s' % (u['declared'], u['reason']))
    print('GO_TEST_SELECTION listed=%d unavailable=%d eligible=%d profile=%s item=%s manifest_sha256=%s' % (
        len(listed), len(gone), len(eligible), a.profile, a.item, doc['manifest_sha256']))
    return 0


def ran(a):
    with open(os.path.join(a.selection, 'selection.json')) as f:
        doc = json.load(f)
    if doc.get('schema') != SCHEMA:
        raise Refused('not a selection of this tool')
    eligible = {tuple(x) for x in doc['eligible']}
    gone = {(u['package'], u['test']) for u in doc['unavailable']}
    end, out, skipped_all, pkg_end, seen = {}, {}, 0, {}, set()
    with open(a.events, encoding='utf-8', errors='replace') as f:
        for line in f:
            if not line.startswith('{'):
                continue
            try:
                e = json.loads(line)
            except ValueError:
                continue
            pkg, test, act = e.get('Package'), e.get('Test'), e.get('Action')
            if not pkg:
                continue
            if not test:
                if act in ('pass', 'fail', 'skip'):
                    pkg_end[pkg] = act
                elif act == 'output' and pkg_end.get(pkg) is None:
                    out.setdefault((pkg, None), []).append(e.get('Output') or '')
                continue
            top = (pkg, test.split('/')[0])
            seen.add(top)
            if act == 'output':
                out.setdefault(top, []).append(e.get('Output') or '')
            elif act in ('pass', 'fail', 'skip'):
                skipped_all += act == 'skip'
                if '/' not in test:
                    end[top] = act
                    if act != 'fail':
                        out.pop(top, None)
    problems = []
    ran_gone = sorted('%s:%s' % x for x in seen & gone)
    if ran_gone:
        problems.append('declared UNAVAILABLE test(s) ran: %s' % ', '.join(ran_gone))
    extra = sorted('%s:%s' % x for x in seen - eligible - gone)
    if extra:
        problems.append('test(s) outside the listing ran: %s' % ', '.join(extra[:20]))
    missing = sorted('%s:%s' % x for x in eligible if x not in end)
    if missing:
        problems.append('%d eligible test(s) did not run to an end: %s%s' % (len(missing), ', '.join(missing[:20]), ' ...' if len(missing) > 20 else ''))
    failed = sorted(x for x in eligible if end.get(x) == 'fail')
    for x in failed:
        print('--- FAIL %s:%s\n%s' % (x[0], x[1], ''.join(out.get(x, []))[-6000:]))
    for pkg in sorted(p for p, r in pkg_end.items() if r == 'fail'):
        print('FAIL package %s\n%s' % (pkg, ''.join(out.get((pkg, None), []))[-3000:]))
    if failed:
        problems.append('%d test(s) failed: %s' % (len(failed), ', '.join('%s:%s' % x for x in failed[:40])))
    bad_pkgs = sorted(p for p, r in pkg_end.items() if r == 'fail')
    if bad_pkgs:
        problems.append('%d package(s) failed: %s' % (len(bad_pkgs), ', '.join(bad_pkgs[:20])))
    if a.rc != 0:
        problems.append('go test exited %d' % a.rc)
    if skipped_all != doc['declared_skips']:
        problems.append('%d test(s) were skipped; the manifest declares %d' % (skipped_all, doc['declared_skips']))
    passed = sum(1 for x in eligible if end.get(x) == 'pass')
    self_skipped = sum(1 for x in eligible if end.get(x) == 'skip')
    print('GO_TEST_RAN eligible=%d passed=%d failed=%d self_skipped=%d skipped_with_subtests=%d declared_skips=%d unavailable_not_run=%d packages_ok=%d' % (
        len(eligible), passed, len(failed), self_skipped, skipped_all, doc['declared_skips'], len(gone),
        sum(1 for r in pkg_end.values() if r == 'pass')))
    for p in problems:
        print('GO_TEST_REFUSED ' + p)
    return 1 if problems else 0


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    sub = ap.add_subparsers(dest='cmd', required=True)
    s = sub.add_parser('select', allow_abbrev=False)
    for k in ('manifest', 'profile', 'item', 'cwd', 'go-test', 'listing', 'out'):
        s.add_argument('--' + k, required=True)
    r = sub.add_parser('ran', allow_abbrev=False)
    r.add_argument('--selection', required=True)
    r.add_argument('--events', required=True)
    r.add_argument('--rc', type=int, required=True)
    a = ap.parse_args(argv)
    try:
        return select(a) if a.cmd == 'select' else ran(a)
    except Refused as e:
        print('GO_TEST_REFUSED %s' % e)
        return 2
    except (OSError, ValueError, KeyError, TypeError) as e:
        print('GO_TEST_REFUSED %s: %s' % (type(e).__name__, e))
        return 2


if __name__ == '__main__':
    sys.exit(main())
