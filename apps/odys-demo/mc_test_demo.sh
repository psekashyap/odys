#!/usr/bin/env bash
# ODYS Mission Control: interactive OFFLINE demo of one sealed TEST-authority export, on loopback only.
#
#   apps/odys-demo/mc_test_demo.sh build    # once: npm ci --offline, then the demo web build (TEST chip on)
#   apps/odys-demo/mc_test_demo.sh start    # serve the pinned bundle; prints the two loopback URLs
#   apps/odys-demo/mc_test_demo.sh token    # print the evaluator session token (paste it on the evaluator origin)
#   apps/odys-demo/mc_test_demo.sh status
#   apps/odys-demo/mc_test_demo.sh stop     # stop, delete the session token and the truth-token file, check ports
#
# What this is: the existing test harness TestGenuineFactoryBundleServeForBrowser (cmd/odys-eval-server), the only
# path that serves a TEST-authority SEALED_EXPORT. It runs the servers' own handlers in ONE test process, without the
# release gate, custody or OS user isolation of a deployment; the server binaries never serve TEST authority. Brain
# origin 127.0.0.1:$BRAIN_PORT (Brain partition only, no session), evaluator origin 127.0.0.2:$EVAL_PORT (session
# token). No cluster, docker, kubectl, production key or remediation executor is used; those commands are shadowed by
# refusing stubs on PATH. The harness exits by itself 30 minutes after READY; the token is valid for 1 hour.
#
# Environment (defaults in brackets):
#   ODYS_DEMO_BUNDLE     [~/odys-work/prerelease/demo-smoke/mc/bundle]   the sealed export (read only)
#   ODYS_DEMO_BUNDLE_ID  [882b98f7…edf8]  sha256 of its BUNDLE.json; start refuses any other bundle
#   ODYS_DEMO_KEYS       [~/odys-work/prerelease/demo-smoke/mc/keys]     directory holding test-anchor.json (public)
#   ODYS_DEMO_STATE      [~/odys-work/mc-demo]                           private state (0700): web build, logs, session
#   ODYS_DEMO_PORTS      [8796,8797]
#   ODYS_NODE_BIN        [~/odys-venvs/node/bin]
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(cd "$HERE/../.." && pwd)
MC=$ROOT/apps/odys-mission-control
HOLD=$ROOT/tools/odys-hold
BUNDLE=${ODYS_DEMO_BUNDLE:-$HOME/odys-work/prerelease/demo-smoke/mc/bundle}
BUNDLE_ID=${ODYS_DEMO_BUNDLE_ID:-882b98f7cbd2d3858d686fe084854cb138318e9716a04a4c899ad192f678edf8}
KEYS=${ODYS_DEMO_KEYS:-$HOME/odys-work/prerelease/demo-smoke/mc/keys}
STATE=${ODYS_DEMO_STATE:-$HOME/odys-work/mc-demo}
PORTS=${ODYS_DEMO_PORTS:-8796,8797}
BRAIN_PORT=${PORTS%,*}; EVAL_PORT=${PORTS#*,}
NODE_BIN=${ODYS_NODE_BIN:-$HOME/odys-venvs/node/bin}
SERVE=$STATE/serve; WEB=$STATE/web; PIDF=$STATE/holdrun.pid
umask 077

die() { echo "mc_test_demo: $*" >&2; exit 2; }
case "$BRAIN_PORT$EVAL_PORT" in *[!0-9]*) die "ODYS_DEMO_PORTS must be <brain port>,<evaluator port>" ;; esac

prepare_state() {
  if [ ! -d "$STATE" ]; then mkdir -m 0700 -p "$STATE" || die "cannot create $STATE"; fi
  [ -L "$STATE" ] && die "$STATE is a symlink"
  [ "$(stat -c '%u %a' "$STATE")" = "$(id -u) 700" ] || die "$STATE must be owned by you with mode 0700"
  mkdir -m 0700 -p "$STATE/stubbin" "$STATE/tmp"
  for b in kubectl docker helm kind sg sudo; do
    printf '#!/bin/sh\necho "mc_test_demo: %s refused (offline demo)" >&2\necho "%s $*" >> "%s/STUB-CALLS.log"\nexit 97\n' "$b" "$b" "$STATE" > "$STATE/stubbin/$b"
    chmod 0700 "$STATE/stubbin/$b"
  done
}
# PATH: refusing stubs first, then the usual toolchains
GO_DIR=$(dirname "$(command -v go)" 2>/dev/null)
env_path() { echo "$STATE/stubbin:$NODE_BIN:${GO_DIR:-/usr/local/go/bin}:/usr/local/bin:/usr/bin:/bin"; }
running_pid() { [ -f "$PIDF" ] && p=$(cat "$PIDF") && kill -0 "$p" 2>/dev/null && echo "$p"; }
ports_open() { ss -ltn 2>/dev/null | grep -E "[:.]($BRAIN_PORT|$EVAL_PORT)[[:space:]]" ; }
clean_secrets() { rm -f "$SERVE/token" "$SERVE/tokens.json"; }

cmd_build() {
  bash "$HOLD/hold-check.sh" || die "hold present; not building"
  prepare_state
  avail=$(df -Pk "$STATE" | awk 'NR==2{print $4}'); [ "$avail" -ge $((8*1024*1024)) ] || die "less than 8 GB free"
  export PATH=$(env_path) TMPDIR=$STATE/tmp
  cd "$MC/web" || die "no $MC/web"
  if [ ! -d node_modules ]; then npm ci --offline --ignore-scripts > "$STATE/npm-ci.log" 2>&1 || die "npm ci --offline failed (see $STATE/npm-ci.log)"; fi
  npx tsc -b > "$STATE/build.log" 2>&1 || die "typecheck failed (see $STATE/build.log)"
  VITE_ODYS_DEMO_AUTHORITY=TEST npx vite build --outDir "$WEB" --emptyOutDir >> "$STATE/build.log" 2>&1 || die "vite build failed (see $STATE/build.log)"
  grep -rqs "TEST AUTHORITY" "$WEB/assets" || die "demo build lacks the TEST AUTHORITY chip"
  echo "demo web build: $WEB"
}

cmd_start() {
  bash "$HOLD/hold-check.sh" || die "hold present; not starting"
  prepare_state
  [ -n "$(running_pid)" ] && die "already running (pid $(running_pid)); use status or stop"
  [ -n "$(ports_open)" ] && die "port $BRAIN_PORT or $EVAL_PORT already in use"
  [ -f "$WEB/index.html" ] || die "no demo web build; run: $0 build"
  [ -f "$BUNDLE/BUNDLE.json" ] || die "no bundle at $BUNDLE"
  got=$(sha256sum "$BUNDLE/BUNDLE.json" | cut -c1-64)
  [ "$got" = "$BUNDLE_ID" ] || die "bundle id $got is not the pinned $BUNDLE_ID"
  [ -f "$KEYS/test-anchor.json" ] || die "no test-anchor.json in $KEYS"
  [ -e "$KEYS/test-approval-key.json" ] && die "a private approval key is present in $KEYS; refusing"
  rm -rf "$SERVE"; mkdir -m 0700 "$SERVE"
  rm -f "$STATE/STUB-CALLS.log"
  cd "$MC" || die "no $MC"
  ( export PATH=$(env_path) TMPDIR=$STATE/tmp GOFLAGS=-p=2 GOPROXY=off
    unset ODYS_PRODUCTION ODYS_OPERATOR_KEY ARENA_BRAIN_PLANE_5S
    export ODYS_PHASE_H_BUNDLE=$BUNDLE ODYS_PHASE_H_KEYS=$KEYS ODYS_PHASE_H_OUT=$SERVE ODYS_PHASE_H_WEB=$WEB \
      ODYS_PHASE_H_PORTS=$BRAIN_PORT,$EVAL_PORT
    exec setsid bash "$HOLD/hold-run.sh" go test -count=1 -timeout 35m -run '^TestGenuineFactoryBundleServeForBrowser$' -v ./cmd/odys-eval-server/
  ) > "$STATE/serve.log" 2>&1 &
  echo $! > "$PIDF"
  for _ in $(seq 1 600); do
    [ -e "$SERVE/READY" ] && break
    kill -0 "$(cat "$PIDF")" 2>/dev/null || { clean_secrets; tail -5 "$STATE/serve.log" >&2; die "server exited before READY"; }
    sleep 1
  done
  [ -e "$SERVE/READY" ] || { cmd_stop; die "server not ready after 600 s"; }
  listen=$(ss -ltn 2>/dev/null | awk '{print $4}' | grep -E "[:.]($BRAIN_PORT|$EVAL_PORT)$" | sort)
  want=$(printf '127.0.0.1:%s\n127.0.0.2:%s\n' "$BRAIN_PORT" "$EVAL_PORT" | sort)
  if [ "$listen" != "$want" ]; then echo "unexpected listeners: $listen" >&2; cmd_stop; die "refusing: not loopback-only"; fi
  echo "$listen" > "$STATE/listen.txt"
  date -u +%FT%TZ > "$STATE/started"
  cat <<EOF
ODYS Mission Control TEST demo is up (offline, loopback only; auto-exit 30 min after start).
  bundle      $BUNDLE_ID (SEALED_EXPORT, TEST authority)
  Brain-safe  http://127.0.0.1:$BRAIN_PORT/?view=world
  Evaluator   http://127.0.0.2:$EVAL_PORT/   (sign in with: $0 token)
Stop with: $0 stop
EOF
}

cmd_token() {
  [ -n "$(running_pid)" ] || die "not running"
  [ -f "$SERVE/token" ] || die "no session token"
  cat "$SERVE/token"; echo
}

cmd_status() {
  p=$(running_pid)
  if [ -n "$p" ]; then echo "running: hold-run pid $p, started $(cat "$STATE/started" 2>/dev/null || echo '?')"; else echo "not running"; fi
  o=$(ports_open); [ -n "$o" ] && echo "listening:" && echo "$o"
  [ -e "$SERVE/token" ] && echo "session token file present" || true
  [ -s "$STATE/STUB-CALLS.log" ] && { echo "REFUSED STUB CALLS:"; cat "$STATE/STUB-CALLS.log"; } || true
}

cmd_stop() {
  p=$(running_pid)
  # the harness polls STOP itself, so this works even if hold-run is gone
  [ -d "$SERVE" ] && touch "$SERVE/STOP"
  for _ in $(seq 1 20); do
    { [ -n "$p" ] && kill -0 "$p" 2>/dev/null; } || [ -n "$(ports_open)" ] || break
    sleep 1
  done
  if [ -n "$p" ]; then
    if kill -0 "$p" 2>/dev/null; then
      # hold-run runs the job in its own process group; stop that group, then hold-run
      for c in $(pgrep -P "$p"); do kill -TERM -- "-$c" 2>/dev/null; done; sleep 3
      for c in $(pgrep -P "$p"); do kill -KILL -- "-$c" 2>/dev/null; done
      kill -TERM "$p" 2>/dev/null
    fi
    wait "$p" 2>/dev/null
  fi
  clean_secrets; rm -f "$PIDF"
  sleep 1
  if [ -n "$(ports_open)" ]; then echo "PORTS STILL OPEN:" >&2; ports_open >&2; exit 1; fi
  # the harness binary (go test's odys-eval-server.test; the kernel name is truncated to 15 characters)
  left=$(pgrep -u "$(id -u)" -x 'odys-eval-serve' || true)
  [ -n "$left" ] && { echo "LEFTOVER PROCESS: $left" >&2; exit 1; }
  [ -s "$STATE/STUB-CALLS.log" ] && { echo "REFUSED STUB CALLS:" >&2; cat "$STATE/STUB-CALLS.log" >&2; }
  echo "stopped: ports $BRAIN_PORT/$EVAL_PORT closed, session token and truth-token file removed"
}

case "${1:-}" in
  build) cmd_build ;; start) cmd_start ;; token) cmd_token ;; status) cmd_status ;; stop) cmd_stop ;;
  *) echo "usage: $0 build|start|token|status|stop" >&2; exit 64 ;;
esac
