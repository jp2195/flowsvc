# Measurements

The ingest path's performance targets, how they are measured, and every
run so far.

## Targets

On a Linux host with 8 vCPUs, for 30 minutes:

- the collector takes 100,000 flows/s;
- the kernel drops under 0.1% of datagrams;
- the writer is never more than 5 s behind;
- no flow is dropped, and every flow reaches ClickHouse.

## Method

`scripts/loadtest.sh` (`make loadtest`) brings up the dev compose stack
with `deploy/load/compose.load.yml` on top: the collector held to 8 CPUs
with 8 sockets per port, and eight `flowctl gen` containers, each its own
exporter address, sending 12,500 flows/s apiece (IPFIX and NetFlow v9
alternately, two observation domains each, 25 flows per datagram). After
a warm-up it measures for `DURATION`, reads every figure from Prometheus,
prints the table below and exits non-zero if a target is missed.

```
sysctl -w net.core.rmem_max=33554432
RATE=100000 DURATION=30m scripts/loadtest.sh
```

A batch holds one exporter's flows from one observation domain, for up to
200 ms, so what the pipeline carries depends on how many exporters there are
as well as on the flow rate. `LOAD_STREAMS_PER_EXPORTER` (default 2) sets
the domains each generator sends from: 125 makes 1,000 streams of batches.

## Runs

### The gate: 8 vCPUs on Linux, 30 minutes, 2026-12-01

Every target met.

Host: AMD Ryzen 9 9950X3D (16 cores, 32 threads), 91 GiB, Linux
7.0.0-44-generic, Docker Engine 29.10.1, `rmem_max` 32 MiB. Docker had all
32 CPUs; the collector was held to 8, and every other service ran on the
same host, alongside unrelated workloads using about 2 cores.

`RATE=100000 DURATION=30m scripts/loadtest.sh`, measured from
21:32:34Z after a 60 s warm-up:

| Measure | Value | Target | Result |
|---|---|---|---|
| Flows/s taken in | 100000 | >= 99% of 100000 | pass |
| Kernel drops (%) | 0.0000 | < 0.1 | pass |
| Flows dropped | 0 | 0 | pass |
| Flows written to ClickHouse (ratio) | 1.0000 | >= 0.999 | pass |
| Max writer lag (s) | 0.00 | < 5 | pass |
| Publish ack p99 (ms) | 8 | | |
| Collector CPU (cores) | 0.17 | | |
| Writer CPU (cores) | 0.05 | | |
| Collector peak RSS (MiB) | 67 | | |

Checked outside Prometheus: `flows.raw` holds 179,999,975 rows timestamped
inside the 30-minute window, 25 short of 100,000 × 1,800, which is one
datagram straddling the window's edge.

The dev stack caps FLOWS at 1 GiB, which the stream reached about two and
a half minutes in; it then discarded its oldest messages for the rest of
the run (about 178,000 batches) with no effect on intake, publish acks or
writer lag.

### Many exporters, 2026-12-21

Not a gate: 30 seconds each, the daemons run directly on the gate's host,
NATS and ClickHouse in containers, one flow-writer, every exporter its own
source address.

| Exporters | Flows/s | Batches/s | Flows sent | In `flows.raw` |
|---|---|---|---|---|
| 1,000 | 125,000 | 2,500 | 3,749,800 | 3,749,800 |
| 3,000 | 375,000 | 7,500 | 11,249,725 | 11,249,725 |

The gate above has 8 exporters and about 100 batches a second, and could
not show what this did: with the consumer's `MaxAckPending` at its earlier
default of 1,000, the writers together stored at most about 1,000 batches a
second, and 1,000 exporters sending only 10,000 flows/s fell steadily
behind. The default is now 20,000, and a writer inserts as soon as it holds
a quarter of the limit.

### Dry run: Docker Desktop, 2026-11-30

Not the gate. Docker Desktop's Linux VM (kernel 7.0.14-linuxkit,
14 vCPUs and 47 GiB shared with other workloads on the same machine),
`rmem_max` 4 MiB rather than 32, the collector held to 8 CPUs, every
other service on the same VM.

`scripts/loadtest.sh`, 3 minutes at the target:

| Measure | Value | Target | Result |
|---|---|---|---|
| Flows/s taken in | 99996 | >= 99% of 100000 | pass |
| Kernel drops (%) | 0.0000 | < 0.1 | pass |
| Flows dropped | 0 | 0 | pass |
| Flows written to ClickHouse (ratio) | 1.0004 | >= 0.999 | pass |
| Max writer lag (s) | 0.00 | < 5 | pass |
| Publish ack p99 (ms) | 17 | | |
| Collector CPU (cores) | 0.31 | | |
| Writer CPU (cores) | 0.08 | | |
| Collector peak RSS (MiB) | 106 | | |

The ratio is over 1 because rows written in the window include flows
taken in just before it.

Stepping the same setup up, about two minutes a step, sampled every
30 s (collector CPU from `docker stats`):

| Load | Datagrams/s | Kernel drops | Flows dropped | Writer lag | Collector CPU |
|---|---|---|---|---|---|
| 100k flows/s, 5 min | 4,100 | 0 | 0 | 0 s | 0.3-0.4 cores |
| 200k flows/s | 8,000 | 0 | 0 | 0 s | 0.4-0.5 |
| 400k flows/s | 16,000 | 0 | 0 | 0 s | 0.8-0.9 |
| 400k flows/s, 5 per datagram | 80,000 | 0 | 2,920/s in one 30 s sample | 0 s | 1.1 |
| 800k flows/s | 31,000 | 3.5% | 0 | 8 s and rising | 1.4 |

Where it gave way, and why, as far as these runs show:

- **Flows dropped at 400k flows/s in small datagrams.** JetStream's ack
  p99 rose to 617 ms for one sample, while ClickHouse on the same VM was
  using 1.9 cores; the 256 batches `max_pending` allows were all awaiting
  acks, and the collector dropped batches rather than slow its sockets, as
  designed. At the target rate 256 batches cover a stall of about 2.5 s.
  (`max_pending` now defaults to 16,384 batches or 64 MiB.)
- **Kernel drops at 800k flows/s** came with the collector using 1.4 of
  its 8 CPUs, so the collector as a whole was not CPU-bound. The likely
  cause, not yet confirmed, is uneven spreading: `SO_REUSEPORT` hashes each
  exporter to one socket, so with eight exporters on eight sockets some
  sockets carry two or three, each read by one goroutine, behind a 4 MiB
  buffer. The collector does not yet count datagrams per socket, which is
  what would confirm it.
- **Writer lag at 800k flows/s**: one writer replica against a ClickHouse
  sharing the VM, at 2.9 cores. Writers scale by adding replicas.

None of this is near the target; the gate run on a dedicated 8 vCPU host
with `rmem_max` raised is what counts.

## Storage

What a flow costs on disk depends on how many AS numbers the traffic
spans, because the rollups keep a row per exporter, interface pair, source
and destination AS and protocol. `flowctl gen` sends from 16 ASes, so the
dev stack's rollups are far smaller than a real network's.

Measured 2026-12-21 against ClickHouse 26.8: an hour of 10,000 flows/s from
10 exporters, two upstream and two inside interfaces each, random
addresses, every table fully merged. *Edge* traffic has one AS at one end;
*transit* has a remote AS at both. The k-th busiest AS gets a share of the
flows near 1/k.

| Traffic | `raw` | `rollup_1m` rows per flow | `rollup_1h` rows per flow | Rollup row |
|---|---|---|---|---|
| Edge, 16 ASes | 25 bytes | 0.004 | 0.0001 | 11-17 bytes |
| Edge, 2,000 ASes | 26 bytes | 0.23 | 0.009 | 9-10 bytes |
| Edge, 75,000 ASes | 26 bytes | 0.50 | 0.15 | 10 bytes |
| Transit, 75,000 ASes | 29 bytes | 0.95 | 0.78 | 10-12 bytes |

At a steady 10,000 flows/s and the default retention, that comes to:

| Traffic | `raw`, 14 days | `rollup_1m`, 90 days | `rollup_1h`, 2 years |
|---|---|---|---|
| Edge, 2,000 ASes | 310 GB | 170 GB | 55 GB |
| Edge, 75,000 ASes | 310 GB | 410 GB | 1.0 TB |
| Transit, 75,000 ASes | 350 GB | 850 GB | 5.1 TB |

It grows less than in proportion to the flow rate, as more flows share a
key. On a network that carries transit, set the rollups' retention to what
the disks hold (`ALTER TABLE ... MODIFY TTL`), or move old hours to object
storage with `deploy/clickhouse/storage/tiered.sql`.
