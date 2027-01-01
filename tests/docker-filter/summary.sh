#!/usr/bin/env bash
# Tests bin/filter-summary against canned logs: counts, rules and the attribution of a decision to the runner's task.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 2
out="$(FILTER_SUMMARY_LOGDIR="$PWD/tests/docker-filter/summary" bin/filter-summary --clients zaken)"
echo "$out" | sed 's/^/  /'
fail=0
want() { if grep -qF -- "$1" <<<"$out"; then echo "PASS  $1"; else echo "FAIL  expected: $1"; fail=1; fi; }
want "decisions: 6 from 2027-01-01T10:00:01.100000000Z to 2027-01-01T10:20:01.100000000Z"
want "would_allow 3" ; want "would_deny 3"
want "2  hc-ports"
# the runner started task 100 at 09:59 and task 101 at 10:10: the two decisions at 10:05 belong to 100, the one at 10:20 to 102
want "2  hc-ports <- task 100 owner/config" ; want "1  network-platform <- task 102 owner/config"
want "2  hc-ports /containers/create"
want "1  container-restart-platform"
want "1  owner/other"; want "2  owner/config"
if grep -q "body\|SECRET" <<<"$out"; then echo "FAIL  the summary must not print request data"; fail=1; fi
[ $fail = 0 ] && echo "ALL CHECKS PASSED" || echo "CHECKS FAILED"
exit $fail
