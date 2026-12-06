# Dataset

ODYS deals with two kinds of dataset. The first is the dataset the six frozen model streams were trained on. ODYS
does not train on it. It reads it to check that the models score on this host exactly as they did on the training
host (golden parity), and to build inference-compatibility fixtures. The second is what ODYS builds from its own
Factory episodes: a per-episode admission record and, over a store of episodes, a dataset snapshot with a split.
No model has been trained on the second kind.

## The release asset

`./odys setup --models` downloads two assets from the GitHub release: the model bundle and the dataset. The release
URL is one setting, `ODYS_RELEASE_URL`, which defaults to `https://github.com/psekashyap/odys/releases/download/v1.0.0`.
When `gh` holds a login, setup uses `gh release download`. Otherwise it fetches over plain HTTPS, using the system CA
bundle and the proxy set in the environment. Each asset has a manifest committed next to the model code:

| Asset | Manifest | Installed into |
|---|---|---|
| `odys-models-v1.0.0.tar.gz` | `apps/odys-models/model-artifacts.json` | `~/.odys/models` or `$ODYS_MODEL_ROOT` |
| `odys-dataset-v1.0.0.tar.gz` | `apps/odys-models/dataset-artifacts.json` | `~/.odys/dataset` or `$ODYS_DATASET_ROOT` |

A manifest has a `release` entry (the asset name, its sha256 and its size) and a `files` map (the sha256 of every
file inside the asset, by path). Setup checks the downloaded file's size and sha256 first. If either differs, setup
deletes the file and stops. It then extracts regular files and directories only, all below the archive root, and
installs them only when every listed file matches its hash. Nothing is installed when any file is wrong. A local copy
goes through the same checks (`./odys setup --models <dir or asset file>`). The code is
`apps/odys-models/odys_models/release.py`.

Setup checks the destination before it fetches anything. It writes nothing into a checkout, a Factory store or
sealed evidence, and it follows no symbolic link inside the destination. When the model root is this checkout,
setup does not download the model bundle at all.

To pack an asset, lay its files out as the manifest's `files` map names them and archive that tree from its root:

```
tar -C <tree> -czf odys-dataset-v1.0.0.tar.gz .
```

The `./` entry and `./` prefixes that this command writes are accepted.

Both manifests are unpublished today. Their `release` entries have no sha256 and no size, and their `files` maps are
empty. Setup refuses to download either asset until the owner's packaging run supplies the real hashes.

## The training dataset of the frozen models

### Identity and contents

The repository refers to the training dataset as `DAY9-ML-RICH-V1-v0077-20261107T1950Z`. Its raw inputs are a
separate archive, `DAY9-ML-RICH-V1-v0077-20261107T1950Z-RAW-INPUTS-20261107T2014Z.tar.gz`. Neither is in the
repository. The code reads these parts of them:

- `dataset/DAY9-ML-RICH-FEATURES.csv`, the feature table. Each row is one service in one window, keyed by
  `episode_key`, `window_index` and `service`. Cells are written as `%.6g` strings. Some cells are empty, and the
  fitted pipelines handle empty cells. Golden parity reads only the join keys and the feature columns the six streams use
  (`apps/odys-models/odys_models/parity.py`).
- The raw-inputs archive holds `SHA256SUMS`, `RAW-INPUT-MANIFEST.tsv`, per-family Prometheus exports under `raw/` and
  `SCRAPE-TIMESTAMPS.json`. The fixture tool checks every file it reads against `SHA256SUMS` before reading it
  (`apps/odys-models/training_source_fixtures.py`).
- Each model candidate's `validation-scores.npz` ships in the model bundle, not in the dataset. Parity reads only its
  `score`, `status`, `episode`, `window_index` and `service` members.

The archive also contains `run/dataset/*.json`, `DERIVED.json` and `SUMMARY.json`. These hold the labels, splits,
arms, phases and fault metadata. No ODYS code reads them, and the fixture tool skips them.

### Provenance

Windows are 15 seconds long and built from 5-second Prometheus scrapes. Window `w` covers
`[start + 15w, start + 15(w+1)]` and reads samples at or before its end. The feature builder is research code that
ships with the model bundle under `research/datasets/day9-rich-v0077/code/` (`01_build_features.py` and
`pinned/d9_local_dataset.py`). The custody manifest tracks it by hash, and `apps/odys-models/odys_models/features.py`
pins the exporter's sha256. ODYS computes live features by calling that same code. It does not retype any formula.

The model scores in `validation-scores.npz` were recorded on the training host, a Mac. Golden parity compares those
scores with scores computed on this host, within fixed tolerances: absolute 1e-9 for M1 and M2, absolute or
relative 1e-9 for M3, absolute 1e-6 for M4, and absolute 1e-12 for the two formula streams. A parity pass counts only
for the artifact bytes and the runtime it was recorded with.

### Label caveats

- ODYS never reads the labels, so this repository does not describe the labelling scheme. It lives in
  `run/dataset/*.json` inside the archive.
- The fixtures built from this dataset use the models' own training episodes. A scored record on them shows that
  inference works the same way. It says nothing about detection accuracy.
- Training window 0 starts at the episode's baseline start. Factory window 0 starts at the start of observation.
  The repository does not establish that the two are equivalent for the models, and records this as
  `TRAINING_WINDOW_ALIGNMENT_UNVERIFIED`.
- The training grid's origin is written in `run/dataset/*.json`, which ODYS does not read. The fixture tool fits one
  origin per episode instead, using two feature columns. Every other cell then checks that fit.
- The training-time outputs of the formula streams (M5) are lost. Their golden parity is unverified. They can score
  in SHADOW only, under a separate computational-agreement class with a synthetic reference, and those scores are
  never used as decision evidence.

### Splits

The repository does not record how training episodes were assigned to splits, or how big each split is. That
assignment is in `run/dataset/*.json`. It records only two related facts. M1 to M4 use the thresholds the inventory names, set at
a 1% false-positive rate on out-of-fold training scores. M5 has no threshold. The recorded reference scores are in
files named `validation-scores.npz`, and the repository says nothing more about that split.

## Datasets that ODYS builds from Factory episodes

### Per-episode admission

`arena/internal/dataset` decides for each episode whether it is `TRAINABLE` or `NOT_TRAINABLE`, and records why
using a closed list of reasons such as `EFFECT_NOT_OBSERVED`, `HIDDEN_TRUTH_LEAK`, `CLEANUP_FAILED` and
`INTERVENED`. Archiving an episode does not make it training data. A Factory episode whose actuator was admitted
without qualification is `NOT_TRAINABLE` (`FACTORY_NOT_QUALIFIED`). A rejected episode is kept as forensic evidence
and never deleted.

The per-episode manifest (`arena.dataset.manifest.v1`) belongs to the label side. It names the catalogue scenario and
references the evaluator truth, so the Brain never sees it. Features and labels join only through the opaque episode
ID.

### Snapshot and split

`ops/factory/v2/tools/dataset_provider.py` reads a Factory store without writing to it. It checks every episode's
evidence and admits or rejects it with reasons. Failed episodes stay in the record. It then splits the
admitted episodes by world: the group key is `world_bundle_sha256`, so every episode of one world lands in the same
split. The default shares are calibration 20%, train 40%, validation 20% and test 20%. The calibration part is taken
from the 60% train share, so calibration worlds never overlap validation worlds. While there are few worlds, a split
can come out empty. That is reported, and worlds are not moved to fill it. The snapshot is write-once:
`MANIFEST.json`, `records/`, `admission/`, `SPLIT.json`, `AUDIT.tsv` and `SHA256SUMS`.

### Caveats

The qualification protocol is proposed but not adopted, and no qualification contract is frozen. So every episode
today is refused as a scientific sample, none is eligible for training, and no model has been trained on Factory
episodes (`docs/EVALUATION.md`).
