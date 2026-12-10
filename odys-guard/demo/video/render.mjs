#!/usr/bin/env node
// Render the product video of one planned take (docs/DEMO.md, "The product video").
//
//   node demo/video/render.mjs PLAN_DIR OUT_DIR [--final] [--fps 30] [--stills 8,19,...] [--stills-only]
//   node demo/video/render.mjs --check        is Playwright with its Chromium usable? (exit 0 if so)
//
// PLAN_DIR holds bundle.json and timeline.json from demo/video/plan.py (and its .srt). The viewer
// (demo/viewer/) is opened in replay mode in headless Chromium at 1080x1350, device scale factor 1; for
// every frame at --fps, window.viewer.seek(t) renders it and a PNG screenshot is piped to ffmpeg:
// H.264, crf 18, yuv420p, faststart, no audio.
//
// With --final it writes the product video, OUT_DIR/guard-video.mp4 (and guard-video.srt, frames/), and
// refuses (exit 1, nothing written) unless the plan is final and the take is a real-agent take: mode
// "model" in take_start and meta.json, a requested model, a served_model on every call_end, no stub
// marker anywhere, no approval run by the script (the checks of plan.py --final, made again here); and
// unless the take qualifies: meta.json qualifies and fresh_install true, Guard's approval of the held
// rollback recorded, the last `guard audit verify` ok and after that approval, and the rollback's final
// outcome verdict improved.
// Without --final it writes OUT_DIR/test-video.mp4 (and test-video.srt), never guard-video.*, and refuses
// to write into demo/out/video/ itself, the product video's directory (stub renders go to
// demo/out/video/test/). Stills of the listed times go to OUT_DIR/frames/ (full size) and
// OUT_DIR/frames/phone/ (360 px wide, to check readability on a phone); earlier stills there are removed.
import http from "node:http";
import fs from "node:fs";
import path from "node:path";
import { spawn, spawnSync } from "node:child_process";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const viewerDir = path.resolve(here, "..", "viewer");
// The hook and the end card (thumbnails), each beat of the take, and the `guard show` review card.
const STILLS = [1.5, 8, 19, 31, 34, 44, 52, 57];
const FINAL_DIR = path.resolve(here, "..", "out", "video");
const STUB_MARKERS = ["[TEST STUB]", "stub-test", "auto-approved (stub test)", "[script test]", "script-test"];

function usage(msg) {
  if (msg) console.error(`render.mjs: ${msg}`);
  console.error("usage: node demo/video/render.mjs PLAN_DIR OUT_DIR [--final] [--fps N] [--stills t,t,...] [--stills-only]\n" +
    "       node demo/video/render.mjs --check");
  process.exit(2);
}
const args = process.argv.slice(2);
const pos = [];
let fps = null, stills = STILLS, stillsOnly = false, final = false, check = false;
for (let i = 0; i < args.length; i++) {
  const a = args[i];
  if (a === "--fps") fps = Number(args[++i]);
  else if (a === "--stills") stills = args[++i].split(",").filter(Boolean).map(Number);
  else if (a === "--stills-only") stillsOnly = true;
  else if (a === "--final") final = true;
  else if (a === "--check") check = true;
  else if (a === "-h" || a === "--help") usage();
  else if (a.startsWith("--")) usage(`unknown option ${a}`);
  else pos.push(a);
}

async function loadChromium() {
  let playwright;
  try { playwright = await import("playwright"); } catch {
    playwright = createRequire(import.meta.url)("playwright");
  }
  return playwright.chromium || (playwright.default && playwright.default.chromium);
}
if (check) {
  try {
    const b = await (await loadChromium()).launch();
    await b.close();
    console.log("render.mjs: Playwright and Chromium are usable");
    process.exit(0);
  } catch (e) {
    console.error("render.mjs: Playwright with Chromium is not usable: " + String(e && e.message || e).split("\n")[0]);
    process.exit(1);
  }
}
if (pos.length !== 2) usage();
const planDir = path.resolve(pos[0]);
const outDir = path.resolve(pos[1]);
for (const f of ["bundle.json", "timeline.json"]) {
  if (!fs.existsSync(path.join(planDir, f))) usage(`${planDir} has no ${f}: run demo/video/plan.py first`);
}
const bundle = JSON.parse(fs.readFileSync(path.join(planDir, "bundle.json"), "utf8"));
const timeline = JSON.parse(fs.readFileSync(path.join(planDir, "timeline.json"), "utf8"));
// Why the take is not a real-agent take (empty when it is): plan.py's not_real_agent, again.
function notRealAgent(b) {
  const why = [], ts = b.take_start || {}, meta = b.meta || {}, ev = b.events || [];
  if (ts.mode !== "model") why.push(`take_start mode is ${JSON.stringify(ts.mode)}, not "model"`);
  if (meta.mode !== "model") why.push(`meta.json mode is ${JSON.stringify(meta.mode)}, not "model"`);
  if (!ts.model_requested) why.push("no model was requested");
  const ends = ev.filter((e) => e.type === "call_end");
  if (!ends.length) why.push("no model call");
  else if (!ends.every((e) => e.served_model)) why.push("a call_end without a served_model");
  if (ev.some((e) => e.type === "approval_command")) why.push("an approval was run by the script (approval_command)");
  const text = JSON.stringify([b.take_start, b.meta, ev]);
  const found = STUB_MARKERS.filter((m) => text.includes(m));
  if (found.length) why.push("stub markers in the take: " + found.join(", "));
  return why;
}
// Why the take may not become the product video although it is a real-agent take (empty when it may):
// plan.py's not_qualified, checked again on the bundle.
function notQualified(b, rid) {
  const why = [], meta = b.meta || {}, ev = b.events || [];
  if (meta.qualifies !== true) why.push(`meta.json qualifies is ${JSON.stringify(meta.qualifies)}, not true`);
  if (meta.fresh_install !== true) why.push(`meta.json fresh_install is ${JSON.stringify(meta.fresh_install)}, not true`);
  if (!rid) { why.push("the plan names no held rollback"); return why; }
  const approval = ev.find((e) => e.type === "approval" && e.src === "guard" && e.approved === true && e.id === rid);
  if (!approval) why.push(`no approval of ${rid} recorded by Guard`);
  const verify = ev.filter((e) => e.type === "audit_verify").pop();
  if (!verify || verify.ok !== true) why.push("the last guard audit verify did not say the chain is intact");
  else if (approval && !(verify.t > approval.t)) why.push("guard audit verify ran before the approval");
  const verdicts = ev.map((e) => (e.type === "action" && e.id === rid ? e.resource
    : e.type === "tool_result" && e.structured && e.structured.id === rid ? e.structured : null))
    .map((r) => r && r.outcome && r.outcome.verdict).filter((v) => v && v !== "pending");
  const verdict = verdicts.length ? verdicts[verdicts.length - 1] : null;
  if (verdict !== "improved") why.push(`the rollback's final outcome verdict is ${JSON.stringify(verdict)}, not "improved"`);
  return why;
}
const problems = notRealAgent(bundle);
const unqualified = notQualified(bundle, timeline.rollback_id);
if (final && (problems.length || unqualified.length || timeline.final !== true)) {
  console.error("render.mjs: refusing to write the product video: " +
    (problems.length ? "not a real-agent take: " + problems.join("; ")
      : unqualified.length ? unqualified.join("; ") : "the plan is not final (plan.py --final)"));
  process.exit(1);
}
if (!final && outDir === FINAL_DIR) {
  console.error(`render.mjs: refusing to write a test render into ${FINAL_DIR}, the product video's directory; use ${path.join(FINAL_DIR, "test")}`);
  process.exit(1);
}
const isModel = final;
const base = final ? "guard-video" : "test-video";
fps = fps || timeline.fps || 30;
const duration = timeline.duration;

const chromium = await loadChromium();

// A local server for the viewer files and the plan (the page fetches the bundle and the timeline).
const TYPES = { ".html": "text/html; charset=utf-8", ".js": "text/javascript", ".css": "text/css", ".json": "application/json" };
const server = http.createServer((req, res) => {
  const u = new URL(req.url, "http://x");
  let root, rel;
  if (u.pathname.startsWith("/viewer/")) { root = viewerDir; rel = u.pathname.slice(8); }
  else if (u.pathname.startsWith("/plan/")) { root = planDir; rel = u.pathname.slice(6); }
  else { res.writeHead(404).end(); return; }
  const file = path.resolve(root, decodeURIComponent(rel));
  if (!file.startsWith(root + path.sep) || !fs.existsSync(file) || !fs.statSync(file).isFile()) { res.writeHead(404).end(); return; }
  res.writeHead(200, { "Content-Type": TYPES[path.extname(file)] || "application/octet-stream", "Cache-Control": "no-store" });
  fs.createReadStream(file).pipe(res);
});
await new Promise((r) => server.listen(0, "127.0.0.1", r));
const port = server.address().port;

fs.mkdirSync(path.join(outDir, "frames", "phone"), { recursive: true });
for (const d of [path.join(outDir, "frames"), path.join(outDir, "frames", "phone")]) {
  for (const f of fs.readdirSync(d)) if (/^t[0-9.]+\.png$/.test(f)) fs.rmSync(path.join(d, f));
}
const browser = await chromium.launch();
let failed = null;
try {
  const page = await browser.newPage({ viewport: { width: 1080, height: 1350 }, deviceScaleFactor: 1 });
  const errors = [];
  page.on("pageerror", (e) => errors.push(String(e)));
  page.on("console", (m) => { if (m.type() === "error") errors.push(m.text()); });
  await page.goto(`http://127.0.0.1:${port}/viewer/index.html?replay=/plan/bundle.json&timeline=/plan/timeline.json`);
  await page.waitForFunction(() => window.viewer && window.viewer.ready);
  const info = await page.evaluate(() => window.viewer.ready);
  if (errors.length) throw new Error("viewer errors: " + errors.join("; "));
  const shot = async (t) => { await page.evaluate((v) => window.viewer.seek(v), t); return page.screenshot({ type: "png" }); };

  // Stills first: quick to look at, and they fail early if the viewer is broken.
  for (const t of stills) {
    const png = await shot(t);
    const name = `t${t.toFixed(2).padStart(5, "0")}.png`;
    fs.writeFileSync(path.join(outDir, "frames", name), png);
    const r = spawnSync("ffmpeg", ["-v", "error", "-y", "-i", "pipe:0", "-vf", "scale=360:-1:flags=lanczos", path.join(outDir, "frames", "phone", name)], { input: png });
    if (r.status !== 0) throw new Error("ffmpeg (phone still): " + r.stderr);
  }
  console.log(`render: ${stills.length} stills in ${path.join(outDir, "frames")} (mode ${info.mode})`);

  if (!stillsOnly) {
    const mp4 = path.join(outDir, `${base}.mp4`);
    const ff = spawn("ffmpeg", ["-v", "error", "-y", "-f", "image2pipe", "-framerate", String(fps), "-c:v", "png", "-i", "pipe:0",
      "-c:v", "libx264", "-preset", "medium", "-crf", "18", "-pix_fmt", "yuv420p", "-movflags", "+faststart", "-an", mp4],
      { stdio: ["pipe", "inherit", "inherit"] });
    const done = new Promise((res, rej) => ff.on("close", (c) => (c === 0 ? res() : rej(new Error("ffmpeg exited " + c)))));
    const n = Math.round(duration * fps);
    const t0 = Date.now();
    for (let i = 0; i < n; i++) {
      const png = await shot(i / fps);
      if (!ff.stdin.write(png)) await new Promise((r) => ff.stdin.once("drain", r));
      if (i % (fps * 5) === 0) process.stdout.write(`\rrender: frame ${i}/${n} (${((Date.now() - t0) / 1000).toFixed(0)} s)`);
    }
    ff.stdin.end();
    await done;
    process.stdout.write("\n");
    if (errors.length) throw new Error("viewer errors: " + errors.join("; "));
    for (const ext of [".srt"]) {
      const src = path.join(planDir, base + ext);
      if (fs.existsSync(src)) fs.copyFileSync(src, path.join(outDir, base + ext));
    }
    console.log(`render: wrote ${mp4} (${n} frames at ${fps} fps)${isModel ? "" : " — a test render, not the product video"}`);
  }
} catch (e) {
  failed = e;
} finally {
  await browser.close();
  server.close();
}
if (failed) { console.error("render.mjs: " + (failed.stack || failed)); process.exit(1); }
