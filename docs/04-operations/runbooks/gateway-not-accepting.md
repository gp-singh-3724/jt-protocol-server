# Runbook: devices cannot connect

Symptoms: connection count falls, devices report as offline, or a deploy is
followed by a fleet that does not come back.

## 1. Is the process healthy or draining?

```sh
curl -s :9090/healthz          # "ok" means the process is alive
curl -s :9090/readyz | jq .    # "draining" means it is shutting down
```

A gateway stuck in `draining` is waiting on sessions that will not close.
Check the drain grace and whether the orchestrator's termination grace exceeds
it — if it does not, every deploy kills the drain half-finished and the fleet
reconnects in a thundering herd.

## 2. Is it at its connection ceiling?

```sh
curl -s :9090/stats | jq '.gateway.sessions_live, .gateway.counters.admission_refusals'
```

`admission_refusals` climbing means `-max-conns` is reached. That limit exists
so one instance's failure reconnects less than 15% of the fleet; raising it
trades that guarantee for capacity. Prefer adding an instance.

## 3. Is the accept backlog the limit?

This is the most common false alarm and the easiest to misread as a platform
fault. Connections are refused at the kernel before the process ever sees them,
so the gateway's own counters look **perfectly healthy** while devices fail to
connect.

```sh
sysctl net.core.somaxconn        # Linux; 4096 is a reasonable floor
netstat -s | grep -i 'listen queue'
```

Measured on a laptop with the default backlog of 128: a 1,000 connections per
second ramp lost 8% of connections outright and pushed connect p99 to 6.1s,
while 400/s at the same fleet size lost none and stayed at 7.7ms. If a ramp
looks like a platform limit, rule this out first.

## 4. Is provisioning the problem?

An unprovisioned device is refused at registration, by design. Newly
manufactured devices that were never added to provisioning fail here and look
exactly like a platform outage from the fleet's side.

```sh
curl -s :9090/stats | jq '.gateway.counters.conns_closed'
```

A large `registration-refused` or similar close reason points at provisioning,
not at the gateway.

## 5. Look at the actual bytes

```sh
jq 'select(.dir=="in")' var/wire.jsonl | tail -20
```

Or use the console's wire tap, which shows raw hex beside decoded fields. Most
JT/T 808 faults are a misread bitfield that still yields a plausible-looking
result, and a decoded view alone will not show it. Version detection is the
usual culprit: a one-bit error in body-properties bit 14 shifts every later
field by five bytes.
