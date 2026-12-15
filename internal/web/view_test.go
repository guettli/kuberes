package web

import (
	"testing"

	"github.com/guettli/kuberes/internal/scan"
)

// A container without a recommendation counts in Rec with its request, so
// Requests and Rec compare the same containers.
func TestTotalsCompareSameContainers(t *testing.T) {
	t.Parallel()

	u := scan.Unset
	w := &scan.Workload{Pods: []string{"a", "b"}, Containers: []scan.Container{
		{ // request, no data
			Requests: scan.Resources{CPU: 1000, Memory: 1 << 30}, RecommendedRequests: scan.UnsetResources,
			Usage: scan.UnsetResources,
		},
		{ // no request, recommendation
			Requests: scan.UnsetResources, RecommendedRequests: scan.Resources{CPU: 500, Memory: u},
			Usage: scan.Resources{CPU: 400, Memory: u},
		},
	}}
	got := newTotals()
	got.addWorkload(w)

	want := totals{Pods: 2, CPUReq: 2000, CPURec: 3000, CPUUse: 800, MemReq: 2 << 30, MemRec: 2 << 30, MemUse: u}
	if got != want {
		t.Errorf("totals %+v, want %+v", got, want)
	}
}
