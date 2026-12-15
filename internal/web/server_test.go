package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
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

func newTestServer(t *testing.T, scanFn ScanFunc) (*Server, *httptest.Server) {
	t.Helper()

	s, err := New(t.Context(), scanFn)
	if err != nil {
		t.Fatal(err)
	}

	_ = s.Refresh(t.Context())
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	return s, srv
}

// waitForScan waits until no scan runs.
func waitForScan(s *Server) {
	s.scanning.Lock()
	s.scanning.Unlock() //nolint:staticcheck // only waits for the lock.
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

	_, srv := newTestServer(t, func(context.Context) (*scan.Report, error) { return testReport(), nil })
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

// post returns the status code and the Location header.
func post(t *testing.T, srv *httptest.Server, path string, form url.Values, header map[string]string) (int, string) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+path, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}

	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	for k, v := range header {
		req.Header.Set(k, v)
	}

	client := srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	return resp.StatusCode, resp.Header.Get("Location")
}

func TestScanError(t *testing.T) {
	t.Parallel()

	var fail atomic.Bool

	s, srv := newTestServer(t, func(context.Context) (*scan.Report, error) {
		if fail.Load() {
			return nil, errors.New("cluster gone")
		}

		return testReport(), nil
	})

	fail.Store(true)

	code, location := post(t, srv, "/refresh", url.Values{"back": {"/ns/shop"}}, nil)
	if code != http.StatusSeeOther || location != "/ns/shop" {
		t.Errorf("refresh: %d %q", code, location)
	}

	waitForScan(s)

	code, body := get(t, srv, "/")
	if code != 200 || !strings.Contains(body, "showing the previous one: cluster gone") {
		t.Errorf("after failed rescan: %d\n%s", code, body)
	}
}

func TestRefreshCrossSite(t *testing.T) {
	t.Parallel()

	_, srv := newTestServer(t, func(context.Context) (*scan.Report, error) { return testReport(), nil })
	host := strings.TrimPrefix(srv.URL, "http://")

	for _, tc := range []struct {
		header map[string]string
		code   int
	}{
		{nil, http.StatusSeeOther},
		{map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusSeeOther},
		{map[string]string{"Origin": "http://" + host}, http.StatusSeeOther},
		{map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{map[string]string{"Origin": "http://evil.example"}, http.StatusForbidden},
	} {
		code, _ := post(t, srv, "/refresh", nil, tc.header)
		if code != tc.code {
			t.Errorf("%v: %d, want %d", tc.header, code, tc.code)
		}
	}
}

func TestLocalPath(t *testing.T) {
	t.Parallel()

	for back, want := range map[string]string{
		"/ns/shop":              "/ns/shop",
		"/containers?sort=cpu":  "/containers?sort=cpu",
		"":                      "/",
		"//evil.example":        "/",
		"/\t/evil.example":      "/",
		"/\\evil.example":       "/",
		"https://evil.example/": "/",
		"evil.example":          "/",
	} {
		if got := localPath(back); got != want {
			t.Errorf("localPath(%q) = %q, want %q", back, got, want)
		}
	}
}

func TestLocalhostOnly(t *testing.T) {
	t.Parallel()

	h := LocalhostOnly(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))

	for host, want := range map[string]int{
		"127.0.0.1:8080":    http.StatusOK,
		"localhost:8080":    http.StatusOK,
		"[::1]:8080":        http.StatusOK,
		"localhost":         http.StatusOK,
		"evil.example":      http.StatusMisdirectedRequest,
		"evil.example:8080": http.StatusMisdirectedRequest,
		"10.0.0.1:8080":     http.StatusMisdirectedRequest,
	} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
		req.Host = host
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != want {
			t.Errorf("host %s: %d, want %d", host, rec.Code, want)
		}
	}
}

func TestScanningPage(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})

	s, err := New(t.Context(), func(context.Context) (*scan.Report, error) {
		<-release

		return testReport(), nil
	})
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	s.Rescan()

	code, body := get(t, srv, "/")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "Scanning the cluster") || !strings.Contains(body, `http-equiv="refresh"`) {
		t.Errorf("while scanning: %d\n%s", code, body)
	}

	close(release)
	waitForScan(s)

	code, body = get(t, srv, "/")
	if code != http.StatusOK || strings.Contains(body, "Scanning the cluster") {
		t.Errorf("after scan: %d\n%s", code, body)
	}
}

func TestNoReport(t *testing.T) {
	t.Parallel()
	_, srv := newTestServer(t, func(context.Context) (*scan.Report, error) { return nil, errors.New("no kubeconfig") })

	code, body := get(t, srv, "/")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "no kubeconfig") {
		t.Errorf("%d\n%s", code, body)
	}
}
