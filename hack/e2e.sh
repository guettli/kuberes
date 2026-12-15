#!/usr/bin/env bash
# End-to-end test: kuberes against a kind cluster with metrics-server.
# Creates the cluster kuberes-e2e if it does not exist (needs docker), and
# keeps it for the next run: `kind delete cluster --name kuberes-e2e`.
set -euo pipefail

cluster=kuberes-e2e
ns=kuberes-e2e
# renovate: datasource=github-releases depName=kubernetes-sigs/metrics-server
metrics_server_version=v0.9.1
# renovate: datasource=docker depName=quay.io/prometheus/prometheus
prometheus_version=v3.16.0

cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
serve_pid=
cleanup() {
    if [ -n "$serve_pid" ]; then kill "$serve_pid" 2>/dev/null || true; fi
    rm -rf "$tmp"
}
trap cleanup EXIT

if ! kind get clusters | grep -x "$cluster" >/dev/null; then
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
# Prometheus with the cAdvisor metrics of the kubelets (through the API
# server), and the labels of the prometheus Helm chart: kuberes finds it.
kubectl apply -f - <<YAML
apiVersion: v1
kind: Namespace
metadata:
  name: kuberes-prom
---
apiVersion: v1
kind: ServiceAccount
metadata:
  name: prometheus
  namespace: kuberes-prom
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: kuberes-e2e-prometheus
rules:
  - apiGroups: [""]
    resources: [nodes]
    verbs: [get, list, watch]
  - apiGroups: [""]
    resources: [nodes/proxy, nodes/metrics]
    verbs: [get]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: kuberes-e2e-prometheus
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: kuberes-e2e-prometheus
subjects:
  - kind: ServiceAccount
    name: prometheus
    namespace: kuberes-prom
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: prometheus
  namespace: kuberes-prom
data:
  prometheus.yml: |
    global:
      scrape_interval: 10s
    scrape_configs:
      - job_name: cadvisor
        scheme: https
        authorization:
          credentials_file: /var/run/secrets/kubernetes.io/serviceaccount/token
        tls_config:
          ca_file: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt
        kubernetes_sd_configs:
          - role: node
        relabel_configs:
          - target_label: __address__
            replacement: kubernetes.default.svc:443
          - source_labels: [__meta_kubernetes_node_name]
            target_label: __metrics_path__
            replacement: /api/v1/nodes/\$1/proxy/metrics/cadvisor
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: prometheus
  namespace: kuberes-prom
spec:
  selector:
    matchLabels: {app: prometheus}
  template:
    metadata:
      labels: {app: prometheus}
    spec:
      serviceAccountName: prometheus
      containers:
        - name: prometheus
          image: quay.io/prometheus/prometheus:$prometheus_version
          args: [--config.file=/etc/prometheus/prometheus.yml]
          ports:
            - {name: http, containerPort: 9090}
          volumeMounts:
            - {name: config, mountPath: /etc/prometheus}
      volumes:
        - name: config
          configMap: {name: prometheus}
---
apiVersion: v1
kind: Service
metadata:
  name: prometheus
  namespace: kuberes-prom
  labels:
    app.kubernetes.io/name: prometheus
    app.kubernetes.io/component: server
spec:
  selector: {app: prometheus}
  ports:
    - {name: http, port: 9090, targetPort: http}
YAML

kubectl -n "$ns" rollout status deployment/demo --timeout=120s
kubectl -n kube-system rollout status deployment/metrics-server --timeout=180s
kubectl -n kuberes-prom rollout status deployment/prometheus --timeout=180s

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

echo "--- Prometheus found in the cluster, recommendations"
# The history is short: the cluster is new. rate() needs two scrapes.
for _ in $(seq 1 60); do
    line=$("$tmp/kuberes" -n "$ns" --history 10m --no-headers 2>"$tmp/stderr" | grep ' Deployment/demo ' || true)
    read -r -a f <<<"$line"
    if [ "${f[5]:-}" != "-" ] && [ -n "${f[5]:-}" ] && [ "${f[9]}" != "-" ]; then
        break
    fi
    sleep 5
done
echo "$line"
cat "$tmp/stderr"
# The pause container uses almost nothing: the minimums.
if [ "${f[5]:-}" != 10m ] || [ "${f[9]:-}" != 100Mi ]; then
    echo "want CPU_REC 10m and MEM_REC 100Mi from Prometheus"
    "$tmp/kuberes" -n "$ns" --history 10m -o json
    exit 1
fi
"$tmp/kuberes" -n "$ns" --history 10m -o json >"$tmp/prom.json"
grep -q '"source": "prometheus"' "$tmp/prom.json"
grep -q '"sourceDetail": "service kuberes-prom/prometheus:http (API server proxy)"' "$tmp/prom.json"

echo "--- --prometheus-service, and its errors"
"$tmp/kuberes" -n "$ns" --history 10m --no-headers --prometheus-service kuberes-prom/prometheus:http >"$tmp/out"
grep -F ' Deployment/demo ' "$tmp/out"
if "$tmp/kuberes" -n "$ns" --prometheus-service kuberes-prom/nope:http 2>"$tmp/stderr"; then
    echo "--prometheus-service of a missing service succeeded"
    exit 1
fi
cat "$tmp/stderr"
grep -F 'service kuberes-prom/nope:http' "$tmp/stderr"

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
    # grep without -q reads all: curl must not fail on a closed pipe.
    if ! curl -sf "http://127.0.0.1:18080$path" | grep -F -- "$want" >/dev/null; then
        echo "page $path does not contain: $want"
        exit 1
    fi
    echo "ok $path"
}
check_page / 'href="/ns/kube-system"'
check_page "/ns/$ns" "href=\"/ns/$ns/Deployment/demo\""
check_page "/ns/$ns/Deployment/demo" 'Pods (2, running or pending)'
check_page '/containers?sort=mem' 'Deployment/coredns'
check_page /report.json '"context"'
echo "e2e ok"
