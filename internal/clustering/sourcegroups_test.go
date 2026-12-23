package clustering

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
)

var sourceTestTime = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

// sourceTestWords returns n words no other seed produces.
func sourceTestWords(seed string, n int) []string {
	words := make([]string, n)
	for i := range words {
		words[i] = fmt.Sprintf("%s%d", seed, i)
	}
	return words
}

func sourceTestText(seed string, n int) string {
	return strings.Join(sourceTestWords(seed, n), " ")
}

// sourceTestEdit replaces every nth word, as a light copy edit would.
func sourceTestEdit(text string, every int) string {
	words := strings.Fields(text)
	for i := every - 1; i < len(words); i += every {
		words[i] = fmt.Sprintf("edited%d", i)
	}
	return strings.Join(words, " ")
}

// sourceTestArticle builds an article from its own feed, published id hours
// after the base time. Its HTML is body wrapped in a paragraph.
func sourceTestArticle(id int64, body string) sourceArticle {
	html := "<p>" + body + "</p>"
	return sourceArticle{
		id: id, feedID: id, feedTitle: fmt.Sprintf("Feed %d", id),
		url:          fmt.Sprintf("https://feed%d.example.com/story/%d", id, id),
		canonicalURL: fmt.Sprintf("https://feed%d.example.com/story/%d", id, id),
		contentHTML:  html, contentText: body,
		publishedAt: sourceTestTime.Add(time.Duration(id) * time.Hour),
	}
}

func sourceTestGroups(articles ...sourceArticle) (map[int64]int64, map[int64]string, int) {
	grouping := groupSources(slices.Clone(articles))
	groups, reasons := map[int64]int64{}, map[int64]string{}
	for _, assignment := range grouping.assignments {
		groups[assignment.articleID] = assignment.groupID
		reasons[assignment.articleID] = assignment.reason
	}
	return groups, reasons, grouping.independent
}

func requireSourceGroups(t *testing.T, want map[int64]int64, articles ...sourceArticle) map[int64]string {
	t.Helper()
	groups, reasons, independent := sourceTestGroups(articles...)
	distinct := map[int64]struct{}{}
	for id, group := range want {
		if groups[id] != group {
			t.Errorf("article %d is in group %d, want %d (all: %v)", id, groups[id], group, groups)
		}
		distinct[group] = struct{}{}
		if (reasons[id] == "") != (id == group) {
			t.Errorf("article %d in group %d has reason %q", id, group, reasons[id])
		}
	}
	if independent != len(distinct) {
		t.Errorf("independent = %d, want %d", independent, len(distinct))
	}
	return reasons
}

func TestSourceGroupsReprints(t *testing.T) {
	original := sourceTestText("wire", 600)
	t.Run("exact copy", func(t *testing.T) {
		reasons := requireSourceGroups(t, map[int64]int64{1: 1, 2: 1},
			sourceTestArticle(1, original), sourceTestArticle(2, original))
		if reasons[2] != SourceReasonReprint {
			t.Errorf("reason = %q, want reprint", reasons[2])
		}
	})
	t.Run("lightly edited copy", func(t *testing.T) {
		requireSourceGroups(t, map[int64]int64{1: 1, 2: 1},
			sourceTestArticle(1, original), sourceTestArticle(2, sourceTestEdit(original, 15)))
	})
	t.Run("different case, punctuation and quote marks", func(t *testing.T) {
		requireSourceGroups(t, map[int64]int64{1: 1, 2: 1},
			sourceTestArticle(1, strings.Repeat("The company's chief won't say. ", 1)+original),
			sourceTestArticle(2, strings.Repeat("THE COMPANY’S CHIEF WON’T SAY ", 1)+original))
	})
	t.Run("truncated copy published later", func(t *testing.T) {
		requireSourceGroups(t, map[int64]int64{1: 1, 2: 1},
			sourceTestArticle(1, original), sourceTestArticle(2, sourceTestText("wire", 100)))
	})
	t.Run("copy under the minimum length", func(t *testing.T) {
		requireSourceGroups(t, map[int64]int64{1: 1, 2: 2},
			sourceTestArticle(1, original), sourceTestArticle(2, sourceTestText("wire", 59)))
	})
	t.Run("wire story quoted in full by a later analysis", func(t *testing.T) {
		requireSourceGroups(t, map[int64]int64{1: 1, 2: 2},
			sourceTestArticle(1, sourceTestText("wire", 200)),
			sourceTestArticle(2, sourceTestText("wire", 200)+" "+sourceTestText("analysis", 600)))
	})
	t.Run("extracted page is used when feed text is short", func(t *testing.T) {
		stub := sourceTestArticle(2, "Read the story.")
		stub.extractedHTML = "<p>" + original + "</p>"
		requireSourceGroups(t, map[int64]int64{1: 1, 2: 1}, sourceTestArticle(1, original), stub)
	})
	t.Run("chain", func(t *testing.T) {
		// B shares most of its text with each neighbor, who share little
		// with each other.
		a := sourceTestText("one", 300) + " " + sourceTestText("two", 200)
		b := sourceTestText("one", 300) + " " + sourceTestText("two", 200) + " " + sourceTestText("three", 300)
		c := sourceTestText("two", 200) + " " + sourceTestText("three", 300)
		if groups, _, _ := sourceTestGroups(sourceTestArticle(1, a), sourceTestArticle(3, c)); groups[3] != 3 {
			t.Fatalf("ends of the chain match directly, so this proves nothing: %v", groups)
		}
		requireSourceGroups(t, map[int64]int64{1: 1, 2: 1, 3: 1},
			sourceTestArticle(1, a), sourceTestArticle(2, b), sourceTestArticle(3, c))
	})
}

// Modeled on a Six Colors column that quotes a MacStories article at length:
// the reprint test merged them before quotations were removed.
func TestSourceGroupsIgnoreQuotedPassages(t *testing.T) {
	first := sourceTestArticle(1, sourceTestText("essay", 1400))
	first.author = "Essay Writer"
	column := func(open, end string) sourceArticle {
		words := sourceTestWords("essay", 980)
		var html, text strings.Builder
		for i := 0; i < 7; i++ {
			commentary := sourceTestText(fmt.Sprintf("comment%dx", i), 220)
			quote := strings.Join(words[i*140:(i+1)*140], " ")
			fmt.Fprintf(&html, "<p>%s</p>%s%s%s", commentary, open, quote, end)
			text.WriteString(commentary + " " + quote + " ")
		}
		article := sourceTestArticle(2, "")
		article.contentHTML, article.contentText = html.String(), text.String()
		article.author = "Column Writer"
		return article
	}
	for name, tags := range map[string][2]string{
		"blockquote":        {"<blockquote><p>", "</p></blockquote>"},
		"q":                 {"<p><q>", "</q></p>"},
		"nested blockquote": {"<blockquote><blockquote><p>", "</p></blockquote></blockquote>"},
	} {
		t.Run(name, func(t *testing.T) {
			requireSourceGroups(t, map[int64]int64{1: 1, 2: 2}, first, column(tags[0], tags[1]))
		})
	}
	t.Run("same text without quotation markup matches", func(t *testing.T) {
		requireSourceGroups(t, map[int64]int64{1: 1, 2: 1}, first, column("<p>", "</p>"))
	})
}

// Modeled on an Ars Technica excerpt whose full text Wired published later.
func TestSourceGroupsShortenedCopyPublishedFirst(t *testing.T) {
	pair := func(firstByline, firstFeed, secondByline string) []sourceArticle {
		excerpt := sourceTestArticle(1, sourceTestText("skimmer", 200))
		excerpt.author, excerpt.feedTitle = firstByline, firstFeed
		full := sourceTestArticle(2, sourceTestText("skimmer", 785))
		full.author, full.feedTitle = secondByline, "Wired"
		return []sourceArticle{excerpt, full}
	}
	const arsFeed = "Ars Technica - All content"
	for name, tc := range map[string]struct {
		articles []sourceArticle
		same     bool
	}{
		"shared name and outlet credit": {pair("Dan Writer", arsFeed, "Dan Writer, Ars Technica"), true},
		"shared name only":              {pair("By Dan Writer", "Some Feed", "dan writer and Ann Other"), true},
		"outlet credit only":            {pair("", arsFeed, "Ann Other for Ars Technica"), true},
		"unrelated bylines":             {pair("Dan Writer", arsFeed, "Ann Other"), false},
		"generic bylines":               {pair("Staff", "Some Feed", "Staff"), false},
		"generic multi-word bylines":    {pair("The Editors", "Some Feed", "the editors"), false},
		"short single name":             {pair("Dan", "Some Feed", "Dan"), false},
		"no bylines":                    {pair("", "Some Feed", ""), false},
	} {
		t.Run(name, func(t *testing.T) {
			want := map[int64]int64{1: 1, 2: 2}
			if tc.same {
				want[2] = 1
			}
			requireSourceGroups(t, want, tc.articles...)
		})
	}
	t.Run("same writer with two different stories", func(t *testing.T) {
		a, b := sourceTestArticle(1, sourceTestText("launch", 400)), sourceTestArticle(2, sourceTestText("review", 400))
		a.author, b.author = "Dan Writer", "Dan Writer"
		requireSourceGroups(t, map[int64]int64{1: 1, 2: 2}, a, b)
	})
}

func TestSourceGroupsLinkPosts(t *testing.T) {
	target := sourceTestArticle(1, sourceTestText("report", 500))
	other := sourceTestArticle(2, sourceTestText("scoop", 500))
	post := func(id int64, own int, links ...string) sourceArticle {
		article := sourceTestArticle(id, sourceTestText(fmt.Sprintf("post%dx", id), own))
		article.contentHTML += "<blockquote>" + sourceTestText("report", 200) + "</blockquote>"
		article.contentText += " " + sourceTestText("report", 200)
		article.linkedURLs = links
		return article
	}
	t.Run("short post joins its target", func(t *testing.T) {
		reasons := requireSourceGroups(t, map[int64]int64{1: 1, 3: 1}, target, post(3, 90, target.url))
		if reasons[3] != SourceReasonLinkPost {
			t.Errorf("reason = %q, want link_post", reasons[3])
		}
	})
	t.Run("long column stays independent", func(t *testing.T) {
		requireSourceGroups(t, map[int64]int64{1: 1, 3: 3}, target, post(3, 2000, target.url))
	})
	t.Run("target outside the cluster", func(t *testing.T) {
		requireSourceGroups(t, map[int64]int64{1: 1, 3: 3}, target, post(3, 90, "https://elsewhere.example.com/story/9"))
	})
	t.Run("home page link is not a target", func(t *testing.T) {
		home := target
		home.url, home.canonicalURL = "https://feed1.example.com/", "https://feed1.example.com/"
		requireSourceGroups(t, map[int64]int64{1: 1, 3: 3}, home, post(3, 90, "https://feed1.example.com/"))
	})
	t.Run("post linking to two reports does not join them", func(t *testing.T) {
		requireSourceGroups(t, map[int64]int64{1: 1, 2: 2, 3: 1}, target, other, post(3, 90, target.url, other.url))
	})
	t.Run("post hydrated with its target's page still reads as a link post", func(t *testing.T) {
		stub := post(3, 20, target.url)
		stub.contentText, stub.extractedHTML = "Short.", target.contentHTML
		reasons := requireSourceGroups(t, map[int64]int64{1: 1, 3: 1}, target, stub)
		if reasons[3] != SourceReasonLinkPost {
			t.Errorf("reason = %q, want link_post", reasons[3])
		}
	})
	t.Run("saved excerpt whose page cites the target", func(t *testing.T) {
		saved := post(3, 40, target.url)
		saved.saved = true
		requireSourceGroups(t, map[int64]int64{1: 1, 3: 3}, target, saved)
		saved.contentHTML += `<p><a href="` + target.url + `">Link</a></p>`
		requireSourceGroups(t, map[int64]int64{1: 1, 3: 1}, target, saved)
	})
	t.Run("posts linking to each other", func(t *testing.T) {
		a, b := post(3, 90), post(4, 90)
		a.linkedURLs, b.linkedURLs = []string{b.url}, []string{a.url}
		requireSourceGroups(t, map[int64]int64{3: 3, 4: 3}, a, b)
	})
	t.Run("post published before its target does not represent it", func(t *testing.T) {
		early := post(3, 90, target.url)
		early.publishedAt = target.publishedAt.Add(-time.Hour)
		requireSourceGroups(t, map[int64]int64{1: 1, 3: 1}, target, early)
	})
}

func TestSourceGroupsSharedURLAndFeed(t *testing.T) {
	report := func(id int64, seed string) sourceArticle {
		return sourceTestArticle(id, sourceTestText(seed, 300))
	}
	t.Run("same canonical URL", func(t *testing.T) {
		a, b := report(1, "alpha"), sourceTestArticle(2, "Discussion")
		b.canonicalURL = a.canonicalURL
		if reasons := requireSourceGroups(t, map[int64]int64{1: 1, 2: 1}, a, b); reasons[2] != SourceReasonCanonicalURL {
			t.Errorf("reason = %q, want canonical_url", reasons[2])
		}
	})
	t.Run("same home page URL is not a match", func(t *testing.T) {
		a, b := report(1, "alpha"), report(2, "beta")
		a.canonicalURL, b.canonicalURL = "https://example.com/", "https://example.com/"
		requireSourceGroups(t, map[int64]int64{1: 1, 2: 2}, a, b)
	})
	t.Run("same feed", func(t *testing.T) {
		a, b := report(1, "alpha"), report(2, "beta")
		b.feedID = a.feedID
		if reasons := requireSourceGroups(t, map[int64]int64{1: 1, 2: 1}, a, b); reasons[2] != SourceReasonSameFeed {
			t.Errorf("reason = %q, want same_feed", reasons[2])
		}
	})
	t.Run("one outlet with two reprinted stories is one source", func(t *testing.T) {
		a, b := report(1, "alpha"), report(2, "beta")
		b.feedID = a.feedID
		requireSourceGroups(t, map[int64]int64{1: 1, 2: 1, 3: 1, 4: 1},
			a, b, report(3, "alpha"), report(4, "beta"))
	})
	t.Run("aggregator does not join the outlets it carries", func(t *testing.T) {
		a, b, copyA, copyB := report(1, "alpha"), report(2, "beta"), report(3, "alpha"), report(4, "beta")
		copyA.feedID, copyB.feedID = 99, 99
		requireSourceGroups(t, map[int64]int64{1: 1, 2: 2, 3: 1, 4: 2}, a, b, copyA, copyB)
	})
}

func TestSourceGroupsSharedSocialFeed(t *testing.T) {
	article := func(id, feed int64, seed string) sourceArticle {
		a := sourceTestArticle(id, sourceTestText(seed, 300))
		a.feedID, a.sharedFeed = feed, feed == 99
		return a
	}
	// Two outlets' stories arrive first through one social link feed.
	viaA, viaB := article(1, 99, "alpha"), article(2, 99, "beta")
	a, b := article(3, 10, "alpha"), article(4, 11, "beta")
	a.canonicalURL, b.canonicalURL = viaA.canonicalURL, viaB.canonicalURL
	reasons := requireSourceGroups(t, map[int64]int64{1: 1, 2: 2, 3: 1, 4: 2}, viaA, viaB, a, b)
	if reasons[3] != SourceReasonCanonicalURL {
		t.Errorf("reason = %q, want canonical_url", reasons[3])
	}
	// The plain source count sees the social feed once, so its separate
	// articles add one source and a known copy still shows.
	reuters, copied := article(5, 12, "wire"), article(6, 13, "wire")
	if groups, _, count := sourceTestGroups(viaA, viaB, reuters, copied); count != 2 || groups[1] == groups[2] {
		t.Errorf("groups = %v with %d independent, want 2 and separate social articles", groups, count)
	}
	// Copies within the feed still match by text.
	groups, _, count := sourceTestGroups(viaA, article(2, 99, "alpha"))
	if groups[2] != 1 || count != 1 {
		t.Errorf("groups = %v with %d independent, want one group", groups, count)
	}
	// They have plain text but no HTML.
	textOnly := article(2, 99, "alpha")
	textOnly.contentHTML = ""
	requireSourceGroups(t, map[int64]int64{2: 2, 3: 2}, textOnly, article(3, 10, "alpha"))
}

// Edition stores the linked page as a short post's extracted text.
func TestSourceGroupsIgnoreTextOfLinkedPage(t *testing.T) {
	excerpt := func(id int64, links ...string) sourceArticle {
		article := sourceTestArticle(id, sourceTestText(fmt.Sprintf("outlet%dx", id), 30))
		article.extractedHTML = "<p>" + sourceTestText("pressrelease", 400) + "</p>"
		article.linkedURLs = links
		return article
	}
	const release = "https://regulator.example.gov/news/ruling-1"
	requireSourceGroups(t, map[int64]int64{1: 1, 2: 2}, excerpt(1, release), excerpt(2, release))
	requireSourceGroups(t, map[int64]int64{1: 1, 2: 1}, excerpt(1), excerpt(2))
}

func TestSourceGroupsDoNotDependOnOrder(t *testing.T) {
	wire := sourceTestText("wire", 400)
	link := sourceTestArticle(5, sourceTestText("note", 40))
	link.linkedURLs = []string{sourceTestArticle(4, "").url, sourceTestArticle(1, "").url}
	articles := []sourceArticle{
		sourceTestArticle(1, wire), sourceTestArticle(2, sourceTestEdit(wire, 20)),
		sourceTestArticle(3, sourceTestText("wire", 120)), sourceTestArticle(4, sourceTestText("own", 400)), link,
	}
	// Equal times fall back to the article ID.
	articles[1].publishedAt = articles[0].publishedAt
	want, _, wantCount := sourceTestGroups(articles...)
	if wantCount != 2 {
		t.Fatalf("independent = %d, want 2 (%v)", wantCount, want)
	}
	random := rand.New(rand.NewSource(1))
	for range 50 {
		random.Shuffle(len(articles), func(i, j int) { articles[i], articles[j] = articles[j], articles[i] })
		got, _, count := sourceTestGroups(articles...)
		if count != wantCount || fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("groups = %v (%d), want %v (%d)", got, count, want, wantCount)
		}
	}
}

func sourceTestStore(t *testing.T, d *db.DB, articles ...sourceArticle) (int64, []int64) {
	t.Helper()
	cluster := storyTestInsertCluster(t, d, "Story", len(articles), sourceTestTime, time.Now())
	ids := make([]int64, len(articles))
	for i, article := range articles {
		feed := storyTestFeed(t, d, article.feedTitle, fmt.Sprintf("https://feed%d.example.com/%d.xml", article.feedID, cluster))
		ids[i] = storyTestInsertArticle(t, d, storyTestArticleInput{
			FeedID: feed, Title: "Title", URL: article.url, CanonicalURL: article.canonicalURL,
			ContentText: article.contentText, PublishedAt: article.publishedAt,
		})
		if _, err := d.Exec(context.Background(), `UPDATE articles SET content_html = ?, author = ? WHERE id = ?`,
			article.contentHTML, article.author, ids[i]); err != nil {
			t.Fatal(err)
		}
		storyTestAttachClusterArticle(t, d, cluster, ids[i], 1)
	}
	return cluster, ids
}

func sourceTestCount(t *testing.T, d *db.DB, clusterID int64) (count *int, updatedAt string) {
	t.Helper()
	if err := d.QueryRow(context.Background(),
		`SELECT independent_source_count, updated_at FROM story_clusters WHERE id = ?`, clusterID).Scan(&count, &updatedAt); err != nil {
		t.Fatal(err)
	}
	return count, updatedAt
}

func requireSourceCount(t *testing.T, d *db.DB, clusterID int64, want int) {
	t.Helper()
	if got, _ := sourceTestCount(t, d, clusterID); got == nil || *got != want {
		t.Fatalf("independent_source_count = %v, want %d", got, want)
	}
}

func TestSourceGrouperStoresGroups(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	wire := sourceTestText("wire", 300)
	cluster, ids := sourceTestStore(t, d, sourceTestArticle(1, wire), sourceTestArticle(2, wire),
		sourceTestArticle(3, sourceTestText("own", 300)))
	if _, err := d.Exec(ctx, `UPDATE articles SET source_meta = '{"saved_via":"web"}' WHERE id = ?`, ids[2]); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := loadSourceArticles(ctx, d, cluster)
	if err != nil {
		t.Fatal(err)
	}
	for _, article := range loaded {
		if article.saved != (article.id == ids[2]) {
			t.Errorf("article %d saved = %v", article.id, article.saved)
		}
	}
	grouper := NewSourceGrouper(d)
	if err := grouper.RecomputeArticle(ctx, ids[1]); err != nil {
		t.Fatal(err)
	}
	requireSourceCount(t, d, cluster, 2)
	var group int64
	var reason string
	if err := d.QueryRow(ctx, `SELECT source_group_id, source_group_reason FROM story_cluster_articles WHERE article_id = ?`,
		ids[1]).Scan(&group, &reason); err != nil {
		t.Fatal(err)
	}
	if group != ids[0] || reason != SourceReasonReprint {
		t.Errorf("copy is in group %d (%s), want %d (reprint)", group, reason, ids[0])
	}

	// An unchanged result must not make every device sync the story again.
	_, before := sourceTestCount(t, d, cluster)
	if err := grouper.RecomputeCluster(ctx, cluster); err != nil {
		t.Fatal(err)
	}
	if _, after := sourceTestCount(t, d, cluster); after != before {
		t.Errorf("updated_at changed from %s to %s without a change", before, after)
	}

	// Removing the representative promotes the copy.
	if _, err := d.Exec(ctx, `DELETE FROM articles WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	if err := grouper.RecomputeCluster(ctx, cluster); err != nil {
		t.Fatal(err)
	}
	requireSourceCount(t, d, cluster, 2)
	if err := d.QueryRow(ctx, `SELECT source_group_id, COALESCE(source_group_reason, '') FROM story_cluster_articles WHERE article_id = ?`,
		ids[1]).Scan(&group, &reason); err != nil {
		t.Fatal(err)
	}
	if group != ids[1] || reason != "" {
		t.Errorf("promoted copy is in group %d (%q), want its own", group, reason)
	}

	if err := grouper.RecomputeArticle(ctx, 999999); err != nil {
		t.Errorf("unclustered article: %v", err)
	}
	if err := grouper.RecomputeCluster(ctx, 999999); err != nil {
		t.Errorf("missing cluster: %v", err)
	}
}

func TestSourcesUnchangedNoticesEditsAndMembers(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	cluster, ids := sourceTestStore(t, d, sourceTestArticle(1, "a"), sourceTestArticle(2, "b"))
	check := func(articles []sourceArticle, want bool) {
		t.Helper()
		tx, err := d.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if got, err := sourcesUnchanged(ctx, tx, cluster, articles); err != nil || got != want {
			t.Errorf("sourcesUnchanged = %v, %v, want %v", got, err, want)
		}
	}
	load := func() []sourceArticle {
		t.Helper()
		articles, _, err := loadSourceArticles(ctx, d, cluster)
		if err != nil {
			t.Fatal(err)
		}
		return articles
	}
	read := load()
	check(read, true)
	check(read[:1], false)
	if _, err := d.Exec(ctx, `UPDATE articles SET content_html = 'new', state_updated_at = '2030-01-01T00:00:00.000000000Z' WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	check(read, false)
	read = load()
	check(read, true)
	if _, err := d.Exec(ctx, `DELETE FROM articles WHERE id = ?`, ids[1]); err != nil {
		t.Fatal(err)
	}
	check(read, false)
}

func TestSourceGrouperSweep(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	wire := sourceTestText("wire", 300)
	missing, _ := sourceTestStore(t, d, sourceTestArticle(1, wire), sourceTestArticle(2, wire))
	stale, staleIDs := sourceTestStore(t, d, sourceTestArticle(3, wire), sourceTestArticle(4, sourceTestText("own", 300)))
	old, _ := sourceTestStore(t, d, sourceTestArticle(5, wire), sourceTestArticle(6, wire))
	if _, err := d.Exec(ctx, `UPDATE story_clusters SET last_published_at = ? WHERE id = ?`,
		db.FormatTime(time.Now().Add(-60*24*time.Hour)), old); err != nil {
		t.Fatal(err)
	}
	grouper := NewSourceGrouper(d)
	since := time.Now().Add(-SourceGroupWindow)
	if n, err := grouper.Sweep(ctx, since); err != nil || n != 2 {
		t.Fatalf("Sweep = %d, %v, want 2", n, err)
	}
	requireSourceCount(t, d, missing, 1)
	requireSourceCount(t, d, stale, 2)
	if count, _ := sourceTestCount(t, d, old); count != nil {
		t.Errorf("story outside the window got count %d", *count)
	}
	if n, err := grouper.Sweep(ctx, since); err != nil || n != 0 {
		t.Fatalf("second Sweep = %d, %v, want 0", n, err)
	}

	// The poller clears a member's group when its feed text changes.
	if _, err := d.Exec(ctx, `UPDATE articles SET content_html = ?, content_text = ? WHERE id = ?`, "<p>"+wire+"</p>", wire, staleIDs[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(ctx, `UPDATE story_cluster_articles SET source_group_id = NULL WHERE article_id = ?`, staleIDs[1]); err != nil {
		t.Fatal(err)
	}
	if n, err := grouper.Sweep(ctx, since); err != nil || n != 1 {
		t.Fatalf("Sweep after edit = %d, %v, want 1", n, err)
	}
	requireSourceCount(t, d, stale, 1)
}

func TestStoryClustererGroupsSourcesAndSurvivesFailure(t *testing.T) {
	ctx := context.Background()
	for _, broken := range []bool{false, true} {
		t.Run(fmt.Sprintf("broken=%v", broken), func(t *testing.T) {
			d := db.NewTestDB(t)
			wire := sourceTestText("wire", 300)
			var ids []int64
			for i := range 3 {
				feed := storyTestFeed(t, d, fmt.Sprintf("Feed %d", i), fmt.Sprintf("https://f%d.example.com/rss", i))
				id := storyTestInsertArticle(t, d, storyTestArticleInput{
					FeedID: feed, Title: "Wire", URL: fmt.Sprintf("https://f%d.example.com/story/1", i),
					ContentText: wire, PublishedAt: sourceTestTime.Add(time.Duration(i) * time.Hour),
				})
				if _, err := d.Exec(ctx, `UPDATE articles SET content_html = ? WHERE id = ?`, "<p>"+wire+"</p>", id); err != nil {
					t.Fatal(err)
				}
				storyTestInsertEmbedding(t, d, id, "m", storyTestUnitVector(4, 1))
				ids = append(ids, id)
			}
			if broken {
				// Fail only the write that stores a count.
				if _, err := d.Exec(ctx, `CREATE TRIGGER block_groups BEFORE UPDATE OF source_group_id ON story_cluster_articles
					BEGIN SELECT RAISE(ABORT, 'blocked'); END`); err != nil {
					t.Fatal(err)
				}
			}
			yes := map[string]float64{"cand_1": 0.9}
			enqueuer := &storyFakeEnqueuer{}
			clusterer := NewStoryClusterer(d, &storyFakeDecider{scoresByCall: []map[string]float64{yes, yes}}, enqueuer, StoryConfig{EmbedModel: "m"})
			var cluster int64
			for _, id := range ids[1:] {
				var err error
				if cluster, err = clusterer.ClusterArticle(ctx, id); err != nil || cluster == 0 {
					t.Fatalf("ClusterArticle(%d) = %d, %v", id, cluster, err)
				}
			}
			count, _ := sourceTestCount(t, d, cluster)
			if broken {
				if count != nil {
					t.Fatalf("count = %d after a failed grouping, want unknown", *count)
				}
				return
			}
			requireSourceCount(t, d, cluster, 1)
		})
	}
}

func TestSourceGrouperReportsCancellation(t *testing.T) {
	d := db.NewTestDB(t)
	sourceTestStore(t, d, sourceTestArticle(1, "a"), sourceTestArticle(2, "b"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewSourceGrouper(d).Sweep(ctx, time.Time{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Sweep on a canceled context = %v", err)
	}
}

func TestSourceNearMissLogHasNoText(t *testing.T) {
	d := db.NewTestDB(t)
	first := sourceTestArticle(1, sourceTestText("secret", 400))
	second := sourceTestArticle(2, sourceTestText("secret", 220)+" "+sourceTestText("own", 180))
	first.author, second.author = "Private Person", "Other Person"
	cluster, ids := sourceTestStore(t, d, first, second)

	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	if err := NewSourceGrouper(d).RecomputeCluster(context.Background(), cluster); err != nil {
		t.Fatal(err)
	}
	requireSourceCount(t, d, cluster, 2)
	line := out.String()
	for _, want := range []string{"source near miss", fmt.Sprintf("article_id=%d", ids[1]), "containment=0.5", "reason=low_overlap"} {
		if !strings.Contains(line, want) {
			t.Errorf("log %q is missing %q", line, want)
		}
	}
	for _, private := range []string{"secret", "Person"} {
		if strings.Contains(line, private) {
			t.Errorf("log contains %q: %s", private, line)
		}
	}
}

func TestWriteSourceReport(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	wire := sourceTestText("wire", 300)
	merged := sourceTestArticle(2, wire)
	merged.author = "<script>alert(1)</script>"
	near := sourceTestArticle(3, sourceTestText("wire", 165)+" "+sourceTestText("own", 135))
	cluster, _ := sourceTestStore(t, d, sourceTestArticle(1, wire), merged, near)

	var page bytes.Buffer
	summary, err := WriteSourceReport(ctx, d, 30, time.Now(), &page)
	if err != nil {
		t.Fatal(err)
	}
	if want := (SourceReportSummary{Clusters: 1, Merged: 1, NearMisses: 2}); summary != want {
		t.Errorf("summary = %+v, want %+v", summary, want)
	}
	html := page.String()
	if !strings.Contains(html, "similar length") || !strings.Contains(html, "not enough shared text") {
		t.Errorf("report does not explain its pairs:\n%s", html)
	}
	if strings.Contains(html, "<script>") {
		t.Error("report does not escape article data")
	}
	if count, _ := sourceTestCount(t, d, cluster); count != nil {
		t.Error("the report changed the database")
	}
}
