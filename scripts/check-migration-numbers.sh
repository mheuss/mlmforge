#!/usr/bin/env bash
# Fails when a migration added since <base-rev> is numbered at or below the
# highest migration at <base-rev>, or when <head-rev> holds two names for one
# number and direction.
#
# A new migration is a file at head that is not at base. Version numbers do not
# decide what is new, so a second 000023 under another name is still caught.
# A renamed migration counts as new. It fails unless its new number is above
# base's highest.
set -uo pipefail

# In the C locale a regex range such as [0-9] matches ASCII only. Under
# en_US.UTF-8 it also matches full-width digits.
export LC_ALL=C

# Refuses bash older than 4.4.
if [ "${BASH_VERSINFO[0]}" -lt 4 ] || { [ "${BASH_VERSINFO[0]}" -eq 4 ] && [ "${BASH_VERSINFO[1]}" -lt 4 ]; }; then
  echo "check-migration-numbers: needs bash 4.4 or later, this is $BASH_VERSION." >&2
  exit 1
fi

if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
  echo "usage: ${0##*/} <base-rev> [<head-rev>]" >&2
  exit 1
fi

base_rev=$1
head_rev=${2:-HEAD}
name_re='^[0-9]{6}_[a-z0-9_]+\.(up|down)\.sql$'

tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT

refuse() {
  echo "check-migration-numbers: $*" >&2
  exit 1
}

# Prints the commit a revision names, or refuses naming the revision.
resolve() {
  local which=$1 rev=$2 sha
  if ! sha=$(git rev-parse --verify -q "$rev^{commit}"); then
    refuse "cannot resolve the $which revision \"$rev\" to a commit. A shallow clone may not hold it."
  fi
  printf '%s\n' "$sha"
}

# Fills the named array with the file names under migrations/ at a commit.
# Refuses when the directory is missing, the listing fails, or a name does not
# match the migration pattern.
list_migrations() {
  local which=$1 sha=$2 type f
  local -n into=$3
  if ! git ls-tree --full-tree --name-only "$sha" -- migrations > "$tmp"; then
    refuse "git ls-tree failed listing the top level of the $which revision ${sha:0:12}."
  fi
  if ! [ -s "$tmp" ]; then
    refuse "the $which revision ${sha:0:12} has no migrations/ directory."
  fi
  if ! type=$(git cat-file -t "$sha:migrations"); then
    refuse "git cat-file could not read migrations at the $which revision ${sha:0:12}."
  fi
  if [ "$type" != tree ]; then
    refuse "migrations at the $which revision ${sha:0:12} is a $type, not a directory."
  fi
  if ! git ls-tree --full-tree -z --name-only "$sha:migrations" > "$tmp"; then
    refuse "git ls-tree failed listing migrations/ at the $which revision ${sha:0:12}."
  fi
  mapfile -d '' into < "$tmp"
  if [ "${#into[@]}" -eq 0 ]; then
    refuse "the $which revision ${sha:0:12} has no files in migrations/."
  fi
  for f in "${into[@]}"; do
    if ! [[ $f =~ $name_re ]]; then
      refuse "migrations/$f at the $which revision ${sha:0:12} does not match $name_re."
    fi
  done
}

base_sha=$(resolve base "$base_rev") || exit 1
head_sha=$(resolve head "$head_rev") || exit 1

base_files=()
head_files=()
list_migrations base "$base_sha" base_files
list_migrations head "$head_sha" head_files

# 10# keeps a leading zero from reading as octal.
base_max=0
declare -A in_base=()
for f in "${base_files[@]}"; do
  in_base[$f]=1
  n=$((10#${f:0:6}))
  if [ "$n" -gt "$base_max" ]; then
    base_max=$n
  fi
done

problems=()
new_files=()
declare -A owner=()
for f in "${head_files[@]}"; do
  num=${f:0:6}
  rest=${f#*.}
  dir=${rest%%.*}
  key=$num.$dir
  name=${f%%.*}
  if [ -n "${owner[$key]:-}" ] && [ "${owner[$key]}" != "$name" ]; then
    problems+=("migration $num has two $dir files at head: ${owner[$key]} and $name.")
  else
    owner[$key]=$name
  fi
  if [ -z "${in_base[$f]:-}" ]; then
    new_files+=("$f")
    # 10# keeps a leading zero from reading as octal.
    if [ "$((10#$num))" -le "$base_max" ]; then
      problems+=("migrations/$f is numbered $num, at or below $(printf '%06d' "$base_max"), the highest at base. Renumber it above $(printf '%06d' "$base_max").")
    fi
  fi
done

if [ "${#problems[@]}" -gt 0 ]; then
  printf 'check-migration-numbers: %s\n' "${problems[@]}" >&2
  exit 1
fi

highest=$(printf '%06d' "$base_max")
echo "check-migration-numbers: read ${#base_files[@]} files in migrations/ at base ${base_sha:0:12}, highest $highest, and ${#head_files[@]} at head ${head_sha:0:12}."
if [ "${#new_files[@]}" -eq 0 ]; then
  echo "check-migration-numbers: no new migration files at head. No number and direction is named twice."
else
  echo "check-migration-numbers: ${#new_files[@]} new migration files, all numbered above $highest. No number and direction is named twice."
fi
