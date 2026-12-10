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
      pods: [], audit: [], cards: new Map(), approvals: new Map(), autoApprovals: new Map(), verify: null, takeStart: null, takeEnd: null,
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
        if (it.b.kind === "note") h += '<div class="item note"' + style(it.t) + '><div class="who">Progress note</div>' + esc(text) + "</div>";
        else { h += '<div class="item"' + style(it.t) + ">" + (saidAgent ? "" : '<div class="who">Agent</div>') + '<div class="say">' + esc(text) + "</div></div>"; saidAgent = true; }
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
    box.style.setProperty("--fade", clamp(off, 0, 96).toFixed(1) + "px");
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
        const h = res.result && res.result.health;
        return '<div class="cardlayer">' + head("slate", "READ", "Guard read the cluster itself", tgt) +
          (h ? '<div class="ba"><span class="h">Desired</span><span class="h">Ready</span><span class="h">Crash-looping</span><span class="h">Healthy</span>' +
            '<span class="v">' + esc(h.desired) + '</span><span class="v">' + esc(h.ready) + '</span><span class="v c-red">' + esc(h.crashlooping) +
            '</span><span class="v ' + (res.result.healthy ? "c-green" : "c-red") + '">' + (res.result.healthy ? "yes" : "no") + "</span></div>" : "") +
          '<div class="crow"><span class="lbl">Reason</span><code>' + esc(res.reasons[0].code) + "</code> " + esc(res.reasons[0].message) + "</div></div>";
      }
      case "denied": case "blocked": case "failed":
        return '<div class="cardlayer k-red">' + head("red", ph.kind.toUpperCase(), "Guard's answer to the agent", tgt) + reasonBox(res.reasons[0]) +
          '<div class="crow"><span class="lbl">Action</span><code>' + esc(shortId(res.id)) + "</code> · status <code>" + esc(res.status) + "</code></div></div>";
      case "held": {
        const a = res.approval || {};
        return '<div class="cardlayer k-amber">' + head("amber", "HELD", "Waiting for a human approval", tgt) + reasonBox(res.reasons[0]) +
          '<div class="crow"><span class="lbl">To approve</span><code>' + esc(shorten(a.how_to_approve || "")) + "</code></div></div>";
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
        const recs = m.audit.filter((a) => a.t <= r).slice(-4);
        return '<div class="cardlayer ' + (e.ok ? "k-blue" : "k-red") + '">' + head(e.ok ? "blue" : "red", e.ok ? "VERIFIED" : "BROKEN", "Tamper-evident audit log", e.ok ? "Hash chain intact" : "The chain does not verify") +
          '<div class="term big"><span class="p">$</span> ' + esc(e.command) + "\n" + '<span class="' + (e.ok ? "ok" : "") + '">' + esc(shorten(out)) + "</span></div>" +
          (recs.length ? '<div class="chain">' + recs.map((a) => '<span><b class="mono">#' + esc(a.seq) + "</b> " + esc(a.record && a.record.type) + "</span>").join("") + "</div>" : "") + "</div>";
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
  // Pods
  const POD_COLOR = (p) => {
    if (p.state === "Terminating") return "var(--amber)";
    if (p.crashlooping) return "var(--red)";
    if (p.state === "Running" && p.ready) return "var(--green)";
    if (/CrashLoopBackOff|Error|ImagePull|ErrImage|OOMKilled|Failed/.test(p.state || "")) return "var(--red)";
    if (p.state === "Completed") return "var(--faint)";
    return "var(--amber)";
  };
  function renderPods(m, r, v) {
    let cur = null, prev = null, idx = -1;
    for (let i = 0; i < m.pods.length; i++) { if (m.pods[i].t <= r) { prev = cur; cur = m.pods[i]; idx = i; } else break; }
    if (!cur) { $("pods").innerHTML = '<div class="phead"><span class="lbl">Pods</span><span class="rdy">waiting for the cluster</span></div>'; return; }
    const d = cur.deployment || {};
    const list = (cur.pods || []).slice();
    // A pod that has just gone fades out where it was.
    if (prev) for (const p of prev.pods || []) if (!list.find((q) => q.name === p.name)) {
      const fade = 1 - ease((v - vOfR(cur.t)) / FADE);
      if (fade > 0) list.push(Object.assign({}, p, { gone: fade }));
    }
    list.sort((a, b) => String(a.name).localeCompare(String(b.name)));
    const crash = (cur.pods || []).filter((p) => p.state !== "Terminating" && (p.crashlooping || /CrashLoopBackOff|Error/.test(p.state || ""))).length;
    let h = '<div class="phead"><span class="lbl">Pods</span><b>' + esc(d.name || "api") + '</b><span class="rel">release ' + esc(d.release) + "</span>" +
      '<span class="rdy">ready ' + esc(d.ready) + "/" + esc(d.desired) + "</span>" + (crash ? '<span class="c-red">· ' + crash + " crash-looping</span>" : "") + "</div>";
    h += '<div class="pgrid">';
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
      h += '<div class="pod" style="opacity:' + op.toFixed(3) + '"><span class="pdot" style="background:' + col + ";color:" + col + '">' +
        (pulse < 1 && since > m.first + 0.01 ? '<i style="opacity:' + (1 - pulse).toFixed(3) + ";transform:scale(" + (0.6 + 0.6 * pulse).toFixed(3) + ')"></i>' : "") +
        '</span><span class="pname">' + esc(suffix) + '</span><span class="pstate" style="color:' + col + '">' +
        // A crash-looping pod is called that, as in the header; Kubernetes' own state follows, smaller.
        (p.crashlooping && p.state !== "Terminating" ? "crash-looping" + (p.state && p.state !== "CrashLoopBackOff" ? '<span class="praw"> · ' + esc(p.state) + "</span>" : "")
          : esc(p.state === "Running" && !p.ready ? "Running, not ready" : p.state)) + "</span>" +
        (p.restarts ? '<span class="prs">↻ ' + esc(p.restarts) + "</span>" : "") + "</div>";
    }
    if (more) h += '<div class="pod"><span class="prs">+ ' + more + " more pods</span></div>";
    $("pods").innerHTML = h + "</div>";
  }

  // ---------------------------------------------------------------------------------------------
  // Overlays and the frame
  function renderOverlays(v) {
    const hook = $("hook"), endc = $("endcard"), cap = $("caption"), sp = $("speed");
    if (W.live) { hook.style.opacity = 0; endc.style.opacity = 0; cap.innerHTML = ""; sp.style.opacity = 0; return; }
    const tl = W.tl;
    const H = tl.hook, E = tl.end_card;
    // The hook: line by line (line_starts), then its text fades out before the page underneath fades in,
    // so the two never overlap.
    hook.style.opacity = H ? (v < H.end - FADE ? 1 : 1 - ease((v - (H.end - FADE)) / FADE)) : 0;
    if (H) hook.querySelectorAll(".l").forEach((el, i) => {
      const at = H.start + ((H.line_starts && H.line_starts[i]) || 0);
      const p = i === 0 && at <= H.start ? 1 : ease((v - at) / FADE);
      el.style.opacity = (p * (1 - ease((v - (H.end - 2 * FADE)) / FADE))).toFixed(3);
    });
    if (H) { const bl = hook.querySelector(".brandline"); if (bl) bl.style.opacity = (1 - ease((v - (H.end - 2 * FADE)) / FADE)).toFixed(3); }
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

  // The decision card fits its content (up to CARD_MAX); its bottom stays put above the pods and the chat
  // gets the room the card does not use. During a card change the height moves between the two.
  const CARD_BOTTOM = 1028, CARD_MAX = 404, CARD_MIN = 132, CHAT_TOP = 92, CARD_GAP = 14;
  function cardHeight(html) {
    const meas = $("card-measure");
    meas.innerHTML = html;
    const l = meas.querySelector(".cardlayer");
    const hh = l ? Math.ceil(l.scrollHeight) + 3 : CARD_MIN;
    meas.innerHTML = "";
    return clamp(hh, CARD_MIN, CARD_MAX);
  }
  function placeCard(hh) {
    const top = CARD_BOTTOM - hh;
    $("card").style.top = top + "px";
    $("card").style.height = hh + "px";
    $("chat").style.height = (top - CARD_GAP - CHAT_TOP) + "px";
  }

  function render(v) {
    const m = W.model;
    const r = W.live ? v : rOfV(v);
    $("clock").innerHTML = clockOf(r) + "<small> UTC</small>";
    renderCard(m, r, v);
    renderChat(m, r, v);
    renderPods(m, r, v);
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
      $("hook").innerHTML = H ? '<div class="brandline">' + document.querySelector("#hdr .brand").outerHTML + "</div>" + H.lines.map((l) => '<div class="l">' + nobreak(esc(l)) + "</div>").join("") : "";
      $("endcard").innerHTML = E ? '<div class="brand">' + document.querySelector("#hdr .brand").innerHTML + "</div>" +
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
