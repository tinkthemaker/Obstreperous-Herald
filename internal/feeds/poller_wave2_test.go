package feeds

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

type stubEnqueuer struct {
	kinds []string
	keys  []string
}

func (s *stubEnqueuer) Enqueue(_ context.Context, kind, dedupeKey string, _ any) error {
	s.kinds = append(s.kinds, kind)
	s.keys = append(s.keys, dedupeKey)
	return nil
}

type stubDiscoverer struct {
	feeds []model.DiscoveredFeed
	calls int
}

func (s *stubDiscoverer) Discover(_ context.Context, _ string) ([]model.DiscoveredFeed, error) {
	s.calls++
	return s.feeds, nil
}

func TestPollerAppliesRulesBeforeAI(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)

	rss := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>Tech</title><link>https://example.com</link>
<item><guid>1</guid><title>Sponsored: Buy Stuff</title><link>https://example.com/ad</link><description>Buy this product now for cheap deals everywhere online.</description></item>
<item><guid>2</guid><title>Deep Kernel Note</title><link>https://example.com/kernel</link><author>Linus</author><description>Long enough technical summary about kernel scheduling and memory barriers in Linux systems.</description></item>
</channel></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(rss))
	}))
	defer srv.Close()

	var feedID, topicID int64
	if err := d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title) VALUES ('rss', ?, 'Tech') RETURNING id`, srv.URL).Scan(&feedID); err != nil {
		t.Fatalf("insert feed: %v", err)
	}
	if err := d.WriteQueryRow(ctx, `INSERT INTO topics (slug, name, description, source, status) VALUES ('kernel', 'Kernel', 'OS internals', 'manual', 'active') RETURNING id`).Scan(&topicID); err != nil {
		t.Fatalf("insert topic: %v", err)
	}
	if _, err := d.Exec(ctx, `INSERT INTO feed_rules (name, title_regex, action) VALUES ('Drop ads', '(?i)sponsored', 'drop_before_embed')`); err != nil {
		t.Fatalf("insert drop rule: %v", err)
	}
	if _, err := d.Exec(ctx, `INSERT INTO feed_rules (name, feed_id, title_regex, action, action_topic_id) VALUES ('Tag kernel', ?, 'Kernel', 'assign_topic', ?)`, feedID, topicID); err != nil {
		t.Fatalf("insert topic rule: %v", err)
	}
	if _, err := d.Exec(ctx, `INSERT INTO feed_rules (name, author_regex, action) VALUES ('Save Linus', 'Linus', 'auto_save')`); err != nil {
		t.Fatalf("insert save rule: %v", err)
	}

	enq := &stubEnqueuer{}
	poller := NewPoller(d, srv.Client(), enq, 1)
	if err := poller.PollFeedNow(ctx, feedID); err != nil {
		t.Fatalf("PollFeedNow: %v", err)
	}

	var adRead, adExcluded, kSaved bool
	var kID int64
	if err := d.QueryRow(ctx, `SELECT is_read, ai_excluded FROM articles WHERE guid = '1'`).Scan(&adRead, &adExcluded); err != nil {
		t.Fatalf("read ad article: %v", err)
	}
	if err := d.QueryRow(ctx, `SELECT id, is_saved FROM articles WHERE guid = '2'`).Scan(&kID, &kSaved); err != nil {
		t.Fatalf("read kernel article: %v", err)
	}
	if !adRead || !adExcluded {
		t.Fatalf("sponsored article should be auto-marked read and ai_excluded (read=%v excluded=%v)", adRead, adExcluded)
	}
	if !kSaved {
		t.Fatal("kernel article should be auto-saved")
	}
	var assigned int
	if err := d.QueryRow(ctx, `SELECT COUNT(*) FROM article_topics WHERE article_id = ? AND topic_id = ? AND source = 'rule'`, kID, topicID).Scan(&assigned); err != nil || assigned != 1 {
		t.Fatalf("expected rule-sourced topic assigned, count=%d err=%v", assigned, err)
	}
	if len(enq.kinds) != 1 {
		t.Fatalf("expected only 1 AI job (ad skipped), got %v", enq.keys)
	}
}

func TestPollerPermanentRedirectAnd404SelfHealing(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)

	rss := `<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel><title>Moved</title><link>https://example.com</link></channel></rss>`
	mux := http.NewServeMux()
	mux.HandleFunc("/perm", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/new-feed.xml", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/temp", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/new-feed.xml", http.StatusFound)
	})
	mux.HandleFunc("/new-feed.xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(rss))
	})
	mux.HandleFunc("/healed.xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(rss))
	})
	mux.HandleFunc("/gone", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	var permID, tempID, goneID int64
	_ = d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title) VALUES ('rss', ?, 'Perm') RETURNING id`, srv.URL+"/perm").Scan(&permID)
	_ = d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title) VALUES ('rss', ?, 'Temp') RETURNING id`, srv.URL+"/temp").Scan(&tempID)
	_ = d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title, error_count, last_error) VALUES ('rss', ?, 'Gone', 2, 'HTTP 404') RETURNING id`, srv.URL+"/gone").Scan(&goneID)

	disc := &stubDiscoverer{feeds: []model.DiscoveredFeed{{URL: srv.URL + "/healed.xml", Title: "Healed"}}}
	poller := NewPoller(d, srv.Client(), nil, 1).WithDiscoverer(disc)

	// 1. Permanent redirect updates URL.
	if err := poller.PollFeedNow(ctx, permID); err != nil {
		t.Fatalf("poll perm: %v", err)
	}
	var gotPerm string
	_ = d.QueryRow(ctx, `SELECT url FROM feeds WHERE id = ?`, permID).Scan(&gotPerm)
	if gotPerm != srv.URL+"/new-feed.xml" {
		t.Fatalf("perm URL = %q, want %q", gotPerm, srv.URL+"/new-feed.xml")
	}

	// 2. Temporary 302 does NOT update URL.
	if err := poller.PollFeedNow(ctx, tempID); err != nil {
		t.Fatalf("poll temp: %v", err)
	}
	var gotTemp string
	_ = d.QueryRow(ctx, `SELECT url FROM feeds WHERE id = ?`, tempID).Scan(&gotTemp)
	if gotTemp != srv.URL+"/temp" {
		t.Fatalf("temp URL changed to %q, should stay %q", gotTemp, srv.URL+"/temp")
	}

	// 3. 404 on 3rd consecutive failure (error_count=2) auto-heals unambiguous discovery.
	if err := poller.PollFeedNow(ctx, goneID); err != nil {
		t.Fatalf("poll gone: %v", err)
	}
	if disc.calls != 1 {
		t.Fatalf("discover calls = %d, want 1", disc.calls)
	}
	var gotGone string
	_ = d.QueryRow(ctx, `SELECT url FROM feeds WHERE id = ?`, goneID).Scan(&gotGone)
	if gotGone != srv.URL+"/healed.xml" {
		t.Fatalf("gone URL = %q, want %q", gotGone, srv.URL+"/healed.xml")
	}
}
