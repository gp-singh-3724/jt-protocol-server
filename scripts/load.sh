#!/usr/bin/env bash
#
# Named load scenarios with their pass criteria.
#
# The criteria live here rather than in the tool so that changing what counts as
# acceptable is a reviewable diff, and so that "the soak passed" means the same
# thing in six months as it does today.
#
#   scripts/load.sh smoke   quick check that load runs at all
#   scripts/load.sh load    the shard target: one gateway at its design ceiling
#   scripts/load.sh soak    long enough for a leak to show
#   scripts/load.sh ramp    mass reconnection, the deploy-day scenario
#
# Expects a gateway already running with its admin surface exposed.
# `make dev && make run` gives you one.

set -euo pipefail
cd "$(dirname "$0")/.."

SCENARIO="${1:-smoke}"
ADDR="${ADDR:-127.0.0.1:7611}"
ADMIN="${ADMIN:-http://127.0.0.1:9102}"
BIN="${BIN:-./bin/jt}"
OUT="${OUT:-var/load}"
mkdir -p "$OUT"

# The connection ramp is bounded by the kernel's accept backlog long before it
# is bounded by anything in this program. Measured on macOS with the default
# kern.ipc.somaxconn of 128, a 1,000/s ramp lost 8% of connections outright,
# while 400/s lost none. Raise net.core.somaxconn and the listener's backlog on
# the deployment host before reading a ramp result as a platform limit.
case "$SCENARIO" in
  smoke)
    ARGS=(-devices 200 -duration 30s -ramp 200 -location-interval 5s
          -max-ack-p99 250ms -max-connect-p99 2s -max-error-rate 0.001)
    ;;
  load)
    # One shard at its design ceiling, reporting at the production cadence.
    ARGS=(-devices 12500 -duration 5m -ramp 400 -location-interval 10s
          -sample-every 10s
          -max-ack-p99 250ms -max-connect-p99 5s -max-error-rate 0.001
          -max-heap-growth 1.20 -max-goroutine-growth 1.05)
    ;;
  soak)
    # Long enough that a per-connection leak becomes visible against the noise
    # of a GC cycle. The growth ceilings are the point of this scenario; the
    # latency ceilings are loose because a soak is not a latency test.
    ARGS=(-devices 5000 -duration 2h -ramp 400 -location-interval 10s
          -sample-every 30s
          -max-ack-p99 500ms -max-connect-p99 5s -max-error-rate 0.001
          -max-heap-growth 1.10 -max-goroutine-growth 1.02)
    ;;
  ramp)
    # Deploy day: the whole shard reconnecting at once. Latency during a ramp
    # is expected to be poor; what must not happen is losing devices.
    ARGS=(-devices 12500 -duration 60s -ramp 2000 -location-interval 30s
          -sample-every 5s
          -max-ack-p99 2s -max-connect-p99 30s -max-error-rate 0.005
          -min-connected 0.995)
    ;;
  *)
    echo "usage: $0 {smoke|load|soak|ramp}" >&2
    exit 2
    ;;
esac

REPORT="$OUT/$SCENARIO.json"
echo "load: scenario '$SCENARIO' against $ADDR (admin $ADMIN)"

# A run that cannot see the server cannot detect a leak, and a soak that
# silently skips leak detection is worse than no soak: it produces a green tick
# for a question nobody asked.
if ! curl -sf "$ADMIN/healthz" >/dev/null 2>&1; then
  echo "load: no admin surface at $ADMIN — start the gateway with -admin-addr" >&2
  exit 1
fi

exec "$BIN" loadtest -addr "$ADDR" -admin "$ADMIN" -report "$REPORT" "${ARGS[@]}"
