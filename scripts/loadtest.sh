#!/usr/bin/env bash
# loadtest.sh runs the ingest path under load and checks it against the
# performance targets:
#
#   - the collector takes RATE flows/s (default 100,000) for DURATION
#     (default 30m) after a WARMUP (default 60s);
#   - the kernel drops under 0.1% of datagrams;
#   - the writer is never more than 5 s behind;
#   - no flow is dropped and every flow reaches ClickHouse.
#
# It brings up docker-compose.dev.yml with deploy/load/compose.load.yml on
# top: the collector held to LOAD_COLLECTOR_CPUS (default 8) and eight
# generator containers in place of the dev stack's three. Run it on the
# host being measured; it needs only Docker. Prometheus does the
# arithmetic, so the figures are the ones the dashboard shows.
#
#   RATE=100000 DURATION=30m scripts/loadtest.sh
#
# It prints a Markdown table for docs/measurements.md and exits non-zero
# if a target is missed. The stack keeps running afterwards, generators
# stopped: `docker compose -f docker-compose.dev.yml up -d` puts the dev
# collector and generators back, and `... down -v` removes it all.
set -euo pipefail
cd "$(dirname "$0")/.."

RATE=${RATE:-100000}
DURATION=${DURATION:-30m}
WARMUP=${WARMUP:-60s}
export LOAD_COLLECTOR_CPUS=${LOAD_COLLECTOR_CPUS:-8}
export LOAD_RATE_PER_EXPORTER=$((RATE / 8))
export LOAD_FLOWS_PER_DATAGRAM=${LOAD_FLOWS_PER_DATAGRAM:-25}
export LOAD_STREAMS_PER_EXPORTER=${LOAD_STREAMS_PER_EXPORTER:-2}

seconds() { # 30m, 90s, 1h -> seconds
  case $1 in
    *h) echo $((${1%h} * 3600)) ;; *m) echo $((${1%m} * 60)) ;; *s) echo "${1%s}" ;; *) echo "$1" ;;
  esac
}
D=$(seconds "$DURATION")
GENS=(load-1 load-2 load-3 load-4 load-5 load-6 load-7 load-8)
compose() { docker compose --progress quiet -f docker-compose.dev.yml -f deploy/load/compose.load.yml --profile load "$@"; }
stop_load() { compose stop "${GENS[@]}" >/dev/null 2>&1 || true; }
trap stop_load EXIT

rmem=$(docker run --rm --entrypoint cat nats:2.15.3-alpine /proc/sys/net/core/rmem_max)
if [ "$rmem" -lt $((32 << 20)) ]; then
  echo "warning: net.core.rmem_max is $rmem; the collector asks for 32 MiB per socket." >&2
  echo "         sysctl -w net.core.rmem_max=33554432 before a run that counts." >&2
fi

echo "bringing up the stack: $RATE flows/s from 8 exporters of $LOAD_STREAMS_PER_EXPORTER streams, collector on $LOAD_COLLECTOR_CPUS CPUs"
compose up -d --build --wait nats clickhouse prometheus >/dev/null
compose up -d --build collector writer >/dev/null
compose stop gen-ipfix gen-nfv9 gen-nfv5 >/dev/null 2>&1 || true
compose up -d --build "${GENS[@]}" >/dev/null
echo "warming up for $WARMUP, then measuring for $DURATION"
sleep "$(seconds "$WARMUP")"
start=$(date -u +%Y-%m-%dT%H:%M:%SZ)
sleep "$D"

C=flowsvc_collector_
W=flowsvc_writer_
query() { # one instant value, or NaN
  compose exec -T prometheus promtool query instant http://localhost:9090 "$1" 2>/dev/null |
    awk -F' => ' 'NR == 1 && NF == 2 { split($2, v, " "); print v[1]; found = 1 } END { if (!found) print "NaN" }'
}
flows=$(query "sum(increase(${C}flows_total[${D}s])) / $D")
kdrop=$(query "100 * sum(increase(${C}kernel_drops_total[${D}s])) / clamp_min(sum(increase(${C}kernel_drops_total[${D}s])) + sum(increase(${C}socket_packets_total[${D}s])), 1)")
dropped=$(query "sum(increase(${C}dropped_flows_total[${D}s]))")
written=$(query "sum(increase(${W}rows_total[${D}s])) / clamp_min(sum(increase(${C}flows_total[${D}s])), 1)")
lag=$(query "max_over_time((sum(${W}consumer_pending) / clamp_min(sum(rate(${W}batches_total[1m])), 0.001))[${D}s:15s])")
pub=$(query "histogram_quantile(0.99, sum by (le) (increase(${C}publish_ack_seconds_bucket[${D}s])))")
cpu=$(query "sum(rate(process_cpu_seconds_total{job=\"flow-collector\"}[${D}s]))")
wcpu=$(query "sum(rate(process_cpu_seconds_total{job=\"flow-writer\"}[${D}s]))")
rss=$(query "max_over_time(process_resident_memory_bytes{job=\"flow-collector\"}[${D}s]) / 1048576")

pass=1
check() { # name, value, awk condition on v, target
  if awk -v v="$2" "BEGIN { exit !($3) }"; then r=pass; else r=FAIL; pass=0; fi
  printf '| %s | %s | %s | %s |\n' "$1" "$2" "$4" "$r"
}
echo
echo "Run from $start for $DURATION at RATE=$RATE: $(docker info --format '{{.NCPU}}') CPUs for Docker, collector held to $LOAD_COLLECTOR_CPUS, rmem_max $rmem."
echo
echo "| Measure | Value | Target | Result |"
echo "|---|---|---|---|"
check "Flows/s taken in" "$(printf '%.0f' "$flows")" "v >= $RATE * 0.99" ">= 99% of $RATE"
check "Kernel drops (%)" "$(printf '%.4f' "$kdrop")" "v < 0.1" "< 0.1"
check "Flows dropped" "$(printf '%.0f' "$dropped")" "v == 0" "0"
check "Flows written to ClickHouse (ratio)" "$(printf '%.4f' "$written")" "v >= 0.999" ">= 0.999"
check "Max writer lag (s)" "$(printf '%.2f' "$lag")" "v < 5" "< 5"
printf '| Publish ack p99 (ms) | %.0f | | |\n' "$(awk -v v="$pub" 'BEGIN { print v * 1000 }')"
printf '| Collector CPU (cores) | %.2f | | |\n' "$cpu"
printf '| Writer CPU (cores) | %.2f | | |\n' "$wcpu"
printf '| Collector peak RSS (MiB) | %.0f | | |\n' "$rss"
echo
if [ "$pass" = 1 ]; then echo "every target met"; else echo "a target was missed"; exit 1; fi
