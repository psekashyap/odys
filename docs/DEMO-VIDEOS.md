# Demo videos

Two videos made from live recordings ([LIVE-VALIDATION.md](LIVE-VALIDATION.md) rows 42, 43, 45 and 46). They are not in
the repository: they, their stills and the raw footage live in `~/odys-v1-out/demo/` (`final-v2/` the videos, `raw/`
the recordings, `tools/` the recorders and the renderer).

| File | Format | Content |
|---|---|---|
| `final-v2/odys-reel.mp4` | 1080x1350, 48 s, no audio | service-errors (2026-12-11): detected, LOW restart by itself, credited; postgres-lock-contention (2026-12-10): HIGH request, approved by the owner, executed, credited; two safety beats (2026-12-11); numbers; end card |
| `final-v2/odys-walkthrough.mp4` | 1920x1080, 3:24, no audio | problem; architecture (five parts); LOW fix live; HIGH fix live with approval; evaluation (sealed scorecard, the PARTIAL grade, an incident report excerpt); safety (expired request, refusal on stale telemetry, formal verification); scale (84 services); numbers |
| `final-v2/*.srt`, `final-v2/thumbnail.png` (1280x720), `final-v2/frames/` | | captions; thumbnail; 6 frames per video and 4 per video at 360 px wide |
| `final-v2/NUMBERS.md` | | every number on screen with its source |

## Which episode each beat shows

Each beat's label names its own episode date and scenario; no beat implies it came from another run.

| Beat | Episode | Row |
|---|---|---|
| LOW fix: failing service, detection, hypotheses, decision timeline, error band, Replay topology, verdict | service-errors, 2026-12-11, ep-b21c7c04ff93e126263f | 43 |
| HIGH fix: pending request, modal, owner's approval, execution, recovery, verdict, scorecard, incident report | postgres-lock-contention, 2026-12-10, ep-b6e400f4de12718ca725 (that day's UI, before the live panels) | 42 |
| "Nobody approved: it expired, nothing ran" | postgres-lock-contention, 2026-12-11, ep-a20341db9df3d030824d | 45 |
| "Right diagnosis; stale telemetry: refused" | postgres-lock-contention, 2026-12-11, ep-450da0357eb2a86ed84f | 46 |

## How it was recorded

`odys ui up` while `odys run` ran, recorded full screen at 1920x1080 by a recorder that follows the action from the page
itself (world, sparklines and timeline while the fault develops; Brain thoughts when the incident opens; the decision
timeline as governance acts; the pending request and its modal, opened for display only and closed without a decision).
After the seal: Replay > World and symptoms (topology with call edges), the completed Live view, and the evaluator's
verdict. The project owner approves or denies from their own browser; nothing in the recording path decides a request.

## On-screen clean-up

Readable at 360 px: each key beat zooms to the active panel and states its recorded values in large type. The username
is shown as "owner"; the run command as `./odys run <scenario>` (the logging wrapper and the cluster-capacity line are
not shown); decision, request and incident hashes are faded. The recordings and sealed records are unchanged.

## Numbers on screen

| On screen | Source |
|---|---|
| detected in 28 s; LOW restart executed 03:58:16Z; recovered in 30 s, credited (service-errors) | row 43; the episode's SCORECARD.json |
| HIGH request, blast radius 1 pod, expires in 4:39; approved 15:35:02Z, 80 s after the request; executed (connector journal #220); recovered in 30 s, credited | row 42 and its note; the approvals record |
| sealed scorecard: valid episode, recovery verified, cleanup clean, 97 guard checks, 0 breaching | row 42 (Guard column); the episode's SCORECARD.md |
| PARTIAL: cause and action right, not every evidence claim verified | the episode's SEQUENCE-EVALUATION.json (EVIDENCE_FIDELITY_UNVERIFIED) |
| request expired 04:54:10Z, nothing ran | row 45 |
| pre-check refused on stale telemetry | row 46 |
| 14 of 14 scenarios with a valid live run | LIVE-VALIDATION.md tally |
| 84 services; detected in 27 s, recovered in 30 s, credited | [SCALE.md](SCALE.md), "The largest fault episode" |
| 26,913,550 distinct states, no violation; 2 race conditions; 20 mutants | [FORMAL-VERIFICATION.md](FORMAL-VERIFICATION.md) |
