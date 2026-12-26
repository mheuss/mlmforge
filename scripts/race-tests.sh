#!/usr/bin/env bash
# Runs the Go tests under the race detector in two parts: the slow ones, or the
# rest. Saves go's JSON test record to a file and prints the readable output.
set -euo pipefail

usage="usage: ${0##*/} slow|rest record-file [module-root]"

if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
  echo "$usage" >&2
  exit 1
fi

run=$1
record=$2
module=${3:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}

# Both runs use this one pattern. With a second copy the two could differ, and
# a test could then run in neither.
slow='^TestTreeWriterSnapshotBackoff_'

case "$run" in
  # -count=1 because go can answer from its cache without running a test.
  slow) args=(-count=1 -run "$slow") ;;
  rest) args=(-skip "$slow") ;;
  *)
    echo "unknown run \"$run\"; $usage" >&2
    exit 1
    ;;
esac

(cd "$module" && go test -race -timeout 30m "${args[@]}" ./... -json) \
  | tee "$record" \
  | jq -j 'select(.Action == "output" or .Action == "build-output") | .Output'

if [ "$run" = rest ]; then
  exit 0
fi

# go test exits 0 when -run matches nothing, and when every match is skipped.
passed=$(jq -r --arg slow "$slow" \
  'select(.Action == "pass" and (.Test // "" | test($slow) and (contains("/") | not))) | .Test' \
  "$record" | wc -l)
skipped=$(jq -r --arg slow "$slow" \
  'select(.Action == "skip" and (.Test // "" | test($slow))) | .Test' \
  "$record" | wc -l)

echo "$passed slow tests passed (top level only), $skipped skipped (subtests included); -run was $slow"
if [ "$passed" -eq 0 ] || [ "$skipped" -gt 0 ]; then
  echo "wanted at least 1 passed and 0 skipped" >&2
  exit 1
fi
