package social

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	defaultHNBaseURL       = "https://hn.algolia.com"
	defaultLobstersBaseURL = "https://lobste.rs"
)

// DiscussionOptions configures the public Hacker News or Lobsters connector.
type DiscussionOptions struct {
	BaseURL    string
	HTTPClient *http.Client
}

// HNConnector searches Hacker News discussions via Algolia's public API.
type HNConnector struct {
	baseURL string
	client  *http.Client
}

// NewHNConnector builds a Hacker News backlink connector.
func NewHNConnector(opts DiscussionOptions) *HNConnector {
	base := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if base == "" {
		base = defaultHNBaseURL
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &HNConnector{baseURL: base, client: client}
}

func (c *HNConnector) Platform() string { return "hn" }

func (c *HNConnector) Capabilities() Capabilities {
	return Capabilities{HasBacklinks: true}
}

func (c *HNConnector) SyncFollows(context.Context, SourceConfig) ([]NormalizedAccount, error) {
	return nil, nil
}

func (c *HNConnector) PollTimeline(context.Context, SourceConfig, string, *time.Time) (TimelinePage, error) {
	return TimelinePage{}, nil
}

func (c *HNConnector) SearchBacklinks(ctx context.Context, _ SourceConfig, canonicalURL string, limit int) (BacklinkResult, error) {
	target := normalizeMatchURL(canonicalURL)
	if target == "" {
		return BacklinkResult{}, nil
	}
	if limit <= 0 || limit > 25 {
		limit = 10
	}
	q := url.Values{
		"query":                       {canonicalURL},
		"restrictSearchableAttributes": {"url"},
		"tags":                        {"story"},
		"hitsPerPage":                 {fmt.Sprintf("%d", limit)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/api/v1/search?"+q.Encode(), nil)
	if err != nil {
		return BacklinkResult{}, err
	}
	req.Header.Set("User-Agent", "Edition/1.0")
	resp, err := c.client.Do(req)
	if err != nil {
		return BacklinkResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return BacklinkResult{}, fmt.Errorf("hn search HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return BacklinkResult{}, err
	}
	var payload struct {
		Hits []struct {
			ObjectID    string `json:"objectID"`
			Title       string `json:"title"`
			URL         string `json:"url"`
			Author      string `json:"author"`
			Points      int    `json:"points"`
			NumComments int    `json:"num_comments"`
			CreatedAt   string `json:"created_at"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return BacklinkResult{}, err
	}
	posts := make([]NormalizedPost, 0, len(payload.Hits))
	for _, hit := range payload.Hits {
		if hit.ObjectID == "" || normalizeMatchURL(hit.URL) != target {
			continue
		}
		postedAt, _ := time.Parse(time.RFC3339, hit.CreatedAt)
		author := strings.TrimSpace(hit.Author)
		if author == "" {
			author = "unknown"
		}
		posts = append(posts, NormalizedPost{
			Platform:   "hn",
			RemoteID:   hit.ObjectID,
			PostURL:    "https://news.ycombinator.com/item?id=" + url.QueryEscape(hit.ObjectID),
			SourceKind: "backlink",
			Author: NormalizedAccount{
				Platform:    "hn",
				RemoteID:    author,
				Handle:      author,
				DisplayName: author,
				ProfileURL:  "https://news.ycombinator.com/user?id=" + url.QueryEscape(author),
			},
			Text:         hit.Title,
			OutboundURLs: []ExtractedLink{{URL: hit.URL, Title: hit.Title}},
			LikeCount:    hit.Points,
			ReplyCount:   hit.NumComments,
			PostedAt:     postedAt.UTC(),
		})
	}
	return BacklinkResult{Posts: posts, HitsTotal: len(posts)}, nil
}

// LobstersConnector searches Lobsters discussions via its public JSON domain endpoint.
type LobstersConnector struct {
	baseURL string
	client  *http.Client
}

// NewLobstersConnector builds a Lobsters backlink connector.
func NewLobstersConnector(opts DiscussionOptions) *LobstersConnector {
	base := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if base == "" {
		base = defaultLobstersBaseURL
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	return &LobstersConnector{baseURL: base, client: client}
}

func (c *LobstersConnector) Platform() string { return "lobsters" }

func (c *LobstersConnector) Capabilities() Capabilities {
	return Capabilities{HasBacklinks: true}
}

func (c *LobstersConnector) SyncFollows(context.Context, SourceConfig) ([]NormalizedAccount, error) {
	return nil, nil
}

func (c *LobstersConnector) PollTimeline(context.Context, SourceConfig, string, *time.Time) (TimelinePage, error) {
	return TimelinePage{}, nil
}

func (c *LobstersConnector) SearchBacklinks(ctx context.Context, _ SourceConfig, canonicalURL string, limit int) (BacklinkResult, error) {
	target := normalizeMatchURL(canonicalURL)
	if target == "" {
		return BacklinkResult{}, nil
	}
	parsed, err := url.Parse(strings.TrimSpace(canonicalURL))
	if err != nil {
		return BacklinkResult{}, nil
	}
	domain := strings.ToLower(strings.TrimPrefix(parsed.Hostname(), "www."))
	if domain == "" {
		return BacklinkResult{}, nil
	}
	if limit <= 0 || limit > 25 {
		limit = 10
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/domains/"+url.PathEscape(domain)+".json", nil)
	if err != nil {
		return BacklinkResult{}, err
	}
	req.Header.Set("User-Agent", "Edition/1.0")
	resp, err := c.client.Do(req)
	if err != nil {
		return BacklinkResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// Lobsters returns 404 for domains with zero submissions.
		return BacklinkResult{}, nil
	}
	if resp.StatusCode != http.StatusOK {
		return BacklinkResult{}, fmt.Errorf("lobsters domain lookup HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return BacklinkResult{}, err
	}
	var hits []struct {
		ShortID      string `json:"short_id"`
		Title        string `json:"title"`
		URL          string `json:"url"`
		CommentsURL  string `json:"comments_url"`
		Submitter    string `json:"submitter_user"`
		Score        int    `json:"score"`
		CommentCount int    `json:"comment_count"`
		CreatedAt    string `json:"created_at"`
	}
	if err := json.Unmarshal(body, &hits); err != nil {
		return BacklinkResult{}, err
	}
	posts := make([]NormalizedPost, 0, len(hits))
	for _, hit := range hits {
		if len(posts) >= limit {
			break
		}
		if hit.ShortID == "" || normalizeMatchURL(hit.URL) != target {
			continue
		}
		postedAt, _ := time.Parse(time.RFC3339, hit.CreatedAt)
		author := strings.TrimSpace(hit.Submitter)
		if author == "" {
			author = "unknown"
		}
		commentsURL := strings.TrimSpace(hit.CommentsURL)
		if commentsURL == "" {
			commentsURL = "https://lobste.rs/s/" + url.PathEscape(hit.ShortID)
		}
		posts = append(posts, NormalizedPost{
			Platform:   "lobsters",
			RemoteID:   hit.ShortID,
			PostURL:    commentsURL,
			SourceKind: "backlink",
			Author: NormalizedAccount{
				Platform:    "lobsters",
				RemoteID:    author,
				Handle:      author,
				DisplayName: author,
				ProfileURL:  "https://lobste.rs/~" + url.PathEscape(author),
			},
			Text:         hit.Title,
			OutboundURLs: []ExtractedLink{{URL: hit.URL, Title: hit.Title}},
			LikeCount:    hit.Score,
			ReplyCount:   hit.CommentCount,
			PostedAt:     postedAt.UTC(),
		})
	}
	return BacklinkResult{Posts: posts, HitsTotal: len(posts)}, nil
}

// normalizeMatchURL lowercases scheme/host, strips fragment, and trims trailing
// slash so discussion connectors only attach exact matching story URLs.
func normalizeMatchURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := strings.ToLower(strings.TrimPrefix(u.Host, "www."))
	path := strings.TrimRight(u.Path, "/")
	out := host + path
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	return out
}
