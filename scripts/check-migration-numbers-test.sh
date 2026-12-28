#!/usr/bin/env bash
# Asserts what the migration number check reports, not only that it failed, so
# a deleted guard cannot hide behind a shared exit code.
set -uo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
check=$root/scripts/check-migration-numbers.sh

die() {
  echo "check-migration-numbers-test: $*" >&2
  exit 1
}

work=$(mktemp -d) || die "mktemp -d failed."
[ -n "$work" ] && [ -d "$work" ] || die "mktemp -d gave no directory."
trap 'rm -rf "$work"' EXIT
cd "$work" || die "cannot cd to $work."

# The machine's git config must not reach these repositories. A global
# signing key or hook would change what a commit does.
export GIT_CONFIG_GLOBAL=/dev/null
export GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=check-test GIT_AUTHOR_EMAIL=check-test@example.invalid
export GIT_COMMITTER_NAME=check-test GIT_COMMITTER_EMAIL=check-test@example.invalid

pass=0
fail=0
skip=0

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
  git -C "$dir" config commit.gpgsign false || return 1
  printf '%s\n' "$dir"
}

in_work() {
  case $1 in
    "$work"/?*) ;;
    *) die "refusing to touch \"$1\", which is outside $work." ;;
  esac
}

# Commits whatever is staged and unstaged in a test repository.
commit_all() {
  in_work "$1"
  git -C "$1" add -A || die "git add failed in $1."
  git -C "$1" commit -q -m "$2" || die "git commit failed in $1."
}

# Creates each named file under migrations/ and commits them.
add_migrations() {
  local dir=$1 f
  shift
  in_work "$dir"
  mkdir -p "$dir/migrations" || die "mkdir failed in $dir."
  for f in "$@"; do
    printf -- '-- %s\n' "$f" > "$dir/migrations/$f" || die "cannot write $f."
  done
  commit_all "$dir" "add $*"
}

# Makes a repository whose first commit holds the named migrations, and
# prints its path. With no names it holds 000001 to 000003.
base_repo() {
  local dir name=$1
  shift
  if [ "$#" -eq 0 ]; then
    set -- 000001_a.up.sql 000001_a.down.sql \
      000002_b.up.sql 000002_b.down.sql \
      000003_c.up.sql 000003_c.down.sql
  fi
  dir=$(new_repo "$name") || return 1
  (add_migrations "$dir" "$@") || return 1
  printf '%s\n' "$dir"
}

# Runs the check inside a directory and asserts the exit code and a phrase.
# The variables in check_env are set for the check alone.
check_env=()
expect() {
  local want_rc=$1 want_msg=$2 name=$3 dir=$4 out rc
  shift 4
  out=$(cd "$dir" && env ${check_env[@]+"${check_env[@]}"} "$check" "$@" 2>&1)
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
repo=$(base_repo equal) || die "setup failed: equal"
add_migrations "$repo" 000003_other.up.sql 000003_other.down.sql
expect 1 "migrations/000003_other.up.sql is numbered 000003, at or below 000003" \
  "equal number under another name" "$repo" HEAD^1

# Base skips 000002, so the late 000002 shares its number with no file.
repo=$(base_repo below 000001_a.up.sql 000001_a.down.sql 000003_c.up.sql 000003_c.down.sql) ||
  die "setup failed: below"
add_migrations "$repo" 000002_late.up.sql 000002_late.down.sql
expect 1 "migrations/000002_late.up.sql is numbered 000002, at or below 000003" \
  "number below the highest" "$repo" HEAD^1

repo=$(base_repo valid) || die "setup failed: valid"
add_migrations "$repo" 000004_d.up.sql 000004_d.down.sql
expect 0 "2 new migration files, all numbered above 000003" \
  "valid new number" "$repo" HEAD^1

# 000008 and 000009 are not octal numbers.
repo=$(base_repo octal 000008_h.up.sql 000009_i.up.sql) || die "setup failed: octal"
add_migrations "$repo" 000010_j.up.sql
expect 0 "1 new migration files, all numbered above 000009" \
  "numbers with 8 and 9 read as decimal" "$repo" HEAD^1

repo=$(base_repo none) || die "setup failed: none"
printf 'readme\n' > "$repo/README" || die "cannot write README."
commit_all "$repo" "no migration"
expect 0 "no new migration files at head" \
  "no new migration" "$repo" HEAD^1

# Both files are numbered above base's highest.
repo=$(base_repo twice) || die "setup failed: twice"
add_migrations "$repo" 000004_d.up.sql 000004_e.up.sql
expect 1 "migration 000004 has two up files at head: 000004_d and 000004_e" \
  "two new files with one number" "$repo" HEAD^1

# A depth-1 clone holds HEAD but not HEAD^1.
repo=$(base_repo shallow-src) || die "setup failed: shallow-src"
add_migrations "$repo" 000004_d.up.sql 000004_d.down.sql
git clone -q --depth 1 "file://$repo" "$work/shallow" 2>/dev/null || die "shallow clone failed."
expect 1 "cannot resolve the base revision \"HEAD^1\"" \
  "base rev missing" "$work/shallow" HEAD^1

repo=$(base_repo head-missing) || die "setup failed: head-missing"
expect 1 "cannot resolve the head revision \"no-such-rev\"" \
  "head rev missing" "$repo" HEAD no-such-rev

repo=$(new_repo empty-base) || die "setup failed: empty-base"
printf 'readme\n' > "$repo/README" || die "cannot write README."
commit_all "$repo" "no migrations yet"
add_migrations "$repo" 000001_a.up.sql 000001_a.down.sql
expect 1 "the base revision" \
  "base with no migrations (revision named)" "$repo" HEAD^1
expect 1 "has no migrations/ directory" \
  "base with no migrations" "$repo" HEAD^1

repo=$(base_repo blob) || die "setup failed: blob"
in_work "$repo"
git -C "$repo" rm -q -r migrations || die "git rm failed."
printf 'not a directory\n' > "$repo/migrations" || die "cannot write migrations."
commit_all "$repo" "migrations becomes a file"
expect 1 "migrations at the head revision" \
  "migrations is a file at head (revision named)" "$repo" HEAD^1
expect 1 "is a blob, not a directory" \
  "migrations is a file at head" "$repo" HEAD^1

# The base's migrations tree object is deleted.
repo=$(base_repo lost-object) || die "setup failed: lost-object"
tree=$(git -C "$repo" rev-parse HEAD:migrations) || die "rev-parse failed."
add_migrations "$repo" 000004_d.up.sql
obj=$repo/.git/objects/${tree:0:2}/${tree:2}
[ -f "$obj" ] || die "tree object $tree is not a loose object."
rm -f "$obj" || die "cannot remove tree object."
expect 1 "git cat-file could not read migrations at the base revision" \
  "unreadable base tree" "$repo" HEAD^1

# The ADR-022 recovery after a same-number clash reached base.
repo=$(base_repo clash-same 000004_a.up.sql 000004_b.up.sql) || die "setup failed: clash-same"
in_work "$repo"
git -C "$repo" mv migrations/000004_b.up.sql migrations/000006_b.up.sql || die "git mv failed."
commit_all "$repo" "renumber 000004_b"
expect 0 "1 new migration files, all numbered above 000004" \
  "renumber after a same-number clash on base" "$repo" HEAD^1

# The ADR-022 recovery after a lower-number clash reached base.
repo=$(base_repo clash-lower 000005_a.up.sql 000004_b.up.sql) || die "setup failed: clash-lower"
in_work "$repo"
git -C "$repo" mv migrations/000004_b.up.sql migrations/000006_b.up.sql || die "git mv failed."
commit_all "$repo" "renumber 000004_b"
expect 0 "1 new migration files, all numbered above 000005" \
  "renumber after a lower-number clash on base" "$repo" HEAD^1

repo=$(base_repo malformed) || die "setup failed: malformed"
add_migrations "$repo" 000004_Bad.up.sql
expect 1 "migrations/000004_Bad.up.sql at the head revision" \
  "malformed file name" "$repo" HEAD^1

# A full-width digit (U+FF14) is no ASCII digit, whatever the caller's locale.
# Without en_US.UTF-8 this case proves nothing, so it is skipped and counted
# as skipped.
locales=$(locale -a 2>/dev/null)
if grep -qixE 'en_US\.utf-?8' <<< "$locales"; then
  repo=$(base_repo fullwidth) || die "setup failed: fullwidth"
  add_migrations "$repo" "00000４_x.up.sql"
  check_env=(LC_ALL=en_US.UTF-8)
  expect 1 "does not match" \
    "full-width digit under en_US.UTF-8" "$repo" HEAD^1
  check_env=()
else
  skip=$((skip + 1))
  echo "SKIP full-width digit under en_US.UTF-8: locale -a lists no en_US.UTF-8."
fi

# The check runs from a subdirectory of the repository.
repo=$(base_repo subdir) || die "setup failed: subdir"
add_migrations "$repo" 000004_d.up.sql
expect 0 "read 6 files in migrations/ at base" \
  "run from a subdirectory" "$repo/migrations" HEAD^1

expect 1 "usage:" "no arguments" "$work"

echo "$pass passed, $fail failed, $skip skipped"
[ "$fail" -eq 0 ]
