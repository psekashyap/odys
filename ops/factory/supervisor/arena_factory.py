"""arena-factory: the Day 9 LOCAL-RESEARCH-V1 dataset-factory operator interface and durable single-writer supervisor.

  arena_factory.py validate <CAMPAIGN.json>           read-only: the signed campaign, release, records, seeds and host
  arena_factory.py start    <CAMPAIGN.json>           validate, claim the campaign's seeds, install + start its supervisor unit
  arena_factory.py status   [<CAMPAIGN.json>]         progress, per-case outcomes, refusal / halt reasons (read-only)
  arena_factory.py stop     <CAMPAIGN.json> [--now]   graceful: no further case starts; --now also SIGINTs the running case
                                                      (its slot is recorded INTERRUPTED and its seed stays consumed)
  arena_factory.py resume   <CAMPAIGN.json> [--clear-stop]   restart the supervisor; attempted cases are never re-run
  arena_factory.py review   <CAMPAIGN.json> <case_id> <review.md> <verdict>   record the independent first-case review
  arena_factory.py dataset                            a new versioned local evidence catalogue + feature export snapshot
  arena_factory.py check    <CAMPAIGN.json>           pre-resume invariant check (identity, records, catalogue, seeds, host, next case)
  arena_factory.py continue <CAMPAIGN.json> <halted_case> --anchor=<case> <GO-record>   record (once) a human-authorized
                                                      continuation past a halted case; re-anchors the first-completed-pair review
  arena_factory.py supervise <CAMPAIGN.json>          the supervisor loop (the unit's ExecStart; not for interactive use)
  arena_factory.py batch-validate <BATCH.json>        read-only: the production batch record and every campaign it orders
  arena_factory.py batch-start    <BATCH.json>        validate, claim every campaign's seeds, install + start the batch unit
  arena_factory.py batch-status   [<BATCH.json>]      batch phase, deadline and per-campaign progress (read-only)
  arena_factory.py batch-stop     <BATCH.json> [--now]   graceful: no further case starts; --now also SIGINTs the running case
  arena_factory.py batch-resume   <BATCH.json> [--clear-stop]   restart the batch unit; attempted cases are never re-run
  arena_factory.py batch-supervise <BATCH.json>       the batch loop (the batch unit's ExecStart; not for interactive use)

A campaign is a signed, finite CAMPAIGN.json (written once by a records tool from a recorded human GO, e.g.
make_lr_go3_records.py -> approved/C12/GO3/CAMPAIGN.json). The supervisor runs its cases in order, one d9-run unit at a time
(Restart=no; the controller is the frozen C12 arena-factory-production), and after each case: replays the root (C12 lr-inspect),
checks traces, seals, custody, scrape freshness, external DQ and cluster cleanup, classifies every slot, writes the case result,
appends the ledger and builds a new catalogue snapshot. Every decision is derived from sealed evidence on disk, so a killed or
restarted supervisor (SSH loss, reboot) resumes exactly where the evidence is: a case whose root exists is never started
again, a case unit that is still running is waited for, and a case unit that refused before creating a root is recorded
PREFLIGHT_REFUSED (seed not consumed) and halts the campaign. Nothing here changes a threshold, a signed record or frozen code.

PRESEED-GATE-V1: a campaign pins the pre-seed-claim feasibility gate (CAMPAIGN.json preseed_gate: lr_preseed_feasibility.py and its
binaries by sha256, written by factory_plan.py sign). validate() re-runs it on the signed config of every case that may still start,
and pre_case_gates() on the case about to start: a refusal halts the campaign before the case unit exists (no root, no seed consumed).
A campaign without the pin may not start another case. The supervisor tool that finalizes a case is snapshotted under
factory/tool-snapshots/, and the catalogue's family coverage and label files are derived from every attempt's CASE-RESULT.

SEAL-V1 (C13 sealing; appended): every record under factory/disclosures/ is propagated into each new catalogue version (fail closed):
a selection disclosure (day9.factory.selection-disclosure.v1, whose disclosure text must re-hash to its pin) becomes
CATALOGUE.json dataset.selection_disclosures and, through the dataset tools (--selection), DAY9-ML-PROVENANCE.json's top-level
selection block and per-episode selection flag; a label-notes record (day9.factory.label-notes.v1) becomes family_coverage
label_notes and per-attempt label_note. Both records and the disclosure texts are copied into the version (disclosures/, sealed by
SHA256SUMS). CAMPAIGN-TOTALS family counts are recomputed from every attempt's sealed CASE-RESULT categories, the historic p24 E2
'REJECTED' is labelled in the CASE-RESULT vocabulary 'REJECT', and the supervisor clears supervisor_pid / records the case unit's
final state in STATE.json when it exits. The dataset tools run from this tool's own directory (== tools/ once installed). A campaign
signed with a selection_ledger pin (factory_plan.py sign) may start a case only while that hash-chained ledger verifies with the
pinned head in its chain (validate -> ledger_violations).

C13 integration (appended): a campaign's release is factory_release.name_of(CAMPAIGN.json): every campaign signed before C13 names
the C12 revision and is supervised exactly as before (same unit text, lr-inspect, checks, catalogue inputs). A campaign that names
release_name (C13) is supervised with its own adopted release record (approved/C13/RELEASE.json, re-verified by validate()): its
production binary, its preflight (lr_image_preflight_c13.py) in the case unit, its lr-inspect for the replay and the catalogue
aggregation of its roots, and the queue admission precondition: after Q01, on every executed F07 / F08 E2,
lr_queue_effect_evidence.py (pinned in CAMPAIGN.json queue_admission) runs on the sealed E2 stage with the campaign's Q01 record; a
non-PASS makes that episode NOT_LOCAL_RESEARCH_TRAINABLE (category REVIEW, the reason in unmet). FAIL (a scientific outcome) is
record-and-continue; MISSING or ERROR (incl. a tool crash or timeout) is an evidence-integrity stop and HALTS the campaign
(DELEGATED-DECISIONS D17), and a C13 campaign accepts no continuation from a delegated GO after any halt (D17). The catalogue passes the C13 Q01 v3 record to the dataset finaliser
(--tolerances-v3) once a C13 campaign exists.

C14-COMPOUND (compound phase; appended, every C12/C13 path above is unchanged): a campaign whose release_name is C14-COMPOUND holds
exactly one compound case of S-DEPENDENT-COMPOUND/DC-1 (signed only by make_lr_c14_records.py sign-campaign). validate() adds the
C14 scope (c14_scope_violations: one case, two seeds, the manifest and the delegated GO still re-hash, the first stage accepted, no
second C14 campaign). finalize() replays the root with the C14 lr-inspect, checks the extra Gate-A stage P000002/gate-a-b like every
stage, classifies the compound slot by its sealed q01c verdict (COMPOUND_QUALIFIED only on q01c PASS with DQ v4c ELIGIBLE; REJECT /
INCONCLUSIVE / REVIEW; GATE_A_NOT_QUALIFIED when either root is; never LOCAL_RESEARCH_TRAINABLE), records the queue admission as NONE
(no queue-family member) and halts on missing gate-a-b or q01c evidence of an executed stage, on a compound slot claiming
LOCAL_RESEARCH_TRAINABLE and on a DQ v4c actuator binding that is not PASS; there is no continuation (D17) and the case is followed
by the review gate. The catalogue excludes compound campaigns from collect / family_counts / the DAY9-ML dataset and reports them
in a separate CATALOGUE.json compound_coverage section plus the per-fault label sidecar DAY9-COMPOUND-LABELS.json
(d9_compound_labels.py); a catalogue without a compound campaign is built exactly as before.

PRODUCTION-V1 (appended; every campaign without a production block or campaign_kind is supervised exactly as before): a production
campaign (campaign_kind PRODUCTION_SMOKE | DATASET_PRODUCTION, a production block naming its PRODUCTION-AUTHORITY, its GRANT, its kind
and batch) is release-homogeneous (all C12 or all C13) and runs on that release's unchanged path. validate() adds the sibling
production_authority.campaign_violations(camp) on every start, resume and case; a missing or failing module refuses (fail closed). A
production campaign accepts no continuation after a halt (policy continuation none): continue refuses, and start / resume refuse
after any HALTED or REFUSED; a graceful STOP, a recorded NO BLOCKER review and a supervisor death mid-case (the case unit is waited
for and judged by evidence, never re-run) resume as before. Science review (MAJOR-2 / MAJOR-5 / MINOR-4): a production campaign
names release_name and q01 (fail closed) and is cross-bound to its release's identities (C12 included: RELEASE.json binary, preflight,
lr-inspect, the sealed Q01 record and source manifest, the first stage); it may start or resume a case only while its selection
disclosure (campaign_sha256 = its CAMPAIGN.json sha) is installed; its case HALTS when a sealed Q01 verdict names another contract or
tolerances sha, or when an executed stage has no dq.json. CASE-RESULT gains release_name (C12 included), q01_record and production
{authority_id, authority_sha256, grant_id, kind, batch_id, campaign_kind}; CASES.json rows, CATALOGUE.json case_results and release_identities attribute each production case to
its release and authority (rows of other cases are unchanged). A production batch (approved/factory/batches/<id>/BATCH.json, schema
day9.factory.production-batch.v1, re-verified by production_authority.batch_violations) runs its campaigns in BATCH order under ONE
unit (arena-factory-batch-<id>.service, Restart=no) that holds factory/WRITER.lock for the whole batch and calls each campaign's own
supervisor loop: COMPLETE moves on, AWAITING_REVIEW and STOPPED pause the batch (exit 0), HALTED / REFUSED end it (exit 4, final; no
auto-advance). The batch wall-clock limit counts from the batch's first case start and is enforced before each campaign and, through
pre_case_gates, before each case; state is factory/campaigns/batches/<id>/BATCH-STATE.json and BATCH-EVENTS.jsonl. Release review
MAJOR-2 / MINOR-8: a campaign whose production.kind is PRODUCTION (or whose campaign_kind is DATASET_PRODUCTION) is supervised only by
batch-supervise of the BATCH.json that lists it (the in-process BATCH, never an environment variable): start / resume [--clear-stop]
refuse it outright, supervise refuses it outside the batch runner, pre_case_gates refuses its case outside the runner or while an
earlier batch member is not COMPLETE, and validate() refuses it unless approved/factory/batches/<batch_id>/BATCH.json exists, lists
its exact bytes and its BATCH-STATE is not HALTED / REFUSED / COMPLETE; batch-start / batch-resume / batch-supervise (batch_refusals)
refuse a HALTED or REFUSED batch, a member whose STATE is HALTED or REFUSED and a later member that has started while an earlier one
is not COMPLETE (batch HALT is final; no auto-advance ever), and batch-supervise of a COMPLETE batch runs nothing; the pv1 wrapper
refuses PV1_TOOLS_DIR unless PV1_TEST_MODE=1 is also set.

AUTONOMY-V1 R-5 (appended; contracts R5-INTEGRATION-CONTRACTS.md and its Amendment 1). Freshness: scrape_check is the sibling
lr_scrape_freshness.assess under a pinned policy (FRESHNESS-POLICY-V1 or the replay-only FRESHNESS-POLICY-LEGACY-R4; the active one is the
operator's installation decision); a non-OK verdict halts as before, under the same 'exporter v3 <stage>: ' prefix. Catalogue admission
(C-3a): a halted case's slot reaches EPISODES.json only when halted_slot_admissible (unchanged) admits it; a refused slot is
NOT_ADMITTED_P2 with a HALTED_SLOT_P2 admission entry (worst-of lists, never a PASS entry), listed under preserved_non_admitted and in the
version's disclosures/ADMISSION-EXCLUSIONS.json; historical versions are never rewritten. Governed autonomy: an adopted AUTONOMY-POLICY
(records/autonomy_policy.py adopt, never this supervisor) applies only to the grants it lists; auto-resume needs the bound NO BLOCKER
first-pair review and no STOP or continuation record. STOP files are read with lexists, re-checked immediately before a case unit
starts and are conditions of the production case unit; a HOLD releases only after consecutive clean host samples spanning 120 s and an
unknown balloon is not ready; a production or C13 campaign refuses every CONTINUATION record; stage_evidence_tick stops a case unit
(STAGE_EVIDENCE_STOP) on a sealed earlier stage's freshness finding before fault injection; reconcile_finalized repairs a supervisor
death after finalize. Custody read-back and the published catalogue's integrity fail closed (catalogue STOP).
"""
import contextlib, csv, datetime, fcntl, glob, hashlib, json, os, re, shutil, subprocess, sys, tempfile, time

H = os.path.expanduser('~')
N = H + '/day9-ops/nine-family-v1'
LR = N + '/LOCAL-RESEARCH-V1'
ROOTS = H + '/day9-live-roots/LOCAL-RESEARCH-V1'
APPROVED = LR + '/approved'
EVIDENCE = LR + '/evidence'
FACTORY = LR + '/factory'
CLAIMS = FACTORY + '/SEED-CLAIMS.jsonl'
CATALOGUE = FACTORY + '/catalogue'
UNIT_DIR = H + '/.config/systemd/user'
GLOBAL_STOP = N + '/STOP'
TOOLS = LR + '/tools'
INSPECT = TOOLS + '/lr-c12-build/bin/lr-inspect'
KCTX = 'kind-arena-day9'
ME = os.path.abspath(__file__)
DS_TOOLS = os.path.dirname(ME)   # the dataset tools that build a catalogue: this tool's siblings (== TOOLS once installed)
DISCLOSURES = FACTORY + '/disclosures'
SELECTION_DISCLOSURE_SCHEMA = 'day9.factory.selection-disclosure.v1'
LABEL_NOTES_SCHEMA = 'day9.factory.label-notes.v1'
DATASET_SELECTION_SCHEMA = 'day9.factory.dataset-selection.v1'
POLL_S = 30
# Designed controller stops (exit 3), matched on rule AND phase (supervisor review MAJOR-1): H31 at EPOCH (the authority's
# epochs are complete, controller.go:554), Q01 at SLOT_ACCEPT (a gated episode judged REVIEW: Q01 v2 REJECT/INCONCLUSIVE,
# controller.go:1278), G01 at GATE_A (Gate-A NOT_QUALIFIED, d9_slot.go:126). H31 at SELECT (slot not admitted) and Q01 at
# GATE_A_GAP / START (gap pacing missing or short) are engineering anomalies and halt the campaign.
DESIGNED_STOPS = {('H31', 'EPOCH'), ('Q01', 'SLOT_ACCEPT'), ('G01', 'GATE_A')}
# Provider actuators (actuator/unverified.go) are qualified only with an operator opt-in that both the Gate-A driver
# (qual_driver_v5.py:166, ^[A-Za-z0-9][A-Za-z0-9 ._@-]{1,63}$) and arena-gate (fault.operatorPattern, registry.go:113,
# ^[a-z][a-z0-9._-]{0,63}$) accept; d9-check only checks whitespace (p30 E2 G01), so validate() checks their intersection.
PROVIDER_ACTUATORS = ('F-KAFKA-CONSUMER-SLOWDOWN', 'F-RABBIT-CONSUMER-SLOWDOWN', 'F-MINIO-LATENCY')
DRIVER_OPERATOR_RE = r'^[A-Za-z0-9][A-Za-z0-9 ._@-]{1,63}$'
GATE_OPERATOR_RE = r'^[a-z][a-z0-9._-]{0,63}$'
PROVIDER_OPERATOR_RE = r'^[a-z][a-z0-9._-]{1,63}$'
PRESEED_SCHEMA = 'lr-preseed-feasibility.v1'
NOTICE = ('LOCAL RESEARCH: custody is a local copy on this VM, NOT independent off-VM custody; LOCAL_RESEARCH_TRAINABLE is '
          'never a canonical INCLUDE; CANONICAL_ADMITTED stays 0.')

CASE_UNIT = """# INSTALLED by arena-factory for {go} (campaign {campaign}, case {order} of {count}) only: {case} d9-run, C12 {code} {family} E1/E2 pair. LOCAL-RESEARCH-V1 single live d9 step on C12 {short} (C12 binary and C12 preflight, PREFLIGHT-ADOPTION.json).
# Installed per step ONLY after the matching human GO record (GO-1: lr-gatea-01 d9-gatea; GO-2: lr-case-01 d9-run).
# Placeholders: d9-run d9-gatea|d9-run, {case} case id, {config}/{config_sha} sealed run config, {authz}/{authz_sha} signed
# authorization, "{who}" the named human of the GO record, 25200 budget seconds + 3600.
# TimeoutStopSec 1800 covers a Gate-A teardown (destroy_timeout_s 900 + child_unwind_s 420) after SIGINT (NF49 review MINOR-6).
# ConditionPathExists only blocks a START; to stop a running step use `systemctl --user stop <unit>` (SIGINT -> the
# controller interrupts, tears down, records the slot INTERRUPTED; its seed stays consumed).
# Seed-consumption safety: Restart=no. A crashed or killed step is NEVER restarted; the root records the slot
# INTERRUPTED/in flight and its seed stays consumed. Requires Linger=yes (verified).
[Unit]
Description=Day9 LOCAL-RESEARCH-V1 d9-run {case} (C12 {short}) - human-started, never auto-restarted
ConditionPathExists=!%h/day9-ops/nine-family-v1/STOP

[Service]
# Dependency-image preflight (GO-1A item 3): lr-plan derives the case's exact planned worlds offline and every image they
# reference must be on all nodes by digest. A refusal fails the unit here: ExecStart (the controller) never runs, no root
# and no world is created, no seed is consumed.
# The controller seals each slot's materialized world under its own environment; it must be the config's MinIO contract
# (GO-1A review MAJOR-1). arena.minio-image.v2 is the config's minio_image_contract; the preflight refuses a mismatch.
Environment=ARENA_MINIO_IMAGE_CONTRACT=arena.minio-image.v2
ExecStartPre=/bin/mkdir -p %h/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1/evidence/{case}
ExecStartPre=/usr/bin/python3 -I -B %h/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1/tools/lr_image_preflight_c12.py {config} %h/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1/evidence/{case}/IMAGE-PREFLIGHT-UNIT.json d9-run
Type=exec
ExecStart=%h/day9-ops/nine-family-v1/build/{short}/out-a/bin/arena-factory-production d9-run -config {config} -config-sha {config_sha} -authorization {authz} -authorization-sha {authz_sha} -authorized-by "{who}" -live -i-am-the-operator "{who}"
Restart=no
RuntimeMaxSec=25200
KillSignal=SIGINT
TimeoutStopSec=1800
StandardOutput=append:%h/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1/logs/{case}.d9-run.log
StandardError=append:%h/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1/logs/{case}.d9-run.log
"""

SUPERVISOR_UNIT = """# arena-factory supervisor for campaign {campaign} ({go}). Single writer: it starts at most one case unit at a time and holds
# factory/WRITER.lock. Restart=no: a dead supervisor is never auto-restarted; `arena_factory.py resume` restarts it and it
# continues from the sealed evidence (attempted cases are never re-run). Stopping it never stops a running case unit.
[Unit]
Description=Day9 arena-factory supervisor {campaign} - never auto-restarted
ConditionPathExists=!%h/day9-ops/nine-family-v1/STOP

[Service]
Type=exec
ExecStart=/usr/bin/python3 -I -B {me} supervise {campaign_path}
Restart=no
RuntimeMaxSec={runtime}
KillSignal=SIGTERM
TimeoutStopSec=60
StandardOutput=append:%h/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1/logs/arena-factory-{slug}.log
StandardError=append:%h/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1/logs/arena-factory-{slug}.log
"""

BATCH_UNIT = """# arena-factory production batch supervisor for {batch} ({count} campaigns, run in BATCH order). Single writer: it holds
# factory/WRITER.lock for the whole batch, runs each campaign's own supervisor loop in turn and starts at most one case unit at a
# time. Restart=no: a dead batch supervisor is never auto-restarted; `arena_factory.py batch-resume` restarts it and it continues
# from the sealed evidence (attempted cases are never re-run). AWAITING_REVIEW and STOPPED pause it (exit 0); HALTED / REFUSED end
# it (exit 4, final). RuntimeMaxSec = the batch max_wallclock_hours + the longest case unit RuntimeMaxSec + 3600 (a case that
# starts just before the deadline is waited for and finalized). Stopping it never stops a running case unit.
[Unit]
Description=Day9 arena-factory production batch {batch} - never auto-restarted
ConditionPathExists=!%h/day9-ops/nine-family-v1/STOP
ConditionPathExists=!{batch_stop}

[Service]
Type=exec
ExecStart=/usr/bin/python3 -I -B {me} batch-supervise {batch_path}
Restart=no
RuntimeMaxSec={runtime}
KillSignal=SIGTERM
TimeoutStopSec=60
StandardOutput=append:%h/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1/logs/arena-factory-batch-{slug}.log
StandardError=append:%h/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1/logs/arena-factory-batch-{slug}.log
"""


# ---------------------------------------------------------------- small helpers

def now():
    return datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


def sha(p):
    h = hashlib.sha256()
    with open(p, 'rb') as f:
        for b in iter(lambda: f.read(1 << 20), b''):
            h.update(b)
    return h.hexdigest()


def atomic_json(p, obj, ro=False):
    """Write-then-rename in the same directory: readers see the old or the new file, never a partial one."""
    os.makedirs(os.path.dirname(p), exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix='.tmp-', dir=os.path.dirname(p))
    with os.fdopen(fd, 'w') as f:
        json.dump(obj, f, indent=1, sort_keys=True)
        f.write('\n')
        f.flush()
        os.fsync(f.fileno())
    if ro:
        os.chmod(tmp, 0o444)
    os.replace(tmp, p)
    return p


def write_once(p, obj):
    if os.path.exists(p):
        raise SystemExit('refusing to overwrite ' + p)
    return atomic_json(p, obj, ro=True)


def append_line(p, line):
    os.makedirs(os.path.dirname(p), exist_ok=True)
    with open(p, 'a') as f:
        fcntl.flock(f, fcntl.LOCK_EX)
        f.write(line.rstrip('\n') + '\n')
        f.flush()
        os.fsync(f.fileno())


def run(cmd, timeout=600, **kw):
    return subprocess.run(cmd, capture_output=True, text=True, timeout=timeout, **kw)


def slug(campaign_id):
    return campaign_id.lower()


def cdir(camp):
    return FACTORY + '/campaigns/' + camp['campaign_id']


def event(camp, kind, **data):
    rec = dict(at=now(), kind=kind, campaign=camp['campaign_id'], **data)
    append_line(cdir(camp) + '/EVENTS.jsonl', json.dumps(rec, sort_keys=True))
    return rec


def ledger(text):
    append_line(N + '/LEDGER.md', '- %s | LR-V1 | %s' % (now(), text))


def unit_name(case):
    return '%s-d9-run.service' % case['case_id']


def unit_show(unit):
    r = run(['systemctl', '--user', 'show', unit, '-p', 'LoadState,ActiveState,SubState,Result,ExecMainStatus,ExecMainStartTimestampMonotonic,InvocationID'])
    return dict(l.split('=', 1) for l in r.stdout.splitlines() if '=' in l)


def kube_count(kind, pattern=None):
    r = run(['kubectl', '--context', KCTX, 'get', kind, '--no-headers'], timeout=60)
    if r.returncode != 0:
        return None
    rows = [l.split()[0] for l in r.stdout.splitlines() if l.strip()]
    return len([x for x in rows if pattern is None or x.startswith(pattern)])


def disk_free_gib(path=H):
    s = os.statvfs(path)
    return s.f_bavail * s.f_frsize / 2 ** 30


def mem_available_gib():
    for l in open('/proc/meminfo'):
        if l.startswith('MemAvailable:'):
            return int(l.split()[1]) / 2 ** 20
    return 0.0


def active_lr_units():
    r = run(['systemctl', '--user', 'list-units', 'lr-*', '--state=active,activating,deactivating', '--no-legend', '--plain'])
    return [l.split()[0] for l in r.stdout.splitlines() if l.strip()]


def controller_procs():
    out = []
    for d in glob.glob('/proc/[0-9]*/cmdline'):
        try:
            a = open(d, 'rb').read().split(b'\0')
        except OSError:
            continue
        if a and a[0].endswith(b'arena-factory-production') and len(a) > 1 and a[1] in (b'd9-run', b'd9-gatea'):
            out.append(d.split('/')[2])
    return out


# ---------------------------------------------------------------- campaign validation

def load_campaign(path):
    path = os.path.abspath(path)
    if not path.startswith(APPROVED + '/'):
        raise SystemExit('a campaign is a signed record under approved/ (got %s)' % path)
    camp = json.load(open(path))
    camp['_path'], camp['_sha256'] = path, sha(path)
    return camp


def consumed_seeds():
    """seed -> who: the diagnostic SEED-REGISTRY and every LOCAL-RESEARCH root's SLOT_SELECTED records."""
    used = {}
    for l in open(N + '/SEED-REGISTRY.jsonl'):
        if l.strip():
            r = json.loads(l)
            used[r['seed']] = 'registry:' + r['case_id']
    for p in glob.glob(ROOTS + '/*/ledger/*.jsonl'):
        root = p.split('/')[-3]
        for l in open(p):
            e = json.loads(l)
            s = (e.get('record') or {}).get('seed')
            if e.get('kind') == 'SLOT_SELECTED' and s:
                used[s] = 'root:' + root
    return used


def claims():
    out = {}
    if os.path.exists(CLAIMS):
        for l in open(CLAIMS):
            if l.strip():
                c = json.loads(l)
                for s in c['seeds']:
                    out.setdefault(s, c)
    return out


def validate(camp, host=True):
    """Every reason the campaign may not (continue to) run; [] means valid. Read-only."""
    why = []
    if camp.get('schema') != 'day9.factory.campaign.v1':
        why.append('unknown campaign schema %r' % camp.get('schema'))
    go = APPROVED + '/' + camp.get('go_record', '')
    if not os.path.isfile(go) or sha(go) != camp.get('go_record_sha256'):
        why.append('GO record %s missing or not the signed bytes' % camp.get('go_record'))
    else:
        g = json.load(open(go))
        if g.get('approver_is_human') is not True or g.get('approved_by') != camp.get('approved_by'):
            why.append('GO record does not name the campaign approver as a human')
        if (g.get('decisions') or {}).get('campaign_id') != camp['campaign_id']:
            why.append('GO record does not authorize campaign %s' % camp['campaign_id'])
        if (g.get('decisions') or {}).get('cases') != [c['case_id'] for c in camp['cases']]:
            why.append('GO record cases differ from the campaign cases')
    for k in ('release_record', 'q01'):
        r = camp.get(k) or {}
        if not os.path.isfile(r.get('path', '')) or sha(r['path']) != r.get('sha256'):
            why.append('%s %s changed or missing' % (k, r.get('path')))
    b = camp.get('binary', '')
    if not os.path.isfile(b) or sha(b) != camp.get('binary_sha256'):
        why.append('controller binary changed or missing')
    pf = camp.get('preflight_tool') or {}
    if not os.path.isfile(pf.get('path', '')) or sha(pf['path']) != pf.get('sha256'):
        why.append('preflight tool changed or missing')
    if camp.get('d9_check_verdict') != 'PASS':
        why.append('signing-time d9_check is not all PASS (%s)' % camp.get('d9_check_verdict'))
    lim = camp.get('limits') or {}
    if len(camp['cases']) > lim.get('max_cases', 0):
        why.append('more cases than the signed limit')
    seeds = [s for c in camp['cases'] for s in c['seeds'].values()]
    if len(seeds) > lim.get('max_seeds', 0) or len(set(seeds)) != len(seeds):
        why.append('campaign seeds exceed the limit or repeat')
    own = {c['case_id'] for c in camp['cases']}
    used = consumed_seeds()
    for c in camp['cases']:
        for s in c['seeds'].values():
            who = used.get(s)
            if who and who != 'root:' + c['case_id']:
                why.append('seed %d of %s was attempted by %s' % (s, c['case_id'], who))
        for k in ('config', 'authorization'):
            if not os.path.isfile(c[k]):
                why.append('%s %s missing' % (c['case_id'], k))
        a = c['authority']
        if not os.path.isfile(a['path']) or sha(a['path']) != a['sha256']:
            why.append('%s authority changed' % c['case_id'])
        if os.path.isfile(c['config']):
            cfg = json.load(open(c['config']))
            if cfg.get('pilot_authority') != a or cfg['root'] != ROOTS + '/' + c['case_id']:
                why.append('%s config does not pin its campaign authority / root' % c['case_id'])
            if cfg.get('quiescence_tolerances', {}).get('sha256') != camp['q01']['sha256']:
                why.append('%s config does not pin the campaign Q01 record' % c['case_id'])
            op = (cfg.get('stage') or {}).get('provider_qualify_operator')
            if c.get('actuator') in PROVIDER_ACTUATORS and not (isinstance(op, str) and re.fullmatch(PROVIDER_OPERATOR_RE, op)):
                why.append('%s provider_qualify_operator %r is refused by arena-gate (%s)' % (c['case_id'], op, PROVIDER_OPERATOR_RE))
        for k in ('config', 'authorization'):
            if c.get(k + '_sha256') and os.path.isfile(c[k]) and sha(c[k]) != c[k + '_sha256']:
                why.append('%s %s is not the signed bytes' % (c['case_id'], k))
        if os.path.isfile(c['authorization']):
            az = json.load(open(c['authorization']))
            if az.get('production_authority_sha256') != a['sha256'] or az.get('authorized_by') != camp['approved_by']:
                why.append('%s authorization does not bind its authority / approver' % c['case_id'])
    for s, c in claims().items():
        if s in seeds and c['campaign'] != camp['campaign_id']:
            why.append('seed %d is claimed by campaign %s' % (s, c['campaign']))
    why += pin_violations(camp)
    why += release_violations(camp)
    why += c14_scope_violations(camp)
    why += preseed_violations(camp)
    why += f01v_violations(camp)   # PV-F01V-1: [] unless an F01 case may still start
    why += ledger_violations(camp)
    why += production_violations(camp)   # PRODUCTION-V1: [] for a campaign without a production block / campaign_kind
    why += shape_violations(camp)   # FO-1: [] for every campaign without a fault-only case (every signed campaign)
    if is_production(camp) and camp.get('custody_policy', 'LOCAL') not in CUSTODY_POLICIES:
        # AUTONOMY-V1: a campaign requiring a custody the factory cannot provide (REMOTE_REQUIRED: no off-VM mechanism is adopted) never runs
        why.append('custody_policy %r is not an adopted custody policy %s' % (camp.get('custody_policy'), list(CUSTODY_POLICIES)))
    fb = camp.get('f06_binding')
    if fb or any(c.get('code') == 'F06' for c in camp['cases']):
        # F06 review MAJOR-2: the cross-check tool, its binding library and the C12 bad-deploy records are pinned at run time.
        if not fb:
            why.append('an F06 case without a pinned f06_binding')
        else:
            for k in ('binding', 'crosscheck'):
                if not os.path.isfile(fb[k]['path']) or sha(fb[k]['path']) != fb[k]['sha256']:
                    why.append('F06 %s tool changed or missing' % k)
            for k in ('image_verify', 'nodes_verify'):
                r = fb['records'][k]
                if not os.path.isfile(r['path']) or sha(r['path']) != r['sha256']:
                    why.append('C12 bad-deploy %s changed or missing' % k)
    if host:
        if not os.path.isfile(inspect_of(camp)):
            why.append('%s lr-inspect missing' % release_name(camp))
        if run(['loginctl', 'show-user', os.environ.get('USER', ''), '-p', 'Linger']).stdout.strip() != 'Linger=yes':
            why.append('Linger is not enabled (units would die with the user session)')
    return why


def ledger_violations(camp):
    """SEAL-V1 (MINOR-2): a campaign signed with a selection-ledger pin may start a case only while that ledger still verifies and
    its pinned head (and the plan's rows) are still in the chain. Campaigns signed before SEAL-V1 carry no pin and are unaffected."""
    pin = camp.get('selection_ledger')
    if not pin:
        return []
    try:
        sl = _load_sibling('selection_ledger')
        rep = sl.verify(pin['path'], head=pin.get('head_sha256'))
    except (SystemExit, Exception) as e:
        return ['the selection ledger could not be verified: %s' % str(e)[:300]]
    if not rep['ok']:
        return ['the selection ledger %s no longer verifies against the campaign pin: %s' % (pin['path'], '; '.join(rep['errors'])[:800])]
    return []


def release_name(camp):
    """C13 integration: the campaign's release name (C12 for every campaign signed before C13)."""
    return _load_sibling('factory_release_c14').name_of(camp)


def inspect_of(camp):
    """The lr-inspect that replays this campaign's roots: C12 = the C12 lr-inspect (unchanged); else the campaign's pinned one."""
    if release_name(camp) == 'C12':
        return INSPECT
    return camp['inspect_tool']['path']


C14 = 'C14-COMPOUND'
COMPOUND_CODE = 'DC-1'
COMPOUND_CATEGORIES = {'COMPOUND_QUALIFIED', 'REJECT', 'INCONCLUSIVE', 'REVIEW'}


def is_compound_campaign(camp):
    """Compound phase: a C14-COMPOUND campaign (its release_name), or any campaign carrying a DC-1 case (refused elsewhere)."""
    try:
        n = release_name(camp)
    except Exception:
        n = None
    return n == C14 or any(c.get('code') == COMPOUND_CODE for c in camp.get('cases') or [])


def c14_scope_violations(camp, approved=None):
    """The hard scope of the C14 delegation at run time (refuse-only; [] for every C12/C13 campaign)."""
    if not is_compound_campaign(camp):
        return []
    approved = approved or APPROVED
    why = []
    fr = _load_sibling('factory_release_c14')
    lim = getattr(fr, 'C14_LIMITS', None)
    if release_name(camp) != C14 or lim is None:
        return ['a DC-1 case outside a C14-COMPOUND campaign']
    cases = camp.get('cases') or []
    if len(cases) != lim['compound_cases'] or any(c.get('code') != COMPOUND_CODE or len(c.get('seeds') or {}) != lim['compound_case_seeds'] for c in cases):
        why.append('a C14 campaign is exactly one DC-1 case of %d seeds' % lim['compound_case_seeds'])
    cp = camp.get('compound') or {}
    man = cp.get('manifest') or {}
    if not (man.get('path') and os.path.isfile(man['path']) and sha(man['path']) == man.get('sha256')):
        why.append('the campaign manifest %s changed or is missing' % man.get('path'))
    fa = (cp.get('first_stage') or {}).get('acceptance') or {}
    if not (fa.get('path') and os.path.isfile(fa['path']) and sha(fa['path']) == fa.get('sha256')):
        why.append('the C14 first-stage acceptance changed or is missing')
    fs_seeds = list(((cp.get('first_stage') or {}).get('seeds') or {}).values())
    seeds = [x for c in cases for x in (c.get('seeds') or {}).values()]
    if len(fs_seeds) > lim['first_stage_max_seeds'] or len(set(seeds) | set(fs_seeds)) > lim['max_seeds_total'] or set(seeds) & set(fs_seeds):
        why.append('first stage %s + compound %s exceed the C14 seed budget %d' % (fs_seeds, seeds, lim['max_seeds_total']))
    go = approved + '/' + camp.get('go_record', '')
    if os.path.isfile(go):
        why += ['GO: ' + x for x in fr.c14_delegation_problems(json.load(open(go)))]
        if ((json.load(open(go)).get('decisions') or {}).get('campaign_manifest') or {}) != {k: man.get(k) for k in ('path', 'sha256')}:
            why.append('the GO does not name the campaign manifest')
    for cpth in glob.glob(approved + '/**/CAMPAIGN.json', recursive=True):
        try:
            o = json.load(open(cpth))
        except ValueError:
            continue
        if o.get('release_name') == C14 and o.get('campaign_id') != camp.get('campaign_id'):
            why.append('a second C14-COMPOUND campaign %s exists: the delegation allows one' % o.get('campaign_id'))
    return why


def classify_compound(slot, elig, q01c):
    """The compound CONTROLLED_FAULT slot: never LOCAL_RESEARCH_TRAINABLE; COMPOUND_QUALIFIED only on q01c PASS with DQ v4c ELIGIBLE."""
    if not slot.get('consumed'):
        return 'NOT_EXECUTED'
    if slot.get('outcome') in ('INTERRUPTED', 'STOPPED') or not slot.get('closed'):
        return 'INTERRUPTED'
    if slot.get('gate_a_state') == 'NOT_QUALIFIED' or slot.get('gate_a_b_state') == 'NOT_QUALIFIED' or slot.get('outcome') == 'GATE_A_NOT_QUALIFIED':
        return 'GATE_A_NOT_QUALIFIED'
    q = (q01c or {}).get('outcome')
    # C14 integration (refuse-only): COMPOUND_QUALIFIED also needs the controller's own ledgered state (qualsup via lr-inspect): both
    # Gate-A stages QUALIFIED and q01c_established (the GATE_A_QUIESCENCE record of the q01c contract), not only the verdict file.
    if q == 'PASS' and slot.get('external_dq') == 'ELIGIBLE' and slot.get('gate_a_state') == 'QUALIFIED' and slot.get('gate_a_b_state') == 'QUALIFIED' \
            and slot.get('q01c_established') is True:
        return 'COMPOUND_QUALIFIED'
    if q in ('REJECT', 'INCONCLUSIVE'):
        return q
    return 'REVIEW'


# ---------------------------------------------------------------- PRODUCTION-V1

PRODUCTION_KINDS = ('PRODUCTION_SMOKE', 'DATASET_PRODUCTION')   # CAMPAIGN.json campaign_kind
PRODUCTION_BLOCK_KINDS = ('SMOKE', 'PRODUCTION')                 # CAMPAIGN.json production.kind
BATCH_SCHEMA = 'day9.factory.production-batch.v1'
BATCH_ID_RE = r'^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$'
BATCH = None   # the production batch that batch-supervise is running ({'batch', 'camps'}); None on every other path


def is_production(camp):
    """A campaign that carries a production block or a campaign_kind is a production campaign. Decided from the record itself, never
    by the authority module, so a missing or broken module can never make a production campaign look like an ordinary one."""
    return isinstance(camp, dict) and ('production' in camp or 'campaign_kind' in camp)


# C12 identities that approved/C12/RELEASE.json does not itself carry (science review MAJOR-2): the sealed C12 Q01 v2 record and the
# signed C12 source manifest, by sha256 (restated from the sealed files; a production C12 campaign is cross-bound to them).
C12_Q01_SHA256 = 'ed5ef8e3c1326aa0babe85639d9b0dbe9f6bbabc4f38db06da59ea84b00ab69b'
C12_SOURCE_MANIFEST_SHA256 = '693b4660cf34011d5fe0ace72ca30594ca2f9299e9238346245afadd49bff4bf'


def _authority():
    return _load_sibling('production_authority')


def _pin_ok(ref, want=None):
    """{path, sha256} names an existing file with exactly that sha256 (and, given want, the same path and sha256 as want)."""
    ok = isinstance(ref, dict) and isinstance(ref.get('path'), str) and os.path.isfile(ref['path']) and sha(ref['path']) == ref.get('sha256')
    return ok and (want is None or {k: ref.get(k) for k in ('path', 'sha256')} == {k: want.get(k) for k in ('path', 'sha256')})


def production_release_violations(camp):
    """Science review MAJOR-2: a production campaign's release is evidence, never a default. It names release_name and q01 {contract,
    path, sha256} (fail closed when absent); its Q01 record and first-stage validation are the release's; and a production C12
    campaign is cross-bound to the C12 identities (approved/C12/RELEASE.json and factory_release_c14.load('C12')) the way
    release_violations() binds a C13 one: revision, release record, binary, preflight, lr-inspect, Q01 record, source manifest."""
    why = []
    if 'release_name' not in camp:
        why.append('a production campaign names no release_name (fail closed: the release is never a default)')
    q = camp.get('q01') or {}
    if not (q.get('contract') and q.get('path') and q.get('sha256')):
        why.append('a production campaign names no q01 {contract, path, sha256} (fail closed)')
    try:
        n = release_name(camp)
        rel = _load_sibling('factory_release_c14').load(n)
    except (SystemExit, Exception) as e:
        return why + ['the production release does not load: %s' % str(e)[:500]]
    if q.get('path') != rel['q01']['path'] or q.get('contract') != rel['q01']['contract'] or not _pin_ok(q):
        why.append('the campaign Q01 record %s (%s) is not the %s Q01 record %s (%s) or does not re-hash' % (
            q.get('path'), q.get('contract'), n, rel['q01']['path'], rel['q01']['contract']))
    elif (lambda d: d.get('contract') != rel['q01']['contract'] or d.get('schema') != rel['q01']['schema'])(json.load(open(q['path']))):
        why.append('the Q01 record %s does not state the %s contract / schema' % (q['path'], n))
    if not _pin_ok(camp.get('first_stage_validation'), rel['first_stage_validation']):
        why.append('the campaign first-stage validation is not the %s first stage %s' % (n, (rel['first_stage_validation'] or {}).get('path')))
    if n != 'C12':
        return why   # every other identity of a non-C12 release: release_violations()
    rr = camp.get('release_record') or {}
    if rr.get('path') != rel['release_record'] or not _pin_ok(rr):
        return why + ['the campaign release record %s is not the C12 record %s' % (rr.get('path'), rel['release_record'])]
    rec = json.load(open(rr['path']))
    if rec.get('revision') != rel['revision'] or camp.get('release') != rel['revision']:
        why.append('the campaign revision %s is not the C12 revision %s' % (camp.get('release'), rel['revision']))
    if camp.get('binary') != rel['build_dir'] + '/out-a/bin/arena-factory-production' or camp.get('binary_sha256') != (rec.get('binaries') or {}).get('arena-factory-production'):
        why.append('the campaign binary is not the C12 production binary')
    pf = camp.get('preflight_tool') or {}
    if pf.get('path') != rel['preflight'] or pf.get('sha256') != (rec.get('preflight') or {}).get('sha256'):
        why.append('the campaign preflight is not the C12 preflight')
    li = (rec.get('tools') or {}).get('lr-inspect')
    if not os.path.isfile(INSPECT) or sha(INSPECT) != li or (camp.get('inspect_tool') and camp['inspect_tool'] != {'path': INSPECT, 'sha256': li}):
        why.append('the lr-inspect %s is not the C12 lr-inspect %s' % (INSPECT, li))
    if q.get('sha256') != C12_Q01_SHA256:
        why.append('the campaign Q01 record sha256 is not the sealed C12 Q01 v2 record %s' % C12_Q01_SHA256[:12])
    sm = camp.get('source_manifest')
    if not os.path.isfile(rel['source_manifest']) or sha(rel['source_manifest']) != C12_SOURCE_MANIFEST_SHA256 or (
            sm is not None and not _pin_ok(sm, {'path': rel['source_manifest'], 'sha256': C12_SOURCE_MANIFEST_SHA256})):
        why.append('the C12 source manifest %s is not the signed manifest %s' % (rel['source_manifest'], C12_SOURCE_MANIFEST_SHA256[:12]))
    return why


def disclosure_violations(camp):
    """Science review MAJOR-5: a production campaign may start or resume a case only while factory/disclosures/ holds its selection
    disclosure (day9.factory.selection-disclosure.v1 naming this campaign and its exact CAMPAIGN.json sha256, with a disclosure text
    that re-hashes), so no catalogue built after one of its cases ever carries an undisclosed production episode. Fail closed."""
    for p in sorted(glob.glob(DISCLOSURES + '/*.json')):
        try:
            d = json.load(open(p))
        except ValueError:
            continue
        if d.get('schema') == SELECTION_DISCLOSURE_SCHEMA and d.get('campaign') == camp.get('campaign_id') and d.get('campaign_sha256') == camp.get('_sha256'):
            if not _pin_ok(d.get('disclosure')):
                return ['the selection disclosure %s of %s: its text does not re-hash to its pin' % (p, camp.get('campaign_id'))]
            scope = {c.get('case_id'): sorted(c.get('seeds') or []) for c in d.get('case_scope') or [] if isinstance(c, dict)}
            want = {c['case_id']: sorted((c.get('seeds') or {}).values()) for c in camp.get('cases') or []}
            if scope != want:   # PRODUCTION-V1: the sign-time disclosure scopes exactly the campaign's cases and seeds
                return ['the selection disclosure %s of %s: case_scope %s is not exactly the campaign cases and seeds %s' % (
                    p, camp.get('campaign_id'), scope, want)]
            return []
    return ['no selection disclosure (%s) of %s with campaign_sha256 %s is installed in %s: no case may start before it' % (
        SELECTION_DISCLOSURE_SCHEMA, camp.get('campaign_id'), str(camp.get('_sha256'))[:12], DISCLOSURES)]


def batch_only(camp):
    """Release review MAJOR-2: a campaign whose production.kind is PRODUCTION (or whose campaign_kind is DATASET_PRODUCTION) runs only
    inside batch-supervise of the BATCH.json that lists it. Structural (from the record), like is_production."""
    p = camp.get('production') if isinstance(camp, dict) else None
    return is_production(camp) and ((isinstance(p, dict) and p.get('kind') == 'PRODUCTION') or camp.get('campaign_kind') == 'DATASET_PRODUCTION')


def batch_runner_violations(camp, order=False):
    """[] unless a batch_only campaign is outside batch-supervise of its own batch: BATCH (set in-process by _batch_supervise only, never
    from the environment) must be its batch and list it. order: also every earlier member of that batch must be COMPLETE."""
    if not batch_only(camp):
        return []
    bid, cid = (camp.get('production') or {}).get('batch_id'), camp.get('campaign_id')
    ids = [c.get('campaign_id') for c in BATCH['camps']] if BATCH is not None else []
    if BATCH is None or BATCH['batch'].get('batch_id') != bid or cid not in ids:
        return ['%s is a PRODUCTION campaign (batch %s): only batch-supervise of approved/factory/batches/%s/BATCH.json may supervise it '
                '(use batch-start / batch-resume of that BATCH.json)' % (cid, bid, bid)]
    if not order:
        return []
    return ['%s: the earlier batch member %s is not COMPLETE (batch order)' % (cid, x['campaign_id'])   # no phase name: no 'STOP' here
            for x in BATCH['camps'][:ids.index(cid)] if load_state(x).get('phase') != 'COMPLETE']


def batch_record_violations(camp):
    """Release review MAJOR-2: a batch_only campaign may run only while approved/factory/batches/<batch_id>/BATCH.json exists, lists its
    exact CAMPAIGN.json bytes, and its BATCH-STATE phase is not HALTED / REFUSED / COMPLETE (final). [] for every other campaign."""
    if not batch_only(camp):
        return []
    bid, cid = (camp.get('production') or {}).get('batch_id'), camp.get('campaign_id')
    if not (isinstance(bid, str) and re.fullmatch(BATCH_ID_RE, bid)):
        return ['a PRODUCTION campaign names no batch_id %s (got %r): it can never run outside a batch' % (BATCH_ID_RE, bid)]
    bp = APPROVED + '/factory/batches/%s/BATCH.json' % bid
    if not os.path.isfile(bp):
        return ['no BATCH.json %s lists %s: a PRODUCTION campaign runs only inside its batch' % (bp, cid)]
    try:
        b = load_batch(bp)
    except (SystemExit, Exception) as e:
        return ['the BATCH.json %s of %s does not load: %s' % (bp, cid, str(e)[:300])]
    rows = [e for e in b.get('campaigns') or [] if isinstance(e, dict) and e.get('campaign_id') == cid]
    paths = [e.get('path') if os.path.isabs(e.get('path') or '') else APPROVED + '/' + (e.get('path') or '') for e in rows]
    why = []
    if len(rows) != 1 or paths[0] != camp.get('_path') or rows[0].get('sha256') != camp.get('_sha256'):
        why.append('the BATCH.json %s does not list %s at %s with its exact bytes %s' % (bp, cid, camp.get('_path'), str(camp.get('_sha256'))[:12]))
    ph = load_batch_state(b).get('phase')
    if ph in ('HALTED', 'REFUSED', 'COMPLETE'):
        why.append('batch %s is %s: none of its campaigns runs again (final)' % (bid, ph))
    return why


def production_violations(camp):
    """A production campaign may (continue to) run only while production_authority.campaign_violations(camp) is [] and its production
    block states policy.continuation none. Fail closed: a missing module, an exception, a module that does not recognise the campaign
    or a result that is not a list refuses. [] for every other campaign (the module is not even loaded)."""
    if not is_production(camp):
        return []
    p = camp.get('production')
    why = []
    if not isinstance(p, dict) or (p.get('policy') or {}).get('continuation') != 'none':
        why.append('the production block does not state policy.continuation none')
    if camp.get('campaign_kind') not in PRODUCTION_KINDS or not isinstance(p, dict) or p.get('kind') not in PRODUCTION_BLOCK_KINDS:
        why.append('campaign_kind %r / production.kind %r is not a production kind %s / %s' % (
            camp.get('campaign_kind'), p.get('kind') if isinstance(p, dict) else None, PRODUCTION_KINDS, PRODUCTION_BLOCK_KINDS))
    why += production_release_violations(camp)
    why += disclosure_violations(camp)
    why += batch_record_violations(camp)   # release review MAJOR-2: [] for a SMOKE campaign
    try:
        pa = _authority()
        if pa.is_production(camp) is not True:
            why.append('production_authority does not recognise %s as a production campaign' % camp.get('campaign_id'))
        got = pa.campaign_violations(camp, approved=APPROVED)
    except (SystemExit, Exception) as e:
        return why + ['the production authority could not be verified (fail closed): %s' % (str(e) or type(e).__name__)[:500]]
    if not isinstance(got, list):
        return why + ['production_authority.campaign_violations returned %s, not a list (fail closed)' % type(got).__name__]
    return why + ['production: %s' % x for x in got]


def production_attribution(camp):
    """The production attribution of a production campaign's cases (CASE-RESULT production; additive)."""
    p = camp.get('production') or {}
    return {'authority_id': (p.get('authority') or {}).get('id'), 'authority_sha256': (p.get('authority') or {}).get('sha256'),
            'grant_id': (p.get('grant') or {}).get('id'), 'kind': p.get('kind'), 'batch_id': p.get('batch_id'),
            'campaign_kind': camp.get('campaign_kind')}


def release_violations(camp):
    """C13 integration: a non-C12 campaign may start a case only while its release record verifies and still pins the campaign's
    binary, preflight, lr-inspect and queue admission tool. A C12 campaign: [] (unchanged)."""
    n = release_name(camp)
    if n == 'C12':
        return []
    fr = _load_sibling('factory_release_c14')
    try:
        rel = fr.load(n)
    except (fr.ReleaseError, SystemExit, Exception) as e:
        return ['release %s does not verify: %s' % (n, str(e)[:600])]
    why = []
    rr = rel['record']
    if (camp.get('release_record') or {}).get('sha256') != rel['record_sha256'] or camp.get('release') != rel['revision']:
        why.append('the campaign does not pin the adopted %s release record / revision' % n)
    if camp.get('binary_sha256') != rr['binaries']['arena-factory-production']:
        why.append('the campaign binary is not the %s production binary' % n)
    if (camp.get('preflight_tool') or {}).get('sha256') != rr['factory']['preflight']['sha256']:
        why.append('the campaign preflight is not the %s preflight' % n)
    for k, want in (('inspect_tool', rr['helpers']['lr-inspect']['sha256']), ('queue_admission', rr['factory']['queue_admission']['sha256'])):
        t = camp.get(k) or {}
        if t.get('sha256') != want or not os.path.isfile(t.get('path', '')) or sha(t['path']) != want:
            why.append('%s %s changed, missing or not the %s pin' % (k, t.get('path'), n))
    return why


QUEUE_ADMISSION_FAMILIES = ('F07', 'F08')


def apply_admission(sl, s, e, adm):
    """Records an admission precondition on a CASE-RESULT slot row; a non-PASS makes a trainable slot NOT_LOCAL_RESEARCH_TRAINABLE (reason
    in unmet, category re-derived by classify: REVIEW). Never touches another slot, never halts."""
    sl['queue_admission'] = adm
    if adm['verdict'] != 'PASS' and sl['local_research_verdict'] == 'LOCAL_RESEARCH_TRAINABLE':
        sl['local_research_verdict'] = 'NOT_LOCAL_RESEARCH_TRAINABLE'
        sl['unmet'] = list(sl['unmet'] or []) + ['C13 queue admission precondition %s %s (%s)' % (adm['rule'], adm['verdict'], adm['evidence']['path'])]
        sl['category'] = classify(s, dict(e, local_research_verdict='NOT_LOCAL_RESEARCH_TRAINABLE'))
    return sl


ADMISSION_HALT = ('MISSING', 'ERROR')   # D17: evidence-integrity stops; only FAIL (a scientific outcome) is record-and-continue


def queue_admission(camp, case, root, slot_seq, ev_dir):
    """C13: the queue admission precondition on one executed F07/F08 E2 stage (refuse-only). Returns {verdict, rule, evidence, ...}.
    The evidence file is written atomically, once: the tool writes a private temporary file that is renamed into place (0444); a
    crash, a timeout or a missing / unparseable output is recorded as verdict ERROR (which halts, D17)."""
    qa = camp['queue_admission']
    out = ev_dir + '/QUEUE-EFFECT-EVIDENCE.P%06d.json' % slot_seq
    if not os.path.exists(out):
        stage = root + '/episodes/P%06d' % slot_seq
        tmp = '%s/.QUEUE-EFFECT-EVIDENCE.P%06d.%d.tmp' % (ev_dir, slot_seq, os.getpid())
        if os.path.exists(tmp):
            os.remove(tmp)
        try:
            r = run([sys.executable, '-I', '-B', qa['path'], stage, camp['q01']['path'], '--out', tmp], timeout=900)
            err = (r.stdout + r.stderr)[-800:]
            rc = r.returncode
        except (subprocess.TimeoutExpired, OSError) as e:
            err, rc = 'the admission tool did not complete: %s' % str(e)[:600], None
        doc = None
        if os.path.isfile(tmp):
            try:
                doc = json.load(open(tmp))
            except ValueError:
                doc = None
        if isinstance(doc, dict) and doc.get('schema') == 'lr-queue-effect-evidence.v1' and doc.get('verdict') in ('PASS', 'FAIL', 'MISSING') \
                and (rc == 0) == (doc['verdict'] == 'PASS') and rc in (0, 4):
            os.chmod(tmp, 0o444)
            os.replace(tmp, out)
        else:
            if os.path.exists(tmp):
                os.remove(tmp)
            atomic_json(out, {'schema': 'lr-queue-effect-evidence.v1', 'verdict': 'ERROR', 'error': err, 'rc': rc}, ro=True)
    doc = json.load(open(out))
    rules = doc.get('rules')
    statuses = ({k: (v or {}).get('status') for k, v in rules.items()} if isinstance(rules, dict) else
                {str(x.get('id')): x.get('status') for x in rules or [] if isinstance(x, dict)})
    return {'rule': 'C13_QUEUE_EFFECT_EVIDENCE', 'verdict': doc.get('verdict') or 'ERROR', 'tool_sha256': qa['sha256'], 'rule_statuses': statuses,
            'not_pass': sorted(k for k, v in (doc.get('rules') or {}).items() if (v or {}).get('status') != 'PASS') if isinstance(doc.get('rules'), dict)
            else [x.get('id') for x in doc.get('rules') or [] if isinstance(x, dict) and x.get('status') != 'PASS'],
            'evidence': {'path': out, 'sha256': sha(out)}}


def admission_halt(adm):
    """D17 (delta review MAJOR-1): an evidence-integrity stop (HALT) when the overall verdict is MISSING or ERROR, OR when ANY rule
    status is MISSING or ERROR (a FAIL with a MISSING rule halts), or when a status is not PASS / FAIL. Only an overall FAIL whose
    every rule is PASS or FAIL is record-and-continue; PASS continues."""
    bad = sorted(k for k, v in (adm.get('rule_statuses') or {}).items() if v not in ('PASS', 'FAIL'))
    if adm['verdict'] in ADMISSION_HALT or adm['verdict'] not in ('PASS', 'FAIL') or bad:
        return 'C13 queue admission precondition %s %s%s (%s): evidence-integrity stop (DELEGATED-DECISIONS D17)' % (
            adm['rule'], adm['verdict'], (' with rules %s MISSING / ERROR' % bad) if bad else '', adm['evidence']['path'])
    return None


def _load_sibling(name):
    import importlib.util
    spec = importlib.util.spec_from_file_location('af_' + name, DS_TOOLS + '/' + name + '.py')
    m = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(m)
    return m


def _host_cohort():
    """X32 (U86): host_cohort.py, this tool's sibling, loaded once at import from this tool's own directory (DS_TOOLS may be redirected
    later); None when it is absent or does not load, and the host gate then refuses (fail closed)."""
    import importlib.util
    try:
        spec = importlib.util.spec_from_file_location('af_host_cohort', os.path.join(os.path.dirname(ME), 'host_cohort.py'))
        m = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(m)
        return m
    except (OSError, ImportError, SyntaxError, AttributeError):
        return None


HC = _host_cohort()   # the live host check; an offline test replaces HC.PROBE in-process with a recorded probe (never kubectl)


def host_gate_problems(camp, case):
    """X32 review F-3 / safety MINOR-1 (U86), read-only: before every case starts, the live host must be the cohort its signed authority
    carries (host_cohort.live_problems: the H21 CPU / memory / cluster identity and the H25 node and inotify facts), so a signed campaign whose
    cohort is not this host stops before the case unit, the root or any seed exists (the frozen H21 fires only at slot PREFLIGHT, after the
    claim). [] = this host is the cohort; a missing host_cohort.py, an unreadable authority or a probe error refuses (fail closed)."""
    if HC is None:
        return ['live host gate: host_cohort.py is not loadable beside %s (fail closed)' % ME]
    try:
        c = json.load(open(case['authority']['path']))['cohort']
        why = HC.live_problems(c)
        cid = c.get('runtime_cohort_id')
    except Exception as e:   # (any probe or record error refuses; never a crash of the supervisor)
        why, cid = ['%s: %s' % (type(e).__name__, str(e)[:300])], None
    return ['the live host is not the cohort %s of %s (U86 / H21 / H25): %s' % (cid, case.get('case_id'), '; '.join(why))] if why else []


def claim_host_gate(camp):
    """X32 review F-3 / safety MINOR-1 (U86): make_lr_c14_records.py sign-campaign (its bytes are sealed by the C14 release record, so it
    cannot carry the gate itself) writes CAMPAIGN.json and then calls claim(); for a compound campaign the live host must be the cohort
    of every case authority before any seed is claimed. None = claim; else the refusal (CAMPAIGN.json written, no seed claimed).
    factory_plan.sign gates every other campaign itself, before its first write and again immediately before CAMPAIGN.json and claim()."""
    if not is_compound_campaign(camp):
        return None
    why = [x for c in camp.get('cases') or [] for x in host_gate_problems(camp, c)]
    if not why:
        return None
    cid = camp.get('campaign_id')
    return ('records written (GO, configs, authorizations, CAMPAIGN.json), no seed claimed; remove approved/GO-%s.json and approved/factory/%s/ '
            'before re-sign: %s' % (cid, cid, '; '.join(why)[:2000]))


def may_start(camp, case):
    """A case that may still be started: no root, no CASE_START, not excluded by an operator continuation."""
    started = any(e['kind'] == 'CASE_START' and e.get('case') == case['case_id'] for e in events(camp))
    return not os.path.lexists(ROOTS + '/' + case['case_id']) and not started and exclusion(camp, case) is None


_PRESEED_CACHE = {}


def preseed_check(camp, case):
    """PRESEED-GATE-V1: the campaign-pinned pre-seed gate on the case's signed config bytes, as its own process. Fail closed: a
    missing or changed gate or binary, an error or a refusal is a refusal. Cached per (gate sha, config sha) within one process."""
    pg = camp.get('preseed_gate') or {}
    if not pg:
        return {'verdict': 'REFUSED', 'reasons': ['the campaign pins no pre-seed feasibility gate (%s); no further case may start' % PRESEED_SCHEMA]}
    bad = []
    if pg.get('schema') != PRESEED_SCHEMA or not os.path.isfile(pg.get('path', '')) or sha(pg['path']) != pg.get('sha256'):
        bad.append('pre-seed gate %s changed or missing' % pg.get('path'))
    for name, b in sorted((pg.get('binaries') or {}).items()):
        if not os.path.isfile(b.get('path', '')) or sha(b['path']) != b.get('sha256'):
            bad.append('pre-seed gate binary %s changed or missing' % name)
    if not os.path.isfile(case['config']):
        bad.append('%s config missing' % case['case_id'])
    if bad:
        return {'verdict': 'REFUSED', 'reasons': bad}
    signed = (pg.get('results') or {}).get(case['case_id']) or {}
    if signed.get('verdict') != 'PASS' or signed.get('config_sha256') != sha(case['config']):
        return {'verdict': 'REFUSED', 'reasons': ['%s has no signing-time pre-seed gate PASS on these config bytes' % case['case_id']]}
    key = (pg['sha256'], sha(case['config']))
    if key not in _PRESEED_CACHE:
        work = tempfile.mkdtemp(prefix='preseed-%s-' % case['case_id'])
        try:
            r = run([sys.executable, '-I', '-B', pg['path'], case['config'], '--workdir', work + '/w'], timeout=1800)
        finally:
            shutil.rmtree(work, ignore_errors=True)
        try:
            doc = json.loads(r.stdout)
        except ValueError:
            doc = {'verdict': 'ERROR', 'error': r.stderr[-500:]}
        v = doc.get('verdict')
        ok = (r.returncode, v) in ((0, 'PASS'), (4, 'REFUSED')) and doc.get('config_sha256') == key[1] and doc.get('tool_sha256') == key[0]
        _PRESEED_CACHE[key] = {'verdict': v if ok else 'ERROR', 'reasons': doc.get('reasons') or [doc.get('error') or 'gate rc %d' % r.returncode],
                               'doc': doc, 'rc': r.returncode}
    return _PRESEED_CACHE[key]


def preseed_violations(camp):
    why = []
    for c in camp['cases']:
        if may_start(camp, c):
            g = preseed_check(camp, c)
            if g['verdict'] != 'PASS':
                why.append('%s pre-seed gate %s: %s' % (c['case_id'], g['verdict'], '; '.join(g['reasons'])[:1500]))
    return why


def f01v_violations(camp):
    """PV-F01V-1 (P9): an F01 case may start only with the signing-time PASS of the F01 target-observability screen on its exact signed
    config bytes (CAMPAIGN.json f01_visibility, written by factory_plan.py sign), the screen tool and the adopted rule record still
    re-hashing to the campaign pins. [] for a campaign with no F01 case that may still start (every other campaign is unchanged)."""
    f01 = [c for c in camp['cases'] if c.get('code') == 'F01' and may_start(camp, c)]
    if not f01:
        return []
    blk = camp.get('f01_visibility') if isinstance(camp.get('f01_visibility'), dict) else {}
    pol = blk.get('policy') if isinstance(blk.get('policy'), dict) else {}
    res = blk.get('results') if isinstance(blk.get('results'), dict) else {}
    why = []
    for k in ('tool', 'record'):
        x = pol.get(k) if isinstance(pol.get(k), dict) else {}
        if not (isinstance(x.get('path'), str) and os.path.isfile(x['path']) and sha(x['path']) == x.get('sha256')):
            why.append('the PV-F01V-1 %s %s is not its pinned bytes (fail closed)' % (k, x.get('path')))
    th = pol.get('theta')
    if pol.get('rule_id') != 'PV-F01V-1' or not isinstance(pol.get('rule_sha256'), str) or isinstance(th, bool) or not isinstance(th, float):
        why.append('the campaign pins no PV-F01V-1 policy (rule id, rule sha256, theta)')
    for c in f01:
        x = res.get(c['case_id']) if isinstance(res.get(c['case_id']), dict) else {}
        p = x.get('p_obs')
        if x.get('verdict') != 'PASS' or x.get('rule_sha256') != pol.get('rule_sha256') or not os.path.isfile(c['config']) \
                or x.get('config_sha256') != sha(c['config']) or isinstance(p, bool) or not isinstance(p, (int, float)) \
                or not isinstance(th, float) or not p >= th:
            why.append('%s (F01) has no signed PV-F01V-1 (P9) PASS on its config bytes (verdict %r, P_obs %r): it may not start'
                       % (c['case_id'], x.get('verdict'), p))
    return why


def snapshot_tool():
    """MINOR-4 (D2 final verification): the exact supervisor bytes that finalize a case are kept (write-once, 0444)."""
    snaps = FACTORY + '/tool-snapshots'
    os.makedirs(snaps, exist_ok=True)
    h = sha(ME)
    p = snaps + '/arena_factory.%s.py' % h[:8]
    if not os.path.exists(p):
        shutil.copyfile(ME, p + '.tmp')
        os.chmod(p + '.tmp', 0o444)
        os.replace(p + '.tmp', p)
    if sha(p) != h:
        raise SystemExit('tool snapshot %s does not hold this tool (%s)' % (p, h))
    return {'path': p, 'sha256': h}


def pin_violations(camp):
    why, pins = [], load_pins(camp)
    for c in camp['cases']:
        pinned = pins.get(c['case_id'])
        if pinned and (not os.path.isfile(c['config']) or pinned != {'config': sha(c['config']), 'authorization': sha(c['authorization'])}):
            why.append('%s config/authorization bytes changed since the supervisor first pinned them' % c['case_id'])
    return why


def load_pins(camp):
    p = cdir(camp) + '/PINS.json'
    return json.load(open(p)) if os.path.exists(p) else {}


def first_root_time(camp):
    ts = []
    for c in camp['cases']:
        p = ROOTS + '/%s/ledger/E0001.jsonl' % c['case_id']
        if os.path.isfile(p):
            with open(p) as f:
                l = f.readline()
            if l.strip():
                ts.append(json.loads(l)['at'][:19] + 'Z')
    return min(ts) if ts else None


def load_state(camp):
    p = cdir(camp) + '/STATE.json'
    return json.load(open(p)) if os.path.exists(p) else {}


def save_state(camp, **upd):
    st = load_state(camp)
    st.update(upd, campaign=camp['campaign_id'], campaign_sha256=camp['_sha256'], updated_at=now())
    atomic_json(cdir(camp) + '/STATE.json', st)
    return st


def claim(camp):
    """Append-only, locked: the campaign's seeds are claimed once; another campaign's claim on any of them refuses. X32 review F-3 / safety
    MINOR-1: a compound (C14) campaign is claimed only when the live host is the cohort of every case authority (claim_host_gate)."""
    why = claim_host_gate(camp)
    if why:
        raise SystemExit(why)
    os.makedirs(FACTORY, exist_ok=True)
    with open(FACTORY + '/CLAIMS.lock', 'a') as lk:
        fcntl.flock(lk, fcntl.LOCK_EX)
        have = claims()
        seeds = [s for c in camp['cases'] for s in c['seeds'].values()]
        clash = {s: have[s]['campaign'] for s in seeds if s in have and have[s]['campaign'] != camp['campaign_id']}
        if clash:
            raise SystemExit('seeds already claimed by another campaign: %s' % clash)
        if not all(s in have for s in seeds):
            append_line(CLAIMS, json.dumps({'at': now(), 'campaign': camp['campaign_id'], 'campaign_sha256': camp['_sha256'],
                                            'seeds': seeds, 'cases': [c['case_id'] for c in camp['cases']]}, sort_keys=True))


# ---------------------------------------------------------------- per-case gates, unit, finalisation

def pre_case_gates(camp, case):
    why = list(validate(camp))  # supervisor review MINOR-1: the signed records are re-validated before every case
    lim = camp['limits']
    if os.path.lexists(GLOBAL_STOP):
        why.append('global STOP file present')
    if os.path.lexists(cdir(camp) + '/STOP'):
        why.append('campaign STOP requested')
    if active_lr_units():
        why.append('another lr-* unit is active: %s' % active_lr_units())
    if controller_procs():
        why.append('an arena-factory-production d9 process is running (pids %s)' % controller_procs())
    ns, pv = kube_count('ns', 'arena-ep-'), kube_count('pv')
    if ns is None or pv is None:
        why.append('cluster not readable (kubectl failed)')
    elif ns or pv:
        why.append('cluster not clean: %d arena-ep namespaces, %d PVs' % (ns, pv))
    why += host_gate_problems(camp, case)   # X32 review F-3 / safety MINOR-1: the live host is the case authority's cohort (read-only)
    need = lim['disk_floor_gib'] + 2 * lim['per_slot_worst_gib']
    if disk_free_gib() < need:
        why.append('disk free %.1f GiB < floor %d + 2 x %d GiB' % (disk_free_gib(), lim['disk_floor_gib'], lim['per_slot_worst_gib']))
    m = mem_gib_or_none()   # R-5 E3: an unreadable /proc/meminfo is never read as plenty (production: the host gate HOLDs on it)
    if m is not None and m < 8:
        why.append('memory available %.1f GiB < 8 GiB' % m)
    elif m is None and not is_production(camp):
        why.append('memory available unreadable (/proc/meminfo): fail closed')
    if os.path.lexists(ROOTS + '/' + case['case_id']):
        why.append('root %s exists (an attempted case is never re-run)' % case['case_id'])
    g = preseed_check(camp, case)   # PRESEED-GATE-V1: refuse = HALT before the case unit, the root or any seed exists
    if g['verdict'] != 'PASS':
        why.append('pre-seed feasibility gate %s for %s: %s' % (g['verdict'], case['case_id'], '; '.join(g['reasons'])[:1500]))
    st = load_state(camp)
    t0 = st.get('first_case_started_at')
    if t0:
        el = (datetime.datetime.now(datetime.timezone.utc) - datetime.datetime.fromisoformat(t0.replace('Z', '+00:00'))).total_seconds()
        if el > lim.get('campaign_wallclock_max_hours', 12) * 3600:
            why.append('campaign wall-clock budget %d h exhausted' % lim.get('campaign_wallclock_max_hours', 12))
    why += batch_gates()   # PRODUCTION-V1: [] outside batch-supervise
    why += batch_runner_violations(camp, order=True)   # release review MAJOR-2: [] for every campaign that is not batch_only
    why += continuation_refusals(camp)   # R-5 E4: an unbound / forbidden CONTINUATION record is a durable HALT-class refusal
    if is_production(camp) and not why:   # only alone: a HALT reason is never masked as STOPPED by the catalogue STOP
        why += catalogue_status_problems()   # AUTONOMY-V1 (R-2 item 1): a refused catalogue build STOPS the next case
    return why


def stop_requests(camp):
    """R-5 E2: the STOP requests that stand against this campaign now: the global STOP, its campaign STOP and, for a production campaign,
    its batch STOP (the running batch's, else the batch that lists it). Each reason contains 'STOP' (a STOP is never a HALT). Read-only."""
    why = []
    if os.path.lexists(GLOBAL_STOP):
        why.append('global STOP file present')
    if os.path.lexists(cdir(camp) + '/STOP'):
        why.append('campaign STOP requested')
    b = BATCH['batch'] if BATCH is not None else None
    if b is None and is_production(camp):
        try:
            b = batch_of(camp)
        except (SystemExit, Exception):   # an unloadable batch record is refused elsewhere; never a crash here
            b = None
    if b is not None and os.path.lexists(bdir(b) + '/STOP'):
        why.append('batch STOP requested')
    return why


# R-5 A4-4: the STOP class of a gate reason is structural: exactly one of the reasons the STOP checks themselves produce (or the catalogue
# STOP prefix), never any reason that merely contains the text 'STOP'. Any other reason is HALT-class and a HALT always wins.
STOP_REASONS = ('global STOP file present', 'campaign STOP requested', 'batch STOP requested')
STOP_REASON_PREFIXES = ('catalogue STOP: ',)


def is_stop_reason(x):
    return isinstance(x, str) and (x in STOP_REASONS or x.startswith(STOP_REASON_PREFIXES))


def gate_phase(reasons):
    """STOPPED only when every gate reason is STOP-class; otherwise HALTED (a HALT reason is never masked by a STOP)."""
    return 'STOPPED' if reasons and all(is_stop_reason(x) for x in reasons) else 'HALTED'


# ---------------------------------------------------------------- AUTONOMY-V1 host readiness gate and bounded HOLD (P-1)
# Before every production case start, after pre_case_gates passed (every floor, STOP, authority, integrity, cluster-clean and deadline
# gate is unchanged and still HALTs or STOPs): balloon 0, MemAvailable >= 50 GiB, 3 nodes Ready, disk >= 50 GiB and no git lock in a
# protected repository (the RUNBOOK-PRODUCTION-V1 host pre-check, formerly run by hand). A failing host gate is a durable, recorded
# HOLD: no case unit is installed or started while it holds. The HOLD re-runs pre_case_gates on every poll (a STOP, floor, deadline or
# integrity reason still STOPs or HALTs), releases only when the batch's signed limits.host_gate.auto_recover is true and the host gate
# passes, and otherwise ends STOPPED when it expires (resumable by an operator batch-resume, which re-runs every gate). A batch's signed
# limits.host_gate may only tighten these values.
HOST_GATE_DEFAULTS = {'mem_available_min_gib': 50, 'balloon_kb_max': 0, 'nodes_ready': 3, 'disk_free_min_gib': 50,
                      'hold_max_minutes': 30, 'poll_s': 30, 'auto_recover': False}
PROTECTED_REPOS = (H + '/autonomous-historical-lab-vm-2', H + '/autonomous-historical-lab-vm-1')
# R-5 E3 (host-memory balloon): R-4 measured a balloon excursion rising to ~46 GiB (MemAvailable down to 12.4 GiB) over ~90 s that then
# cleared within one 15 s sample (R4-LIVE/hostmem-15s.tsv, gate-C12/4-excursion-wait.log). A HOLD therefore releases (auto_recover only)
# only after the host gate passed on consecutive samples spanning at least HOST_GATE_SETTLE_S (never fewer than
# HOST_GATE_SETTLE_MIN_SAMPLES samples): one clean sample between two dirty ones never starts a case mid-excursion. Stated values: N = 5
# consecutive clean polls at the default poll_s 30 (window 120 s; poll_s 15 -> N = 9), longer than the >= 90 s of continuously rising
# balloon the tsv recorded (7 dirty 15 s samples, 15:50:13-15:51:43Z) and than the 2 min the R-4 gate resume waited for the host to clear.
# A dirty sample restarts the count; flaps never move the HOLD's start, so its expiry (hold_max_minutes) is fixed and an unsettled host at
# expiry ends STOPPED. These add a condition; no floor or signed field changes.
HOST_GATE_SETTLE_S = 120
HOST_GATE_SETTLE_MIN_SAMPLES = 3
# R-5 E2 in-run rule: a host gate that fails while a case unit runs NEVER stops the case. The running step's own guard enforces the
# memory floors (its M1 trip, monitor RED -> abort; the supervisor watchdog backstops a guard that does not act), so the supervisor
# only records HOST_DEGRADED_IN_RUN / HOST_RECOVERED_IN_RUN (balloon and MemAvailable, read from /proc) and the next case start is gated
# by the pre-case host gate and its HOLD as usual.
HOST_IN_RUN_EVENTS = ('HOST_DEGRADED_IN_RUN', 'HOST_RECOVERED_IN_RUN')


def host_gate_record_problems(batch):
    g = (batch.get('limits') or {}).get('host_gate')
    if g is None:
        return []
    if not isinstance(g, dict) or set(g) - set(HOST_GATE_DEFAULTS):
        return ['limits.host_gate %r has unknown fields (allowed %s)' % (g, sorted(HOST_GATE_DEFAULTS))]
    why = []
    num = lambda k: isinstance(g[k], (int, float)) and not isinstance(g[k], bool)
    for k, ok in (('mem_available_min_gib', lambda: num('mem_available_min_gib') and g['mem_available_min_gib'] >= 50),
                  ('balloon_kb_max', lambda: num('balloon_kb_max') and g['balloon_kb_max'] == 0),
                  ('nodes_ready', lambda: g['nodes_ready'] == 3 and not isinstance(g['nodes_ready'], bool)),
                  ('disk_free_min_gib', lambda: num('disk_free_min_gib') and g['disk_free_min_gib'] >= 50),
                  ('hold_max_minutes', lambda: num('hold_max_minutes') and 1 <= g['hold_max_minutes'] <= 60),
                  ('poll_s', lambda: num('poll_s') and 5 <= g['poll_s'] <= 300),
                  ('auto_recover', lambda: isinstance(g['auto_recover'], bool))):
        if k in g and not ok():
            why.append('limits.host_gate.%s %r weakens or breaks the host gate' % (k, g[k]))
    return why


def host_gate_policy(batch):
    pol = dict(HOST_GATE_DEFAULTS, **((batch or {}).get('limits') or {}).get('host_gate') or {})
    if pol.get('auto_recover') is True and not autonomy_permits('host_auto_recover', batch):   # P-1: only under an adopted, reviewed policy
        pol['auto_recover'] = False
    return pol


def balloon_kb():
    """The balloon in kB from /proc/meminfo; None when the file is unreadable or has no parseable Balloon line (R-5 A4-9: never 0, which
    would read an unknown balloon as none; host_gate_reasons HOLDs on None)."""
    try:
        for l in open('/proc/meminfo'):
            if l.startswith('Balloon:'):
                return int(l.split()[1])
    except (OSError, ValueError, IndexError):
        return None
    return None


def mem_gib_or_none():
    """MemAvailable in GiB, or None when /proc/meminfo is unreadable or has no MemAvailable line (R-5: never read as plenty or crash)."""
    try:
        for l in open('/proc/meminfo'):
            if l.startswith('MemAvailable:'):
                return mem_available_gib()
    except (OSError, ValueError, IndexError):
        return None
    return None


def nodes_ready():
    try:
        r = run(['kubectl', '--context', KCTX, 'get', 'nodes', '--no-headers'], timeout=60)
    except Exception:   # an unreadable cluster is not ready (HOLD; pre_case_gates' own kubectl reads still decide HALT)
        return None
    if r.returncode != 0:
        return None
    return sum(1 for l in r.stdout.splitlines() if len(l.split()) > 1 and l.split()[1] == 'Ready')


def git_locks():
    n = 0
    for r in PROTECTED_REPOS:
        g = r + '/.git'
        if os.path.isfile(g):
            g = os.path.join(r, open(g).read().split('gitdir:', 1)[-1].strip())   # a relative worktree gitdir is relative to the repository
        n += sum(1 for dp, _, fs in os.walk(g) if dp.count(os.sep) - g.count(os.sep) < 3 for f in fs if f.endswith('.lock')) if os.path.isdir(g) else 0
    return n


def host_gate_reasons(pol):
    """The HOLD-class host reasons ([] = the host is ready)."""
    why = []
    b, m, n, d, k = balloon_kb(), mem_gib_or_none(), nodes_ready(), disk_free_gib(), git_locks()
    if b is None:   # R-5 A4-9: an unknown balloon is not ready (fail closed)
        why.append('balloon unreadable (no Balloon line in /proc/meminfo, or the file is unreadable)')
    elif b > pol['balloon_kb_max']:
        why.append('balloon %d kB > %d kB' % (b, pol['balloon_kb_max']))
    if m is None:
        why.append('MemAvailable unreadable (/proc/meminfo)')
    elif m < pol['mem_available_min_gib']:
        why.append('MemAvailable %.1f GiB < %s GiB' % (m, pol['mem_available_min_gib']))
    if n != pol['nodes_ready']:
        why.append('nodes Ready %s != %d' % (n, pol['nodes_ready']))
    if d < pol['disk_free_min_gib']:
        why.append('disk free %.1f GiB < %s GiB' % (d, pol['disk_free_min_gib']))
    if k:
        why.append('%d git lock file(s) in a protected repository' % k)
    return why


def host_hold(camp, case):
    """None when the host is ready (at once, or after an auto_recover release); otherwise (phase, reasons) with phase STOPPED or HALTED."""
    batch = BATCH['batch'] if BATCH else {}
    pol = host_gate_policy(batch)
    r = host_gate_reasons(pol)
    if not r:
        return None
    cid, t0 = case['case_id'], time.time()
    prev = load_state(camp).get('hold') or {}
    # review-eng MINOR: a restarted supervisor keeps the HOLD's original expiry. R-5 E2: only a HOLD that never ended (its supervisor died
    # holding it); a HOLD that ended (expired / ended by a gate) and was then resumed by the operator is a new, fully bounded HOLD
    keep = prev.get('case') == cid and prev.get('started_epoch') and not prev.get('ended_at')
    if keep:
        t0 = float(prev['started_epoch'])
    need = host_gate_settle_samples(pol)
    hold = {'case': cid, 'reasons': r, 'started_at': prev.get('started_at') if keep else now(),
            'started_epoch': t0, 'policy': pol, 'release_needs_clean_samples': need,
            'expires_at': datetime.datetime.fromtimestamp(t0 + pol['hold_max_minutes'] * 60, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')}
    save_state(camp, phase='HOLD', current_case=cid, hold=hold, reasons=r)
    event(camp, 'HOLD_STARTED', **hold)
    if BATCH:
        save_batch_state(batch, phase='HOLD', hold=dict(hold, campaign=camp['campaign_id']))
        batch_event(batch, 'HOLD_STARTED', campaign=camp['campaign_id'], **hold)
    ledger('%s HOLD before %s (no case started): %s' % (camp['campaign_id'], cid, '; '.join(r)))
    last, clean = r, 0

    def ended(outcome, reasons):   # R-5 E2: the HOLD's end is durable (a later resume starts a new, bounded HOLD)
        h = dict(hold, ended_at=now(), outcome=outcome, end_reasons=reasons)
        save_state(camp, hold=h)
        if BATCH:
            save_batch_state(batch, hold=dict(h, campaign=camp['campaign_id']))
    while True:
        time.sleep(pol['poll_s'])
        g = pre_case_gates(camp, case)
        if g:
            event(camp, 'HOLD_ENDED_BY_GATE', case=cid, reasons=g)
            ended('ENDED_BY_GATE', g)
            return gate_phase(g), g
        r = host_gate_reasons(pol)
        clean = clean + 1 if not r else 0   # R-5 E3: consecutive clean samples; any dirty sample restarts the settle count
        if r != last:
            event(camp, 'HOLD_POLL', case=cid, reasons=r, clean_samples=clean)
            last = r
        if not r and pol['auto_recover'] is True and clean >= need:
            event(camp, 'HOLD_RELEASED', case=cid, held_s=round(time.time() - t0), clean_samples=clean)
            save_state(camp, phase='SUPERVISING', hold=None, reasons=[])
            if BATCH:
                save_batch_state(batch, phase='SUPERVISING', hold=None)
                batch_event(batch, 'HOLD_RELEASED', campaign=camp['campaign_id'], case=cid)
            return None
        if time.time() - t0 > pol['hold_max_minutes'] * 60:
            why = ['host HOLD expired after %s min: %s' % (pol['hold_max_minutes'], '; '.join(r) if r else
                                                           'the host recovered but limits.host_gate.auto_recover does not permit an automatic release'
                                                           if pol['auto_recover'] is not True else
                                                           'the host gate passed on only %d of the %d consecutive samples a release needs' % (clean, need))]
            event(camp, 'HOLD_EXPIRED', case=cid, reasons=why)
            ended('EXPIRED', why)
            return 'STOPPED', why


def host_gate_settle_samples(pol):
    """R-5 E3: the consecutive clean host-gate samples a HOLD release needs: spanning HOST_GATE_SETTLE_S at the policy's poll interval
    (poll_s 30 -> 5 samples, 120 s; poll_s 15 -> 9), never fewer than HOST_GATE_SETTLE_MIN_SAMPLES."""
    p = int(pol['poll_s'])
    return max(HOST_GATE_SETTLE_MIN_SAMPLES, -(-HOST_GATE_SETTLE_S // p) + 1)


def host_in_run(camp, case):
    """R-5 E2 in-run rule (record only; never stops a case): one evaluation of the cheap memory part of the host gate (balloon, MemAvailable)
    while the case unit runs. A transition is recorded once (HOST_DEGRADED_IN_RUN / HOST_RECOVERED_IN_RUN) and the current reading is kept
    in STATE host_in_run for status. Returns the reasons ([] = clean)."""
    pol = host_gate_policy(BATCH['batch'] if BATCH else {})
    why = []
    b, m = balloon_kb(), mem_gib_or_none()
    if b is None or b > pol['balloon_kb_max']:
        why.append('balloon %s kB > %d kB' % (b if b is not None else 'unreadable', pol['balloon_kb_max']))
    if m is None or m < pol['mem_available_min_gib']:
        why.append('MemAvailable %s GiB < %s GiB' % ('%.1f' % m if m is not None else 'unreadable', pol['mem_available_min_gib']))
    cid = case['case_id']
    last = next((e['kind'] for e in reversed(events(camp)) if e['kind'] in HOST_IN_RUN_EVENTS and e.get('case') == cid), None)
    if why and last != 'HOST_DEGRADED_IN_RUN':
        event(camp, 'HOST_DEGRADED_IN_RUN', case=cid, reasons=why, action='none (the running case is never stopped for the host gate; '
              'its guard enforces the memory floors; the next case start is gated)')
        ledger('%s host gate failing while %s runs (recorded only, the case is not stopped): %s' % (camp['campaign_id'], cid, '; '.join(why)))
    elif not why and last == 'HOST_DEGRADED_IN_RUN':
        event(camp, 'HOST_RECOVERED_IN_RUN', case=cid)
    if why or last == 'HOST_DEGRADED_IN_RUN':
        save_state(camp, host_in_run={'case': cid, 'at': now(), 'reasons': why})
    return why


def d9_check(camp, case):
    cfg, az = case['config'], case['authorization']
    env = dict(os.environ, ARENA_MINIO_IMAGE_CONTRACT='arena.minio-image.v2')
    r = run([camp['binary'], 'd9-check', '-config', cfg, '-config-sha', sha(cfg), '-authorization', az, '-authorization-sha', sha(az),
             '-authorized-by', camp['approved_by']], env=env)
    try:
        d = json.loads(r.stdout)
    except ValueError:
        return {'verdict': 'UNPARSEABLE', 'rc': r.returncode, 'stderr': r.stderr[-500:]}
    bad = [(x['name'], x['status']) for x in d.get('checks', []) if x['status'] not in ('PASS', 'HUMAN_GATE', 'NOT_OBSERVED_OFFLINE')]
    ok = r.returncode == 0 and d.get('verdict') == 'PASS' and not bad
    return {'verdict': 'PASS' if ok else 'REFUSED', 'rc': r.returncode, 'not_pass': bad, 'report': d}


F06_PRE = ('# F06 bad-deploy cross-check (adopted preflight check 10): refuses a config whose bad image, recipe, revision, records or\n'
           '# frozen-driver admission do not bind the C12 bad-deploy release records, before any root, world or seed exists.\n'
           'ExecStartPre=/usr/bin/python3 -I -B %h/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1/tools/lr_bad_deploy_crosscheck.py {config} '
           '%h/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1/evidence/{case}/BAD-DEPLOY-CROSSCHECK-UNIT.json\n')


def render_case_unit(camp, case):
    short = camp['release'][:12]
    text = _render_case_unit(camp, case, short)
    # Check 10 runs for every case of a campaign that carries an F06 binding (F06 review MINOR-7: keyed on the campaign, not
    # only the row; NOT_APPLICABLE exits 0 for other families), and for any F06 row.
    if camp.get('f06_binding') or case.get('actuator') == 'F-BAD-DEPLOY' or case.get('code') == 'F06':
        if not os.path.isfile(TOOLS + '/lr_bad_deploy_crosscheck.py'):
            raise SystemExit('F06 case unit needs the adopted tools/lr_bad_deploy_crosscheck.py')
        anchor = 'Type=exec\n'
        text = text.replace(anchor, F06_PRE.format(config=case['config'], case=case['case_id']) + anchor, 1)
    if is_production(camp):   # R-5 amendment 1 (D-16): a production case unit is also conditioned on its campaign and batch STOP paths
        g = 'ConditionPathExists=!%h/day9-ops/nine-family-v1/STOP\n'
        extra = 'ConditionPathExists=!%s/STOP\n' % cdir(camp)
        bid = (camp.get('production') or {}).get('batch_id')
        if isinstance(bid, str) and re.fullmatch(BATCH_ID_RE, bid):
            extra += 'ConditionPathExists=!%s/STOP\n' % bdir({'batch_id': bid})
        text = text.replace(g, g + extra, 1)
    return text


def _render_case_unit(camp, case, short):
    tmpl = CASE_UNIT
    n = release_name(camp)
    if n != 'C12':
        # C13 integration: the same unit with the release's name and preflight (its ExecStart is build/<short> of the release)
        pf = os.path.basename(camp['preflight_tool']['path'])
        if not re.fullmatch(r'lr_image_preflight_c1\d\.py', pf):
            raise SystemExit('the campaign preflight %r is not a release preflight' % pf)
        tmpl = CASE_UNIT.replace('tools/lr_image_preflight_c12.py', 'tools/' + pf).replace('C12', n).replace(
            'human-started, never auto-restarted', 'started under delegated operator authority, never auto-restarted').replace(
            'Installed per step ONLY after the matching human GO record', 'Installed per step ONLY after the matching delegated GO record')
    if case.get('episode_shape') == FO:   # FO-1: the comment line names the shape (CASE_UNIT and every PAIR render are unchanged)
        tmpl = tmpl.replace('E1/E2 pair', 'FO-1 fault-only E2 (one CONTROLLED_FAULT slot)')
    return tmpl.format(go=camp['go_record'].replace('.json', ''), campaign=camp['campaign_id'], order=case['order'], count=len(camp['cases']),
                            case=case['case_id'], code=case['code'], family=case['family'], short=short, config=case['config'],
                            config_sha=sha(case['config']), authz=case['authorization'], authz_sha=sha(case['authorization']), who=camp['approved_by'])


def install_case_unit(camp, case):
    text = render_case_unit(camp, case)
    u = UNIT_DIR + '/' + unit_name(case)
    inst = LR + '/units/%s.INSTALLED' % unit_name(case)
    if os.path.exists(u) and open(u).read() != text:
        raise SystemExit('%s exists with different content' % u)
    if os.path.exists(inst) and open(inst).read() != text and open(inst).read().split('\n', 1)[1] != text.split('\n', 1)[1]:
        raise SystemExit('%s exists with different content' % inst)
    if not os.path.exists(u):
        with open(u, 'x') as f:
            f.write(text)
    if not os.path.exists(inst):
        with open(inst, 'x') as f:
            f.write(text)
        os.chmod(inst, 0o444)
    run(['systemctl', '--user', 'daemon-reload'])
    return u, sha(u)


def wait_unit(camp, case):
    unit = unit_name(case)
    while True:
        s = unit_show(unit)
        if s.get('ActiveState') not in ('active', 'activating', 'deactivating', 'reloading'):
            return s
        save_state(camp, phase='RUNNING', current_case=case['case_id'], heartbeat_at=now(), unit_state=s.get('ActiveState'))
        if is_production(camp):   # AUTONOMY-V1: the supervisor-side guard watchdog (backstop of the runner / controller dead-man)
            watchdog_tick(camp, case)
        time.sleep(POLL_S)


# AUTONOMY-V1 watchdog. The guard of the running step writes state/GUARD-HEARTBEAT and a hash-chained GUARD-LEDGER; runner.py and the
# Go controller (B04, heartbeat_stale_seconds) stop the step on a stale heartbeat. The supervisor is the outer backstop with looser
# bounds: it SIGINTs the case unit (the existing stop --now path; the case then finalizes and HALTS) when the running step's heartbeat
# is older than 2 x heartbeat_stale_seconds + WATCHDOG_MARGIN_S, absent past guard_start_grace_seconds + WATCHDOG_MARGIN_S, not a
# regular file, or when the guard has decided an abort (monitor RED) and the unit is still active past the guard's own abort and cleanup
# waits. Any watchdog error SIGINTs (fail closed). Bounds come from the case's signed config.
WATCHDOG_MARGIN_S = 60
WATCHDOG_DEFAULTS = {'heartbeat_stale_seconds': 45, 'guard_start_grace_seconds': 300}


def guard_records(path):
    """The complete records of a guard ledger (a partial last line being written is ignored)."""
    out = []
    with open(path) as f:
        for line in f:
            if line.endswith('\n'):
                out.append(json.loads(line))
    return out


def running_step(root):
    """(state_dir, ledger records) of the step whose guard started and has not finished, or (None, None)."""
    found = []
    for sd in sorted(glob.glob(root + '/episodes/P*/state') + glob.glob(root + '/episodes/P*/gate-a*/state')):
        lp = sd + '/GUARD-LEDGER.jsonl'
        if os.path.isfile(lp):
            recs = guard_records(lp)
            stages = {r.get('stage') for r in recs}
            if 'GUARD_STARTED' in stages and 'GUARD_FINISHED' not in stages:
                found.append((recs[0].get('at') or '', sd, recs))
    if not found:
        return None, None
    _, sd, recs = max(found)   # review-eng MINOR: the step started last is the running one (a dead earlier guard never blames it)
    return sd, recs


def watchdog_reason(camp, case, at=None):
    """Why the supervisor must stop the running case unit now, or None."""
    t = at or time.time()
    cfg = json.load(open(case['config'])).get('stage') or {}
    stale = 2 * int(cfg.get('heartbeat_stale_seconds') or WATCHDOG_DEFAULTS['heartbeat_stale_seconds']) + WATCHDOG_MARGIN_S
    grace = int(cfg.get('guard_start_grace_seconds') or WATCHDOG_DEFAULTS['guard_start_grace_seconds']) + WATCHDOG_MARGIN_S
    sd, recs = running_step(ROOTS + '/' + case['case_id'])
    if sd is None:
        return None
    started = datetime.datetime.fromisoformat(recs[0]['at'].replace('Z', '+00:00')).timestamp()
    hb = sd + '/GUARD-HEARTBEAT'
    if os.path.lexists(hb) and not (os.path.isfile(hb) and not os.path.islink(hb)):
        return 'guard heartbeat %s is not a regular file' % hb
    if not os.path.lexists(hb):
        if t - started > grace:
            return 'guard heartbeat absent %.0f s after the guard started (bound %d s)' % (t - started, grace)
    elif t - os.stat(hb).st_mtime > stale:
        return 'guard heartbeat stale %.0f s (bound %d s)' % (t - os.stat(hb).st_mtime, stale)
    ab = [r for r in recs if r.get('stage') == 'ABORT_DECIDED']
    if ab or os.path.lexists(sd + '/ABORT.json'):
        th = ((recs[0].get('data') or {}).get('thresholds') or {})
        # the guard may wait abort_wait, then cleanup_wait, delete, and cleanup_wait again (guard_v4_def010.py:367-406; review-eng MINOR)
        wait = int(th.get('abort_wait_s') or 600) + 2 * int(th.get('cleanup_wait_s') or 600) + 3 * WATCHDOG_MARGIN_S
        t_ab = datetime.datetime.fromisoformat(ab[0]['at'].replace('Z', '+00:00')).timestamp() if ab else os.lstat(sd + '/ABORT.json').st_mtime
        if t - t_ab > wait:
            return 'monitor RED: the guard decided an abort %.0f s ago and the case unit is still active (bound %d s)' % (t - t_ab, wait)
    return None


def watchdog_tick(camp, case):
    """One watchdog evaluation of the running case; SIGINTs its unit once (recorded) when watchdog_reason says so or fails. R-5: first the
    in-run stage evidence (C-2, stage_evidence_tick) and the in-run host record (host_in_run); neither can raise out of here, and only the
    stage evidence can stop the unit."""
    for f in (stage_evidence_tick, host_in_run):
        try:
            f(camp, case)
        except Exception as e:   # never crash the supervisor or skip the watchdog because of an R-5 observer
            try:
                event(camp, 'OBSERVER_ERROR', case=case['case_id'], observer=f.__name__, error=(str(e) or type(e).__name__)[:300])
            except Exception:
                pass
    try:
        if any(e['kind'] == 'WATCHDOG_SIGINT' and e.get('case') == case['case_id'] for e in events(camp)):
            # already decided (possibly by a supervisor that died before its stop was sent): re-send the stop while the unit is active
            run(['systemctl', '--user', 'stop', '--no-block', unit_name(case)])
            return
        why = watchdog_reason(camp, case)
        sd, recs = running_step(ROOTS + '/' + case['case_id'])
        if sd and any(r.get('stage') == 'ABORT_DECIDED' for r in recs) and not any(
                e['kind'] == 'WATCHDOG_RED' and e.get('case') == case['case_id'] for e in events(camp)):
            event(camp, 'WATCHDOG_RED', case=case['case_id'], step=os.path.relpath(sd, ROOTS))
    except Exception as e:   # fail closed: an unreadable guard state is a stop
        why = 'watchdog error (fail closed): %s' % (str(e) or type(e).__name__)[:300]
    if why:
        event(camp, 'WATCHDOG_SIGINT', case=case['case_id'], reason=why)
        ledger('%s WATCHDOG SIGINT %s: %s' % (camp['campaign_id'], case['case_id'], why))
        run(['systemctl', '--user', 'stop', '--no-block', unit_name(case)])


def watchdog_halts(camp, case):
    """The halt reasons finalize adds for a case the watchdog acted on (AUTONOMY-V1). R-5 contract amendment 1 (C-2): none for a
    STAGE_EVIDENCE_STOP; finalize's halt carries A1's 'exporter v3 <stage>: ...' reason (and the designed-stop mismatch / in-flight reasons)."""
    return ['watchdog %s: %s' % (e['kind'], e.get('reason') or e.get('step')) for e in events(camp)
            if e['kind'] in ('WATCHDOG_SIGINT', 'WATCHDOG_RED') and e.get('case') == case['case_id']]


# R-5 E5 (contract C-2, amendment 1): in-run per-stage monitoring, an early stop before fault injection. While a production case unit is
# active, every watchdog tick asks the sibling lr_scrape_freshness.completed_stage_findings(case_root) (A1; a pure read) for findings
# [(stage, reason)]. A finding counts only for a stage that is complete and sealed, re-checked here (stage_sealed): its SHA256SUMS verifies,
# its prometheus-export/SUMMARY.json exists, and its seal is recorded (a main stage P<6 digits>: a STAGE_SEALED ledger record naming that
# SHA256SUMS sha; a Gate-A stage P<6>/gate-a[-b]: its sibling <gate>.SEAL.sha256). A counted finding on any stage but the case's final stage
# (P<last slot>) records one event STAGE_EVIDENCE_STOP (never WATCHDOG_SIGINT) and stops the case unit once (one systemctl stop per
# supervisor process; a restarted supervisor that finds the decision re-sends it once, never a second event). finalize then HALTS with A1's
# 'exporter v3 <stage>: ...' reason; every slot of the stopped case is refused by P-2 (fail-safe: its in-flight / designed-stop reasons are
# unattributable). A finding on the final stage stops nothing (nothing is left to inject) and is recorded once (STAGE_EVIDENCE_FINDING).
# Disclosure: at lr-d3-p10 the E2 seed was selected 7 s after the E1 STAGE_SEALED and the supervisor polls every 30 s, so the E2 seed is
# normally consumed before the stop; the stop saves the fault injection and ~22 min of runtime, not the seed.
# A missing module, an exception or a result that is not a list of pairs is NO early stop (recorded once, STAGE_EVIDENCE_UNAVAILABLE):
# finalize's authoritative freshness check still runs and still HALTS, so a broken helper never kills a healthy case.
STAGE_NAME_RE = r'^P(\d{6})(?:/gate-a(?:-b)?)?$'
_STAGE_STOP_SENT = set()   # case ids whose STAGE_EVIDENCE_STOP this process has sent
_STAGE_SEALED = set()      # (root, stage) found sealed by this process (a sealed stage stays sealed; never re-hashed every tick)


def stage_sealed(root, stage):
    """The stage export is complete and sealed (see above). Read-only; False on any doubt."""
    if (root, stage) in _STAGE_SEALED:
        return True
    m = re.fullmatch(STAGE_NAME_RE, stage or '')
    sd = root + '/episodes/' + (stage or '')
    try:
        if not m or not os.path.isfile(sd + '/SHA256SUMS') or not os.path.isfile(sd + '/prometheus-export/SUMMARY.json'):
            return False
        n, bad = check_sums(sd, sd + '/SHA256SUMS')
        if not n or bad:
            return False
        if '/' in stage:
            ok = os.path.isfile(root + '/episodes/' + stage + '.SEAL.sha256')
        else:
            want = sha(sd + '/SHA256SUMS')
            ok = any(rec.get('kind') == 'STAGE_SEALED' and (rec.get('record') or {}).get('manifest_sha256') == want
                     for lp in glob.glob(root + '/ledger/*.jsonl') for rec in guard_records(lp))
        if ok:
            _STAGE_SEALED.add((root, stage))
        return ok
    except (OSError, ValueError):
        return False
    return False


def stage_evidence_tick(camp, case):
    cid = case['case_id']
    evs = [e for e in events(camp) if e.get('case') == cid]
    if any(e['kind'] == 'STAGE_EVIDENCE_STOP' for e in evs):   # decided (possibly by a supervisor that died before its stop was sent)
        if cid not in _STAGE_STOP_SENT:
            _STAGE_STOP_SENT.add(cid)
            run(['systemctl', '--user', 'stop', '--no-block', unit_name(case)])
        return
    try:
        got = _load_sibling('lr_scrape_freshness').completed_stage_findings(ROOTS + '/' + cid)
        if not isinstance(got, list) or not all(isinstance(x, (list, tuple)) and len(x) == 2 for x in got):
            raise ValueError('completed_stage_findings returned %r, not a list of (stage, reason)' % (got,))
        found = [[str(s), str(r)[:1000]] for s, r in got]
    except (SystemExit, Exception) as e:
        if not any(x['kind'] == 'STAGE_EVIDENCE_UNAVAILABLE' for x in evs):
            event(camp, 'STAGE_EVIDENCE_UNAVAILABLE', case=cid, error=(str(e) or type(e).__name__)[:300],
                  effect='no in-run early stop; finalize still checks every stage')
        return
    root = ROOTS + '/' + cid
    sealed = [f for f in found if stage_sealed(root, f[0])]
    if not sealed:
        return
    final = 'P%06d' % (len(case.get('seeds') or {}) or 2)
    if any(f[0] != final for f in sealed):
        event(camp, 'STAGE_EVIDENCE_STOP', case=cid, findings=sealed)
        ledger('%s STAGE EVIDENCE STOP %s: %s' % (camp['campaign_id'], cid, '; '.join('%s: %s' % tuple(f) for f in sealed)[:1000]))
        _STAGE_STOP_SENT.add(cid)
        run(['systemctl', '--user', 'stop', '--no-block', unit_name(case)])
    elif not any(x['kind'] == 'STAGE_EVIDENCE_FINDING' for x in evs):
        event(camp, 'STAGE_EVIDENCE_FINDING', case=cid, findings=sealed, effect='no stop: the final stage; finalize halts on it')


def check_sums(base, sums):
    bad, n = [], 0
    for line in open(sums):
        if not line.strip():
            continue
        want, name = line.rstrip('\n').split('  ', 1)
        n += 1
        p = os.path.join(base, name)
        if not os.path.isfile(p) or sha(p) != want:
            bad.append(name)
    return n, bad


def scrape_check(stage):
    """R-5 (contract C-1): the exporter v3 scrape freshness of one stage under the pre-registered FRESHNESS-POLICY-V1
    (lr_scrape_freshness.assess, this tool's sibling). Any verdict but OK is a HALT reason in finalize, as before; a failure to assess
    is UNPARSEABLE (fail closed)."""
    try:
        return _load_sibling('lr_scrape_freshness').assess(stage)
    except Exception as e:
        return {'verdict': 'UNPARSEABLE', 'summary': 'UNPARSEABLE: the freshness assessment failed: %s' % (str(e) or type(e).__name__)[:200],
                'targets': None, 'points': None, 'stale_gt_5s': None, 'max_age_s': None, 'findings': [{'code': 'ASSESS_ERROR'}]}


def classify(slot, elig):
    if not slot.get('consumed'):
        return 'NOT_EXECUTED'
    if slot.get('outcome') in ('INTERRUPTED', 'STOPPED') or not slot.get('closed'):
        return 'INTERRUPTED'  # closed by a stop or abort (e.g. H26) before acceptance: never an episode outcome
    if slot.get('gate_a_state') == 'NOT_QUALIFIED' or slot.get('outcome') == 'GATE_A_NOT_QUALIFIED':
        return 'GATE_A_NOT_QUALIFIED'
    if elig.get('local_research_verdict') == 'LOCAL_RESEARCH_TRAINABLE':
        return 'LOCAL_RESEARCH_TRAINABLE'
    q = slot.get('q01_outcome')
    if q == 'REJECT':
        return 'REJECT'
    if q == 'INCONCLUSIVE':
        return 'INCONCLUSIVE'
    return 'REVIEW'


def finalize(camp, case, unit_state):
    """Evidence checks, slot classification and the halt decision for one attempted case; idempotent outputs."""
    cid, root = case['case_id'], ROOTS + '/' + case['case_id']
    ev = EVIDENCE + '/' + cid
    os.makedirs(ev, exist_ok=True)
    halt = []
    rn = release_name(camp)
    r = run([inspect_of(camp), root], timeout=900)
    if r.returncode != 0:
        halt.append('lr-inspect exit %d: %s' % (r.returncode, r.stderr.strip()[:300]))
        insp = None
    else:
        insp = json.loads(r.stdout)
        p = ev + '/LR-INSPECT-%s.json' % rn
        if not os.path.exists(p):
            with open(p, 'x') as f:
                f.write(r.stdout)
    exit_status = unit_state.get('ExecMainStatus')
    stops = insp['case_state']['stops'] if insp else []
    rules = {(s['rule'], s.get('phase')) for s in stops}
    if exit_status != '3' or not rules or not rules <= DESIGNED_STOPS:
        halt.append('unit exit %s / stops %s is not a designed stop (exit 3 with %s)' % (exit_status, sorted(rules), sorted(DESIGNED_STOPS)))
    if insp and (insp['case_state']['in_flight'] or insp['case_state']['aborted']):
        halt.append('slot in flight or case aborted')
    seals = {}
    for s in sorted(glob.glob(root + '/**/SHA256SUMS', recursive=True)):
        n, bad = check_sums(os.path.dirname(s), s)
        seals[os.path.relpath(os.path.dirname(s), root)] = {'files': n, 'failed': bad}
        if bad:
            halt.append('seal %s: %d files fail' % (os.path.relpath(s, root), len(bad)))
    for seq, trees in ((insp or {}).get('reverify') or {}).items():
        for t, v in trees.items():
            if not v.get('ok'):
                halt.append('custody tree %s %s fails re-verification' % (seq, t))
    comp = is_compound_campaign(camp)
    fo = case.get('episode_shape') == FO   # FO-1 (S1): the fault-only slot P000001 has its own Gate-A stage P000001/gate-a
    stages = [st for st in (FO_STAGES if fo else ('P000001', 'P000002/gate-a', 'P000002/gate-a-b', 'P000002') if comp else
                            ('P000001', 'P000002/gate-a', 'P000002'))
              if os.path.isdir(root + '/episodes/' + st + '/state')]
    if fo:
        halt += fo_finalize_problems(insp, stages)
    elif insp and not comp and [x.get('episode_mode') for x in insp['case_state']['slots']] == ['CONTROLLED_FAULT']:
        halt.append('episode shape mismatch: a one-slot CONTROLLED_FAULT schedule in a PAIR case')   # FO-1: never historically
    traces, scrapes, dq, guard = {}, {}, {}, {}
    for st in stages:
        sd = root + '/episodes/' + st
        tc = run([sys.executable, '-I', '-B', TOOLS + '/lr_trace_check.py', sd])
        try:
            traces[st] = json.loads(tc.stdout)
        except ValueError:
            traces[st] = {'verdict': 'UNPARSEABLE', 'stderr': tc.stderr[-300:]}
        p = ev + '/TRACE-CHECK.%s.json' % st.replace('/', '-')
        if not os.path.exists(p):
            atomic_json(p, traces[st], ro=True)
        if traces[st].get('verdict') != 'OPERATIONAL':
            halt.append('trace %s %s' % (st, traces[st].get('verdict')))
        scrapes[st] = scrape_check(sd)
        if scrapes[st].get('verdict') != 'OK':   # R-5 C-1: the prefix 'exporter v3 <stage>: ' stays (SLOT_SCOPED_HALT_RE attributes it)
            halt.append(('exporter v3 %s: %s' % (st, scrapes[st].get('summary') or scrapes[st]))[:400])   # == lr_scrape_freshness.halt_reason
        gr = sd + '/state/GUARD-RESULT.json'
        guard[st] = json.load(open(gr)) if os.path.isfile(gr) else {}
        if guard[st].get('outcome') != 'EXPERIMENT_EXITED' or guard[st].get('cleanup_verified') is not True:
            halt.append('guard %s outcome %s cleanup_verified %s' % (st, guard[st].get('outcome'), guard[st].get('cleanup_verified')))
        guard[st] = {k: guard[st].get(k) for k in ('outcome', 'cleanup_verified', 'ledger_head_sha256')}
    for seq in ('P000001', 'P000002'):
        p = root + '/evaluator-private/%s/external-dq/out/dq.json' % seq
        if os.path.isfile(p):
            d = json.load(open(p))
            dq[seq] = {'telemetry_integrity': d.get('telemetry_integrity'), 'trainability': d.get('trainability'),
                       'requirements': len(d.get('requirements') or {}),
                       'requirements_pass': sum(1 for v in (d.get('requirements') or {}).values() if isinstance(v, dict) and v.get('status') == 'PASS')}
            if d.get('telemetry_integrity') != 'OK':
                halt.append('external DQ %s telemetry_integrity %s' % (seq, d.get('telemetry_integrity')))
        elif is_production(camp) and seq in stages:   # science review MINOR-4: an executed stage without its external DQ verdict
            halt.append('external DQ %s dq.json missing for an executed stage (evidence-integrity stop)' % seq)
    ns, pv = None, None
    for _ in range(20):
        ns, pv = kube_count('ns', 'arena-ep-'), kube_count('pv')
        if ns == 0 and pv == 0:
            break
        time.sleep(30)
    if ns != 0 or pv != 0:
        halt.append('cleanup not verified: %s arena-ep namespaces, %s PVs' % (ns, pv))
    slots = []
    if insp:
        elig = {s['sequence']: s for s in insp['local_research_eligibility']['slots']}
        for s in insp['case_state']['slots']:
            e = elig.get(s['sequence'], {})
            q01 = root + '/evaluator-private/P%06d/q01/Q01-VERDICT.json' % s['sequence']
            qv = json.load(open(q01)) if os.path.isfile(q01) else None
            if qv is not None and is_production(camp) and (qv.get('contract') != (camp.get('q01') or {}).get('contract')
                                                           or qv.get('tolerances_sha256') != (camp.get('q01') or {}).get('sha256')):
                # science review MAJOR-2: the sealed verdict must be judged under the campaign's release binding (integrity stop)
                halt.append('P%06d Q01 verdict contract %s / tolerances %s is not the campaign release binding %s / %s' % (
                    s['sequence'], qv.get('contract'), str(qv.get('tolerances_sha256'))[:12], (camp.get('q01') or {}).get('contract'),
                    str((camp.get('q01') or {}).get('sha256'))[:12]))
            slots.append({'sequence': s['sequence'], 'episode_id': s.get('episode_id'), 'seed': s.get('seed'), 'episode_mode': s.get('episode_mode'),
                          'world_bundle_sha256': s.get('world_bundle_sha256'), 'outcome': s.get('outcome'), 'gate_a_state': s.get('gate_a_state'),
                          'q01_outcome': s.get('q01_outcome'), 'external_dq': s.get('external_dq'),
                          'local_research_verdict': e.get('local_research_verdict'), 'unmet': e.get('unmet'),
                          'q01': {'outcome': qv['outcome'], 'sha256': sha(q01), 'not_pass': [(c['id'], c['status']) for c in qv['checks'] if c['status'] != 'PASS']} if qv else None,
                          'category': classify(s, e)})
            if comp and s.get('episode_mode') == 'CONTROLLED_FAULT':   # compound phase: the DC-1 slot (C12/C13 never reach this)
                halt += compound_slot(root, s, e, qv, slots[-1], dq.get('P%06d' % s['sequence']) or {}, stages)
            # C13 integration: the queue admission precondition after Q01 on every executed F07/F08 E2 (record and continue)
            if rn != 'C12' and case.get('code') in QUEUE_ADMISSION_FAMILIES and s.get('episode_mode') == 'CONTROLLED_FAULT' and s.get('consumed') \
                    and s.get('q01_outcome') is not None and os.path.isdir(root + '/episodes/P%06d' % s['sequence']):
                adm = queue_admission(camp, case, root, s['sequence'], ev)
                apply_admission(slots[-1], s, e, adm)
                why_adm = admission_halt(adm)
                if why_adm:
                    halt.append(why_adm)
        ca = insp['local_research_eligibility'].get('canonical_admission')
        if not (isinstance(ca, str) and ca.startswith('NOT_ADMITTED')):
            halt.append('canonical admission is not NOT_ADMITTED: %r' % ca)
    auto = None
    if is_production(camp):   # AUTONOMY-V1: additive for production cases only (every other campaign is finalized exactly as before)
        auto = autonomy_finalize(camp, case, root, ev, stops, slots, seals, stages, dq, guard, halt)
    man = ev + '/PRESERVATION-MANIFEST.sha256'
    if not os.path.exists(man):
        lines = []
        for dp, _, fs in os.walk(root):
            for f in fs:
                p = os.path.join(dp, f)
                if os.path.isfile(p) and not os.path.islink(p):
                    lines.append('%s  ./%s' % (sha(p), os.path.relpath(p, root)))
        for f in sorted(os.listdir(ev)):
            p = ev + '/' + f
            if os.path.isfile(p) and f != 'PRESERVATION-MANIFEST.sha256':
                lines.append('%s  EVIDENCE/%s' % (sha(p), f))
        with open(man, 'x') as f:
            f.write('\n'.join(sorted(lines, key=lambda l: l.split('  ', 1)[1])) + '\n')
        os.chmod(man, 0o444)
    res = {'schema': 'day9.factory.case-result.v1', 'campaign': camp['campaign_id'], 'campaign_sha256': camp['_sha256'], 'case_id': cid,
           'order': case['order'], 'code': case['code'], 'family': case['family'], 'template': case['template'], 'root': root,
           'unit': {'name': unit_name(case), 'result': unit_state.get('Result'), 'exit_status': exit_status},
           'stops': stops, 'slots': slots, 'traces': traces, 'scrapes': scrapes, 'external_dq': dq, 'guard': guard, 'seals': seals,
           'cleanup': {'arena_ep_namespaces': ns, 'pvs': pv}, 'preservation_manifest': {'path': man, 'sha256': sha(man)},
           'halt': halt, 'verdict': 'HALT' if halt else 'CONTINUE', 'notice': NOTICE, 'finalized_at': now(),
           'tool_sha256': sha(ME), 'tool_snapshot': snapshot_tool()}
    if rn != 'C12' or is_production(camp):   # PRODUCTION-V1: a production case names its release, C12 included (MAJOR-2)
        res.update(release_name=rn, lr_inspect={'path': inspect_of(camp), 'sha256': sha(inspect_of(camp))})
    if is_production(camp):   # PRODUCTION-V1: additive; absent for every other campaign
        res['production'] = production_attribution(camp)
        res['q01_record'] = {k: (camp.get('q01') or {}).get(k) for k in ('contract', 'path', 'sha256')}
    if auto is not None:   # AUTONOMY-V1: additive
        res.update(auto)
    if fo:   # FO-1: additive dataset labels (absent for every PAIR case, whose CASE-RESULT bytes are unchanged)
        res.update(episode_shape=FO, fault_only=fo_labels(camp))
    if comp:
        res.update(compound={'variant': (camp.get('compound') or {}).get('variant'), 'pair': case.get('pair'), 'manifest': (camp.get('compound') or {}).get('manifest'),
                             'designation': 'COMPOUND (compound_coverage only; never in family_coverage, the 8/9 score or DAY9-ML)'})
    p = cdir(camp) + '/cases/%s/CASE-RESULT.json' % cid
    if not os.path.exists(p):
        write_once(p, res)
    return json.load(open(p))


# ---------------------------------------------------------------- AUTONOMY-V1 finalize additions (production cases only)

CUSTODY = LR + '/custody'   # read: the runtime's own uploads (receipt keys are relative to it)
SUP_CUSTODY_ROOT = CUSTODY   # write: the supervisor's copies (a test points this into its scratch directory)
SUPERVISOR_CUSTODY = 'day9-private/local-research-v1/supervisor'   # under SUP_CUSTODY_ROOT; the runtime's own uploads stay where they are
CUSTODY_POLICIES = ('LOCAL',)   # the adopted policy; REMOTE_REQUIRED is refused while no off-VM custody mechanism is adopted
EVAL_TOOL = 'lr_independent_eval.py'   # this tool's sibling (installed flat as tools/lr_independent_eval.py)
EVAL_SCHEMA = 'day9.factory.independent-eval.v1'
MASKED_SEAL_DETAIL_RE = r'^seal \S+/evaluator-private/P(\d{6}): seal refused: empty directory \(not representable in SHA256SUMS\): experiment-truth$'


def ledger_chain_ok(path):
    """The root ledger's hash chain: each record's prev_sha256 is the sha256 of the previous line's bytes (the first is 64 zeros)."""
    prev = '0' * 64
    with open(path, 'rb') as f:
        for line in f.read().split(b'\n'):
            if not line:
                continue
            if json.loads(line).get('prev_sha256') != prev:
                return False
            prev = hashlib.sha256(line).hexdigest()
    return True


def empty_dirs(top):
    return sorted(os.path.relpath(dp, top) for dp, ds, fs in os.walk(top) if not ds and not fs)


def underlying_stop(root, stops, seals):
    """The runner failure (H27 EPISODE_RUNNER_FAILED) that the C01 slot-seal refusal of an empty experiment-truth directory masks, or
    None. Strict: exactly one controller stop, C01 SLOT_SEAL_REVERIFY_FAILED at SEAL naming that empty directory; the directory is a real,
    empty directory and the slot's only empty one; every sealed tree verifies; the ledger chain verifies; the slot's EPISODE_RETURNED
    carries a runner_error and its GENERATION_CLOSED names C01. The category is INVALID when arena-gate judged the episode INVALID
    (e.g. effect NOT_OBSERVED) and RUNNER_FAILED otherwise. The runtime's own STOP and ledger are unchanged (CAND-AF-1G is deferred)."""
    if len(stops) != 1:
        return None
    st = stops[0]
    m = re.match(MASKED_SEAL_DETAIL_RE, st.get('detail') or '')
    if (st.get('rule'), st.get('name'), st.get('phase')) != ('C01', 'SLOT_SEAL_REVERIFY_FAILED', 'SEAL') or not m or int(m.group(1)) != st.get('sequence'):
        return None
    seq, pid = st['sequence'], 'P%06d' % st['sequence']
    priv = root + '/evaluator-private/' + pid
    et = priv + '/experiment-truth'
    if os.path.islink(priv) or os.path.islink(et) or not os.path.isdir(et) or os.listdir(et) or empty_dirs(priv) != ['experiment-truth']:
        return None
    if any(v.get('failed') for v in seals.values()):
        return None
    lps = sorted(glob.glob(root + '/ledger/E*.jsonl'))
    if not lps or not all(ledger_chain_ok(p) for p in lps):
        return None
    recs = [json.loads(l) for p in lps for l in open(p) if l.strip()]
    ret = [r for r in recs if r.get('kind') == 'EPISODE_RETURNED' and pid in ((r.get('record') or {}).get('runner_error') or '')]
    gen = [r for r in recs if r.get('kind') == 'GENERATION_CLOSED' and (r.get('record') or {}).get('stop_rule') == 'C01' and r.get('sequence') in (None, seq)]
    if len(ret) != 1 or not gen:
        return None
    log = root + '/episodes/%s/state/experiment.log' % pid
    lines = open(log, errors='replace').read().splitlines() if os.path.isfile(log) else []
    state = next((l.split(':', 1)[1].strip() for l in lines if l.startswith('state: ')), None)
    effect = next((l.split('\t') for l in lines if l.startswith('fault\t')), None)
    gate = next((l for l in lines if l.startswith('arena-gate: ')), None)
    return {'rule': 'H27', 'name': 'EPISODE_RUNNER_FAILED', 'sequence': seq,
            'category': 'INVALID' if state == 'INVALID' else 'RUNNER_FAILED',
            'masked_by': {'rule': 'C01', 'name': 'SLOT_SEAL_REVERIFY_FAILED', 'detail': st['detail']},
            'runner_error': ret[0]['record']['runner_error'], 'arena_gate_state': state, 'arena_gate': gate,
            'effect': effect[4] if effect and len(effect) > 4 else None, 'recovery': effect[5] if effect and len(effect) > 5 else None,
            'note': 'supervisor classification (AUTONOMY-V1); the runtime STOP file and ledger still name C01'}


def tree_files(top):
    return sorted(os.path.relpath(os.path.join(dp, f), top) for dp, _, fs in os.walk(top) for f in fs
                  if os.path.isfile(os.path.join(dp, f)) and not os.path.islink(os.path.join(dp, f)))


def runtime_uploads(root):
    """sequence -> the runtime's UPLOAD_VERIFIED receipts of that slot. R-5 (A5): a ledger line that does not parse is skipped here (the slot
    then looks un-uploaded, so finalize takes supervisor custody of it) and reported by custody_readback, which halts the case (fail closed)."""
    out = {}
    for p in sorted(glob.glob(root + '/ledger/E*.jsonl')):
        for l in open(p):
            try:
                r = json.loads(l) if l.strip() else {}
            except ValueError:
                continue
            if isinstance(r, dict) and r.get('kind') == 'UPLOAD_VERIFIED':
                out.setdefault(r.get('sequence'), []).extend(x for x in (r.get('record') or {}).get('receipts') or [] if isinstance(x, dict))
    return out


def supervisor_custody(cid, root, seq):
    """Copies the slot's episode and private trees into local custody under the supervisor prefix and reads every copy back.
    Returns (receipts, problems). Write-once: an existing copy must re-hash to its source."""
    pid, rec, bad = 'P%06d' % seq, [], []
    for tree in ('episodes/' + pid, 'evaluator-private/' + pid):
        src = root + '/' + tree
        if not os.path.isdir(src):
            continue
        for f in tree_files(src):
            key = '%s/%s/%s/%s' % (SUPERVISOR_CUSTODY, cid, tree, f)
            dst = SUP_CUSTODY_ROOT + '/' + key
            want = sha(src + '/' + f)
            if os.path.islink(dst) or (os.path.lexists(dst) and not os.path.isfile(dst)):   # R-5 (A5): never read back through a link
                bad.append('supervisor custody %s is not a regular file (does not read back)' % key)
                continue
            if not os.path.exists(dst):   # R-5 (A5): copy to a temporary name, then rename: a crash never leaves a partial copy at the key
                os.makedirs(os.path.dirname(dst), exist_ok=True)
                tmp = '%s.tmp-%d' % (dst, os.getpid())
                shutil.copyfile(src + '/' + f, tmp)
                os.chmod(tmp, 0o444)
                os.replace(tmp, dst)
            got = sha(dst)
            rec.append({'key': key, 'local_sha256': want, 'custody_sha256': got, 'size': os.path.getsize(dst),
                        'writer_principal': 'FACTORY-SUPERVISOR (local copy on this VM, not independent off-VM custody)'})
            if got != want:
                bad.append('supervisor custody %s does not read back' % key)
    return rec, bad


def custody_key_ok(key):
    """A custody key that stays inside its custody root (relative, no '..', no NUL)."""
    return isinstance(key, str) and key != '' and not key.startswith('/') and '..' not in key.split('/') and '\0' not in key


def custody_readback(root):
    """The runtime's custody receipts read back now: [problem]. R-5 (A5, fail closed): besides a missing or altered copy, a receipt without a
    safe key, a copy that is a symlink, a size or local/remote hash that disagrees, a receipt not durable, a root ledger line that does not
    parse and a broken root ledger hash chain are each a problem (each halts the case)."""
    bad = []
    for p in sorted(glob.glob(root + '/ledger/E*.jsonl')):
        for i, l in enumerate(open(p), 1):
            try:
                json.loads(l) if l.strip() else None
            except ValueError:
                bad.append('custody: root ledger %s line %d does not parse (receipts unreadable)' % (os.path.basename(p), i))
        if not ledger_chain_ok_safe(p):
            bad.append('custody: root ledger %s hash chain does not verify (receipts not trustworthy)' % os.path.basename(p))
    for seq, rc in runtime_uploads(root).items():
        for x in rc:
            k = x.get('key')
            if not custody_key_ok(k):
                bad.append('custody receipt of slot %s has no safe key %r (does not read back)' % (seq, k))
                continue
            p = CUSTODY + '/' + k
            if os.path.islink(p) or not os.path.isfile(p) or sha(p) != x.get('remote_sha256'):
                bad.append('custody receipt of slot %s %s does not read back' % (seq, k))
                continue
            why = [w for w, c in (('local != remote sha256', x.get('local_sha256') != x.get('remote_sha256')),
                                  ('size %r / remote %r / copy %d' % (x.get('size'), x.get('remote_size'), os.path.getsize(p)),
                                   'remote_size' in x and (x.get('remote_size') != os.path.getsize(p) or x.get('size') != x.get('remote_size'))),
                                  ('durable %r' % x.get('durable'), 'durable' in x and x.get('durable') is not True)) if c]
            if why:
                bad.append('custody receipt of slot %s %s does not read back as receipted: %s' % (seq, k, '; '.join(why)))
    return bad


def ledger_chain_ok_safe(path):
    """ledger_chain_ok that reports an unreadable or unparseable ledger as a broken chain instead of raising."""
    try:
        return ledger_chain_ok(path)
    except (OSError, ValueError, AttributeError):
        return False


def independent_eval(camp, case, root, ev, draft):
    """Runs the installed independent evaluator on the sealed root. Returns its normalized record; any failure is MISSING (fail closed)."""
    tool = DS_TOOLS + '/' + EVAL_TOOL
    out = ev + '/INDEPENDENT-EVAL.json'
    if not os.path.isfile(tool):
        return {'verdict': 'MISSING', 'reason': 'the independent evaluator %s is not installed' % tool, 'slots': {}, 'case_reasons': None}
    if not os.path.exists(out):
        with tempfile.TemporaryDirectory(prefix='af-eval-') as tmp:
            dp = tmp + '/CASE-RESULT.draft.json'
            atomic_json(dp, draft)
            try:
                r = run([sys.executable, '-I', '-B', tool, 'verify', root, '--release', release_name(camp), '--q01-record', camp['q01']['path'],
                         '--case-result', dp, '--scratch', tmp + '/scratch', '--out', tmp + '/out.json'], timeout=1800)
                d = json.load(open(tmp + '/out.json')) if os.path.isfile(tmp + '/out.json') else None
            except (subprocess.TimeoutExpired, ValueError, OSError) as e:   # review-eng MINOR: a timeout or unreadable output is MISSING, never a crash
                return {'verdict': 'MISSING', 'reason': 'evaluator failed: %s' % (str(e) or type(e).__name__)[:300], 'slots': {}, 'case_reasons': None,
                        'tool_sha256': sha(tool)}
            if d is None:
                return {'verdict': 'MISSING', 'reason': 'evaluator exit %s without output: %s' % (r.returncode, r.stderr[-300:]), 'slots': {},
                        'case_reasons': None, 'tool_sha256': sha(tool)}
            d['_exit'] = r.returncode
            atomic_json(out, d, ro=True)
    d = json.load(open(out))
    want = {0: 'AGREE', 3: 'DISAGREE'}.get(d.get('_exit'), 'MISSING')
    v = d.get('verdict') if d.get('schema') == EVAL_SCHEMA and d.get('verdict') == want else 'MISSING'
    sv = d.get('slot_verdicts') if isinstance(d.get('slot_verdicts'), dict) else {}
    slots = {str(int(k[1:])): {'verdict': v} for k, v in sv.items() if re.fullmatch(r'P\d{6}', str(k))}
    # review-sci BLOCKER-2: the reasons that are not tied to one slot ('<STATUS>: slot <N>: ...'); None when the output does not state them
    cr = d.get('case_reasons') if isinstance(d.get('case_reasons'), list) and all(isinstance(x, str) for x in d['case_reasons']) else None
    return {'verdict': v, 'record': {'path': out, 'sha256': sha(out)}, 'tool_sha256': sha(tool), 'slots': slots, 'case_reasons': cr,
            'reason': None if v == 'AGREE' else '; '.join(str(x) for x in (d.get('reasons') or [d.get('verdict')]))[:1500]}


def autonomy_finalize(camp, case, root, ev, stops, slots, seals, stages, dq, guard, halt):
    """AUTONOMY-V1 additions to a production case's finalisation. Appends to halt (never removes a reason) and returns the additive
    CASE-RESULT fields: watchdog halts; the custody policy; the underlying runner failure a C01 masks; the runtime custody read back now;
    supervisor custody (with read-back) of every executed slot the runtime never uploaded (a stopped or rejected slot); the write-once
    FAILURE-EVIDENCE record of a halted case; and the independent evaluator's verdict (anything but AGREE halts)."""
    cid, out = case['case_id'], {}
    halt += watchdog_halts(camp, case)
    pol = camp.get('custody_policy', 'LOCAL')
    if pol not in CUSTODY_POLICIES:
        halt.append('custody_policy %r is not an adopted policy %s (no off-VM custody mechanism is adopted)' % (pol, CUSTODY_POLICIES))
    out['custody_policy'] = pol
    und = underlying_stop(root, stops, seals)
    if und:
        out['underlying_stop'] = und
        for s in slots:
            if s['sequence'] == und['sequence']:
                s['underlying_category'] = und['category']
    halt += custody_readback(root)
    up = runtime_uploads(root)
    sup = {}
    for s in slots:
        pid = 'P%06d' % s['sequence']
        if s.get('consumed', True) and s['sequence'] not in up and any(st.split('/')[0] == pid for st in stages):
            rec, bad = supervisor_custody(cid, root, s['sequence'])
            halt += bad
            p = ev + '/SUPERVISOR-CUSTODY-%s.json' % pid
            if not os.path.exists(p):
                atomic_json(p, {'schema': 'day9.factory.supervisor-custody.v1', 'case_id': cid, 'sequence': s['sequence'], 'receipts': rec,
                                'notice': NOTICE}, ro=True)
            sup[pid] = {'path': p, 'sha256': sha(p), 'files': len(rec)}
    out['supervisor_custody'] = sup
    # R-5 C-4: the draft names its signed campaign record, so the evaluator checks the queue admission tool against the campaign pin
    draft = {'case_id': cid, 'code': case['code'], 'family': case['family'], 'release_name': release_name(camp), 'slots': slots,
             'stops': stops, 'seals': seals, 'external_dq': dq, 'guard': guard, 'halt': list(halt),
             'campaign': camp['campaign_id'], 'campaign_sha256': camp.get('_sha256'), 'campaign_path': camp.get('_path')}
    if case.get('episode_shape') == FO:   # FO-1: the evaluator cross-checks the declared shape against the sealed schedule
        draft['episode_shape'] = FO
    ie = independent_eval(camp, case, root, ev, draft)
    out['independent_eval'] = ie
    if ie['verdict'] != 'AGREE':
        halt.append('independent evaluation %s: %s' % (ie['verdict'], ie.get('reason')))
    # review-sci BLOCKER-1: the dataset never trusts what the evaluator disputes: a trainable slot whose own verdict is not AGREE, or any slot of
    # a case with a case-level evaluator reason, is NOT_LOCAL_RESEARCH_TRAINABLE in the CASE-RESULT (reason in unmet; the catalogue's
    # aggregation then sees a sealed/replay conflict and keeps it out of the dataset)
    for s in slots:
        sv = (ie['slots'].get(str(s['sequence'])) or {}).get('verdict')
        if s.get('local_research_verdict') == 'LOCAL_RESEARCH_TRAINABLE' and (sv != 'AGREE' or ie.get('case_reasons') != []):
            s['local_research_verdict'] = 'NOT_LOCAL_RESEARCH_TRAINABLE'
            s['unmet'] = list(s.get('unmet') or []) + ['independent evaluation %s: slot %s%s' % (
                ie['verdict'], sv, '; case-level: %s' % '; '.join(ie.get('case_reasons') or ['not reported'])[:500] if ie.get('case_reasons') != [] else '')]
            s['category'] = 'REVIEW'
    if halt:
        p = ev + '/FAILURE-EVIDENCE.json'
        if not os.path.exists(p):
            trees = {}
            for t in sorted(set(glob.glob(root + '/episodes/P*') + glob.glob(root + '/evaluator-private/P*'))):
                rel = os.path.relpath(t, root)
                if rel not in seals:   # an unsealed tree: every file pinned here (the preservation manifest pins them too)
                    trees[rel] = {f: sha(t + '/' + f) for f in tree_files(t)}
            atomic_json(p, {'schema': 'day9.factory.failure-evidence.v1', 'case_id': cid, 'halt': list(halt), 'stops': stops,
                            'underlying_stop': und, 'unsealed_trees': trees, 'empty_dirs': {os.path.relpath(t, root): empty_dirs(t)
                                                                                           for t in glob.glob(root + '/evaluator-private/P*')},
                            'supervisor_custody': sup, 'recorded_at': now()}, ro=True)
        out['failure_evidence'] = {'path': p, 'sha256': sha(p)}
    return out


def compound_slot(root, s, e, qv, row, dq, stages):
    """Compound phase: classify the DC-1 slot from its sealed q01c verdict and return its halt reasons (evidence integrity)."""
    halt = []
    row['gate_a_b_state'] = s.get('gate_a_b_state')
    row['category'] = classify_compound(s, e, qv)
    row['queue_admission'] = None
    row['compound_admission'] = {'rule': 'NONE: DC-1 has no queue-family member (F02, F01); no queue admission applies', 'verdict': 'NOT_APPLICABLE'}
    if qv is not None and qv.get('contract') != 'arena.d9.q01c.v1':
        halt.append('the compound slot Q01 verdict is contract %r, not arena.d9.q01c.v1' % qv.get('contract'))
    if s.get('consumed') and s.get('gate_a_state') == 'QUALIFIED' and 'P000002/gate-a-b' not in stages:
        halt.append('root A qualified but no sealed gate-a-b stage (root B never ran or its evidence is missing)')
    if s.get('consumed') and s.get('closed') and s.get('gate_a_state') == 'QUALIFIED' and s.get('gate_a_b_state') == 'QUALIFIED' and qv is None \
            and os.path.isdir(root + '/episodes/P%06d/state' % s['sequence']):
        halt.append('an executed compound E3 without a sealed q01c verdict')
    if e.get('local_research_verdict') == 'LOCAL_RESEARCH_TRAINABLE':
        halt.append('the compound slot is labelled LOCAL_RESEARCH_TRAINABLE (never admitted; record mismatch)')
    if qv is not None and qv.get('outcome') == 'PASS' and s.get('q01c_established') is not True:
        halt.append('the q01c verdict file says PASS but the controller ledger (lr-inspect q01c_established) does not establish it (record mismatch)')
    row['q01c_established'] = s.get('q01c_established')
    if dq and os.path.isfile(root + '/evaluator-private/P%06d/external-dq/out/dq.json' % s['sequence']):
        d = json.load(open(root + '/evaluator-private/P%06d/external-dq/out/dq.json' % s['sequence']))
        ida = (d.get('requirements') or {}).get('ID_ACTUATOR') or {}
        row['dq_actuator_binding'] = ida.get('status')
        if ida.get('status') != 'PASS':
            halt.append('DQ v4c ID_ACTUATOR %r on the compound E3 (both actuators must be bound)' % ida.get('status'))
        c14 = {k: (v or {}).get('status') for k, v in (d.get('requirements') or {}).items() if k.startswith('C14_')}
        row['dq_compound_requirements'] = c14
        if not c14 or any(v != 'PASS' for v in c14.values()):
            halt.append('DQ v4c compound requirements (contract lane section 5) missing or not PASS: %s' % sorted(k for k, v in c14.items() if v != 'PASS') or 'none run')
    return halt


# ---------------------------------------------------------------- FO-1: the fault-only episode shape (opt-in, production only)
# A case row with episode_shape FAULT_ONLY (signed by factory_plan from a spec with "episode_shape": "FAULT_ONLY" under a FAULT_ONLY grant;
# absent = PAIR, every signed case) is one root with ONE CONTROLLED_FAULT slot P000001: its stages are P000001/gate-a (the fresh in-slot
# Gate-A) and P000001 (the E2), both checked like every stage (trace, exporter v3 freshness, guard, external DQ, seals); the first-case
# review gate opens at the first completed fault-only case (the FO-1 authority addendum's reading of PRODUCTION-AUTHORITY
# policy.first_pair_gate); its CASE-RESULT, catalogue rows and dataset rows carry the FO-1 labels (never paired training data:
# FO-ADMIT-0). Every PAIR / compound path below is unchanged (each new branch is keyed on the case's episode_shape).
FO = 'FAULT_ONLY'
FO_CASE_ID_TOKEN = '-fo-'   # factory_plan.FO_CASE_ID_TOKEN: the fault-only case-id namespace (seed provenance)
FO_STAGES = ('P000001/gate-a', 'P000001')
FO1_SCHEMA = 'day9.factory.fo1-record.v1'
FO1_RECORDS = {'contract': ('FO-1-CONTRACT.json', 'FO-1'), 'addendum': ('FO-1-AUTHORITY-ADDENDUM.json', 'FO-1-AUTHORITY-ADDENDUM')}
# X32 review F-4: each record's adoption GO decides exactly this (decisions.decision), names the record_id and the record_sha256 (the
# sha256 of the record's canonical bytes without its adoption stamp FO1_STAMP, i.e. of what was reviewed and adopted)
FO1_DECISIONS = {'contract': 'ADOPT_FO1_CONTRACT', 'addendum': 'ADOPT_FO1_ADDENDUM'}
FO1_STAMP = ('go_record', 'status')
FO1_GO_SCHEMA = 'day9.local-research.go-record.v1'
FO_DATASET_ROLE = 'FAULT_ONLY_EVALUATION'
FO_DISCLOSURE = ('FAULT_ONLY: no same-case, same-cell HEALTHY episode (a PAIR E1 is an independent seed on a different world; a '
                 'fault-only case has no HEALTHY episode at all); pooling with PAIR rows and mode comparisons only within one runtime cohort, '
                 'in common-support cells (runtime cohort, regime, load profile, family) with PAIR HEALTHY rows; evaluation folds only; not '
                 'paired training data (FO-ADMIT-0)')
FO_EVAL_RULE = 'FO_INDEPENDENT_EVAL'   # science MINOR-4: a fault-only case is admitted only on a present independent AGREE
PAIR_SEED_KEYS = ['P000001 HEALTHY', 'P000002 CONTROLLED_FAULT']
FO_SEED_KEYS = ['P000001 CONTROLLED_FAULT']


def fo1_path(kind):   # derived at call time from APPROVED (a test redirects APPROVED after import)
    return APPROVED + '/factory/FO-1/' + FO1_RECORDS[kind][0]


def fo1_content_sha256(r):
    """X32 review F-4: the sha256 an FO-1 adoption GO names (decisions.record_sha256): the record's canonical bytes (indent 1, sorted keys,
    trailing newline) without the adoption stamp FO1_STAMP."""
    return hashlib.sha256((json.dumps({k: v for k, v in r.items() if k not in FO1_STAMP}, indent=1, sort_keys=True) + '\n').encode()).hexdigest()


FO1_GO_LABEL = 'GO-FO-1-%s-ADOPT.json'   # the canonical adoption GO of each FO-1 record, under approved/ (% kind.upper())
FO1_DECISION_KEYS = ('decision', 'record_id', 'record_sha256', 'message_sha256', 'review_path', 'review_sha256')
FO1_DECISION_OPTIONAL = ('proposal', 'proposal_sha256')   # written by fo1_records.py adopt (both or neither)
FO1_DECISIONS_LOG = 'proposals/PRODUCTION-V1.1/DECISIONS.md'   # = production_authority.GRANT_V2_DECISIONS_LOG


def fo1_disclosure(record_id, delegation):
    """X32 fix2 m-E: the explicit DELEGATED disclosure an FO-1 adoption GO carries (approver_disclosure), in the form of
    production_authority.v2_disclosure: who authorized it, in which message, and that approver_is_human refers to that human only."""
    dl = delegation if isinstance(delegation, dict) else {}
    return ('DELEGATED: approved_by names the operator who authorized the adoption of %s in %s (sha256 %s); that operator did not confirm '
            'this record; approver_is_human refers to that authorizing human only (%s)' % (record_id, dl.get('path'), str(dl.get('sha256'))[:8],
                                                                                         FO1_DECISIONS_LOG))


def fo1_named_human(v):
    """The named-human rule of make_lr_records.named_human / go_check (the frozen q01/tolerances.go rule): a non-empty, exactly trimmed
    string that does not contain HUMAN in any case (a placeholder)."""
    return isinstance(v, str) and v.strip() == v and v != '' and 'HUMAN' not in v.upper()


def fo1_instant(v, utc_only=False):
    """An RFC 3339 instant that also parses as a real date and time (make_lr_records.go_check; utc_only: the Z form only)."""
    if not isinstance(v, str) or not re.fullmatch(r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?' + ('Z' if utc_only else r'(Z|[+-]\d\d:\d\d)'), v):
        return False
    try:
        datetime.datetime.fromisoformat(v.replace('Z', '+00:00'))
        return True
    except ValueError:
        return False


def fo1_go_record_problems(kind, g, dl):
    """X32 fix2 m-E: the GO-record fields make_lr_records.go_check requires of every GO (adopt_revision / sign), plus the DELEGATED
    disclosure: a named human approved_by, approved_at an RFC 3339 instant (a real one), a non-empty channel, decided_at a real UTC
    instant, approver_disclosure = fo1_disclosure(record_id, delegation); and decisions holding exactly FO1_DECISION_KEYS (with both or
    neither of FO1_DECISION_OPTIONAL)."""
    why = []
    if not fo1_named_human(g.get('approved_by')):
        why.append('approved_by %r is not a plain, exactly trimmed name that does not contain "human"' % (g.get('approved_by'),))
    if not fo1_instant(g.get('approved_at')):
        why.append('approved_at %r is not an RFC 3339 instant' % (g.get('approved_at'),))
    if not (isinstance(g.get('channel'), str) and g['channel'].strip()):
        why.append('channel %r is not named' % (g.get('channel'),))
    if not fo1_instant(g.get('decided_at'), utc_only=True):
        why.append('decided_at %r is not a real RFC 3339 UTC instant' % (g.get('decided_at'),))
    if g.get('approver_disclosure') != fo1_disclosure(FO1_RECORDS[kind][1], dl):
        why.append('approver_disclosure is not the explicit DELEGATED disclosure of this adoption (arena_factory.fo1_disclosure)')
    d = g.get('decisions') if isinstance(g.get('decisions'), dict) else {}
    extra = sorted(set(d) - set(FO1_DECISION_KEYS) - set(FO1_DECISION_OPTIONAL))
    opt = [k for k in FO1_DECISION_OPTIONAL if k in d]
    if extra or opt not in ([], list(FO1_DECISION_OPTIONAL)):
        why.append('decisions holds keys %s beyond %s (or only one of %s)' % (extra, list(FO1_DECISION_KEYS), list(FO1_DECISION_OPTIONAL)))
    return ['the FO-1 %s adoption GO: %s' % (kind, x) for x in why]


def fo1_go_problems(kind, r, go):
    """X32 review F-4 and re-verification N-1 (production_authority._go_v2_problems, reused): [] when go {path, sha256} is the canonical
    0444 DELEGATED go-record.v1 approved/GO-FO-1-<KIND>-ADOPT.json at its sha256, approver_is_human, decided_at an RFC 3339 UTC instant,
    decision_ids that are rows of the PRODUCTION-V1.1 decisions log, deciding exactly FO1_DECISIONS[kind] for this record_id and
    fo1_content_sha256 of this record, under an operator message go-inputs/OPERATOR-MESSAGE-*.verbatim.md that exists, re-hashes to its
    sha256 and carries its verbatim-save receipt. X32 fix2 m-E (fo1_go_record_problems): approved_by a named human, approved_at,
    channel, a real decided_at, approver_disclosure = fo1_disclosure, decisions exactly FO1_DECISION_KEYS. X32 gates-delta m-2: decisions also names that message (message_sha256 = the delegation
    sha256) and an applicable independent review (review_path under LR/REPORTS-*/, review_sha256): a 0444 file whose first line is VERDICT:
    NO BLOCKER and which names the record_id, the first 12 hex of record_sha256 and the first 8 of the message sha256
    (production_authority._review_problems); and the message and the review are fresh (fo1_replay_problems): used by no other GO, grant,
    pin, VOID or policy record. Any other GO, or any check that cannot run, refuses (fail closed)."""
    if not (isinstance(go, dict) and isinstance(go.get('path'), str) and os.path.abspath(go['path']).startswith(APPROVED + '/')
            and os.path.isfile(go['path']) and not os.path.islink(go['path']) and sha(go['path']) == go.get('sha256')):
        return ['the FO-1 %s record names no adoption GO under approved/ at its sha256 (%r)' % (kind, go)]
    if os.stat(go['path']).st_mode & 0o222:
        return ['the FO-1 %s adoption GO %s is writable (a GO record is 0444)' % (kind, go['path'])]
    try:
        g = json.load(open(go['path']))
    except ValueError:
        return ['the FO-1 %s adoption GO %s is not JSON' % (kind, go['path'])]
    if not isinstance(g, dict):
        return ['the FO-1 %s adoption GO %s is not a GO record' % (kind, go['path'])]
    d, dl = g.get('decisions') or {}, g.get('delegation') or {}
    why = []
    if g.get('schema') != FO1_GO_SCHEMA or g.get('nature') != 'DELEGATED_OPERATOR_AUTHORITY' or g.get('approver_is_human') is not True or \
            not (isinstance(dl, dict) and re.fullmatch(r'go-inputs/OPERATOR-MESSAGE-[A-Za-z0-9._-]+\.verbatim\.md', str(dl.get('path')))
                 and re.fullmatch(r'[0-9a-f]{64}', str(dl.get('sha256')))):
        why.append('the FO-1 %s adoption GO %s is not a DELEGATED %s record under an operator message' % (kind, go['path'], FO1_GO_SCHEMA))
    why += fo1_go_record_problems(kind, g, dl)   # X32 fix2 m-E: named approver, approved_at, channel, disclosure, exact decisions
    want = {'decision': FO1_DECISIONS[kind], 'record_id': FO1_RECORDS[kind][1], 'record_sha256': fo1_content_sha256(r)}
    bad = sorted(k for k, v in want.items() if d.get(k) != v)
    if bad:
        why.append('the FO-1 %s adoption GO does not decide %s for exactly this record (%s differ)' % (kind, FO1_DECISIONS[kind], ', '.join(bad)))
    # m-2 (a): the GO names its exact operator message by sha256; (b): an independent review, by path and sha256
    msha = dl.get('sha256') if isinstance(dl, dict) else None
    if not (isinstance(msha, str) and re.fullmatch(r'[0-9a-f]{64}', msha) and d.get('message_sha256') == msha):
        why.append('the FO-1 %s adoption GO does not name its operator message by sha256 (decisions.message_sha256 %r, delegation sha256 %r)'
                   % (kind, d.get('message_sha256'), msha))
    rvp, rvs = d.get('review_path'), d.get('review_sha256')
    rv_ok = isinstance(rvp, str) and re.fullmatch(r'REPORTS-[A-Za-z0-9._-]+(/[A-Za-z0-9._-]+)+', rvp) is not None and '/../' not in '/' + rvp + '/' \
        and isinstance(rvs, str) and re.fullmatch(r'[0-9a-f]{64}', rvs) is not None
    if not rv_ok:
        why.append('the FO-1 %s adoption GO names no independent review (decisions.review_path under REPORTS-*/ and review_sha256: %r, %r)'
                   % (kind, rvp, rvs))
    # N-1: the operator message file, decided_at, the decision-log rows and the canonical GO path (the numbered-grant GO checks, reused)
    lr = os.path.dirname(os.path.abspath(APPROVED))
    try:
        PA = _authority()
        why += ['the FO-1 %s adoption GO: %s' % (kind, x) for x in PA._message_ok(dl, lr)]
        why += ['the FO-1 %s adoption GO: %s' % (kind, x) for x in
                PA._go_v2_problems({'path': go['path'], 'sha256': go['sha256']}, APPROVED, lr, FO1_GO_LABEL % kind.upper(), FO1_DECISIONS[kind], dl,
                                   {k: v for k, v in want.items() if k != 'decision'})]
        if rv_ok:   # m-2 (b): the production_authority review rule (0444 under REPORTS-*/, VERDICT: NO BLOCKER, names this record and message)
            why += ['the FO-1 %s adoption GO review: %s' % (kind, x) for x in
                    PA._review_problems({'path': os.path.join(lr, rvp), 'sha256': rvs}, lr,
                                        [FO1_RECORDS[kind][1], want['record_sha256'][:12], str(msha)[:8]])]
        why += fo1_replay_problems(kind, go['path'], msha, rvs, PA)   # m-2 (c)
    except Exception as e:   # fail closed: a check that cannot run refuses
        why.append('the FO-1 %s adoption GO could not be verified (fail closed): %s' % (kind, str(e)[:300]))
    return why


def fo1_replay_problems(kind, go_path, msha, rsha, PA):
    """X32 gates-delta m-2 (c), the anti-replay of the grant-pin policy path applied to an FO-1 adoption GO: [] when its operator message
    msha is not a pre-V1.1 message and is used by no other record, and its review rsha by no other record. "Used" is
    production_authority.used_messages / used_reviews (code pins, grants, pins, VOID records, the grant-pin policies; every record, the
    write-time scan) plus every other JSON record under approved/ (every GO, the other FO-1 record and its GO, any record) whose
    delegation.sha256 / decisions.message_sha256 is msha or whose review.sha256 / decisions.review_sha256 is rsha. Only this GO and the
    record it adopts are excluded. A record that cannot be read refuses (fail closed). Consequence: each FO-1 record has its own message
    and its own review."""
    why = []
    if msha in PA.PRE_V11_MESSAGES:
        why.append('the FO-1 %s adoption GO: the operator message %s predates PRODUCTION-V1.1' % (kind, str(msha)[:8]))
    used_m, used_r = dict(PA.used_messages(APPROVED)), dict(PA.used_reviews(APPROVED))
    skip = {os.path.realpath(go_path), os.path.realpath(fo1_path(kind))}
    for dp, ds, fs in os.walk(APPROVED):
        ds.sort()
        for f in sorted(fs):
            p = os.path.join(dp, f)
            if not f.endswith('.json') or os.path.islink(p) or os.path.realpath(p) in skip:
                continue
            rel = os.path.relpath(p, APPROVED)
            try:
                x = json.load(open(p))
            except (OSError, ValueError) as e:
                why.append('the FO-1 %s adoption GO: approved/%s is not readable JSON, so message freshness cannot be checked (fail closed): %s'
                           % (kind, rel, str(e)[:120]))
                continue
            if not isinstance(x, dict):
                continue
            dd = x.get('decisions') if isinstance(x.get('decisions'), dict) else {}
            for v in ((x.get('delegation') or {}).get('sha256') if isinstance(x.get('delegation'), dict) else None, dd.get('message_sha256')):
                if isinstance(v, str):
                    used_m.setdefault(v, 'approved/' + rel)
            for v in ((x.get('review') or {}).get('sha256') if isinstance(x.get('review'), dict) else None, dd.get('review_sha256')):
                if isinstance(v, str):
                    used_r.setdefault(v, 'approved/' + rel)
    if msha in used_m:
        why.append('the FO-1 %s adoption GO: anti-replay: the operator message %s is already used by %s' % (kind, str(msha)[:8], used_m[msha]))
    if rsha in used_r:
        why.append('the FO-1 %s adoption GO: anti-replay: the review %s is already used by %s' % (kind, str(rsha)[:8], used_r[rsha]))
    return why


def fo1_record_problems(kind, ref=None):
    """FO-1: [] when approved/factory/FO-1/<record> is the adopted record of `kind` (contract | addendum): a 0444 regular file, schema
    FO1_SCHEMA, its record_id, status ADOPTED, and an adoption GO deciding it (fo1_go_problems: X32 review F-4); with ref, also the pinned
    {path, sha256}. The records are adopted by their own operator message, review and DELEGATED GO; nothing here writes them (their only
    writer is the operator tool records/fo1_records.py: draft / adopt / verify, X32 close)."""
    p, rid = fo1_path(kind), FO1_RECORDS[kind][1]
    if ref is not None and (not isinstance(ref, dict) or ref.get('path') != p):
        return ['the FO-1 %s pin %r is not the adopted record %s' % (kind, ref, p)]
    if not os.path.isfile(p) or os.path.islink(p):
        return ['no adopted FO-1 %s record (%s)' % (kind, p)]
    if os.stat(p).st_mode & 0o222:
        return ['the FO-1 %s record %s is writable (an adopted record is 0444)' % (kind, p)]
    try:
        r = json.load(open(p))
    except ValueError:
        return ['the FO-1 %s record %s is not JSON' % (kind, p)]
    why = []
    if not isinstance(r, dict) or r.get('schema') != FO1_SCHEMA or r.get('record_id') != rid or r.get('status') != 'ADOPTED':
        return ['%s is not an ADOPTED %s record %s' % (p, FO1_SCHEMA, rid)]
    why += fo1_go_problems(kind, r, r.get('go_record'))
    if ref is not None and sha(p) != ref.get('sha256'):
        why.append('the FO-1 %s record %s changed since it was pinned' % (kind, p))
    return why


def fo1_pins():
    """(pin, problems): the CAMPAIGN.json fault_only block factory_plan.sign writes (the adopted contract and addendum by sha256, the
    labels, the disclosure); problems [] = both records adopted."""
    why = fo1_record_problems('contract') + fo1_record_problems('addendum')
    if why:
        return None, why
    ref = lambda k: {'path': fo1_path(k), 'sha256': sha(fo1_path(k))}
    return {'contract': 'FO-1', 'contract_record': ref('contract'), 'addendum_record': ref('addendum'), 'disclosure': FO_DISCLOSURE,
            'first_case_gate': 'the first completed fault-only case (one judged CONTROLLED_FAULT slot, no halt) opens the review gate'}, []


def fo_labels(camp):
    """FO-1: the CASE-RESULT fault_only labels of a fault-only case (spec 1.5): never mode comparable, never paired training data."""
    return {'contract': 'FO-1', 'mode_comparable': False, 'paired_training_eligible': False, 'healthy_counterpart': None,
            'dataset_role': FO_DATASET_ROLE, 'contract_record': (camp.get('fault_only') or {}).get('contract_record')}


def fo_finalize_problems(insp, stages):
    """FO-1 finalize (S1, fail closed): the sealed schedule of a fault-only root is exactly one CONTROLLED_FAULT slot P000001, and a
    consumed fault slot has its Gate-A stage P000001/gate-a (checked like every stage; its absence is never a silent skip)."""
    if insp is None:
        return []   # lr-inspect failed: already a halt reason
    sl = insp['case_state']['slots']
    if len(sl) != 1 or sl[0].get('episode_mode') != 'CONTROLLED_FAULT' or sl[0].get('sequence') != 1:
        return ['episode shape mismatch: a FAULT_ONLY case has exactly one CONTROLLED_FAULT slot P000001 (sealed schedule %s)'
                % [('P%06d' % x.get('sequence', 0), x.get('episode_mode')) for x in sl]]
    if sl[0].get('consumed') and 'P000001/gate-a' not in stages:
        return ['stage P000001/gate-a missing for a consumed fault slot (FO-1: the Gate-A stage is checked like every stage)']
    return []


def shape_violations(camp):
    """FO-1 validate: [] for a campaign without fault-only cases and without a fault_only block (every signed campaign). Otherwise every
    case is PAIR or FAULT_ONLY; a fault-only case has exactly the seed P000001 CONTROLLED_FAULT, a case id in the fault-only namespace,
    an authority whose epoch is one CONTROLLED_FAULT slot of its family (size 1, healthy_slots 0) and an authorization that still lists
    HEALTHY and CONTROLLED_FAULT (the frozen runtime requires HEALTHY); a PAIR case of such a campaign has the two pair seeds; and the
    campaign pins the adopted FO-1 contract and authority addendum."""
    fo_cases = [c for c in camp['cases'] if c.get('episode_shape') == FO]
    if not any('episode_shape' in c for c in camp['cases']) and 'fault_only' not in camp:
        return []
    why = []
    for c in camp['cases']:
        cid = c.get('case_id')
        if 'episode_shape' in c and c['episode_shape'] != FO:
            why.append('%s episode_shape %r: a case carries the key only as FAULT_ONLY (absent = PAIR)' % (cid, c['episode_shape']))
            continue
        if c.get('episode_shape') != FO:
            if sorted(c.get('seeds') or {}) != PAIR_SEED_KEYS or FO_CASE_ID_TOKEN in str(cid):
                why.append('%s is a PAIR case with seeds %s / case id outside the PAIR namespace' % (cid, sorted(c.get('seeds') or {})))
            continue
        if sorted(c.get('seeds') or {}) != FO_SEED_KEYS:
            why.append('%s is a FAULT_ONLY case with seeds %s, not exactly %s' % (cid, sorted(c.get('seeds') or {}), FO_SEED_KEYS))
        if FO_CASE_ID_TOKEN not in str(cid):
            why.append('%s is a FAULT_ONLY case outside the fault-only case-id namespace (%r)' % (cid, FO_CASE_ID_TOKEN))
        try:
            ep = json.load(open((c.get('authority') or {}).get('path')))['epoch']
            sl = ep.get('slots') or []
            if (ep.get('size'), ep.get('healthy_slots'), ep.get('controlled_fault_slots'), len(sl)) != (1, 0, 1, 1) \
                    or sl[0].get('slot_index') != 0 or sl[0].get('episode_mode') != 'CONTROLLED_FAULT' or sl[0].get('fault_family') != c.get('family'):
                why.append('%s authority epoch is not one CONTROLLED_FAULT slot of %s (size 1, healthy_slots 0, slot_index 0)' % (cid, c.get('family')))
        except (OSError, ValueError, TypeError, KeyError, IndexError, AttributeError) as e:
            why.append('%s authority epoch unreadable: %s' % (cid, str(e)[:200]))
        try:
            modes = json.load(open(c['authorization'])).get('episode_modes_authorized')
            if not (isinstance(modes, list) and 'HEALTHY' in modes and 'CONTROLLED_FAULT' in modes):
                why.append('%s authorization episode_modes_authorized %r must list HEALTHY and CONTROLLED_FAULT (frozen authorization.go)' % (cid, modes))
        except (OSError, ValueError, TypeError, KeyError) as e:
            why.append('%s authorization unreadable: %s' % (cid, str(e)[:200]))
    fp = camp.get('fault_only')
    if not fo_cases:
        why.append('the campaign carries a fault_only block but no FAULT_ONLY case')
    elif not isinstance(fp, dict) or fp.get('contract') != 'FO-1':
        why.append('a campaign with a FAULT_ONLY case pins the FO-1 contract and authority addendum (campaign fault_only block)')
    else:
        why += fo1_record_problems('contract', fp.get('contract_record')) + fo1_record_problems('addendum', fp.get('addendum_record'))
    return why


def case_result(camp, case):
    p = cdir(camp) + '/cases/%s/CASE-RESULT.json' % case['case_id']
    return json.load(open(p)) if os.path.exists(p) else None


REVIEWABLE_E2 = {'LOCAL_RESEARCH_TRAINABLE', 'REJECT', 'INCONCLUSIVE', 'REVIEW'}


def completed_pair(res):
    """A finalised case whose E1 and E2 both ran to a judged episode (the GO's 'first completed pair'). Compound phase: a DC-1 case
    whose E1 and compound E3 both ran to a judged episode (its review gate follows the case)."""
    if not res or res['halt'] or len(res['slots']) != 2:
        return False
    e1, e2 = sorted(res['slots'], key=lambda x: x['sequence'])
    if res.get('compound'):
        return e1['category'] in REVIEWABLE_E2 and e2['category'] in COMPOUND_CATEGORIES
    return e1['category'] in REVIEWABLE_E2 and e2['category'] in REVIEWABLE_E2


def completed_fault_only(res):
    """FO-1: a finalised fault-only case whose one CONTROLLED_FAULT slot ran to a judged episode, with no halt (the FO-1 addendum's 'first
    completed fault-only case'). False for every PAIR and compound result (no episode_shape key)."""
    return bool(res) and not res['halt'] and res.get('episode_shape') == FO and len(res['slots']) == 1 \
        and res['slots'][0].get('episode_mode') == 'CONTROLLED_FAULT' and res['slots'][0].get('category') in REVIEWABLE_E2


def completed_case(res):
    """The review gate's 'first completed' case: a completed pair (unchanged) or, FO-1, a completed fault-only case."""
    return completed_pair(res) or completed_fault_only(res)


def gate_noun(camp, g=None):
    """The review-gate wording: 'first completed pair' (every PAIR campaign, byte-identical) or, when the gate case is a fault-only case,
    'first completed fault-only case'."""
    g = g if g is not None else gate_case(camp)
    return 'first completed fault-only case' if (g or {}).get('episode_shape') == FO else 'first completed pair'


def gate_case(camp):
    """The case whose independent review releases the later cases: the first completed pair at or after the anchor (case 1,
    or the case a recorded operator continuation re-anchors to). None while no completed pair exists yet."""
    anchor = 1
    for c in continuations(camp):   # R-5 E4: only bound continuations (never in production); an unknown anchor never counts (no StopIteration)
        o = next((x['order'] for x in camp['cases'] if x['case_id'] == c.get('review_gate_anchor')), None)
        if o is not None:
            anchor = max(anchor, o)
    for case in sorted(camp['cases'], key=lambda c: c['order']):
        res = case_result(camp, case)
        # AUTONOMY-V1: in a production campaign the gate also opens at a first finalized case that is not a completed pair (e.g. E2
        # GATE_A_NOT_QUALIFIED), so no later case ever runs before an independent review
        # FO-1 (S3): completed_case, so a non-production fault-only case opens the gate too (completed_pair alone never would: fail-open)
        if case['order'] >= anchor and (completed_case(res) or (is_production(camp) and res and not res['halt'])):
            return case
    return None


REVIEW_DEFAULTS = {'window_hours': 4, 'auto_resume': False}
REPORTS_BASE = LR   # bound reviews live under LR/REPORTS-*/ (a test points this into its scratch directory)
GO_INPUTS = LR + '/go-inputs'   # verbatim operator messages (a test points this into its scratch directory)
REVIEW_VERDICTS = ('NO BLOCKER', 'BLOCKER')
WINDOW_EXPIRED = 'REVIEW_WINDOW_EXPIRED'


def review_policy_problems(batch):
    r = batch.get('review')
    if r is None:
        return []
    if not isinstance(r, dict) or set(r) - set(REVIEW_DEFAULTS):
        return ['review %r has unknown fields (allowed %s)' % (r, sorted(REVIEW_DEFAULTS))]
    why = []
    w = r.get('window_hours', 4)
    if isinstance(w, bool) or not isinstance(w, (int, float)) or not 0 < w <= 4:
        why.append('review.window_hours %r is not within (0, 4]' % (w,))
    if not isinstance(r.get('auto_resume', False), bool):
        why.append('review.auto_resume %r is not a boolean' % (r.get('auto_resume'),))
    return why


def batch_of(camp):
    """The signed BATCH.json that lists this production campaign, loaded, or None."""
    bid = (camp.get('production') or {}).get('batch_id')
    p = APPROVED + '/factory/batches/%s/BATCH.json' % bid
    return load_batch(p) if bid and os.path.isfile(p) else None


def review_policy(camp):
    b = batch_of(camp)
    pol = dict(REVIEW_DEFAULTS, **((b or {}).get('review') or {}))
    if pol.get('auto_resume') is True and not autonomy_permits('review_auto_resume', b):   # review-eng MINOR: only under an adopted policy
        pol['auto_resume'] = False
    # FO-1 F-10 (X32 integ2): a campaign with a fault-only case never auto-resumes. The adopted AUTONOMY-POLICY lists grants only and was
    # adopted before FO-1, so it does not cover the one-slot first-case review; the resume is the operator's until a policy revision that
    # names FAULT_ONLY is adopted (none exists, so none is honoured here: fail closed)
    if pol.get('auto_resume') is True and f10_blocks_auto_resume(camp):
        pol['auto_resume'] = False
    return pol


def f10_blocks_auto_resume(camp):
    """FO-1 F-10: True for a campaign with a fault-only case (it never auto-resumes; review_policy and the batch-status view)."""
    return any(c.get('episode_shape') == FO for c in camp.get('cases') or [])


AUTONOMY_POLICY_SCHEMA = 'day9.factory.autonomy-policy.v1'
AUTONOMY_POLICY_PERMITS = ('host_auto_recover', 'review_auto_resume')


def autonomy_policy_path():   # derived at call time from APPROVED (a test redirects APPROVED after import)
    return APPROVED + '/factory/AUTONOMY-POLICY.json'


def autonomy_policy_problems(p=None):
    """[] only when approved/factory/AUTONOMY-POLICY.json is an adopted, separately reviewed policy (P-1): a 0444 record, status ADOPTED,
    its verbatim operator message and receipt re-hashing, its independent review (0444, first line VERDICT: NO BLOCKER) and its DELEGATED
    GO (decision ADOPT_AUTONOMY_POLICY under that message) re-hashing. The supervisor never writes such a record; only the separate
    adoption tool records/autonomy_policy.py adopt does, from that chain (it verifies its candidate with this function, p = the candidate).
    R-5 E1: the GO is a record under approved/ and decides exactly the permits the policy grants (decisions.permits)."""
    p = p or autonomy_policy_path()
    if not os.path.isfile(p):
        return ['no adopted autonomy policy (%s): automatic HOLD release and automatic resume are off' % p]
    if os.path.islink(p) or os.stat(p).st_mode & 0o222:
        return ['the autonomy policy is writable or a symlink']
    r = json.load(open(p))
    why = [] if r.get('schema') == AUTONOMY_POLICY_SCHEMA and r.get('status') == 'ADOPTED' else ['the autonomy policy is not an ADOPTED %s' % AUTONOMY_POLICY_SCHEMA]
    refs = {k: r.get(k) if isinstance(r.get(k), dict) else {} for k in ('delegation', 'review', 'go_record')}
    for k, x in refs.items():
        if not (isinstance(x.get('path'), str) and os.path.isfile(x['path']) and sha(x['path']) == x.get('sha256')):
            why.append('the autonomy policy %s %s is missing or not its sha256' % (k, x.get('path')))
    if not why and not re.fullmatch(re.escape(GO_INPUTS) + r'/OPERATOR-MESSAGE-[A-Za-z0-9._-]+\.verbatim\.md', refs['delegation']['path']):
        why.append('the autonomy policy message is not a go-inputs/OPERATOR-MESSAGE-*.verbatim.md operator message')
    if not why and (not re.match(re.escape(REPORTS_BASE) + r'/REPORTS-[A-Za-z0-9._-]+/', refs['review']['path'])
                    or os.path.realpath(refs['review']['path']) != refs['review']['path']):
        why.append('the autonomy policy review is not a regular file under REPORTS-*/')
    if not why:
        try:
            rc = json.load(open(refs['delegation']['path'] + '.receipt.json'))
            if rc.get('sha256') != refs['delegation']['sha256']:
                why.append('the autonomy policy message has no matching verbatim-save receipt')
        except (OSError, ValueError):
            why.append('the autonomy policy message has no verbatim-save receipt')
        rv = refs['review']['path']
        if os.stat(rv).st_mode & 0o222 or open(rv, errors='replace').readline().rstrip('\n') != 'VERDICT: NO BLOCKER':
            why.append('the autonomy policy review is not a 0444 NO BLOCKER review')
        g = json.load(open(refs['go_record']['path']))
        if g.get('nature') != 'DELEGATED_OPERATOR_AUTHORITY' or (g.get('decisions') or {}).get('decision') != 'ADOPT_AUTONOMY_POLICY' \
                or g.get('delegation') != {'path': refs['delegation']['path'], 'sha256': refs['delegation']['sha256']}:
            why.append('the autonomy policy GO does not decide ADOPT_AUTONOMY_POLICY under its message')
        if not os.path.abspath(refs['go_record']['path']).startswith(APPROVED + '/'):
            why.append('the autonomy policy GO %s is not a record under approved/' % refs['go_record']['path'])
        if (g.get('decisions') or {}).get('permits') != r.get('permits'):   # R-5 E1: the policy grants exactly what its GO decided
            why.append('the autonomy policy permits %r are not the permits its GO decided %r' % (r.get('permits'), (g.get('decisions') or {}).get('permits')))
        if (g.get('decisions') or {}).get('grants') != r.get('grants'):   # amendment 1 C-5: ... for exactly the grants its GO named
            why.append('the autonomy policy grants %r are not the grants its GO decided %r' % (r.get('grants'), (g.get('decisions') or {}).get('grants')))
    gr = r.get('grants')
    if not (isinstance(gr, list) and gr and all(isinstance(x, str) and re.fullmatch(BATCH_ID_RE, x) for x in gr) and len(set(gr)) == len(gr)):
        why.append('the autonomy policy names no explicit grants list %r (it is never a standing permission for unnamed grants)' % (gr,))
    if not isinstance(r.get('permits'), dict) or set(r['permits']) - set(AUTONOMY_POLICY_PERMITS) or any(not isinstance(v, bool) for v in r['permits'].values()):
        why.append('the autonomy policy permits %r are not booleans of %s' % (r.get('permits'), list(AUTONOMY_POLICY_PERMITS)))
    return why


def autonomy_permits(what, batch=None):
    """An adopted policy permits `what` for this batch: only for a batch whose grant id the policy lists (amendment 1 C-5); no batch, a
    batch without a grant id or an unlisted grant permits nothing."""
    try:
        gid = ((batch or {}).get('grant') or {}).get('id')
        r = json.load(open(autonomy_policy_path()))
        return (not autonomy_policy_problems() and isinstance(gid, str) and gid in r['grants'] and r['permits'].get(what) is True)
    except Exception:   # fail closed: anything unreadable permits nothing
        return False


def review_file_problems(camp, case_id, review, verdict):
    """AUTONOMY-V1: a production gate review is bound to its exact file: a 0444 regular file under LR/REPORTS-*/ whose first line is
    'VERDICT: <verdict>', newer than the reviewed CASE-RESULT, whose bytes no other recorded gate review used. [] = bound."""
    why, p = [], os.path.abspath(review)
    if verdict not in REVIEW_VERDICTS:
        why.append('verdict %r is not one of %s' % (verdict, list(REVIEW_VERDICTS)))
    if not re.match(re.escape(REPORTS_BASE) + r'/REPORTS-[A-Za-z0-9._-]+/', p) or os.path.realpath(p) != p or not os.path.isfile(p):
        why.append('the review %s is not a regular file under %s/REPORTS-*/' % (p, REPORTS_BASE))
        return why
    if os.stat(p).st_mode & 0o222:
        why.append('the review file is writable (a bound review is 0444)')
    first = open(p, errors='replace').readline().rstrip('\n')
    if first != 'VERDICT: %s' % verdict:
        why.append('the review file first line %r is not "VERDICT: %s"' % (first[:80], verdict))
    rp = cdir(camp) + '/cases/%s/CASE-RESULT.json' % case_id
    if not os.path.isfile(rp) or os.stat(p).st_mtime < os.stat(rp).st_mtime:
        why.append('the review file is not newer than the reviewed CASE-RESULT')
    h = sha(p)
    for g in glob.glob(FACTORY + '/campaigns/*/REVIEW-GATE.json'):
        if json.load(open(g)).get('review', {}).get('sha256') == h:
            why.append('the review bytes were already recorded by %s' % os.path.relpath(g, FACTORY))
    return why


def review_paused_at(camp, case_id):
    return next((e['at'] for e in events(camp) if e['kind'] == 'AWAITING_REVIEW' and e.get('case') == case_id), None)


def review_ok(camp):
    g = gate_case(camp)
    if g is None:
        return False, 'no completed pair to review yet'
    p = cdir(camp) + '/REVIEW-GATE.json'
    if not os.path.exists(p):
        if is_production(camp):   # AUTONOMY-V1: a review must be RECORDED within the window from the gate pause (review-eng MAJOR-1: an
            # approval recorded in time never expires; later cases, a HOLD or a STOPPED resume after the window are unaffected)
            t = review_paused_at(camp, g['case_id'])
            w = review_policy(camp)['window_hours']
            if t and (datetime.datetime.now(datetime.timezone.utc) - datetime.datetime.fromisoformat(t.replace('Z', '+00:00'))).total_seconds() > w * 3600:
                return False, '%s: no review was recorded within the first-pair review window of %s h from the pause at %s' % (WINDOW_EXPIRED, w, t)
        return False, 'no independent review of the %s (%s) recorded' % (gate_noun(camp, g), g['case_id'])
    r = json.load(open(p))
    if not os.path.isfile(r['review']['path']) or sha(r['review']['path']) != r['review']['sha256']:
        return False, 'the recorded gate review file changed'
    if r.get('verdict') != 'NO BLOCKER' or r.get('case_id') != g['case_id']:
        if is_production(camp):   # R-5 A4-5: a recorded BLOCKER is final for the gate (write-once); past the window the campaign HALTS
            t = review_paused_at(camp, g['case_id'])
            w = review_policy(camp)['window_hours']
            if t and (datetime.datetime.now(datetime.timezone.utc) - datetime.datetime.fromisoformat(t.replace('Z', '+00:00'))).total_seconds() > w * 3600:
                return False, '%s: the recorded gate review of %s is %r (no NO BLOCKER can be recorded; the %s h window from the pause at %s has passed)' % (
                    WINDOW_EXPIRED, r.get('case_id'), r.get('verdict'), w, t)
        return False, 'gate review of %s verdict is %r' % (r.get('case_id'), r.get('verdict'))
    if is_production(camp) and open(r['review']['path'], errors='replace').readline().rstrip('\n') != 'VERDICT: NO BLOCKER':
        return False, 'the recorded gate review file does not state VERDICT: NO BLOCKER on its first line'
    if is_production(camp):   # R-2 item 4: the approval holds only for exactly the evidence, campaign, grant and sources it was recorded for
        got, want = r.get('binding'), approval_binding(camp, g['case_id'])
        if not isinstance(got, dict):   # an approval recorded without its binding approves nothing
            return False, 'the recorded approval carries no identity binding'
        if got != want:
            return False, 'the recorded approval is bound to other identities (%s)' % sorted(k for k in set(got) | set(want) if got.get(k) != want.get(k))
        for o in glob.glob(FACTORY + '/campaigns/*/REVIEW-GATE.json'):
            if os.path.realpath(o) != os.path.realpath(p) and json.load(open(o)).get('review', {}).get('sha256') == r['review']['sha256']:
                return False, 'the recorded review bytes also approve %s (an approval is never replayed for another campaign)' % os.path.relpath(o, FACTORY)
    return True, ''


def approval_binding(camp, case_id):
    """R-2 item 4: the identities a production first-pair approval is bound to (recomputed at every use; any change voids the approval)."""
    rp = cdir(camp) + '/cases/%s/CASE-RESULT.json' % case_id
    res = json.load(open(rp)) if os.path.isfile(rp) else {}
    pr = camp.get('production') or {}
    ref = lambda x: {'id': (x or {}).get('id'), 'sha256': (x or {}).get('sha256')}
    mp = (res.get('preservation_manifest') or {}).get('path')
    return {'campaign_id': camp['campaign_id'], 'campaign_sha256': camp['_sha256'], 'case_id': case_id,
            'case_result_sha256': sha(rp) if os.path.isfile(rp) else None,
            # review-sci delta-3 MINOR: the manifest file as it is now (not only the sha the CASE-RESULT recorded for it)
            'preservation_manifest_sha256': sha(mp) if mp and os.path.isfile(mp) else None,
            'grant': ref(pr.get('grant')), 'authority': ref(pr.get('authority')), 'batch_id': pr.get('batch_id'),
            'release_name': release_name(camp), 'release_revision': camp.get('release'), 'binary_sha256': camp.get('binary_sha256'),
            'q01_record_sha256': (camp.get('q01') or {}).get('sha256'),
            # review-eng delta-3 MINOR-2: the INSTALLED supervisor (the one that runs the batch), never the bytes of the copy that records the
            # review; an install while a campaign is paused at its gate voids the approval (fail closed; RUNBOOK: no install during a paused batch)
            'supervisor_tool_sha256': sha(TOOLS + '/arena_factory.py') if os.path.isfile(TOOLS + '/arena_factory.py') else None,
            # FO-1: a fault-only gate case binds its shape too (absent for a PAIR case: no recorded approval changes)
            **({'episode_shape': FO} if res.get('episode_shape') == FO else {})}


def accepts_continuation(camp):
    """Only a C12 campaign that is not a production campaign accepts an operator continuation (PRODUCTION-V1 policy none; D17)."""
    return not is_production(camp) and release_name(camp) == 'C12'


def continuations(camp):
    """The operator continuations that bind (and so may re-anchor the review gate, name resume cases and exclude cases). R-5 E4 (policy
    review MAJOR-6): never one of a campaign that accepts no continuation, and only a CONTINUATION-<case>.json of a halted case of this
    campaign that continuation_ok binds (campaign, exact CASE-RESULT bytes and halt reasons, human GO). Any other CONTINUATION-*.json is
    ignored here and refused by continuation_refusals (pre_case_gates, batch_refusals): it never re-anchors silently."""
    if not accepts_continuation(camp):
        return []
    out = []
    for p in sorted(glob.glob(cdir(camp) + '/CONTINUATION-*.json')):
        try:
            c = json.load(open(p))
        except (OSError, ValueError):
            continue
        case = next((x for x in camp['cases'] if isinstance(c, dict) and x['case_id'] == c.get('case_id')), None)
        if case is None or os.path.basename(p) != 'CONTINUATION-%s.json' % case['case_id']:
            continue
        res = case_result(camp, case)
        if res and res.get('halt') and continuation_ok(camp, case, res)[0]:
            out.append(c)
    return out


def continuation_ok(camp, case, res):
    """A halted case may be passed only by a write-once operator continuation record that names this case, the exact sealed
    CASE-RESULT bytes and exactly its halt reasons, bound to a human GO record under approved/ that authorizes the resume."""
    if is_production(camp):
        return False, 'a production campaign accepts no continuation after a halt (PRODUCTION-V1 policy continuation none)'
    if release_name(camp) != 'C12':
        return False, 'a %s campaign accepts no continuation after a halt (DELEGATED-DECISIONS D17)' % release_name(camp)
    p = cdir(camp) + '/CONTINUATION-%s.json' % case['case_id']
    if not os.path.exists(p):
        return False, 'no operator continuation for %s' % case['case_id']
    try:
        c = json.load(open(p))
    except ValueError:
        return False, 'the operator continuation for %s is not readable JSON' % case['case_id']
    if not isinstance(c, dict):
        return False, 'the operator continuation for %s is not a record' % case['case_id']
    rp = cdir(camp) + '/cases/%s/CASE-RESULT.json' % case['case_id']
    go = c.get('go_record') or {}
    why = []
    if c.get('case_id') != case['case_id'] or not os.path.isfile(rp) or c.get('case_result_sha256') != sha(rp) or c.get('accepted_halt_reasons') != res['halt']:
        why.append('continuation does not bind this case result and its exact halt reasons')
    # R-5 E4: bound to this campaign: its id, its exact CAMPAIGN.json bytes (recorded by continue since R-5; a record written before only
    # binds them through the CASE-RESULT, which names its campaign_sha256)
    if c.get('campaign') != camp['campaign_id'] or c.get('campaign_sha256', camp['_sha256']) != camp['_sha256'] \
            or res.get('campaign') != camp['campaign_id'] or res.get('campaign_sha256') != camp['_sha256']:
        why.append('continuation is not bound to campaign %s %s' % (camp['campaign_id'], camp['_sha256'][:12]))
    if c.get('review_gate_anchor') not in [x['case_id'] for x in camp['cases']] or c.get('review_gate_anchor') not in (c.get('resume_cases') or []):
        why.append('continuation review_gate_anchor %r is not a resumed case of this campaign' % (c.get('review_gate_anchor'),))
    if not (go.get('path', '').startswith(APPROVED + '/') and os.path.isfile(go['path']) and sha(go['path']) == go.get('sha256')):
        why.append('continuation GO record missing or changed')
    else:
        g = json.load(open(go['path']))
        d = g.get('decisions') or {}
        if g.get('approver_is_human') is not True or d.get('campaign_id') != camp['campaign_id'] or d.get('halted_case') != case['case_id']:
            why.append('continuation GO does not authorize resuming %s after %s' % (camp['campaign_id'], case['case_id']))
        if sorted(d.get('resume_cases') or []) != sorted(c.get('resume_cases') or []):
            why.append('continuation resume_cases differ from the GO')
        if sorted(d.get('excluded_cases') or []) != sorted(c.get('excluded_cases') or []):
            why.append('continuation excluded_cases differ from the GO')
    return (not why), '; '.join(why)


def resume_allowed(camp, case):
    """After an operator continuation only the cases it names may start."""
    cs = continuations(camp)
    return not cs or all(case['case_id'] in c['resume_cases'] for c in cs)


def exclusion(camp, case):
    """The operator continuation that excludes this never-started case (decisions.excluded_cases), or None. An excluded case
    has no root and no CASE_START, never starts, and every one of its seeds is retired (factory/RETIRED-SEEDS.jsonl)."""
    for c in continuations(camp):
        if case['case_id'] in (c.get('excluded_cases') or []):
            started = any(e['kind'] == 'CASE_START' and e.get('case') == case['case_id'] for e in events(camp))
            if not os.path.lexists(ROOTS + '/' + case['case_id']) and not started and set(case['seeds'].values()) <= retired_seeds():
                return c
    return None


def continuation_refusals(camp):
    """R-5 E4: every CONTINUATION-*.json in the campaign directory that does not bind (continuations): any one at all for a production or
    non-C12 campaign (which accept none), or one that is unreadable, misnamed, not of a halted case, or that continuation_ok refuses. A
    durable HALT-class refusal (no 'STOP' in it): no case starts and the batch refuses while the file stands. [] = none."""
    files = sorted(glob.glob(cdir(camp) + '/CONTINUATION-*.json'))
    if not files:
        return []
    if not accepts_continuation(camp):
        return ['continuation refused: %s holds %s but a %s campaign accepts no continuation (it never re-anchors the review gate)' % (
            camp['campaign_id'], [os.path.basename(f) for f in files], 'production' if is_production(camp) else release_name(camp))]
    bound = {'CONTINUATION-%s.json' % c['case_id'] for c in continuations(camp)}
    return ['continuation refused: %s/%s does not bind a halted case of this campaign (campaign, CASE-RESULT, halt reasons, GO)' % (
        camp['campaign_id'], os.path.basename(f)) for f in files if os.path.basename(f) not in bound]


def summarize(camp, res):
    s = ', '.join('%s %s %s seed %s' % (x['sequence'], x['episode_mode'], x['category'], x['seed']) for x in res['slots'])
    return '%s %s case %d (%s %s): %s; verdict %s%s' % (camp['campaign_id'], res['case_id'], res['order'], res['code'], res['family'], s,
                                                      res['verdict'], ('; HALT: ' + '; '.join(res['halt'])) if res['halt'] else '')


# ---------------------------------------------------------------- supervisor loop

def supervise(path):
    os.environ['ARENA_FACTORY_SUPERVISOR'] = '1'   # AUTONOMY-V1: a supervisor process never creates or approves a grant (the authority's pin command refuses under it)
    camp = load_campaign(path)
    why = batch_runner_violations(camp)   # release review MAJOR-2: the supervise subcommand never runs a PRODUCTION campaign
    if why:
        print('REFUSED (nothing written):', json.dumps(why))
        sys.exit(4)
    os.makedirs(cdir(camp), exist_ok=True)
    lk = open(FACTORY + '/WRITER.lock', 'a')
    try:
        fcntl.flock(lk, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        raise SystemExit('another arena-factory supervisor holds factory/WRITER.lock')
    try:
        return _supervise(camp)
    finally:
        exit_state(camp)


def exit_state(camp):
    """NIT-1 (D3 final verification): STATE.json never keeps a live-looking supervisor_pid / unit_state after the supervisor exits;
    unit_state becomes the case unit's state as observed at exit."""
    try:
        cur = load_state(camp).get('current_case')
        us = (unit_show(unit_name({'case_id': cur})).get('ActiveState') or 'unknown') if cur else None
    except Exception:  # the state write below is what matters; never mask the supervisor's own exit
        us = 'unknown'
    save_state(camp, supervisor_pid=None, supervisor_exited_at=now(), unit_state=us, unit_state_observed='at supervisor exit')


def _supervise(camp):
    why = validate(camp)
    if why:
        save_state(camp, phase='REFUSED', reasons=why)
        event(camp, 'REFUSED', reasons=why)
        sys.exit(4)
    if not load_pins(camp):
        # Supervisor review MINOR-4: the record bytes are pinned once, in a write-once file, at the first supervisor start.
        write_once(cdir(camp) + '/PINS.json', {c['case_id']: {'config': sha(c['config']), 'authorization': sha(c['authorization'])} for c in camp['cases']})
    if not load_state(camp).get('first_case_started_at'):
        # Supervisor review MINOR-2: the wall-clock budget starts at the first case attempt, also when a human started it.
        t0 = first_root_time(camp)
        if t0:
            save_state(camp, first_case_started_at=t0)
    save_state(camp, phase='SUPERVISING', supervisor_pid=os.getpid(), reasons=[])
    event(camp, 'SUPERVISOR_START', pid=os.getpid(), tool_sha256=sha(ME), tool_snapshot=snapshot_tool()['path'])
    for case in sorted(camp['cases'], key=lambda c: c['order']):
        res = case_result(camp, case)
        unit = unit_name(case)
        if res is None:
            # Adoption after a restart (or a human-started case unit): wait for a running case unit, then judge by evidence.
            s = unit_show(unit)
            if s.get('ActiveState') in ('active', 'activating', 'deactivating'):
                s = wait_unit(camp, case)
            started = any(e['kind'] == 'CASE_START' and e.get('case') == case['case_id'] for e in events(camp))
            if os.path.lexists(ROOTS + '/' + case['case_id']):
                res = finalize(camp, case, s)
                event(camp, 'CASE_FINALIZED', case=case['case_id'], verdict=res['verdict'], halt=res['halt'])
                ledger(summarize(camp, res))
                build_snapshot_safe(camp)
                event(camp, 'CASE_CATALOGUED', case=case['case_id'])
            elif started:
                refused(camp, case, s)
        if res is not None:
            reconcile_finalized(camp, case, res)   # R-5 E6: a supervisor that died after finalize: its records and catalogue build, once
            if res['halt']:
                ok, why = continuation_ok(camp, case, res)
                if not ok:
                    save_state(camp, phase='HALTED', current_case=case['case_id'], reasons=res['halt'] + [why])
                    event(camp, 'HALTED', case=case['case_id'], reasons=res['halt'])
                    ledger('%s HALTED after %s: %s' % (camp['campaign_id'], case['case_id'], '; '.join(res['halt'])))
                    sys.exit(4)
                if not any(e['kind'] == 'CONTINUED_AFTER_HALT' and e.get('case') == case['case_id'] for e in events(camp)):
                    event(camp, 'CONTINUED_AFTER_HALT', case=case['case_id'], continuation=cdir(camp) + '/CONTINUATION-%s.json' % case['case_id'])
                continue
            g = gate_case(camp)
            if g and g['case_id'] == case['case_id']:
                ok, why = review_ok(camp)
                if not ok and why.startswith(WINDOW_EXPIRED):   # AUTONOMY-V1: past the resume window the campaign HALTS (final)
                    save_state(camp, phase='HALTED', current_case=case['case_id'], reasons=[why])
                    event(camp, 'HALTED', case=case['case_id'], reasons=[why])
                    ledger('%s HALTED after %s (no seed consumed): %s' % (camp['campaign_id'], case['case_id'], why))
                    sys.exit(4)
                if not ok:
                    save_state(camp, phase='AWAITING_REVIEW', current_case=case['case_id'], reasons=['independent review of the %s required' % gate_noun(camp, g)])
                    event(camp, 'AWAITING_REVIEW', case=case['case_id'])
                    return
            continue
        if exclusion(camp, case):
            if not any(e['kind'] == 'CASE_EXCLUDED' and e.get('case') == case['case_id'] for e in events(camp)):
                event(camp, 'CASE_EXCLUDED', case=case['case_id'], seeds_retired=sorted(case['seeds'].values()))
                ledger('%s %s excluded by the operator continuation before start: no root, seeds retired' % (camp['campaign_id'], case['case_id']))
            continue
        if not resume_allowed(camp, case):
            save_state(camp, phase='HALTED', current_case=case['case_id'], reasons=['%s is not named by the operator continuation' % case['case_id']])
            sys.exit(4)
        g = gate_case(camp)
        if g is not None and g['order'] < case['order']:
            ok, why = review_ok(camp)
            if not ok and why.startswith(WINDOW_EXPIRED):   # AUTONOMY-V1: past the resume window the campaign HALTS (final)
                save_state(camp, phase='HALTED', current_case=case['case_id'], reasons=[why])
                event(camp, 'HALTED', case=case['case_id'], reasons=[why])
                ledger('%s HALTED before %s (no seed consumed): %s' % (camp['campaign_id'], case['case_id'], why))
                sys.exit(4)
            if not ok:
                save_state(camp, phase='AWAITING_REVIEW', current_case=case['case_id'], reasons=[why])
                event(camp, 'AWAITING_REVIEW', case=case['case_id'], reason=why)
                return
        gates = pre_case_gates(camp, case)
        if gates:
            stopping = gate_phase(gates) == 'STOPPED'   # R-5 A4-4: structural STOP class, a HALT reason always HALTS
            save_state(camp, phase='STOPPED' if stopping else 'HALTED', current_case=case['case_id'], reasons=gates)
            event(camp, 'STOPPED' if stopping else 'HALTED', case=case['case_id'], reasons=gates)
            if not stopping:
                ledger('%s HALTED before %s (no seed consumed): %s' % (camp['campaign_id'], case['case_id'], '; '.join(gates)))
            sys.exit(0 if stopping else 4)
        if is_production(camp):   # AUTONOMY-V1 P-1: the host readiness gate; a failing gate HOLDs (no case unit exists meanwhile)
            held = host_hold(camp, case)
            if held is not None:
                phase, reasons = held
                save_state(camp, phase=phase, current_case=case['case_id'], reasons=reasons)
                event(camp, phase, case=case['case_id'], reasons=reasons)
                if phase == 'HALTED':
                    ledger('%s HALTED before %s (no seed consumed): %s' % (camp['campaign_id'], case['case_id'], '; '.join(reasons)))
                sys.exit(0 if phase == 'STOPPED' else 4)
        chk = d9_check(camp, case)
        if chk['verdict'] != 'PASS':
            write_once(cdir(camp) + '/cases/%s/D9-CHECK-REFUSED.json' % case['case_id'], chk)
            save_state(camp, phase='HALTED', current_case=case['case_id'], reasons=['d9-check refused: %s' % chk.get('not_pass')])
            event(camp, 'HALTED', case=case['case_id'], reasons=['d9-check refused'])
            sys.exit(4)
        p = EVIDENCE + '/%s/D9-CHECK.json' % case['case_id']
        write_once(p if not os.path.exists(p) else p.replace('.json', '.%s.json' % now()), chk['report'])
        g = preseed_check(camp, case)
        p = EVIDENCE + '/%s/PRESEED-GATE.json' % case['case_id']
        write_once(p if not os.path.exists(p) else p.replace('.json', '.%s.json' % now()), g.get('doc') or g)
        u, usha = install_case_unit(camp, case)
        before = unit_show(unit).get('InvocationID')
        # R-5 E2 / amendment 1 (D-16): a STOP requested after the gates passed (during a HOLD release, d9-check or the unit install) still
        # holds: re-checked immediately before CASE_START and the systemctl start (only an append-only event and the ledger line lie
        # between; the unit's own ConditionPathExists=! on every STOP path covers that last window: a skipped unit leaves no root and
        # consumes no seed)
        late = stop_requests(camp)
        if late:
            save_state(camp, phase='STOPPED', current_case=case['case_id'], reasons=late)
            event(camp, 'STOPPED', case=case['case_id'], reasons=late, before='CASE_START (no case unit started, no seed consumed)')
            sys.exit(0)
        event(camp, 'CASE_START', case=case['case_id'], unit=unit, unit_sha256=usha, seeds=case['seeds'])
        if not load_state(camp).get('first_case_started_at'):
            save_state(camp, first_case_started_at=now())
        ledger('%s STARTING case %d %s (%s %s) via %s %s (Restart=no) - single run, never retried' % (
            camp['campaign_id'], case['order'], case['case_id'], case['code'], case['family'], unit, usha[:8]))
        r = run(['systemctl', '--user', 'start', '--no-block', unit])
        if r.returncode != 0:
            save_state(camp, phase='HALTED', reasons=['systemctl start failed: ' + r.stderr.strip()])
            sys.exit(4)
        # Supervisor review MINOR-3: wait until systemd has a new invocation of the unit before judging it.
        for _ in range(120):
            if unit_show(unit).get('InvocationID') not in (None, '', before):
                break
            time.sleep(1)
        else:
            save_state(camp, phase='HALTED', reasons=['the case unit never got a new invocation after start'])
            event(camp, 'HALTED', case=case['case_id'], reasons=['no new invocation'])
            sys.exit(4)
        s = wait_unit(camp, case)
        if not os.path.lexists(ROOTS + '/' + case['case_id']):
            refused(camp, case, s)
        res = finalize(camp, case, s)
        event(camp, 'CASE_FINALIZED', case=case['case_id'], verdict=res['verdict'], halt=res['halt'])
        ledger(summarize(camp, res))
        build_snapshot_safe(camp)
        event(camp, 'CASE_CATALOGUED', case=case['case_id'])
        if res['halt']:
            save_state(camp, phase='HALTED', current_case=case['case_id'], reasons=res['halt'])
            event(camp, 'HALTED', case=case['case_id'], reasons=res['halt'])
            sys.exit(4)
        g = gate_case(camp)
        if g and g['case_id'] == case['case_id'] and not review_ok(camp)[0]:
            save_state(camp, phase='AWAITING_REVIEW', current_case=case['case_id'], reasons=['independent review of the %s required' % gate_noun(camp, g)])
            event(camp, 'AWAITING_REVIEW', case=case['case_id'])
            return
    save_state(camp, phase='COMPLETE', current_case=None, reasons=[])
    event(camp, 'COMPLETE')
    ledger('%s COMPLETE: every case attempted once' % camp['campaign_id'])


def reconcile_finalized(camp, case, res):
    """R-5 E6: a CASE-RESULT exists (finalize writes it once) but the supervisor may have died before recording it. Records CASE_FINALIZED
    (reconciled) and the ledger summary when no CASE_FINALIZED of the case exists, and builds the catalogue when no build outcome
    (CATALOGUE_SNAPSHOT / CATALOGUE_FAILED / CASE_CATALOGUED) follows the case's last CASE_FINALIZED. Never re-runs a case or finalize."""
    cid = case['case_id']
    ev = events(camp)
    fin = [i for i, e in enumerate(ev) if e['kind'] == 'CASE_FINALIZED' and e.get('case') == cid]
    if not fin:
        event(camp, 'CASE_FINALIZED', case=cid, verdict=res['verdict'], halt=res['halt'], reconciled=True)
        ledger(summarize(camp, res) + ' (recorded on supervisor restart)')
        ev = events(camp)
        fin = [i for i, e in enumerate(ev) if e['kind'] == 'CASE_FINALIZED' and e.get('case') == cid]
    if not any(e['kind'] in ('CATALOGUE_SNAPSHOT', 'CATALOGUE_FAILED') or (e['kind'] == 'CASE_CATALOGUED' and e.get('case') == cid)
               for e in ev[fin[-1] + 1:]):
        build_snapshot_safe(camp)
        event(camp, 'CASE_CATALOGUED', case=cid, reconciled=True)


def refused(camp, case, s):
    """A case unit that ran but created no root: its preflight (ExecStartPre) or the controller refused before any ledger
    record, so no seed was consumed. Recorded and halts the campaign; never auto-retried."""
    r = {'case': case['case_id'], 'unit': s, 'reason': 'a start was recorded but no root exists: the preflight or the controller refused '
         '(or the start never took effect) before any seed was consumed'}
    p = cdir(camp) + '/cases/%s/PREFLIGHT-REFUSED.json' % case['case_id']
    if not os.path.exists(p):
        write_once(p, r)
    save_state(camp, phase='HALTED', current_case=case['case_id'], reasons=[r['reason']])
    event(camp, 'HALTED', case=case['case_id'], reasons=[r['reason']])
    ledger('%s HALTED: %s %s' % (camp['campaign_id'], case['case_id'], r['reason']))
    sys.exit(4)


def events(camp):
    p = cdir(camp) + '/EVENTS.jsonl'
    return [json.loads(l) for l in open(p) if l.strip()] if os.path.exists(p) else []


def build_snapshot_safe(camp):
    try:
        v = build_snapshot()
        event(camp, 'CATALOGUE_SNAPSHOT', version=v)
    except (SystemExit, Exception) as e:  # a catalogue failure never touches evidence; it is reported, not fatal
        event(camp, 'CATALOGUE_FAILED', error=str(e)[:500])
    if is_production(camp):   # AUTONOMY-V1 (R-2 item 1): the outcome is durable in the campaign STATE too
        save_state(camp, catalogue=catalogue_status())


# AUTONOMY-V1 (R-2 item 1): every catalogue build attempt (the supervisor's after each case, and the operator's `dataset`) writes the durable
# factory/CATALOGUE-STATUS.json (and appends factory/CATALOGUE-STATUS.jsonl). A refused or failed build is shown by status / batch-status,
# fails the pre-resume check, and stops the next production case start (STOPPED: no case starts until a catalogue build succeeds).
def catalogue_status_path():   # derived at call time from FACTORY (a test redirects FACTORY after import)
    return FACTORY + '/CATALOGUE-STATUS.json'


def catalogue_status():
    return json.load(open(catalogue_status_path())) if os.path.isfile(catalogue_status_path()) else None


def record_catalogue_status(ok, version=None, error=None):
    rec = {'schema': 'day9.factory.catalogue-status.v1', 'ok': ok, 'at': now(), 'version': version, 'error': (error or '')[:1500] or None,
           'current': os.path.basename(os.path.realpath(CATALOGUE + '/CURRENT')) if os.path.lexists(CATALOGUE + '/CURRENT') else None}
    # R-5 (A5, contract C-7 / A6 D-8): the built version's SHA256SUMS hash, recorded outside the version in the append-only status log (an anchor
    # against a consistent rewrite), and the custody status the version was built under (stored token LOCAL; never canonical or off-VM)
    vd = CATALOGUE + '/' + version if version else None
    if vd and os.path.isfile(vd + '/SHA256SUMS'):
        rec['sha256sums_sha256'] = sha(vd + '/SHA256SUMS')
    rec['custody'] = catalogue_status_custody(vd)
    os.makedirs(FACTORY, exist_ok=True)
    atomic_json(catalogue_status_path(), rec)
    append_line(FACTORY + '/CATALOGUE-STATUS.jsonl', json.dumps(rec, sort_keys=True))
    return rec


def catalogue_status_problems():
    st = catalogue_status()
    if st is not None and st.get('ok') is not True:
        return ['catalogue STOP: the last catalogue build (%s) was refused or failed: %s; CURRENT stays %s; no case starts until a catalogue build '
                'succeeds' % (st.get('at'), st.get('error'), st.get('current'))]
    return catalogue_status_integrity(st)


def catalogue_status_custody(vd=None):
    """The custody status a catalogue version is built under (R-5, A5). The stored token is LOCAL (CUSTODY_POLICIES); LOCAL_ONLY is only the
    verifier's derived report label. No off-VM custody exists and canonical admission stays 0."""
    ca = None
    if vd and os.path.isfile(vd + '/CATALOGUE.json'):
        try:
            ca = json.load(open(vd + '/CATALOGUE.json')).get('canonical_admitted')
        except (OSError, ValueError):
            ca = None
    return {'policy': 'LOCAL', 'policies_adopted': list(CUSTODY_POLICIES), 'off_vm': 'NONE', 'canonical_admitted': ca,
            'medium': 'a local copy on this VM disk (not independent off-VM custody)'}


def catalogue_status_integrity(st=None):
    """R-5 (A5, fail closed): before a production case starts, the published catalogue must still be what was published. CURRENT must be a
    relative symlink to the highest vNNNN, its SHA256SUMS must verify, list every file and (when the status log recorded it) hash to the
    recorded sha256sums_sha256, its canonical_admitted must be 0, and the frozen splits ledger must load. [] when there is no catalogue yet."""
    cur = CATALOGUE + '/CURRENT'
    if not os.path.lexists(cur):
        return []
    why = []
    vs = sorted(x for x in os.listdir(CATALOGUE) if re.fullmatch(r'v\d{4}', x) and os.path.isdir(CATALOGUE + '/' + x))
    t = os.readlink(cur) if os.path.islink(cur) else None
    if t is None or t != (vs[-1] if vs else None):
        why.append('CURRENT -> %r is not a symlink to the highest version %s' % (t, vs[-1] if vs else None))
    if st and st.get('current') and st['current'] != t:
        why.append('CURRENT -> %r, but the last catalogue status names %s' % (t, st['current']))
    vd = CATALOGUE + '/' + t if t and re.fullmatch(r'v\d{4}', t) else None
    if vd and os.path.isfile(vd + '/SHA256SUMS') and not os.path.islink(vd + '/SHA256SUMS'):
        try:
            n, failed = check_sums(vd, vd + '/SHA256SUMS')
            listed = {l.rstrip('\n').split('  ', 1)[1] for l in open(vd + '/SHA256SUMS') if '  ' in l}
        except (OSError, ValueError) as e:
            n, failed, listed = 0, ['<unreadable: %s>' % e], set()
        extra = [f for f in tree_files(vd) if f != 'SHA256SUMS' and f not in listed]
        if failed or extra or os.path.islink(vd) or any(os.path.islink(os.path.join(dp, x)) for dp, ds, fs in os.walk(vd) for x in ds + fs):
            why.append('%s does not verify (%d failed, %d unsealed files, or a symlink): %s' % (t, len(failed), len(extra), (failed + extra)[:5]))
        if (st or {}).get('version') == t and st.get('sha256sums_sha256') and sha(vd + '/SHA256SUMS') != st['sha256sums_sha256']:
            why.append('%s SHA256SUMS no longer hashes to the sha256 recorded when it was built (a rewritten version)' % t)
        try:
            if json.load(open(vd + '/CATALOGUE.json')).get('canonical_admitted') != 0:
                why.append('%s CATALOGUE.json canonical_admitted is not 0' % t)
        except (OSError, ValueError):
            why.append('%s CATALOGUE.json is unreadable' % t)
    else:
        why.append('CURRENT %r has no SHA256SUMS' % t)
    for lp in (splits_ledger(), splits_ledger_fo()):   # FO-1: the fault-only ledger too (absent: nothing)
        if os.path.isfile(lp):
            try:
                _load_sibling('d9_split_snapshot').load(lp)
            except (SystemExit, Exception) as e:
                why.append('the frozen splits ledger %sdoes not verify: %s' % ('' if lp == splits_ledger() else os.path.basename(lp) + ' ',
                                                                             (str(e) or type(e).__name__)[:300]))
    return ['catalogue STOP: the published catalogue failed its integrity check: %s; no case starts until it verifies' % w for w in why]


# ---------------------------------------------------------------- catalogue / dataset

HISTORIC = [  # cases attempted before the factory (their roots are sealed; read-only)
    {'case_id': 'lr-case-p24', 'family_code': 'F02', 'actuator_id': 'F-SERVICE-LATENCY', 'kind': 'PILOT', 'template': 'LOW-v1'},
    {'case_id': 'lr-case-p22', 'family_code': 'F02', 'actuator_id': 'F-SERVICE-LATENCY', 'kind': 'PILOT', 'template': 'LOW-v1'},
]
PRE_FACTORY_CASES = {h['case_id'] for h in HISTORIC}   # judged before the factory (Q01 v1 / v2); no CASE-RESULT, so no marker count
ACTUATOR = {'F01': 'F-POD-CRASH', 'F02': 'F-SERVICE-LATENCY', 'F03': 'F-ERROR-RATE', 'F04': 'F-PG-LOCK-CONTENTION', 'F05': 'F-REDIS-LATENCY',
            'F06': 'F-BAD-DEPLOY', 'F07': 'F-KAFKA-CONSUMER-SLOWDOWN', 'F08': 'F-RABBIT-CONSUMER-SLOWDOWN', 'F09': 'F-MINIO-LATENCY'}


def all_campaigns():
    out = []
    for p in sorted(glob.glob(FACTORY + '/campaigns/*/STATE.json')):
        st = json.load(open(p))
        for cp in glob.glob(APPROVED + '/**/CAMPAIGN.json', recursive=True):
            c = json.load(open(cp))
            if c.get('campaign_id') == st['campaign']:
                c['_path'], c['_sha256'] = cp, sha(cp)
                out.append(c)
    return out


HISTORIC_ATTEMPTS = [  # pre-factory F02 attempts (sealed roots; categories from their sealed records)
    {'case': 'lr-case-p24', 'campaign': 'M-1 (pre-factory)', 'status': 'ATTEMPTED_NOT_VALIDATED', 'slots': ['LOCAL_RESEARCH_TRAINABLE', 'REJECT'], 'at': '1',
     'evidence': 'lr-case-p24: E1 LOCAL_RESEARCH_TRAINABLE, E2 Q01 v1 REJECT (preserved)'},
    {'case': 'lr-case-p22', 'campaign': 'GO-3A-P (pre-factory)', 'status': 'LIVE_VALIDATED', 'slots': ['LOCAL_RESEARCH_TRAINABLE', 'LOCAL_RESEARCH_TRAINABLE'],
     'at': '2', 'evidence': 'lr-case-p22 (GO-3A-P): E1 and E2 LOCAL_RESEARCH_TRAINABLE'}]
COVERAGE_RANK = {'LIVE_VALIDATED': 4, 'ATTEMPTED_NOT_VALIDATED': 3, 'EXCLUDED_NOT_RUN': 2, 'AUTHORIZED_NOT_YET_RUN': 1}
# FO-1: a family validated only by fault-only cases ranks between LIVE_VALIDATED (a PAIR case) and ATTEMPTED_NOT_VALIDATED: only a PAIR
# attempt is LIVE_VALIDATED, so the 8/9 family score keeps its PAIR meaning
COVERAGE_RANK['LIVE_VALIDATED_FAULT_ONLY'] = 3.5
LABEL_OF = {'REJECT': 'REJECTED'}   # CASE-RESULT category -> CAMPAIGN-TOTALS key


def slot_category(s):
    """The CASE-RESULT category of a slot; a slot closed STOPPED by a stop or abort is INTERRUPTED (results finalised before that
    rule said REVIEW); a trainable slot the catalogue refuses under P-2 is NOT_ADMITTED_P2 (R-5 C-3a)."""
    if s.get('catalogue_category'):   # R-5 C-3a: NOT_ADMITTED_P2 (catalogue_view; never in a CASE-RESULT)
        return s['catalogue_category']
    return 'INTERRUPTED' if s.get('outcome') == 'STOPPED' else s['category']


def case_cleanup(res):
    ok = (res.get('cleanup') or {}).get('arena_ep_namespaces') == 0 and (res.get('cleanup') or {}).get('pvs') == 0 and \
        all(g.get('cleanup_verified') is True for g in (res.get('guard') or {}).values())
    return 'PASS' if ok else 'FAIL'


CASE_RESULT_VOCAB = {'REJECTED': 'REJECT'}   # aggregator label -> CASE-RESULT category (NIT-3)


def family_counts(results, coverage):
    """MINOR-3 (D3 final verification): distinct families with a LOCAL_RESEARCH_TRAINABLE HEALTHY / CONTROLLED_FAULT slot in ANY
    attempt (sealed CASE-RESULT categories; pre-factory attempts from their sealed slot categories [E1, E2]), and the families with
    any executed attempt. Never the aggregator's merged last-case row."""
    out = {'HEALTHY': set(), 'CONTROLLED_FAULT': set(), 'EXECUTED': set()}
    for code, cov in coverage.items():
        for a in cov.get('attempts') or []:
            res = results.get(a['case'])
            if res:
                out['EXECUTED'].add(code)
                for s_ in res['slots']:
                    if slot_category(s_) == 'LOCAL_RESEARCH_TRAINABLE':
                        # FO-1: a fault-only slot counts under FAULT_ONLY (the key exists only once a fault-only result does), never
                        # under CONTROLLED_FAULT, whose PAIR meaning (FAMILIES_WITH_VALID_FAULT) is unchanged
                        if res.get('episode_shape') == FO:
                            out.setdefault('FAULT_ONLY', set()).add(code)
                        else:
                            out[s_['episode_mode']].add(code)
                if res.get('episode_shape') == FO:
                    out.setdefault('FAULT_ONLY', set())
            elif a.get('slots') and a.get('status') != 'EXCLUDED_NOT_RUN':
                out['EXECUTED'].add(code)
                for mode, cat in zip(('HEALTHY', 'CONTROLLED_FAULT'), a['slots']):
                    if cat == 'LOCAL_RESEARCH_TRAINABLE':
                        out[mode].add(code)
    return out


Q01_V3_MARKERS = {'ANCHORED_RECOVERY_EXCEPTION': 'Q01-RECOVERY', 'QUEUE_DRAIN': 'Q01-POST-RECOVERY'}


def q01_markers(results):
    """C13 sealing (final-bundle review MAJOR-1): the signed Q01 v3 contract's disclosure "count every ANCHORED_RECOVERY_EXCEPTION
    and QUEUE_DRAIN marker in catalogue and scorecard". {case: {contract, slots: [{sequence, verdict_sha256, markers}]}} from each
    slot's sealed Q01-VERDICT.json, which must re-hash to the CASE-RESULT's q01 sha256 (fail closed); a pass marker is the
    contract's: the marker string in that check's detail."""
    out = {}
    for k, r in sorted(results.items()):
        for s in r['slots']:
            want = (s.get('q01') or {}).get('sha256')
            if not want:
                continue
            p = '%s/evaluator-private/P%06d/q01/Q01-VERDICT.json' % (r.get('root') or ROOTS + '/' + k, s['sequence'])
            if not os.path.isfile(p) or sha(p) != want:
                raise SystemExit('%s P%06d: the sealed Q01 verdict %s is missing or not the CASE-RESULT sha256 %s' % (k, s['sequence'], p, want[:12]))
            v = json.load(open(p))
            det = {c.get('id'): c.get('detail') or '' for c in v.get('checks') or []}
            got = sorted(m for m, chk in Q01_V3_MARKERS.items() if m in det.get(chk, ''))
            e = out.setdefault(k, {'contract': v.get('contract'), 'slots': []})
            e['slots'].append({'sequence': s['sequence'], 'verdict_sha256': want, 'outcome': v.get('outcome'), 'markers': got})
    return out


def marker_counts(markers):
    cnt = {m: {'count': 0, 'uses': []} for m in Q01_V3_MARKERS}
    for k, e in sorted(markers.items()):
        for s in e['slots']:
            for m in s['markers']:
                cnt[m]['count'] += 1
                cnt[m]['uses'].append({'case': k, 'sequence': s['sequence'], 'q01_outcome': s['outcome'], 'verdict_sha256': s['verdict_sha256']})
    return cnt


def relabel(agg, results, coverage, excluded):
    """Rewrites aggregation/DAY9-REVIEW-REJECTION-MANIFEST.json, CAMPAIGN-TOTALS.json and DAY9-NINE-FAMILY-SCORECARD.csv with the
    sealed CASE-RESULT categories (one scorecard row per case, its own fields). Every other aggregation file is untouched."""
    raw = agg + '/aggregator-raw'
    os.makedirs(raw)
    names = ('DAY9-REVIEW-REJECTION-MANIFEST.json', 'CAMPAIGN-TOTALS.json', 'DAY9-NINE-FAMILY-SCORECARD.csv')
    for n in names:
        shutil.copyfile(agg + '/' + n, raw + '/' + n)
    cat = {(k, 'P%06d' % s['sequence']): slot_category(s) for k, r in results.items() for s in r['slots']}
    man = json.load(open(raw + '/DAY9-REVIEW-REJECTION-MANIFEST.json'))
    for a in man['attempts']:
        key = (a.get('case_id'), a.get('attempt'))
        if key in cat:
            a['aggregator_classification'], a['classification'] = a.get('classification'), cat[key]
        elif a.get('attempt') == 'CASE' and a.get('case_id') in excluded and a.get('outcome') == 'NOT_ATTEMPTED':
            a['aggregator_outcome'], a['outcome'] = a['outcome'], 'EXCLUDED_NOT_RUN'
        elif a.get('classification') in CASE_RESULT_VOCAB:
            # NIT-3: a pre-factory slot without a CASE-RESULT (lr-case-p24 E2) carries the CASE-RESULT vocabulary too
            a['aggregator_classification'], a['classification'] = a['classification'], CASE_RESULT_VOCAB[a['classification']]
    man['labels'] = 'classification = the sealed CASE-RESULT slot category (arena_factory.relabel); aggregator labels kept as aggregator_*'
    json.dump(man, open(agg + '/DAY9-REVIEW-REJECTION-MANIFEST.json', 'w'), indent=1, sort_keys=True)
    tot = json.load(open(raw + '/CAMPAIGN-TOTALS.json'))
    for k in ('REVIEW', 'INCONCLUSIVE', 'REJECTED', 'INTERRUPTED', 'GATE_A_NOT_QUALIFIED'):
        tot[k] = 0
    for a in man['attempts']:
        c = a.get('classification')
        if c and a.get('attempt', '').startswith('P'):
            k = LABEL_OF.get(c, c)
            tot[k] = tot.get(k, 0) + 1
    tot['EXCLUDED_NOT_RUN'] = len(excluded)
    tot['CLEANUP_FAILURES'] = sum(1 for r in results.values() if case_cleanup(r) != 'PASS')
    fams = family_counts(results, coverage)
    tot['FAMILIES_WITH_VALID_HEALTHY'], tot['FAMILIES_WITH_VALID_FAULT'] = len(fams['HEALTHY']), len(fams['CONTROLLED_FAULT'])
    tot['FAMILIES_EXECUTED'] = len(fams['EXECUTED'])
    tot['FAMILIES_WITH_VALID'] = {k: sorted(v) for k, v in fams.items()}
    fo_res = [r for r in results.values() if r.get('episode_shape') == FO]
    if fo_res or 'FAULT_ONLY' in fams:   # FO-1: the fault-only totals exist only once a fault-only case is catalogued
        tot['FAMILIES_WITH_VALID_FAULT_ONLY'] = len(fams.get('FAULT_ONLY') or ())
        tot['FAULT_ONLY_CASES'] = len(fo_res)
        tot['FAULT_ONLY_TRAINABLE_FAULT'] = sum(1 for r in fo_res for s_ in r['slots'] if slot_category(s_) == 'LOCAL_RESEARCH_TRAINABLE')
    tot['LABELS'] = ('slot classifications from the sealed CASE-RESULT categories; FAMILIES_* counted over every attempt of every '
                     'campaign (MINOR-3: distinct families with a LOCAL_RESEARCH_TRAINABLE slot of that mode); aggregator totals under aggregator-raw/')
    json.dump(tot, open(agg + '/CAMPAIGN-TOTALS.json', 'w'), indent=1, sort_keys=True)
    eps = {}
    for f, arm in (('DAY9-HEALTHY-EPISODES.json', 'e1'), ('DAY9-FAULT-EPISODES.json', 'e2')):
        for e in json.load(open(agg + '/' + f))['episodes']:
            eps[(e['case_id'], arm)] = e
    old = list(csv.DictReader(open(raw + '/DAY9-NINE-FAMILY-SCORECARD.csv')))
    cols = ['family', 'actuator', 'case', 'campaign', 'case_status', 'scope', 'template', 'gate_a', 'e1', 'e2', 'e1_category', 'e2_category', 'effect',
            'recovery', 'q01', 'dq_e1', 'dq_e2', 'cleanup', 'e1_local', 'e2_local']
    # C13 sealing: once a Q01 v3 verdict is catalogued, each row names its fault verdict's contract and v3 pass markers (the columns
    # are absent while every verdict is v2, so a pre-C13 scorecard is byte-identical)
    marks = q01_markers(results)
    v3 = any(e['contract'] != 'arena.d9.q01.v2' for e in marks.values())
    if v3:
        cols += ['q01_contract', 'q01_v3_markers']
    fo_any = any(r.get('episode_shape') == FO for r in results.values())
    if fo_any:   # FO-1: the shape column exists only once a fault-only case is catalogued (precedent: the Q01 v3 columns)
        cols += ['episode_shape']
    rows = []
    for code in sorted(coverage):
        cov = coverage[code]
        fam_row = next((r for r in old if r['family'] == code), {})
        for a in cov.get('attempts') or [{'case': fam_row.get('cases', ''), 'campaign': '', 'status': cov['status']}]:
            cid, res = a['case'], results.get(a['case'])
            row = {k: 'NOT_RUN' for k in cols}
            row.update(family=code, actuator=ACTUATOR[code], case=cid, campaign=a.get('campaign', ''), case_status=a['status'],
                       scope=fam_row.get('scope', 'IN_SCOPE'), template=fam_row.get('template', ''), effect='NOT_EVALUATED', recovery='NOT_EVALUATED',
                       q01='NOT_EVALUATED', cleanup='NOT_EVALUATED', e1_local='NONE', e2_local='NONE', e1_category='NONE', e2_category='NONE')
            for arm, mode in (('e1', 'HEALTHY'), ('e2', 'CONTROLLED_FAULT')):
                e = eps.get((cid, arm))
                if e:
                    row[arm], row['dq_' + arm], row[arm + '_local'] = e.get('outcome') or 'NOT_CLOSED', e.get('external_dq') or 'NONE', e.get('local_research_verdict')
                    row['template'] = e.get('template') or row['template']
                    if arm == 'e2':
                        qc = e.get('q01_checks') or {}
                        row.update(effect=qc.get('Q01-EFFECT', 'NOT_EVALUATED'), recovery=qc.get('Q01-POST-RECOVERY', 'NOT_EVALUATED'),
                                   q01=e.get('q01_outcome') or 'NOT_EVALUATED', gate_a=e.get('gate_a_state') or 'NOT_RUN')
                if res:
                    sl = [s for s in res['slots'] if s['episode_mode'] == mode]
                    if sl:
                        row[arm + '_category'] = slot_category(sl[0])
                        row[arm] = sl[0].get('outcome') or row[arm]
                        if mode == 'CONTROLLED_FAULT':
                            row['gate_a'] = sl[0].get('gate_a_state') or row['gate_a']
                elif e:
                    row[arm + '_category'] = e.get('local_research_verdict') or 'NONE'
            if res:
                row['cleanup'] = case_cleanup(res)
            if v3:
                m = marks.get(cid)
                row['q01_contract'] = m['contract'] if m else ('PRE_FACTORY_NOT_COUNTED' if cid in PRE_FACTORY_CASES else 'NONE')
                row['q01_v3_markers'] = (';'.join(x for sl in m['slots'] for x in sl['markers']) or 'NONE') if m else 'NONE'
            if fo_any:
                row['episode_shape'] = FO if (res or {}).get('episode_shape') == FO else 'PAIR'
                if row['episode_shape'] == FO:   # no E1 arm is scheduled in a fault-only case
                    row.update(e1='NOT_SCHEDULED', dq_e1='NOT_SCHEDULED', e1_local='NOT_SCHEDULED', e1_category='NOT_SCHEDULED')
            rows.append(row)
    with open(agg + '/DAY9-NINE-FAMILY-SCORECARD.csv', 'w', newline='') as fh:
        wr = csv.DictWriter(fh, fieldnames=cols)
        wr.writeheader()
        for r in rows:
            wr.writerow(r)


def eval_admission(res):
    """AUTONOMY-V1 (review-sci delta BLOCKER-1): {sequence: admission} for every slot the supervisor demoted on the independent evaluation, in the
    aggregator's admission vocabulary (d9_local_campaign makes a non-PASS admission's trainable slot NOT_LOCAL_RESEARCH_TRAINABLE)."""
    ie = res.get('independent_eval') or {}
    v = ie.get('verdict') if ie.get('verdict') not in (None, 'AGREE', 'PASS') else 'NOT_AGREE'
    return {str(x['sequence']): {'rule': 'INDEPENDENT_EVAL', 'verdict': v, 'evidence': {'path': (ie.get('record') or {}).get('path')}}
            for x in res['slots'] if any(str(u).startswith('independent evaluation') for u in (x.get('unmet') or []))}


def fo_eval_admission(res):
    """FO-1 (science MINOR-4, fail closed): {sequence: admission} refusing every slot of a fault-only CASE-RESULT whose independent
    evaluation is absent or not AGREE (the PAIR rule above demotes only on a present evaluation: earlier results carry none). {} for every
    other result."""
    if res.get('episode_shape') != FO:
        return {}
    v = (res.get('independent_eval') or {}).get('verdict')
    if v == 'AGREE':
        return {}
    return {str(x['sequence']): {'rule': FO_EVAL_RULE, 'verdict': 'REFUSED', 'reason': 'FO-1: a fault-only case needs a present independent '
                                 'evaluation AGREE (it is %s)' % ('absent' if 'independent_eval' not in res else v)} for x in res['slots']}


HALTED_ADMISSION_RULE = 'HALTED_SLOT_P2'
NOT_ADMITTED_P2 = 'NOT_ADMITTED_P2'   # R-5 C-3a: the catalogue-level category of a refused trainable slot (its CASE-RESULT keeps its own)


def halted_admission(res):
    """R-5 (contracts C-3 / C-3a): {sequence: admission} for every slot of a halted case that halted_slot_admissible (the AUTONOMY-V1 P-2
    rule, unchanged: every historical verdict stands) refuses, in the aggregator's admission vocabulary: {rule HALTED_SLOT_P2, verdict
    REFUSED, reason, evidence}. A non-PASS admission makes a trainable slot NOT_LOCAL_RESEARCH_TRAINABLE in the aggregation, so it is
    never an EPISODES.json episode or a DAY9-ML row. {} for a case that did not halt. The sealed CASE-RESULT is never changed."""
    if not res.get('halt'):
        return {}
    out = {}
    for s in res['slots']:
        ok, why = halted_slot_admissible(res, s)
        if not ok:
            out[str(s['sequence'])] = {'rule': HALTED_ADMISSION_RULE, 'verdict': 'REFUSED', 'reason': why[:300],
                                       'evidence': {'path': (res.get('preservation_manifest') or {}).get('path')}}
    return out


def slot_admissions(res):
    """R-5 C-3a: {sequence: [admission, ...]} of a sealed CASE-RESULT, merged worst-of: only refusals are emitted (a non-PASS C13 queue
    admission, the independent evaluator's demotion, the halted-case P-2 refusal), so no PASS entry can ever stand beside or replace a
    refusal; the aggregator demotes a trainable slot on any entry."""
    out = {}
    for x in res['slots']:
        qa = x.get('queue_admission')
        if qa and qa.get('verdict') != 'PASS':
            out.setdefault(str(x['sequence']), []).append(qa)
    if 'independent_eval' in res:
        for q, a in eval_admission(res).items():
            out.setdefault(q, []).append(a)
    for q, a in fo_eval_admission(res).items():   # FO-1 (science MINOR-4): {} for every PAIR / compound result
        out.setdefault(q, []).append(a)
    for q, a in halted_admission(res).items():
        out.setdefault(q, []).append(a)
    return out


def catalogue_view(res):
    """R-5 C-3a: the in-memory catalogue view of a sealed CASE-RESULT (a deep copy; the file is never written): res['catalogue_admission'] =
    slot_admissions(res), and each LOCAL_RESEARCH_TRAINABLE slot that the P-2 rule refuses carries catalogue_category NOT_ADMITTED_P2,
    which slot_category reports in case_results, counts, family coverage, relabel and family_counts."""
    v = json.loads(json.dumps(res))
    v['catalogue_admission'] = slot_admissions(res)
    for s in v['slots']:
        rules = {a.get('rule') for a in v['catalogue_admission'].get(str(s['sequence']), [])}
        if HALTED_ADMISSION_RULE in rules and s.get('category') == 'LOCAL_RESEARCH_TRAINABLE':
            s['catalogue_category'] = NOT_ADMITTED_P2
    return v


def episodes_not_sealed_trainable(episodes_path, results):
    """Every EPISODES.json episode of a factory case whose sealed CASE-RESULT slot (same seed) is not LOCAL_RESEARCH_TRAINABLE, or (R-5 C-3,
    defence in depth) is a slot of a halted case that halted_slot_admissible refuses (pre-factory cases, which have no CASE-RESULT, are not
    judged here)."""
    bad = []
    for e in json.load(open(episodes_path)):
        pv = e.get('provenance') or {}
        res = results.get(pv.get('case_id'))
        if res is None:
            continue
        s = next((x for x in res['slots'] if x.get('seed') == pv.get('seed')), None)
        if s is None or s.get('local_research_verdict') != 'LOCAL_RESEARCH_TRAINABLE':
            bad.append('%s seed %s' % (pv.get('case_id'), pv.get('seed')))
        elif res.get('halt') and not halted_slot_admissible(res, s)[0]:
            bad.append('%s seed %s (halted case; refused by P-2)' % (pv.get('case_id'), pv.get('seed')))
    return bad


ADMISSION_EXCLUSIONS_SCHEMA = 'day9.factory.admission-exclusions.v1'


def admission_exclusions(prev_dir, episodes_path, results, name='EPISODES.json', labels='dataset/DAY9-ML-LABELS.csv'):
    """R-5 C-3a: the disclosures/ADMISSION-EXCLUSIONS.json record of a new catalogue version: every episode of the previous version
    (prev_dir; None for the first) that the new EPISODES.json no longer holds, with its case, sequence, episode id, seed, the DAY9-ML
    rows it had, the refusal rules and reasons, and the sha256 of its sealed CASE-RESULT. An exclusion that no refusal or sealed verdict
    explains refuses the build (SystemExit): a version never drops an episode silently. FO-1 (X32 review F-5d): name / labels select the
    fault-only input (EPISODES-FO.json, dataset-fo/DAY9-ML-LABELS.csv; episodes_path absent = no fault-only episode now)."""
    new = {(e['provenance']['case_id'], e['provenance']['episode_id']) for e in (json.load(open(episodes_path)) if os.path.isfile(episodes_path) else [])}
    out = {'schema': ADMISSION_EXCLUSIONS_SCHEMA, 'previous_version': os.path.basename(prev_dir) if prev_dir else None,
           'previous_sha256sums': sha(prev_dir + '/SHA256SUMS') if prev_dir and os.path.isfile(prev_dir + '/SHA256SUMS') else None,
           'rule': 'an episode leaves the catalogue only on a recorded refusal of its sealed slot (R-5 C-3a); historical versions are never '
                   'rewritten and the splits ledger keeps every group row', 'excluded': []}
    if not prev_dir or not os.path.isfile(prev_dir + '/aggregation/' + name):
        return out
    rows = {}
    lp = prev_dir + '/' + labels
    if os.path.isfile(lp):
        for r in csv.reader(open(lp)):
            rows[r[0]] = rows.get(r[0], 0) + 1
    bad = []
    for e in json.load(open(prev_dir + '/aggregation/' + name)):
        pv = e['provenance']
        if (pv['case_id'], pv['episode_id']) in new:
            continue
        res = results.get(pv['case_id'])
        s = next((x for x in (res or {}).get('slots', []) if x.get('seed') == pv.get('seed')), None)
        adm = ((res or {}).get('catalogue_admission') or {}).get(str((s or {}).get('sequence')), [])
        why = [{'rule': a.get('rule'), 'verdict': a.get('verdict'), 'reason': a.get('reason') or (a.get('evidence') or {}).get('path')} for a in adm]
        if s is not None and s.get('local_research_verdict') != 'LOCAL_RESEARCH_TRAINABLE':
            why.append({'rule': 'SEALED_NOT_TRAINABLE', 'verdict': s.get('local_research_verdict'), 'reason': '; '.join(map(str, s.get('unmet') or []))})
        if s is None or not why:
            bad.append('%s %s' % (pv['case_id'], pv['episode_id']))
            continue
        cr = FACTORY + '/campaigns/%s/cases/%s/CASE-RESULT.json' % (res.get('campaign'), pv['case_id'])
        out['excluded'].append({'case_id': pv['case_id'], 'sequence': s['sequence'], 'episode_mode': s.get('episode_mode'), 'episode_id': pv['episode_id'],
                                'seed': pv.get('seed'), 'episode_key': e.get('episode_key'), 'group_key': e.get('group_key'),
                                'dataset_rows_removed': rows.get(e.get('episode_key'), 0), 'refusals': why,
                                'case_result': {'path': cr, 'sha256': sha(cr) if os.path.isfile(cr) else None}})
    if bad:
        raise SystemExit('the new catalogue version drops episodes that no recorded refusal explains: %s' % bad[:10])
    out['excluded'].sort(key=lambda x: (x['case_id'], x['sequence']))
    out['dataset_rows_removed'] = sum(x['dataset_rows_removed'] for x in out['excluded'])
    return out


def collect(camps):
    """The catalogue CASES list, the sealed CASE-RESULTs, the family coverage and the excluded cases of the given campaigns. The
    result does not depend on the order of camps (MINOR-1)."""
    cases, results = [dict(c, root=ROOTS + '/' + c['case_id'], record_dir=None) for c in HISTORIC], {}
    # MINOR-1 (D2 final verification): coverage is derived from EVERY attempt of every campaign (never file order): each
    # family cites all its attempts, its status is the best evidence (LIVE_VALIDATED > ATTEMPTED_NOT_VALIDATED >
    # EXCLUDED_NOT_RUN > AUTHORIZED_NOT_YET_RUN) and its primary case is the latest attempt with that status.
    attempts = {code: [] for code in ACTUATOR}
    attempts['F02'] += [dict(h) for h in HISTORIC_ATTEMPTS]
    excluded = {}
    for camp in camps:
        for c in camp['cases']:
            res = case_result(camp, c)
            root = ROOTS + '/' + c['case_id']
            if res:
                res = catalogue_view(res)   # R-5 C-3a: in memory only; the sealed CASE-RESULT is never written
                results[c['case_id']] = res
                cases.append({'case_id': c['case_id'], 'family_code': c['code'], 'actuator_id': ACTUATOR[c['code']], 'kind': 'PILOT',
                              'root': root, 'record_dir': None, 'template': c['template']})
                if res.get('release_name'):   # C13 integration: the case's own lr-inspect
                    cases[-1]['lr_inspect'] = res['lr_inspect']
                # the admission preconditions reach the aggregator input (EPISODES.json) as per-slot refusal lists (R-5 C-3a, worst-of): the C13
                # queue admission, the evaluator's demotion (review-sci delta BLOCKER-1) and the halted-case P-2 refusal (R-5 C-3)
                if res['catalogue_admission']:
                    cases[-1]['admission'] = res['catalogue_admission']
                if res.get('production'):   # PRODUCTION-V1: the case's release and production authority (other rows unchanged)
                    cases[-1]['production'] = dict(res['production'], release=res.get('release_name') or 'C12')
                cats = [slot_category(s) for s in res['slots']]
                fault = [s for s in res['slots'] if s['episode_mode'] == 'CONTROLLED_FAULT']
                ok = fault and fault[0]['category'] == 'LOCAL_RESEARCH_TRAINABLE' and not res['halt']
                if 'independent_eval' in res:   # AUTONOMY-V1: LIVE_VALIDATED only on an independent AGREE (earlier results carry no verdict)
                    ok = ok and res['independent_eval'].get('verdict') == 'AGREE'
                fo = res.get('episode_shape') == FO   # FO-1: the aggregator input and the attempt carry the shape (PAIR rows unchanged)
                if fo:   # science MINOR-4: a fault-only case validates only on a PRESENT independent AGREE (fail closed when absent)
                    ok = ok and (res.get('independent_eval') or {}).get('verdict') == 'AGREE'
                if fo:
                    cases[-1]['episode_shape'] = FO
                attempts[c['code']].append({'case': c['case_id'], 'campaign': camp['campaign_id'], 'slots': cats, 'at': res.get('finalized_at', ''),
                                            'status': ('LIVE_VALIDATED_FAULT_ONLY' if fo else 'LIVE_VALIDATED') if ok else 'ATTEMPTED_NOT_VALIDATED',
                                            **({'episode_shape': FO} if fo else {})})
            else:
                ex = exclusion(camp, c)
                if ex:
                    excluded[c['case_id']] = ex
                    note = ('EXCLUDED_NOT_RUN: excluded before start by operator continuation %s (GO %s); seeds %s retired'
                            % (os.path.basename(cdir(camp)) + '/CONTINUATION-%s.json' % ex['case_id'], ex['go_record']['sha256'][:8],
                               sorted(c['seeds'].values())))
                    attempts[c['code']].append({'case': c['case_id'], 'campaign': camp['campaign_id'], 'status': 'EXCLUDED_NOT_RUN', 'at': ex.get('recorded_at', ''),
                                                'seeds_retired': sorted(c['seeds'].values())})
                else:
                    note = 'not yet attempted (campaign %s)' % camp['campaign_id']
                    attempts[c['code']].append({'case': c['case_id'], 'campaign': camp['campaign_id'], 'status': 'AUTHORIZED_NOT_YET_RUN', 'at': ''})
                cases.append({'case_id': c['case_id'], 'family_code': c['code'], 'actuator_id': ACTUATOR[c['code']], 'kind': 'PILOT',
                              'root': None, 'record_dir': None, 'template': c['template'], 'status_note': note})
    coverage = {}
    for code in ACTUATOR:
        at = sorted(attempts[code], key=lambda x: (x['at'], x['case']))
        if not at:
            coverage[code] = {'status': 'NOT_IN_ANY_CAMPAIGN'}
            continue
        best = max(at, key=lambda x: COVERAGE_RANK[x['status']])['status']
        prim = sorted([x for x in at if x['status'] == best], key=lambda x: x['at'])[-1]
        coverage[code] = {'status': best, 'case': prim['case'], 'campaign': prim['campaign'], 'designation': 'LOCAL_RESEARCH (CANONICAL_ADMITTED 0)',
                          'attempts': [{k: v for k, v in x.items() if k != 'at'} for x in at]}
        if prim.get('slots') is not None:
            coverage[code]['slots'] = prim['slots']
        if prim.get('evidence'):
            coverage[code]['evidence'] = prim['evidence']
    return cases, results, coverage, excluded


COMPOUND_RANK = {'COMPOUND_QUALIFIED': 4, 'ATTEMPTED_NOT_QUALIFIED': 3, 'AUTHORIZED_NOT_YET_RUN': 1}


def collect_compound(camps):
    """The compound_coverage section (separate from family_coverage, CAMPAIGN-TOTALS and the 8/9 score; never a DAY9-ML row)."""
    out = {'schema': 'day9.factory.compound-coverage.v1', 'variants': {},
           'note': 'compound episodes are reported here only: never in family_coverage, CAMPAIGN-TOTALS, the 8/9 individual-family score or '
                   'the DAY9-ML dataset (SCENARIO-DC1 Dataset; design Q9); a REJECT / INCONCLUSIVE is preserved, never re-judged'}
    for camp in camps:
        v = (camp.get('compound') or {}).get('variant') or 'UNKNOWN'
        for c in camp['cases']:
            res = case_result(camp, c)
            root = ROOTS + '/' + c['case_id']
            ent = {'campaign': camp['campaign_id'], 'case': c['case_id'], 'release': release_name(camp), 'pair': c.get('pair'), 'seeds': c.get('seeds'),
                   'manifest': (camp.get('compound') or {}).get('manifest')}
            if res is None:
                ent['status'] = 'AUTHORIZED_NOT_YET_RUN'
            else:
                fault = [s for s in res['slots'] if s['episode_mode'] == 'CONTROLLED_FAULT']
                ok = bool(fault) and fault[0]['category'] == 'COMPOUND_QUALIFIED' and not res['halt']
                ent.update(status='COMPOUND_QUALIFIED' if ok else 'ATTEMPTED_NOT_QUALIFIED', root=root, halt=res['halt'],
                           slots=[{k: s.get(k) for k in ('sequence', 'episode_mode', 'seed', 'category', 'gate_a_state', 'gate_a_b_state', 'q01', 'external_dq',
                                                         'dq_actuator_binding', 'compound_admission')} for s in res['slots']],
                           roots={'A': {'target': (c.get('pair') or {}).get('root_a'), 'actuator': c.get('actuator'),
                                        'gate_a_receipt_envelope': _ref_if(root + '/episodes/P000002/gate-a-receipt-envelope.json')},
                                  'B': {'target': (c.get('pair') or {}).get('root_b'), 'actuator': c.get('actuator_b'),
                                        'gate_a_receipt_envelope': _ref_if(root + '/episodes/P000002/gate-a-b-receipt-envelope.json')}},
                           case_result_sha256=sha(cdir(camp) + '/cases/%s/CASE-RESULT.json' % c['case_id']))
            prev = out['variants'].get(v)
            if prev is None or COMPOUND_RANK.get(ent['status'], 0) >= COMPOUND_RANK.get(prev['status'], 0):
                out['variants'][v] = dict(ent, attempts=(prev or {}).get('attempts', []) + [{'case': c['case_id'], 'status': ent['status']}])
            else:
                prev['attempts'].append({'case': c['case_id'], 'status': ent['status']})
    return out


def _ref_if(p):
    return {'path': p, 'sha256': sha(p)} if os.path.isfile(p) else None


def scoped_episodes(p, d, results):
    """PRODUCTION-V1 (science review MAJOR-5): a production selection disclosure is installed at sign time, before any episode id exists,
    so it names its planned cases (case_scope: [{case_id, seeds}], with campaign + campaign_sha256) instead of episodes. Each build
    resolves its episodes from the sealed CASE-RESULTs of exactly those cases of exactly that campaign (every slot that has an
    episode_id). Fail closed on a malformed scope or a slot seed outside the case's planned seeds."""
    scope = d.get('case_scope')
    if not (isinstance(scope, list) and scope and d.get('campaign') and d.get('campaign_sha256')
            and all(isinstance(c, dict) and c.get('case_id') and isinstance(c.get('seeds'), list) for c in scope)):
        raise SystemExit('selection disclosure %s: case_scope must be a non-empty list of {case_id, seeds} with campaign and campaign_sha256' % p)
    out = []
    for c in scope:
        r = (results or {}).get(c['case_id'])
        if not r or r.get('campaign') != d['campaign'] or r.get('campaign_sha256') != d['campaign_sha256']:
            continue
        for s in r.get('slots') or []:
            if not s.get('episode_id'):
                continue
            if s.get('seed') not in c['seeds']:
                raise SystemExit('selection disclosure %s: %s slot seed %s is not a planned seed of the case' % (p, c['case_id'], s.get('seed')))
            out.append({'case_id': c['case_id'], 'episode_id': s['episode_id'], 'episode_mode': s.get('episode_mode'), 'family': r.get('family'),
                        'seed': s.get('seed')})
    return out


def load_disclosures(dirpath=None, results=None):
    """Every record under factory/disclosures/, verified (fail closed: a record whose disclosure text does not re-hash to its pin, a
    note without its fields, or a record of an unknown schema refuses the catalogue build; nothing is silently dropped)."""
    dirpath = dirpath or DISCLOSURES
    sel, notes = [], []
    for p in sorted(glob.glob(dirpath + '/*.json')):
        d = json.load(open(p))
        ref = {'path': p, 'sha256': sha(p)}
        if d.get('schema') == SELECTION_DISCLOSURE_SCHEMA:
            t = d.get('disclosure') or {}
            if not os.path.isfile(t.get('path', '')) or sha(t['path']) != t.get('sha256'):
                raise SystemExit('selection disclosure %s: its text %s is missing or is not its sha256 %s' % (p, t.get('path'), t.get('sha256')))
            eps = d.get('episodes') or []
            if not eps and d.get('case_scope') is not None:
                eps = scoped_episodes(p, d, results)
            elif not eps or any(not (e.get('case_id') and e.get('episode_id')) for e in eps):
                raise SystemExit('selection disclosure %s names no episodes (case_id, episode_id)' % p)
            sel.append({'campaign': d.get('campaign'), 'campaign_sha256': d.get('campaign_sha256'), 'record': ref,
                        'disclosure': {'path': t['path'], 'sha256': t['sha256']}, 'statement': d.get('statement'),
                        'selection_ledger_seal': d.get('selection_ledger_seal'),
                        'episodes': [{k: e.get(k) for k in ('case_id', 'episode_id', 'episode_mode', 'family', 'seed')} for e in eps]})
        elif d.get('schema') == LABEL_NOTES_SCHEMA:
            for n in d.get('notes') or []:
                if not (n.get('family') in ACTUATOR and n.get('note') and n.get('sources')):
                    raise SystemExit('label notes %s: a note without family / note / sources: %s' % (p, n))
                notes.append(dict(n, record_sha256=ref['sha256']))
            if not d.get('notes'):
                raise SystemExit('label notes %s carries no notes' % p)
        else:
            raise SystemExit('factory/disclosures/%s has an unknown schema %r: every disclosure record must be propagated' % (os.path.basename(p), d.get('schema')))
    return {'selection': sel, 'label_notes': notes, 'records': [{'path': p, 'sha256': sha(p)} for p in sorted(glob.glob(dirpath + '/*.json'))]}


def apply_label_notes(coverage, notes):
    """MINOR-4: each note joins its family's coverage (label_notes) and, when it names a case, that attempt (label_note)."""
    for n in notes:
        cov = coverage.get(n['family'])
        if cov is None:
            raise SystemExit('label note for unknown family %s' % n['family'])
        cov.setdefault('label_notes', []).append({k: n.get(k) for k in ('case', 'slot', 'note', 'sources', 'record_sha256')})
        if n.get('case'):
            att = [a for a in cov.get('attempts') or [] if a['case'] == n['case']]
            if not att:
                raise SystemExit('label note names %s, which is not an attempt of %s' % (n['case'], n['family']))
            for a in att:
                a['label_note'] = '; '.join(x for x in (a.get('label_note'), n['note']) if x)


def stage_disclosures(tmp, disc):
    """Copies every disclosure record and text into <version>/disclosures/ (sealed by SHA256SUMS) and writes the dataset tools'
    --selection input. Returns (dataset-selection path, CATALOGUE selection_disclosures without episodes_in_dataset)."""
    d = tmp + '/disclosures'
    os.makedirs(d)
    for r in disc['records']:
        shutil.copyfile(r['path'], d + '/' + os.path.basename(r['path']))
    out = []
    for x in disc['selection']:
        txt = '%s.%s' % (x['campaign'], os.path.basename(x['disclosure']['path']))
        shutil.copyfile(x['disclosure']['path'], d + '/' + txt)
        out.append(dict(x, record=dict(x['record'], catalogue_copy='disclosures/' + os.path.basename(x['record']['path'])),
                        disclosure=dict(x['disclosure'], catalogue_copy='disclosures/' + txt)))
    sel = {'schema': DATASET_SELECTION_SCHEMA, 'rule': 'episodes of worlds a planner/gate selected on predicted feasibility carry the '
           'disclosure of that selection; refusals are selection decisions, not Q01 measurements', 'disclosures': out}
    p = d + '/DATASET-SELECTION.json'
    with open(p, 'x') as f:
        json.dump(sel, f, indent=1, sort_keys=True)
    return p, out


def release_identities(results):
    """C13 sealing (final-bundle review MAJOR-1): the identities of every release whose cases the catalogue holds, and which cases
    each one judged. The header fields release / q01_record_sha256 / lr_inspect_sha256 keep naming the C12 base, as before."""
    fr = _load_sibling('factory_release_c14')
    by = {}
    for k, r in sorted(results.items()):
        by.setdefault(r.get('release_name') or 'C12', []).append(k)
    out = {'attribution': 'each factory case is attributed to the release its CASE-RESULT names (release_name; absent = C12); the '
                          'pre-factory roots (lr-case-p22, lr-case-p24) are C12/C11 and replay with the C12 lr-inspect; the header '
                          'fields release, q01_record_sha256 and lr_inspect_sha256 name the C12 base of this builder',
           'releases': {}}
    for n, cases in sorted(by.items()):
        if n == 'C12':
            q = APPROVED + '/C12/Q01-V2-TOLERANCES.json'
            out['releases'][n] = {'revision': '970428482ea627741b65b9580209f74c3f7f5b51', 'q01_contract': 'arena.d9.q01.v2',
                                  'q01_record': {'path': q, 'sha256': sha(q)}, 'lr_inspect_sha256': sha(INSPECT), 'cases': cases}
        else:
            rel = fr.load(n)
            rr = rel['record']
            out['releases'][n] = {'revision': rel['revision'], 'release_record': {'path': rel['release_record'], 'sha256': rel['record_sha256']},
                                  'q01_contract': rel['q01']['contract'], 'q01_record': {'path': rel['q01']['path'], 'sha256': sha(rel['q01']['path'])},
                                  'lr_inspect_sha256': rr['helpers']['lr-inspect']['sha256'],
                                  'production_sha256': rr['binaries']['arena-factory-production'], 'cases': cases}
        # PRODUCTION-V1: the release's production cases by authority (absent while the release holds none)
        prod = {}
        for k in cases:
            pr = results[k].get('production')
            if pr:
                e = prod.setdefault(pr['authority_id'], {'authority_sha256': pr['authority_sha256'], 'cases': {}})
                e['cases'][k] = {x: pr.get(x) for x in ('grant_id', 'kind', 'batch_id', 'campaign_kind')}
        if prod:
            out['releases'][n]['production_authorities'] = prod
    return out


def splits_ledger():   # AUTONOMY-V1: frozen splits; absent = the earlier per-version split (unchanged). Derived at call time from FACTORY
    return FACTORY + '/SPLITS-LEDGER.jsonl'


def splits_ledger_fo():   # FO-1: the fault-only export's own frozen-splits ledger (PAIR partitions never move). Derived at call time
    return FACTORY + '/SPLITS-LEDGER-FO.jsonl'


def append_splits_ledger(rows_path, ledger_path=None):
    """Appends the new group assignments a catalogue version used (written by d9_local_dataset export, chained from the ledger head it
    read under the catalogue lock) to factory/SPLITS-LEDGER.jsonl, after that version is in place; the chain is re-verified after.
    FO-1: ledger_path names the fault-only ledger (default: the paired one, unchanged)."""
    lp = ledger_path or splits_ledger()
    if not os.path.isfile(lp) or not os.path.isfile(rows_path):
        return 0
    new = open(rows_path).read()
    if new:
        os.chmod(lp, 0o644)
        try:
            with open(lp, 'a') as f:
                f.write(new)
        finally:
            os.chmod(lp, 0o444)
    _load_sibling('d9_split_snapshot').load(lp)   # fail closed: a broken chain stops the next build too
    return new.count('\n')


def build_snapshot():
    """_build_snapshot with its outcome recorded in the durable factory/CATALOGUE-STATUS.json (AUTONOMY-V1, R-2 item 1). The build and its
    status write hold factory/CATALOGUE-STATUS.lock together (review-eng delta-3 MINOR-1: an overlapping build never overwrites a later
    attempt's status with an earlier one's)."""
    os.makedirs(FACTORY, exist_ok=True)
    with open(FACTORY + '/CATALOGUE-STATUS.lock', 'a') as sl:
        fcntl.flock(sl, fcntl.LOCK_EX)
        try:
            v = _build_snapshot()
        except (SystemExit, Exception) as e:
            record_catalogue_status(False, error=str(e) or type(e).__name__)
            raise
        steps = (json.load(open(CATALOGUE + '/' + v + '/CATALOGUE.json')).get('steps') or {})
        failed = {k: x.get('rc') for k, x in sorted(steps.items()) if x.get('rc') != 0}
        # a version published with a failing step (an aggregate / export / finalise / inventory rc != 0: no or partial dataset) is not a good build
        record_catalogue_status(not failed, version=v, error=('catalogue %s was published with failing steps %s' % (v, failed)) if failed else None)
        return v


def _build_snapshot():
    """factory/catalogue/vNNNN (built in a private directory, then renamed; CURRENT re-pointed atomically). Never rewrites an
    earlier version. Includes every attempted case's sealed outcome, the C12 lr-inspect aggregation, the reviewed feature
    export, the v2 label narrowing and the evidence inventory."""
    os.makedirs(CATALOGUE, exist_ok=True)
    with open(CATALOGUE + '/.lock', 'a') as lk:
        fcntl.flock(lk, fcntl.LOCK_EX)
        if any(glob.glob(ROOTS + '/*')) and controller_procs():
            raise SystemExit('a controller is running; the catalogue is built between cases only')
        vs = sorted(int(os.path.basename(p)[1:]) for p in glob.glob(CATALOGUE + '/v[0-9]*'))
        v = 'v%04d' % ((vs[-1] + 1) if vs else 1)
        camps_all = all_campaigns()
        compound_camps = [c for c in camps_all if is_compound_campaign(c)]   # compound phase: never in collect / family_counts / DAY9-ML
        cases, results, coverage, excluded = collect([c for c in camps_all if not is_compound_campaign(c)])
        disc = load_disclosures(results=results)      # fail closed before anything is created
        tmp = tempfile.mkdtemp(prefix='.building-', dir=CATALOGUE)
        for code, why in (('F03', 'BLOCKED (f03-f04-c12/STATUS.json)'), ('F04', 'BLOCKED (f03-f04-c12/STATUS.json)')):
            if coverage[code]['status'] == 'NOT_IN_ANY_CAMPAIGN':
                coverage[code] = {'status': 'BLOCKED', 'evidence': why}
                cases.append({'case_id': 'BLOCKED-' + code, 'family_code': code, 'actuator_id': ACTUATOR[code], 'kind': 'PILOT', 'root': None,
                              'record_dir': None, 'template': None, 'blocked': {'reason': why, 'evidence': why}})
        for code in ('F06', 'F07'):
            if coverage[code]['status'] == 'NOT_IN_ANY_CAMPAIGN':
                why = 'NOT_READY: proposals/F06-F07-C12/STATUS.json (fix / allocation pending review and signature)'
                coverage[code] = {'status': 'NOT_READY', 'evidence': why}
                # d9_local_campaign requires every family F01..F09 to be listed (a not-ready family is reported, never omitted)
                cases.append({'case_id': 'NOT-READY-' + code, 'family_code': code, 'actuator_id': ACTUATOR[code], 'kind': 'PILOT', 'root': None,
                              'record_dir': None, 'template': None, 'blocked': {'reason': why, 'evidence': why}})
        # C13 sealing (sealing-delta review MAJOR-2): the notes join coverage after the BLOCKED / NOT_READY entries are in place, so a
        # family-level note on a blocked family (F04, D7) is kept
        apply_label_notes(coverage, disc['label_notes'])
        json.dump(cases, open(tmp + '/CASES.json', 'w'), indent=1)
        sel_path, sel_disc = stage_disclosures(tmp, disc)
        steps = {}
        r = run([sys.executable, '-I', '-B', DS_TOOLS + '/d9_local_campaign.py', 'aggregate', '--cases', tmp + '/CASES.json', '--lr-inspect', INSPECT,
                 '--out', tmp + '/aggregation'], timeout=1800)
        steps['aggregate'] = {'rc': r.returncode, 'stderr': r.stderr[-800:]}
        # R-5 C-3a: every slot's refusal list (catalogue_view; collect routed it to the aggregator); preserved_non_admitted carries it
        refused = {k: r_['catalogue_admission'] for k, r_ in results.items() if r_.get('catalogue_admission')}
        if r.returncode == 0:
            bad = episodes_not_sealed_trainable(tmp + '/aggregation/EPISODES.json', results)
            if os.path.isfile(tmp + '/aggregation/EPISODES-FO.json'):   # FO-1: the fault-only export input is held to the same rule
                bad += episodes_not_sealed_trainable(tmp + '/aggregation/EPISODES-FO.json', results)
            if bad:   # review-sci delta BLOCKER-1 / R-5 C-3 (defence in depth): no version is published whose dataset input contradicts a sealed verdict
                shutil.rmtree(tmp)
                raise SystemExit('EPISODES.json lists episodes that are not LOCAL_RESEARCH_TRAINABLE in their sealed CASE-RESULT or that the halted-case '
                                 'rule P-2 refuses: %s' % bad[:10])
            try:   # R-5 C-3a: the version records every slot it excludes relative to the previous version (fail closed if unexplained)
                exc = admission_exclusions(CATALOGUE + '/v%04d' % vs[-1] if vs else None, tmp + '/aggregation/EPISODES.json', results)
            except SystemExit:
                shutil.rmtree(tmp)
                raise
            with open(tmp + '/disclosures/ADMISSION-EXCLUSIONS.json', 'x') as f:
                json.dump(exc, f, indent=1, sort_keys=True)
                f.write('\n')
            prev = CATALOGUE + '/v%04d' % vs[-1] if vs else None
            if os.path.isfile(tmp + '/aggregation/EPISODES-FO.json') or (prev and os.path.isfile(prev + '/aggregation/EPISODES-FO.json')):
                try:   # FO-1 (X32 review F-5d): the fault-only input never drops an episode silently either (absent: no file, PAIR unchanged)
                    exf = admission_exclusions(prev, tmp + '/aggregation/EPISODES-FO.json', results, 'EPISODES-FO.json', 'dataset-fo/DAY9-ML-LABELS.csv')
                except SystemExit:
                    shutil.rmtree(tmp)
                    raise
                with open(tmp + '/disclosures/ADMISSION-EXCLUSIONS-FO.json', 'x') as f:
                    json.dump(exf, f, indent=1, sort_keys=True)
                    f.write('\n')
        if r.returncode == 0:
            # MINOR-3: the aggregation's label files carry the CASE-RESULT categories (the aggregator's own files are kept,
            # unchanged, under aggregation/aggregator-raw/); EPISODES.json, the only input of the dataset steps, is untouched.
            relabel(tmp + '/aggregation', results, coverage, excluded)
        q01 = APPROVED + '/C12/Q01-V2-TOLERANCES.json'
        if r.returncode == 0:
            r = run([sys.executable, '-I', '-B', DS_TOOLS + '/d9_local_dataset.py', 'export', '--episodes', tmp + '/aggregation/EPISODES.json',
                     '--tolerances', q01, '--out', tmp + '/raw-export', '--selection', sel_path]
                    + (['--splits-ledger', splits_ledger()] if os.path.isfile(splits_ledger()) else []), timeout=1800)   # AUTONOMY-V1
            steps['export'] = {'rc': r.returncode, 'stderr': r.stderr[-800:]}
            if r.returncode == 0:
                v3 = sorted({c['q01']['path'] for c in all_campaigns() if release_name(c) != 'C12' and not is_compound_campaign(c)})
                if len(v3) > 1:
                    raise SystemExit('more than one non-C12 Q01 record %s: the finaliser takes one --tolerances-v3' % v3)
                r = run([sys.executable, '-I', '-B', DS_TOOLS + '/d9_dataset_v2_labels.py', 'finalise', '--raw', tmp + '/raw-export', '--episodes',
                         tmp + '/aggregation/EPISODES.json', '--tolerances', q01, '--out', tmp + '/dataset', '--selection', sel_path]
                        + (['--tolerances-v3', v3[0]] if v3 else []), timeout=1800)
                steps['finalise'] = {'rc': r.returncode, 'stderr': r.stderr[-800:]}
        fo_eps = tmp + '/aggregation/EPISODES-FO.json'
        if steps['aggregate']['rc'] == 0 and os.path.isfile(fo_eps) and json.load(open(fo_eps)):
            # FO-1 (C18, FO-ADMIT-0): fault-only episodes never enter the paired DAY9-ML export above; they get their own raw export
            # raw-export-fo/ (same feature / label schema, provenance episode_shape FAULT_ONLY, the same --selection record) with its own
            # frozen-splits ledger SPLITS-LEDGER-FO.jsonl (created empty, 0444, on first use: evaluation folds only), finalised by
            # d9_dataset_v2_labels.py exactly as the paired export (science BLOCKER-1: RJ narrowing, boundary and leakage checks, the
            # release's --tolerances-v3); only the finalised output is published as dataset-fo/
            if not os.path.lexists(splits_ledger_fo()):
                with open(splits_ledger_fo(), 'x'):
                    pass
                os.chmod(splits_ledger_fo(), 0o444)
            r = run([sys.executable, '-I', '-B', DS_TOOLS + '/d9_local_dataset.py', 'export', '--episodes', fo_eps, '--tolerances', q01,
                     '--out', tmp + '/raw-export-fo', '--selection', sel_path, '--splits-ledger', splits_ledger_fo(), '--shape', FO], timeout=1800)
            steps['export_fault_only'] = {'rc': r.returncode, 'stderr': r.stderr[-800:]}
            if r.returncode == 0:
                v3 = sorted({c['q01']['path'] for c in all_campaigns() if release_name(c) != 'C12' and not is_compound_campaign(c)})
                if len(v3) > 1:
                    raise SystemExit('more than one non-C12 Q01 record %s: the finaliser takes one --tolerances-v3' % v3)
                r = run([sys.executable, '-I', '-B', DS_TOOLS + '/d9_dataset_v2_labels.py', 'finalise', '--raw', tmp + '/raw-export-fo', '--episodes',
                         fo_eps, '--tolerances', q01, '--out', tmp + '/dataset-fo', '--selection', sel_path]
                        + (['--tolerances-v3', v3[0]] if v3 else []), timeout=1800)
                steps['finalise_fault_only'] = {'rc': r.returncode, 'stderr': r.stderr[-800:]}
        r = run([sys.executable, '-I', '-B', DS_TOOLS + '/lr_evidence_inventory.py', tmp + '/inventory'], timeout=1800)
        steps['inventory'] = {'rc': r.returncode, 'stdout': r.stdout[-1500:]}
        counts = {}
        for res in results.values():
            for s in res['slots']:
                # a slot closed STOPPED by a stop/abort is INTERRUPTED (results finalised before that rule said REVIEW)
                cat = slot_category(s)
                counts.setdefault(cat, 0)
                counts[cat] += 1
        # p24 E1, p22 E1, p22 E2 trainable; p24 E2 Q01 v1 REJECT; 8 consumed Gate-A-only slots of lr-gatea-01..03 and lr-case-p26
        # (supervisor review MINOR-5): never episodes, counted so the total accounts for every consumed pre-factory LR seed.
        hist = {'LOCAL_RESEARCH_TRAINABLE': 3, 'REJECT': 1, 'GATE_A_ONLY_QUALIFICATION_SLOT': 8}
        total = {k: counts.get(k, 0) + hist.get(k, 0) for k in set(counts) | set(hist)}
        ds = {}
        if os.path.exists(tmp + '/dataset/VALIDATION.json'):
            ds['validation'] = json.load(open(tmp + '/dataset/VALIDATION.json'))
        if os.path.exists(tmp + '/dataset/DAY9-WORLD-GROUPED-SPLITS.json'):
            sp = json.load(open(tmp + '/dataset/DAY9-WORLD-GROUPED-SPLITS.json'))
            ds['splits'] = {k: v for k, v in sp.items() if not isinstance(v, (list, dict)) or k in ('status', 'readiness')}
        # MINOR-1 (D3 final verification): the selection disclosures travel with the dataset (and with DAY9-ML-PROVENANCE.json).
        in_ds = set()
        if os.path.exists(tmp + '/aggregation/EPISODES.json'):
            in_ds = {(e['provenance']['case_id'], e['provenance']['episode_id']) for e in json.load(open(tmp + '/aggregation/EPISODES.json'))}
        ds['selection_disclosures'] = [dict(x, episodes=[e['episode_id'] for e in x['episodes']],
                                            episodes_in_dataset=[e['episode_id'] for e in x['episodes'] if (e['case_id'], e['episode_id']) in in_ds])
                                       for x in sel_disc]
        ds['selection_input'] = {'path': 'disclosures/DATASET-SELECTION.json', 'sha256': sha(sel_path)}
        # Evidence of slots that are NOT admitted (halted / interrupted cases) is listed separately with its preservation manifest,
        # never counted as trainable (e.g. lr-case-p27 E1: complete and external-DQ ELIGIBLE, but closed STOPPED by H26).
        preserved = [{'case_id': k, 'sequence': x['sequence'], 'episode_mode': x['episode_mode'], 'seed': x['seed'], 'outcome': x['outcome'],
                      'external_dq': x['external_dq'], 'local_research_verdict': x['local_research_verdict'], 'unmet': x['unmet'],
                      'halt': r['halt'], 'preservation_manifest': r['preservation_manifest'],
                      'designation': 'PRESERVED_NOT_ADMITTED (never a dataset row)',
                      **({'category': slot_category(x), 'admission': refused[k][str(x['sequence'])]}
                         if str(x['sequence']) in refused.get(k, {}) else {})}   # R-5 C-3a: every refusal reason of the slot
                     for k, r in results.items() for x in r['slots']
                     if x['local_research_verdict'] != 'LOCAL_RESEARCH_TRAINABLE' or x.get('catalogue_category') == NOT_ADMITTED_P2]
        du = run(['du', '-sb', ROOTS, LR + '/custody', LR + '/evidence'])
        cat = {'schema': 'day9.factory.catalogue.v1', 'version': v, 'built_at': now(), 'notice': NOTICE, 'release': '970428482ea627741b65b9580209f74c3f7f5b51',
               'q01_record_sha256': sha(q01), 'tools': {n: sha(DS_TOOLS + '/' + n) for n in ('arena_factory.py', 'd9_local_campaign.py', 'd9_local_dataset.py',
                                                                                            'd9_dataset_v2_labels.py', 'lr_evidence_inventory.py')},
               'disclosure_records': disc['records'],
               'lr_inspect_sha256': sha(INSPECT), 'release_identities': release_identities(results),
               'q01_v3_markers': marker_counts(q01_markers(results)), 'steps': steps, 'slot_categories_factory': counts,
               'slot_categories_total_including_pre_factory': total, 'canonical_admitted': 0, 'family_coverage': coverage,
               'case_results': {k: dict({'verdict': r['verdict'], 'halt': r['halt'],
                                         'slots': [(s['sequence'], s['episode_mode'], s['seed'], slot_category(s))
                                                   for s in r['slots']]},
                                        **({'production': dict(r['production'], release=r.get('release_name') or 'C12')} if r.get('production') else {}),
                                        **({'episode_shape': FO, 'fault_only': r.get('fault_only')} if r.get('episode_shape') == FO else {}))   # FO-1
                                for k, r in results.items()},
               'preserved_non_admitted': preserved, 'retired_seeds': sorted(retired_seeds()),
               'dataset': ds, 'storage_bytes': {l.split('\t')[1]: int(l.split('\t')[0]) for l in du.stdout.splitlines() if '\t' in l},
               'disk_free_gib': round(disk_free_gib(), 1)}
        if compound_camps:   # compound phase: a separate section and the per-fault label sidecar (absent otherwise)
            cat['compound_coverage'] = collect_compound(compound_camps)
            labels = _load_sibling('d9_compound_labels').build(cat['compound_coverage'], ROOTS)
            with open(tmp + '/DAY9-COMPOUND-LABELS.json', 'x') as f:
                json.dump(labels, f, indent=1, sort_keys=True)
                f.write('\n')
            cat['compound_coverage']['label_sidecar'] = {'path': 'DAY9-COMPOUND-LABELS.json', 'sha256': sha(tmp + '/DAY9-COMPOUND-LABELS.json')}
        with open(tmp + '/CATALOGUE.json', 'x') as f:
            json.dump(cat, f, indent=1, sort_keys=True)
            f.write('\n')
        with open(tmp + '/SHA256SUMS', 'x') as f:
            for dp, _, fs in sorted(os.walk(tmp)):
                for fn in sorted(fs):
                    p = os.path.join(dp, fn)
                    if fn != 'SHA256SUMS':
                        f.write('%s  %s\n' % (sha(p), os.path.relpath(p, tmp)))
        for dp, ds_, fs in os.walk(tmp):
            for fn in fs:
                os.chmod(os.path.join(dp, fn), 0o444)
        os.chmod(tmp, 0o755)
        os.rename(tmp, CATALOGUE + '/' + v)
        append_splits_ledger(CATALOGUE + '/' + v + '/raw-export/SPLITS-LEDGER-APPEND.jsonl')
        append_splits_ledger(CATALOGUE + '/' + v + '/raw-export-fo/SPLITS-LEDGER-APPEND.jsonl', splits_ledger_fo())   # FO-1 (absent: nothing)
        link = CATALOGUE + '/.CURRENT-tmp'
        if os.path.lexists(link):
            os.unlink(link)
        os.symlink(v, link)
        os.replace(link, CATALOGUE + '/CURRENT')
        return v


# ---------------------------------------------------------------- operator commands

def cmd_validate(path):
    camp = load_campaign(path)
    why = validate(camp)
    print(json.dumps({'campaign': camp['campaign_id'], 'sha256': camp['_sha256'], 'valid': not why, 'reasons': why}, indent=1))
    return 0 if not why else 4


def supervisor_unit(camp):
    return 'arena-factory-%s.service' % slug(camp['campaign_id'])


def c13_halted(camp):
    """D17 (delta review MINOR-1): the halts / refusals that end live execution of a non-C12 campaign: any HALTED or REFUSED event, a
    STATE phase HALTED, any CASE-RESULT with a halt, any PREFLIGHT-REFUSED record. [] = none (a C12 campaign: always []).
    PRODUCTION-V1: the same for every production campaign, C12 included (policy continuation none)."""
    if release_name(camp) == 'C12' and not is_production(camp):
        return []
    why = ['event %s %s' % (e.get('kind'), e.get('case')) for e in events(camp) if e.get('kind') in ('HALTED', 'REFUSED')]
    if load_state(camp).get('phase') == 'HALTED':
        why.append('state phase HALTED')
    for c in camp['cases']:
        r = case_result(camp, c)
        if r and r.get('halt'):
            why.append('%s halted: %s' % (c['case_id'], '; '.join(r['halt'])[:300]))
        if os.path.exists(cdir(camp) + '/cases/%s/PREFLIGHT-REFUSED.json' % c['case_id']):
            why.append('%s preflight refused' % c['case_id'])
    return why


def cmd_start(path, resume=False, clear_stop=False):
    camp = load_campaign(path)
    if batch_only(camp):   # release review MAJOR-2: before anything is written (no STOP cleared, no claim, no unit)
        bid = (camp.get('production') or {}).get('batch_id')
        print('REFUSED: %s is a PRODUCTION campaign of batch %s; it is never started or resumed on its own. It runs only under '
              'batch-supervise of approved/factory/batches/%s/BATCH.json: use batch-start / batch-resume [--clear-stop] / batch-stop / '
              'batch-status <BATCH.json> (pv1 run|resume|stop|status <BATCH.json>)' % (camp.get('campaign_id'), bid, bid))
        return 4
    hw = c13_halted(camp)
    if hw:
        print('REFUSED: a %s campaign is never resumed after a HALT or REFUSED (%s): %s' % (
            'production' if is_production(camp) else release_name(camp),
            'PRODUCTION-V1 policy continuation none' if is_production(camp) else 'DELEGATED-DECISIONS D17', json.dumps(hw)))
        return 4
    bid = (camp.get('production') or {}).get('batch_id') if is_production(camp) else None
    if bid and unit_show(batch_unit({'batch_id': bid})).get('ActiveState') in ('active', 'activating', 'deactivating'):
        print('REFUSED: %s belongs to production batch %s, whose unit is active (it holds factory/WRITER.lock)' % (camp['campaign_id'], bid))
        return 4
    if clear_stop and os.path.lexists(cdir(camp) + '/STOP'):
        os.rename(cdir(camp) + '/STOP', cdir(camp) + '/STOP.cleared-' + now())
        event(camp, 'STOP_CLEARED')
    why = validate(camp)
    if why:
        print('REFUSED:', json.dumps(why, indent=1))
        return 4
    st = load_state(camp)
    if st.get('phase') == 'COMPLETE':
        print('campaign already COMPLETE; a new batch needs a new signed campaign with unused seeds')
        return 4
    if not resume and st.get('phase'):
        print('campaign already started (phase %s); use resume' % st.get('phase'))
        return 4
    claim(camp)
    u = supervisor_unit(camp)
    text = SUPERVISOR_UNIT.format(campaign=camp['campaign_id'], go=camp['go_record'], me=ME, campaign_path=camp['_path'], slug=slug(camp['campaign_id']),
                                  runtime=int(camp['limits'].get('campaign_wallclock_max_hours', 12) * 3600 + 3600))
    p = UNIT_DIR + '/' + u
    if os.path.exists(p) and open(p).read() != text:
        raise SystemExit('%s exists with different content' % p)
    if not os.path.exists(p):
        open(p, 'x').write(text)
    run(['systemctl', '--user', 'daemon-reload'])
    s = unit_show(u)
    if s.get('ActiveState') in ('active', 'activating'):
        print('%s is already running' % u)
        return 0
    os.makedirs(cdir(camp), exist_ok=True)
    event(camp, 'RESUME' if resume else 'START', unit=u, unit_sha256=sha(p))
    r = run(['systemctl', '--user', 'start', '--no-block', u])
    print('started' if r.returncode == 0 else 'start failed: ' + r.stderr, u)
    return r.returncode


def cmd_stop(path, now_=False):
    camp = load_campaign(path)
    os.makedirs(cdir(camp), exist_ok=True)
    if not os.path.lexists(cdir(camp) + '/STOP'):
        open(cdir(camp) + '/STOP', 'x').write('stop requested at %s\n' % now())
    event(camp, 'STOP_REQUESTED', now=now_)
    if now_:
        for c in camp['cases']:
            s = unit_show(unit_name(c))
            if s.get('ActiveState') in ('active', 'activating'):
                event(camp, 'CASE_SIGINT', case=c['case_id'])
                run(['systemctl', '--user', 'stop', '--no-block', unit_name(c)])
                print('SIGINT sent to', unit_name(c), '(slot recorded INTERRUPTED, seed stays consumed)')
    print('campaign %s: no further case will start' % camp['campaign_id'])
    return 0


def cmd_status(path=None):
    camps = [load_campaign(path)] if path else all_campaigns()
    out = []
    for camp in camps:
        st = load_state(camp)
        rows = []
        for c in camp['cases']:
            res = case_result(camp, c)
            s = unit_show(unit_name(c))
            rows.append({'order': c['order'], 'case': c['case_id'], 'family': '%s %s' % (c['code'], c['family']), 'seeds': c['seeds'],
                         'unit': s.get('ActiveState'), 'root': os.path.lexists(ROOTS + '/' + c['case_id']),
                         'result': None if not res else {'verdict': res['verdict'], 'halt': res['halt'],
                                                         'slots': ['%s %s' % (x['episode_mode'], x['category']) for x in res['slots']]}})
        out.append({'campaign': camp['campaign_id'], 'phase': st.get('phase', 'NOT_STARTED'), 'current_case': st.get('current_case'),
                    'reasons': st.get('reasons'), 'heartbeat_at': st.get('heartbeat_at'), 'supervisor': unit_show(supervisor_unit(camp)).get('ActiveState'),
                    'stop_requested': os.path.lexists(cdir(camp) + '/STOP'), 'review_case_1': review_ok(camp)[0], 'cases': rows,
                    'supervisor_lost': supervisor_lost(camp, st)})
    cur = os.path.realpath(CATALOGUE + '/CURRENT') if os.path.lexists(CATALOGUE + '/CURRENT') else None
    cat = json.load(open(cur + '/CATALOGUE.json')) if cur else {}
    print(json.dumps({'campaigns': out, 'catalogue': {'current': cur and os.path.basename(cur), 'build_status': catalogue_status(),
                                                      'slot_categories_total': cat.get('slot_categories_total_including_pre_factory'),
                                                      'family_coverage': {k: v['status'] for k, v in (cat.get('family_coverage') or {}).items()}},
                      'host': {'disk_free_gib': round(disk_free_gib(), 1), 'mem_available_gib': round(mem_available_gib(), 1),
                               'active_lr_units': active_lr_units(), 'global_stop': os.path.lexists(GLOBAL_STOP)}}, indent=1))
    return 0


LIVE_PHASES = ('RUNNING', 'SUPERVISING', 'HOLD', 'STARTING')


def _age_s(t):
    return (datetime.datetime.now(datetime.timezone.utc) - datetime.datetime.fromisoformat(t.replace('Z', '+00:00'))).total_seconds() if t else None


def supervisor_lost(camp, st):
    """AUTONOMY-V1 (read-only): the campaign's state says a supervisor is working but neither its own unit nor its batch unit is active
    and its heartbeat is older than max(3 x POLL_S, 90 s). A lost supervisor is never restarted automatically (Restart=no); batch-resume adopts the
    running case unit, if any, and judges it by evidence."""
    if st.get('phase') not in LIVE_PHASES:
        return False
    units = [supervisor_unit(camp)] + ([batch_unit(batch_of(camp))] if is_production(camp) and batch_of(camp) else [])
    if any(unit_show(u).get('ActiveState') in ('active', 'activating', 'deactivating') for u in units):
        return False
    a = _age_s(st.get('heartbeat_at') or st.get('updated_at'))
    return a is None or a > max(3 * POLL_S, 90)


def cmd_review(path, case_id, review, verdict):
    camp = load_campaign(path)
    g = gate_case(camp)
    if g is None or case_id != g['case_id']:
        raise SystemExit('the gate reviews the %s (%s)' % (gate_noun(camp, g), g and g['case_id']))
    if is_production(camp):   # AUTONOMY-V1: the verdict is the reviewed file's own, inside the window
        why = review_file_problems(camp, case_id, review, verdict)
        txt = open(review, errors='replace').read() if os.path.isfile(review) else ''
        named = lambda x: re.search(r'(?<![\w.-])%s(?![\w.-])' % re.escape(x), txt)   # a whole id, never a prefix of another (review-sci NIT)
        if not named(camp['campaign_id']) or not named(case_id):   # R-2 item 4: the review names exactly what it reviewed
            why.append('the review file does not name the campaign %s and the reviewed case %s' % (camp['campaign_id'], case_id))
        ok, w = review_ok(camp)
        if not ok and w.startswith(WINDOW_EXPIRED):
            why.append(w)
        if why:
            raise SystemExit('review refused (nothing recorded): %s' % '; '.join(why))
    rec = {'case_id': case_id, 'verdict': verdict, 'review': {'path': os.path.abspath(review), 'sha256': sha(review)}, 'recorded_at': now(),
           **({'binding': approval_binding(camp, case_id)} if is_production(camp) else {}),
           'note': 'independent review of the %s (agent review unless stated otherwise); NO BLOCKER releases the later cases under the signed GO' % gate_noun(camp, g)}
    if is_production(camp):
        # PRODUCTION-V1: recorded under the production grant (the campaign's delegation is the grant's message, not the C13 D1 one)
        d, p = camp.get('delegation') or {}, camp.get('production') or {}
        rec.update(nature=d.get('nature') or 'DELEGATED_OPERATOR_AUTHORITY', delegation=d.get('delegation'), decision_ids=d.get('decision_ids'),
                   channel=d.get('channel'), decided_at=now(),
                   production={'authority': p.get('authority'), 'grant': p.get('grant'), 'kind': p.get('kind'), 'batch_id': p.get('batch_id'),
                               'campaign_kind': camp.get('campaign_kind'), 'release_name': release_name(camp)})
    elif release_name(camp) != 'C12':   # delta review NIT: a C13 review gate is recorded under the campaign's delegation
        d = camp.get('delegation') or {}
        rec.update(nature=d.get('nature'), delegation=d.get('delegation'), decision_ids=d.get('decision_ids'), channel=d.get('channel'), decided_at=now())
    write_once(cdir(camp) + '/REVIEW-GATE.json', rec)
    event(camp, 'REVIEW_RECORDED', case=case_id, verdict=verdict)
    ledger('%s first-case review recorded: %s %s (%s)' % (camp['campaign_id'], case_id, verdict, sha(review)[:8]))
    print(json.dumps(rec, indent=1))
    if is_production(camp) and verdict == 'NO BLOCKER' and review_policy(camp)['auto_resume'] is True:
        # AUTONOMY-V1 (signed BATCH review.auto_resume, default off): the pre-resume check, then the ordinary batch-resume (every batch
        # gate re-runs there; the host gate / HOLD applies before the next case). Any failure leaves the batch paused.
        b = batch_of(camp)
        no = auto_resume_refusals(camp, case_id, b)   # R-5 E1: the batch paused at exactly this gate, no STOP, no forbidden continuation
        if no:
            event(camp, 'AUTO_RESUME_REFUSED', case=case_id, reasons=no)
            print('auto-resume not performed (the batch stays paused): %s' % '; '.join(no))
            return 0
        rc = cmd_check(path)
        event(camp, 'AUTO_RESUME', case=case_id, check_rc=rc)
        if rc != 0:
            print('auto-resume not performed: the pre-resume check failed (the batch stays AWAITING_REVIEW)')
            return 0
        no = auto_resume_refusals(camp, case_id, b)   # again after the check: the approval binding and the STOPs as they are now
        if no:
            event(camp, 'AUTO_RESUME_REFUSED', case=case_id, reasons=no)
            print('auto-resume not performed (the batch stays paused): %s' % '; '.join(no))
            return 0
        return cmd_batch_start(b['_path'], resume=True)
    return 0


def auto_resume_refusals(camp, case_id, b):
    """R-5 E1: why a signed review.auto_resume under an adopted policy must not resume now ([] = it may, after the pre-resume check). It
    never bypasses the first-pair review: the recorded approval must hold (bound NO BLOCKER of exactly this gate case, review_ok), the
    campaign must be paused AWAITING_REVIEW at this case and its batch paused there (or not yet recorded), with no STOP request and no
    forbidden continuation record standing."""
    why = []
    ok, w = review_ok(camp)
    g = gate_case(camp)
    if not ok or g is None or g['case_id'] != case_id:
        why.append('the recorded approval does not release the gate case %s: %s' % (g and g['case_id'], w or 'another case'))
    st = load_state(camp)
    if st.get('phase') != 'AWAITING_REVIEW' or st.get('current_case') != case_id:
        why.append('the campaign is %s at %s, not AWAITING_REVIEW at %s' % (st.get('phase'), st.get('current_case'), case_id))
    if b is None:
        why.append('no BATCH.json lists the campaign')
    elif load_batch_state(b).get('phase') not in (None, 'AWAITING_REVIEW'):
        why.append('the batch is %s, not paused AWAITING_REVIEW' % load_batch_state(b).get('phase'))
    return why + stop_requests(camp) + continuation_refusals(camp)


def cmd_continue(path, case_id, go_path, anchor):
    """Writes (once) the operator continuation for a halted case: binds the sealed CASE-RESULT bytes and exact halt reasons to a
    human GO record under approved/ that names the halted case and the cases that may resume; re-anchors the review gate."""
    camp = load_campaign(path)
    if is_production(camp):
        raise SystemExit('a production campaign accepts no continuation after a halt (PRODUCTION-V1 policy continuation none): any halt '
                         'ends live execution and is reported')
    case = next(c for c in camp['cases'] if c['case_id'] == case_id)
    res = case_result(camp, case)
    if not res or not res['halt']:
        raise SystemExit('%s has no halted result' % case_id)
    go_path = os.path.abspath(go_path)
    g = json.load(open(go_path))
    d = g.get('decisions') or {}
    if release_name(camp) != 'C12' and (g.get('nature') == 'DELEGATED_OPERATOR_AUTHORITY' or g.get('approver_is_human') is not True):
        raise SystemExit('a %s campaign accepts no delegated continuation after a halt (DELEGATED-DECISIONS D17): any halt ends live '
                         'execution and is reported' % release_name(camp))
    if anchor not in d.get('resume_cases', []):
        raise SystemExit('the review-gate anchor must be one of the resumed cases')
    excl = d.get('excluded_cases') or []
    ids = {c['case_id']: c for c in camp['cases']}
    for x in excl:
        started = any(e['kind'] == 'CASE_START' and e.get('case') == x for e in events(camp))
        if x not in ids or x == case_id or x in d.get('resume_cases', []) or os.path.lexists(ROOTS + '/' + x) or started:
            raise SystemExit('%s cannot be excluded: not a never-started case of this campaign outside resume_cases' % x)
    if set(d.get('resume_cases', [])) & set(excl):
        raise SystemExit('a case cannot be both resumed and excluded')
    rec = {'schema': 'day9.factory.continuation.v1', 'campaign': camp['campaign_id'], 'campaign_sha256': camp['_sha256'], 'case_id': case_id,
           'case_result_sha256': sha(cdir(camp) + '/cases/%s/CASE-RESULT.json' % case_id), 'accepted_halt_reasons': res['halt'],
           'go_record': {'path': go_path, 'sha256': sha(go_path)}, 'resume_cases': d.get('resume_cases'), 'excluded_cases': excl,
           'review_gate_anchor': anchor,
           'incident': d.get('incident'), 'disposition': d.get('halted_case_disposition'), 'recorded_at': now(),
           'note': 'the halted case stays as sealed (never re-run, never admitted); only the named cases may start'}
    write_once(cdir(camp) + '/CONTINUATION-%s.json' % case_id, rec)
    ret = retired_seeds()
    for x in excl:
        for slot, seed in sorted(ids[x]['seeds'].items()):
            if seed not in ret:
                append_line(FACTORY + '/RETIRED-SEEDS.jsonl', json.dumps(
                    {'at': now(), 'seed': seed, 'campaign': camp['campaign_id'], 'case_id': x, 'slot': slot,
                     'reason': 'never selected: case excluded before start by operator continuation %s (GO %s)' % (
                         os.path.basename(go_path), sha(go_path)[:8])}, sort_keys=True))
    ok, why = continuation_ok(camp, case, res)
    if not ok:
        raise SystemExit('continuation written but does not validate: ' + why)
    event(camp, 'CONTINUATION_RECORDED', case=case_id, go_sha256=sha(go_path), resume_cases=d.get('resume_cases'), anchor=anchor)
    ledger('%s operator continuation recorded for halted %s (GO %s %s): resume %s, review gate anchored at %s' % (
        camp['campaign_id'], case_id, os.path.basename(go_path), sha(go_path)[:8], d.get('resume_cases'), anchor))
    print(json.dumps(rec, indent=1))
    return 0


def protected_heads(build_src=None):
    """Read-only (no git command): HEAD of each protected repository and any git lock file."""
    out = {}
    for r in (H + '/autonomous-historical-lab-vm-2', build_src or N + '/build/970428482ea6/src'):
        gd = r + '/.git'
        head = open(gd + '/HEAD').read().strip()
        if head.startswith('ref: '):
            ref = head[5:]
            rp = gd + '/' + ref
            head_sha = open(rp).read().strip() if os.path.exists(rp) else next(
                (l.split()[0] for l in open(gd + '/packed-refs') if l.strip().endswith(ref)), None)
        else:
            head_sha = head
        locks = [p for p in glob.glob(gd + '/**/*.lock', recursive=True)]
        out[r] = {'head': head_sha, 'locks': locks}
    return out


def next_case(camp):
    """What the supervisor would do next, without doing it."""
    cr = continuation_refusals(camp)   # R-5 E4: a forbidden / unbound continuation record refuses every further case (status shows it)
    if cr and any(case_result(camp, c) is None for c in camp['cases']):
        return {'action': 'REFUSED', 'why': cr}
    for case in sorted(camp['cases'], key=lambda c: c['order']):
        res = case_result(camp, case)
        if res is not None:
            if res['halt'] and not continuation_ok(camp, case, res)[0]:
                return {'action': 'HALT', 'case': case['case_id'], 'why': res['halt']}
            g = gate_case(camp)
            if not res['halt'] and g and g['case_id'] == case['case_id'] and not review_ok(camp)[0]:
                return {'action': 'AWAITING_REVIEW', 'case': case['case_id']}
            continue
        if os.path.lexists(ROOTS + '/' + case['case_id']):
            return {'action': 'FINALIZE_EXISTING_ROOT', 'case': case['case_id']}
        if exclusion(camp, case):
            continue
        if not resume_allowed(camp, case):
            return {'action': 'HALT', 'case': case['case_id'], 'why': 'not named by the continuation'}
        g = gate_case(camp)
        if g is not None and g['order'] < case['order'] and not review_ok(camp)[0]:
            return {'action': 'AWAITING_REVIEW', 'case': g['case_id']}
        return {'action': 'START', 'case': case['case_id'], 'seeds': case['seeds']}
    return {'action': 'COMPLETE'}


def sealed_case_results():
    """case_id -> the sealed CASE-RESULT of every factory campaign (a case id sealed twice maps to None: never admissible)."""
    out = {}
    for p in sorted(glob.glob(FACTORY + '/campaigns/*/cases/*/CASE-RESULT.json')):
        r = json.load(open(p))
        out[r['case_id']] = None if r['case_id'] in out else r
    return out


DESIGNED_STOP_MISMATCH_RE = r'^unit exit \S+ / stops .* is not a designed stop'
# The supervisor's stage-scoped evidence reasons (finalize): each names exactly one stage of one slot (group 1 = that slot).
SLOT_SCOPED_HALT_RE = (r'^external DQ P(\d{6}) dq\.json missing for an executed stage', r'^external DQ P(\d{6}) telemetry_integrity ',
                       r'^seal (?:episodes|evaluator-private)/P(\d{6})(?:/[A-Za-z0-9._/-]+)?: \d+ files fail$',
                       r'^trace P(\d{6})(?:/gate-a(?:-b)?)? ', r'^exporter v3 P(\d{6})(?:/gate-a(?:-b)?)?: ',
                       r'^guard P(\d{6})(?:/gate-a(?:-b)?)? outcome ')


def halted_slot_admissible(res, s):
    """AUTONOMY-V1 P-2: (ok, why) for a LOCAL_RESEARCH_TRAINABLE slot of a halted case. The slot is admissible only on its own sealed
    evidence: it closed ACCEPTED and eligible with nothing unmet, its episode and private trees are sealed with no failure, its external
    DQ is OK / TRAINABLE, its guard exited cleanly, the case cleanup is verified, every controller stop came after it, and every halt
    reason is either the not-designed-stop mismatch or names only later slots. Anything else (missing evidence, a case-wide integrity
    or cleanup reason, an unattributable reason) refuses."""
    why, seq = [], s.get('sequence')
    pid = 'P%06d' % seq if isinstance(seq, int) else None
    if pid is None:
        return False, 'slot has no sequence'
    if s.get('category') != 'LOCAL_RESEARCH_TRAINABLE' or s.get('local_research_verdict') != 'LOCAL_RESEARCH_TRAINABLE' or s.get('unmet'):
        why.append('slot is not eligible on its own (category %s, verdict %s, unmet %s)' % (s.get('category'), s.get('local_research_verdict'), s.get('unmet')))
    if s.get('outcome') != 'ACCEPTED':
        why.append('slot outcome %s is not ACCEPTED' % s.get('outcome'))
    for tree in ('episodes/' + pid, 'evaluator-private/' + pid):
        v = (res.get('seals') or {}).get(tree)
        if not v or not v.get('files') or v.get('failed'):
            why.append('seal %s missing or failing' % tree)
    d = (res.get('external_dq') or {}).get(pid) or {}
    if d.get('telemetry_integrity') != 'OK' or d.get('trainability') != 'TRAINABLE':
        why.append('external DQ %s is not OK / TRAINABLE' % pid)
    g = (res.get('guard') or {}).get(pid) or {}
    if g.get('outcome') != 'EXPERIMENT_EXITED' or g.get('cleanup_verified') is not True:
        why.append('guard %s did not exit cleanly' % pid)
    cl = res.get('cleanup') or {}
    if cl.get('arena_ep_namespaces') != 0 or cl.get('pvs') != 0:
        why.append('case cleanup is not verified')
    m = res.get('preservation_manifest') or {}
    if not (os.path.isfile(m.get('path', '')) and sha(m['path']) == m.get('sha256')):
        why.append('preservation manifest missing or changed')
    stops = res.get('stops') or []
    if not stops or any(not isinstance(x.get('sequence'), int) or x['sequence'] <= seq for x in stops):
        why.append('a controller stop is not attributable to a later slot')
    for h in res.get('halt') or []:
        if re.match(DESIGNED_STOP_MISMATCH_RE, h) or h.startswith('independent evaluation '):
            continue   # the evaluator's own reasons are judged on its structured per-slot and case-level verdicts below
        # review-sci BLOCKER-2: only the stage-scoped evidence reasons of the supervisor's checks may be attributed to a slot; any other reason
        # (a Q01 binding mismatch, the watchdog, custody, cleanup, lr-inspect, admission) refuses, whatever slot it names
        m = next((re.match(x, h) for x in SLOT_SCOPED_HALT_RE if re.match(x, h)), None)
        if not m or int(m.group(1)) <= seq:
            why.append('halt reason not attributable to a later slot: %s' % h[:200])
    ie = res.get('independent_eval')
    if ie is None and 'custody_policy' in res:
        why.append('an AUTONOMY-V1 result without an independent evaluation')   # review-sci MINOR-2 (earlier results carry neither field)
    if ie is not None:
        if ((ie.get('slots') or {}).get(str(seq)) or {}).get('verdict') != 'AGREE':
            why.append('independent evaluation of slot %d is not AGREE' % seq)
        if ie.get('case_reasons') != []:
            why.append('independent evaluation has case-level reasons (or does not state them): %s' % (ie.get('case_reasons'),))
    return (not why), '; '.join(why)


def catalogue_halted_trainable_problems(case_results, sealed):
    """AUTONOMY-V1 P-2 (Command Center ruling): a catalogue slot of a halted case listed as trainable is admissible only when it is independently
    eligible on its own sealed evidence; its parent case's halt alone no longer refuses the check. R-5 C-3a: a build that refused the slot
    lists it as NOT_ADMITTED_P2, not as trainable. Returns the problems ([] = all admissible)."""
    bad = []
    for cid, r in case_results.items():
        for seq, mode, seed, cat_ in r['slots']:
            if cat_ == 'LOCAL_RESEARCH_TRAINABLE' and r.get('halt'):
                res = sealed.get(cid)
                s = next((x for x in (res or {}).get('slots', []) if x['sequence'] == seq and x['seed'] == seed), None)
                ok2, w2 = halted_slot_admissible(res, s) if res and s else (False, 'no sealed CASE-RESULT slot for it')
                if not ok2:
                    bad.append('catalogue lists halted %s slot %d as trainable but it is not independently eligible: %s' % (cid, seq, w2))
    return bad


def cmd_check(path):
    """Pre-resume invariant check (read-only except its own write-once report)."""
    camp = load_campaign(path)
    rep, bad = {}, []
    rel = json.load(open(camp['release_record']['path']))
    if release_name(camp) == 'C12':
        bdir, sm, img_want = N + '/build/970428482ea6', APPROVED + '/C12/SOURCE-MANIFEST-970428482ea6.sha256', rel['runtime_image_digest']
    else:   # C13 integration: the campaign's own release build, source manifest and image (release record v2 layout)
        bdir, sm, img_want = rel['build']['dir'], rel['records']['source_manifest']['path'], rel['runtime_image']['digest']
    bins = {n: sha(bdir + '/out-a/bin/' + n) for n in rel['binaries']}
    rep['release_binaries_match'] = bins == rel['binaries']
    img = open(bdir + '/image-id.txt').read().split()[0]
    rep['runtime_image_matches_release'] = img == img_want
    n, failed = check_sums(bdir + '/src', sm)
    rep['source_tree_vs_signed_manifest'] = {'files': n, 'failed': failed}
    heads = protected_heads(bdir + '/src')
    rep['protected_repos'] = heads
    if heads[bdir + '/src']['head'] != camp['release'] or heads[H + '/autonomous-historical-lab-vm-2']['head'][:7] != '3ce2dc3':
        bad.append('a protected repository HEAD moved')
    if any(v['locks'] for v in heads.values()):
        bad.append('a git lock file exists in a protected repository')
    for k in ('release_binaries_match', 'runtime_image_matches_release'):
        if not rep[k]:
            bad.append(k + ' false')
    if failed:
        bad.append('%s source tree differs from the signed source manifest' % release_name(camp))
    why = validate(camp)
    rep['validate'] = why
    bad += why
    rep['continuation_refusals'] = continuation_refusals(camp)   # R-5 E4
    bad += rep['continuation_refusals']
    for c in camp['cases']:
        res = case_result(camp, c)
        if res and res['halt']:
            ok, w = continuation_ok(camp, c, res)
            rep.setdefault('continuations', {})[c['case_id']] = ok or w
            if not ok:
                bad.append('halted %s has no valid continuation: %s' % (c['case_id'], w))
            m = res['preservation_manifest']
            if sha(m['path']) != m['sha256']:
                bad.append('%s preservation manifest changed' % c['case_id'])
            for s in res['slots']:   # AUTONOMY-V1 P-2: a halted case's slot is judged on its own evidence
                if s['local_research_verdict'] == 'LOCAL_RESEARCH_TRAINABLE':
                    ok2, w2 = halted_slot_admissible(res, s)
                    if not ok2:
                        bad.append('halted %s has a trainable slot %d that is not independently eligible: %s' % (c['case_id'], s['sequence'], w2))
    cur = os.path.realpath(CATALOGUE + '/CURRENT')
    n, failed = check_sums(cur, cur + '/SHA256SUMS')
    cat = json.load(open(cur + '/CATALOGUE.json'))
    rep['catalogue'] = {'version': os.path.basename(cur), 'files': n, 'failed': failed, 'steps': {k: v['rc'] for k, v in cat['steps'].items()},
                        'case_results': cat['case_results'], 'preserved_non_admitted': cat.get('preserved_non_admitted')}
    if failed or any(v['rc'] for v in cat['steps'].values()):
        bad.append('catalogue CURRENT does not verify or a build step failed')
    sealed_now = sealed_case_results()
    bad += catalogue_halted_trainable_problems(cat['case_results'], sealed_now)
    # R-5 C-3: CURRENT's dataset input itself holds no episode that its sealed verdict or the halted-case P-2 rule refuses
    bad += ['catalogue CURRENT EPISODES.json lists a refused episode: %s' % x
            for x in episodes_not_sealed_trainable(cur + '/aggregation/EPISODES.json', {k: v for k, v in sealed_now.items() if v})]
    rep['catalogue_status'] = catalogue_status()
    bad += catalogue_status_problems()   # AUTONOMY-V1 (R-2 item 1)
    used = consumed_seeds()
    cl = claims()
    ret = retired_seeds()
    mine = {s: c['case_id'] for c in camp['cases'] for s in c['seeds'].values()}
    rep['seeds'] = {'consumed': len(used), 'claimed': len(cl), 'retired': sorted(ret)}
    for s, cid in mine.items():
        if s in used and used[s] != 'root:' + cid:
            bad.append('seed %d consumed elsewhere (%s)' % (s, used[s]))
        if cl.get(s, {}).get('campaign') != camp['campaign_id']:
            bad.append('seed %d not claimed by this campaign' % s)
    nxt = next_case(camp)
    rep['next'] = nxt
    if nxt['action'] == 'START':
        for s in nxt['seeds'].values():
            if s in used or s in ret:
                bad.append('next case seed %d already consumed or retired' % s)
    rep['host'] = {'disk_free_gib': round(disk_free_gib(), 1), 'mem_available_gib': round(mem_available_gib(), 1), 'active_lr_units': active_lr_units(),
                   'controllers': controller_procs(), 'arena_ep_namespaces': kube_count('ns', 'arena-ep-'), 'pvs': kube_count('pv'),
                   'global_stop': os.path.lexists(GLOBAL_STOP), 'campaign_stop': os.path.lexists(cdir(camp) + '/STOP'),
                   'supervisors_active': [u for u in run(['systemctl', '--user', 'list-units', 'arena-factory-*', '--state=active,activating',
                                                          '--no-legend', '--plain']).stdout.split()[:1] if u]}
    hst = rep['host']
    if hst['disk_free_gib'] < camp['limits']['disk_floor_gib'] + 2 * camp['limits']['per_slot_worst_gib'] or hst['mem_available_gib'] < 8:
        bad.append('disk or memory below floor')
    if hst['active_lr_units'] or hst['controllers'] or hst['arena_ep_namespaces'] or hst['pvs'] or hst['supervisors_active']:
        bad.append('a competing writer, world or supervisor is present')
    try:
        with open(FACTORY + '/WRITER.lock', 'a') as lk:
            fcntl.flock(lk, fcntl.LOCK_EX | fcntl.LOCK_NB)
            fcntl.flock(lk, fcntl.LOCK_UN)
    except BlockingIOError:
        bad.append('factory/WRITER.lock is held')
    rep.update(campaign=camp['campaign_id'], campaign_sha256=camp['_sha256'], tool_sha256=sha(ME), checked_at=now(), verdict='PASS' if not bad else 'FAIL', reasons=bad)
    p = cdir(camp) + '/PRERESUME-CHECK-%s.json' % now().replace(':', '')
    write_once(p, rep)
    print(json.dumps({'verdict': rep['verdict'], 'reasons': bad, 'next': nxt, 'report': p}, indent=1))
    return 0 if not bad else 4


def retired_seeds():
    """Seeds never consumed but retired with an aborted root (append-only factory/RETIRED-SEEDS.jsonl); never reusable."""
    p = FACTORY + '/RETIRED-SEEDS.jsonl'
    return {json.loads(l)['seed'] for l in open(p) if l.strip()} if os.path.exists(p) else set()


# ---------------------------------------------------------------- PRODUCTION-V1 batch runner

def bdir(batch):
    return FACTORY + '/campaigns/batches/' + batch['batch_id']


def batch_unit(batch):
    return 'arena-factory-batch-%s.service' % slug(batch['batch_id'])


def load_batch(path):
    """A production batch is a signed record at approved/factory/batches/<batch_id>/BATCH.json (schema day9.factory.production-batch.v1)."""
    path = os.path.abspath(path)
    b = json.load(open(path)) if os.path.isfile(path) else {}
    bid = b.get('batch_id')
    if not (isinstance(bid, str) and re.fullmatch(BATCH_ID_RE, bid)) or b.get('schema') != BATCH_SCHEMA:
        raise SystemExit('%s is not a %s record with a batch_id' % (path, BATCH_SCHEMA))
    if path != APPROVED + '/factory/batches/%s/BATCH.json' % bid:
        raise SystemExit('a production batch is the signed record approved/factory/batches/%s/BATCH.json (got %s)' % (bid, path))
    b['_path'], b['_sha256'] = path, sha(path)
    return b


def batch_event(batch, kind, **data):
    rec = dict(at=now(), kind=kind, batch=batch['batch_id'], **data)
    append_line(bdir(batch) + '/BATCH-EVENTS.jsonl', json.dumps(rec, sort_keys=True))
    return rec


def batch_events(batch):
    p = bdir(batch) + '/BATCH-EVENTS.jsonl'
    return [json.loads(l) for l in open(p) if l.strip()] if os.path.exists(p) else []


def load_batch_state(batch):
    p = bdir(batch) + '/BATCH-STATE.json'
    return json.load(open(p)) if os.path.exists(p) else {}


def save_batch_state(batch, **upd):
    st = load_batch_state(batch)
    st.update(upd, batch=batch['batch_id'], batch_path=batch['_path'], batch_sha256=batch['_sha256'], updated_at=now())
    atomic_json(bdir(batch) + '/BATCH-STATE.json', st)
    return st


def batch_members(batch):
    """The batch's campaigns in BATCH order, each re-hashed against its BATCH pin and bound to this batch. Returns (campaigns, reasons).
    A campaign path is absolute or relative to approved/."""
    camps, why, seen = [], [], set()
    ents = batch.get('campaigns')
    if not isinstance(ents, list) or not ents:
        return [], ['the batch orders no campaigns']
    for i, e in enumerate(ents, 1):
        e = e if isinstance(e, dict) else {}
        p = e.get('path') or ''
        p = p if os.path.isabs(p) else APPROVED + '/' + p
        if not os.path.isfile(p) or sha(p) != e.get('sha256'):
            why.append('batch campaign %d %s is missing or not the pinned bytes' % (i, e.get('path')))
            continue
        try:
            camp = load_campaign(p)
        except (SystemExit, Exception) as x:
            why.append('batch campaign %d %s does not load: %s' % (i, p, str(x)[:300]))
            continue
        cid = camp.get('campaign_id')
        if cid != e.get('campaign_id') or cid in seen:
            why.append('batch campaign %d names %r but the record is %r (or repeats)' % (i, e.get('campaign_id'), cid))
        seen.add(cid)
        if not is_production(camp) or (camp.get('production') or {}).get('batch_id') != batch['batch_id']:
            why.append('%s is not a production campaign of batch %s' % (cid, batch['batch_id']))
        try:
            rn = release_name(camp)
        except Exception as x:
            rn = 'unknown (%s)' % str(x)[:100]
        if rn != e.get('release_name'):
            why.append('%s is release %s, the batch says %s' % (cid, rn, e.get('release_name')))
        camps.append(camp)
    return camps, why


def batch_hours(batch):
    h = (batch.get('limits') or {}).get('max_wallclock_hours')
    return h if isinstance(h, (int, float)) and not isinstance(h, bool) and h > 0 else None


def batch_refusals(batch, host=True):
    """Every reason the batch may not (continue to) run; [] means valid. production_authority.batch_violations(batch) (fail closed), the
    BATCH pins of its campaigns, its limits, and validate() of every campaign that is not COMPLETE (a COMPLETE one never runs again)."""
    why = []
    try:
        got = _authority().batch_violations(batch, approved=APPROVED)
        if not isinstance(got, list):
            why.append('production_authority.batch_violations returned %s, not a list (fail closed)' % type(got).__name__)
        else:
            why += ['batch: %s' % x for x in got]
    except (SystemExit, Exception) as e:
        why.append('the production batch authority could not be verified (fail closed): %s' % (str(e) or type(e).__name__)[:500])
    camps, w = batch_members(batch)
    why += w
    ph = load_batch_state(batch).get('phase')
    if ph in ('HALTED', 'REFUSED'):   # release review MAJOR-2: batch HALT is final
        why.append('production batch %s is %s: a halted or refused batch never runs again (final)' % (batch['batch_id'], ph))
    for i, c in enumerate(camps):   # release review MAJOR-2: BATCH order; a later member never starts before an earlier one is COMPLETE
        early = [x['campaign_id'] for x in camps[:i] if load_state(x).get('phase') != 'COMPLETE']
        if early and (load_state(c).get('phase') or any(e.get('kind') not in ('STOP_REQUESTED', 'STOP_CLEARED') for e in events(c))
                      or any(os.path.lexists(ROOTS + '/' + x['case_id']) for x in c['cases'])):   # a STOP request alone is no start
            why.append('%s has started while the earlier batch member(s) %s are not COMPLETE (batch order)' % (c['campaign_id'], early))
    lim = batch.get('limits') or {}
    seeds = [s for c in camps for x in c['cases'] for s in x['seeds'].values()]
    if batch.get('custody_policy', 'LOCAL') not in CUSTODY_POLICIES:   # AUTONOMY-V1
        why.append('the batch custody_policy %r is not an adopted custody policy %s' % (batch.get('custody_policy'), list(CUSTODY_POLICIES)))
    why += host_gate_record_problems(batch) + review_policy_problems(batch)   # AUTONOMY-V1: signed host-gate / review fields never weaken
    if batch_hours(batch) is None:
        why.append('the batch has no positive limits.max_wallclock_hours')
    if not isinstance(lim.get('max_cases'), int) or sum(len(c['cases']) for c in camps) > lim['max_cases']:
        why.append('the batch cases exceed limits.max_cases %r' % lim.get('max_cases'))
    if not isinstance(lim.get('max_seeds'), int) or len(seeds) > lim['max_seeds'] or len(set(seeds)) != len(seeds):
        why.append('the batch seeds exceed limits.max_seeds %r or repeat across campaigns' % lim.get('max_seeds'))
    for c in camps:
        if load_state(c).get('phase') == 'COMPLETE':
            continue
        why += ['%s: %s' % (c['campaign_id'], x) for x in validate(c, host=host)]
        why += ['%s: halted or refused before (final): %s' % (c['campaign_id'], x) for x in c13_halted(c)]
        why += ['%s: %s' % (c['campaign_id'], x) for x in continuation_refusals(c)]   # R-5 E4: durable, before any unit starts
        if load_state(c).get('phase') in ('HALTED', 'REFUSED'):
            why.append('%s: its STATE is %s (final)' % (c['campaign_id'], load_state(c)['phase']))
    return why


def batch_t0(batch, camps):
    """The batch's first case start: the earliest first_case_started_at of the batch state and of each of its campaigns."""
    ts = [load_batch_state(batch).get('first_case_started_at')] + [load_state(c).get('first_case_started_at') for c in camps]
    ts = sorted(t for t in ts if t)
    return ts[0] if ts else None


def deadline_violations(batch, camps):
    h = batch_hours(batch)
    if h is None:
        return ['the batch has no positive limits.max_wallclock_hours (fail closed)']
    t0 = batch_t0(batch, camps)
    if not t0:
        return []
    el = (datetime.datetime.now(datetime.timezone.utc) - datetime.datetime.fromisoformat(t0.replace('Z', '+00:00'))).total_seconds()
    if el > h * 3600:
        return ['production batch wall-clock budget %s h exhausted (first case start %s)' % (h, t0)]
    return []


def batch_gates():
    """pre_case_gates inside batch-supervise only: the batch STOP and the batch wall-clock deadline. [] outside a batch (BATCH None),
    so a campaign supervisor's gates are unchanged."""
    if BATCH is None:
        return []
    why = []
    if os.path.lexists(bdir(BATCH['batch']) + '/STOP'):
        why.append('batch STOP requested')
    return why + deadline_violations(BATCH['batch'], BATCH['camps'])


def pending_case(camp):
    """A case attempted but not yet judged (a root or a CASE_START without a CASE-RESULT, or an active case unit), or None."""
    for c in camp['cases']:
        if case_result(camp, c) is None and (os.path.lexists(ROOTS + '/' + c['case_id']) or unit_show(unit_name(c)).get('ActiveState') in
                                             ('active', 'activating', 'deactivating') or any(
                                                 e['kind'] == 'CASE_START' and e.get('case') == c['case_id'] for e in events(camp))):
            return c['case_id']
    return None


def batch_supervise(path):
    global BATCH
    os.environ['ARENA_FACTORY_SUPERVISOR'] = '1'   # AUTONOMY-V1: a supervisor process never creates or approves a grant (the authority's pin command refuses under it)
    batch = load_batch(path)
    os.makedirs(bdir(batch), exist_ok=True)
    os.makedirs(FACTORY, exist_ok=True)
    with open(FACTORY + '/WRITER.lock', 'a') as lk:
        try:
            fcntl.flock(lk, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise SystemExit('another arena-factory supervisor holds factory/WRITER.lock')
        try:
            return _batch_supervise(batch)
        finally:
            BATCH = None
            save_batch_state(batch, supervisor_pid=None, supervisor_exited_at=now())


def retire_unrun_seeds(batch, phase):
    """AUTONOMY-V1: on a terminal batch HALT / REFUSED, every seed this batch's campaigns claimed that no root ever selected is retired
    (append-only factory/RETIRED-SEEDS.jsonl, under CLAIMS.lock; idempotent). A consumed seed is never retired; another batch's seeds are
    never touched. Returns the seeds retired now."""
    camps, _ = batch_members(batch)
    with open(FACTORY + '/CLAIMS.lock', 'a') as lk:
        fcntl.flock(lk, fcntl.LOCK_EX)
        used, have, done, out = consumed_seeds(), claims(), retired_seeds(), []
        for camp in camps:
            for c in camp['cases']:
                # review-eng MINOR: never the seeds of a case that may still be running (a root without a CASE-RESULT, or an active unit); a
                # case refused before its root exists consumed nothing and its seeds are retired
                if (case_result(camp, c) is None and os.path.lexists(ROOTS + '/' + c['case_id'])) \
                        or unit_show(unit_name(c)).get('ActiveState') in ('active', 'activating', 'deactivating'):
                    continue
                for slot, s in sorted(c['seeds'].items()):
                    if s in used or s in done or (have.get(s) or {}).get('campaign') != camp['campaign_id']:
                        continue
                    append_line(FACTORY + '/RETIRED-SEEDS.jsonl', json.dumps({
                        'at': now(), 'seed': s, 'campaign': camp['campaign_id'], 'case_id': c['case_id'], 'slot': slot,
                        'reason': 'never selected: production batch %s ended %s (final); retired automatically by the supervisor (AUTONOMY-V1), '
                                  'never reusable' % (batch['batch_id'], phase)}, sort_keys=True))
                    out.append(s)
    return out


def _batch_end(batch, phase, rc, **kw):
    if phase in ('HALTED', 'REFUSED'):
        kw['seeds_retired'] = retire_unrun_seeds(batch, phase)
    save_batch_state(batch, phase=phase, **kw)
    batch_event(batch, 'BATCH_' + phase, **kw)
    if phase in ('HALTED', 'REFUSED'):
        ledger('production batch %s %s: %s' % (batch['batch_id'], phase, '; '.join(kw.get('reasons') or [])[:1500]))
        sys.exit(rc)
    if phase == 'COMPLETE':
        ledger('production batch %s COMPLETE: every campaign COMPLETE' % batch['batch_id'])
    return rc


def _batch_supervise(batch):
    """The campaigns in BATCH order, each through its own _supervise (sys.exit inside it is caught and its STATE phase decides):
    COMPLETE -> the next campaign; AWAITING_REVIEW / STOPPED -> the batch pauses (exit 0); HALTED / REFUSED / anything else -> the batch
    is HALTED (exit 4, final). A campaign already COMPLETE is skipped."""
    global BATCH
    if load_batch_state(batch).get('phase') == 'COMPLETE':   # release review MAJOR-2: a COMPLETE batch runs nothing again
        print('REFUSED: production batch %s is already COMPLETE; nothing runs (a new run needs a new signed batch)' % batch['batch_id'])
        return 0
    why = batch_refusals(batch)
    if why:
        return _batch_end(batch, 'REFUSED', 4, reasons=why)
    camps, _ = batch_members(batch)
    BATCH = {'batch': batch, 'camps': camps}
    save_batch_state(batch, phase='SUPERVISING', supervisor_pid=os.getpid(), reasons=[], campaigns=[c['campaign_id'] for c in camps])
    batch_event(batch, 'BATCH_SUPERVISOR_START', pid=os.getpid(), tool_sha256=sha(ME), tool_snapshot=snapshot_tool()['path'])
    for camp in camps:
        cid = camp['campaign_id']
        if load_state(camp).get('phase') == 'COMPLETE':
            continue
        if os.path.lexists(bdir(batch) + '/STOP'):
            return _batch_end(batch, 'STOPPED', 0, current_campaign=cid, reasons=['batch STOP requested'])
        dl = deadline_violations(batch, camps)
        if dl and not pending_case(camp):   # a case already attempted is always waited for and judged first
            return _batch_end(batch, 'HALTED', 4, current_campaign=cid, reasons=dl)
        try:
            claim(camp)
        except SystemExit as e:   # a seed claimed by another campaign: a record mismatch
            return _batch_end(batch, 'HALTED', 4, current_campaign=cid, reasons=[str(e)])
        os.makedirs(cdir(camp), exist_ok=True)
        save_batch_state(batch, current_campaign=cid)
        batch_event(batch, 'CAMPAIGN_RUN', campaign=cid, campaign_sha256=camp['_sha256'])
        event(camp, 'BATCH_RUN', batch=batch['batch_id'], unit=batch_unit(batch), batch_sha256=batch['_sha256'])
        rc = 0
        try:
            _supervise(camp)
        except SystemExit as e:
            rc = e.code
        finally:
            exit_state(camp)
        st = load_state(camp)
        t0 = batch_t0(batch, camps)
        if t0 and not load_batch_state(batch).get('first_case_started_at'):
            save_batch_state(batch, first_case_started_at=t0)
        batch_event(batch, 'CAMPAIGN_EXIT', campaign=cid, phase=st.get('phase'), rc=rc)
        if st.get('phase') == 'COMPLETE':
            continue
        if st.get('phase') in ('AWAITING_REVIEW', 'STOPPED'):
            return _batch_end(batch, st['phase'], 0, current_campaign=cid, reasons=st.get('reasons') or [])
        return _batch_end(batch, 'HALTED', 4, current_campaign=cid, reasons=['%s ended %s (rc %s): %s' % (
            cid, st.get('phase'), rc, '; '.join(st.get('reasons') or [])[:1500])])
    return _batch_end(batch, 'COMPLETE', 0, current_campaign=None, reasons=[])


def render_batch_unit(batch, camps):
    margin = max([int((c.get('limits') or {}).get('unit_runtime_max_sec') or 25200) for c in camps] or [25200]) + 3600
    return BATCH_UNIT.format(batch=batch['batch_id'], count=len(camps), me=ME, batch_path=batch['_path'], slug=slug(batch['batch_id']),
                             batch_stop=bdir(batch) + '/STOP', runtime=int((batch_hours(batch) or 0) * 3600 + margin))


def active_factory_units():
    r = run(['systemctl', '--user', 'list-units', 'arena-factory-*', '--state=active,activating,deactivating', '--no-legend', '--plain'])
    return [l.split()[0] for l in r.stdout.splitlines() if l.strip()]


def writer_lock_held():
    os.makedirs(FACTORY, exist_ok=True)
    with open(FACTORY + '/WRITER.lock', 'a') as lk:
        try:
            fcntl.flock(lk, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            return True
        fcntl.flock(lk, fcntl.LOCK_UN)
    return False


def cmd_batch_validate(path):
    batch = load_batch(path)
    why = batch_refusals(batch)
    camps, _ = batch_members(batch)
    print(json.dumps({'batch': batch['batch_id'], 'sha256': batch['_sha256'], 'valid': not why, 'reasons': why,
                      'campaigns': [{'campaign': c['campaign_id'], 'release': release_name(c), 'phase': load_state(c).get('phase', 'NOT_STARTED'),
                                     'cases': len(c['cases'])} for c in camps]}, indent=1))
    return 0 if not why else 4


def cmd_batch_start(path, resume=False, clear_stop=False):
    """batch-start / batch-resume: validate, refuse any competing writer, claim the seeds, install and start the batch unit. A resume
    after a supervisor death accepts only this batch's own case units still running (they are waited for, never re-run)."""
    batch = load_batch(path)
    st = load_batch_state(batch)
    if st.get('phase') in ('HALTED', 'REFUSED'):
        print('REFUSED: production batch %s is %s; a halted batch is never resumed (final): %s' % (batch['batch_id'], st['phase'], json.dumps(st.get('reasons'))))
        return 4
    if st.get('phase') == 'COMPLETE':
        print('production batch %s already COMPLETE; a new run needs a new signed batch' % batch['batch_id'])
        return 4
    if not resume and st.get('phase'):
        print('production batch %s already started (phase %s); use batch-resume' % (batch['batch_id'], st.get('phase')))
        return 4
    camps, _ = batch_members(batch)
    if clear_stop:
        for p, rec in [(bdir(batch) + '/STOP', None)] + [(cdir(c) + '/STOP', c) for c in camps]:
            if os.path.exists(p):
                os.rename(p, p + '.cleared-' + now())
                if rec is None:
                    batch_event(batch, 'STOP_CLEARED')
                else:
                    event(rec, 'STOP_CLEARED', batch=batch['batch_id'])
    # R-5 E2: a standing STOP refuses here, visibly (the batch unit's ConditionPathExists would otherwise skip the start silently); the
    # global STOP is never cleared by this tool
    stops = sorted({x for c in camps if load_state(c).get('phase') != 'COMPLETE' for x in stop_requests(c)}
                   | ({'global STOP file present'} if os.path.lexists(GLOBAL_STOP) else set())
                   | ({'batch STOP requested'} if os.path.lexists(bdir(batch) + '/STOP') else set()))
    if stops:
        print('REFUSED: %s; nothing started (a batch or campaign STOP is cleared only by batch-resume --clear-stop; the global STOP %s only '
              'by the operator)' % ('; '.join(stops), GLOBAL_STOP))
        return 4
    why = batch_refusals(batch)
    if why:
        print('REFUSED:', json.dumps(why, indent=1))
        return 4
    u = batch_unit(batch)
    if unit_show(u).get('ActiveState') in ('active', 'activating'):
        print('%s is already running' % u)
        return 0
    own = {unit_name(c) for camp in camps for c in camp['cases']} if resume else set()
    busy = ['supervisor ' + x for x in active_factory_units()] + ['case unit ' + x for x in active_lr_units() if x not in own]
    if writer_lock_held():
        busy.append('factory/WRITER.lock is held')
    if busy:
        print('REFUSED: a competing writer is active: %s' % json.dumps(busy))
        return 4
    for c in camps:
        if load_state(c).get('phase') != 'COMPLETE':
            claim(c)
    text = render_batch_unit(batch, camps)
    p = UNIT_DIR + '/' + u
    if os.path.exists(p) and open(p).read() != text:
        raise SystemExit('%s exists with different content' % p)
    if not os.path.exists(p):
        open(p, 'x').write(text)
    run(['systemctl', '--user', 'daemon-reload'])
    os.makedirs(bdir(batch), exist_ok=True)
    batch_event(batch, 'BATCH_RESUME' if resume else 'BATCH_START', unit=u, unit_sha256=sha(p))
    if not st.get('phase'):
        save_batch_state(batch, phase='STARTING', campaigns=[c['campaign_id'] for c in camps])
    r = run(['systemctl', '--user', 'start', '--no-block', u])
    print('started' if r.returncode == 0 else 'start failed: ' + r.stderr, u)
    return r.returncode


def cmd_batch_stop(path, now_=False):
    batch = load_batch(path)
    camps, _ = batch_members(batch)
    os.makedirs(bdir(batch), exist_ok=True)
    if not os.path.lexists(bdir(batch) + '/STOP'):
        open(bdir(batch) + '/STOP', 'x').write('stop requested at %s\n' % now())
    batch_event(batch, 'STOP_REQUESTED', now=now_)
    if now_:
        for camp in camps:
            for c in camp['cases']:
                if unit_show(unit_name(c)).get('ActiveState') in ('active', 'activating'):
                    os.makedirs(cdir(camp), exist_ok=True)
                    event(camp, 'CASE_SIGINT', case=c['case_id'], batch=batch['batch_id'])
                    run(['systemctl', '--user', 'stop', '--no-block', unit_name(c)])
                    print('SIGINT sent to', unit_name(c), '(slot recorded INTERRUPTED, seed stays consumed)')
    print('production batch %s: no further case will start' % batch['batch_id'])
    return 0


def cmd_batch_status(path=None):
    if path:
        batches = [load_batch(path)]
    else:
        batches = []
        for p in sorted(glob.glob(FACTORY + '/campaigns/batches/*/BATCH-STATE.json')):
            try:
                batches.append(load_batch(json.load(open(p))['batch_path']))
            except (SystemExit, Exception) as e:
                batches.append({'batch_id': os.path.basename(os.path.dirname(p)), '_error': str(e)[:300]})
    out = []
    for b in batches:
        if b.get('_error'):
            out.append({'batch': b['batch_id'], 'error': b['_error']})
            continue
        st = load_batch_state(b)
        camps, w = batch_members(b)
        h, t0 = batch_hours(b), batch_t0(b, camps)
        rows = []
        for c in camps:
            cs = load_state(c)
            rows.append({'campaign': c['campaign_id'], 'release': release_name(c), 'phase': cs.get('phase', 'NOT_STARTED'),
                         'current_case': cs.get('current_case'), 'reasons': cs.get('reasons'), 'next': next_case(c),
                         'results': sum(1 for x in c['cases'] if case_result(c, x)), 'cases': len(c['cases']),
                         # R-5 E2 / E4: what stands against the campaign, its HOLD and in-run host record, forbidden continuation records
                         'stop_requests': stop_requests(c), 'hold': cs.get('hold'), 'host_in_run': cs.get('host_in_run'),
                         'continuation_refusals': continuation_refusals(c)})
        rv = dict(REVIEW_DEFAULTS, **(b.get('review') or {}))
        hg = dict(HOST_GATE_DEFAULTS, **((b.get('limits') or {}).get('host_gate') or {}))
        f10 = sorted(c['campaign_id'] for c in camps if f10_blocks_auto_resume(c))   # X32 fix2 NOTE 5: the review_policy F-10 predicate
        auto = {'policy_problems': autonomy_policy_problems(), 'review_auto_resume_signed': rv.get('auto_resume') is True,
                'review_auto_resume_effective': rv.get('auto_resume') is True and autonomy_permits('review_auto_resume', b) and not f10,
                'review_auto_resume_f10_blocked': f10,
                'host_auto_recover_signed': hg.get('auto_recover') is True, 'host_auto_recover_effective': host_gate_policy(b)['auto_recover'] is True}
        out.append({'batch': b['batch_id'], 'sha256': b['_sha256'], 'phase': st.get('phase', 'NOT_STARTED'), 'current_campaign': st.get('current_campaign'),
                    'autonomy': auto,
                    'reasons': st.get('reasons'), 'unit': unit_show(batch_unit(b)).get('ActiveState'), 'stop_requested': os.path.lexists(bdir(b) + '/STOP'),
                    'first_case_started_at': t0, 'max_wallclock_hours': h, 'hold': st.get('hold'),
                    'supervisor_lost': st.get('phase') in LIVE_PHASES and unit_show(batch_unit(b)).get('ActiveState') not in ('active', 'activating', 'deactivating')
                    and (_age_s(st.get('updated_at')) or 0) > max(3 * POLL_S, 90),
                    'deadline': (datetime.datetime.fromisoformat(t0.replace('Z', '+00:00')) + datetime.timedelta(hours=h)).strftime('%Y-%m-%dT%H:%M:%SZ')
                    if t0 and h else None, 'record_problems': w, 'campaigns': rows})
    print(json.dumps({'batches': out, 'catalogue_build_status': catalogue_status(),
                      'host': {'global_stop': os.path.lexists(GLOBAL_STOP), 'active_lr_units': active_lr_units()}}, indent=1))
    return 0


def main(a):
    if len(a) == 2 and a[0] == 'batch-validate':
        return cmd_batch_validate(a[1])
    if len(a) == 2 and a[0] == 'batch-start':
        return cmd_batch_start(a[1])
    if len(a) in (2, 3) and a[0] == 'batch-resume' and a[2:] in ([], ['--clear-stop']):
        return cmd_batch_start(a[1], resume=True, clear_stop='--clear-stop' in a[2:])
    if len(a) in (2, 3) and a[0] == 'batch-stop' and a[2:] in ([], ['--now']):
        return cmd_batch_stop(a[1], '--now' in a[2:])
    if len(a) in (1, 2) and a[0] == 'batch-status':
        return cmd_batch_status(a[1] if len(a) == 2 else None)
    if len(a) == 2 and a[0] == 'batch-supervise':
        return batch_supervise(a[1])
    if len(a) == 2 and a[0] == 'validate':
        return cmd_validate(a[1])
    if len(a) == 2 and a[0] == 'start':
        return cmd_start(a[1])
    if len(a) in (2, 3) and a[0] == 'resume':
        return cmd_start(a[1], resume=True, clear_stop='--clear-stop' in a[2:])
    if len(a) in (2, 3) and a[0] == 'stop':
        return cmd_stop(a[1], '--now' in a[2:])
    if len(a) in (1, 2) and a[0] == 'status':
        return cmd_status(a[1] if len(a) == 2 else None)
    if len(a) == 5 and a[0] == 'review':
        return cmd_review(*a[1:])
    if len(a) == 5 and a[0] == 'continue' and a[3].startswith('--anchor='):
        return cmd_continue(a[1], a[2], a[4], a[3].split('=', 1)[1])
    if len(a) == 2 and a[0] == 'check':
        return cmd_check(a[1])
    if a == ['dataset']:
        print(build_snapshot())
        return 0
    if len(a) == 2 and a[0] == 'supervise':
        supervise(a[1])
        return 0
    print(__doc__)
    return 2


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
