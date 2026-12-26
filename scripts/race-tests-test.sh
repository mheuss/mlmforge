#!/usr/bin/env bash
# Asserts that the two race runs split the tests between them, and that the
# slow run fails when it ran nothing.
set -uo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
race=$root/scripts/race-tests.sh
ci=$root/.github/workflows/ci.yml
nightly=$root/.github/workflows/race-nightly.yml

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

equal() {
  local name=$1 want=$2 got=$3
  if [ "$got" = "$want" ]; then
    record yes "$name" ""
  else
    record no "$name" "wanted \"$want\", got \"$got\""
  fi
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# A go that writes down its directory and arguments, prints a canned test record and exits
# with a chosen status.
shim=$work/shim
mkdir -p "$shim"
cat > "$shim/go" <<'SHIM'
#!/usr/bin/env bash
pwd -P > "$SHIM_ARGS.dir"
printf '%s\n' "$@" > "$SHIM_ARGS"
cat "$SHIM_RECORD"
exit "$SHIM_RC"
SHIM
chmod +x "$shim/go"

event() {
  printf '{"Action":"%s","Package":"example.com/p","Test":"%s"}\n' "$1" "$2"
}

slow=TestTreeWriterSnapshotBackoff_One
{ event run "$slow"; event pass "$slow"; } > "$work/passed"
printf '{"Action":"pass","Package":"example.com/p"}\n' > "$work/none"
{ event pass "$slow"; event skip TestTreeWriterSnapshotBackoff_Two; } > "$work/one-skipped"
{ event skip "$slow/part"; event pass "$slow"; } > "$work/part-skipped"
event skip "$slow" > "$work/all-skipped"
event pass TestOther > "$work/other"
printf 'not json\n' > "$work/broken"

# Asserts the exit code and that the output contains a phrase naming the guard.
expect() {
  local want_rc=$1 want_msg=$2 name=$3 canned=$4 go_rc=$5 out rc
  shift 5
  out=$(PATH="$shim:$PATH" SHIM_ARGS="$work/args" SHIM_RECORD="$work/$canned" SHIM_RC="$go_rc" \
    "$race" "$@" 2>&1)
  rc=$?
  if [ "$rc" != "$want_rc" ]; then
    record no "$name" "wanted rc=$want_rc, got rc=$rc: $out"
  elif [ -n "$want_msg" ] && [[ $out != *"$want_msg"* ]]; then
    record no "$name" "wanted output containing \"$want_msg\", got: $out"
  else
    record yes "$name" ""
  fi
}

# Prints the argument that follows a flag in the last shim call.
after() {
  grep -xF -A1 -e "$1" "$work/args" | sed -n 2p
}

out=$work/out.json
expect 0 "1 slow tests passed" "a slow run that passed"       passed       0 slow "$out"
only=$(after -run)
equal "the slow run's whole command" \
  "test -race -count=1 -timeout 30m -run $only ./... -json" "$(paste -sd ' ' "$work/args")"
equal "the slow run starts at the repo root" "$(cd "$root" && pwd -P)" "$(cat "$work/args.dir")"
equal "the test record is saved" "$(cat "$work/passed")" "$(cat "$out")"

expect 0 ""                    "a run of the rest that passed" other       0 rest "$out"
skipped=$(after -skip)
equal "the whole command of the run of the rest" \
  "test -race -count=1 -timeout 30m -skip $skipped ./... -json" "$(paste -sd ' ' "$work/args")"
equal "the run of the rest starts at the repo root" "$(cd "$root" && pwd -P)" "$(cat "$work/args.dir")"

if [ -n "$only" ]; then
  record yes "the slow run names a pattern" ""
else
  record no "the slow run names a pattern" "no value follows -run"
fi
equal "one run skips exactly what the other runs" "$only" "$skipped"

expect 1 "0 slow tests passed" "a filter that matched nothing" none        0 slow "$out"
expect 1 "0 slow tests passed" "only other tests ran"          other       0 slow "$out"
expect 1 "1 skipped"           "one slow test skipped"         one-skipped 0 slow "$out"
expect 1 "1 skipped"           "part of a slow test skipped"   part-skipped 0 slow "$out"
expect 1 "0 slow tests passed" "every slow test skipped"       all-skipped 0 slow "$out"
expect 1 ""                    "a slow run go reports failed"  passed      1 slow "$out"
expect 1 ""                    "a run of the rest go reports failed" other 1 rest "$out"

expect 1 "usage:" "no arguments"     passed 0
expect 1 "usage:" "no record path"   passed 0 slow
expect 1 "usage:" "too many arguments" passed 0 slow "$out" "$work" junk
expect 1 "unknown run \"fast\"" "an unknown run" passed 0 fast "$out"

PATH="$shim:$PATH" SHIM_ARGS="$work/args" SHIM_RECORD="$work/broken" SHIM_RC=0 \
  "$race" slow "$out" > /dev/null 2>&1
rc=$?
if [ "$rc" != 0 ]; then
  record yes "an unreadable test record" ""
else
  record no "an unreadable test record" "wanted a non-zero exit, got rc=0"
fi

# These use the real go, not the shim.
module=$work/module
mkdir -p "$module/a" "$module/b"
printf 'module example.com/fixture\n\ngo 1.21\n' > "$module/go.mod"
cat > "$module/a/a_test.go" <<'GO'
package a

import "testing"

func TestTreeWriterSnapshotBackoff_InA(t *testing.T) { t.Run("part", func(t *testing.T) {}) }
func TestTreeWriterSnapshotBackoff(t *testing.T)     {}
func TestOther(t *testing.T)                         { t.Run("TestTreeWriterSnapshotBackoff_x", func(t *testing.T) {}) }
GO
cat > "$module/b/b_test.go" <<'GO'
package b

import "testing"

func TestTreeWriterSnapshotBackoff_InB(t *testing.T)    {}
func TestAfterTreeWriterSnapshotBackoff_(t *testing.T) {}
GO

names() {
  jq -r 'select(.Action == "pass" and .Test != null) | "\(.Package) \(.Test)"' "$@" | sort
}

if go_out=$( (cd "$module" && go test -json ./...) 2>&1); then
  printf '%s\n' "$go_out" > "$work/all.json"
  for run in slow rest; do
    if ! run_out=$("$race" "$run" "$work/$run.json" "$module" 2>&1); then
      record no "the $run run of the fixture module" "$run_out"
    fi
  done
  equal "both runs together are every test, each once" \
    "$(names "$work/all.json")" "$(names "$work/slow.json" "$work/rest.json")"
  equal "the slow run finds its tests in both packages" "2" \
    "$(names "$work/slow.json" | grep -c ' [^/]*$')"
else
  record no "the fixture module's tests" "$go_out"
fi

rm "$module/b/b_test.go"
sed -i 's/Backoff_InA/Renamed/' "$module/a/a_test.go"
run_out=$("$race" slow "$work/renamed.json" "$module" 2>&1)
rc=$?
if [ "$rc" = 1 ] && [[ $run_out == *"0 slow tests passed"* ]]; then
  record yes "renamed tests fail the slow run" ""
else
  record no "renamed tests fail the slow run" "rc=$rc: $run_out"
fi

# Prints a workflow without its full-line comments, with continued lines joined.
active() {
  grep -v '^[[:space:]]*#' "$1" | sed -e ':a' -e '/\\$/{N;s/\\\n//;ta' -e '}'
}

# The whole step, so an added argument, || true or a condition on it differs.
calls() {
  active "$1" | grep -B2 -A1 -F 'race-tests.sh' | sed 's/^ *//'
}

step='- name: Test with the race detector
id: test
run: scripts/race-tests.sh'
equal "ci.yml runs the rest, once" \
  "$step rest \"\$RUNNER_TEMP/gotest-race.json\"" "$(calls "$ci")"
equal "race-nightly.yml runs the slow tests, once" \
  "$step slow \"\$RUNNER_TEMP/gotest-race-slow.json\"" "$(calls "$nightly")"
equal "race-nightly.yml has a schedule" "1" \
  "$(active "$nightly" | grep -A1 -xF '  schedule:' | grep -cE '^    - cron: "[^"]+"$')"
for wf in "$root"/.github/workflows/*; do
  name=${wf##*/}
  equal "$name calls go test -race nowhere itself" "" "$(active "$wf" | grep -E 'go test.* -race')"
  equal "$name holds no copy of the pattern" "" "$(grep -F SnapshotBackoff "$wf")"
  equal "$name has no condition on a whole job" "" "$(active "$wf" | grep -E '^    "?if"? *:')"
  equal "$name lets no failure through" "" "$(active "$wf" | grep -F continue-on-error)"
done
equal "ci.yml has no schedule" "" "$(active "$ci" | grep -iE 'schedule|cron')"
equal "no test file is left out of a race build" "" \
  "$(grep -rlE --include='*_test.go' '^//go:build.*!race' "$root/cmd" "$root/internal")"

echo "$pass passed, $fail failed, of $((pass + fail))"
[ "$fail" = 0 ]
