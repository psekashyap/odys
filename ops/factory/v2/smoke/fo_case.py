"""FACTORY-V2 fault-only case driver: ONE driver for F05, F06, F07, F08 and F09 (family adapters, adapters.py) over the reviewed
f06_smoke executor (LiveRun: V2 flock, hash-chained ledger, STOP, timeouts, result and cleanup checks, release-pinned tools,
ledger-derived seeds, conformance table). f06_smoke.py is not edited: F06 runs through it unchanged (its build_plan, LiveRun and
authorization); every other family runs through a private instance of the same reviewed bytes (adapters.family_core). F01-F04
refuse with their authority / contract reason.

  fo_case.py plan      --family Fxx [--release R] [--domain D] [--dry-run]   derive seed + target (factory-target), write the plan
  fo_case.py preflight --plan DIR                                            read-only checks
  fo_case.py run       --dry-run (--plan DIR | --family Fxx ...)              print every command, env var and file of the case
  fo_case.py run       --live --authorization FILE --plan DIR                 (gated; never invoked by its author)
  fo_case.py stop      [--dry-run] [--reason TEXT]                           write ~/day9-ops/factory-v2/STOP
  fo_case.py import    --plan DIR [--store DIR] [--dry-run]                  V2-store measurement of the finished case

Family-specific steps on top of the reviewed F06 step list: the queue-admission step after Q01 (F07 K0-K7, F08 R0-R5): F's
contract-driven entry point (run_evaluator.py queue-admission, thresholds / windows from the frozen I4 contract; the V1
lr_queue_effect_evidence.py never runs): MISSING / REFUSED / error HALT = V2 STOP written; FAIL is recorded and the case is FAILED; the provider opt-in in
the Gate-A OPERATOR-GO (F07, F08, F09); the remediation expectation of the family (F05/F09 NOT_SUPPORTED; F07/F08 restart_workload,
refused in mode true until the restart review record is present); the guard floor derived for the world (refused when different;
F06 included). A dry run's preflight never execs into the kind nodes (docker).
"""
import argparse
import datetime
import inspect
import json
import os
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
if HERE not in sys.path:
    sys.path.insert(0, HERE)
import f06_smoke as core  # noqa: E402
import adapters  # noqa: E402

QUEUE_TIMEOUT_S = 900  # V1 arena_factory.queue_admission timeout


def dry_run_cmd(argv, timeout=60):
    """The dry run's read-only command runner: kubectl / systemctl reads run; docker (exec into the live kind nodes) never does."""
    if argv and argv[0] == 'docker':
        return 1, '', 'NOT RUN in a dry run (no docker exec into the kind nodes while V1 runs); checked by the live preflight'
    return core.sh(argv, timeout)


def live_class(mod, ad):
    """F06: the reviewed LiveRun itself (fo_case never runs it live: F06_LIVE_REFUSAL). Other families: the family module's
    (reviewed) LiveRun plus the queue-admission handler and the three handlers whose F06 specifics are literals."""
    if ad.code == 'F06':
        return mod.LiveRun

    class FoLiveRun(mod.LiveRun):
        HANDLERS = dict(mod.LiveRun.HANDLERS, **{'queue-admission': 'h_queue_admission', 'target-identity': 'h_target_identity'})
        M = mod

        def __init__(self, plan, *a, **kw):
            adapters.bind_plan_q01(mod, plan)   # the reviewed tools / preflight checks read the module pin: the contract's record
            mod.LiveRun.__init__(self, plan, *a, **kw)

        def h_gate_result(self, sid):
            """Reviewed h_gate_result with the family's provider kind (the reviewed one compares to the literal 'kubernetes')."""
            m, g, e, p = self.M, self.plan['episode']['gate_a_dir'], self.plan['episode'], self.plan
            why = []
            try:
                res = m.load(os.path.join(g, 'state', 'RESULT.json'))
                if not m.stage_complete(res):
                    why.append('Gate-A RESULT not complete: %r' % {k: res.get(k) for k in ('result', 'guard', 'namespace_present_after', 'aborted')})
                rpath = os.path.join(g, 'receipts', m.ACTUATOR + '.json')
                rc = m.load(rpath)
                b = rc.get('binding') or {}
                params = {x['name']: x['value'] for x in rc.get('params', [])}
                if rc.get('result') != 'QUALIFIED' or rc.get('actuator_id') != m.ACTUATOR or rc.get('target_ref') != 'target/' + e['gate_a_episode_id'] \
                        or rc.get('provider_kind') != ad.target_kind or params != p['params']:
                    why.append('receipt is not QUALIFIED for %s / target/%s / %s / %s' % (m.ACTUATOR, e['gate_a_episode_id'], ad.target_kind, p['params']))
                if (b.get('build') or {}).get('executable_sha256') != p['binaries']['arena-gate']['sha256'] or (b.get('build') or {}).get('vcs_revision') != p['revision'] \
                        or (b.get('build') or {}).get('vcs_modified') is not False or b.get('environment') != {'kube_context': m.KUBE_CONTEXT, 'cluster_uid': p['cluster']['cluster_uid']}:
                    why.append('receipt binding is not the V2 arena-gate %s at %s on cluster %s' % (p['binaries']['arena-gate']['sha256'][:12], p['revision'][:12], p['cluster']['cluster_uid']))
                why += m.guard_problems(g)
                self.ctx.update(receipt_sha=m.sha_file(rpath), attempt=rc.get('qualification_episode_id'), gate_result_sha=m.sha_file(os.path.join(g, 'state', 'RESULT.json')))
            except (OSError, ValueError, KeyError, TypeError) as ex:
                why.append('Gate-A evidence unreadable: %r' % ex)
            self.L.record('CHECK', sid, problems=why)
            if why:
                raise m.StepFailed('%s: %s' % (sid, '; '.join(why)))

        def h_episode_config(self, sid):
            """Reviewed h_episode_config without the F06 BAD-DEPLOY allowance, with the family step names and the guard-floor check."""
            m, p, e = self.M, self.plan, self.plan['episode']
            st = e['stage_dir']
            for d in [os.path.join(st, 'run')] + [os.path.join(st, 'run', x) for x in m.RUN_DIRS]:
                m.guard_write_path(d)
                os.mkdir(d, 0o700)
            receipt_sha = self.ctx['receipt_sha']
            lraw = m.enc(m.launch_config(p, receipt_sha=receipt_sha, attempt=self.ctx['attempt'], gate_result_sha=self.ctx['gate_result_sha']))
            self.write(sid, os.path.join(st, 'config', 'LAUNCH.json'), lraw)
            rc = m.episode_runner_config(p, m.sha_bytes(lraw), receipt_sha)
            if rc['experiment_env'].get(m.REMEDIATION_ENV) != 'true' or rc['experiment_env'].get('ARENA_FACTORY_V4_CONTEXT') != '':
                raise m.StepFailed('episode RUNNER.json does not carry %s=true with the production context cleared' % m.REMEDIATION_ENV)
            want = adapters.CATALOGUES['v2']['version'] if ad.catalogue == 'v2' else None
            if rc['experiment_env'].get(adapters.ENV_CATALOGUE) != want:
                raise m.StepFailed('episode RUNNER.json %s=%r is not the plan catalogue %r' % (adapters.ENV_CATALOGUE, rc['experiment_env'].get(adapters.ENV_CATALOGUE), want))
            bad = adapters.guard_floor_problems(p, (('episode config/RUNNER.json', rc),))
            if bad:
                raise m.StepFailed('%s: %s' % (sid, '; '.join(bad)))
            rraw = m.enc(rc)
            self.write(sid, os.path.join(st, 'config', 'RUNNER.json'), rraw)
            self.ctx['episode_rc_sha'] = m.sha_bytes(rraw)
            pre = 'V2-FO-%s-%s' % (ad.code, m.SLOT)
            go = dict(m.gate_a_go(p, self.auth_sha, self.auth['operator'], self.ctx['episode_rc_sha']), step=pre + '-EPISODE',
                      config_path=os.path.join(st, 'config', 'RUNNER.json'),
                      received_at=datetime.datetime.fromtimestamp(self.now(), datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ'),
                      scope=pre + '-EPISODE: one stage under the named V2 smoke authorization; never retried')
            self.write(sid, os.path.join(st, 'config', 'OPERATOR-GO.json'), m.enc(go))

        def h_q01(self, sid):
            """fo_case-owned Q01 (the reviewed f06_smoke h_q01 is not called: it runs quiescence-eval with a V1 record): cmd/quiescence-eval -contract
            <frozen I4> -contract-sha256 <its scientific sha> -tolerances <the contract's compiled record>. Fail closed, never a V1
            fallback: a release quiescence-eval without -contract (2244f550623d / 938618dea665), a contract or record that is not the plan pin, or
            a V1 record HALTS (V2 STOP written: Q01_CONTRACT_UNSUPPORTED_BY_RELEASE / Q01_CONTRACT_* / Q01_V1_RECORD_GOVERNING)."""
            m, p = self.M, self.plan
            why = adapters.contract_q01_problems(p)
            if why:
                msg = '%s: %s: evidence-integrity stop (HALT; no V1 Q01 fallback)' % (sid, '; '.join(why))
                self.L.record('Q01_REFUSED', sid, problems=why)
                self.failed.append(msg)
                self._write_v2_stop(msg)
                return
            qd = m.queues_declared(p['episode']['stage_dir'])
            if qd is None:
                self.failed.append('%s: -queues-declared undeterminable from the world artifact: Q01 not run' % sid)
                return
            out = os.path.join(p['episode']['evaluator_private'], 'q01', 'Q01-VERDICT.json')
            if self._check_tool(sid, adapters.contract_q01_argv(p, self.ctx['gate_a_end'], qd), out, fatal=False) != 0:
                return
            v = m.load(out)
            if v.get('outcome') != 'PASS':
                self.failed.append('%s: Q01 outcome %r (contract %s)' % (sid, v.get('outcome'), p['contract']['contract_id']))

        def h_target_identity(self, sid):
            """First-case acceptance (catalogue v2) on the sealed stage: no TARGET_REPLACED, one target pod across the effect window.
            Missing evidence FAILS the case (record-and-continue); a replaced target is INVALID and writes the V2 STOP. Never a retry."""
            why, rec, replaced = adapters.target_identity_problems(self.plan, ad.actuator)
            self.L.record('TARGET_IDENTITY', sid, problems=why, replaced=replaced, **rec)
            if replaced:  # B-1 delta review MINOR-2: TARGET_REPLACED under observe-only is an integrity event (M-3: INVALID)
                msg = '%s: INVALID: target replaced under observe-only catalogue v2 (integrity; M-3 INVALID / ClassPause): %s' % (sid, '; '.join(why))
                self.failed.append(msg)
                self._write_v2_stop(msg)
            elif why:
                self.failed.append('%s: %s' % (sid, '; '.join(why)))

        def h_queue_admission(self, sid):
            """F's contract-driven V2 queue admission on the sealed E2 stage (every threshold and window from the frozen I4 contract;
            the V1 lr_queue_effect_evidence.py never runs): exit 0 PASS continues; 1 FAIL is recorded (the case is FAILED, never
            imported); 2 MISSING, 3 REFUSED, any other exit, a timeout, unparseable output or a verdict / exit mismatch HALT: the case
            is FAILED and a V2 STOP is written so nothing else starts. An operator / V1 STOP stays a STOP."""
            m, p, e = self.M, self.plan, self.plan['episode']
            out = adapters.queue_admission_out(p)
            rc = None
            try:
                if not p.get('contract'):
                    raise ValueError('no frozen I4 contract in the plan')
                pin = m.read_bytes(os.path.join(e['evaluator_private'], 'external-dq', 'STAGE-SEAL.sha256')).decode().split()[0]
                argv = adapters.queue_admission_argv(p, pin)
                rc = self.run_proc(sid, argv, QUEUE_TIMEOUT_S, m.SHORT_TEARDOWN_S, stdout=out + '.stdout')
                doc = m.load(out)
            except m.StepFailed as ex:
                if not is_stop(str(ex)):
                    msg = '%s: queue admission %s ERROR (%s): evidence-integrity stop (HALT)' % (sid, p['queue_admission']['rules'], ex)
                    self.L.record('QUEUE_ADMISSION', sid, verdict='ERROR', rules={}, rc=rc, evidence=out, error=str(ex))
                    self.failed.append(msg)
                    self._write_v2_stop(msg)
                raise
            except (OSError, ValueError, IndexError) as ex:
                doc = {'verdict': 'ERROR', 'error': repr(ex)}
            want = adapters.QUEUE_ADMISSION_EXIT.get(rc, 'ERROR')
            if not isinstance(doc, dict) or doc.get('schema') != 'odys.factory.v2.queue-admission.v1' or doc.get('verdict') != want:
                doc = {'verdict': 'ERROR', 'rc': rc, 'detail': 'unparseable queue admission output or verdict %r != exit %r (%s)'
                       % ((doc or {}).get('verdict') if isinstance(doc, dict) else None, rc, want), 'error': (doc or {}).get('error') if isinstance(doc, dict) else None}
            statuses = {str(x.get('id')): x.get('status') for x in doc.get('rules') or [] if isinstance(x, dict)}
            self.L.record('QUEUE_ADMISSION', sid, verdict=doc.get('verdict'), rules=statuses, rc=rc, evidence=out,
                          contract_sha256=(p.get('contract') or {}).get('sha256'), reason=doc.get('reason') or doc.get('detail'))
            if doc.get('verdict') in adapters.QUEUE_HALT or doc.get('verdict') not in ('PASS', 'FAIL'):
                msg = '%s: queue admission %s %s (%s): evidence-integrity stop (HALT)' % (sid, p['queue_admission']['rules'], doc.get('verdict'),
                                                                                       doc.get('reason') or doc.get('detail') or 'no reason')
                self.failed.append(msg)
                self._write_v2_stop(msg)
            elif doc.get('verdict') == 'FAIL':
                self.failed.append('%s: queue admission %s FAIL (not PASS rules %s)' % (sid, p['queue_admission']['rules'],
                                                                                      sorted(k for k, v in statuses.items() if v not in ('PASS', 'NOT_APPLICABLE'))))
    FoLiveRun.__name__ = FoLiveRun.__qualname__ = 'FoLiveRun_' + ad.code
    return FoLiveRun


def is_stop(reason):
    """A StepFailed raised for a STOP (run_proc 'STEP: STOP: ...' / check_stop 'STOP: ...'), not for a timeout or a failure."""
    return reason.startswith('STOP:') or ': STOP: ' in reason


F06_LIVE_REFUSAL = ('F06 runs live only through the reviewed driver f06_smoke.py run --live (e6e9d8b, sha256 %s; its authorization pins '
                    'f06_smoke.py, not fo_case.py / adapters.py; review r1 MINOR-4)' % adapters.REVIEWED_CORE_SHA)


def preflight_for(mod, mem_floor_gib=core.MEM_FLOOR_GIB):
    return lambda pl, **kw: mod.preflight_checks(pl, mem_floor_gib=mem_floor_gib, **kw)


def live_gate(args, plan, plan_sha, preflight=None):
    """The adapter checks (guard floor of every RUNNER.json, restart review), then the reviewed live gate of the family module (F06:
    f06_smoke.live_gate itself; otherwise the same function whose verify_authorization is the reviewed one plus the fo-case pins)."""
    ad = adapters.for_plan(plan)
    if ad.code == 'F06':
        raise core.Refused(F06_LIVE_REFUSAL)
    mod = adapters.bind_plan_q01(ad.module(), plan)
    why = ad.live_problems(plan)
    if why:
        raise core.Refused('; '.join(why))
    return mod, ad, mod.live_gate(args, plan, plan_sha, preflight=preflight or preflight_for(mod, getattr(args, 'mem_floor_gib', core.MEM_FLOOR_GIB)))


def run_live(args, plan, plan_sha):
    """`run --live`: the gate, then the executor. Never invoked by its author."""
    mod, ad, (auth, auth_sha) = live_gate(args, plan, plan_sha)
    return live_class(mod, ad)(plan, plan_sha, auth, auth_sha, preflight=preflight_for(mod, args.mem_floor_gib)).execute()


def print_family(plan, out):
    w = out.write
    a = adapters.for_plan(plan)
    w('\n## FAMILY ADAPTER %s (%s / %s)\n' % (a.code, plan['actuator'], plan['family']))
    w('  executor: %s\n' % ('the reviewed f06_smoke.py module itself (build_plan, LiveRun, authorization), sha256 %s' % adapters.REVIEWED_CORE_SHA if a.code == 'F06'
                            else 'a private instance of the reviewed f06_smoke.py bytes (sha256 %s) with the family constants and wrapped builders; '
                                 'FoLiveRun_%s = its LiveRun + queue admission + h_gate_result/h_episode_config/h_q01' % (adapters.REVIEWED_CORE_SHA, a.code)))
    w('  release binding: V1 %s (template + Q01 record); V2 runtime + generator %s (world re-judged by the release factory-target)\n' % (a.binding, plan['revision']))
    w('  Q01 record: %s %s (%s; contract %s scientific %s; V1 reference %s, never governing)\n' % (
        plan['q01_tolerances']['path'], plan['q01_tolerances']['sha256'], a.q01()['short'], (plan.get('contract') or {}).get('path'),
        (plan.get('contract') or {}).get('scientific_sha256'), ((plan.get('v1_reference') or {}).get('q01') or {}).get('sha256')))
    w('  judge authority: %s %s\n' % (plan['judge_authority']['path'], plan['judge_authority']['sha256']))
    w('  template: %s%s\n' % (plan['template']['path'], (' (SHA256SUMS %s)' % plan['template']['sums_sha256']) if plan['template'].get('sums_sha256') else ''))
    t = plan['toolchain'][a.driver_key]
    w('  Gate-A driver: %s %s\n' % (t['source'], t['sha256']))
    w('  target: %s slot %r kind %s%s; params %s\n' % (plan['target']['service'], plan['target'].get('slot', ''), a.target_kind,
                                                   (' topic %s' % plan['target'].get('topic')) if plan['target'].get('topic') else '', json.dumps(plan['params'])))
    fl = plan.get('guard_floor') or a.guard_floor_of(plan)
    w('  guard floor: min_running_containers %d (%s; service_count %d MEASURED by factory-target + arena-traffic + arena-trace-sink; V1 template value %r; '
      'rule: lr-plan runtimeContainers / lr_image_preflight min_running_required; evidence %s)%s\n'
      % (fl['value'], fl['provenance'], fl['inputs']['service_count']['value'], fl['v1_template_value'], fl['evidence'],
         ' (F06: checked equal to the value the reviewed builder copies; a different value is refused)' if a.code == 'F06' else ' (applied to both RUNNER.json)'))
    po = plan.get('provider_opt_in')
    w('  provider opt-in: %s\n' % (('IMPLEMENTED_UNVERIFIED %s; Gate-A OPERATOR-GO provider_actuator=%s provider_qualify_operator=%s; QUAL-DRIVER '
                                   'provider_opt_in=true; the authorization must name provider_qualify_operator %s' % (po['actuator'], po['actuator'],
                                   po['qualify_operator'], po['qualify_operator'])) if po else 'none (not a provider actuator)'))
    rem = a.remediation
    w('  remediation (FACTORY_AUTO_REMEDIATION=true): %s\n' % (('%s executed, SUCCEEDED rc 0' % rem['action']) if rem['execute'] else
                                                              ('catalogue %s -> decision %s, outcome NO_ACTION expected' % (rem['action'], rem['reason']))))
    rc = plan.get('remediation_catalogue') or {'version': adapters.CATALOGUES['v1']['version'], 'digest': plan['remediation_catalogue_digest'],
                                                'checker': {'path': adapters.CATALOGUES['v1']['checker'][1], 'sha256': adapters.CATALOGUES['v1']['checker'][2]}}
    w('  remediation catalogue: %s digest %s; R-REM-1 checker %s %s; E2 env %s; Gate-A env %s\n' % (rc['version'], rc['digest'], rc['checker']['path'],
      rc['checker']['sha256'], json.dumps(rc.get('e2_env', {})), json.dumps(rc.get('gate_a_env', {}))))
    mb = rc.get('mode_true_basis')
    if mb:
        w('  mode true admitted for %s only under catalogue v2 (refused under v1), on (a) %s %s (first line %r) and (b) the adoption GO %s '
          '(%s, go %s, naming %s): %s; context only: %s\n' % (a.code, mb['required_review']['path'], mb['required_review']['sha256'], mb['required_review']['first_line'],
                                                              mb['adoption_go']['path'], mb['adoption_go']['schema'], mb['adoption_go']['go'], mb['adoption_go']['record'],
                                                              ('; '.join(mb['problems']) if mb['problems'] else 'present and valid'),
                                                              '; '.join('%s %s' % (x['path'], x['pinned_sha256'][:8]) for x in mb['context'])))
    qa = plan.get('queue_admission')
    w('  queue admission: %s\n' % (('%s contract-driven %s (evaluator %s; contract %s); HALT on %s' % (
        qa['rules'], qa['entry']['path'], qa['entry']['evaluator_sha256'], (plan.get('contract') or {}).get('sha256', '<NONE: blocker>'),
        '/'.join(qa['halt_on'])))
                                   if qa else 'NOT_APPLICABLE'))
    if plan.get('nf_diagplan'):
        w('  kafka topic from: %s (world bundle %s)\n' % (' '.join(plan['nf_diagplan']['argv']), plan['nf_diagplan']['world_bundle_sha256']))
    w('  seed grant: %s (one seed)\n' % plan['seed_record']['grant_id'])


def build(args):
    """--catalogue may only name the adapter's own catalogue (B-1 delta review MINOR-4), checked here for every family, so the
    adapter builds with its own and the keyword is passed only to a family build that takes it (C2: F06's reviewed path does not)."""
    ad = adapters.get(args.family)
    cat = getattr(args, 'catalogue', None)
    if cat not in (None, getattr(ad, 'catalogue', 'v1')):
        raise core.Refused('--catalogue %s is not the %s adapter\'s own catalogue %s' % (cat, ad.code, getattr(ad, 'catalogue', 'v1')))
    kw = {'catalogue': cat} if cat is not None and 'catalogue' in inspect.signature(ad.build).parameters else {}
    if getattr(args, 'contract', None) and 'contract' in inspect.signature(ad.build).parameters:
        kw['contract'] = args.contract
    return ad.build(release_root=os.path.join(core.RELEASE_ROOT, args.release), domain_path=args.domain, **kw)


def plan_from_args(args):
    if getattr(args, 'plan', None):
        return core.load_plan(args.plan) + (True,)
    if not getattr(args, 'family', None):
        raise core.Refused('--plan DIR or --family Fxx is required')
    built = build(args)
    return built['plan'], core.sha_bytes(core.plan_bytes(built['plan'])), False


def main(argv=None, out=sys.stdout):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest='cmd', required=True)
    for name in ('plan', 'preflight', 'run', 'import'):
        p = sub.add_parser(name)
        p.add_argument('--family', choices=sorted(adapters.ADAPTERS))
        p.add_argument('--plan')
        p.add_argument('--release', default=core.DEFAULT_RELEASE)
        p.add_argument('--domain', help='the ADOPTED v2-fo1 seed-domain record (without it: the candidate record; derive only, no claim)')
        p.add_argument('--dry-run', action='store_true')
        p.add_argument('--catalogue', choices=sorted(adapters.CATALOGUES), help='remediation catalogue (default: the family\'s; F07/F08 need v2)')
        p.add_argument('--contract', help='the frozen I4 experiment contract (F07/F08: the contract-driven queue admission reads it)')
        p.add_argument('--mem-floor-gib', type=int, default=core.MEM_FLOOR_GIB)
        if name == 'run':
            p.add_argument('--live', action='store_true')
            p.add_argument('--authorization')
        if name == 'import':
            p.add_argument('--store', default=core.V2_ROOT)
    s = sub.add_parser('stop')
    s.add_argument('--dry-run', action='store_true')
    s.add_argument('--reason')
    args = ap.parse_args(argv)
    try:
        if args.cmd == 'stop':
            core.stop(args, out)
            return 0
        if args.mem_floor_gib < core.MEM_FLOOR_GIB:
            raise core.Refused('--mem-floor-gib is configurable upward only (>= %d)' % core.MEM_FLOOR_GIB)
        if args.cmd == 'plan':
            if args.plan or not args.family:
                raise core.Refused('plan takes --family Fxx and derives its seed from the ledger; it takes no --plan')
            built = build(args)
            raw = core.plan_bytes(built['plan'])
            if args.dry_run or built['plan']['blockers']:
                out.write(('DRY RUN (plan not written, seed not claimed)' if args.dry_run else 'REFUSED (plan not written, seed not claimed: blockers)') + '\n')
                out.write(raw.decode())
                return 0 if args.dry_run else 3
            path = adapters.get(args.family).module().write_plan(built)
            out.write('plan %s sha256 %s (seed %d claimed for %s, grant %s)\n' % (path, core.sha_bytes(raw), built['plan']['seed'],
                                                                                built['plan']['seed_record']['case_id'], built['plan']['seed_record']['grant_id']))
            return 0
        if args.cmd == 'run' and args.live and args.dry_run:
            raise core.Refused('--live and --dry-run are exclusive')
        if args.cmd == 'run' and args.live and not args.plan:
            raise core.Refused('--live needs a written plan (--plan DIR), never an in-memory one')
        if args.cmd == 'run' and args.live and args.family == 'F06':
            raise core.Refused(F06_LIVE_REFUSAL)
        plan, plan_sha, written = plan_from_args(args)
        mod = adapters.bind_plan_q01(adapters.for_plan(plan).module(), plan)
        if args.cmd == 'preflight':
            res = preflight_for(mod, args.mem_floor_gib)(plan)
            for name, ok, detail in res:
                out.write('%-48s %s  %s\n' % (name, 'PASS' if ok else 'FAIL', detail))
            return 0 if all(r[1] for r in res) else 1
        if args.cmd == 'import':
            mod.import_smoke(plan, args.store, dry=args.dry_run, out=out)
            return 0
        if args.cmd == 'run':
            if not args.live:
                if not args.dry_run:
                    raise core.Refused('run needs --dry-run (or --live --authorization FILE --plan DIR)')
                mod.print_steps(plan, plan_sha, out, written)
                print_family(plan, out)
                out.write('\n## preflight now (read-only; docker exec into the kind nodes is not run in a dry run)\n')
                for name, ok, detail in preflight_for(mod, args.mem_floor_gib)(plan, run_cmd=dry_run_cmd):
                    out.write('  %-48s %s  %s\n' % (name, 'PASS' if ok else 'FAIL', detail))
                return 0
            rec = run_live(args, plan, plan_sha)
            out.write(json.dumps(rec, indent=1) + '\n')
            return 0 if rec['outcome'] == 'COMPLETE' else 1
    except core.Refused as e:
        out.write('REFUSED: %s\n' % e)
        return 3
    return 2


if __name__ == '__main__':
    sys.exit(main())
