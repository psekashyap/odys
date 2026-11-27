"""Fail-closed pre-launch guard for every live Factory episode of an ODYS shadow campaign (integration owner; stdlib).

The Factory CLI's lab_context does not refuse an expired infrastructure scope for ordinary families (only F04 governance
and `setup` check expiry). Until a reviewed CLI fix exists, every `--authorize` launch goes through this guard, which
exits non-zero (and the wrapper does not launch) unless ALL of the following hold at launch time:

  1. the newest human APPROVE_LAB_INFRA scope (the one factory_cli.lab_context uses) passes lab_env.scope_problems and
     stays valid for at least --margin-s more seconds (an episode must be able to finish inside it);
  2. a human FACTORY_LAB release authorization is bound to the installed release record (releases/CANDIDATE.json by
     file sha256) and stays valid for at least --margin-s;
  3. the installed release revision is the pinned one (--release-revision) and the scope's runtime image is the pinned
     digest (--image-digest);
  4. the STOP latch is absent;
  5. no other process holds the Factory writer lock;
  6. no heavy background workload runs (go build/test, npm, vitest, playwright): the Factory's own process scan and
     memory floors need a quiet host.

    python3 -I -B apps/odys-demo/live_guard.py --release-revision <sha> --image-digest <sha256:...> [--margin-s 5400]
"""
import argparse
import datetime
import fcntl
import glob
import hashlib
import json
import os
import subprocess
import sys
import time

STORE = os.path.expanduser(os.environ.get('ODYS_FACTORY_STORE', '~/factory-store'))
FACTORY_OPS = os.path.expanduser(os.environ.get('ODYS_FACTORY_OPS', '~/odys/ops/factory'))
HEAVY = ('go test', 'go build', 'go vet', 'npm ', 'vitest', 'playwright', 'portable-check')
F = '%Y-%m-%dT%H:%M:%SZ'


def epoch(s):
    return datetime.datetime.strptime(s, F).replace(tzinfo=datetime.timezone.utc).timestamp()


def read(p):
    with open(p) as fh:
        return json.load(fh)


def check(store, release_revision, image_digest, margin_s, now=None, heavy_scan=True):
    now = time.time() if now is None else now
    why, facts = [], {}
    sys.path.insert(0, FACTORY_OPS)
    from v2 import lab_env  # noqa: E402  (the Factory's own validator)
    scopes = sorted(glob.glob(os.path.join(store, 'approved', 'LAB-SCOPE*.json')), key=os.path.getmtime)
    scope_path = None
    for p in reversed(scopes):
        try:
            s = read(p)
        except (OSError, ValueError):
            continue
        if s.get('decision') == 'APPROVE_LAB_INFRA' and s.get('operator_is_human') is True:
            scope_path, scope = p, s
            break
    if scope_path is None:
        why.append('no human APPROVE_LAB_INFRA scope')
    else:
        facts['scope'] = os.path.basename(scope_path)
        sp = lab_env.scope_problems(scope, scope_path, store, now)
        if sp:
            why.append('scope %s: %s' % (facts['scope'], '; '.join(sp)))
        else:
            left = epoch(scope['expires_at']) - now
            facts['scope_expires_at'], facts['scope_left_s'] = scope['expires_at'], int(left)
            if left < margin_s:
                why.append('scope %s expires in %d s (< margin %d s)' % (facts['scope'], left, margin_s))
            if (scope.get('runtime_image') or {}).get('digest') != image_digest:
                why.append('scope runtime image %s is not the pinned %s' % ((scope.get('runtime_image') or {}).get('digest'), image_digest))
    cpath = os.path.join(store, 'releases', 'CANDIDATE.json')
    try:
        raw = open(cpath, 'rb').read()
        cand = json.loads(raw)
    except (OSError, ValueError):
        why.append('no readable installed release record')
        cand, raw = {}, b''
    csha = hashlib.sha256(raw).hexdigest()
    rev = (cand.get('source') or {}).get('revision')
    facts['release'] = '%s %s' % (cand.get('release_id'), rev)
    if rev != release_revision:
        why.append('installed release revision %s is not the pinned %s' % (rev, release_revision))
    best = None
    for rp in glob.glob(os.path.join(store, 'approved', 'LAB-RELEASE-*.json')):
        try:
            r = read(rp)
            rel = r.get('release') or {}
            t0, t1 = epoch(r['authorized_at']), epoch(r['expires_at'])
        except (OSError, ValueError, KeyError, TypeError):
            continue
        if r.get('operator_is_human') is True and rel.get('release_id') == cand.get('release_id') \
                and rel.get('candidate_sha256') == csha and t0 <= now < t1:
            best = t1 if best is None else max(best, t1)
    if best is None:
        why.append('no valid human FACTORY_LAB authorization bound to the installed release')
    else:
        facts['release_auth_left_s'] = int(best - now)
        if best - now < margin_s:
            why.append('release authorization expires in %d s (< margin %d s)' % (best - now, margin_s))
    if os.path.exists(os.path.join(store, 'STOP')):
        why.append('the STOP latch is set')
    lock = os.path.join(store, 'WRITER.lock')
    try:
        fd = os.open(lock, os.O_RDONLY)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            fcntl.flock(fd, fcntl.LOCK_UN)
        except BlockingIOError:
            why.append('another process holds the Factory writer lock')
        finally:
            os.close(fd)
    except FileNotFoundError:
        pass
    if heavy_scan:
        out = subprocess.run(['ps', '-eo', 'args='], capture_output=True, text=True).stdout.splitlines()
        busy = [l[:100] for l in out if any(h in l for h in HEAVY) and 'live_guard' not in l]
        if busy:
            why.append('heavy background workload running: %s' % busy[:3])
    return why, facts


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('--release-revision', required=True)
    ap.add_argument('--image-digest', required=True)
    ap.add_argument('--margin-s', type=int, default=5400)
    a = ap.parse_args(argv)
    why, facts = check(STORE, a.release_revision, a.image_digest, a.margin_s)
    print('live_guard', json.dumps(facts, sort_keys=True))
    for w in why:
        print('REFUSED:', w)
    print('live_guard verdict:', 'GO' if not why else 'REFUSED')
    return 0 if not why else 1


if __name__ == '__main__':
    sys.exit(main())
