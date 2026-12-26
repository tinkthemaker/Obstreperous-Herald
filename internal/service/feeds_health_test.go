package service

import (
	"context"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
)

func TestGetFeedsHealthClassification(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	now := time.Now().UTC()

	var healthyID, failingID, staleID, pausedID int64
	_ = d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title, last_polled_at) VALUES ('rss', 'https://h.example/rss', 'Healthy', ?) RETURNING id`, db.FormatTime(now)).Scan(&healthyID)
	_ = d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title, error_count, last_error) VALUES ('rss', 'https://f.example/rss', 'Failing', 3, 'HTTP 404') RETURNING id`).Scan(&failingID)
	_ = d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title, last_polled_at) VALUES ('rss', 'https://s.example/rss', 'Stale', ?) RETURNING id`, db.FormatTime(now)).Scan(&staleID)
	_ = d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title, paused) VALUES ('rss', 'https://p.example/rss', 'Paused', 1) RETURNING id`).Scan(&pausedID)

	_, _ = d.Exec(ctx, `INSERT INTO articles (feed_id, guid, url, title, published_at) VALUES (?, 'g1', 'https://h.example/1', 'Fresh', ?)`, healthyID, db.FormatTime(now.Add(-24*time.Hour)))
	_, _ = d.Exec(ctx, `INSERT INTO articles (feed_id, guid, url, title, published_at) VALUES (?, 'g2', 'https://s.example/1', 'Old', ?)`, staleID, db.FormatTime(now.Add(-120*24*time.Hour)))

	svc := NewFeedService(d, nil, nil, nil)
	report, err := svc.GetFeedsHealth(ctx, 90)
	if err != nil {
		t.Fatalf("GetFeedsHealth: %v", err)
	}
	if report.Summary.Total != 4 || report.Summary.Healthy != 1 || report.Summary.Failing != 1 || report.Summary.Stale != 1 || report.Summary.Paused != 1 {
		t.Fatalf("unexpected summary: %+v", report.Summary)
	}
}
