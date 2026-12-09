// Package httpapi exposes the store as a small JSON API and serves the
// dashboard that consumes it.
//
// Routing uses only net/http: since Go 1.22 ServeMux supports "GET /api/logs"
// style patterns and r.PathValue, so a framework buys nothing here. Swap in
// chi if you later want a middleware stack (auth, rate limit, OTel).
package httpapi

import (
	"compress/gzip"
	"encoding/csv"
	"encoding/json"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"adbc-project/logview/internal/store"
)

// Server holds dependencies for the handlers.
type Server struct {
	st     *store.Store
	assets fs.FS
	mux    *http.ServeMux
}

// New wires up routes. assets is the embedded dashboard (index.html, app.js, …).
func New(st *store.Store, assets fs.FS) *Server {
	s := &Server{st: st, assets: assets, mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/summary", s.handleSummary)
	s.mux.HandleFunc("GET /api/timeline", s.handleTimeline)
	s.mux.HandleFunc("GET /api/templates", s.handleTemplates)
	s.mux.HandleFunc("GET /api/sessions", s.handleSessions)
	s.mux.HandleFunc("GET /api/logs", s.handleLogs)
	s.mux.HandleFunc("GET /api/metrics", s.handleMetrics)
	s.mux.HandleFunc("GET /api/export", s.handleExport)
	s.mux.HandleFunc("GET /", s.handleStatic)
	return s
}

// Handler returns the instrumented, compressed HTTP handler.
func (s *Server) Handler() http.Handler {
	return logRequests(gzipResponse(recoverPanics(s.mux)))
}

// ---------------------------------------------------------------------------
// handlers
// ---------------------------------------------------------------------------

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"database": s.st.Path(),
		"levels":   s.st.Levels(),
		"time":     time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleSummary(w http.ResponseWriter, r *http.Request) {
	sum, err := s.st.Summary(store.ParseFilter(r.URL.Query()))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sum)
}

func (s *Server) handleTimeline(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	bucket := int64(0)
	if v := q.Get("bucket"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			writeErrCode(w, http.StatusBadRequest, "bucket must be a number of milliseconds (0 = auto)")
			return
		}
		bucket = n
	}
	tl, err := s.st.Timeline(store.ParseFilter(q), bucket)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tl)
}

func (s *Server) handleTemplates(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 25
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = min(n, 500)
		}
	}
	// level=error is a friendly alias for the numeric levels.
	f := store.ParseFilter(q)
	if len(f.Levels) == 0 {
		if alias := q.Get("severity"); alias != "" {
			f.Levels = s.levelsBySeverity(alias)
		}
	}
	ts, err := s.st.Templates(f, limit)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": ts, "limit": limit})
}

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	list, err := s.st.Sessions(store.ParseFilter(r.URL.Query()))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset, asc := 200, 0, false
	if v := q.Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	if v := q.Get("offset"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			offset = n
		}
	}
	asc = strings.EqualFold(q.Get("order"), "asc")
	page, err := s.st.Logs(store.ParseFilter(q), limit, offset, asc)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	m, err := s.st.Metrics(store.ParseFilter(r.URL.Query()), 0)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

// handleExport streams the filtered rows as CSV or NDJSON for pandas/jq.
func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	format := strings.ToLower(q.Get("format"))
	if format != "ndjson" {
		format = "csv"
	}
	if format != "csv" && format != "ndjson" {
		writeErrCode(w, http.StatusBadRequest, `format must be "csv" or "ndjson"`)
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="robo-logs.`+format+`"`)

	const page = 1000
	for offset := 0; ; offset += page {
		rows, err := s.st.Logs(store.ParseFilter(q), page, offset, true)
		if err != nil {
			if offset == 0 {
				writeErr(w, err)
				return
			}
			log.Printf("export stopped at offset %d: %v", offset, err)
			return
		}
		if format == "ndjson" {
			w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
			enc := json.NewEncoder(w)
			for _, row := range rows.Rows {
				_ = enc.Encode(row)
			}
		} else {
			w.Header().Set("Content-Type", "text/csv; charset=utf-8")
			cw := csv.NewWriter(w)
			if offset == 0 {
				_ = cw.Write([]string{"id", "wall_ms", "wall_utc", "mono_ns", "level", "level_name",
					"component", "session_id", "device_id", "template", "message", "fields", "pushed"})
			}
			for _, row := range rows.Rows {
				_ = cw.Write([]string{
					strconv.FormatInt(row.ID, 10),
					strconv.FormatInt(row.WallMs, 10),
					time.UnixMilli(row.WallMs).UTC().Format(time.RFC3339),
					strconv.FormatInt(row.MonoNs, 10),
					strconv.Itoa(row.Level), row.LevelName, row.Component,
					row.SessionID, row.DeviceID, row.Template, row.Message, row.Fields,
					strconv.FormatBool(row.Pushed),
				})
			}
			cw.Flush()
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if len(rows.Rows) < page || offset+page >= rows.Total {
			return
		}
	}
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeErrCode(w, http.StatusNotFound, "no such endpoint")
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	f, err := s.assets.Open(name)
	if err != nil {
		// Single page app: unknown non-API paths fall back to index.html.
		name = "index.html"
		f, err = s.assets.Open(name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	seek, ok := f.(io.ReadSeeker)
	if !ok {
		http.Error(w, "asset is not seekable", http.StatusInternalServerError)
		return
	}
	// The vendored ECharts build is ~1 MB; hash-free filenames mean we can
	// cache it for a day but must always revalidate index.html.
	if strings.HasPrefix(name, "vendor/") {
		w.Header().Set("Cache-Control", "public, max-age=86400")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, name, info.ModTime(), seek)
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func (s *Server) levelsBySeverity(name string) []int {
	name = strings.ToLower(strings.TrimSpace(name))
	var out []int
	for l := range s.st.Levels() {
		n := strings.ToLower(s.st.Levels().Name(l))
		switch name {
		case "error":
			if n == "error" || n == "fatal" || n == "critical" {
				out = append(out, l)
			}
		case "warn", "warning":
			if n == "warn" || n == "warning" {
				out = append(out, l)
			}
		case "info":
			if n == "info" || n == "debug" || n == "trace" {
				out = append(out, l)
			}
		default:
			if n == name {
				out = append(out, l)
			}
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		log.Printf("json encode: %v", err)
	}
}

func writeErr(w http.ResponseWriter, err error) {
	log.Printf("query error: %v", err)
	writeErrCode(w, http.StatusInternalServerError, "database query failed: "+err.Error())
}

func writeErrCode(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg, "status": code})
}

func recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("panic handling %s: %v", r.URL.Path, rec)
				writeErrCode(w, http.StatusInternalServerError, "internal error")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// logRequests prints one structured line per request. Replace with slog or
// OTel middleware when the service grows.
func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		if strings.HasPrefix(r.URL.Path, "/api/") {
			log.Printf("%s %s %s -> %d in %s", clientIP(r), r.Method, r.URL.RequestURI(),
				rec.status, time.Since(start).Round(time.Millisecond))
		}
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func clientIP(r *http.Request) string {
	if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
		return strings.TrimSpace(strings.Split(fwd, ",")[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// gzipResponse compresses text payloads; the binary blob of ECharts benefits
// enormously and the JSON aggregates compress to ~10 %.
func gzipResponse(next http.Handler) http.Handler {
	var pool = sync.Pool{New: func() any { return gzip.NewWriter(nil) }}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		gz := pool.Get().(*gzip.Writer)
		defer pool.Put(gz)
		gz.Reset(w)
		rec := &gzipResponseWriter{ResponseWriter: w, gz: gz}
		next.ServeHTTP(rec, r)
		_ = gz.Close()
	})
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gz      *gzip.Writer
	skip    bool
	status  int
	decided bool
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	g.status = code
	g.decide(code)
}

// decide runs the content negotiation at most once. net/http implies
// WriteHeader(200) on the first Write, so a handler that never calls
// WriteHeader itself — the streaming CSV export — must not end up sending
// gzipped bytes without the matching Content-Encoding header.
func (g *gzipResponseWriter) decide(code int) {
	if g.decided {
		return
	}
	g.decided = true
	if code == http.StatusOK && compressible(g.Header().Get("Content-Type")) {
		g.Header().Set("Content-Encoding", "gzip")
		g.Header().Del("Content-Length")
		g.Header().Add("Vary", "Accept-Encoding")
	} else {
		g.skip = true
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	g.decide(200) // no-op once WriteHeader has been called
	if g.skip {
		return g.ResponseWriter.Write(p)
	}
	return g.gz.Write(p)
}

func (g *gzipResponseWriter) Flush() {
	if !g.skip {
		_ = g.gz.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func compressible(ct string) bool {
	ct = strings.ToLower(ct)
	for _, kind := range []string{"application/json", "text/", "javascript", "image/svg", "application/xml"} {
		if strings.Contains(ct, kind) {
			return true
		}
	}
	return false
}
