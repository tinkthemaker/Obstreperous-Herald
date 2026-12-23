package feeds

import (
	"strings"
	"testing"

	"golang.org/x/net/html"
)

type testAnchor struct {
	attrs map[string]string
}

func findTestAnchors(t *testing.T, fragment string) []testAnchor {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(fragment))
	if err != nil {
		t.Fatalf("parse sanitized HTML: %v", err)
	}
	var anchors []testAnchor
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			attrs := make(map[string]string, len(n.Attr))
			for _, attr := range n.Attr {
				attrs[attr.Key] = attr.Val
			}
			anchors = append(anchors, testAnchor{attrs: attrs})
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return anchors
}

func assertRelTokens(t *testing.T, rel string, want ...string) {
	t.Helper()
	got := make(map[string]bool)
	for _, token := range strings.Fields(rel) {
		got[strings.ToLower(token)] = true
	}
	for _, token := range want {
		if !got[token] {
			t.Errorf("rel=%q is missing token %q", rel, token)
		}
	}
}

func TestSanitizeHTMLStripsXSSAndPreservesReadingMarkup(t *testing.T) {
	raw := `<script>alert(1)</script>
<iframe src="evil"></iframe>
<img src="x" onerror="alert(1)">
<a href="javascript:alert(1)">unsafe link text</a>
<p>Hello

   world &amp; friends</p>
<h2>Heading</h2>
<blockquote>Quote</blockquote>
<pre><code>code sample</code></pre>
<img src="https://example.com/pic.png" alt="pic">
<a href="https://example.com/story">story link</a>`

	clean, plain := SanitizeHTML(raw)

	for _, unwanted := range []string{"<script", "</script", "<iframe", "onerror", "javascript:", "alert(1)"} {
		if strings.Contains(strings.ToLower(clean), strings.ToLower(unwanted)) {
			t.Errorf("clean HTML still contains %q: %s", unwanted, clean)
		}
	}

	for _, wanted := range []string{
		"<p>",
		"<h2>",
		"<blockquote>",
		"<pre>",
		"<code>",
		`src="https://example.com/pic.png"`,
		`alt="pic"`,
	} {
		if !strings.Contains(clean, wanted) {
			t.Errorf("clean HTML is missing reading markup %q: %s", wanted, clean)
		}
	}

	if !strings.Contains(plain, "unsafe link text") {
		t.Errorf("plain text lost anchor text: %q", plain)
	}
	if !strings.Contains(plain, "Hello world & friends") {
		t.Errorf("plain text did not collapse whitespace and unescape entities: %q", plain)
	}
	if strings.Contains(plain, "<") {
		t.Errorf("plain text still contains tag syntax: %q", plain)
	}

	anchors := findTestAnchors(t, clean)
	var storyAnchor *testAnchor
	for i := range anchors {
		if anchors[i].attrs["href"] == "https://example.com/story" {
			storyAnchor = &anchors[i]
			break
		}
	}
	if storyAnchor == nil {
		t.Fatalf("external story link did not survive sanitizing: %s", clean)
	}
	if got := storyAnchor.attrs["target"]; got != "_blank" {
		t.Errorf("external link target = %q, want %q", got, "_blank")
	}
	assertRelTokens(t, storyAnchor.attrs["rel"], "nofollow", "noopener", "noreferrer")
}

func TestSanitizeHTMLKeepsImgButDropsEventHandlers(t *testing.T) {
	clean, _ := SanitizeHTML(`<img src="x" onerror="alert(1)">`)
	if !strings.Contains(clean, "<img") {
		t.Errorf("img element was dropped: %q", clean)
	}
	if strings.Contains(strings.ToLower(clean), "onerror") {
		t.Errorf("event handler attribute survived: %q", clean)
	}
}

func TestSanitizeHTMLMergesRelTokensOnAbsoluteLinks(t *testing.T) {
	clean, _ := SanitizeHTML(`<a href="https://example.com/external" rel="ugc sponsored">external</a><a href="/local">local</a>`)

	anchors := findTestAnchors(t, clean)
	var external, local *testAnchor
	for i := range anchors {
		switch anchors[i].attrs["href"] {
		case "https://example.com/external":
			external = &anchors[i]
		case "/local":
			local = &anchors[i]
		}
	}
	if external == nil {
		t.Fatalf("external anchor missing: %s", clean)
	}
	if got := external.attrs["target"]; got != "_blank" {
		t.Errorf("external target = %q, want %q", got, "_blank")
	}
	assertRelTokens(t, external.attrs["rel"], "ugc", "sponsored", "nofollow", "noopener", "noreferrer")

	if local == nil {
		t.Fatalf("relative anchor missing: %s", clean)
	}
	if got := local.attrs["target"]; got == "_blank" {
		t.Errorf("relative link got target=%q, want none", got)
	}
}

func TestSanitizeHTMLPlainTextCollapsesWhitespace(t *testing.T) {
	_, plain := SanitizeHTML("<p>Hello\n\n   world &amp; friends</p>")
	if plain != "Hello world & friends" {
		t.Errorf("plain text = %q, want %q", plain, "Hello world & friends")
	}
	if strings.Contains(plain, "<") {
		t.Errorf("plain text still contains tag syntax: %q", plain)
	}
}

func TestSanitizeHTMLEmptyInput(t *testing.T) {
	clean, plain := SanitizeHTML("")
	if clean != "" {
		t.Errorf("clean HTML = %q, want empty", clean)
	}
	if plain != "" {
		t.Errorf("plain text = %q, want empty", plain)
	}
}

func TestSanitizeHTMLPreservesFigureAndFigcaption(t *testing.T) {
	raw := `<figure><img src="https://example.com/chart.png" alt="chart"><figcaption>Monthly output of <em>Nixie tubes</em></figcaption></figure>`

	clean, plain := SanitizeHTML(raw)

	for _, wanted := range []string{"<figure>", "<figcaption>", `src="https://example.com/chart.png"`, "Monthly output of"} {
		if !strings.Contains(clean, wanted) {
			t.Errorf("clean HTML is missing figure markup %q: %s", wanted, clean)
		}
	}
	if !strings.Contains(plain, "Monthly output of Nixie tubes") {
		t.Errorf("plain text lost figure caption: %q", plain)
	}
}

func TestSanitizeHTMLStripsDangerousElementsAndSchemes(t *testing.T) {
	raw := `<style>body { background: red }</style>
<object data="https://example.com/plugin"></object>
<embed src="https://example.com/plugin">
<form action="https://example.com/post"><input name="q"><button>Send</button></form>
<div onclick="alert(1)">clickable</div>
<a href="vbscript:msgbox(1)">vbscript link</a>
<a href="data:text/html,<script>alert(1)</script>">data link</a>
<a href="https://example.com/allowed">allowed link</a>`

	clean, plain := SanitizeHTML(raw)

	for _, unwanted := range []string{"<style", "<object", "<embed", "<form", "<input", "<button", "onclick", "vbscript:", "data:text/html", "javascript:"} {
		if strings.Contains(strings.ToLower(clean), strings.ToLower(unwanted)) {
			t.Errorf("clean HTML still contains %q: %s", unwanted, clean)
		}
	}
	for _, wanted := range []string{"clickable", "vbscript link", "data link", "allowed link"} {
		if !strings.Contains(plain, wanted) {
			t.Errorf("plain text lost %q: %q", wanted, plain)
		}
	}
	if !strings.Contains(clean, `href="https://example.com/allowed"`) {
		t.Errorf("safe link was dropped: %s", clean)
	}
}

func TestPlainTextWithoutQuotes(t *testing.T) {
	for in, want := range map[string]string{
		"<p>Mine &amp; yours</p><blockquote><p>Theirs</p><blockquote>Older</blockquote></blockquote><p>Mine again</p>": "Mine & yours Mine again",
		"<p>She said <q>no <em>way</em></q> twice.</p>":                                                                "She said twice.",
		"<blockquote>All quoted</blockquote>":                                                                          "",
		"Plain text":                                                                                                   "Plain text",
		"":                                                                                                             "",
	} {
		if got := PlainTextWithoutQuotes(in); got != want {
			t.Errorf("PlainTextWithoutQuotes(%q) = %q, want %q", in, got, want)
		}
	}
}
