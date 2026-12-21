package api_test

import (
	"crypto/sha256"
	"encoding/base64"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/obra/edition/internal/api"
)

func TestSPAHandlerPWACacheAndContentHeaders(t *testing.T) {
	spa := api.SPAHandler(fstest.MapFS{
		"index.html":           &fstest.MapFile{Data: []byte("<!doctype html>")},
		"sw.js":                &fstest.MapFile{Data: []byte("self.addEventListener('fetch',()=>{});")},
		"manifest.webmanifest": &fstest.MapFile{Data: []byte(`{"name":"Edition"}`)},
		"assets/app-123.js":    &fstest.MapFile{Data: []byte("console.log('ok')")},
	})

	cases := []struct {
		path      string
		wantCache string
		wantType  string
	}{
		{path: "/", wantCache: "no-cache"},
		{path: "/sw.js", wantCache: "no-cache"},
		{path: "/manifest.webmanifest", wantCache: "no-cache", wantType: "application/manifest+json"},
		{path: "/assets/app-123.js", wantCache: "public, max-age=31536000, immutable"},
	}

	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			spa.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want 200", tc.path, rec.Code)
			}
			if got := rec.Header().Get("Cache-Control"); got != tc.wantCache {
				t.Errorf("GET %s Cache-Control = %q, want %q", tc.path, got, tc.wantCache)
			}
			if tc.wantType != "" {
				if got := rec.Header().Get("Content-Type"); got != tc.wantType {
					t.Errorf("GET %s Content-Type = %q, want %q", tc.path, got, tc.wantType)
				}
			}
		})
	}
}

func TestShareFormFallbackKeepsFieldsOutOfHTTPHeaders(t *testing.T) {
	router := api.NewRouter(api.RouterDeps{})
	form := url.Values{
		"url":   {"https://example.test/synthetic?x=1&y=2"},
		"title": {`Synthetic "title" <tag>`},
		"text":  {"Synthetic text"},
	}
	req := httptest.NewRequest(http.MethodPost, "/share", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" ||
		rec.Header().Get("Referrer-Policy") != "no-referrer" ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Location") != "" {
		t.Fatalf("unexpected share handoff: %d %v", rec.Code, rec.Header())
	}
	form.Set("share", "1")
	if !strings.Contains(html.UnescapeString(rec.Body.String()), `content="0;url=/#`+form.Encode()+`"`) {
		t.Fatal("handoff did not encode the expected form as a local fragment")
	}

	req = httptest.NewRequest(http.MethodPost, "/share", strings.NewReader("url="+strings.Repeat("a", 2<<20)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("oversized form returned %d", rec.Code)
	}
}

func cspDirectives(policy string) map[string]string {
	out := make(map[string]string)
	for _, part := range strings.Split(policy, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, value, _ := strings.Cut(part, " ")
		out[name] = value
	}
	return out
}

func sha256Source(body string) string {
	sum := sha256.Sum256([]byte(body))
	return "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
}

func TestSPAHandlerCSPHeadersAndInlineScriptHashes(t *testing.T) {
	const (
		syntheticInline = "\n  const ok = (1 < 2 && 3 > 2);\n  // keep trailing newline\n"
		externalScript  = "ignored()"
		wantSWCSP       = "default-src 'self'; script-src 'self'; connect-src 'self' http: https:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"
	)
	syntheticHash := sha256Source(syntheticInline)
	wantIndexCSP := "default-src 'self'; script-src 'self' " + syntheticHash +
		"; style-src 'self' 'unsafe-inline' https://fonts.googleapis.com" +
		"; font-src 'self' https://fonts.gstatic.com" +
		"; img-src 'self' http: https: data: blob:" +
		"; connect-src 'self' http: https:" +
		"; worker-src 'self'; manifest-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'"

	spa := api.SPAHandler(fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte(
			"<!doctype html><html><head>" +
				"<script>" + syntheticInline + "</script>" +
				"<script type=\"module\" src=\"/assets/app-123.js\">" + externalScript + "</script>" +
				"</head><body></body></html>",
		)},
		"sw.js":             &fstest.MapFile{Data: []byte("self.addEventListener('fetch',()=>{});")},
		"assets/app-123.js": &fstest.MapFile{Data: []byte("console.log('ok')")},
	})

	for _, tc := range []struct {
		path      string
		wantCSP   string
		wantCache string
	}{
		{path: "/", wantCSP: wantIndexCSP, wantCache: "no-cache"},
		{path: "/settings", wantCSP: wantIndexCSP, wantCache: "no-cache"},
		{path: "/saved", wantCSP: wantIndexCSP, wantCache: "no-cache"},
		{path: "/sw.js", wantCSP: wantSWCSP, wantCache: "no-cache"},
		{path: "/assets/app-123.js", wantCSP: "", wantCache: "public, max-age=31536000, immutable"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			spa.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want 200", tc.path, rec.Code)
			}
			if got := rec.Header().Get("Content-Security-Policy"); got != tc.wantCSP {
				t.Errorf("GET %s Content-Security-Policy = %q, want %q", tc.path, got, tc.wantCSP)
			}
			if got := rec.Header().Get("Cache-Control"); got != tc.wantCache {
				t.Errorf("GET %s Cache-Control = %q, want %q", tc.path, got, tc.wantCache)
			}
		})
	}

	t.Run("no inline scripts omits hash", func(t *testing.T) {
		noInline := api.SPAHandler(fstest.MapFS{
			"index.html": &fstest.MapFile{Data: []byte(`<!doctype html><script type="module" src="/src/main.tsx"></script>`)},
		})
		rec := httptest.NewRecorder()
		noInline.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		dirs := cspDirectives(rec.Header().Get("Content-Security-Policy"))
		if got := dirs["script-src"]; got != "'self'" {
			t.Errorf("script-src = %q, want %q", got, "'self'")
		}
	})

	t.Run("normalizes CRLF and deduplicates identical scripts", func(t *testing.T) {
		crlfBody := "\r\n  console.log('x')\r\n"
		lfHash := sha256Source("\n  console.log('x')\n")
		dup := api.SPAHandler(fstest.MapFS{
			"index.html": &fstest.MapFile{Data: []byte(
				"<!doctype html><script>" + crlfBody + "</script><script>\n  console.log('x')\n</script>",
			)},
		})
		rec := httptest.NewRecorder()
		dup.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		dirs := cspDirectives(rec.Header().Get("Content-Security-Policy"))
		if got, want := dirs["script-src"], "'self' "+lfHash; got != want {
			t.Errorf("script-src = %q, want %q", got, want)
		}
	})

	t.Run("real web/index.html theme script hash", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("..", "..", "web", "index.html"))
		if err != nil {
			t.Fatalf("read web/index.html: %v", err)
		}
		norm := strings.ReplaceAll(string(raw), "\r\n", "\n")
		norm = strings.ReplaceAll(norm, "\r", "\n")

		start := strings.Index(norm, "<script>")
		if start == -1 {
			t.Fatal("web/index.html missing inline <script>")
		}
		start += len("<script>")
		end := strings.Index(norm[start:], "</script>")
		if end == -1 {
			t.Fatal("web/index.html missing closing </script>")
		}
		themeBody := norm[start : start+end]
		wantHash := sha256Source(themeBody)

		spa := api.SPAHandler(fstest.MapFS{
			"index.html": &fstest.MapFile{Data: raw},
		})
		rec := httptest.NewRecorder()
		spa.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		policy := rec.Header().Get("Content-Security-Policy")
		dirs := cspDirectives(policy)

		wantScriptSrc := "'self' " + wantHash
		if got := dirs["script-src"]; got != wantScriptSrc {
			t.Errorf("script-src = %q, want %q", got, wantScriptSrc)
		}
		if strings.Contains(dirs["script-src"], "'unsafe-inline'") {
			t.Errorf("script-src must not contain 'unsafe-inline': %q", dirs["script-src"])
		}
		if dirs["object-src"] != "'none'" || dirs["base-uri"] != "'none'" || dirs["frame-ancestors"] != "'none'" {
			t.Errorf("missing hardened directives in %q", policy)
		}
		t.Logf("web/index.html CSP: %s", policy)
	})
}
