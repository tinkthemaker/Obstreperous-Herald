package clustering

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

type editionTopicReply struct {
	summaryMD string
	citedIDs  []int64
}

// editionFakeGenerator answers the per-topic brief call and the top-level
// blurb call, keyed by the topic name found in each prompt input.
type editionFakeGenerator struct {
	mu                sync.Mutex
	calls             int
	inputs            []string
	topicInstructions []string
	blurbInstructions []string
	topicSummaries    map[string]editionTopicReply
	defaultReply      editionTopicReply
	blurb             string
	err               error
}

func (g *editionFakeGenerator) GenerateJSON(_ context.Context, modelName, instructions, input string, out any) error {
	g.mu.Lock()
	g.calls++
	g.inputs = append(g.inputs, input)
	switch out.(type) {
	case *editionTopicBriefOutput:
		g.topicInstructions = append(g.topicInstructions, instructions)
	case *editionBlurbOutput:
		g.blurbInstructions = append(g.blurbInstructions, instructions)
	}
	g.mu.Unlock()
	if g.err != nil {
		return g.err
	}

	switch dest := out.(type) {
	case *editionTopicBriefOutput:
		reply := g.defaultReply
		for marker, candidate := range g.topicSummaries {
			if strings.Contains(input, marker) {
				reply = candidate
				break
			}
		}
		dest.SummaryMD = reply.summaryMD
		dest.CitedArticleIDs = append([]int64(nil), reply.citedIDs...)
	case *editionBlurbOutput:
		dest.SummaryMD = g.blurb
	default:
		return fmt.Errorf("unexpected generator output type %T", out)
	}
	return nil
}

func (g *editionFakeGenerator) callCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

func editionFakeInput(t *testing.T, fake *editionFakeGenerator, marker string) string {
	t.Helper()
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, input := range fake.inputs {
		if strings.Contains(input, marker) {
			return input
		}
	}
	t.Fatalf("no generator input contained %q; inputs: %v", marker, fake.inputs)
	return ""
}

func editionTestTopic(t *testing.T, pool *db.DB, slug, name, description, source, prompt string) int64 {
	t.Helper()
	var id int64
	if err := pool.WriteQueryRow(context.Background(), `
		INSERT INTO topics (slug, name, description, source, prompt)
		VALUES (?, ?, ?, ?, ?)
		RETURNING id`, slug, name, description, source, prompt).Scan(&id); err != nil {
		t.Fatalf("insert topic %q: %v", name, err)
	}
	return id
}

func editionTestTagArticle(t *testing.T, pool *db.DB, articleID, topicID int64) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO article_topics (article_id, topic_id, confidence)
		VALUES (?, ?, 0.9)`, articleID, topicID); err != nil {
		t.Fatalf("tag article %d with topic %d: %v", articleID, topicID, err)
	}
}

func TestEditionGeneratorBuildsDatedEditionAndValidatesCitations(t *testing.T) {
	pool := db.NewTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC)

	feedAlpha := storyTestFeed(t, pool, "Alpha News", "https://alpha.example/rss")
	feedBeta := storyTestFeed(t, pool, "Beta Wire", "https://beta.example/rss")

	aiTopic := editionTestTopic(t, pool, "ai", "Artificial Intelligence", "AI and machine learning", "auto", "")
	keyboardTopic := editionTestTopic(t, pool, "keyboards", "Mechanical Keyboards", "Split keyboards", "manual", "Split ergonomic keyboards and QMK firmware.")
	gossipTopic := editionTestTopic(t, pool, "gossip", "Celebrity Gossip", "Celebrity news", "auto", "")
	if _, err := pool.Exec(ctx,
		`INSERT INTO feedback (target_type, target_id, value) VALUES ('topic', ?, -1)`, gossipTopic); err != nil {
		t.Fatalf("dim gossip topic: %v", err)
	}

	clusterArticleA := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:        feedAlpha,
		Title:         "Rocket launch set for Friday",
		URL:           "https://alpha.example/rocket",
		ContentText:   "Alpha reports the rocket launch is set for Friday.",
		ExtractedText: "Engineers finished the final launch rehearsal.",
		PublishedAt:   now.Add(-2 * time.Hour),
	})
	clusterArticleB := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedBeta,
		Title:       "Rocket launch confirmed",
		URL:         "https://beta.example/rocket",
		ContentText: "Beta confirms the Friday rocket launch window.",
		PublishedAt: now.Add(-time.Hour),
	})
	autoStandalone := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedAlpha,
		Title:       "New AI model ships",
		URL:         "https://alpha.example/ai",
		ContentText: "Alpha covers a new AI model release.",
		PublishedAt: now.Add(-3 * time.Hour),
	})
	manualStandalone := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedBeta,
		Title:       "Keyboard firmware update",
		URL:         "https://beta.example/keyboard",
		ContentText: "Beta reviews the new keyboard firmware.",
		PublishedAt: now.Add(-4 * time.Hour),
	})
	gossipArticle := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedAlpha,
		Title:       "Celebrity spotted downtown",
		URL:         "https://alpha.example/gossip",
		ContentText: "Alpha covers a celebrity sighting.",
		PublishedAt: now.Add(-5 * time.Hour),
	})

	clusterID := storyTestInsertCluster(t, pool, "Rocket launch rehearsal", 2, now.Add(-2*time.Hour), now.Add(-time.Hour))
	storyTestAttachClusterArticle(t, pool, clusterID, clusterArticleA, 1.0)
	storyTestAttachClusterArticle(t, pool, clusterID, clusterArticleB, 0.9)

	editionTestTagArticle(t, pool, clusterArticleA, aiTopic)
	editionTestTagArticle(t, pool, clusterArticleB, aiTopic)
	editionTestTagArticle(t, pool, autoStandalone, aiTopic)
	editionTestTagArticle(t, pool, manualStandalone, keyboardTopic)
	editionTestTagArticle(t, pool, gossipArticle, gossipTopic)

	fake := &editionFakeGenerator{
		topicSummaries: map[string]editionTopicReply{
			"Artificial Intelligence": {
				summaryMD: "## AI moves\n\nThe [Alpha report](https://alpha.example/rocket) and the [Beta wire](https://beta.example/rocket) agree.\n\n<script>alert('bad')</script>\n\n[Bad link](javascript:alert(1))",
				citedIDs:  []int64{clusterArticleA, 999999},
			},
			"Mechanical Keyboards": {
				summaryMD: "A [new firmware](https://beta.example/keyboard) landed.",
				citedIDs:  []int64{manualStandalone},
			},
		},
		blurb: "A [big day](https://alpha.example/rocket) across AI and keyboards. <script>alert('bad')</script> [Bad link](javascript:alert(1))",
	}
	generator := NewEditionGenerator(pool, fake, "test-llm", "UTC", nil)

	edition, err := generator.GenerateEdition(ctx, now)
	if err != nil {
		t.Fatalf("GenerateEdition: %v", err)
	}
	if edition.ID == 0 {
		t.Fatal("edition ID = 0, want a persisted row")
	}
	if edition.Cadence != "edition" {
		t.Fatalf("cadence = %q, want edition", edition.Cadence)
	}
	if want := "Sunday, Nov 29 · Afternoon Edition"; edition.Title != want {
		t.Fatalf("title = %q, want %q", edition.Title, want)
	}
	if !edition.PeriodStart.Equal(now.Add(-48 * time.Hour)) {
		t.Fatalf("period_start = %v, want %v", edition.PeriodStart, now.Add(-48*time.Hour))
	}
	if !edition.PeriodEnd.Equal(now) {
		t.Fatalf("period_end = %v, want %v", edition.PeriodEnd, now)
	}
	if edition.SourceArticleCount != 4 {
		t.Fatalf("source_article_count = %d, want 4", edition.SourceArticleCount)
	}
	if len(edition.TopicBriefs) != 2 {
		t.Fatalf("topic briefs = %d, want 2: %+v", len(edition.TopicBriefs), edition.TopicBriefs)
	}
	for _, want := range []string{"target=\"_blank\"", "noopener", "big day"} {
		if !strings.Contains(edition.SummaryHTML, want) {
			t.Fatalf("summary_html missing %q: %q", want, edition.SummaryHTML)
		}
	}
	if strings.Contains(edition.SummaryHTML, "<script") || strings.Contains(edition.SummaryHTML, "javascript:") {
		t.Fatalf("summary_html retained unsafe content: %q", edition.SummaryHTML)
	}

	aiBrief := edition.TopicBriefs[0]
	if aiBrief.TopicID == nil || *aiBrief.TopicID != aiTopic {
		t.Fatalf("first brief topic_id = %v, want %d", aiBrief.TopicID, aiTopic)
	}
	if aiBrief.TopicName != "Artificial Intelligence" || aiBrief.TopicSource != "auto" {
		t.Fatalf("first brief topic = %+v, want auto Artificial Intelligence", aiBrief)
	}
	if aiBrief.SortOrder != 0 {
		t.Fatalf("first brief sort_order = %d, want 0", aiBrief.SortOrder)
	}
	if aiBrief.StoryCount != 2 {
		t.Fatalf("first brief story_count = %d, want 2 (cluster + standalone)", aiBrief.StoryCount)
	}
	if !reflect.DeepEqual(aiBrief.CitedArticleIDs, []int64{clusterArticleA}) {
		t.Fatalf("first brief cited ids = %v, want only the valid [%d]", aiBrief.CitedArticleIDs, clusterArticleA)
	}
	for _, want := range []string{"target=\"_blank\"", "noopener", "Alpha report"} {
		if !strings.Contains(aiBrief.SummaryHTML, want) {
			t.Fatalf("first brief summary_html missing %q: %q", want, aiBrief.SummaryHTML)
		}
	}
	if strings.Contains(aiBrief.SummaryHTML, "<script") || strings.Contains(aiBrief.SummaryHTML, "javascript:") {
		t.Fatalf("first brief summary_html retained unsafe content: %q", aiBrief.SummaryHTML)
	}

	keyboardBrief := edition.TopicBriefs[1]
	if keyboardBrief.TopicID == nil || *keyboardBrief.TopicID != keyboardTopic {
		t.Fatalf("second brief topic_id = %v, want %d", keyboardBrief.TopicID, keyboardTopic)
	}
	if keyboardBrief.TopicName != "Mechanical Keyboards" || keyboardBrief.TopicSource != "manual" {
		t.Fatalf("second brief topic = %+v, want manual Mechanical Keyboards", keyboardBrief)
	}
	if keyboardBrief.SortOrder != 1 || keyboardBrief.StoryCount != 1 {
		t.Fatalf("second brief = %+v, want sort_order 1 and story_count 1", keyboardBrief)
	}
	if !reflect.DeepEqual(keyboardBrief.CitedArticleIDs, []int64{manualStandalone}) {
		t.Fatalf("second brief cited ids = %v, want [%d]", keyboardBrief.CitedArticleIDs, manualStandalone)
	}

	aiInput := editionFakeInput(t, fake, "Topic: Artificial Intelligence")
	for _, id := range []int64{clusterArticleA, clusterArticleB, autoStandalone} {
		if !strings.Contains(aiInput, fmt.Sprintf("Article ID %d", id)) {
			t.Fatalf("AI prompt missing article ID %d: %s", id, aiInput)
		}
	}
	if strings.Contains(aiInput, fmt.Sprintf("Article ID %d", manualStandalone)) {
		t.Fatalf("AI prompt leaked the manual topic's article: %s", aiInput)
	}
	keyboardInput := editionFakeInput(t, fake, "Topic: Mechanical Keyboards")
	if strings.Contains(keyboardInput, fmt.Sprintf("Article ID %d", autoStandalone)) {
		t.Fatalf("keyboard prompt leaked an AI-topic article: %s", keyboardInput)
	}
	if !strings.Contains(keyboardInput, "Split ergonomic keyboards") {
		t.Fatalf("keyboard prompt missing the custom topic prompt: %s", keyboardInput)
	}

	countRows := func(query string, args ...any) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, query, args...).Scan(&count); err != nil {
			t.Fatalf("count query %q: %v", query, err)
		}
		return count
	}
	if got := countRows(`SELECT count(*) FROM editions`); got != 1 {
		t.Fatalf("editions rows = %d, want 1", got)
	}
	if got := countRows(`SELECT count(*) FROM edition_topic_briefs`); got != 2 {
		t.Fatalf("edition_topic_briefs rows = %d, want 2", got)
	}
	if got := countRows(`SELECT count(*) FROM edition_topic_briefs WHERE topic_id = ?`, gossipTopic); got != 0 {
		t.Fatalf("dimmed topic briefs = %d, want 0", got)
	}
	if got := countRows(`SELECT count(*) FROM edition_topic_briefs WHERE topic_id = ? AND EXISTS (SELECT 1 FROM json_each(cited_article_ids) WHERE value = ?)`, aiTopic, 999999); got != 0 {
		t.Fatalf("hallucinated article id persisted in %d briefs, want 0", got)
	}

	// A second run must clamp period_start to the previous period_end that is
	// newer than period_end - 6h, producing a six-hour window.
	now2 := now.Add(time.Hour)
	second, err := generator.GenerateEdition(ctx, now2)
	if err != nil {
		t.Fatalf("GenerateEdition second run: %v", err)
	}
	if !second.PeriodStart.Equal(now2.Add(-6 * time.Hour)) {
		t.Fatalf("second period_start = %v, want %v", second.PeriodStart, now2.Add(-6*time.Hour))
	}
	if !second.PeriodEnd.Equal(now2) {
		t.Fatalf("second period_end = %v, want %v", second.PeriodEnd, now2)
	}
	if got := countRows(`SELECT count(*) FROM editions`); got != 2 {
		t.Fatalf("editions rows after second run = %d, want 2", got)
	}
	if got := countRows(`SELECT count(*) FROM edition_topic_briefs`); got != 4 {
		t.Fatalf("edition_topic_briefs rows after second run = %d, want 4", got)
	}
}

func TestEditionGeneratorSkipsWhenNoRecentArticles(t *testing.T) {
	pool := db.NewTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	topicID := editionTestTopic(t, pool, "ai", "Artificial Intelligence", "AI and machine learning", "auto", "")
	fake := &editionFakeGenerator{
		defaultReply: editionTopicReply{summaryMD: "A short brief."},
		blurb:        "A quiet edition.",
	}
	generator := NewEditionGenerator(pool, fake, "test-llm", "UTC", nil)

	if _, err := generator.GenerateEdition(ctx, now); err == nil {
		t.Fatal("GenerateEdition with no articles succeeded, want an error")
	}
	if fake.callCount() != 0 {
		t.Fatalf("generator calls with no articles = %d, want 0", fake.callCount())
	}

	hasNew, err := generator.HasNewArticlesSinceLatest(ctx)
	if err != nil {
		t.Fatalf("HasNewArticlesSinceLatest with no articles: %v", err)
	}
	if hasNew {
		t.Fatal("HasNewArticlesSinceLatest = true with no articles, want false")
	}

	feedID := storyTestFeed(t, pool, "Alpha News", "https://alpha.example/rss")
	articleID := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedID,
		Title:       "A recent story",
		URL:         "https://alpha.example/recent",
		ContentText: "Alpha has a recent story.",
		PublishedAt: now.Add(-time.Hour),
	})
	editionTestTagArticle(t, pool, articleID, topicID)

	hasNew, err = generator.HasNewArticlesSinceLatest(ctx)
	if err != nil {
		t.Fatalf("HasNewArticlesSinceLatest with a recent article: %v", err)
	}
	if !hasNew {
		t.Fatal("HasNewArticlesSinceLatest = false with a recent article, want true")
	}

	edition, err := generator.GenerateEdition(ctx, now)
	if err != nil {
		t.Fatalf("GenerateEdition with a recent article: %v", err)
	}
	if fake.callCount() != 2 {
		t.Fatalf("generator calls = %d, want 2 (topic brief + blurb)", fake.callCount())
	}
	if len(edition.TopicBriefs) != 1 || edition.TopicBriefs[0].StoryCount != 1 {
		t.Fatalf("topic briefs = %+v, want one brief covering one story", edition.TopicBriefs)
	}

	hasNew, err = generator.HasNewArticlesSinceLatest(ctx)
	if err != nil {
		t.Fatalf("HasNewArticlesSinceLatest after generation: %v", err)
	}
	if hasNew {
		t.Fatal("HasNewArticlesSinceLatest = true after covering every article, want false")
	}

	laterID := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedID,
		Title:       "A later story",
		URL:         "https://alpha.example/later",
		ContentText: "Alpha has a later story.",
		PublishedAt: now.Add(time.Hour),
	})
	editionTestTagArticle(t, pool, laterID, topicID)

	hasNew, err = generator.HasNewArticlesSinceLatest(ctx)
	if err != nil {
		t.Fatalf("HasNewArticlesSinceLatest with a later article: %v", err)
	}
	if !hasNew {
		t.Fatal("HasNewArticlesSinceLatest = false with an article after period_end, want true")
	}
}

func TestEditionGeneratorUsesResolvedPrompts(t *testing.T) {
	pool := db.NewTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC)
	feedID := storyTestFeed(t, pool, "Alpha News", "https://alpha.example/rss")

	for i, name := range []string{"Artificial Intelligence", "Mechanical Keyboards"} {
		topicID := editionTestTopic(t, pool, fmt.Sprintf("topic-%d", i), name, "desc "+name, "auto", "")
		articleID := storyTestInsertArticle(t, pool, storyTestArticleInput{
			FeedID:      feedID,
			Title:       name + " story",
			URL:         fmt.Sprintf("https://alpha.example/story-%d", i),
			ContentText: "Body for " + name,
			PublishedAt: now.Add(-time.Duration(i+1) * time.Hour),
		})
		editionTestTagArticle(t, pool, articleID, topicID)
	}

	const topicPrompt = "CUSTOM TOPIC BRIEF INSTRUCTIONS."
	const blurbPrompt = "CUSTOM BLURB INSTRUCTIONS."
	resolver := &storyPromptResolver{prompts: map[string]string{
		model.PromptEditionTopicBrief: topicPrompt,
		model.PromptEditionBlurb:      blurbPrompt,
	}}
	fake := &editionFakeGenerator{
		defaultReply: editionTopicReply{summaryMD: "A brief."},
		blurb:        "A blurb.",
	}
	generator := NewEditionGenerator(pool, fake, "test-llm", "UTC", nil).
		WithPromptResolver(resolver)
	if _, err := generator.GenerateEdition(ctx, now); err != nil {
		t.Fatalf("GenerateEdition: %v", err)
	}

	fake.mu.Lock()
	topicInstructions := append([]string(nil), fake.topicInstructions...)
	blurbInstructions := append([]string(nil), fake.blurbInstructions...)
	fake.mu.Unlock()
	if len(topicInstructions) != 2 {
		t.Fatalf("topic brief calls = %d, want 2", len(topicInstructions))
	}
	for i, instructions := range topicInstructions {
		if instructions != topicPrompt {
			t.Fatalf("topic brief %d instructions = %q, want the resolved custom prompt", i, instructions)
		}
	}
	if len(blurbInstructions) != 1 || blurbInstructions[0] != blurbPrompt {
		t.Fatalf("blurb instructions = %v, want [%q]", blurbInstructions, blurbPrompt)
	}

	// The topic prompt is resolved once for the edition, not once per worker.
	var topicResolves, blurbResolves int
	for _, key := range resolver.calls {
		switch key {
		case model.PromptEditionTopicBrief:
			topicResolves++
		case model.PromptEditionBlurb:
			blurbResolves++
		}
	}
	if topicResolves != 1 {
		t.Fatalf("topic prompt resolves = %d, want 1", topicResolves)
	}
	if blurbResolves != 1 {
		t.Fatalf("blurb prompt resolves = %d, want 1", blurbResolves)
	}
}

func TestEditionGeneratorWidensWindowAndSkipsEmptyTopics(t *testing.T) {
	pool := db.NewTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC)

	olderTopic := editionTestTopic(t, pool, "older", "Older Story", "A story from three days ago", "auto", "")
	staleTopic := editionTestTopic(t, pool, "stale", "Stale Story", "A story from ten days ago", "auto", "")
	editionTestTopic(t, pool, "empty", "Empty Topic", "No stories at all", "auto", "")

	feedID := storyTestFeed(t, pool, "Alpha News", "https://alpha.example/rss")
	olderArticle := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedID,
		Title:       "Three-day-old story",
		URL:         "https://alpha.example/older",
		ContentText: "Alpha covered this three days ago.",
		PublishedAt: now.Add(-3 * 24 * time.Hour),
	})
	staleArticle := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedID,
		Title:       "Ten-day-old story",
		URL:         "https://alpha.example/stale",
		ContentText: "Alpha covered this ten days ago.",
		PublishedAt: now.Add(-10 * 24 * time.Hour),
	})
	editionTestTagArticle(t, pool, olderArticle, olderTopic)
	editionTestTagArticle(t, pool, staleArticle, staleTopic)

	fake := &editionFakeGenerator{
		defaultReply: editionTopicReply{
			summaryMD: "An [older story](https://alpha.example/older) resurfaced.",
			citedIDs:  []int64{olderArticle},
		},
		blurb: "A quieter edition.",
	}
	generator := NewEditionGenerator(pool, fake, "test-llm", "UTC", nil)

	edition, err := generator.GenerateEdition(ctx, now)
	if err != nil {
		t.Fatalf("GenerateEdition: %v", err)
	}
	if len(edition.TopicBriefs) != 1 {
		t.Fatalf("topic briefs = %d, want 1 (only the widened topic): %+v", len(edition.TopicBriefs), edition.TopicBriefs)
	}
	brief := edition.TopicBriefs[0]
	if brief.TopicName != "Older Story" || brief.StoryCount != 1 {
		t.Fatalf("brief = %+v, want Older Story with one story", brief)
	}
	if !reflect.DeepEqual(brief.CitedArticleIDs, []int64{olderArticle}) {
		t.Fatalf("cited ids = %v, want [%d]", brief.CitedArticleIDs, olderArticle)
	}

	olderInput := editionFakeInput(t, fake, "Topic: Older Story")
	if !strings.Contains(olderInput, fmt.Sprintf("Article ID %d", olderArticle)) {
		t.Fatalf("widened prompt missing the older article: %s", olderInput)
	}
	if strings.Contains(olderInput, fmt.Sprintf("Article ID %d", staleArticle)) {
		t.Fatalf("widened prompt leaked a ten-day-old article: %s", olderInput)
	}
	fake.mu.Lock()
	for _, input := range fake.inputs {
		if strings.Contains(input, "Topic: Empty Topic") || strings.Contains(input, "Topic: Stale Story") {
			fake.mu.Unlock()
			t.Fatalf("generator was called for a topic with no stories in seven days: %s", input)
		}
	}
	fake.mu.Unlock()

	var briefs int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM edition_topic_briefs`).Scan(&briefs); err != nil {
		t.Fatalf("count edition briefs: %v", err)
	}
	if briefs != 1 {
		t.Fatalf("edition_topic_briefs rows = %d, want 1", briefs)
	}
}

type editionPartialFailLLM struct {
	failTopic string
	blurb     string
}

func (f *editionPartialFailLLM) GenerateJSON(_ context.Context, _ string, instructions string, input string, out any) error {
	if strings.Contains(instructions, "Front Page blurb") {
		if target, ok := out.(*editionBlurbOutput); ok {
			target.SummaryMD = f.blurb
			return nil
		}
	}
	if strings.Contains(input, "Topic: "+f.failTopic) {
		return errors.New("simulated upstream timeout")
	}
	if target, ok := out.(*editionTopicBriefOutput); ok {
		target.SummaryMD = "Brief for surviving topic."
		return nil
	}
	return nil
}

func TestEditionGeneratorPartialTopicFailureAndErrEditionEmpty(t *testing.T) {
	ctx := context.Background()
	pool := db.NewTestDB(t)
	now := time.Date(2026, 11, 29, 4, 0, 0, 0, time.UTC)

	emptyGen := NewEditionGenerator(pool, &editionPartialFailLLM{blurb: "unused"}, "test-llm", "UTC", nil)
	if _, err := emptyGen.GenerateEdition(ctx, now); !errors.Is(err, ErrEditionEmpty) {
		t.Fatalf("empty GenerateEdition error = %v, want ErrEditionEmpty", err)
	}

	feedID := storyTestFeed(t, pool, "Partial", "https://partial.example/rss")
	goodTopic := editionTestTopic(t, pool, "good-topic", "Good Topic", "Good stories", "auto", "")
	badTopic := editionTestTopic(t, pool, "bad-topic", "Flaky Topic", "Flaky stories", "auto", "")

	a1 := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedID,
		Title:       "Good Story",
		URL:         "https://partial.example/good",
		ContentText: "Surviving topic article body.",
		PublishedAt: now.Add(-2 * time.Hour),
	})
	a2 := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedID,
		Title:       "Flaky Story",
		URL:         "https://partial.example/flaky",
		ContentText: "Failing topic article body.",
		PublishedAt: now.Add(-1 * time.Hour),
	})
	editionTestTagArticle(t, pool, a1, goodTopic)
	editionTestTagArticle(t, pool, a2, badTopic)

	gen := NewEditionGenerator(pool, &editionPartialFailLLM{
		failTopic: "Flaky Topic",
		blurb:     "Edition published despite one flaky topic.",
	}, "test-llm", "UTC", nil)

	edition, err := gen.GenerateEdition(ctx, now)
	if err != nil {
		t.Fatalf("GenerateEdition with one failing topic returned error: %v", err)
	}
	if len(edition.TopicBriefs) != 1 || edition.TopicBriefs[0].TopicName != "Good Topic" {
		t.Fatalf("TopicBriefs = %+v, want only Good Topic", edition.TopicBriefs)
	}
	if edition.TopicBriefs[0].SortOrder != 0 {
		t.Fatalf("SortOrder = %d, want contiguous 0", edition.TopicBriefs[0].SortOrder)
	}
}

// TestEditionGeneratorExcludesManualFeedArticles proves saving a URL never
// triggers HasNewArticlesSinceLatest and never enters a Front Page edition.
func TestEditionGeneratorExcludesManualFeedArticles(t *testing.T) {
	pool := db.NewTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	rssFeed := storyTestFeed(t, pool, "Alpha News", "https://alpha.example/rss")
	manualFeed := clusteringTestManualFeed(t, pool)
	topicID := editionTestTopic(t, pool, "longreads", "Longreads", "Saved longform reading", "auto", "")

	manualArticle := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      manualFeed,
		Title:       "Saved manual longread",
		URL:         "https://saved.example/longread",
		ContentText: "A manually saved longread body.",
		PublishedAt: now.Add(-time.Hour),
	})
	editionTestTagArticle(t, pool, manualArticle, topicID)

	fake := &editionFakeGenerator{
		defaultReply: editionTopicReply{summaryMD: "A brief."},
		blurb:        "A blurb.",
	}
	generator := NewEditionGenerator(pool, fake, "test-llm", "UTC", nil)

	hasNew, err := generator.HasNewArticlesSinceLatest(ctx)
	if err != nil {
		t.Fatalf("HasNewArticlesSinceLatest with only a manual article: %v", err)
	}
	if hasNew {
		t.Fatal("HasNewArticlesSinceLatest = true with only a manual article, want false")
	}
	if _, err := generator.GenerateEdition(ctx, now); !errors.Is(err, ErrEditionEmpty) {
		t.Fatalf("GenerateEdition with only a manual article error = %v, want ErrEditionEmpty", err)
	}
	if fake.callCount() != 0 {
		t.Fatalf("generator calls with only a manual article = %d, want 0", fake.callCount())
	}

	rssArticle := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      rssFeed,
		Title:       "RSS longread",
		URL:         "https://alpha.example/longread",
		ContentText: "An RSS longread body.",
		PublishedAt: now.Add(-2 * time.Hour),
	})
	editionTestTagArticle(t, pool, rssArticle, topicID)

	hasNew, err = generator.HasNewArticlesSinceLatest(ctx)
	if err != nil {
		t.Fatalf("HasNewArticlesSinceLatest with an RSS article: %v", err)
	}
	if !hasNew {
		t.Fatal("HasNewArticlesSinceLatest = false with an RSS article, want true")
	}
	edition, err := generator.GenerateEdition(ctx, now)
	if err != nil {
		t.Fatalf("GenerateEdition with an RSS article: %v", err)
	}
	if edition.SourceArticleCount != 1 {
		t.Fatalf("source_article_count = %d, want 1", edition.SourceArticleCount)
	}
	input := editionFakeInput(t, fake, "Topic: Longreads")
	if !strings.Contains(input, fmt.Sprintf("Article ID %d", rssArticle)) {
		t.Fatalf("edition prompt missing the RSS article: %s", input)
	}
	if strings.Contains(input, fmt.Sprintf("Article ID %d", manualArticle)) {
		t.Fatalf("edition prompt contains the manual article: %s", input)
	}

	freshManual := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      manualFeed,
		Title:       "Fresh saved manual longread",
		URL:         "https://saved.example/fresh-longread",
		ContentText: "Another manually saved longread body.",
		PublishedAt: now.Add(time.Hour),
	})
	editionTestTagArticle(t, pool, freshManual, topicID)

	hasNew, err = generator.HasNewArticlesSinceLatest(ctx)
	if err != nil {
		t.Fatalf("HasNewArticlesSinceLatest after a fresh manual article: %v", err)
	}
	if hasNew {
		t.Fatal("HasNewArticlesSinceLatest = true after only a fresh manual article, want false")
	}
}

// TestEditionGeneratorExcludesUnsubscribedFeedArticles proves preserved posts
// from an unsubscribed feed never trigger or enter a new Front Page edition.
func TestEditionGeneratorExcludesUnsubscribedFeedArticles(t *testing.T) {
	pool := db.NewTestDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	unsubFeed := storyTestFeed(t, pool, "Unsubscribed News", "https://unsub.example/rss")
	activeFeed := storyTestFeed(t, pool, "Active News", "https://active.example/rss")
	topicID := editionTestTopic(t, pool, "tech", "Tech", "Tech coverage", "auto", "")

	unsubArticle := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      unsubFeed,
		Title:       "Preserved unsubscribed post",
		URL:         "https://unsub.example/post-1",
		ContentText: "Old post preserved after unsubscribe.",
		PublishedAt: now.Add(-time.Hour),
	})
	editionTestTagArticle(t, pool, unsubArticle, topicID)

	if _, err := pool.Exec(ctx, `UPDATE feeds SET unsubscribed_at = ?, paused = 1 WHERE id = ?`, db.Now(), unsubFeed); err != nil {
		t.Fatalf("soft-unsubscribe feed: %v", err)
	}

	fake := &editionFakeGenerator{
		defaultReply: editionTopicReply{summaryMD: "A brief."},
		blurb:        "A blurb.",
	}
	generator := NewEditionGenerator(pool, fake, "test-llm", "UTC", nil)

	hasNew, err := generator.HasNewArticlesSinceLatest(ctx)
	if err != nil {
		t.Fatalf("HasNewArticlesSinceLatest with only an unsubscribed article: %v", err)
	}
	if hasNew {
		t.Fatal("HasNewArticlesSinceLatest = true with only an unsubscribed article, want false")
	}
	if _, err := generator.GenerateEdition(ctx, now); !errors.Is(err, ErrEditionEmpty) {
		t.Fatalf("GenerateEdition with only an unsubscribed article error = %v, want ErrEditionEmpty", err)
	}

	activeArticle := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      activeFeed,
		Title:       "Active post",
		URL:         "https://active.example/post-1",
		ContentText: "Fresh post from active subscription.",
		PublishedAt: now.Add(-2 * time.Hour),
	})
	editionTestTagArticle(t, pool, activeArticle, topicID)

	edition, err := generator.GenerateEdition(ctx, now)
	if err != nil {
		t.Fatalf("GenerateEdition with active article: %v", err)
	}
	if edition.SourceArticleCount != 1 {
		t.Fatalf("source_article_count = %d, want 1", edition.SourceArticleCount)
	}
	input := editionFakeInput(t, fake, "Topic: Tech")
	if strings.Contains(input, fmt.Sprintf("Article ID %d", unsubArticle)) {
		t.Fatalf("edition prompt included unsubscribed feed article: %s", input)
	}
}

func TestEditionCandidateRankingIncludesFollowedSharerBoost(t *testing.T) {
	pool := db.NewTestDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)

	feedID := storyTestFeed(t, pool, "Alpha News", "https://alpha.example/rss")
	topicID := editionTestTopic(t, pool, "ranking", "Ranking", "Ranking tests", "auto", "")

	// Seed 10 standalone articles published slightly earlier than the unshared ones,
	// plus 2 clusters of equal age. Followed sharers should promote boosted stories.
	var unsharedArt, sharedArt int64
	unsharedArt = storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedID,
		Title:       "Unshared Newer Story",
		URL:         "https://alpha.example/unshared",
		ContentText: "No followed sharers.",
		PublishedAt: now.Add(-1 * time.Hour),
	})
	sharedArt = storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedID,
		Title:       "Shared Older Story",
		URL:         "https://alpha.example/shared",
		ContentText: "Shared by followed accounts.",
		PublishedAt: now.Add(-2 * time.Hour),
	})
	editionTestTagArticle(t, pool, unsharedArt, topicID)
	editionTestTagArticle(t, pool, sharedArt, topicID)

	// Two clusters: direct attachment on older cluster, member attachment on second cluster.
	cUnsharedArt := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedID,
		Title:       "Unshared Cluster Member",
		URL:         "https://alpha.example/cu",
		ContentText: "Cluster without sharers.",
		PublishedAt: now.Add(-1 * time.Hour),
	})
	cDirectArt := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedID,
		Title:       "Direct Cluster Member",
		URL:         "https://alpha.example/cd",
		ContentText: "Cluster with direct sharer.",
		PublishedAt: now.Add(-2 * time.Hour),
	})
	cMemberArt := storyTestInsertArticle(t, pool, storyTestArticleInput{
		FeedID:      feedID,
		Title:       "Member Cluster Article",
		URL:         "https://alpha.example/cm",
		ContentText: "Cluster with member sharer.",
		PublishedAt: now.Add(-2 * time.Hour),
	})
	for _, id := range []int64{cUnsharedArt, cDirectArt, cMemberArt} {
		editionTestTagArticle(t, pool, id, topicID)
	}
	cUnshared := storyTestInsertCluster(t, pool, "Unshared Cluster", 1, now.Add(-1*time.Hour), now.Add(-1*time.Hour))
	cDirect := storyTestInsertCluster(t, pool, "Direct Shared Cluster", 1, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	cMember := storyTestInsertCluster(t, pool, "Member Shared Cluster", 1, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	storyTestAttachClusterArticle(t, pool, cUnshared, cUnsharedArt, 1.0)
	storyTestAttachClusterArticle(t, pool, cDirect, cDirectArt, 1.0)
	storyTestAttachClusterArticle(t, pool, cMember, cMemberArt, 1.0)

	// Seed 2 followed non-muted accounts, 1 unfollowed account, and 1 muted account.
	insertAccount := func(remoteID string, followed, muted int) int64 {
		var id int64
		if err := pool.WriteQueryRow(ctx, `
			INSERT INTO social_accounts (platform, remote_id, handle, is_followed, muted)
			VALUES ('bluesky', ?, ?, ?, ?) RETURNING id`,
			remoteID, remoteID, followed, muted).Scan(&id); err != nil {
			t.Fatalf("insert account %s: %v", remoteID, err)
		}
		return id
	}
	insertPost := func(remoteID string, authorID int64) int64 {
		var id int64
		if err := pool.WriteQueryRow(ctx, `
			INSERT INTO social_posts (platform, remote_id, author_id, post_url, posted_at)
			VALUES ('bluesky', ?, ?, ?, ?) RETURNING id`,
			remoteID, authorID, "https://bsky.example/"+remoteID, db.FormatTime(now)).Scan(&id); err != nil {
			t.Fatalf("insert post %s: %v", remoteID, err)
		}
		return id
	}
	f1 := insertAccount("f1", 1, 0)
	f2 := insertAccount("f2", 1, 0)
	unfollowed := insertAccount("u1", 0, 0)
	muted := insertAccount("m1", 1, 1)

	pF1 := insertPost("pf1", f1)
	pF2 := insertPost("pf2", f2)
	pU1 := insertPost("pu1", unfollowed)
	pM1 := insertPost("pm1", muted)

	// Attach both followed accounts to sharedArt, one to cDirect (cluster_id), one to cMember (via article_id).
	// Attach unfollowed and muted accounts to unsharedArt and cUnshared; they must not boost.
	for _, stmt := range []struct {
		q    string
		args []any
	}{
		{`INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind) VALUES (?, ?, 'https://alpha.example/shared', 'link')`, []any{pF1, sharedArt}},
		{`INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind) VALUES (?, ?, 'https://alpha.example/shared', 'link')`, []any{pF2, sharedArt}},
		{`INSERT INTO social_post_attachments (social_post_id, cluster_id, canonical_url, match_kind) VALUES (?, ?, '', 'semantic')`, []any{pF1, cDirect}},
		{`INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind) VALUES (?, ?, 'https://alpha.example/cm', 'link')`, []any{pF1, cMemberArt}},
		{`INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind) VALUES (?, ?, 'https://alpha.example/unshared', 'link')`, []any{pU1, unsharedArt}},
		{`INSERT INTO social_post_attachments (social_post_id, article_id, canonical_url, match_kind) VALUES (?, ?, 'https://alpha.example/unshared', 'link')`, []any{pM1, unsharedArt}},
		{`INSERT INTO social_post_attachments (social_post_id, cluster_id, canonical_url, match_kind) VALUES (?, ?, '', 'semantic')`, []any{pM1, cUnshared}},
	} {
		if _, err := pool.Exec(ctx, stmt.q, stmt.args...); err != nil {
			t.Fatalf("insert attachment: %v", err)
		}
	}

	gen := NewEditionGenerator(pool, &editionFakeGenerator{}, "test-llm", "UTC", nil)
	stories, err := gen.loadTopicStoriesInWindow(ctx, topicID, now.Add(-48*time.Hour), now, now)
	if err != nil {
		t.Fatalf("loadTopicStoriesInWindow: %v", err)
	}
	if len(stories) != 5 {
		t.Fatalf("got %d stories, want 5", len(stories))
	}
	// Shared article (2 followed sharers, 2h old) beats all 1-sharer clusters and unshared newer items.
	if stories[0].Kind != "article" || stories[0].ID != sharedArt {
		t.Fatalf("top story = %s:%d, want article:%d", stories[0].Kind, stories[0].ID, sharedArt)
	}
	// Direct and member-boosted clusters (1 followed sharer, 2h old) both beat unshared 1h-old cluster and article.
	scoreByKey := make(map[string]float64, len(stories))
	for _, s := range stories {
		scoreByKey[fmt.Sprintf("%s:%d", s.Kind, s.ID)] = s.RankScore
	}
	if scoreByKey[fmt.Sprintf("cluster:%d", cDirect)] <= scoreByKey[fmt.Sprintf("cluster:%d", cUnshared)] {
		t.Errorf("direct-boosted cluster score %.6f <= unshared cluster score %.6f",
			scoreByKey[fmt.Sprintf("cluster:%d", cDirect)], scoreByKey[fmt.Sprintf("cluster:%d", cUnshared)])
	}
	if scoreByKey[fmt.Sprintf("cluster:%d", cMember)] <= scoreByKey[fmt.Sprintf("cluster:%d", cUnshared)] {
		t.Errorf("member-boosted cluster score %.6f <= unshared cluster score %.6f",
			scoreByKey[fmt.Sprintf("cluster:%d", cMember)], scoreByKey[fmt.Sprintf("cluster:%d", cUnshared)])
	}
	if scoreByKey[fmt.Sprintf("article:%d", sharedArt)] <= scoreByKey[fmt.Sprintf("article:%d", unsharedArt)] {
		t.Errorf("shared article score %.6f <= unshared article score %.6f",
			scoreByKey[fmt.Sprintf("article:%d", sharedArt)], scoreByKey[fmt.Sprintf("article:%d", unsharedArt)])
	}
}
