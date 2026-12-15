// Package scan collects the resource requests, limits and usage of the
// workloads of a Kubernetes cluster and recommends new requests and limits.
package scan

import (
	"slices"
	"strings"
	"time"
)

// Unset marks a request, limit, usage or recommendation without a value.
const Unset int64 = -1

// Source is where the usage of the containers comes from.
type Source string

const (
	// SourcePrometheus is the history of Prometheus: percentile of CPU,
	// maximum of memory over the history window. Only this source gives
	// recommendations.
	SourcePrometheus Source = "prometheus"
	// SourceMetricsServer is the current usage of metrics-server, a
	// snapshot. It gives no recommendations.
	SourceMetricsServer Source = "metrics-server"
	// SourceNone means no usage is known.
	SourceNone Source = "none"
)

// Resources is a CPU and a memory amount. Each is Unset if it has no value.
type Resources struct {
	// CPU in millicores.
	CPU int64 `json:"cpuMillis"`
	// Memory in bytes.
	Memory int64 `json:"memoryBytes"`
}

// UnsetResources has no CPU and no memory value.
var UnsetResources = Resources{CPU: Unset, Memory: Unset}

// Container is one container of the pod template of a workload.
type Container struct {
	Name     string    `json:"name"`
	Requests Resources `json:"requests"`
	Limits   Resources `json:"limits"`
	// Usage: with Prometheus the CPU percentile and the memory maximum of
	// the history window, with metrics-server the current usage; the
	// maximum over the pods of the workload.
	Usage Resources `json:"usage"`
	// RecommendedRequests and RecommendedLimits are Unset without a
	// Prometheus history. The recommended CPU limit is always Unset: no
	// CPU limit.
	RecommendedRequests Resources `json:"recommendedRequests"`
	RecommendedLimits   Resources `json:"recommendedLimits"`
}

// Workload is a Deployment, StatefulSet, DaemonSet, CronJob, Job, a pod
// without a controller, or a controller of another kind.
type Workload struct {
	Namespace string `json:"namespace"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	// Pods are the names of the running and pending pods.
	Pods       []string    `json:"pods"`
	Containers []Container `json:"containers"`
}

// Ref is Kind/Name, for example Deployment/web.
func (w *Workload) Ref() string {
	return w.Kind + "/" + w.Name
}

// Report is the result of a scan.
type Report struct {
	Context string `json:"context"`
	Source  Source `json:"source"`
	// SourceDetail says which Prometheus or why there is no usage.
	SourceDetail string        `json:"sourceDetail"`
	History      time.Duration `json:"-"`
	// HistorySeconds is History for the JSON output.
	HistorySeconds int64 `json:"historySeconds"`
	// CPUPercentile of the CPU usage, for example 95.
	CPUPercentile float64 `json:"cpuPercentile"`
	// MemoryBuffer in percent, added to the memory maximum.
	MemoryBuffer float64    `json:"memoryBuffer"`
	ScannedAt    time.Time  `json:"scannedAt"`
	Workloads    []Workload `json:"workloads"`
	Warnings     []string   `json:"warnings"`
}

// Namespaces returns the sorted names of the namespaces of the workloads.
func (r *Report) Namespaces() []string {
	names := make([]string, 0, len(r.Workloads))
	for i := range r.Workloads {
		names = append(names, r.Workloads[i].Namespace)
	}

	slices.Sort(names)

	return slices.Compact(names)
}

// Workload returns the workload, nil if the report has none of that name.
func (r *Report) Workload(namespace, kind, name string) *Workload {
	for i := range r.Workloads {
		w := &r.Workloads[i]
		if w.Namespace == namespace && w.Kind == kind && w.Name == name {
			return w
		}
	}

	return nil
}

func sortWorkloads(workloads []Workload) {
	slices.SortFunc(workloads, func(a, b Workload) int {
		return cmpStrings(
			[]string{a.Namespace, a.Kind, a.Name},
			[]string{b.Namespace, b.Kind, b.Name},
		)
	})
}

func cmpStrings(a, b []string) int {
	for i := range a {
		if c := strings.Compare(a[i], b[i]); c != 0 {
			return c
		}
	}

	return 0
}
