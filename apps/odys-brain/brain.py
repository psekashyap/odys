#!/usr/bin/env python3
"""ODYS Brain (Level 3) CLI: decide on one Brain-safe view, or replay a BRAIN-INDEX.

  python3 -I -B apps/odys-brain/brain.py decide --brainview <f> [--sha256 <hex> | --index <BRAIN-INDEX.json>]
        [--scores <dir>] [--at <RFC3339Z | +seconds>] [--mode OBSERVE|SHADOW] [--data-state REPLAY|LIVE|SYNTHETIC]
        [--episode-ref <id>] --out <dir>
  python3 -I -B apps/odys-brain/brain.py replay --index <BRAIN-INDEX.json> --out <dir> [--scores <dir>] [--only <id>...]
  python3 -I -B apps/odys-brain/brain.py investigate --brainview <f> (--index <BRAIN-INDEX.json> | --sha256 <hex>)
        --episode-ref <id> [--scores <dir>] [--mode OBSERVE|SHADOW] [--data-state REPLAY|LIVE|SYNTHETIC] --out <dir>
  python3 -I -B apps/odys-brain/brain.py authority-pin --work-root <dir> --out <campaign dir>/MODEL-AUTHORITY.campaign.json [--expect-sha256 H]

decide, replay and investigate take [--authority <MODEL-AUTHORITY json> | --authority-shadow]: the campaign's earned model
authority, read once per process (default: the committed apps/odys-models/MODEL-AUTHORITY.json; --authority-shadow: every
stream SHADOW). authority-pin fixes a campaign's authority at its start: it copies <work root>/MODEL-AUTHORITY.json, only
while every evaluator change entry verifies and the last one's authority_after_sha256 is its sha256 (read under the
evaluator's lock), else (no evaluator state at all) the committed default, once and read-only; an existing --out is reused
only with --expect-sha256 (the campaign record's). Every decision of the campaign then passes that pinned copy as
--authority (odys_brain/authority.py). Governance accepts a MODEL_AUTHORITY action basis only for the campaign's pinned file.

investigate: causal detection at every metric sample instant, then reassessments on the fixed schedule of
odys_brain/sequence.py. Writes <out>/d000/, <out>/d001/, ... (trace.json, decision.json, run.json each) and finally
<out>/sequence.json (odys.decision.sequence.v1), plus the non-sealed <out>/run.json.

Outputs per decision: trace.json (odys.investigation.trace.v1, sealed first), decision.json (odys.decision.v2, binding
the trace seal), run.json (non-sealed sidecar with wall-clock values and provenance). Records are written once (0444).
Replay results over the sealed views are development evidence only: not blind, not an accuracy claim.
"""
import argparse
import gc
import json
import os
import resource
import subprocess
import sys
import time
import traceback

HERE = os.path.dirname(os.path.abspath(__file__))
if HERE not in sys.path:
    sys.path.insert(0, HERE)

from odys_brain import authority as authority_mod, candidate, guard  # noqa: E402
from odys_brain.common import REPO_ROOT, Refused, contracts  # noqa: E402
from odys_brain import sequence as seqmod  # noqa: E402
from odys_brain.decide import decide  # noqa: E402
from odys_brain.view import load_index, load_scores, load_view  # noqa: E402


def source_git_sha():
    try:
        out = subprocess.run(['git', '-C', REPO_ROOT, 'rev-parse', 'HEAD'], capture_output=True, text=True, timeout=10)
        sha = out.stdout.strip()
        return sha if len(sha) == 40 else '0' * 40
    except (OSError, subprocess.SubprocessError):
        return '0' * 40


class NotDurable(OSError):
    """The record is complete at its final path, but its directory entry could not be flushed to storage: after a power
    loss it may be absent (never partial). Not a Refused: the record exists, and writing it again is refused."""


def write_once(path, obj):
    """Persist one sealed record exactly once, complete or not at all.

    The same steps as the Factory's record writer (ops/factory/v2/common.py, write_bytes_once), kept here on purpose: the
    Brain imports nothing of the Factory. The bytes are written completely to a temporary file beside the destination and
    flushed; the directory is flushed; only then does the final name appear, by a hard link, which is atomic and exclusive.
    A reader sees no file or the whole record. An existing record is never replaced, also not by a second writer racing
    this one (Refused). A failure leaves nothing at the final path, and a filesystem without hard links or without
    directory flush is refused: there is no weaker fallback. A flush that fails after the record is visible raises
    NotDurable, which is not Refused: the record exists and is whole, but is not known to survive a power loss."""
    if os.path.lexists(path):
        raise Refused('%s exists: sealed records are written once' % path)
    data = (json.dumps(obj, indent=1, sort_keys=True) + '\n').encode()
    directory = os.path.dirname(os.path.abspath(path))
    tmp = os.path.join(directory, '.%s.%d.%s.tmp' % (os.path.basename(path), os.getpid(), os.urandom(4).hex()))

    def sync_directory():
        dfd = os.open(directory, os.O_RDONLY | getattr(os, 'O_DIRECTORY', 0))
        try:
            os.fsync(dfd)
        finally:
            os.close(dfd)

    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    try:
        try:
            view = memoryview(data)
            while view:
                n = os.write(fd, view)
                if n <= 0:
                    raise OSError('write made no progress: %s is not written' % path)
                view = view[n:]
            os.fsync(fd)
            os.fchmod(fd, 0o444)
        finally:
            os.close(fd)
        with open(tmp, 'rb') as f:
            if f.read() != data:
                raise OSError('the stored bytes of %s are not the bytes written' % path)
        sync_directory()
        try:
            os.link(tmp, path)
        except FileExistsError:
            raise Refused('%s exists: sealed records are written once' % path)
    finally:
        try:
            os.unlink(tmp)
        except OSError:
            pass
    try:                                       # reached only when the record was published
        sync_directory()
    except OSError as e:
        raise NotDurable('the record %s is complete, but its directory entry could not be flushed (%s)' % (path, e))


def emit(out, decision, trace, sidecar):
    os.makedirs(out, exist_ok=True)
    write_once(os.path.join(out, 'trace.json'), trace)        # the trace is sealed and written first
    write_once(os.path.join(out, 'decision.json'), decision)  # the decision binds the trace seal
    sidecar = dict(sidecar, inputs_opened=[list(x) for x in guard.OPENED])
    with open(os.path.join(out, 'run.json'), 'w') as fh:
        json.dump(sidecar, fh, indent=1, sort_keys=True)
        fh.write('\n')


def check_written(out):
    with open(os.path.join(out, 'decision.json')) as fh:
        d = json.load(fh)
    with open(os.path.join(out, 'trace.json')) as fh:
        t = json.load(fh)
    p = contracts.problems(d) + contracts.problems(t)
    return p + ([] if p else contracts.decision_trace_problems(d, t))


def cmd_decide(a):
    view, prov = load_view(a.brainview, expected_sha256=a.sha256, index_path=a.index)
    scores, notes = load_scores(a.scores) if a.scores else ([], [])
    d, t, side = decide(view, prov, at=a.at, scores=scores, mode=a.mode, data_state=a.data_state,
                        episode_ref=a.episode_ref, source_git_sha=a.source_sha or source_git_sha(),
                        authority=load_authority(a))
    side['score_notes'] = notes
    emit(a.out, d, t, side)
    probs = check_written(a.out)
    print(json.dumps({'out': a.out, 'decision_id': d['decision_id'], 'outcome': d['outcome']['kind'],
                      'selected_action_id': d['outcome']['selected_action_id'],
                      'leading': max(d['hypotheses'], key=lambda h: h['posterior'])['hypothesis_id'],
                      'confidence': d['confidence'], 'opened_at': d['incident']['opened_at'],
                      'termination': d['investigation']['termination'], 'verification': prov['verification'],
                      'valid': not probs, 'problems': probs[:5]}, indent=1))
    return 0 if not probs else 1


def load_authority(a):
    """The authority of this process: --authority-shadow (every stream SHADOW), --authority when given, else the committed
    default (each read once)."""
    if getattr(a, 'authority_shadow', False):
        return authority_mod.shadow()
    return authority_mod.load(a.authority) if a.authority else authority_mod.default()


def investigate(view, prov, out, scores=(), mode='OBSERVE', data_state='REPLAY', episode_ref=None,
                source_git_sha='0' * 40, notes=(), clock=time.monotonic, authority=None):
    """Run the bounded re-investigation lifecycle on one view and write it. Returns (sequence, decisions, traces).
    authority: the campaign's pinned authority.Authority (None = the committed default), the same for every decision."""
    if mode not in ('OBSERVE', 'SHADOW'):
        raise Refused('mode %s is not allowed (OBSERVE or SHADOW only; rule H)' % mode)
    authority = authority if authority is not None else authority_mod.default()
    episode_ref = episode_ref or prov.get('episode_id') or 'brainview-%s' % view.sha[:16]
    if os.path.exists(os.path.join(out, 'sequence.json')):
        raise Refused('%s/sequence.json exists: sealed records are written once' % out)
    os.makedirs(out, exist_ok=True)
    wall0 = time.time()
    instants = view.sample_instants()
    i0, pv, det = seqmod.first_detection(view, instants)
    decisions, traces, rows = [], [], []
    run = {'schema': 'odys-brain.investigate-sidecar', 'sealed': False,
           'note': 'not a contract record; wall-clock values here are not part of any sealed record',
           'provenance': prov, 'policy_sha256': seqmod.POLICY_SHA256, 'schedule_constants': seqmod.SCHEDULE,
           'sample_instants': len(instants), 'score_notes': list(notes),
           'model_authority': {'file_sha256': authority.file_sha256, 'source': authority.source}}
    if i0 is None:
        run.update(detection_cutoffs_evaluated=len(instants), detection_cutoff=None)
        seq = seqmod.sequence_record(view.sha, episode_ref, mode, data_state, source_git_sha, None, [], 'NO_INCIDENT')
    else:
        run.update(detection_cutoffs_evaluated=i0 + 1, detection_cutoff=instants[i0][1])
        plan, stop = seqmod.reassessment_plan(instants, i0)
        inc = seqmod.incident_id(view.sha, episode_ref, instants[i0][1], mode, data_state)
        # what opened the incident at decision 0 (anchors evidence if a later cutoff no longer detects it)
        anchor = ('series', det['confirmed'][0].primary) if det['confirmed'] else ('event', None)
        steps = [(0, i0)] + plan
        resolved_prev, final_reason = False, None
        prev = prev_sel = None
        for n, (k, j) in enumerate(steps):
            t, at = instants[j]
            cut = pv if n == 0 else view.prefix(t)
            resolution = None
            if n > 0:
                ob = seqmod.outside_band(cut, t)
                rows_res = {'cutoff': at, 'resolved': ob['resolved'], 'outside': ob['outside'][:20]}
                if ob['resolved'] and resolved_prev:
                    resolution = {'cutoffs': [instants[steps[n - 1][1]][1], at], 'monitored': ob['monitored']}
                resolved_prev = ob['resolved']
            else:
                rows_res = None
            if resolution is not None:
                final, final_reason = True, 'SYMPTOMS_RESOLVED'
            elif n == len(steps) - 1:
                final, final_reason = True, stop
            else:
                final = False
            d, tr, side = decide(cut, prov, at=at, scores=scores, mode=mode, data_state=data_state,
                                 episode_ref=episode_ref, source_git_sha=source_git_sha, clock=clock,
                                 authority=authority,
                                 seq={'incident_id': inc, 'opened_at': det['opened_at'], 'index': n, 'previous': prev,
                                      'previous_selected': prev_sel, 'final': final, 'final_reason': final_reason,
                                      'resolution': resolution, 'anchor': anchor})
            side.update(schedule_k=k, resolution_check=rows_res)
            ddir = os.path.join(out, 'd%03d' % n)
            emit(ddir, d, tr, side)
            decisions.append(d)
            traces.append(tr)
            prev = d
            prev_sel = next((x for x in d['candidate_actions'] if x['status'] == 'SELECTED'), None)
            rows.append({'index': n, 'k': k, 'cutoff': at, 'outcome': d['outcome']['kind'],
                         'leading': d['sequence']['changes']['leading_after'],
                         'top': max(d['hypotheses'], key=lambda h: h['posterior'])['hypothesis_id'],
                         'confidence': d['confidence'], 'resolution_check': rows_res,
                         'redating': side.get('redating')})
            del cut
            if final:
                break
        seq = seqmod.sequence_record(view.sha, episode_ref, mode, data_state, source_git_sha, inc,
                                     [seqmod.entry(d, t) for d, t in zip(decisions, traces)], final_reason)
    probs = contracts.problems(seq) + contracts.sequence_problems(seq, decisions)
    for d, t in zip(decisions, traces):
        probs += contracts.decision_trace_problems(d, t)
    if probs:
        raise RuntimeError('internal error: the sequence does not validate: %s' % probs[:10])
    run.update(decisions=rows, wall_s=round(time.time() - wall0, 3), final_reason=seq['final_reason'],
               max_rss_mib=round(resource.getrusage(resource.RUSAGE_SELF).ru_maxrss / 1024.0, 1))
    with open(os.path.join(out, 'run.json'), 'w') as fh:
        json.dump(run, fh, indent=1, sort_keys=True)
        fh.write('\n')
    write_once(os.path.join(out, 'sequence.json'), seq)   # sealed last: it indexes the decisions by seal
    return seq, decisions, traces


def check_sequence(out):
    """Re-read a written sequence and its decisions from disk and validate them with the shared contracts."""
    with open(os.path.join(out, 'sequence.json')) as fh:
        seq = json.load(fh)
    ds = []
    for x in seq['decisions']:
        with open(os.path.join(out, 'd%03d' % x['index'], 'decision.json')) as fh:
            ds.append(json.load(fh))
    p = contracts.problems(seq) + contracts.sequence_problems(seq, ds)
    for x in seq['decisions']:
        p += ['d%03d: %s' % (x['index'], y) for y in check_written(os.path.join(out, 'd%03d' % x['index']))]
    return seq, ds, p


def cmd_investigate(a):
    if bool(a.index) == bool(a.sha256):
        raise Refused('give exactly one of --index or --sha256')
    view, prov = load_view(a.brainview, expected_sha256=a.sha256, index_path=a.index)
    scores, notes = load_scores(a.scores) if a.scores else ([], [])
    investigate(view, prov, a.out, scores=scores, mode=a.mode, data_state=a.data_state, episode_ref=a.episode_ref,
                source_git_sha=a.source_sha or source_git_sha(), notes=notes, authority=load_authority(a))
    seq, ds, probs = check_sequence(a.out)
    print(json.dumps({'out': a.out, 'sequence_id': seq['sequence_id'], 'incident_id': seq['incident_id'],
                      'final_reason': seq['final_reason'], 'policy_sha256': seq['schedule']['policy_sha256'],
                      'decisions': [[x['index'], x['data_cutoff'], x['outcome'], x['leading_hypothesis_id']]
                                    for x in seq['decisions']],
                      'verification': prov['verification'], 'valid': not probs, 'problems': probs[:5]}, indent=1))
    return 0 if not probs else 1


def cmd_replay(a):
    idx = load_index(a.index)
    base = os.path.dirname(os.path.realpath(a.index))
    scores, notes = load_scores(a.scores) if a.scores else ([], [])
    sha = a.source_sha or source_git_sha()
    auth = load_authority(a)
    os.makedirs(a.out, exist_ok=True)
    rows = []
    base_opened = list(guard.OPENED)   # index + score files; each episode adds only its own view
    for e in sorted(idx['episodes'], key=lambda e: e['episode_id']):
        if a.only and e['episode_id'] not in a.only:
            continue
        t0 = time.time()
        row = {'episode_id': e['episode_id'], 'brainview_sha256': e['brainview_sha256']}
        guard.OPENED[:] = base_opened
        try:
            view, prov = load_view(os.path.join(base, e['file']), expected_sha256=e['brainview_sha256'])
            prov['episode_id'] = e['episode_id']
            d, t, side = decide(view, prov, scores=scores, mode=a.mode, data_state='REPLAY', episode_ref=e['episode_id'],
                                source_git_sha=sha, authority=auth)
            side['score_notes'] = notes
            out = os.path.join(a.out, e['episode_id'])
            emit(out, d, t, side)
            probs = check_written(out)
            lead = max(d['hypotheses'], key=lambda h: h['posterior'])
            row.update(status='DECIDED', valid=not probs, problems=probs[:5], outcome=d['outcome']['kind'],
                       selected_action_id=d['outcome']['selected_action_id'], leading_mechanism=lead['mechanism'],
                       leading_component=lead['suspected_component'], posterior=lead['posterior'],
                       grade=d['confidence']['evidence_grade'], opened_at=d['incident']['opened_at'],
                       detected=d['incident']['incident_id'].startswith('inc-'),
                       termination=d['investigation']['termination'], rounds=d['investigation']['rounds'],
                       queries=d['investigation']['queries'], decision_sha256=d['seal']['content_sha256'],
                       trace_sha256=t['seal']['content_sha256'])
            del view, d, t
        except Exception as ex:  # one view must not end the replay: record the failure honestly and continue
            row.update(status='FAILED', error='%s: %s' % (type(ex).__name__, ex),
                       traceback=traceback.format_exc()[-2000:])
        gc.collect()
        row.update(wall_s=round(time.time() - t0, 2),
                   max_rss_mib=round(resource.getrusage(resource.RUSAGE_SELF).ru_maxrss / 1024.0, 1))
        rows.append(row)
        print(json.dumps(row), flush=True)
    summary = {'schema': 'odys-brain.replay-summary', 'data_state': 'REPLAY',
               'honesty': 'development evidence only: these views were seen during development, so this is not a blind '
                          'evaluation and makes no accuracy claim; correctness is judged by the independent evaluator',
               'index': os.path.realpath(a.index), 'source_git_sha': sha, 'episodes': rows,
               'decided': sum(r['status'] == 'DECIDED' for r in rows), 'valid': sum(bool(r.get('valid')) for r in rows),
               'failed': sum(r['status'] == 'FAILED' for r in rows)}
    with open(os.path.join(a.out, 'REPLAY-SUMMARY.json'), 'w') as fh:
        json.dump(summary, fh, indent=1, sort_keys=True)
        fh.write('\n')
    print(json.dumps({k: summary[k] for k in ('decided', 'valid', 'failed')}))
    return 0 if summary['failed'] == 0 and summary['valid'] == len(rows) else 1


def cmd_authority_pin(a):
    auth = authority_mod.pin(a.work_root, a.out, expect_sha256=a.expect_sha256)
    print(json.dumps({'out': a.out, 'file_sha256': auth.file_sha256,
                      'streams': {k: list(v) for k, v in sorted(auth.levels.items())}}, indent=1))
    return 0


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest='cmd', required=True)
    d = sub.add_parser('decide')
    d.add_argument('--brainview', required=True)
    d.add_argument('--sha256')
    d.add_argument('--index')
    d.add_argument('--scores')
    d.add_argument('--at')
    d.add_argument('--mode', default='OBSERVE', choices=('OBSERVE', 'SHADOW'))
    d.add_argument('--data-state', default='REPLAY', choices=('REPLAY', 'LIVE', 'SYNTHETIC'))
    d.add_argument('--episode-ref')
    d.add_argument('--source-sha')
    d.add_argument('--out', required=True)
    r = sub.add_parser('replay')
    r.add_argument('--index', required=True)
    r.add_argument('--scores')
    r.add_argument('--mode', default='OBSERVE', choices=('OBSERVE', 'SHADOW'))
    r.add_argument('--only', nargs='*')
    r.add_argument('--source-sha')
    r.add_argument('--out', required=True)
    v = sub.add_parser('investigate')
    v.add_argument('--brainview', required=True)
    v.add_argument('--index')
    v.add_argument('--sha256')
    v.add_argument('--episode-ref', required=True)
    v.add_argument('--scores')
    v.add_argument('--mode', default='OBSERVE', choices=('OBSERVE', 'SHADOW'))
    v.add_argument('--data-state', default='REPLAY', choices=('REPLAY', 'LIVE', 'SYNTHETIC'))
    v.add_argument('--source-sha')
    v.add_argument('--out', required=True)
    for p in (d, r, v):
        p.add_argument('--candidate-b1b2', action='store_true',
                       help='CANDIDATE rules B1/B2 (odys_brain.candidate; not frozen; default OFF = Brain 0.3.0)')
        g = p.add_mutually_exclusive_group()
        g.add_argument('--authority', help='the campaign\'s pinned MODEL-AUTHORITY json (default: the committed default)')
        g.add_argument('--authority-shadow', action='store_true',
                       help='every model stream SHADOW: the campaign\'s evaluator authority could not be pinned')
    pin = sub.add_parser('authority-pin')
    pin.add_argument('--work-root', required=True)
    pin.add_argument('--out', required=True)
    pin.add_argument('--expect-sha256', help='when --out already exists: the sha256 the campaign record names for it (an '
                                            'existing pin is returned only as a regular 0444 file with that sha256)')
    a = ap.parse_args(argv)
    if getattr(a, 'candidate_b1b2', False):
        candidate.enable()
    try:
        return {'decide': cmd_decide, 'replay': cmd_replay, 'investigate': cmd_investigate,
                'authority-pin': cmd_authority_pin}[a.cmd](a)
    except Refused as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3


if __name__ == '__main__':
    sys.exit(main())
