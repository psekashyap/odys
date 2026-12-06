"""The deterministic incident report (stdlib, no LLM): always produced, shown when no LLM is configured or when the LLM
text fails the grounding check. It states only what the report input (report_input.build_bundle) holds, in the
sections grounding.SECTIONS, and cites the input's evidence ids as [ev:<id>]. Brain text is quoted as plain text: brackets,
backticks and angle brackets in it are replaced, so nothing in it reads as a citation or as markup."""
import re

import grounding
import report_input as ri


def text(s, one_sentence=False):
    s = re.sub(r'\s+', ' ', str(s if s is not None else '')).strip()
    s = s.replace('[', '(').replace(']', ')').replace('`', "'").replace('<', '‹').replace('>', '›')
    s = re.sub(r'&(?=[A-Za-z#])', 'and ', s)
    if one_sentence:              # a cited sentence stays one sentence: inner sentence ends become semicolons
        s = re.sub(r'([.!?])\s+', '; ', s).rstrip('.!?')
    return s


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
    out = ['Incident %s of episode %s: decision %s (%s) at data cutoff %s reached the outcome %s%s.' % (
        text(inc.get('incident_id')), text(b.get('episode_ref')), num(d.get('index')), text(d.get('trigger')),
        text(d.get('data_cutoff')), text(o.get('kind')), (' with the action %s %s' % (text(sel['kind']), text(sel['target']))) if sel else '')]
    if lead:
        out.append('The leading hypothesis is that %s, with confidence %s (%s)%s.' % (
            text(lead['statement'], True), num(d['confidence']['value']), text(d['confidence'].get('evidence_grade')),
            cite(lead.get('supporting'))))
    else:
        out.append('No hypothesis was leading at this cutoff; the confidence is %s (%s).' % (
            num(d['confidence']['value']), text(d['confidence'].get('evidence_grade'))))
    if d.get('summary'):
        out.append('The Brain summarised it as: %s.' % text(d['summary'], True))
    return ' '.join(out)


def _impact(b, lead):
    inc, eb = b.get('incident') or {}, b.get('explanation_bundle') or {}
    lines = ['- The incident was opened at %s%s.' % (text(inc.get('opened_at')), cite(inc.get('trigger_evidence_ids')))]
    if lead:
        lines.append('- Suspected component: %s (%s)%s.' % (text(lead.get('component')), text(lead.get('mechanism')),
                                                            cite(lead.get('supporting'))))
    for s in eb.get('top_signals') or []:
        lines.append('- Signal: %s (weight %s)%s.' % (text(s.get('label'), True), num(s.get('weight')), cite(s.get('evidence_ids'))))
    sel = next((a for a in b.get('actions') or [] if a.get('status') == 'SELECTED'), None)
    if sel and sel.get('blast_radius'):
        lines.append('- The selected action would reach %s service(s) and %s pod(s).' % (
            num(sel['blast_radius'].get('services')), num(sel['blast_radius'].get('pods'))))
    return '\n'.join(lines)


def _timeline(b):
    d, inc, eb = b['decision'], b.get('incident') or {}, b.get('explanation_bundle') or {}
    ew, dr = eb.get('evidence_window') or {}, eb.get('deploy_risk') or {}
    rows = []

    def add(at, what):
        if at:
            rows.append((ri.oc.ts_epoch(at), len(rows), '- %s %s' % (text(at), what)))
    add(ew.get('from'), 'the evidence window starts.')
    if dr.get('rollout_at'):
        add(dr['rollout_at'], 'rollout of %s (deploy risk %s)%s.' % (text(dr.get('workload')), text(dr.get('level')), cite(dr.get('evidence_ids'))))
    add(ew.get('onset'), 'onset of the symptoms.')
    add(inc.get('opened_at'), 'the incident is opened%s.' % cite(inc.get('trigger_evidence_ids')))
    add(d.get('data_cutoff'), 'data cutoff of decision %s.' % num(d.get('index')))
    add(d.get('decided_at'), 'decision %s: %s.' % (num(d.get('index')), text((d.get('outcome') or {}).get('kind'))))
    for x in ((b.get('recovery') or {}).get('sequence') or {}).get('later_decisions') or []:
        add(x.get('data_cutoff'), 'data cutoff of the later decision %s (%s): %s%s.' % (
            num(x.get('index')), text(x.get('trigger')), text(x.get('outcome')), cite([ri.RECOVERY_ID])))
    return '\n'.join(r for _, _, r in sorted(rows))


def _root_cause(b, lead, fallback):
    d = b['decision']
    c = d['confidence']
    eb = b.get('explanation_bundle') or {}
    basis = (eb.get('confidence') or {}).get('basis')
    if not lead:
        return 'No hypothesis was leading at this cutoff; the confidence is %s (%s)%s.' % (
            num(c['value']), text(c.get('evidence_grade')), cite(fallback))
    sup = lead.get('supporting') or fallback
    out = ['The leading hypothesis is that %s (mechanism %s at %s), with posterior %s%s.' % (
        text(lead['statement'], True), text(lead.get('mechanism')), text(lead.get('component')), num(lead.get('posterior')), cite(sup)),
        'The decision\'s confidence is %s (%s%s)%s.' % (num(c['value']), text(c.get('evidence_grade')),
                                                       (', ' + text(basis)) if basis else '', cite(sup))]
    if lead.get('contradicting'):
        out.append('Contradicting evidence is recorded%s.' % cite(lead['contradicting']))
    lines = [' '.join(out)]
    for h in b.get('hypotheses') or []:
        if h is lead or not (h.get('supporting') or h.get('contradicting')):
            continue
        lines.append('- %s: %s; %s, posterior %s%s.' % (text(h.get('id')), text(h.get('statement'), True), text(h.get('status')),
                                                        num(h.get('posterior')), cite((h.get('supporting') or []) + (h.get('contradicting') or []))))
    return '\n'.join(lines)


def _evidence(b):
    lines = []
    for e in b.get('evidence') or []:
        lines.append('- %s: %s%s.' % (text(e.get('kind')), text(e.get('summary'), True), cite([e.get('id')])))
    for cl in (b['decision'].get('claims') or []):
        if cl.get('evidence_ids'):
            lines.append('- Claim: %s%s.' % (text(cl.get('claim'), True), cite(cl.get('evidence_ids'))))
    return '\n'.join(lines)


def _actions(b):
    lines = []
    for a in b.get('actions') or []:
        why = ' (%s)' % text(a.get('rejection_reason'), True) if a.get('rejection_reason') else ''
        lines.append('- %s %s: %s%s.' % (text(a.get('kind')), text(a.get('target')), text(a.get('status')), why))
    if not b.get('actions'):
        lines.append('- The decision named no candidate action.')
    for g in (b.get('explanation_bundle') or {}).get('gates') or []:
        lines.append('- Gate %s: %s; %s%s.' % (text(g.get('gate')), text(g.get('result')), text(g.get('reason'), True), cite(g.get('evidence_ids'))))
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
    return '\n'.join(lines)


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
    else:
        lines.append('- No connector answer was recorded: nothing was executed for this decision%s.' % cite([ri.RECOVERY_ID]))
    s = rec.get('sequence') or {}
    later = s.get('later_decisions') or []
    if later:
        lines.append('- The Brain reassessed at later cutoffs: %s%s.' % (
            '; '.join('decision %s %s' % (num(x.get('index')), text(x.get('outcome'))) for x in later), cite([ri.RECOVERY_ID])))
    lines.append('- The sequence ended with %s%s.' % (text(s.get('final_reason')), cite([ri.RECOVERY_ID])))
    lines.append('- A measured recovery is not proof that an action caused it; ODYS credits no action with it.')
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
        out.append('- Deploy risk is UNOBSERVED: %s.' % text(eb['deploy_risk'].get('reason'), True))
    if b.get('rejected_scores'):
        out.append('- %s model score record(s) were not admitted at this cutoff.' % num(b['rejected_scores']))
    if not b.get('governance'):
        out.append('- No governance verdict was recorded for this decision.')
    return '\n'.join(out) or '- None recorded by ODYS for this decision.'


def render(b):
    """The template report (Markdown) of one report input."""
    lead = _leading(b)
    fallback = (b.get('incident') or {}).get('trigger_evidence_ids') or [e['id'] for e in b.get('evidence') or []][:1]
    body = {'Summary': _summary(b, lead), 'Impact': _impact(b, lead), 'Timeline': _timeline(b),
            'Likely root cause': _root_cause(b, lead, fallback), 'Evidence': _evidence(b), 'Actions taken and rejected': _actions(b),
            'Recovery': _recovery(b), 'Open questions': _open_questions(b, lead)}
    return '\n\n'.join('## %s\n\n%s' % (s, body[s]) for s in grounding.SECTIONS) + '\n'
