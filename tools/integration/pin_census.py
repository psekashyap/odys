#!/usr/bin/env python3
"""Pin census (stdlib; git is only read: ls-tree / cat-file).

A 64-hex literal in a tracked text file that equals the sha256 of a tracked file IN THE SAME TREE is a LIVE PIN
(holder -> target). No hand-kept list exists: seq2_2_pins.sha256, decision_eval_seq2.FROZEN, the operator-script pins, the
Go ToolPins, SHA256SUMS files and the research custody manifests are all found the same way.

SEVERAL IDENTICAL FILES. When more than one file of the tree holds the bytes, the targets of the pin are the files the
holder NAMES: those whose full path stands in its text (`ops/x/a.py`, `$REPO/ops/x/a.py`) and those of which a path in
its text is the trailing part (`a.py`, `x/a.py`: a name relative to some directory, usually the holder's own). A manifest
of some other tree that lists `lib/pkg/__init__.py` names no `ops/x/__init__.py`. A holder that names none of the
identical files pins them all, with one exception: the sha256 of the EMPTY file identifies no file (a tree has dozens),
so such a holder pins no path.

DRIFT: a pin that was live in a parent against a target PATH, whose holder still carries the literal in the result, while
that path no longer holds those bytes in the result. A copy of the old bytes somewhere else does not keep the pin alive: a
gate that checks `<sha256>  <path>` fails all the same (`bytes_now_at` says where the bytes are, as information). One entry
per (holder, literal, target path). Every entry is live in at least one parent and broken in the result, so each one needs
a decision:

  introduced                no parent holds the result's holder and target bytes together: the MERGE made the pin stale.
  broken_live_in_a_parent   one parent already holds exactly these holder and target bytes (`inherited_from`: the pin was
                            stale there), but the pin is LIVE in another parent (`live_in`): a gate that passes at that
                            tip fails in the result. Never waved through as "inherited".
  Both refuse (exit 1) unless the (holder, target) pair is explicitly accepted:
  accepted                  listed in --accepted (`<holder> <target>` per line). For DOCUMENTS only: a holder under docs/
                            that git does not record as executable. Any other holder named there is REFUSED (exit 2).
  accepted_enforcing        listed in --accepted-enforcing (`<holder> <target> <reason...>` per line; the reason is
                            mandatory). For holders that ENFORCE something (a script, a pin file, a module); each one is
                            printed with its reason on every run.
  pending                   the holder or the target is listed in --pending (content still to be merged by hand).

  python3 -I -B pin_census.py census <repo> <tree-ish>
  python3 -I -B pin_census.py drift  <repo> --parent <tree-ish> [--parent <tree-ish>] --result <tree-ish>
                                     [--accepted FILE] [--accepted-enforcing FILE] [--pending FILE]
        exit 0 nothing left to decide | 1 drift that is neither accepted nor pending | 3 only pending drift | 2 REFUSED
  python3 -I -B pin_census.py frozen <repo> <listing>
        FROZEN PATHS: `<git object id> <path>` per line. Exit 1 unless HEAD holds exactly that tree or blob at every listed
        path and nothing under it is modified, staged, untracked or IGNORED, and no index entry under it carries a flag
        that hides an edit from `git status` (skip-worktree, assume-unchanged). For subtrees no development session may
        change (frozen research, the release-pinned arena, the human-only operator scripts, CLAUDE.md).
"""
import argparse
import hashlib
import json
import os
import re
import subprocess
import sys

HEX64 = re.compile(rb'(?<![0-9a-fA-F])[0-9a-f]{64}(?![0-9a-fA-F])')
PATHLIKE = re.compile(rb'[A-Za-z0-9_.+@%~/-]+')
MAX_SCAN = 4 << 20            # literals are searched only in text files up to this size; every file is hashed
EMPTY = hashlib.sha256(b'').hexdigest()


def refuse(msg):
    print('pin_census: REFUSED: %s' % msg, file=sys.stderr)
    raise SystemExit(2)


def tree(repo, rev):
    """{path: (sha256 of the file, frozenset of 64-hex literals in it, git mode, {literal: the identical files it names})}
    for every regular file of the tree. The last item has an entry only for a literal that several other files match."""
    ls = subprocess.run(['git', '-C', repo, 'ls-tree', '-r', '-z', '--full-tree', rev], capture_output=True, check=True).stdout
    ents = []
    for rec in ls.split(b'\0'):
        if rec:
            meta, _, path = rec.partition(b'\t')
            mode, typ, oid = meta.split()
            if typ == b'blob' and mode != b'120000':
                ents.append((path.decode('utf-8', 'surrogateescape'), oid, mode.decode()))
    out, holders, by = {}, {}, {}
    p = subprocess.Popen(['git', '-C', repo, 'cat-file', '--batch'], stdin=subprocess.PIPE, stdout=subprocess.PIPE)

    def blob(path, oid):
        p.stdin.write(oid + b'\n')
        p.stdin.flush()
        head = p.stdout.readline().split()
        if len(head) != 3 or head[1] != b'blob':
            raise SystemExit('pin_census: unexpected cat-file answer for %s: %r' % (path, head))
        data = p.stdout.read(int(head[2]))
        p.stdout.read(1)
        return data

    try:
        for path, oid, mode in ents:
            data = blob(path, oid)
            out[path] = (hashlib.sha256(data).hexdigest(), literals(data), mode, {})
            by.setdefault(out[path][0], []).append(path)
            if out[path][1]:
                holders[path] = oid
        for holder, oid in holders.items():       # read again only the holders that must say which identical file they mean
            several = {s: [x for x in by.get(s, ()) if x != holder] for s in out[holder][1]}
            several = {s: c for s, c in several.items() if len(c) > 1}
            if several:
                names = Names(blob(holder, oid))
                out[holder][3].update((s, names.among(c)) for s, c in several.items())
    finally:
        p.stdin.close()
        p.stdout.close()
        p.wait()
    return out


class Names:
    """The paths that stand in a holder's text, to tell which of several identical files it means (module docstring)."""

    def __init__(self, data):
        self.paths, self.tails = set(), set()
        for tok in set(PATHLIKE.findall(data)):
            tok = tok.decode().rstrip('.').strip('/')         # `see ops/x/a.py.` still names the file
            if tok:
                self.paths.add(tok)
                parts = tok.split('/')
                self.tails.update('/'.join(parts[i:]) for i in range(len(parts)))

    def among(self, candidates):
        return frozenset(x for x in candidates
                         if x in self.tails or any(x.split('/', i)[-1] in self.paths for i in range(1, x.count('/') + 1)))


def literals(data):
    if len(data) > MAX_SCAN or b'\0' in data[:8192]:
        return frozenset()
    return frozenset(m.decode() for m in HEX64.findall(data))


def census(t):
    """[{holder, sha256, targets}] of the live pins of one tree (several identical files: see the module docstring)."""
    by = {}
    for path, v in t.items():
        by.setdefault(v[0], []).append(path)
    pins = []
    for holder, v in sorted(t.items()):
        for s in sorted(v[1]):
            tg = sorted(x for x in by.get(s, []) if x != holder)
            if len(tg) > 1:
                tg = sorted(v[3].get(s, ())) or ([] if s == EMPTY else tg)
            if tg:
                pins.append({'holder': holder, 'sha256': s, 'targets': tg})
    return pins


def drift(parents, result):
    """Every pin live in a parent and broken in the result, once per (holder, literal, target path): see the module
    docstring. `live_in`: the parents in which the holder pins that path; `inherited_from`: the parents that already hold
    exactly the result's holder and target bytes; `bytes_now_at`: the files of the result that hold the pinned bytes."""
    at = {}
    for path, v in result.items():
        at.setdefault(v[0], []).append(path)

    def sha(t, path):
        return (t.get(path) or (None,))[0]

    found = {}
    for name, t in parents:
        for pin in census(t):
            h = result.get(pin['holder'])
            if h is None or pin['sha256'] not in h[1]:
                continue
            for target in pin['targets']:
                if sha(result, target) != pin['sha256']:
                    e = found.setdefault((pin['holder'], pin['sha256'], target), {
                        'holder': pin['holder'], 'holder_mode': h[2], 'sha256': pin['sha256'], 'targets': [target], 'live_in': []})
                    e['live_in'].append(name)
    out = []
    for (holder, lit, target), e in sorted(found.items()):
        e['inherited_from'] = [name for name, t in parents if sha(t, holder) == sha(result, holder) and sha(t, target) == sha(result, target)]
        e['result_sha256'] = {target: sha(result, target)}
        e['bytes_now_at'] = sorted(x for x in at.get(lit, []) if x != holder)
        out.append(e)
    return out


def is_document(holder, mode):
    """What --accepted may name: a file under docs/ that git does not record as executable (mode None: no such file)."""
    return holder.startswith('docs/') and mode != '100755'


def classify(entries, accepted, enforcing, pending):
    """{'introduced', 'broken_live_in_a_parent', 'accepted', 'accepted_enforcing', 'pending_content_merge',
    'unused_acceptances'}: see the module docstring. accepted: {(holder, target)}; enforcing: {(holder, target): reason}."""
    out = {'introduced': [], 'broken_live_in_a_parent': [], 'accepted': [], 'accepted_enforcing': [], 'pending_content_merge': []}
    used = set()
    for e in entries:
        pairs = {(e['holder'], t) for t in e['targets']}
        if e['holder'] in pending or any(t in pending for t in e['targets']):
            out['pending_content_merge'].append(e)
        elif all(p in enforcing for p in pairs):
            out['accepted_enforcing'].append(dict(e, reason='; '.join(sorted({enforcing[p] for p in pairs}))))
            used |= pairs
        elif pairs <= accepted and is_document(e['holder'], e['holder_mode']):
            out['accepted'].append(e)
            used |= pairs
        else:
            out['broken_live_in_a_parent' if e['inherited_from'] else 'introduced'].append(e)
    out['unused_acceptances'] = sorted('%s %s' % p for p in (accepted | set(enforcing)) - used)
    return out


def read_acceptances(path, result):
    """{(holder, target)} of the documents list. A holder that is not a document of the result tree is refused."""
    pairs = set()
    if path:
        with open(path, encoding='utf-8', errors='surrogateescape') as f:
            for n, line in enumerate(f, 1):
                line = line.strip()
                if line and not line.startswith('#'):
                    parts = line.split()
                    if len(parts) != 2:
                        refuse('%s:%d: expected "<holder> <target>"' % (path, n))
                    if not is_document(parts[0], result[parts[0]][2] if parts[0] in result else None):
                        refuse('%s:%d: %s is not a document (a file under docs/ that is not executable). A holder that enforces '
                               'something is accepted only by a line with its reason in the --accepted-enforcing list' % (path, n, parts[0]))
                    pairs.add((parts[0], parts[1]))
    return pairs


def read_enforcing(path):
    """{(holder, target): reason} of the enforcing list; a line without a reason is refused."""
    pairs = {}
    if path:
        with open(path, encoding='utf-8', errors='surrogateescape') as f:
            for n, line in enumerate(f, 1):
                line = line.strip()
                if line and not line.startswith('#'):
                    parts = line.split(None, 2)
                    if len(parts) != 3:
                        refuse('%s:%d: expected "<holder> <target> <reason...>": the reason is mandatory' % (path, n))
                    pairs[(parts[0], parts[1])] = parts[2]
    return pairs


def read_list(path):
    if not path:
        return set()
    with open(path, encoding='utf-8', errors='surrogateescape') as f:
        return {line.strip() for line in f if line.strip() and not line.startswith('#')}


def frozen_problems(repo, listing):
    """[problem] for every frozen path that HEAD or the working tree no longer holds as listed ([] = all frozen)."""
    def git(*args):
        return subprocess.run(['git', '-C', repo] + list(args), capture_output=True, text=True)

    want, why = [], []
    with open(listing) as f:
        for n, line in enumerate(f, 1):
            line = line.strip()
            if line and not line.startswith('#'):
                parts = line.split(None, 1)
                if len(parts) != 2 or not re.match(r'^[0-9a-f]{40}$', parts[0]):
                    raise SystemExit('pin_census: %s:%d: expected "<git object id> <path>"' % (listing, n))
                want.append((parts[1], parts[0]))
    if not want:
        return ['the listing %s names no path' % listing]
    for path, oid in want:
        have = git('rev-parse', '-q', '--verify', 'HEAD:' + path).stdout.strip()
        if have != oid:
            why.append('%s is %s at HEAD, frozen as %s' % (path, have[:12] or 'absent', oid[:12]))
    paths = [p for p, _ in want]
    st = git('status', '--porcelain', '--untracked-files=all', '--ignored', '--', *paths)
    if st.returncode != 0:
        why.append('git status failed: %s' % st.stderr.strip()[:200])
    lines = st.stdout.splitlines()
    why += ['ignored file under a frozen path: %s' % line[3:] if line.startswith('!! ') else
            'uncommitted change under a frozen path: %s' % line for line in lines[:20]]
    if len(lines) > 20:
        why.append('... and %d more changed, untracked or ignored path(s) under a frozen path' % (len(lines) - 20))
    ls = git('ls-files', '-v', '-z', '--', *paths)       # `git status` is blind to an edit behind these index flags
    if ls.returncode != 0:
        why.append('git ls-files failed: %s' % ls.stderr.strip()[:200])
    why += ['index flag %s hides changes under a frozen path: %s' % (rec[0], rec[2:])
            for rec in ls.stdout.split('\0') if rec and (rec[0] == 'S' or rec[0].islower())]
    return why


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    c = sub.add_parser('census')
    c.add_argument('repo')
    c.add_argument('rev')
    fz = sub.add_parser('frozen')
    fz.add_argument('repo')
    fz.add_argument('listing')
    d = sub.add_parser('drift')
    d.add_argument('repo')
    d.add_argument('--parent', action='append', required=True)
    d.add_argument('--result', required=True)
    d.add_argument('--pending')
    d.add_argument('--accepted')
    d.add_argument('--accepted-enforcing')
    a = ap.parse_args(argv)
    if a.cmd == 'census':
        pins = census(tree(a.repo, a.rev))
        json.dump({'rev': a.rev, 'live_pins': len(pins), 'holders': len({p['holder'] for p in pins}), 'pins': pins}, sys.stdout, indent=1)
        print()
        return 0
    if a.cmd == 'frozen':
        why = frozen_problems(a.repo, a.listing)
        for w in why:
            print('FROZEN PATH CHANGED: %s' % w)
        print('frozen paths: %s' % ('%d problem(s)' % len(why) if why else 'all as listed'))
        return 1 if why else 0
    result = tree(a.repo, a.result)
    out = classify(drift([(p, tree(a.repo, p)) for p in a.parent], result), read_acceptances(a.accepted, result),
                   read_enforcing(a.accepted_enforcing), read_list(a.pending))
    json.dump(dict(out, parents=a.parent, result=a.result), sys.stdout, indent=1, sort_keys=True)
    print()
    for e in out['accepted_enforcing']:
        print('ACCEPTED ENFORCING HOLDER: %s -> %s: %s' % (e['holder'], ', '.join(e['targets']), e['reason']), file=sys.stderr)
    print('PIN DRIFT: %d introduced by the merge, %d live in one parent and broken in the result (not accepted), %d accepted '
          '(documents), %d accepted (enforcing holders, each with its reason), %d pending a content merge%s'
          % (len(out['introduced']), len(out['broken_live_in_a_parent']), len(out['accepted']), len(out['accepted_enforcing']),
             len(out['pending_content_merge']),
             '; %d acceptance line(s) match nothing' % len(out['unused_acceptances']) if out['unused_acceptances'] else ''), file=sys.stderr)
    return 1 if out['introduced'] or out['broken_live_in_a_parent'] else 3 if out['pending_content_merge'] else 0


if __name__ == '__main__':
    sys.exit(main())
