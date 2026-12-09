package httpapi

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"adbc-project/logview/internal/store"
	"adbc-project/logview/web"
)

func newTestServer(t *testing.T) http.Handler {
	t.Helper()
	st, err := store.Open(store.Options{
		Path:     filepath.Join("..", "..", "assets", "robo.db"),
		ReadOnly: true,
	})
	if err != nil {
		t.Skipf("sample database not available: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	assets, err := fs.Sub(web.Static, "static")
	if err != nil {
		t.Fatal(err)
	}
	return New(st, assets).Handler()
}

func get(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestEndpoints(t *testing.T) {
	h := newTestServer(t)

	cases := []struct {
		target string
		check  func(t *testing.T, body string)
	}{
		{"/api/health", func(t *testing.T, b string) {
			if !strings.Contains(b, `"status":"ok"`) {
				t.Errorf("health = %s", b)
			}
		}},
		{"/api/summary", func(t *testing.T, b string) {
			var s store.Summary
			if err := json.Unmarshal([]byte(b), &s); err != nil {
				t.Fatal(err)
			}
			if s.Total != 678 {
				t.Errorf("total = %d", s.Total)
			}
		}},
		{"/api/timeline?level=3", func(t *testing.T, b string) {
			var tl store.Timeline
			if err := json.Unmarshal([]byte(b), &tl); err != nil {
				t.Fatal(err)
			}
			var n int64
			for _, bk := range tl.Buckets {
				n += bk.Total
			}
			if n != 491 {
				t.Errorf("filtered timeline = %d events, want 491", n)
			}
		}},
		{"/api/templates?limit=5", func(t *testing.T, b string) {
			if !strings.Contains(b, "face detection failed") {
				t.Errorf("dominant error missing: %s", b)
			}
		}},
		{"/api/sessions", func(t *testing.T, b string) {
			var v struct {
				Sessions []store.SessionStat `json:"sessions"`
			}
			if err := json.Unmarshal([]byte(b), &v); err != nil {
				t.Fatal(err)
			}
			if len(v.Sessions) != 5 {
				t.Errorf("sessions = %d", len(v.Sessions))
			}
		}},
		{"/api/logs?limit=2&component=Main", func(t *testing.T, b string) {
			var p store.Page
			if err := json.Unmarshal([]byte(b), &p); err != nil {
				t.Fatal(err)
			}
			if len(p.Rows) != 2 || p.Total != 9 {
				t.Errorf("logs page = %d/%d, want 2 rows of 9", len(p.Rows), p.Total)
			}
		}},
		{"/api/metrics", func(t *testing.T, b string) {
			if !strings.Contains(b, `"temperature"`) {
				t.Errorf("metrics = %s", b)
			}
		}},
		{"/api/export?limit=1000&format=csv", func(t *testing.T, b string) {
			// CSV rows begin with the numeric id; the messages themselves contain
			// newlines, so a naive line count overshoots.
			if rows := len(regexp.MustCompile(`(?m)^\d+,`).FindAllString(b, -1)); rows != 678 {
				t.Errorf("csv exported %d rows, want 678", rows)
			}
		}},
		{"/", func(t *testing.T, b string) {
			if !strings.Contains(b, "<title>") {
				t.Errorf("index not served: %s", b)
			}
		}},
	}

	for _, c := range cases {
		rec := get(t, h, c.target)
		if rec.Code != http.StatusOK {
			t.Errorf("%s -> %d: %s", c.target, rec.Code, rec.Body.String())
			continue
		}
		c.check(t, rec.Body.String())
	}
}

func TestBadBucketIsBadRequest(t *testing.T) {
	h := newTestServer(t)
	if rec := get(t, h, "/api/timeline?bucket=abc"); rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}
}

func TestGzipOnJSON(t *testing.T) {
	h := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/summary", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Errorf("Content-Encoding = %q, want gzip", got)
	}
}

// TestUnknownAPIPath is the one case in the table above that must not be 200.
func TestUnknownAPIPath(t *testing.T) {
	h := newTestServer(t)
	rec := get(t, h, "/api/nope")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "no such endpoint") {
		t.Errorf("/api/nope = %d %s", rec.Code, rec.Body.String())
	}
}

// TestGzipOnStreamingCSV guards a subtle failure: the export handler never calls
// WriteHeader, so the gzip middleware has to decide on the first Write. Without
// it the browser downloads gzip bytes it cannot decode.
func TestGzipOnStreamingCSV(t *testing.T) {
	h := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/export?format=csv", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("body is not valid gzip: %v", err)
	}
	body, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if rows := len(regexp.MustCompile(`(?m)^\d+,`).FindAllString(string(body), -1)); rows != 678 {
		t.Errorf("gunzipped csv has %d rows, want 678", rows)
	}
}
