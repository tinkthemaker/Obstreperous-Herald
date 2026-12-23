package service

import (
	"context"
	"fmt"
	"strconv"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

// Limits of the comparison text setting, in characters. A comparison never
// sends more than the maximum, because it takes at most 8 sources of 4,000.
const (
	minComparisonTextLimit = 8000
	maxComparisonTextLimit = comparisonMaxSources * comparisonMaxSourceRunes
)

const (
	settingComparisonCheckSingle = "comparison_check_single_source"
	settingComparisonTextLimit   = "comparison_text_limit"
)

// AISettingsService stores how Edition uses the configured AI providers.
type AISettingsService struct {
	db *db.DB
}

// NewAISettingsService returns an AISettingsService backed by d.
func NewAISettingsService(d *db.DB) *AISettingsService {
	return &AISettingsService{db: d}
}

// AISettingsPatch changes the settings that are not nil.
type AISettingsPatch struct {
	CheckSingleSource   *bool `json:"check_single_source"`
	ComparisonTextLimit *int  `json:"comparison_text_limit"`
}

// GetAISettings returns the stored settings, with defaults for the rest.
func (s *AISettingsService) GetAISettings(ctx context.Context) (model.AISettings, error) {
	settings := model.AISettings{
		CheckSingleSource:   true,
		ComparisonTextLimit: maxComparisonTextLimit,
	}
	rows, err := s.db.Query(ctx, `SELECT key, value FROM app_settings WHERE key IN (?, ?)`,
		settingComparisonCheckSingle, settingComparisonTextLimit)
	if err != nil {
		return settings, fmt.Errorf("load AI settings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return settings, fmt.Errorf("scan AI setting: %w", err)
		}
		switch key {
		case settingComparisonCheckSingle:
			settings.CheckSingleSource = value != "false"
		case settingComparisonTextLimit:
			if limit, err := strconv.Atoi(value); err == nil {
				settings.ComparisonTextLimit = min(max(limit, minComparisonTextLimit), maxComparisonTextLimit)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return settings, fmt.Errorf("read AI settings: %w", err)
	}
	return settings, nil
}

// UpdateAISettings stores patch and returns every setting.
func (s *AISettingsService) UpdateAISettings(ctx context.Context, patch AISettingsPatch) (model.AISettings, error) {
	values := make(map[string]string, 2)
	if patch.CheckSingleSource != nil {
		values[settingComparisonCheckSingle] = strconv.FormatBool(*patch.CheckSingleSource)
	}
	if limit := patch.ComparisonTextLimit; limit != nil {
		if *limit < minComparisonTextLimit || *limit > maxComparisonTextLimit {
			return model.AISettings{}, fmt.Errorf("comparison text limit %d: %w", *limit, ErrInvalidInput)
		}
		values[settingComparisonTextLimit] = strconv.Itoa(*limit)
	}
	for key, value := range values {
		if _, err := s.db.Exec(ctx, `
			INSERT INTO app_settings (key, value, updated_at) VALUES (?, ?, ?)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			key, value, db.Now()); err != nil {
			return model.AISettings{}, fmt.Errorf("store AI setting %q: %w", key, err)
		}
	}
	return s.GetAISettings(ctx)
}
