#!/usr/bin/env bash
# Apply ODYS OS-level isolation to an exported bundle (SECURITY-MODEL.md):
#
#   <bundle>/                 root:root            0755
#   <bundle>/BUNDLE.json      root:root            0644
#   <bundle>/brain/**         root:odys-brainread  dirs 0750, files 0640
#   <bundle>/evaluator/**     root:odys-eval       dirs 0750, files 0640
#   <key-file>                odys-eval:odys-eval  0400
#
# odys-brain is a member of odys-brainread only, so a Brain server running
# as odys-brain cannot traverse evaluator/ (EACCES) even if the code or
# os.Root had a bug. odys-eval belongs to odys-brainread and odys-eval.
# Accounts are created as system users without a login shell when missing.
#
# usage: scripts/isolate-bundle.sh <bundle-dir> [<session-key-file>]   (root)
#
# The key argument is checked before any ownership changes; an invalid key
# (missing, symlink, inside the bundle or a git checkout, shared directory)
# refuses the whole run and leaves the bundle untouched.
set -euo pipefail

bundle="${1:?usage: isolate-bundle.sh <bundle-dir> [<session-key-file>]}"
key="${2:-}"
[[ "$(id -u)" == 0 ]] || { echo "isolate-bundle: must run as root" >&2; exit 2; }
[[ -f "$bundle/BUNDLE.json" && -d "$bundle/brain" && -d "$bundle/evaluator" ]] || {
  echo "isolate-bundle: $bundle is not an ODYS bundle" >&2; exit 2; }
if find "$bundle" -type l | grep -q .; then
  echo "isolate-bundle: refusing a bundle that contains symlinks" >&2; exit 2
fi
# The key, when given, is validated BEFORE anything is changed (F-3): an
# absolute path to an existing regular file (not a symlink), outside the
# bundle, outside any git checkout, in a directory not writable by group or
# others. A refusal leaves the bundle exactly as it was.
if [[ -n "$key" ]]; then
  [[ "$key" == /* ]] || { echo "isolate-bundle: refusing key $key: not an absolute path" >&2; exit 2; }
  [[ ! -L "$key" ]] || { echo "isolate-bundle: refusing key $key: a symbolic link" >&2; exit 2; }
  [[ -f "$key" ]] || { echo "isolate-bundle: refusing key $key: not an existing regular file" >&2; exit 2; }
  keydir="$(cd "$(dirname "$key")" && pwd -P)"
  bundle_real="$(cd "$bundle" && pwd -P)"
  [[ "$keydir" != "$bundle_real" && "$keydir" != "$bundle_real"/* ]] || { echo "isolate-bundle: refusing key $key: inside the bundle" >&2; exit 2; }
  d="$keydir"
  while :; do
    [[ -e "$d/.git" ]] && { echo "isolate-bundle: refusing key $key: inside a git checkout ($d)" >&2; exit 2; }
    [[ "$d" == / ]] && break
    d="$(dirname "$d")"
  done
  mode="$(stat -c %a "$keydir")"
  (( (8#$mode & 8#022) == 0 )) || { echo "isolate-bundle: refusing key $key: its directory $keydir is writable by group or others (mode $mode)" >&2; exit 2; }
fi

ensure_group() { getent group "$1" >/dev/null || groupadd --system "$1"; }
ensure_user() { # user, supplementary groups (the primary group is the user's own)
  local user="$1" groups="$2"
  ensure_group "$user"
  if getent passwd "$user" >/dev/null; then
    # an existing account is never adopted or changed: its supplementary
    # groups must already be exactly the expected ones (T-4)
    local have want shell home pgid
    have="$(id -Gn "$user" | tr ' ' '\n' | sort -u | tr '\n' ,)"
    want="$( (tr , '\n' <<<"$groups"; echo "$user") | sort -u | tr '\n' ,)"
    [[ "$have" == "$want" ]] || { echo "isolate-bundle: refusing to adopt the existing account $user: its groups are {${have%,}}, expected {${want%,}}" >&2; exit 2; }
    # and the rest of its shape: no login shell, no home, its own primary group
    IFS=: read -r _ _ _ pgid _ home shell < <(getent passwd "$user")
    [[ "$shell" == /usr/sbin/nologin || "$shell" == /sbin/nologin || "$shell" == /bin/false ]] || { echo "isolate-bundle: refusing to adopt $user: login shell $shell" >&2; exit 2; }
    [[ "$home" == /nonexistent || ! -d "$home" ]] || { echo "isolate-bundle: refusing to adopt $user: it has a home directory $home" >&2; exit 2; }
    [[ "$pgid" == "$(getent group "$user" | cut -d: -f3)" ]] || { echo "isolate-bundle: refusing to adopt $user: its primary group is not $user" >&2; exit 2; }
  else
    useradd --system --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin --gid "$user" --groups "$groups" "$user"
  fi
}
ensure_group odys-brainread
ensure_user odys-brain odys-brainread
ensure_user odys-eval odys-brainread,odys-eval

chown root:root "$bundle" "$bundle/BUNDLE.json"
chmod 0755 "$bundle"
chmod 0644 "$bundle/BUNDLE.json"
chown -R root:odys-brainread "$bundle/brain"
find "$bundle/brain" -type d -exec chmod 0750 {} +
find "$bundle/brain" -type f -exec chmod 0640 {} +
chown -R root:odys-eval "$bundle/evaluator"
find "$bundle/evaluator" -type d -exec chmod 0750 {} +
find "$bundle/evaluator" -type f -exec chmod 0640 {} +
if [[ -n "$key" ]]; then
  chown odys-eval:odys-eval "$key"
  chmod 0400 "$key"
fi
echo "isolate-bundle: $bundle isolated (brain: odys-brainread, evaluator: odys-eval)"
