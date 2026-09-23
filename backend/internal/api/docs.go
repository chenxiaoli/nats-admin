package api

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"net/http"

	"github.com/go-chi/chi/v5"
)

//go:embed openapi.yaml
var openapiSpec []byte

//go:embed api.md
var apiGuide []byte

const redocPage = `<!DOCTYPE html>
<html>
<head>
  <title>NATS Admin API</title>
  <meta charset="utf-8"/>
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <script src="https://cdn.redoc.ly/redoc/latest/bundles/redoc.standalone.js"></script>
  <style>body{margin:0}.topbar{font-family:sans-serif;padding:10px 16px;background:#1a1a2e;color:#eee;font-size:14px}.topbar a{color:#7fb4ff}</style>
</head>
<body>
<div class="topbar">Narrative guide with semantics &amp; examples: <a href="/api/docs/guide">/api/docs/guide</a> &middot; Raw spec: <a href="/api/docs/openapi.yaml">/api/docs/openapi.yaml</a></div>
<redoc spec-url="/api/docs/openapi.yaml"></redoc>
</body>
</html>
`

const guidePage = `<!DOCTYPE html>
<html>
<head>
  <title>NATS Admin API Guide</title>
  <meta charset="utf-8"/>
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <script src="https://cdn.jsdelivr.net/npm/marked/marked.min.js"></script>
  <style>body{font-family:sans-serif;max-width:60rem;margin:0 auto;padding:1rem 1.4rem;line-height:1.55}pre{background:#f4f4f4;padding:.8rem;overflow-x:auto;border-radius:6px}code{background:#f4f4f4;padding:.1rem .3rem;border-radius:3px}pre code{padding:0}table{border-collapse:collapse}td,th{border:1px solid #ccc;padding:.35rem .6rem}img{max-width:100%}</style>
</head>
<body>
<div id="content">Loading…</div>
<script>
fetch('/api/docs/guide.md')
  .then(r => { if (!r.ok) throw new Error(r.status); return r.text(); })
  .then(md => { document.getElementById('content').innerHTML = marked.parse(md); })
  .catch(e => { document.getElementById('content').textContent = 'Failed to load guide: ' + e; });
</script>
</body>
</html>
`

// serveAsset serves an embedded doc artifact. no-cache (store, always
// revalidate) + ETag keeps redeployed binaries from being shadowed by
// heuristic browser/proxy caches, while letting unchanged content 304.
func serveAsset(w http.ResponseWriter, r *http.Request, contentType string, body []byte) {
	sum := sha256.Sum256(body)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(body)
}

// Docs routes are intentionally outside the auth middleware: neither the
// spec nor the guide contains secrets, and agents should be able to
// discover the API without credentials.
func docsRoutes(mux *chi.Mux) {
	mux.Get("/api/docs", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(redocPage))
	})
	mux.Get("/api/docs/openapi.yaml", func(w http.ResponseWriter, r *http.Request) {
		serveAsset(w, r, "application/yaml", openapiSpec)
	})
	mux.Get("/api/docs/guide", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(guidePage))
	})
	mux.Get("/api/docs/guide.md", func(w http.ResponseWriter, r *http.Request) {
		serveAsset(w, r, "text/markdown; charset=utf-8", apiGuide)
	})
}
