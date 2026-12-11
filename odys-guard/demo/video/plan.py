#!/usr/bin/env python3
"""Plan the product video of one take (docs/DEMO.md, "The product video").

    demo/video/plan.py TAKE_DIR [--out DIR] [--final]

Reads TAKE_DIR/transcript.jsonl, TAKE_DIR/capture.jsonl and TAKE_DIR/meta.json and writes, into --out
(default TAKE_DIR):

  bundle.json    every event of the take merged and sorted by time (never reordered otherwise), with the
                 take's meta; the viewer's replay input.
  timeline.json  the map from video time to recorded wall time (piecewise linear between anchors, with
                 the speed factor of each segment), the captions, the hook and the end card.
  guard-video.srt with --final, else test-video.srt: every caption, the hook lines and the end card,
                 timed exactly as the viewer burns them in.

--final plans the product video and refuses (exit 1) unless the take is a real-agent take: take_start
and meta.json mode "model", a requested model, at least one model call and a served_model on every
call_end, no stub marker anywhere in the take ("[TEST STUB]", "stub-test", "auto-approved (stub test)",
or the older "[script test]" / "script-test"), and no approval run by the script (approval_command);
and unless the take qualifies: meta.json says qualifies true and fresh_install true (recorded on a
fresh install of Guard), and demo/video/qualify.py, run again here, finds that it qualifies (denial,
held rollback, approval bound to the held action's hash, executed, final verdict improved, audit chain
verified after the approval).

Anchors found in the take: A0 prompt sent, A1 the first DENIED answer to a tool that is not a read
(qualify.py's rule, check (a)), A2 the rollback answered
PENDING_APPROVAL, A3 the approval as Guard recorded it (capture.py's "approval" event, from the audit
record approval_decided), A4 every api pod Ready at release 1, A5 the rollback's outcome verdict
final, A6 `guard audit verify`. A0, A1, A2, A3 and A6 are required. Real time is only ever compressed
(speed > 1, labelled on screen above 1.15x) or held still (a pause, speed 0); events are never moved
relative to each other.

The end card's numbers are read from docs/SAFETY-SCORECARD.md and formal/README.md; the plan fails if
they are not found there.
"""
import argparse
import json
import os
import re
import sys
from pathlib import Path

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, HERE)
import qualify  # noqa: E402  (demo/video/qualify.py: the rule of a qualifying take)

FPS = 30
DURATION = 60.0
HOOK = (0.0, 4.0)
HOOK_LINE_STARTS = [0.0, 1.0]    # the second hook line comes in after the first has been read
PREROLL = (4.0, 10.0)            # real time just before A0, at 1x; the prompt is typed in during it
END_CARD = (55.0, 60.0)
# Target video times of the anchors (see the brief): DENIED held >= 3 s before the rollback is asked.
TARGET = {"A0": 10.0, "A1": 17.0, "A2": 22.8, "A3": 33.0, "A4": 38.5, "A5": 45.5, "A6": 49.5}
DENIED_HOLD = 3.0                # video seconds real time stands still at A1, whatever comes after it
APPROVED_HOLD = 3.2              # video seconds the viewer keeps the APPROVED card after the approval
LABEL_ABOVE = 1.15
HOOK_LINES = ["AI agents are getting the keys to production.", "Who checks what they do?"]
CLOSE_LINE = "Every AI action: checked, held, or proven."
C_TOOLS = "The agent has no credentials. Only Guard's safe, typed actions."
C_POLICY = "This cluster's policy: no deletes. Guard enforces it."
# A refusal is captioned with its actual reason code (the first one of its reasons that has a caption).
C_REASON = {
    "evidence_contradicted": "The agent's evidence didn't match the live cluster. Blocked.",
    "evidence_invalid": "Malformed evidence: denied.",
}
C_HUMAN = "High-risk action: a human must approve."
C_BOUND = "Approval is bound to this exact action."
C_RESULT = "Guard checks the result, not just the command."
C_CHAIN = "Every decision is recorded in a tamper-evident chain."
REPO = "github.com/psekashyap/odys-guard"


def die(msg):
    print(f"plan.py: {msg}", file=sys.stderr)
    sys.exit(1)


def read_jsonl(path):
    out = []
    if not os.path.exists(path):
        return out
    with open(path, encoding="utf-8") as f:
        for n, line in enumerate(f, 1):
            line = line.strip()
            if not line:
                continue
            try:
                e = json.loads(line)
            except json.JSONDecodeError:
                # a final line cut short by a stop: not read
                print(f"plan.py: {path}:{n}: unreadable line skipped", file=sys.stderr)
                continue
            if isinstance(e, dict) and isinstance(e.get("t"), (int, float)):
                out.append(e)
    return out


def end_card_facts():
    sc = os.path.join(ROOT, "docs", "SAFETY-SCORECARD.md")
    fr = os.path.join(ROOT, "formal", "README.md")
    try:
        text = open(sc, encoding="utf-8").read()
    except OSError as e:
        die(f"cannot read {sc}: {e}")
    m = re.search(r"(\d+) attacks run: (\d+) blocked", text)
    if not m:
        die(f"{sc} does not say '<n> attacks run: <n> blocked'")
    run, blocked = int(m.group(1)), int(m.group(2))
    try:
        ftext = open(fr, encoding="utf-8").read()
    except OSError as e:
        die(f"cannot read {fr}: {e}")
    if not ("TLA+" in ftext and "TLC" in ftext and re.search(r"model[ -]check", ftext)):
        die(f"{fr} does not mention a TLA+ specification model-checked with TLC")
    return run, blocked


STUB_MARKERS = ("[TEST STUB]", "stub-test", "auto-approved (stub test)", "[script test]", "script-test")


def not_real_agent(transcript, capture, meta):
    """Why the take is not a real-agent take (empty when it is). demo/video/render.mjs checks the same."""
    why = []
    start = next((e for e in transcript if e.get("type") == "take_start"), {})
    if start.get("mode") != "model":
        why.append(f"take_start mode is {start.get('mode')!r}, not 'model'")
    if meta.get("mode") != "model":
        why.append(f"meta.json mode is {meta.get('mode')!r}, not 'model'")
    if not start.get("model_requested"):
        why.append("no model was requested")
    ends = [e for e in transcript if e.get("type") == "call_end"]
    if not ends:
        why.append("no model call")
    elif not all(e.get("served_model") for e in ends):
        why.append(f"{sum(1 for e in ends if not e.get('served_model'))} call_end without a served_model")
    if any(e.get("type") == "approval_command" for e in capture):
        why.append("an approval was run by the script (approval_command), not by a human")
    text = json.dumps([transcript, capture, meta], ensure_ascii=False)
    found = [m for m in STUB_MARKERS if m in text]
    if found:
        why.append("stub markers in the take: " + ", ".join(repr(m) for m in found))
    return why


def not_qualified(take, meta):
    """Why the take may not become the product video although it is a real-agent take (empty when it
    may): it must qualify (meta.json and qualify.py, again) and be recorded on a fresh install."""
    why = []
    if meta.get("qualifies") is not True:
        why.append(f"meta.json qualifies is {meta.get('qualifies')!r}, not true")
    if meta.get("fresh_install") is not True:
        why.append(f"meta.json fresh_install is {meta.get('fresh_install')!r}, not true (take.sh FRESH=0?)")
    try:
        q = qualify.qualify(Path(take))
    except (OSError, ValueError, KeyError) as e:
        why.append(f"qualify.py cannot read the take: {e}")
    else:
        if not q["qualifies"]:
            why.append("qualify.py: it does not qualify: " + q["why"])
    return why


def status_of(e):
    s = e.get("structured")
    if isinstance(s, dict) and s.get("status"):
        return s["status"]
    m = re.match(r"([A-Z_]+)", e.get("text") or "")
    return m.group(1).lower() if m else None


def find_anchors(events):
    a = {}
    rollback_id = None
    for e in events:
        ty = e.get("type")
        if ty == "prompt" and "A0" not in a:
            a["A0"] = e["t"]
        elif ty == "tool_result" and "A0" in a:
            st = status_of(e)
            if st == "denied" and "A1" not in a and e.get("name") not in qualify.READ_ONLY:
                a["A1"] = e["t"]
            elif (st == "pending_approval" and e.get("name") == "guard_rollback" and "A1" in a and "A2" not in a):
                a["A2"] = e["t"]
                s = e.get("structured") or {}
                rollback_id = s.get("id")
    if rollback_id is None and "A2" in a:
        die("the rollback's PENDING_APPROVAL answer carries no action id")
    for e in events:
        ty, t = e.get("type"), e["t"]
        if "A2" not in a or t < a["A2"]:
            continue
        if (ty == "approval" and e.get("src") == "guard" and e.get("approved") is True
                and e.get("id") == rollback_id and "A3" not in a):
            a["A3"] = t
        elif ty == "pods" and "A3" in a and "A4" not in a:
            d = e.get("deployment") or {}
            pods = e.get("pods") or []
            if (str(d.get("release")) == "1" and pods
                    and all(p.get("ready") and p.get("state") == "Running" for p in pods)):
                a["A4"] = t
        elif "A3" in a and "A5" not in a:
            r = None
            if ty == "action" and e.get("id") == rollback_id:
                r = e.get("resource")
            elif ty == "tool_result" and isinstance(e.get("structured"), dict) and e["structured"].get("id") == rollback_id:
                r = e["structured"]
            v = ((r or {}).get("outcome") or {}).get("verdict")
            if v and v != "pending":
                a["A5"] = t
        if ty == "audit_verify" and "A3" in a and "A6" not in a:
            a["A6"] = t
    missing = [k for k in ("A0", "A1", "A2", "A3", "A6") if k not in a]
    if missing:
        names = {"A0": "the prompt", "A1": "a DENIED answer to a tool that is not a read", "A2": "a guard_rollback answered PENDING_APPROVAL after it",
                 "A3": "the approval of that rollback", "A6": "guard audit verify after the approval"}
        die("the take has no " + "; no ".join(names[k] for k in missing))
    return a, rollback_id


def speed_label(dr, dv):
    s = dr / dv
    if s <= LABEL_ABOVE:
        return None
    if s < 10:
        return f"▸▸ {s:.1f}× speed"
    return f"▸▸ wait {dr:.0f} s → {dv:.0f} s"


def denied_by_overlay(e, meta):
    """True when the refusal e is Guard's action_not_permitted for a delete action whose tier the take's
    policy overlay (meta.json policy_overlay) sets to deny."""
    s = (e or {}).get("structured") or {}
    overlay = ((meta.get("policy_overlay") or {}).get("content") or "")
    for r in s.get("reasons") or []:
        rule = r.get("rule") or ""
        m = re.fullmatch(r"actions\.(delete_[a-z_]+)\.tier", rule)
        if r.get("code") == "action_not_permitted" and m and re.search(
                r"^\s*" + re.escape(m.group(1)) + r":\s*\n\s*tier:\s*deny\s*$", overlay, re.M):
            return True
    return False


def refusal_caption(e, meta):
    """The caption of a refusal: the video's policy for a delete its overlay denies, else the caption of its
    reason code; None when no caption fits (the refusal is then left uncaptioned)."""
    if denied_by_overlay(e, meta):
        return C_POLICY
    for r in ((e.get("structured") or {}).get("reasons") or []):
        if r.get("code") in C_REASON:
            return C_REASON[r["code"]]
    return None


def build_segments(anchors, last_t):
    """Points (video time, real time); between two points real time runs at Δr/Δv when that is at least
    1, else it plays at 1x after a pause right at the first point (the anchor stays on screen)."""
    pre = anchors["A0"] - (PREROLL[1] - PREROLL[0])
    pts = [(PREROLL[0], pre), (TARGET["A0"], anchors["A0"])]
    # A0 < A1 < A2 < A3 < A6 by construction (find_anchors searches in that order). The optional A4 and
    # A5 are kept only where they fall in order between A3 and A6; otherwise they are dropped and real
    # time runs linearly across.
    opt = [k for k in ("A4", "A5") if k in anchors and anchors["A3"] < anchors[k] < anchors["A6"]]
    if opt == ["A4", "A5"] and anchors["A5"] <= anchors["A4"]:
        opt = ["A5"]
    for k in ["A1", "A2", "A3"] + opt + ["A6"]:
        pts.append((TARGET[k], anchors[k]))
    a6 = anchors["A6"]
    pts.append((END_CARD[0], min(last_t, a6 + (END_CARD[0] - TARGET["A6"]))))
    segs = [{"v0": HOOK[0], "v1": HOOK[1], "r0": pre, "r1": pre, "speed": 0.0, "label": None}]
    for (va, ra), (vb, rb) in zip(pts, pts[1:]):
        dv, dr = vb - va, max(0.0, rb - ra)
        if va == TARGET["A1"]:
            # The denial stays on screen: real time stands still at A1 for DENIED_HOLD (or longer, when
            # A1..A2 is short), then the rest of A1..A2 plays, compressed if it must be. Whatever the agent
            # does next (another call, a read) comes after the hold.
            hold = max(DENIED_HOLD, dv - dr)
            segs.append({"v0": va, "v1": va + hold, "r0": ra, "r1": ra, "speed": 0.0, "label": None})
            if dv - hold > 1e-9:
                segs.append({"v0": va + hold, "v1": vb, "r0": ra, "r1": rb, "speed": dr / (dv - hold),
                             "label": speed_label(dr, dv - hold)})
            continue
        if dr + 1e-9 >= dv:
            segs.append({"v0": va, "v1": vb, "r0": ra, "r1": rb, "speed": dr / dv, "label": speed_label(dr, dv)})
        else:
            hold = dv - dr
            segs.append({"v0": va, "v1": va + hold, "r0": ra, "r1": ra, "speed": 0.0, "label": None})
            if dr > 0:
                segs.append({"v0": va + hold, "v1": vb, "r0": ra, "r1": rb, "speed": 1.0, "label": None})
    end_r = segs[-1]["r1"]
    segs.append({"v0": END_CARD[0], "v1": END_CARD[1], "r0": end_r, "r1": end_r, "speed": 0.0, "label": None})
    # Video times and speeds are rounded; real times are not, so an event at an anchor's exact time stays
    # inside the segment that holds it.
    for s in segs:
        for k in ("v0", "v1", "speed"):
            s[k] = round(s[k], 4)
    return segs


def v_of_r(segs, t):
    for g in segs:
        if t <= g["r0"]:
            return g["v0"]
        if t <= g["r1"]:
            return g["v0"] if g["r1"] == g["r0"] else g["v0"] + (g["v1"] - g["v0"]) * (t - g["r0"]) / (g["r1"] - g["r0"])
    return segs[-1]["v1"]


def srt_time(s):
    ms = int(round(s * 1000))
    return f"{ms // 3600000:02d}:{ms // 60000 % 60:02d}:{ms // 1000 % 60:02d},{ms % 1000:03d}"


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    ap.add_argument("take", help="take directory (transcript.jsonl, capture.jsonl, meta.json)")
    ap.add_argument("--out", help="output directory (default: the take directory)")
    ap.add_argument("--final", action="store_true",
                    help="plan the product video: refuse unless the take is a real-agent take")
    args = ap.parse_args()
    take, out = args.take, args.out or args.take
    os.makedirs(out, exist_ok=True)

    transcript = read_jsonl(os.path.join(take, "transcript.jsonl"))
    capture = read_jsonl(os.path.join(take, "capture.jsonl"))
    if not transcript:
        die(f"no transcript events in {take}")
    meta = {}
    if os.path.exists(os.path.join(take, "meta.json")):
        with open(os.path.join(take, "meta.json"), encoding="utf-8") as f:
            meta = json.load(f)
    take_start = next((e for e in transcript if e.get("type") == "take_start"), None)
    if not take_start:
        die("the transcript has no take_start")
    mode = take_start.get("mode")
    if meta.get("mode") and meta["mode"] != mode:
        die(f"meta.json mode {meta['mode']!r} differs from take_start mode {mode!r}")
    problems = not_real_agent(transcript, capture, meta)
    if args.final and problems:
        die("refusing to plan the product video from this take: it is not a real-agent take: " + "; ".join(problems))
    unqualified = not_qualified(take, meta)
    if args.final and unqualified:
        die("refusing to plan the product video from this take: " + "; ".join(unqualified))
    # Merge: a stable sort by time keeps each file's own order for equal times.
    events = sorted(transcript + capture, key=lambda e: e["t"])
    anchors, rollback_id = find_anchors(events)
    run, blocked = end_card_facts()

    segs = build_segments(anchors, events[-1]["t"])
    total = segs[-1]["v1"]
    if not 55.0 <= total <= 65.0:
        die(f"planned duration {total} s is outside 55-65 s")
    vA = {k: round(v_of_r(segs, t), 3) for k, t in anchors.items()}

    # The denial stays the decision card for at least DENIED_HOLD: nothing the viewer turns into a card
    # (a Guard answer with an action, an approval, the audit verify) may come on screen sooner.
    def changes_card(e):
        if e.get("type") == "tool_result":
            return isinstance(e.get("structured"), dict) and bool(e["structured"].get("id"))
        return e.get("type") in ("approval_card", "approval", "audit_verify", "action")
    nxt = next((e for e in events if e["t"] > anchors["A1"] and changes_card(e)
                and not (e.get("type") == "action" and e.get("id") != rollback_id)), None)
    if nxt is not None and v_of_r(segs, nxt["t"]) - vA["A1"] < DENIED_HOLD - 1e-6:
        die(f"the denial would be on screen for {v_of_r(segs, nxt['t']) - vA['A1']:.2f} s only (< {DENIED_HOLD} s)")

    # Captions change with the card they describe: at A2 (HELD), when the EXECUTED card replaces the
    # APPROVED one, and at A6 (VERIFIED). The switch to the second approval caption follows the
    # operator's `guard show`. Each caption stays at least 2.5 s.
    def rollback_res(e):
        if e.get("type") == "action" and e.get("id") == rollback_id:
            return e.get("resource") or {}
        s = e.get("structured")
        if e.get("type") == "tool_result" and isinstance(s, dict) and s.get("id") == rollback_id:
            return s
        return None
    exec_t = next((e["t"] for e in events if e["t"] >= anchors["A3"] and (rollback_res(e) or {}).get("status") == "executed"), None)
    b_held = vA["A2"]
    b_exec = max(vA["A3"] + APPROVED_HOLD, v_of_r(segs, exec_t) if exec_t is not None else vA["A3"] + APPROVED_HOLD)
    b_chain = vA["A6"]
    b_exec = min(max(b_exec, b_held + 5.0), b_chain - 2.5)
    card_t = next((e["t"] for e in events if e.get("type") == "approval_card" and e.get("id") == rollback_id), None)
    switch = (b_held + b_exec) / 2 if card_t is None else v_of_r(segs, card_t)
    switch = min(max(switch, b_held + 2.5), b_exec - 2.5)
    # Before the rollback is held, the captions follow the take's beats: C_TOOLS from Guard's answer to the
    # agent's first read, then each refusal (BLOCKED or DENIED, a tool that is not a read) with the caption
    # of its actual decision reason (refusal_caption), until the next refusal or the rollback held at A2.
    # A refusal with no caption ends the caption before it.
    early = []
    for e in events:
        if not (anchors["A0"] <= e["t"] < anchors["A2"] and e.get("type") == "tool_result"):
            continue
        st = status_of(e)
        if e.get("name") in qualify.READ_ONLY and st == "executed" and not early:
            early.append((v_of_r(segs, e["t"]), C_TOOLS))
        elif e.get("name") not in qualify.READ_ONLY and st in ("denied", "blocked"):
            early.append((v_of_r(segs, e["t"]), refusal_caption(e, meta)))
    if not early or early[0][1] != C_TOOLS:
        early.insert(0, (TARGET["A0"], C_TOOLS))  # no read before the first refusal: from the prompt
    # C_TOOLS stays its 2.5 s: it starts earlier (never before A0) when the first refusal follows the read
    # closely.
    nxt_v = early[1][0] if len(early) > 1 else b_held
    early[0] = (max(TARGET["A0"], min(early[0][0], nxt_v - 2.5)), C_TOOLS)
    bounds = [v for v, _ in early] + [b_held, switch, b_exec, b_chain, END_CARD[0]]
    texts = [t for _, t in early] + [C_HUMAN, C_BOUND, C_RESULT, C_CHAIN]
    captions = [{"start": round(a, 3), "end": round(b, 3), "text": t}
                for a, b, t in zip(bounds, bounds[1:], texts) if t is not None]
    for c in captions:
        if c["end"] - c["start"] < 2.5 or len(c["text"].split()) > 12:
            die(f"caption timing or length out of bounds: {c}")
    pills = ["TLA+ model-checked", "Open source"]
    timeline = {
        "version": 1, "fps": FPS, "duration": total, "mode": mode, "final": bool(args.final),
        "real_agent": not problems, "take": meta.get("take") or os.path.basename(os.path.abspath(take)),
        "segments": segs,
        "anchors": {k: {"t": anchors[k], "v": vA[k]} for k in sorted(anchors)},
        "rollback_id": rollback_id,
        "prompt_shown": {"start": PREROLL[0] + 0.3, "typed_until": TARGET["A0"] - 0.4},
        "approved_hold": APPROVED_HOLD,
        "hook": {"start": HOOK[0], "end": HOOK[1], "lines": HOOK_LINES, "line_starts": HOOK_LINE_STARTS},
        "captions": captions,
        "end_card": {"start": END_CARD[0], "end": END_CARD[1], "headline": CLOSE_LINE, "run": run, "blocked": blocked,
                     "pills": pills, "repo": REPO},
    }
    bundle = {"meta": meta, "take_start": take_start, "events": events}

    with open(os.path.join(out, "bundle.json"), "w", encoding="utf-8") as f:
        json.dump(bundle, f, ensure_ascii=False)
    with open(os.path.join(out, "timeline.json"), "w", encoding="utf-8") as f:
        json.dump(timeline, f, ensure_ascii=False, indent=1)
    # The hook as burned in: the first line alone, then both.
    cues = [(HOOK[0] + HOOK_LINE_STARTS[i], HOOK_LINE_STARTS[i + 1] if i + 1 < len(HOOK_LINES) else HOOK[1],
             "\n".join(HOOK_LINES[:i + 1])) for i in range(len(HOOK_LINES))]
    # The last hook line stays as long as a caption must, counted as the viewer draws it: fully in after
    # its fade-in (0.25 s), until the hook fades out (its last 0.25 s).
    if HOOK[1] - 0.25 - (HOOK[0] + HOOK_LINE_STARTS[-1] + 0.25) < 2.5 - 1e-6:
        die("the last hook line is on screen for less than 2.5 s")
    cues += [(c["start"], c["end"], c["text"]) for c in captions]
    cues.append((END_CARD[0], END_CARD[1], "\n".join([CLOSE_LINE, f"{blocked} / {run} red-team attacks blocked",
                                                     " · ".join(pills), REPO])))
    srt = "guard-video.srt" if args.final else "test-video.srt"
    if not args.final and os.path.exists(os.path.join(out, "guard-video.srt")):
        die(f"{out} holds the product video's guard-video.srt; plan a test into another directory")
    with open(os.path.join(out, srt), "w", encoding="utf-8") as f:
        for i, (a, b, text) in enumerate(cues, 1):
            f.write(f"{i}\n{srt_time(a)} --> {srt_time(b)}\n{text}\n\n")

    print(f"plan: mode {mode}, {len(events)} events, duration {total:.1f} s")
    for k in sorted(anchors):
        print(f"  {k} real +{anchors[k] - anchors['A0']:6.1f} s  ->  video {vA[k]:5.1f} s")
    for g in segs:
        lab = f"  [{g['label']}]" if g["label"] else ""
        print(f"  video {g['v0']:5.1f}-{g['v1']:5.1f}  real +{g['r0'] - anchors['A0']:6.1f} .. +{g['r1'] - anchors['A0']:6.1f}  x{g['speed']:.2f}{lab}")
    print(f"  wrote {out}/bundle.json, timeline.json, {srt}")


if __name__ == "__main__":
    main()
