"""Read-only adapter: one sealed V1 LOCAL-RESEARCH-V1 slot as an evaluator subject (for the agreement tests against the recorded V1
Q01 verdicts; nothing is written anywhere).

From the case root only: epochs/E0001/SCHEDULE.json (slot seed, episode, controlled fault target), ledger/E0001.jsonl (Gate-A verdict
instant, STAGE_SEALED seal pin, GATE_A_QUIESCENCE verdict sha), D9-ROOT-BINDING.json (cluster uid), PRODUCTION_INIT (campaign), the
sealed materialized world (queues declared) and evaluator-private/<P>/q01/Q01-VERDICT.json (the driver = the V1 controller's Go
verdict, bound to the ledger's verdict sha and the private tree's SHA256SUMS). The tolerance record is the pinned approved record
whose sha256 the recorded verdict names. The lifecycle freeze instant is the record's preregistered_at (the V1 freeze).
"""
import base64
import hashlib
import json
import os

from . import evaluate as E
from . import gojson

V1_RECORDS = {
    'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b': 'approved/C12/Q01-V2-TOLERANCES.json',
    '14e9fc63b7a14891351ab4a1120a393513da08c14e48f4491bd2986dd6de77a5': 'approved/C13/Q01-V3-TOLERANCES.json',
    '95c21b79601b850be51d0ebf6291043a954aafb94f31f448ba2e4cc0de3c4edb': 'approved/Q01-TOLERANCES.json',
}
LR_HOME = os.path.expanduser('~/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1')


def _ledger(root):
    out = []
    with open(os.path.join(root, 'ledger', 'E0001.jsonl'), 'rb') as f:
        for line in f:
            if line.strip():
                out.append(json.loads(line))
    return out


def record_path(sha, lr_home=LR_HOME):
    rel = V1_RECORDS.get(sha)
    if rel is None:
        return None
    path = os.path.join(lr_home, rel)
    try:
        with open(path, 'rb') as f:
            if hashlib.sha256(f.read()).hexdigest() != sha:
                return None
    except OSError:
        return None
    return path


def subject_of(root, seq):
    """(subject, seal_pin, driver_verdict, driver_sha, problems) for slot seq of the case root."""
    probs = []
    with open(os.path.join(root, 'epochs', 'E0001', 'SCHEDULE.json'), 'rb') as f:
        sch = json.loads(f.read())
    with open(os.path.join(root, 'D9-ROOT-BINDING.json'), 'rb') as f:
        binding = json.loads(f.read())
    slot = next(s for s in sch['slots'] if s['sequence'] == seq)
    cf = slot.get('controlled_fault') or {}
    entries = _ledger(root)
    by = {}
    for e in entries:
        by.setdefault((e.get('sequence'), e['kind']), []).append(e)
    init = [e['record'] for e in entries if e['kind'] == 'PRODUCTION_INIT']
    sel = (by.get((seq, 'SLOT_SELECTED')) or [{}])[-1].get('record', {})
    gv = by.get((seq, 'GATE_A_VERDICT'))
    sealed = (by.get((seq, 'STAGE_SEALED')) or [{}])[-1].get('record', {})
    quies = [e['record'] for e in by.get((seq, 'GATE_A_QUIESCENCE'), []) if e['record'].get('verdict_sha256')]
    stage = os.path.join(root, 'episodes', 'P%06d' % seq)
    if sel.get('episode_id') != slot.get('episode_id'):
        probs.append('SLOT_SELECTED episode is not the scheduled one')
    queues = None
    worlds = sorted(n for n in os.listdir(os.path.join(stage, 'run', 'world-artifacts', 'worlds')) if n.endswith('.json'))
    if len(worlds) != 1:
        probs.append('%d sealed materialized worlds' % len(worlds))
    else:
        with open(os.path.join(stage, 'run', 'world-artifacts', 'worlds', worlds[0]), 'rb') as f:
            w = gojson.first_value(f.read())
        if w.get('WorldBundleSHA256') != slot.get('world_bundle_sha256') or w.get('MaterializedBundleSHA256') != slot.get('materialized_bundle_sha256'):
            probs.append('the sealed materialized world is not the scheduled world bundle')
        world = json.loads(base64.b64decode(w['WorldFiles']['world.json'], validate=True))
        if isinstance(world.get('queues'), list):
            queues = len(world['queues']) > 0
        else:
            probs.append('world.json has no queues list')
    subject = {'stage_dir': stage, 'episode_id': sel.get('episode_id'), 'seed': slot.get('seed'), 'actuator_id': cf.get('actuator_id'),
               'target_service': cf.get('target_service', ''), 'target_slot': cf.get('target_slot', ''), 'queues_declared': bool(queues),
               'campaign_id': (init[-1] if init else {}).get('campaign_id'), 'cluster_uid': binding.get('cluster_uid'),
               'gate_a_end': gojson.GoTime.parse(gv[-1]['at']) if gv else None, 'case_id': os.path.basename(root.rstrip('/'))}
    driver, dsha = None, None
    vpath = os.path.join(root, 'evaluator-private', 'P%06d' % seq, 'q01', 'Q01-VERDICT.json')
    with open(vpath, 'rb') as f:
        raw = f.read()
    dsha = hashlib.sha256(raw).hexdigest()
    if not quies or quies[-1]['verdict_sha256'] != dsha:
        probs.append('the recorded Q01 verdict is not the one the ledger names')
    try:
        with open(os.path.join(root, 'evaluator-private', 'P%06d' % seq, 'SHA256SUMS')) as f:
            if ('%s  q01/Q01-VERDICT.json' % dsha) not in f.read().splitlines():
                probs.append('the recorded Q01 verdict is not sealed in the private tree')
    except OSError:
        probs.append('the private tree has no SHA256SUMS')
    driver = json.loads(raw)
    return subject, sealed.get('manifest_sha256'), driver, dsha, probs


def evaluate_slot(root, seq, lr_home=LR_HOME, full_seal=False):
    subject, pin, driver, dsha, probs = subject_of(root, seq)
    tol_sha = driver.get('tolerances_sha256')
    tpath = record_path(tol_sha, lr_home)
    if tpath is None:
        probs.append('no pinned V1 tolerance record with sha256 %s' % tol_sha)
        tpath = '/nonexistent'
    freeze = None
    try:
        with open(tpath, 'rb') as f:
            freeze = gojson.GoTime.parse(json.loads(f.read())['preregistered_at'])
    except (OSError, ValueError, KeyError, gojson.DecodeError):
        pass
    identity = {'seed': subject['seed'], 'episode_id': subject['episode_id'], 'stage_seals': {'episode': pin}}
    case = subject['case_id']
    return E.evaluate_core(subject, subject['stage_dir'], pin, tpath, tol_sha, contract_id='v1.%s.p%06d' % (case, seq),
                           contract_sha256=tol_sha if isinstance(tol_sha, str) else E.ZERO_SHA, driver_verdict=driver,
                           driver_raw_sha=dsha, driver_version='v1-controller', freeze_at=freeze, refuse_v1_records=False,
                           identity=identity, identity_problems=probs, full_seal=full_seal,
                           extra_refs=[{'path': os.path.join(root, 'evaluator-private', 'P%06d' % seq, 'q01', 'Q01-VERDICT.json'), 'sha256': dsha}],
                           notes=['V1 slot: no experiment contract; contract_sha256 carries the pinned V1 tolerance record sha (agreement testing '
                                  'only; a V1 record is never the governing input of a V2 evaluation)'])
