package scan

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"
)

func controller(kind, name string) []metav1.OwnerReference {
	yes := true

	return []metav1.OwnerReference{{Kind: kind, Name: name, Controller: &yes}}
}

func resources(cpu, memory string) corev1.ResourceList {
	list := corev1.ResourceList{}
	if cpu != "" {
		list[corev1.ResourceCPU] = resource.MustParse(cpu)
	}

	if memory != "" {
		list[corev1.ResourceMemory] = resource.MustParse(memory)
	}

	return list
}

func podSpec(containers ...corev1.Container) corev1.PodSpec {
	return corev1.PodSpec{Containers: containers}
}

func runningPod(ns, name string, owners []metav1.OwnerReference, spec corev1.PodSpec) *corev1.Pod {
	return &corev1.Pod{
		Namespace: ns, Name: name, OwnerReferences: owners,
		Spec:   spec,
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

// cluster: Deployment web (2 pods), StatefulSet db, CronJob backup (1 job
// pod), a bare pod, a static pod, a pod of an Argo Rollout and a finished
// pod.
func cluster() []runtime.Object {
	sidecar := corev1.ContainerRestartPolicyAlways
	webSpec := podSpec(corev1.Container{
		Name: "app",
		Resources: corev1.ResourceRequirements{
			Requests: resources("500m", "512Mi"),
			Limits:   resources("1", "1Gi"),
		},
	})
	webSpec.InitContainers = []corev1.Container{
		{Name: "init"},
		{Name: "proxy", RestartPolicy: &sidecar, Resources: corev1.ResourceRequirements{Requests: resources("50m", "")}},
	}
	dbSpec := podSpec(corev1.Container{Name: "postgres", Resources: corev1.ResourceRequirements{Requests: resources("", "2Gi")}})
	backupSpec := podSpec(corev1.Container{Name: "backup"})
	plain := podSpec(corev1.Container{Name: "main"})

	return []runtime.Object{
		&appsv1.Deployment{
			Namespace: "shop", Name: "web",
			Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: webSpec}},
		},
		&appsv1.ReplicaSet{
			Namespace: "shop", Name: "web-7d9f8b6c5d", OwnerReferences: controller("Deployment", "web"),
			Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: webSpec}},
		},
		runningPod("shop", "web-7d9f8b6c5d-abcde", controller("ReplicaSet", "web-7d9f8b6c5d"), webSpec),
		runningPod("shop", "web-7d9f8b6c5d-fghij", controller("ReplicaSet", "web-7d9f8b6c5d"), webSpec),
		&appsv1.StatefulSet{
			Namespace: "shop", Name: "db",
			Spec: appsv1.StatefulSetSpec{Template: corev1.PodTemplateSpec{Spec: dbSpec}},
		},
		runningPod("shop", "db-0", controller("StatefulSet", "db"), dbSpec),
		&batchv1.CronJob{
			Namespace: "ops", Name: "backup",
			Spec: batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{
				Template: corev1.PodTemplateSpec{Spec: backupSpec},
			}}},
		},
		&batchv1.Job{
			Namespace: "ops", Name: "backup-29000000", OwnerReferences: controller("CronJob", "backup"),
			Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: backupSpec}},
		},
		runningPod("ops", "backup-29000000-xyz12", controller("Job", "backup-29000000"), backupSpec),
		runningPod("ops", "debug", nil, plain),
		runningPod("kube-system", "etcd-node1", controller("Node", "node1"), plain),
		// Argo Rollouts: the pods belong to a ReplicaSet of the Rollout.
		&appsv1.ReplicaSet{
			Namespace: "ops", Name: "canary-5f6d7c8b9", OwnerReferences: controller("Rollout", "canary"),
			Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: plain}},
		},
		&appsv1.ReplicaSet{
			Namespace: "ops", Name: "canary-6c7d8f9b4", OwnerReferences: controller("Rollout", "canary"),
			Spec: appsv1.ReplicaSetSpec{Template: corev1.PodTemplateSpec{Spec: plain}},
		},
		runningPod("ops", "canary-5f6d7c8b9-qwxzt", controller("ReplicaSet", "canary-5f6d7c8b9"), plain),
		&corev1.Pod{
			Namespace: "ops", Name: "done",
			Spec:   plain,
			Status: corev1.PodStatus{Phase: corev1.PodSucceeded},
		},
	}
}

func refs(r *Report) []string {
	out := make([]string, 0, len(r.Workloads))

	for i := range r.Workloads {
		w := &r.Workloads[i]
		out = append(out, fmt.Sprintf("%s %s pods=%d", w.Namespace, w.Ref(), len(w.Pods)))
	}

	return out
}

func TestCollectWorkloads(t *testing.T) {
	t.Parallel()

	kube := fake.NewClientset(cluster()...)

	report, err := Collect(t.Context(), Clients{Kube: kube}, &Options{Context: "test"})
	if err != nil {
		t.Fatal(err)
	}

	got := strings.Join(refs(report), "\n")

	want := strings.Join([]string{
		"kube-system Pod/etcd-node1 pods=1",
		"ops CronJob/backup pods=1",
		"ops Pod/debug pods=1",
		"ops Rollout/canary pods=1",
		"shop Deployment/web pods=2",
		"shop StatefulSet/db pods=1",
	}, "\n")
	if got != want {
		t.Fatalf("workloads:\n%s\nwant:\n%s", got, want)
	}

	if report.Source != SourceNone {
		t.Errorf("source %q, want none", report.Source)
	}

	web := report.Workload("shop", "Deployment", "web")
	if len(web.Containers) != 2 || web.Containers[0].Name != "proxy" || web.Containers[1].Name != "app" {
		t.Fatalf("containers of web: %+v", web.Containers)
	}

	app := web.Containers[1]
	if app.Requests != (Resources{500, 512 * mebi}) || app.Limits != (Resources{1000, gibi}) {
		t.Errorf("app: requests %+v limits %+v", app.Requests, app.Limits)
	}

	if app.Usage != UnsetResources || app.RecommendedRequests != UnsetResources {
		t.Errorf("app: usage %+v recommended %+v, want unset", app.Usage, app.RecommendedRequests)
	}

	if proxy := web.Containers[0]; proxy.Requests != (Resources{50, Unset}) {
		t.Errorf("proxy requests %+v", proxy.Requests)
	}
}

func TestCollectNamespaces(t *testing.T) {
	t.Parallel()

	kube := fake.NewClientset(cluster()...)

	report, err := Collect(t.Context(), Clients{Kube: kube}, &Options{Namespaces: []string{"ops", "kube-system"}})
	if err != nil {
		t.Fatal(err)
	}

	if got := strings.Join(report.Namespaces(), ","); got != "kube-system,ops" {
		t.Errorf("namespaces %s", got)
	}
}

type promSeries struct {
	ns, pod, container string
	value              float64
}

// fakePrometheus answers the CPU and the memory query.
func fakePrometheus(t *testing.T, cpu, mem []promSeries) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" {
			http.NotFound(w, r)

			return
		}

		q := r.URL.Query().Get("query")

		series := mem
		if strings.Contains(q, "container_cpu_usage_seconds_total") {
			series = cpu

			if !strings.Contains(q, "quantile_over_time(0.9,") || !strings.Contains(q, "[604800s:300s]") {
				t.Errorf("unexpected CPU query %s", q)
			}
		}

		var result []map[string]any
		for _, s := range series {
			result = append(result, map[string]any{
				"metric": map[string]string{"namespace": s.ns, "pod": s.pod, "container": s.container},
				"value":  []any{1.7e9, fmt.Sprint(s.value)},
			})
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data":   map[string]any{"resultType": "vector", "result": result},
		})
	}))
	t.Cleanup(srv.Close)

	return srv
}

func TestCollectPrometheus(t *testing.T) {
	t.Parallel()
	prom := fakePrometheus(t,
		[]promSeries{
			{"shop", "web-7d9f8b6c5d-abcde", "app", 0.1201},
			// A pod of an older ReplicaSet: matched by name.
			{"shop", "web-5c4b6d7f89-zzwxq", "app", 0.3},
			{"shop", "web-7d9f8b6c5d-abcde", "proxy", 0.001},
			{"shop", "db-0", "postgres", 1.5},
			{"ops", "unknown-pod", "x", 9},
		},
		[]promSeries{
			{"shop", "web-7d9f8b6c5d-abcde", "app", 300 * mebi},
			{"shop", "db-3", "postgres", 4 * gibi},
		},
	)
	kube := fake.NewClientset(cluster()...)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	report, err := Collect(t.Context(), Clients{Kube: kube}, &Options{
		Prometheus:    &HTTPQuerier{URL: prom.URL + "/"},
		History:       7 * 24 * time.Hour,
		CPUPercentile: 90,
		MemoryBuffer:  15,
		Now:           func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	if report.Source != SourcePrometheus || report.SourceDetail != prom.URL+"/" || !report.ScannedAt.Equal(now) {
		t.Errorf("report %+v", report)
	}

	web := report.Workload("shop", "Deployment", "web")

	app := web.Containers[1]
	if app.Usage != (Resources{300, 300 * mebi}) {
		t.Errorf("app usage %+v", app.Usage)
	}
	// 300Mi * 1.15 = 345Mi.
	if app.RecommendedRequests != (Resources{300, 345 * mebi}) || app.RecommendedLimits != (Resources{Unset, 345 * mebi}) {
		t.Errorf("app recommended %+v %+v", app.RecommendedRequests, app.RecommendedLimits)
	}

	proxy := web.Containers[0]
	if proxy.Usage != (Resources{1, Unset}) || proxy.RecommendedRequests != (Resources{MinCPU, Unset}) {
		t.Errorf("proxy usage %+v recommended %+v", proxy.Usage, proxy.RecommendedRequests)
	}

	db := report.Workload("shop", "StatefulSet", "db").Containers[0]
	if db.Usage != (Resources{1500, 4 * gibi}) {
		t.Errorf("db usage %+v", db.Usage)
	}
}

func TestCollectPrometheusError(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"status":"error","errorType":"bad_data","error":"parse error"}`))
	}))
	t.Cleanup(srv.Close)

	kube := fake.NewClientset(cluster()...)

	_, err := Collect(t.Context(), Clients{Kube: kube}, &Options{Prometheus: &HTTPQuerier{URL: srv.URL}, History: time.Hour, CPUPercentile: 95})
	if err == nil || !strings.Contains(err.Error(), "bad_data: parse error") {
		t.Fatalf("error %v", err)
	}
}

func TestCollectPrometheusEmpty(t *testing.T) {
	t.Parallel()
	prom := fakePrometheus(t, nil, nil)
	kube := fake.NewClientset(cluster()...)

	_, err := Collect(t.Context(), Clients{Kube: kube}, &Options{Prometheus: &HTTPQuerier{URL: prom.URL}, History: 7 * 24 * time.Hour, CPUPercentile: 90})
	if err == nil || !strings.Contains(err.Error(), "cAdvisor") {
		t.Fatalf("error %v", err)
	}
}

func TestCollectPrometheusEmptyNamespace(t *testing.T) {
	t.Parallel()

	prom := fakePrometheus(t, nil, nil)
	kube := fake.NewClientset(cluster()...)

	report, err := Collect(t.Context(), Clients{Kube: kube}, &Options{
		Namespaces: []string{"ops"},
		Prometheus: &HTTPQuerier{URL: prom.URL}, History: 7 * 24 * time.Hour, CPUPercentile: 90,
	})
	if err != nil {
		t.Fatal(err)
	}

	if report.Source != SourcePrometheus || len(report.Warnings) != 1 || !strings.Contains(report.Warnings[0], "of the namespaces ops") {
		t.Errorf("source %s, warnings %v", report.Source, report.Warnings)
	}
}

func TestIsPrometheusError(t *testing.T) {
	t.Parallel()

	for body, want := range map[string]bool{
		`{"status":"error","errorType":"bad_data","error":"parse error"}`:                                               true,
		`{"kind":"Status","apiVersion":"v1","status":"Failure","message":"services \"p:web\" is forbidden","code":403}`: false,
		`no endpoints available for service "p"`:                                                                        false,
		``:                                                                                                              false,
	} {
		if got := isPrometheusError([]byte(body)); got != want {
			t.Errorf("isPrometheusError(%s) = %v, want %v", body, got, want)
		}
	}
}

func TestCollectMetricsServer(t *testing.T) {
	t.Parallel()

	kube := fake.NewClientset(cluster()...)
	// The tracker of the fake clientset does not find PodMetrics objects
	// (resource "pods" vs "podmetricses"): answer the list with a reactor.
	metrics := metricsfake.NewSimpleClientset()
	metrics.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, &metricsv1beta1.PodMetricsList{Items: []metricsv1beta1.PodMetrics{{
			Namespace: "shop", Name: "db-0",
			Containers: []metricsv1beta1.ContainerMetrics{{Name: "postgres", Usage: resources("250m", "1Gi")}},
		}}}, nil
	})

	report, err := Collect(t.Context(), Clients{Kube: kube, Metrics: metrics}, &Options{DiscoverPrometheus: true})
	if err != nil {
		t.Fatal(err)
	}

	if report.Source != SourceMetricsServer {
		t.Fatalf("source %q, warnings %v", report.Source, report.Warnings)
	}

	db := report.Workload("shop", "StatefulSet", "db").Containers[0]
	if db.Usage != (Resources{250, gibi}) || db.RecommendedRequests != UnsetResources {
		t.Errorf("db usage %+v recommended %+v", db.Usage, db.RecommendedRequests)
	}
}

func TestDiscoverPrometheus(t *testing.T) {
	t.Parallel()

	kube := fake.NewClientset(
		&corev1.Service{
			Namespace: "other", Name: "prometheus-server", Labels: map[string]string{"app": "prometheus", "component": "server"},
			Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80}}},
		},
		&corev1.Service{
			Namespace: "monitoring", Name: "kps-prometheus", Labels: map[string]string{"app": "kube-prometheus-stack-prometheus"},
			Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "reloader-web", Port: 8080}, {Name: "http-web", Port: 9090}}},
		},
	)

	q, err := DiscoverPrometheus(context.Background(), kube)
	if err != nil {
		t.Fatal(err)
	}

	if q == nil || q.String() != "service monitoring/kps-prometheus:http-web (API server proxy)" {
		t.Fatalf("found %v", q)
	}

	none, err := DiscoverPrometheus(t.Context(), fake.NewClientset())
	if err != nil || none != nil {
		t.Fatalf("empty cluster: %v %v", none, err)
	}
}

func TestParseServiceProxy(t *testing.T) {
	t.Parallel()

	q, err := ParseServiceProxy(nil, "monitoring/vm:8428")
	if err != nil || q.Namespace != "monitoring" || q.Service != "vm" || q.Port != "8428" {
		t.Errorf("%+v %v", q, err)
	}

	for _, s := range []string{"vm:8428", "monitoring/vm", "/vm:1", "monitoring/:1", "monitoring/vm:"} {
		_, err := ParseServiceProxy(nil, s)
		if err == nil {
			t.Errorf("%q: no error", s)
		}
	}
}

func TestOwnerOfByName(t *testing.T) {
	t.Parallel()

	inv := &inventory{workloads: map[key]*Workload{}, podOwner: map[string]key{}}
	for _, k := range []key{
		{"ns", kindDeployment, "web"},
		{"ns", kindDaemonSet, "web-1"},
		{"ns", kindStatefulSet, "db"},
		{"ns", kindCronJob, "backup"},
	} {
		inv.workloads[k] = &Workload{Namespace: k.namespace, Kind: k.kind, Name: k.name}
	}

	matchers := inv.podNameMatchers()
	for pod, want := range map[string]string{
		"web-6d4cf56db6-x7k2p":   "Deployment/web",
		"web-migrate-x7k2p":      "",
		"web-1-x7k2p":            "DaemonSet/web-1",
		"db-12":                  "StatefulSet/db",
		"backup-29000000-b5d2m":  "CronJob/backup",
		"db-x":                   "",
		"webby-6d4cf56db6-x7k2p": "",
	} {
		k, ok := inv.ownerOf("ns", pod, matchers)

		got := ""
		if ok {
			got = k.kind + "/" + k.name
		}

		if got != want {
			t.Errorf("%s: owner %q, want %q", pod, got, want)
		}
	}
}

func TestSubqueryStep(t *testing.T) {
	t.Parallel()

	for history, want := range map[time.Duration]time.Duration{
		10 * time.Minute:    15 * time.Second,
		24 * time.Hour:      86 * time.Second,
		14 * 24 * time.Hour: 5 * time.Minute,
	} {
		if got := subqueryStep(history); got != want {
			t.Errorf("subqueryStep(%v) = %v, want %v", history, got, want)
		}
	}
}

func TestQueries(t *testing.T) {
	t.Parallel()

	got := CPUQuery([]string{"a", "b"}, 14*24*time.Hour, 95)

	want := `max by (namespace, pod, container) (quantile_over_time(0.95, rate(container_cpu_usage_seconds_total{container!="", container!="POD", namespace=~"a|b"}[5m])[1209600s:300s]))`
	if got != want {
		t.Errorf("CPUQuery:\n%s\nwant\n%s", got, want)
	}

	got = MemoryQuery(nil, time.Hour)

	want = `max by (namespace, pod, container) (max_over_time(container_memory_working_set_bytes{container!="", container!="POD"}[3600s]))`
	if got != want {
		t.Errorf("MemoryQuery:\n%s\nwant\n%s", got, want)
	}
}
