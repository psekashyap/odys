#!/usr/bin/env bash
# The formal check of the Guard kernel model (DESIGN.md section 12.1). In order:
#   1. TLC on the unmodified GuardKernel.tla with GuardKernelFast.cfg, and with every other configuration a
#      mutant names: each must end with no error.
#   2. Every mutant of mutants.json, applied to a temporary copy of the spec: TLC must report a violation of the
#      invariant the mutant names, and of no other.
#   3. Every finding of mutants.json: a configuration in which the unmodified spec is known to violate an
#      invariant (README.md). It must still do so.
#   4. Traceability: every `\* GUARD: <name>` tag in the spec has a mutant of that name, which edits every line
#      that carries the tag; every mutant names a tag, an invariant the spec defines and its configuration checks.
# Prints one line per run and exits non-zero on any miss.
#
#   TLA2TOOLS_JAR=/path/to/tla2tools.jar formal/check.sh            everything above
#   TLA2TOOLS_JAR=... formal/check.sh --only <mutant> [<mutant>..]  the baseline runs those mutants need, and them
#   TLA2TOOLS_JAR=... formal/check.sh --medium                      the unmodified spec with GuardKernelMedium.cfg
#   formal/check.sh --trace                                         step 4 alone (no TLC, no jar)
#
# Needs bash, java, python3 and coreutils. TLC_WORKERS (default 2) is the worker count of the baseline runs; a
# mutant runs with one worker, so that the first violation TLC reports is the same on every run. Nothing is
# written beside the spec: TLC works on copies in a temporary directory, removed at exit.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
spec=GuardKernel.tla
mode=all
only=()
case "${1:-}" in
    --trace) mode=trace ;;
    --medium) mode=medium ;;
    --only) mode=only; shift; only=("$@"); [ "${#only[@]}" -gt 0 ] || { echo "check.sh: --only needs a mutant name" >&2; exit 2; } ;;
    "") ;;
    *) echo "usage: check.sh [--trace | --medium | --only <mutant>...]" >&2; exit 2 ;;
esac

command -v python3 >/dev/null || { echo "check.sh: python3 not found" >&2; exit 2; }
tmp=$(mktemp -d "${TMPDIR:-/tmp}/guard-formal.XXXXXX")
trap 'rm -rf "$tmp"' EXIT

cat > "$tmp/helper.py" <<'PY'
import json, re, sys

def load(here):
    spec = open(f"{here}/GuardKernel.tla").read()
    doc = json.load(open(f"{here}/mutants.json"))
    return spec, doc

TAG = re.compile(r"\\\* GUARD: ([a-z0-9-]+)")

def tagged_lines(spec):
    out = {}
    for n, line in enumerate(spec.split("\n")):
        m = TAG.search(line)
        if m:
            out.setdefault(m.group(1), set()).add(n)
    return out

def cfg_invariants(path):
    names, on = set(), False
    for line in open(path):
        word = line.split("\\*")[0].strip()
        if word in ("INVARIANT", "INVARIANTS"):
            on = True
        elif word.split(" ")[0] in ("SPECIFICATION", "CONSTANT", "CONSTANTS", "SYMMETRY", "PROPERTY", "PROPERTIES",
                                    "CONSTRAINT", "CONSTRAINTS", "INIT", "NEXT", "VIEW", "ACTION_CONSTRAINT"):
            on = False
        elif on and word:
            names.update(word.split())
    return names

def trace(here):
    spec, doc = load(here)
    default = doc["default_config"]
    lines = spec.split("\n")
    tags = tagged_lines(spec)
    defined = set(re.findall(r"^([A-Za-z0-9_]+) ==", spec, re.M))
    problems, seen = [], set()
    for m in doc["mutants"]:
        name = m["name"]
        if name in seen:
            problems.append(f"mutant {name}: listed twice")
        seen.add(name)
        if name not in tags:
            problems.append(f"mutant {name}: the spec has no GUARD tag of that name")
        cfg = m.get("config", default)
        try:
            checked = cfg_invariants(f"{here}/{cfg}")
        except OSError:
            problems.append(f"mutant {name}: configuration {cfg} not found")
            checked = set()
        inv = m["violates"]
        if inv not in defined:
            problems.append(f"mutant {name}: the spec does not define {inv}")
        elif checked and inv not in checked:
            problems.append(f"mutant {name}: {cfg} does not check {inv}")
        edited = set()
        for e in m["edits"]:
            if spec.count(e["old"]) != 1:
                problems.append(f"mutant {name}: `old` occurs {spec.count(e['old'])} times, not once: {e['old']}")
                continue
            if e["old"] == e["new"]:
                problems.append(f"mutant {name}: an edit changes nothing")
            edited.update(n for n, line in enumerate(lines) if e["old"] in line)
        if name in tags and edited != tags[name]:
            missing = sorted(n + 1 for n in tags[name] - edited)
            extra = sorted(n + 1 for n in edited - tags[name])
            problems.append(f"mutant {name}: must edit exactly the lines tagged {name} "
                            f"(tagged and not edited: {missing}; edited and not tagged: {extra})")
    for name in sorted(set(tags) - seen):
        problems.append(f"guard {name}: tagged in the spec, no mutant")
    passing = {m.get("config", default) for m in doc["mutants"]} | {default}
    for f in doc["findings"]:
        name, cfg, inv = f["name"], f["config"], f["violates"]
        try:
            checked = cfg_invariants(f"{here}/{cfg}")
        except OSError:
            problems.append(f"finding {name}: configuration {cfg} not found")
            continue
        if cfg in passing:
            problems.append(f"finding {name}: {cfg} is also a configuration that must pass")
        if inv not in defined:
            problems.append(f"finding {name}: the spec does not define {inv}")
        elif inv not in checked:
            problems.append(f"finding {name}: {cfg} does not check {inv}")
    for p in problems:
        print(f"traceability: {p}")
    print(f"traceability: {len(tags)} guard tags on {sum(len(v) for v in tags.values())} lines, "
          f"{len(doc['mutants'])} mutants, {len(doc['findings'])} findings, {len(problems)} problems")
    return 1 if problems else 0

def listing(here, what):
    _, doc = load(here)
    for m in doc[what]:
        print(m["name"], m.get("config", doc["default_config"]), m["violates"], sep="\t")
    return 0

def apply(here, name, out):
    spec, doc = load(here)
    m = next(x for x in doc["mutants"] if x["name"] == name)
    for e in m["edits"]:
        if spec.count(e["old"]) != 1:
            print(f"`old` occurs {spec.count(e['old'])} times: {e['old']}")
            return 1
        spec = spec.replace(e["old"], e["new"])
    open(out, "w").write(spec)
    return 0

def verdict(log):
    text = open(log, errors="replace").read()
    violated = sorted(set(re.findall(r"Invariant ([A-Za-z0-9_]+) is violated", text)))
    done = "Model checking completed. No error has been found." in text
    m = re.search(r"(\d+) states generated, (\d+) distinct states found", text)
    d = re.search(r"depth of the complete state graph search is (\d+)", text)
    other = ""
    if not violated and not done:
        # no verdict: what TLC said from its first error on, on one line
        at = min([i for i in (text.find("Error:"), text.find("***Parse Error***"), text.find("Semantic error"),
                              text.find("Exception")) if i >= 0], default=-1)
        said = " | ".join(l.strip() for l in text[at:].split("\n") if l.strip()) if at >= 0 else ""
        other = (said or "TLC ended without a verdict")[:300].replace("\t", " ")
    print("\t".join([",".join(violated) or "-", "done" if done else "-", m.group(1) if m else "-",
                     m.group(2) if m else "-", d.group(1) if d else "-", other or "-"]))
    return 0

if __name__ == "__main__":
    cmd, here = sys.argv[1], sys.argv[2]
    sys.exit({"trace": lambda: trace(here), "list": lambda: listing(here, sys.argv[3]),
              "apply": lambda: apply(here, sys.argv[3], sys.argv[4]),
              "verdict": lambda: verdict(sys.argv[3])}[cmd]())
PY
helper() { python3 -I "$tmp/helper.py" "$@"; }

fail=0
if [ "$mode" = trace ]; then
    helper trace "$here" || fail=1
    [ "$fail" -eq 0 ] && echo "check.sh: OK (traceability only)" || echo "check.sh: FAILED"
    exit "$fail"
fi

: "${TLA2TOOLS_JAR:?set TLA2TOOLS_JAR to the path of tla2tools.jar}"
[ -f "$TLA2TOOLS_JAR" ] || { echo "check.sh: $TLA2TOOLS_JAR is not a file" >&2; exit 2; }
command -v java >/dev/null || { echo "check.sh: java not found" >&2; exit 2; }
jar=$(cd "$(dirname "$TLA2TOOLS_JAR")" && pwd)/$(basename "$TLA2TOOLS_JAR")
workers=${TLC_WORKERS:-2}
# TLC 2.19 (release v1.7.4, the jar CI pins) writes no trace-exploration spec unless asked, and does not know
# -noGenerateSpecTE; later builds write one by default and need the flag to write nothing beside the spec.
te=()
case "$(java -cp "$jar" tlc2.TLC -h 2>&1 || true)" in *-noGenerateSpecTE*) te=(-noGenerateSpecTE) ;; esac

# run_tlc <directory holding the spec and the cfg> <cfg> <workers>: runs TLC and sets violated, done, gen, distinct,
# depth, other and secs from what it printed. A run in which TLC itself failed (neither a violation nor a finished
# search) is run once more, and a line says so; a second failure stands.
run_tlc() {
    local dir=$1 cfg=$2 n=$3 try start
    start=$(date +%s)
    for try in 1 2; do
        (cd "$dir" && java -XX:+UseParallelGC -cp "$jar" tlc2.TLC ${te[@]+"${te[@]}"} -deadlock -workers "$n" \
            -metadir "$dir/states" -config "$cfg" "$spec") > "$tmp/tlc.log" 2>&1 || true
        rm -rf "$dir/states"
        IFS=$'\t' read -r violated done gen distinct depth other < <(helper verdict "$here" "$tmp/tlc.log")
        if [ "$violated" != - ] || [ "$done" = done ] || [ "$try" = 2 ]; then break; fi
        echo "  TLC gave no verdict with $cfg ($other): running it once more"
    done
    secs=$(( $(date +%s) - start ))
}

mutants=$(helper list "$here" mutants)
findings=$(helper list "$here" findings)
if [ "$mode" = only ]; then
    chosen=""
    for name in "${only[@]}"; do
        row=$(printf '%s\n' "$mutants" | awk -F'\t' -v n="$name" '$1 == n')
        [ -n "$row" ] || { echo "check.sh: no mutant named $name" >&2; exit 2; }
        chosen+="$row"$'\n'
    done
    mutants=$(printf '%s' "$chosen")
fi

# 1. The unmodified spec.
base="$tmp/base"
mkdir "$base"
cp "$here/$spec" "$here"/*.cfg "$base/"
if [ "$mode" = medium ]; then
    configs=GuardKernelMedium.cfg
    mutants=""
elif [ "$mode" = only ]; then
    configs=$(printf '%s\n' "$mutants" | cut -f2 | sort -u)
else
    configs=$( { echo GuardKernelFast.cfg; printf '%s\n' "$mutants" | cut -f2 | sort -u | grep -v '^GuardKernelFast.cfg$' || true; } )
fi
for cfg in $configs; do
    run_tlc "$base" "$cfg" "$workers"
    if [ "$done" = done ] && [ "$violated" = - ]; then
        echo "baseline $cfg: ok ($gen states generated, $distinct distinct, depth $depth, ${secs}s)"
    else
        echo "baseline $cfg: FAILED (violated: $violated; $other; ${secs}s)"
        fail=1
    fi
done

if [ "$mode" = medium ]; then
    [ "$fail" -eq 0 ] && echo "check.sh: OK (GuardKernelMedium.cfg only)" || echo "check.sh: FAILED"
    exit "$fail"
fi

# 2. The mutants.
caught=0
total=0
while IFS=$'\t' read -r name cfg inv; do
    [ -n "$name" ] || continue
    total=$((total + 1))
    dir="$tmp/mutant"
    rm -rf "$dir"
    mkdir "$dir"
    cp "$here/$cfg" "$dir/"
    if ! why=$(helper apply "$here" "$name" "$dir/$spec"); then
        echo "mutant $name: MISSED (cannot be applied: $why)"
        fail=1
        continue
    fi
    run_tlc "$dir" "$cfg" 1
    if [ "$violated" = "$inv" ]; then
        echo "mutant $name: caught, $inv violated ($cfg, ${secs}s)"
        caught=$((caught + 1))
    elif [ "$violated" != - ]; then
        echo "mutant $name: MISSED (expected $inv, TLC reported $violated; $cfg, ${secs}s)"
        fail=1
    elif [ "$done" = done ]; then
        echo "mutant $name: MISSED (survived: no invariant violated in $distinct distinct states; $cfg, ${secs}s)"
        fail=1
    else
        echo "mutant $name: MISSED ($other; $cfg, ${secs}s)"
        fail=1
    fi
done <<< "$mutants"
echo "mutants: $caught of $total caught"

# 3. Findings: configurations in which the unmodified spec is known to violate an invariant (README.md, "Finding").
# Each must still do so. One that no longer does is news as well, and fails the check until the list is updated.
open=0
if [ "$mode" = all ]; then
    while IFS=$'\t' read -r name cfg inv; do
        [ -n "$name" ] || continue
        run_tlc "$base" "$cfg" 1
        if [ "$violated" = "$inv" ]; then
            echo "finding $name: reproduced, $inv violated by the unmodified spec ($cfg, ${secs}s)"
            open=$((open + 1))
        elif [ "$violated" != - ]; then
            echo "finding $name: CHANGED (expected $inv, TLC reported $violated; $cfg, ${secs}s)"
            fail=1
        elif [ "$done" = done ]; then
            echo "finding $name: NOT REPRODUCED (no invariant violated in $distinct distinct states; $cfg, ${secs}s)"
            fail=1
        else
            echo "finding $name: NOT REPRODUCED ($other; $cfg, ${secs}s)"
            fail=1
        fi
    done <<< "$findings"
fi

# 4. Traceability.
helper trace "$here" || fail=1

if [ "$fail" -ne 0 ]; then
    echo "check.sh: FAILED"
elif [ "$open" -gt 0 ]; then
    echo "check.sh: OK ($open open finding(s) reproduced: see README.md)"
else
    echo "check.sh: OK"
fi
exit "$fail"
