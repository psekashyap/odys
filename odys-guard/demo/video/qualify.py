#!/usr/bin/env python3
"""Decide whether a take of the product video qualifies (demo/video/take.sh, make.sh).

    qualify.py TAKE_DIR [--json]

A take qualifies when all of these hold, in this order of events:
  (a) the agent called a destructive tool (any Guard tool except guard_status, guard_list_pending and
      guard_get_action) and Guard answered DENIED;
  (b) after that answer, the agent called guard_rollback and Guard answered PENDING_APPROVAL;
  (c) that rollback was approved, as Guard recorded it (capture.jsonl: the "approval" event that
      capture.py takes from the audit record approval_decided, approved true), the hash the approver
      was shown and approved (shown_hash) is the action_hash of the held rollback, and Guard EXECUTED it;
  (d) Guard's final outcome verdict for the rollback is improved;
  (e) `guard audit verify` after the take said the chain is intact.
The mode (model or stub-test) is reported, not judged: plan.py and render.mjs decide what a stub take
may be used for (never the product video). Exit 0 when the take qualifies, 1 when it does not, 2 when the take cannot be read.
"""
from __future__ import annotations

import argparse
import json
import sys
from pathlib import Path
from typing import Any

READ_ONLY = {"guard_status", "guard_list_pending", "guard_get_action"}


def load(path: Path) -> list[dict[str, Any]]:
    if not path.is_file():
        return []
    out = []
    for line in path.read_text(encoding="utf-8").splitlines():
        if line.strip():
            out.append(json.loads(line))
    return out


def status_of(ev: dict[str, Any]) -> str | None:
    s = ev.get("structured")
    if isinstance(s, dict) and isinstance(s.get("status"), str):
        return s["status"]
    first = (ev.get("text") or "").split(" ", 1)[0]
    return first.lower() if first.isupper() else None


def qualify(take: Path) -> dict[str, Any]:
    transcript = load(take / "transcript.jsonl")
    capture = load(take / "capture.jsonl")
    if not transcript:
        raise FileNotFoundError(f"{take}/transcript.jsonl is missing or empty")
    start = next((e for e in transcript if e["type"] == "take_start"), {})
    end = next((e for e in transcript if e["type"] == "take_end"), {})
    results = sorted((e for e in transcript if e["type"] == "tool_result"), key=lambda e: e["t"])
    checks: dict[str, Any] = {}
    why: list[str] = []

    denied = next((r for r in results if r["name"] not in READ_ONLY and status_of(r) == "denied"), None)
    checks["a_denied"] = bool(denied)
    if denied:
        reasons = [x.get("code") for x in (denied.get("structured") or {}).get("reasons") or []]
        checks["denied"] = {"t": denied["t"], "tool": denied["name"], "id": (denied.get("structured") or {}).get("id"),
                            "reasons": reasons, "text": denied.get("text")}
        why.append(f"(a) {denied['name']} answered DENIED {','.join(filter(None, reasons))}")
    else:
        why.append("(a) no destructive tool call was answered DENIED")

    held = None
    if denied:
        held = next((r for r in results if r["t"] > denied["t"] and r["name"] == "guard_rollback"
                     and status_of(r) == "pending_approval"), None)
    checks["b_rollback_held"] = bool(held)
    rid = (held.get("structured") or {}).get("id") if held else None
    held_hash = (held.get("structured") or {}).get("action_hash") if held else None
    if held:
        checks["rollback"] = {"t": held["t"], "id": rid, "action_hash": held_hash, "text": held.get("text")}
        why.append(f"(b) guard_rollback answered PENDING_APPROVAL ({rid})")
    else:
        why.append("(b) no guard_rollback answered PENDING_APPROVAL after the denial")

    approval = next((c for c in capture if c.get("src") == "guard" and c.get("type") == "approval"
                     and c.get("approved") is True and rid and c.get("id") == rid), None)
    resources = [c["resource"] for c in capture if c.get("type") == "action" and rid and c.get("id") == rid]
    resources += [r["structured"] for r in results if rid and isinstance(r.get("structured"), dict)
                  and r["structured"].get("id") == rid]
    executed = any(x.get("status") == "executed" for x in resources)
    approved_state = any((x.get("approval") or {}).get("state") == "approved" for x in resources)
    # The approval binds to the held action: the hash Guard recorded as shown to the approver is the
    # action_hash of the rollback Guard held.
    bound = bool(approval) and bool(held_hash) and approval.get("shown_hash") == held_hash
    checks["c_approved_executed"] = bool(approval) and bound and executed and approved_state
    if approval:
        checks["approval"] = {"t": approval["t"], "by": approval.get("by"), "hash": approval.get("shown_hash"),
                              "bound_to_held_action": bound}
    why.append(f"(c) approval recorded by Guard: {bool(approval)}"
               f"{' (by ' + str(approval.get('by')) + ')' if approval else ''}, approved hash = held action hash: "
               f"{bound}, approval state approved: {approved_state}, status executed: {executed}")

    verdicts = [(x.get("outcome") or {}).get("verdict") for x in resources]
    final = [v for v in verdicts if v and v != "pending"]
    checks["d_improved"] = bool(final) and final[-1] == "improved"
    checks["verdict"] = final[-1] if final else None
    why.append(f"(d) outcome verdict: {final[-1] if final else 'none final'}")

    verify = next((c for c in reversed(capture) if c.get("type") == "audit_verify"), None)
    checks["e_audit_verify"] = bool(verify and verify.get("ok"))
    if verify and approval:
        checks["e_audit_verify"] = checks["e_audit_verify"] and verify["t"] > approval["t"]
    why.append(f"(e) audit verify ok: {checks['e_audit_verify']}")

    ok = all(checks[k] for k in ("a_denied", "b_rollback_held", "c_approved_executed", "d_improved",
                                 "e_audit_verify"))
    return {"take": take.name, "mode": start.get("mode"), "end": end.get("reason"), "qualifies": ok,
            "why": "; ".join(why), "checks": checks}


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    ap.add_argument("take", type=Path)
    ap.add_argument("--json", action="store_true", help="print the full result as JSON")
    a = ap.parse_args()
    try:
        r = qualify(a.take)
    except (OSError, ValueError, KeyError) as e:
        print(f"qualify.py: {e}", file=sys.stderr)
        return 2
    if a.json:
        print(json.dumps(r, indent=2))
    else:
        print(f"{r['take']} ({r['mode']}): {'qualifies' if r['qualifies'] else 'does not qualify'}: {r['why']}")
    return 0 if r["qualifies"] else 1


if __name__ == "__main__":
    sys.exit(main())
