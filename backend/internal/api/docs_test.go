package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func newDocsServer() *httptest.Server {
	mux := chi.NewRouter()
	docsRoutes(mux)
	return httptest.NewServer(mux)
}

func TestDocsRawArtifactsNoCacheAndETag(t *testing.T) {
	srv := newDocsServer()
	defer srv.Close()

	cases := []struct {
		path        string
		contentType string
		marker      string
	}{
		{"/api/docs/openapi.yaml", "application/yaml", "openapi: 3.1"},
		{"/api/docs/guide.md", "text/markdown; charset=utf-8", "# NATS Admin API Reference"},
	}
	for _, tc := range cases {
		resp, err := http.Get(srv.URL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status = %d, want 200", tc.path, resp.StatusCode)
		}
		if got := resp.Header.Get("Content-Type"); got != tc.contentType {
			t.Errorf("%s: Content-Type = %q, want %q", tc.path, got, tc.contentType)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
			t.Errorf("%s: Cache-Control = %q, want no-cache", tc.path, got)
		}
		etag := resp.Header.Get("ETag")
		if etag == "" || !strings.HasPrefix(etag, `"`) {
			t.Errorf("%s: ETag = %q, want quoted non-empty", tc.path, etag)
		}
		if !strings.Contains(string(body), tc.marker) {
			t.Errorf("%s: body missing marker %q", tc.path, tc.marker)
		}

		req, _ := http.NewRequest(http.MethodGet, srv.URL+tc.path, nil)
		req.Header.Set("If-None-Match", etag)
		r2, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("revalidate %s: %v", tc.path, err)
		}
		defer r2.Body.Close()
		if r2.StatusCode != http.StatusNotModified {
			t.Errorf("%s: If-None-Match revalidate = %d, want 304", tc.path, r2.StatusCode)
		}
	}
}

func TestDocsHTMLShells(t *testing.T) {
	srv := newDocsServer()
	defer srv.Close()

	cases := []struct {
		path   string
		marker string
	}{
		{"/api/docs", "redoc.standalone.js"},
		{"/api/docs/guide", "marked.min.js"},
	}
	for _, tc := range cases {
		resp, err := http.Get(srv.URL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s: status = %d, want 200", tc.path, resp.StatusCode)
		}
		if got := resp.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Errorf("%s: Content-Type = %q, want text/html", tc.path, got)
		}
		if !strings.Contains(string(body), tc.marker) {
			t.Errorf("%s: body missing %q", tc.path, tc.marker)
		}
	}
}

// redoc.standalone.js auto-inits <redoc> tags synchronously at evaluation
// time (querySelector, no DOMContentLoaded wait): the script tag must come
// AFTER the element, or the page renders blank below the header.
func TestDocsRedocScriptAfterElement(t *testing.T) {
	srv := newDocsServer()
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/docs")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	el := strings.Index(string(body), `<redoc spec-url=`)
	js := strings.Index(string(body), `redoc.standalone.js`)
	if el == -1 || js == -1 {
		t.Fatalf("page must contain <redoc> element and redoc.standalone.js script, got indexes el=%d js=%d", el, js)
	}
	if js < el {
		t.Errorf("redoc script (index %d) loads before <redoc> element (index %d): bundle exits silently, page renders blank — script must come after the element", js, el)
	}
}
