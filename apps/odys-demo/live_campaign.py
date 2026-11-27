"""Bounded live shadow campaign driver (integration owner; stdlib): the supervised F03 pilot (canary), then the bounded follow-on.

Runs the named scenarios ONE AT A TIME, each through apps/odys-demo/live_scenario.sh (scenario allowlist, reviewed pins,
pilot gate for follow-on scenarios, fail-closed live_guard before every launch, then exactly one
`factory campaign --only <scenario> --authorize`). After each invocation it reads the sealed campaign record and decides:

  STOP the whole campaign (no further launch) on any global safety condition:
    live_guard or pilot-gate refusal (scope / release authorization / pins / STOP latch / writer lock / busy host /
    pilot not passed); campaign status not COMPLETE, or a stop_reason; any attempt whose cleanup is not CLEAN, that
    left an escalation, surviving descendants or the namespace behind, or was interrupted/stopped; any guard-breaching
    ticks > 0; an unparseable result.
  CONTINUE otherwise, recording the scenario's own outcome honestly (PASS, FAIL, INCONCLUSIVE, refused/held, no world).

After every executed episode it runs the ODYS post-seal pipeline (post_episode.sh from the INTEGRATION_SHA worktree).
No retries, no seed reuse, no thresholds touched, one world at a time, no extension beyond the given list, each scenario
at most once.

--live-observe DIR (odys-live-v1, opt-in): each launch gets DIR/<scenario>-<time>/lane as ARENA_BRAIN_LIVE_DIR and a
live_observer.py following it (the real Brain in OBSERVE on live Brain-safe views, SHADOW models, governance; it executes
nothing); its exit is recorded as ODYS_LIVE_OBSERVER. It needs an executor release that has the live lane.

Modes (the operator's GO names one):
  --mode pilot      exactly `F03` (pilot_gate.PILOT); writes the pins-bound pilot ledger pilot_gate.default_ledger(REV),
                    which must not exist yet.
  --mode follow-on  a list of distinct FOLLOW_ON scenarios; refused up front unless pilot_gate passes for the pins in
                    release_pins.conf (live_scenario.sh re-checks it before every launch).

    python3 -I -B apps/odys-demo/live_campaign.py --mode pilot --freeze-worktree ~/odys-wt/freeze-3f5b8d5f -- F03
    python3 -I -B apps/odys-demo/live_campaign.py --mode follow-on --out ~/odys-work/live-shadow/CATALOG-3F5B8D5F-LEDGER.jsonl \
        --freeze-worktree ~/odys-wt/freeze-3f5b8d5f -- F01 F02 F03 F04 F05 F06 F07 F08 F09 DC-1v2 DC-2v2 IC-1 IC-2v2 QW-1v2
The provider opt-in for F07/F08/F09/QW-1v2 comes only from the operator's OPTIN= line in release_pins.conf. Each
scenario's own authority (catalog budget, lifts, F06/IC-1 bad-image records, guard-v5 policy) is the Factory's: a
scenario it refuses before any world is recorded REFUSED_BEFORE_WORLD and the campaign continues.
"""
import argparse
import datetime
import json
import os
import re
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
PILOT = 'F03'   # mirror of pilot_gate.PILOT
FOLLOW_ON = ('F01', 'F02', 'F03', 'F04', 'F05', 'F06', 'F07', 'F08', 'F09', 'DC-1v2', 'DC-2v2', 'IC-1', 'IC-2v2',
             'QW-1v2')   # mirror of live_scenario.sh (authoritative): the 14 catalog scenarios of 3f5b8d5f
PINS_RE = re.compile(r'^live_scenario (\S+) pins REV=(\S+) IMG=(\S+) BRAIN5S=(\S+) ', re.M)
STORE = os.path.expanduser('~/factory-store')


def now():
    return datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def append(path, rec):
    with open(path, 'a') as fh:
        fh.write(json.dumps(rec, sort_keys=True) + '\n')
    print(json.dumps(rec, sort_keys=True), flush=True)


def breaching_ticks(scorecard):
    """Guard breaching ticks per scenario row of SUITE-SCORECARD.md (column 'Guard breaching ticks')."""
    out = {}
    try:
        lines = open(scorecard).read().splitlines()
    except OSError:
        return None
    hdr = None
    for ln in lines:
        cells = [c.strip() for c in ln.strip().strip('|').split('|')]
        if 'Guard breaching ticks' in cells:
            hdr = cells
            continue
        if hdr and len(cells) == len(hdr) and not set(ln) <= set('|-: '):
            try:
                out[cells[0]] = int(cells[hdr.index('Guard breaching ticks')])
            except ValueError:
                out[cells[0]] = None
    return out


def preflight_never_launched(since):
    """True only if the newest invocation started at or after `since` holds PREFLIGHT records that all say the plan was
    never used (no runner GO) and no episode namespace exists."""
    dirs = sorted(d for d in os.listdir(os.path.join(STORE, 'factory')) if d >= since.replace('-', '').replace(':', ''))
    if not dirs:
        return False
    pre, entries = [], []
    for root, sub, files in os.walk(os.path.join(STORE, 'factory', dirs[-1])):
        entries += [os.path.relpath(os.path.join(root, x), os.path.join(STORE, 'factory', dirs[-1])) for x in sub + files]
        if 'PREFLIGHT.json' in files:
            pre.append(json.load(open(os.path.join(root, 'PREFLIGHT.json'))))
    if not pre:
        # refused at admission, before any plan: the invocation holds nothing but its suite plan
        return entries == ['SUITE-PLAN.json']
    for p in pre:
        st = {c.get('id'): c.get('status') for c in p.get('checks', [])}
        if st.get('plan_unused') != 'VERIFIED' or st.get('namespaces') != 'VERIFIED':
            return False
    return True


def blocked_before_start(a):
    """True only for an attempt the Factory refused before anything started (campaign.py: BLOCKED = refused before anything
    started), proven from the attempt's own record: result BLOCKED, no lifecycle evidence at all, a run directory WITHOUT the
    runner's OPERATOR-GO.json (no GO, so no seed, no catalog use, no world), and no namespace reported after. Anything else -
    a missing run_dir, a GO file, any evidence, a namespace - is not provable and keeps the global stop (fail closed)."""
    rd = a.get('run_dir')
    if not (a.get('result') == 'BLOCKED' and not a.get('evidence') and isinstance(rd, str) and os.path.isdir(rd)
            and a.get('namespace_present_after') is not True):
        return False
    try:
        os.lstat(os.path.join(rd, 'OPERATOR-GO.json'))
    except FileNotFoundError:
        return True               # only a proven absence counts; any other error (e.g. permission) fails closed (review NIT-1)
    except OSError:
        return False
    return False


def assess(run_dir):
    """(global_stop_reasons, summary) from one invocation directory."""
    stop, summ = [], {'run_dir': run_dir}
    res = json.load(open(os.path.join(run_dir, 'RESULT.json')))
    summ['result'] = res.get('result') or res.get('status')
    summ['refused'] = res.get('refused')
    cp = os.path.join(run_dir, 'campaign', 'CAMPAIGN.json')
    if not os.path.isfile(cp):
        summ['executed'] = False
        return stop, summ
    c = json.load(open(cp))
    summ.update(executed=True, campaign_id=c['campaign_id'], status=c['status'], stop_reason=c.get('stop_reason'),
                campaign_record=cp)
    if c['status'] != 'COMPLETE' or c.get('stop_reason'):
        stop.append('campaign status %s stop_reason %s' % (c['status'], c.get('stop_reason')))
    eps = []
    for e in c.get('episodes', []):
        for a in e.get('attempts', []):
            ev = a.get('evidence') or {}
            er = ev.get('episode_result') or {}
            rec = {'key': e.get('key'), 'episode_id': a.get('episode_id'), 'seed': a.get('seed'), 'result': a.get('result'),
                   'episode_result': er.get('result'), 'manifestation': ev.get('manifestation'), 'recovery': ev.get('recovery'),
                   'cleanup': ev.get('cleanup'), 'escalation': ev.get('escalation'), 'interrupted': ev.get('interrupted'),
                   'stopped': ev.get('stopped'), 'surviving': ev.get('surviving_descendants'),
                   'namespace_present_after': a.get('namespace_present_after'), 'failures': ev.get('failures'),
                   'reasons': a.get('reasons'), 'seal_sha256': ev.get('seal_sha256')}
            eps.append(rec)
            if blocked_before_start(a):
                # repair 1 (an F01 episode of a live campaign): a pre-GO refusal (e.g. the execution preflight's host
                # balloon check) started nothing, so it has no cleanup and no guard ticks to judge; it is that scenario's
                # outcome, not a global safety event
                rec['blocked_before_start'] = True
                continue
            if rec['cleanup'] != 'CLEAN':
                stop.append('%s cleanup %s' % (rec['episode_id'], rec['cleanup']))
            if rec['escalation'] or rec['surviving'] or rec['namespace_present_after'] or rec['interrupted'] or rec['stopped']:
                stop.append('%s unsafe end: escalation %s surviving %s namespace_after %s interrupted %s stopped %s' % (
                    rec['episode_id'], rec['escalation'], rec['surviving'], rec['namespace_present_after'],
                    rec['interrupted'], rec['stopped']))
    summ['episodes'] = eps
    nothing_ran = {r['key'] for r in eps} - {r['key'] for r in eps if not r.get('blocked_before_start')}
    summ['blocked_before_start_only'] = bool(eps) and nothing_ran == {r['key'] for r in eps}
    ticks = breaching_ticks(os.path.join(run_dir, 'SUITE-SCORECARD.md'))
    summ['guard_breaching_ticks'] = ticks
    if eps and ticks is None and not summ['blocked_before_start_only']:
        stop.append('scorecard unreadable: guard breaches unknown')
    for k, v in (ticks or {}).items():
        if v is None and k in nothing_ran:
            continue          # no world ran for this key: there is no guard count to read (every attempt blocked before start)
        if v is None or v > 0:
            stop.append('guard breaching ticks %s = %s' % (k, v))
    if ticks is not None:     # review MINOR-1: every key that ran must have its own readable scorecard row
        for k in sorted({r['key'] for r in eps if not r.get('blocked_before_start')} - set(ticks)):
            stop.append('guard breaching ticks %s = no scorecard row' % k)
    return stop, summ


def read_pins(path=None):
    """REV, IMG, BRAIN5S from release_pins.conf (same line rules as live_scenario.sh; validated again there)."""
    vals = {}
    with open(path or os.path.join(HERE, 'release_pins.conf')) as fh:
        for line in fh.read().splitlines():
            if line and not line.startswith('#') and '=' in line:
                k, v = line.split('=', 1)
                vals.setdefault(k, []).append(v)
    return tuple(vals.get(k, [None])[0] if len(vals.get(k, [])) == 1 else None for k in ('REV', 'IMG', 'BRAIN5S'))


def plan_problems(mode, scenarios, out):
    import pilot_gate
    probs = []
    if len(set(scenarios)) != len(scenarios):
        probs.append('a scenario is listed twice: %s' % scenarios)
    if mode == 'pilot':
        rev, img, b5 = read_pins()
        if not (re.match(r'^[0-9a-f]{40}$', rev or '') and re.match(r'^sha256:[0-9a-f]{64}$', img or '') and b5 in ('on', 'off')):
            # review 1beec237 MINOR-3: never open a pins-bound ledger from pins the wrapper would refuse
            probs.append('release_pins.conf REV / IMG / BRAIN5S are not exactly one valid line each: %r' % ((rev, img, b5),))
            return probs
        if scenarios != [PILOT]:
            probs.append('pilot mode runs exactly [%s], not %s' % (PILOT, scenarios))
        led = pilot_gate.default_ledger(rev)
        if os.path.realpath(out) != os.path.realpath(led):
            probs.append('pilot mode writes only the pilot ledger %s' % led)
        if os.path.lexists(out):
            probs.append('the pilot ledger %s already exists: there is exactly one pilot' % out)
    else:
        bad = [x for x in scenarios if x not in FOLLOW_ON]
        if bad:
            probs.append('not follow-on scenarios: %s (allowed: %s)' % (bad, ' '.join(FOLLOW_ON)))
        rev, img, b5 = read_pins()
        if os.path.realpath(out) == os.path.realpath(pilot_gate.default_ledger(rev)) or \
                re.match(pilot_gate.PILOT_LEDGER_RE, os.path.basename(out)):
            # review 1beec237 MINOR-2: no pilot ledger of any pins (e.g. the f38adc38 PILOT-F05-LEDGER.jsonl) is appended to
            probs.append('the follow-on campaign must not write a pilot ledger (%s)' % os.path.basename(out))
        ok, why = pilot_gate.check(rev, img, b5)
        if not ok:
            probs += ['pilot gate: %s' % w for w in why]
    return probs


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('--mode', required=True, choices=('pilot', 'follow-on'))
    ap.add_argument('--out')
    ap.add_argument('--freeze-worktree', required=True, help='the INTEGRATION_SHA worktree whose post_episode.sh runs')
    ap.add_argument('--live-observe', help='odys-live-v1: a directory (outside every protected tree) for each launch\'s live '
                    'lane and live observer output; needs an executor release with the live lane')
    ap.add_argument('scenarios', nargs='+')
    a = ap.parse_args(argv)
    sys.path.insert(0, HERE)   # before every sibling import: `python3 -I` leaves the script's directory off sys.path
    if a.live_observe:
        import protected_paths
        a.live_observe = os.path.abspath(a.live_observe)
        why = protected_paths.problem(a.live_observe)
        if why or not os.path.isdir(a.live_observe):
            print('REFUSED: --live-observe %s' % (why or 'must be an existing directory'))
            print('NOT STARTED: nothing launched, no ledger written')
            return 2
    import pilot_gate
    out = os.path.expanduser(a.out) if a.out else (pilot_gate.default_ledger(read_pins()[0]) if a.mode == 'pilot' else None)
    if not out:
        print('REFUSED: --out is required in follow-on mode')
        return 2
    probs = plan_problems(a.mode, a.scenarios, out)
    if probs:
        for p in probs:
            print('REFUSED: %s' % p)
        print('NOT STARTED: nothing launched, no ledger written')
        return 2
    fw = os.path.abspath(os.path.expanduser(a.freeze_worktree))
    frozen = subprocess.run(['git', '-C', fw, 'rev-parse', 'HEAD'], capture_output=True, text=True).stdout.strip()
    lock_fd = None
    if a.mode == 'pilot':
        # review 1beec237 RR-MINOR-1: the pilot is 'in progress' (live_scenario.sh lets PILOT skip the gate) only while this
        # driver process holds the pilot lock; a crashed, killed or rebooted driver releases it, so PILOT is gated again
        lock_fd = pilot_gate.acquire_pilot_lock(out)
        if lock_fd is None:
            print('REFUSED: the pilot lock %s is held: another pilot driver is running' % pilot_gate.lock_path(out))
            print('NOT STARTED: nothing launched, no ledger written')
            return 2
    append(out, {'event': 'CAMPAIGN_START', 'at': now(), 'mode': a.mode, 'scenarios': a.scenarios, 'frozen_odys': frozen})

    def run_all(out_path):
        for scen in a.scenarios:
            args = ['bash', os.path.join(HERE, 'live_scenario.sh'), scen]
            t0 = now()
            env, observer, lane = None, None, None
            if a.live_observe:
                # odys-live-v1 (opt-in): the executor's live lane for this launch, and the live observer following it
                # (the real Brain in OBSERVE, the SHADOW models, governance; it executes nothing). An executor release
                # without the lane writes no view and the observer exits with nothing observed.
                lane = os.path.join(a.live_observe, '%s-%s' % (scen, t0.replace(':', '')))
                os.makedirs(os.path.join(lane, 'lane'), mode=0o750)
                env = dict(os.environ, ARENA_BRAIN_LIVE_DIR=os.path.join(lane, 'lane'))
                observer = subprocess.Popen(
                    [sys.executable, '-I', '-B', os.path.join(HERE, 'live_observer.py'), '--lane-root', os.path.join(lane, 'lane'),
                     '--out', os.path.join(lane, 'observer'), '--follow', '--until-file', os.path.join(lane, 'LAUNCH-ENDED')],
                    stdout=open(os.path.join(lane, 'observer.log'), 'w'), stderr=subprocess.STDOUT)
            p = subprocess.run(['sg', 'docker', '-c', ' '.join(args)], capture_output=True, text=True, env=env)
            if observer is not None:
                open(os.path.join(lane, 'LAUNCH-ENDED'), 'w').close()
                try:
                    orc = observer.wait(timeout=1800)
                except subprocess.TimeoutExpired:
                    observer.kill()
                    orc = 'KILLED'
                append(out_path, {'event': 'ODYS_LIVE_OBSERVER', 'scenario': scen, 'rc': orc, 'dir': lane})
            out = p.stdout + p.stderr
            m = re.findall(r'record: (\S+)/RESULT\.json', out)
            log = re.findall(r'log=(\S+)', out)
            pm = PINS_RE.findall(out)
            rec = {'event': 'SCENARIO', 'scenario': scen, 'started_at': t0, 'ended_at': now(), 'rc': p.returncode,
                   'log': log[-1] if log else None,
                   'pins': dict(zip(('REV', 'IMG', 'BRAIN5S'), pm[-1][1:])) if pm and pm[-1][0] == scen else None}
            if 'NOT LAUNCHED: pilot gate refused' in out:
                rec.update(outcome='PILOT_GATE_REFUSED', gate=[l for l in out.splitlines() if l.startswith('REFUSED:')])
                append(out_path, rec)
                append(out_path, {'event': 'CAMPAIGN_STOP', 'at': now(), 'reason': 'pilot gate refused before %s' % scen})
                return 2
            if 'NOT LAUNCHED: live_guard refused' in out:
                rec.update(outcome='GUARD_REFUSED', guard=[l for l in out.splitlines() if l.startswith('REFUSED:')])
                append(out_path, rec)
                append(out_path, {'event': 'CAMPAIGN_STOP', 'at': now(), 'reason': 'live_guard refused before %s' % scen})
                return 2
            if not m and p.returncode == 3 and re.search(r'preflight REFUSED|^REFUSED: no family', out, re.M) \
                    and preflight_never_launched(t0):
                # the Factory refused at planning/preflight, before any runner GO or world: a per-scenario hold, not a
                # safety event (its PREFLIGHT.json records plan_unused, no namespace, STOP and writer lock verified)
                rec.update(outcome='REFUSED_BEFORE_WORLD', refusal=[l for l in out.splitlines() if 'REFUSED' in l][-3:])
                append(out_path, rec)
                continue
            if not m:
                rec.update(outcome='NO_RECORD', tail=out.splitlines()[-8:])
                append(out_path, rec)
                append(out_path, {'event': 'CAMPAIGN_STOP', 'at': now(), 'reason': 'no Factory record for %s (unknown state)' % scen})
                return 2
            try:
                stop, summ = assess(m[-1])
            except (OSError, ValueError, KeyError) as e:
                rec.update(outcome='UNPARSEABLE', error=str(e))
                append(out_path, rec)
                append(out_path, {'event': 'CAMPAIGN_STOP', 'at': now(), 'reason': 'unparseable result for %s' % scen})
                return 2
            outcome = 'EXECUTED' if summ.get('executed') else 'NOT_EXECUTED'
            if summ.get('blocked_before_start_only') and not stop:
                outcome = 'REFUSED_BEFORE_WORLD'   # every attempt refused before anything started: no world, no post-seal
            rec.update(summ, outcome=outcome, global_stop=stop)
            append(out_path, rec)
            if outcome == 'EXECUTED':
                pe = subprocess.run(['bash', os.path.join(fw, 'apps', 'odys-demo', 'post_episode.sh'), frozen,
                                     summ['campaign_record'], os.path.expanduser('~/odys-work/live-shadow')],
                                    capture_output=True, text=True, cwd=fw)
                append(out_path, {'event': 'ODYS_POST_SEAL', 'scenario': scen, 'rc': pe.returncode,
                               'tail': (pe.stdout + pe.stderr).splitlines()[-6:]})
            if stop:
                append(out_path, {'event': 'CAMPAIGN_STOP', 'at': now(), 'reason': stop})
                return 2
        append(out_path, {'event': 'CAMPAIGN_END', 'at': now()})
        return 0


    try:
        return run_all(out)
    except BaseException as e:   # an uncaught error or Ctrl-C: the ledger records that the campaign did not end cleanly
        append(out, {'event': 'CAMPAIGN_STOP', 'at': now(), 'reason': 'driver ended abnormally: %s: %s' % (type(e).__name__, e)})
        raise
    finally:
        if lock_fd is not None:
            os.close(lock_fd)

if __name__ == '__main__':
    sys.exit(main())
