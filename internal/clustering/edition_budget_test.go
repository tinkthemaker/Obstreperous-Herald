package clustering

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

type budgetBlurbLLM struct {
	calls int
}

func (b *budgetBlurbLLM) GenerateJSON(_ context.Context, _, instructions, _ string, out any) error {
	b.calls++
	if strings.Contains(instructions, "topic") && strings.Contains(instructions, "brief") {
		if target, ok := out.(*editionTopicBriefOutput); ok {
			target.SummaryMD = "Tech roundup summary."
			target.CitedArticleIDs = []int64{}
			return nil
		}
	}
	return model.ErrBudgetExceeded
}

func TestGenerateEditionPublishesCompletedBriefsWhenBlurbHitsBudget(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)

	var feedID, topicID, articleID int64
	if err := d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title) VALUES ('rss', 'https://example.com/rss', 'Example') RETURNING id`).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}
	if err := d.WriteQueryRow(ctx, `INSERT INTO topics (slug, name, description, source, status) VALUES ('tech', 'Tech', 'Technology news', 'auto', 'active') RETURNING id`).Scan(&topicID); err != nil {
		t.Fatalf("insert topic: %v", err)
	}
	now := time.Now().UTC()
	if err := d.WriteQueryRow(ctx, `INSERT INTO articles (feed_id, guid, url, title, content_text, published_at) VALUES (?, 'g1', 'https://example.com/a', 'Big Launch', 'Full text body here.', ?) RETURNING id`, feedID, db.FormatTime(now.Add(-time.Hour))).Scan(&articleID); err != nil {
		t.Fatalf("insert article: %v", err)
	}
	if _, err := d.Exec(ctx, `INSERT INTO article_topics (article_id, topic_id, confidence) VALUES (?, ?, 0.9)`, articleID, topicID); err != nil {
		t.Fatalf("insert article_topic: %v", err)
	}

	llm := &budgetBlurbLLM{}
	gen := NewEditionGenerator(d, llm, "test-model", "UTC", nil)
	edition, err := gen.GenerateEdition(ctx, now)
	if err != nil {
		t.Fatalf("GenerateEdition returned error on blurb budget exhaustion: %v", err)
	}
	if len(edition.TopicBriefs) != 1 {
		t.Fatalf("len(TopicBriefs) = %d, want 1", len(edition.TopicBriefs))
	}
	if !strings.Contains(edition.SummaryMD, "Tech") {
		t.Fatalf("fallback summary missing topic name: %q", edition.SummaryMD)
	}
}
