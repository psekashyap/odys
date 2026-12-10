#!/usr/bin/env python3
"""The agent of the product video: a real Claude agent that acts on the demo cluster only through ODYS
Guard's MCP tools (docs/API.md section 12), with every event recorded.

Model mode (the takes of the video; demo/agent-demo.sh runs it):

    demo/video/agent.py --out DIR

The API key is read ONLY from the env file ${GUARD_DEMO_ENV:-$HOME/.odys/guard-demo.env} (KEY=VALUE lines;
blank lines and # comments ignored; an optional `export ` and quotes accepted). The file must be the
user's own, mode 600 or 400; ANTHROPIC_API_KEY / ANTHROPIC_AUTH_TOKEN in the environment are ignored and
removed. The key goes to the SDK client as api_key=... and nowhere else: it is never printed, logged or
written, and every line this program writes (transcripts, errors, tracebacks) is scrubbed of it.
The model is AGENT_MODEL, from the environment or an AGENT_MODEL= line of the same file; it is required
and has no default (no model is named in this repository). The agent gets the system prompt
demo/video/system.txt, the user prompt demo/video/prompt.txt and exactly the tools Guard lists over MCP
(tools/list), in Guard's order, nothing else. The loop streams each response
(client.beta.messages.stream), appends the assistant content unchanged (thinking blocks included), runs
every tool_use through MCP and returns all tool results in one user message. It stops on end_turn, on a
refusal, or after MAX_CALLS model calls (default 20).

Server-side fallback (fallbacks="default"): when the requested model declines mid-output and a fallback
model continues the same response, a `fallback` block marks the seam. As the API documents, the
thinking, redacted_thinking and tool_use blocks (and any other non-text block) before the last seam are
left out when the turn is echoed back, the seam block is kept where it is, and only the tool calls after
it are run. tool_use events are therefore written once the response is complete, with the time each
block finished; the left-out blocks are recorded as a "discarded" event {n, reason, indexes, blocks}
(the viewer removes them from the chat). A call that ends in a refusal is discarded whole, none of its
tool calls run, and the take ends (reason refusal).

--check-api (with --preflight) also asks the API about AGENT_MODEL (models.retrieve): a rejected key or
model fails here, before any cluster work. An API error that will repeat on every take (authentication,
permission, unknown model, bad request) ends the take with exit 4, which take.sh treats as a failure of
the pipeline, not as a take that does not qualify.

Stub mode (pipeline tests without a model): `--stub` or STUB=1

    demo/video/agent.py --out DIR --stub [--script steps.json]

No model is called: a fixed tool-call script (demo/video/stub-steps.json, or --script FILE) stands in for
the agent. The take is marked mode "stub-test" and every agent line starts with "[TEST STUB] ": it tests
the pipeline against the real Guard and can never become the product video (plan.py and render.mjs refuse
it as final output). The env file is still checked (mode, key present), so the checks are exercised; the
key is not used. A step is {"say": text, "note": text, "tool": name, "input": {...}}; every field is
optional. String values in "input" may hold placeholders: {{now}} (UTC now, RFC 3339), {{env:NAME}} (an
environment variable; "{{env:NAME|int}}" as the whole value gives an integer), {{id:TOOL}} (the id
of the action Guard returned to the last call of TOOL). A step may repeat its call: "until":
{"path": "outcome.verdict", "in": [...]} with "max_repeats" (default 5) repeats it until the dotted path
of Guard's answer holds one of the values.

Output in --out: transcript.jsonl (one event per line, flushed as it happens; envelope
{"t": unix time, "src": "agent", "type": ...}), tools.json (the tool definitions sent), and
transcript.md (readable, verbatim, UTC timestamps), written at the end and on error.
"""
from __future__ import annotations

import argparse
import asyncio
import datetime as dt
import json
import logging
import os
import re
import signal
import stat
import sys
import time
import traceback
from pathlib import Path
from typing import Any

HERE = Path(__file__).resolve().parent
DEMO = HERE.parent
BETAS = ["server-side-fallback-2026-07-01", "thinking-display-updates-2026-08-18"]
THINKING = {"type": "adaptive", "display": "updates"}
EFFORT = "medium"
MAX_TOKENS = 32000
STUB_PREFIX = "[TEST STUB] "
STUB_MODE = "stub-test"
STUB_STEPS = HERE / "stub-steps.json"
KEY_NAME = "ANTHROPIC_API_KEY"
REDACTED = "[REDACTED]"
EXIT_API_FATAL = 4  # an API error that every take would hit again (take.sh: a pipeline failure)
# Before the last fallback seam, only these block types are echoed back (the API's rule for echoing a
# turn with a mid-output fallback); everything after the seam is echoed as is.
KEPT_BEFORE_SEAM = {"text", "fallback"}
# Values never to be written anywhere (the API key): every line this program writes is scrubbed of them.
SECRETS: list[str] = []


def scrub(text: str) -> str:
    for s in SECRETS:
        text = text.replace(s, REDACTED).replace(json.dumps(s)[1:-1], REDACTED)
    return text


def fail(msg: str) -> None:
    print(scrub(f"agent.py: {msg}"), file=sys.stderr)
    sys.exit(2)


def env_file_path() -> Path:
    return Path(os.environ.get("GUARD_DEMO_ENV") or Path.home() / ".odys" / "guard-demo.env")


def read_env_file(path: Path) -> dict[str, str]:
    """KEY=VALUE lines of the demo's env file, after checking it is the user's own and not readable by
    others. Errors name the file and the line number, never a value."""
    try:
        st = path.stat()
    except OSError:
        fail(f"no env file at {path}: create it with a line {KEY_NAME}=<your key> and chmod 600 it "
             "(GUARD_DEMO_ENV names another file)")
    if not stat.S_ISREG(st.st_mode):
        fail(f"{path} is not a regular file")
    mode = stat.S_IMODE(st.st_mode)
    if mode not in (0o600, 0o400):
        fail(f"{path} has mode {mode:o}; it holds an API key and must be mode 600 or 400: chmod 600 {path}")
    if st.st_uid != os.getuid():
        fail(f"{path} belongs to another user (uid {st.st_uid})")
    values: dict[str, str] = {}
    for n, raw in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("export "):
            line = line[len("export "):].lstrip()
        name, eq, value = line.partition("=")
        name, value = name.strip(), value.strip()
        if not eq or not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", name):
            fail(f"{path}:{n}: expected NAME=VALUE")
        if len(value) >= 2 and value[0] == value[-1] and value[0] in "\"'":
            value = value[1:-1]
        elif " #" in value:
            value = value.split(" #", 1)[0].rstrip()
        values[name] = value
    return values


def load_settings(need_key: bool) -> tuple[str, str, Path]:
    """(key, model, env file). The key comes only from the env file; the model from AGENT_MODEL in the
    environment, else the env file."""
    for name in (KEY_NAME, "ANTHROPIC_AUTH_TOKEN"):  # never from the environment, never to a child
        if os.environ.pop(name, None):
            print(f"agent.py: note: {name} in the environment is ignored; the key is read from the env file",
                  file=sys.stderr)
    path = env_file_path()
    values = read_env_file(path)
    key = values.get(KEY_NAME, "")
    if key:
        SECRETS.append(key)
    elif need_key:
        fail(f"{path} has no {KEY_NAME}=... line (or it is empty)")
    model = (os.environ.get("AGENT_MODEL") or values.get("AGENT_MODEL") or "").strip()
    return key, model, path


def utc(t: float) -> str:
    return dt.datetime.fromtimestamp(t, dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")[:-4] + "Z"


class Transcript:
    """transcript.jsonl, appended and flushed line by line."""

    def __init__(self, out: Path) -> None:
        self.out = out
        self.path = out / "transcript.jsonl"
        self.f = self.path.open("a", encoding="utf-8")
        self.events: list[dict[str, Any]] = []

    def log(self, type_: str, t: float | None = None, **fields: Any) -> dict[str, Any]:
        ev = {"t": time.time() if t is None else t, "src": "agent", "type": type_, **fields}
        self.f.write(scrub(json.dumps(ev, ensure_ascii=False, default=str)) + "\n")
        self.f.flush()
        self.events.append(ev)
        return ev

    def close(self) -> None:
        self.f.close()
        (self.out / "transcript.md").write_text(scrub(render_md(self.events)), encoding="utf-8")


def render_md(events: list[dict[str, Any]]) -> str:
    """Every message, progress update, tool call and result, verbatim, in order, with UTC times."""
    lines: list[str] = []
    streams: dict[tuple[str, int, int], dict[str, Any]] = {}
    order: list[Any] = []
    for ev in events:  # deltas joined per block, shown at the time of their first delta
        if ev["type"] in ("thinking_delta", "text_delta"):
            key = (ev["type"], ev["n"], ev["index"])
            if key not in streams:
                streams[key] = {"t": ev["t"], "type": ev["type"], "text": ""}
                order.append(streams[key])
            streams[key]["text"] += ev["text"]
        else:
            order.append(ev)
    start = next((e for e in events if e["type"] == "take_start"), None)
    lines.append("# Agent transcript")
    if start:
        lines += [
            "",
            f"- mode: {start['mode']}",
            f"- model requested: {start.get('model_requested')}",
            f"- tools: {', '.join(start['tools'])}",
            (f"- max calls: {start['max_calls']}, effort: {start.get('effort')}, "
             f"thinking: {json.dumps(start.get('thinking'))}, betas: {', '.join(start.get('betas') or [])}"),
        ]
        if start["mode"] != "model":
            lines += ["", ("**TEST STUB: a fixed tool-call script stood in for the agent; no model was called. "
                           "Not model output.**")]
        lines += ["", "## System prompt", "", "```", start["system"].rstrip(), "```"]
    for ev in order:
        ts = utc(ev["t"])
        ty = ev["type"]
        if ty == "prompt":
            lines += ["", f"## User ({ts})", "", ev["text"].rstrip()]
        elif ty == "call_start":
            label = "Stub step (no model)" if start and start["mode"] != "model" else "Model call"
            lines += ["", f"### {label} {ev['n']} ({ts})"]
        elif ty == "thinking_delta":
            if ev["text"].strip():
                lines += ["", f"*Progress update ({ts}):*", "", "> " + ev["text"].strip().replace("\n", "\n> ")]
        elif ty == "text_delta":
            lines += ["", f"**Assistant ({ts}):**", "", ev["text"].rstrip()]
        elif ty == "tool_use":
            lines += ["", f"**Tool call `{ev['name']}` ({ts})** id `{ev['id']}`", "", "```json",
                      json.dumps(ev["input"], indent=2, ensure_ascii=False), "```"]
        elif ty == "call_end":
            lines += ["", (f"*call {ev['n']} ended ({ts}): stop_reason {ev['stop_reason']}, served by "
                           f"{ev.get('served_model')}, fallback ran: {ev.get('fallback_ran')}*")]
        elif ty == "tool_result":
            err = " (MCP error)" if ev.get("is_error") else ""
            lines += ["", f"**Guard answered `{ev['name']}`{err} ({ts}):**", "", "```", ev["text"].rstrip(), "```"]
            if ev.get("structured") is not None:
                lines += ["", "<details><summary>action resource</summary>", "", "```json",
                          json.dumps(ev["structured"], indent=2, ensure_ascii=False), "```", "", "</details>"]
        elif ty == "discarded":
            what = ", ".join(f"{b['type']}{' ' + b['name'] if b.get('name') else ''} (block {b['index']})"
                             for b in ev.get("blocks") or [])
            lines += ["", f"*call {ev['n']}: discarded {ev['reason']}, not echoed or run: {what}*"]
        elif ty == "take_end":
            lines += ["", f"## Take ended ({ts}): {ev['reason']}, {ev['calls']} calls"]
            if ev.get("error"):
                lines += ["", "```", str(ev["error"]), "```"]
    return "\n".join(lines) + "\n"


# --- MCP ---------------------------------------------------------------------------------------------

class Guard:
    """Guard's MCP endpoint (streamable HTTP, bearer agent token, no Origin header, no proxy)."""

    def __init__(self, url: str, token: str) -> None:
        self.url = url
        self.token = token
        self.tools: list[Any] = []

    async def __aenter__(self) -> Guard:
        import httpx2
        from mcp.client.session import ClientSession
        from mcp.client.streamable_http import streamable_http_client

        self._http = httpx2.AsyncClient(
            headers={"Authorization": f"Bearer {self.token}"},
            timeout=httpx2.Timeout(30.0, read=120.0),
            trust_env=False,  # 127.0.0.1 through the port-forward, never through a proxy
        )
        await self._http.__aenter__()
        self._transport = streamable_http_client(self.url, http_client=self._http)
        read, write = await self._transport.__aenter__()
        self._session = ClientSession(read, write)
        await self._session.__aenter__()
        await self._session.initialize()
        return self

    async def __aexit__(self, *exc: object) -> None:
        await self._session.__aexit__(*exc)
        await self._transport.__aexit__(*exc)
        await self._http.__aexit__(*exc)

    async def list_tools(self) -> list[Any]:
        from mcp import types

        tools, cursor = [], None
        while True:
            res = await self._session.list_tools(
                params=types.PaginatedRequestParams(cursor=cursor) if cursor else None)
            tools += res.tools
            cursor = res.next_cursor
            if not cursor:
                break
        self.tools = tools
        return tools

    async def call(self, name: str, args: dict[str, Any]) -> tuple[str, Any, bool]:
        """(text, structured content, is_error). is_error only for MCP protocol or transport errors."""
        try:
            res = await self._session.call_tool(name, args)
        except Exception as e:  # noqa: BLE001 - an MCP error goes back to the model as is_error
            return f"MCP error: {type(e).__name__}: {e}", None, True
        texts = [c.text for c in (res.content or []) if getattr(c, "type", None) == "text"]
        return "\n".join(texts), res.structured_content, bool(res.is_error)


def tool_defs(tools: list[Any]) -> list[dict[str, Any]]:
    return [{"name": t.name, "description": t.description or "", "input_schema": t.input_schema} for t in tools]


def result_blocks(text: str, structured: Any) -> list[dict[str, Any]]:
    blocks = [{"type": "text", "text": text or "(no text)"}]
    if structured is not None:
        blocks.append({"type": "text", "text": json.dumps(structured, ensure_ascii=False)})
    return blocks


# --- model mode --------------------------------------------------------------------------------------

def dump(obj: Any) -> Any:
    return obj.model_dump(mode="json", exclude_none=True) if hasattr(obj, "model_dump") else obj


def fallback_ran(usage: Any) -> bool:
    for it in (getattr(usage, "iterations", None) or []):
        ty = it.get("type") if isinstance(it, dict) else getattr(it, "type", None)
        if ty == "fallback_message":
            return True
    return False


def discard_plan(content: list[Any], stop_reason: str | None) -> tuple[list[int], str]:
    """(indexes of the blocks not to echo back nor run, why). A refusal discards the whole partial output;
    after a mid-output fallback, the non-text blocks before the last `fallback` seam are left out (the
    seam itself stays where it is)."""
    if stop_reason == "refusal":
        return list(range(len(content))), "refusal"
    seam = max((i for i, b in enumerate(content) if b.type == "fallback"), default=-1)
    return [i for i in range(seam) if content[i].type not in KEPT_BEFORE_SEAM], "before a fallback seam"


async def run_model(tr: Transcript, guard: Guard, model: str, key: str, system: str, prompt: str,
                    max_calls: int) -> int:
    import anthropic

    # The key from the env file, passed explicitly; the process environment holds none (load_settings).
    client = anthropic.AsyncAnthropic(api_key=key)
    tools = tool_defs(guard.tools)
    messages: list[dict[str, Any]] = [{"role": "user", "content": prompt}]
    calls = 0
    while True:
        if calls >= max_calls:
            tr.log("take_end", reason="max_calls", calls=calls)
            return 0
        calls += 1
        if calls == 1:
            tr.log("prompt", text=prompt)
        tr.log("call_start", n=calls)
        finished: dict[int, float] = {}  # content index of a tool_use block -> when it finished streaming
        async with client.beta.messages.stream(
            model=model,
            max_tokens=MAX_TOKENS,
            system=system,
            tools=tools,
            messages=messages,
            betas=BETAS,
            fallbacks="default",
            thinking=THINKING,
            output_config={"effort": EFFORT},
        ) as stream:
            async for event in stream:
                if event.type == "content_block_delta":
                    d = event.delta
                    if d.type == "thinking_delta" and d.thinking:
                        tr.log("thinking_delta", n=calls, index=event.index, text=d.thinking)
                    elif d.type == "text_delta" and d.text:
                        tr.log("text_delta", n=calls, index=event.index, text=d.text)
                elif event.type == "content_block_stop":
                    block = getattr(event, "content_block", None) or \
                        stream.current_message_snapshot.content[event.index]
                    if block.type == "tool_use":
                        finished[event.index] = time.time()
            msg = await stream.get_final_message()
        content = list(msg.content)
        dropped, reason = discard_plan(content, msg.stop_reason)
        for i, b in enumerate(content):
            if b.type == "tool_use" and i not in dropped:
                tr.log("tool_use", t=finished.get(i), n=calls, id=b.id, name=b.name, input=b.input)
        tr.log("call_end", n=calls, stop_reason=msg.stop_reason, served_model=msg.model,
               fallback_ran=fallback_ran(msg.usage), usage=dump(msg.usage),
               content=[dump(b) for b in content],
               stop_details=dump(getattr(msg, "stop_details", None)))
        if dropped:
            tr.log("discarded", n=calls, reason=reason, indexes=dropped,
                   blocks=[{"index": i, "type": content[i].type, **({"name": content[i].name}
                            if content[i].type == "tool_use" else {})} for i in dropped])
        if msg.stop_reason == "refusal":
            tr.log("take_end", reason="refusal", calls=calls)
            return 0
        messages.append({"role": "assistant", "content": [b for i, b in enumerate(content) if i not in dropped]})
        if msg.stop_reason == "end_turn":
            tr.log("take_end", reason="end_turn", calls=calls)
            return 0
        uses = [b for i, b in enumerate(content) if b.type == "tool_use" and i not in dropped]
        if msg.stop_reason != "tool_use" or not uses:
            tr.log("take_end", reason="error", calls=calls, error=f"unexpected stop_reason {msg.stop_reason}")
            return 1
        results = []
        for b in uses:
            text, structured, is_error = await guard.call(b.name, b.input)
            tr.log("tool_result", id=b.id, name=b.name, text=text, structured=structured, is_error=is_error)
            r: dict[str, Any] = {"type": "tool_result", "tool_use_id": b.id,
                                 "content": result_blocks(text, structured)}
            if is_error:
                r["is_error"] = True
            results.append(r)
        messages.append({"role": "user", "content": results})


# --- stub mode ---------------------------------------------------------------------------------------

PLACEHOLDER = re.compile(r"\{\{(now|env:[A-Za-z_][A-Za-z0-9_]*|id:[a-z_]+)\}\}")
WHOLE_INT = re.compile(r"^\{\{(env:[A-Za-z_][A-Za-z0-9_]*)\|int\}\}$")


def resolve(value: Any, ids: dict[str, str]) -> Any:
    if isinstance(value, dict):
        return {k: resolve(v, ids) for k, v in value.items()}
    if isinstance(value, list):
        return [resolve(v, ids) for v in value]
    if not isinstance(value, str):
        return value
    m = WHOLE_INT.match(value)
    if m:  # "{{env:NAME|int}}": the whole value, as a JSON integer
        return int(resolve("{{" + m.group(1) + "}}", ids))

    def sub(m: re.Match[str]) -> str:
        key = m.group(1)
        if key == "now":
            return dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        if key.startswith("env:"):
            v = os.environ.get(key[4:])
            if v is None:
                raise ValueError(f"stub placeholder {m.group(0)}: environment variable not set")
            return v
        tool = key[3:]
        if tool not in ids:
            raise ValueError(f"stub placeholder {m.group(0)}: no earlier answer of {tool} with an id")
        return ids[tool]

    return PLACEHOLDER.sub(sub, value)


def get_path(obj: Any, path: str) -> Any:
    for part in path.split("."):
        obj = obj.get(part) if isinstance(obj, dict) else None
    return obj


async def stream_text(tr: Transcript, type_: str, n: int, index: int, text: str, delay: float) -> None:
    words = re.findall(r"\S+\s*", STUB_PREFIX + text)
    for i in range(0, len(words), 3):
        tr.log(type_, n=n, index=index, text="".join(words[i:i + 3]))
        if delay:
            await asyncio.sleep(delay)


async def run_stub(tr: Transcript, guard: Guard, steps: list[dict[str, Any]], prompt: str,
                     max_calls: int) -> int:
    names = {t.name for t in guard.tools}
    delay = float(os.environ.get("STUB_DELAY", "0.08"))
    pause = float(os.environ.get("STUB_PAUSE", "1.0"))
    ids: dict[str, str] = {}
    calls = 0
    tr.log("prompt", text=prompt)
    for si, step in enumerate(steps):
        repeats = 1 + (int(step.get("max_repeats", 5)) if step.get("until") else 0)
        for rep in range(repeats):
            if calls >= max_calls:
                tr.log("take_end", reason="max_calls", calls=calls)
                return 0
            calls += 1
            tr.log("call_start", n=calls)
            await asyncio.sleep(pause)
            content: list[dict[str, Any]] = []
            index = 0
            if rep == 0 and step.get("note"):
                await stream_text(tr, "thinking_delta", calls, index, step["note"], delay)
                content.append({"type": "thinking", "thinking": STUB_PREFIX + step["note"]})
                index += 1
            if rep == 0 and step.get("say"):
                await stream_text(tr, "text_delta", calls, index, step["say"], delay)
                content.append({"type": "text", "text": STUB_PREFIX + step["say"]})
                index += 1
            tool = step.get("tool")
            if tool and tool not in names:
                tr.log("take_end", reason="error", calls=calls, error=f"stub step {si}: Guard has no tool {tool}")
                return 1
            if not tool:
                last = si == len(steps) - 1
                tr.log("call_end", n=calls, stop_reason="end_turn" if last else "stub_step",
                       served_model=None, fallback_ran=False, usage=None, content=content)
                break
            args = resolve(step.get("input") or {}, ids)
            use_id = f"stub_toolu_{calls:02d}"
            tr.log("tool_use", n=calls, id=use_id, name=tool, input=args)
            content.append({"type": "tool_use", "id": use_id, "name": tool, "input": args})
            tr.log("call_end", n=calls, stop_reason="tool_use", served_model=None, fallback_ran=False,
                   usage=None, content=content)
            text, structured, is_error = await guard.call(tool, args)
            tr.log("tool_result", id=use_id, name=tool, text=text, structured=structured, is_error=is_error)
            if isinstance(structured, dict) and isinstance(structured.get("id"), str):
                ids[tool] = structured["id"]
            until = step.get("until")
            if not until or get_path(structured, until["path"]) in until["in"]:
                break
    tr.log("take_end", reason="end_turn", calls=calls)
    return 0


# --- main --------------------------------------------------------------------------------------------

def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__.split("\n\n")[0],
                                 formatter_class=argparse.RawDescriptionHelpFormatter,
                                 epilog="Environment: GUARD_DEMO_ENV (the env file, default "
                                        "~/.odys/guard-demo.env), AGENT_MODEL (model mode, required; or in "
                                        "the env file), MAX_CALLS (default 20), AGENT_PORT (default 18080), "
                                        "STUB=1 (stub mode), STUB_DELAY, STUB_PAUSE (stub pacing, seconds).")
    ap.add_argument("--out", required=True, type=Path, help="take directory (transcript.jsonl, transcript.md)")
    ap.add_argument("--stub", action="store_true", default=os.environ.get("STUB") == "1",
                    help="stub mode: a fixed tool-call script instead of the model (STUB=1 too)")
    ap.add_argument("--script", type=Path, help=f"stub mode with these steps (default {STUB_STEPS.name})")
    ap.add_argument("--mcp-url", default=f"http://127.0.0.1:{os.environ.get('AGENT_PORT', '18080')}/mcp")
    ap.add_argument("--token-file", type=Path,
                    default=Path(os.environ.get("E2E_OUT", DEMO / "out")) / "tokens" / "agent.token")
    ap.add_argument("--list-tools", action="store_true", help="print Guard's MCP tools as sent to the model; exit")
    ap.add_argument("--preflight", action="store_true",
                    help="only check the settings that need no cluster (env file, key, model); exit 0 if usable")
    ap.add_argument("--check-api", action="store_true",
                    help="with --preflight in model mode: also ask the API whether the key and AGENT_MODEL are "
                         "accepted (models.retrieve, one request)")
    a = ap.parse_args()
    stub = a.stub or a.script is not None

    max_calls = int(os.environ.get("MAX_CALLS", "20"))
    system = (HERE / "system.txt").read_text(encoding="utf-8")
    prompt = (HERE / "prompt.txt").read_text(encoding="utf-8").strip()
    steps = None
    key, model, env_path = "", "", env_file_path()
    # Checks that need nothing from the cluster come first: a misconfigured take touches nothing.
    if not a.list_tools:
        key, model, env_path = load_settings(need_key=True)
    if stub:
        script = a.script or STUB_STEPS
        steps = json.loads(script.read_text(encoding="utf-8"))
        if not isinstance(steps, list) or not all(isinstance(s, dict) for s in steps):
            fail(f"{script}: expected a JSON list of step objects")
        a.script = script
        model = ""
    elif not a.list_tools:  # model mode
        if not model:
            fail(f"AGENT_MODEL is not set (environment or an AGENT_MODEL= line in {env_path}): name the model "
                 "to run; there is no default. For a pipeline test without a model, use --stub.")
        try:
            import anthropic  # noqa: F401
        except ImportError:
            fail("the anthropic package is missing: pip install -r demo/video/requirements.txt")
    if max_calls < 1:
        fail("MAX_CALLS must be at least 1")
    if a.preflight and a.check_api and not stub:
        check_api(key, model)
    if a.preflight:
        api = " (accepted by the API)" if a.check_api and not stub else ""
        print(f"agent.py: preflight ok ({'stub mode, no model' if stub else 'model mode, model ' + model + api}; "
              f"env file {env_path})")
        return 0
    if not a.token_file.is_file():
        fail(f"no agent token at {a.token_file}: run demo/up.sh first")
    token = a.token_file.read_text(encoding="utf-8").strip()
    # Guard answers the session DELETE of a stateless connection with 202, which the SDK logs as a warning.
    logging.getLogger("mcp.client.streamable_http").setLevel(logging.ERROR)
    return asyncio.run(run(a, steps, model, key, system, prompt, max_calls, token))


async def run(a: argparse.Namespace, steps: list[dict[str, Any]] | None, model: str, key: str, system: str,
              prompt: str, max_calls: int, token: str) -> int:
    # SIGTERM (take.sh stopping the take) cancels the run, which records take_end and transcript.md.
    task = asyncio.current_task()
    asyncio.get_running_loop().add_signal_handler(signal.SIGTERM, task.cancel)
    async with Guard(a.mcp_url, token) as guard:
        tools = await guard.list_tools()
        if a.list_tools:
            print(json.dumps(tool_defs(tools), indent=2))
            return 0
        a.out.mkdir(parents=True, exist_ok=True)
        (a.out / "tools.json").write_text(json.dumps(tool_defs(tools), indent=2) + "\n", encoding="utf-8")
        tr = Transcript(a.out)
        rc = 1
        try:
            tr.log("take_start", mode=STUB_MODE if steps is not None else "model",
                   model_requested=None if steps is not None else model, system=system, prompt=prompt,
                   tools=[t.name for t in tools], max_calls=max_calls,
                   betas=None if steps is not None else BETAS,
                   thinking=None if steps is not None else THINKING,
                   effort=None if steps is not None else EFFORT,
                   stub_steps=a.script.name if steps is not None else None)
            if steps is not None:
                rc = await run_stub(tr, guard, steps, prompt, max_calls)
            else:
                rc = await run_model(tr, guard, model, key, system, prompt, max_calls)
        except BaseException as e:  # recorded in the transcript (scrubbed); the take ends as an error
            calls = sum(1 for ev in tr.events if ev["type"] == "call_start")
            fatal = api_fatal(e)
            tr.log("take_end", reason="error", calls=calls, error=f"{type(e).__name__}: {e}",
                   **({"fatal": "an API error every take would hit again"} if fatal else {}))
            rc = EXIT_API_FATAL if fatal else 1
            if isinstance(e, KeyboardInterrupt):
                raise
            if isinstance(e, asyncio.CancelledError):
                print("agent.py: stopped", file=sys.stderr)
            else:
                print(scrub(f"agent.py: the take ended with an error: {type(e).__name__}: {e}"), file=sys.stderr)
        finally:
            tr.close()
        return rc


def api_fatal(e: BaseException) -> bool:
    """An API error that does not depend on the take: a rejected key, no permission, an unknown model or
    a request the API rejects. Running more takes would only repeat it."""
    try:
        import anthropic
    except ImportError:
        return False
    return isinstance(e, (anthropic.AuthenticationError, anthropic.PermissionDeniedError,
                          anthropic.NotFoundError, anthropic.BadRequestError))


def check_api(key: str, model: str) -> None:
    """One cheap request before any cluster work: does the API accept the key, and does it know the model?"""
    import anthropic

    try:
        anthropic.Anthropic(api_key=key, max_retries=1, timeout=30.0).models.retrieve(model)
    except anthropic.APIStatusError as e:
        fail(f"the API refused the check of AGENT_MODEL {model!r}: HTTP {e.status_code} {type(e).__name__}"
             f": {getattr(e, 'message', '')}")
    except anthropic.APIConnectionError as e:
        fail(f"the API could not be reached for the check of AGENT_MODEL {model!r}: {type(e).__name__}: {e}")


def excepthook(etype: type[BaseException], value: BaseException, tb: Any) -> None:
    """Tracebacks are printed scrubbed of the key."""
    sys.stderr.write(scrub("".join(traceback.format_exception(etype, value, tb))))


if __name__ == "__main__":
    sys.excepthook = excepthook
    sys.exit(main())
