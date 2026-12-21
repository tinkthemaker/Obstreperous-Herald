package service_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/jobs"
	"github.com/obra/edition/internal/service"
)

func TestEditionServiceLatestEnrichmentListAndRefreshDedupe(t *testing.T) {
	d := db.NewTestDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// AI disabled and no queue: GetLatest still returns a clean envelope and
	// refresh reports the capability as unavailable.
	disabled := service.NewEditionService(d, nil, false)
	resp, err := disabled.GetLatest(ctx)
	if err != nil {
		t.Fatalf("GetLatest with AI disabled: %v", err)
	}
	if resp.Edition != nil || resp.Generating || resp.AIEnabled {
		t.Fatalf("GetLatest with AI disabled = %+v, want nil edition, not generating, AI disabled", resp)
	}
	if _, err := disabled.RequestRefresh(ctx); !errors.Is(err, service.ErrUnavailable) {
		t.Fatalf("RequestRefresh with AI disabled error = %v, want ErrUnavailable", err)
	}

	// AI enabled but no queue is also unavailable.
	if _, err := service.NewEditionService(d, nil, true).RequestRefresh(ctx); !errors.Is(err, service.ErrUnavailable) {
		t.Fatalf("RequestRefresh without a queue error = %v, want ErrUnavailable", err)
	}

	queue := jobs.NewQueue(d)
	enabled := service.NewEditionService(d, queue, true)

	status, err := enabled.RequestRefresh(ctx)
	if err != nil {
		t.Fatalf("RequestRefresh: %v", err)
	}
	if status != "queued" {
		t.Fatalf("first RequestRefresh status = %q, want queued", status)
	}
	var pending int
	if err := d.WriteQueryRow(ctx,
		`SELECT count(*) FROM jobs WHERE kind = ? AND status = 'pending'`,
		jobs.KindEditionGenerate).Scan(&pending); err != nil {
		t.Fatalf("count pending edition jobs: %v", err)
	}
	if pending != 1 {
		t.Fatalf("pending edition jobs = %d, want 1", pending)
	}

	status, err = enabled.RequestRefresh(ctx)
	if err != nil {
		t.Fatalf("second RequestRefresh: %v", err)
	}
	if status != "already_running" {
		t.Fatalf("second RequestRefresh status = %q, want already_running", status)
	}

	resp, err = enabled.GetLatest(ctx)
	if err != nil {
		t.Fatalf("GetLatest while generating: %v", err)
	}
	if resp.Edition != nil || !resp.Generating || !resp.AIEnabled {
		t.Fatalf("GetLatest while generating = %+v, want nil edition, generating, AI enabled", resp)
	}

	// A finished job no longer blocks a fresh refresh.
	if _, err := d.Exec(ctx, `UPDATE jobs SET status = 'done'`); err != nil {
		t.Fatalf("mark edition jobs done: %v", err)
	}
	resp, err = enabled.GetLatest(ctx)
	if err != nil {
		t.Fatalf("GetLatest after job finishes: %v", err)
	}
	if resp.Generating {
		t.Fatal("GetLatest still reports generating after the job finished")
	}
	status, err = enabled.RequestRefresh(ctx)
	if err != nil {
		t.Fatalf("RequestRefresh after job finishes: %v", err)
	}
	if status != "queued" {
		t.Fatalf("RequestRefresh after job finishes status = %q, want queued", status)
	}
	if _, err := d.Exec(ctx, `UPDATE jobs SET status = 'done'`); err != nil {
		t.Fatalf("mark requeued edition jobs done: %v", err)
	}

	// Seed a topic with two unread standalone articles and a dated edition
	// snapshot for it.
	var topicID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO topics (slug, name, description) VALUES ('ai', 'AI', 'AI news') RETURNING id`).
		Scan(&topicID); err != nil {
		t.Fatalf("seed topic: %v", err)
	}
	var feedID int64
	if err := d.WriteQueryRow(ctx,
		`INSERT INTO feeds (title, url) VALUES ('Alpha News', 'https://alpha.example/rss') RETURNING id`).
		Scan(&feedID); err != nil {
		t.Fatalf("seed feed: %v", err)
	}
	articleIDs := make([]int64, 0, 2)
	for _, title := range []string{"First AI story", "Second AI story"} {
		var articleID int64
		if err := d.WriteQueryRow(ctx, `
			INSERT INTO articles (feed_id, guid, url, title, content_text, published_at)
			VALUES (?, ?, ?, ?, ?, ?)
			RETURNING id`,
			feedID, title, "https://alpha.example/"+title, title, "Text for "+title,
			db.FormatTime(time.Now().UTC())).Scan(&articleID); err != nil {
			t.Fatalf("seed article %q: %v", title, err)
		}
		if _, err := d.Exec(ctx,
			`INSERT INTO article_topics (article_id, topic_id, confidence) VALUES (?, ?, 0.9)`,
			articleID, topicID); err != nil {
			t.Fatalf("tag article %d: %v", articleID, err)
		}
		articleIDs = append(articleIDs, articleID)
	}

	periodStart := time.Date(2026, 11, 27, 15, 0, 0, 0, time.UTC)
	periodEnd := time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC)
	var editionID int64
	if err := d.WriteQueryRow(ctx, `
		INSERT INTO editions (
			cadence, title, period_start, period_end,
			summary_md, summary_html, source_article_count
		) VALUES ('edition', 'Sunday, Nov 29 · Afternoon Edition', ?, ?,
			'The latest edition summary.', '<p>The latest edition summary.</p>', 2)
		RETURNING id`, db.FormatTime(periodStart), db.FormatTime(periodEnd)).Scan(&editionID); err != nil {
		t.Fatalf("seed edition: %v", err)
	}
	var briefID int64
	if err := d.WriteQueryRow(ctx, `
		INSERT INTO edition_topic_briefs (
			edition_id, topic_id, topic_name, topic_slug, topic_source,
			sort_order, summary_md, summary_html, cited_article_ids, story_count
		) VALUES (?, ?, 'AI', 'ai', 'auto', 0,
			'AI brief markdown.', '<p>AI brief markdown.</p>', ?, 2)
		RETURNING id`, editionID, topicID, db.JSONInt64s([]int64{articleIDs[0]})).Scan(&briefID); err != nil {
		t.Fatalf("seed edition brief: %v", err)
	}

	resp, err = enabled.GetLatest(ctx)
	if err != nil {
		t.Fatalf("GetLatest with a seeded edition: %v", err)
	}
	if resp.Edition == nil {
		t.Fatal("GetLatest returned a nil edition, want the seeded edition")
	}
	if resp.Edition.ID != editionID {
		t.Fatalf("latest edition ID = %d, want %d", resp.Edition.ID, editionID)
	}
	if resp.Edition.Cadence != "edition" || resp.Edition.Title != "Sunday, Nov 29 · Afternoon Edition" {
		t.Fatalf("latest edition = %+v, want cadence edition and seeded title", resp.Edition.EditionSummary)
	}
	if !resp.Edition.PeriodStart.Equal(periodStart) || !resp.Edition.PeriodEnd.Equal(periodEnd) {
		t.Fatalf("latest edition period = %v..%v, want %v..%v",
			resp.Edition.PeriodStart, resp.Edition.PeriodEnd, periodStart, periodEnd)
	}
	if len(resp.Edition.TopicBriefs) != 1 {
		t.Fatalf("latest edition topic briefs = %d, want 1", len(resp.Edition.TopicBriefs))
	}
	brief := resp.Edition.TopicBriefs[0]
	if brief.ID != briefID || brief.EditionID != editionID {
		t.Fatalf("brief ids = (%d, %d), want (%d, %d)", brief.ID, brief.EditionID, briefID, editionID)
	}
	if brief.TopicID == nil || *brief.TopicID != topicID {
		t.Fatalf("brief topic_id = %v, want %d", brief.TopicID, topicID)
	}
	if brief.UnreadCount != 2 {
		t.Fatalf("brief unread_count = %d, want 2 live unread articles", brief.UnreadCount)
	}
	if brief.IsDimmed || brief.FeedbackValue != 0 {
		t.Fatalf("brief dimmed=%v feedback=%d, want false and 0", brief.IsDimmed, brief.FeedbackValue)
	}
	if !reflect.DeepEqual(brief.CitedArticleIDs, []int64{articleIDs[0]}) {
		t.Fatalf("brief cited ids = %v, want [%d]", brief.CitedArticleIDs, articleIDs[0])
	}

	got, err := enabled.GetEdition(ctx, editionID)
	if err != nil {
		t.Fatalf("GetEdition: %v", err)
	}
	if got.ID != editionID || len(got.TopicBriefs) != 1 || got.TopicBriefs[0].UnreadCount != 2 {
		t.Fatalf("GetEdition = %+v, want the seeded edition with live unread count", got)
	}
	if _, err := enabled.GetEdition(ctx, editionID+9999); !errors.Is(err, service.ErrNotFound) {
		t.Fatalf("GetEdition missing error = %v, want ErrNotFound", err)
	}

	list, err := enabled.ListEditions(ctx, 0)
	if err != nil {
		t.Fatalf("ListEditions: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("ListEditions returned %d editions, want 1", len(list))
	}
	if list[0].ID != editionID || list[0].Cadence != "edition" || list[0].SourceArticleCount != 2 {
		t.Fatalf("listed edition = %+v, want the seeded edition header", list[0])
	}
	if list, err = enabled.ListEditions(ctx, 5); err != nil {
		t.Fatalf("ListEditions with limit: %v", err)
	} else if len(list) != 1 {
		t.Fatalf("ListEditions with limit returned %d editions, want 1", len(list))
	}

	if got, err = enabled.GetLatestEditionIfNewer(ctx, nil); err != nil {
		t.Fatalf("GetLatestEditionIfNewer(nil): %v", err)
	} else if got == nil || got.ID != editionID {
		t.Fatalf("GetLatestEditionIfNewer(nil) = %+v, want edition %d", got, editionID)
	}
	createdAt := resp.Edition.CreatedAt
	before := createdAt.Add(-time.Hour)
	if got, err = enabled.GetLatestEditionIfNewer(ctx, &before); err != nil {
		t.Fatalf("GetLatestEditionIfNewer(before): %v", err)
	} else if got == nil || got.ID != editionID {
		t.Fatalf("GetLatestEditionIfNewer(before) = %+v, want edition %d", got, editionID)
	}
	after := createdAt.Add(time.Hour)
	if got, err = enabled.GetLatestEditionIfNewer(ctx, &after); err != nil {
		t.Fatalf("GetLatestEditionIfNewer(after): %v", err)
	} else if got != nil {
		t.Fatalf("GetLatestEditionIfNewer(after) = %+v, want nil", got)
	}

	// Live dimming is reflected without touching the immutable snapshot.
	if _, err := d.Exec(ctx,
		`INSERT INTO feedback (target_type, target_id, value) VALUES ('topic', ?, -1)`, topicID); err != nil {
		t.Fatalf("dim topic: %v", err)
	}
	resp, err = enabled.GetLatest(ctx)
	if err != nil {
		t.Fatalf("GetLatest after dimming: %v", err)
	}
	brief = resp.Edition.TopicBriefs[0]
	if !brief.IsDimmed || brief.FeedbackValue != -1 {
		t.Fatalf("brief dimmed=%v feedback=%d after dimming, want true and -1", brief.IsDimmed, brief.FeedbackValue)
	}
	if brief.UnreadCount != 2 {
		t.Fatalf("brief unread_count after dimming = %d, want 2", brief.UnreadCount)
	}

	// Deleting the topic must not break historical reads: the brief keeps its
	// snapshot fields and topic_id becomes NULL.
	if _, err := d.Exec(ctx, `DELETE FROM topics WHERE id = ?`, topicID); err != nil {
		t.Fatalf("delete topic: %v", err)
	}
	got, err = enabled.GetEdition(ctx, editionID)
	if err != nil {
		t.Fatalf("GetEdition after topic delete: %v", err)
	}
	if len(got.TopicBriefs) != 1 {
		t.Fatalf("topic briefs after topic delete = %d, want 1", len(got.TopicBriefs))
	}
	brief = got.TopicBriefs[0]
	if brief.TopicID != nil {
		t.Fatalf("brief topic_id after delete = %v, want nil", *brief.TopicID)
	}
	if brief.TopicName != "AI" || brief.TopicSlug != "ai" || brief.TopicSource != "auto" {
		t.Fatalf("brief snapshot after delete = %+v, want preserved AI snapshot", brief)
	}
	if brief.UnreadCount != 0 || brief.IsDimmed || brief.FeedbackValue != 0 {
		t.Fatalf("brief live state after delete = unread %d, dimmed %v, feedback %d, want zeros",
			brief.UnreadCount, brief.IsDimmed, brief.FeedbackValue)
	}

	resp, err = enabled.GetLatest(ctx)
	if err != nil {
		t.Fatalf("GetLatest after topic delete: %v", err)
	}
	if resp.Edition == nil || resp.Edition.ID != editionID {
		t.Fatalf("GetLatest after topic delete = %+v, want the historical edition", resp)
	}
}

// A generation job waiting out a provider outage must not make Refresh a no-op
// or show the edition as generating until the next retry.
func TestRequestRefreshRunsDelayedEditionNow(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	s := service.NewEditionService(d, jobs.NewQueue(d), true)
	if _, err := d.Exec(ctx, `INSERT INTO jobs (kind, payload, transient_attempts, run_after) VALUES (?, '{}', 9, ?)`,
		jobs.KindEditionGenerate, db.FormatTime(time.Now().Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if resp, err := s.GetLatest(ctx); err != nil || resp.Generating {
		t.Fatalf("GetLatest = %+v, %v; want not generating while the job is delayed", resp, err)
	}
	if status, err := s.RequestRefresh(ctx); err != nil || status != "queued" {
		t.Fatalf("RequestRefresh = %q, %v; want queued", status, err)
	}
	var total, due int
	if err := d.QueryRow(ctx, `SELECT count(*), count(*) FILTER (WHERE run_after <= ?) FROM jobs`, db.Now()).Scan(&total, &due); err != nil {
		t.Fatal(err)
	}
	if total != 1 || due != 1 {
		t.Fatalf("jobs = %d with %d due, want the one delayed job made due", total, due)
	}
	if status, err := s.RequestRefresh(ctx); err != nil || status != "already_running" {
		t.Fatalf("second RequestRefresh = %q, %v; want already_running", status, err)
	}
}
