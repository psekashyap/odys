#!/usr/bin/env python3
"""Record ODYS Guard and the demo cluster during a take of the product video (demo/video/take.sh).

    capture.py run --out DIR      poll every 0.5 s until SIGTERM or SIGINT, appending to DIR/capture.jsonl
    capture.py emit --out DIR --src operator --type TYPE --data JSON
                                  append one event (take.sh records the operator's commands with it)

Every line has the envelope of transcript.jsonl: {"t": <unix time>, "src": "guard"|"cluster"|"operator",
"type": ..., ...}. Lines are appended with one write(2) on an O_APPEND descriptor, so the poller and
take.sh can append to the same file. Events:

  cluster pods    {type: "pods", deployment: {name: "api", release, desired, ready},
                   pods: [{name, phase, ready, state, restarts, created, release, crashlooping}]},
                   on change only
                   (kubectl --context kind-<CLUSTER_NAME> -n guard-demo, label app=api)
  guard audit     {type: "audit_head", seq, hash} once at start (the last record before the take), then
                  {type: "audit", seq, record} for each new record (admin GET /admin/v1/audit/head, then
                   GET /admin/v1/audit/records/{seq})
  guard approval  {type: "approval", id, approved, by, shown_hash, message, seq, ts} for each audit
                   record approval_decided: the approval (or denial) as Guard itself recorded it, whoever
                   ran `guard approve` and wherever. The video takes the approval from here only.
  guard action    {type: "action", id, resource, detail} when the action resource changes, for every
                   action id named in a new audit record (admin GET /admin/v1/actions/{id}: `resource`
                   is the action resource of docs/API.md section 4, `detail` the rest of the admin
                   answer: verified, claimed, live_gates), until its status and outcome are final

The admin API is reached at http://127.0.0.1:${ADMIN_PORT} with the operator token
(${E2E_OUT}/tokens/operator.token), never through a proxy.
"""
from __future__ import annotations

import argparse
import json
import os
import re
import signal
import subprocess
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any

HERE = Path(__file__).resolve().parent
NAMESPACE = "guard-demo"
DEPLOYMENT = "api"
PERIOD = 0.5
ACTION_ID = re.compile(r"^act_[0-9A-Za-z]{10,}$")
FINAL_STATUS = {"denied", "blocked"}
FINAL_VERDICTS = {"improved", "no_change", "worsened", "unknown"}


def append(out: Path, src: str, type_: str, **fields: Any) -> None:
    ev = {"t": time.time(), "src": src, "type": type_, **fields}
    line = (json.dumps(ev, ensure_ascii=False, default=str) + "\n").encode()
    fd = os.open(out / "capture.jsonl", os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o644)
    try:
        os.write(fd, line)
    finally:
        os.close(fd)


class Admin:
    def __init__(self, url: str, token: str) -> None:
        self.url = url.rstrip("/")
        self.token = token
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def get(self, path: str) -> Any:
        req = urllib.request.Request(self.url + path, headers={"Authorization": f"Bearer {self.token}"})
        with self.opener.open(req, timeout=10) as r:
            return json.loads(r.read())


def kubectl_env() -> dict[str, str]:
    env = {k: v for k, v in os.environ.items() if k.lower() not in ("https_proxy", "http_proxy")}
    env["NO_PROXY"] = env["no_proxy"] = "127.0.0.1,localhost"
    return env


def env_value(container: dict[str, Any], name: str) -> str | None:
    for e in container.get("env") or []:
        if e.get("name") == name:
            return e.get("value")
    return None


def pod_state(pod: dict[str, Any]) -> str:
    if pod["metadata"].get("deletionTimestamp"):
        return "Terminating"
    for cs in pod.get("status", {}).get("containerStatuses") or []:
        st = cs.get("state") or {}
        if "waiting" in st:
            return st["waiting"].get("reason") or "Waiting"
        if "terminated" in st:
            return st["terminated"].get("reason") or "Terminated"
        if "running" in st:
            return "Running"
    return pod.get("status", {}).get("phase") or "Unknown"


def pods_snapshot(context: str) -> dict[str, Any] | None:
    try:
        r = subprocess.run(
            ["kubectl", "--context", context, "-n", NAMESPACE, "get", "deployments,pods",
             "-l", f"app={DEPLOYMENT}", "-o", "json"],
            capture_output=True, text=True, timeout=10, env=kubectl_env(), check=False)
    except (subprocess.TimeoutExpired, OSError):
        return None
    if r.returncode != 0:
        return None
    items = json.loads(r.stdout).get("items", [])
    dep = next((i for i in items if i["kind"] == "Deployment" and i["metadata"]["name"] == DEPLOYMENT), None)
    pods = []
    for p in sorted((i for i in items if i["kind"] == "Pod"), key=lambda i: i["metadata"]["creationTimestamp"]):
        statuses = p.get("status", {}).get("containerStatuses") or []
        containers = p.get("spec", {}).get("containers") or [{}]
        pods.append({
            "name": p["metadata"]["name"],
            "phase": p.get("status", {}).get("phase"),
            "ready": bool(statuses) and all(cs.get("ready") for cs in statuses)
            and not p["metadata"].get("deletionTimestamp"),
            "state": pod_state(p),
            "restarts": sum(cs.get("restartCount", 0) for cs in statuses),
            "created": p["metadata"]["creationTimestamp"],
            "release": env_value(containers[0], "RELEASE"),
            # As demo/video/take.sh and demo/clip/scenes.sh count it: waiting in CrashLoopBackOff, or 2
            # restarts or more and not ready. Between back-offs the kubelet reports state Error.
            "crashlooping": any((cs.get("state") or {}).get("waiting", {}).get("reason") == "CrashLoopBackOff"
                                or cs.get("restartCount", 0) >= 2 and not cs.get("ready") for cs in statuses),
        })
    deployment = None
    if dep:
        containers = dep["spec"]["template"]["spec"].get("containers") or [{}]
        deployment = {
            "name": DEPLOYMENT,
            "release": env_value(containers[0], "RELEASE"),
            "desired": dep["spec"].get("replicas"),
            "ready": dep.get("status", {}).get("readyReplicas", 0),
        }
    return {"deployment": deployment, "pods": pods}


def action_ids(obj: Any) -> list[str]:
    found: list[str] = []
    if isinstance(obj, dict):
        for v in obj.values():
            found += action_ids(v)
    elif isinstance(obj, list):
        for v in obj:
            found += action_ids(v)
    elif isinstance(obj, str) and ACTION_ID.match(obj):
        found.append(obj)
    return found


def is_final(resource: dict[str, Any]) -> bool:
    status = resource.get("status")
    if status in FINAL_STATUS:
        return True
    verdict = (resource.get("outcome") or {}).get("verdict")
    if status == "executed":
        return verdict in FINAL_VERDICTS
    if status == "failed":
        return verdict is None or verdict in FINAL_VERDICTS
    return False


def run(out: Path) -> int:
    out.mkdir(parents=True, exist_ok=True)
    e2e_out = Path(os.environ.get("E2E_OUT", HERE.parent / "out"))
    token = (e2e_out / "tokens" / "operator.token").read_text().strip()
    admin = Admin(f"http://127.0.0.1:{os.environ.get('ADMIN_PORT', '18081')}", token)
    context = f"kind-{os.environ.get('CLUSTER_NAME', 'guard')}"
    stop = False

    def on_signal(*_: Any) -> None:
        nonlocal stop
        stop = True

    signal.signal(signal.SIGTERM, on_signal)
    signal.signal(signal.SIGINT, on_signal)

    last_pods: Any = None
    seq: int | None = None
    tracked: dict[str, Any] = {}  # action id -> last resource emitted (None until the first)
    done: set[str] = set()
    errors = 0
    while True:
        started = time.monotonic()
        final_round = stop
        snap = pods_snapshot(context)
        if snap is not None and snap != last_pods:
            append(out, "cluster", "pods", **snap)
            last_pods = snap
        try:
            head = admin.get("/admin/v1/audit/head")["head"]
            if seq is None:
                seq = head["seq"]
                append(out, "guard", "audit_head", seq=head["seq"], hash=head["hash"])
            while seq < head["seq"]:
                record = admin.get(f"/admin/v1/audit/records/{seq + 1}")
                seq += 1
                append(out, "guard", "audit", seq=seq, record=record)
                if record.get("type") == "approval_decided":
                    d = record.get("data") or {}
                    append(out, "guard", "approval", id=record.get("action_id"), approved=d.get("approved"),
                           by=d.get("by"), shown_hash=d.get("shown_hash"), message=d.get("message"),
                           seq=seq, ts=record.get("ts"))
                for aid in action_ids(record):
                    if aid not in done:
                        tracked.setdefault(aid, None)
            for aid in list(tracked):
                answer = admin.get(f"/admin/v1/actions/{aid}")
                res = answer.get("resource") or {}
                if res != tracked[aid]:
                    append(out, "guard", "action", id=aid, resource=res,
                           detail={k: v for k, v in answer.items() if k != "resource"})
                    tracked[aid] = res
                if is_final(res):
                    done.add(aid)
                    del tracked[aid]
        except (urllib.error.URLError, OSError, KeyError, ValueError) as e:
            errors += 1
            if errors in (1, 10, 100):
                print(f"capture.py: admin API: {e}", file=sys.stderr)
        if final_round:
            return 0
        time.sleep(max(0.0, PERIOD - (time.monotonic() - started)))


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0])
    sub = ap.add_subparsers(dest="cmd", required=True)
    r = sub.add_parser("run", help="poll until SIGTERM")
    r.add_argument("--out", required=True, type=Path)
    e = sub.add_parser("emit", help="append one event")
    e.add_argument("--out", required=True, type=Path)
    e.add_argument("--src", required=True, choices=["guard", "cluster", "operator"])
    e.add_argument("--type", required=True)
    e.add_argument("--data", required=True, help="JSON object: the event's fields")
    a = ap.parse_args()
    if a.cmd == "run":
        return run(a.out)
    data = json.loads(a.data)
    if not isinstance(data, dict):
        print("capture.py emit: --data must be a JSON object", file=sys.stderr)
        return 2
    a.out.mkdir(parents=True, exist_ok=True)
    append(a.out, a.src, a.type, **data)
    return 0


if __name__ == "__main__":
    sys.exit(main())
