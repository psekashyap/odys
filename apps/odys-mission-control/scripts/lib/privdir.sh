# Private working directories for the root-run gate tooling (T-1, T-2, T-4).
#
# A script sources this file and calls `private_dir VAR TEMPLATE` for each
# directory it writes into. Without an override the directory is a fresh
# mktemp directory (0700). An override (the operator's or the gate's choice)
# is accepted only when it is absolute, resolves outside the repository, is
# not a symlink, and is either absent (then created 0700 under an existing
# parent) or an empty directory owned by the effective uid with mode 0700;
# every ancestor must be unwritable by group and others unless it is
# root-owned and sticky (/tmp). Nothing is ever repaired or adopted.
#
# `safe_rm DIR` removes only a directory this run created through
# private_dir (or registered with privdir_own), that is still a non-symlink
# directory owned by the effective uid: a cleanup can never follow a
# substituted path. `privdir_own DIR` registers a directory this run created
# itself (mkdir under a private_dir) so safe_rm may remove it.
#
# Every function returns non-zero with a one-line reason on stderr; callers
# `|| exit`.

PRIVDIR_OWNED=()
privdir_repo="${PRIVDIR_REPO:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd -P)}"

privdir_fail() { echo "privdir: refusing $1: $2" >&2; return 1; }

# privdir_check_ancestors DIR: every ancestor of DIR (not DIR itself) is not
# writable by group or others, unless root-owned and sticky.
privdir_check_ancestors() {
  local d="$1" p mode uid
  p="$(dirname -- "$d")"
  while :; do
    read -r mode uid < <(stat -c '%a %u' -- "$p") || return 1
    local perm=$(( 8#$mode & 8#7777 ))
    if (( perm & 8#022 )); then
      (( uid == 0 && perm & 8#1000 )) || privdir_fail "$d" "ancestor $p is writable by group or others and not a root-owned sticky directory" || return 1
    fi
    [[ "$p" == / ]] && break
    p="$(dirname -- "$p")"
  done
}

privdir_outside_repo() {
  local real; real="$(cd "$1" 2>/dev/null && pwd -P)" || real="$1"
  case "$real/" in "$privdir_repo"/*) privdir_fail "$1" "lies inside the repository $privdir_repo" ;; esac
}

# private_dir VAR TEMPLATE
private_dir() {
  # the caller's variable is reached by name; no local may shadow it
  local __pd_var="$1" __pd_tmpl="$2" __pd
  __pd="${!__pd_var:-}"
  if [[ -z "$__pd" ]]; then
    __pd="$(mktemp -d "${TMPDIR:-/tmp}/$__pd_tmpl.XXXXXX")" || privdir_fail "$__pd_tmpl" "mktemp failed" || return 1
    chmod 0700 -- "$__pd" || return 1
    privdir_check_ancestors "$__pd" || { rmdir -- "$__pd"; return 1; }
    privdir_outside_repo "$__pd" || { rmdir -- "$__pd"; return 1; }
  else
    [[ "$__pd" == /* ]] || privdir_fail "$__pd" "must be an absolute path" || return 1
    [[ "$__pd" != *..* ]] || privdir_fail "$__pd" "must not contain .." || return 1
    if [[ -L "$__pd" ]]; then privdir_fail "$__pd" "is a symlink" || return 1; fi
    # outside the repository, decided before anything is created: the
    # directory itself when it exists, else its parent
    if [[ -d "$__pd" ]]; then privdir_outside_repo "$__pd" || return 1; else privdir_outside_repo "$(dirname -- "$__pd")" || return 1; fi
    if [[ -e "$__pd" ]]; then
      [[ -d "$__pd" ]] || privdir_fail "$__pd" "is not a directory" || return 1
      local __pd_mode __pd_uid
      read -r __pd_mode __pd_uid < <(stat -c '%a %u' -- "$__pd") || return 1
      [[ "$__pd_uid" == "$(id -u)" ]] || privdir_fail "$__pd" "is owned by uid $__pd_uid, not $(id -u)" || return 1
      [[ "$__pd_mode" == 700 ]] || privdir_fail "$__pd" "has mode $__pd_mode, not 0700" || return 1
      [[ -z "$(ls -A -- "$__pd")" ]] || privdir_fail "$__pd" "is not empty" || return 1
    else
      [[ -d "$(dirname -- "$__pd")" ]] || privdir_fail "$__pd" "its parent does not exist" || return 1
      mkdir -m 0700 -- "$__pd" || privdir_fail "$__pd" "cannot be created" || return 1
    fi
    privdir_check_ancestors "$__pd" || return 1
  fi
  PRIVDIR_OWNED+=("$__pd")
  printf -v "$__pd_var" '%s' "$__pd"
}

# privdir_own DIR: register a directory this run created under a private
# directory, so safe_rm may remove it.
privdir_own() { PRIVDIR_OWNED+=("$1"); }

# safe_rm DIR
safe_rm() {
  local d="$1" o found=0
  for o in "${PRIVDIR_OWNED[@]}"; do [[ "$o" == "$d" ]] && found=1; done
  (( found )) || privdir_fail "$d" "not a directory this run created" || return 1
  [[ -d "$d" && ! -L "$d" ]] || privdir_fail "$d" "not a directory, or a symlink" || return 1
  [[ "$(stat -c %u -- "$d")" == "$(id -u)" ]] || privdir_fail "$d" "not owned by this uid" || return 1
  rm -rf -- "$d"
}
