package output

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/guettli/kuberes/internal/scan"
)

func report() *scan.Report {
	return &scan.Report{Workloads: []scan.Workload{
		{
			Namespace: "shop", Kind: "Deployment", Name: "web", Pods: []string{"a", "b"},
			Containers: []scan.Container{{
				Name:                "app",
				Requests:            scan.Resources{CPU: 500, Memory: 512 << 20},
				Limits:              scan.Resources{CPU: 1000, Memory: scan.Unset},
				Usage:               scan.Resources{CPU: 120, Memory: 300 << 20},
				RecommendedRequests: scan.Resources{CPU: 120, Memory: 345 << 20},
				RecommendedLimits:   scan.Resources{CPU: scan.Unset, Memory: 345 << 20},
			}},
		},
		{
			Namespace: "ops", Kind: "Pod", Name: "debug", Pods: []string{"debug"},
			Containers: []scan.Container{{
				Name: "main", Requests: scan.UnsetResources, Limits: scan.UnsetResources, Usage: scan.UnsetResources,
				RecommendedRequests: scan.UnsetResources, RecommendedLimits: scan.UnsetResources,
			}},
		},
	}}
}

func TestText(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	err := Text(&buf, report(), false)
	if err != nil {
		t.Fatal(err)
	}

	want := `NAMESPACE  WORKLOAD        CONTAINER  PODS  CPU_REQ  CPU_REC  CPU_LIM  CPU_USE  MEM_REQ  MEM_REC  MEM_LIM  MEM_USE
shop       Deployment/web  app        2     500m     120m     1        120m     512Mi    345Mi    -        300Mi
ops        Pod/debug       main       1     -        -        -        -        -        -        -        -
`
	if buf.String() != want {
		t.Errorf("got:\n%s\nwant:\n%s", buf.String(), want)
	}

	buf.Reset()

	err = Text(&buf, report(), true)
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Contains(buf.Bytes(), []byte("NAMESPACE")) || bytes.Count(buf.Bytes(), []byte("\n")) != 2 {
		t.Errorf("--no-headers:\n%s", buf.String())
	}
}

func TestJSON(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer

	err := JSON(&buf, report())
	if err != nil {
		t.Fatal(err)
	}

	var back scan.Report

	err = json.Unmarshal(buf.Bytes(), &back)
	if err != nil {
		t.Fatal(err)
	}

	if back.Workloads[0].Containers[0].RecommendedRequests.Memory != 345<<20 {
		t.Errorf("round trip: %+v", back.Workloads[0])
	}
}
