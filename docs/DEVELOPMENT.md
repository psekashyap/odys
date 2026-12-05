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
  odys-demo/             launch path, live observer, post-seal pipeline, replay, reports, setup and status tools (Python)
  odys-mission-control/  the two servers (Go) and the web interface (React, TypeScript)
contracts/               JSON Schemas, seal rules and examples for the shared records
ops/factory/v2/          the Factory control plane, governance and connector, evaluators, episode science;
                         local_env.py is the local environment (`odys local`), on top of lab_env.py, and
                         local_seeds.py its seed management, on top of the planner's seed stream
ops/factory/             older Factory tooling the control plane and its tests still use (admission, preflight, release, ...)
arena/                   the arena executor (Go module): worlds, traffic, faults, telemetry, guard bridge, cleanup
tools/guard/             the resource guard (guard v5, and v4 kept for older evidence)
tools/runner/            the stage runner, its episode launcher, Prometheus export and the L1A3 traffic driver
tools/drivers/           the traffic drivers of the provider and bad-deploy families
tools/data-quality/      the stage-evidence data-quality, training-eligibility and corpus tools (v1 to v4c)
tools/build/             the module-cache verifier and the portable release builder
tools/check/             the test runner, its manifests and the public pin ledger verifier
tools/integration/       pin and frozen-path tools
tools/odys-hold/         the host hold protocol and the portable lock runner
tools/package/           the reproducible package builder
docs/                    these documents; docs/PUBLIC-IDENTITIES.json lists files that differ from the private source
```

Some file names (`seq2_2`, `d8lv2-*`, `lr-*`, `guard_v5_def010.py`) come from the project's development history.
The tool files under `tools/guard`, `tools/runner`, `tools/drivers` and `tools/data-quality` keep their bytes: the
arena executor and the data-quality authorities check them by content hash. New code uses names that describe a
responsibility.

The Go module paths are `github.com/psekashyap/odys/arena` and
`github.com/psekashyap/odys/apps/odys-mission-control`.

Not in this repository: the trained model artifacts and their research records, sealed lab evidence, the operator's
approval scripts, the private lab release build, and the original application platform the project started from.

## The test runner

`./odys check` runs the items of a manifest (`tools/check/manifest.json`) and reports each as `PASS`, `FAIL`,
`TIMEOUT`, `NOT RUN` or `UNAVAILABLE`. Only `PASS` is green.

Before the first run, fetch every Go module the tests need (`./odys setup` fetches only what the demo builds; the
check itself runs with the module proxy off), and optionally create the pinned model runtime. The profile also needs
`ssh-keygen` (package `openssh-client`) for its signature tests:

```bash
for m in arena apps/odys-mission-control; do (cd "$m" && go mod download && go list -deps -test ./... > /dev/null); done
./odys setup --models                        # optional: the pinned model runtime (Python 3.12.3; about 655 MB)
```

```bash
./odys check --list                          # the items and what each establishes
./odys check --profile export                # the public profile: every item that can run from this repository
./odys check --profile export --only brain-evaluation,governed-remediation
./odys check --profile export --out DIR      # keep the logs and ODYS-CHECK.json; DIR must lie outside the checkout
```

Rules the runner enforces:

- **Isolation.** Stand-ins that refuse are first on `PATH` for `kubectl`, `docker`, `kind`, `helm`, `sg`, `sudo`,
  `crictl` and `ctr`; `KUBECONFIG` points nowhere; the Go module proxy is off; the umask is 022. A test can never reach
  a cluster.
- **Skips are counted.** A suite must run at least one test, and a skipped test fails its item unless the manifest
  declares the exact number of skips and why. The declared counts are printed on every run.
- **NOT RUN is not a pass.** An item whose requirement is missing (for example the model runtime) is `NOT RUN`, and
  the run is not green.
- **The lab store is untouched.** If a Factory store exists, its paths, sizes, modes and times are compared before and
  after; any change makes the run not green.
- **Exit status.** 0 green within the time budget; 1 not green; 2 the runner refused to start; 3 every item passed but
  the run exceeded the budget.

### The public profile and its UNAVAILABLE declarations

The `export` profile is the one to use in this repository. It runs the product items plus every Go package of the
arena module (item `arena-go`), within a 2,400-second budget. Tests that cannot run here are declared in
`tools/check/manifest.json` under `profiles.export.unavailable`, each by exact id and with its reason. They are
removed before the run and reported separately; they are never counted as passed, and a declaration that no longer
matches a test fails the run.

| Declared unavailable | Count | Why |
|---|---|---|
| whole items | 5 | `models-prefix-invariance`, `m5-shadow`, `m5-shadow-host`, `m5-implementation-agreement`, `day9-training-source-fixtures`: they read the model research records, private training data or the exact model runtime of the development host |
| commands inside items | 4 | the pin-drift comparison needs Git history (this repository has one commit; its pins are verified against `docs/PUBLIC-IDENTITIES.json` instead); two model tests read the golden parity record, which is withheld |
| tests inside items | 73 | `models-contract` 29, `m5-gate` 21, `arena-go` 15, `brain-evaluation` 4, `mission-control-api` 2, `operator-commands` 1, `scientific-replay` 1: each reads private lab evidence, recorded fixtures bound to private seeds, or withheld research records |
| ids declared for items that do not run here | 61 | tests of the whole items above |

`models-contract` is `NOT RUN` unless a Python 3.12.3 environment with exactly the packages of
`apps/odys-models/runtime-requirements.txt` exists (`./odys setup --models`, or `ODYS_MODELS_PYTHON`). Even then the
model streams abstain, because the artifacts are not published.

### Measured result

The figures below were measured at the v0.1 export commit. The suites in this table were added or extended after it.
Their counts were measured on 2026-12-03 by running each file on its own. The 2026-11-27 profile table further down
does not include them; the baseline run after it does:

| Suite | Tests | Covers |
|---|---|---|
| `ops/factory/v2/tests/test_v2_local_env.py` | 44 | the local environment on a simulated container runtime, including a start interrupted or failing during or after `kind create`, the held first signal, rollback only of what this start created, and the explanation of a leftover cluster |
| `ops/factory/v2/tests/test_v2_local_seeds.py` | 34 | seed derivation (golden values), allocation, uniqueness across processes, the reservation contract, release and retirement, atomic consumption, explicit seeds and reproductions, a crashed holder and a killed planning run, plan records and their re-derivation |
| `ops/factory/v2/tests/test_v2_record_integrity.py` | 27 | atomic, exclusive record publication: short writes, a full disk, failed flushes, missing permissions, a filesystem without hard links (refused); eight processes racing for one path, a reader polling during a slow write, writers killed mid-write; fractional-second timestamps; the heavy-lock path |
| `ops/factory/v2/tests/test_v2_capacity_bootstrap.py` | 55 | the host-gate disk floor of a derived candidate profile (5 GiB refused, 6 GiB accepted, the guard's 12 GiB floor still held); the first-world capacity record: admitted only when the measured host fits with every floor kept; insufficient memory, CPU or disk refused whatever is accepted; bound to cluster and safety profile; expiry; malformed, edited or ambiguous records refused; no effect on a calibrated store; one launch per record, recorded write-once at the runner GO, concurrent uses and a used, expired or replaced record refused |
| `ops/factory/v2/tests/test_v2_release_builder.py` | 47 | the release check: module caches verified against `go.sum` (tampered trees, zips, unknown files and links refused); the Go test selection (the tests `arena-go` declares unavailable are left out by name, every other test must run, a failing, missing or undeclared-skipped test and a stale or malformed declaration fail the step); the selection pin `tools/build/GO-TEST-SELECTION` (a changed manifest, selection helper or `tools/check/fast_check.py` refused, and the committed helper files must equal the pin, so an edit to either fails this suite until the pin is re-made); and the whole script on a fixture repository with a stand-in container runtime (step order, evidence written, fail closed; no build and no Go test is performed) |
| `ops/factory/v2/tests/test_v2_release_proof.py` | 22 | the release candidate reader: evidence records exactly once, the builder script, `go.sum`, module manifest and selection pin of the release revision, the kept selection files against their hashes, `select` and `ran` re-run on the kept files, and the network record of each build phase |
| `tools/check/test_odys_cli.py` | 7 added (31 in all) | the `odys local` commands, and the heavy lock on a host that has no lock file yet |

Measured on 2026-11-27 in a fresh clone of this repository with an empty home directory, after `./odys setup` and the
Go module step above, the Go module proxy off during the check, on an 8-CPU Linux host with no other heavy jobs. The
profile ran four times: once without the model runtime, then three times in a row after `./odys setup --models`.

| Item | Without the model runtime | With the model runtime (3 runs) | Tests |
|---|---|---|---|
| imports | PASS | PASS | - |
| pins | PASS (2 commands unavailable) | PASS | - |
| factory-contracts | PASS | PASS | 286 |
| governed-remediation | PASS | PASS | 156 |
| d1-d2-regressions | PASS | PASS | 80 |
| scientific-replay | PASS (1 test unavailable) | PASS | 194 |
| models-contract | NOT RUN: no model runtime | PASS (29 tests unavailable) | 11 |
| m5-gate | PASS (21 tests unavailable) | PASS | 26 |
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

**Baseline run, 2026-12-03.** One run of the profile on the baseline tree of the integration work (after the local
lifecycle, first-world and release-builder repairs), as an ordinary account in a cloud container with 4 CPUs and the
pinned model runtime: 12 PASS, 0 FAIL, 1 NOT RUN, 7,613 tests in about 17 minutes, so not GREEN. The NOT RUN is
`m5-gate`, which needs `/usr/bin/ssh-keygen` and that container has none; it is a missing host tool, not a test
failure. Changed counts against the table above: factory-contracts 498 (the suites listed earlier), operator-commands
124, m5-gate not run; every other item as in the table. The container has no Docker daemon. `operator-commands` passed
there with a bound but non-listening socket at `/run/docker.sock`; without any socket, four of its tests in
`tools/check/test_odys_cli.py` fail, because the Factory route checks for Docker before anything else. The web checks
were not run in this baseline run.

**Episode-harness timing.** `TestHandoffKeepsTheCompoundScheduleAndOverlap` (`arena/internal/episodeharness`)
compares the schedules of two simulated runs. It used to run them on a scaled wall clock with a 2-second tolerance and
failed intermittently. It now runs both on a stepped clock that advances only when the harness is idle, and it requires
the schedules to be exactly equal. It passed 75 consecutive runs at 1, 2 and 8 CPUs, 15 under the race detector and 40
with eight CPU-bound processes competing. Other episode-harness tests still use the scaled clock. Under the race
detector one of them (`TestE4V11CauseSuppressedCallerKeepsAnHonestEffect/partial`) failed once in a full-package run
and passed when rerun alone. The public profile and CI do not use the race detector.

## Working on one component

```bash
python3 -I -B apps/odys-brain/tests/test_brain.py                     # any Python suite runs by itself
python3 -I -B ops/factory/v2/tests/test_v2_governance.py
python3 -I -B ops/factory/v2/tests/test_v2_local_env.py              # the local environment; no Docker needed
python3 -I -B ops/factory/v2/tests/test_v2_local_seeds.py            # seed allocation, reservation, consumption
python3 -I -B contracts/test_contracts_rev2.py                       # two tests in test_contracts.py need the private model inventory
python3 -I contracts/odys_contracts.py check <record.json>            # VALID, or the list of problems
(cd arena && GOPROXY=off go test -p 2 ./internal/brainview/...)
(cd apps/odys-mission-control && umask 022 && go test ./internal/odysrec/...)
(cd apps/odys-mission-control/web && npx vitest run)
```

- Mission Control's Go tests need a umask of 022 or stricter: under 002 the private-directory tests correctly refuse
  the group-writable temporary directory.
- One Mission Control test creates a Unix socket in `TMPDIR`; a very long `TMPDIR` path exceeds the socket path limit.
- Browser tests need Chromium for Playwright (`npx playwright install chromium` in `apps/odys-mission-control/web`).
- 26 Mission Control tests need root (root-owned trust directories) and are declared skips outside a root-run gate.

## Rules for changes

- **Frozen paths.** `tools/integration/frozen-paths.txt` lists paths by Git object id: the arena module, the
  resource guard, the scenario catalogs, the release pins, the evaluator pin list and the live evaluator. The `pins`
  item fails when one of them changes. A change there is a release change and needs its own review.
- **Evaluator modules** are additionally pinned by SHA-256 in `apps/odys-demo/seq2_2_pins.sha256`.
- **Public identities.** `docs/PUBLIC-IDENTITIES.json` lists every file whose bytes differ from the private source,
  with its public SHA-256; `python3 -I -B tools/check/public_identities.py verify` checks them.
- **Never weaken a check to make it pass.** Do not add an `UNAVAILABLE` declaration, a declared skip or an allowlist
  entry for a test that fails for another reason. A test that needs private evidence is declared with its reason; any
  other failure is a defect.
- **Records are sealed.** Producers seal with `contracts/odys_contracts.py`; consumers verify before reading. A new
  record field is optional first, with its rule in `odys_contracts.py`, so existing records stay valid.
- **No new path to execution.** The Brain stays in OBSERVE or SHADOW mode, governance submits through `NoExecutor`,
  and Factory runs refuse the recovery handoff ([SAFETY.md](SAFETY.md)).
- **Records are written through the shared writer.** New code that persists a record uses `common.write_once` or
  `common.write_bytes_once` (complete, flushed, exclusive, hash of the stored file), not `open(...).write`.
- **One heavy job at a time.** Anything that builds or runs a test suite goes through `./odys`, which takes the
  shared lock (`ODYS_HEAVY_LOCK`), creating it on a new host; without `flock(1)` it locks through
  `tools/odys-hold/lock_run.py`.

## Contributing

Issues that report a defect should include the command, its full output and `./odys doctor --offline`. A change
should come with the focused tests that show it, and `./odys check --profile export` should be no worse after it than
before. Changes to frozen paths, safety floors, governance defaults or evaluator rules are reviewed separately and are
not accepted as part of an unrelated change. See [LICENSE](../LICENSE) for the terms.
