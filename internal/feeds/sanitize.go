// Package feeds ingests RSS, Atom, and JSON Feed content into Edition.
package feeds

import (
	"net/url"
	"strings"

	"github.com/microcosm-cc/bluemonday"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var sanitizePolicy = newSanitizePolicy()

func newSanitizePolicy() *bluemonday.Policy {
	policy := bluemonday.UGCPolicy()
	// Figure and figcaption are the standard captioned-image and code-figure
	// output of readability. Allow them explicitly so the reading markup
	// survives even if the upstream policy stops covering them.
	policy.AllowElements("figure", "figcaption")
	policy.AddTargetBlankToFullyQualifiedLinks(true)
	policy.RequireNoReferrerOnFullyQualifiedLinks(true)
	policy.RequireNoFollowOnFullyQualifiedLinks(true)
	// UGCPolicy allows rel only on area elements. Allow it on anchors so
	// publisher-provided tokens survive to be merged with ours below.
	policy.AllowAttrs("rel").Matching(bluemonday.SpaceSeparatedTokens).OnElements("a")
	return policy
}

// SanitizeHTML removes unsafe markup from raw feed content. It returns clean
// HTML and the document's text with whitespace collapsed into single spaces.
// Clean HTML keeps reading markup such as paragraphs, headings, quotes, code,
// and images. Absolute http(s) anchors get target="_blank" and the rel tokens
// nofollow, noopener, and noreferrer.
func SanitizeHTML(raw string) (cleanHTML string, plainText string) {
	clean := sanitizePolicy.Sanitize(raw)
	processed, err := postProcessLinks(clean)
	if err != nil {
		// Parsing failed after bluemonday's own tokenizer succeeded; keep the
		// sanitized markup and return the best text we can from it.
		return clean, plainTextFromHTML(clean)
	}
	return processed, plainTextFromHTML(processed)
}

// postProcessLinks reparses sanitized HTML as a fragment, hardens external
// anchors, and renders the fragment back without document wrappers.
func postProcessLinks(clean string) (string, error) {
	context := &html.Node{Type: html.ElementNode, Data: "body"}
	nodes, err := html.ParseFragment(strings.NewReader(clean), context)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for _, node := range nodes {
		secureExternalLinks(node)
		if err := html.Render(&out, node); err != nil {
			return "", err
		}
	}
	return out.String(), nil
}

func secureExternalLinks(node *html.Node) {
	if node.Type == html.ElementNode && node.Data == "a" && isExternalHTTPURL(attrValue(node, "href")) {
		setAttr(node, "target", "_blank")
		setAttr(node, "rel", mergeRelTokens(attrValue(node, "rel")))
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		secureExternalLinks(child)
	}
}

func isExternalHTTPURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || !parsed.IsAbs() || parsed.Host == "" {
		return false
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return true
	default:
		return false
	}
}

func mergeRelTokens(rel string) string {
	tokens := strings.Fields(rel)
	seen := make(map[string]bool, len(tokens)+3)
	for _, token := range tokens {
		seen[strings.ToLower(token)] = true
	}
	for _, required := range []string{"nofollow", "noopener", "noreferrer"} {
		if !seen[required] {
			tokens = append(tokens, required)
			seen[required] = true
		}
	}
	return strings.Join(tokens, " ")
}

func attrValue(node *html.Node, key string) string {
	for _, attr := range node.Attr {
		if attr.Key == key {
			return attr.Val
		}
	}
	return ""
}

func setAttr(node *html.Node, key, value string) {
	for i := range node.Attr {
		if node.Attr[i].Key == key {
			node.Attr[i].Val = value
			return
		}
	}
	node.Attr = append(node.Attr, html.Attribute{Key: key, Val: value})
}

// plainTextFromHTML collects text tokens with entities decoded, then collapses
// every whitespace run to one space and trims the result.
func plainTextFromHTML(fragment string) string {
	var text strings.Builder
	tokenizer := html.NewTokenizer(strings.NewReader(fragment))
	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			// ErrorToken also covers io.EOF; whatever was collected before it
			// is the best-effort text.
			return strings.Join(strings.Fields(text.String()), " ")
		case html.TextToken:
			text.Write(tokenizer.Text())
			text.WriteByte(' ')
		}
	}
}

// PlainTextWithoutQuotes returns the text of an HTML fragment with
// <blockquote> and <q> elements and everything inside them left out, so only
// the author's own words remain. Whitespace is collapsed into single spaces.
func PlainTextWithoutQuotes(fragment string) string {
	context := &html.Node{Type: html.ElementNode, Data: "body", DataAtom: atom.Body}
	nodes, err := html.ParseFragment(strings.NewReader(fragment), context)
	if err != nil {
		return ""
	}
	var text strings.Builder
	var walk func(node *html.Node)
	walk = func(node *html.Node) {
		switch node.Type {
		case html.TextNode:
			text.WriteString(node.Data)
			text.WriteByte(' ')
			return
		case html.ElementNode:
			switch node.DataAtom {
			case atom.Blockquote, atom.Q, atom.Script, atom.Style:
				return
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	for _, node := range nodes {
		walk(node)
	}
	return strings.Join(strings.Fields(text.String()), " ")
}
