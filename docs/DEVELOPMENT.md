# Development

This page covers the repository layout, the test runner and its public profile, and the rules for changing code.
Installation is in [QUICKSTART.md](QUICKSTART.md).

## Repository layout

```text
odys                     the entry point (bash): routing, option allowlist, protected output paths
odys.env.example         every setting and its default
apps/
  odys-brain/            the Brain: detection, hypotheses, investigation, sealed decisions (Python)
  odys-models/           the six model streams: features, trust, parity gates, SHADOW scoring (Python; no artifacts)
  odys-cli/              launch path, live observer, post-seal pipeline, replay, reports, setup and status tools (Python)
  odys-mission-control/  the two servers (Go) and the web interface (React, TypeScript)
  odys-reports/          incident reports (`odys report <EPISODE>`): report input, template, grounded narrator, providers
contracts/               JSON Schemas, seal rules and examples for the shared records
factory/                 the Factory control plane, governance and the connector Engine, the evaluator
                         (decision_eval.py, post_seal_leakage.py), model authority, episode science;
                         local_env.py is the local environment (`odys up`, `odys run`), on top of lab_env.py;
                         build_manifest.py the build of this checkout (`odys setup`); policy/ the default safety,
                         remediation and model-authority policies; profiles/ the run profiles; local_seeds.py the seed
                         management, on top of the planner's seed stream
arena/                   the arena executor (Go module): worlds, traffic, faults, telemetry, guard bridge, cleanup
tools/guard/             the resource guard
tools/runner/            the stage runner, its episode launcher and Prometheus export
tools/drivers/           the traffic drivers of the provider and bad-deploy families
tools/data-quality/      the stage-evidence data-quality, training-eligibility and corpus tools
tools/build/             the module-cache verifier
tools/check/             the test runner and its manifests
tools/odys-hold/         the host hold protocol and the portable lock runner
tools/package/           the reproducible package builder
docs/                    these documents
```

## Naming

A file, directory, package or test is named for what it does: `quiescence`, `slotadmission`, `episode_import.py`,
`test_deployment_autonomy.py`. Names do not carry the day, phase, revision, defect or review round they were written
in (`d9_`, `day5_`, `zz_`, `v2_`, `rev3`, `c13_`, `def033_`, `seq2_`).

- Python modules: snake_case, named by responsibility (`episode_import.py`).
- Go packages: short lowercase nouns (`quiescence`). Go files: named by their content.
- Tests: `test_<module>.py` and `<file>_test.go`, named after what they test.
- Test data folders: named by the case they cover.
- Binaries: kebab-case (`odys-brain-server`).
- Docs: one topic per doc.
- Never: dates, day, phase, finding or version codes, review ids, or `zz_` prefixes.

A version stays in a name only where it is data that something else reads:

- schema and record ids (`arena.d9.q01.v4`, `day8-eng.c3.stage-evidence-dq.v4`);
- campaign ids (`D7F4_CONTINUOUS_PRODUCTION_V1`) and the file names a sealed authority records inside its bytes; the
  embedded files themselves have plain names (`production/configs/continuous-production.json`,
  `production/novelty/historical-worlds.json`), and one table per package maps each recorded name to its file;
- the interface revision of the older example sets a test still reads (`factory/iface/examples-1.0` to `examples-1.5`);
- sealed or hash-pinned evidence and the model-root keys of a trained model;
- the fast-check ids in `tools/check/manifest.json`, which reports and CI refer to.

The tool files under `tools/guard`, `tools/runner`, `tools/drivers` and `tools/data-quality` are staged into an episode
by content hash: the arena executor and the data-quality authorities check their bytes. Change them only on purpose,
and record the new hash where it is pinned. Their usage lines and docstrings keep the names they were sealed with.

The Go module paths are `github.com/psekashyap/odys/arena` and
`github.com/psekashyap/odys/apps/odys-mission-control`.

Not in this repository: the trained model artifacts and their research records, sealed lab evidence, the operator's
private lab release build, and the original application platform the project started from.

## The test runner

`./odys check` runs the items of a manifest (`tools/check/manifest.json`) and reports each as `PASS`, `FAIL`,
`TIMEOUT`, `NOT RUN` or `UNAVAILABLE`. Only `PASS` is green.

Before the first run, fetch every Go module the tests need (`./odys setup` fetches only what the demo builds, plus the
Go test toolchain; the check itself runs with the module proxy off), and optionally create the pinned model runtime:

```bash
export GOTOOLCHAIN=go1.24.0                  # go_toolchain of tools/check/manifest.json: the Go every Go test runs under
for m in arena apps/odys-mission-control; do (cd "$m" && go mod download && go list -deps -test ./... > /dev/null); done
./odys setup --models                        # optional: the pinned model runtime (Python 3.12.3; about 655 MB)
```

```bash
./odys check --list                          # the items and what each establishes
./odys check --profile export                # the public profile: every item that can run from this repository
./odys check --profile export --only brain-evaluation,governed-remediation
./odys check --profile export --only incident-reports
./odys check --profile export --out DIR      # keep the logs and ODYS-CHECK.json; DIR must lie outside the checkout
./odys check --profile export --jobs 2 --durations 30
```

`./odys check` runs `tools/check/fast_check.py` inside the hold watchdog and the shared heavy lock; use it rather than
calling the file directly. The options are `--list`, `--only ID,ID`, `--profile vm|ci|export`, `--jobs N` (default 4),
`--durations N`, `--out DIR` and `--manifest NAME.json` (a manifest in `tools/check/`, chosen by name). The items are
`imports`, `models-runtime-requirements`, `factory-contracts`, `governed-remediation`, `incident-reports`,
`d1-d2-regressions`, `scientific-replay`, `models-contract`, `models-prefix-invariance`, `models-formula-parity`,
`models-formula-shadow`, `models-formula-shadow-host`, `models-formula-agreement`, `models-training-source-fixtures`,
`brain-evaluation`, `mission-control-api`, `operator-commands`, `integration-tools`, `formal`,
`formal-conformance` and `self-observability`.

| Profile | Budget | What it runs |
|---|---|---|
| `vm` (the default) | 300 s | every item except `models-formula-agreement` and `models-training-source-fixtures`; the development VM, which holds the private research data |
| `ci` | 1,200 s | as `vm`, also without `models-formula-shadow-host` |
| `export` | 900 s | the `vm` items plus `arena-go` (every Go package of the arena module), with what needs private data declared unavailable; the profile for this repository and for CI |

Do not run a whole profile to test one change. Run the focused test files of what you changed
([Working on one component](#working-on-one-component)), or one item with `--only`.

CI (`.github/workflows/odys-check.yml`) runs `./odys check --profile export` on pull requests to `main`, on pushes to
`main` and by hand.

Rules the runner enforces:

- **Isolation.** Stand-ins that refuse are first on `PATH` for `kubectl`, `docker`, `kind`, `helm`, `sg`, `sudo`,
  `crictl` and `ctr`; `KUBECONFIG` points nowhere; the Go module proxy is off; the umask is 022. A test can never reach
  a cluster.
- **Skips are counted.** A suite must run at least one test, and a skipped test fails its item unless the manifest
  declares the exact number of skips and why. The declared counts are printed on every run.
- **NOT RUN is not a pass.** An item whose requirement is missing (for example the model runtime) is `NOT RUN`, and
  the run is not green.
- **A missing optional tool is UNAVAILABLE.** The `formal` item needs java and the TLC jar. Without them it is
  `UNAVAILABLE` in every profile that runs it and prints its fix (`python3 -I -B tools/formal/tlc.py fetch`). It is
  never counted as passed, and it does not make the run fail. See [FORMAL-VERIFICATION.md](FORMAL-VERIFICATION.md).
- **The lab store is untouched.** If a Factory store exists, its paths, sizes, modes and times are compared before and
  after; any change makes the run not green.
- **Exit status.** 0 green within the time budget; 1 not green; 2 the runner refused to start; 3 every item passed but
  the run exceeded the budget.

### Speed, slow tests and the quick local loop

The runner is built to finish the export profile in well under ten minutes on 4 CPUs:

- **Scheduling.** Items run on `--jobs` workers (default 4). The item with the longest limit (`arena-go`) starts
  first, and a worker never waits on a held `mutex`: it takes the next item whose mutex is free. Items that share a
  mutex still never overlap, and the busy-host guard is unchanged.
- **Go.** Every Go test runs under the toolchain the manifest pins (`go_toolchain`, go1.24.0: `GOTOOLCHAIN` is set to
  it whatever the caller's environment says), whichever `go` is on PATH: under go1.22 the arena's stepped test clock
  never advances (it does not recognise go1.22's goroutine wait states) and the episode-harness tests time out. An item
  whose pinned toolchain is not in the Go module cache is NOT RUN; `./odys setup` fetches it. The production build is
  unchanged: it builds with `GOTOOLCHAIN=local`, and `arena/go.mod` keeps `go 1.22` without a toolchain line (the
  planner requires it to be byte-identical to the release). `go test` runs with `-count=1` (every test runs, no cached
  results) and `-p` set to the number of CPUs.
  The eight longest arena packages are named first in the manifest, so they start first instead of running alone at
  the end. The build cache is Go's own (`GOCACHE`, by default `~/.cache/go-build`), so only the first run compiles the two
  Go modules (about 80 s of CPU for the arena module); later runs reuse the compiled packages. Keep that directory
  between runs (never inside the checkout); a fresh home directory on every run means a cold compile every time.
- **Episode-harness tests** run on the stepped clock (virtual time moves only when the harness is idle), not on a
  scaled wall clock, so a simulated 15-minute episode takes the real time its work takes.
- **Per-test parallelism.** The Python suites are plain `unittest` files run one after another inside an item; the
  items themselves run in parallel. pytest-xdist is not used: several suites start real `cli.py factory` children or
  check that the host is idle, so running their tests concurrently would break the mutex and busy-host isolation, and
  the runner judges an item by the exact `unittest` counts. Go packages run in parallel (`-p`), and the Mission Control
  web unit tests run their files in parallel on vitest's forks pool (`npm test`).
- **Timings.** `./odys check --profile export --durations 30` also lists the 30 slowest tests of the run (unittest
  `--durations`, Python 3.12 or later; `go test -json`) and records them in `ODYS-CHECK.json`.

A test that is slow for a reason that cannot be removed is marked `slow`. It always runs in `./odys check`, which
removes `ODYS_SKIP_SLOW` from every item's environment, and in a plain run of its file. Only a quick local loop skips
it:

```bash
ODYS_SKIP_SLOW=1 python3 -I -B tools/check/test_odys_cli.py   # Python: @slow('reason') from tools/check/slow.py
(cd arena && go test -short ./internal/factory/...)            # Go: if testing.Short() { t.Skip("slow: ...") }
```

Nothing new is needed to run the suite: the runner, the `slow` marker and the timings use the standard library;
`--durations` needs Python 3.12 or later.

### The public profile and its UNAVAILABLE declarations

The `export` profile is the one to use in this repository. It runs the product items plus every Go package of the
arena module (item `arena-go`), within a 900-second budget (measured on 2026-12-06 on 4 CPUs with a warm Go build cache:
408 s wall clock, set by `arena-go`). Tests that cannot run here are declared in
`tools/check/manifest.json` under `profiles.export.unavailable`, each by exact id and with its reason. They are
removed before the run and reported separately; they are never counted as passed, and a declaration that no longer
matches a test fails the run.

| Declared unavailable | Count | Why |
|---|---|---|
| whole items | 6 | `models-runtime-requirements`, `models-prefix-invariance`, `models-formula-shadow`, `models-formula-shadow-host`, `models-formula-agreement`, `models-training-source-fixtures`: they read the golden parity record, the model research records, private training data or the exact model runtime of the development host |
| commands inside items | 2 | two `models-contract` test files read the pinned model runtime manifest under `research/`, which is withheld |
| tests inside items | 61 | `models-contract` 29, `models-formula-parity` 12, `arena-go` 13, `brain-evaluation` 4, `mission-control-api` 2, `scientific-replay` 1: each reads private lab evidence, recorded fixtures bound to private seeds, or withheld research records |
| tests no item runs here | 17 | `unavailable_not_run`: tests of the whole items above and one Mission Control test that reads the real catalogue |

Declared skips are separate: tests that skip themselves unless their inputs are supplied. `arena-go` declares 47
(recorded lab evidence, live services, one helper process) and `mission-control-api` 32 (26 need root, the others a
pinned binary, a sealed evidence pack or genuine views).

`models-contract` is `NOT RUN` unless a Python 3.12.3 environment with exactly the packages of
`apps/odys-models/runtime-requirements.txt` exists (`./odys setup --models`, or `ODYS_MODELS_PYTHON`). Even then the
model streams abstain, because the artifacts are not published.

### Earlier measured results

These figures are history. They were measured on the first public export (2026-11-27, commit 6669b64) and on the 2026-12-03 baseline, before the repository
was restructured and before the items, declarations and tests above took their current form. The profile has not been
measured again on the current tree. One later `./odys check --profile export` run is recorded: on the lab host on
2026-12-10, in a shell with the operator's settings sourced and while tracked files were being edited, it was not green
(15 items, 9 PASS, 6 FAIL; [LIVE-VALIDATION.md](LIVE-VALIDATION.md), "Recorded runs before release, 2026-12-10, first
set", which also has the triage).

The figures below were measured at that export commit. The suites in this table were added or extended after it.
Their counts were measured on 2026-12-03 by running each file on its own. The 2026-11-27 profile table further down
does not include them; the baseline run after it does:

| Suite | Tests | Covers |
|---|---|---|
| `factory/tests/test_local_env.py` | 44 | the local environment on a simulated container runtime, including a start interrupted or failing during or after `kind create`, the held first signal, rollback only of what this start created, and the explanation of a leftover cluster |
| `factory/tests/test_local_seeds.py` | 34 | seed derivation (golden values), allocation, uniqueness across processes, the reservation contract, release and retirement, atomic consumption, explicit seeds and reproductions, a crashed holder and a killed planning run, plan records and their re-derivation |
| `factory/tests/test_record_integrity.py` | 27 | atomic, exclusive record publication: short writes, a full disk, failed flushes, missing permissions, a filesystem without hard links (refused); eight processes racing for one path, a reader polling during a slow write, writers killed mid-write; fractional-second timestamps; the heavy-lock path |
| `factory/tests/test_odys_spine.py` | 32 | the build manifest of `odys setup`, the default safety policy, the cluster slots of `odys up --clusters`, provider images, the F06 image verification, the run profiles, cluster capacity, the Factory child of `odys run`, the removed options, the F02 screen and the store created on first use |
| `factory/tests/test_scenario_names.py` | 10 | the plain scenario names: exactly the 14 offered scenarios, a name and its code resolving both ways, unknown names refused, no name inside a hashed registry, the Mission Control copy identical to the generated table, the `odys` help and the names table of SCENARIOS.md |
| `tools/check/test_odys_cli.py` | 39 | `odys setup`, `up`, `run`, `status`, `stop`, `down`, `rbac`, `approve`, `deny`, `pending`, `models parity`; the removed options and commands; the heavy lock on a host that has no lock file yet |

Measured on 2026-11-27 in a fresh clone of this repository with an empty home directory, after `./odys setup` and the
Go module step above, the Go module proxy off during the check, on an 8-CPU Linux host with no other heavy jobs. The
profile ran four times: once without the model runtime, then three times in a row after `./odys setup --models`.

| Item | Without the model runtime | With the model runtime (3 runs) | Tests |
|---|---|---|---|
| imports | PASS | PASS | - |
| `models-runtime-requirements` (was pins) | NOT RUN (model artifact not installed) | PASS | - |
| factory-contracts | PASS | PASS | 286 |
| governed-remediation | PASS | PASS | 156 |
| d1-d2-regressions | PASS | PASS | 80 |
| scientific-replay | PASS (1 test unavailable) | PASS | 194 |
| models-contract | NOT RUN: no model runtime | PASS (29 tests unavailable) | 11 |
| m5-gate (now `models-formula-parity`) | PASS (21 tests unavailable) | PASS | 26 |
| brain-evaluation | PASS (4 tests unavailable) | PASS | 335 |
| mission-control-api | PASS (2 tests unavailable, 29 declared skips) | PASS | 395 |
| operator-commands | PASS (1 test unavailable) | PASS | 117 |
| integration-tools | PASS | PASS | 84 |
| arena-go | PASS (15 tests unavailable, 90 declared skips) | PASS | 5,736 |

Without the model runtime the run reports 12 PASS and 1 NOT RUN (7,409 tests), which by the rules above is not green.
With the model runtime each of the three runs was GREEN: 13 PASS, 7,420 tests, about 17 minutes each.
The Mission Control web unit tests (78), typecheck, lint, API-type check and production build also passed in the same
clone (`cd apps/odys-mission-control/web && npm test && npm run typecheck && npm run lint && npm run check:api &&
npm run build`).

**Baseline run, 2026-12-03.** One run of the profile on the 2026-12-03 baseline tree (after the repairs to the local
lifecycle, the first world and the release builder), as an ordinary account in a cloud container with 4 CPUs and the
pinned model runtime: 12 PASS, 0 FAIL, 1 NOT RUN, 7,613 tests in about 17 minutes, so not GREEN. The NOT RUN was
`m5-gate` (now `models-formula-parity`), which then needed `/usr/bin/ssh-keygen`, and that container had none; it was a
missing host tool, not a test failure. Changed counts against the table above: factory-contracts 498 (the suites listed earlier), operator-commands
124, m5-gate not run; every other item as in the table. The container has no Docker daemon. `operator-commands` passed
there with a bound but non-listening socket at `/run/docker.sock`; without any socket, four of its tests in
`tools/check/test_odys_cli.py` fail, because the Factory route checks for Docker before anything else. The web checks
were not run in this baseline run.

**Episode-harness timing.** `TestHandoffKeepsTheCompoundScheduleAndOverlap` (`arena/internal/episodeharness`)
compares the schedules of two simulated runs. It used to run them on a scaled wall clock with a 2-second tolerance and
failed intermittently. It now runs both on a stepped clock that advances only when the harness is idle, and it requires
the schedules to be exactly equal. It passed 75 consecutive runs at 1, 2 and 8 CPUs, 15 under the race detector and 40
with eight CPU-bound processes competing. Since 2026-12-06 every episode-harness rig runs on the stepped clock, and a
test fails if the clock ever had to advance while the harness was still busy; the package went from about 470 s to
about 55 s of a check run, and passed three consecutive full-package runs on a loaded 4-CPU host.

## Working on one component

```bash
python3 -I -B apps/odys-brain/tests/test_brain.py                     # any Python suite runs by itself
python3 -I -B factory/tests/test_governance.py
python3 -I -B factory/tests/test_local_env.py              # the local environment; no Docker needed
python3 -I -B factory/tests/test_odys_spine.py                # setup, up --clusters, run --profile, policy, F02
python3 -I -B factory/tests/test_local_seeds.py            # seed allocation, reservation, consumption
python3 -I -B apps/odys-reports/tests/test_grounding.py     # incident reports: the narrator's strict grounding check
python3 -I -B contracts/test_contract_admission.py                       # two tests in test_contracts.py need the private model inventory
python3 -I contracts/odys_contracts.py check <record.json>            # VALID, or the list of problems
(cd arena && GOTOOLCHAIN=go1.24.0 GOPROXY=off go test -p 2 ./internal/brainview/...)   # the pinned Go test toolchain
(cd apps/odys-mission-control && umask 022 && go test ./internal/odysrec/...)
(cd apps/odys-mission-control/web && npx vitest run)
```

- Mission Control's Go tests need a umask of 022 or stricter: under 002 the private-directory tests correctly refuse
  the group-writable temporary directory.
- One Mission Control test creates a Unix socket in `TMPDIR`; a very long `TMPDIR` path exceeds the socket path limit.
- Browser tests need Chromium for Playwright (`npx playwright install chromium` in `apps/odys-mission-control/web`).
- 26 Mission Control tests need root (root-owned trust directories) and are among the 32 declared skips of
  `mission-control-api`.

## Rules for changes

- **Evaluator modules are not hash-pinned.** A change to how results are judged is reviewed and tested like any other
  change; content hashes are kept only for data and evidence (sealed episodes, model artifacts, build manifests).
- **Model artifacts** live under the model root (`$ODYS_MODEL_ROOT`, else this checkout when it holds `research/manifests`,
  else `~/.odys/models`). A check item that reads one declares `{"model_artifact": PATH}` and is reported NOT RUN when it
  is missing.
- **Build identity.** An episode runs on the executables `./odys setup` built from this checkout; their content hashes
  are in `BUILD-MANIFEST.json`, not in the repository.
- **Never weaken a check to make it pass.** Do not add an `UNAVAILABLE` declaration, a declared skip or an allowlist
  entry for a test that fails for another reason. A test that needs private evidence is declared with its reason; any
  other failure is a defect.
- **Records are sealed.** Producers seal with `contracts/odys_contracts.py`; consumers verify before reading. A new
  record field is optional first, with its rule in `odys_contracts.py`, so existing records stay valid.
- **One executor.** The connector Engine is the only code that executes a remediation
  ([SAFETY.md](SAFETY.md#the-executor)). Do not add another path to a cluster: the Brain stays in OBSERVE or SHADOW
  mode, every action goes through governance, and the arena executor carries no remediation of its own.
- **Records are written through the shared writer.** New code that persists a record uses `common.write_once` or
  `common.write_bytes_once` (complete, flushed, exclusive, hash of the stored file), not `open(...).write`.
- **One heavy job at a time.** Anything that builds or runs a test suite goes through `./odys`, which takes the
  shared lock (`ODYS_HEAVY_LOCK`), creating it on a new host; without `flock(1)` it locks through
  `tools/odys-hold/lock_run.py`.

## Contributing

Issues that report a defect should include the command, its full output and `./odys doctor --offline`. A change
should come with the focused tests that show it, and `./odys check --profile export` should be no worse after it than
before. Changes to the arena executor, the resource guard, safety floors, governance defaults or evaluator rules are reviewed separately and are
not accepted as part of an unrelated change. See [LICENSE](../LICENSE) for the terms.
