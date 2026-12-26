package service

import (
	"context"
	"encoding/xml"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
)

func TestOutFeedAtomEndpoints(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := NewOutFeedService(d, NewEditionService(d, nil, false), "https://edition.local")

	var feedID, topicID, artID int64
	_ = d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title) VALUES ('rss', 'https://example.com/rss', 'Feed') RETURNING id`).Scan(&feedID)
	_ = d.WriteQueryRow(ctx, `INSERT INTO topics (slug, name, description, source, status) VALUES ('science', 'Science', 'Sci', 'auto', 'active') RETURNING id`).Scan(&topicID)
	now := db.FormatTime(time.Now().UTC())
	_ = d.WriteQueryRow(ctx, `
		INSERT INTO articles (feed_id, guid, url, title, content_text, is_saved, saved_at, published_at)
		VALUES (?, '1', 'https://example.com/1', 'Science & <Space>', 'Body text', 1, ?, ?)
		RETURNING id`, feedID, now, now).Scan(&artID)
	_, _ = d.Exec(ctx, `INSERT INTO article_topics (article_id, topic_id, confidence) VALUES (?, ?, 0.9)`, artID, topicID)
	_, _ = d.Exec(ctx, `
		INSERT INTO editions (cadence, title, period_start, period_end, summary_md, summary_html, source_article_count)
		VALUES ('edition', 'Morning Digest', ?, ?, 'Lead summary', '<p>Lead summary</p>', 3)`, now, now)

	for name, fn := range map[string]func() ([]byte, error){
		"editions": func() ([]byte, error) { return svc.EditionsAtom(ctx, "edition", 10) },
		"saved":    func() ([]byte, error) { return svc.SavedAtom(ctx, 10) },
		"topic":    func() ([]byte, error) { return svc.TopicAtom(ctx, "science", 10) },
	} {
		raw, err := fn()
		if err != nil {
			t.Fatalf("%s atom err: %v", name, err)
		}
		if err := xml.Unmarshal(raw, &struct{}{}); err != nil {
			t.Fatalf("%s invalid XML: %v\n%s", name, err, raw)
		}
		if !strings.Contains(string(raw), "http://www.w3.org/2005/Atom") {
			t.Fatalf("%s missing Atom namespace", name)
		}
	}

	if _, err := svc.TopicAtom(ctx, "does-not-exist", 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown topic err = %v, want ErrNotFound", err)
	}
}
