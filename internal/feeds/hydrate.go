package feeds

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/obra/edition/internal/db"
)

const (
	hydrateTextThreshold = 400
	hydrateTimeout       = 10 * time.Second
	hydrateMaxBodyBytes  = 5 << 20
	hydrateUserAgent     = "Edition/1.0"
)

// Hydrator fetches the readable article behind a feed entry and stores the
// extracted HTML and text alongside it.
type Hydrator struct {
	db     *db.DB
	client *http.Client
}

// NewHydrator builds a Hydrator that uses d for article storage and
// httpClient for fetches. A nil httpClient uses http.DefaultClient.
func NewHydrator(d *db.DB, httpClient *http.Client) *Hydrator {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &Hydrator{db: d, client: httpClient}
}

// ShouldHydrateText reports whether feed content is too short to read on its
// own and is therefore worth fetching from its web page.
func ShouldHydrateText(contentText string) bool {
	return len(strings.TrimSpace(contentText)) < hydrateTextThreshold
}

// ShouldHydrate reports whether a feed entry is too short to read on its own
// and is therefore worth fetching from its web page.
func (h *Hydrator) ShouldHydrate(contentText string) bool {
	return ShouldHydrateText(contentText)
}

// TargetURL picks the URL to hydrate. Linkblog and aggregator entries often
// carry a primary external link, so the first non-empty linked URL wins over
// the article's own URL.
func (h *Hydrator) TargetURL(articleURL string, linkedURLs []string) string {
	for _, linkedURL := range linkedURLs {
		if linkedURL != "" {
			return linkedURL
		}
	}
	return articleURL
}

// HydrateArticle fetches and extracts readable content for one article.
// Fetch, HTTP status, content type, and extraction problems mark the article
// failed or skipped without returning an error; only storage errors are
// reported. Every attempt updates state_updated_at and records or clears
// source_meta.extraction_error. Manual-feed bookmarks also gain their
// extracted site metadata and, when the stored title was a fallback, a real
// title and byline.
func (h *Hydrator) HydrateArticle(ctx context.Context, articleID int64) error {
	var feedKind, articleURL string
	var linkedURLs []string
	err := h.db.QueryRow(ctx, `
		SELECT f.kind, a.url, a.linked_urls
		FROM articles a
		JOIN feeds f ON f.id = a.feed_id
		WHERE a.id = ?`,
		articleID,
	).Scan(&feedKind, &articleURL, db.ScanStringSlice(&linkedURLs))
	if err != nil {
		if errors.Is(err, db.ErrNoRows) {
			return fmt.Errorf("article %d not found: %w", articleID, err)
		}
		return err
	}

	extractCtx, cancel := context.WithTimeout(ctx, hydrateTimeout)
	defer cancel()
	extracted := ExtractFromURL(extractCtx, h.client, h.TargetURL(articleURL, linkedURLs))

	// The page fetch can take seconds. Read source_meta only after it returns,
	// inside the write transaction, so a concurrent note edit survives.
	tx, err := h.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var sourceMeta string
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(source_meta, 'null') FROM articles WHERE id = ?`, articleID).Scan(&sourceMeta); err != nil {
		if errors.Is(err, db.ErrNoRows) {
			return fmt.Errorf("article %d not found: %w", articleID, err)
		}
		return err
	}

	meta := map[string]any{}
	if trimmed := strings.TrimSpace(sourceMeta); trimmed != "" && trimmed != "null" {
		if err := json.Unmarshal([]byte(trimmed), &meta); err != nil || meta == nil {
			meta = map[string]any{}
		}
	}

	title, author := "", ""
	if extracted.Status == "ok" {
		delete(meta, "extraction_error")
		if feedKind == "manual" {
			if extracted.SiteName != "" {
				meta["site_name"] = extracted.SiteName
			}
			if extracted.Domain != "" {
				meta["domain"] = extracted.Domain
			}
			if extracted.ImageURL != "" {
				meta["image_url"] = extracted.ImageURL
			}
			titleSource, _ := meta["title_source"].(string)
			if titleSource == "" {
				titleSource = "fallback"
				meta["title_source"] = titleSource
			}
			if titleSource == "fallback" && extracted.TitleSource == "extracted" && extracted.Title != "" {
				meta["title_source"] = "extracted"
				title, author = extracted.Title, extracted.Author
			}
		}
	} else {
		meta["extraction_error"] = extracted.ErrorMessage
	}

	var sourceMetaJSON any
	if len(meta) > 0 {
		encoded, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		sourceMetaJSON = string(encoded)
	}
	updatedAt := db.Now()

	if extracted.Status == "ok" {
		_, err = tx.Exec(ctx, `
			UPDATE articles
			SET extracted_html = ?, extracted_text = ?, extraction_status = 'ok',
				source_meta = ?, title = COALESCE(NULLIF(?, ''), title),
				author = COALESCE(NULLIF(?, ''), author), state_updated_at = ?
			WHERE id = ?`,
			extracted.ExtractedHTML, extracted.ExtractedText, sourceMetaJSON,
			title, author, updatedAt, articleID)
		if err != nil {
			return err
		}
		// The new text may match other sources in its story. Clearing the
		// group makes the source group sweep look again even if the caller's
		// own attempt fails.
		_, err = tx.Exec(ctx, `
			UPDATE story_cluster_articles
			SET source_group_id = NULL, source_group_reason = NULL
			WHERE article_id = ?`, articleID)
	} else {
		_, err = tx.Exec(ctx, `
			UPDATE articles
			SET extraction_status = ?, source_meta = ?, state_updated_at = ?
			WHERE id = ?`,
			extracted.Status, sourceMetaJSON, updatedAt, articleID)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
