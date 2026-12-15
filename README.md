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
| `PODS` | running pods of the workload |
| `CPU_REQ`, `CPU_LIM` | CPU request and limit of the pod template |
| `CPU_REC` | recommended CPU request (no CPU limit is recommended) |
| `CPU_USE` | CPU percentile of the history (Prometheus) or current usage (metrics-server), maximum over the pods |
| `MEM_REQ`, `MEM_LIM` | memory request and limit |
| `MEM_REC` | recommended memory request and limit |
| `MEM_USE` | memory maximum of the history (Prometheus) or current usage (metrics-server) |

`-o json` prints the whole report.

## Web UI

```sh
kuberes serve            # http://127.0.0.1:8080/
```

Pages: the namespaces with their sums, the workloads of a namespace, the
containers of a workload (with the `kubectl set resources` command of the
recommendation), and all containers sorted by possible saving. The Rescan
button and `--interval` (default 5m) scan again. `serve` listens on
localhost: whoever reaches the address sees the resources of the cluster.

## Where the usage comes from

1. `--prometheus-url http://localhost:9090` (or `$KUBERES_PROMETHEUS_URL`):
   Prometheus or a compatible server (VictoriaMetrics, Thanos, Mimir), for
   example after `kubectl port-forward`.
2. `--prometheus-service monitoring/prometheus-operated:web`: a service,
   queried through the API server.
3. Otherwise kuberes looks for a Prometheus service of kube-prometheus-stack,
   prometheus-operator or the prometheus Helm chart and queries it through
   the API server (`--no-prometheus-discovery` turns this off).
4. Without a usable Prometheus: the current usage of metrics-server. No
   recommendation: a snapshot is no basis for one.

Queries through the API server need `get` on `services/proxy` in the
namespace of the service. Otherwise kuberes needs `list` on pods,
deployments, statefulsets, daemonsets, replicasets, jobs, cronjobs, services
and `pods.metrics.k8s.io`.

From Prometheus kuberes takes, per container, the cAdvisor metrics of the
kubelet:

- CPU: the percentile (`--cpu-percentile`, default 95) of
  `rate(container_cpu_usage_seconds_total[5m])` over the history window
  (`--history`, default `14d`).
- Memory: the maximum of `container_memory_working_set_bytes` over the
  history window.

Pods which no longer run (an older ReplicaSet, a finished job of a CronJob)
count for their workload too: kuberes matches their names, for example
`web-7d9f8b6c5d-abcde` to Deployment `web`.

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
# or
go install github.com/guettli/kuberes@latest
```

## Development

```sh
mise install       # go, golangci-lint, prek, ... (versions in mise.toml)
prek install       # git hook: prek.toml
mise run check     # the checks of CI: tests, release builds, lint
mise run e2e       # kind cluster with metrics-server (needs docker)
```

Renovate (run from guettli/gitops) updates the dependencies, see
`renovate.json5`.
