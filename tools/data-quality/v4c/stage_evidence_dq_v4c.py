#!/usr/bin/env python3
"""DQ v4c (compound phase, design Q5 DQ-2): stage_evidence_dq_v4.py (a758f851, unchanged in tools/day9/dq4) plus ONE change: the
expected actuator is repeatable (--expect-actuator X [--expect-actuator Y]) and binds by ORDERED EQUALITY: an episode's launched faults
(LAUNCH_V2_ADMITTED faults, in launch order) must equal the expected list exactly; a Gate-A stage (one root) must name exactly one
expected actuator, equal to its receipt's. Report schema day8-eng.c3.stage-evidence-dq.v4c. Every other requirement, threshold and
exit code is v4's. Used only for C14-COMPOUND stages (adoption: approved/C14-COMPOUND/DQ-V4C-ADOPTION.json).

Day 9 LW-2: independent post-run stage evidence / DQ validator v4 (DIAGNOSTIC/UNQUALIFIED).

CHANGES vs v3 (tools/day9/dq3/stage_evidence_dq_v3.py sha256 da87d93b63f4df5ad0b0ab0fb0551f94ab8029922a3fa4c93d6e9fd564329319),
and nothing else (the v1/v2/v3 files are not modified):
  V4-1 (LW-2)  EP_KIND: a dataset manifest of catalogue E1 is a HEALTHY arm. arena-gate's own rule is `run E1` = healthy
               (cmd/arena-gate/run.go: label{catalogueID: string(id), healthy: id == episodeharness.E1}); the sealed Day 9
               pilot contract runs every healthy slot as `run E1` (contracts.healthy_scenario = E1). v3 knew only the Day 8
               catalogue S-HEALTHY, so a genuine Day 9 healthy episode always FAILED EP_KIND. Every other catalogue keeps
               the v3 rule (healthy iff S-HEALTHY*), and a fault launch with catalogue E1 still FAILS.
  V4-2 (LW-2)  --expect-scenario S (REQUIRED for KIND healthy|fault, the Day 9 arm kinds; optional for episode; unused for
               gate): new identity requirement ID_SCENARIO. The dataset manifest catalogue_id and the launched arena-gate
               command (LAUNCH_V2_ADMITTED argv `run S` or `scenario S`) must both be S, the slot's contract scenario;
               (R4-F3) the scenario the real admission built (LAUNCH_V2_ADMITTED scenario) and the one arena-gate ran
               (its `scenario:` line) must be present and equal, and be S for the `run S` form.
               A missing manifest is a FAIL. identities.expected_scenario records S. Strictly more than v3 for those kinds.
  SCHEMA string -> day8-eng.c3.stage-evidence-dq.v4. The v3 header follows unchanged.

v3 header (unchanged):

Day 9 release closure: independent post-run stage evidence / DQ validator v3 (DIAGNOSTIC/UNQUALIFIED).

CHANGES vs v2 (tools/day9/a4/dq/stage_evidence_dq_v2.py sha256 67443e83d3eda029035b680469afce3fbee478c3adedb5d04b5831e97bf8ea84),
and nothing else (Day 9 defects A4-P1-3 / M14-M18, M20; frozen v1/v2 files are not modified):
  V3-1 (M18)  --expect-cluster-uid, --expect-source, --expect-gate-sha and --expect-image are REQUIRED and non-blank (no
              Day 8 cluster default; an omitted or empty expectation was a skipped identity check): else tool error (exit 1).
  V3-2 (M17)  an external seal pin (--seal-file or --expect-sums-sha256) is REQUIRED: without one the CLI is a tool error
              (exit 1); check_seal() without a pin records SEAL_PIN FAIL (evidence), never WARN.
  V3-3 (M14)  every guard trace-sink TICK reading (a dict; {} included) must carry numeric non-negative received/dropped/
              rejected (else TRACE_SPANS_NO_LOSS FAIL) and retained (else TRACE_BUDGET FAIL) instead of being aggregated as
              0; a TICK without a reading INSIDE the span of traced TICKs (readings stopped mid-world) FAILs
              TRACE_SPANS_NO_LOSS. TICKs before the first / after the last reading (world not yet up / torn down) are allowed.
  V3-4 (M15)  a phase record must carry integer samples and consecutive; absent is inconsistent (was read as 0).
  V3-5 (M16)  CAPTURE_LOGS_DIAGNOSTICS requires totals.read_errors present and 0 (absent was read as 0); its counters and
              the telemetry duplicate_samples must be integer 0 (False/0.0/absent are not zero; R1-F4).
  V3-6 (M20)  an archived metric series with fewer than 2 samples counts as a grid-gap series (was gap-free) and is
              reported in facts sparse_series; this feeds the WARN-level COUNTER_RESET_MISSING_GRID only (verdict-neutral).
  V3-7        a run telemetry capture's series list must be non-empty, every series an object with a labels object and a
              non-empty samples list, and reconcile with its own read block (len(series) == read.series, total samples ==
              read.samples > 0); v2 trusted the self-reported read.series, so a capture claiming telemetry_complete with no
              (or empty, or junk) series passed (integration I4; R1-F1). The check is the pure function
              telemetry_capture_problems() (with the R1-F4 duplicate_samples and read.series checks), testable portably (R1-F7).
  V3-8 (R1-F2) the guard enters RUNNING only once the trace sink answers and reads the sink on every RUNNING TICK, so a TICK
              recorded in guard phase RUNNING without a reading is a hole wherever it lies: readings that stop and never
              resume while the world keeps running FAIL TRACE_SPANS_NO_LOSS (V3-3 treated every TICK after the last reading
              as teardown). STARTING/TEARDOWN/GONE TICKs outside the traced span stay allowed.
  SCHEMA string -> day8-eng.c3.stage-evidence-dq.v3. The v2 usage line below is superseded by V3-1/V3-2.

v2 header follows unchanged.

Day 8 cycle 3 lane D: independent post-run stage evidence / DQ validator v2 (DIAGNOSTIC/UNQUALIFIED).

CHANGES vs v1 (stage_evidence_dq_v1.py sha256 72768df2c972cf1fc55cfea435115d6ab5a6362d3386d08e6529632a7c2b0f99), and nothing else:
  R10-a  Raw run log captures run/logs/episodes/*-phase-{baseline,final}-logs.json are now checked against the candidate's
         own artifact contract (4cb1e758 arena/internal/liveworld/episode_logs.go validateEpisodeLogArtifact /
         validateEpisodeLogLines, episode_log_collector_kubectl.go Collect F1-07) instead of on capture_status alone:
           * new requirement RAW_LOGS_<PHASE>_CONTRACT (integrity): schema_version arena.episode.logs.v2, capture_phase equal
             to the file's phase, raw_lines / collected_pods are lists of strings; logs_complete carries no reason and every
             raw line is a JSON object holding the 11 required string fields and no truth label (episode_id, fault_id);
             logs_incomplete carries a bounded reason and no raw lines; any other capture_status is invalid.
           * CAPTURE_LOGS_<PHASE> now also FAILs when a capture claims logs_complete but holds zero raw_lines or zero
             collected_pods (self-contradiction: the candidate collector never completes without >= 1 runtime pod;
             a COMPLETE log plane with no records is already a FAIL for the archived plane, PLANE_LOGS_COMPLETE).
           * facts.raw_log_captures records status / reason / raw_lines / collected_pods counts per phase.
           * a run capture document (any plane) that parses but is not a JSON object is an explicit CAPTURE_* FAIL
             (v1 raised an exception there and reported UNVERIFIABLE; both are HALT / NOT_TRAINABLE).
         Honest logs_incomplete (pod_identity_discontinuity) final captures keep the v1 pod-turnover path unchanged
         (WARN when the streaming capture and the archived BrainView logs plane cover the window, else FAIL).
  R10-b  Reporting fix (verdict-neutral): v1 attached `else:` to the `for rid in turnover_pending` loop instead of the
         `if arch / elif observed` chain, so a PASSing TRACE_CAPTURE_COMPLETE was overwritten with NOT_APPLICABLE
         ("no observation window captured") on every archived episode. FAILs were never overwritten (first FAIL wins),
         so no v1 verdict changes; v2 reports the real PASS.
  SCHEMA string -> day8-eng.c3.stage-evidence-dq.v2.

    python3 -I stage_evidence_dq_v2.py STAGE_DIR KIND [--expect-actuator X] [--expect-sums-sha256 H | --seal-file F]
            [--expect-source REV] [--expect-gate-sha H] [--expect-image DIGEST] [--expect-cluster-uid UID] [--out FILE]

KIND: gate | episode | healthy | fault   (episode = arm taken from the stage's own launch record)

READ-ONLY. Never writes into STAGE_DIR (the episode archive is streamed through `zstd -dc`, no temp files).
Prints one JSON report on stdout (and to --out, which must lie outside STAGE_DIR).

Exit codes (the overnight driver HALTs on 5):
  0  evidence complete, telemetry integrity OK, identities consistent, outcome success
     (gate: receipt QUALIFIED; episode: arena-gate TRAINABLE and not downgraded here)
  3  evidence complete and intact, but scientifically invalid / NOT_TRAINABLE / gate NOT_QUALIFIED (ordinary)
  5  HALT: TELEMETRY_INTEGRITY_FAILURE (Prometheus export missing/empty/not covering the window, trace capture
     INCOMPLETE or spans lost or trace capacity breached, run telemetry/log capture incomplete, journal missing),
     evidence missing or corrupt (seal, ledgers, archive), identity mismatch (transplant risk), or a safety stop
     (guard ABORTED, cleanup not verified, namespace left behind)
  1  tool / input error (bad arguments, STAGE_DIR missing, zstd unavailable)

Trainability is never upgraded: it starts from arena-gate's own dataset manifest disposition and can only be
downgraded. QUALIFIED below means the Gate-A / episode technical outcome only; nothing here is an H27 promotion.
"""
import argparse
import calendar
import glob
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tarfile

SCHEMA = 'day8-eng.c3.stage-evidence-dq.v4c'
EXIT_OK, EXIT_TOOL, EXIT_INVALID, EXIT_HALT = 0, 1, 3, 5
# Prometheus families by signal class (export_prom.py exports every family of the namespace).
RED = ('http_requests_total', 'http_request_duration_seconds_bucket', 'http_request_duration_seconds_count')
SATURATION = ('inflight_requests',)
DEPENDENCY = ('downstream_calls_total', 'downstream_duration_seconds_bucket')
RETRY = ('downstream_attempts_total',)            # attempt="first"|"retry": the retry signal's denominator family
QUEUE = ('queue_depth', 'queue_depth_known', 'queue_consume_duration_seconds_count')
# Event-driven counters exist only after their first event (lazy label sets): absence is "no event emitted",
# never a measured zero (C3A generic_missing_to_zero_allowed=false), so they are reported, not required.
EVENT_COUNTERS = ('downstream_retry_suppressed_total', 'queue_retry_total', 'queue_dlq_publish_total', 'queue_poison_total', 'shed_requests_total')
SCRAPE = ('up',)
COVERAGE_FAMILIES = ('up', 'http_requests_total')
COVERAGE_MAX_GAP_S = 30.0          # export grid is 5 s; > 30 s without a sample inside the window is a hole
EXPORT_MARGIN_S = 60.0             # export_prom.py exports [runner start - 60 s, runner end + 60 s]
GRID_CADENCE_S = 15.0              # frozen C3B1A canonical grid cadence
SAFE_SUBDIRS = ('archive', 'dataset', 'journal', 'logs', 'proof', 'telemetry', 'world-artifacts')
# R10-a: raw run log capture contract, ported from candidate 4cb1e758 arena/internal/liveworld/episode_logs.go
# (episodeLogSchemaVersion, validateEpisodeLogArtifact, validateEpisodeLogLines).
RAW_LOG_SCHEMA = 'arena.episode.logs.v2'
HEALTHY_RUN_SCENARIO = 'E1'     # V4-1: episodeharness.E1, the healthy `arena-gate run` scenario
RAW_LOG_REQUIRED_STRING_FIELDS = ('event', 'service', 'role', 'version', 'deploy_sha', 'request_id', 'trace_id', 'span_id',
                                  'order_id', 'event_id', 'decision_id')
RAW_LOG_FORBIDDEN_TRUTH_LABELS = ('episode_id', 'fault_id')
CAT_EXIT = {'integrity': EXIT_HALT, 'evidence': EXIT_HALT, 'identity': EXIT_HALT, 'safety': EXIT_HALT,
            'scientific': EXIT_INVALID}

# ---------------------------------------------------------------- helpers


class ToolError(Exception):
    pass


def sha_bytes(b):
    return hashlib.sha256(b).hexdigest()


def sha_file(p):
    h = hashlib.sha256()
    with open(p, 'rb') as f:
        for b in iter(lambda: f.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def _read(p, mode='rb'):
    with open(p, mode) as f:
        return f.read()


def jload(p):
    with open(p, 'rb') as f:
        return json.loads(f.read())


def try_json(p):
    try:
        return jload(p), None
    except FileNotFoundError:
        return None, 'missing'
    except Exception as e:  # noqa: BLE001 - any parse failure is evidence corruption
        return None, 'unparseable: %s' % type(e).__name__


_TS = re.compile(r'(\d{4})-(\d\d)-(\d\d)[T ](\d\d):(\d\d):(\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)$')


def ns(s):
    """RFC 3339 (nano) -> unix ns; Go's zero time and empty -> 0. Raises ValueError on anything else."""
    if s in (None, ''):
        return 0
    m = _TS.match(s)
    if not m:
        raise ValueError('bad timestamp %r' % (s,))
    y, mo, d, h, mi, se = (int(m.group(i)) for i in range(1, 7))
    if y == 1:
        return 0
    frac = int((m.group(7) or '').ljust(9, '0'))
    off = 0 if m.group(8) == 'Z' else (1 if m.group(8)[0] == '+' else -1) * (int(m.group(8)[1:3]) * 3600 + int(m.group(8)[4:6]) * 60)
    return (calendar.timegm((y, mo, d, h, mi, se)) - off) * 10 ** 9 + frac


def secs(s):
    return ns(s) / 1e9


def isint0(v):
    """A JSON integer (bool is not an integer)."""
    return isinstance(v, int) and not isinstance(v, bool)


def telemetry_capture_problems(doc):
    """V3-7/R1-F4: problems with a run telemetry capture's content and its own read block (empty = consistent)."""
    rd = doc.get('read') or {}
    probs = []
    if not is_zero(rd.get('duplicate_samples')):
        probs.append('read.duplicate_samples=%r is not integer 0' % (rd.get('duplicate_samples'),))
    if not (isint0(rd.get('series')) and rd.get('series') > 0):
        probs.append('read.series=%r is not a positive integer' % (rd.get('series'),))
    ser = doc.get('series')
    shaped = isinstance(ser, list) and bool(ser) and all(
        isinstance(x, dict) and isinstance(x.get('labels'), dict) and isinstance(x.get('samples'), list) and x['samples'] for x in ser)
    if not (shaped and len(ser) == rd.get('series') and sum(len(x['samples']) for x in ser) == rd.get('samples')
            and isint0(rd.get('samples')) and rd.get('samples') > 0):
        probs.append('series content (%s) does not reconcile with read.series=%r read.samples=%r' % (
            len(ser) if isinstance(ser, list) else type(ser).__name__, rd.get('series'), rd.get('samples')))
    return probs


def is_zero(v):
    """V3-5/R1-F4: an integer counter that is exactly 0; absent, None, False, 0.0 or a string are not zero."""
    return isint0(v) and v == 0


class Report:
    def __init__(self, stage_dir, kind):
        self.stage_dir, self.kind = stage_dir, kind
        self.req = {}
        self.identities = {}
        self.facts = {}

    def put(self, rid, status, category, reason=''):
        assert status in ('PASS', 'FAIL', 'WARN', 'NOT_APPLICABLE')
        prev = self.req.get(rid)
        if prev and prev['status'] == 'FAIL':     # first FAIL wins; never overwrite a failure
            if status == 'FAIL':
                prev['reasons'].append(reason)
            return
        if prev and status == 'PASS' and prev['status'] == 'WARN':
            return
        self.req[rid] = {'status': status, 'category': category, 'reasons': [reason] if reason else []}

    def ok(self, rid, cond, category, reason_fail, reason_pass=''):
        self.put(rid, 'PASS' if cond else 'FAIL', category, reason_pass if cond else reason_fail)
        return cond

    def fails(self, *cats):
        return [(k, v) for k, v in self.req.items() if v['status'] == 'FAIL' and (not cats or v['category'] in cats)]


# ---------------------------------------------------------------- common evidence


def check_seal(r, d, expect_sums):
    p = os.path.join(d, 'SHA256SUMS')
    if not os.path.isfile(p):
        r.put('SEAL', 'FAIL', 'evidence', 'SHA256SUMS missing (stage not sealed)')
        return
    sums_sha = sha_file(p)
    r.identities['sha256sums_sha256'] = sums_sha
    listed, bad, missing = set(), [], []
    for i, line in enumerate(_read(p).decode('utf-8', 'replace').splitlines()):
        m = re.match(r'^([0-9a-f]{64})  (.+)$', line)
        if not m:
            bad.append('line %d malformed' % (i + 1))
            continue
        rel = os.path.normpath(m.group(2))
        if rel.startswith('..') or os.path.isabs(rel):
            bad.append('path escapes stage: %s' % m.group(2))
            continue
        fp = os.path.join(d, rel)
        listed.add(rel)
        if os.path.islink(fp):
            bad.append('symlink: %s' % rel)
        elif not os.path.isfile(fp):
            missing.append(rel)
        elif sha_file(fp) != m.group(1):
            bad.append('sha256 mismatch: %s' % rel)
    unlisted = []
    for root, dirs, files in os.walk(d):
        for f in files:
            rel = os.path.normpath(os.path.relpath(os.path.join(root, f), d))
            if rel != 'SHA256SUMS' and rel not in listed:
                unlisted.append(rel)
    r.facts['seal'] = {'files': len(listed), 'mismatched': bad[:20], 'missing': missing[:20], 'unlisted': sorted(unlisted)[:20]}
    if bad or missing or unlisted:
        r.put('SEAL', 'FAIL', 'evidence', 'seal broken: %d mismatched/malformed, %d missing, %d unlisted (%s)' % (
            len(bad), len(missing), len(unlisted), (bad + missing + unlisted)[:3]))
    else:
        r.put('SEAL', 'PASS', 'evidence', '%d files verify' % len(listed))
    if expect_sums:
        r.ok('SEAL_PIN', sums_sha == expect_sums, 'evidence', 'SHA256SUMS sha256 %s != external pin %s (re-sealed?)' % (sums_sha, expect_sums),
             'SHA256SUMS matches the external seal pin')
    else:
        r.put('SEAL_PIN', 'FAIL', 'evidence', 'no external seal pin given (--seal-file/--expect-sums-sha256); a re-sealed stage cannot be detected')


def verify_chain(path):
    """day8-live02 runner/guard ledger: previous_sha256 = sha256(previous raw line incl. newline)."""
    raw = _read(path)
    lines = raw.split(b'\n')
    if lines and lines[-1] == b'':
        lines = lines[:-1]
    if not lines:
        return None, [], 'empty'
    prev, evs = '', []
    for i, ln in enumerate(lines):
        try:
            ev = json.loads(ln)
        except Exception:  # noqa: BLE001
            return None, evs, 'line %d unparseable' % (i + 1)
        if ev.get('previous_sha256') != prev or ev.get('seq') != i + 1:
            return None, evs, 'chain broken at seq %d' % (i + 1)
        prev = sha_bytes(ln + b'\n')
        evs.append(ev)
    return prev, evs, None


def check_result_and_ledgers(r, d):
    res, err = try_json(os.path.join(d, 'state', 'RESULT.json'))
    if not r.ok('RESULT', res is not None and isinstance(res.get('guard'), dict), 'evidence', 'state/RESULT.json %s' % (err or 'malformed')):
        return None, []
    r.ok('RESULT_CLASSIFICATION', res.get('classification') == 'DIAGNOSTIC/UNQUALIFIED', 'evidence',
         'RESULT classification %r (must be DIAGNOSTIC/UNQUALIFIED)' % res.get('classification'))
    for k in ('RUNNER-START-TIME', 'RUNNER-END-TIME'):
        p = os.path.join(d, k)
        try:
            v = _read(p, 'r').strip()
            ns(v)
            r.facts[k] = v
        except Exception:  # noqa: BLE001
            r.put('RUNNER_TIMES', 'FAIL', 'evidence', '%s missing or malformed' % k)
    r.put('RUNNER_TIMES', 'PASS', 'evidence')
    head, revs, err = verify_chain(os.path.join(d, 'state', 'RUNNER-LEDGER.jsonl')) if os.path.isfile(os.path.join(d, 'state', 'RUNNER-LEDGER.jsonl')) else (None, [], 'missing')
    if r.ok('RUNNER_LEDGER', err is None, 'evidence', 'RUNNER-LEDGER %s' % err):
        r.ok('RUNNER_LEDGER', res.get('ledger_head_sha256') == head, 'evidence', 'RESULT ledger head != runner ledger head')
    ghead, gevs, gerr = verify_chain(os.path.join(d, 'state', 'GUARD-LEDGER.jsonl')) if os.path.isfile(os.path.join(d, 'state', 'GUARD-LEDGER.jsonl')) else (None, [], 'missing')
    if r.ok('GUARD_LEDGER', gerr is None, 'evidence', 'GUARD-LEDGER %s' % gerr):
        fin = [e for e in gevs if e.get('stage') == 'GUARD_FINISHED']
        r.ok('GUARD_LEDGER', bool(fin) and fin[-1]['data'].get('outcome') == res['guard'].get('outcome'), 'evidence',
             'guard ledger has no GUARD_FINISHED matching RESULT guard outcome')
        if fin:
            r.ok('GUARD_LEDGER', fin[-1]['data'].get('ledger_head_sha256') == res['guard'].get('ledger_head_sha256'), 'evidence',
                 'RESULT guard ledger head != guard ledger GUARD_FINISHED head')
    g = res['guard']
    r.identities.update(step=res.get('step'), namespace=res.get('namespace'), runner_config_sha256=res.get('config_sha256'))
    r.facts['runner'] = {'result': res.get('result'), 'experiment_exit': res.get('experiment_exit'), 'guard_outcome': g.get('outcome'),
                         'cleanup_verified': g.get('cleanup_verified'), 'namespace_present_after': res.get('namespace_present_after'),
                         'aborted': res.get('aborted'), 'guard_breaches': g.get('breaches')}
    r.ok('SAFETY_CLEANUP', g.get('cleanup_verified') is True and res.get('namespace_present_after') is False, 'safety',
         'cleanup not verified (cleanup_verified=%r, namespace_present_after=%r)' % (g.get('cleanup_verified'), res.get('namespace_present_after')))
    aborted = bool(res.get('aborted')) or g.get('outcome') != 'EXPERIMENT_EXITED'
    r.ok('SAFETY_GUARD', not aborted, 'safety', 'guard %s (aborted=%r, breaches=%s): SAFETY_ABORT' % (
        g.get('outcome'), res.get('aborted'), json.dumps(g.get('breaches'), sort_keys=True)))
    return res, gevs


def guard_traces(r, gevs, world_ran):
    """Span budget evidence from the guard's own sink readings: no drop, no reject, retained within budget."""
    started = [e for e in gevs if e.get('stage') == 'GUARD_STARTED']
    th = (started[0]['data'].get('thresholds') if started else None) or {}
    mx, frac = th.get('trace_max_spans'), th.get('trace_retained_fraction_max')
    tevs = [e for e in gevs if e.get('stage') == 'TICK']
    seq = [((e.get('data') or {}).get('observed') or {}).get('trace') for e in tevs]
    running = [(e.get('data') or {}).get('phase') == 'RUNNING' for e in tevs]
    ticks = [t for t in seq if isinstance(t, dict)]     # V3-3: an empty {} reading is a reading that lacks every counter
    num = lambda v: isinstance(v, (int, float)) and not isinstance(v, bool) and v == v and v >= 0
    live = [i for i, t in enumerate(seq) if isinstance(t, dict) and t]
    span = range(live[0], live[-1] + 1) if live else range(0)
    holes = sum(1 for i, t in enumerate(seq) if not (isinstance(t, dict) and t) and (i in span or running[i]))    # V3-8: RUNNING bounds the span
    lacking = {k: sum(1 for t in ticks if not num(t.get(k))) for k in ('received', 'retained', 'dropped', 'rejected')}
    agg = {k: max((t.get(k) for t in ticks if num(t.get(k))), default=None) if ticks else None for k in ('received', 'retained', 'dropped', 'rejected')}
    r.facts['trace_budget'] = dict(agg, ticks=len(ticks), readings_lacking=lacking, mid_world_holes=holes, trace_max_spans=mx, retained_fraction_max=frac,
                                   retained_budget=(mx * frac) if (mx and frac) else None)
    if not world_ran:
        r.put('TRACE_SPANS_NO_LOSS', 'NOT_APPLICABLE', 'integrity', 'no world traffic observed by the guard')
        r.put('TRACE_BUDGET', 'NOT_APPLICABLE', 'integrity')
        return
    if not r.ok('TRACE_SPANS_NO_LOSS', len(ticks) > 0, 'integrity', 'guard recorded no trace-sink reading while a world ran'):
        return
    if lacking['received'] or lacking['dropped'] or lacking['rejected']:
        r.put('TRACE_SPANS_NO_LOSS', 'FAIL', 'integrity', 'trace sink readings without received/loss counters (missing is not zero): %r' % lacking)
    if holes:
        r.put('TRACE_SPANS_NO_LOSS', 'FAIL', 'integrity', '%d guard TICKs inside the traced span or in guard phase RUNNING carry no trace-sink reading (readings stopped while the world ran)' % holes)
    if lacking['retained']:
        r.put('TRACE_BUDGET', 'FAIL', 'integrity', '%d trace sink readings without retained (missing is not zero)' % lacking['retained'])
    r.ok('TRACE_SPANS_NO_LOSS', agg['dropped'] == 0 and agg['rejected'] == 0, 'integrity',
         'trace sink dropped=%s rejected=%s spans' % (agg['dropped'], agg['rejected']), 'dropped=0 rejected=0')
    if mx and frac and agg['retained'] is not None:
        r.ok('TRACE_BUDGET', agg['retained'] <= mx * frac, 'integrity',
             'retained spans %d exceed budget %d (%s x %s): trace capture cannot stay COMPLETE' % (agg['retained'], mx * frac, frac, mx),
             'max retained %d <= %d' % (agg['retained'], mx * frac))
    elif not (mx and frac):
        r.put('TRACE_BUDGET', 'FAIL', 'integrity', 'guard thresholds carry no trace_max_spans / retained fraction')


def check_prom(r, d, namespace, window, require_traffic, require_queue):
    """Prometheus export (export_prom.py): present, internally consistent, spans the runner window, covers the
    scientific window without holes, and carries the RED / saturation / dependency / retry / queue / DLQ families."""
    pe = os.path.join(d, 'prometheus-export')
    summ, err = try_json(os.path.join(pe, 'SUMMARY.json'))
    if not r.ok('PROM_EXPORT', os.path.isdir(pe) and summ is not None, 'integrity', 'Prometheus export %s' % ('dir missing' if not os.path.isdir(pe) else 'SUMMARY.json %s' % err)):
        return
    metrics = summ.get('metrics') or {}
    problems = []
    if summ.get('namespace') != namespace:
        problems.append('export namespace %r != stage namespace %r' % (summ.get('namespace'), namespace))
    data = {}
    for name, m in sorted(metrics.items()):
        doc, e = try_json(os.path.join(pe, name + '.json'))
        if doc is None or doc.get('status') != 'success' or not isinstance((doc.get('data') or {}).get('result'), list):
            problems.append('%s.json %s' % (name, e or 'not a successful query result'))
            continue
        res = doc['data']['result']
        if len(res) != m.get('series') or sum(len(s.get('values') or []) for s in res) != m.get('samples'):
            problems.append('%s.json series/samples differ from SUMMARY' % name)
        data[name] = res
    der, e = try_json(os.path.join(pe, 'DERIVED.json'))
    if der is None:
        problems.append('DERIVED.json %s' % e)
    if not metrics:
        problems.append('export lists no metric families')
    total_samples = sum(m.get('samples') or 0 for m in metrics.values())
    r.facts['prometheus_export'] = {'families': len(metrics), 'series': sum(m.get('series') or 0 for m in metrics.values()),
                                    'samples': total_samples, 'start': summ.get('start'), 'end': summ.get('end'), 'step_s': summ.get('step_s')}
    if problems:
        r.put('PROM_EXPORT', 'FAIL', 'integrity', '; '.join(problems[:5]))
        return
    r.put('PROM_EXPORT', 'PASS', 'integrity', '%d families, %d samples' % (len(metrics), total_samples))
    try:
        rs, re_ = secs(r.facts['RUNNER-START-TIME']), secs(r.facts['RUNNER-END-TIME'])
        r.ok('PROM_EXPORT_WINDOW', summ['start'] <= rs - EXPORT_MARGIN_S + 1 and summ['end'] >= re_ + EXPORT_MARGIN_S - 1, 'integrity',
             'export range [%s, %s] does not span the runner window [%s, %s] +/- %ds' % (summ.get('start'), summ.get('end'), rs, re_, EXPORT_MARGIN_S))
    except (KeyError, TypeError, ValueError):
        r.put('PROM_EXPORT_WINDOW', 'FAIL', 'integrity', 'runner window or export range unknown')
    nonempty = {n for n, res in data.items() if any(s.get('values') for s in res)}
    classes = {'RED': RED, 'SATURATION': SATURATION, 'DEPENDENCY': DEPENDENCY, 'RETRY': RETRY, 'QUEUE_DLQ': QUEUE, 'SCRAPE': SCRAPE}
    sig = {}
    for cls, fams in classes.items():
        need = require_traffic and (cls != 'QUEUE_DLQ' or require_queue)
        miss = [f for f in fams if f not in nonempty]
        sig[cls] = {'families': list(fams), 'missing': miss, 'required': need}
        if not need:
            r.put('SIGNALS_' + cls, 'NOT_APPLICABLE', 'integrity', 'no traffic window' if not require_traffic else 'world has no queues')
        else:
            r.ok('SIGNALS_' + cls, not miss, 'integrity', 'families missing or empty in the export: %s' % miss)
    sig['EVENT_COUNTERS'] = {'families': list(EVENT_COUNTERS), 'present': [f for f in EVENT_COUNTERS if f in nonempty],
                             'note': 'event-driven (lazy) counters: absent = no event emitted, not a measured zero; never zero-filled'}
    r.facts['signal_classes'] = sig
    if not require_traffic or not window:
        r.put('PROM_WINDOW_COVERAGE', 'NOT_APPLICABLE', 'integrity', 'no scientific/qualification window (stage stopped before traffic)')
        return
    ws, we = window
    cov = {}
    G = COVERAGE_MAX_GAP_S
    for fam in COVERAGE_FAMILIES:
        ts = sorted({float(t) for s in data.get(fam, []) for t, _ in (s.get('values') or [])})
        inside = [t for t in ts if ws - G <= t <= we + G]
        pts = sorted(set(inside + [ws, we]))
        gap = max((b - a for a, b in zip(pts, pts[1:])), default=0.0) if inside else max(we - ws, G + 1)
        cov[fam] = {'samples_in_window': len(inside), 'max_gap_s': round(gap, 3)}
        r.ok('PROM_WINDOW_COVERAGE', bool(inside) and gap <= COVERAGE_MAX_GAP_S, 'integrity',
             '%s does not cover window [%s, %s]: %d samples, max gap %.1fs > %.0fs' % (fam, ws, we, len(inside), gap, COVERAGE_MAX_GAP_S))
    down = 0
    for s in data.get('up', []):
        for t, v in s.get('values') or []:
            if ws <= float(t) <= we and float(v) != 1:
                down += 1
    cov['up_not_1_points_in_window'] = down
    r.facts['prom_window_coverage'] = dict(cov, window=[ws, we])
    if down:
        r.put('PROM_SCRAPE_HEALTH', 'WARN', 'integrity', '%d up!=1 grid points inside the window (scrape target down)' % down)
    else:
        r.put('PROM_SCRAPE_HEALTH', 'PASS', 'integrity')


# ---------------------------------------------------------------- gate


def gate(r, d, args, res, gevs):
    q = os.path.join(d, 'qual')
    steps_doc, err = try_json(os.path.join(q, 'QUAL-STEPS.json'))
    if not r.ok('GATE_QUAL_STEPS', steps_doc is not None and isinstance(steps_doc.get('steps'), list), 'evidence', 'qual/QUAL-STEPS.json %s' % (err or 'malformed')):
        return 'EVIDENCE_MISSING', False
    steps = steps_doc['steps']
    by = {}
    for s in steps:
        by.setdefault(s.get('name'), []).append(s)
    last = lambda n: (by.get(n) or [None])[-1]  # noqa: E731
    done = last('DONE')
    r.ok('GATE_QUAL_STEPS', done is not None, 'evidence', 'QUAL-STEPS has no DONE step (driver did not finish)')
    for f in ('deploy.log', 'qualify.log', 'destroy.log'):
        p = os.path.join(q, f)
        r.ok('GATE_LOGS', os.path.isfile(p) and os.path.getsize(p) > 0, 'evidence', 'qual/%s missing or empty' % f)
    wid = last('WORLD_IDENTITY')
    world_ran = wid is not None
    if world_ran:
        r.identities.update(world_bundle_sha256=wid.get('world_bundle_sha256'), generator_revision=wid.get('generator_revision'),
                            image_digest=wid.get('image_digest'), world_namespace=wid.get('namespace'))
        r.ok('ID_NAMESPACE', wid.get('namespace') == res.get('namespace'), 'identity', 'WORLD_IDENTITY namespace %r != RESULT namespace %r' % (wid.get('namespace'), res.get('namespace')))
        worlds = glob.glob(os.path.join(q, 'world-artifacts', 'worlds', 'materialized-*.json'))
        if r.ok('GATE_WORLD_ARTIFACT', len(worlds) == 1, 'evidence', 'expected one materialized world artifact, found %d' % len(worlds)):
            w, e = try_json(worlds[0])
            r.ok('GATE_WORLD_ARTIFACT', w is not None and w.get('WorldBundleSHA256') == wid.get('world_bundle_sha256') and w.get('Namespace') == wid.get('namespace')
                 and os.path.basename(worlds[0]) == 'materialized-%s.json' % (w or {}).get('MaterializedBundleSHA256'),
                 'identity', 'world artifact does not match WORLD_IDENTITY (%s)' % (e or 'bundle/namespace/materialized sha'))
            if w:
                r.ok('ID_CLUSTER', w.get('kube_system_uid') == args.expect_cluster_uid, 'identity', 'world kube_system_uid %r != %r' % (w.get('kube_system_uid'), args.expect_cluster_uid))
        if args.expect_image:
            r.ok('ID_IMAGE', wid.get('image_digest') == args.expect_image, 'identity', 'world image %r != expected %r' % (wid.get('image_digest'), args.expect_image))
        if args.expect_source:
            r.ok('ID_SOURCE', wid.get('generator_revision') == args.expect_source, 'identity', 'generator revision %r != expected %r' % (wid.get('generator_revision'), args.expect_source))
    else:
        r.put('GATE_WORLD_ARTIFACT', 'NOT_APPLICABLE', 'evidence', 'no world was deployed')
    qret, rec_step = last('QUALIFY_RETURNED'), last('RECEIPT')
    receipts = sorted(glob.glob(os.path.join(d, 'receipts', '*.json')))
    outcome = 'NOT_QUALIFIED'
    if rec_step is not None:
        rp = [p for p in receipts if sha_file(p) == rec_step.get('sha256')]
        if r.ok('GATE_RECEIPT', len(receipts) == 1 and len(rp) == 1, 'evidence', 'RECEIPT step names sha %s but receipts/ holds %d file(s), %d matching' % (
                rec_step.get('sha256'), len(receipts), len(rp))):
            rc, e = try_json(rp[0])
            if r.ok('GATE_RECEIPT', rc is not None and rc.get('schema') == 'arena.fault.qualification.receipt.v1', 'evidence', 'receipt %s' % (e or 'schema')):
                b = rc.get('binding') or {}
                bb, be = b.get('build') or {}, b.get('environment') or {}
                r.identities.update(actuator=rc.get('actuator_id'), receipt_sha256=rec_step.get('sha256'), gate_sha256=bb.get('executable_sha256'),
                                    source_revision=bb.get('vcs_revision'), source_modified=bb.get('vcs_modified'), cluster_uid=be.get('cluster_uid'),
                                    go_version=bb.get('go_version'), qualification_episode_id=rc.get('qualification_episode_id'))
                r.ok('ID_RECEIPT_BINDING', bb.get('executable_sha256') == rec_step.get('executable_sha256') and bb.get('vcs_revision') == rec_step.get('vcs_revision')
                     and bb.get('vcs_modified') is False and rec_step.get('vcs_modified') is False and be.get('cluster_uid') == rec_step.get('cluster_uid'),
                     'identity', 'receipt binding differs from the driver RECEIPT step or vcs_modified')
                r.ok('ID_CLUSTER', be.get('cluster_uid') == args.expect_cluster_uid, 'identity', 'receipt cluster %r != %r' % (be.get('cluster_uid'), args.expect_cluster_uid))
                if args.expect_gate_sha:
                    r.ok('ID_GATE_SHA', bb.get('executable_sha256') == args.expect_gate_sha, 'identity', 'receipt arena-gate %r != expected %r' % (bb.get('executable_sha256'), args.expect_gate_sha))
                if args.expect_source:
                    r.ok('ID_SOURCE', bb.get('vcs_revision') == args.expect_source, 'identity', 'receipt revision %r != expected %r' % (bb.get('vcs_revision'), args.expect_source))
                if args.expect_actuator:   # v4c: a Gate-A stage is one root: exactly one expected actuator, its receipt's
                    r.ok('ID_ACTUATOR', len(args.expect_actuator) == 1 and rc.get('actuator_id') == args.expect_actuator[0], 'identity',
                         'receipt actuator %r != expected %r (a Gate-A stage binds exactly one actuator)' % (rc.get('actuator_id'), args.expect_actuator))
                ab, e = try_json(os.path.join(q, 'live-ATTEMPT-BINDING.json'))
                lcv = last('LIVE_CONFIG_VALIDATION') or {}
                abb = (ab or {}).get('binding') or {}
                r.ok('ID_ATTEMPT', ab is not None and ab.get('attempt_id') == rc.get('qualification_episode_id') == lcv.get('attempt_id')
                     and abb.get('actuator_id') == rc.get('actuator_id') and abb.get('target_ref') == rc.get('target_ref')
                     and abb.get('params') == {p.get('name'): p.get('value') for p in rc.get('params') or []},
                     'identity', 'receipt attempt/actuator/target/params not bound to live-ATTEMPT-BINDING / LIVE_CONFIG_VALIDATION (%s)' % (e or 'mismatch'))
                qt = last('QUALIFY_TARGETS') or {}
                qtp = os.path.join(q, 'live-qualify-targets.json')
                r.ok('ID_TARGETS', os.path.isfile(qtp) and sha_file(qtp) == qt.get('sha256') == lcv.get('config_sha256'), 'identity',
                     'live-qualify-targets.json sha does not match QUALIFY_TARGETS / LIVE_CONFIG_VALIDATION')
                want = {'prepare': 'OK', 'inject': 'APPLIED', 'observe_actuation': 'APPLIED', 'observe_effect': 'OBSERVED', 'recover': 'OK', 'verify_recovery': 'RECOVERED'}
                got = {s.get('name'): s.get('status') for s in rc.get('steps') or []}
                qualified = rc.get('result') == 'QUALIFIED' and rec_step.get('result') == 'QUALIFIED'
                if qualified:
                    r.ok('GATE_RECEIPT_STEPS', all(got.get(k) == v for k, v in want.items()), 'scientific', 'QUALIFIED receipt with steps %s' % got)
                outcome = 'QUALIFIED' if qualified else 'NOT_QUALIFIED'
    else:
        r.ok('GATE_RECEIPT', not receipts, 'evidence', 'receipts/ holds %d file(s) but no RECEIPT step recorded them' % len(receipts))
        r.facts['gate_failure'] = [s for s in steps if s.get('name') in ('ERROR', 'QUALIFY_RETURNED', 'DONE')]
    r.facts['gate'] = {'qualify_exit': (qret or {}).get('exit'), 'done_exit': (done or {}).get('exit'), 'receipt_result': (rec_step or {}).get('result')}
    r.ok('GATE_OUTCOME_CONSISTENT', (outcome == 'QUALIFIED') == ((done or {}).get('exit') == 0 and (qret or {}).get('exit') == 0 and res.get('result') == 'COMPLETE'),
         'evidence', 'receipt outcome %s inconsistent with driver exits %s / runner %s' % (outcome, r.facts['gate'], res.get('result')))
    window = None
    if world_ran and last('QUALIFY_TARGETS') and qret:
        window = (secs(last('QUALIFY_TARGETS')['at']), secs(qret['at']))
    guard_traces(r, gevs, world_ran)
    check_prom(r, d, res.get('namespace'), window, require_traffic=world_ran, require_queue=False)
    return outcome, world_ran


# ---------------------------------------------------------------- episode: arm and scenario (V4-1, V4-2)


def healthy_catalogue(cat):
    """V4-1: is a manifest catalogue a healthy arm? The Day 8 catalogue S-HEALTHY* (v3 rule) or arena-gate's healthy run E1
    (cmd/arena-gate/run.go: label{catalogueID: string(id), healthy: id == episodeharness.E1}), the Day 9 pilot contract."""
    cat = cat if isinstance(cat, str) else ''
    return cat == 'S-HEALTHY' or cat.startswith('S-HEALTHY') or cat == HEALTHY_RUN_SCENARIO


def scenario_problem(expect, manifest, launch_argv, admitted, printed):
    """V4-2: None when the dataset manifest catalogue and the launched arena-gate command (`run S` | `scenario S`, from
    LAUNCH_V2_ADMITTED argv) are both the slot's contract scenario S, and (R4-F3) the scenario the real admission built
    (LAUNCH_V2_ADMITTED scenario) and the one arena-gate ran (its `scenario:` line) are present and equal, and are S itself for
    the `run S` form (a catalogue entry builds a harness scenario of its own id: S-HEALTHY builds E1); else the reason.
    Missing evidence is a problem."""
    if not isinstance(expect, str) or not expect.strip():
        return 'no contract scenario expectation'
    if not isinstance(manifest, dict):
        return 'contract scenario %r but no dataset manifest' % expect
    cat = manifest.get('catalogue_id')
    cmd = list(launch_argv[:2]) if isinstance(launch_argv, list) else []
    if cat != expect or len(cmd) != 2 or cmd[0] not in ('run', 'scenario') or cmd[1] != expect:
        return 'contract scenario %r but manifest catalogue %r and launched command %r' % (expect, cat, cmd)
    if not isinstance(admitted, str) or not admitted or admitted != printed:
        return 'contract scenario %r but the admitted scenario %r and the scenario arena-gate ran %r differ or are missing' % (expect, admitted, printed)
    if cmd[0] == 'run' and admitted != expect:
        return 'contract scenario %r but the admission built %r' % (expect, admitted)
    return None


# ---------------------------------------------------------------- episode: experiment log


def parse_experiment_log(p):
    out = {'kv': {}, 'faults': [], 'events': {}, 'admission': None, 'errors': []}
    txt = _read(p).decode('utf-8', 'replace')
    dec = json.JSONDecoder()
    i = txt.find('\n{\n')
    if i >= 0:
        try:
            out['admission'] = dec.raw_decode(txt[i + 1:])[0]
        except ValueError:
            pass
    for ln in txt.splitlines():
        m = re.match(r'^(RECEIPT_BUNDLE_READY|LAUNCH_V2_ADMITTED) (\{.*\})$', ln)
        if m:
            try:
                out['events'][m.group(1)] = json.loads(m.group(2))
            except ValueError:
                out['errors'].append('bad %s line' % m.group(1))
            continue
        m = re.match(r'^(scenario|scenario_digest|episode|state|validity|archive_sha256|cleanup): (.*)$', ln)
        if m:
            out['kv'][m.group(1)] = m.group(2).strip()
            continue
        if ln.startswith('fault\t'):
            out['faults'].append(ln.split('\t')[1:])
        elif ln.startswith('dataset\t'):
            out['kv']['dataset_line'] = ln
        elif ln.startswith('arena-gate: dataset manifest:'):
            out['kv']['manifest_refused'] = ln
        elif ln.startswith('arena-gate: '):
            out['errors'].append(ln[:400])
    return out


# ---------------------------------------------------------------- episode: raw run log capture contract (R10-a)


def _raw_log_line_error(i, line):
    """Port of validateEpisodeLogLines for one line; returns an error string or None."""
    if not isinstance(line, str):
        return 'raw line %d is not a string' % i
    if line.strip() == '':
        return 'raw line %d is empty' % i
    try:
        rec = json.loads(line)
    except ValueError:
        return 'raw line %d is not a valid JSON object' % i
    if not isinstance(rec, dict):
        return 'raw line %d is not a JSON object' % i
    for k in RAW_LOG_FORBIDDEN_TRUTH_LABELS:
        if k in rec:
            return 'raw line %d contains forbidden truth label %s' % (i, k)
    for k in RAW_LOG_REQUIRED_STRING_FIELDS:
        if k not in rec:
            return 'raw line %d is missing required field %s' % (i, k)
        if not isinstance(rec[k], str):
            return 'raw line %d field %s must be a string' % (i, k)
    return None


def raw_log_capture_problems(doc, phase):
    """Contract problems of one raw run log capture (validateEpisodeLogArtifact plus the F1-07 collector rule that a
    COMPLETE capture names the runtime pods it read). Returns (contract_problems, emptiness_problems, facts)."""
    contract, empty = [], []
    st = doc.get('capture_status')
    lines, pods = doc.get('raw_lines'), doc.get('collected_pods')
    facts = {'capture_status': st, 'reason': doc.get('reason'),
             'raw_lines': len(lines) if isinstance(lines, list) else None,
             'collected_pods': len(pods) if isinstance(pods, list) else None}
    if doc.get('schema_version') != RAW_LOG_SCHEMA:
        contract.append('schema_version %r != %s' % (doc.get('schema_version'), RAW_LOG_SCHEMA))
    if doc.get('capture_phase') != phase:
        contract.append('capture_phase %r in the %s capture file' % (doc.get('capture_phase'), phase))
    for name, v in (('raw_lines', lines), ('collected_pods', pods)):
        if v is not None and not isinstance(v, list):
            contract.append('%s is %s, not a list' % (name, type(v).__name__))
    lines = lines if isinstance(lines, list) else []
    pods = pods if isinstance(pods, list) else []
    if st == 'logs_complete':
        if doc.get('reason'):
            contract.append('complete capture carries an incomplete reason %r' % doc.get('reason'))
        if not lines:
            empty.append('claims logs_complete but holds 0 raw_lines (self-contradiction)')
        if not pods:
            empty.append('claims logs_complete but names 0 collected_pods (the collector never completes without a runtime pod, F1-07)')
        if any(not isinstance(p, str) or not p for p in pods) or len(set(x for x in pods if isinstance(x, str))) != len(pods):
            contract.append('collected_pods must be distinct non-empty pod UIDs')
        for i, ln in enumerate(lines):
            e = _raw_log_line_error(i, ln)
            if e:
                contract.append(e)
                break
    elif st == 'logs_incomplete':
        if not isinstance(doc.get('reason'), str) or not doc.get('reason'):
            contract.append('incomplete capture without a bounded reason')
        if lines:
            contract.append('incomplete capture carries %d unqualified raw lines' % len(lines))
    else:
        contract.append('capture_status %r is not logs_complete / logs_incomplete' % (st,))
    return contract, empty, facts


# ---------------------------------------------------------------- episode: manifest phase rules (port of internal/dataset/manifest.go)

POLICY_FIELDS = ('baseline_consecutive', 'baseline_poll_ns', 'baseline_timeout_ns', 'healthy_min_observation_ns', 'effect_min_evidence_ns',
                 'effect_consecutive', 'effect_poll_ns', 'recovery_min_evidence_ns', 'recovery_consecutive', 'recovery_poll_ns')
STOP = {'BASELINE': {'MINIMUM_EVIDENCE_AND_STABLE', 'PHASE_TIMEOUT', 'EVIDENCE_INCOMPLETE', 'CANCELLED'},
        'OBSERVATION': {'MINIMUM_EVIDENCE_AND_STABLE', 'FAULT_PHASES_COMPLETE', 'PHASE_TIMEOUT', 'EVIDENCE_INCOMPLETE', 'CANCELLED'},
        'EFFECT': {'EFFECT_ESTABLISHED', 'TARGET_CLEARED', 'TARGET_REPLACED', 'PHASE_TIMEOUT', 'EVIDENCE_INCOMPLETE', 'CANCELLED'},
        'RECOVERY': {'RECOVERY_ESTABLISHED', 'PHASE_TIMEOUT', 'EVIDENCE_INCOMPLETE', 'CANCELLED'}}


def policy_digest(version, policy):
    canon = '{"version":%s,%s}' % (json.dumps(version), ','.join('"%s":%s' % (k, json.dumps(policy[k])) for k in POLICY_FIELDS))
    return sha_bytes(canon.encode())


def _rec_validate(r, name, phase, first, last, req_consec):
    if r is None:
        return None
    st, en = ns(r.get('start')), ns(r.get('end'))
    isint = lambda v: isinstance(v, int) and not isinstance(v, bool)
    if not (isint(r.get('samples')) and isint(r.get('consecutive'))):
        return '%s phase record lacks integer samples/consecutive (missing is not zero)' % name
    if (r.get('phase') != phase or st == 0 or en < st or r.get('duration_ns') != en - st or st < first or en > last
            or r.get('samples', 0) < 0 or r.get('consecutive', 0) < 0 or r.get('consecutive', 0) > r.get('samples', 0)):
        return '%s phase record is inconsistent' % name
    sr, cr = r.get('stop_reason'), r.get('criterion', '')
    if sr not in STOP[phase]:
        return '%s phase stop reason is invalid' % name
    if sr == 'MINIMUM_EVIDENCE_AND_STABLE' and phase == 'BASELINE' and (cr != 'ADMITTED' or r.get('consecutive', 0) < req_consec):
        return '%s stable baseline criterion is inconsistent' % name
    if phase == 'OBSERVATION' and sr in ('MINIMUM_EVIDENCE_AND_STABLE', 'FAULT_PHASES_COMPLETE', 'PHASE_TIMEOUT') and cr != sr:
        return '%s observation criterion is inconsistent' % name
    if phase == 'EFFECT' and sr == 'EFFECT_ESTABLISHED' and (cr != 'OBSERVED' or r.get('consecutive', 0) < req_consec):
        return '%s established effect is inconsistent' % name
    if phase == 'RECOVERY' and ((sr == 'RECOVERY_ESTABLISHED' and (cr != 'RECOVERED' or r.get('consecutive', 0) < req_consec))
                                or (sr != 'RECOVERY_ESTABLISHED' and cr == 'RECOVERED')):
        return '%s scientific recovery is inconsistent' % name
    return None


def _recovery_start(f, policy):
    """validateRecoveryStart incl. DEF-033 (recovery_anchor EFFECT_END only for a self-clearing CONTROLLER_RECONCILE fault)."""
    fid, anchor, mode = f.get('fault_id'), f.get('recovery_anchor', ''), f.get('recovery_mode', '')
    eff, rec = f.get('effect'), f.get('recovery')
    cleared, applied = ns(f.get('cleared_at')), ns(f.get('applied_at'))
    if anchor == '':
        if mode != '':
            return '%s recovery mode recorded without a recovery anchor' % fid
        if rec is not None and (cleared == 0 or ns(rec['start']) != cleared):
            return '%s recovery does not start at clearance' % fid
        if eff is not None and rec is not None and ns(eff['end']) > ns(rec['start']):
            return '%s effect overlaps recovery' % fid
        return None
    if anchor != 'EFFECT_END':
        return '%s recovery anchor %r is unknown' % (fid, anchor)
    if mode != 'CONTROLLER_RECONCILE':
        return '%s recovery anchored at the effect end is only for a self-clearing CONTROLLER_RECONCILE fault, not %r' % (fid, mode)
    if eff is None or eff.get('stop_reason') != 'EFFECT_ESTABLISHED':
        return '%s recovery anchored at the effect end without an established effect' % fid
    if eff.get('duration_ns', 0) < policy['effect_min_evidence_ns']:
        return '%s effect established on less than the minimum evidence' % fid
    if cleared == 0 or not cleared > applied or cleared > ns(eff['end']):
        return '%s was not cleared by its controller during its effect phase' % fid
    if rec is not None and ns(rec['start']) != ns(eff['end']):
        return '%s recovery does not start at the end of its effect phase' % fid
    return None


def validate_phases(p):
    """Port of dataset.Phases.validate; returns an error string or None."""
    if not p.get('policy_version') or not p.get('policy_digest'):
        return 'phases without a policy identity'
    pol = p.get('policy') or {}
    if any(k not in pol for k in POLICY_FIELDS):
        return 'phase policy incomplete'
    if policy_digest(p['policy_version'], pol) != p['policy_digest']:
        return 'phase-policy digest is inconsistent'
    es, ee = ns(p.get('episode_start')), ns(p.get('episode_end'))
    if es == 0 or ee < es or p.get('episode_duration_ns') != ee - es:
        return 'phases episode interval is inconsistent'
    b, o = p.get('baseline'), p.get('observation')
    err = _rec_validate(b, 'baseline', 'BASELINE', es, ee, pol['baseline_consecutive'])
    if err:
        return err
    if b is not None and ns(b['start']) != es:
        return 'baseline does not start the scientific episode'
    err = _rec_validate(o, 'observation', 'OBSERVATION', es, ee, 0)
    if err:
        return err
    if o is not None and b is not None and ns(o['start']) < ns(b['end']):
        return 'observation overlaps baseline'
    for f in p.get('faults') or []:
        if not f.get('fault_id'):
            return 'fault phase without fault id'
        eff_start = ns(o['start']) if o is not None else es
        err = _rec_validate(f.get('effect'), f['fault_id'] + ' effect', 'EFFECT', eff_start, ee, pol['effect_consecutive'])
        if err:
            return err
        rec_end = ee
        if f.get('recovery') is not None and ns(f['recovery']['end']) > rec_end:
            rec_end = ns(f['recovery']['end'])
        err = _rec_validate(f.get('recovery'), f['fault_id'] + ' recovery', 'RECOVERY', eff_start, rec_end, pol['recovery_consecutive'])
        if err:
            return err
        if f.get('effect') is not None and (ns(f.get('applied_at')) == 0 or ns(f['effect']['start']) != ns(f.get('applied_at'))):
            return '%s effect does not start at application' % f['fault_id']
        err = _recovery_start(f, pol)
        if err:
            return err
    return None


def validate_manifest(m, fname):
    """Port of dataset.Manifest.Validate + Read (file name binding). Returns error string or None."""
    if m.get('schema') != 'arena.dataset.manifest.v1':
        return 'schema %r' % m.get('schema')
    if not re.match(r'^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$', m.get('episode_id') or ''):
        return 'episode id'
    if fname != m['episode_id'] + '.json':
        return 'file %s holds episode %s' % (fname, m['episode_id'])
    dec = m.get('decision') or {}
    disp, reasons = dec.get('disposition'), dec.get('reasons')
    if disp == 'TRAINABLE':
        if reasons:
            return 'TRAINABLE with rejection reasons'
        if not m.get('archive_complete') or not m.get('brainview_sha256') or not m.get('truth_seal') or not m.get('archive_sha256'):
            return 'TRAINABLE without a complete archive, BrainView and truth reference'
        if not dec.get('recovery_class'):
            return 'TRAINABLE without a recovery class'
        ph = m.get('phases')
        if not ph or ph.get('baseline') is None or ph.get('observation') is None:
            return 'TRAINABLE without its adaptive-phase record'
    elif disp == 'NOT_TRAINABLE':
        if not reasons:
            return 'NOT_TRAINABLE without a reason'
    else:
        return 'disposition %r' % disp
    if m.get('phases') is not None:
        try:
            return validate_phases(m['phases'])
        except (KeyError, TypeError, ValueError) as e:
            return 'phases malformed: %s' % e
    return None


# ---------------------------------------------------------------- episode: archive


# v4c (compound phase, contract lane REPORT section 5 item 10): tokens that must never be Brain-visible in a compound episode. Bare
# service names are not tokens (every BrainView carries them as metric labels); the target is caught through the fault / truth keys.
C14_LEAK_TOKENS = ('compound', 'COMPOUND', 'DC-1', 'S-DEPENDENT', 'causal_chain', '"E4"', 'run E4', 'F-SERVICE-LATENCY', 'F-POD-CRASH', 'fault_id',
                   'controlled_fault', 'target_service', 'caller_x', 'callee_y', 'compound_proof')


def read_archive(path):
    """Stream archive.tar.zst through `zstd -dc`; hash every member; extract only bounded facts."""
    zstd = shutil.which('zstd')
    if not zstd:
        raise ToolError('zstd binary not found (needed to read the episode archive)')
    p = subprocess.Popen([zstd, '-dc', '--', path], stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    members, facts, err = {}, {}, None
    try:
        with tarfile.open(fileobj=p.stdout, mode='r|') as tf:
            for mem in tf:
                if not mem.isfile():
                    members[mem.name] = {'type': 'non-file'}
                    continue
                raw = tf.extractfile(mem).read()
                members[mem.name] = {'size': len(raw), 'sha256': sha_bytes(raw)}
                if mem.name in ('manifest.json', 'meta/episode.json', 'evaluator/outcome.json', 'evaluator/truth.json'):
                    facts[mem.name] = json.loads(raw)
                elif mem.name == 'evaluator/truth.seal':
                    facts[mem.name] = raw.decode().strip()
                elif mem.name == 'observation/traces.json':
                    t = json.loads(raw)
                    facts['traces'] = {'capture': t.get('capture'), 'window': t.get('window'), 'records': len(t.get('records') or []), 'schema': t.get('schema')}
                    del t
                elif mem.name == 'brain/brainview.json':
                    b = json.loads(raw)
                    facts['brainview'] = brainview_facts(b)
                    low = raw.decode('utf-8', 'replace')
                    facts['brainview_leaks'] = sorted({t for t in C14_LEAK_TOKENS if t in low})   # v4c: reported; judged by C14_BRAINVIEW_LEAK only
                    del b, low
                del raw
    except (tarfile.TarError, ValueError, OSError, EOFError) as e:
        err = '%s: %s' % (type(e).__name__, e)
    finally:
        try:
            p.stdout.close()
        except OSError:
            pass
        rc = p.wait()
        se = p.stderr.read().decode('utf-8', 'replace')[-300:]
    if rc != 0 and not err:
        err = 'zstd exit %d %s' % (rc, se)
    return members, facts, err


def brainview_facts(b):
    w = b.get('window') or {}
    ws, we = ns(w.get('start')), ns(w.get('end'))
    traces = b.get('traces') or []
    logs = b.get('logs') or []
    tids = {s.get('trace_id') for s in traces if s.get('trace_id')}
    lt = [x.get('trace_id') for x in logs if x.get('trace_id')]
    linked = sum(1 for t in lt if t in tids)
    resets, gap_series, worst_gap, series, sparse = 0, 0, 0.0, 0, 0
    for s in b.get('metrics') or []:
        series += 1
        smp = [(ns(x['at']), x.get('value')) for x in s.get('samples') or []]
        smp.sort()
        if s.get('name', '').endswith(('_total', '_count', '_sum', '_bucket')):
            if any(isinstance(a[1], (int, float)) and isinstance(c[1], (int, float)) and c[1] < a[1] for a, c in zip(smp, smp[1:])):
                resets += 1
        ts = [t for t, _ in smp]
        g = max(((c - a) / 1e9 for a, c in zip(ts, ts[1:])), default=0.0)
        if len(ts) < 2:
            sparse += 1
            gap_series += 1
        elif g > GRID_CADENCE_S + 0.5:
            gap_series += 1
        worst_gap = max(worst_gap, g)
    tr_in = [ns(s.get('start')) for s in traces]
    return {'window': [w.get('start'), w.get('end')], 'completeness': b.get('completeness'), 'logs': len(logs), 'traces': len(traces),
            'metric_series': series, 'trace_ids': len(tids), 'logs_with_trace_id': len(lt), 'logs_linked_to_trace': linked,
            'counter_reset_series': resets, 'grid_gap_series': gap_series, 'sparse_series': sparse, 'worst_grid_gap_s': round(worst_gap, 3),
            'first_span_offset_s': round((min(tr_in) - ws) / 1e9, 3) if tr_in and ws else None,
            'last_span_gap_s': round((we - max(tr_in)) / 1e9, 3) if tr_in and we else None}


def check_archive(r, d, episode_id, manifest, log_archive_sha):
    adir = os.path.join(d, 'run', 'archive', 'episodes', episode_id)
    path = os.path.join(adir, 'archive.tar.zst')
    if not r.ok('ARCHIVE', os.path.isfile(path), 'evidence', 'episode archive missing at run/archive/episodes/%s' % episode_id):
        return None
    file_sha = sha_file(path)
    side = _read(os.path.join(adir, 'archive.sha256'), 'r').split() if os.path.isfile(os.path.join(adir, 'archive.sha256')) else []
    comp, e1 = try_json(os.path.join(adir, 'COMPLETE'))
    env, e2 = try_json(os.path.join(d, 'run', 'archive', 'envelopes', episode_id + '.json'))
    probs = []
    if not side or side[0] != file_sha:
        probs.append('archive.sha256 sidecar does not match the archive')
    if comp is None or comp.get('archive_sha256') != file_sha or comp.get('episode_id') != episode_id or comp.get('archive_size') != os.path.getsize(path):
        probs.append('COMPLETE marker %s' % (e1 or 'does not bind this archive'))
    if env is None or env.get('archive_sha256') != file_sha or env.get('episode_id') != episode_id or env.get('state') != 'COMPLETE':
        probs.append('run envelope %s' % (e2 or 'does not bind this archive / state %r' % (env or {}).get('state')))
    if log_archive_sha and log_archive_sha != file_sha:
        probs.append('experiment log archive_sha256 %s != archive' % log_archive_sha)
    if manifest and manifest.get('archive_sha256') != file_sha:
        probs.append('manifest archive_sha256 != archive')
    r.identities['archive_sha256'] = file_sha
    members, facts, err = read_archive(path)
    if err:
        probs.append('archive unreadable: ' + err)
    inner = facts.get('manifest.json') or {}
    ent = {x.get('path'): x for x in inner.get('entries') or []}
    if not ent:
        probs.append('archive manifest.json missing/empty')
    for pth, x in ent.items():
        mm = members.get(pth)
        if not mm or mm.get('sha256') != x.get('sha256') or mm.get('size') != x.get('size'):
            probs.append('archive member %s does not match the archive manifest' % pth)
    extra = set(members) - set(ent) - {'manifest.json'}
    if extra:
        probs.append('archive members not in its manifest: %s' % sorted(extra)[:3])
    if inner.get('episode_id') != episode_id:
        probs.append('archive bound to episode %r' % inner.get('episode_id'))
    seal = facts.get('evaluator/truth.seal')
    if seal is None or inner.get('truth_seal') != seal:
        probs.append('truth seal member does not match the archive manifest')
    if manifest:
        if manifest.get('truth_seal') and manifest['truth_seal'] != seal:
            probs.append('manifest truth_seal != archive truth seal')
        bv = ent.get('brain/brainview.json') or {}
        if manifest.get('brainview_sha256') and manifest['brainview_sha256'] != bv.get('sha256'):
            probs.append('manifest brainview_sha256 != archived BrainView')
    meta = facts.get('meta/episode.json') or {}
    if meta.get('episode_id') != episode_id:
        probs.append('meta episode id %r' % meta.get('episode_id'))
    if probs:
        r.put('ARCHIVE', 'FAIL', 'evidence', '; '.join(probs[:6]))
    else:
        r.put('ARCHIVE', 'PASS', 'evidence', '%d members verify; bound to %s' % (len(members), episode_id))
    facts['_members'] = len(members)
    return facts


# ---------------------------------------------------------------- episode


def episode(r, d, args, res, gevs):
    logp = os.path.join(d, 'state', 'experiment.log')
    if not r.ok('EP_EXPERIMENT_LOG', os.path.isfile(logp), 'evidence', 'state/experiment.log missing'):
        return 'EVIDENCE_MISSING', None, None
    L = parse_experiment_log(logp)
    kv, launch, bundle = L['kv'], L['events'].get('LAUNCH_V2_ADMITTED'), L['events'].get('RECEIPT_BUNDLE_READY')
    if not r.ok('EP_LAUNCH', launch is not None and bundle is not None, 'evidence', 'experiment log lacks LAUNCH_V2_ADMITTED / RECEIPT_BUNDLE_READY'):
        return 'EVIDENCE_MISSING', None, None
    planned = launch.get('faults') or []
    healthy = len(planned) == 0
    arm = 'healthy' if healthy else 'fault'
    r.facts['arm'] = arm
    if args.kind in ('healthy', 'fault'):
        r.ok('EP_KIND', args.kind == arm, 'evidence', 'KIND %s but the stage launched a %s episode (%d faults)' % (args.kind, arm, len(planned)))
    planned_ids = [f[0] for f in planned]
    if args.expect_actuator:   # v4c: ordered equality with the launched faults (both actuators of a compound episode bound)
        r.ok('ID_ACTUATOR', list(args.expect_actuator) == planned_ids, 'identity', 'expected actuators %s are not exactly the launched faults %s (ordered)' % (args.expect_actuator, planned_ids))
    # receipts: exactly the bundle the launcher admitted, bound to the same build as the admission (no transplant)
    adm, e = try_json(os.path.join(d, 'ADMISSION-SPEC.json'))
    ab = (adm or {}).get('binding') or {}
    r.ok('EP_ADMISSION', adm is not None and bool(ab.get('executable_sha256')), 'evidence', 'ADMISSION-SPEC.json %s' % (e or 'has no binding'))
    rb = bundle.get('receipts') or {}
    rfiles = {os.path.basename(p)[:-5]: p for p in glob.glob(os.path.join(d, 'receipts', '*.json'))}
    r.ok('EP_RECEIPTS', set(rb) == set(rfiles) and all(sha_file(rfiles[k]) == v for k, v in rb.items()), 'evidence',
         'receipts/ %s differ from RECEIPT_BUNDLE_READY %s' % (sorted(rfiles), sorted(rb)))
    r.ok('EP_RECEIPTS', set(planned_ids) <= set(rb), 'evidence', 'launched faults %s lack receipts %s' % (planned_ids, sorted(rb)))
    for k, p in sorted(rfiles.items()):
        rc, e = try_json(p)
        bb = ((rc or {}).get('binding') or {}).get('build') or {}
        r.ok('ID_RECEIPT_BINDING', rc is not None and rc.get('result') == 'QUALIFIED' and bb.get('executable_sha256') == ab.get('executable_sha256')
             and bb.get('vcs_revision') == ab.get('vcs_revision') and bb.get('vcs_modified') is False
             and ((rc.get('binding') or {}).get('environment') or {}).get('cluster_uid') == ab.get('cluster_uid'),
             'identity', 'receipt %s not QUALIFIED or bound to another build/cluster than the admission (transplant)' % k)
    r.identities.update(gate_sha256=ab.get('executable_sha256'), source_revision=ab.get('vcs_revision'), go_version=ab.get('go_version'),
                        cluster_uid=ab.get('cluster_uid'), receipts=rb, launched_faults=planned, scenario_shape=kv.get('scenario'),
                        scenario_digest=kv.get('scenario_digest'), world_bundle_sha256=launch.get('world'))
    r.ok('ID_CLUSTER', ab.get('cluster_uid') == args.expect_cluster_uid, 'identity', 'admission cluster %r != %r' % (ab.get('cluster_uid'), args.expect_cluster_uid))
    if args.expect_gate_sha:
        r.ok('ID_GATE_SHA', ab.get('executable_sha256') == args.expect_gate_sha, 'identity', 'arena-gate %r != expected %r' % (ab.get('executable_sha256'), args.expect_gate_sha))
    if args.expect_source:
        r.ok('ID_SOURCE', ab.get('vcs_revision') == args.expect_source, 'identity', 'revision %r != expected %r' % (ab.get('vcs_revision'), args.expect_source))
    episode_id = kv.get('episode')
    if not r.ok('EP_EPISODE_ID', bool(episode_id), 'evidence', 'experiment log names no episode'):
        return 'EVIDENCE_MISSING', None, None
    r.identities['episode_id'] = episode_id
    state = kv.get('state')
    # manifest (arena-gate's own scientific verdict)
    mfiles = glob.glob(os.path.join(d, 'run', 'dataset', '*.json'))
    manifest, refused = None, kv.get('manifest_refused')
    if refused:
        r.ok('EP_MANIFEST', not mfiles, 'evidence', 'manifest refused in the log but a manifest file exists')
        r.put('EP_MANIFEST_REFUSED', 'FAIL', 'scientific', refused)
    elif r.ok('EP_MANIFEST', len(mfiles) == 1, 'evidence', 'expected exactly one dataset manifest, found %d (state %s)' % (len(mfiles), state)):
        manifest, e = try_json(mfiles[0])
        if r.ok('EP_MANIFEST', manifest is not None, 'evidence', 'dataset manifest %s' % e):
            verr = validate_manifest(manifest, os.path.basename(mfiles[0]))
            r.ok('EP_MANIFEST_VALID', verr is None, 'evidence', 'manifest fails the candidate\'s own Validate rules (arena-gate would never write it): %s' % verr)
            dl = kv.get('dataset_line', '')
            disp = (manifest.get('decision') or {}).get('disposition')
            r.ok('EP_MANIFEST_MATCHES_RUN', dl.startswith('dataset\t%s\t' % disp) and manifest.get('episode_id') == episode_id
                 and manifest.get('episode_state') == state, 'evidence',
                 'manifest (disposition %s, episode %s, state %s) does not match what arena-gate printed (%r, state %s)' % (
                     disp, manifest.get('episode_id'), manifest.get('episode_state'), dl[:80], state))
    # technical outcome as recorded
    g = res['guard']
    faults_applied = [f for f in L['faults'] if len(f) >= 3 and f[2] == 'APPLIED']
    if res.get('aborted') or g.get('outcome') != 'EXPERIMENT_EXITED':
        outcome = 'SAFETY_ABORT'
    elif state == 'ARCHIVED' and refused:
        outcome = 'ARCHIVED_MANIFEST_REFUSED'
    elif state == 'ARCHIVED':
        outcome = 'ARCHIVED_' + (kv.get('validity') or 'UNKNOWN')
    elif state == 'FAILED' and not faults_applied and not healthy:
        outcome = 'REFUSED_PRE_INJECTION'
    else:
        outcome = state or 'UNKNOWN'
    r.facts['recorded'] = {'episode_state': state, 'validity': kv.get('validity'), 'cleanup': kv.get('cleanup'), 'fault_lines': L['faults'],
                           'dataset_line': kv.get('dataset_line'), 'manifest_refused': refused, 'errors': L['errors'][:4]}
    observed = state in ('ARCHIVED', 'INVALID')     # scientific observation completed and was captured
    reached_baseline = bool(glob.glob(os.path.join(d, 'run', 'telemetry', 'episodes', '*-phase-baseline-telemetry.json'))) or observed or (
        manifest is not None and (manifest.get('phases') or {}).get('baseline') is not None)
    world_ran = reached_baseline
    # identities across world artifact / capture identities / truth / manifest
    worlds = glob.glob(os.path.join(d, 'run', 'world-artifacts', 'worlds', 'materialized-*.json'))
    w = None
    if r.ok('EP_WORLD_ARTIFACT', len(worlds) == 1, 'evidence', 'expected one materialized world artifact, found %d' % len(worlds)):
        w, e = try_json(worlds[0])
        r.ok('EP_WORLD_ARTIFACT', w is not None and os.path.basename(worlds[0]) == 'materialized-%s.json' % w.get('MaterializedBundleSHA256'), 'evidence',
             'world artifact %s' % (e or 'name does not carry its materialized bundle sha'))
    if w:
        r.identities.update(materialized_bundle_sha256=w.get('MaterializedBundleSHA256'), execution_bundle_sha256=w.get('ExecutionBundleSHA256'),
                            world_seed=(w.get('GenerationInput') or {}).get('seed'), world_regime=(w.get('GenerationInput') or {}).get('regime'),
                            generator_sha=w.get('world_generator_revision'), runtime_image_digest=(w.get('build_provenance') or {}).get('runtime_image_digest'))
        r.ok('ID_WORLD', w.get('WorldBundleSHA256') == launch.get('world') and w.get('EpisodeID') == episode_id and w.get('Namespace') == res.get('namespace')
             and w.get('kube_system_uid') == args.expect_cluster_uid, 'identity',
             'world artifact (bundle/episode/namespace/cluster) does not match the launch/run/cluster')
        if args.expect_image:
            r.ok('ID_IMAGE', (w.get('build_provenance') or {}).get('runtime_image_digest') == args.expect_image, 'identity',
                 'world runtime image %r != expected %r' % ((w.get('build_provenance') or {}).get('runtime_image_digest'), args.expect_image))
        if args.expect_source:
            r.ok('ID_SOURCE', w.get('world_generator_revision') == args.expect_source and w.get('execution_source_sha') == args.expect_source, 'identity',
                 'world generator/execution revision != expected %s' % args.expect_source)
    if manifest:
        pv = manifest.get('provenance') or {}
        r.identities.update(manifest_config_sha256=pv.get('config_sha256'), catalogue_id=manifest.get('catalogue_id'),
                            catalogue_variant=manifest.get('catalogue_variant'), episode_seed=manifest.get('episode_seed'))
        r.ok('ID_MANIFEST_PROVENANCE', pv.get('gate_sha256') == ab.get('executable_sha256') and pv.get('source_revision') == ab.get('vcs_revision')
             and pv.get('source_modified') is False and pv.get('cluster_uid') == ab.get('cluster_uid') and manifest.get('scenario_digest') == kv.get('scenario_digest'),
             'identity', 'manifest provenance (gate/source/cluster/scenario digest) differs from the admission binding')
        if w and pv.get('world_seed'):
            r.ok('ID_MANIFEST_PROVENANCE', pv.get('world_seed') == (w.get('GenerationInput') or {}).get('seed') and pv.get('generator_sha') == w.get('world_generator_revision')
                 and pv.get('runtime_image_digest') == (w.get('build_provenance') or {}).get('runtime_image_digest'), 'identity',
                 'manifest world seed/generator/image differ from the world artifact')
        healthy_cat = healthy_catalogue(manifest.get('catalogue_id'))     # V4-1
        r.ok('EP_KIND', healthy_cat == healthy, 'evidence', 'catalogue %s but launch arm %s' % (manifest.get('catalogue_id'), arm))
    # V4-2: the slot's contract scenario binds the manifest catalogue and the launched command (Day 9 arm kinds).
    if args.expect_scenario is not None:
        r.identities['expected_scenario'] = args.expect_scenario
        prob = scenario_problem(args.expect_scenario, manifest, launch.get('argv'), launch.get('scenario'), kv.get('scenario'))
        r.ok('ID_SCENARIO', prob is None, 'identity', prob or '', 'manifest catalogue and launched command are the contract scenario %s' % args.expect_scenario)
    window = None
    if observed and manifest and ns(manifest.get('window_start')) and ns(manifest.get('window_end')):
        window = (secs(manifest['window_start']), secs(manifest['window_end']))
    # capture planes produced by the run (telemetry / logs / proof): identity-bound, complete
    caps, turnover_pending, raw_logs = {}, [], {}
    for plane, pat, status_key, ok_val in (('telemetry', 'telemetry/episodes/*-phase-%s-telemetry.json', 'capture_status', 'telemetry_complete'),
                                           ('logs', 'logs/episodes/*-phase-%s-logs.json', 'capture_status', 'logs_complete'),
                                           ('proof', 'proof/episodes/*-phase-%s-proof.json', 'terminal_status', None)):
        for ph in ('baseline', 'final'):
            need = (ph == 'baseline' and reached_baseline) or (ph == 'final' and observed)
            fs = glob.glob(os.path.join(d, 'run', pat % ph))
            rid = 'CAPTURE_%s_%s' % (plane.upper(), ph.upper())
            raw_rid = 'RAW_LOGS_%s_CONTRACT' % ph.upper()     # R10-a
            if not need and not fs:
                r.put(rid, 'NOT_APPLICABLE', 'integrity', 'episode never reached the %s capture' % ph)
                if plane == 'logs':
                    r.put(raw_rid, 'NOT_APPLICABLE', 'integrity', 'episode never reached the %s capture' % ph)
                continue
            if not r.ok(rid, len(fs) == 1, 'integrity', 'run/%s %s capture missing (%d files) although the episode reached it' % (plane, ph, len(fs))):
                if plane == 'logs':
                    r.put(raw_rid, 'FAIL', 'integrity', 'raw %s log capture missing (%d files)' % (ph, len(fs)))
                continue
            doc, e = try_json(fs[0])
            if not r.ok(rid, isinstance(doc, dict), 'integrity', '%s %s capture %s' % (plane, ph, e or 'is not a JSON object')):
                if plane == 'logs':
                    r.put(raw_rid, 'FAIL', 'integrity', 'raw %s log capture %s' % (ph, e or 'is not a JSON object'))
                continue
            empty_probs = []
            if plane == 'logs':      # R10-a: the raw capture must satisfy the candidate's own artifact contract
                contract_probs, empty_probs, raw_logs[ph] = raw_log_capture_problems(doc, ph)
                r.ok(raw_rid, not contract_probs, 'integrity',
                     '%s raw log capture violates the candidate artifact contract (episode_logs.go): %s' % (ph, '; '.join(contract_probs[:3])),
                     '%s capture %s: schema, status semantics and %d raw lines verify' % (ph, doc.get('capture_status'), raw_logs[ph]['raw_lines'] or 0))
            idt = doc.get('identity') or {}
            r.ok('ID_CAPTURE', idt.get('episode_id') == episode_id and idt.get('namespace') == res.get('namespace') and idt.get('kube_system_uid') == args.expect_cluster_uid
                 and (not w or (idt.get('world_bundle_sha256') == w.get('WorldBundleSHA256') and idt.get('materialized_bundle_sha256') == w.get('MaterializedBundleSHA256')
                                and idt.get('execution_bundle_sha256') == w.get('ExecutionBundleSHA256'))), 'identity',
                 '%s %s capture identity does not match the episode/world/cluster' % (plane, ph))
            turnover = ph == 'final' and not healthy and (
                (plane == 'logs' and doc.get('capture_status') == 'logs_incomplete' and doc.get('reason') == 'pod_identity_discontinuity')
                or (plane == 'proof' and doc.get('telemetry_status') == 'telemetry_complete' and doc.get('logs_status') == 'logs_incomplete'))
            if turnover:
                turnover_pending.append(rid)    # resolved below against the streaming capture and the archived logs plane
                continue
            if plane == 'proof':
                r.ok(rid, doc.get('telemetry_status') == 'telemetry_complete' and doc.get('logs_status') == 'logs_complete', 'integrity',
                     '%s proof says telemetry=%s logs=%s' % (ph, doc.get('telemetry_status'), doc.get('logs_status')))
            else:
                rd = doc.get('read') or {}
                if plane == 'telemetry':    # V3-7: the content must reconcile with the capture's own read block
                    empty_probs = telemetry_capture_problems(doc)
                r.ok(rid, doc.get(status_key) == ok_val and not empty_probs,
                     'integrity', '%s %s capture %s=%r %s' % (plane, ph, status_key, doc.get(status_key), '; '.join(empty_probs) if empty_probs else
                                                              'read=' + json.dumps({k: rd.get(k) for k in ('series', 'samples', 'duplicate_samples')})))
                if plane == 'telemetry':
                    caps[ph] = {'status': doc.get(status_key), 'series': rd.get('series'), 'samples': rd.get('samples'), 'grid_instants': rd.get('grid_instants'),
                                'duplicate_samples': rd.get('duplicate_samples'), 'window': [doc.get('window_start'), doc.get('window_end')]}
                if ph == 'final' and manifest:
                    r.ok('EP_WINDOW_BINDING', ns(doc.get('window_start')) == ns(manifest.get('window_start')) and ns(doc.get('window_end')) == ns(manifest.get('window_end')),
                         'integrity', '%s final capture window != manifest scientific window' % plane)
    r.facts['run_telemetry_captures'] = caps
    r.facts['raw_log_captures'] = raw_logs
    if observed:
        diag = glob.glob(os.path.join(d, 'run', 'logs', 'episodes', '*-phase-final-log-capture-diagnostics.json'))
        x, e = try_json(diag[0]) if len(diag) == 1 else (None, 'missing')
        tt = (x or {}).get('totals') or {}
        r.ok('CAPTURE_LOGS_DIAGNOSTICS', x is not None and x.get('complete') is True and is_zero(tt.get('containers_uncovered')) and is_zero(tt.get('containers_tainted'))
             and is_zero((x.get('watch') or {}).get('decode_errors')) and is_zero(tt.get('read_errors')), 'integrity',
             'log capture diagnostics %s' % (e or json.dumps({k: tt.get(k) for k in ('containers_uncovered', 'containers_tainted', 'read_errors')}) + ' complete=%r' % (x or {}).get('complete')))
        if window is None:
            fin = caps.get('final') or {}
            if fin.get('window') and ns(fin['window'][0]):
                window = (secs(fin['window'][0]), secs(fin['window'][1]))
    else:
        r.put('CAPTURE_LOGS_DIAGNOSTICS', 'NOT_APPLICABLE', 'integrity', 'no final capture (state %s)' % state)
    # archive: BrainView planes, trace capture, correlation, counter/grid DQ
    arch = None
    if observed:
        arch = check_archive(r, d, episode_id, manifest, kv.get('archive_sha256'))
    else:
        r.put('ARCHIVE', 'NOT_APPLICABLE', 'evidence', 'episode state %s: no archive is produced' % state)
        r.ok('ARCHIVE', not glob.glob(os.path.join(d, 'run', 'archive', 'episodes', '*', 'archive.tar.zst')) or state == 'ABORTED', 'evidence',
             'an archive exists although the run reports state %s' % state)
    if arch:
        bv, tr = arch.get('brainview') or {}, arch.get('traces') or {}
        comp = bv.get('completeness') or {}
        r.facts['archive'] = {'members': arch.get('_members'), 'brainview': {k: v for k, v in bv.items() if k != 'completeness'},
                              'plane_completeness': {k: (v or {}).get('status') for k, v in comp.items()}, 'trace_capture': tr}
        r.ok('TRACE_CAPTURE_COMPLETE', ((tr.get('capture') or {}).get('status') == 'COMPLETE') and (comp.get('traces') or {}).get('status') == 'COMPLETE', 'integrity',
             'trace capture %s / BrainView traces plane %s' % ((tr.get('capture') or {}).get('status'), (comp.get('traces') or {}).get('status')))
        r.ok('TRACE_CAPTURE_COMPLETE', tr.get('records', 0) > 0 and tr.get('records') == bv.get('traces'), 'integrity',
             'trace records: observation %s vs BrainView %s (lost or truncated)' % (tr.get('records'), bv.get('traces')))
        for plane in ('logs', 'metrics'):
            r.ok('PLANE_%s_COMPLETE' % plane.upper(), (comp.get(plane) or {}).get('status') == 'COMPLETE' and bv.get(plane if plane == 'logs' else 'metric_series', 0) > 0,
                 'integrity', 'BrainView %s plane %s' % (plane, (comp.get(plane) or {}).get('status')))
        r.put('PLANE_KUBERNETES', 'PASS' if (comp.get('kubernetes') or {}).get('status') in ('COMPLETE', 'INCOMPLETE') else 'FAIL', 'integrity',
              'kubernetes plane %s (snapshot plane: INCOMPLETE is normal; adequacy is arena-gate\'s F1-08 rule)' % (comp.get('kubernetes') or {}).get('status'))
        if manifest:
            r.ok('EP_WINDOW_BINDING', ns((bv.get('window') or [None])[0]) == ns(manifest.get('window_start')) and ns((bv.get('window') or [None, None])[1]) == ns(manifest.get('window_end')),
                 'integrity', 'archived BrainView window != manifest window')
        lt = bv.get('logs_with_trace_id', 0)
        if bv.get('logs') and bv.get('traces'):
            frac = bv.get('logs_linked_to_trace', 0) / lt if lt else 0.0
            r.facts['correlation'] = {'logs_with_trace_id': lt, 'linked': bv.get('logs_linked_to_trace'), 'linked_fraction': round(frac, 4), 'trace_ids': bv.get('trace_ids')}
            r.ok('CORRELATION_IDS', lt > 0 and frac > 0, 'integrity', 'no log record carries a trace id present in the trace plane (correlation broken)')
            if 0 < frac < 0.5:
                r.put('CORRELATION_IDS', 'WARN', 'integrity', 'only %.1f%% of trace-bearing log records link to a captured span' % (100 * frac))
        if turnover_pending:
            x, _ = try_json((glob.glob(os.path.join(d, 'run', 'logs', 'episodes', '*-phase-final-log-capture-diagnostics.json')) or [''])[0])
            tt = (x or {}).get('totals') or {}
            churn = (tt.get('pods_deleted') or 0) > 0 or any((p.get('restarts') or 0) > 0 for p in (x or {}).get('pods') or [])
            ok = (x is not None and x.get('complete') is True and tt.get('containers_uncovered') == 0 and tt.get('containers_tainted') == 0
                  and churn and (comp.get('logs') or {}).get('status') == 'COMPLETE' and bv.get('logs', 0) > 0)
            for rid in turnover_pending:
                if ok:
                    r.put(rid, 'WARN', 'integrity', 'legacy final log snapshot logs_incomplete (pod_identity_discontinuity) during a pod-turnover fault; '
                          'streaming capture complete (0 uncovered/tainted, pods_deleted=%s) and archived BrainView logs plane COMPLETE' % tt.get('pods_deleted'))
                else:
                    r.put(rid, 'FAIL', 'integrity', 'final logs incomplete (pod turnover) and the streaming capture / archived logs plane does not cover it')
            turnover_pending = []
        r.facts['counter_grid_dq'] = {'counter_reset_series': bv.get('counter_reset_series'), 'grid_gap_series': bv.get('grid_gap_series'),
                                      'worst_grid_gap_s': bv.get('worst_grid_gap_s'),
                                      'contract': 'C3B1A counter_policy.counter_reset_action=REJECT_WINDOW, canonical cadence 15 s (feature-window level; not an episode verdict)'}
        if bv.get('counter_reset_series') or bv.get('grid_gap_series'):
            r.put('COUNTER_RESET_MISSING_GRID', 'WARN', 'scientific', '%s counter series reset, %s series with grid gaps > 15 s: affected feature windows are REJECT_WINDOW under frozen C3B1A' % (
                bv.get('counter_reset_series'), bv.get('grid_gap_series')))
        else:
            r.put('COUNTER_RESET_MISSING_GRID', 'PASS', 'scientific', 'no counter reset, no grid gap in the archived metrics')
        out = arch.get('evaluator/outcome.json') or {}
        truth = arch.get('evaluator/truth.json') or {}
        r.facts['_c14_archive'] = {'truth': truth, 'traces': arch.get('traces'), 'brainview_leaks': arch.get('brainview_leaks')}   # v4c compound block input
        r.ok('ID_TRUTH', truth.get('episode_id') == episode_id and (truth.get('world') or {}).get('world_bundle_sha256') == launch.get('world')
             and (not w or (truth.get('seeds') or {}).get('world') == (w.get('GenerationInput') or {}).get('seed'))
             and [f.get('fault_id') for f in truth.get('faults') or []] == planned_ids, 'identity',
             'sealed truth (episode/world/seed/faults) does not match the launch')
        r.facts['evaluator_outcome'] = out
    elif observed:
        r.put('TRACE_CAPTURE_COMPLETE', 'FAIL', 'integrity', 'no readable archive: trace capture cannot be shown COMPLETE')
    else:   # R10-b: v1 bound this `else` to the for-loop below (always ran, masking a PASS as NOT_APPLICABLE)
        r.put('TRACE_CAPTURE_COMPLETE', 'NOT_APPLICABLE', 'integrity', 'no observation window captured (state %s)' % state)
    for rid in turnover_pending:
        r.put(rid, 'FAIL', 'integrity', 'final logs incomplete and no archived logs plane to show coverage')
    # manifest diagnostics that the candidate recorded (DBLV-002 trace capture, required signals)
    if manifest:
        bad_diag = [x for x in manifest.get('diagnostics') or [] if (x.startswith('trace_capture\t') and 'complete=false' in x)
                    or re.match(r'^signal \S+ present=(false|true) known=false|^signal \S+ present=false', x)]
        r.ok('MANIFEST_DIAGNOSTICS', not bad_diag, 'integrity', 'arena-gate recorded telemetry defects: %s' % [b[:160] for b in bad_diag[:3]])
    # journal ground truth (fault episodes)
    journal_check(r, d, episode_id, planned_ids, healthy, manifest, arch, faults_applied, state)
    guard_traces(r, gevs, world_ran)
    q_needed = bool(((L.get('admission') or {}).get('world') or {}).get('topology', {}).get('queues'))
    check_prom(r, d, res.get('namespace'), window, require_traffic=world_ran and window is not None, require_queue=q_needed)
    # scientific consistency of a TRAINABLE verdict (never upgrade; only downgrade)
    if manifest:
        sci_consistency(r, manifest, healthy, arch, L, res, planned_ids)
    return outcome, manifest, healthy


C14_ACTUATORS = ('F-SERVICE-LATENCY', 'F-POD-CRASH')
C14_WINDOWS = ('A_ONLY', 'B_EFFECT', 'OVERLAP', 'POST')
C14_SIGNAL = {'F-SERVICE-LATENCY': 'delayed_ops', 'F-POD-CRASH': 'crashed_path_ops'}
C14_GRACE_S = 300.0
C14_OFFSETS = ((180.0, 300.0), (120.0, 240.0))   # shifted (A 180 s, B 300 s) or base (120 s, 240 s) + the 60 s onset shift
C14_TTL_S = 240.0


def _dur_s(v):
    """Seconds of a truth offset / TTL: a number (ns when > 1e6, else s) or a Go duration string ('3m0s')."""
    if isinstance(v, (int, float)):
        return v / 1e9 if v > 1e6 else float(v)
    if isinstance(v, str):
        tot, num = 0.0, ''
        units = {'h': 3600.0, 'm': 60.0, 's': 1.0, 'ms': 1e-3, 'us': 1e-6, 'ns': 1e-9}
        for x in re.findall(r'([0-9.]+)(h|ms|us|ns|m|s)', v):
            tot += float(x[0]) * units[x[1]]
        return tot if re.fullmatch(r'([0-9.]+(h|ms|us|ns|m|s))+', v) else None
    return None


def compound_dc1(r, d, args, m):
    """v4c: the compound requirements of S-DEPENDENT-COMPOUND/DC-1 (contract lane REPORT section 5, items 1-13; the v4 requirements
    above apply unchanged to both faults). Every check is evidence-only and can only add a failure."""
    x, y = args.expect_pair
    m = m or {}
    ep = m.get('episode_id') or ''
    faults = (m.get('phases') or {}).get('faults') or []
    # 1 scenario E4 at version 6
    r.ok('C14_SCENARIO_V6', m.get('scenario_version') == 6 and m.get('scenario_shape') == 'E4' and m.get('catalogue_id') == 'E4', 'identity',
         'manifest scenario %r / %r version %r is not E4 version 6' % (m.get('scenario_shape'), m.get('catalogue_id'), m.get('scenario_version')))
    # 3 one receipt per root, bound to X and Y, distinct digests
    L = parse_experiment_log(os.path.join(d, 'state', 'experiment.log')) if os.path.isfile(os.path.join(d, 'state', 'experiment.log')) else {'events': {}}
    launched = ((L['events'].get('LAUNCH_V2_ADMITTED') or {}).get('faults')) or []
    rf = {os.path.basename(p)[:-5]: p for p in glob.glob(os.path.join(d, 'receipts', '*.json'))}
    digests = {k: sha_file(v) for k, v in rf.items()}
    r.ok('C14_RECEIPTS', sorted(rf) == sorted(C14_ACTUATORS) and len(set(digests.values())) == 2
         and [(f[0], f[1]) for f in launched if len(f) >= 2] == [(C14_ACTUATORS[0], x), (C14_ACTUATORS[1], y)], 'identity',
         'receipts %s / launched %s are not one distinct receipt per root bound to A on %s and B on %s' % (sorted(rf), [f[:2] for f in launched], x, y))
    # 4 exactly two journals, RECOVERY_VERIFIED, bound to the manifest, 300 s grace
    js = sorted(glob.glob(os.path.join(d, 'run', 'journal', ep, '*.json'))) if ep else []
    jd = {}
    for p in js:
        doc, _ = try_json(p)
        jd[os.path.basename(p)[:-5]] = doc or {}
    jw = []
    if sorted(jd) != sorted(C14_ACTUATORS):
        jw.append('journals %s are not exactly %s' % (sorted(jd), list(C14_ACTUATORS)))
    for fid, j in sorted(jd.items()):
        if j.get('state') != 'RECOVERY_VERIFIED':
            jw.append('%s journal state %r' % (fid, j.get('state')))
        try:
            g = secs(j['recovery_deadline']) - secs(j['deadline'])
            if abs(g - C14_GRACE_S) > 1e-6:
                jw.append('%s recovery grace %.0f s is not %.0f s' % (fid, g, C14_GRACE_S))
        except (KeyError, TypeError, ValueError):
            jw.append('%s journal has no deadline / recovery_deadline' % fid)
        f = next((z for z in faults if z.get('fault_id') == fid), None)
        try:
            if f is None or abs(secs(f['applied_at']) - secs(j['applied_at'])) > 1 or abs(secs(f['cleared_at']) - secs(j['removed_at'])) > 1:
                jw.append('%s manifest applied/cleared not within 1 s of the journal' % fid)
        except (KeyError, TypeError, ValueError):
            jw.append('%s manifest / journal instants unreadable' % fid)
    r.ok('C14_JOURNALS', not jw, 'evidence', '; '.join(jw))
    # 5 truth: causal_chain, X then Y, offsets, TTL
    arch = r.facts.get('_c14_archive') or {}
    truth = arch.get('truth') or {}
    tf = truth.get('faults') or []
    tw = []
    if truth.get('relationship') != 'causal_chain':
        tw.append('relationship %r' % truth.get('relationship'))
    if [((t.get('target') or {}).get('service')) for t in tf] != [x, y] or [t.get('fault_id') for t in tf] != list(C14_ACTUATORS):
        tw.append('truth faults %s are not A on %s then B on %s' % ([(t.get('fault_id'), (t.get('target') or {}).get('service')) for t in tf], x, y))
    offs = tuple(_dur_s(t.get('offset')) for t in tf[:2])
    ttls = [_dur_s(t.get('ttl')) for t in tf[:2]]
    if len(tf) == 2 and (None in offs or not any(all(abs(a - b) <= 1e-6 for a, b in zip(offs, o)) for o in C14_OFFSETS)):
        tw.append('truth offsets %s are not %s' % (offs, C14_OFFSETS))
    if len(tf) == 2 and any(t is None or abs(t - C14_TTL_S) > 1e-6 for t in ttls):
        tw.append('truth TTLs %s are not %.0f s' % (ttls, C14_TTL_S))
    r.ok('C14_TRUTH', not tw, 'identity', '; '.join(tw))
    # 7 trace capture spans both faults' windows (no span loss is TRACE_SPANS_NO_LOSS, unchanged)
    tr = arch.get('traces') or {}
    win = tr.get('window') or {}
    try:
        ws, we = (ns(win.get('start')), ns(win.get('end'))) if isinstance(win, dict) else (ns(win[0]), ns(win[1]))
        a0 = min(ns(f['applied_at']) for f in faults)
        a1 = max(ns(f['cleared_at']) for f in faults)
        okw = len(faults) == 2 and ws is not None and we is not None and ws <= a0 and we >= a1
    except (KeyError, TypeError, ValueError, IndexError):
        okw = False
    r.ok('C14_TRACE_WINDOWS', okw and (tr.get('capture') in (None, 'COMPLETE', 'complete') or isinstance(tr.get('capture'), dict)), 'integrity',
         'the trace capture window %r does not span both faults\' applied..cleared instants' % (win,))
    # 11 compound_reads (2 x 4), compound_edges (4), drain_checks (both)
    rw = []
    if [f.get('fault_id') for f in faults] != list(C14_ACTUATORS):
        rw.append('manifest faults %s are not exactly [A, B]' % [f.get('fault_id') for f in faults])
    for f in faults:
        reads = f.get('compound_reads') or []
        sig = C14_SIGNAL.get(f.get('fault_id'))
        if sorted(x_.get('window') for x_ in reads) != sorted(C14_WINDOWS):
            rw.append('%s compound_reads windows %s' % (f.get('fault_id'), [x_.get('window') for x_ in reads]))
        for x_ in reads:
            o = x_.get('observations')
            if not (isinstance(x_.get('start'), str) and isinstance(x_.get('end'), str) and isinstance(x_.get('natural_evidence'), bool)
                    and ((isinstance(o, dict) and all(isinstance(o.get(k), int) for k in ('exercised_ops', sig, 'mutation_present'))) or x_.get('reason'))):
                rw.append('%s compound_read %s is not schema-valid' % (f.get('fault_id'), x_.get('window')))
        dcs = f.get('drain_checks')
        if not isinstance(dcs, list) or not dcs or not all(isinstance(c.get('at'), str) and isinstance(c.get('drained'), bool) and isinstance(c.get('deferred'), bool) for c in dcs):
            rw.append('%s drain_checks missing or not schema-valid' % f.get('fault_id'))
    edges = (m.get('phases') or {}).get('compound_edges') or []
    if sorted(e.get('window') for e in edges) != sorted(C14_WINDOWS) or not all(isinstance(e.get('counts'), list) and e['counts'] for e in edges if not e.get('reason')):
        rw.append('phases.compound_edges windows %s are not the four windows with counts' % [e.get('window') for e in edges])
    r.ok('C14_COMPOUND_READS', not rw, 'evidence', '; '.join(rw[:6]))
    # 8 the export carries the downstream series of every x_callers and edge slot, and SCRAPE-TIMESTAMPS over the range
    need = sorted({(c.get('service'), c.get('slot')) for e in edges for c in e.get('counts') or []})
    have = set()
    dc, _ = try_json(os.path.join(d, 'prometheus-export', 'downstream_calls_total.json'))
    for sr in ((dc or {}).get('data') or {}).get('result') or []:
        have.add((sr['metric'].get('service'), sr['metric'].get('call_slot')))
    st, _ = try_json(os.path.join(d, 'prometheus-export', 'SCRAPE-TIMESTAMPS.json'))
    ts = [float(t) for sr in ((st or {}).get('data') or {}).get('result') or [] for t, _ in sr.get('values') or []]
    try:
        span = bool(ts) and min(ts) <= secs(m['window_start']) + 30 and max(ts) >= secs(m['window_end']) - 30
    except (KeyError, TypeError, ValueError):
        span = False
    miss = [z for z in need if z not in have]
    r.ok('C14_EXPORT_SLOTS', need and not miss and span, 'integrity', 'downstream series missing for %s (of %d slots) or SCRAPE-TIMESTAMPS does not span the '
         'window (%s)' % (miss[:4], len(need), span))
    # 9 the pod-identity exception only for Y's single pod turnover
    deleted = []
    for p in glob.glob(os.path.join(d, 'run', 'logs', 'episodes', '*-phase-final-log-capture-diagnostics.json')):
        doc, _ = try_json(p)
        deleted += [q.get('name') for q in (doc or {}).get('pods') or [] if q.get('deleted')]
    r.ok('C14_POD_TURNOVER', len(deleted) <= 1 and all(str(n).startswith(y + '-') for n in deleted), 'integrity',
         'pod turnover %s is not at most one pod of Y %s (the pod-identity exception covers Y only)' % (deleted, y))
    # 10 BrainView leak scan
    lk = arch.get('brainview_leaks')
    r.ok('C14_BRAINVIEW_LEAK', lk == [], 'integrity', 'BrainView carries compound / fault tokens %s (or was not readable)' % (lk,))
    # 12 cleanup per fault: no intervention left on X, Y back (journal RECOVERY_VERIFIED, controller reconcile, POST read without mutation)
    post = {f.get('fault_id'): next((x_ for x_ in f.get('compound_reads') or [] if x_.get('window') == 'POST'), {}) for f in faults}
    cw = []
    for fid in C14_ACTUATORS:
        o = (post.get(fid) or {}).get('observations') or {}
        if o.get('mutation_present') != 0:
            cw.append('%s POST read mutation_present %r' % (fid, o.get('mutation_present')))
    if (jd.get(C14_ACTUATORS[1]) or {}).get('recovery_mode') != 'CONTROLLER_RECONCILE':
        cw.append('B recovery mode %r is not CONTROLLER_RECONCILE (Y\'s Deployment reconciled)' % (jd.get(C14_ACTUATORS[1]) or {}).get('recovery_mode'))
    r.ok('C14_CLEANUP_PER_FAULT', not cw, 'safety', '; '.join(cw))
    # 13 never a DAY9-ML row
    r.put('C14_DATASET_EXCLUSION', 'PASS', 'scientific', 'compound episode: excluded from DAY9-ML (Q9); per-fault label sidecar only')
    r.facts['compound'] = {'variant': 'S-DEPENDENT-COMPOUND/DC-1', 'pair': [x, y], 'dataset': 'EXCLUDED_FROM_DAY9_ML (Q9)', 'slots_required': len(need)}


def journal_check(r, d, episode_id, planned_ids, healthy, manifest, arch, faults_applied, state):
    jdir = os.path.join(d, 'run', 'journal', episode_id)
    js = glob.glob(os.path.join(jdir, '*.json'))
    if healthy:
        r.ok('JOURNAL', not js, 'evidence', 'healthy episode has fault journal records %s' % [os.path.basename(x) for x in js])
        return
    if not faults_applied and state != 'ARCHIVED':
        r.put('JOURNAL', 'NOT_APPLICABLE', 'evidence', 'no fault was applied (state %s)' % state)
        return
    recs = {}
    for fid in planned_ids:
        doc, e = try_json(os.path.join(jdir, fid + '.json'))
        if not r.ok('JOURNAL', doc is not None, 'integrity', 'ground-truth journal for %s %s' % (fid, e)):
            continue
        r.ok('JOURNAL', doc.get('episode_id') == episode_id and doc.get('fault_id') == fid and doc.get('actuation') == 'APPLIED' and ns(doc.get('applied_at')) > 0,
             'integrity', 'journal %s not bound/applied (episode %r, actuation %r)' % (fid, doc.get('episode_id'), doc.get('actuation')))
        recs[fid] = doc
    r.facts['journal'] = {k: {x: v.get(x) for x in ('state', 'actuation', 'recovery', 'recovery_mode', 'applied_at', 'removed_at', 'deadline', 'last_progress_at')}
                          for k, v in recs.items()}
    if manifest and recs:
        for f in (manifest.get('phases') or {}).get('faults') or []:
            j = recs.get(f.get('fault_id'))
            if not j:
                continue
            try:
                d_app = abs(ns(f.get('applied_at')) - ns(j.get('applied_at'))) / 1e9
                ok = ns(f.get('cleared_at')) == ns(j.get('removed_at')) and d_app <= 5.0 and ns(j.get('removed_at')) >= ns(j.get('applied_at'))
            except ValueError:
                ok, d_app = False, None
            r.ok('JOURNAL_PHASE_BINDING', ok, 'scientific', '%s manifest applied/cleared (%s / %s) not bound to journal applied/removed (%s / %s)' % (
                f.get('fault_id'), f.get('applied_at'), f.get('cleared_at'), j.get('applied_at'), j.get('removed_at')))
            if f.get('recovery_anchor'):
                r.ok('DEF033_ANCHOR', j.get('recovery_mode') == 'CONTROLLER_RECONCILE' and f.get('recovery_mode') == 'CONTROLLER_RECONCILE', 'scientific',
                     '%s EFFECT_END anchor but journal recovery mode %r' % (f.get('fault_id'), j.get('recovery_mode')))
    if arch:
        out = {x.get('fault_id'): x for x in (arch.get('evaluator/outcome.json') or {}).get('faults') or []}
        for fid, j in recs.items():
            o = out.get(fid) or {}
            r.ok('JOURNAL_PHASE_BINDING', ns(o.get('removed_at')) == ns(j.get('removed_at')), 'scientific',
                 '%s evaluator removed_at %s != journal removed_at %s' % (fid, o.get('removed_at'), j.get('removed_at')))


def sci_consistency(r, m, healthy, arch, L, res, planned_ids):
    dec = m.get('decision') or {}
    disp = dec.get('disposition')
    if disp != 'TRAINABLE':
        r.put('ARENA_GATE_VERDICT', 'FAIL', 'scientific', 'arena-gate disposition %s reasons=%s' % (disp, dec.get('reasons')))
        return
    r.put('ARENA_GATE_VERDICT', 'PASS', 'scientific', 'arena-gate TRAINABLE recovery_class=%s' % dec.get('recovery_class'))
    probs = []
    if m.get('episode_state') != 'ARCHIVED' or m.get('cleanup_state') != 'COMPLETE':
        probs.append('TRAINABLE with episode_state %s cleanup_state %s' % (m.get('episode_state'), m.get('cleanup_state')))
    if res.get('result') != 'COMPLETE' or res.get('experiment_exit') != 0:
        probs.append('TRAINABLE but runner %s exit %s' % (res.get('result'), res.get('experiment_exit')))
    if any(x.startswith('run: ') for x in m.get('diagnostics') or []):
        probs.append('TRAINABLE with a run failure diagnostic')
    ph = m.get('phases') or {}
    mf = [f.get('fault_id') for f in ph.get('faults') or []]
    if healthy:
        if dec.get('recovery_class') != 'NONE' or mf:
            probs.append('healthy TRAINABLE with recovery_class %s / fault phases %s' % (dec.get('recovery_class'), mf))
    else:
        if dec.get('recovery_class') not in ('RECOVERED', 'RECOVERY_INCOMPLETE') or sorted(mf) != sorted(planned_ids):
            probs.append('fault TRAINABLE with recovery_class %s, fault phases %s vs launched %s' % (dec.get('recovery_class'), mf, planned_ids))
    if arch:
        out = arch.get('evaluator/outcome.json') or {}
        if out.get('validity') != 'VALID':
            probs.append('evaluator validity %s' % out.get('validity'))
        for f in out.get('faults') or []:
            if f.get('actuation') != 'APPLIED' or f.get('effect') not in ('OBSERVED', 'NOT_OBSERVED') or f.get('recovery') not in ('RECOVERED', 'RECOVERY_NOT_OBSERVED'):
                probs.append('evaluator fault %s %s/%s/%s' % (f.get('fault_id'), f.get('actuation'), f.get('effect'), f.get('recovery')))
        if not healthy:
            if not any(f.get('effect') == 'OBSERVED' for f in out.get('faults') or []):
                probs.append('no fault effect OBSERVED')
            incomplete = any(f.get('recovery') == 'RECOVERY_NOT_OBSERVED' for f in out.get('faults') or [])
            if (dec.get('recovery_class') == 'RECOVERED') == incomplete:
                probs.append('recovery_class %s inconsistent with evaluator recoveries' % dec.get('recovery_class'))
        ws, we = ns(m.get('window_start')), ns(m.get('window_end'))
        for f in ph.get('faults') or []:
            a = ns(f.get('applied_at'))
            if not (ws <= a < we):
                probs.append('%s applied outside the observation window' % f.get('fault_id'))
    else:
        probs.append('TRAINABLE without a readable archive')
    r.ok('SCIENTIFIC_CONSISTENCY', not probs, 'scientific', '; '.join(probs[:5]))


# ---------------------------------------------------------------- main


def main(argv):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('stage_dir')
    ap.add_argument('kind', choices=('gate', 'episode', 'healthy', 'fault'))
    ap.add_argument('--expect-actuator', action='append')
    ap.add_argument('--expect-compound', choices=('DC-1',), help='v4c: the compound requirements C14_* of S-DEPENDENT-COMPOUND/DC-1')
    ap.add_argument('--expect-pair', nargs=2, metavar=('X', 'Y'), help='v4c: the sealed compound pair (compound_proof caller_x, callee_y)')
    ap.add_argument('--expect-scenario')
    ap.add_argument('--expect-sums-sha256')
    ap.add_argument('--seal-file', help='plan/<STAGE>-A1-SEAL.sha256 written by run_stage_c2.sh (sha256 of SHA256SUMS)')
    ap.add_argument('--expect-source', required=True)
    ap.add_argument('--expect-gate-sha', required=True)
    ap.add_argument('--expect-image', required=True)
    ap.add_argument('--expect-cluster-uid', required=True)
    ap.add_argument('--out')
    try:
        args = ap.parse_args(argv)
    except SystemExit:
        return EXIT_TOOL
    d = os.path.realpath(args.stage_dir)
    if not os.path.isdir(d):
        print(json.dumps({'schema': SCHEMA, 'tool_error': 'stage dir %s missing' % args.stage_dir}))
        return EXIT_TOOL
    if args.out and os.path.realpath(args.out).startswith(d + os.sep):
        print(json.dumps({'schema': SCHEMA, 'tool_error': '--out must not be inside the stage dir'}))
        return EXIT_TOOL
    expect_sums = args.expect_sums_sha256
    empty = [f for f, v in (('--expect-source', args.expect_source), ('--expect-gate-sha', args.expect_gate_sha), ('--expect-image', args.expect_image),
                            ('--expect-cluster-uid', args.expect_cluster_uid)) if not (v or '').strip()]
    if empty:
        print(json.dumps({'schema': SCHEMA, 'tool_error': 'empty expectation(s) %s (an empty expectation would skip the identity check)' % ','.join(empty)}))
        return EXIT_TOOL
    if args.expect_actuator is not None and (any(not (a or '').strip() for a in args.expect_actuator) or len(set(args.expect_actuator)) != len(args.expect_actuator)):
        print(json.dumps({'schema': SCHEMA, 'tool_error': 'empty or repeated --expect-actuator %r (v4c)' % (args.expect_actuator,)}))
        return EXIT_TOOL
    if args.expect_compound and not (args.kind == 'fault' and args.expect_pair and args.expect_scenario == 'E4'
                                     and args.expect_actuator == list(C14_ACTUATORS)):
        print(json.dumps({'schema': SCHEMA, 'tool_error': '--expect-compound DC-1 needs kind fault, --expect-pair X Y, --expect-scenario E4 and '
                                                        '--expect-actuator F-SERVICE-LATENCY --expect-actuator F-POD-CRASH (v4c)'}))
        return EXIT_TOOL
    if args.kind in ('healthy', 'fault') and not (args.expect_scenario or '').strip():
        print(json.dumps({'schema': SCHEMA, 'tool_error': 'KIND %s needs --expect-scenario (V4-2: the slot contract scenario)' % args.kind}))
        return EXIT_TOOL
    if not (args.seal_file or args.expect_sums_sha256):
        print(json.dumps({'schema': SCHEMA, 'tool_error': 'an external seal pin (--seal-file or --expect-sums-sha256) is required'}))
        return EXIT_TOOL
    if args.seal_file:
        try:
            expect_sums = _read(args.seal_file, 'r').split()[0]
        except (OSError, IndexError):
            print(json.dumps({'schema': SCHEMA, 'tool_error': 'seal file %s unreadable' % args.seal_file}))
            return EXIT_TOOL
    r = Report(d, args.kind)
    try:
        check_seal(r, d, expect_sums)
        res, gevs = check_result_and_ledgers(r, d)
        if res is None:
            outcome, manifest, healthy = 'EVIDENCE_MISSING', None, None
        elif args.kind == 'gate':
            outcome, _ = gate(r, d, args, res, gevs)
            manifest, healthy = None, None
        else:
            outcome, manifest, healthy = episode(r, d, args, res, gevs)
            if args.expect_compound:
                compound_dc1(r, d, args, manifest)
        r.facts.pop('_c14_archive', None)
    except ToolError as e:
        print(json.dumps({'schema': SCHEMA, 'tool_error': str(e)}))
        return EXIT_TOOL
    except Exception as e:  # noqa: BLE001 - evidence the validator cannot even read is unverifiable: fail closed (HALT)
        print(json.dumps({'schema': SCHEMA, 'classification': 'DIAGNOSTIC/UNQUALIFIED', 'stage_dir': d, 'kind': args.kind,
                          'technical_outcome': 'UNVERIFIABLE', 'evidence_complete': False, 'telemetry_integrity': 'FAILURE: evidence unreadable',
                          'trainability': 'NOT_APPLICABLE' if args.kind == 'gate' else 'NOT_TRAINABLE', 'halt': ['EVIDENCE_UNVERIFIABLE'],
                          'exception': '%s: %s' % (type(e).__name__, str(e)[:300]), 'exit_code': EXIT_HALT}))
        return EXIT_HALT
    integ = r.fails('integrity')
    ev = r.fails('evidence')
    ident = r.fails('identity')
    safety = r.fails('safety')
    sci = r.fails('scientific')
    telemetry_integrity = 'OK' if not integ else 'FAILURE'
    evidence_complete = not ev
    if args.kind == 'gate':
        trainability = 'NOT_APPLICABLE'
    else:
        base = ((manifest or {}).get('decision') or {}).get('disposition')
        trainability = 'TRAINABLE' if (base == 'TRAINABLE' and not (integ or ev or ident or safety or sci)) else 'NOT_TRAINABLE'
    halt = []
    if integ:
        halt.append('TELEMETRY_INTEGRITY_FAILURE')
    if ev:
        halt.append('EVIDENCE_MISSING_OR_CORRUPT')
    if ident:
        halt.append('IDENTITY_MISMATCH')
    if safety:
        halt.append('SAFETY_STOP')
    if halt:
        code = EXIT_HALT
    elif args.kind == 'gate':
        code = EXIT_OK if outcome == 'QUALIFIED' and not sci else EXIT_INVALID
    else:
        code = EXIT_OK if trainability == 'TRAINABLE' else EXIT_INVALID
    base_disp = ((manifest or {}).get('decision') or {}).get('disposition')
    report = {
        'schema': SCHEMA, 'classification': 'DIAGNOSTIC/UNQUALIFIED', 'h27_formal_acceptance': 'NOT_GRANTED',
        'tool_sha256': sha_file(os.path.abspath(__file__)), 'stage_dir': d, 'kind': args.kind, 'arm': r.facts.get('arm'),
        'seal_ok': r.req.get('SEAL', {}).get('status') == 'PASS' and r.req.get('SEAL_PIN', {}).get('status') != 'FAIL',
        'identities': r.identities,
        'technical_outcome': outcome,
        'arena_gate_disposition': base_disp if args.kind != 'gate' else None,
        'evidence_complete': evidence_complete,
        'telemetry_integrity': telemetry_integrity if not integ else 'FAILURE: ' + '; '.join('%s: %s' % (k, ' | '.join(v['reasons'])[:240]) for k, v in integ[:4]),
        'trainability': trainability,
        'trainability_rule': 'starts from arena-gate\'s manifest disposition; any integrity/evidence/identity/safety/scientific failure downgrades; never upgrades',
        'halt': halt,
        'exit_code': code,
        'requirements': r.req,
        'facts': r.facts,
    }
    txt = json.dumps(report, indent=1, sort_keys=False, default=str)
    if args.out:
        with open(args.out, 'w') as f:
            f.write(txt + '\n')
    print(txt)
    return code


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
