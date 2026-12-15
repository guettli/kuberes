package web

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"github.com/guettli/kuberes/internal/scan"
)

// Status of a container: how the recommendation compares to the request.
const (
	statusMissing = "missing" // no request
	statusOver    = "over"    // request well above the recommendation
	statusUnder   = "under"   // request below the recommendation
	statusOK      = "ok"
	statusUnknown = "" // no recommendation
)

// overFactor: a request above recommendation*overFactor is over-provisioned.
const overFactor = 1.25

func status(request, recommended int64) string {
	switch {
	case request == scan.Unset:
		return statusMissing
	case recommended == scan.Unset:
		return statusUnknown
	case float64(request) > float64(recommended)*overFactor:
		return statusOver
	case request < recommended:
		return statusUnder
	default:
		return statusOK
	}
}

// totals are sums over containers, each value times the pods. A sum is
// Unset if no container has a value. CPURec and MemRec are the requests
// after applying the recommendations: a container without a recommendation
// counts with its request, so CPUReq and CPURec compare the same containers.
type totals struct {
	Pods                                           int
	CPUReq, CPURec, CPUUse, MemReq, MemRec, MemUse int64
}

func newTotals() totals {
	u := scan.Unset

	return totals{CPUReq: u, CPURec: u, CPUUse: u, MemReq: u, MemRec: u, MemUse: u}
}

func addTo(dst *int64, v int64, pods int) {
	if v == scan.Unset {
		return
	}

	if *dst == scan.Unset {
		*dst = 0
	}

	*dst += v * int64(pods)
}

func orElse(v, fallback int64) int64 {
	if v == scan.Unset {
		return fallback
	}

	return v
}

func (t *totals) addWorkload(w *scan.Workload) {
	pods := len(w.Pods)
	t.Pods += pods

	for i := range w.Containers {
		c := &w.Containers[i]
		addTo(&t.CPUReq, c.Requests.CPU, pods)
		addTo(&t.CPURec, orElse(c.RecommendedRequests.CPU, c.Requests.CPU), pods)
		addTo(&t.CPUUse, c.Usage.CPU, pods)
		addTo(&t.MemReq, c.Requests.Memory, pods)
		addTo(&t.MemRec, orElse(c.RecommendedRequests.Memory, c.Requests.Memory), pods)
		addTo(&t.MemUse, c.Usage.Memory, pods)
	}
}

type namespaceRow struct {
	totals

	Name      string
	Workloads int
}

func namespaceRows(r *scan.Report) (rows []namespaceRow, all namespaceRow) {
	byName := map[string]*namespaceRow{}
	all = namespaceRow{Name: "all", totals: newTotals()}

	for i := range r.Workloads {
		w := &r.Workloads[i]

		row, ok := byName[w.Namespace]
		if !ok {
			row = &namespaceRow{Name: w.Namespace, totals: newTotals()}
			byName[w.Namespace] = row
		}

		row.Workloads++
		row.addWorkload(w)

		all.Workloads++
		all.addWorkload(w)
	}

	for _, ns := range r.Namespaces() {
		rows = append(rows, *byName[ns])
	}

	return rows, all
}

type workloadRow struct {
	totals

	Namespace, Kind, Name string
	Containers            int
	Status                []string
}

func workloadRows(r *scan.Report, namespace string) []workloadRow {
	var rows []workloadRow

	for i := range r.Workloads {
		w := &r.Workloads[i]
		if w.Namespace != namespace {
			continue
		}

		row := workloadRow{Namespace: w.Namespace, Kind: w.Kind, Name: w.Name, Containers: len(w.Containers), totals: newTotals()}
		row.addWorkload(w)
		row.Status = workloadStatus(w)
		rows = append(rows, row)
	}

	return rows
}

// workloadStatus returns the distinct statuses of the CPU and memory
// requests of the containers, worst first.
func workloadStatus(w *scan.Workload) []string {
	seen := map[string]bool{}

	for i := range w.Containers {
		c := &w.Containers[i]
		seen[status(c.Requests.CPU, c.RecommendedRequests.CPU)] = true
		seen[status(c.Requests.Memory, c.RecommendedRequests.Memory)] = true
	}

	var out []string

	for _, s := range []string{statusUnder, statusMissing, statusOver, statusOK} {
		if seen[s] {
			out = append(out, s)
		}
	}

	return out
}

type containerRow struct {
	scan.Container

	Namespace, Kind, Name string
	Pods                  int
	CPUStatus, MemStatus  string
	// CPUSaving and MemSaving: (request - recommendation) * pods, negative
	// if the request is too small, Unset without both values.
	CPUSaving, MemSaving int64
	// Kubectl sets the recommendation, empty if there is none or kubectl
	// set resources does not support the kind.
	Kubectl string
}

func saving(request, recommended int64, pods int) int64 {
	if request == scan.Unset || recommended == scan.Unset {
		return scan.Unset
	}

	return (request - recommended) * int64(pods)
}

func newContainerRow(w *scan.Workload, c *scan.Container) containerRow {
	pods := len(w.Pods)

	return containerRow{
		Namespace: w.Namespace, Kind: w.Kind, Name: w.Name, Pods: pods,
		Container: *c,
		CPUStatus: status(c.Requests.CPU, c.RecommendedRequests.CPU),
		MemStatus: status(c.Requests.Memory, c.RecommendedRequests.Memory),
		CPUSaving: saving(c.Requests.CPU, c.RecommendedRequests.CPU, pods),
		MemSaving: saving(c.Requests.Memory, c.RecommendedRequests.Memory, pods),
		Kubectl:   kubectlCommand(w, c),
	}
}

func containerRows(r *scan.Report, sortBy string) []containerRow {
	var rows []containerRow

	for i := range r.Workloads {
		w := &r.Workloads[i]
		for j := range w.Containers {
			rows = append(rows, newContainerRow(w, &w.Containers[j]))
		}
	}
	// Largest saving first, unknown savings last.
	desc := func(a, b int64) int {
		if a == scan.Unset {
			a = math.MinInt64
		}

		if b == scan.Unset {
			b = math.MinInt64
		}

		return cmp.Compare(b, a)
	}

	switch sortBy {
	case "cpu":
		slices.SortStableFunc(rows, func(a, b containerRow) int { return desc(a.CPUSaving, b.CPUSaving) })
	case "mem":
		slices.SortStableFunc(rows, func(a, b containerRow) int { return desc(a.MemSaving, b.MemSaving) })
	}

	return rows
}

var kubectlKinds = map[string]string{
	"Deployment":  "deployment",
	"StatefulSet": "statefulset",
	"DaemonSet":   "daemonset",
	"CronJob":     "cronjob",
	"ReplicaSet":  "replicaset",
}

func kubectlCommand(w *scan.Workload, c *scan.Container) string {
	kind, ok := kubectlKinds[w.Kind]
	if !ok {
		return ""
	}

	var requests, limits []string
	if v := c.RecommendedRequests.CPU; v != scan.Unset {
		requests = append(requests, "cpu="+scan.FormatCPU(v))
	}

	if v := c.RecommendedRequests.Memory; v != scan.Unset {
		requests = append(requests, "memory="+scan.FormatMemory(v))
	}

	if v := c.RecommendedLimits.Memory; v != scan.Unset {
		limits = append(limits, "memory="+scan.FormatMemory(v))
	}

	if len(requests) == 0 {
		return ""
	}

	cmd := "kubectl -n " + w.Namespace + " set resources " + kind + "/" + w.Name + " -c " + c.Name +
		" --requests=" + strings.Join(requests, ",")
	if len(limits) > 0 {
		cmd += " --limits=" + strings.Join(limits, ",")
	}

	return cmd
}
