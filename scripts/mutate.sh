#!/usr/bin/env bash
# ==============================================================================
# Mutation-tests Go packages with gremlins and fails when one catches fewer than
# MUTATION_EFFICACY percent of its mutants. All packages are run first.
#
#   scripts/mutate.sh ./pkg/routing ./pkg/config ...
#
# gremlins 0.6.0 ignores --threshold-efficacy on the command line and succeeds
# whatever the score, so the score is computed here from its summary.
# Packages listed in MUTATION_REPORT_ONLY are measured but cannot fail the run.
# ==============================================================================
set -euo pipefail

GREMLINS="${GREMLINS:-gremlins}"
MUTATION_EFFICACY="${MUTATION_EFFICACY:-97}"
MUTATION_REPORT_ONLY="${MUTATION_REPORT_ONLY:-}"

out="$(mktemp)"
trap 'rm -f "$out"' EXIT
summary=""
failed=0

for pkg in "$@"; do
  echo "==> $pkg"
  score=""
  if "$GREMLINS" unleash --workers 1 --timeout-coefficient 30 -S lt "$pkg" 2>&1 | tee "$out"; then
    if grep -q "No results to report" "$out"; then
      score="100.00"
    else
      score="$(sed -nE 's/.*Killed: ([0-9]+), Lived: ([0-9]+),.*/\1 \2/p' "$out" |
        awk '{ n = $1 + $2; printf "%.2f", n ? 100 * $1 / n : 100 }')"
    fi
  fi
  if [ -z "$score" ]; then
    line="FAIL $pkg: gremlins gave no result"
    failed=1
  elif awk -v s="$score" -v min="$MUTATION_EFFICACY" 'BEGIN { exit !(s + 0 >= min + 0) }'; then
    line="ok   $pkg: $score%"
  elif [[ " $MUTATION_REPORT_ONLY " == *" $pkg "* ]]; then
    line="warn $pkg: $score% (below $MUTATION_EFFICACY%, not enforced)"
  else
    line="FAIL $pkg: $score% (below $MUTATION_EFFICACY%)"
    failed=1
  fi
  summary+="$line"$'\n'
done

echo ""
echo "Mutation test efficacy:"
printf '%s' "$summary"
exit "$failed"
