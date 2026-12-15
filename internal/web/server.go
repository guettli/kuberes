// Package web serves a report as HTML pages: the namespaces, the workloads
// of a namespace, the containers of a workload, and all containers.
package web

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/guettli/kuberes/internal/output"
	"github.com/guettli/kuberes/internal/scan"
)

//go:embed templates/*.html
var templateFS embed.FS

// ScanFunc scans the cluster.
type ScanFunc func(ctx context.Context) (*scan.Report, error)

// Server serves the latest report and rescans on request.
type Server struct {
	// ctx of the scans of the Rescan button.
	ctx   context.Context //nolint:containedctx // lives as long as the server.
	scan  ScanFunc
	pages map[string]*template.Template

	mu      sync.RWMutex
	report  *scan.Report
	scanErr error

	// scanning is held during a scan; running tells the pages.
	scanning sync.Mutex
	running  atomic.Bool
}

// New returns a server without a report: call Refresh. Scans of the Rescan
// button run with ctx.
func New(ctx context.Context, scanFn ScanFunc) (*Server, error) {
	funcs := template.FuncMap{
		"cpu":     scan.FormatCPU,
		"mem":     scan.FormatMemory,
		"cpuDiff": func(v int64) string { return signed(v, scan.FormatCPU) },
		"memDiff": func(v int64) string { return signed(v, scan.FormatMemory) },
		"time":    func(t time.Time) string { return t.Format("2006-01-02 15:04:05 MST") },
		"days": func(d time.Duration) string {
			return fmt.Sprintf("%gd", d.Hours()/24)
		},
	}
	pages := map[string]*template.Template{}

	for _, name := range []string{"namespaces", "namespace", "workload", "containers", "error"} {
		t, err := template.New("").Funcs(funcs).ParseFS(templateFS, "templates/layout.html", "templates/"+name+".html")
		if err != nil {
			return nil, fmt.Errorf("parsing template %s: %w", name, err)
		}

		pages[name] = t
	}

	return &Server{ctx: ctx, scan: scanFn, pages: pages}, nil
}

func signed(v int64, format func(int64) string) string {
	switch {
	case v == scan.Unset:
		return "-"
	case v < 0:
		return "-" + format(-v)
	case v == 0:
		return "0"
	default:
		return "+" + format(v)
	}
}

// Refresh scans the cluster. On an error the server keeps the last report
// and shows the error.
func (s *Server) Refresh(ctx context.Context) error {
	s.scanning.Lock()
	defer s.scanning.Unlock()

	return s.doScan(ctx)
}

// Rescan starts a scan in the background, unless one is running.
func (s *Server) Rescan() {
	if !s.scanning.TryLock() {
		return
	}

	go func() {
		defer s.scanning.Unlock()

		err := s.doScan(s.ctx)
		if err != nil {
			slog.Error("scan failed", "error", err)
		}
	}()
}

// RefreshEvery rescans until the context is done.
func (s *Server) RefreshEvery(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.Rescan()
		}
	}
}

// Handler returns the routes of the server.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.withReport(s.namespaces))
	mux.HandleFunc("GET /ns/{namespace}", s.withReport(s.namespace))
	mux.HandleFunc("GET /ns/{namespace}/{kind}/{name}", s.withReport(s.workload))
	mux.HandleFunc("GET /containers", s.withReport(s.containers))
	mux.HandleFunc("GET /report.json", s.withReport(s.reportJSON))
	mux.HandleFunc("POST /refresh", s.refresh)

	return mux
}

// LocalhostOnly answers only requests for localhost or a loopback address,
// against DNS rebinding: a web site whose name resolves to 127.0.0.1 must
// not read the report. Use it if the server listens on a loopback address.
func LocalhostOnly(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host // no port
		}

		ip := net.ParseIP(strings.Trim(host, "[]"))
		if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
			http.Error(w, "kuberes serves only localhost, not "+r.Host, http.StatusMisdirectedRequest)

			return
		}

		h.ServeHTTP(w, r)
	})
}

func (s *Server) current() (*scan.Report, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.report, s.scanErr
}

// page is the data of every page.
type page struct {
	Report *scan.Report
	// ScanError of the last scan, the report is older.
	ScanError error
	// Scanning: a scan runs, the page reloads itself.
	Scanning bool
	// Path of the page, where the refresh button returns to.
	Path  string
	Title string
	Data  any
}

type handler func(w http.ResponseWriter, r *http.Request, p *page)

func (s *Server) withReport(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		report, err := s.current()
		if report == nil {
			if err == nil {
				err = fmt.Errorf("no scan yet")
			}

			title := "Scan failed"
			if s.running.Load() {
				title, err = "Scanning", nil
			}

			s.render(w, http.StatusServiceUnavailable, "error", &page{Path: r.URL.Path, Title: title, ScanError: err, Scanning: s.running.Load()})

			return
		}

		h(w, r, &page{Report: report, ScanError: err, Scanning: s.running.Load(), Path: r.URL.RequestURI()})
	}
}

func (s *Server) render(w http.ResponseWriter, code int, name string, p *page) {
	var buf strings.Builder

	err := s.pages[name].ExecuteTemplate(&buf, "layout", p)
	if err != nil {
		slog.Error("rendering page", "page", name, "error", err)
		http.Error(w, "rendering page: "+err.Error(), http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(buf.String()))
}

func (s *Server) notFound(w http.ResponseWriter, p *page, what string) {
	p.Title = "Not found"
	p.Data = what + " is not in the report"
	s.render(w, http.StatusNotFound, "error", p)
}

func (s *Server) namespaces(w http.ResponseWriter, _ *http.Request, p *page) {
	rows, all := namespaceRows(p.Report)
	p.Title = "Namespaces"
	p.Data = struct {
		Rows []namespaceRow
		All  namespaceRow
	}{rows, all}
	s.render(w, http.StatusOK, "namespaces", p)
}

func (s *Server) namespace(w http.ResponseWriter, r *http.Request, p *page) {
	ns := r.PathValue("namespace")

	rows := workloadRows(p.Report, ns)
	if len(rows) == 0 {
		s.notFound(w, p, "namespace "+ns)

		return
	}

	p.Title = "Namespace " + ns
	p.Data = struct {
		Namespace string
		Rows      []workloadRow
	}{ns, rows}
	s.render(w, http.StatusOK, "namespace", p)
}

func (s *Server) workload(w http.ResponseWriter, r *http.Request, p *page) {
	ns, kind, name := r.PathValue("namespace"), r.PathValue("kind"), r.PathValue("name")

	wl := p.Report.Workload(ns, kind, name)
	if wl == nil {
		s.notFound(w, p, kind+"/"+name+" in namespace "+ns)

		return
	}

	rows := make([]containerRow, 0, len(wl.Containers))
	for i := range wl.Containers {
		rows = append(rows, newContainerRow(wl, &wl.Containers[i]))
	}

	p.Title = wl.Ref()
	p.Data = struct {
		Workload *scan.Workload
		Rows     []containerRow
	}{wl, rows}
	s.render(w, http.StatusOK, "workload", p)
}

func (s *Server) containers(w http.ResponseWriter, r *http.Request, p *page) {
	sortBy := r.URL.Query().Get("sort")
	p.Title = "All containers"
	p.Data = struct {
		Sort string
		Rows []containerRow
	}{sortBy, containerRows(p.Report, sortBy)}
	s.render(w, http.StatusOK, "containers", p)
}

func (s *Server) reportJSON(w http.ResponseWriter, _ *http.Request, p *page) {
	w.Header().Set("Content-Type", "application/json")

	err := output.JSON(w, p.Report)
	if err != nil {
		slog.Error("writing report", "error", err)
	}
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	// Only a form of this server may start a scan, not one of another site
	// (CSRF). Browsers send Sec-Fetch-Site, older ones Origin.
	site := r.Header.Get("Sec-Fetch-Site")
	origin := r.Header.Get("Origin")

	if (site != "" && site != "same-origin" && site != "none") ||
		(site == "" && origin != "" && origin != "http://"+r.Host) {
		http.Error(w, "cross-site request", http.StatusForbidden)

		return
	}

	s.Rescan()
	http.Redirect(w, r, localPath(r.FormValue("back")), http.StatusSeeOther) //nolint:gosec // localPath allows only paths of this server.
}

// localPath returns back if it is a path of this server, else "/".
func localPath(back string) string {
	// url.Parse rejects control characters: a browser drops a tab, so
	// "/\t/evil.example" would become "//evil.example".
	u, err := url.Parse(back)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil ||
		!strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") || strings.Contains(back, `\`) {
		return "/"
	}

	return u.RequestURI()
}

// doScan scans; the caller holds s.scanning.
func (s *Server) doScan(ctx context.Context) error {
	s.running.Store(true)
	defer s.running.Store(false)

	report, err := s.scan(ctx)

	s.mu.Lock()
	defer s.mu.Unlock()

	s.scanErr = err
	if err == nil {
		s.report = report
	}

	return err
}
