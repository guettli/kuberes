package scan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Querier runs an instant PromQL query and returns the body of the response
// of /api/v1/query.
type Querier interface {
	Query(ctx context.Context, query string) ([]byte, error)
	// String names the Prometheus, for the report.
	String() string
}

// HTTPQuerier queries Prometheus at a URL, for example
// http://localhost:9090 after kubectl port-forward.
type HTTPQuerier struct {
	URL    string
	Client *http.Client
}

// Query implements Querier.
func (q *HTTPQuerier) Query(ctx context.Context, query string) ([]byte, error) {
	u := strings.TrimSuffix(q.URL, "/") + "/api/v1/query?" + url.Values{"query": {query}}.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("prometheus request: %w", err)
	}

	client := q.Client
	if client == nil {
		client = http.DefaultClient
	}

	resp, err := client.Do(req)
	if err != nil {
		// The url.Error repeats the long query URL.
		if urlErr, ok := errors.AsType[*url.Error](err); ok {
			err = urlErr.Err
		}

		return nil, fmt.Errorf("prometheus %s: %w", q.URL, err)
	}

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("reading prometheus response: %w", err)
	}
	// Prometheus answers a bad query with 400 and a JSON error.
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusBadRequest &&
		resp.StatusCode != http.StatusUnprocessableEntity {
		return nil, fmt.Errorf("prometheus query: %s: %s", resp.Status, truncate(string(body), 200))
	}

	return body, nil
}

func (q *HTTPQuerier) String() string {
	return q.URL
}

// ServiceProxyQuerier queries a Prometheus service through the service
// proxy of the API server, so no port-forward is needed. It needs the
// permission get on services/proxy.
type ServiceProxyQuerier struct {
	Kube      kubernetes.Interface
	Namespace string
	Service   string
	Port      string
}

// Query implements Querier.
func (q *ServiceProxyQuerier) Query(ctx context.Context, query string) ([]byte, error) {
	body, err := q.Kube.CoreV1().Services(q.Namespace).
		ProxyGet("http", q.Service, q.Port, "api/v1/query", map[string]string{"query": query}).
		DoRaw(ctx)
	if err != nil {
		// The proxy returns the 400 of a bad query as an error with the
		// body of Prometheus. Any other body is a Status of the API server
		// (forbidden, no endpoints): err has its message.
		if isPrometheusError(body) {
			return body, nil
		}

		return nil, fmt.Errorf("prometheus query through service proxy %s: %w", q, err)
	}

	return body, nil
}

func isPrometheusError(body []byte) bool {
	var resp struct {
		Status string `json:"status"`
	}

	return json.Unmarshal(body, &resp) == nil && resp.Status == "error"
}

func (q *ServiceProxyQuerier) String() string {
	return fmt.Sprintf("service %s/%s:%s (API server proxy)", q.Namespace, q.Service, q.Port)
}

// ParseServiceProxy parses namespace/name:port, for example
// monitoring/prometheus-operated:web.
func ParseServiceProxy(kube kubernetes.Interface, s string) (*ServiceProxyQuerier, error) {
	ns, rest, ok1 := strings.Cut(s, "/")
	name, port, ok2 := strings.Cut(rest, ":")

	if !ok1 || !ok2 || ns == "" || name == "" || port == "" {
		return nil, fmt.Errorf("invalid Prometheus service %q: want namespace/name:port, for example monitoring/prometheus-operated:web", s)
	}

	return &ServiceProxyQuerier{Kube: kube, Namespace: ns, Service: name, Port: port}, nil
}

// prometheusSelectors find the Prometheus services of common installations,
// in this order: kube-prometheus-stack, prometheus-operator, the
// prometheus helm chart (new and old labels).
var prometheusSelectors = []string{
	"app=kube-prometheus-stack-prometheus",
	"operated-prometheus=true",
	"app.kubernetes.io/name=prometheus,app.kubernetes.io/component=server",
	"app=prometheus,component=server",
}

// DiscoverPrometheus looks for a Prometheus service in the cluster. It
// returns nil if there is none.
func DiscoverPrometheus(ctx context.Context, kube kubernetes.Interface) (*ServiceProxyQuerier, error) {
	for _, selector := range prometheusSelectors {
		services, err := kube.CoreV1().Services(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return nil, fmt.Errorf("looking for a prometheus service: %w", err)
		}

		for i := range services.Items {
			svc := &services.Items[i]
			if port := prometheusPort(svc); port != "" {
				return &ServiceProxyQuerier{Kube: kube, Namespace: svc.Namespace, Service: svc.Name, Port: port}, nil
			}
		}
	}

	return nil, nil //nolint:nilnil // no Prometheus is not an error.
}

func prometheusPort(svc *corev1.Service) string {
	for _, name := range []string{"http-web", "web", "http"} {
		for _, p := range svc.Spec.Ports {
			if p.Name == name {
				return name
			}
		}
	}

	if len(svc.Spec.Ports) > 0 {
		return strconv.Itoa(int(svc.Spec.Ports[0].Port))
	}

	return ""
}

// sample is a value of a container of a pod.
type sample struct {
	namespace, pod, container string
	value                     float64
}

type promResponse struct {
	Status    string `json:"status"`
	ErrorType string `json:"errorType"`
	Error     string `json:"error"`
	Data      struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Value  []any             `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

func query(ctx context.Context, q Querier, promQL string) ([]sample, error) {
	body, err := q.Query(ctx, promQL)
	if err != nil {
		return nil, err
	}

	var resp promResponse

	err = json.Unmarshal(body, &resp)
	if err != nil {
		return nil, fmt.Errorf("prometheus %s: not a query response: %w: %s", q, err, truncate(string(body), 200))
	}

	if resp.Status != "success" {
		return nil, fmt.Errorf("prometheus %s: %s: %s (query %s)", q, resp.ErrorType, resp.Error, promQL)
	}

	if resp.Data.ResultType != "vector" {
		return nil, fmt.Errorf("prometheus %s: result type %q, want vector", q, resp.Data.ResultType)
	}

	samples := make([]sample, 0, len(resp.Data.Result))
	for _, r := range resp.Data.Result {
		if len(r.Value) != 2 {
			continue
		}

		s, ok := r.Value[1].(string)
		if !ok {
			continue
		}

		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			continue
		}

		samples = append(samples, sample{
			namespace: r.Metric["namespace"],
			pod:       r.Metric["pod"],
			container: r.Metric["container"],
			value:     v,
		})
	}

	return samples, nil
}

// promDuration formats a duration for PromQL: whole seconds.
func promDuration(d time.Duration) string {
	return strconv.FormatInt(int64(d/time.Second), 10) + "s"
}

func containerSelector(namespaces []string) string {
	sel := `container!="", container!="POD"`
	if len(namespaces) > 0 {
		// Namespace names have no regexp metacharacters.
		sel += `, namespace=~"` + strings.Join(namespaces, "|") + `"`
	}

	return sel
}

// subqueryStep is the resolution of the CPU percentile: about 1000 points
// of the history, between 15s and 5m. 14 days: 4032 points per series. A
// finer step makes the query too big for large clusters (Prometheus
// --query.max-samples).
func subqueryStep(history time.Duration) time.Duration {
	return min(max(history/1000, 15*time.Second), 5*time.Minute).Truncate(time.Second)
}

// CPUQuery is the PromQL of the CPU percentile of every container, in cores.
func CPUQuery(namespaces []string, history time.Duration, percentile float64) string {
	return fmt.Sprintf(
		`max by (namespace, pod, container) (quantile_over_time(%s, rate(container_cpu_usage_seconds_total{%s}[5m])[%s:%s]))`,
		strconv.FormatFloat(percentile/100, 'f', -1, 64), containerSelector(namespaces),
		promDuration(history), promDuration(subqueryStep(history)))
}

// MemoryQuery is the PromQL of the memory maximum of every container, in
// bytes.
func MemoryQuery(namespaces []string, history time.Duration) string {
	return fmt.Sprintf(
		`max by (namespace, pod, container) (max_over_time(container_memory_working_set_bytes{%s}[%s]))`,
		containerSelector(namespaces), promDuration(history))
}

// usageFromPrometheus sets the usage of the containers to the history of
// Prometheus. It returns a warning if Prometheus has no series of the
// namespaces.
func usageFromPrometheus(ctx context.Context, inv *inventory, q Querier, opts *Options) (string, error) {
	cpu, err := query(ctx, q, CPUQuery(opts.Namespaces, opts.History, opts.CPUPercentile))
	if err != nil {
		return "", err
	}

	mem, err := query(ctx, q, MemoryQuery(opts.Namespaces, opts.History))
	if err != nil {
		return "", err
	}

	warning := ""

	if len(cpu) == 0 && len(mem) == 0 {
		msg := "prometheus " + q.String() + " has no container_cpu_usage_seconds_total and no container_memory_working_set_bytes (cAdvisor metrics of the kubelet)"
		// Without a namespace filter, the metrics are missing. With one,
		// the namespaces may just have no containers.
		if len(opts.Namespaces) == 0 {
			return "", errors.New(msg)
		}

		warning = msg + " of the namespaces " + strings.Join(opts.Namespaces, ", ")
	}

	matchers := inv.podNameMatchers()
	inv.apply(cpu, matchers, func(r *Resources, v float64) {
		r.CPU = max(r.CPU, coresToMillis(v))
	})
	inv.apply(mem, matchers, func(r *Resources, v float64) {
		r.Memory = max(r.Memory, int64(v))
	})

	return warning, nil
}

// apply sets the usage of the containers of the samples, the maximum over
// the pods of a workload.
func (inv *inventory) apply(samples []sample, matchers map[key]*regexp.Regexp, set func(*Resources, float64)) {
	for _, s := range samples {
		k, ok := inv.ownerOf(s.namespace, s.pod, matchers)
		if !ok {
			continue
		}

		w := inv.workloads[k]
		for i := range w.Containers {
			if w.Containers[i].Name == s.container {
				set(&w.Containers[i].Usage, s.value)
			}
		}
	}
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}

	return s[:n] + "..."
}
