# kuberes

Kubernetes Resource Overview: the CPU and memory requests, limits and usage of
every container of a cluster, and recommended requests and limits. Like
[krr](https://github.com/robusta-dev/krr), as one static binary, with
line-based output and a web UI on localhost to navigate the cluster.

```console
$ kuberes -n shop
NAMESPACE  WORKLOAD             CONTAINER  PODS  CPU_REQ  CPU_REC  CPU_LIM  CPU_USE  MEM_REQ  MEM_REC  MEM_LIM  MEM_USE
shop       Deployment/web       app        3     500m     120m     1        120m     512Mi    345Mi    1Gi      300Mi
shop       Deployment/web       proxy      3     -        10m      -        2m       -        100Mi    -        21Mi
shop       StatefulSet/db       postgres   1     -        1500m    -        1500m    2Gi      4711Mi   -        4Gi
```

One line per container, columns separated by spaces, no space inside a field,
`-` for an unset or unknown value. So `grep` and `awk` work:

```sh
# Containers without a CPU request
kuberes --no-headers | awk '$5 == "-"'
```

| Column | |
|---|---|
| `PODS` | running and pending pods of the workload |
| `CPU_REQ`, `CPU_LIM` | CPU request and limit of the pod template |
| `CPU_REC` | recommended CPU request (no CPU limit is recommended) |
| `CPU_USE` | CPU percentile of the history (Prometheus) or current usage (metrics-server), maximum over the pods |
| `MEM_REQ`, `MEM_LIM` | memory request and limit |
| `MEM_REC` | recommended memory request and limit |
| `MEM_USE` | memory maximum of the history (Prometheus) or current usage (metrics-server) |

`-o json` prints the whole report. Warnings and errors go to stderr.

## Web UI

```sh
kuberes serve            # http://127.0.0.1:8080/
```

Pages: the namespaces with their sums, the workloads of a namespace, the
containers of a workload (with the `kubectl set resources` command of the
recommendation), and all containers sorted by possible saving. A sum of
recommendations is the sum of the requests after applying them: a container
without a recommendation counts with its request.

The pages show the last scan. The Rescan button and `--interval` (default 5m)
scan again in the background; the pages reload until the scan is done.

`serve` listens on `127.0.0.1`: whoever reaches the address sees the
resources of the cluster. On a loopback address it answers only requests for
`localhost` or a loopback IP (no DNS rebinding), and the Rescan button
accepts only requests of its own pages.

## Where the usage comes from

1. `--prometheus-url http://localhost:9090` (or `$KUBERES_PROMETHEUS_URL`):
   Prometheus or a compatible server (VictoriaMetrics, Thanos Query), for
   example after `kubectl port-forward`. No authentication or tenant header:
   a port-forward to the server itself works.
2. `--prometheus-service monitoring/prometheus-operated:web`: a service,
   queried through the API server.
3. Otherwise kuberes looks for a Prometheus service of kube-prometheus-stack,
   prometheus-operator or the prometheus Helm chart and queries it through
   the API server (`--no-prometheus-discovery` turns this off). If that
   fails, for example without permission, kuberes warns and goes on with 4.
4. Without a usable Prometheus: the current usage of metrics-server. No
   recommendation: a snapshot is no basis for one.

Permissions: `list` on pods, deployments, statefulsets, daemonsets,
replicasets, jobs and cronjobs of the scanned namespaces, and `list` on
`pods.metrics.k8s.io` for metrics-server. The discovery lists services in all
namespaces, also with `-n`. A query through the API server needs `get` on
`services/proxy` in the namespace of the service.

From Prometheus kuberes takes, per container, the cAdvisor metrics of the
kubelet:

- CPU: the percentile (`--cpu-percentile`, default 95) of
  `rate(container_cpu_usage_seconds_total[5m])` over the history window
  (`--history`, default `14d`), sampled about 1000 times, at most every 5m.
- Memory: the maximum of `container_memory_working_set_bytes` over the
  history window.

Pods which no longer run (an older ReplicaSet, a finished job of a CronJob)
count for their workload too: kuberes matches their names, for example
`web-7d9f8b6c5d-x7k2p` to Deployment `web`. Workloads of other controllers
(an Argo Rollout, an operator) count only their current pods.

## Recommendation

Like the simple strategy of krr:

- CPU request: the CPU percentile, at least 10m. No CPU limit: a limit
  throttles a container although the node has idle CPU.
- Memory request and limit: the memory maximum plus `--memory-buffer`
  (default 15%), rounded up to Mi, at least 100Mi. Request equal to limit: a
  container above its memory request is the first to go when the node runs
  out of memory.

## Install

Binaries for Linux, macOS and Windows are on the
[releases page](https://github.com/guettli/kuberes/releases). Every merge to
main is a release.

```sh
mise use -g github:guettli/kuberes
# or, with Go 1.27.5 or later
go install github.com/guettli/kuberes@latest
```

## Development

```sh
mise install       # go, golangci-lint, prek, ... (versions in mise.toml)
prek install       # git hook: prek.toml
mise run check     # the checks of CI: tests, release builds, lint, govulncheck
mise run e2e       # kind cluster with metrics-server and Prometheus (needs docker)
```

Renovate (run from guettli/gitops) updates the dependencies, see
`renovate.json5`.
