package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	xhtml "golang.org/x/net/html"
)

// WriteJSON writes v as a JSON response with the given status code.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	payload, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(payload, '\n'))
}

// WriteError writes a JSON error envelope with the given status code.
func WriteError(w http.ResponseWriter, status int, message string) {
	WriteJSON(w, status, map[string]string{"error": message})
}

// receiveShare handles installed share targets whose service worker is not
// controlling the navigation yet. Do not reflect the form in HTTP headers:
// redirect response headers may also be recorded by a reverse proxy.
func receiveShare(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid share form", http.StatusBadRequest)
		return
	}
	params := url.Values{"share": {"1"}}
	for _, field := range []string{"url", "title", "text"} {
		if value := r.PostForm.Get(field); value != "" {
			params.Set(field, value)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, `<!doctype html><meta http-equiv="refresh" content="0;url=/#`+html.EscapeString(params.Encode())+`"><title>Opening Edition</title>`)
}

const swCSP = "default-src 'self'; script-src 'self'; connect-src 'self' http: https:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"

type spaCSP struct {
	indexCSP string
	swCSP    string
}

func buildSPACSP(spaFS fs.FS) spaCSP {
	var hashes []string
	if spaFS != nil {
		if indexHTML, err := fs.ReadFile(spaFS, "index.html"); err == nil {
			hashes = inlineScriptHashes(indexHTML)
		}
	}
	scriptSrc := "'self'"
	if len(hashes) > 0 {
		scriptSrc += " " + strings.Join(hashes, " ")
	}
	indexCSP := "default-src 'self'; script-src " + scriptSrc +
		"; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com" +
		"; font-src 'self' https://fonts.gstatic.com" +
		"; img-src 'self' http: https: data: blob:" +
		"; connect-src 'self' http: https:" +
		"; worker-src 'self'; manifest-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"
	return spaCSP{
		indexCSP: indexCSP,
		swCSP:    swCSP,
	}
}

// inlineScriptHashes extracts all inline (non-src) <script> element bodies
// from indexHTML and returns their CSP SHA-256 hash sources. Line endings are
// normalized to LF per HTML preprocessing rules; whitespace inside each script
// element is preserved verbatim.
func inlineScriptHashes(indexHTML []byte) []string {
	normalized := bytes.ReplaceAll(indexHTML, []byte("\r\n"), []byte("\n"))
	normalized = bytes.ReplaceAll(normalized, []byte("\r"), []byte("\n"))

	z := xhtml.NewTokenizer(bytes.NewReader(normalized))
	var (
		hashes   []string
		seen     = make(map[string]struct{})
		inScript bool
		buf      bytes.Buffer
	)
	for {
		switch z.Next() {
		case xhtml.ErrorToken:
			return hashes
		case xhtml.StartTagToken:
			name, hasAttr := z.TagName()
			if string(name) != "script" {
				continue
			}
			hasSrc := false
			for hasAttr {
				key, _, more := z.TagAttr()
				if string(key) == "src" {
					hasSrc = true
				}
				hasAttr = more
			}
			if !hasSrc {
				inScript = true
				buf.Reset()
			}
		case xhtml.TextToken:
			if inScript {
				buf.Write(z.Text())
			}
		case xhtml.EndTagToken:
			name, _ := z.TagName()
			if string(name) == "script" && inScript {
				inScript = false
				if buf.Len() > 0 {
					sum := sha256.Sum256(buf.Bytes())
					source := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
					if _, dup := seen[source]; !dup {
						seen[source] = struct{}{}
						hashes = append(hashes, source)
					}
				}
				buf.Reset()
			}
		}
	}
}

// SPAHandler serves the single-page app from spaFS. Requests for /api/ paths
// always get a JSON 404, existing files are served as-is, and missing paths
// without a file extension fall back to index.html so client-side routes work.
func SPAHandler(spaFS fs.FS) http.Handler {
	csp := buildSPACSP(spaFS)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "..") {
			http.NotFound(w, r)
			return
		}

		cleanPath := path.Clean("/" + r.URL.Path)
		if cleanPath == "/api" || strings.HasPrefix(cleanPath, "/api/") {
			WriteError(w, http.StatusNotFound, "not found")
			return
		}

		relPath := strings.TrimPrefix(cleanPath, "/")
		if relPath == "" {
			serveSPAFile(w, r, spaFS, "index.html", csp)
			return
		}

		if info, err := fs.Stat(spaFS, relPath); err == nil && !info.IsDir() {
			serveSPAFile(w, r, spaFS, relPath, csp)
			return
		}

		if path.Ext(relPath) == "" {
			serveSPAFile(w, r, spaFS, "index.html", csp)
			return
		}

		http.NotFound(w, r)
	})
}

// serveSPAFile serves a single file from spaFS with a content type derived
// from its extension and PWA-safe cache headers.
func serveSPAFile(w http.ResponseWriter, r *http.Request, spaFS fs.FS, name string, csp spaCSP) {
	payload, err := fs.ReadFile(spaFS, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	ext := path.Ext(name)
	switch ext {
	case ".webmanifest":
		w.Header().Set("Content-Type", "application/manifest+json")
	default:
		if contentType := mime.TypeByExtension(ext); contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
	}

	switch {
	case name == "sw.js" || name == "manifest.webmanifest" || name == "index.html" || name == "precache-manifest.json":
		w.Header().Set("Cache-Control", "no-cache")
	case strings.HasPrefix(name, "assets/"):
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}

	switch name {
	case "index.html":
		w.Header().Set("Content-Security-Policy", csp.indexCSP)
	case "sw.js":
		w.Header().Set("Content-Security-Policy", csp.swCSP)
	}

	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(payload))
}
