package scan

import (
	"context"
	"errors"
	"strings"
	"time"

	"k8s.io/client-go/kubernetes"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
)

// Options of a scan.
type Options struct {
	// Namespaces to scan, all if empty.
	Namespaces []string
	// Prometheus to query. If nil and DiscoverPrometheus is set, Collect
	// looks for a Prometheus service in the cluster.
	Prometheus         Querier
	DiscoverPrometheus bool
	// History is the window of the Prometheus history, for example 14 days.
	History time.Duration
	// CPUPercentile of the CPU usage, for example 95.
	CPUPercentile float64
	// MemoryBuffer in percent, added to the memory maximum.
	MemoryBuffer float64
	// Context is the name of the kubeconfig context, for the report.
	Context string
	// Now is the time of the scan, time.Now if nil.
	Now func() time.Time
}

// Clients to the cluster.
type Clients struct {
	Kube kubernetes.Interface
	// Metrics is the client of metrics-server; nil skips it.
	Metrics metricsclient.Interface
}

// Collect scans the cluster. Without Prometheus it takes the current usage
// of metrics-server, without metrics-server it reports no usage.
func Collect(ctx context.Context, clients Clients, opts *Options) (*Report, error) {
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}

	report := &Report{
		Context:        opts.Context,
		Source:         SourceNone,
		History:        opts.History,
		HistorySeconds: int64(opts.History / time.Second),
		CPUPercentile:  opts.CPUPercentile,
		MemoryBuffer:   opts.MemoryBuffer,
		ScannedAt:      now(),
		Workloads:      []Workload{},
		Warnings:       []string{},
	}

	inv, err := listWorkloads(ctx, clients.Kube, opts.Namespaces)
	if err != nil {
		return nil, err
	}

	err = collectUsage(ctx, clients, opts, inv, report)
	if err != nil {
		return nil, err
	}

	for _, w := range inv.workloads {
		if report.Source == SourcePrometheus {
			for i := range w.Containers {
				c := &w.Containers[i]
				c.RecommendedRequests, c.RecommendedLimits = recommend(c.Usage, opts.MemoryBuffer)
			}
		}

		report.Workloads = append(report.Workloads, *w)
	}

	sortWorkloads(report.Workloads)

	return report, nil
}

func collectUsage(ctx context.Context, clients Clients, opts *Options, inv *inventory, report *Report) error {
	prom := opts.Prometheus
	if prom == nil && opts.DiscoverPrometheus {
		found, err := DiscoverPrometheus(ctx, clients.Kube)
		if err != nil {
			report.Warnings = append(report.Warnings, err.Error())
		} else if found != nil {
			prom = found
		}
	}

	if prom != nil {
		err := usageFromPrometheus(ctx, inv, prom, opts)

		// The namespaces of -n may just have no containers in the history
		// of a Prometheus given by the user. A discovered Prometheus
		// without series may not scrape cAdvisor: fall back below.
		if errors.Is(err, errNoSeries) && opts.Prometheus != nil && len(opts.Namespaces) > 0 {
			report.Warnings = append(report.Warnings, err.Error()+" of the namespaces "+strings.Join(opts.Namespaces, ", "))
			err = nil
		}

		if err == nil {
			report.Source = SourcePrometheus
			report.SourceDetail = prom.String()

			return nil
		}
		// A Prometheus given by the user must work. A discovered one may
		// not be reachable (no permission on services/proxy).
		if opts.Prometheus != nil {
			return err
		}

		report.Warnings = append(report.Warnings, "discovered Prometheus not usable: "+err.Error())
	}

	if clients.Metrics == nil {
		report.SourceDetail = "no Prometheus found and no metrics-server client"

		return nil
	}

	err := usageFromMetricsServer(ctx, inv, clients.Metrics, opts.Namespaces)
	if err != nil {
		report.SourceDetail = "no Prometheus found, metrics-server not available"
		report.Warnings = append(report.Warnings, err.Error())

		return nil
	}

	report.Source = SourceMetricsServer
	report.SourceDetail = "current usage, no Prometheus found: no recommendations without a history (use --prometheus-url)"

	return nil
}
