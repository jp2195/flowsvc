#!/usr/bin/env bash
# Installs the chart in a throwaway k3d cluster, with images built from this
# checkout, a ClickHouse set up by deploy/helm/README.md's SQL and a NATS held to
# deploy/nats/permissions.conf, and checks that flows come out of the API.
#
# Needs docker, k3d, kubectl, helm and openssl. KEEP=1 leaves the cluster up.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

cluster=flowsvc-chart-test
work=$(mktemp -d)
export KUBECONFIG=$work/kubeconfig
cleanup() {
  status=$?
  if [ $status -ne 0 ] && [ -s "$KUBECONFIG" ]; then
    kubectl get pods -A || true
    for c in schema-job streams-job collector writer api events; do
      echo "--- $c"; kubectl -n flowsvc logs --tail 20 -l "app.kubernetes.io/component=$c" || true
    done
    echo "--- gen"; kubectl -n flowsvc logs --tail 5 gen || true
    echo "--- nats"; kubectl -n data logs --tail 20 nats || true
  fi
  if [ -n "${KEEP:-}" ]; then echo "kept: KUBECONFIG=$KUBECONFIG"; exit $status; fi
  k3d cluster delete "$cluster" > /dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

say() { printf '== %s\n' "$*"; }

say "images"
clickhouse=$(awk '$1 == "image:" && $2 ~ /^clickhouse\// {print $2}' docker-compose.dev.yml)
clickhouse=${clickhouse%@*}
nats=$(awk '$1 == "image:" && $2 ~ /^nats:/ {print $2}' docker-compose.dev.yml)
images=()
for name in flow-collector flow-writer flow-api flow-events flowctl; do
  docker build -q --provenance=false -f "Dockerfile.${name#flow-}" -t "chart.test/$name:t" .
  images+=("chart.test/$name:t")
done

say "cluster"
k3d cluster create "$cluster" --no-lb --kubeconfig-update-default=false --kubeconfig-switch-context=false \
  --k3s-arg '--disable=traefik@server:0' --k3s-arg '--disable=metrics-server@server:0' --timeout 180s > /dev/null
k3d kubeconfig get "$cluster" > "$KUBECONFIG"
k3d image import -c "$cluster" "${images[@]}" > /dev/null
# It exits 0 even when an image did not make it.
imported=$(docker exec "k3d-$cluster-server-0" crictl images)
for i in "${images[@]}"; do
  grep -q "${i%:*} " <<< "$imported" || { echo "$i was not imported"; exit 1; }
done

say "certificates"
(
  cd "$work"
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj /CN=test-ca -keyout ca.key -out ca.crt
  issue() {
    openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=$1" -keyout "$1.key" -out "$1.csr"
    printf '%s\n' "${@:2}" > "$1.ext"
    openssl x509 -req -in "$1.csr" -CA ca.crt -CAkey ca.key -days 2 -extfile "$1.ext" -out "$1.crt"
  }
  issue nats subjectAltName=DNS:nats.data.svc extendedKeyUsage=serverAuth
  for u in flowctl flow-collector flow-writer flow-events; do issue "$u" extendedKeyUsage=clientAuth; done
) 2> /dev/null

say "ClickHouse and NATS"
kubectl create namespace data
kubectl create namespace flowsvc
# A pod is refused until its namespace has this, which takes a moment.
kubectl wait --for=create serviceaccount/default -n data --timeout=60s
kubectl wait --for=create serviceaccount/default -n flowsvc --timeout=60s
tls_secret() { kubectl -n "$1" create secret generic "$2" --from-file=ca.crt="$work/ca.crt" --from-file=tls.crt="$work/$3.crt" --from-file=tls.key="$work/$3.key"; }
tls_secret data nats-tls nats
for u in flowctl flow-collector flow-writer flow-events; do tls_secret flowsvc "$u-tls" "$u"; done
awk '/^```sql$/ {p=1; next} /^```$/ {p=0} p' deploy/helm/README.md > "$work/users.sql"
kubectl -n data create configmap clickhouse-init --from-file="$work/users.sql"
cat > "$work/nats.conf" <<'EOF'
jetstream { store_dir: /data }
tls { cert_file: /tls/tls.crt, key_file: /tls/tls.key, ca_file: /tls/ca.crt, verify_and_map: true }
include "permissions.conf"
EOF
kubectl -n data create configmap nats --from-file="$work/nats.conf" --from-file=deploy/nats/permissions.conf
kubectl -n flowsvc create secret generic flowsvc-clickhouse-users --from-literal=admin=adminpw \
  --from-literal=writer=CHANGE-ME-writer --from-literal=api=CHANGE-ME-api --from-literal=ref=CHANGE-ME-ref --from-literal=events=CHANGE-ME-events
kubectl apply -f - <<EOF
apiVersion: v1
kind: Pod
metadata: {name: nats, namespace: data, labels: {app: nats}}
spec:
  containers:
    - name: nats
      image: $nats
      args: ["-c", "/etc/nats/nats.conf"]
      volumeMounts: [{name: config, mountPath: /etc/nats}, {name: tls, mountPath: /tls}, {name: data, mountPath: /data}]
  volumes: [{name: config, configMap: {name: nats}}, {name: tls, secret: {secretName: nats-tls}}, {name: data, emptyDir: {}}]
---
apiVersion: v1
kind: Service
metadata: {name: nats, namespace: data}
spec: {selector: {app: nats}, ports: [{port: 4222}]}
---
apiVersion: v1
kind: Pod
metadata: {name: clickhouse, namespace: data, labels: {app: clickhouse}}
spec:
  containers:
    - name: clickhouse
      image: $clickhouse
      env: [{name: CLICKHOUSE_USER, value: admin}, {name: CLICKHOUSE_PASSWORD, value: adminpw}, {name: CLICKHOUSE_DEFAULT_ACCESS_MANAGEMENT, value: "1"}]
      readinessProbe: {tcpSocket: {port: 9000}, periodSeconds: 2}
      volumeMounts: [{name: init, mountPath: /docker-entrypoint-initdb.d}]
  volumes: [{name: init, configMap: {name: clickhouse-init}}]
---
apiVersion: v1
kind: Service
metadata: {name: clickhouse, namespace: data}
spec: {selector: {app: clickhouse}, ports: [{port: 9000}]}
EOF
kubectl -n data wait --for=condition=Ready pod --all --timeout=300s

say "install"
token=0123456789abcdef0123456789abcdef
cat > "$work/values.yaml" <<EOF
image: {registry: chart.test, tag: t}
clickhouse: {host: clickhouse.data.svc, users: {admin: admin}, existingSecret: flowsvc-clickhouse-users}
nats:
  url: nats://nats.data.svc:4222
  tls: {secrets: {streams: flowctl-tls, collector: flow-collector-tls, writer: flow-writer-tls, events: flow-events-tls}}
streamsJob: {replicas: 1, maxBytes: 1073741824}
api: {tokens: [{name: ops, token: $token}]}
EOF
helm install flowsvc deploy/helm/flowsvc --namespace flowsvc -f "$work/values.yaml" --wait --timeout 5m > /dev/null
kubectl -n flowsvc wait --for=condition=Complete job --all --timeout=60s

say "flows"
# OnFailure: until the node has rules for the new Service, its address refuses
# datagrams, and gen stops at the first refusal.
kubectl -n flowsvc run gen --image=chart.test/flowctl:t --restart=OnFailure -- \
  gen -target flowsvc-collector:2055 -protocol nfv9 -rate 500 -duration 20s
kubectl -n flowsvc port-forward svc/flowsvc-api 19482:9482 > /dev/null &
for i in $(seq 60); do
  exporters=$(curl -sf -H "Authorization: Bearer $token" http://127.0.0.1:19482/v1/exporters || true)
  grep -q '"templates":[1-9]' <<< "$exporters" && break
  [ "$i" -lt 60 ] || { echo "no exporter after 60 s: $exporters"; exit 1; }
  sleep 1
done
curl -sf http://127.0.0.1:19482/ | grep -qi '<!doctype html>'
kubectl -n flowsvc wait --for=jsonpath='{.status.phase}'=Succeeded pod/gen --timeout=60s

say "a new collector pod keeps the templates"
kubectl -n flowsvc delete pod flowsvc-collector-0
kubectl -n flowsvc wait --for=condition=Ready pod/flowsvc-collector-0 --timeout=60s
kubectl -n flowsvc logs flowsvc-collector-0 | grep '"state restored","templates":[1-9]'

say "upgrade"
helm upgrade flowsvc deploy/helm/flowsvc --namespace flowsvc -f "$work/values.yaml" --set writer.replicas=2 --wait --timeout 3m > /dev/null
[ "$(kubectl -n flowsvc get jobs -o name | wc -l)" = 2 ] || { echo "the upgrade ran the Jobs again for nothing"; exit 1; }
say "passed"
