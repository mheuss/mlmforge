#!/usr/bin/env bash
# Asserts what the migration number check reports, not only that it failed, so
# a deleted guard cannot hide behind a shared exit code. Each case builds its
# own throwaway git repository.
set -uo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
check=$root/scripts/check-migration-numbers.sh

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The machine's git config must not reach these repositories. A global
# signing key or hook would change what a commit does.
export GIT_CONFIG_GLOBAL=/dev/null
export GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=check-test GIT_AUTHOR_EMAIL=check-test@example.invalid
export GIT_COMMITTER_NAME=check-test GIT_COMMITTER_EMAIL=check-test@example.invalid

pass=0
fail=0

record() {
  local ok=$1 name=$2 detail=$3
  if [ "$ok" = yes ]; then
    pass=$((pass + 1))
  else
    fail=$((fail + 1))
    echo "FAIL $name: $detail"
  fi
}

# Makes a repository in $work/<name> and prints its path.
new_repo() {
  local dir=$work/$1
  git init -q -b main "$dir" || return 1
  git -C "$dir" config commit.gpgsign false
  printf '%s\n' "$dir"
}

# Creates each named file under migrations/ and commits them.
add_migrations() {
  local dir=$1 f
  shift
  mkdir -p "$dir/migrations"
  for f in "$@"; do
    printf -- '-- %s\n' "$f" > "$dir/migrations/$f"
  done
  git -C "$dir" add -A
  git -C "$dir" commit -q -m "add $*"
}

# A repository whose first commit holds migrations 000001 to 000003.
base_repo() {
  local dir
  dir=$(new_repo "$1") || return 1
  add_migrations "$dir" \
    000001_a.up.sql 000001_a.down.sql \
    000002_b.up.sql 000002_b.down.sql \
    000003_c.up.sql 000003_c.down.sql
  printf '%s\n' "$dir"
}

# Runs the check inside a repository and asserts the exit code and a phrase.
expect() {
  local want_rc=$1 want_msg=$2 name=$3 dir=$4 out rc
  shift 4
  out=$(cd "$dir" && "$check" "$@" 2>&1)
  rc=$?
  if [ "$rc" != "$want_rc" ]; then
    record no "$name" "wanted rc=$want_rc, got rc=$rc: $out"
  elif [[ $out != *"$want_msg"* ]]; then
    record no "$name" "wanted output containing \"$want_msg\", got: $out"
  else
    record yes "$name" ""
  fi
}

# An equal number under another name is the case a version comparison misses.
repo=$(base_repo equal)
add_migrations "$repo" 000003_other.up.sql 000003_other.down.sql
expect 1 "migrations/000003_other.up.sql is numbered 000003, at or below 000003" \
  "equal number under another name" "$repo" HEAD^1

# Base skips 000002, so a late 000002 collides with nothing and only the
# ordering rule can catch it.
repo=$(new_repo below) || exit 1
add_migrations "$repo" 000001_a.up.sql 000001_a.down.sql 000003_c.up.sql 000003_c.down.sql
add_migrations "$repo" 000002_late.up.sql 000002_late.down.sql
expect 1 "migrations/000002_late.up.sql is numbered 000002, at or below 000003" \
  "number below the highest" "$repo" HEAD^1

repo=$(base_repo valid)
add_migrations "$repo" 000004_d.up.sql 000004_d.down.sql
expect 0 "2 new migration files, all numbered above 000003" \
  "valid new number" "$repo" HEAD^1

repo=$(base_repo none)
printf 'readme\n' > "$repo/README"
git -C "$repo" add README
git -C "$repo" commit -q -m "no migration"
expect 0 "no new migration files at head" \
  "no new migration" "$repo" HEAD^1

# Both files sit above base, so only the duplicate rule can catch them.
repo=$(base_repo twice)
add_migrations "$repo" 000004_d.up.sql 000004_e.up.sql
expect 1 "migration 000004 has two up files at head: 000004_d and 000004_e" \
  "two new files with one number" "$repo" HEAD^1

# A depth-1 clone holds HEAD but not HEAD^1, as a CI checkout with too
# shallow a fetch would.
repo=$(base_repo shallow-src)
add_migrations "$repo" 000004_d.up.sql 000004_d.down.sql
git clone -q --depth 1 "file://$repo" "$work/shallow" 2>/dev/null
expect 1 "cannot resolve the base revision \"HEAD^1\"" \
  "base rev missing" "$work/shallow" HEAD^1

repo=$(new_repo empty-base) || exit 1
printf 'readme\n' > "$repo/README"
git -C "$repo" add README
git -C "$repo" commit -q -m "no migrations yet"
add_migrations "$repo" 000001_a.up.sql 000001_a.down.sql
expect 1 "has no migrations/ directory" \
  "base with no migrations" "$repo" HEAD^1

repo=$(base_repo malformed)
add_migrations "$repo" 000004_Bad.up.sql
expect 1 "migrations/000004_Bad.up.sql at the head revision" \
  "malformed file name" "$repo" HEAD^1

echo "$pass passed, $fail failed"
[ "$fail" -eq 0 ]
