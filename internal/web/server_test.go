package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/guettli/kuberes/internal/scan"
)

func testReport() *scan.Report {
	unset := scan.UnsetResources

	return &scan.Report{
		Context: "kind-test", Source: scan.SourcePrometheus, SourceDetail: "http://prom:9090",
		History: 14 * 24 * time.Hour, CPUPercentile: 95, MemoryBuffer: 15,
		ScannedAt: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC),
		Warnings:  []string{"something odd"},
		Workloads: []scan.Workload{
			{
				Namespace: "ops", Kind: "Pod", Name: "debug", Pods: []string{"debug"},
				Containers: []scan.Container{{Name: "main", Requests: unset, Limits: unset, Usage: unset, RecommendedRequests: unset, RecommendedLimits: unset}},
			},
			{
				Namespace: "shop", Kind: "Deployment", Name: "web", Pods: []string{"web-1-a", "web-1-b"},
				Containers: []scan.Container{{
					Name:                "app",
					Requests:            scan.Resources{CPU: 500, Memory: 512 << 20},
					Limits:              scan.Resources{CPU: 1000, Memory: 1 << 30},
					Usage:               scan.Resources{CPU: 120, Memory: 600 << 20},
					RecommendedRequests: scan.Resources{CPU: 120, Memory: 690 << 20},
					RecommendedLimits:   scan.Resources{CPU: scan.Unset, Memory: 690 << 20},
				}},
			},
		},
	}
}

func newTestServer(t *testing.T, scanFn ScanFunc) *httptest.Server {
	t.Helper()

	s, err := New(scanFn)
	if err != nil {
		t.Fatal(err)
	}

	_ = s.Refresh(t.Context())
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	return srv
}

func get(t *testing.T, srv *httptest.Server, path string) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}

	return resp.StatusCode, string(body)
}

func TestPages(t *testing.T) {
	t.Parallel()

	srv := newTestServer(t, func(context.Context) (*scan.Report, error) { return testReport(), nil })
	for _, tc := range []struct {
		path string
		code int
		want []string
	}{
		{"/", 200, []string{"kind-test", "http://prom:9090", "history 14d", "something odd", `href="/ns/shop"`, "240m", "1380Mi"}},
		{"/ns/shop", 200, []string{`href="/ns/shop/Deployment/web"`, "b-over", "b-under"}},
		{"/ns/ops", 200, []string{"Pod/debug", "b-missing"}},
		{"/ns/nope", 404, []string{"namespace nope is not in the report"}},
		{"/ns/shop/Deployment/web", 200, []string{
			"kubectl -n shop set resources deployment/web -c app --requests=cpu=120m,memory=690Mi --limits=memory=690Mi",
			"CPU limit of 1", "web-1-b",
		}},
		{"/ns/ops/Pod/debug", 200, []string{"debug"}},
		{"/ns/shop/Deployment/nope", 404, []string{"Deployment/nope in namespace shop"}},
		{"/containers?sort=cpu", 200, []string{"&#43;760m", "Saving ↓"}},
		{"/containers?sort=mem", 200, []string{"-356Mi"}},
		{"/report.json", 200, []string{`"cpuPercentile": 95`}},
	} {
		code, body := get(t, srv, tc.path)
		if code != tc.code {
			t.Errorf("%s: status %d, want %d", tc.path, code, tc.code)
		}

		for _, w := range tc.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: no %q in\n%s", tc.path, w, body)
			}
		}
	}
}

func TestScanError(t *testing.T) {
	t.Parallel()

	fail := false
	srv := newTestServer(t, func(context.Context) (*scan.Report, error) {
		if fail {
			return nil, errors.New("cluster gone")
		}

		return testReport(), nil
	})
	fail = true
	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	for back, want := range map[string]string{"/ns/shop": "/ns/shop", "//evil.example": "/", "https://evil.example/": "/"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/refresh",
			strings.NewReader(url.Values{"back": {back}}.Encode()))
		if err != nil {
			t.Fatal(err)
		}

		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}

		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != want {
			t.Errorf("back %q: %d %q, want %q", back, resp.StatusCode, resp.Header.Get("Location"), want)
		}
	}

	code, body := get(t, srv, "/")
	if code != 200 || !strings.Contains(body, "showing the previous one: cluster gone") {
		t.Errorf("after failed rescan: %d\n%s", code, body)
	}
}

func TestNoReport(t *testing.T) {
	t.Parallel()
	srv := newTestServer(t, func(context.Context) (*scan.Report, error) { return nil, errors.New("no kubeconfig") })

	code, body := get(t, srv, "/")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "no kubeconfig") {
		t.Errorf("%d\n%s", code, body)
	}
}
