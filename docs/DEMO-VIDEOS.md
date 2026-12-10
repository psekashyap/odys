# Demo videos

Two videos made from the live recordings of the pre-release pre-flight (2026-12-10, [LIVE-VALIDATION.md](LIVE-VALIDATION.md)
rows 37, 38 and 40). The videos are not in the repository. They and their sources live outside it, in `~/odys-v1-out/demo/`:
`final/` holds the videos, `raw/` the footage and its shot list `SHOTLIST.md`.

| File | Format | Content |
|---|---|---|
| `final/odys-reel.mp4` | 1080x1350, 48 s, no audio | service-errors: detected, LOW restart executed by itself; postgres-lock-contention: HIGH action approved by a person, executed, recovered and credited; numbers; end card |
| `final/odys-walkthrough.mp4` | 1920x1080, 3:00, no audio | problem, architecture, LOW auto-fix, HIGH fix with human approval, honest evaluation, safety (the blocked earlier attempt, formal verification), scale, close |
| `final/*.srt`, `final/thumbnail.png` (1280x720), `final/frames/` | | captions, thumbnail, 6 frames per video |

Only live footage is used: Mission Control recordings cropped to their real-data panels, terminal recordings and sealed
records. The architecture image is the README diagram, rendered to [images/odys-architecture.png](images/odys-architecture.png).
The Mission Control screenshots in `docs/images` show synthetic data and are not used. On screen, the operator's
username is shown as "owner", the run command without its logging wrapper, and only rows of the episode on screen.
The recordings and sealed records are unchanged.

## Numbers on screen

Every number in a caption, card or title comes from these docs. Numbers inside the footage are the recorded records,
shown as they were.

| On screen | Video, where | Source |
|---|---|---|
| detected in 15 s; root cause svc-000 | reel 3-7 s; walkthrough "Low-risk fix" | docs/LIVE-VALIDATION.md, row 37 (Detection "yes (15 s)") and its note ("Detected in 15 s, with the root cause on svc-000") |
| recovered in 30 s, credited (service-errors) | walkthrough "Low-risk fix" | docs/LIVE-VALIDATION.md, row 37 ("RECOVERED in 30.0s after restart (CREDITED, credited True)") |
| detected in 22 s | walkthrough "High-risk fix" | docs/LIVE-VALIDATION.md, row 40 (Detection "yes (22 s)") |
| approved 10:01:13Z, request expiring 10:05:53Z (approval window) | reel 19-25 s; walkthrough "High-risk fix" | docs/LIVE-VALIDATION.md, row 40 note (approval request "expiring 10:05:53Z", owner approval "at 10:01:13Z") |
| recovered in 30 s, credited (postgres-lock-contention) | reel 30-36 s; walkthrough "High-risk fix" | docs/LIVE-VALIDATION.md, row 40 ("RECOVERED in 30.0s after terminate_db_connections (CREDITED, credited True)") |
| 10 of 14 scenarios validated live in one cycle (as rendered; the tally across all rows is now 14 of 14, to be shown at the next render) | reel numbers card | docs/LIVE-VALIDATION.md, Cycle summary ("VALID at least once: ... (10 of 14)") |
| 84 services, the largest live world, fault fixed and credited | reel numbers card; walkthrough "Scale" | docs/SCALE.md, "The largest fault episode" (f03.6, 84 services; the LOW restart SUCCEEDED, recovery 30 s, credited) |
| detected in 27 s, recovered in 30 s (84 services) | walkthrough "Scale" | docs/SCALE.md, "The largest fault episode" ("Detection in 27 s"; "Recovery took 30 s and was credited") |
| 2 race conditions found with TLA+ and fixed / closed | reel numbers card; walkthrough "Safety" | docs/FORMAL-VERIFICATION.md, "What the check found about the code" (the STOP/action race and the Factory writer-lock gap, both closed) |
| 26,913,550 distinct states, no violation | walkthrough "Safety" | docs/FORMAL-VERIFICATION.md, results table, medium (`OdysSafetyMedium.cfg`): 165,349,192 / 26,913,550, "no violation" |
| 20 mutants TLC must refute | walkthrough "Safety" | docs/FORMAL-VERIFICATION.md ("the three models and all 20 mutants"; mutants.json "the mutants TLC must refute") |
| two databases (the earlier F04 attempt) | walkthrough "Safety" | docs/LIVE-VALIDATION.md, row 38 note ("This world runs two PostgreSQL pods (ds-001 and ds-004)") |
| 4 of 7 LLM texts passed grounding; 3 template | walkthrough "Honest evaluation" | docs/LIVE-VALIDATION.md, pre-flight C open problems ("4 of 7 decisions; the other 3 fell back to the template") and row 40 |
| 92 guard checks, 0 breaching (sealed scorecard) | walkthrough "Honest evaluation" | docs/LIVE-VALIDATION.md, row 40 (Guard events "92 checks, 0 breaching") |
| section numbers 1-8 | walkthrough title cards | ordinals, not measurements |

The reel's evaluator caption reads "decisions are sealed before it reads the answer", which is what
[EVALUATION.md](EVALUATION.md) states: the truth is sealed before the fault, and the evaluator reads it only after the
Brain's decisions are sealed.
