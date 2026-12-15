#!/usr/bin/env bash
# End-to-end test: kuberes against a kind cluster with metrics-server.
# Creates the cluster kuberes-e2e if it does not exist (needs docker), and
# keeps it for the next run: `kind delete cluster --name kuberes-e2e`.
set -euo pipefail

cluster=kuberes-e2e
ns=kuberes-e2e
# renovate: datasource=github-releases depName=kubernetes-sigs/metrics-server
metrics_server_version=v0.9.1

cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
serve_pid=
cleanup() {
    if [ -n "$serve_pid" ]; then kill "$serve_pid" 2>/dev/null || true; fi
    rm -rf "$tmp"
}
trap cleanup EXIT

if ! kind get clusters | grep -qx "$cluster"; then
    kind create cluster --name "$cluster" --wait 120s
fi
export KUBECONFIG=$tmp/kubeconfig
kind get kubeconfig --name "$cluster" >"$KUBECONFIG"

# The kubelet of kind has a self-signed serving certificate.
kubectl apply -f "https://github.com/kubernetes-sigs/metrics-server/releases/download/$metrics_server_version/components.yaml"
kubectl -n kube-system patch deployment metrics-server --type=json \
    -p '[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"--kubelet-insecure-tls"}]'

kubectl create namespace "$ns" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n "$ns" apply -f - <<'YAML'
apiVersion: apps/v1
kind: Deployment
metadata:
  name: demo
spec:
  replicas: 2
  selector:
    matchLabels: {app: demo}
  template:
    metadata:
      labels: {app: demo}
    spec:
      containers:
        - name: pause
          image: registry.k8s.io/pause:3.10
          resources:
            requests: {cpu: 25m, memory: 32Mi}
            limits: {memory: 64Mi}
YAML
kubectl -n "$ns" rollout status deployment/demo --timeout=120s
kubectl -n kube-system rollout status deployment/metrics-server --timeout=180s

go build -o "$tmp/kuberes" .

echo "--- requests and limits"
line=$("$tmp/kuberes" -n "$ns" --no-headers --no-prometheus-discovery | grep ' Deployment/demo ')
echo "$line"
# NAMESPACE WORKLOAD CONTAINER PODS CPU_REQ CPU_REC CPU_LIM CPU_USE MEM_REQ MEM_REC MEM_LIM MEM_USE
read -r -a f <<<"$line"
want="$ns Deployment/demo pause 2 25m - - 32Mi - 64Mi"
got="${f[0]} ${f[1]} ${f[2]} ${f[3]} ${f[4]} ${f[5]} ${f[6]} ${f[8]} ${f[9]} ${f[10]}"
if [ "$got" != "$want" ]; then
    echo "got:  $got"
    echo "want: $want"
    exit 1
fi

echo "--- usage of metrics-server"
# metrics-server needs a scrape or two before it has the new pods.
for _ in $(seq 1 60); do
    line=$("$tmp/kuberes" -n "$ns" --no-headers --no-prometheus-discovery 2>/dev/null | grep ' Deployment/demo ')
    read -r -a f <<<"$line"
    if [ "${f[11]}" != "-" ]; then
        break
    fi
    sleep 5
done
echo "$line"
if [ "${f[11]}" = "-" ]; then
    echo "no memory usage from metrics-server"
    "$tmp/kuberes" -n "$ns" --no-prometheus-discovery
    exit 1
fi

echo "--- all namespaces, JSON"
"$tmp/kuberes" --no-prometheus-discovery -o json >"$tmp/report.json"
grep -q '"name": "coredns"' "$tmp/report.json"
grep -q '"source": "metrics-server"' "$tmp/report.json"

echo "--- serve"
"$tmp/kuberes" serve --listen 127.0.0.1:18080 --no-prometheus-discovery &
serve_pid=$!
for _ in $(seq 1 60); do
    curl -sf -o /dev/null http://127.0.0.1:18080/ && break
    sleep 1
done
check_page() {
    local path=$1 want=$2
    if ! curl -sf "http://127.0.0.1:18080$path" | grep -qF -- "$want"; then
        echo "page $path does not contain: $want"
        exit 1
    fi
    echo "ok $path"
}
check_page / 'href="/ns/kube-system"'
check_page "/ns/$ns" "href=\"/ns/$ns/Deployment/demo\""
check_page "/ns/$ns/Deployment/demo" 'Running pods (2)'
check_page '/containers?sort=mem' 'Deployment/coredns'
check_page /report.json '"context"'
echo "e2e ok"
