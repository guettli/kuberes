// Command kuberes shows the resource requests, limits and usage of the
// containers of a Kubernetes cluster and recommends requests and limits.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/guettli/kuberes/internal/output"
	"github.com/guettli/kuberes/internal/scan"
	"github.com/guettli/kuberes/internal/web"
	"github.com/spf13/cobra"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := newRootCmd(os.Stdout).ExecuteContext(ctx)

	stop()

	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

type flags struct {
	kubeconfig    string
	context       string
	namespaces    []string
	prometheusURL string
	promService   string
	noDiscovery   bool
	history       string
	cpuPercentile float64
	memoryBuffer  float64
}

func (f *flags) register(cmd *cobra.Command) {
	pf := cmd.PersistentFlags()
	pf.StringVar(&f.kubeconfig, "kubeconfig", "", "path to the kubeconfig (default: $KUBECONFIG or ~/.kube/config)")
	pf.StringVar(&f.context, "context", "", "kubeconfig context (default: the current context)")
	pf.StringSliceVarP(&f.namespaces, "namespace", "n", nil, "namespaces to scan, repeat or separate by commas (default: all)")
	pf.StringVar(&f.prometheusURL, "prometheus-url", "",
		"URL of Prometheus, for example http://localhost:9090 (default: $KUBERES_PROMETHEUS_URL, else a Prometheus service found in the cluster)")
	pf.StringVar(&f.promService, "prometheus-service", "",
		"Prometheus service as namespace/name:port, queried through the API server (needs get on services/proxy), for example monitoring/prometheus-operated:web")
	pf.BoolVar(&f.noDiscovery, "no-prometheus-discovery", false, "do not look for a Prometheus service in the cluster")
	pf.StringVar(&f.history, "history", "14d", "history window of Prometheus, for example 14d or 36h")
	pf.Float64Var(&f.cpuPercentile, "cpu-percentile", 95, "percentile of the CPU usage which becomes the CPU request")
	pf.Float64Var(&f.memoryBuffer, "memory-buffer", 15, "percent added to the memory maximum for the memory request and limit")
}

// parseHistory parses a duration with the unit d (days) or a Go duration.
func parseHistory(s string) (time.Duration, error) {
	if days, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.ParseFloat(days, 64)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("invalid --history %q: want for example 14d or 36h", s)
		}

		return time.Duration(n * float64(24*time.Hour)), nil
	}

	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("invalid --history %q: want for example 14d or 36h", s)
	}

	return d, nil
}

// scanner returns the function which scans the cluster of the flags.
func (f *flags) scanner() (web.ScanFunc, error) {
	history, err := parseHistory(f.history)
	if err != nil {
		return nil, err
	}

	if f.cpuPercentile <= 0 || f.cpuPercentile > 100 {
		return nil, fmt.Errorf("invalid --cpu-percentile %g: want more than 0, at most 100", f.cpuPercentile)
	}

	if f.memoryBuffer < 0 {
		return nil, fmt.Errorf("invalid --memory-buffer %g: want 0 or more", f.memoryBuffer)
	}

	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if f.kubeconfig != "" {
		rules.ExplicitPath = f.kubeconfig
	}

	config := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{CurrentContext: f.context})

	raw, err := config.RawConfig()
	if err != nil {
		return nil, fmt.Errorf("reading kubeconfig: %w", err)
	}

	contextName := f.context
	if contextName == "" {
		contextName = raw.CurrentContext
	}

	restConfig, err := config.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("kubeconfig: %w", err)
	}

	restConfig.UserAgent = "kuberes/" + version()

	kube, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("kubernetes client: %w", err)
	}

	metrics, err := metricsclient.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("metrics client: %w", err)
	}

	opts := &scan.Options{
		Namespaces:         f.namespaces,
		DiscoverPrometheus: !f.noDiscovery,
		History:            history,
		CPUPercentile:      f.cpuPercentile,
		MemoryBuffer:       f.memoryBuffer,
		Context:            contextName,
	}
	// $KUBERES_PROMETHEUS_URL only if no flag names a Prometheus.
	promURL := f.prometheusURL
	if promURL == "" && f.promService == "" {
		promURL = os.Getenv("KUBERES_PROMETHEUS_URL")
	}

	switch {
	case promURL != "" && f.promService != "":
		return nil, errors.New("--prometheus-url and --prometheus-service exclude each other")
	case promURL != "":
		opts.Prometheus = &scan.HTTPQuerier{URL: promURL, Client: &http.Client{Timeout: 2 * time.Minute}}
	case f.promService != "":
		opts.Prometheus, err = scan.ParseServiceProxy(kube, f.promService)
		if err != nil {
			return nil, err
		}
	}

	clients := scan.Clients{Kube: kube, Metrics: metrics}

	return func(ctx context.Context) (*scan.Report, error) {
		return scan.Collect(ctx, clients, opts)
	}, nil
}

func newRootCmd(stdout io.Writer) *cobra.Command {
	f := &flags{}

	var (
		outputFormat string
		noHeaders    bool
	)

	root := &cobra.Command{
		Use:   "kuberes",
		Short: "Resource requests, limits, usage and recommendations of the containers of a Kubernetes cluster",
		Long: `kuberes shows the CPU and memory requests, limits and usage of every
container of the workloads of a cluster, and recommends requests and limits.

Usage comes from Prometheus or a compatible server like VictoriaMetrics
(--prometheus-url, --prometheus-service, or a Prometheus service found in the
cluster; services are queried through the API server): the CPU percentile and
the memory maximum of the history window. Recommendation, like the simple
strategy of krr: CPU request = CPU percentile, no CPU limit; memory request =
memory limit = memory maximum + buffer. Without Prometheus, kuberes shows the
current usage of metrics-server and no recommendation.

Without a subcommand, kuberes prints one line per container:

  NAMESPACE WORKLOAD CONTAINER PODS CPU_REQ CPU_REC CPU_LIM CPU_USE MEM_REQ MEM_REC MEM_LIM MEM_USE

REC is the recommended request (for memory also the limit), USE the usage, "-"
an unset or unknown value. "kuberes serve" serves the same as web pages.`,
		Example: `  kuberes                         # all namespaces
  kuberes -n default,monitoring --no-headers | awk '$5 == "-"'   # containers without CPU request
  kubectl -n monitoring port-forward svc/prometheus-operated 9090 &
  kuberes --prometheus-url http://localhost:9090
  kuberes serve`,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if outputFormat != "text" && outputFormat != "json" {
				return fmt.Errorf("invalid --output %q: want text or json", outputFormat)
			}

			scanFn, err := f.scanner()
			if err != nil {
				return err
			}

			report, err := scanFn(cmd.Context())
			if err != nil {
				return err
			}

			for _, w := range report.Warnings {
				slog.Warn(w)
			}

			if outputFormat == "json" {
				return output.JSON(stdout, report)
			}

			if report.Source != scan.SourcePrometheus {
				slog.Warn("no recommendations", "usage", report.Source, "detail", report.SourceDetail)
			}

			return output.Text(stdout, report, noHeaders)
		},
	}
	root.SetOut(stdout)
	f.register(root)
	root.Flags().StringVarP(&outputFormat, "output", "o", "text", "output format: text or json")
	root.Flags().BoolVar(&noHeaders, "no-headers", false, "do not print the header line")
	root.AddCommand(newServeCmd(f), newVersionCmd(stdout))

	// Errors and warnings go to stderr, the lines to stdout.
	root.PersistentPreRun = func(cmd *cobra.Command, _ []string) {
		slog.SetDefault(slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil)))
	}

	return root
}

func newServeCmd(f *flags) *cobra.Command {
	var (
		listen   string
		interval time.Duration
	)

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve the report as web pages",
		Long: `serve scans the cluster and serves the report as web pages: the namespaces,
the workloads of a namespace, the containers of a workload, and all
containers sorted by possible saving. The Rescan button and the
--interval rescan the cluster.

serve listens on localhost: anyone who can reach the address sees the
resources of the cluster.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return serve(cmd.Context(), f, listen, interval)
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "127.0.0.1:8080", "address to listen on")
	cmd.Flags().DurationVar(&interval, "interval", 5*time.Minute, "rescan interval, 0 to rescan only with the Rescan button")

	return cmd
}

func serve(ctx context.Context, f *flags, listen string, interval time.Duration) error {
	scanFn, err := f.scanner()
	if err != nil {
		return err
	}

	srv, err := web.New(ctx, scanFn)
	if err != nil {
		return err
	}

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	// The pages say "Scanning" until the first scan is done; a failed scan
	// shows its error, the Rescan button retries.
	srv.Rescan()

	if interval > 0 {
		go srv.RefreshEvery(ctx, interval)
	}

	handler := srv.Handler()
	if addr, ok := ln.Addr().(*net.TCPAddr); ok && addr.IP.IsLoopback() {
		handler = web.LocalhostOnly(handler)
	}

	httpServer := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}

	go func() {
		<-ctx.Done()

		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()

		_ = httpServer.Shutdown(shutdownCtx)
	}()

	slog.Info("serving", "url", "http://"+ln.Addr().String()+"/")

	err = httpServer.Serve(ln)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

func newVersionCmd(stdout io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		Run: func(_ *cobra.Command, _ []string) {
			_, _ = fmt.Fprintln(stdout, version())
		},
	}
}

func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}

	return info.Main.Version
}
