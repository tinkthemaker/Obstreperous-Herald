package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

// ConnectDiscussions enables a public Hacker News ("hn") or Lobsters
// ("lobsters") discussion backlink source using the existing social_sources
// table without credentials.
func (s *SocialService) ConnectDiscussions(ctx context.Context, platform string) (model.SocialSource, error) {
	platform = strings.ToLower(strings.TrimSpace(platform))
	var handle string
	var serviceURL string
	switch platform {
	case "hn":
		handle = "Hacker News"
		serviceURL = "https://hn.algolia.com"
	case "lobsters":
		handle = "Lobsters"
		serviceURL = "https://lobste.rs"
	default:
		return model.SocialSource{}, fmt.Errorf("%w: unsupported discussion platform %q (expected hn or lobsters)", ErrInvalidInput, platform)
	}
	if _, ok := s.connectors[platform]; !ok {
		return model.SocialSource{}, ErrUnavailable
	}
	now := db.Now()
	if _, err := s.db.Exec(ctx, `
		INSERT INTO social_sources (
			platform, account_id, handle, service_url, auth_mode, config_json, enabled, created_at, updated_at
		) VALUES (?, ?, ?, ?, 'public', '{}', 1, ?, ?)
		ON CONFLICT (platform, account_id) DO UPDATE SET
			enabled = 1,
			handle = excluded.handle,
			service_url = excluded.service_url,
			updated_at = excluded.updated_at`,
		platform, platform, handle, serviceURL, now, now); err != nil {
		return model.SocialSource{}, fmt.Errorf("connect discussion source %s: %w", platform, err)
	}
	return s.GetSourceByAccount(ctx, platform, platform)
}

func (s *SocialService) GetSourceByAccount(ctx context.Context, platform, accountID string) (model.SocialSource, error) {
	var id int64
	if err := s.db.QueryRow(ctx, `
		SELECT id FROM social_sources WHERE platform = ? AND account_id = ?`, platform, accountID).Scan(&id); err != nil {
		return model.SocialSource{}, fmt.Errorf("lookup social source %s/%s: %w", platform, accountID, err)
	}
	sources, _, err := s.ListSources(ctx)
	if err != nil {
		return model.SocialSource{}, err
	}
	for _, src := range sources {
		if src.ID == id {
			return src, nil
		}
	}
	return model.SocialSource{}, ErrNotFound
}
