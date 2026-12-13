"""The deterministic incident report (stdlib, no LLM): always produced, shown when no LLM is configured or when the LLM
text fails the grounding check. It states only what the report input (report_input.build_bundle) holds, in the
sections grounding.SECTIONS, and cites the input's evidence ids as [ev:<id>] (decision:record for the decision's own facts).

narrative() writes the sections the narrator may also write (grounding.NARRATIVE). There Brain text is quoted as plain text
in one clause (grounding.plain with clause=True): nothing in it reads as a citation or as markup and every clause carries
its citation. The template is ODYS's own rendering of its records and is not held to the strict grounding check that an
LLM text must pass (it quotes the records' wording, lists included). tail() writes the sections that can carry advice
(grounding.TEMPLATE_ONLY), from ODYS's records only: what ODYS proposed and did, the governance verdict, the connector's
answer and what ODYS left unresolved. They are always the template's: compose() puts them after an accepted LLM narrative."""
import grounding
import report_input as ri


def text(s, one_sentence=False):
    """Bundle text for the report; one_sentence=True: for a cited clause (no clause boundary inside)."""
    return grounding.plain(s, clause=one_sentence)


def num(v):
    return repr(v) if isinstance(v, float) else str(v)


def cite(ids):
    ids = [i for i in ids or [] if i]
    return ' [%s]' % ', '.join('ev:%s' % i for i in dict.fromkeys(ids)) if ids else ''


def _leading(b):
    hs = b.get('hypotheses') or []
    return next((h for h in hs if h.get('status') == 'LEADING'), None)


def _summary(b, lead):
    d, inc = b['decision'], b.get('incident') or {}
    o = d.get('outcome') or {}
    sel = next((a for a in b.get('actions') or [] if a.get('status') == 'SELECTED'), None)
    out = ['The incident %s of episode %s reached the outcome %s%s at decision %s, trigger %s, data cutoff %s%s.' % (
        text(inc.get('incident_id'), True), text(b.get('episode_ref'), True), text(o.get('kind'), True),
        (' with the action %s %s' % (text(sel['kind'], True), text(sel['target'], True))) if sel else '', num(d.get('index')),
        text(d.get('trigger'), True), text(d.get('data_cutoff'), True), cite([ri.DECISION_ID]))]
    if lead:
        out.append('The leading hypothesis is that %s, with confidence %s, evidence grade %s%s.' % (
            text(lead['statement'], True), num(d['confidence']['value']), text(d['confidence'].get('evidence_grade'), True),
            cite(lead.get('supporting') or [ri.DECISION_ID])))
    else:
        out.append('No hypothesis was leading at this cutoff, and the confidence is %s, evidence grade %s%s.' % (
            num(d['confidence']['value']), text(d['confidence'].get('evidence_grade'), True), cite([ri.DECISION_ID])))
    if d.get('summary'):
        out.append('The Brain summarised it as %s%s.' % (text(d['summary'], True), cite([ri.DECISION_ID])))
    return ' '.join(out)


def _impact(b, lead):
    inc, eb = b.get('incident') or {}, b.get('explanation_bundle') or {}
    lines = ['- The incident was opened at %s%s.' % (text(inc.get('opened_at'), True),
                                                    cite(inc.get('trigger_evidence_ids') or [ri.DECISION_ID]))]
    if lead:
        lines.append('- The suspected component is %s, mechanism %s%s.' % (text(lead.get('component'), True),
                                                                          text(lead.get('mechanism'), True),
                                                                          cite(lead.get('supporting') or [ri.DECISION_ID])))
    for s in eb.get('top_signals') or []:
        lines.append('- The signal of weight %s is %s%s.' % (num(s.get('weight')), text(s.get('label'), True),
                                                            cite(s.get('evidence_ids') or [ri.DECISION_ID])))
    sel = next((a for a in b.get('actions') or [] if a.get('status') == 'SELECTED'), None)
    if sel and sel.get('blast_radius'):
        lines.append('- The blast radius of the selected action is %s services and %s pods%s.' % (
            num(sel['blast_radius'].get('services')), num(sel['blast_radius'].get('pods')), cite([ri.DECISION_ID])))
    return '\n'.join(lines)


def _timeline(b):
    d, inc, eb = b['decision'], b.get('incident') or {}, b.get('explanation_bundle') or {}
    ew, dr = eb.get('evidence_window') or {}, eb.get('deploy_risk') or {}
    rows = []

    dec = cite([ri.DECISION_ID])

    def add(at, what):
        if at:
            rows.append((ri.oc.ts_epoch(at), len(rows), '- %s %s' % (text(at, True), what)))
    add(ew.get('from'), 'the evidence window starts%s.' % dec)
    if dr.get('rollout_at'):
        add(dr['rollout_at'], 'rollout of %s, with the deploy risk %s%s.' % (text(dr.get('workload'), True), text(dr.get('level'), True),
                                                                              cite(dr.get('evidence_ids') or [ri.DECISION_ID])))
    add(ew.get('onset'), 'onset of the symptoms%s.' % dec)
    add(inc.get('opened_at'), 'the incident is opened%s.' % cite(inc.get('trigger_evidence_ids') or [ri.DECISION_ID]))
    add(d.get('data_cutoff'), 'data cutoff of decision %s%s.' % (num(d.get('index')), dec))
    add(d.get('decided_at'), 'decision %s, with the outcome %s%s.' % (num(d.get('index')), text((d.get('outcome') or {}).get('kind'), True), dec))
    for x in ((b.get('recovery') or {}).get('sequence') or {}).get('later_decisions') or []:
        add(x.get('data_cutoff'), 'data cutoff of the later decision %s, trigger %s, with the outcome %s%s.' % (
            num(x.get('index')), text(x.get('trigger'), True), text(x.get('outcome'), True), cite([ri.RECOVERY_ID])))
    return '\n'.join(r for _, _, r in sorted(rows))


def _root_cause(b, lead, fallback):
    fallback = fallback or [ri.DECISION_ID]
    d = b['decision']
    c = d['confidence']
    eb = b.get('explanation_bundle') or {}
    basis = (eb.get('confidence') or {}).get('basis')
    if not lead:
        return 'No hypothesis was leading at this cutoff, and the confidence is %s, evidence grade %s%s.' % (
            num(c['value']), text(c.get('evidence_grade'), True), cite(fallback))
    sup = lead.get('supporting') or fallback
    out = ['The leading hypothesis is that %s, mechanism %s at %s, with posterior %s%s.' % (
        text(lead['statement'], True), text(lead.get('mechanism'), True), text(lead.get('component'), True), num(lead.get('posterior')),
        cite(sup)),
        'The decision\'s confidence is %s, evidence grade %s%s%s.' % (num(c['value']), text(c.get('evidence_grade'), True),
                                                                   (', basis ' + text(basis, True)) if basis else '', cite(sup))]
    if lead.get('contradicting'):
        out.append('Contradicting evidence is recorded%s.' % cite(lead['contradicting']))
    lines = [' '.join(out)]
    for h in b.get('hypotheses') or []:
        if h is lead or not (h.get('supporting') or h.get('contradicting')):
            continue
        lines.append('- The hypothesis %s, %s, is %s with posterior %s%s.' % (
            text(h.get('id'), True), text(h.get('statement'), True), text(h.get('status'), True), num(h.get('posterior')),
            cite((h.get('supporting') or []) + (h.get('contradicting') or []))))
    return '\n'.join(lines)


def _evidence(b):
    lines = []
    for e in b.get('evidence') or []:
        lines.append('- %s: %s%s.' % (text(e.get('kind'), True), text(e.get('summary'), True), cite([e.get('id')])))
    for cl in (b['decision'].get('claims') or []):
        if cl.get('evidence_ids'):
            lines.append('- The Brain claims that %s%s.' % (text(cl.get('claim'), True), cite(cl.get('evidence_ids'))))
    return '\n'.join(lines)


def _actions(b):
    lines = []
    for a in b.get('actions') or []:
        why = ' (%s)' % text(a.get('rejection_reason'), True) if a.get('rejection_reason') else ''
        lines.append('- Candidate action %s on %s, status %s%s.' % (text(a.get('kind')), text(a.get('target')), text(a.get('status')), why))
    if not b.get('actions'):
        lines.append('- The decision named no candidate action.')
    for g in (b.get('explanation_bundle') or {}).get('gates') or []:
        lines.append('- Gate %s: %s; %s%s.' % (text(g.get('gate')), text(g.get('result')), text(g.get('reason'), True), cite(g.get('evidence_ids'))))
    eb = b.get('explanation_bundle') or {}
    ab = eb.get('action_basis') or {}
    if ab.get('basis'):
        lines.append('- Action basis: %s%s.' % (text(ab['basis']), ('; ' + text(ab['reason'], True)) if ab.get('reason') else ''))
    for st in (eb.get('authority') or {}).get('streams') or []:
        lines.append('- Model authority: %s (%s) at %s; models never trigger a HIGH action.' % (
            text(st.get('stream')), text(st.get('model_version')), text(st.get('level'))))
    mh = eb.get('model_health') or {}
    if 'counted' in mh:
        lines.append('- Models counted in the confidence: %s.' % num(mh.get('counted')))
    pol = b['decision'].get('policy') or {}
    if pol.get('result'):
        lines.append('- The Brain\'s policy check: %s%s.' % (text(pol['result']), ('; ' + text('; '.join(pol.get('reasons') or []), True)) if pol.get('reasons') else ''))
    g = b.get('governance')
    if g:
        act = g.get('action') or {}
        lines.append('- Governance verdict: %s (%s, mode %s)%s%s.' % (
            text(g.get('result')), text(g.get('disposition') or 'no disposition'), text(g.get('effective_mode')),
            (' on %s %s' % (text(act.get('kind')), text(act.get('target')))) if act else '', cite([ri.GOVERNANCE_ID])))
        for r in g.get('refusals') or []:
            lines.append('- Refused by %s: %s%s.' % (text(r.get('rule')), text(r.get('detail'), True), cite([ri.GOVERNANCE_ID])))
        if g.get('execution'):
            lines.append('- Execution: %s%s.' % (text(g['execution'], True), cite([ri.GOVERNANCE_ID])))
    else:
        lines.append('- No governance verdict was recorded for this decision.')
    lines += _live_actions(b)
    return '\n'.join(lines)


def _live_actions(b):
    """What the live loop did during the episode (the live record), from ODYS's own record: its executions and approvals."""
    live = b.get('live')
    if not live:
        return []
    c = cite([ri.LIVE_ID])
    out = ['- During the episode the live loop (mode %s) governed %s decisions%s.' % (text(live.get('mode')), num(live.get('decisions')), c)]
    for x in live.get('executions') or []:
        out.append('- Live action executed: %s on %s, outcome %s, from %s to %s%s.' % (
            text(x.get('action')), text(x.get('target')), text(x.get('outcome')), text(x.get('started_at')),
            text(x.get('finished_at')), c))
    if not live.get('executions'):
        out.append('- The live loop executed no action%s.' % c)
    for a in live.get('approvals') or []:
        out.append('- Live approval request opened at %s: %s%s%s.' % (
            text(a.get('requested_at')), text(a.get('answer')),
            (' at %s' % text(a.get('answered_at'))) if a.get('answered_at') else '', c))
    return out


def _recovery(b):
    eb, rec = b.get('explanation_bundle') or {}, b.get('recovery') or {}
    ee, vw = eb.get('expected_effect') or {}, eb.get('evaluation_window') or {}
    lines = []
    if ee.get('effect'):
        lines.append('- Expected effect: %s.' % text(ee['effect'], True))
    if vw.get('from'):
        lines.append('- Evaluation window %s to %s: %s.' % (text(vw.get('from')), text(vw.get('to')), text(vw.get('rule'), True)))
    c = rec.get('connector')
    if c:
        lines.append('- Connector answer: %s, final outcome %s, executed %s%s.' % (
            text(c.get('status')), text(c.get('final_outcome')), 'yes' if c.get('executed') else 'no', cite([ri.RECOVERY_ID])))
    elif rec.get('connector_record_untied'):
        lines.append('- A connector record exists but could not be tied to this request, so it is not used%s.' % cite([ri.RECOVERY_ID]))
    else:
        lines.append('- No connector answer was recorded: nothing was executed for this decision%s.' % cite([ri.RECOVERY_ID]))
    s = rec.get('sequence') or {}
    later = s.get('later_decisions') or []
    if later:
        lines.append('- The Brain reassessed at later cutoffs: %s%s.' % (
            '; '.join('decision %s %s' % (num(x.get('index')), text(x.get('outcome'))) for x in later), cite([ri.RECOVERY_ID])))
    lines.append('- The sequence ended with %s%s.' % (text(s.get('final_reason')), cite([ri.RECOVERY_ID])))
    live = b.get('live')
    if live:
        done = [x for x in live.get('executions') or [] if x.get('finished_at')]
        if done:
            lines.append('- The live action %s finished at %s; its recovery is measured over the 180 s after it%s.' % (
                text(done[-1].get('action')), text(done[-1].get('finished_at')), cite([ri.LIVE_ID])))
        lines.append('- The live loop ended with %s at %s%s.' % (text(live.get('ended_reason')), text(live.get('ended_at')),
                                                                 cite([ri.LIVE_ID])))
    lines.append('- A measured recovery is not proof that an action caused it; this report credits no action with it (the '
                 'evaluator alone decides that, under its credit rule).')
    return '\n'.join(lines)


def _open_questions(b, lead):
    eb = b.get('explanation_bundle') or {}
    out = []
    for h in b.get('hypotheses') or []:
        if h.get('status') == 'UNRESOLVED':
            out.append('- Hypothesis %s (%s) is unresolved.' % (text(h.get('id')), text(h.get('statement'), True)))
    if not lead:
        out.append('- No hypothesis was leading at this cutoff.')
    inv = b.get('investigation') or {}
    if inv.get('termination') and inv['termination'] != 'CONFIDENT':
        out.append('- The investigation ended with %s.' % text(inv['termination']))
    for g in eb.get('gates') or []:
        if g.get('result') in ('FAIL', 'ADVISORY', 'NOT_APPLICABLE'):
            out.append('- Gate %s is %s: %s.' % (text(g.get('gate')), text(g.get('result')), text(g.get('reason'), True)))
    mh = eb.get('model_health') or {}
    if mh.get('status') in ('NO_MODEL_EVIDENCE', 'ADVISORY', 'CONTRADICTS'):
        out.append('- Model health is %s: %s.' % (text(mh['status']), text(mh.get('reason'), True)))
    if (eb.get('deploy_risk') or {}).get('level') == 'UNOBSERVED':
        out.append('- The deploy risk is UNOBSERVED: %s.' % text(eb['deploy_risk'].get('reason'), True))
    if b.get('rejected_scores'):
        out.append('- %s model score record(s) were not admitted at this cutoff.' % num(b['rejected_scores']))
    if not b.get('governance'):
        out.append('- No governance verdict was recorded for this decision.')
    return '\n'.join(out) or '- None recorded by ODYS for this decision.'


def _md(body, sections):
    return '\n\n'.join('## %s\n\n%s' % (s, body[s]) for s in sections) + '\n'


def narrative(b):
    """The template's narrative (Markdown): the sections grounding.NARRATIVE, which an accepted LLM text replaces."""
    lead = _leading(b)
    fallback = (b.get('incident') or {}).get('trigger_evidence_ids') or [e['id'] for e in b.get('evidence') or []][:1]
    return _md({'Summary': _summary(b, lead), 'Impact': _impact(b, lead), 'Timeline': _timeline(b),
                'Likely root cause': _root_cause(b, lead, fallback), 'Evidence': _evidence(b)}, grounding.NARRATIVE)


def tail(b):
    """The sections grounding.TEMPLATE_ONLY (Markdown), from ODYS's records only: never written by the narrator."""
    return _md({'Actions taken and rejected': _actions(b), 'Recovery': _recovery(b), 'Open questions': _open_questions(b, _leading(b))},
               grounding.TEMPLATE_ONLY)


def compose(text, b):
    """The report shown: a narrative (the template's, or an LLM text that passed grounding.check) then the template's tail."""
    return text.rstrip('\n') + '\n\n' + tail(b)


def render(b):
    """The template report (Markdown) of one report input."""
    return compose(narrative(b), b)
