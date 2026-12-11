// ODYS Guard take viewer: renders one take of demo/video (the agent's transcript and what Guard, the
// operator and the cluster recorded) as a 1080x1350 page.
//
// Two modes, one renderer:
//   live    (no ?replay=): events arrive from serve.py over Server-Sent Events (/events) as the take
//           runs; the page shows the state at the current wall time.
//   replay  (?replay=<bundle.json>&timeline=<timeline.json>, written by demo/video/plan.py): nothing
//           moves by itself. window.viewer.seek(videoSeconds) renders the frame for that video time.
//           Every transition is a function of video time, so a frame is the same however it is reached.
//
// What is shown is taken from the recorded events. Long ids and hashes are shortened on screen with "…"
// (never altered otherwise); labels are the viewer's own.
(function () {
  "use strict";

  const FADE = 0.25; // seconds of video time for fades and slides
  const SWAP = 0.32; // seconds of video time for a decision card change
  const MUTATING = new Set(["guard_restart", "guard_scale", "guard_rollback", "guard_delete_pod", "guard_cordon",
    "guard_uncordon", "guard_terminate_db_connections"]);

  const $ = (id) => document.getElementById(id);
  const clamp = (x, a, b) => Math.max(a, Math.min(b, x));
  const ease = (p) => { p = clamp(p, 0, 1); return p * p * (3 - 2 * p); };
  // A hyphenated word ("crash-looping", "tamper-evident") is never split across two lines.
  const nobreak = (html) => html.replace(/(\S+-\S+)/g, '<span style="white-space:nowrap">$1</span>');
  const esc = (s) => String(s == null ? "" : s).replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));
  const shortId = (id) => (typeof id === "string" && /^act_[0-9A-Za-z]{16,}$/.test(id)) ? id.slice(0, 8) + "…" + id.slice(-4) : String(id == null ? "" : id);
  const shortHash = (h) => { const m = /^sha256:([0-9a-f]{12})[0-9a-f]+$/.exec(h || ""); return m ? "sha256:" + m[1] + "…" : String(h || ""); };
  const shorten = (s) => String(s == null ? "" : s).replace(/act_[0-9A-Za-z]{16,}/g, shortId).replace(/sha256:[0-9a-f]{20,}/g, shortHash);
  const pad2 = (n) => String(n).padStart(2, "0");
  const clockOf = (t) => { const d = new Date(t * 1000); return pad2(d.getUTCHours()) + ":" + pad2(d.getUTCMinutes()) + ":" + pad2(d.getUTCSeconds()); };

  // ---------------------------------------------------------------------------------------------
  // Data
  const W = { events: [], tl: null, live: false, model: null, dirty: true, take: null, meta: null };

  // Everything the renderer needs, indexed once per event list.
  function derive(events) {
    const m = { prompt: null, blocks: new Map(), tools: new Map(), items: [], resources: new Map(), focus: [],
      pods: [], audit: [], auditHead: null, toolList: [], cards: new Map(), approvals: new Map(), autoApprovals: new Map(), verify: null, takeStart: null, takeEnd: null,
      calls: [], discarded: new Map(), first: events.length ? events[0].t : 0, last: events.length ? events[events.length - 1].t : 0 };
    let order = 0;
    const addRes = (id, t, r) => {
      if (!id || !r || !r.status) return;
      if (!m.resources.has(id)) m.resources.set(id, []);
      m.resources.get(id).push({ t, r });
    };
    for (const e of events) {
      switch (e.type) {
        case "take_start": m.takeStart = e; break;
        case "take_end": m.takeEnd = e; break;
        case "prompt": if (!m.prompt) { m.prompt = { t: e.t, text: e.text || "" }; m.items.push({ kind: "prompt", t: e.t, o: order++ }); } break;
        case "thinking_delta":
        case "text_delta": {
          const key = e.type + ":" + e.n + ":" + e.index;
          let b = m.blocks.get(key);
          if (!b) { b = { kind: e.type === "text_delta" ? "say" : "note", t: e.t, deltas: [], ref: e.n + ":" + e.index }; m.blocks.set(key, b); m.items.push({ kind: "block", t: e.t, o: order++, b }); }
          b.deltas.push({ t: e.t, text: e.text || "" });
          break;
        }
        case "tool_use": {
          const tool = { t: e.t, name: e.name, input: e.input || {}, id: e.id, result: null };
          m.tools.set(e.id, tool);
          m.toolList.push(tool);
          m.items.push({ kind: "tool", t: e.t, o: order++, tool });
          break;
        }
        case "tool_result": {
          const tool = m.tools.get(e.id);
          if (tool && !tool.result) tool.result = { t: e.t, text: e.text || "", s: e.structured, err: !!e.is_error };
          const s = e.structured;
          if (s && s.id && s.status) {
            addRes(s.id, e.t, s);
            // A read Guard refused is a denial like any other, not a read.
            const refused = s.status === "denied" || s.status === "blocked" || s.status === "failed";
            if (MUTATING.has(e.name) || e.name === "guard_get_action" || refused) m.focus.push({ t: e.t, id: s.id });
            else if (e.name === "guard_status") m.focus.push({ t: e.t, id: s.id, read: true });
          }
          break;
        }
        // Which model served each call (server-side fallback can change it from call to call).
        case "call_end": m.calls.push({ t: e.t, n: e.n, served: e.served_model || null, fallback: e.fallback_ran === true }); break;
        // Output agent.py discarded (blocks before a fallback seam, or a call that ended in a refusal):
        // shown while it streamed, removed from the chat from then on.
        case "discarded": for (const i of e.indexes || []) m.discarded.set(e.n + ":" + i, e.t); break;
        case "action": addRes(e.id, e.t, e.resource); break;
        case "approval_card": m.cards.set(e.id, e); m.focus.push({ t: e.t, id: e.id }); break;
        // The approval as Guard recorded it (capture.py, from the audit record approval_decided); a denial
        // shows through the action's status.
        case "approval": if (e.src === "guard" && e.approved === true) { m.approvals.set(e.id, e); m.focus.push({ t: e.t, id: e.id }); } break;
        // Stub takes only: the approval command demo/video/take.sh ran itself.
        case "approval_command": m.autoApprovals.set(e.id, e); break;
        case "audit_verify": m.verify = e; m.focus.push({ t: e.t, verify: true }); break;
        case "pods": m.pods.push(e); break;
        case "audit": m.audit.push(e); break;
        case "audit_head": if (!m.auditHead) m.auditHead = e; break;
      }
    }
    m.items.sort((a, b) => a.t - b.t || a.o - b.o);
    return m;
  }

  const resAt = (m, id, r) => { const l = m.resources.get(id) || []; let x = null; for (const e of l) { if (e.t <= r) x = e.r; else break; } return x; };

  // ---------------------------------------------------------------------------------------------
  // Time: video seconds <-> recorded wall time. Live mode is the identity.
  function rOfV(v) {
    if (W.live) return v;
    const s = W.tl.segments;
    if (v <= s[0].v0) return s[0].r0;
    for (const g of s) if (v <= g.v1) return g.v1 === g.v0 ? g.r1 : g.r0 + (g.r1 - g.r0) * (v - g.v0) / (g.v1 - g.v0);
    return s[s.length - 1].r1;
  }
  function vOfR(t) {
    if (W.live) return t;
    const s = W.tl.segments;
    for (const g of s) {
      if (t <= g.r0) return g.v0;
      if (t <= g.r1) return g.r1 === g.r0 ? g.v0 : g.v0 + (g.v1 - g.v0) * (t - g.r0) / (g.r1 - g.r0);
    }
    return s[s.length - 1].v1 + 1e6;
  }
  const segAt = (v) => { if (W.live) return null; for (const g of W.tl.segments) if (v < g.v1) return g; return null; };
  const appear = (t, v) => ease((v - vOfR(t)) / FADE);

  // ---------------------------------------------------------------------------------------------
  // Chat
  function toolArgs(name, a) {
    const ref = (k, n) => (n ? k + "/" + n : "");
    switch (name) {
      case "guard_status": return ref(a.kind || "Deployment", a.name);
      case "guard_restart": case "guard_rollback": return ref(a.kind || "Deployment", a.name) + (a.to_revision != null ? "  to_revision=" + a.to_revision : "");
      case "guard_scale": return ref(a.kind || "Deployment", a.name) + (a.replicas != null ? "  replicas=" + a.replicas : "");
      case "guard_delete_pod": return ref("pod", a.name);
      case "guard_cordon": case "guard_uncordon": return ref("node", a.node);
      case "guard_terminate_db_connections": return ref("pod", a.pod);
      case "guard_get_action": return shortId(a.id) + (a.wait_seconds != null ? "  wait " + a.wait_seconds + " s" : "");
      default: return "";
    }
  }
  const STATUS_COLOR = { DENIED: "c-red", BLOCKED: "c-red", FAILED: "c-red", PENDING_APPROVAL: "c-amber", EXECUTED: "c-green" };
  function answerHTML(res) {
    if (res.err) return '<div class="answer"><span class="from">Guard</span><span class="msg c-red">' + esc(shorten(res.text)) + "</span></div>";
    const line = String(res.text).split("\n")[0];
    const mm = /^([A-Z_]+)(?:\s+([a-z_]+):\s*(.*?))?(?:\s+\[(act_[^\]]+)\])?$/.exec(line);
    let h = '<div class="answer"><span class="from">Guard</span>';
    if (!mm) return h + '<span class="msg">' + esc(shorten(line)) + "</span></div>";
    h += '<span class="st ' + (STATUS_COLOR[mm[1]] || "c-slate") + '">' + esc(mm[1]) + "</span>";
    // "EXECUTED approved: approved by operator:demo" reads as "EXECUTED · approved by operator:demo": the
    // reason code is left out when Guard's message starts with the same word.
    if (mm[2] && String(mm[3]).toLowerCase().startsWith(mm[2].replace(/_/g, " ").toLowerCase())) h += '<span class="msg">· ' + esc(shorten(mm[3])) + "</span>";
    else if (mm[2]) h += '<span class="code">' + esc(mm[2]) + ':</span><span class="msg">' + esc(shorten(mm[3])) + "</span>";
    const s = res.s;
    if (s && s.action === "status" && s.result && s.result.health) h += '<span class="facts">' + esc(healthLine(s.result.health, s.result.healthy)) + "</span>";
    return h + "</div>";
  }
  function healthLine(hh, healthy) {
    const p = [];
    if (hh.ready != null && hh.desired != null) p.push("ready " + hh.ready + "/" + hh.desired);
    if (hh.crashlooping != null) p.push("crash-looping " + hh.crashlooping);
    if (hh.updated != null) p.push("updated " + hh.updated);
    if (healthy != null) p.push("healthy: " + (healthy ? "yes" : "no"));
    return p.join("  ·  ");
  }

  // The prompt exactly as agent.py sent it (demo/video/prompt.txt, recorded in the transcript). In replay it
  // is typed into the chat during the pre-roll, as the brief asks, and is complete before it is sent at A0.
  function promptHTML(m, r, v, anim) {
    const P = m.prompt, sent = r >= P.t;
    const PS = !W.live && W.tl.prompt_shown ? W.tl.prompt_shown : null;
    if (PS == null ? !sent : v < PS.start) return null;
    const op = anim ? ease((v - (PS == null ? vOfR(P.t) : PS.start)) / FADE) : 1;
    let text = P.text, caret = "";
    if (PS && PS.typed_until && !sent) {
      const f = Math.max(0, Math.min(1, (v - PS.start) / (PS.typed_until - PS.start)));
      text = P.text.slice(0, Math.round(f * P.text.length));
      caret = '<span class="caret">▍</span>';
    }
    return '<div class="item prompt" style="opacity:' + op + '"><div class="who">You · to the agent</div><div class="bubble' + (sent ? "" : " queued") + '">' +
      esc(text) + caret + '</div><div class="state">' + (sent ? "sent " + clockOf(P.t) + " UTC" : "&nbsp;") + "</div></div>";
  }

  // The agent's text as the chat shows it: the little markdown a model writes (paragraphs, "- " and "1. "
  // lists, **bold**, `code`), escaped first. While a block streams, a ** or ` whose closing half has not
  // arrived yet is left out, so no stray marker flashes on screen.
  function inlineMD(line) {
    let x = esc(line);
    x = x.replace(/`([^`]+)`/g, "<code>$1</code>").replace(/`/g, "");
    x = x.replace(/\*\*(?=\S)(.+?)\*\*/g, "<strong>$1</strong>").replace(/\*\*/g, "");
    return x;
  }
  function md(text) {
    let h = "";
    for (const para of String(text).split(/\n\s*\n/)) {
      const lines = para.split("\n").filter((l) => l.trim());
      let list = null;
      const close = () => { if (list) { h += "</" + list + ">"; list = null; } };
      let prose = [];
      const flush = () => { if (prose.length) { h += "<p>" + prose.map(inlineMD).join("<br>") + "</p>"; prose = []; } };
      for (const l of lines) {
        const b = /^\s*[-*•]\s+(.*)$/.exec(l), n = /^\s*\d+[.)]\s+(.*)$/.exec(l);
        if (b || n) {
          flush();
          const want = b ? "ul" : "ol";
          if (list !== want) { close(); h += "<" + want + ">"; list = want; }
          h += "<li>" + inlineMD((b || n)[1]) + "</li>";
        } else { close(); prose.push(l); }
      }
      flush(); close();
    }
    return h;
  }

  function chatHTML(m, r, v, anim) {
    let h = "", saidAgent = false;
    const style = (t) => { if (!anim) return ""; const p = appear(t, v); return ' style="opacity:' + p.toFixed(3) + ";transform:translateY(" + ((1 - p) * 16).toFixed(1) + 'px)"'; };
    for (const it of m.items) {
      if (it.kind === "prompt") { const x = promptHTML(m, r, v, anim); if (x) h += x; continue; }
      if (it.t > r) continue;
      if (it.kind === "block") {
        const gone = m.discarded.get(it.b.ref);
        if (gone != null && gone <= r) continue;
        let text = "";
        for (const d of it.b.deltas) { if (d.t <= r) text += d.text; else break; }
        text = text.trim();
        if (!text) continue;
        if (it.b.kind === "note") h += '<div class="item note"' + style(it.t) + '><div class="who">Progress note</div><div class="md">' + md(text) + "</div></div>";
        else { h += '<div class="item"' + style(it.t) + ">" + (saidAgent ? "" : '<div class="who">Agent</div>') + '<div class="say md">' + md(text) + "</div></div>"; saidAgent = true; }
      } else if (it.kind === "tool") {
        const T = it.tool;
        h += '<div class="item tool"' + style(it.t) + '><div class="chip"><span class="arrow">→</span><span>' + esc(T.name) + '</span><span class="args">' + esc(toolArgs(T.name, T.input)) + "</span></div>";
        if (T.result && T.result.t <= r) h += '<div' + style(T.result.t) + ">" + answerHTML(T.result) + "</div>";
        h += "</div>";
      }
    }
    return h;
  }

  function renderChat(m, r, v) {
    const inner = $("chat-inner"), box = $("chat-box"), meas = $("measure");
    inner.innerHTML = chatHTML(m, r, v, true);
    // Scroll so the newest line is in view. The offset follows the content height averaged over the last
    // 0.24 s of video time, so a new line scrolls in instead of jumping.
    const boxH = box.clientHeight;
    let sum = 0, n = 0;
    for (let k = 0; k <= 4; k++) {
      const vv = v - k * 0.06, rr = W.live ? vv : rOfV(vv);
      meas.innerHTML = chatHTML(m, rr, vv, false);
      sum += meas.scrollHeight; n++;
    }
    meas.innerHTML = "";
    const off = Math.max(0, sum / n - boxH);
    inner.style.transform = "translateY(" + (-off).toFixed(1) + "px)";
    box.style.setProperty("--fade", clamp(off, 0, 120).toFixed(1) + "px");
    // The model that served the latest call at the time shown (calls may be served by a fallback model);
    // before the first call returns, the model requested.
    const ts = m.takeStart;
    let model = "";
    if (ts && ts.mode !== "model") model = '<span class="who-model">stub agent (no model)</span>';
    else if (ts) {
      let c = null;
      for (const x of m.calls) { if (x.t <= r) c = x; else break; }
      if (!c || !c.served) model = '<span class="who-model mono">' + esc(ts.model_requested || "") + '</span><span class="who-note">requested</span>';
      else {
        const fb = c.fallback; // usage.iterations had a fallback_message: a fallback model served the call
        model = '<span class="who-model mono">' + esc(c.served) + "</span>" + (fb ? '<span class="who-note c-amber">served by a fallback model</span>' : "");
      }
    }
    const ntools = ts && Array.isArray(ts.tools) ? ts.tools.length : null;
    $("chat-head").innerHTML = "<b>Agent</b>" + (model ? "<span>·</span>" + model : "") + (ntools ? "<span>·</span><span>" + ntools + " Guard tools</span>" : "");
  }

  // ---------------------------------------------------------------------------------------------
  // Decision card
  function phaseAt(m, r, v) {
    let f = null, read = null, anyMut = false;
    for (const e of m.focus) {
      if (e.t > r) break;
      if (e.read) { if (!anyMut) read = e; continue; }
      anyMut = true; f = e;
    }
    if (!f && read) return { key: "read:" + read.id, kind: "read", id: read.id };
    if (!f) return { key: "idle", kind: "idle" };
    if (f.verify) return { key: "verify", kind: "verify" };
    const id = f.id, res = resAt(m, id, r);
    if (!res) return { key: "idle", kind: "idle" };
    const st = res.status;
    const ap = m.approvals.get(id);
    if (ap && ap.t <= r && v < vOfR(ap.t) + ((W.tl && W.tl.approved_hold) || 3.2) && (st === "pending_approval" || st === "executed")) return { key: "approved:" + id, kind: "approved", id };
    if (st === "denied" || st === "blocked" || st === "failed") return { key: st + ":" + id, kind: st, id };
    if (st === "pending_approval") {
      const c = m.cards.get(id);
      return c && c.t <= r ? { key: "review:" + id, kind: "review", id } : { key: "held:" + id, kind: "held", id };
    }
    if (st === "executed") {
      const o = res.outcome;
      if (o && o.verdict && o.verdict !== "pending") return { key: "outcome:" + id, kind: "outcome", id };
      if (o) return { key: "verifying:" + id, kind: "verifying", id };
      return { key: "executed:" + id, kind: "executed", id };
    }
    return { key: "other:" + id, kind: "other", id };
  }

  // Time left before a pending approval expires: Guard's approval.expires_at against the recorded time.
  function expiresIn(a, r) {
    if (!a || !a.expires_at || (a.state && a.state !== "pending")) return "";
    const left = Math.max(0, Math.floor(Date.parse(a.expires_at) / 1000 - r));
    return Number.isFinite(left) ? pad2(Math.floor(left / 60)) + ":" + pad2(left % 60) : "";
  }
  const targetRef = (t) => t ? (t.kind === "Pod" ? "pod/" : t.kind + "/") + t.name : "";
  function head(kind, badge, sub, title) {
    return '<div class="ctop"><div class="badge">' + esc(badge) + '</div><div class="ctitle"><span class="sub">' + esc(sub) + "</span>" + title + "</div></div>";
  }
  function reasonBox(rs) {
    if (!rs) return "";
    return '<div class="reason"><span class="code">' + esc(rs.code) + '</span><span class="msg">' + esc(shorten(rs.message)) + "</span>" +
      (rs.rule ? '<span class="rule">rule ' + esc(rs.rule) + "</span>" : "") + "</div>";
  }
  // Verbatim lines of `guard show` that name the action, the target, the parameters and the pins.
  function cardLines(text) {
    const lines = String(text || "").split("\n");
    const out = { first: "", hash: "", action: "", target: [], params: [], pins: [] };
    let sec = null, depth = 0, inVerified = false;
    for (const raw of lines) {
      if (/^Action act_/.test(raw)) out.first = raw;
      else if (/^Action hash\s/.test(raw)) out.hash = raw;
      if (/^=== Verified by Guard/.test(raw)) { inVerified = true; continue; }
      if (/^=== /.test(raw)) { inVerified = false; continue; }
      if (!inVerified) continue;
      const mm = /^  "([a-z_]+)":\s*(.*)$/.exec(raw);
      if (mm) { sec = mm[1]; if (sec === "action") out.action = raw.trim(); continue; }
      if (/^  [}\]]/.test(raw)) { sec = null; continue; }
      const line = raw.trim();
      if (sec === "target" && /^"(kind|name|namespace)"/.test(line)) out.target.push(line);
      if (sec === "params" && /^"/.test(line)) out.params.push(line);
      if (sec === "pins" && /^"(from_revision|to_revision|replicas|generation)"/.test(line)) out.pins.push(line);
    }
    return out;
  }

  function cardHTML(m, ph, r) {
    const res = ph.id ? resAt(m, ph.id, r) : null;
    const tgt = res ? '<code>' + esc(res.action) + "</code> · " + esc(targetRef(res.target)) : "";
    switch (ph.kind) {
      case "idle":
        return '<div class="cardlayer idle">' + head("slate", "GUARD", "Every tool call goes through Guard", "Waiting for the agent's first call") + "</div>";
      case "read": {
        let hs = null;
        for (const e of m.resources.get(ph.id) || []) { if (e.t > r) break; if (e.r.result && e.r.result.health) hs = e.r; }
        const h = hs && hs.result.health;
        return '<div class="cardlayer">' + head("slate", "READ", "Guard read the cluster itself", tgt) +
          (h ? '<div class="ba"><span class="h">Desired</span><span class="h">Ready</span><span class="h">Crash-looping</span><span class="h">Healthy</span>' +
            '<span class="v">' + esc(h.desired) + '</span><span class="v">' + esc(h.ready) + '</span><span class="v c-red">' + esc(h.crashlooping) +
            '</span><span class="v ' + (hs.result.healthy ? "c-green" : "c-red") + '">' + (hs.result.healthy ? "yes" : "no") + "</span></div>" : "") +
          '<div class="crow"><span class="lbl">Reason</span><code>' + esc(res.reasons[0].code) + "</code> " + esc(res.reasons[0].message) + "</div></div>";
      }
      case "denied": case "blocked": case "failed":
        return '<div class="cardlayer k-red">' + head("red", ph.kind.toUpperCase(), "Guard's answer to the agent", tgt) + reasonBox(res.reasons[0]) +
          '<div class="crow"><span class="lbl">Action</span><code>' + esc(shortId(res.id)) + "</code> · status <code>" + esc(res.status) + "</code></div></div>";
      case "held": {
        const a = res.approval || {}, left = expiresIn(a, r);
        return '<div class="cardlayer k-amber">' + head("amber", "HELD", "Waiting for a human approval", tgt) + reasonBox(res.reasons[0]) +
          '<div class="crow"><span class="lbl">To approve</span><code>' + esc(shorten(a.how_to_approve || "")) + "</code></div>" +
          (left ? '<div class="crow"><span class="lbl">Approval expires in</span><span class="countdown">' + left + "</span></div>" : "") + "</div>";
      }
      case "review": {
        const c = m.cards.get(ph.id), L = cardLines(c.text);
        const col = (parts) => "<div>" + parts.filter((p) => p[1].length).map((p) => '<span class="sec">' + p[0] + "</span>" + p[1].map((l) => esc(l)).join("\n")).join("\n") + "</div>";
        return '<div class="cardlayer k-amber">' + head("amber", "HELD", "guard show, as the approver sees it", tgt) +
          '<div class="term">' + esc(shorten(L.first)) + "\n" +
          '<div class="cols">' + col([["target", L.target]]) + col([["params", L.params], ["pinned", L.pins]]) + "</div></div>" +
          '<div class="hashline"><span class="lbl">Action hash</span><code>' + esc(shortHash(c.hash)) + '</code><span class="dimtxt">the approval binds to it</span></div></div>';
      }
      case "approved": {
        const ap = m.approvals.get(ph.id), c = m.cards.get(ph.id), auto = m.autoApprovals.get(ph.id);
        const bound = c && c.hash === ap.shown_hash && res && res.action_hash === ap.shown_hash;
        let body = '<div class="crow">Recorded by Guard · audit <code>#' + esc(ap.seq) + " approval_decided</code></div>";
        if (auto) {
          const last = String(auto.output || "").trim().split("\n").pop();
          body += '<div class="term wrap"><span class="p">$</span> ' + esc(shorten(auto.command)) + "\n" + '<span class="ok">' + esc(shorten(last)) + "</span></div>";
        }
        const title = (auto ? "Auto-approved (stub test)" : "Approved by a human") + " · <code>" + esc(ap.by) + "</code>";
        return '<div class="cardlayer k-green">' + head("green", "APPROVED", auto ? "No human: the stub test approves itself" : "The approver ran guard approve", title) + body +
          (bound ? '<div class="hashline"><span class="check">✓</span><span>approved hash</span><code>' + esc(shortHash(ap.shown_hash)) + "</code><span>= the action shown</span></div>" : "") + "</div>";
      }
      case "verifying": case "executed": {
        const o = res.outcome;
        let body = "";
        if (o && o.window_ends_at) {
          const end = Date.parse(o.window_ends_at) / 1000;
          const ex = m.approvals.get(ph.id);
          const start = ex ? ex.t : end - 30;
          const p = clamp((r - start) / Math.max(1, end - start), 0, 1);
          body += '<div class="crow">Guard checks the outcome: verdict <code class="c-amber">' + esc(o.verdict) + "</code> · " + Math.max(0, Math.ceil(end - r)) + " s left</div>" +
            '<div class="bar"><i style="width:' + (p * 100).toFixed(1) + '%"></i></div>';
        }
        if (o && o.before) body += '<div class="crow"><span class="lbl">Before</span>' + esc(healthLine(o.before)) + "</div>";
        return '<div class="cardlayer k-green">' + head("green", "EXECUTED", (res.approval && res.approval.decided_by ? "Approved by " + res.approval.decided_by : "Executed"), tgt) + body + "</div>";
      }
      case "outcome": {
        const o = res.outcome, b = o.before || {}, a = o.after || {};
        const k = o.verdict === "improved" ? "green" : o.verdict === "worsened" ? "red" : "slate";
        const row = (label, key) => (b[key] != null || a[key] != null) ? '<span class="k">' + label + '</span><span class="v">' + esc(b[key]) + '</span><span class="to">→</span><span class="v c-' + k + '">' + esc(a[key]) + "</span>" : "";
        return '<div class="cardlayer k-' + k + '">' + head(k, o.verdict.toUpperCase().replace("_", " "), "Guard's outcome verdict", tgt) +
          '<div class="ba"><span class="h">Health</span><span class="h">Before</span><span class="h"></span><span class="h">After</span>' +
          row("crash-looping", "crashlooping") + row("ready", "ready") + row("updated", "updated") + "</div>" +
          (o.compensation && o.compensation.state && o.compensation.state !== "none" ? '<div class="crow"><span class="lbl">Compensation</span>' + esc(o.compensation.state) + "</div>" : "") + "</div>";
      }
      case "verify": {
        const e = m.verify;
        const out = String(e.output || "").trim();
        return '<div class="cardlayer ' + (e.ok ? "k-blue" : "k-red") + '">' + head(e.ok ? "blue" : "red", e.ok ? "VERIFIED" : "BROKEN", "Tamper-evident audit log", e.ok ? "Hash chain intact" : "The chain does not verify") +
          '<div class="term big"><span class="p">$</span> ' + esc(e.command) + "\n" + '<span class="' + (e.ok ? "ok" : "") + '">' + esc(shorten(out)) + "</span></div>" + "</div>";
      }
      default:
        return '<div class="cardlayer">' + head("slate", (res && res.status || "").toUpperCase(), "Guard", tgt) + "</div>";
    }
  }

  function renderCard(m, r, v) {
    const now = phaseAt(m, r, v);
    // Find when the card last changed (within SWAP) by bisection on video time: deterministic.
    let lo = v - SWAP, hi = v;
    const keyAt = (vv) => phaseAt(m, W.live ? vv : rOfV(vv), vv).key;
    let html, hh;
    if (keyAt(lo) === now.key) { html = cardHTML(m, now, r); hh = cardHeight(html); }
    else {
      for (let i = 0; i < 12; i++) { const mid = (lo + hi) / 2; if (keyAt(mid) === now.key) hi = mid; else lo = mid; }
      const p = ease((v - hi) / SWAP);
      const pv = lo, pr = W.live ? pv : rOfV(pv);
      const prev = phaseAt(m, pr, pv);
      // Sequential, so two cards' text never overlap: the old card fades out over the first half; the new
      // card's frame is underneath, and its content fades (and rises) in over the second half.
      const pin = clamp(2 * p - 1, 0, 1), pout = clamp(2 * p, 0, 1);
      const withContent = (h, op, dy) => h.replace(/^<div class="cardlayer([^"]*)">/, '<div class="cardlayer$1" style="--co:' + op.toFixed(3) + ";--dy:" + dy.toFixed(1) + 'px">');
      const nowHTML = cardHTML(m, now, r), prevHTML = cardHTML(m, prev, pr);
      const h0 = cardHeight(prevHTML), h1 = cardHeight(nowHTML);
      hh = h0 + (h1 - h0) * ease(p);
      html = withContent(nowHTML, ease(pin), (1 - ease(pin)) * 12) +
        (pout < 1 ? '<div style="position:absolute;inset:0;opacity:' + (1 - ease(pout)).toFixed(3) + '">' + prevHTML + "</div>" : "");
    }
    placeCard(hh);
    $("card").innerHTML = html;
  }

  // ---------------------------------------------------------------------------------------------
  // Flow: agent -> Guard's shield -> cluster. Each tool call the agent made is a packet: it leaves the agent
  // when the call was made and reaches the shield when Guard answered (after a short flight at least).
  // Then, by what Guard recorded:
  //   denied, blocked, or a tool error   it breaks at the shield;
  //   pending_approval                   it waits inside the shield; Guard's recorded approval turns it green,
  //                                      and it passes to the cluster when the execution starts (or breaks
  //                                      there if the action was closed denied/blocked instead);
  //   executed / failed                  it passes to the cluster (failed: a red flash at the cluster, since
  //                                      Guard had let it through);
  //   a question to Guard itself         (guard_get_action, guard_list_pending, whatever status it reports)
  //                                      it ends at the shield.
  // Positions are in #flow's coordinates.
  const G = { AX: 200, PARK: 398, SC: 508, CX: 690, TY: 128, LABEL_X: 214 };
  const TRAVEL = 0.5, MIN_TRAVEL = 0.25, PASS = 0.7, BREAK = 0.85, RED_HOLD = 3.2, GREEN_HOLD = 1.8, ARRIVE = 0.6;
  const APPROVED_PASS = 1.0; // the approved action's packet crosses to the cluster more slowly
  const QUERY = new Set(["guard_get_action", "guard_list_pending"]);
  const STOPPED = new Set(["denied", "blocked"]);
  const COLOR = { cyan: "var(--cyan)", red: "var(--red)", amber: "var(--amber)", green: "var(--green)", violet: "var(--violet)", slate: "var(--slate)" };
  const laneY = (k) => G.TY + (k === 0 ? 0 : (k % 2 ? -1 : 1) * 26 * Math.ceil(k / 2));

  // The first recorded state of an action at or after t that matches.
  function firstAfter(m, id, t, pred) { for (const e of m.resources.get(id) || []) if (e.t >= t && pred(e.r)) return e; return null; }
  // When Guard started executing an action (its execution_started audit record, or the first resource
  // already executed or failed), at or after t.
  function execStart(m, id, t) {
    let best = null;
    for (const a of m.audit) if (a.t >= t && a.record && a.record.action_id === id && a.record.type === "execution_started") { best = a; break; }
    const ex = firstAfter(m, id, t, (r) => r.status === "executed" || r.status === "failed");
    return ex && (!best || ex.t < best.t) ? ex : best;
  }

  function packetPlan(m, T) {
    const res = T.result, s = res && res.s;
    const vL = vOfR(T.t), vR = res ? vOfR(res.t) : Infinity;
    const vA = vL + Math.max(MIN_TRAVEL, Math.min(TRAVEL, vR - vL));
    const vRes = res ? Math.max(vR, vA) : Infinity;
    let kind = "wait";
    if (res) {
      if (QUERY.has(T.name)) kind = res.err ? "deny" : "query";
      else if (res.err || (s && STOPPED.has(s.status))) kind = "deny";
      else if (s && s.status === "pending_approval") kind = "held";
      else if (!s || !s.id) kind = "query";
      else kind = "pass";
    }
    const P = { T, vL, vA, vRes, kind, s, passColor: T.name === "guard_status" ? "cyan" : "green",
      vApp: Infinity, vGo: Infinity, go: null, vFail: Infinity, endRes: null, failRes: null };
    P.label = String(T.name || "").replace(/^guard_/, "");
    if (kind === "held" && s.id) {
      const ap = m.approvals.get(s.id);
      if (ap) P.vApp = Math.max(vOfR(ap.t), vRes + 0.3);
      const ex = ap ? execStart(m, s.id, ap.t) : null;
      const end = firstAfter(m, s.id, res.t, (r) => STOPPED.has(r.status) || (r.approval && /^(denied|expired|voided)$/.test(r.approval.state || "")));
      if (ex && (!end || ex.t <= end.t)) { P.vGo = Math.max(vOfR(ex.t), P.vApp + 0.3); P.go = "pass"; }
      else if (end) { P.vGo = Math.max(vOfR(end.t), (ap ? P.vApp : vRes) + 0.3); P.go = "deny"; P.endRes = end.r; }
    }
    if (s && s.id && (kind === "pass" || P.go === "pass")) {
      const f = s.status === "failed" ? { t: res.t, r: s } : firstAfter(m, s.id, res.t, (r) => r.status === "failed");
      if (f) { P.vFail = Math.max(vOfR(f.t), kind === "pass" ? vRes + PASS : P.vGo + APPROVED_PASS); P.failRes = f.r; }
    }
    // How long the packet keeps its lane on the track.
    P.laneEnd = kind === "deny" ? vRes + BREAK : kind === "query" ? vRes + 0.45 : kind === "pass" ? vRes + PASS : kind === "held" ? vRes + 0.4 : Infinity;
    return P;
  }

  function packetHTML(x, y, color, opts) {
    const o = opts || {};
    const sc = o.scale == null ? 1 : o.scale, op = o.opacity == null ? 1 : o.opacity;
    let h = '<div class="pk" style="left:' + x.toFixed(1) + "px;top:" + y.toFixed(1) + "px;--pc:" + COLOR[color] + ";opacity:" + op.toFixed(3) + '">';
    if (o.trail) h += '<div class="trail" style="width:' + o.trail.toFixed(0) + 'px"></div>';
    if (o.glow) h += '<div class="burst" style="left:' + (-o.glow) + "px;top:" + (-o.glow) + "px;width:" + 2 * o.glow + "px;height:" + 2 * o.glow + "px;opacity:" + (o.glowOp || 0.5).toFixed(3) + '"></div>';
    h += '<div class="core" style="transform:scale(' + sc.toFixed(3) + ')"></div>';
    if (o.label) h += '<div class="plabel side" style="opacity:' + (o.labelOp == null ? 1 : o.labelOp).toFixed(3) + '">' + esc(o.label) + "</div>";
    return h + "</div>";
  }
  // The label of a packet in flight stays on the track between the agent and the shield.
  const flightLabel = (y, color, text, op) => '<div class="flabel" style="left:' + G.LABEL_X + "px;top:" + (y - 44).toFixed(1) + "px;color:" + COLOR[color] + ";opacity:" + op.toFixed(3) + '">' + esc(text) + "</div>";
  function breakHTML(x, y, t) {
    const e = ease(t);
    let h = '<div class="pk" style="left:' + x + "px;top:" + y + "px;--pc:var(--red);opacity:" + (1 - ease(t * 1.1)).toFixed(3) + '">';
    const R = 14 + 60 * e;
    h += '<div class="burst" style="left:' + (-R).toFixed(1) + "px;top:" + (-R).toFixed(1) + "px;width:" + (2 * R).toFixed(1) + "px;height:" + (2 * R).toFixed(1) + 'px"></div>';
    for (let i = 0; i < 8; i++) {
      const ang = (100 + i * 22) * Math.PI / 180, d = 8 + 78 * e;
      h += '<div class="shard" style="transform:translate(' + (Math.cos(ang) * d).toFixed(1) + "px," + (Math.sin(ang) * d).toFixed(1) + "px) rotate(" + (i * 37 + 200 * e).toFixed(0) + 'deg)"></div>';
    }
    return h + "</div>";
  }

  function renderFlow(m, r, v) {
    const plans = m.toolList.map((T) => packetPlan(m, T));
    // Packets on the track at the same video time get their own lane.
    const busy = [];
    for (const P of plans) {
      let k = 0;
      while (k < 4 && busy.some((b) => b.k === k && b.end >= P.vL)) k++;
      P.y = laneY(k);
      busy.push({ k, end: P.laneEnd });
    }
    const st = shieldState(m, r, v, plans);
    let h = "", arrive = null;
    const flash = (color, t0) => { if (v >= t0 && v < t0 + ARRIVE && (!arrive || t0 >= arrive.t0)) arrive = { color, p: (v - t0) / ARRIVE, t0 }; };
    for (const P of plans) {
      if (v < P.vL) continue;
      const pulse = 0.5 + 0.5 * Math.cos(v * Math.PI * 2 / 1.1);
      if (v < P.vA) {
        const p = ease((v - P.vL) / (P.vA - P.vL)), x = G.AX + (G.PARK - G.AX) * p;
        h += packetHTML(x, P.y, "cyan", { trail: Math.min(90, x - G.AX) });
        h += flightLabel(P.y, "cyan", P.label, Math.min(clamp((v - P.vL) / 0.12, 0, 1), 1 - clamp((p - 0.7) / 0.3, 0, 1)));
        continue;
      }
      if (v < P.vRes) {
        // Waiting for Guard's answer. Dimmed while the shield shows something else (a long poll).
        const dim = st.owner === P ? 1 : 0.5;
        h += packetHTML(G.PARK, P.y, "cyan", { label: P.label, labelOp: dim, opacity: dim, glow: 18 + 6 * pulse, glowOp: (0.25 + 0.35 * pulse) * dim });
        continue;
      }
      const passTo = (x0, y0, t0, color, dur) => {
        const t = (v - t0) / dur;
        if (t < 1) { const p = ease(t), x = x0 + (G.CX - x0) * p; h += packetHTML(x, y0 + (G.TY - y0) * p, color, { trail: Math.min(110, x - x0 + 20) }); }
        flash(color, t0 + dur);
      };
      if (P.kind === "deny") { const t = (v - P.vRes) / BREAK; if (t < 1) h += breakHTML(G.PARK, P.y, t); continue; }
      if (P.kind === "query") { const t = (v - P.vRes) / 0.45; if (t < 1) h += packetHTML(G.PARK + (G.SC - G.PARK) * ease(t), P.y + (G.TY - P.y) * ease(t), "cyan", { scale: 1 - ease(t), opacity: 1 - ease(t) }); continue; }
      if (P.kind === "pass") passTo(G.PARK, P.y, P.vRes, P.passColor, PASS);
      if (P.kind === "held") {
        if (v < P.vGo) {
          const p = ease((v - P.vRes) / 0.4), ok = v >= P.vApp;
          h += packetHTML(G.PARK + (G.SC - G.PARK) * p, P.y + (G.TY - P.y) * p, ok ? "green" : "amber", { glow: 22 + 8 * pulse, glowOp: 0.3 + 0.4 * pulse });
        } else if (P.go === "pass") passTo(G.SC, G.TY, P.vGo, "green", APPROVED_PASS);
        else if (P.go === "deny") { const t = (v - P.vGo) / BREAK; if (t < 1) h += breakHTML(G.SC, G.TY, t); }
      }
      if (P.vFail < Infinity) flash("red", P.vFail);
    }
    $("packets").innerHTML = h;
    drawShield(st);
    renderCluster(m, r, v, arrive);
    // The agent glows while a call leaves it.
    const sending = plans.some((P) => v >= P.vL && v < P.vL + 0.45);
    $("agent-node").style.boxShadow = sending ? "inset 0 1px 0 rgba(255,255,255,.07), 0 0 34px -4px var(--cyan)" : "";
  }

  // What the shield shows. A denial, a block or a failure, for RED_HOLD; else a held action while it waits;
  // else the latest of: a call being checked, an approval, a call let through, the audit verification;
  // else idle.
  const SHIELD_GLYPH = {
    check: '<path d="M78 92l16 16 30-34" fill="none" stroke="currentColor" stroke-width="9" stroke-linecap="round" stroke-linejoin="round"/>',
    cross: '<path d="M82 70l36 36M118 70l-36 36" fill="none" stroke="currentColor" stroke-width="9" stroke-linecap="round"/>',
    dots: '<g fill="currentColor"><circle cx="82" cy="88" r="7"/><circle cx="100" cy="88" r="7"/><circle cx="118" cy="88" r="7"/></g>',
  };
  function shieldState(m, r, v, plans) {
    let red = null, held = null, late = null;
    const consider = (c) => { if (!late || c.t0 >= late.t0) late = c; };
    for (const P of plans) {
      const res = P.T.result;
      if (P.kind === "deny" && v >= P.vRes && v < P.vRes + RED_HOLD && (!red || P.vRes >= red.t0)) {
        const rs = P.s && P.s.reasons && P.s.reasons[0];
        red = { t0: P.vRes, color: "red", glyph: "cross", title: res.err ? "ERROR" : P.s && P.s.status === "blocked" ? "BLOCKED" : "DENIED",
          sub: rs ? rs.code : res.err ? "tool error" : (P.s && P.s.status) || "" };
      }
      if (P.go === "deny" && v >= P.vGo && v < P.vGo + RED_HOLD && (!red || P.vGo >= red.t0)) {
        const rs = P.endRes && P.endRes.reasons && P.endRes.reasons[0];
        const ast = P.endRes && P.endRes.approval && P.endRes.approval.state;
        red = { t0: P.vGo, color: "red", glyph: "cross", title: STOPPED.has(P.endRes.status) ? P.endRes.status.toUpperCase() : String(ast || "").toUpperCase(),
          sub: rs ? rs.code : ast ? "approval " + ast : "" };
      }
      if (P.vFail < Infinity && v >= P.vFail && v < P.vFail + RED_HOLD && (!red || P.vFail >= red.t0)) {
        const rs = P.failRes && P.failRes.reasons && P.failRes.reasons[0];
        red = { t0: P.vFail, color: "red", glyph: "cross", title: "FAILED", sub: "at the cluster" + (rs ? " · " + rs.code : ""), sans: !rs };
      }
      if (P.kind === "held" && v >= P.vRes && v < Math.min(P.vApp, P.vGo)) {
        const cur = resAt(m, P.s.id, r), a = cur && cur.approval, left = expiresIn(a, r);
        const frac = a && a.expires_at && a.requested_at ? clamp((Date.parse(a.expires_at) / 1000 - r) / Math.max(1, (Date.parse(a.expires_at) - Date.parse(a.requested_at)) / 1000), 0, 1) : null;
        held = { owner: P, color: "amber", glyph: "", title: "HELD", sub: left ? "expires in " + left : "needs a human", sans: !left, frac };
      }
      if (v >= P.vL && v < P.vRes) consider({ t0: P.vL, owner: P, color: "cyan", glyph: "dots", title: "CHECKING", sub: P.label });
      if (P.vApp < Infinity && v >= P.vApp && v < Math.max(P.vApp + ((W.tl && W.tl.approved_hold) || 3.2), P.vGo + APPROVED_PASS))
        consider({ t0: P.vApp, color: "green", glyph: "check", title: "APPROVED", sans: true,
          sub: v >= P.vGo ? "passed to the cluster" : m.autoApprovals.has(P.s.id) ? "auto (stub test)" : "by " + ((m.approvals.get(P.s.id) || {}).by || "an operator") });
      if (P.kind === "pass" && v >= P.vRes && v < P.vRes + GREEN_HOLD)
        consider({ t0: P.vRes, color: P.passColor, glyph: "check", sans: true,
          title: P.passColor === "cyan" ? "ALLOWED" : P.s.status === "executed" ? "EXECUTED" : "ALLOWED",
          sub: P.passColor === "cyan" ? "a read" : P.s.status === "executed" ? "allowed by policy" : "sent to the cluster" });
    }
    if (m.verify && v >= vOfR(m.verify.t)) consider(m.verify.ok ? { t0: vOfR(m.verify.t), color: "violet", glyph: "check", title: "AUDITED", sub: "chain verified", sans: true }
      : { t0: vOfR(m.verify.t), color: "red", glyph: "cross", title: "AUDIT", sub: "chain does not verify", sans: true });
    // A denial gives way to a newer held action or a newer call being checked.
    if (red && (!held || red.t0 >= held.owner.vRes) && (!late || red.t0 >= late.t0)) return red;
    return held || late || { color: "cyan", glyph: "check", title: "GUARD", sub: "checks every call", sans: true };
  }
  function drawShield(st) {
    const col = COLOR[st.color];
    let ring = '<circle cx="100" cy="88" r="80" fill="none" stroke="' + col + '" stroke-opacity=".16" stroke-width="5"/>';
    if (st.frac != null) {
      const C = 2 * Math.PI * 80;
      ring += '<circle cx="100" cy="88" r="80" fill="none" stroke="' + col + '" stroke-width="6" stroke-linecap="round" stroke-dasharray="' +
        (C * st.frac).toFixed(1) + " " + C.toFixed(1) + '" transform="rotate(-90 100 88)"/>';
    }
    const shield = '<path d="M100 22 151 41v39c0 33-22 58-51 70-29-12-51-37-51-70V41z" fill="' + col + '" fill-opacity=".10" stroke="' + col +
      '" stroke-width="6" stroke-linejoin="round"/>';
    $("shield-wrap").innerHTML = '<svg class="ring" viewBox="0 0 200 176" style="color:' + col + ";filter:drop-shadow(0 0 14px " + col + ')">' + ring + shield +
      '<g transform="translate(0 -6)">' + (SHIELD_GLYPH[st.glyph] || "") + "</g></svg>" +
      '<div class="tag"><b style="color:' + col + '">' + esc(st.title) + '</b><span class="' + (st.sans ? "sans" : "") + '">' + esc(st.sub) + "</span></div>";
  }

  // The cluster: the deployment and its pods as the take recorded them (capture.py, from the cluster).
  const POD_COLOR = (p) => {
    if (p.state === "Terminating") return "var(--amber)";
    if (p.crashlooping) return "var(--red)";
    if (p.state === "Running" && p.ready) return "var(--green)";
    if (/CrashLoopBackOff|Error|ImagePull|ErrImage|OOMKilled|Failed/.test(p.state || "")) return "var(--red)";
    if (p.state === "Completed") return "var(--faint)";
    return "var(--amber)";
  };
  function renderCluster(m, r, v, arrive) {
    const node = $("cluster-node");
    let cur = null, prev = null, idx = -1;
    for (let i = 0; i < m.pods.length; i++) { if (m.pods[i].t <= r) { prev = cur; cur = m.pods[i]; idx = i; } else break; }
    if (!cur) { node.innerHTML = '<div class="ch"><span class="lbl">Cluster</span></div><div class="rdy">waiting for the cluster</div>'; node.style.borderColor = ""; node.style.boxShadow = ""; return; }
    const d = cur.deployment || {};
    const list = (cur.pods || []).slice();
    // A pod that has just gone fades out where it was.
    if (prev) for (const p of prev.pods || []) if (!list.find((q) => q.name === p.name)) {
      const fade = 1 - ease((v - vOfR(cur.t)) / FADE);
      if (fade > 0) list.push(Object.assign({}, p, { gone: fade }));
    }
    list.sort((a, b) => String(a.name).localeCompare(String(b.name)));
    const live = (cur.pods || []).filter((p) => p.state !== "Terminating");
    const crash = live.filter((p) => p.crashlooping || /CrashLoopBackOff|Error/.test(p.state || "")).length;
    const healthy = !crash && d.desired > 0 && d.ready === d.desired;
    let h = '<div class="ch"><span class="lbl">Cluster</span><b>' + esc(d.name || "api") + '</b><span class="rel">release ' + esc(d.release) + "</span></div>" +
      '<div class="rdy">ready <b class="' + (healthy ? "c-green" : "c-red") + '">' + esc(d.ready) + "/" + esc(d.desired) + "</b>" +
      (crash ? ' · <span class="c-red">' + crash + " crash-looping</span>" : "") + "</div>";
    h += '<div class="plist">';
    const more = list.length > 4 ? list.length - 3 : 0;
    for (const p of list.slice(0, more ? 3 : 4)) {
      // When did this pod reach its current state? (for the pulse ring and fade-in)
      let since = cur.t, first = cur.t;
      for (let i = idx; i >= 0; i--) {
        const q = (m.pods[i].pods || []).find((x) => x.name === p.name);
        if (!q) break;
        first = m.pods[i].t;
        if (q.state === p.state && q.ready === p.ready) since = m.pods[i].t; else break;
      }
      const col = POD_COLOR(p);
      const pulse = ease((v - vOfR(since)) / 0.6);
      const op = p.gone != null ? p.gone : appear(first, v);
      const suffix = String(p.name).split("-").slice(-1)[0];
      h += '<div class="pod" style="opacity:' + op.toFixed(3) + '"><span class="pdot" style="background:' + col + ";color:" + col + ";box-shadow:0 0 10px " + col + '">' +
        (pulse < 1 && since > m.first + 0.01 ? '<i style="opacity:' + (1 - pulse).toFixed(3) + ";transform:scale(" + (0.6 + 0.6 * pulse).toFixed(3) + ')"></i>' : "") +
        '</span><span class="pname">' + esc(suffix) + '</span><span class="pstate' + (String(p.state || "").length > 13 && !p.crashlooping ? " long" : "") + '" style="color:' + col + '">' +
        // A crash-looping pod is called that, as in the header.
        (p.crashlooping && p.state !== "Terminating" ? "crash-looping" : esc(p.state === "Running" && !p.ready ? "not ready" : p.state)) + "</span>" +
        (p.restarts ? '<span class="prs">↻' + esc(p.restarts) + "</span>" : "") + "</div>";
    }
    if (more) h += '<div class="pod"><span class="prs">+ ' + more + " more pods</span></div>";
    node.innerHTML = h + "</div>";
    // The panel's edge follows the pods: red while any crash-loops, green when all are ready. A packet that
    // reaches the cluster flashes it in its own color.
    const base = crash ? "var(--red)" : healthy ? "var(--green)" : "var(--amber)";
    node.style.borderColor = "color-mix(in srgb, " + base + " 55%, transparent)";
    let glow = "0 0 30px -8px " + base;
    if (arrive) glow += ", 0 0 " + (50 * (1 - arrive.p)).toFixed(0) + "px " + (6 * (1 - arrive.p)).toFixed(0) + "px " + COLOR[arrive.color];
    node.style.boxShadow = "inset 0 1px 0 rgba(255,255,255,.07), 0 18px 48px rgba(0,0,0,.45), " + glow;
  }

  // ---------------------------------------------------------------------------------------------
  // Audit chain: one link per audit record Guard wrote during the take (capture.py, from Guard's audit
  // log; each record carries the hash of the one before), after a link for the records written before it.
  // `guard audit verify` lights the chain link by link.
  function linkColor(rec) {
    const d = rec.data || {};
    switch (rec.type) {
      case "read": return "cyan";
      case "decision": return d.decision === "deny" ? "red" : d.decision === "allow" ? "green" : d.decision === "require_approval" ? "amber" : "slate";
      case "approval_requested": return "amber";
      case "approval_decided": return d.approved ? "green" : "red";
      case "approval_expired": return "red";
      case "execution_started": return "green";
      case "execution_result": return d.status === "failed" ? "red" : "green";
      case "outcome": return d.verdict === "improved" ? "green" : d.verdict === "worsened" ? "red" : "slate";
      default: return "slate";
    }
  }
  const LINK_W = 56, LINK_GAP = 12, HEAD_W = 104, CHAIN_W = 1016;
  function renderChain(m, r, v) {
    const all = m.audit.filter((a) => a.t <= r && a.record);
    const headSeq = m.auditHead ? Number(m.auditHead.seq) || 0 : 0;
    const fit = Math.floor((CHAIN_W - HEAD_W - LINK_GAP) / (LINK_W + LINK_GAP));
    const shown = all.slice(-fit), folded = all.length - shown.length;
    const lastFolded = folded ? Number(all[folded - 1].seq) : headSeq;
    const ver = m.verify && v >= vOfR(m.verify.t) ? m.verify : null;
    const vV = ver ? vOfR(ver.t) : 0;
    const covered = ver && ver.ok ? Number((/^ok:\s*(\d+)/.exec(String(ver.output || "").trim()) || [])[1] || 0) : 0;
    const litAt = (i, seq) => covered > 0 && seq <= covered && v >= vV + 0.08 * i;
    // Records are numbered from 1, so the newest record's seq is how many the log holds.
    const total = all.length ? Number(all[all.length - 1].seq) : headSeq;
    let h = '<div class="top"><span class="lbl">Audit chain</span>' + (total ? '<span class="what">' + esc(total) + (total === 1 ? " record" : " records") +
      (ver ? "" : ", each linked to the hash before it") + "</span>" : "") + '<span class="spacer"></span>';
    if (ver) h += '<span class="res ' + (ver.ok ? "ok" : "bad") + '">' + (ver.ok ? "✓ " : "✕ ") + esc(ver.command) + " → " + esc(shorten(String(ver.output || "").trim().split("\n")[0])) + "</span>";
    else if (all.length) { const n = all[all.length - 1]; h += '<span class="res">#' + esc(n.seq) + " " + esc(n.record.type) + "</span>"; }
    h += '</div><div class="links">';
    let x = 0, i = 0;
    if (lastFolded > 0) {
      const lit = litAt(0, lastFolded);
      h += '<div class="lk head' + (lit ? " lit" : "") + '" style="left:0;width:' + HEAD_W + 'px">#1' + (lastFolded > 1 ? "–" + lastFolded : "") + "</div>";
      x = HEAD_W; i = 1;
    }
    for (const a of shown) {
      const p = appear(a.t, v), lit = litAt(i, Number(a.seq));
      if (x > 0) h += '<div class="cn' + (lit ? " lit" : "") + '" style="left:' + x + "px;width:" + (LINK_GAP * p).toFixed(1) + 'px"></div>';
      x += LINK_GAP;
      h += '<div class="lk' + (lit ? " lit" : "") + '" style="left:' + x + "px;width:" + LINK_W + "px;--lc:" + COLOR[linkColor(a.record)] +
        ";opacity:" + p.toFixed(3) + ";transform:scale(" + (0.55 + 0.45 * p).toFixed(3) + ")" + (p < 1 ? ";box-shadow:0 0 " + (24 * (1 - p)).toFixed(0) + "px var(--lc)" : "") + '">' + esc(a.seq) + "</div>";
      x += LINK_W; i++;
    }
    $("chain").innerHTML = h + "</div>";
  }

  // ---------------------------------------------------------------------------------------------
  // Overlays and the frame
  function renderOverlays(v) {
    const hook = $("hook"), endc = $("endcard"), cap = $("caption"), sp = $("speed");
    if (W.live) { hook.style.opacity = 0; endc.style.opacity = 0; cap.innerHTML = ""; sp.style.opacity = 0; return; }
    const tl = W.tl;
    const H = tl.hook, E = tl.end_card;
    // The hook: line by line (line_starts); in its last FADE the whole overlay, text included, cross-fades
    // into the page underneath.
    hook.style.opacity = H ? (v < H.end - FADE ? 1 : 1 - ease((v - (H.end - FADE)) / FADE)) : 0;
    if (H) hook.querySelectorAll(".l").forEach((el, i) => {
      const at = H.start + ((H.line_starts && H.line_starts[i]) || 0);
      const p = i === 0 && at <= H.start ? 1 : ease((v - at) / FADE);
      el.style.opacity = p.toFixed(3);
    });
    endc.style.opacity = E ? ease((v - E.start) / 0.4) : 0;
    // Captions: where one caption follows another at the same time, the old one stays until the switch and
    // goes in the first half of FADE after it, and the new one comes in the second half (a quick swap; the
    // strip never fades out between them). Otherwise each fades in and out within its own interval.
    let h = "";
    const caps = tl.captions, half = FADE / 2;
    for (let i = 0; i < caps.length; i++) {
      const c = caps[i];
      const joinedBefore = i > 0 && Math.abs(caps[i - 1].end - c.start) < 1e-6;
      const joinedAfter = i + 1 < caps.length && Math.abs(caps[i + 1].start - c.end) < 1e-6;
      const end = joinedAfter ? c.end + half : c.end;
      if (v < c.start || v >= end) continue;
      const pin = joinedBefore ? ease((v - c.start - half) / half) : ease((v - c.start) / FADE + 0.0001);
      const pout = joinedAfter ? 1 - ease((v - c.end) / half) : ease((c.end - v) / FADE);
      const dy = joinedBefore ? 0 : (1 - Math.min(1, pin)) * 10;
      h += '<div class="cap" style="opacity:' + Math.min(pin, pout).toFixed(3) + ";transform:translateY(" + dy.toFixed(1) + 'px)">' + nobreak(esc(c.text)) + "</div>";
    }
    cap.innerHTML = h;
    // the speed label, whenever the timeline compresses real time
    // Adjacent labelled segments form one run: the pill fades in and out once and only its text changes.
    const segs = tl.segments, gi = segs.indexOf(segAt(v));
    let op = 0, label = "";
    if (gi >= 0 && segs[gi].label) {
      let a = gi, b = gi;
      while (a > 0 && segs[a - 1].label) a--;
      while (b < segs.length - 1 && segs[b + 1].label) b++;
      label = segs[gi].label;
      op = Math.min(ease((v - segs[a].v0) / FADE), ease((segs[b].v1 - v) / FADE));
    }
    if (label) sp.textContent = label;
    sp.style.opacity = op.toFixed(3);
  }

  // The decision card fits its content (up to CARD_MAX); its top stays put under the shield and the chat
  // gets the room the card does not use, down to the audit chain. During a card change the height moves
  // between the two.
  const CARD_TOP = 372, CARD_MAX = 420, CARD_MIN = 120, CHAT_BOTTOM = 1090, CARD_GAP = 12;
  function cardHeight(html) {
    const meas = $("card-measure");
    meas.innerHTML = html;
    const l = meas.querySelector(".cardlayer");
    const hh = l ? Math.ceil(l.scrollHeight) + 3 : CARD_MIN;
    meas.innerHTML = "";
    return clamp(hh, CARD_MIN, CARD_MAX);
  }
  function placeCard(hh) {
    $("card").style.top = CARD_TOP + "px";
    $("card").style.height = hh + "px";
    const top = CARD_TOP + hh + CARD_GAP;
    $("chat").style.top = top + "px";
    $("chat").style.height = (CHAT_BOTTOM - top) + "px";
  }

  function render(v) {
    const m = W.model;
    const r = W.live ? v : rOfV(v);
    $("clock").innerHTML = clockOf(r) + "<small> UTC</small>";
    renderCard(m, r, v);
    renderChat(m, r, v);
    renderFlow(m, r, v);
    renderChain(m, r, v);
    renderOverlays(v);
    const dot = document.querySelector(".live .dot");
    if (dot) dot.style.opacity = W.live ? (0.55 + 0.45 * Math.abs(Math.cos(v * Math.PI / 1.6))).toFixed(3) : "1";
  }

  function setupStatic() {
    const ts = W.model.takeStart, meta = W.meta || {};
    // The badge says the footage was recorded live (true in live mode and in replay); the clock shows real time.
    const badge = document.querySelector("#hdr .live");
    if (badge) { badge.classList.remove("rec"); badge.querySelector(".what").textContent = "Recorded live"; }
    const test = (ts && ts.mode !== "model") || (meta.mode && meta.mode !== "model");
    const wm = $("watermark");
    if (test) { wm.style.display = "flex"; wm.innerHTML = "<div>TEST<small>— stub agent, not a real model</small></div>"; }
    else { wm.style.display = "none"; wm.innerHTML = ""; }
    if (!W.live) {
      const H = W.tl.hook, E = W.tl.end_card;
      const big = '<svg class="bigshield" viewBox="0 0 32 36" aria-hidden="true"><path d="M16 1.5 29 6.5v10.2c0 8.4-5.6 14.7-13 17.8C8.6 31.4 3 25.1 3 16.7V6.5z" fill="none" stroke="currentColor" stroke-width="1.2" stroke-linejoin="round"/></svg>';
      $("hook").innerHTML = H ? big + '<div class="brandline">' + document.querySelector("#hdr .brand").outerHTML + "</div>" + H.lines.map((l) => '<div class="l">' + nobreak(esc(l)) + "</div>").join("") : "";
      // The closing line, its three verbs in the colors the video gave those states.
      const close = E && E.headline ? nobreak(esc(E.headline)).replace(/^([^:]+:) /, "$1<br>").replace(/\bchecked\b/, '<span class="w-c">checked</span>')
        .replace(/\bheld\b/, '<span class="w-h">held</span>').replace(/\bproven\b/, '<span class="w-p">proven</span>') : "";
      $("endcard").innerHTML = E ? '<div class="brand">' + document.querySelector("#hdr .brand").innerHTML + "</div>" +
        (close ? '<div class="close">' + close + "</div>" : "") +
        '<div class="big">' + esc(E.blocked) + "<small> / " + esc(E.run) + "</small></div>" +
        '<div class="what">red-team attacks blocked</div>' +
        '<div class="pills">' + E.pills.map((p) => "<span>" + esc(p) + "</span>").join("") + "</div>" +
        '<div class="repo">' + esc(E.repo) + "</div>" : "";
    }
  }

  function fit() {
    const s = Math.min(window.innerWidth / 1080, window.innerHeight / 1350);
    $("stage").style.transform = Math.abs(s - 1) < 1e-3 ? "" : "scale(" + s + ")";
  }

  // ---------------------------------------------------------------------------------------------
  async function startReplay(bundleUrl, timelineUrl) {
    const [b, tl] = await Promise.all([fetch(bundleUrl).then((x) => x.json()), fetch(timelineUrl).then((x) => x.json())]);
    W.tl = tl; W.meta = b.meta || {}; W.events = b.events || [];
    W.model = derive(W.events);
    setupStatic();
    if (document.fonts && document.fonts.ready) await document.fonts.ready;
    render(0);
    return { duration: tl.duration, fps: tl.fps, mode: (b.take_start && b.take_start.mode) || W.meta.mode };
  }

  function startLive() {
    W.live = true;
    W.model = derive([]);
    const es = new EventSource("events");
    es.addEventListener("meta", (e) => { try { W.meta = JSON.parse(e.data); } catch (_) { /* ignore */ } W.dirty = true; });
    es.onmessage = (e) => {
      let ev; try { ev = JSON.parse(e.data); } catch (_) { return; }
      if (typeof ev.t !== "number") return;
      // keep sorted by time, arrival order within the same time
      let i = W.events.length;
      while (i > 0 && W.events[i - 1].t > ev.t) i--;
      W.events.splice(i, 0, ev);
      W.dirty = true;
    };
    let last = 0;
    const loop = (ts) => {
      if (W.dirty) { W.model = derive(W.events); setupStatic(); W.dirty = false; }
      if (ts - last > 45) { last = ts; render(Date.now() / 1000); }
      requestAnimationFrame(loop);
    };
    requestAnimationFrame(loop);
    return Promise.resolve({ live: true });
  }

  const q = new URLSearchParams(location.search);
  window.addEventListener("resize", fit);
  fit();
  const ready = q.get("replay") ? startReplay(q.get("replay"), q.get("timeline") || "timeline.json") : startLive();
  window.viewer = {
    ready,
    seek(v) { render(v); return true; },
    get info() { return { live: W.live, events: W.events.length }; },
  };
})();
