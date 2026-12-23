package clustering

import (
	"context"
	"fmt"
	"html/template"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/feeds"
)

const (
	// Link posts with own text in this range are listed so the limit between
	// a link post and a column can be tuned.
	sourceReportLinkMin = 100
	sourceReportLinkMax = 200
	// sourceReportTextWords is how much of each article the report quotes.
	sourceReportTextWords = 400
)

// SourceReportSummary counts what a source group report lists.
type SourceReportSummary struct {
	Clusters   int
	Merged     int
	NearMisses int
	LinkPosts  int
}

type sourceReportArticle struct {
	ID        int64
	Title     string
	Feed      string
	Byline    string
	URL       string
	Published string
	OwnWords  int
	PostWords int
	Text      string
}

type sourceReportPair struct {
	ClusterID    int64
	Copy         sourceReportArticle
	Original     sourceReportArticle
	CopyIn       string
	OriginalIn   string
	Condition    string
	SameGroup    bool
	overlapOrder float64
}

type sourceReport struct {
	Generated  string
	Days       int
	Summary    SourceReportSummary
	Merged     []sourceReportPair
	NearMisses []sourceReportPair
	LinkPosts  []sourceReportPair
}

var sourceConditionText = map[string]string{
	sourceConditionSimilarLength: "similar length",
	sourceConditionLaterCopy:     "published later",
	sourceConditionSharedName:    "shared byline",
	sourceConditionOutletCredit:  "byline credits the other outlet",
	sourceConditionLowOverlap:    "not enough shared text",
	sourceConditionNoneMet:       "shared text, but much shorter, not later, and no shared byline",
}

// WriteSourceReport writes an HTML page of the article pairs the grouping rule
// merges and nearly merges among clusters published since the cutoff. It
// groups the articles afresh and changes nothing in the database.
func WriteSourceReport(ctx context.Context, d *db.DB, days int, now time.Time, w io.Writer) (SourceReportSummary, error) {
	report := sourceReport{Generated: now.UTC().Format("2006-01-02 15:04 UTC"), Days: days}
	clusterIDs, err := recentClusterIDs(ctx, d, now.AddDate(0, 0, -days))
	if err != nil {
		return SourceReportSummary{}, err
	}
	report.Summary.Clusters = len(clusterIDs)
	for _, clusterID := range clusterIDs {
		articles, _, err := loadSourceArticles(ctx, d, clusterID)
		if err != nil {
			return SourceReportSummary{}, err
		}
		report.addCluster(clusterID, articles)
	}
	// Closest calls first, since those are the ones worth checking.
	slices.SortStableFunc(report.Merged, func(a, b sourceReportPair) int {
		return compareFloat(a.overlapOrder, b.overlapOrder)
	})
	slices.SortStableFunc(report.NearMisses, func(a, b sourceReportPair) int {
		return compareFloat(b.overlapOrder, a.overlapOrder)
	})
	report.Summary.Merged = len(report.Merged)
	report.Summary.NearMisses = len(report.NearMisses)
	report.Summary.LinkPosts = len(report.LinkPosts)
	if err := sourceReportTemplate.Execute(w, report); err != nil {
		return SourceReportSummary{}, fmt.Errorf("write source report: %w", err)
	}
	return report.Summary, nil
}

func (r *sourceReport) addCluster(clusterID int64, articles []sourceArticle) {
	grouping := groupSources(articles)
	entry := func(c, o int, copyIn, originalIn float64, condition string) sourceReportPair {
		return sourceReportPair{
			ClusterID:    clusterID,
			Copy:         reportArticle(articles[c], grouping.texts[c]),
			Original:     reportArticle(articles[o], grouping.texts[o]),
			CopyIn:       fmt.Sprintf("%.2f", copyIn),
			OriginalIn:   fmt.Sprintf("%.2f", originalIn),
			Condition:    sourceConditionText[condition],
			SameGroup:    grouping.assignments[c].groupID == grouping.assignments[o].groupID,
			overlapOrder: max(copyIn, originalIn),
		}
	}
	for _, pair := range grouping.pairs {
		if (!pair.merged && !pair.nearMiss) || sameSourceAnyway(articles, pair) {
			continue
		}
		copyIn, originalIn := pair.secondInFirst, pair.firstInSecond
		if pair.copy == pair.first {
			copyIn, originalIn = originalIn, copyIn
		}
		row := entry(pair.copy, pair.original, copyIn, originalIn, pair.condition)
		if pair.merged {
			r.Merged = append(r.Merged, row)
		} else {
			r.NearMisses = append(r.NearMisses, row)
		}
	}
	for i := range articles {
		if grouping.texts[i].postWords < sourceReportLinkMin {
			continue
		}
		if target := sourceLinkTarget(articles, grouping.texts, i, sourceReportLinkMax+1); target >= 0 {
			r.LinkPosts = append(r.LinkPosts, entry(i, target, 0, 0, ""))
		}
	}
}

func reportArticle(article sourceArticle, text sourceText) sourceReportArticle {
	words := strings.Fields(feeds.PlainTextWithoutQuotes(sourceBodyHTML(article)))
	shown := strings.Join(words[:min(len(words), sourceReportTextWords)], " ")
	if len(words) > sourceReportTextWords {
		shown += " ..."
	}
	return sourceReportArticle{
		ID:        article.id,
		Title:     article.title,
		Feed:      article.feedTitle,
		Byline:    article.author,
		URL:       feeds.SafeHTTPURL(article.url),
		Published: article.publishedAt.UTC().Format("2006-01-02 15:04"),
		OwnWords:  text.ownWords,
		PostWords: text.postWords,
		Text:      shown,
	}
}

func compareFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func recentClusterIDs(ctx context.Context, d *db.DB, since time.Time) ([]int64, error) {
	rows, err := d.Query(ctx, `
		SELECT id FROM story_clusters
		WHERE last_published_at >= ?
		ORDER BY last_published_at DESC, id DESC`, db.FormatTime(since))
	if err != nil {
		return nil, fmt.Errorf("list recent clusters: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan recent cluster: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read recent clusters: %w", err)
	}
	return ids, nil
}

var sourceReportTemplate = template.Must(template.New("source-groups").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Source group report</title>
<style>
:root { color-scheme: light dark; }
body { font: 15px/1.5 system-ui, sans-serif; margin: 2rem auto; max-width: 1200px; padding: 0 1rem; }
.pair { border: 1px solid #8886; border-radius: 8px; margin: 1rem 0; padding: 1rem; }
.sides { display: grid; gap: 1.5rem; grid-template-columns: 1fr 1fr; }
.sides > div { min-width: 0; overflow-wrap: anywhere; }
.text { max-height: 16rem; overflow: auto; }
.meta { opacity: .75; }
h3 { margin: 0 0 .25rem; }
@media (max-width: 700px) { .sides { grid-template-columns: 1fr; } }
</style>
</head>
<body>
<h1>Source group report</h1>
<p>{{.Generated}}. {{.Summary.Clusters}} stories from the last {{.Days}} days: {{.Summary.Merged}} merged pairs, {{.Summary.NearMisses}} near misses, {{.Summary.LinkPosts}} link posts near the word limit.</p>
<p>Word counts and text leave out quotations. "Overlap" is the share of an article's three-word runs that also appear in the other one.</p>
<h2>Merged as the same text</h2>
{{range .Merged}}{{template "pair" .}}{{else}}<p>None.</p>{{end}}
<h2>Near misses, kept separate by the text test</h2>
{{range .NearMisses}}{{template "pair" .}}{{else}}<p>None.</p>{{end}}
<h2>Link posts near the word limit</h2>
{{range .LinkPosts}}{{template "link" .}}{{else}}<p>None.</p>{{end}}
</body>
</html>
{{define "side"}}<div>
<h3>{{if .URL}}<a href="{{.URL}}" rel="noreferrer">{{.Title}}</a>{{else}}{{.Title}}{{end}}</h3>
<p class="meta">{{.Feed}}{{if .Byline}} · {{.Byline}}{{end}} · {{.Published}} · {{.OwnWords}} words · article {{.ID}}</p>
<p class="text">{{.Text}}</p>
</div>{{end}}
{{define "pair"}}<section class="pair">
<p><strong>{{.Condition}}</strong> · overlap {{.CopyIn}} left in right, {{.OriginalIn}} right in left · story {{.ClusterID}}{{if .SameGroup}} · same group{{else}} · separate groups{{end}}</p>
<div class="sides">{{template "side" .Copy}}{{template "side" .Original}}</div>
</section>{{end}}
{{define "link"}}<section class="pair">
<p><strong>{{.Copy.PostWords}} words of its own</strong> · story {{.ClusterID}}{{if .SameGroup}} · same group{{else}} · separate groups{{end}}</p>
<div class="sides">{{template "side" .Copy}}{{template "side" .Original}}</div>
</section>{{end}}
`))
