package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/rules"
)

const (
	rulePreviewDefaultLimit = 200
	rulePreviewMaxLimit     = 500
	rulePreviewMaxHits      = 25
)

// RuleService manages deterministic pre-AI feed rules and dry-run previews.
type RuleService struct {
	db *db.DB
}

// NewRuleService builds a RuleService backed by d.
func NewRuleService(d *db.DB) *RuleService {
	return &RuleService{db: d}
}

// RuleUpdate describes a partial update to an existing FeedRule.
type RuleUpdate struct {
	Name          *string
	FeedID        *int64
	ClearFeedID   bool
	Priority      *int
	Enabled       *bool
	TitleRegex    *string
	URLRegex      *string
	AuthorRegex   *string
	MinWords      *int
	MaxWords      *int
	Action        *string
	ActionTopicID *int64
}

const ruleSelectSQL = `
	SELECT id, name, feed_id, priority, enabled, title_regex, url_regex,
	       author_regex, min_words, max_words, action, action_topic_id,
	       created_at, updated_at
	FROM feed_rules`

func scanRule(row rowScanner) (*model.FeedRule, error) {
	var r model.FeedRule
	if err := row.Scan(
		&r.ID, &r.Name, &r.FeedID, &r.Priority, &r.Enabled,
		&r.TitleRegex, &r.URLRegex, &r.AuthorRegex, &r.MinWords, &r.MaxWords,
		&r.Action, &r.ActionTopicID, db.ScanTime(&r.CreatedAt), db.ScanTime(&r.UpdatedAt),
	); err != nil {
		return nil, err
	}
	return &r, nil
}

// List returns all configured feed rules in evaluation order.
func (s *RuleService) List(ctx context.Context) ([]model.FeedRule, error) {
	rows, err := s.db.Query(ctx, ruleSelectSQL+` ORDER BY priority ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list feed rules: %w", err)
	}
	defer rows.Close()

	out := make([]model.FeedRule, 0)
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, fmt.Errorf("scan feed rule: %w", err)
		}
		out = append(out, *r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate feed rules: %w", err)
	}
	return out, nil
}

// Create validates and persists a new FeedRule.
func (s *RuleService) Create(ctx context.Context, r model.FeedRule) (*model.FeedRule, error) {
	r.Name = strings.TrimSpace(r.Name)
	r.TitleRegex = strings.TrimSpace(r.TitleRegex)
	r.URLRegex = strings.TrimSpace(r.URLRegex)
	r.AuthorRegex = strings.TrimSpace(r.AuthorRegex)
	if r.Action != rules.ActionAssignTopic {
		r.ActionTopicID = nil
	}
	if err := rules.Validate(r); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := s.verifyReferences(ctx, r); err != nil {
		return nil, err
	}
	now := db.Now()
	created, err := scanRule(s.db.WriteQueryRow(ctx, `
		INSERT INTO feed_rules (
			name, feed_id, priority, enabled, title_regex, url_regex,
			author_regex, min_words, max_words, action, action_topic_id,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		RETURNING id, name, feed_id, priority, enabled, title_regex, url_regex,
		          author_regex, min_words, max_words, action, action_topic_id,
		          created_at, updated_at`,
		r.Name, r.FeedID, r.Priority, r.Enabled, r.TitleRegex, r.URLRegex,
		r.AuthorRegex, r.MinWords, r.MaxWords, r.Action, r.ActionTopicID,
		now, now,
	))
	if err != nil {
		return nil, fmt.Errorf("create feed rule: %w", err)
	}
	return created, nil
}

// Update applies a partial patch to an existing FeedRule.
func (s *RuleService) Update(ctx context.Context, id int64, patch RuleUpdate) (*model.FeedRule, error) {
	existing, err := scanRule(s.db.QueryRow(ctx, ruleSelectSQL+` WHERE id = ?`, id))
	if errors.Is(err, db.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load feed rule %d: %w", id, err)
	}
	r := *existing
	if patch.Name != nil {
		r.Name = strings.TrimSpace(*patch.Name)
	}
	if patch.ClearFeedID {
		r.FeedID = nil
	} else if patch.FeedID != nil {
		r.FeedID = patch.FeedID
	}
	if patch.Priority != nil {
		r.Priority = *patch.Priority
	}
	if patch.Enabled != nil {
		r.Enabled = *patch.Enabled
	}
	if patch.TitleRegex != nil {
		r.TitleRegex = strings.TrimSpace(*patch.TitleRegex)
	}
	if patch.URLRegex != nil {
		r.URLRegex = strings.TrimSpace(*patch.URLRegex)
	}
	if patch.AuthorRegex != nil {
		r.AuthorRegex = strings.TrimSpace(*patch.AuthorRegex)
	}
	if patch.MinWords != nil {
		r.MinWords = *patch.MinWords
	}
	if patch.MaxWords != nil {
		r.MaxWords = *patch.MaxWords
	}
	if patch.Action != nil {
		r.Action = *patch.Action
	}
	if patch.ActionTopicID != nil {
		r.ActionTopicID = patch.ActionTopicID
	}
	if r.Action != rules.ActionAssignTopic {
		r.ActionTopicID = nil
	}
	if err := rules.Validate(r); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := s.verifyReferences(ctx, r); err != nil {
		return nil, err
	}
	updated, err := scanRule(s.db.WriteQueryRow(ctx, `
		UPDATE feed_rules
		SET name = ?, feed_id = ?, priority = ?, enabled = ?,
		    title_regex = ?, url_regex = ?, author_regex = ?,
		    min_words = ?, max_words = ?, action = ?, action_topic_id = ?,
		    updated_at = ?
		WHERE id = ?
		RETURNING id, name, feed_id, priority, enabled, title_regex, url_regex,
		          author_regex, min_words, max_words, action, action_topic_id,
		          created_at, updated_at`,
		r.Name, r.FeedID, r.Priority, r.Enabled,
		r.TitleRegex, r.URLRegex, r.AuthorRegex,
		r.MinWords, r.MaxWords, r.Action, r.ActionTopicID,
		db.Now(), id,
	))
	if errors.Is(err, db.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("update feed rule %d: %w", id, err)
	}
	return updated, nil
}

// Delete removes a FeedRule by ID.
func (s *RuleService) Delete(ctx context.Context, id int64) error {
	res, err := s.db.Exec(ctx, `DELETE FROM feed_rules WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete feed rule %d: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete feed rule %d rows: %w", id, err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// Preview dry-runs a rule against recent feed articles without modifying data.
func (s *RuleService) Preview(ctx context.Context, r model.FeedRule, limit int) (*model.RulePreviewResponse, error) {
	if r.Action == "" {
		r.Action = rules.ActionAutoMarkRead
	}
	compiled, err := rules.Compile(r)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if limit <= 0 {
		limit = rulePreviewDefaultLimit
	} else if limit > rulePreviewMaxLimit {
		limit = rulePreviewMaxLimit
	}

	var rowsQuery string
	var args []any
	if r.FeedID != nil {
		rowsQuery = `
			SELECT a.id, a.feed_id, f.title, a.title, a.url, COALESCE(a.author, ''),
			       COALESCE(NULLIF(a.extracted_text, ''), a.content_text, ''), a.published_at
			FROM articles a
			JOIN feeds f ON f.id = a.feed_id
			WHERE a.feed_id = ? AND f.kind != 'manual' AND f.unsubscribed_at IS NULL
			ORDER BY a.published_at DESC, a.id DESC
			LIMIT ?`
		args = []any{*r.FeedID, limit}
	} else {
		rowsQuery = `
			SELECT a.id, a.feed_id, f.title, a.title, a.url, COALESCE(a.author, ''),
			       COALESCE(NULLIF(a.extracted_text, ''), a.content_text, ''), a.published_at
			FROM articles a
			JOIN feeds f ON f.id = a.feed_id
			WHERE f.kind NOT IN ('manual', 'social') AND f.unsubscribed_at IS NULL
			ORDER BY a.published_at DESC, a.id DESC
			LIMIT ?`
		args = []any{limit}
	}

	rows, err := s.db.Query(ctx, rowsQuery, args...)
	if err != nil {
		return nil, fmt.Errorf("preview feed rule: %w", err)
	}
	defer rows.Close()

	resp := &model.RulePreviewResponse{Matches: make([]model.RulePreviewHit, 0)}
	for rows.Next() {
		var (
			hit         model.RulePreviewHit
			contentText string
			publishedAt time.Time
		)
		if err := rows.Scan(&hit.ArticleID, &hit.FeedID, &hit.FeedTitle, &hit.Title,
			&hit.URL, &hit.Author, &contentText, db.ScanTime(&publishedAt)); err != nil {
			return nil, fmt.Errorf("scan preview article: %w", err)
		}
		resp.Checked++
		cand := rules.Candidate{
			FeedID:      hit.FeedID,
			Title:       hit.Title,
			URL:         hit.URL,
			Author:      hit.Author,
			ContentText: contentText,
		}
		if compiled.Matches(cand) {
			resp.Matched++
			if len(resp.Matches) < rulePreviewMaxHits {
				hit.WordCount = cand.WordCount()
				hit.PublishedAt = publishedAt
				resp.Matches = append(resp.Matches, hit)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate preview articles: %w", err)
	}
	return resp, nil
}

func (s *RuleService) verifyReferences(ctx context.Context, r model.FeedRule) error {
	if r.FeedID != nil {
		var exists bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM feeds WHERE id = ?)`, *r.FeedID).Scan(&exists); err != nil {
			return fmt.Errorf("check rule feed_id: %w", err)
		}
		if !exists {
			return fmt.Errorf("%w: feed %d not found", ErrInvalidInput, *r.FeedID)
		}
	}
	if r.ActionTopicID != nil {
		var exists bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM topics WHERE id = ?)`, *r.ActionTopicID).Scan(&exists); err != nil {
			return fmt.Errorf("check rule action_topic_id: %w", err)
		}
		if !exists {
			return fmt.Errorf("%w: topic %d not found", ErrInvalidInput, *r.ActionTopicID)
		}
	}
	return nil
}
