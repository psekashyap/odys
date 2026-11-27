#!/usr/bin/env python3
"""Merge audit for the ODYS history integration (stdlib; git is only read: ls-tree).

INVARIANT. Every path of the integration result holds the bytes of ONE parent, chosen by an explicit rule, or it is listed
as MERGED BY CONTENT and reviewed by hand. Nothing else is acceptable: a textual merge that silently mixes two sides of a
pinned or safety-relevant file is exactly what this refuses.

Per path, with m / a / b its entry (mode and blob id, or absent) in the merge base, the ODYS tip and the Factory tip:

  rule `force <side>`     that side's entry, whoever changed the path (release-pinned or hash-pinned bytes)
  a == b                  that entry
  only one side changed   the changed side's entry
  rule `prefer <side>`    that side's entry (both sides changed it)
  otherwise               NO RULE: the path must be listed as merged by content, or the plan is refused

Rules file: one `<force|prefer> <odys|factory> <path>` per line; a path ending in `/` is a prefix; the FIRST match wins;
lines starting with `#` are comments. Content-merged file: one path per line (blanks and a CR around it are not part of
the path). This module is the ONLY parser of both files: integrate.sh takes every list it needs from here.

REFUSED (exit 2), in `plan` and in `audit` alike, because such a file decides nothing or decides by accident:
  the rules file holds no rule while the two tips differ; a rule matches no path of the base or of either tip (a typo);
  a listed path is no path of the base or of either tip; a listed path is also forced by a rule; a listed path was not
  changed on both sides (a one-sided change or a deletion is one parent's entry: that is what the rules are for).

  merge_audit.py plan  <repo> --base M --odys A --factory B --rules F [--content-merged F] [--merged-tree T --index-info-out F]
                       [--conflicts-z F --manual-conflicts-out F]
        the decision for every path; exit 1 when a path has no rule. With --merged-tree (the tree `git merge-tree` wrote)
        it also writes the `git update-index -z --index-info` records that turn that tree into the PLANNED tree. With
        --conflicts-z (the NUL-separated names `git merge-tree -z --name-only` listed) the plan names the conflicted
        paths that are listed for a merge by content (`manual_conflicts`; one per line in --manual-conflicts-out).
  merge_audit.py lists <plan.json> --unmerged-z F --out-prefix P
        NUL-separated path lists P.take-odys.z / P.take-factory.z / P.remove.z that apply the plan to a staged merge.
  merge_audit.py audit <repo> --base M --odys A --factory B --rules F [--content-merged F] --result T [--listed-z-out F]
        exit 1 unless T satisfies the invariant. A listed path must exist in T. --listed-z-out: the listed paths,
        NUL-separated, for the conflict-marker check of exactly the paths this audit let through as merged by content.
"""
import argparse
import json
import subprocess
import sys

ZERO = '0' * 40
UNRULED = object()
SIDES = ('odys', 'factory')


def entries(repo, rev):
    """{path: 'mode oid'} for every entry of the tree (files, links, gitlinks)."""
    out = subprocess.run(['git', '-C', repo, 'ls-tree', '-r', '-z', '--full-tree', rev], capture_output=True, check=True).stdout
    res = {}
    for rec in out.split(b'\0'):
        if rec:
            meta, _, path = rec.partition(b'\t')
            mode, _typ, oid = meta.split()
            res[path.decode('utf-8', 'surrogateescape')] = '%s %s' % (mode.decode(), oid.decode())
    return res


def refuse(*why):
    for w in why:
        print('merge_audit: REFUSED: %s' % w, file=sys.stderr)
    raise SystemExit(2)


def load_rules(path):
    rules = []
    with open(path, encoding='utf-8', errors='surrogateescape') as f:
        for n, line in enumerate(f, 1):
            line = line.strip()
            if not line or line.startswith('#'):
                continue
            parts = line.split(None, 2)
            if len(parts) != 3 or parts[0] not in ('force', 'prefer') or parts[1] not in SIDES:
                refuse('%s:%d: expected "<force|prefer> <odys|factory> <path>"' % (path, n))
            rules.append(tuple(parts))
    return rules


def read_list(path):
    """The paths of a content-merged listing, as git names them (UTF-8; undecodable bytes survive as surrogates)."""
    if not path:
        return set()
    with open(path, encoding='utf-8', errors='surrogateescape') as f:
        return {line.strip() for line in f if line.strip() and not line.startswith('#')}


def matches(path, pat):
    return path == pat or (pat.endswith('/') and path.startswith(pat))


def input_problems(M, A, B, rules, merged):
    """Why these rules and this content-merged listing cannot decide the merge ([] = they can). See the module docstring."""
    paths = set(M) | set(A) | set(B)
    why = []
    if not rules and any(A.get(p) != B.get(p) for p in paths):
        why.append('the rules file holds no rule, but the two tips differ: no path would be decided by a rule')
    for strength, side, pat in rules:
        if not any(matches(p, pat) for p in paths):
            why.append('rule "%s %s %s" matches no path of the base or of either tip' % (strength, side, pat))
    for p in sorted(merged):
        m, a, b = M.get(p), A.get(p), B.get(p)
        r = rule_for(p, rules)
        if p not in paths:
            why.append('%r is listed as merged by content, but is no path of the base or of either tip' % p)
        elif r and r[0] == 'force':
            why.append('%s is both forced by the rule "%s %s %s" and listed as merged by content' % ((p,) + r))
        elif a == b or a == m or b == m:
            why.append('%s is listed as merged by content, but was not changed on both sides to different entries: its result '
                       'is one parent\'s entry' % p)
    return why


def rule_for(path, rules):
    for strength, side, pat in rules:
        if matches(path, pat):
            return strength, side, pat
    return None


def decide(path, m, a, b, rules):
    """(expected entry | None for absent | UNRULED, reason, side taken). The table of the module docstring."""
    r = rule_for(path, rules)
    if r and r[0] == 'force':
        return (a if r[1] == 'odys' else b), 'force', r[1]
    if a == b:
        return a, 'same', 'both'
    if a == m:
        return b, 'only-factory-changed', 'factory'
    if b == m:
        return a, 'only-odys-changed', 'odys'
    if r:
        return (a if r[1] == 'odys' else b), 'prefer', r[1]
    return UNRULED, 'both-changed-no-rule', None


def plan(M, A, B, rules, merged, T=None):
    out = {'counts': {}, 'both_changed': [], 'dropped_changes': [], 'unruled': [], 'content_merged': [], 'expect': {},
           'fixes': {}, 'textual_merge_overridden': []}
    info = []
    for p in sorted(set(M) | set(A) | set(B) | set(T or ())):
        m, a, b = M.get(p), A.get(p), B.get(p)
        both = a != b and a != m and b != m
        if p in merged:
            out['counts']['content-merged'] = out['counts'].get('content-merged', 0) + 1
            out['content_merged'].append({'path': p, 'both_changed': both})
            continue
        exp, reason, side = decide(p, m, a, b, rules)
        out['counts'][reason] = out['counts'].get(reason, 0) + 1
        if exp is UNRULED:
            out['unruled'].append(p)
            continue
        if both:
            out['both_changed'].append({'path': p, 'rule': reason, 'takes': side})
        if side in SIDES:
            other, oname = (b, 'factory') if side == 'odys' else (a, 'odys')
            if other != m and other != exp:
                out['dropped_changes'].append({'path': p, 'takes': side, 'drops': oname, 'rule': reason, 'both_changed': both})
        out['expect'][p] = [side if side in SIDES else 'odys', exp is None]
        if T is not None and T.get(p) != exp:
            out['fixes'][p] = 'absent' if exp is None else (side if side in SIDES else 'odys')
            if not both and reason != 'force':
                out['textual_merge_overridden'].append(p)       # git merged it differently (a rename, usually): review
            info.append((0 if exp is None else 1, p, exp))
    recs = b''.join(('%s\t%s' % ('0 ' + ZERO if exp is None else exp, p)).encode('utf-8', 'surrogateescape') + b'\0'
                    for _, p, exp in sorted(info, key=lambda x: (x[0], x[1])))    # removals first
    return out, recs


def audit(M, A, B, R, rules, merged):
    out = {'violations': [], 'content_merged': [], 'provenance': {'odys': 0, 'factory': 0, 'identical-in-both': 0, 'content-merged': 0}}
    for p in sorted(set(M) | set(A) | set(B) | set(R)):
        m, a, b, r = M.get(p), A.get(p), B.get(p), R.get(p)
        if p in merged:
            was = 'absent' if r is None else 'odys bytes' if r == a else 'factory bytes' if r == b else 'merged by content'
            out['content_merged'].append({'path': p, 'result': was})
            out['provenance']['content-merged'] += r is not None
            if r is None:       # a deletion is one side's decision: a rule takes it, a listing never does
                out['violations'].append({'path': p, 'problem': 'listed as merged by content, but absent from the result'})
            continue
        exp, reason, side = decide(p, m, a, b, rules)
        if exp is UNRULED:
            out['violations'].append({'path': p, 'problem': 'both sides changed it and no rule or content-merge listing covers it'})
        elif r != exp:
            out['violations'].append({'path': p, 'problem': 'expected %s (%s), found %s' % (
                'no such path' if exp is None else 'the %s entry' % (side if side in SIDES else 'common'), reason,
                'no such path' if r is None else 'odys bytes' if r == a else 'factory bytes' if r == b else 'bytes of neither parent')})
        elif r is not None:
            out['provenance']['identical-in-both' if a == b else 'odys' if r == a else 'factory'] += 1
    return out


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    for name in ('plan', 'audit'):
        c = sub.add_parser(name)
        c.add_argument('repo')
        for k in ('base', 'odys', 'factory', 'rules'):
            c.add_argument('--' + k, required=True)
        c.add_argument('--content-merged')
        if name == 'plan':
            c.add_argument('--merged-tree')
            c.add_argument('--index-info-out')
            c.add_argument('--conflicts-z')
            c.add_argument('--manual-conflicts-out')
        else:
            c.add_argument('--result', required=True)
            c.add_argument('--listed-z-out')
    ls = sub.add_parser('lists')
    ls.add_argument('plan')
    ls.add_argument('--unmerged-z', required=True)
    ls.add_argument('--out-prefix', required=True)
    a = ap.parse_args(argv)
    if a.cmd == 'lists':
        with open(a.plan) as f:
            pl = json.load(f)
        with open(a.unmerged_z, 'rb') as f:
            unmerged = [x.decode('utf-8', 'surrogateescape') for x in f.read().split(b'\0') if x]
        merged = {c['path'] for c in pl['content_merged']}
        todo = dict(pl['fixes'])
        for p in unmerged:
            if p in merged or p in todo:
                continue
            side, absent = pl['expect'].get(p, ['odys', True])    # a path no tree knows (a conflict artefact): remove it
            todo[p] = 'absent' if absent else side
        for name, key in (('take-odys', 'odys'), ('take-factory', 'factory'), ('remove', 'absent')):
            with open('%s.%s.z' % (a.out_prefix, name), 'wb') as f:
                f.write(b''.join(p.encode('utf-8', 'surrogateescape') + b'\0' for p, k in sorted(todo.items()) if k == key))
        print(json.dumps({k: sum(1 for v in todo.values() if v == k) for k in ('odys', 'factory', 'absent')}, sort_keys=True))
        return 0
    rules, merged = load_rules(a.rules), read_list(a.content_merged)
    M, A, B = entries(a.repo, a.base), entries(a.repo, a.odys), entries(a.repo, a.factory)
    why = input_problems(M, A, B, rules, merged)
    if why:
        refuse(*why)
    if a.cmd == 'plan':
        out, recs = plan(M, A, B, rules, merged, entries(a.repo, a.merged_tree) if a.merged_tree else None)
        if a.index_info_out:
            with open(a.index_info_out, 'wb') as f:
                f.write(recs)
        if a.conflicts_z:
            with open(a.conflicts_z, 'rb') as f:
                out['conflicts'] = sorted({x.decode('utf-8', 'surrogateescape') for x in f.read().split(b'\0') if x})
            out['manual_conflicts'] = [p for p in out['conflicts'] if p in merged]
            if a.manual_conflicts_out:
                with open(a.manual_conflicts_out, 'w', encoding='utf-8', errors='surrogateescape') as f:
                    f.write(''.join(p + '\n' for p in out['manual_conflicts']))
        json.dump(out, sys.stdout, indent=1, sort_keys=True)
        print()
        print('OWNERSHIP PLAN: %d path(s) changed on both sides, %d without a rule, %d merged by content, %d change(s) dropped by rule'
              % (len(out['both_changed']) + len(out['unruled']), len(out['unruled']), len(out['content_merged']),
                 len(out['dropped_changes'])), file=sys.stderr)
        return 1 if out['unruled'] else 0
    out = audit(M, A, B, entries(a.repo, a.result), rules, merged)
    if a.listed_z_out:
        with open(a.listed_z_out, 'wb') as f:
            f.write(b''.join(p.encode('utf-8', 'surrogateescape') + b'\0' for p in sorted(merged)))
    json.dump(out, sys.stdout, indent=1, sort_keys=True)
    print()
    print('OWNERSHIP AUDIT: %d violation(s); %s' % (len(out['violations']), json.dumps(out['provenance'], sort_keys=True)), file=sys.stderr)
    return 1 if out['violations'] else 0


if __name__ == '__main__':
    sys.exit(main())
