package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
)

func TestExportSavedMarkdown(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := NewSavedService(d, nil, nil, nil, false)

	var feedID, topicID, savedID, unsavedID int64
	_ = d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title) VALUES ('rss', 'https://example.com/rss', 'Tech: Daily') RETURNING id`).Scan(&feedID)
	_ = d.WriteQueryRow(ctx, `INSERT INTO topics (slug, name, description, source, status) VALUES ('ai', 'AI & ML', 'AI news', 'auto', 'active') RETURNING id`).Scan(&topicID)
	now := db.FormatTime(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))

	if err := d.WriteQueryRow(ctx, `
		INSERT INTO articles (feed_id, guid, url, title, author, content_text, extracted_text, source_meta, is_saved, saved_at, published_at)
		VALUES (?, '1', 'https://example.com/a', 'Quote: "Hello" World', 'Ada Lovelace', 'Short snippet', 'Full extracted article body.', '{"note":"Great read\nSecond line","tags":["reading","ai"]}', 1, ?, ?)
		RETURNING id`, feedID, now, now).Scan(&savedID); err != nil {
		t.Fatalf("insert saved: %v", err)
	}
	if err := d.WriteQueryRow(ctx, `
		INSERT INTO articles (feed_id, guid, url, title, is_saved, published_at)
		VALUES (?, '2', 'https://example.com/b', 'Unsaved', 0, ?)
		RETURNING id`, feedID, now).Scan(&unsavedID); err != nil {
		t.Fatalf("insert unsaved: %v", err)
	}
	_, _ = d.Exec(ctx, `INSERT INTO article_topics (article_id, topic_id, confidence) VALUES (?, ?, 0.9)`, savedID, topicID)

	filename, md, err := svc.ExportMarkdown(ctx, savedID)
	if err != nil {
		t.Fatalf("ExportMarkdown: %v", err)
	}
	if !strings.HasPrefix(filename, "2026-12-26-") || !strings.HasSuffix(filename, ".md") {
		t.Fatalf("unexpected filename: %q", filename)
	}
	for _, want := range []string{
		`title: "Quote: \"Hello\" World"`,
		`source: "Tech: Daily"`,
		`author: "Ada Lovelace"`,
		`- "AI & ML"`,
		`- "reading"`,
		`> Note: Great read`,
		`> Second line`,
		`Full extracted article body.`,
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown missing %q:\n%s", want, md)
		}
	}

	if _, _, err := svc.ExportMarkdown(ctx, unsavedID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unsaved article, got %v", err)
	}
}
