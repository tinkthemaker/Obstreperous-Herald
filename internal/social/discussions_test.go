package social

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHNDiscussionConnectorMatchesCanonicalURLOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hits":[
			{"objectID":"123","title":"Exact Match","url":"https://www.example.com/post/","author":"pg","points":200,"num_comments":55,"created_at":"2026-12-26T01:00:00Z"},
			{"objectID":"456","title":"Wrong Path","url":"https://example.com/other","author":"bob","points":10,"num_comments":2,"created_at":"2026-12-26T01:00:00Z"}
		]}`))
	}))
	defer srv.Close()

	conn := NewHNConnector(DiscussionOptions{BaseURL: srv.URL, HTTPClient: srv.Client()})
	res, err := conn.SearchBacklinks(context.Background(), SourceConfig{}, "https://example.com/post", 10)
	if err != nil {
		t.Fatalf("HN SearchBacklinks: %v", err)
	}
	if len(res.Posts) != 1 || res.Posts[0].RemoteID != "123" || res.Posts[0].LikeCount != 200 {
		t.Fatalf("unexpected HN results: %+v", res.Posts)
	}
}

func TestLobstersDiscussionConnectorMatchesCanonicalURLOnly(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[
			{"short_id":"abc123","title":"Great Read","url":"https://example.com/post/","comments_url":"https://lobste.rs/s/abc123/great_read","submitter_user":"alice","score":42,"comment_count":19,"created_at":"2026-12-26T02:00:00Z"},
			{"short_id":"xyz999","title":"Unrelated","url":"https://example.com/different","submitter_user":"eve","score":1,"comment_count":0,"created_at":"2026-12-26T02:00:00Z"}
		]`))
	}))
	defer srv.Close()

	conn := NewLobstersConnector(DiscussionOptions{BaseURL: srv.URL, HTTPClient: srv.Client()})
	for _, rawURL := range []string{"https://example.com/post", "https://www.example.com/post"} {
		res, err := conn.SearchBacklinks(context.Background(), SourceConfig{}, rawURL, 10)
		if err != nil {
			t.Fatalf("Lobsters SearchBacklinks(%s): %v", rawURL, err)
		}
		if len(res.Posts) != 1 || res.Posts[0].RemoteID != "abc123" || res.Posts[0].ReplyCount != 19 {
			t.Fatalf("unexpected Lobsters results for %s: %+v", rawURL, res.Posts)
		}
	}
	if len(paths) != 2 || paths[0] != "/domains/example.com.json" || paths[1] != "/domains/example.com.json" {
		t.Fatalf("unexpected Lobsters request paths: %v", paths)
	}
}

func TestLobstersDiscussionConnectorTreats404AsEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()

	conn := NewLobstersConnector(DiscussionOptions{BaseURL: srv.URL, HTTPClient: srv.Client()})
	res, err := conn.SearchBacklinks(context.Background(), SourceConfig{}, "https://unknown.example/post", 10)
	if err != nil {
		t.Fatalf("expected nil error on 404, got %v", err)
	}
	if len(res.Posts) != 0 || res.HitsTotal != 0 {
		t.Fatalf("expected empty result on 404, got %+v", res)
	}
}
