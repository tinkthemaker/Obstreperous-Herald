package service

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/obra/edition/internal/db"
)

const (
	outFeedDefaultLimit = 50
	outFeedMaxLimit     = 100
)

// OutFeedService renders authenticated outbound Atom 1.0 feeds for editions,
// saved bookmarks, and topic streams.
type OutFeedService struct {
	db        *db.DB
	editions  *EditionService
	publicURL string
}

// NewOutFeedService builds an OutFeedService backed by d.
func NewOutFeedService(d *db.DB, editions *EditionService, publicURL string) *OutFeedService {
	if editions == nil {
		editions = NewEditionService(d, nil, false)
	}
	return &OutFeedService{
		db:        d,
		editions:  editions,
		publicURL: strings.TrimRight(strings.TrimSpace(publicURL), "/"),
	}
}

type atomFeed struct {
	XMLName xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	Title   string      `xml:"title"`
	ID      string      `xml:"id"`
	Updated string      `xml:"updated"`
	Author  *atomAuthor `xml:"author,omitempty"`
	Link    []atomLink  `xml:"link,omitempty"`
	Entries []atomEntry `xml:"entry,omitempty"`
}

type atomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr,omitempty"`
	Type string `xml:"type,attr,omitempty"`
}

type atomAuthor struct {
	Name string `xml:"name"`
}

type atomContent struct {
	Type string `xml:"type,attr"`
	Body string `xml:",chardata"`
}

type atomEntry struct {
	Title     string       `xml:"title"`
	ID        string       `xml:"id"`
	Updated   string       `xml:"updated"`
	Published string       `xml:"published,omitempty"`
	Author    *atomAuthor  `xml:"author,omitempty"`
	Link      []atomLink   `xml:"link,omitempty"`
	Summary   string       `xml:"summary,omitempty"`
	Content   *atomContent `xml:"content,omitempty"`
}

// EditionsAtom renders recent dated editions as Atom 1.0 XML.
func (s *OutFeedService) EditionsAtom(ctx context.Context, cadence string, limit int) ([]byte, error) {
	if limit <= 0 {
		limit = 20
	} else if limit > 50 {
		limit = 50
	}
	summaries, err := s.editions.ListEditionsByCadence(ctx, cadence, limit)
	if err != nil {
		return nil, err
	}
	feed := atomFeed{
		Title:   "Edition — Front Page Digests",
		ID:      s.feedID("editions"),
		Updated: time.Now().UTC().Format(time.RFC3339),
		Author:  &atomAuthor{Name: "Edition"},
	}
	if s.publicURL != "" {
		feed.Link = []atomLink{{Href: s.publicURL, Rel: "alternate"}}
	}
	for i, sum := range summaries {
		if i == 0 {
			feed.Updated = sum.CreatedAt.UTC().Format(time.RFC3339)
		}
		ed, err := s.editions.GetEdition(ctx, sum.ID)
		if err != nil {
			continue
		}
		entry := atomEntry{
			Title:     ed.Title,
			ID:        fmt.Sprintf("%s:edition:%d", s.feedID("editions"), ed.ID),
			Updated:   ed.CreatedAt.UTC().Format(time.RFC3339),
			Published: ed.PeriodEnd.UTC().Format(time.RFC3339),
			Summary:   ed.SummaryMD,
		}
		if ed.SummaryHTML != "" {
			entry.Content = &atomContent{Type: "html", Body: ed.SummaryHTML}
		}
		if s.publicURL != "" {
			entry.Link = []atomLink{{Href: s.publicURL, Rel: "alternate"}}
		}
		feed.Entries = append(feed.Entries, entry)
	}
	return marshalAtom(feed)
}

// SavedAtom renders saved bookmarks ordered by saved_at DESC as Atom 1.0 XML.
func (s *OutFeedService) SavedAtom(ctx context.Context, limit int) ([]byte, error) {
	if limit <= 0 {
		limit = outFeedDefaultLimit
	} else if limit > outFeedMaxLimit {
		limit = outFeedMaxLimit
	}
	rows, err := s.db.Query(ctx, `
		SELECT a.id, a.title, a.url, COALESCE(a.author, ''), COALESCE(a.content_text, ''),
		       COALESCE(a.extracted_text, ''),
		       CASE WHEN a.state_updated_at > COALESCE(a.saved_at, '') THEN a.state_updated_at ELSE COALESCE(a.saved_at, a.published_at) END,
		       a.published_at
		FROM articles a
		WHERE a.is_saved = 1
		ORDER BY COALESCE(a.saved_at, a.published_at) DESC, a.id DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list saved outfeed: %w", err)
	}
	defer rows.Close()

	return s.scanArticlesAtom(rows, "Edition — Saved Articles", s.feedID("saved"))
}

// TopicAtom renders recent articles assigned to active topic slug as Atom 1.0 XML.
func (s *OutFeedService) TopicAtom(ctx context.Context, slug string, limit int) ([]byte, error) {
	slug = strings.TrimSpace(slug)
	if slug == "" {
		return nil, ErrInvalidInput
	}
	if limit <= 0 {
		limit = outFeedDefaultLimit
	} else if limit > outFeedMaxLimit {
		limit = outFeedMaxLimit
	}
	var topicID int64
	var topicName string
	err := s.db.QueryRow(ctx, `
		SELECT id, name FROM topics WHERE slug = ? AND status = 'active'`, slug).Scan(&topicID, &topicName)
	if errors.Is(err, db.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load topic %q: %w", slug, err)
	}

	rows, err := s.db.Query(ctx, `
		SELECT a.id, a.title, a.url, COALESCE(a.author, ''), COALESCE(a.content_text, ''),
		       COALESCE(a.extracted_text, ''), a.published_at, a.published_at
		FROM articles a
		JOIN feeds f ON f.id = a.feed_id
		JOIN article_topics at ON at.article_id = a.id
		WHERE at.topic_id = ? AND f.kind != 'manual' AND f.unsubscribed_at IS NULL
		ORDER BY a.published_at DESC, a.id DESC
		LIMIT ?`, topicID, limit)
	if err != nil {
		return nil, fmt.Errorf("list topic %q outfeed: %w", slug, err)
	}
	defer rows.Close()

	return s.scanArticlesAtom(rows, "Edition — "+topicName, s.feedID("topic:"+slug))
}

func (s *OutFeedService) scanArticlesAtom(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}, title, feedID string) ([]byte, error) {
	feed := atomFeed{
		Title:   title,
		ID:      feedID,
		Updated: time.Now().UTC().Format(time.RFC3339),
		Author:  &atomAuthor{Name: "Edition"},
	}
	if s.publicURL != "" {
		feed.Link = []atomLink{{Href: s.publicURL, Rel: "alternate"}}
	}
	first := true
	for rows.Next() {
		var (
			id            int64
			itemTitle     string
			itemURL       string
			author        string
			contentText   string
			extractedText string
			updatedAt     time.Time
			publishedAt   time.Time
		)
		if err := rows.Scan(&id, &itemTitle, &itemURL, &author, &contentText, &extractedText,
			db.ScanTime(&updatedAt), db.ScanTime(&publishedAt)); err != nil {
			return nil, fmt.Errorf("scan outfeed article: %w", err)
		}
		if first {
			feed.Updated = updatedAt.UTC().Format(time.RFC3339)
			first = false
		}
		body := strings.TrimSpace(extractedText)
		if body == "" {
			body = strings.TrimSpace(contentText)
		}
		entry := atomEntry{
			Title:     itemTitle,
			ID:        fmt.Sprintf("%s:article:%d", feedID, id),
			Updated:   updatedAt.UTC().Format(time.RFC3339),
			Published: publishedAt.UTC().Format(time.RFC3339),
			Summary:   truncateOutfeedSummary(body, 400),
		}
		if itemURL != "" {
			entry.Link = []atomLink{{Href: itemURL, Rel: "alternate"}}
		}
		if author != "" {
			entry.Author = &atomAuthor{Name: author}
		}
		if body != "" {
			entry.Content = &atomContent{Type: "text", Body: body}
		}
		feed.Entries = append(feed.Entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return marshalAtom(feed)
}

func (s *OutFeedService) feedID(suffix string) string {
	if s.publicURL != "" {
		return s.publicURL + "/feeds/out/" + suffix
	}
	return "urn:edition:feed:" + suffix
}

func marshalAtom(feed atomFeed) ([]byte, error) {
	body, err := xml.MarshalIndent(feed, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode atom feed: %w", err)
	}
	return append([]byte(xml.Header), body...), nil
}

func truncateOutfeedSummary(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(r[:maxRunes])) + "..."
}
