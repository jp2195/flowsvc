#!/usr/bin/env bash
# Lints and renders the Helm chart with the helm on PATH, checks that it
# refuses what would not work, and runs the alert rules' tests. No cluster:
# scripts/chart-test.sh is the one that installs it.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
chart=deploy/helm/flowsvc
helm version --short

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cat > "$work/values.yaml" <<'EOF'
clickhouse:
  host: ch.example.internal
  passwords: {admin: a, writer: w, api: p, ref: r, events: e}
nats:
  url: nats://nats.example.internal:4222
  tls: {secrets: {streams: s, collector: c, writer: w, events: e}}
api:
  tokens: [{name: ops, token: 0123456789abcdef0123456789abcdef}]
EOF
render() { helm template x "$chart" -f "$work/values.yaml" "$@"; }

helm lint "$chart" -f "$work/values.yaml" --quiet
render > /dev/null

# has WHAT TEXT ARGS...: the render with ARGS contains TEXT.
has() {
  local what=$1 text=$2; shift 2
  render "$@" > "$work/out"
  grep -qF -- "$text" "$work/out" || { echo "FAIL  $what: no '$text'"; exit 1; }
  echo "ok    $what"
}
# refuses WHAT TEXT ARGS...: the render with ARGS fails, saying TEXT.
refuses() {
  local what=$1 text=$2; shift 2
  if render "$@" > /dev/null 2> "$work/err"; then echo "FAIL  $what rendered"; exit 1; fi
  grep -qF -- "$text" "$work/err" || { echo "FAIL  $what: want '$text', got:"; cat "$work/err"; exit 1; }
  echo "ok    refuses $what"
}
has "a config key reaches the daemon" "batch_rows: 7" --set writer.config.batch_rows=7
has "a config key wins over the chart's" "metrics_listen: 127.0.0.1:1" --set writer.config.metrics_listen=127.0.0.1:1
has "each collector's status is asked for" "http://x-flowsvc-collector-1.x-flowsvc-collector-metrics:9480/status" --set collector.replicas=2
has "the allowlist reaches the load balancer" "loadBalancerSourceRanges:" --set 'collector.config.exporters={192.0.2.0/24}'
has "TLS to ClickHouse" "clickhouse://flowsvc_writer@ch.example.internal:9440/flows?secure=true&ca_file=/etc/clickhouse-ca/ca.crt" \
  --set clickhouse.secure=true --set clickhouse.port=9440 --set clickhouse.caSecret=ca
has "an IPv6 ClickHouse address" "@[2001:db8::1]:9000/flows" --set clickhouse.host=2001:db8::1
has "the alert rules" "alert: FlowsvcFlowsDropped" --set metrics.prometheusRule.enabled=true
has "NATS without TLS, when asked" "nats_url: nats://nats.example.internal:4222" --set nats.tls.enabled=false --set nats.tls.secrets=null
refuses "no ClickHouse host" "clickhouse.host is required" --set clickhouse.host=
refuses "a missing password" "clickhouse.passwords.ref is required" --set clickhouse.passwords.ref=null
refuses "no NATS URL" "nats.url is required" --set nats.url=
refuses "a missing NATS certificate" "nats.tls.secrets.writer is required" --set nats.tls.secrets.writer=
refuses "no token" "api.tokens needs at least one entry" --set api.tokens=null
refuses "a CA without TLS" "clickhouse.secure is false" --set clickhouse.caSecret=ca

# Changing what a Job runs must rename it: a finished Job cannot be changed.
job() { render "$@" | grep -oE 'x-flowsvc-(schema|streams)-[0-9a-f]{8}' | sort -u | tr '\n' ' '; }
base=$(job)
[ "$(job)" = "$base" ] || { echo "FAIL  the Jobs' names change between two equal renders"; exit 1; }
[ "$(job --set image.tag=other)" != "$base" ] || { echo "FAIL  a new image keeps the Jobs' names"; exit 1; }
[ "$(job --set collector.replicas=3)" = "$base" ] || { echo "FAIL  more collectors rename the Jobs"; exit 1; }
echo "ok    the Jobs' names follow what they run"

image=$(awk '$1 == "image:" && $2 ~ /^prom\/prometheus/ {print $2}' docker-compose.dev.yml)
docker run --rm -v "$PWD/deploy/helm:/helm:ro" --entrypoint promtool "$image" test rules /helm/alerts_test.yaml
