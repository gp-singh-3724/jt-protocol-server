#!/usr/bin/env bash
#
# Drive a fleet through the whole platform and assert the data arrives.
#
# Every component has tests of its own. This checks the seams between them,
# which is where a system of this shape actually breaks: a frame decoded
# correctly, published to the wrong topic, consumed by a worker that writes it
# to a table the API queries with a different device identifier, is four
# passing test suites and a platform that shows nothing.
#
# Expects the backing services from deploy/compose to be running.

set -euo pipefail

DEVICES="${DEVICES:-40}"
HOLD="${HOLD:-25s}"
BIN="${BIN:-./bin/jt}"
CH="${CH:-http://127.0.0.1:8123}"
CH_AUTH="${CH_AUTH:-jt:jt}"
WORKDIR="${WORKDIR:-var/e2e}"

cd "$(dirname "$0")/.."
mkdir -p "$WORKDIR"

failures=0
check() { # check <description> <actual> <operator> <expected>
  local what="$1" got="$2" op="$3" want="$4"
  if awk "BEGIN{exit !($got $op $want)}"; then
    printf '  PASS  %-44s %s %s %s\n' "$what" "$got" "$op" "$want"
  else
    printf '  FAIL  %-44s %s %s %s\n' "$what" "$got" "$op" "$want"
    failures=$((failures + 1))
  fi
}

cleanup() {
  if [[ -n "${STACK_PID:-}" ]] && kill -0 "$STACK_PID" 2>/dev/null; then
    kill -INT "$STACK_PID" 2>/dev/null || true
    wait "$STACK_PID" 2>/dev/null || true
  fi
}
trap cleanup EXIT

echo "e2e: starting the platform with $DEVICES devices for $HOLD"
"$BIN" stack -fleet "$DEVICES" -fleet-duration "$HOLD" > "$WORKDIR/stack.log" 2>&1 &
STACK_PID=$!

# The stack gates each component on its own readiness check, so reaching the
# last one means every earlier one is up.
for _ in $(seq 60); do
  if curl -sf http://127.0.0.1:9105/healthz >/dev/null 2>&1; then break; fi
  if ! kill -0 "$STACK_PID" 2>/dev/null; then
    echo "e2e: the stack exited during startup"
    tail -40 "$WORKDIR/stack.log"
    exit 1
  fi
  sleep 1
done

# The fleet runs for HOLD and then stops; wait for it plus a margin so the
# worker's batches have flushed.
sleep_for=$(( $(echo "$HOLD" | sed 's/s$//') + 12 ))
echo "e2e: fleet running, waiting ${sleep_for}s for it to finish and flush"
sleep "$sleep_for"

echo
echo "e2e: assertions"

gw=$(curl -sf http://127.0.0.1:9102/stats || echo '{}')
sessions=$(echo "$gw" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("gateway",{}).get("counters",{}).get("sessions_opened",0))')
panics=$(echo "$gw" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("gateway",{}).get("counters",{}).get("panics",0))')
published=$(echo "$gw" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("publisher",{}).get("Published",0))')
shed=$(echo "$gw" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("publisher",{}).get("Shed",0))')

check "gateway opened a session per device"   "$sessions"  ">=" "$DEVICES"
check "gateway took no handler panic"         "$panics"    "==" 0
check "gateway published events"              "$published" ">=" "$DEVICES"
check "gateway shed nothing"                  "$shed"      "==" 0

wk=$(curl -sf http://127.0.0.1:9101/stats || echo '{}')
consumed=$(echo "$wk" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("worker",{}).get("Consumed",0))')
undecodable=$(echo "$wk" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("worker",{}).get("Undecodable",0))')
writefail=$(echo "$wk" | python3 -c 'import json,sys; print(json.load(sys.stdin).get("worker",{}).get("WriteFailures",0))')

# The seam that matters most: what the gateway produced is what the worker
# consumed. A mismatch here is a topic, a partition key or a serialisation
# problem, none of which any single component's tests can see.
check "worker consumed what the gateway sent" "$consumed"    ">=" "$((published * 90 / 100))"
check "worker decoded every envelope"         "$undecodable" "==" 0
check "worker wrote without failures"         "$writefail"   "==" 0

rows=$(curl -sf -u "$CH_AUTH" "$CH/?query=SELECT+count()+FROM+jt.positions" 2>/dev/null || echo 0)
check "positions landed in ClickHouse"        "${rows:-0}"   ">=" "$((DEVICES * 2))"

api_code=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8080/api/v1/fleet/stats)
check "API answers"                           "$api_code"    "==" 200

console_code=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8081/)
check "console serves"                        "$console_code" "==" 200

echo
if [[ "$failures" -gt 0 ]]; then
  echo "e2e: $failures assertion(s) failed"
  echo "--- last 40 lines of the stack log ---"
  tail -40 "$WORKDIR/stack.log"
  exit 1
fi
echo "e2e: the whole path works, device to database to API"
