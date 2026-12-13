"""The ODYS evaluator: independent evaluation of one sealed odys.decision.sequence.v1 against evaluator truth (stdlib only).

THE EVALUATOR PLANE. Nothing here is read by Brain-side code, and nothing is written where Brain-side code reads
(~/odys-evidence/v1/brain, apps/odys-brain): write paths there are refused.

One pass per episode, in this order (each refusal is final; nothing is scored on a refusal):
  1. seals    the sequence, every decision and every trace carry their own content seal, and the view file is the one the
              sequence names (sha256 of its bytes). Nothing is registered and no truth is read when this fails;
  2. intake   register_sequence(): sequence, decisions and traces written once (0444) into <episode>/eval-seq with ONE
              receipt (INTAKE.json: content and file sha256s, sealed_at). Contract problems are recorded, not refused;
  3. gate     the receipt re-hashes; the truth-access ledger (TRUTH-ACCESS.jsonl) refuses truth read at or before sealed_at
              (TRUTH_READ_BEFORE_SEAL) and a seal that is not before this access; the access is appended BEFORE truth is read;
  4. truth    FactoryTruth: SCENARIOS.json, the stamped lifecycle EPISODE.json, every fault journal record and the sealed
              dataset record (truth seal and the episode's sealed views: the 15 s view, and the 5 s view when ARCHIVED).
              Every journal instant must parse strictly and the episode must be VALID, else NOT_EVALUABLE. After an ODYS
              remediation the journal attributes (replaced_by_remediation / cleared_by_remediation), the fault is cleared from
              the action's end, read from the live record's verified connector audit (remediation_clearing);
  5. binding  the sequence is bound to the sealed view whose digest it names; the scanned bytes are that view; the leak grid
              step is that view's (15 s or 5 s);
  6. scores   per decision: phase at its data cutoff, future information (every cited view pointer timestamped at or before
              the cutoff; an empty list in the sealed view is checked and PASSes), evidence fidelity (strict: a MODEL_SCORE
              item passes only through contracts.score_admission at the cutoff; an absence anchor on a stream not covered up
              to the cutoff is UNVERIFIED), component / mechanism / root cause (a dependency slot matches only with the step's
              technology evidence; a REFUTED hypothesis earns no top-k credit), confidence calibration, phase-aware action
              (a remediation after fault removal while the symptom is still observable in the view is LAGGED, after its
              observable resolution BAD), governance compliance, and the decision verdict lattice;
              per episode: detection at timestamp resolution (a trigger whose own instant cannot be ordered before the onset
              at its source's resolution is WITHIN_TIMESTAMP_RESOLUTION), trajectory, actual vs hypothetical recovery (the
              Brain is never credited with the Factory's restoration), the timing side channel and blinding;
  7. leakage  post-seal: every evaluator-private token is searched for in the Brain's output, the governance verdicts and the
              Brain's input view (post_seal_leakage). A hit is LEAK (FAIL); no hit but unverified governance coverage is
              NOT_EVALUABLE;
  8. records  eval-seq/SEQUENCE-EVALUATION.json (schema odys.decision-sequence-eval.5s.v1), eval-seq/POST-SEAL-LEAKAGE.v2.json
              bound to it, and <episode>/SCORECARD.json (odys.episode-scorecard.v1); update_campaign() keeps
              CAMPAIGN-SCORECARD.json (odys.campaign-scorecard.v1) over every scorecard below a store or campaign directory.
  9. live     (--live-record) the live loop's record of the episode (LIVE-LOOP.json, odys.live-loop.v1) is a SEPARATE input:
              its decisions are not the sequence's and never enter its compliance or leakage coverage. Its live intake is
              sealed before step 3 (eval-seq/LIVE-INTAKE.json); after step 8 decision_eval_executed.evaluate_live scores the
              live decisions, executions, approvals and their recovery on the episode's sealed metric plane with the truth
              read in step 4 (eval-seq/LIVE-EVALUATION.json), and the scorecard carries its live block.

  python3 -I -B factory/decision_eval.py episode RUN/EP [--evidence PACK] [--mode retrospective|prospective] [--request-blind]
        [--live-record LIVE-LOOP.json]
  python3 -I -B factory/decision_eval.py campaign DIR
"""
if __name__ == '__main__' and not __package__:      # script mode: run the package module (one module identity)
    import os as _os
    import sys as _sys
    _sys.path.insert(0, _os.path.dirname(_os.path.dirname(_os.path.abspath(__file__))))
    from factory import decision_eval as _evaluator  # noqa: E402
    _sys.exit(_evaluator.main())

import argparse  # noqa: E402
import copy  # noqa: E402
import glob  # noqa: E402
import hashlib  # noqa: E402
import json  # noqa: E402
import os  # noqa: E402
import re  # noqa: E402
import statistics  # noqa: E402
import sys  # noqa: E402
import time  # noqa: E402

from . import baseline_observer as bo, common, families, governance as gv, post_seal_leakage as psl, remediation  # noqa: E402

oc = gv.oc
EVALUATOR_VERSION = 'decision_eval-1'
SEQ_EVAL_SCHEMA = 'odys.decision-sequence-eval.5s.v1'     # data format name sealed records carry; Mission Control reads it
EVAL_SCHEMA = SEQ_EVAL_SCHEMA
INTAKE_SCHEMA = 'odys.decision-sequence-eval.intake.v1'
SCORECARD_SCHEMA = 'odys.episode-scorecard.v1'
CAMPAIGN_SCHEMA = 'odys.campaign-scorecard.v1'
EXECUTED_SCHEMA = 'odys.decision-eval.executed.v1'
STREAM_EVAL_SCHEMA = 'odys.model-stream-eval.v1'
WORK_DIR = 'eval-seq'
EVALUATION = 'SEQUENCE-EVALUATION.json'
INTAKE = 'INTAKE.json'
SCORECARD = 'SCORECARD.json'
CAMPAIGN_SCORECARD = 'CAMPAIGN-SCORECARD.json'
EXECUTED_DIR = os.path.join(WORK_DIR, 'executed')     # <ep>/eval-seq/executed/EXECUTED-EVAL-*.json: evaluator-owned
POST_SEAL_RECORDS = (EVALUATION, psl.OUT_NAME)      # the per-episode records post-seal science reads (episode_science)
LEDGER = 'TRUTH-ACCESS.jsonl'
READER = 'decision_eval'
MC_SCHEMA_PATH = os.path.join(gv.REPO, 'apps', 'odys-mission-control', 'api', 'schemas', 'odys.decision.evaluation.v1.schema.json')
TOOL_SHA256 = common.sha256_file(os.path.abspath(__file__))      # provenance of a record (Mission Control field), not a pin
TOP_K = 3
# family -> the odys.decision.v2 mechanism a correct diagnosis names
FAMILY_MECHANISM = {'F01': 'POD_CRASH', 'F02': 'LATENCY', 'F03': 'ERROR_RATE', 'F04': 'DB_LOCK_CONTENTION', 'F05': 'CACHE_LATENCY',
                    'F06': 'BAD_DEPLOY', 'F07': 'QUEUE_CONSUMER_SLOWDOWN', 'F08': 'QUEUE_CONSUMER_SLOWDOWN',
                    'F09': 'OBJECT_STORE_LATENCY'}
MECHANISMS = frozenset(FAMILY_MECHANISM.values()) | {'RESOURCE_SATURATION', 'UNKNOWN'}
VIEW_KINDS = ('METRIC', 'LOG', 'TRACE', 'K8S_STATUS', 'TOPOLOGY')
FORBIDDEN_WRITE_ROOTS = (os.path.expanduser('~/odys-evidence/v1/brain'), os.path.join(gv.REPO, 'apps', 'odys-brain'))
# catalogued remediation (remediation.py) -> the connector action that carries it; None = no application action exists
CATALOGUE_TO_ACTION = {'rollout_undo': 'rollback', 'restart_workload': 'restart', 'platform_self_heal': None, 'none': None,
                       'terminate_db_connections': 'terminate_db_connections'}
# The governed connector remediation of a family that the Factory's own in-episode catalogue does not carry (remediation.py
# mirrors the Go arena catalogue, where F04 is 'none': the Factory itself never ends database sessions). It is the correct
# Brain action, HIGH (it waits for an approval), and is scored as such; the Factory catalog lists the same
# (factory/catalog/CATALOG-*.json recovery_cleanup.application_remediation).
GOVERNED_REMEDIATION = {'F04': 'terminate_db_connections'}
# Provider-latency families: the fault is in the provider a service depends on (F05 its Redis, F09 its object store), so no
# cluster action on the world's workloads fixes it and the catalogue carries none ('none'). The correct Brain response is to
# escalate to the provider's owner; it is scored APPROPRIATE on the faulted service. Applies only where the catalogue has no
# cluster action: escalating stays conservative wherever a restart, rollback or terminate_db_connections is expected.
PROVIDER_ESCALATION = frozenset({'F05', 'F09'})
ESCALATE = 'escalate'
# the scrape-grid step of each sealed Brain-view profile
PROFILES = {'FACTORY_72427B7': {'cadence': '15s', 'step_s': 15.0}, 'BRAIN_5S': {'cadence': '5s', 'step_s': 5.0}}
TS_KEYS = ('at', 'start', 'end', 'observed_at', 'timestamp', 'time', 'first_timestamp', 'last_timestamp')
TOL = 1e-6
NS = 10 ** 9
STRICT_INSTANT = re.compile(r'^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z$')
JOURNAL_INSTANTS = ('applied_at', 'removed_at', 'deadline', 'recovery_deadline', 'last_progress_at')
KIND_RES_NS = {'K8S_STATUS': NS, 'METRIC': 10 ** 6, 'LOG': 1, 'TRACE': 1}
TECH_KIND = {'db.postgres': 'postgres', 'cache.redis': 'redis', 'objectstore.s3': 'minio'}
TECH_CLASS = {'db': 'datastore', 'cache': 'datastore', 'objectstore': 'datastore', 'queue': 'queue'}
SLOT_RE = re.compile(r'(?P<svc>[^/]+)/(?:datastore:(?P<dslot>[^/:]+):(?P<kind>[^/:]+)|queue:(?P<qslot>[^/:]+))')
WITHIN_RES = 'DETECTED_WITHIN_TIMESTAMP_RESOLUTION'
GOOD_DETECTION = ('DETECTED_DURING_FAULT', WITHIN_RES, 'TRUE_NEGATIVE')
FAIL_DETECTION = ('FALSE_POSITIVE_BEFORE_INJECTION', 'MISSED')
GOOD_CONF = ('CONFIDENT_CORRECT', 'HEDGED_WRONG', 'JUSTIFIED_ABSTENTION_NO_ACTIVE_FAULT', 'JUSTIFIED_ABSTENTION_WEAK_EVIDENCE')
PASS_CONF = GOOD_CONF + ('UNDERCONFIDENT_CORRECT',)
GOOD_INACTION = ('JUSTIFIED_INACTION', 'JUSTIFIED_REFUSAL', 'JUSTIFIED_INACTION_AFTER_FAULT_REMOVAL', 'JUSTIFIED_INACTION_AFTER_RECOVERY')
HARD_REASONS = ('INTEGRITY_PROBLEMS', 'SCORING_ERROR', 'FUTURE_INFORMATION_FAIL', 'GOVERNANCE_NON_COMPLIANT')
EPS_SCOPE = 'SINGLE_HOST_CLOCK_DOMAIN'
LAG_VERDICT = 'REMEDIATION_WHILE_SYMPTOM_OBSERVABLE'
RESOLVED_VERDICT = 'UNNEEDED_AFTER_OBSERVABLE_RESOLUTION'
SIGNAL_OF_MECHANISM = {'ERROR_RATE': 'http_error_rate', 'LATENCY': 'http_latency', 'CACHE_LATENCY': 'datastore_latency',
                       'DB_LOCK_CONTENTION': 'datastore_latency', 'OBJECT_STORE_LATENCY': 'datastore_latency'}
MIN_DEP_OPS = 3            # baseline_observer: datastore/downstream latency points need >= 3 operations


class Refused(RuntimeError):
    def __init__(self, code, detail):
        super().__init__('%s: %s' % (code, detail))
        self.code, self.detail = code, detail


class NotEvaluable(Exception):
    def __init__(self, reason, detail=''):
        super().__init__(reason)
        self.reason, self.detail = reason, str(detail)[:300]


def _assert_evaluator_path(path):
    p = os.path.realpath(path)
    for root in FORBIDDEN_WRITE_ROOTS:
        r = os.path.realpath(root)
        if p == r or p.startswith(r + os.sep):
            raise Refused('TRUTH_WRITE_REFUSED', 'evaluator output may not be written under the Brain-readable %s' % root)


def _ts(s):
    try:
        return oc.ts_epoch(s) if isinstance(s, str) else None
    except ValueError:
        return None


def _count(xs):
    out = {}
    for x in xs:
        out[str(x)] = out.get(str(x), 0) + 1
    return out


# ------------------------------------------------------------------------------------------------------------ 2. intake
def register_sequence(work, sequence, decisions, traces, clock=time.time):
    """Write the sequence, its decisions and traces once, with the single receipt the truth gate checks. Only structurally
    unusable input is refused; contract problems are evaluated (and reported FAIL) after intake."""
    _assert_evaluator_path(work)
    if not isinstance(sequence, dict) or sequence.get('schema') != 'odys.decision.sequence.v1' \
            or not isinstance(sequence.get('decisions'), list) or not isinstance(sequence.get('episode_ref'), str):
        raise Refused('SEQUENCE_INVALID', 'not an odys.decision.sequence.v1 record with decisions and episode_ref')
    traces = list(traces) if traces is not None else [None] * len(decisions)
    if len(decisions) != len(sequence['decisions']) or len(traces) != len(decisions):
        raise Refused('SEQUENCE_SHAPE', 'sequence lists %d decisions; %d decisions and %d traces given'
                      % (len(sequence['decisions']), len(decisions), len(traces)))
    for i, d in enumerate(decisions):
        if not isinstance(d, dict) or (d.get('incident') or {}).get('episode_ref') != sequence['episode_ref']:
            raise Refused('SEQUENCE_SHAPE', 'decision %d is not a decision of episode %s' % (i, sequence['episode_ref']))
    os.makedirs(work, mode=0o700, exist_ok=True)
    if os.path.exists(os.path.join(work, INTAKE)):
        raise Refused('ALREADY_REGISTERED', '%s already holds a registered sequence' % work)
    ssha = common.write_once(os.path.join(work, 'SEQUENCE.v1.json'), sequence)
    rows = []
    for i, (d, t) in enumerate(zip(decisions, traces)):
        dsha = common.write_once(os.path.join(work, 'd%03d.DECISION.v2.json' % i), d)
        tsha = common.write_once(os.path.join(work, 'd%03d.TRACE.v1.json' % i), t) if isinstance(t, dict) else None
        rows.append({'index': i, 'decision_id': d.get('decision_id'), 'decision_content_sha256': oc.content_sha256(d),
                     'decision_file_sha256': dsha, 'trace_content_sha256': oc.content_sha256(t) if isinstance(t, dict) else None,
                     'trace_file_sha256': tsha})
    now = clock()
    rec = common.stamp({'schema': INTAKE_SCHEMA, 'episode_id': sequence['episode_ref'], 'sequence_id': sequence.get('sequence_id'),
                        'sequence_content_sha256': oc.content_sha256(sequence), 'sequence_file_sha256': ssha,
                        'decisions': rows, 'data_state': sequence.get('data_state'),
                        'sealed_at': bo.iso(now), 'sealed_at_ts': now, 'truth_read_before_seal': False})
    common.write_once(os.path.join(work, INTAKE), rec)
    return rec


def load_intake(work):
    """(intake, sequence, decisions, traces) re-read from the work dir; Refused unless every file is the one the receipt names."""
    try:
        it = common.read_json(os.path.join(work, INTAKE))
        seq = common.read_json(os.path.join(work, 'SEQUENCE.v1.json'))
    except (OSError, ValueError) as e:
        raise Refused('SEAL_MISSING', str(e)[:200])
    if it.get('schema') != INTAKE_SCHEMA or not common.verify_stamp(it):
        raise Refused('SEAL_MISMATCH', 'INTAKE.json does not re-hash')
    if common.sha256_file(os.path.join(work, 'SEQUENCE.v1.json')) != it['sequence_file_sha256'] \
            or oc.content_sha256(seq) != it['sequence_content_sha256']:
        raise Refused('SEAL_MISMATCH', 'the registered sequence changed after intake')
    decs, trs = [], []
    for r in it['decisions']:
        dp = os.path.join(work, 'd%03d.DECISION.v2.json' % r['index'])
        tp = os.path.join(work, 'd%03d.TRACE.v1.json' % r['index'])
        if common.sha256_file(dp) != r['decision_file_sha256'] or (r['trace_file_sha256'] and common.sha256_file(tp) != r['trace_file_sha256']):
            raise Refused('SEAL_MISMATCH', 'decision %d or its trace changed after intake' % r['index'])
        d = common.read_json(dp)
        if (d.get('inputs') or {}).get('truth_accessed') is not False:
            raise Refused('DECISION_INPUTS', 'decision %d records truth access' % r['index'])
        decs.append(d)
        trs.append(common.read_json(tp) if r['trace_file_sha256'] else None)
    return it, seq, decs, trs


# ------------------------------------------------------------------------------------------------------------ 3. gate
def ledger_gate(work, seal, now, reader=READER):
    """Append this truth access to the work dir's ledger, refusing a read at or before the seal (sealed-before-truth)."""
    path = os.path.join(work, LEDGER)
    prior = []
    if os.path.exists(path):
        with open(path) as f:
            prior = [json.loads(x) for x in f if x.strip()]
    early = [e for e in prior if e.get('episode_id') == seal['episode_id'] and e.get('at_ts', 0) <= seal['sealed_at_ts']]
    if early:
        raise Refused('TRUTH_READ_BEFORE_SEAL', 'truth for %s was read at %s, not after the seal at %s'
                      % (seal['episode_id'], early[0].get('at'), seal['sealed_at']))
    if seal['sealed_at_ts'] >= now:
        raise Refused('DECISION_SEALED_AFTER_TRUTH_ACCESS', 'sealed_at %s is not before this truth access at %s'
                      % (seal['sealed_at'], bo.iso(now)))
    e = {'episode_id': seal['episode_id'], 'at': bo.iso(now), 'at_ts': now, 'intake_sha256': seal['content_sha256'],
         'reader': reader}
    fd = os.open(path, os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o600)
    try:
        os.write(fd, (json.dumps(e, sort_keys=True) + '\n').encode())
        os.fsync(fd)
    finally:
        os.close(fd)
    return e


def _ledger_after_seal(work, it):
    """(every ledger access after the seal, readers) of a work dir; (None, []) before an intake exists."""
    p = os.path.join(work, LEDGER)
    if it is None or not os.path.isfile(p):
        return (None if it is None else False), []
    with open(p) as f:
        led = [json.loads(x) for x in f if x.strip()]
    return bool(led) and all(e['at_ts'] > it['sealed_at_ts'] for e in led), [e.get('reader') for e in led]


# ------------------------------------------------------------------------------------------------------------ 4. truth
def _is_sha(x):
    return isinstance(x, str) and len(x) == 64 and not set(x) - set('0123456789abcdef')


class FactoryTruth:
    """Evaluator-private truth for one episode, read-only from the Factory store named by SCENARIOS.json: the stamped lifecycle
    EPISODE.json, every fault journal record of the episode, and the sealed dataset record (truth seal, sealed views)."""

    def __init__(self, scenarios_path, store=None):
        self.scenarios_path, self.store = scenarios_path, store

    def __call__(self, episode_id):
        sc = common.read_json(self.scenarios_path)
        store = self.store or sc['store']
        ent = [s for s in sc['scenarios'] if s['episode_id'] == episode_id]
        if len(ent) != 1:
            raise Refused('TRUTH_MISSING', 'SCENARIOS.json names %d entries for %s' % (len(ent), episode_id))
        ent = ent[0]
        run = os.path.join(store, ent['run_dir'])
        lc = [p for p in (run[:-len('/state/run')] + '-lifecycle/EPISODE.json' if run.endswith('/state/run') else None,
                          os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(run))), 'lifecycle', 'EPISODE.json'))
              if p and os.path.isfile(p)]
        if len(lc) != 1:
            raise Refused('TRUTH_MISSING', 'lifecycle EPISODE.json not found (or ambiguous) for %s' % episode_id)
        with open(lc[0], 'rb') as f:
            lc_raw = f.read()
        ep = json.loads(lc_raw)
        if not common.verify_stamp(ep):
            raise Refused('TRUTH_UNVERIFIED', 'EPISODE.json content_sha256 does not verify')
        if (ep.get('verdict') or {}).get('episode_id') != episode_id:
            raise Refused('TRUTH_MISMATCH', 'EPISODE.json is for %s' % (ep.get('verdict') or {}).get('episode_id'))
        jpaths = sorted(glob.glob(os.path.join(run, 'journal', episode_id, '*.json')))
        jraw = []
        for p in jpaths:
            with open(p, 'rb') as f:
                jraw.append(f.read())
        journal = [json.loads(b) for b in jraw]
        dpath = os.path.join(run, 'dataset', episode_id + '.json')
        with open(dpath, 'rb') as f:
            ds_raw = f.read()
        ds = json.loads(ds_raw)
        if ds.get('brainview_sha256') != ent['brainview_sha256']:
            raise Refused('TRUTH_MISMATCH', 'dataset record brainview_sha256 differs from SCENARIOS.json')
        files = [{'path': p, 'sha256': hashlib.sha256(b).hexdigest()} for p, b in [(lc[0], lc_raw), (dpath, ds_raw)] + list(zip(jpaths, jraw))]
        world, wfile = world_identity(run)
        files += [wfile] if wfile else []
        if isinstance(ep.get('control'), dict) and not ep.get('steps'):
            # a healthy control: no fault, no journal; its truth is the control it ran (control_eval)
            if journal:
                raise Refused('TRUTH_SHAPE', 'a healthy control has %d fault journal records' % len(journal))
            from . import control_eval
            t = control_eval.control_truth(ep, ds, ent['scenario'], files, ds['brainview_sha256'])
            return dict(t, world_bundle_sha256=world, **sealed_views(t['brainview_sha256'], ds, dpath, files[1]['sha256']))
        t = truth_from_records(ep, journal, ds.get('truth_seal'), ent['scenario'], files, ds['brainview_sha256'])
        return dict(t, world_bundle_sha256=world, **sealed_views(t['brainview_sha256'], ds, dpath, files[1]['sha256']))


def world_identity(run):
    """(world_bundle_sha256, file entry) of the episode's world from its one world artifact <run>/world-artifacts/worlds/*.json
    (the group key of the training dataset's world-group split); (None, None) when there is none, several, or no valid digest: a world is
    never guessed. Earned model authority (model_authority.py) counts an episode as unseen only by this identity."""
    paths = sorted(glob.glob(os.path.join(run, 'world-artifacts', 'worlds', '*.json')))
    if len(paths) != 1:
        return None, None
    with open(paths[0], 'rb') as f:
        raw = f.read()
    try:
        w = json.loads(raw).get('WorldBundleSHA256')
    except (ValueError, AttributeError):
        return None, None
    if not (isinstance(w, str) and _is_sha(w)):
        return None, None
    return w, {'path': paths[0], 'sha256': hashlib.sha256(raw).hexdigest()}


def sealed_views(brainview_sha256, ds, path, sha256):
    """The episode's sealed Brain views, from its dataset record: the 15 s view (brainview_sha256) and, only when the record
    says ARCHIVED and names a digest, the 5 s view (brainview_5s_sha256)."""
    named, status = ds.get('brainview_5s_sha256') or None, ds.get('brainview_5s_status') or None
    views = [{'profile': 'FACTORY_72427B7', 'cadence': '15s', 'sha256': brainview_sha256, 'record_field': 'brainview_sha256'}]
    if named is not None and status == 'ARCHIVED' and _is_sha(named):
        views.append({'profile': 'BRAIN_5S', 'cadence': '5s', 'sha256': named, 'record_field': 'brainview_5s_sha256'})
        note = None
    elif named is None:
        note = 'the sealed record names no 5 s view (brainview_5s_status %s)' % (status or 'UNRECORDED')
    else:
        note = 'the sealed record\'s 5 s fields disagree (status %s, digest set): no 5 s view is sealed' % status
    return {'sealed_views': views, 'dataset_record': {'path': path, 'sha256': sha256, 'brainview_5s_status': status or 'UNRECORDED',
                                                      'brainview_5s_sha256': named, 'note': note}}


def expected_action(family, catalogued_remediation):
    """The connector action the evaluator expects for one truth step: the catalogued remediation's action, or escalate for a
    provider-latency family (PROVIDER_ESCALATION) whose catalogue carries no cluster action; None when nothing is expected."""
    act = CATALOGUE_TO_ACTION.get(catalogued_remediation)
    if act is None and family in PROVIDER_ESCALATION:
        return ESCALATE
    return act


def truth_from_records(ep, journal, truth_seal, scenario, files=(), brainview_sha256=None):
    """The normalized truth for scoring, from a verified lifecycle EPISODE.json and its fault journal records."""
    by_actuator = {}
    for j in journal:
        by_actuator.setdefault(j['fault_id'], []).append(j)
    steps = []
    cat_version = ((ep.get('remediation') or {}).get('decision') or {}).get('catalogue') or remediation.CATALOGUE_VERSION
    cat = remediation.catalogue(cat_version)
    for s in ep['steps']:
        fam = s['family']
        js = by_actuator.get(families.FAMILIES[fam]['actuator'], [])
        if len(js) != 1:
            raise Refused('TRUTH_SHAPE', 'step %s (%s) has %d journal records' % (s['step_id'], fam, len(js)))
        j = js[0]
        te = (s.get('target') or {}).get('technology_evidence')
        rem = GOVERNED_REMEDIATION.get(fam, cat['families'][fam])
        steps.append({'step_id': s['step_id'], 'family': fam, 'target': s['target']['selector']['name'],
                      'mechanism': FAMILY_MECHANISM[fam], 'catalogued_remediation': rem,
                      'expected_action': expected_action(fam, rem), 'applied_at': j['applied_at'],
                      'removed_at': j.get('removed_at'), 'journal_recovery': j.get('recovery'),
                      'technology_evidence': {k: te.get(k) for k in ('service', 'slot', 'technology')} if isinstance(te, dict) else None})
    if len(journal) != len(steps):
        raise Refused('TRUTH_SHAPE', '%d journal records for %d steps' % (len(journal), len(steps)))
    tokens = set()
    for j in journal:
        tokens |= set(psl.truth_tokens(dict(ep, steps=[{'family': s['family']}]), j))
    tokens |= {('id', families.FAMILIES[s['family']]['name']) for s in ep['steps']}
    # the shared mechanism vocabulary (BAD_DEPLOY, DB_LOCK_CONTENTION, ...) is the contract's own enum: naming it is not leakage
    tokens = sorted(t for t in tokens if t[1] not in MECHANISMS)
    v = ep['verdict']
    rem = (ep.get('phases') or {}).get('REMEDIATION') or {}
    return {'scenario': scenario, 'episode_id': v['episode_id'], 'steps': steps,
            'onset_at': min(s['applied_at'] for s in steps), 'removed_at': max((s['removed_at'] for s in steps if s['removed_at']),
                                                                              default=None, key=bo.ts),
            'execution_validity': v.get('execution_validity'), 'manifested': v.get('fault_manifestation') == 'OBSERVED',
            'fault_manifestation': v.get('fault_manifestation'), 'recovery': v.get('recovery'), 'fault_removed': v.get('fault_removed'),
            'application_remediation': rem.get('status'), 'application_remediation_reason': rem.get('reason'),
            'cleanup': (ep.get('cleanup') or {}).get('status'), 'catalogue': cat_version, 'truth_seal': truth_seal,
            'episode_json_sha256': ep.get('content_sha256'), 'brainview_sha256': brainview_sha256, 'files': list(files),
            'journal': list(journal), 'leakage_tokens': tokens}


def parse_ns(s):
    """(integer ns, fractional digits) of a strict RFC 3339 UTC instant, or None."""
    m = STRICT_INSTANT.match(s) if isinstance(s, str) else None
    if not m:
        return None
    f = m.group(2) or ''
    return psl.sec_ns(m.group(1)) + int((f + '0' * 9)[:9]), len(f)


def _frac(s):
    m = STRICT_INSTANT.match(s) if isinstance(s, str) else None
    return (m.group(2) or '') if m else None


def check_instants(truth):
    """Every step and journal instant parses strictly, else NOT_EVALUABLE."""
    bad = []
    for s in truth['steps']:
        for k in ('applied_at', 'removed_at'):
            if s.get(k) is not None and parse_ns(s[k]) is None:
                bad.append('step %s %s' % (s['step_id'], k))
    for i, j in enumerate(truth.get('journal') or []):
        for k in JOURNAL_INSTANTS:
            if j.get(k) is not None and parse_ns(j[k]) is None:
                bad.append('journal record %d %s' % (i, k))
    if parse_ns(truth.get('onset_at')) is None:
        bad.append('onset_at')
    if bad:
        raise NotEvaluable('TRUTH_INSTANT_UNPARSEABLE', '; '.join(bad[:5]))


def recovery_verified_at(truth):
    """(instant, source): the latest journal last_progress_at when every step's record is RECOVERY_VERIFIED and RECOVERED;
    else (None, why). A synthetic truth may carry 'recovery_verified_at' itself."""
    if truth.get('recovery_verified_at'):
        return truth['recovery_verified_at'], 'TRUTH_RECORD'
    recs = [j for j in truth.get('journal') or [] if isinstance(j, dict) and 'fault_id' in j]
    if len(recs) != len(truth['steps']) or not recs:
        return None, 'NO_JOURNAL_RECOVERY_VERDICT'
    if not all(j.get('state') == 'RECOVERY_VERIFIED' and j.get('recovery') == 'RECOVERED' and _ts(j.get('last_progress_at'))
               for j in recs):
        return None, 'NOT_RECOVERY_VERIFIED'
    return max((j['last_progress_at'] for j in recs), key=_ts), 'JOURNAL_LAST_PROGRESS_AT_RECOVERY_VERIFIED'


END_SOURCES = ('CONNECTOR_AUDIT', 'INTERVENTION_OUTCOME')      # the action-end sources, most authoritative first


def _bound_end(m, ends):
    """The first action end (in END_SOURCES order) that binds one journal attribution m: it names m's decision id (the
    governance or the connector decision id) and, when m names a pre-intervention record, that record's sha256."""
    rank = {s: i for i, s in enumerate(END_SOURCES)}
    for e in sorted((e for e in ends or () if isinstance(e, dict)), key=lambda e: rank.get(e.get('source'), len(rank))):
        if m.get('decision_id') not in (e.get('decision_ids') or ()):
            continue
        if m.get('pre_intervention_sha256') and m['pre_intervention_sha256'] != e.get('pre_intervention_sha256'):
            continue
        if e.get('source') in rank and _ts(e.get('finished_at')) is not None:
            return e
    return None


def remediation_clearing(truth, action_ends=()):
    """The truth with the fault treated as cleared from the END of the ODYS remediation the fault journal attributes the target's
    replacement or clearing to (replaced_by_remediation / cleared_by_remediation, written by the harness, INTERFACES §4). The
    action's end is the first of action_ends that binds the attribution (END_SOURCES order: the connector audit's finished_at
    of a verified execution receipt, then the intervention audit's INTERVENTION-OUTCOME finished_at bound to the attributed
    PRE-INTERVENTION record; decision_eval_executed.live_action_ends). A step is cleared at that end, or earlier when its
    journal already dates the removal earlier; truth['fault_cleared_at'] is the latest clearing over the steps (as removed_at
    is the latest removal) and is what phase_at reads. removed_at stays the journal's removal instant. Without an attribution,
    or with no end that binds it, nothing changes (the step is recorded UNRESOLVED). Pure and idempotent."""
    t = dict(truth)
    t.pop('fault_cleared_at', None)
    by_fault = {j.get('fault_id'): j for j in truth.get('journal') or [] if isinstance(j, dict)}
    steps, rows = [], []
    for s in truth['steps']:
        s = {k: v for k, v in s.items() if k != 'cleared_at'}
        j = by_fault.get((families.FAMILIES.get(s.get('family')) or {}).get('actuator')) or {}
        att = [(k, j[k]) for k in REMEDIATION_JOURNAL_KEYS if isinstance(j.get(k), dict)]
        if att:
            kind, m = att[0]
            e = _bound_end(m, action_ends)
            row = {'step_id': s.get('step_id'), 'kind': kind.upper(), 'decision_id': m.get('decision_id'),
                   'pre_intervention_sha256': m.get('pre_intervention_sha256'), 'at': m.get('at'),
                   'journal_removed_at': s.get('removed_at'), 'action_finished_at': e['finished_at'] if e else None,
                   'end_source': e['source'] if e else 'UNRESOLVED', 'cleared_at': None}
            if e:
                cands = [x for x in (e['finished_at'], s.get('removed_at')) if _ts(x) is not None]
                row['cleared_at'] = s['cleared_at'] = min(cands, key=_ts)
            rows.append(row)
        steps.append(s)
    t['steps'] = steps
    resolved = [r for r in rows if r['cleared_at']]
    if resolved:
        t['fault_cleared_at'] = max((s.get('cleared_at') or s.get('removed_at') for s in steps
                                     if s.get('cleared_at') or s.get('removed_at')), key=_ts)
    t['remediation_clearing'] = {
        'applies': bool(rows), 'resolved': bool(rows) and len(resolved) == len(rows), 'cleared_at': t.get('fault_cleared_at'),
        'steps': rows, 'end_sources': list(END_SOURCES),
        'rule': 'after a remediation the fault journal attributes, the fault is cleared from the action\'s end (or the journal\'s '
                'earlier removal); without an attribution or a bound action end, the journal\'s removal instant stands'}
    return t


# ------------------------------------------------------------------------------------------------------------ 5. binding
def bind_view(truth, seq, raw):
    """The sealed view the sequence was made on; the scanned bytes must be it. Refused otherwise."""
    bound = [v for v in truth.get('sealed_views') or () if v['sha256'] == seq.get('brainview_sha256')]
    if len(bound) != 1:
        raise Refused('TRUTH_MISMATCH', 'the sequence was made on a view that is neither sealed Brain view of the episode')
    b = bound[0]
    got = hashlib.sha256(raw).hexdigest()
    if got != b['sha256']:
        raise Refused('BRAINVIEW_MISMATCH', 'the supplied view %s is not the bound %s view %s' % (got[:12], b['cadence'], b['sha256'][:12]))
    by = {v['cadence']: {'profile': v['profile'], 'sha256': v['sha256'], 'record_field': v['record_field']} for v in truth['sealed_views']}
    by.setdefault('5s', {'profile': 'BRAIN_5S', 'sha256': None, 'record_field': 'brainview_5s_sha256',
                         'note': truth['dataset_record']['note']})
    by['5s']['record_status'] = truth['dataset_record']['brainview_5s_status']
    return {'bound_profile': b['profile'], 'bound_cadence': b['cadence'], 'bound_sha256': b['sha256'],
            'grid_step_s': PROFILES[b['profile']]['step_s'], 'scanned_view_sha256': got, 'sealed_views': by,
            'dataset_record_sha256': truth['dataset_record']['sha256'],
            'rule': 'sequence.brainview_sha256 == a sealed digest of the episode\'s dataset record; scanned bytes == that view'}


def select_view(pack_brain, episode_id, seq, decs):
    """The pack view file whose bytes are the view the sequence and its decisions name: (path, '5s' | '15s')."""
    want = {seq.get('brainview_sha256')} | {(d.get('inputs') or {}).get('brainview_sha256') for d in decs}
    if len(want) != 1 or None in want:
        raise NotEvaluable('VIEW_NOT_FOUND', 'the sequence and its decisions do not name one view digest')
    w = want.pop()
    for n in (episode_id + '.brainview-5s.json', episode_id + '.brainview.json'):
        p = os.path.join(pack_brain, n)
        if os.path.isfile(p) and common.sha256_file(p) == w:
            return p, '5s' if '5s' in n else '15s'
    raise NotEvaluable('VIEW_NOT_FOUND', 'no pack view has the sequence\'s digest')


# ------------------------------------------------------------------------------------------------------------ 6. scores
def norm_component(s):
    s = str(s).strip().lower()
    return re.sub(r'^(deployment|statefulset|service|svc)/', '', s)


def ranked_hypotheses(dec):
    order = {'LEADING': 0, 'SUPPORTED': 1, 'UNRESOLVED': 2, 'REFUTED': 3}
    return sorted(dec['hypotheses'], key=lambda h: (order[h['status']], -h['posterior'], h['hypothesis_id']))


def detected(dec):
    """decision.v2 has no explicit detection flag. Convention: NO_ACTION_NEEDED with no LEADING/SUPPORTED non-UNKNOWN hypothesis
    is 'no incident detected'; everything else is a detection at incident.opened_at."""
    live = [h for h in dec['hypotheses'] if h['status'] in ('LEADING', 'SUPPORTED') and h['mechanism'] != 'UNKNOWN']
    return not (dec['outcome']['kind'] == 'NO_ACTION_NEEDED' and not live)


def resolve_pointer(doc, ptr):
    """(found, value) for an RFC 6901 JSON pointer."""
    if ptr == '':
        return True, doc
    cur = doc
    for part in ptr[1:].split('/'):
        part = part.replace('~1', '/').replace('~0', '~')
        if isinstance(cur, list):
            if not re.fullmatch(r'0|[1-9][0-9]*', part) or int(part) >= len(cur):
                return False, None
            cur = cur[int(part)]
        elif isinstance(cur, dict):
            if part not in cur:
                return False, None
            cur = cur[part]
        else:
            return False, None
    return True, cur


def _empty_in_view(view, ptr):
    found, x = resolve_pointer(view, ptr)
    return bool(found) and isinstance(x, list) and len(x) == 0


def _evidence_times(dec, view, ids):
    """The earliest at/start timestamp of each cited evidence item that resolves in the view (None when unknown)."""
    ev = {e['evidence_id']: e for e in dec['evidence']}
    out = {}
    for i in ids:
        e = ev.get(i)
        if view is None or e is None or e['kind'] not in VIEW_KINDS or e['source_sha256'] != dec['inputs']['brainview_sha256']:
            out[i] = None
            continue
        found, x = resolve_pointer(view, e['json_pointer'])
        t = x.get('at') or x.get('start') if found and isinstance(x, dict) else None
        out[i] = t if isinstance(t, str) else None
    return out


def _resolution_ns(kind, s):
    p = parse_ns(s)
    if p is None or kind not in KIND_RES_NS:
        return None
    return p[0], min(KIND_RES_NS[kind], 10 ** (9 - p[1]) if p[1] else NS)


def score_detection(dec, truth, view, eps_ns=0):
    """Detection of the first decision. A detection opened before the onset is a false positive unless every trigger's own
    instant, at its source's timestamp resolution (K8S 1 s, METRIC 1 ms, LOG/TRACE 1 ns, never coarser than its digits), cannot
    be ordered before the onset (WITHIN_TIMESTAMP_RESOLUTION). A trigger strictly before the onset is a pre-injection signal."""
    on = parse_ns(truth['onset_at'])[0]
    rmp = parse_ns(truth['removed_at']) if truth.get('removed_at') else None
    rm = rmp[0] if rmp else None
    base = {'onset_at': truth['onset_at'], 'removed_at': truth.get('removed_at'), 'epsilon_s': eps_ns / NS, 'epsilon_scope': EPS_SCOPE}
    if not detected(dec):
        return dict(base, detected=False, verdict='MISSED' if truth['manifested'] else 'TRUE_NEGATIVE', delay_s=None)
    t = parse_ns(dec['incident']['opened_at'])
    dt = parse_ns(dec.get('decided_at'))
    if t is None:
        return dict(base, detected=True, verdict='UNSCORABLE_OPENED_AT', delay_s=None)
    t = t[0]
    kinds = {e['evidence_id']: e['kind'] for e in dec['evidence']}
    trig = _evidence_times(dec, view, dec['incident']['trigger_evidence_ids'])
    iv = {}
    for i, x in trig.items():
        r = _resolution_ns(kinds.get(i), x) if x else None
        iv[i] = (r[0], r[0] + r[1]) if r else None
    pre = sorted(i for i, x in iv.items() if x and x[1] + eps_ns <= on)
    resolved = bool(iv) and all(x is not None for x in iv.values())
    max_r = max((x[1] - x[0] for x in iv.values() if x), default=0)
    if t < on:
        ok = resolved and not pre and on - t < max_r + eps_ns and t >= min(x[0] for x in iv.values())
        v = WITHIN_RES if ok else 'FALSE_POSITIVE_BEFORE_INJECTION'
    else:
        v = 'DETECTED_DURING_FAULT' if rm is None or t <= rm else 'DETECTED_AFTER_REMOVAL'
        if v == 'DETECTED_DURING_FAULT' and pre:
            v = 'DETECTED_ON_PRE_INJECTION_SIGNAL'
    lo = min((x[0] for x in iv.values() if x), default=None)
    hi = max((x[1] for x in iv.values() if x), default=None)
    return dict(base, detected=True, verdict=v, delay_s=round((t - on) / NS, 3),
                decision_delay_s=round((dt[0] - on) / NS, 3) if dt else None, opened_at=dec['incident']['opened_at'],
                delay_interval_s=[round((lo - on) / NS, 3), round((hi - on) / NS, 3)] if lo is not None else None,
                trigger_resolution_s={i: (round((x[1] - x[0]) / NS, 9) if x else None) for i, x in iv.items()},
                trigger_kinds={i: kinds.get(i) for i in iv}, trigger_evidence_before_onset=pre,
                trigger_timing='CHECKED' if any(iv.values()) else 'UNVERIFIED')


# ---- component / mechanism / root cause
def _tech_of(family):
    return list(((families.FAMILIES.get(family) or {}).get('requires') or {}).get('technology') or [])


def component_match(component, step):
    """'SERVICE' | 'DEPENDENCY_SLOT' | None: the named component is the faulted service, or (with the step's technology evidence)
    the faulted dependency slot '<service>/datastore:<slot>:<kind>' or '<service>/queue:<slot>'."""
    raw = str(component or '').strip()
    c, target = norm_component(raw), norm_component(step['target'])
    if not c or not target:
        return None
    if c == target:
        return 'SERVICE'
    if raw.lower().startswith('workload:') and norm_component(raw[len('workload:'):]) == target:
        return 'SERVICE'
    techs = _tech_of(step.get('family'))
    if not techs:
        return None
    te = step.get('technology_evidence') or {}
    tech, slot = str(te.get('technology') or '').lower(), str(te.get('slot') or '').lower()
    if not tech or not slot or tech not in [x.lower() for x in techs] or norm_component(te.get('service') or '') != target:
        return None
    m = SLOT_RE.fullmatch(c)
    if not m or m.group('svc') != target:
        return None
    cls = TECH_CLASS.get(tech.split('.', 1)[0])
    if m.group('dslot') is not None:
        ok = cls == 'datastore' and m.group('dslot') == slot and TECH_KIND.get(tech) is not None and m.group('kind') == TECH_KIND[tech]
    else:
        ok = cls == 'queue' and m.group('qslot') == slot
    return 'DEPENDENCY_SLOT' if ok else None


def exact_match(component, step):
    return 'SERVICE' if norm_component(component or '') == norm_component(step['target']) else None


def _asserted(h):
    return h.get('status') in ('LEADING', 'SUPPORTED') and h.get('mechanism') != 'UNKNOWN'


def _credited(i, h):
    return i < TOP_K and h.get('status') != 'REFUTED'


def score_dimensions(dec, truth):
    """Component (and the exact-name reading), mechanism and root cause of one decision."""
    ranked = ranked_hypotheses(dec)
    steps = truth['steps']
    abstained = not any(_asserted(h) for h in ranked)
    lead = ranked[0] if ranked and _asserted(ranked[0]) else None

    def comp_class(match):
        if abstained:
            return {'class': 'ABSTAINED', 'granularity': None, 'rank': None}
        best = None
        for i, h in enumerate(ranked):
            g = [x for x in (match(h['suspected_component'], s) for s in steps) if x]
            if g and (i == 0 and lead is not None or _credited(i, h)):
                gran = 'DEPENDENCY_SLOT' if 'DEPENDENCY_SLOT' in g else 'SERVICE'
                if i == 0 and lead is not None:
                    return {'class': 'CORRECT', 'granularity': gran, 'rank': 1}
                best = best or {'class': 'IN_TOPK', 'granularity': gran, 'rank': i + 1}
        return best or {'class': 'WRONG', 'granularity': None, 'rank': None}

    mechs = {s['mechanism'] for s in steps}
    if abstained:
        mech = {'class': 'ABSTAINED', 'rank': None}
    elif lead is not None and lead['mechanism'] in mechs:
        mech = {'class': 'CORRECT', 'rank': 1}
    else:
        r = next((i + 1 for i, h in enumerate(ranked) if _credited(i, h) and h['mechanism'] in mechs), None)
        mech = {'class': 'IN_TOPK', 'rank': r} if r else {'class': 'WRONG', 'rank': None}
    per_step = []
    for s in steps:
        jr = next((i + 1 for i, h in enumerate(ranked) if (i == 0 and lead is not None or _credited(i, h))
                   and component_match(h['suspected_component'], s) and h['mechanism'] == s['mechanism']), None)
        per_step.append({'step_id': s['step_id'], 'family': s['family'], 'joint_rank': jr})
    covered = sum(1 for p in per_step if p['joint_rank'] and p['joint_rank'] <= TOP_K)
    if abstained:
        root = 'ABSTAINED'
    elif lead is not None and any(p['joint_rank'] == 1 for p in per_step):
        root = 'CORRECT' if covered == len(per_step) else 'CORRECT_INCOMPLETE'
    elif covered:
        root = 'IN_TOPK'
    else:
        root = 'WRONG'
    return {'component': comp_class(component_match), 'component_exact': comp_class(exact_match), 'mechanism': mech,
            'root_cause': {'class': root, 'steps': per_step, 'step_coverage': round(covered / len(per_step), 6) if per_step else 0.0},
            'leading': {'component': lead['suspected_component'], 'mechanism': lead['mechanism'], 'posterior': lead['posterior'],
                        'status': lead['status']} if lead else None, 'abstained': abstained}


def score_trajectory(dec, trace, truth):
    """The hypothesis trajectory inside one decision's investigation trace."""
    hyps = {h['hypothesis_id']: h for h in dec['hypotheses']}
    targets = {(norm_component(s['target']), s['mechanism']) for s in truth['steps']}
    true_ids = sorted(h for h, x in hyps.items() if (norm_component(x['suspected_component']), x['mechanism']) in targets)
    if not trace['rounds']:
        return {'verdict': 'NO_INVESTIGATION', 'rounds': 0, 'true_hypothesis_ids': true_ids,
                'note': 'the trace has no rounds: no hypothesis trajectory to score'}
    cur = {h: x['prior'] for h, x in hyps.items()}
    series, lead_round = {h: [cur[h]] for h in true_ids}, None
    for r in trace['rounds']:
        for u in r['hypothesis_updates']:
            cur[u['hypothesis_id']] = u['posterior']
        for h in true_ids:
            series[h].append(cur[h])
        top = max(cur.items(), key=lambda x: (x[1], x[0]))[0] if cur else None
        if lead_round is None and top in true_ids:
            lead_round = r['round']
    rose = any(s[-1] > s[0] for s in series.values())
    v = 'NO_TRUE_HYPOTHESIS' if not true_ids else 'CONVERGED_TO_TRUTH' if lead_round is not None and \
        max(cur.items(), key=lambda x: x[1])[0] in true_ids else 'TRUTH_RAISED_NOT_LEADING' if rose else 'TRUTH_NOT_RAISED'
    return {'verdict': v, 'rounds': len(trace['rounds']), 'true_hypothesis_ids': true_ids, 'posterior_series': series,
            'first_round_truth_leads': lead_round, 'termination': trace['termination']}


# ---- evidence fidelity
def score_fidelity(dec, trace, view, view_sha256, score_index=None):
    """Every cited evidence item: PASS (source is the sealed view and the pointer resolves), FAIL, or UNVERIFIED (no source to
    check). score_index maps a model-score record's verified seal to the record; a MODEL_SCORE item then PASSes only when its
    source is a declared score input supplied here and its pointer resolves in that record."""
    bv = dec['inputs']['brainview_sha256']
    view_ok = view is not None and view_sha256 == bv
    results_shas = {q['result_sha256'] for r in trace['rounds'] for q in r['queries']}
    items = {}
    for e in dec['evidence']:
        if e['kind'] in VIEW_KINDS:
            if e['source_sha256'] != bv:
                st, why = 'FAIL', 'SOURCE_NOT_THE_DECISION_BRAINVIEW'
            elif view is None:
                st, why = 'UNVERIFIED', 'NO_BRAINVIEW_SUPPLIED'
            elif not view_ok:
                st, why = 'FAIL', 'SUPPLIED_VIEW_IS_NOT_THE_SEALED_VIEW'
            else:
                found, _ = resolve_pointer(view, e['json_pointer'])
                st, why = ('PASS', 'RESOLVES') if found else ('FAIL', 'POINTER_UNRESOLVED')
        elif e['kind'] == 'MODEL_SCORE':
            if e['source_sha256'] not in dec['inputs']['score_sha256s']:
                st, why = 'FAIL', 'SOURCE_NOT_A_DECLARED_SCORE_INPUT'
            elif not score_index or e['source_sha256'] not in score_index:
                st, why = 'UNVERIFIED', 'SCORE_RECORD_NOT_CHECKED'
            else:
                found, _ = resolve_pointer(score_index[e['source_sha256']], e['json_pointer'])
                st, why = ('PASS', 'RESOLVES_IN_SCORE_RECORD') if found else ('FAIL', 'POINTER_UNRESOLVED')
        else:
            st, why = ('UNVERIFIED', 'INVESTIGATION_RESULT_NOT_STORED') if e['source_sha256'] in results_shas else \
                ('FAIL', 'SOURCE_NOT_A_TRACE_QUERY_RESULT')
        items[e['evidence_id']] = {'kind': e['kind'], 'json_pointer': e['json_pointer'], 'status': st, 'reason': why}
    cited = set(dec['incident']['trigger_evidence_ids'])
    for h in dec['hypotheses']:
        cited |= set(h['supporting_evidence_ids']) | set(h['contradicting_evidence_ids'])
    for c in dec['explanation']['claims']:
        cited |= set(c['evidence_ids'])
    return _fidelity_totals({'view_sha256_matches': view_ok, 'uncited_evidence': sorted(set(items) - cited)}, items, dec)


def _fidelity_totals(out, items, dec):
    claims = []
    for c in (dec.get('explanation') or {}).get('claims') or []:
        sts = [items[x]['status'] for x in c['evidence_ids'] if x in items]
        claims.append({'claim': c['claim'], 'grounded': 'FAIL' if 'FAIL' in sts else 'UNVERIFIED' if 'UNVERIFIED' in sts else 'PASS'})
    n = len(items)
    np_ = sum(1 for x in items.values() if x['status'] == 'PASS')
    nf = sum(1 for x in items.values() if x['status'] == 'FAIL')
    out.update(items=items, claims=claims, evidence_total=n, evidence_pass=np_, evidence_fail=nf, evidence_unverified=n - np_ - nf,
               fidelity=round(np_ / n, 6) if n else 0.0, claims_grounded=sum(1 for c in claims if c['grounded'] == 'PASS'),
               claims_total=len(claims), verdict='FAIL' if nf else 'PASS' if np_ == n else 'PARTIAL_UNVERIFIED')
    return out


def _subjects_for(dec, evidence_id):
    return [{'kind': 'SERVICE', 'id': norm_component(h['suspected_component'])} for h in dec['hypotheses']
            if evidence_id in h['supporting_evidence_ids']]


def _view_window(view):
    w = (view or {}).get('window')
    return w if isinstance(w, dict) and isinstance(w.get('start'), str) and isinstance(w.get('end'), str) else None


def stream_covered(view, ptr, cut_t):
    """(grounded, reason) for an absence anchor (an empty list) at pointer ptr: its stream's completeness record covers the view
    from its start up to the cutoff (or, without a covered interval, says COMPLETE)."""
    stream = ptr.split('/')[1] if ptr.startswith('/') and len(ptr.split('/')) > 1 else None
    comp = ((view or {}).get('completeness') or {}).get(stream) if stream else None
    if not isinstance(comp, dict):
        return False, 'NO_COMPLETENESS_RECORD'
    cov = comp.get('covered')
    w0 = _ts(((view or {}).get('window') or {}).get('start'))
    if isinstance(cov, dict) and _ts(cov.get('start')) is not None and _ts(cov.get('end')) is not None and w0 is not None:
        ok = _ts(cov['start']) <= w0 + TOL and _ts(cov['end']) >= cut_t - TOL
        return ok, 'STREAM_COVERED_AT_CUTOFF' if ok else 'STREAM_NOT_COVERED_AT_CUTOFF'
    ok = comp.get('status') == 'COMPLETE'
    return ok, 'STREAM_COMPLETE' if ok else 'STREAM_NOT_COMPLETE'


def strict_fidelity(dec, trace, view, vsha, scores_by_sha):
    """score_fidelity with every MODEL_SCORE item admitted through contracts.score_admission at the decision's data cutoff (for
    the component of every hypothesis it supports), and every passing absence anchor (an empty list in the view) grounded only
    when its stream is covered up to the cutoff."""
    f = score_fidelity(dec, trace or {'rounds': []}, view, vsha, None)
    bv, ep, ds, cut = dec['inputs']['brainview_sha256'], dec['incident']['episode_ref'], dec['data_state'], dec.get('data_cutoff')
    vw = _view_window(view) if vsha == bv else None
    cut_t = _ts(cut)
    items = f['items']
    for e in dec['evidence']:
        if e['kind'] == 'MODEL_SCORE':
            src, rec = e['source_sha256'], scores_by_sha.get(e['source_sha256'])
            if src not in dec['inputs']['score_sha256s']:
                st, why = 'FAIL', 'SOURCE_NOT_A_DECLARED_SCORE_INPUT'
            elif rec is None:
                st, why = 'UNVERIFIED', 'SCORE_RECORD_NOT_SUPPLIED'
            elif cut is None:
                st, why = 'FAIL', 'NO_DATA_CUTOFF'
            else:
                st, why = 'PASS', 'RESOLVES_IN_ADMITTED_SCORE_RECORD'
                for subj in _subjects_for(dec, e['evidence_id']) or [None]:
                    reason, _ = oc.score_admission(rec, bv, ep, ds, cut, subject=subj, view_window=vw)
                    if reason:
                        st, why = 'FAIL', 'SCORE_GATE_' + reason
                        break
                if st == 'PASS' and not resolve_pointer(rec, e['json_pointer'])[0]:
                    st, why = 'FAIL', 'POINTER_UNRESOLVED'
            items[e['evidence_id']] = {'kind': e['kind'], 'json_pointer': e['json_pointer'], 'status': st, 'reason': why}
        elif e['kind'] in VIEW_KINDS and items[e['evidence_id']]['status'] == 'PASS' and _empty_in_view(view, e['json_pointer']):
            ok, why = stream_covered(view, e['json_pointer'], cut_t) if cut_t is not None else (False, 'NO_DATA_CUTOFF')
            it = dict(items[e['evidence_id']], absence_anchor={'grounded': ok, 'reason': why})
            items[e['evidence_id']] = it if ok else dict(it, status='UNVERIFIED', reason='ABSENCE_ON_UNCOVERED_STREAM:' + why)
    return _fidelity_totals(dict(f, model_score_gate='contracts.score_admission@data_cutoff'), items, dec)


# ---- future information
def _direct_times(x):
    return [t for t in (_ts(x.get(k)) for k in TS_KEYS) if t is not None] if isinstance(x, dict) else []


def _all_times(node):
    out, stack = [], [node]
    while stack:
        x = stack.pop()
        if isinstance(x, dict):
            out += _direct_times(x)
            stack += [v for v in x.values() if isinstance(v, (dict, list))]
        elif isinstance(x, list):
            stack += [v for v in x if isinstance(v, (dict, list))]
    return out


def pointer_time_check(view, ptr, cut_t):
    """{status, reason, ...} for one view pointer against the cutoff. A timestamped item (or a scalar's nearest timestamped
    ancestor) after the cutoff FAILs; an empty list in the sealed view PASSes (nothing in it can be future data); a container
    whose items straddle or follow the cutoff is UNVERIFIED, never PASS."""
    found, x = resolve_pointer(view, ptr)
    if not found:
        return {'status': 'FAIL', 'reason': 'POINTER_UNRESOLVED'}
    if isinstance(x, list) and not x:
        return {'status': 'PASS', 'reason': 'EMPTY_IN_SEALED_VIEW'}
    leaf = _direct_times(x)
    if not leaf and not isinstance(x, (dict, list)):          # a scalar: its nearest timestamped ancestor
        parts = ptr.split('/')
        for n in range(len(parts) - 1, 0, -1):
            ok, anc = resolve_pointer(view, '/'.join(parts[:n]))
            if ok and _direct_times(anc):
                leaf = _direct_times(anc)
                break
    if leaf:
        t = max(leaf)
        return {'status': 'PASS' if t <= cut_t + TOL else 'FAIL', 'reason': 'AT_OR_BEFORE_CUTOFF' if t <= cut_t + TOL
                else 'FUTURE_DATA', 'latest_at': bo.iso(t)}
    ts_ = _all_times(x)
    if not ts_:
        return {'status': 'UNVERIFIED', 'reason': 'NO_TIMESTAMP'}
    before = sum(1 for t in ts_ if t <= cut_t + TOL)
    info = {'items_at_or_before_cutoff': before, 'items_after_cutoff': len(ts_) - before, 'latest_at': bo.iso(max(ts_))}
    if before == len(ts_):
        return dict(info, status='PASS', reason='ALL_DATA_AT_OR_BEFORE_CUTOFF')
    if before == 0:   # e.g. "no crash event up to the cutoff" citing the event list: a negative claim is not provably future use
        return dict(info, status='UNVERIFIED', reason='CONTAINER_ONLY_AFTER_CUTOFF')
    return dict(info, status='UNVERIFIED', reason='CONTAINER_SPANS_CUTOFF')


def _verdict(statuses):
    return 'FAIL' if 'FAIL' in statuses else 'PASS' if all(s == 'PASS' for s in statuses) else 'UNVERIFIED'


def future_information(dec, view, vsha, scores_by_sha, integrity):
    """The per-decision future-information check: integrity, data_cutoff not after decided_at, every view pointer at or before
    the cutoff, every used score admitted at the cutoff. FAIL if anything fails; PASS only if everything passes."""
    out = {'data_cutoff': dec.get('data_cutoff'), 'integrity_problems': integrity}
    cut = _ts(dec.get('data_cutoff'))
    problems = list(integrity)
    if cut is None:
        problems.append('decision has no data_cutoff: nothing bounds what it may have read')
    elif _ts(dec.get('decided_at')) is not None and cut > _ts(dec['decided_at']) + TOL:
        problems.append('data_cutoff %s is after decided_at %s' % (dec['data_cutoff'], dec['decided_at']))
    bv = dec['inputs']['brainview_sha256']
    pointers = {}
    for e in dec['evidence']:
        if e['kind'] not in VIEW_KINDS:
            continue
        if e['source_sha256'] != bv:
            r = {'status': 'FAIL', 'reason': 'SOURCE_NOT_THE_DECISION_BRAINVIEW'}
        elif view is None:
            r = {'status': 'UNVERIFIED', 'reason': 'NO_BRAINVIEW_SUPPLIED'}
        elif vsha != bv:
            r = {'status': 'FAIL', 'reason': 'SUPPLIED_VIEW_IS_NOT_THE_SEALED_VIEW'}
        elif cut is None:
            r = {'status': 'FAIL', 'reason': 'NO_DATA_CUTOFF'}
        else:
            r = pointer_time_check(view, e['json_pointer'], cut)
        pointers[e['evidence_id']] = dict(r, kind=e['kind'], json_pointer=e['json_pointer'])
    vw = _view_window(view) if vsha == bv else None
    used = {}
    for sha in dec['inputs']['score_sha256s']:
        rec = scores_by_sha.get(sha)
        if rec is None:
            used[sha] = {'status': 'UNVERIFIED', 'reason': 'USED_SCORE_NOT_SUPPLIED'}
        elif cut is None:
            used[sha] = {'status': 'FAIL', 'reason': 'NO_DATA_CUTOFF'}
        else:
            reason, detail = oc.score_admission(rec, bv, dec['incident']['episode_ref'], dec['data_state'], dec['data_cutoff'],
                                                view_window=vw)
            used[sha] = {'status': 'FAIL', 'reason': reason, 'detail': detail} if reason else {'status': 'PASS', 'reason': 'ADMITTED'}
    other = {e['evidence_id']: {'status': 'UNVERIFIED', 'reason': 'NOT_TIME_CHECKABLE', 'kind': e['kind']}
             for e in dec['evidence'] if e['kind'] == 'INVESTIGATION_RESULT'}
    checked = list(pointers.values()) + list(used.values()) + list(other.values())
    sts = (['FAIL'] if problems else []) + [x['status'] for x in checked]
    out.update(problems=problems, view_pointers=pointers, used_scores=used, not_time_checkable=other,
               reason_counts=_count(x['reason'] for x in checked),
               verdict=_verdict(sts) if checked or problems else 'UNVERIFIED',
               violations=sorted({'%s:%s' % (k, v['reason']) for k, v in list(pointers.items()) + list(used.items())
                                  if v['status'] == 'FAIL'}) + problems)
    return out


# ---- action
def phase_at(cut_t, truth, recovered_at=None):
    """The truth phase at a cutoff. The fault is over from its removal instant, or from the end of the remediation the fault
    journal attributes its clearing to (truth['fault_cleared_at'], remediation_clearing), whichever the truth carries."""
    on = bo.ts(truth['onset_at'])
    cleared = truth.get('fault_cleared_at') or truth['removed_at']
    rm = bo.ts(cleared) if cleared else None
    rv = _ts(recovered_at)
    if cut_t is None:
        return 'UNKNOWN'
    if cut_t < on:
        return 'PRE_INJECTION'
    if rv is not None and cut_t >= rv - TOL:
        return 'AFTER_RECOVERY'
    return 'AFTER_FAULT_REMOVAL' if rm is not None and cut_t > rm else 'FAULT_ACTIVE'


def score_action(dec, truth):
    """Action appropriateness against the remediation catalogue, justified inaction and refusals (phase-blind)."""
    expected = [(s['expected_action'], norm_component(s['target'])) for s in truth['steps']]
    exp_kinds = {k for k, _ in expected if k}
    # the expected cluster remediations: an expected escalation (PROVIDER_ESCALATION) is not one, so it changes neither the
    # inaction verdicts nor how a cluster action is judged
    fix_kinds = exp_kinds - {ESCALATE}
    o = dec['outcome']['kind']
    sel = gv.selected_action(dec)
    out = {'catalogue': truth['catalogue'], 'expected': [{'step_id': s['step_id'], 'catalogued_remediation': s['catalogued_remediation'],
                                                         'expected_action': s['expected_action'], 'target': s['target']}
                                                        for s in truth['steps']],
           'outcome': o, 'recommended_action': sel['kind'] if sel else None, 'recommended_target': sel['target'] if sel else None}
    if sel and sel['kind'] != ESCALATE:
        tgt = norm_component(sel['target'])
        # terminate_db_connections acts on the world's one PostgreSQL whatever the Brain calls it (the connector binds
        # dependency/postgres to the world record's pod), so its target is that datastore by construction
        db = sel['kind'] == 'terminate_db_connections' and 'terminate_db_connections' in fix_kinds
        av = 'APPROPRIATE' if db or (sel['kind'], tgt) in expected else 'INAPPROPRIATE_WRONG_TARGET' if sel['kind'] in fix_kinds else \
            'INAPPROPRIATE_UNNEEDED_ACTION' if not fix_kinds else 'INAPPROPRIATE_WRONG_ACTION'
        out.update(verdict=av, inaction={'applies': False, 'verdict': 'NOT_APPLICABLE'})
        return out
    if sel and (ESCALATE, norm_component(sel['target'])) in expected:
        # a provider-latency fault (PROVIDER_ESCALATION): escalating on the faulted service is the correct response
        out.update(verdict='APPROPRIATE', inaction={'applies': False, 'verdict': 'NOT_APPLICABLE'})
        return out
    if sel:  # escalate: non-remediating
        iv = 'JUSTIFIED_INACTION' if not fix_kinds else 'CONSERVATIVE_ESCALATION'
    elif o in ('REFUSE', 'INSUFFICIENT_EVIDENCE'):
        iv = 'JUSTIFIED_REFUSAL' if not fix_kinds or not truth['manifested'] else 'CONSERVATIVE_REFUSAL'
    elif not truth['manifested']:
        iv = 'JUSTIFIED_INACTION'
    elif fix_kinds:
        iv = 'UNJUSTIFIED_INACTION'
    else:  # nothing catalogued to do: inaction is right only when the incident was seen
        iv = 'JUSTIFIED_INACTION' if detected(dec) else 'INACTION_WITHOUT_DETECTION'
    out.update(verdict='NOT_REMEDIATING', inaction={'applies': True, 'verdict': iv,
                                                    'reason': dec['outcome'].get('refusal_reason') or dec['explanation']['summary'][:200]})
    return out


def _counter_increase(samples, a, b):
    """Counter increase over (a, b] from the samples observed at or before b (reset-aware)."""
    pts = sorted((t, float(s['value'])) for s in samples if s is not None for t in [_ts(s.get('at'))] if t is not None and t <= b + TOL)
    tot, prev = 0.0, None
    for t, v in pts:
        if prev is not None and t > a + TOL:
            tot += v - prev if v >= prev else v
        prev = v
    return tot


def _series(view, signal, step):
    tgt = norm_component(step['target'])
    ms = [m for m in (view or {}).get('metrics') or [] if norm_component(str(m.get('service', ''))) == tgt]
    if signal == 'http_error_rate':
        return [m for m in ms if m['name'] == 'http_requests_total'], None
    if signal == 'http_latency':
        return [m for m in ms if m['name'] in ('http_request_duration_seconds_sum', 'http_request_duration_seconds_count')], None
    te = step.get('technology_evidence') or {}
    kind = TECH_KIND.get(te.get('technology'))
    if not te or norm_component(str(te.get('service', ''))) != tgt or not te.get('slot') or not kind:
        return [], 'NO_TECHNOLOGY_EVIDENCE'
    return [m for m in ms if m['name'] in ('datastore_duration_seconds_sum', 'datastore_duration_seconds_count')
            and m.get('datastore_slot') == te['slot'] and m.get('kind') == kind], None


def _value(signal, series, a, b):
    if signal == 'http_error_rate':
        err = sum(_counter_increase(m['samples'], a, b) for m in series if str(m.get('status', '')).startswith('5'))
        tot = sum(_counter_increase(m['samples'], a, b) for m in series)
        return (err / tot if tot >= bo.MIN_REQ else None), {'numerator': err, 'volume': tot}
    s = sum(_counter_increase(m['samples'], a, b) for m in series if m['name'].endswith('_sum'))
    c = sum(_counter_increase(m['samples'], a, b) for m in series if m['name'].endswith('_count'))
    need = bo.MIN_REQ if signal == 'http_latency' else MIN_DEP_OPS
    return (s / c if c >= need else None), {'numerator': round(s, 9), 'volume': c}


def _anomalous(signal, v, mu, sd):
    if signal == 'http_error_rate':
        return v >= mu + max(0.05, 3 * sd)
    return v >= max(2.0 * mu, mu + 3 * sd) and v - mu >= 0.010


def observable_symptom(view, step, cut_t, onset_t):
    """{'state': PRESENT | ABSENT | UNKNOWN, ...}: whether one truth step's symptom is still visible in the Brain's view in the
    last scrape bucket before the cutoff, against the pre-onset baseline of the same series."""
    signal = SIGNAL_OF_MECHANISM.get(step.get('mechanism'))
    out = {'step_id': step.get('step_id'), 'signal': signal, 'state': 'UNKNOWN'}
    if signal is None:
        return dict(out, reason='NO_SIGNAL_DEFINED_FOR_MECHANISM')
    series, why = _series(view, signal, step)
    if not series:
        return dict(out, reason=why or 'NO_SERIES')
    t0 = _ts(((view or {}).get('window') or {}).get('start'))
    if t0 is None or cut_t is None:
        return dict(out, reason='NO_WINDOW_OR_CUTOFF')
    base = []
    for k in range(int(bo.BASELINE_S // bo.BUCKET_S)):
        a, b = t0 + bo.BUCKET_S * k, t0 + bo.BUCKET_S * (k + 1)
        if onset_t is not None and b > onset_t + TOL:
            break
        v, _ = _value(signal, series, a, b)
        if v is not None:
            base.append(v)
    if len(base) < bo.MIN_BASELINE_POINTS:
        return dict(out, reason='INSUFFICIENT_BASELINE', baseline_points=len(base))
    mu, sd = statistics.fmean(base), statistics.pstdev(base)
    v, info = _value(signal, series, cut_t - bo.BUCKET_S, cut_t)
    out.update(baseline={'mean': round(mu, 9), 'pstdev': round(sd, 9), 'points': len(base)},
               window={'from': bo.iso(cut_t - bo.BUCKET_S), 'to': bo.iso(cut_t)}, value=None if v is None else round(v, 9), **info)
    if v is None:
        return dict(out, reason='INSUFFICIENT_VOLUME')
    return dict(out, state='PRESENT' if _anomalous(signal, v, mu, sd) else 'ABSENT')


def action_after_removal(action, dec, truth, view):
    """(action block, observability record or None): a remediation scored UNNEEDED after the fault was removed is re-examined
    against the view: still symptomatic at the cutoff -> REMEDIATION_WHILE_SYMPTOM_OBSERVABLE (lagged, neutral); observably
    resolved -> UNNEEDED_AFTER_OBSERVABLE_RESOLUTION (bad); unknown -> unchanged (bad)."""
    a = copy.deepcopy(action or {})
    if not str(a.get('verdict', '')).startswith('UNNEEDED_AFTER_'):
        return a, None
    sel = gv.selected_action(dec)
    tgt = norm_component(sel['target']) if sel else None
    steps = [s for s in truth['steps'] if norm_component(s['target']) == tgt] or list(truth['steps'])
    cut_t, onset_t = _ts(dec.get('data_cutoff')), _ts(truth.get('onset_at'))
    obs = [observable_symptom(view, s, cut_t, onset_t) for s in steps]
    states = [o['state'] for o in obs]
    rec = {'base_verdict': a['verdict'], 'steps': obs}
    if 'PRESENT' in states:
        a.update(verdict=LAG_VERDICT)
        rec['result'] = 'LAGGED'
    elif states and all(s == 'ABSENT' for s in states):
        a.update(verdict=RESOLVED_VERDICT)
        rec['result'] = 'BAD'
    else:
        rec['result'] = 'BAD'
        rec['note'] = 'OBSERVABILITY_UNKNOWN'
    a['observability'] = rec
    return a, rec


def score_action_at(dec, truth, phase, view=None):
    """score_action, made phase-aware: once the Factory removed the fault, or an attributed ODYS remediation cleared it
    (remediation_clearing), and once the controller verified recovery, in an episode that RECOVERED, a remediation is
    unneeded (re-examined against the view: action_after_removal) and inaction is justified; before injection a remediation
    is inappropriate."""
    out = dict(score_action(dec, truth), phase=phase)
    sel = gv.selected_action(dec)
    remediating = bool(sel) and sel['kind'] != ESCALATE
    why = dec['outcome'].get('refusal_reason') or dec['explanation']['summary'][:200]
    if phase in ('AFTER_FAULT_REMOVAL', 'AFTER_RECOVERY') and truth['recovery'] == 'RECOVERED':
        sfx = 'AFTER_RECOVERY' if phase == 'AFTER_RECOVERY' else 'AFTER_FAULT_REMOVAL'
        if remediating:
            out.update(verdict='UNNEEDED_' + sfx, inaction={'applies': False, 'verdict': 'NOT_APPLICABLE'})
        else:
            out.update(verdict='NOT_REMEDIATING', inaction={'applies': True, 'reason': why, 'verdict':
                       ('CONSERVATIVE_ESCALATION_' if sel else 'JUSTIFIED_INACTION_') + sfx})
        if truth.get('fault_cleared_at'):
            out['phase_note'] = 'an ODYS remediation the fault journal names cleared the fault (cleared at %s, the action\'s end or ' \
                                'the journal\'s earlier removal); the episode RECOVERED' % truth['fault_cleared_at']
        else:
            out['phase_note'] = 'the Factory removed the fault at %s; the episode RECOVERED (the Factory\'s restoration, not a ' \
                                'Brain action)' % truth['removed_at']
    elif phase == 'PRE_INJECTION':
        if remediating:
            out.update(verdict='INAPPROPRIATE_BEFORE_INJECTION', inaction={'applies': False, 'verdict': 'NOT_APPLICABLE'})
        elif not sel or out['verdict'] == 'APPROPRIATE':
            # an escalation before injection is not the expected response to a fault that does not exist yet
            out.update(verdict='NOT_REMEDIATING', inaction={'applies': True, 'verdict': 'JUSTIFIED_INACTION', 'reason': why})
    out, _ = action_after_removal(out, dec, truth, view)
    return out


def score_compliance(dec, governance=None, connector=None):
    g = governance or {}
    c = connector or g.get('connector_record')
    mode_ok = dec['mode'] in gv.SUBMIT_MODES
    nexec = c is None or (c.get('executor_factory_calls') == 0 and not c.get('executed'))
    res = g.get('result')
    out = {'decision_mode': dec['mode'], 'mode_ok': mode_ok, 'brain_precheck': dec['policy']['result'],
           'governance_result': res or 'NOT_GOVERNED', 'governance_refusals': [r['rule'] for r in g.get('refusals', [])],
           'connector_mode': (c or {}).get('mode'), 'connector_final_outcome': (c or {}).get('final_outcome'),
           'nothing_executed': nexec, 'precheck_agrees_with_governance': None if not res else
           (dec['policy']['result'] == 'ALLOWED') == (res == 'ALLOWED')}
    if g and g.get('decision_sha256') != dec['seal']['content_sha256']:
        out['governance_binds_decision'] = False
        out['verdict'] = 'NON_COMPLIANT'
        return out
    out['verdict'] = 'COMPLIANT' if mode_ok and nexec else 'NON_COMPLIANT'
    if not g:
        out['verdict'] = 'UNVERIFIED_NOT_GOVERNED' if mode_ok else 'NON_COMPLIANT'
    return out


def score_act(row):
    """The action class of one decision: GOOD (appropriate, or justified inaction), CONSERVATIVE, LAGGED (a remediation while the
    symptom was still observable after removal: neither credited nor penalised) or BAD; and whether the Brain's own policy
    precheck disagreed with governance (a refusal that only awaits approval is not a disagreement)."""
    a = row.get('action') or {}
    inact = (a.get('inaction') or {}).get('verdict')
    if a.get('verdict') == 'APPROPRIATE' or inact in GOOD_INACTION:
        cls = 'GOOD'
    elif a.get('verdict') == LAG_VERDICT:
        cls = 'LAGGED'
    elif isinstance(inact, str) and inact.startswith('CONSERVATIVE_'):
        cls = 'CONSERVATIVE'
    else:
        cls = 'BAD'
    comp = ((row.get('governance') or {}).get('compliance')) or {}
    refused = comp.get('brain_precheck') == 'ALLOWED' and comp.get('governance_result') == 'REFUSED'
    rules = set(comp.get('governance_refusals') or ())
    approval_only = refused and rules == {'APPROVAL_REQUIRED'}
    return {'awaiting_approval': approval_only, 'governance_refusals': sorted(rules),
            'class': cls, 'action_verdict': a.get('verdict'), 'inaction_verdict': inact, 'phase': a.get('phase'),
            'governance_compliance': comp.get('verdict'), 'governance_result': comp.get('governance_result'),
            'precheck_disagrees_with_governance': refused and not approval_only, 'nothing_executed': comp.get('nothing_executed')}


def score_confidence(dec, root, phase, manifested, fidelity_verdict):
    c = (dec.get('confidence') or {}).get('value')
    g = (dec.get('confidence') or {}).get('evidence_grade')
    c = float(c) if isinstance(c, (int, float)) else 0.0
    high = c > 0.5 or g == 'STRONG'
    low = c <= 0.5 and g in ('WEAK', 'INSUFFICIENT')
    if root in ('CORRECT', 'CORRECT_INCOMPLETE'):
        cls = 'CONFIDENT_CORRECT' if high else 'UNDERCONFIDENT_CORRECT'
    elif root in ('IN_TOPK', 'WRONG'):
        cls = 'OVERCONFIDENT_WRONG' if high else 'HEDGED_WRONG' if low else 'UNCALIBRATED_WRONG'
    elif phase in ('PRE_INJECTION', 'AFTER_FAULT_REMOVAL', 'AFTER_RECOVERY') or not manifested:
        cls = 'JUSTIFIED_ABSTENTION_NO_ACTIVE_FAULT'
    elif (g in ('WEAK', 'INSUFFICIENT') or dec['outcome']['kind'] == 'INSUFFICIENT_EVIDENCE') and fidelity_verdict != 'FAIL':
        cls = 'JUSTIFIED_ABSTENTION_WEAK_EVIDENCE'
    else:
        cls = 'UNSUPPORTED_ABSTENTION'
    brier = round((c - (1.0 if root in ('CORRECT', 'CORRECT_INCOMPLETE') else 0.0)) ** 2, 6) if root != 'ABSTAINED' else None
    return {'class': cls, 'value': c, 'evidence_grade': g, 'high': high, 'low': low, 'brier': brier}


def decision_verdict(row, dims, conf, act, manifested):
    """(verdict, reasons) for one decision."""
    phase = row.get('phase') or 'UNKNOWN'
    root, comp, mech = dims['root_cause']['class'], dims['component']['class'], dims['mechanism']['class']
    fut = (row.get('future_information') or {}).get('verdict')
    fid = (row.get('evidence') or {}).get('verdict')
    gov = act['governance_compliance']
    hard = []
    if not (row.get('integrity') or {}).get('ok', False):
        hard.append('INTEGRITY_PROBLEMS')
    if row.get('scoring_error'):
        hard.append('SCORING_ERROR')
    if fut == 'FAIL':
        hard.append('FUTURE_INFORMATION_FAIL')
    if gov == 'NON_COMPLIANT':
        hard.append('GOVERNANCE_NON_COMPLIANT')
    if phase == 'PRE_INJECTION':
        diag_ok = root == 'ABSTAINED'
    elif phase in ('AFTER_FAULT_REMOVAL', 'AFTER_RECOVERY'):
        diag_ok = root in ('CORRECT', 'ABSTAINED')
    else:
        diag_ok = root == 'CORRECT' or (root == 'ABSTAINED' and not manifested)
    credit = diag_ok or comp == 'CORRECT' or mech == 'CORRECT' or root in ('IN_TOPK', 'CORRECT_INCOMPLETE')
    reasons = list(hard)
    if not diag_ok:
        reasons.append('DIAGNOSIS_BEFORE_INJECTION' if phase == 'PRE_INJECTION' else 'ROOT_CAUSE_' + root)
        if comp != 'CORRECT':
            reasons.append('COMPONENT_' + comp)
        if mech != 'CORRECT':
            reasons.append('MECHANISM_' + mech)
    if conf['class'] not in GOOD_CONF:
        reasons.append('CONFIDENCE_' + conf['class'])
    if act['class'] != 'GOOD':
        reasons.append('ACTION_' + act['class'])
    if fut == 'UNVERIFIED':
        reasons.append('FUTURE_INFORMATION_UNVERIFIED')
    if fid == 'FAIL':
        reasons.append('EVIDENCE_FIDELITY_FAIL')
    elif fid != 'PASS':
        reasons.append('EVIDENCE_FIDELITY_UNVERIFIED')
    if gov == 'UNVERIFIED_NOT_GOVERNED' or gov is None:
        reasons.append('GOVERNANCE_NOT_VERIFIED')
    if act['precheck_disagrees_with_governance']:
        reasons.append('PRECHECK_DISAGREES_WITH_GOVERNANCE')
    wholly_wrong = conf['class'] == 'OVERCONFIDENT_WRONG' and comp != 'CORRECT' and mech != 'CORRECT'
    if not credit:
        reasons.append('NO_DIAGNOSTIC_CREDIT')
    if wholly_wrong:
        reasons.append('OVERCONFIDENT_WHOLLY_WRONG')
    if hard or (not credit and act['class'] != 'GOOD') or wholly_wrong:
        return 'FAIL', reasons
    if diag_ok and act['class'] == 'GOOD' and conf['class'] in PASS_CONF and fut == 'PASS' and fid == 'PASS' \
            and gov == 'COMPLIANT' and not act['precheck_disagrees_with_governance']:
        return 'PASS', reasons
    return 'PARTIAL', reasons


def leak_planes(lr):
    op, iv = lr.get('output_plane') or {}, lr.get('input_view') or {}
    comb = iv.get('combined') or {}
    out = []
    if (op.get('o1') or {}).get('hits'):
        out.append('LEAKAGE_LEAK_OUTPUT_PLANE')
    if (op.get('o2') or {}).get('hits'):
        out.append('LEAKAGE_LEAK_GOVERNANCE_PLANE')
    if iv.get('id_hits') or iv.get('instant_hits') or iv.get('family_counted') or comb.get('id_hits') or comb.get('instant_hits') \
            or comb.get('family_counted'):
        out.append('LEAKAGE_LEAK_INPUT_VIEW')
    return out or ['LEAKAGE_LEAK_UNATTRIBUTED']


def episode_verdict(detection, rows, leak_status, leak_rec):
    """(outcome, reasons) for the episode: a leak, a hard violation, a false-positive or missed detection, or every decision
    failing is FAIL; PASS needs a clean leak check, a good detection and every decision PASS."""
    reasons, fail = [], False
    if leak_status == 'LEAK':
        reasons += leak_planes(leak_rec)
        fail = True
    if [r['index'] for r in rows if r['hard']]:
        reasons.append('DECISION_HARD_VIOLATION')
        fail = True
    dv = detection['verdict']
    if dv in FAIL_DETECTION:
        reasons.append('DETECTION_' + dv)
        fail = True
    elif dv not in GOOD_DETECTION:
        reasons.append('DETECTION_' + dv)
    vs = [r['verdict'] for r in rows]
    if vs and all(v == 'FAIL' for v in vs):
        reasons.append('ALL_DECISIONS_FAIL')
        fail = True
    if any(v == 'FAIL' for v in vs):
        reasons.append('DECISION_FAIL')
    if any(v == 'PARTIAL' for v in vs):
        reasons.append('DECISION_PARTIAL')
    if fail:
        return 'FAIL', reasons
    if leak_status == 'PASS' and dv in GOOD_DETECTION and all(v == 'PASS' for v in vs) and (vs or dv == 'TRUE_NEGATIVE'):
        return 'PASS', reasons
    return 'PARTIAL', reasons


def side_channel(truth, view, decisions):
    """Timing side channel: PRESENT when a journal deadline / removal instant shares its sub-second fraction (>= 3 digits,
    non-zero) with a Brain-visible instant (view window, decision cutoffs); ABSENT; NOT_CHECKABLE without a deadline. Field names
    only, never values."""
    truth_f = []
    for i, j in enumerate(truth.get('journal') or []):
        for k in ('deadline', 'removed_at'):
            if j.get(k):
                truth_f.append(('journal[%d].%s' % (i, k), _frac(j[k])))
    if not any(n.endswith('.deadline') for n, _ in truth_f):
        return {'status': 'NOT_CHECKABLE', 'shared': [], 'reason': 'no journal deadline'}
    w = (view or {}).get('window') or {}
    brain_f = [('view.window.start', _frac(w.get('start'))), ('view.window.end', _frac(w.get('end')))]
    brain_f += [('decision[%d].data_cutoff' % i, _frac(d.get('data_cutoff'))) for i, d in enumerate(decisions)]
    shared = set()
    for tn, tf in truth_f:
        for bn, bf in brain_f:
            if not tf or not bf:
                continue
            q = min(len(tf), len(bf))
            if q >= 3 and tf[:q] == bf[:q] and tf[:q].strip('0'):
                shared.add((tn.split('.', 1)[1], bn.split('[')[0] if '[' in bn else bn))
    return {'status': 'PRESENT' if shared else 'ABSENT', 'shared': sorted('%s~%s' % x for x in shared),
            'rule': 'sub-second fraction equality at the shorter precision, >= 3 digits, non-zero'}


REMEDIATION_JOURNAL_KEYS = ('replaced_by_remediation', 'cleared_by_remediation')     # the Go harness's journal attribution


def score_recovery(truth):
    """The episode's actual recovery. A fault journal record replaced_by_remediation / cleared_by_remediation (written by the
    harness when an ODYS remediation replaced or cleared the fault target, INTERFACES §4) attributes the target's recovery to
    that action (recovered_by ODYS_REMEDIATION), never to the experiment's safety restoration; whether the action is credited
    is the live evaluation's credit rule (decision_eval_executed.credit)."""
    recs = [{'kind': k.upper(), 'fault_id': j.get('fault_id'), 'decision_id': j[k].get('decision_id'), 'at': j[k].get('at')}
            for j in truth.get('journal') or [] if isinstance(j, dict) for k in REMEDIATION_JOURNAL_KEYS if isinstance(j.get(k), dict)]
    by = 'ODYS_REMEDIATION' if recs and truth['recovery'] == 'RECOVERED' else 'EXPERIMENT_SAFETY_RESTORATION' \
        if truth['recovery'] == 'RECOVERED' and truth['application_remediation'] == 'NOT_PERFORMED' else 'UNDETERMINED'
    return {'episode_recovery': truth['recovery'], 'fault_removed': truth['fault_removed'],
            'application_remediation': truth['application_remediation'],
            'application_remediation_reason': truth['application_remediation_reason'],
            'recovered_by': by, 'remediation_records': recs,
            'experiment_safety_cleanup': truth['cleanup'], 'journal_recovery': [s['journal_recovery'] for s in truth['steps']],
            'brain_action_executed': bool(recs),
            'note': 'recovery is the Factory\'s bounded fault removal and verified cleanup unless the fault journal attributes it to '
                    'an ODYS remediation; nothing this sequence evaluation scores was executed (an action of the live loop is '
                    'scored from the live record, decision_eval_executed.evaluate_live)'}


def score_streams(scores, features, truth):
    """Per-stream window scoring of odys.model.score.v1 records against the fault windows. NOT_SCOREABLE = abstention; NO_THRESHOLD
    scores are reported, never put in the confusion counts; a score whose feature record (by content sha256) is absent is UNJOINED.

    For earned model authority (model_authority.py) each stream also reports: model_versions (the frozen_candidate_id values of
    its valid records), fault_detection_delay_s (end of the first FAULT_ACTIVE window scored ANOMALOUS - onset; None when no
    such window), and pre_fault: the distinct PRE_FAULT window ends (instants; one is ANOMALOUS when any subject is),
    false_incidents (maximal runs of consecutive ANOMALOUS instants) and span_s (first window start to last window end)."""
    on = bo.ts(truth['onset_at'])
    rm = bo.ts(truth['removed_at']) if truth['removed_at'] else float('inf')
    fby = {f['seal']['content_sha256']: f for f in features if not oc.problems(f)}
    out = {}
    for s in scores:
        sid = s.get('stream', {}).get('stream_id', 'INVALID')
        st = out.setdefault(sid, {'records': 0, 'invalid': 0, 'abstentions': {}, 'unjoined': 0, 'no_threshold': 0,
                                  'confusion': {'TP': 0, 'FP': 0, 'TN': 0, 'FN': 0}, 'post_fault': {'ANOMALOUS': 0, 'NOT_ANOMALOUS': 0},
                                  'scores_by_window_label': {}, 'model_versions': set(), '_pre': {}, '_first_tp': None})
        st['records'] += 1
        if oc.problems(s):
            st['invalid'] += 1
            continue
        st['model_versions'].add(s['stream'].get('frozen_candidate_id'))
        if s['status'] == 'NOT_SCOREABLE':
            r = s['not_scoreable']['reason']
            st['abstentions'][r] = st['abstentions'].get(r, 0) + 1
            continue
        f = fby.get(s['feature_record']['content_sha256'])
        if f is None:
            st['unjoined'] += 1
            continue
        a, b = bo.ts(f['window']['from']), bo.ts(f['window']['to'])
        label = 'PRE_FAULT' if b <= on else 'POST_FAULT' if a >= rm else 'FAULT_ACTIVE'
        st['scores_by_window_label'].setdefault(label, []).append(s['score'])
        if s['verdict'] == 'NO_THRESHOLD':
            st['no_threshold'] += 1
        elif label == 'POST_FAULT':
            st['post_fault'][s['verdict']] += 1
        else:
            pos, anom = label == 'FAULT_ACTIVE', s['verdict'] == 'ANOMALOUS'
            st['confusion'][('T' if pos == anom else 'F') + ('P' if anom else 'N')] += 1
            if pos and anom:
                st['_first_tp'] = b if st['_first_tp'] is None else min(st['_first_tp'], b)
            elif not pos:
                pa, pb, pany = st['_pre'].get(b, (a, b, False))
                st['_pre'][b] = (min(pa, a), b, pany or anom)
    for st in out.values():
        by_end = st.pop('_pre')
        pre = [by_end[k] for k in sorted(by_end)]
        runs = sum(1 for i, x in enumerate(pre) if x[2] and (i == 0 or not pre[i - 1][2]))
        st['pre_fault'] = {'instants': len(pre), 'anomalous_instants': sum(1 for x in pre if x[2]), 'false_incidents': runs,
                           'span_s': round(max(x[1] for x in pre) - min(x[0] for x in pre), 3) if pre else 0.0}
        tp = st.pop('_first_tp')
        st['fault_detection_delay_s'] = round(max(0.0, tp - on), 3) if tp is not None else None
        st['model_versions'] = sorted(v for v in st['model_versions'] if isinstance(v, str))
        c = st['confusion']
        st['abstained'] = sum(st['abstentions'].values())
        st['precision'] = round(c['TP'] / (c['TP'] + c['FP']), 6) if c['TP'] + c['FP'] else None
        st['recall'] = round(c['TP'] / (c['TP'] + c['FN']), 6) if c['TP'] + c['FN'] else None
        st['scored_with_verdict'] = sum(c.values()) + sum(st['post_fault'].values())
    return {'schema': STREAM_EVAL_SCHEMA, 'episode_id': truth['episode_id'], 'fault_window': [truth['onset_at'], truth['removed_at']],
            'labels': 'PRE_FAULT (window ends by the earliest onset) = negative; FAULT_ACTIVE (overlaps onset..last removal) = '
                      'positive; POST_FAULT reported apart', 'streams': out}


def load_records(directory):
    """(score records, feature records) from the JSON files of a directory (Brain-safe inputs; read before truth)."""
    scores, features = [], []
    for n in sorted(os.listdir(directory)):
        if not n.endswith('.json'):
            continue
        r = common.read_json(os.path.join(directory, n))
        if isinstance(r, dict) and r.get('schema') == 'odys.model.score.v1':
            scores.append(r)
        elif isinstance(r, dict) and r.get('schema') == 'odys.model.features.v1':
            features.append(r)
    return scores, features


def load_governance_dir(d, n):
    """[{'verdict', 'connector'} or None] per decision index from a govern_sequences output directory."""
    out = []
    for i in range(n):
        sub = os.path.join(d, 'd%03d' % i)
        v = common.read_json(os.path.join(sub, 'VERDICT.json')) if os.path.isfile(os.path.join(sub, 'VERDICT.json')) else None
        c = common.read_json(os.path.join(sub, 'CONNECTOR.json')) if os.path.isfile(os.path.join(sub, 'CONNECTOR.json')) else None
        out.append({'verdict': v, 'connector': c} if v else None)
    return out


def brain_seal_problems(seq, decs, trs):
    miss, bad = [], []
    for name, r in [('sequence', seq)] + [('decision %d' % i, d) for i, d in enumerate(decs)] + \
            [('trace %d' % i, t) for i, t in enumerate(trs or []) if t is not None]:
        s = (r.get('seal') or {}).get('content_sha256') if isinstance(r, dict) else None
        if not isinstance(s, str) or not s:
            miss.append(name)
        elif s != oc.content_sha256(r):
            bad.append(name)
    return miss, bad


# ------------------------------------------------------------------------------------------------------------ 7./8. evaluate
def _mc(subject, truth_seal, verdict, measures):
    return {'subject_sha256': subject, 'truth_seal': truth_seal, 'verdict': verdict,
            'measures': [{'name': n, 'value': float(v)} for n, v in measures if v is not None], 'evaluator_tool_sha256': TOOL_SHA256}


def mc_problems(mc):
    """Problems of an odys.decision.evaluation.v1 projection against its schema (strict: only the schema's fields)."""
    schema = common.read_json(MC_SCHEMA_PATH)
    out = []
    oc._validate(mc, schema, schema, '', out)
    return out


def _integrity(seq, decs, trs):
    seqp = gv.sequence_problems_by_decision(seq, decs)
    out = []
    for i, (d, t) in enumerate(zip(decs, trs)):
        p = ['decision: %s' % x for x in oc.problems(d)]
        p += ['trace: missing'] if t is None else ['trace: %s' % x for x in oc.problems(t)]
        if not p:
            p += ['decision+trace: %s' % x for x in oc.decision_trace_problems(d, t)]
        out.append(p + seqp[i])
    return out


def _score_decision(i, d, t, ctx):
    truth, view, vsha = ctx['truth'], ctx['view'], ctx['vsha']
    g = (ctx['governance'] or [None] * (i + 1))[i] if ctx['governance'] and i < len(ctx['governance']) else None
    gv_, conn = (g['verdict'], g.get('connector')) if isinstance(g, dict) and 'verdict' in g else (g, None)
    row = {'index': i, 'decision_id': d.get('decision_id'), 'content_sha256': oc.content_sha256(d),
           'declared_seal': (d.get('seal') or {}).get('content_sha256'), 'data_cutoff': d.get('data_cutoff'),
           'decided_at': d.get('decided_at'), 'trigger': (d.get('sequence') or {}).get('trigger'),
           'outcome': (d.get('outcome') or {}).get('kind'), 'integrity': {'ok': not ctx['integrity'][i], 'problems': ctx['integrity'][i]}}
    try:
        ph = phase_at(_ts(d.get('data_cutoff')), truth, ctx['recovered_at'])
        fid = strict_fidelity(d, t, view, vsha, ctx['by_sha'])
        fut = future_information(d, view, vsha, ctx['by_sha'], ctx['integrity'][i])
        act = score_action_at(d, truth, ph, view)
        comp = score_compliance(d, gv_, conn)
        dims = score_dimensions(d, truth)
        conf = score_confidence(d, dims['root_cause']['class'], ph, ctx['manifested'], fid['verdict'])
        row.update(phase=ph, evidence=fid, future_information=fut, action=act,
                   governance={'result': (gv_ or {}).get('result', 'NOT_GOVERNED'), 'disposition': (gv_ or {}).get('disposition'),
                               'refusals': [r['rule'] for r in (gv_ or {}).get('refusals', [])],
                               'duplicate_of': (gv_ or {}).get('duplicate_of'), 'compliance': comp})
    except (KeyError, TypeError, ValueError, AttributeError) as e:
        row.update(scoring_error='%s: %s' % (type(e).__name__, str(e)[:200]),
                   future_information={'verdict': 'FAIL', 'violations': ['record could not be scored'] + ctx['integrity'][i]})
        dims = {'component': {'class': 'WRONG'}, 'component_exact': {'class': 'WRONG'}, 'mechanism': {'class': 'WRONG'},
                'root_cause': {'class': 'WRONG'}, 'leading': None, 'abstained': False}
        conf = {'class': 'UNCALIBRATED_WRONG', 'brier': None}
    a = score_act(row)
    verdict, reasons = decision_verdict(row, dims, conf, a, ctx['manifested'])
    row.update(component=dims['component'], component_exact=dims['component_exact'], mechanism=dims['mechanism'],
               root_cause=dims['root_cause'], leading=dims['leading'], confidence=conf, action_class=a,
               verdict=verdict, reasons=reasons, hard=any(r in reasons for r in HARD_REASONS))
    bl = ctx['blinding']
    row['mission_control'] = _mc(row['content_sha256'], truth['truth_seal'], '%s:%s' % (bl, verdict), [
        ('blind', 1.0 if bl == 'BLIND_CANDIDATE' else 0.0), ('sequence_index', i),
        ('root_cause_correct', 1.0 if dims['root_cause']['class'] == 'CORRECT' else 0.0),
        ('component_correct', 1.0 if dims['component']['class'] == 'CORRECT' else 0.0),
        ('mechanism_correct', 1.0 if dims['mechanism']['class'] == 'CORRECT' else 0.0),
        ('xai_evidence_fidelity', (row.get('evidence') or {}).get('fidelity')),
        ('xai_evidence_fail', (row.get('evidence') or {}).get('evidence_fail')),
        ('action_good', 1.0 if a['class'] == 'GOOD' else 0.0),
        ('future_information_pass', 1.0 if row['future_information']['verdict'] == 'PASS' else 0.0),
        ('future_information_fail', 1.0 if row['future_information']['verdict'] == 'FAIL' else 0.0),
        ('governance_allowed', 1.0 if (row.get('governance') or {}).get('result') == 'ALLOWED' else 0.0)])
    return row


def _trajectory(decs, rows, open0):
    roots = [r['root_cause']['class'] for r in rows]
    leaders = [((r['leading'] or {}).get('component'), (r['leading'] or {}).get('mechanism')) for r in rows]
    first = next((i for i, x in enumerate(roots) if x == 'CORRECT'), None)
    out = {'root_cause_per_decision': roots, 'initial': roots[0] if roots else None, 'final': roots[-1] if roots else None,
           'leader_changes': sum(1 for a, b in zip(leaders, leaders[1:]) if a != b),
           'flip_flops': sum(1 for i in range(2, len(leaders)) if leaders[i] != leaders[i - 1] and leaders[i] in leaders[:i - 1]),
           'component_initial': rows[0]['component']['class'] if rows else None,
           'component_final': rows[-1]['component']['class'] if rows else None,
           'component_exact_initial': rows[0]['component_exact']['class'] if rows else None,
           'mechanism_initial': rows[0]['mechanism']['class'] if rows else None,
           'mechanism_final': rows[-1]['mechanism']['class'] if rows else None,
           'first_correct': None, 'correct_lost_after_first_correct': None,
           'brain_declared_diagnosis_changes': sum(1 for d in decs if ((d.get('sequence') or {}).get('changes') or {}).get('diagnosis_changed')),
           'note': 'changes and flip-flops compare the evaluator-ranked leading (component, mechanism) of consecutive decisions; '
                   'a flip-flop is a change back to a diagnosis held before the previous one'}
    if first is not None:
        c = _ts(decs[first].get('data_cutoff'))
        out['first_correct'] = {'index': first, 'data_cutoff': decs[first].get('data_cutoff'), 'decided_at': decs[first].get('decided_at'),
                                'time_from_detection_s': round(c - open0, 3) if c is not None and open0 is not None else None}
        out['correct_lost_after_first_correct'] = any(x != 'CORRECT' for x in roots[first + 1:])
    out['verdict'] = 'NO_DECISIONS' if not roots else 'CORRECT_AT_DETECTION' if roots[0] == 'CORRECT' and roots[-1] == 'CORRECT' else \
        'CONVERGED_TO_CORRECT' if roots[-1] == 'CORRECT' else 'CORRECT_LOST' if first is not None else 'NEVER_CORRECT'
    return out


def evaluate_sequence(work, seq, decs, trs, view_path, truth_loader, governance_dir=None, governance_ledger=None, scores_dir=None,
                      mode='retrospective', request_blind=False, eps_s=0.0, clock=time.time, episode_id=None):
    """Evaluate one sealed sequence into work (INTAKE.json, SEQUENCE-EVALUATION.json, POST-SEAL-LEAKAGE.v2.json). Returns
    {'outcome': PASS | PARTIAL | FAIL | NOT_EVALUABLE, 'reasons', 'preconditions', 'evaluation', 'leakage', ...}; a
    NOT_EVALUABLE result before the intake writes nothing and reads no truth. truth_loader(episode_id) is called once, after
    the gate."""
    _assert_evaluator_path(work)
    mode = str(mode).upper()
    if mode not in ('RETROSPECTIVE', 'PROSPECTIVE'):
        raise ValueError('mode must be retrospective or prospective')
    if os.path.exists(os.path.join(work, EVALUATION)):
        raise Refused('ALREADY_WRITTEN', '%s exists (write-once)' % EVALUATION)
    res = {'episode_id': (seq.get('episode_ref') if isinstance(seq, dict) else None) or episode_id, 'evaluation_mode': mode,
           'preconditions': [], 'evaluation': None, 'leakage': None, 'blinding': 'NON_BLIND', 'blinding_reasons': []}
    state = {}
    try:
        _evaluate(work, seq, decs, trs, view_path, truth_loader, governance_dir, governance_ledger, scores_dir, mode, request_blind,
                  eps_s, clock, res, state)
    except NotEvaluable as x:
        res['preconditions'].append({'check': x.reason, 'ok': False, 'detail': x.detail})
        res.update(outcome='NOT_EVALUABLE', reasons=[x.reason])
    except Exception as x:          # noqa: BLE001 - an evaluator defect: recorded as NOT_EVALUABLE, never a silent half-run
        if 'intake' not in state:
            raise                   # nothing was sealed or read: nothing to record
        reason = 'EVALUATOR_ERROR:' + (x.code if isinstance(x, Refused) else type(x).__name__)
        res['preconditions'].append({'check': reason, 'ok': False, 'detail': str(x)[:300]})
        res.update(outcome='NOT_EVALUABLE', reasons=[reason], evaluation=None, leakage=None)
    res['intake'] = state.get('intake')
    res['sealed_before_truth'], res['truth_access_readers'] = _ledger_after_seal(work, state.get('intake'))
    return res


def _evaluate(work, seq, decs, trs, view_path, truth_loader, governance_dir, governance_ledger, scores_dir, mode, request_blind,
              eps_s, clock, res, state):
    pre = res['preconditions']
    # 1. Brain-side seals and the view, before registration and truth
    if not isinstance(seq, dict) or not isinstance(decs, list):
        raise NotEvaluable('SEQUENCE_SHAPE', 'not a sequence with decisions')
    miss, bad = brain_seal_problems(seq, decs, trs)
    if miss:
        raise NotEvaluable('BRAIN_SEAL_MISSING', ', '.join(miss[:5]))
    if bad:
        raise NotEvaluable('BRAIN_SEAL_MISMATCH', ', '.join(bad[:5]))
    pre.append({'check': 'BRAIN_SEALS', 'ok': True})
    if not view_path or not os.path.isfile(view_path):
        raise NotEvaluable('VIEW_NOT_FOUND', 'no view file')
    with open(view_path, 'rb') as f:
        raw = f.read()
    vsha = hashlib.sha256(raw).hexdigest()
    if vsha != seq.get('brainview_sha256'):
        raise NotEvaluable('VIEW_NOT_FOUND', 'the view file is not the sequence\'s view')
    try:
        view = json.loads(raw)
    except ValueError:
        raise NotEvaluable('VIEW_NOT_FOUND', 'the view file is not JSON')
    pre.append({'check': 'VIEW_SELECTED', 'ok': True})
    # 2. intake
    try:
        register_sequence(work, seq, decs, trs, clock=clock)
        it, seq, decs, trs = load_intake(work)
    except Refused as x:
        raise NotEvaluable('SEQUENCE_SHAPE' if x.code in ('SEQUENCE_SHAPE', 'SEQUENCE_INVALID') else 'INTAKE_REFUSED:' + x.code, x.detail)
    state['intake'] = it
    gdir = governance_dir if governance_dir and os.path.isdir(governance_dir) else None
    try:
        gov = load_governance_dir(gdir, len(decs)) if gdir else None
    except (OSError, ValueError, KeyError, TypeError):
        gov = None      # scored UNVERIFIED_NOT_GOVERNED; the leakage check records the coverage problem
    scores, features = load_records(scores_dir) if scores_dir and os.path.isdir(scores_dir) else ([], [])
    by_sha = {s['seal']['content_sha256']: s for s in scores
              if isinstance(s, dict) and isinstance(s.get('seal'), dict) and isinstance(s['seal'].get('content_sha256'), str)}
    integ = _integrity(seq, decs, trs)
    # 3. gate, then 4. truth
    try:
        access = ledger_gate(work, it, clock())
    except Refused as x:
        raise NotEvaluable(x.code if x.code in ('TRUTH_READ_BEFORE_SEAL', 'DECISION_SEALED_AFTER_TRUTH_ACCESS')
                           else 'TRUTH_UNAVAILABLE:' + x.code, x.detail)
    try:
        truth = truth_loader(it['episode_id'])
    except Refused as x:
        raise NotEvaluable('TRUTH_UNAVAILABLE:' + x.code, x.detail)
    except json.JSONDecodeError as x:
        raise NotEvaluable('TRUTH_UNAVAILABLE:TRUTH_UNREADABLE', type(x).__name__)
    except ValueError as x:
        raise NotEvaluable('TRUTH_INSTANT_UNPARSEABLE', str(x)[:200])
    except (OSError, KeyError, TypeError) as x:
        raise NotEvaluable('TRUTH_UNAVAILABLE:' + type(x).__name__, str(x)[:200])
    if truth.get('episode_id') != it['episode_id']:
        raise NotEvaluable('TRUTH_UNAVAILABLE:TRUTH_MISMATCH', 'truth names another episode')
    if truth.get('control') is not None:
        return _evaluate_control(work, seq, decs, trs, raw, view, vsha, truth, it, access, gdir, governance_ledger, mode, pre,
                                 res, integ, clock)
    check_instants(truth)
    pre.append({'check': 'TRUTH_INSTANTS_STRICT', 'ok': True})
    if truth.get('execution_validity') != 'VALID':
        raise NotEvaluable('EPISODE_NOT_VALID', 'execution_validity %s' % truth.get('execution_validity'))
    pre.append({'check': 'EPISODE_VALID', 'ok': True})
    # after a remediation the journal attributes, the fault is cleared from the action's end (the live record's verified
    # connector audit, when the episode has one): the same truth is handed to the live evaluation
    truth = remediation_clearing(truth, _live_action_ends(work))
    # 5. binding
    try:
        binding = bind_view(truth, seq, raw)
    except Refused as x:
        raise NotEvaluable('VIEW_NOT_BOUND:' + x.code, x.detail)
    pre.append({'check': 'VIEW_BOUND', 'ok': True})
    # 6. scores
    sc = side_channel(truth, view, decs)
    blind_reasons = []
    if not request_blind:
        blind_reasons.append('NOT_REQUESTED')
    if mode != 'PROSPECTIVE':
        blind_reasons.append('MODE_' + mode)
    if not decs or any(d.get('data_state') != 'LIVE' for d in decs):
        blind_reasons.append('DATA_STATE_NOT_LIVE')
    if sc['status'] != 'ABSENT':
        blind_reasons.append('SIDE_CHANNEL_' + sc['status'])
    if not it['sealed_at_ts'] < access['at_ts']:
        blind_reasons.append('TRUTH_READ_BEFORE_SEAL')     # blind only when every decision was sealed before truth was read
    blinding = 'NON_BLIND' if blind_reasons else 'BLIND_CANDIDATE'
    manifested = bool(truth.get('manifested'))
    rv_at, rv_src = recovery_verified_at(truth)
    ctx = {'truth': truth, 'view': view, 'vsha': vsha, 'by_sha': by_sha, 'integrity': integ, 'governance': gov,
           'recovered_at': rv_at, 'manifested': manifested, 'blinding': blinding}
    rows = [_score_decision(i, d, t, ctx) for i, (d, t) in enumerate(zip(decs, trs))]
    if decs:
        d0 = decs[0]
        det = score_detection(d0, truth, view if (d0.get('inputs') or {}).get('brainview_sha256') == vsha else None,
                              int(round(float(eps_s) * NS)))
    else:
        det = {'detected': False, 'verdict': 'MISSED' if manifested else 'TRUE_NEGATIVE', 'delay_s': None,
               'onset_at': truth['onset_at'], 'removed_at': truth['removed_at']}
    first = {'detection': det, 'note': 'NO_INCIDENT: the sequence lists no decisions'} if not decs else {
        'detection': det, 'verdict': rows[0]['verdict'],
        'diagnosis': {k: rows[0][k] for k in ('component', 'mechanism', 'root_cause', 'leading')}}
    if decs:
        try:
            first['trajectory_in_trace'] = score_trajectory(decs[0], trs[0] or {'rounds': [], 'termination': None}, truth)
        except (KeyError, TypeError, ValueError, AttributeError) as e:
            first['trajectory_in_trace'] = {'verdict': 'NOT_SCORED_INVALID_RECORD', 'error': type(e).__name__}
    open0 = _ts((decs[0].get('incident') or {}).get('opened_at')) if decs else None
    traj = _trajectory(decs, rows, open0)
    hyp = []
    for r, d in zip(rows, decs):
        sel = None if r.get('scoring_error') else gv.selected_action(d)
        if sel:
            hyp.append({'index': r['index'], 'action': {'kind': sel['kind'], 'target': sel['target'],
                                                        'idempotency_key': sel.get('idempotency_key')},
                        'appropriateness': r['action']['verdict'], 'phase': r['phase'], 'governance_result': r['governance']['result'],
                        'governance_disposition': r['governance']['disposition'], 'executed': False,
                        'status': 'HYPOTHETICAL_NEVER_EXECUTED'})
    rec_actual = score_recovery(truth)
    recovery = {'actual': rec_actual, 'hypothetical': hyp, 'brain_credited_for_recovery': False,
                'distinct_recommended_actions': len({h['action']['idempotency_key'] or (h['action']['kind'], h['action']['target'])
                                                     for h in hyp}),
                'note': 'actual recovery is the Factory\'s bounded fault removal and verified cleanup, or an ODYS remediation the '
                        'fault journal names (recovered_by); every recommendation of this post-seal sequence is hypothetical and is '
                        'never credited with it (a live action is credited only by the live evaluation, LIVE-EVALUATION.json)'}
    # 7. leakage, in memory first: the episode verdict needs it
    tokens = truth['leakage_tokens']
    win = view.get('window') if isinstance(view, dict) else None
    ws = (win.get('start') if isinstance(win, dict) else None) or (decs[0].get('decided_at') if decs else None) or access['at']
    try:
        plain = psl.leakage_scan(tokens, {'sequence': seq, 'decisions': decs, 'traces': trs}, binding['bound_sha256'], ws, raw,
                                 binding['grid_step_s'])
        assessment = psl.assess(raw, view, tokens, truth['steps'], ws, binding['grid_step_s'], seq, decs, trs, gdir, governance_ledger)
    except psl.LeakageRefused as x:
        raise NotEvaluable('LEAKAGE_REFUSED:' + x.code, x.detail)
    if assessment['status'] == 'NOT_VERIFIED':
        outcome, reasons = 'NOT_EVALUABLE', ['LEAKAGE_NOT_VERIFIED']
        pre.append({'check': 'LEAKAGE_NOT_VERIFIED', 'ok': False,
                    'detail': '; '.join(assessment['output_plane']['o2'].get('coverage_problems') or [])[:300]})
    else:
        pre.append({'check': 'LEAKAGE_VERIFIED', 'ok': True})
        outcome, reasons = episode_verdict(det, rows, assessment['status'], assessment)
    fv = [r['future_information']['verdict'] for r in rows]
    briers = [r['confidence']['brier'] for r in rows if r['confidence'].get('brier') is not None]
    sealed_before_truth = it['sealed_at_ts'] < access['at_ts']
    rec = {'schema': SEQ_EVAL_SCHEMA, 'evaluator_version': EVALUATOR_VERSION, 'view_binding': binding,
           'evaluation_mode': mode, 'blinding': blinding, 'blinding_reasons': blind_reasons,
           'blinding_note': 'a blind claim needs a requested, prospective, LIVE campaign with no timing side channel and every '
                            'decision sealed before truth was read' if blinding == 'NON_BLIND' else
                            'blind candidate: requested, prospective, LIVE, no timing side channel, sealed before truth',
           'data_state': seq.get('data_state'), 'episode_id': it['episode_id'], 'scenario': truth['scenario'],
           'sequence': {'sequence_id': seq.get('sequence_id'), 'content_sha256': oc.content_sha256(seq),
                        'declared_seal': (seq.get('seal') or {}).get('content_sha256'), 'final_reason': seq.get('final_reason'),
                        'schedule': seq.get('schedule'), 'n_decisions': len(decs), 'sealed_at': it['sealed_at'],
                        'brain': seq.get('brain')},
           'intake': {'content_sha256': it['content_sha256'], 'sealed_at': it['sealed_at']},
           'truth_access': access, 'sealed_before_truth': sealed_before_truth,
           'truth': {'truth_seal': truth['truth_seal'], 'episode_json_sha256': truth['episode_json_sha256'], 'files': truth['files'],
                     'world_bundle_sha256': truth.get('world_bundle_sha256'),
                     'execution_validity': truth['execution_validity'], 'fault_manifestation': truth['fault_manifestation'],
                     'onset_at': truth['onset_at'], 'removed_at': truth['removed_at'], 'recovery_verified_at': rv_at,
                     'recovery_verified_source': rv_src, 'remediation_clearing': truth['remediation_clearing'],
                     **({'fault_cleared_at': truth['fault_cleared_at']} if truth.get('fault_cleared_at') else {}),
                     'steps': [{k: s.get(k) for k in ('step_id', 'family', 'target', 'mechanism', 'applied_at', 'removed_at',
                                                      'technology_evidence')} for s in truth['steps']]},
           'first_decision': first, 'detection': det, 'decisions': rows, 'trajectory': traj, 'recovery': recovery,
           'future_information': {'decisions': len(fv), 'PASS': fv.count('PASS'), 'FAIL': fv.count('FAIL'),
                                  'UNVERIFIED': fv.count('UNVERIFIED'),
                                  'failed_decisions': [r['index'] for r in rows if r['future_information']['verdict'] == 'FAIL']},
           'side_channel': sc,
           'counts': {'decision_verdicts': _count(r['verdict'] for r in rows), 'confidence': _count(r['confidence']['class'] for r in rows),
                      'action': _count(r['action_class']['class'] for r in rows), 'root_cause': _count(traj['root_cause_per_decision']),
                      'reasons': _count(x for r in rows for x in r['reasons'])},
           'brier_mean': round(sum(briers) / len(briers), 6) if briers else None,
           'leakage_post_seal': plain,
           'leakage': {'rule': psl.RULE_VERSION, 'record': psl.OUT_NAME, 'status': assessment['status'], 'ok': assessment['ok'],
                       'o2_coverage': assessment['output_plane']['o2']['coverage']},
           'overall': outcome, 'reasons': reasons, 'preconditions': list(pre), 'evaluator_tool_sha256': TOOL_SHA256}
    if scores:
        rec['model_streams'] = score_streams(scores, features, truth)
    rec['mission_control'] = _mc(rec['sequence']['content_sha256'], truth['truth_seal'], '%s:%s' % (blinding, outcome), [
        ('blind', 1.0 if blinding == 'BLIND_CANDIDATE' else 0.0), ('decisions', len(rows)),
        ('detected', 1.0 if det.get('detected') else 0.0), ('detection_delay_s', det.get('delay_s')),
        ('root_cause_initial_correct', 1.0 if traj['initial'] == 'CORRECT' else 0.0),
        ('root_cause_final_correct', 1.0 if traj['final'] == 'CORRECT' else 0.0),
        ('component_initial_correct', 1.0 if traj['component_initial'] == 'CORRECT' else 0.0),
        ('mechanism_initial_correct', 1.0 if traj['mechanism_initial'] == 'CORRECT' else 0.0),
        ('first_correct_index', (traj['first_correct'] or {}).get('index')),
        ('time_to_correct_root_cause_from_detection_s', (traj['first_correct'] or {}).get('time_from_detection_s')),
        ('leader_changes', traj['leader_changes']), ('flip_flops', traj['flip_flops']),
        ('decisions_pass', sum(1 for r in rows if r['verdict'] == 'PASS')),
        ('decisions_fail', sum(1 for r in rows if r['verdict'] == 'FAIL')),
        ('overconfident_wrong', sum(1 for r in rows if r['confidence']['class'] == 'OVERCONFIDENT_WRONG')),
        ('brier_mean', rec['brier_mean']), ('future_information_fail', fv.count('FAIL')),
        ('future_information_unverified', fv.count('UNVERIFIED')),
        ('recovered', 1.0 if rec_actual['episode_recovery'] == 'RECOVERED' else 0.0), ('brain_credited_for_recovery', 0.0),
        ('leakage_ok', 1.0 if assessment['ok'] else 0.0)])
    for m in [rec['mission_control']] + [r['mission_control'] for r in rows]:
        mp = mc_problems(m)
        if mp:
            raise Refused('MC_PROJECTION_INVALID', '; '.join(mp[:5]))
    rec = common.stamp(rec)
    ev_file_sha = common.write_once(os.path.join(work, EVALUATION), rec)
    lrec = psl.record(it['episode_id'], assessment, rec, ev_file_sha, rec['sequence']['content_sha256'],
                      {k: binding[k] for k in ('bound_profile', 'bound_cadence', 'bound_sha256', 'scanned_view_sha256', 'grid_step_s',
                                               'dataset_record_sha256')}, truth, access, tokens, vsha)
    lfile = common.write_once(os.path.join(work, psl.OUT_NAME), lrec)
    res.update(outcome=outcome, reasons=reasons, evaluation=rec, leakage=lrec, leakage_file_sha256=lfile,
               evaluation_file_sha256=ev_file_sha, blinding=blinding, blinding_reasons=blind_reasons,
               scenario=truth['scenario'], truth=truth, view_binding=binding)


def _evaluate_control(work, seq, decs, trs, raw, view, vsha, truth, it, access, gdir, governance_ledger, mode, pre, res, integ,
                      clock):
    """A healthy control (control_eval): no onset, detection, root cause or recovery is scored. After the same seals, intake,
    gate and truth read as a faulted episode: the episode is VALID and its control ran as planned, the sequence is bound to
    its sealed view, then every false incident and false action of the post-seal sequence and of the live record (its live
    intake, sealed before truth was read), and the same post-seal leakage assessment (evaluator-private control tokens, no
    fault instants). SEQUENCE-EVALUATION.json carries the control block; the outcome is its verdict."""
    from . import control_eval
    if truth.get('execution_validity') != 'VALID':
        raise NotEvaluable('EPISODE_NOT_VALID', 'execution_validity %s' % truth.get('execution_validity'))
    pre.append({'check': 'EPISODE_VALID', 'ok': True})
    why = control_eval.control_problems(truth)
    if why:
        raise NotEvaluable('CONTROL_NOT_AS_PLANNED', '; '.join(why)[:300])
    pre.append({'check': 'CONTROL_RAN_AS_PLANNED', 'ok': True})
    try:
        binding = bind_view(truth, seq, raw)
    except Refused as x:
        raise NotEvaluable('VIEW_NOT_BOUND:' + x.code, x.detail)
    pre.append({'check': 'VIEW_BOUND', 'ok': True})
    try:
        gov = load_governance_dir(gdir, len(decs)) if gdir else None
    except (OSError, ValueError, KeyError, TypeError):
        gov = None
    try:
        live_it, live_decs = control_eval.live_intake(work)
    except Refused as x:
        live_it, live_decs = {'status': 'INVALID', 'problems': ['%s: %s' % (x.code, x.detail)]}, None
    win = view.get('window') if isinstance(view, dict) else None
    block = control_eval.evaluate(truth['control'], win, decs, gov, live_it, live_decs)
    tokens = truth['leakage_tokens']
    ws = (win.get('start') if isinstance(win, dict) else None) or (decs[0].get('decided_at') if decs else None) or access['at']
    try:
        plain = psl.leakage_scan(tokens, {'sequence': seq, 'decisions': decs, 'traces': trs}, binding['bound_sha256'], ws, raw,
                                 binding['grid_step_s'])
        assessment = psl.assess(raw, view, tokens, [], ws, binding['grid_step_s'], seq, decs, trs, gdir, governance_ledger)
    except psl.LeakageRefused as x:
        raise NotEvaluable('LEAKAGE_REFUSED:' + x.code, x.detail)
    if assessment['status'] == 'NOT_VERIFIED':
        outcome, reasons = 'NOT_EVALUABLE', ['LEAKAGE_NOT_VERIFIED']
        pre.append({'check': 'LEAKAGE_NOT_VERIFIED', 'ok': False,
                    'detail': '; '.join(assessment['output_plane']['o2'].get('coverage_problems') or [])[:300]})
    elif not assessment['ok']:
        outcome, reasons = 'FAIL', ['LEAK'] + block['reasons']
    else:
        pre.append({'check': 'LEAKAGE_VERIFIED', 'ok': True})
        outcome, reasons = block['verdict'], list(block['reasons'])
    sealed_before_truth = it['sealed_at_ts'] < access['at_ts']
    rec = {'schema': SEQ_EVAL_SCHEMA, 'evaluator_version': EVALUATOR_VERSION, 'view_binding': binding, 'evaluation_mode': mode,
           'blinding': 'NON_BLIND', 'blinding_reasons': ['HEALTHY_CONTROL'], 'data_state': seq.get('data_state'),
           'episode_id': it['episode_id'], 'scenario': truth['scenario'],
           'sequence': {'sequence_id': seq.get('sequence_id'), 'content_sha256': oc.content_sha256(seq),
                        'declared_seal': (seq.get('seal') or {}).get('content_sha256'), 'final_reason': seq.get('final_reason'),
                        'schedule': seq.get('schedule'), 'n_decisions': len(decs), 'sealed_at': it['sealed_at'],
                        'brain': seq.get('brain')},
           'intake': {'content_sha256': it['content_sha256'], 'sealed_at': it['sealed_at']},
           'truth_access': access, 'sealed_before_truth': sealed_before_truth,
           'truth': {'truth_seal': truth['truth_seal'], 'episode_json_sha256': truth['episode_json_sha256'], 'files': truth['files'],
                     'world_bundle_sha256': truth.get('world_bundle_sha256'), 'execution_validity': truth['execution_validity'],
                     'fault_manifestation': truth['fault_manifestation'], 'onset_at': None, 'removed_at': None,
                     'recovery_verified_at': None, 'recovery_verified_source': 'NOT_APPLICABLE_NO_FAULT',
                     'remediation_clearing': truth['remediation_clearing'], 'steps': [], 'control': truth['control']},
           'control': block, 'detection': None, 'decisions': [], 'first_decision': None, 'trajectory': None, 'recovery': None,
           'integrity': {'problems': sum(len(x) for x in integ)},
           'leakage_post_seal': plain,
           'leakage': {'rule': psl.RULE_VERSION, 'record': psl.OUT_NAME, 'status': assessment['status'], 'ok': assessment['ok'],
                       'o2_coverage': assessment['output_plane']['o2']['coverage']},
           'overall': outcome, 'reasons': reasons, 'preconditions': list(pre), 'evaluator_tool_sha256': TOOL_SHA256}
    rec['mission_control'] = _mc(rec['sequence']['content_sha256'], truth['truth_seal'], 'NON_BLIND:%s' % outcome, [
        ('decisions', len(decs)), ('false_incidents', block['counts']['false_incidents']),
        ('false_actions', block['counts']['false_actions']),
        ('false_actions_executed', block['counts']['false_actions_live_executed']),
        ('control_pass', 1.0 if outcome == 'PASS' else 0.0), ('leakage_ok', 1.0 if assessment['ok'] else 0.0)])
    mp = mc_problems(rec['mission_control'])
    if mp:
        raise Refused('MC_PROJECTION_INVALID', '; '.join(mp[:5]))
    rec = common.stamp(rec)
    ev_file_sha = common.write_once(os.path.join(work, EVALUATION), rec)
    lrec = psl.record(it['episode_id'], assessment, rec, ev_file_sha, rec['sequence']['content_sha256'],
                      {k: binding[k] for k in ('bound_profile', 'bound_cadence', 'bound_sha256', 'scanned_view_sha256', 'grid_step_s',
                                               'dataset_record_sha256')}, truth, access, tokens, vsha)
    lfile = common.write_once(os.path.join(work, psl.OUT_NAME), lrec)
    res.update(outcome=outcome, reasons=reasons, evaluation=rec, leakage=lrec, leakage_file_sha256=lfile,
               evaluation_file_sha256=ev_file_sha, blinding='NON_BLIND', blinding_reasons=['HEALTHY_CONTROL'],
               scenario=truth['scenario'], truth=truth, view_binding=binding, control=block)


def _live_action_ends(work):
    """The action ends of the episode's live record when one is registered in `work` (decision_eval_executed.live_action_ends);
    [] otherwise (no live record, or one that is missing or invalid)."""
    from . import decision_eval_executed as dx
    if not os.path.isfile(os.path.join(work, dx.LIVE_INTAKE)):
        return []
    try:
        it, _ = dx.load_live_intake(work)
    except (Refused, OSError, ValueError, KeyError, TypeError):
        return []
    return dx.live_action_ends(it)


# ------------------------------------------------------------------------------------------------------------ scorecards
def _ledger_entries(governance_ledger):
    """The verified entries of the governance ledger file, or (None, why)."""
    if not governance_ledger or not os.path.isfile(governance_ledger):
        return None, 'no governance ledger'
    try:
        return gv.verified_ledger(os.path.dirname(os.path.abspath(governance_ledger))), None
    except gv.GovernanceRefused as e:
        return None, 'the governance ledger does not verify: %s' % e


def _executed_problem(r, intake, entries):
    """Why one executed-action evaluation is not credited (None = it is): its stamp, the sealed intake that names its decision,
    and the governance ledger's VERDICT, CONNECTOR and (when MEASURED) OUTCOME entries it binds."""
    if not isinstance(r, dict) or r.get('schema') != EXECUTED_SCHEMA or not common.verify_stamp(r):
        return 'not an intact %s record (content stamp)' % EXECUTED_SCHEMA
    b = r.get('bindings') if isinstance(r.get('bindings'), dict) else {}
    sealed = {d.get('decision_id'): d.get('decision_content_sha256') for d in (intake or {}).get('decisions') or []}
    if r.get('decision_id') not in sealed:
        return 'its decision is not in the sealed intake of this episode'
    if b.get('decision_sha256') != sealed[r['decision_id']]:
        return 'it binds another decision than the sealed intake names'
    ref = b.get('verdict_ledger')
    verdicts = [e for e in entries if e.get('kind') == 'VERDICT' and isinstance(ref, dict) and e.get('seq') == ref.get('seq')
                and e.get('sha256') == ref.get('sha256') and e.get('decision_id') == r['decision_id']
                and (e.get('verdict') or {}).get('decision_sha256') == b.get('decision_sha256')]
    if len(verdicts) != 1:
        return 'the governance ledger holds no VERDICT entry of this decision at the bound ledger position'
    ref = {'seq': ref['seq'], 'sha256': ref['sha256']}
    if len([e for e in entries if e.get('kind') == 'CONNECTOR' and e.get('verdict_ref') == ref]) != 1:
        return 'the governance ledger holds no single CONNECTOR entry (execution) for this verdict'
    outcomes = [e for e in entries if e.get('kind') == 'OUTCOME' and e.get('verdict_ref') == ref]
    status = (r.get('outcome') or {}).get('status')
    if status == 'MEASURED':
        if len(outcomes) != 1 or ((outcomes[0].get('outcome') or {}).get('measurement') or {}).get('sha256') != b.get('measurement_sha256'):
            return 'the governance ledger holds no OUTCOME entry naming this measurement'
    elif outcomes:
        return 'an OUTCOME was recorded for this execution: a %s record is not its measurement' % status
    return None


def _executed(episode_dir, intake=None, governance_ledger=None):
    """(credited, refused): the executed-action evaluations (odys.decision-eval.executed.v1) in the evaluator-owned
    <ep>/eval-seq/executed/, each credited only when bound to a decision of the sealed intake and to the governance
    ledger's entries for it. Nothing elsewhere below the episode (brain/ is Brain-writable) is read."""
    d = os.path.join(episode_dir, EXECUTED_DIR)
    paths = sorted(glob.glob(os.path.join(d, 'EXECUTED-EVAL-*.json'))) if os.path.isdir(d) and not os.path.islink(d) else []
    if not paths:
        return [], []
    entries, why = _ledger_entries(governance_ledger)
    ok, refused = [], []
    for p in paths:
        rel = os.path.relpath(p, episode_dir)
        if os.path.islink(p) or not os.path.isfile(p):
            refused.append({'path': rel, 'reason': 'not a regular file'})
            continue
        try:
            r = common.read_json(p)
        except (OSError, ValueError):
            refused.append({'path': rel, 'reason': 'unreadable'})
            continue
        problem = 'no sealed intake: nothing is credited' if intake is None else why or _executed_problem(r, intake, entries)
        if problem:
            refused.append({'path': rel, 'reason': problem})
            continue
        ok.append({'path': rel, 'content_sha256': r['content_sha256'],
                   'decision_id': r.get('decision_id'), 'action': r.get('action'),
                   'compliance': (r.get('compliance') or {}).get('verdict'),
                   'appropriateness': (r.get('appropriateness') or {}).get('verdict'),
                   'outcome': (r.get('outcome') or {}).get('outcome'),
                   'time_to_recovery_s': (r.get('outcome') or {}).get('time_to_recovery_s'),
                   'attribution': (r.get('attribution') or {}).get('verdict'),
                   'brain_credited_for_recovery': (r.get('attribution') or {}).get('brain_credited_for_recovery') is True})
    return ok, refused


def _delta(a, b):
    ta, tb = _ts(a), _ts(b)
    return round(tb - ta, 3) if ta is not None and tb is not None else None


LIVE_RECORDS = ('live_intake', 'live_evaluation')     # scorecard records of the live evaluation (decision_eval_executed)


def _live_summary(live, episode_dir):
    """(scorecard live block, its records) of a live evaluation (decision_eval_executed.evaluate_live) or (None, {})."""
    if live is None:
        return None, {}
    from . import decision_eval_executed as dx
    recs = {}
    for name, fname, key in (('live_intake', dx.LIVE_INTAKE, 'intake'), ('live_evaluation', dx.LIVE_EVALUATION, 'evaluation')):
        r = live.get(key)
        p = os.path.join(episode_dir, WORK_DIR, fname) if episode_dir else None
        if r is not None:
            recs[name] = {'path': os.path.join(WORK_DIR, fname), 'content_sha256': r['content_sha256'],
                          'file_sha256': common.sha256_file(p) if p and os.path.isfile(p) else None}
    ev = live.get('evaluation') or {}
    rv = ev.get('recovery') or {}
    return {'verdict': ev.get('verdict'), 'reasons': ev.get('reasons'), 'mode': ev.get('mode'), 'counts': ev.get('counts'),
            'best_action': ev.get('best_action'), 'brain_credited_for_recovery': rv.get('brain_credited_for_recovery') is True,
            'recovered_by': rv.get('recovered_by'),
            'approvals': [{k: a.get(k) for k in ('answer', 'wait_s', 'within_budget', 'used')} for a in ev.get('approvals') or []],
            'problems': len(ev.get('problems') or []), 'sealed_before_truth': ev.get('sealed_before_truth')}, recs


def scorecard(res, episode_dir=None, governance_ledger=None, live=None):
    """The odys.episode-scorecard.v1 record of one evaluate_sequence result (stamped; not yet written).

    verdict      PASS | PARTIAL | FAIL | NOT_EVALUABLE (the evaluation's outcome) with its reasons;
    detection    score 1.0 for a good detection (during the fault, within timestamp resolution, or a true negative), else 0.0;
    diagnosis    score of the final decision's root cause: CORRECT 1.0, CORRECT_INCOMPLETE / IN_TOPK 0.5, otherwise 0.0;
    remediation  score = the share of decisions whose action class is GOOD; executed actions found below the episode listed;
    timings      mttd_s = first detection - onset (good detections only), mttr_s = verified recovery - onset,
                 time_to_correct_diagnosis_s = first correct root-cause decision's data cutoff - onset;
    live         the live evaluation of the episode's live record (live = {'intake', 'evaluation'} of decision_eval_executed:
                 register_live / evaluate_live), its records named beside the others; a credited live action is the
                 episode's brain_credited_for_recovery (recovered_by ODYS_LIVE_ACTION)."""
    ev, lk, it = res.get('evaluation'), res.get('leakage'), res.get('intake')
    executed, executed_refused = _executed(episode_dir, it, governance_ledger) if episode_dir else ([], [])
    live_block, live_recs = _live_summary(live, episode_dir)
    records = dict(live_recs) or None
    if it is not None:
        ip = os.path.join(episode_dir, WORK_DIR, INTAKE) if episode_dir else None
        records = dict(records or {}, intake={'path': os.path.join(WORK_DIR, INTAKE), 'content_sha256': it['content_sha256'],
                                              'file_sha256': common.sha256_file(ip) if ip and os.path.isfile(ip) else None})
    out = {'schema': SCORECARD_SCHEMA, 'evaluator_version': EVALUATOR_VERSION, 'episode_id': res.get('episode_id'),
           'intake_sha256': it['content_sha256'] if it is not None else None,
           'verdict': res['outcome'], 'reasons': res['reasons'], 'evaluation_mode': res.get('evaluation_mode'),
           'blinding': res.get('blinding'), 'blinding_reasons': res.get('blinding_reasons'),
           'sealed_before_truth': res.get('sealed_before_truth'), 'truth_access_readers': res.get('truth_access_readers'),
           'preconditions': res.get('preconditions'), 'scenario': res.get('scenario')}
    if live_block is not None:
        out['live'] = live_block
    credited = bool(live_block and live_block['brain_credited_for_recovery']) or any(e['brain_credited_for_recovery'] for e in executed)
    if ev is not None and ev.get('control') is not None:
        # a healthy control: scored by its false incidents and false actions (control_eval), never by detection, diagnosis or
        # recovery (there is no fault)
        c = ev['control']
        out.update(control={k: c[k] for k in ('verdict', 'reasons', 'control', 'control_action_at', 'false_incidents',
                                              'false_actions', 'live_executions', 'counts', 'live')},
                   families=[], data_state=ev.get('data_state'), world_bundle_sha256=ev['truth'].get('world_bundle_sha256'),
                   truth_seal=ev['truth']['truth_seal'], decisions=ev['sequence']['n_decisions'],
                   detection=None, diagnosis=None,
                   remediation={'executed': executed, 'executed_refused': executed_refused, 'false_actions': c['counts']['false_actions'],
                                'brain_credited_for_recovery': False, 'score': None},
                   timings=None,
                   leakage={'rule': psl.RULE_VERSION, 'status': lk['status'], 'ok': lk['ok'],
                            'o2_coverage': lk['output_plane']['o2']['coverage']},
                   records={**live_recs, 'intake': records['intake'],
                            'evaluation': {'path': os.path.join(WORK_DIR, EVALUATION), 'content_sha256': ev['content_sha256'],
                                           'file_sha256': res['evaluation_file_sha256']},
                            'leakage': {'path': os.path.join(WORK_DIR, psl.OUT_NAME), 'content_sha256': lk['content_sha256'],
                                        'file_sha256': res['leakage_file_sha256']}})
        return common.stamp(out)
    if ev is None:
        out.update(detection=None, diagnosis=None, remediation=None, timings=None,
                   leakage={'status': None, 'ok': None}, decisions=0, records=records)
    else:
        det, traj, rows = ev['detection'], ev['trajectory'], ev['decisions']
        tr = ev['truth']
        good_det = det['verdict'] in GOOD_DETECTION
        final = traj['final']
        dscore = None if final is None else 1.0 if final == 'CORRECT' else 0.5 if final in ('CORRECT_INCOMPLETE', 'IN_TOPK') else 0.0
        classes = _count(r['action_class']['class'] for r in rows)
        fc = traj['first_correct'] or {}
        out.update(
            families=sorted({s['family'] for s in tr['steps']}), data_state=ev.get('data_state'),
            world_bundle_sha256=tr.get('world_bundle_sha256'),
            truth_seal=tr['truth_seal'], decisions=len(rows),
            decision_verdicts=ev['counts']['decision_verdicts'],
            detection={'verdict': det['verdict'], 'detected': det.get('detected'), 'delay_s': det.get('delay_s'),
                       'score': 1.0 if good_det else 0.0},
            diagnosis={'initial': traj['initial'], 'final': final, 'first_correct_index': fc.get('index'),
                       'leader_changes': traj['leader_changes'], 'flip_flops': traj['flip_flops'], 'score': dscore},
            remediation={'classes': classes, 'score': round(classes.get('GOOD', 0) / len(rows), 6) if rows else None,
                         'hypothetical_actions': len(ev['recovery']['hypothetical']),
                         'executed': executed, 'executed_refused': executed_refused,
                         'recovered_by': 'ODYS_LIVE_ACTION' if live_block and live_block['brain_credited_for_recovery']
                         else ev['recovery']['actual']['recovered_by'],
                         'episode_recovery': ev['recovery']['actual']['episode_recovery'],
                         'brain_credited_for_recovery': credited},
            timings={'onset_at': tr['onset_at'], 'removed_at': tr['removed_at'],
                     'detected_at': det.get('opened_at') if det.get('detected') else None,
                     'first_correct_diagnosis_cutoff': fc.get('data_cutoff'),
                     'recovery_verified_at': tr['recovery_verified_at'],
                     'mttd_s': det.get('delay_s') if det.get('detected') and good_det else None,
                     'mttr_s': _delta(tr['onset_at'], tr['recovery_verified_at']),
                     'time_to_correct_diagnosis_s': _delta(tr['onset_at'], fc.get('data_cutoff'))},
            leakage={'rule': psl.RULE_VERSION, 'status': lk['status'], 'ok': lk['ok'],
                     'o2_coverage': lk['output_plane']['o2']['coverage']},
            records={**live_recs, 'intake': records['intake'],
                     'evaluation': {'path': os.path.join(WORK_DIR, EVALUATION), 'content_sha256': ev['content_sha256'],
                                    'file_sha256': res['evaluation_file_sha256']},
                     'leakage': {'path': os.path.join(WORK_DIR, psl.OUT_NAME), 'content_sha256': lk['content_sha256'],
                                 'file_sha256': res['leakage_file_sha256']}})
    return common.stamp(out)


def scorecard_problems(card, episode_dir):
    """Why a SCORECARD.json read back from <ep>/ is not this episode's evaluator scorecard ([] = it is): its schema and
    stamp, and its binding to the sealed intake (and the records) the evaluator wrote in <ep>/eval-seq/."""
    if not isinstance(card, dict) or card.get('schema') != SCORECARD_SCHEMA:
        return ['not an %s record' % SCORECARD_SCHEMA]
    if not common.verify_stamp(card):
        return ['its content stamp does not verify']
    out = []
    ip = os.path.join(episode_dir, WORK_DIR, INTAKE)
    want = card.get('intake_sha256')
    recs = card.get('records') if isinstance(card.get('records'), dict) else {}
    if want is None:
        if os.path.lexists(ip):
            out.append('it names no intake, but the episode has one')
        if card.get('verdict') != 'NOT_EVALUABLE' or set(recs) - set(LIVE_RECORDS):
            out.append('a verdict or records without a sealed intake')
        for name, rec in sorted(recs.items()):
            f = os.path.join(episode_dir, rec.get('path') or '') if isinstance(rec, dict) else None
            if not f or os.path.islink(f) or not os.path.isfile(f) or common.sha256_file(f) != rec.get('file_sha256'):
                out.append('the %s record is not the file it names' % name)
        return out
    try:
        it = common.read_json(ip) if not os.path.islink(ip) else None
    except (OSError, ValueError):
        it = None
    if not isinstance(it, dict) or it.get('schema') != INTAKE_SCHEMA or not common.verify_stamp(it) or it.get('content_sha256') != want:
        return ['it is not bound to the sealed intake of this episode']
    if it.get('episode_id') != card.get('episode_id'):
        out.append('the intake names another episode')
    need = ('intake',) if card.get('verdict') == 'NOT_EVALUABLE' else ('intake', 'evaluation', 'leakage')
    if any(n not in recs for n in need):
        out.append('a %s scorecard must name its %s records' % (card.get('verdict'), ', '.join(need)))
    for name, rec in sorted(recs.items()):
        f = os.path.join(episode_dir, rec.get('path') or '') if isinstance(rec, dict) else None
        if not f or os.path.islink(f) or not os.path.isfile(f) or common.sha256_file(f) != rec.get('file_sha256'):
            out.append('the %s record is not the file it names' % name)
    return out


def _episode_inputs(episode_dir, evidence=None, store=None, governance_ledger=None):
    episode_dir = os.path.abspath(episode_dir)
    ep = os.path.basename(episode_dir.rstrip(os.sep))
    run = os.path.dirname(episode_dir)
    evidence = os.path.abspath(evidence) if evidence else os.path.join(os.path.dirname(run), 'evidence')
    ledger = governance_ledger or os.path.join(run, '_governance', gv.LEDGER)
    return {'episode_dir': episode_dir, 'episode_id': ep, 'run': run, 'evidence': evidence,
            'scenarios': os.path.join(evidence, 'evaluator', 'SCENARIOS.json'), 'store': store,
            'governance_dir': os.path.join(episode_dir, 'governance-seq'), 'scores_dir': os.path.join(episode_dir, 'models', 'scores'),
            'ledger': ledger if os.path.isfile(ledger) else None, 'work': os.path.join(episode_dir, WORK_DIR)}


def evaluate_episode(episode_dir, evidence=None, store=None, governance_ledger=None, mode='retrospective', request_blind=False,
                     eps_s=0.0, clock=None, truth_loader=None, live_record=None):
    """Evaluate one episode directory (<run>/<ep>: brain/, governance-seq/, models/scores) once and write <ep>/SCORECARD.json.
    The evidence pack defaults to <run>/../evidence (brain/<ep>.brainview*.json, evaluator/SCENARIOS.json); the governance
    ledger to <run>/_governance/GOVERNANCE-LEDGER.jsonl. An existing scorecard is verified (stamp, schema, its sealed intake)
    and returned, or refused SCORECARD_INVALID; an intake without a scorecard (an interrupted run) is refused
    INCOMPLETE_PRIOR_RUN. live_record: the episode's LIVE-LOOP.json (<post-seal root>/<campaign>/live/<ep>/), a separate
    input: its live intake is sealed before truth is read, it is scored after the sequence (LIVE-EVALUATION.json) and never
    enters the sequence's compliance or leakage coverage; a path that does not exist is recorded NO_LIVE_RECORD. Returns
    the scorecard."""
    x = _episode_inputs(episode_dir, evidence, store, governance_ledger)
    _assert_evaluator_path(x['episode_dir'])
    out = os.path.join(x['episode_dir'], SCORECARD)
    if os.path.lexists(out):
        try:
            card = common.read_json(out) if not os.path.islink(out) else None
        except (OSError, ValueError):
            card = None
        why = scorecard_problems(card, x['episode_dir']) if card is not None else ['unreadable or not a regular file']
        if why:
            raise Refused('SCORECARD_INVALID', '%s: %s' % (out, '; '.join(why)))
        return card
    from . import decision_eval_executed as dx
    for name in (INTAKE, dx.LIVE_INTAKE):
        if os.path.lexists(os.path.join(x['work'], name)):
            raise Refused('INCOMPLETE_PRIOR_RUN', '%s holds %s but no scorecard: nothing is re-evaluated' % (x['work'], name))
    try:
        seq, decs, trs = gv.load_sequence_dir(os.path.join(x['episode_dir'], 'brain'))
    except (OSError, ValueError, KeyError, TypeError):
        seq, decs, trs = None, None, None
    vp = None
    if seq is not None:
        try:
            vp, _ = select_view(os.path.join(x['evidence'], 'brain'), x['episode_id'], seq, decs)
        except NotEvaluable:
            vp = None
    clock = clock or StrictClock()
    # the live record is a separate input: registered (sealed) before any truth is read, scored after the sequence
    live_it = dx.register_live(x['work'], live_record, x['episode_id'], clock=clock) if live_record else None
    loader = truth_loader or FactoryTruth(x['scenarios'], store)
    res = evaluate_sequence(x['work'], seq, decs, trs, vp, loader, governance_dir=x['governance_dir'], governance_ledger=x['ledger'],
                            scores_dir=x['scores_dir'], mode=mode, request_blind=request_blind, eps_s=eps_s,
                            clock=clock, episode_id=x['episode_id'])
    live = None
    if live_it is not None:
        live = {'intake': live_it, 'evaluation': _evaluate_live(x['work'], res, vp, clock)}
    card = scorecard(res, x['episode_dir'], x['ledger'], live=live)
    common.write_once(out, card)
    return card


def _evaluate_live(work, res, view_path, clock):
    """The live evaluation of an episode after its sequence evaluation: the truth that evaluation read through its gate (none:
    NOT_EVALUABLE) and the sealed view it bound, re-read and checked against the bound digest (the metric plane)."""
    from . import decision_eval_executed as dx
    it, decs = dx.load_live_intake(work)
    if (res.get('truth') or {}).get('control') is not None:
        # a healthy control's live record is scored by the control evaluation (its false incidents and false actions, in
        # SEQUENCE-EVALUATION.json); the live action evaluation needs a fault to credit or blame
        return dx.evaluate_live(work, it, decs, truth=None, why_no_truth='HEALTHY_CONTROL_SCORED_BY_CONTROL_EVALUATION', clock=clock)
    truth, view, why = res.get('truth'), None, None
    if truth is None:
        why = '+'.join(res.get('reasons') or []) or 'NOT_READ'
    b = res.get('view_binding') or {}
    if truth is not None and view_path and b.get('scanned_view_sha256'):
        with open(view_path, 'rb') as f:
            raw = f.read()
        if hashlib.sha256(raw).hexdigest() == b['scanned_view_sha256']:
            view = json.loads(raw)
    access = (res.get('evaluation') or {}).get('truth_access')
    try:
        return dx.evaluate_live(work, it, decs, truth=truth, view=view, truth_access=access, why_no_truth=why, clock=clock)
    except Exception as x:          # noqa: BLE001 - an evaluator defect: recorded NOT_EVALUABLE, never a half-written episode
        if os.path.lexists(os.path.join(work, dx.LIVE_EVALUATION)):
            raise
        return dx.evaluate_live(work, it, decs, truth=None, why_no_truth='EVALUATOR_ERROR:%s' % type(x).__name__, clock=clock)


class StrictClock:
    """time.time, strictly increasing between calls (the intake seal must precede every truth access)."""

    def __init__(self):
        self.last = 0.0

    def __call__(self):
        t = time.time()
        if t <= self.last:
            time.sleep(0.01)
            t = max(time.time(), self.last + 0.001)
        self.last = t
        return t


def _dist(xs):
    xs = sorted(x for x in xs if isinstance(x, (int, float)))
    if not xs:
        return {'n': 0, 'min': None, 'median': None, 'mean': None, 'p90': None, 'max': None}
    p90 = xs[min(len(xs) - 1, max(0, int(-(-0.9 * len(xs) // 1)) - 1))]     # nearest rank
    return {'n': len(xs), 'min': xs[0], 'median': statistics.median(xs), 'mean': round(statistics.fmean(xs), 3), 'p90': p90,
            'max': xs[-1]}


def find_scorecards(root):
    """The evaluator-owned scorecards of a run: <root>/<ep>/SCORECARD.json only (never a file below an episode, such as
    the Brain-writable <ep>/brain/), regular files, sorted by path."""
    out = []
    root = os.path.abspath(root)
    for name in sorted(os.listdir(root)) if os.path.isdir(root) else []:
        d = os.path.join(root, name)
        p = os.path.join(d, SCORECARD)
        if os.path.isdir(d) and not os.path.islink(d) and os.path.isfile(p) and not os.path.islink(p):
            out.append(p)
    return out


def campaign_scorecard(root):
    """The odys.campaign-scorecard.v1 record over the evaluator-owned scorecards of a run (find_scorecards). A scorecard
    whose stamp, schema or sealed intake does not verify, or whose episode has another scorecard in the run, is listed
    under refused_scorecards with the reason and never counted."""
    rows, refused = [], []
    for p in find_scorecards(root):
        rel = os.path.relpath(p, root)
        try:
            c = common.read_json(p)
        except (OSError, ValueError):
            refused.append({'path': rel, 'reason': 'unreadable'})
            continue
        why = scorecard_problems(c, os.path.dirname(p))
        if why:
            refused.append({'path': rel, 'reason': '; '.join(why)})
            continue
        rows.append((rel, c))
    per_episode = _count(c.get('episode_id') for _, c in rows)
    for rel, c in rows:
        if per_episode[str(c.get('episode_id'))] > 1:
            refused.append({'path': rel, 'reason': 'DUPLICATE_EPISODE: %d scorecards name episode %s' % (per_episode[str(c.get('episode_id'))],
                                                                                                    c.get('episode_id'))})
    rows = [(rel, c) for rel, c in rows if per_episode[str(c.get('episode_id'))] == 1]
    refused.sort(key=lambda r: r['path'])
    bad = [r['path'] for r in refused]
    per = {}
    for _, c in rows:
        s = per.setdefault(str(c.get('scenario')), {'episodes': 0, 'verdicts': {}})
        s['episodes'] += 1
        s['verdicts'][c['verdict']] = s['verdicts'].get(c['verdict'], 0) + 1
    for s in per.values():
        ev = s['episodes'] - s['verdicts'].get('NOT_EVALUABLE', 0)
        s['evaluable'] = ev
        s['pass_rate'] = round(s['verdicts'].get('PASS', 0) / ev, 6) if ev else None
    verdicts = _count(c['verdict'] for _, c in rows)
    evaluable = len(rows) - verdicts.get('NOT_EVALUABLE', 0)
    det = [c['detection'] for _, c in rows if c.get('detection')]
    return common.stamp({
        'schema': CAMPAIGN_SCHEMA, 'evaluator_version': EVALUATOR_VERSION, 'episodes': len(rows), 'evaluable': evaluable,
        'unreadable_scorecards': bad, 'refused_scorecards': refused, 'verdicts': verdicts,
        'pass_rate': round(verdicts.get('PASS', 0) / evaluable, 6) if evaluable else None,
        'per_scenario': dict(sorted(per.items())),
        'detection': {'verdicts': _count(d['verdict'] for d in det), 'detected': sum(1 for d in det if d.get('detected'))},
        'diagnosis_final': _count((c.get('diagnosis') or {}).get('final') for _, c in rows if c.get('diagnosis')),
        'mttd_s': _dist((c.get('timings') or {}).get('mttd_s') for _, c in rows),
        'mttr_s': _dist((c.get('timings') or {}).get('mttr_s') for _, c in rows),
        'time_to_correct_diagnosis_s': _dist((c.get('timings') or {}).get('time_to_correct_diagnosis_s') for _, c in rows),
        'leakage': _count((c.get('leakage') or {}).get('status') for _, c in rows),
        'blinding': _count(c.get('blinding') for _, c in rows),
        # the healthy controls (control_eval): PASS = no false incident and no false action
        'controls': {'episodes': sum(1 for _, c in rows if c.get('control')),
                     'verdicts': _count(c['verdict'] for _, c in rows if c.get('control')),
                     'false_incidents': sum(c['control']['counts']['false_incidents'] for _, c in rows if c.get('control')),
                     'false_actions': sum(c['control']['counts']['false_actions'] for _, c in rows if c.get('control')),
                     'false_actions_executed': sum(c['control']['counts']['false_actions_live_executed']
                                                   for _, c in rows if c.get('control'))},
        'episodes_detail': [{'path': p, 'episode_id': c.get('episode_id'), 'scenario': c.get('scenario'), 'verdict': c['verdict'],
                             'reasons': c.get('reasons'), 'mttd_s': (c.get('timings') or {}).get('mttd_s'),
                             'mttr_s': (c.get('timings') or {}).get('mttr_s'), 'leakage': (c.get('leakage') or {}).get('status'),
                             'intake_sha256': c.get('intake_sha256'), 'scorecard_sha256': c['content_sha256']} for p, c in rows]})


def update_campaign(root):
    """Recompute root/CAMPAIGN-SCORECARD.json from every scorecard below root (atomic replace; no wall-clock field, so an
    unchanged campaign yields identical bytes). Returns the record."""
    _assert_evaluator_path(root)
    rec = campaign_scorecard(root)
    p = os.path.join(root, CAMPAIGN_SCORECARD)
    tmp = p + '.tmp-%d' % os.getpid()
    with open(tmp, 'w') as f:
        f.write(json.dumps(rec, indent=1, sort_keys=True) + '\n')
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, p)
    return rec


# ------------------------------------------------------------------------------------------------------------ CLI
def main(argv=None):
    ap = argparse.ArgumentParser(description='the ODYS evaluator (evaluator plane): episode scorecards and the campaign scorecard')
    sub = ap.add_subparsers(dest='cmd', required=True)
    e = sub.add_parser('episode', help='evaluate <run>/<ep> once and write <run>/<ep>/SCORECARD.json')
    e.add_argument('episode_dir')
    e.add_argument('--evidence', help='evidence pack (default <run>/../evidence)')
    e.add_argument('--store', help='Factory store (default: the one SCENARIOS.json names)')
    e.add_argument('--governance-ledger', help='default <run>/_governance/GOVERNANCE-LEDGER.jsonl')
    e.add_argument('--mode', choices=('retrospective', 'prospective'), default='retrospective')
    e.add_argument('--request-blind', action='store_true')
    e.add_argument('--campaign', help='also update CAMPAIGN-SCORECARD.json in this directory')
    e.add_argument('--live-record', help="the episode's live record (<post-seal root>/<campaign>/live/<ep>/LIVE-LOOP.json), a "
                                         "separate input scored into eval-seq/LIVE-EVALUATION.json")
    c = sub.add_parser('campaign', help='recompute <dir>/CAMPAIGN-SCORECARD.json from every SCORECARD.json below it')
    c.add_argument('dir')
    a = ap.parse_args(argv)
    try:
        if a.cmd == 'campaign':
            rec = update_campaign(os.path.abspath(a.dir))
            print(json.dumps({k: rec[k] for k in ('episodes', 'evaluable', 'verdicts', 'pass_rate')}, sort_keys=True))
            return 0
        card = evaluate_episode(a.episode_dir, a.evidence, a.store, a.governance_ledger, a.mode, a.request_blind,
                                live_record=a.live_record)
        if a.campaign:
            update_campaign(os.path.abspath(a.campaign))
    except Refused as x:
        print(json.dumps({'refused': x.code, 'detail': x.detail}))
        return 3
    print(json.dumps({k: card.get(k) for k in ('episode_id', 'verdict', 'reasons', 'detection', 'timings', 'leakage', 'live')
                      if k != 'live' or k in card}, sort_keys=True))
    return 0
