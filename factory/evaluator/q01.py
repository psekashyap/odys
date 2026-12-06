"""Independent Q01 checks over one sealed single-fault (E2) stage.

A re-implementation of the Q01 contract (arena.d9.q01.v1 / v2 / v3) from its specification, not a call into Go. Every check is
PASS, FAIL or MISSING; the outcome is REJECT on any FAIL, else INCONCLUSIVE on any MISSING, else PASS.

Checks (in order): Q01-TOL, Q01-ID, Q01-CAPTURE, Q01-APPLY, Q01-REMOVE, Q01-RECOVERY, Q01-DISPOSITION, Q01-WINDOWS, Q01-GATE-A-GAP,
Q01-TELEMETRY, Q01-BASELINE, Q01-PRE-INJECTION, [v2/v3: Q01-RECOVERY-WINDOW], Q01-POST-RECOVERY, Q01-EFFECT, [Q01-FAMILY-RECOVERY],
[v4: Q01-STATIONARITY, Q01-GUARD].

Not re-implemented (fail closed, never PASS): the two contract v3 exceptions, anchored recovery (DEF-033) and the queue drain rule
(Q01-QUEUE-DRAIN). Where the v3 rule would consult one of them, the check concerned is MISSING with reason
UNSUPPORTED_V3_EXCEPTION, so the outcome can only be INCONCLUSIVE or REJECT. Where it is not consulted, v3 equals v2 exactly.
"""
import math
import os

from . import gojson
from . import metrics as metric_registry
from . import prom
from . import tolerances as T

PASS, FAIL, MISSING = 'PASS', 'FAIL', 'MISSING'
OUT_PASS, OUT_INCONCLUSIVE, OUT_REJECT = 'PASS', 'INCONCLUSIVE', 'REJECT'
UNSUPPORTED = 'UNSUPPORTED_V3_EXCEPTION'
EXPORT_METRICS = ('http_requests_total', 'http_request_duration_seconds_bucket', 'datastore_ops_total',
                  'datastore_duration_seconds_bucket', 'queue_depth', 'queue_depth_known', 'up')


def dur(w):
    return w[1] - w[0]


class Context(object):
    """What a criterion metric reads (metrics.py)."""

    def __init__(self, x, subject, telemetry, pre, read=None):
        self.x, self.telemetry, self.pre = x, telemetry, pre
        self.target_service = subject.get('target_service', '')
        self.target_slot = subject.get('target_slot', '')
        self.stage_dir = subject.get('stage_dir', '')
        self.episode_id = subject.get('episode_id', '')
        self.read = read or prom._read


def _glob_one(directory, prefix_wild, suffix):
    try:
        names = sorted(n for n in os.listdir(directory) if n.endswith(suffix))
    except OSError:
        names = []
    return [os.path.join(directory, n) for n in names]


class Evaluation(object):
    """subject: {stage_dir, episode_id, seed, actuator_id, target_service, target_slot, queues_declared, campaign_id, cluster_uid,
    gate_a_end (GoTime or None)}; tol: decoded record; tol_sha: its sha256; read(path) -> bytes (seal-verifying)."""

    def __init__(self, subject, tol, tol_sha, read=None, tol_problems=None):
        self.s, self.tol, self.tol_sha = subject, tol, tol_sha
        self.read = read or prom._read
        self.tol_problems = tol_problems if tol_problems is not None else T.validate(tol)
        self.checks = []
        self.pre = (0.0, 0.0)
        self.unsupported = []
        self.all_v4_criteria, self.v4_pending = [], []

    # ---------------------------------------------------------------- bookkeeping
    def add(self, cid, status, detail='', values=None):
        self.checks.append({'id': cid, 'status': status, 'detail': detail, 'values': dict(values) if values else {}})

    def verdict(self):
        try:
            self._run()
        except _Stop:
            pass
        if self.v4_pending:
            from . import q01_contract as v4
            v4.finish(self)
        # the pre-rule statuses (a measured guard departure as its raw FAIL): the input of iface contract.guard_precedence (1.9)
        self.pre_guard_statuses = [(c['id'], FAIL if c['id'].startswith('Q01-GUARD:') and c['status'] == MISSING and
                                    c['detail'].startswith('GUARD_DEPARTURE') else c['status']) for c in self.checks]
        if any(c['status'] == MISSING and c['detail'].startswith('GUARD_DEPARTURE') for c in self.checks):
            # D-STAT-5 / 5a (lead rulings; reverses L-1): a measured guard departure makes every FAIL of a SCIENTIFIC check
            # MISSING 'GUARD_DEPARTURE: <old detail>' (values unchanged); integrity / mechanism checks (and a guard's own INVALID
            # FAIL) are never downgraded; an unmeasured guard is no departure
            for c in self.checks:
                if c['status'] == FAIL and is_scientific(c['id']):
                    c['status'], c['detail'] = MISSING, 'GUARD_DEPARTURE: ' + c['detail']
        st = [c['status'] for c in self.checks]
        outcome = OUT_REJECT if FAIL in st else (OUT_INCONCLUSIVE if MISSING in st else OUT_PASS)
        contract = self.tol.get('contract') if T.known_contract(self.tol.get('contract')) else T.CONTRACT_V1
        return {'schema': T.verdict_schema(contract), 'contract': contract, 'outcome': outcome,
                'episode_id': self.s.get('episode_id', ''), 'actuator_id': self.s.get('actuator_id', ''),
                'tolerances_sha256': self.tol_sha, 'checks': self.checks,
                'reasons': ['%s %s: %s' % (c['id'], c['status'], c['detail']) for c in self.checks if c['status'] != PASS],
                'unsupported': sorted(set(self.unsupported))}

    def _json(self, path):
        return gojson.first_value(self.read(path))

    # ---------------------------------------------------------------- the checks
    def _run(self):
        s, tol = self.s, self.tol
        if self.tol_problems:
            self.add('Q01-TOL', MISSING, '; '.join(self.tol_problems))
            raise _Stop
        if tol['campaign_id'] != s.get('campaign_id') or tol['cluster_uid'] != s.get('cluster_uid'):
            self.add('Q01-TOL', FAIL, 'record bound to campaign %r / cluster %r, the subject is %r / %r' % (
                tol['campaign_id'], tol['cluster_uid'], s.get('campaign_id'), s.get('cluster_uid')))
            raise _Stop
        fam = tol['families'].get(s.get('actuator_id'))
        if fam is None:
            self.add('Q01-TOL', MISSING, 'no pre-registered effect threshold for %s' % s.get('actuator_id'))
            raise _Stop
        self.add('Q01-TOL', PASS)
        self.contract = tol['contract']
        is_v4 = self.contract == T.CONTRACT_V4
        if is_v4:
            self.all_v4_criteria = list(fam['effect']) + list(fam['recovery']) + list(tol.get('stationarity_checks') or []) + \
                list(tol.get('guard_checks') or [])
        shape = tol['shape']['scenario_shape'] if is_v4 else 'E2'
        nfaults = tol['shape']['fault_count'] if is_v4 else 1
        run = os.path.join(s['stage_dir'], 'run')
        eid, act = s.get('episode_id', ''), s.get('actuator_id', '')

        # Q01-ID
        try:
            m = self._manifest(os.path.join(run, 'dataset', eid + '.json'))
        except (OSError, gojson.DecodeError) as e:
            self.add('Q01-ID', MISSING, 'dataset manifest: %s' % e)
            raise _Stop
        ids = []
        if m['episode_id'] != eid or m['episode_seed'] != s.get('seed'):
            ids.append('manifest episode %s seed %s, subject %s seed %s' % (m['episode_id'], m['episode_seed'], eid, s.get('seed')))
        if m['scenario_shape'] != shape:
            ids.append('scenario shape %r is not %s' % (m['scenario_shape'], shape))
        if len(m['faults']) != nfaults or nfaults != 1 or m['faults'][0]['fault_id'] != act:
            ids.append('manifest faults %d, want exactly %s' % (len(m['faults']), act))
        if ids:
            self.add('Q01-ID', FAIL, '; '.join(ids))
            raise _Stop
        try:
            j = self._journal(os.path.join(run, 'journal', eid, act + '.json'))
        except (OSError, gojson.DecodeError) as e:
            self.add('Q01-ID', MISSING, 'fault journal record: %s' % e)
            raise _Stop
        if j['episode_id'] != eid or j['fault_id'] != act:
            self.add('Q01-ID', FAIL, 'journal %s/%s' % (j['episode_id'], j['fault_id']))
            raise _Stop
        self.add('Q01-ID', PASS)
        if is_v4:
            self._freeze(j, m)
        self._capture(run)
        f = m['faults'][0]
        skew = tol['timing']['max_clock_skew_seconds']

        # Q01-APPLY / Q01-REMOVE / Q01-RECOVERY / Q01-DISPOSITION
        ja, fa = j['applied_at'], f['applied_at']
        if j['actuation'] != 'APPLIED' or ja.is_zero() or fa.is_zero():
            self.add('Q01-APPLY', FAIL, 'journal actuation %r applied_at %r, manifest applied_at %r' % (j['actuation'], ja, fa))
        elif abs(ja.unix() - fa.unix()) > skew:
            self.add('Q01-APPLY', FAIL, 'journal and manifest disagree on applied_at by %.3f s' % abs(ja.unix() - fa.unix()))
        elif f['effect']['criterion'] != 'OBSERVED':
            self.add('Q01-APPLY', FAIL, 'harness effect criterion %r' % f['effect']['criterion'])
        else:
            self.add('Q01-APPLY', PASS)
        jr, fc = j['removed_at'], f['cleared_at']
        if jr.is_zero() or fc.is_zero() or not jr.after(ja):
            self.add('Q01-REMOVE', FAIL, 'journal removed_at %r, manifest cleared_at %r' % (jr, fc))
        elif abs(jr.unix() - fc.unix()) > skew:
            self.add('Q01-REMOVE', FAIL, 'journal and manifest disagree on removal by %.3f s' % abs(jr.unix() - fc.unix()))
        else:
            self.add('Q01-REMOVE', PASS)
        if (j['recovery'] != 'RECOVERED' or j['state'] != 'RECOVERY_VERIFIED' or f['recovery']['criterion'] != 'RECOVERED'
                or m['recovery_class'] != 'RECOVERED'):
            disagree = 'journal recovery %r state %r, harness recovery %r, recovery class %r' % (
                j['recovery'], j['state'], f['recovery']['criterion'], m['recovery_class'])
            if self._anchored_applies():
                self.unsupported.append('anchored_recovery')
                self.add('Q01-RECOVERY', MISSING, '%s: %s; the v3 anchored-recovery exception would be consulted' % (UNSUPPORTED, disagree))
            else:
                self.add('Q01-RECOVERY', FAIL, disagree)
        else:
            self.add('Q01-RECOVERY', PASS)
        if m['disposition'] != 'TRAINABLE' or m['episode_state'] != 'ARCHIVED' or m['cleanup_state'] != 'COMPLETE' or not m['archive_complete']:
            self.add('Q01-DISPOSITION', FAIL, 'manifest disposition %r state %r cleanup %r archive complete %r' % (
                m['disposition'], m['episode_state'], m['cleanup_state'], m['archive_complete']))
        else:
            self.add('Q01-DISPOSITION', PASS)

        # Q01-WINDOWS
        applied, cleared = fa.unix(), fc.unix()
        Bw = (m['baseline']['start'].unix(), m['baseline']['end'].unix())
        obs = (m['observation']['start'].unix(), m['observation']['end'].unix())
        P = (max(obs[0], applied - tol['timing']['pre_injection_seconds']), applied)
        ew = fam['effect_window']

        def anchor(a):
            return cleared if a == T.ANCHOR_CLEARED else applied
        X = (anchor(ew['from']) + ew['start_offset_seconds'], anchor(ew['to']) + ew['end_offset_seconds'])
        R = (f['recovery']['start'].unix(), f['recovery']['end'].unix())
        v2 = T.judges_recovery_observation(self.contract)
        RJ = (max(R[0], cleared + tol['recovery_observation']['start_offset_seconds']), R[1]) if v2 else R
        order = []
        if not (Bw[0] < Bw[1] and Bw[1] <= obs[0]):
            order.append('baseline must end before the observation')
        if not (obs[0] <= applied and applied < cleared):
            order.append('application / removal must lie in the observation')
        if not (R[0] >= cleared and R[1] > R[0] and R[1] <= obs[1]):
            order.append('recovery must follow the removal and end in the observation')
        if not (X[0] >= applied and X[0] < cleared and X[1] > X[0] and X[1] <= R[1]):
            order.append('effect window must start at/after the application, before the removal, and end by the recovery end')
        if not (not m['episode_end'].is_zero() and obs[1] <= m['episode_end'].unix()):
            order.append('the observation must end by the episode end')
        if order:
            self.add('Q01-WINDOWS', FAIL, '; '.join(order))
            raise _Stop
        tm = tol['timing']
        lengths = {'baseline_s': dur(Bw), 'pre_injection_s': dur(P), 'effect_s': dur(X), 'recovery_s': dur(R)}
        mins = [('baseline', dur(Bw), tm['min_baseline_seconds']), ('pre-injection', dur(P), tm['min_pre_injection_seconds']),
                ('effect', dur(X), tm['min_effect_seconds']), ('recovery', dur(R), tm['min_recovery_seconds'])]
        if v2:
            lengths['judged_recovery_s'] = dur(RJ)
            mins.append(('judged recovery', dur(RJ), tm['min_recovery_seconds']))
        short = ['%s %.1f s < %.1f s' % c for c in mins if c[1] < c[2]]
        if short:
            self.add('Q01-WINDOWS', MISSING, 'insufficient window: ' + '; '.join(short), lengths)
            raise _Stop
        self.add('Q01-WINDOWS', PASS, '', lengths)
        if is_v4:
            self._recovery_anchor(f, cleared, R)
        self.pre = P

        # Q01-GATE-A-GAP
        end, why = s.get('gate_a_end'), ''
        if end is None or end.is_zero():
            try:
                end = gojson.GoTime.parse(self.read(os.path.join(s['stage_dir'], 'gate-a', 'RUNNER-END-TIME')).decode().strip())
            except (OSError, gojson.DecodeError, UnicodeDecodeError) as e:
                end, why = None, str(e)
        if end is None or end.is_zero():
            self.add('Q01-GATE-A-GAP', MISSING, 'Gate-A end time: %s' % why)
        else:
            gap = Bw[0] - end.unix()
            if gap < tm['min_gate_a_gap_seconds']:
                self.add('Q01-GATE-A-GAP', FAIL, 'the baseline started %.1f s after the Gate-A stage ended' % gap, {'gap_s': gap})
            else:
                self.add('Q01-GATE-A-GAP', PASS, '', {'gap_s': gap})

        # Q01-TELEMETRY
        try:
            names = EXPORT_METRICS
            if is_v4:
                from . import q01_contract as v4
                names = EXPORT_METRICS + v4.EXPORT_METRICS
            x = prom.Export(os.path.join(s['stage_dir'], 'prometheus-export'), names, read=self.read)
        except prom.ExportError as e:
            self.add('Q01-TELEMETRY', MISSING, str(e))
            raise _Stop
        if x.namespace != 'arena-' + eid:
            self.add('Q01-TELEMETRY', FAIL, 'export namespace %s is not arena-%s' % (x.namespace, eid))
            raise _Stop
        tel = tol['telemetry']
        queues = bool(s.get('queues_declared'))
        gaps = []
        if Bw[0] < x.start or R[1] > x.end:
            gaps.append('the export [%.1f, %.1f] does not span the baseline to the recovery end' % (x.start, x.end))
        required = ['http_requests_total', 'http_request_duration_seconds_bucket', 'up'] + (['queue_depth', 'queue_depth_known'] if queues else [])
        for metric in required:
            ss = x.metrics.get(metric, [])
            if not ss:
                gaps.append(metric + ': no series')
                continue
            for name, win in (('baseline', Bw), ('pre-injection', P), ('effect', X), ('recovery', R), ('judged recovery', RJ)):
                if name == 'judged recovery' and not v2:
                    continue
                ok, w = prom.coverage(ss, win, tel['min_samples'], tel['max_gap_seconds'])
                if not ok:
                    gaps.append('%s %s: %s' % (metric, name, w))
        if queues:
            v, ok = x.gauge_min('queue_depth_known', None, (Bw[0], R[1]))
            if not ok or v < 1:
                gaps.append('queue depth unknown for part of the episode (queue_depth_known < 1)')
        _, ok, w = prom.sum_increase(x.sel('http_requests_total'), (Bw[0], R[1]))
        if not ok:
            gaps.append('http_requests_total: ' + w)
        if gaps:
            self.add('Q01-TELEMETRY', MISSING, '; '.join(sorted(gaps)))
            raise _Stop
        self.add('Q01-TELEMETRY', PASS)

        # Q01-BASELINE
        base = tol['baseline']
        bErr, w1 = x.non2xx_ratio({}, Bw)
        bRPS, w2 = x.rate('http_requests_total', {}, Bw)
        bQ = x.gauge_max('queue_depth', None, Bw)[0] if queues else 0.0
        upB = x.gauge_min('up', None, Bw)[0]
        bvals = {'non2xx_ratio': bErr, 'queue_depth_max': bQ, 'requests_per_s': bRPS, 'up_min': upB}
        if w1 or w2:
            self.add('Q01-BASELINE', MISSING, (w1 + ' ' + w2).strip())
        elif (bErr > base['max_non2xx_ratio'] or bQ > base['max_queue_depth'] or bRPS < base['min_requests_per_second']
              or (base['require_targets_up'] and upB < 1)):
            self.add('Q01-BASELINE', FAIL, 'the baseline is outside its tolerance', bvals)
        else:
            self.add('Q01-BASELINE', PASS, '', bvals)

        # Q01-PRE-INJECTION, [Q01-RECOVERY-WINDOW], Q01-POST-RECOVERY, Q01-EFFECT, Q01-FAMILY-RECOVERY
        self.x, self.B, self.R = x, Bw, R
        self._stationary('Q01-PRE-INJECTION', Bw, P, P, tol['pre_injection'])
        judged = True
        removal = max(cleared, jr.unix())
        if v2:
            judged = self._recovery_window(fam, applied, removal, RJ)
        if judged:
            self._stationary('Q01-POST-RECOVERY', Bw, RJ, R, tol['post_recovery'])
        else:
            self.add('Q01-POST-RECOVERY', MISSING, 'not judged: Q01-RECOVERY-WINDOW did not show a post-fault window')
        ctx = Context(x, s, tel, self.pre, read=self.read)
        self._criteria('Q01-EFFECT', ctx, Bw, X, R, X, fam['effect'])
        if fam['recovery']:
            if judged:
                self._criteria('Q01-FAMILY-RECOVERY', ctx, Bw, RJ, RJ, R, fam['recovery'])
            else:
                self.add('Q01-FAMILY-RECOVERY', MISSING, 'not judged: Q01-RECOVERY-WINDOW did not show a post-fault window')
        if self.contract == T.CONTRACT_V4 and tol.get('stationarity_checks'):
            # review delta-2: the contract's non-guard baseline / stationarity checks, after the family groups, in record order
            # (role baseline: a baseline level over B; role stationarity: P against B)
            from . import q01_contract as v4
            v4.judge(self, 'Q01-STATIONARITY', ctx, Bw, P, P, P, tol['stationarity_checks'])
        if self.contract == T.CONTRACT_V4 and tol.get('guard_checks'):
            # 1.7: the record's guard checks, after the family groups, in record order (judged over the pre-injection segment)
            from . import q01_contract as v4
            v4.judge(self, 'Q01-GUARD', ctx, Bw, P, P, P, tol['guard_checks'])

    # ---------------------------------------------------------------- evidence decoding
    def _manifest(self, path):
        doc = self._json(path)
        if not isinstance(doc, dict):
            raise gojson.DecodeError('the dataset manifest is not an object')
        fd = gojson.field
        ph = fd(doc, 'phases', 'obj')
        dec = fd(doc, 'decision', 'obj')

        def phase(o):
            return {'start': fd(o, 'start', 'time'), 'end': fd(o, 'end', 'time'), 'criterion': fd(o, 'criterion', 'str'),
                    'consecutive': fd(o, 'consecutive', 'int')}
        faults = []
        for fo in fd(ph, 'faults', 'list'):
            if fo is None:
                fo = {}
            if not isinstance(fo, dict):
                raise gojson.DecodeError('phases.faults entry is not an object')
            faults.append({'fault_id': fd(fo, 'fault_id', 'str'), 'applied_at': fd(fo, 'applied_at', 'time'),
                           'cleared_at': fd(fo, 'cleared_at', 'time'), 'effect': phase(fd(fo, 'effect', 'obj')),
                           'recovery': phase(fd(fo, 'recovery', 'obj')),
                           # V2 executor (v4 Q01-RECOVERY-ANCHOR); onset_shift_ns and other fields are tolerated and ignored
                           'recovery_anchor': fd(fo, 'recovery_anchor', 'str'), 'recovery_tail_ns': fd(fo, 'recovery_tail_ns', 'int'),
                           'recovery_confirmation': _confirmation(fo)})
        return {'episode_id': fd(doc, 'episode_id', 'str'), 'episode_seed': fd(doc, 'episode_seed', 'int'),
                'scenario_shape': fd(doc, 'scenario_shape', 'str'), 'episode_state': fd(doc, 'episode_state', 'str'),
                'cleanup_state': fd(doc, 'cleanup_state', 'str'), 'archive_complete': fd(doc, 'archive_complete', 'bool'),
                'episode_start': fd(ph, 'episode_start', 'time'), 'episode_end': fd(ph, 'episode_end', 'time'),
                'baseline': phase(fd(ph, 'baseline', 'obj')), 'observation': phase(fd(ph, 'observation', 'obj')), 'faults': faults,
                'disposition': fd(dec, 'disposition', 'str'), 'recovery_class': fd(dec, 'recovery_class', 'str')}

    def _journal(self, path):
        doc = self._json(path)
        if not isinstance(doc, dict):
            raise gojson.DecodeError('the journal record is not an object')
        fd = gojson.field
        return {k: fd(doc, k, kind) for k, kind in (('episode_id', 'str'), ('fault_id', 'str'), ('state', 'str'), ('actuation', 'str'),
                                                     ('recovery', 'str'), ('applied_at', 'time'), ('removed_at', 'time'))}

    def _capture(self, run):
        def one(directory, suffix):
            mm = _glob_one(directory, '*', suffix)
            if len(mm) != 1:
                return None, '%d files match *%s' % (len(mm), suffix)
            try:
                doc = self._json(mm[0])
            except (OSError, gojson.DecodeError) as e:
                return None, str(e)
            if not isinstance(doc, dict):
                return None, 'not an object'
            return doc, ''
        probs = []
        tel, why = one(os.path.join(run, 'telemetry', 'episodes'), '-phase-final-telemetry.json')
        if why:
            self.add('Q01-CAPTURE', MISSING, 'final telemetry capture: ' + why)
            return
        ident = tel.get('identity') if isinstance(tel.get('identity'), dict) else None
        if tel.get('capture_status') != 'telemetry_complete' or ident is None or ident.get('episode_id') != self.s.get('episode_id'):
            probs.append('final telemetry capture %r' % tel.get('capture_status'))
        logs_dir = os.path.join(run, 'logs', 'episodes')
        diag, why = one(logs_dir, '-phase-final-log-capture-diagnostics.json')
        if why:
            self.add('Q01-CAPTURE', MISSING, 'streaming log capture diagnostics: ' + why)
            return

        def num(o, k):
            v = o.get(k) if isinstance(o, dict) else None
            return float(v) if gojson.is_number(v) else 0.0
        totals = diag.get('totals') if isinstance(diag.get('totals'), dict) else None
        watch = diag.get('watch') if isinstance(diag.get('watch'), dict) else None
        if (diag.get('complete') is not True or totals is None or num(totals, 'containers_uncovered') != 0 or num(totals, 'containers_tainted') != 0
                or num(totals, 'read_errors') != 0 or num(watch, 'decode_errors') != 0):
            probs.append('streaming log capture incomplete')
        logs, why = one(logs_dir, '-phase-final-logs.json')
        if why:
            self.add('Q01-CAPTURE', MISSING, 'final log capture: ' + why)
            return
        churn = num(totals, 'pods_deleted') > 0
        if isinstance(diag.get('pods'), list):
            churn = churn or any(isinstance(p, dict) and num(p, 'restarts') > 0 for p in diag['pods'])
        st = logs.get('capture_status')
        if not (st == 'logs_complete' or (st == 'logs_incomplete' and logs.get('reason') == 'pod_identity_discontinuity' and churn)):
            probs.append('final log capture %r (%r) without the pod turnover that explains it' % (st, logs.get('reason')))
        if probs:
            self.add('Q01-CAPTURE', MISSING, 'incomplete capture: ' + '; '.join(probs))
        else:
            self.add('Q01-CAPTURE', PASS)

    def _freeze(self, j, m):
        """Q01-FREEZE (v4): the record was frozen strictly before the fault's journaled application."""
        applied = j['applied_at']
        try:
            frozen = gojson.GoTime.parse(self.tol['derivation']['frozen_at'])
        except gojson.DecodeError as e:
            self.add('Q01-FREEZE', FAIL, 'derivation.frozen_at: %s' % e)
            return
        if applied.is_zero():
            self.add('Q01-FREEZE', MISSING, 'the journal records no application instant')
            return
        vals = {'freeze_before_application_s': applied.unix() - frozen.unix()}
        if frozen.before(applied):
            self.add('Q01-FREEZE', PASS, '', vals)
        else:
            self.add('Q01-FREEZE', FAIL, 'the record was frozen at %r, not before the application %r (a threshold chosen after injection)' % (frozen, applied), vals)

    def _recovery_anchor(self, f, cleared, R):
        """Q01-RECOVERY-ANCHOR (v4): the episode's recovery anchor is the record's frozen one; an AFTER_RESTORE_TAIL recovery
        starts at the removal plus the frozen tail (within the clock skew). Without a frozen anchor only the v1-v3 anchors pass."""
        want = self.tol.get('recovery_anchor')
        anchor, tail_ns = f['recovery_anchor'], f['recovery_tail_ns']
        vals = {'recovery_start_after_removal_s': R[0] - cleared}
        if want is None and anchor == 'AFTER_RESTORE_TAIL':
            self.add('Q01-RECOVERY-ANCHOR', FAIL, 'the episode used AFTER_RESTORE_TAIL, which the record did not freeze', vals)
        elif want is None:
            self.add('Q01-RECOVERY-ANCHOR', PASS, '', vals)
        elif anchor != want['mode']:
            self.add('Q01-RECOVERY-ANCHOR', FAIL, 'the recovery anchor %r is not the frozen %s' % (anchor, want['mode']), vals)
        elif tail_ns != want['tail_s'] * 1000000000:
            self.add('Q01-RECOVERY-ANCHOR', FAIL, 'recovery_tail_ns %d is not the frozen tail_s %d' % (tail_ns, want['tail_s']), vals)
        elif abs(R[0] - (cleared + want['tail_s'])) > self.tol['timing']['max_clock_skew_seconds']:
            self.add('Q01-RECOVERY-ANCHOR', FAIL, 'RECOVERY starts %.3f s after the removal, not at the frozen tail %d s' % (R[0] - cleared, want['tail_s']), vals)
        elif f['recovery_confirmation'] is not None:
            self._tail_decision(f, want, vals)
        else:
            # fail-closed (review delta-4 MINOR-2): no recovery_confirmation means no tail decision for the excluded tail
            vals['tail_s'] = float(want['tail_s'])
            if want.get('max_inflight_s') is not None:
                vals['max_inflight_s'] = want['max_inflight_s']
            self.add('Q01-RECOVERY-ANCHOR', FAIL, 'an AFTER_RESTORE_TAIL episode without its recovery_confirmation (no tail decision): the '
                     'excluded tail is unjustified', vals)

    def _tail_decision(self, f, want, vals):
        """D-3 (gen-b delta-4 N5-a): the AFTER_RESTORE_TAIL recovery_confirmation's tail decision, recomputed from its two raw reads
        and bound (v4 docstring; the check order is Go's recoveryAnchorV4)."""
        from . import q01_contract as v4
        rc, cid = f['recovery_confirmation'], 'Q01-RECOVERY-ANCHOR'
        if rc['tail_affected'] is None or rc['inflight_bound'] is None or rc['pre_removal'] is None or rc['attribution'] is None or \
                rc['tail_decision'] is None:
            self.add(cid, FAIL, 'an AFTER_RESTORE_TAIL recovery_confirmation without tail_affected, inflight_bound, pre_removal, attribution '
                     'and tail_decision', vals)
            return
        pr, at, td = rc['pre_removal'], rc['attribution'], rc['tail_decision']
        applied, cleared, rstart = f['applied_at'].unix(), f['cleared_at'].unix(), f['recovery']['start'].unix()
        if pr['window_start'].unix() != applied or pr['window_end'].unix() != cleared:
            self.add(cid, FAIL, 'pre_removal is not the fault-active period [applied, clearance)', vals)
            return
        if at['window_start'].unix() != cleared or at['window_end'].unix() != rstart:
            self.add(cid, FAIL, 'the attribution read is not the tail [clearance, recovery start)', vals)
            return
        mi = want.get('max_inflight_s')
        if mi is None:
            self.add(cid, FAIL, 'max_inflight_s is not frozen: the in-flight bound cannot be recomputed', vals)
            return
        k = rc['tail_affected']
        n_pre, f_pre = v4.read_counts(pr['observations'])
        n_tail, k_attr = v4.read_counts(at['observations'])
        pre_ns = (pr['window_end'].sec - pr['window_start'].sec) * 1000000000 + (pr['window_end'].nsec - pr['window_start'].nsec)
        d = v4.tail_verdict(n_pre, f_pre, pre_ns, int((rstart - cleared) * 1e9), int(mi * 1e9), n_tail, k_attr)
        if pr['reason'] or at['reason']:
            d['verdict'] = v4.TAIL_READ_FAILED
        vals.update(max_inflight_s=mi, pre_count=float(d['pre_count']), pre_failures=float(d['pre_failures']),
                    tail_exercised=float(d['tail_exercised']), inflight_bound=float(d['inflight_bound']), tail_affected=float(k),
                    broken_cdf=d['broken_cdf'], failure_lower_p=d['failure_lower_p'], rate_lower_per_s=d['rate_lower_per_s'])
        eq = v4.tail_float_eq
        if td['alpha'] != v4.TAIL_ALPHA or td['min_pre_count'] != v4.TAIL_MIN_PRE_COUNT:
            self.add(cid, FAIL, 'the tail decision\'s alpha %g / min_pre_count %d are not the rule\'s %g / %d' % (
                td['alpha'], td['min_pre_count'], v4.TAIL_ALPHA, v4.TAIL_MIN_PRE_COUNT), vals)
        elif k != k_attr:
            self.add(cid, FAIL, 'tail_affected %d is not the attribution read\'s affected-call count %d' % (k, k_attr), vals)
        elif (td['pre_count'], td['pre_failures'], td['pre_window_ns'], td['tail_exercised']) != (n_pre, f_pre, pre_ns, n_tail):
            self.add(cid, FAIL, 'the tail decision\'s inputs (pre %d/%d over %d ns, tail %d) are not the reads\' (pre %d/%d over %d ns, tail %d)' % (
                td['pre_failures'], td['pre_count'], td['pre_window_ns'], td['tail_exercised'], f_pre, n_pre, pre_ns, n_tail), vals)
        elif rc['inflight_bound'] != d['inflight_bound'] or td['inflight_bound'] != d['inflight_bound'] or td['verdict'] != d['verdict'] or \
                not eq(td['rate_lower_per_s'], d['rate_lower_per_s']) or not eq(td['failure_lower_p'], d['failure_lower_p']) or \
                not eq(td['broken_cdf'], d['broken_cdf']):
            self.add(cid, FAIL, 'the recorded tail decision does not match its recomputation (bound %d / %d / %d, verdict %s / %s, rate_lo %r / %r, '
                     'p_lo %r / %r, broken_cdf %r / %r)' % (rc['inflight_bound'], td['inflight_bound'], d['inflight_bound'], td['verdict'], d['verdict'],
                                                           td['rate_lower_per_s'], d['rate_lower_per_s'], td['failure_lower_p'], d['failure_lower_p'],
                                                           td['broken_cdf'], d['broken_cdf']), vals)
        elif rc['confirmed'] and d['verdict'] != v4.IN_FLIGHT_ONLY:
            self.add(cid, FAIL, 'a confirmed recovery without an IN_FLIGHT_ONLY tail decision (%s): only IN_FLIGHT_ONLY may exclude the tail' % d['verdict'], vals)
        else:
            vals['tail_s'] = float(want['tail_s'])
            self.add(cid, PASS, '', vals)

    # ---------------------------------------------------------------- v3 exception gates (consulted only; not re-implemented)
    def _anchored_applies(self):
        ar = self.tol.get('anchored_recovery')
        return T.carries_v3_rules(self.contract) and ar is not None and self.s.get('actuator_id') in ar['actuators'] \
            and self.s.get('actuator_id') in T.ANCHORED_ACTUATORS

    def _queue_drain_would_apply(self):
        return T.carries_v3_rules(self.contract) and self.tol.get('queue_drain') is not None

    # ---------------------------------------------------------------- window statistics
    def _stationary(self, cid, Bw, w, gw, st):
        x = self.x
        bErr, w1 = x.non2xx_ratio({}, Bw)
        wErr, w2 = x.non2xx_ratio({}, w)
        bP, w3 = x.quantile(0.95, 'http_request_duration_seconds_bucket', {}, Bw)
        wP, w4 = x.quantile(0.95, 'http_request_duration_seconds_bucket', {}, w)
        why = ' '.join(r for r in (w1, w2, w3, w4)).strip()
        if why:
            self.add(cid, MISSING, why)
            return
        vals = {'non2xx_baseline': bErr, 'non2xx': wErr, 'p95_baseline_s': bP, 'p95_s': wP}
        out, unsupported = [], False
        if abs(wErr - bErr) > st['non2xx_abs_delta']:
            out.append('non-2xx %.4f vs baseline %.4f' % (wErr, bErr))
        if not (bP > 0) or abs(wP - bP) / bP > st['p95_rel_delta']:
            out.append('p95 %.4f s vs baseline %.4f s' % (wP, bP))
        if self.s.get('queues_declared'):
            bQ, ok1 = x.gauge_max('queue_depth', None, Bw)
            wQ, ok2 = x.gauge_max('queue_depth', None, gw)
            if not ok1 or not ok2:
                self.add(cid, MISSING, 'queue_depth: no sample', vals)
                return
            vals['queue_depth_max_baseline'], vals['queue_depth_max'] = bQ, wQ
            lim = max(st['queue_depth_factor'] * bQ, bQ + st['queue_depth_add'])
            if wQ > lim:
                if cid == 'Q01-POST-RECOVERY' and self._queue_drain_would_apply():
                    unsupported = True
                    self.unsupported.append('queue_drain')
                else:
                    out.append('queue depth max %.0f > %.1f' % (wQ, lim))
        if st['require_targets_up']:
            up, ok = x.gauge_min('up', None, gw)
            vals['up_min'] = up
            if not ok:
                self.add(cid, MISSING, 'up: no sample', vals)
                return
            if up < 1:
                out.append('a scrape target was down')
        if out:
            self.add(cid, FAIL, '; '.join(out), vals)
        elif unsupported:
            self.add(cid, MISSING, '%s: the queue clause fails over R; the v3 queue drain rule would be consulted' % UNSUPPORTED, vals)
        else:
            self.add(cid, PASS, '', vals)

    def _criteria(self, cid, ctx, Bw, w, after, gw, cs):
        if self.contract == T.CONTRACT_V4:
            from . import q01_contract as v4
            v4.judge(self, cid, ctx, Bw, w, after, gw, cs)
            return
        vals, fails, missing, unsupported = {}, [], [], []
        for c in cs:
            m = metric_registry.get(c['metric'], self.contract)
            if m is None:
                missing.append(c['metric'] + ': unknown metric')
                continue
            v, why = m.compute(ctx, Bw, w, after, gw)
            if why:
                missing.append(c['metric'] + ': ' + why)
                continue
            vals[c['metric']] = v
            ok = (c['op'] == T.OP_AT_LEAST and v >= c['value']) or (c['op'] == T.OP_AT_MOST and v <= c['value'])
            if (not ok and cid == 'Q01-FAMILY-RECOVERY' and c['metric'] == metric_registry.SLOT_QUEUE_DEPTH_GROWTH
                    and c['op'] == T.OP_AT_MOST and self._queue_drain_would_apply()):
                unsupported.append('%s = %.4f, criterion %s %g' % (c['metric'], v, c['op'], c['value']))
                self.unsupported.append('queue_drain')
                continue
            if not ok:
                fails.append('%s = %.4f, criterion %s %g' % (c['metric'], v, c['op'], c['value']))
        if fails:
            self.add(cid, FAIL, '; '.join(fails + missing + unsupported), vals)
        elif missing or unsupported:
            if unsupported:
                missing.append('%s: %s; the v3 queue drain rule would be consulted' % (UNSUPPORTED, '; '.join(unsupported)))
            self.add(cid, MISSING, '; '.join(missing), vals)
        else:
            self.add(cid, PASS, '', vals)

    def _recovery_window(self, fam, applied, removal, RJ):
        """Q01-RECOVERY-WINDOW: RJ counts no request that was in flight at the removal (counter edges from the real scrape instants,
        in-flight duration bounded by the highest finite histogram bucket observed from the application to the recovery end)."""
        x, s, tol = self.x, self.s, self.tol
        skew = tol['timing']['max_clock_skew_seconds']
        groups = [('http', 'http_request_duration_seconds_bucket', {}, ('http_requests_total', 'http_request_duration_seconds_bucket'))]
        for c in fam['recovery']:
            if c['metric'] in (metric_registry.SLOT_DATASTORE_P95_DELTA_S, metric_registry.SLOT_OP_RATE_RATIO) and s.get('target_slot'):
                groups.append(('datastore', 'datastore_duration_seconds_bucket',
                               {'service': s.get('target_service', ''), 'datastore_slot': s.get('target_slot')},
                               ('datastore_ops_total', 'datastore_duration_seconds_bucket')))
                break
        vals = {'offset_s': RJ[0] - removal, 'clock_skew_s': skew}
        try:
            scrapes = prom.load_scrapes(s['stage_dir'], read=self.read)
        except prom.ExportError as e:
            self.add('Q01-RECOVERY-WINDOW', MISSING, 'scrape timestamps: %s' % e, vals)
            return False
        why = []
        for name, hist, sel, counters in groups:
            d, reason = prom.drain_bound(x.sel(hist, sel), (applied, RJ[1]))
            if reason:
                why.append('%s: %s' % (name, reason))
                continue
            earliest, contributing, max_age, gaps = math.inf, 0, 0.0, []
            for metric in counters:
                for se in x.sel(metric, sel):
                    last, inside = -math.inf, False
                    for t in se.t:
                        if t <= RJ[0]:
                            last = t
                        elif t <= RJ[1]:
                            inside = True
                    if not inside:
                        continue
                    contributing += 1
                    sc = scrapes.get(prom.target_key(se.labels))
                    if sc is None:
                        gaps.append('no scrape timestamps for the target of %s' % metric)
                        continue
                    at = last
                    if math.isinf(last):
                        at = prom.last_step_at_or_before(sc, RJ[0])
                        if math.isinf(at):
                            gaps.append('the target of %s was first scraped inside the judged window' % metric)
                            continue
                    when = sc.get(at)
                    if when is None or when > at:
                        gaps.append('no valid scrape instant for %s at %.1f' % (metric, at))
                        continue
                    earliest, max_age = min(earliest, when), max(max_age, at - when)
            vals[name + '_drain_bound_s'] = d
            vals[name + '_max_edge_scrape_age_s'] = max_age
            if not math.isinf(earliest):
                vals[name + '_earliest_counted_after_removal_s'] = earliest - skew - removal
                vals[name + '_margin_s'] = earliest - skew - (removal + d)
            if gaps:
                why.append('%s: %s' % (name, '; '.join(sorted(gaps)[:3])))
            elif contributing == 0:
                why.append('%s: no series contributes to the judged recovery window' % name)
            elif earliest - skew < removal + d:
                why.append('%s: the window counts completions from %.1f s after the removal, but a request in flight may take up to %.1f s'
                           % (name, earliest - skew - removal, d))
        if why:
            self.add('Q01-RECOVERY-WINDOW', MISSING, '; '.join(why), vals)
            return False
        self.add('Q01-RECOVERY-WINDOW', PASS, '', vals)
        return True


def _read(rc, key):
    """One confirmation read {window_start, window_end, observations {str: int}, reason} or None (absent / null)."""
    fd = gojson.field
    r = gojson.lookup(rc, key)
    if r is None:
        return None
    if not isinstance(r, dict):
        raise gojson.DecodeError('recovery_confirmation.%s is not an object' % key)
    obs = fd(r, 'observations', 'obj')
    return {'window_start': fd(r, 'window_start', 'time'), 'window_end': fd(r, 'window_end', 'time'),
            'observations': {k: fd(obs, k, 'int') for k in obs}, 'reason': fd(r, 'reason', 'str')}


TAIL_DECISION_FIELDS = (('pre_count', 'int'), ('pre_failures', 'int'), ('pre_window_ns', 'int'), ('failure_lower_p', 'float'),
                        ('tail_exercised', 'int'), ('broken_cdf', 'float'), ('rate_lower_per_s', 'float'), ('inflight_bound', 'int'),
                        ('alpha', 'float'), ('min_pre_count', 'int'), ('verdict', 'str'))


def _confirmation(fo):
    """phases.faults[].recovery_confirmation as the AFTER_RESTORE_TAIL rule reads it: None when absent / null, else
    {confirmed, tail_affected (int | None), inflight_bound (int | None), pre_removal / attribution (reads | None), tail_decision
    (the 11 TailDecision fields | None)}."""
    fd = gojson.field
    rc = gojson.lookup(fo, 'recovery_confirmation')
    if rc is None:
        return None
    if not isinstance(rc, dict):
        raise gojson.DecodeError('recovery_confirmation is not an object')
    out = {'confirmed': fd(rc, 'confirmed', 'bool')}
    for k in ('tail_affected', 'inflight_bound'):
        v = gojson.lookup(rc, k)
        out[k] = None if v is None else fd(rc, k, 'int')
    out['pre_removal'], out['attribution'] = _read(rc, 'pre_removal'), _read(rc, 'attribution')
    td = gojson.lookup(rc, 'tail_decision')
    if td is not None:
        if not isinstance(td, dict):
            raise gojson.DecodeError('recovery_confirmation.tail_decision is not an object')
        td = {k: fd(td, k, kind) for k, kind in TAIL_DECISION_FIELDS}
    out['tail_decision'] = td
    return out


SCIENTIFIC_PREFIXES = ('Q01-EFFECT:', 'Q01-FAMILY-RECOVERY:', 'Q01-STATIONARITY:')
SCIENTIFIC_IDS = ('Q01-RECOVERY', 'Q01-POST-RECOVERY', 'Q01-BASELINE', 'Q01-PRE-INJECTION')


def is_scientific(cid):
    """D-STAT-5a: the checks a measured guard departure downgrades (the id set Go uses); every other check never is."""
    return cid.startswith(SCIENTIFIC_PREFIXES) or cid in SCIENTIFIC_IDS


class _Stop(Exception):
    """The remaining checks are not reached (the Q01 contract returns early)."""
