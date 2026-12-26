package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/rules"
)

func TestRuleServiceCRUDAndPreview(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := NewRuleService(d)

	var feedID int64
	if err := d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title) VALUES ('rss', 'https://example.com/rss', 'Example') RETURNING id`).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}
	now := db.FormatTime(time.Now().UTC())
	if _, err := d.Exec(ctx, `
		INSERT INTO articles (feed_id, guid, url, title, content_text, published_at)
		VALUES (?, '1', 'https://example.com/sponsor', 'Sponsored Deal', 'buy now', ?),
		       (?, '2', 'https://example.com/news', 'Real News', 'great report', ?)`,
		feedID, now, feedID, now); err != nil {
		t.Fatalf("insert articles: %v", err)
	}

	created, err := svc.Create(ctx, model.FeedRule{
		Name: "Skip sponsor", FeedID: &feedID, Enabled: true, TitleRegex: "(?i)sponsor", Action: rules.ActionDropBeforeEmbed,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	list, err := svc.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = (%d, %v), want 1", len(list), err)
	}

	preview, err := svc.Preview(ctx, *created, 50)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if preview.Checked != 2 || preview.Matched != 1 || preview.Matches[0].Title != "Sponsored Deal" {
		t.Fatalf("unexpected preview: %+v", preview)
	}

	disabled := false
	updated, err := svc.Update(ctx, created.ID, RuleUpdate{Enabled: &disabled, ClearFeedID: true})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if updated.Enabled || updated.FeedID != nil {
		t.Fatalf("unexpected updated rule: %+v", updated)
	}

	if err := svc.Delete(ctx, created.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := svc.Delete(ctx, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Delete err = %v, want ErrNotFound", err)
	}
}
