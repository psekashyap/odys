"""ODYS self-observability metrics: the registry of ODYS's own metric families and their Prometheus text exposition (stdlib).

These are metrics ABOUT ODYS (its pipeline stages, the Brain, governance, the models, the incident reports and the safety
guards), never metrics of the world ODYS watches. They are exposed by ODYS's own scrape job `odys-self`
(infra/odys-observability/), never by the world's `arena-node` job, and no odys_* series is ever an input of the Brain
(docs/OBSERVABILITY.md).

Labels are low-cardinality by construction: every label of every family takes its values from a fixed enumeration
(LABEL_VALUES). A value outside it (an id, free text, an unknown code) is folded to `other`; ids belong in the ODYS traces
and logs, never in a label. The exposition is built by hand in text format 0.0.4, like the model metrics of
apps/odys-models/odys_models/windows.py (no prometheus_client).
"""
import math

OTHER = 'other'

STAGES = ('ingest', 'features', 'scoring', 'detection', 'investigation', 'decision', 'governance', 'execution', 'verification',
          'evaluation', 'report')
STREAMS = ('M1', 'M2', 'M3', 'M4', 'M5-D01', 'M5-D02')       # contracts/odys_contracts.py STREAM_IDS (pinned by a test)
ACTIONS = ('restart', 'scale', 'rollback', 'terminate_db_connections', 'load_shed', 'escalate')   # the remediation policy
GOVERNANCE_RULES = ('CONTRACT_VALID', 'POLICY_VALID', 'MODE_ALLOWED', 'DECISION_TTL', 'DECISION_EXPIRES_AT', 'SEQUENCE_VALID',
                    'ACTION_ALLOWED', 'TARGET_RESOLVABLE', 'ROLLOUT_EVIDENCE', 'ACTION_BASIS', 'ACTION_DEDUP',
                    'TOKEN_BUCKET_ACTION', 'TOKEN_BUCKET_GLOBAL', 'BLAST_RADIUS', 'COOLDOWN', 'COOLDOWN_GLOBAL', 'SERVICE_BUDGET',
                    'APPROVAL_REQUIRED', 'LIVE_AUTHORITY')
ABSTAIN_REASONS = ('ARTIFACT_HASH_MISMATCH', 'BUNDLE_TRUST_FAILED', 'RUNTIME_PIN_MISMATCH', 'GOLDEN_VECTOR_PARITY_UNVERIFIED',
                   'GOLDEN_VECTOR_PARITY_FAILED', 'FEATURE_CONTRACT_MISMATCH', 'FEATURE_CADENCE_MISMATCH', 'MISSING_FEATURES',
                   'INSUFFICIENT_HISTORY', 'LEAKAGE_CHECK_FAILED', 'INFERENCE_ERROR', 'TIMEOUT', 'STALE_SOURCE',
                   'NOT_SCOREABLE', 'MODELS_UNAVAILABLE', 'MODELS_FAILED', 'MODELS_OFF')
REPORT_RESULTS = ('ACCEPTED', 'REJECTED', 'DEADLINE', 'FAILED', 'PROMPT_REFUSED', 'TEMPLATE_REQUESTED', 'CONFIG_INVALID',
                  'KEY_REFUSED', 'NO_KEY', 'NOT_CONFIGURED', 'PENDING')
GUARD_KINDS = ('stop', 'writer_lock', 'resource_guard', 'owned_cluster', 'blast_radius', 'live_authority', 'service_budget',
               'unauthorized', 'forbidden', 'forbidden_origin', 'rate_limited')
CONFORMANCE_STATUSES = ('PASS', 'VIOLATION', 'UNAVAILABLE', 'NONE')

LABEL_VALUES = {
    'stage': STAGES,
    'severity': ('high', 'low', 'none'),
    'mode': ('OBSERVE', 'SHADOW'),
    'tier': ('HIGH', 'LOW', 'NONE'),
    'reason': GOVERNANCE_RULES + ('NONE', 'CONFIDENT', 'BUDGET_EXHAUSTED', 'NO_FURTHER_QUERIES', 'INSUFFICIENT_EVIDENCE')
    + ABSTAIN_REASONS,
    'verdict': ('ALLOWED', 'REFUSED'),
    'outcome': ('APPROVED', 'DENIED', 'EXPIRED', 'ACCEPTED', 'REJECTED', 'BLOCKED', 'COMPLETED', 'FAILED', 'EXECUTED',
                'RECORDED_OBSERVE_ONLY'),
    'action': ACTIONS + ('global',),
    'stream': STREAMS,
    'result': REPORT_RESULTS,
    'direction': ('input', 'output'),
    'kind': GUARD_KINDS,
    'status': CONFORMANCE_STATUSES,
    'quantile': ('0.5', '0.9', '0.99'),
}

SECONDS_BUCKETS = (0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600)
COUNT_BUCKETS = (0, 1, 2, 3, 4, 5, 10, 15, 20)
QUANTILES = (0.5, 0.9, 0.99)

# name: (type, help, labels, buckets)
FAMILIES = {
    # pipeline
    'odys_stage_duration_seconds': ('histogram', 'Wall time of one ODYS pipeline stage (see docs/OBSERVABILITY.md for how each '
                                                 'stage is measured).', ('stage',), SECONDS_BUCKETS),
    # brain
    'odys_incidents_total': ('counter', 'Incidents the Brain opened, by the policy tier of the strongest action it selected '
                                        '(high, low, none).', ('severity',), None),
    'odys_decisions_total': ('counter', 'Sealed Brain decisions, by decision mode and the policy tier of the selected action.',
                             ('mode', 'tier'), None),
    'odys_investigation_rounds': ('histogram', 'Investigation rounds per decision.', (), COUNT_BUCKETS),
    'odys_investigation_queries': ('histogram', 'Investigation queries per decision.', (), COUNT_BUCKETS),
    'odys_investigation_end_total': ('counter', 'How investigations ended (the decision trace termination).', ('reason',), None),
    # governance
    'odys_governance_verdicts_total': ('counter', 'Governance verdicts, by result and refusal rule (NONE when allowed; a refused '
                                                  'verdict counts once per failed rule).', ('verdict', 'reason'), None),
    'odys_approvals_pending': ('gauge', 'Approval requests open (undecided, unexpired) when the records were read.', (), None),
    'odys_approval_wait_seconds': ('histogram', 'Time from an approval request to its decision.', (), SECONDS_BUCKETS + (1800, 3600)),
    'odys_approval_expires_in_seconds': ('gauge', 'LIVE records only: seconds from the wall clock until the open approval request '
                                                  'closest to expiry expires (no sample when none is open, or for REPLAY and '
                                                  'SYNTHETIC records).', (), None),
    'odys_approvals_total': ('counter', 'Approval rounds, by outcome.', ('outcome',), None),
    'odys_token_bucket_tokens': ('gauge', 'Tokens left in a governance token bucket after the last verdict that read it.',
                                 ('action',), None),
    'odys_cooldown_active': ('gauge', '1 when the last verdict on an action found it cooling down, else 0.', ('action',), None),
    'odys_actions_total': ('counter', 'Connector answers to governed actions, by action and outcome.', ('action', 'outcome'), None),
    'odys_recovery_seconds': ('histogram', 'Measured time to recovery after an executed action.', (), SECONDS_BUCKETS + (1800,)),
    # models
    'odys_model_inference_seconds': ('histogram', 'Inference time of one model window (score record runtime).', ('stream',),
                                     (0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5)),
    'odys_model_input_completeness_ratio': ('gauge', 'Mean share of the features present in the windows a stream scored or '
                                                     'refused (1 - missing_fraction).', ('stream',), None),
    'odys_model_scored_total': ('counter', 'Windows a model stream scored.', ('stream',), None),
    'odys_model_abstained_total': ('counter', 'Windows a model stream abstained on, by reason.', ('stream', 'reason'), None),
    'odys_model_authority_level': ('gauge', 'Earned authority of a stream: 0 SHADOW, 1 ADVISE, 2 ACT_LOW (v1 caps at ADVISE).',
                                   ('stream',), None),
    'odys_model_score': ('summary', 'Distribution of the SHADOW scores of a stream.', ('stream',), None),
    'odys_model_score_drift': ('gauge', 'Report-only drift of a stream: |mean(later windows) - mean(early-episode baseline: the '
                                        'first 8 distinct windows of each episode)| / sd(baseline). Never an input of a '
                                        'decision.', ('stream',), None),
    # reports
    'odys_reports_total': ('counter', 'Incident reports, by the outcome of their LLM pass (llm.status).', ('result',), None),
    'odys_llm_request_seconds': ('histogram', 'Latency of one LLM request of the incident-report narrator.', (), SECONDS_BUCKETS),
    'odys_llm_tokens_total': ('counter', 'LLM tokens recorded by the incident-report narrator.', ('direction',), None),
    'odys_llm_cost_estimate': ('gauge', 'ESTIMATED LLM cost in USD from the recorded token counts and the price table of '
                                        'apps/odys-reports/reports-config.json (not a bill).', (), None),
    # safety
    'odys_guard_events_total': ('counter', 'Safety guard refusals recorded by governance, the connector and the servers.', ('kind',), None),
    'odys_conformance_violations_total': ('counter', 'Safety-specification violations found by the conformance checker '
                                                     '(sum over CONFORMANCE.json files).', (), None),
    'odys_conformance_status': ('gauge', '1 for the current conformance status (NONE: no CONFORMANCE.json yet).', ('status',), None),
    # the instrumentation itself
    'odys_self_telemetry_errors_total': ('counter', 'Instrumentation calls that failed and were swallowed (they never reach a '
                                                    'decision).', (), None),
}


def fold(label, value):
    """The exposed value of a label: the value itself when it is in the label's enumeration, else `other`."""
    allowed = LABEL_VALUES.get(label, ())
    v = '' if value is None else str(value)
    return v if v in allowed else OTHER


def _finite(v):
    return isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(v)


class Registry:
    """In-memory samples of FAMILIES; text() is the exposition. Unknown families raise (a programming error, caught by the
    caller's passive wrapper); unknown label values are folded."""

    def __init__(self):
        self.values = {}       # (name, labels tuple) -> float (counter, gauge)
        self.hist = {}         # (name, labels) -> [counts per bucket..., +Inf count, sum]
        self.summ = {}         # (name, labels) -> [values]

    def _key(self, name, labels):
        kind, _, names, _ = FAMILIES[name]
        labels = labels or {}
        return name, tuple((n, fold(n, labels.get(n))) for n in names)

    def inc(self, name, labels=None, v=1.0):
        if _finite(v):
            k = self._key(name, labels)
            self.values[k] = self.values.get(k, 0.0) + float(v)

    def set(self, name, labels=None, v=0.0):
        if _finite(v):
            self.values[self._key(name, labels)] = float(v)

    def observe(self, name, v, labels=None):
        if not _finite(v):
            return
        k = self._key(name, labels)
        bounds = FAMILIES[name][3]
        h = self.hist.setdefault(k, [0] * (len(bounds) + 1) + [0.0])
        for i, b in enumerate(bounds):
            if v <= b:
                h[i] += 1
        h[len(bounds)] += 1
        h[-1] += float(v)

    def add_summary(self, name, values, labels=None):
        vals = [float(v) for v in values if _finite(v)]
        if vals:
            self.summ.setdefault(self._key(name, labels), []).extend(vals)

    def text(self):
        lines = []
        for name, (kind, help_, _, bounds) in FAMILIES.items():
            lines += ['# HELP %s %s' % (name, help_), '# TYPE %s %s' % (name, kind)]
            if kind in ('counter', 'gauge'):
                for (n, lab), v in sorted(self.values.items()):
                    if n == name:
                        lines.append('%s%s %s' % (name, _labels(lab), _num(v)))
            elif kind == 'histogram':
                for (n, lab), h in sorted(self.hist.items()):
                    if n != name:
                        continue
                    for i, b in enumerate(bounds):
                        lines.append('%s_bucket%s %d' % (name, _labels(lab + (('le', _num(b)),)), h[i]))
                    lines.append('%s_bucket%s %d' % (name, _labels(lab + (('le', '+Inf'),)), h[len(bounds)]))
                    lines.append('%s_sum%s %s' % (name, _labels(lab), _num(h[-1])))
                    lines.append('%s_count%s %d' % (name, _labels(lab), h[len(bounds)]))
            else:
                for (n, lab), vals in sorted(self.summ.items()):
                    if n != name:
                        continue
                    for q in QUANTILES:
                        lines.append('%s%s %s' % (name, _labels(lab + (('quantile', _num(q)),)), _num(quantile(vals, q))))
                    lines.append('%s_sum%s %s' % (name, _labels(lab), _num(sum(vals))))
                    lines.append('%s_count%s %d' % (name, _labels(lab), len(vals)))
        return '\n'.join(lines) + '\n'


def quantile(values, q):
    """Nearest-rank quantile of a non-empty list (deterministic, no interpolation)."""
    xs = sorted(values)
    return xs[max(0, min(len(xs) - 1, int(math.ceil(q * len(xs))) - 1))]


def _num(v):
    if isinstance(v, float) and v.is_integer() and abs(v) < 1e15:
        return str(int(v))
    return repr(float(v)) if isinstance(v, float) else str(v)


def _escape(v):
    return str(v).replace('\\', '\\\\').replace('\n', '\\n').replace('"', '\\"')


def _labels(pairs):
    return '{%s}' % ','.join('%s="%s"' % (k, _escape(v)) for k, v in pairs) if pairs else ''


def parse_exposition(text):
    """[(name, {label: value}, value)] of a text exposition (for tests and the Mission Control fixture generator)."""
    out = []
    for line in text.splitlines():
        if not line or line.startswith('#'):
            continue
        head, _, val = line.rpartition(' ')
        name, labels = head, {}
        if '{' in head:
            name, rest = head.split('{', 1)
            for part in _split_labels(rest.rstrip('}')):
                k, _, v = part.partition('=')
                labels[k] = v[1:-1].replace('\\"', '"').replace('\\n', '\n').replace('\\\\', '\\')
        out.append((name, labels, float(val)))
    return out


def _split_labels(s):
    parts, cur, quoted, esc = [], '', False, False
    for ch in s:
        if esc:
            cur, esc = cur + ch, False
        elif ch == '\\':
            cur, esc = cur + ch, True
        elif ch == '"':
            cur, quoted = cur + ch, not quoted
        elif ch == ',' and not quoted:
            parts.append(cur)
            cur = ''
        else:
            cur += ch
    if cur:
        parts.append(cur)
    return parts
