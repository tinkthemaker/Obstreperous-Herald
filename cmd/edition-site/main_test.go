package main

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
)

const guide = "# Setup\n\n## Install\n\n```sh\necho '<feed> & more'\n```\n\n<script>bad()</script>\n\n[bad](javascript:alert(1))\n\n## Install\n\n### Details\n"

func put(t *testing.T, path, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0644); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) (root, out string) {
	t.Helper()
	root = t.TempDir()
	for name, value := range map[string]string{
		"site/templates/layout.html": `{{define "layout"}}<title>{{.Title}}</title><p>{{.Description}}</p><a href="{{.Root}}llms.txt">Agent</a>{{template "content" .}}{{end}}`,
		"site/templates/home.html":   `{{define "content"}}Home page{{end}}`,
		"site/templates/setup.html":  `{{define "content"}}{{range .Sections}}<a href="#{{.ID}}">{{.Text}}</a>{{end}}{{.Guide}}{{end}}`,
		"docs/setup.md":              guide, "llms.txt": "Agent instructions\r\n",
		"site/static/css/style.css": "body {}", ".env": "private", "docs/notes.md": "private", "docs/media/edition-private.png": "private", "docs/media/edition-promo.mp4": "unused",
	} {
		put(t, filepath.Join(root, name), value)
	}
	for _, name := range []string{"edition-front-page.png", "edition-desktop.png", "edition-mobile.png", "edition-manage-feeds.png", "edition-custom-topics.png", "edition-reader-open.png", "edition-saved.png"} {
		put(t, filepath.Join(root, "docs/media", name), name)
	}
	return root, filepath.Join(root, "site/dist")
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBuildSite(t *testing.T) {
	root, out := fixture(t)
	if err := build(root, out); err != nil {
		t.Fatal(err)
	}
	wantFiles := map[string]string{
		"index.html": "", "setup/index.html": "", "docs/setup.md": guide, "llms.txt": "Agent instructions\r\n", "assets/css/style.css": "body {}",
		"media/edition-front-page.png": "edition-front-page.png", "media/edition-desktop.png": "edition-desktop.png", "media/edition-mobile.png": "edition-mobile.png", "media/edition-manage-feeds.png": "edition-manage-feeds.png", "media/edition-custom-topics.png": "edition-custom-topics.png", "media/edition-reader-open.png": "edition-reader-open.png",
		"media/edition-saved.png": "edition-saved.png",
	}
	var got, want []string
	for name, value := range wantFiles {
		want = append(want, name)
		if value != "" && read(t, filepath.Join(out, name)) != value {
			t.Errorf("%s: wrong file contents", name)
		}
	}
	err := fs.WalkDir(os.DirFS(out), ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			got = append(got, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("published %v, want %v", got, want)
	}
	for path, parts := range map[string][]string{
		"index.html":       {"Home page", `href="./llms.txt"`, "<title>Edition | Calm briefings from your RSS feeds</title>"},
		"setup/index.html": {`href="../llms.txt"`, "<title>Setup guide | Edition</title>", `<a href="#install">Install</a>`, `<a href="#install-1">Install</a>`, `<h2 id="install">Install</h2>`, `<h2 id="install-1">Install</h2>`, `&lt;feed&gt; &amp; more`},
	} {
		html := read(t, filepath.Join(out, path))
		for _, part := range parts {
			if !strings.Contains(html, part) {
				t.Errorf("%s missing %q: %s", path, part, html)
			}
		}
		for _, part := range []string{"javascript:", "<script>", `href="#details"`, "<p></p>"} {
			if strings.Contains(html, part) {
				t.Errorf("%s contains unexpected %q", path, part)
			}
		}
	}
	put(t, filepath.Join(root, "docs/setup.md"), "## Updated guide\n")
	if err := os.Remove(filepath.Join(root, "site/static/css/style.css")); err != nil {
		t.Fatal(err)
	}
	if err := build(root, out); err != nil {
		t.Fatal(err)
	}
	if html := read(t, filepath.Join(out, "setup/index.html")); !strings.Contains(html, `<h2 id="updated-guide">Updated guide</h2>`) || strings.Contains(html, "<h2 id=\"install\">") {
		t.Fatalf("stale HTML: %s", html)
	}
	if read(t, filepath.Join(out, "docs/setup.md")) != "## Updated guide\n" {
		t.Fatal("stale Markdown")
	}
	if _, err := os.Stat(filepath.Join(out, "assets/css/style.css")); !os.IsNotExist(err) {
		t.Fatalf("stale public asset: %v", err)
	}
}

func TestMissingInput(t *testing.T) {
	for _, path := range []string{"docs/setup.md", "llms.txt", "site/templates/layout.html", "site/templates/home.html", "site/templates/setup.html", "docs/media/edition-front-page.png", "docs/media/edition-reader-open.png", "site/static"} {
		t.Run(path, func(t *testing.T) {
			root, out := fixture(t)
			if err := os.RemoveAll(filepath.Join(root, path)); err != nil {
				t.Fatal(err)
			}
			if err := build(root, out); err == nil || !strings.Contains(err.Error(), filepath.Base(path)) {
				t.Fatalf("missing %s: %v", path, err)
			}
		})
	}
}

func TestStaticSymlinkIsNotPublished(t *testing.T) {
	root, out := fixture(t)
	if err := os.Symlink(filepath.Join(root, ".env"), filepath.Join(root, "site/static/config")); err != nil {
		const privilegeNotHeld = syscall.Errno(1314)
		if runtime.GOOS == "windows" && errors.Is(err, privilegeNotHeld) {
			t.Skip("creating symlinks needs Developer Mode or administrator rights on Windows")
		}
		t.Fatal(err)
	}
	if err := build(root, out); err == nil {
		t.Fatal("expected error for non-regular asset")
	}
}

func TestCustomOutput(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "edition-site")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if output, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("building command: %s: %v", output, err)
	}
	root, _ := fixture(t)
	out := t.TempDir()
	cmd := exec.Command(bin, "-out", out)
	cmd.Dir = root
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building site: %s: %v", output, err)
	}
	if read(t, filepath.Join(out, "docs/setup.md")) != guide {
		t.Fatal("missing guide from custom output")
	}
	put(t, filepath.Join(out, "keep"), "keep")
	if err := build(root, out); err == nil || read(t, filepath.Join(out, "keep")) != "keep" {
		t.Fatal("nonempty custom output must be preserved")
	}
}

func TestOutputCannotBeInsidePublicAssets(t *testing.T) {
	root, _ := fixture(t)
	out := filepath.Join(root, "site/static")
	if err := build(root, out); err == nil || !strings.Contains(err.Error(), "inside public assets") {
		t.Fatalf("unsafe output: %v", err)
	}
}
