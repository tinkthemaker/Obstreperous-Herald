package service

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/obra/edition/internal/db"
)

// ExportMarkdown renders one saved article as Markdown with YAML frontmatter
// suitable for Obsidian or archival storage. Unsaved or missing articles return
// ErrNotFound.
func (s *SavedService) ExportMarkdown(ctx context.Context, articleID int64) (string, string, error) {
	var (
		title         string
		articleURL    string
		author        string
		feedTitle     string
		contentText   string
		extractedText string
		sourceMetaRaw string
		publishedAt   time.Time
		savedAt       *time.Time
	)
	err := s.db.QueryRow(ctx, `
		SELECT a.title, a.url, COALESCE(a.author, ''), f.title,
		       COALESCE(a.content_text, ''), COALESCE(a.extracted_text, ''),
		       COALESCE(a.source_meta, 'null'), a.published_at, a.saved_at
		FROM articles a
		JOIN feeds f ON f.id = a.feed_id
		WHERE a.id = ? AND a.is_saved = 1`, articleID).Scan(
		&title, &articleURL, &author, &feedTitle,
		&contentText, &extractedText, &sourceMetaRaw,
		db.ScanTime(&publishedAt), db.ScanNullTime(&savedAt),
	)
	if errors.Is(err, db.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("load saved article %d for markdown: %w", articleID, err)
	}

	topicRows, err := s.db.Query(ctx, `
		SELECT t.name
		FROM article_topics at
		JOIN topics t ON t.id = at.topic_id
		WHERE at.article_id = ?
		ORDER BY lower(t.name), t.id`, articleID)
	if err != nil {
		return "", "", fmt.Errorf("load saved article %d topics: %w", articleID, err)
	}
	topics := make([]string, 0)
	for topicRows.Next() {
		var name string
		if err := topicRows.Scan(&name); err != nil {
			topicRows.Close()
			return "", "", fmt.Errorf("scan topic for markdown: %w", err)
		}
		topics = append(topics, name)
	}
	topicRows.Close()
	if err := topicRows.Err(); err != nil {
		return "", "", err
	}

	meta := decodeSavedMeta(sourceMetaRaw)
	note := ""
	if n, ok := meta["note"].(string); ok {
		note = strings.TrimSpace(n)
	}
	tagList := make([]string, 0)
	if rawTags, ok := meta["tags"].([]any); ok {
		for _, item := range rawTags {
			if str, ok := item.(string); ok && strings.TrimSpace(str) != "" {
				tagList = append(tagList, strings.TrimSpace(str))
			}
		}
	}

	dateRef := publishedAt.UTC()
	if savedAt != nil {
		dateRef = savedAt.UTC()
	}

	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "title: %s\n", strconv.Quote(title))
	fmt.Fprintf(&b, "url: %s\n", strconv.Quote(articleURL))
	if feedTitle != "" {
		fmt.Fprintf(&b, "source: %s\n", strconv.Quote(feedTitle))
	}
	if author != "" {
		fmt.Fprintf(&b, "author: %s\n", strconv.Quote(author))
	}
	fmt.Fprintf(&b, "published: %s\n", strconv.Quote(publishedAt.UTC().Format(time.RFC3339)))
	if savedAt != nil {
		fmt.Fprintf(&b, "saved: %s\n", strconv.Quote(savedAt.UTC().Format(time.RFC3339)))
	}
	if len(topics) > 0 {
		b.WriteString("topics:\n")
		for _, t := range topics {
			fmt.Fprintf(&b, "  - %s\n", strconv.Quote(t))
		}
	}
	if len(tagList) > 0 {
		b.WriteString("tags:\n")
		for _, t := range tagList {
			fmt.Fprintf(&b, "  - %s\n", strconv.Quote(t))
		}
	}
	b.WriteString("---\n\n")
	fmt.Fprintf(&b, "# %s\n", strings.TrimSpace(title))
	if note != "" {
		fmt.Fprintf(&b, "\n> Note: %s\n", strings.ReplaceAll(note, "\n", "\n> "))
	}
	body := strings.TrimSpace(extractedText)
	if body == "" {
		body = strings.TrimSpace(contentText)
	}
	if body != "" {
		fmt.Fprintf(&b, "\n%s\n", body)
	}

	filename := fmt.Sprintf("%s-%s.md", dateRef.Format("2006-01-02"), markdownSlug(title))
	return filename, b.String(), nil
}

func markdownSlug(title string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(title) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		case unicode.IsSpace(r) || r == '-' || r == '_' || r == '/':
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		}
		if b.Len() >= 52 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return "saved-article"
	}
	return slug
}
