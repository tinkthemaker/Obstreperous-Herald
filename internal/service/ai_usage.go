package service

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/lunaroute"
	"github.com/obra/edition/internal/model"
)

const (
	aiUsageDefaultDays = 14
	aiUsageMaxDays     = 90
)

// AIUsageService records and summarizes daily AI request, token, error, and
// latency counts in SQLite.
type AIUsageService struct {
	db *db.DB
}

// NewAIUsageService returns an AIUsageService backed by d.
func NewAIUsageService(d *db.DB) *AIUsageService {
	return &AIUsageService{db: d}
}

// Record persists one completed AI request event into ai_usage_daily for the
// current UTC day.
func (s *AIUsageService) Record(ctx context.Context, ev lunaroute.UsageEvent) error {
	return s.RecordAt(ctx, ev, time.Now().UTC())
}

// RecordAt persists ev under now's UTC day.
func (s *AIUsageService) RecordAt(ctx context.Context, ev lunaroute.UsageEvent, now time.Time) error {
	day := now.UTC().Format("2006-01-02")
	role := ev.Role
	if role == "" {
		role = "unknown"
	}
	provider := ev.Provider
	if provider == "" {
		provider = "unknown"
	}
	modelName := ev.Model
	if modelName == "" {
		modelName = "unknown"
	}
	isErr := int64(0)
	if ev.Err != nil {
		isErr = 1
	}
	is402 := int64(0)
	if ev.StatusCode == http.StatusPaymentRequired {
		is402 = 1
	}
	is429 := int64(0)
	if ev.StatusCode == http.StatusTooManyRequests {
		is429 = 1
	}
	latency := ev.LatencyMs
	if latency < 0 {
		latency = 0
	}
	_, err := s.db.Exec(ctx, `
		INSERT INTO ai_usage_daily (
			day, role, provider, model, requests, errors, http_402, http_429,
			input_tokens, output_tokens, total_latency_ms, updated_at
		) VALUES (?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(day, role, provider, model) DO UPDATE SET
			requests = requests + 1,
			errors = errors + excluded.errors,
			http_402 = http_402 + excluded.http_402,
			http_429 = http_429 + excluded.http_429,
			input_tokens = input_tokens + excluded.input_tokens,
			output_tokens = output_tokens + excluded.output_tokens,
			total_latency_ms = total_latency_ms + excluded.total_latency_ms,
			updated_at = excluded.updated_at`,
		day, role, provider, modelName, isErr, is402, is429,
		int64(max(ev.InputTokens, 0)), int64(max(ev.OutputTokens, 0)), latency,
		db.FormatTime(now.UTC()),
	)
	if err != nil {
		return fmt.Errorf("record ai usage: %w", err)
	}
	return nil
}

// TodayTokens returns total input + output tokens recorded for now's UTC day.
func (s *AIUsageService) TodayTokens(ctx context.Context, now time.Time) (int64, error) {
	day := now.UTC().Format("2006-01-02")
	var total int64
	if err := s.db.QueryRow(ctx, `
		SELECT COALESCE(SUM(input_tokens + output_tokens), 0)
		FROM ai_usage_daily
		WHERE day = ?`, day).Scan(&total); err != nil {
		return 0, fmt.Errorf("query today ai tokens: %w", err)
	}
	return total, nil
}

// CheckBudget returns lunaroute.ErrBudgetExceeded when dailyLimit > 0 and
// today's recorded UTC token usage has reached or exceeded it.
func (s *AIUsageService) CheckBudget(ctx context.Context, dailyLimit int64) error {
	if dailyLimit <= 0 {
		return nil
	}
	used, err := s.TodayTokens(ctx, time.Now().UTC())
	if err != nil {
		return err
	}
	if used >= dailyLimit {
		return fmt.Errorf("%w (%d/%d tokens today)", lunaroute.ErrBudgetExceeded, used, dailyLimit)
	}
	return nil
}

// Summary returns rolled-up AI usage across the trailing days (clamped to
// [1, 90], defaulting to 14).
func (s *AIUsageService) Summary(ctx context.Context, days int, dailyBudget int64) (*model.AIUsageResponse, error) {
	if days <= 0 {
		days = aiUsageDefaultDays
	} else if days > aiUsageMaxDays {
		days = aiUsageMaxDays
	}
	now := time.Now().UTC()
	cutoffDay := now.AddDate(0, 0, -(days - 1)).Format("2006-01-02")

	rows, err := s.db.Query(ctx, `
		SELECT day, role, provider, model, requests, errors, http_402, http_429,
		       input_tokens, output_tokens, total_latency_ms
		FROM ai_usage_daily
		WHERE day >= ?
		ORDER BY day DESC, role ASC, provider ASC, model ASC`, cutoffDay)
	if err != nil {
		return nil, fmt.Errorf("list ai usage: %w", err)
	}
	defer rows.Close()

	daily := make([]model.AIUsageRow, 0)
	byRoleMap := make(map[string]*model.AIUsageRoleSummary)
	var totals model.AIUsageTotals
	var todayTokens int64
	todayDay := now.Format("2006-01-02")

	for rows.Next() {
		var row model.AIUsageRow
		if err := rows.Scan(
			&row.Day, &row.Role, &row.Provider, &row.Model,
			&row.Requests, &row.Errors, &row.HTTP402, &row.HTTP429,
			&row.InputTokens, &row.OutputTokens, &row.TotalLatencyMs,
		); err != nil {
			return nil, fmt.Errorf("scan ai usage row: %w", err)
		}
		daily = append(daily, row)
		totals.Requests += row.Requests
		totals.Errors += row.Errors
		totals.HTTP402 += row.HTTP402
		totals.HTTP429 += row.HTTP429
		totals.InputTokens += row.InputTokens
		totals.OutputTokens += row.OutputTokens
		totals.TotalLatencyMs += row.TotalLatencyMs
		if row.Day == todayDay {
			todayTokens += row.InputTokens + row.OutputTokens
		}
		roleSum := byRoleMap[row.Role]
		if roleSum == nil {
			roleSum = &model.AIUsageRoleSummary{Role: row.Role}
			byRoleMap[row.Role] = roleSum
		}
		roleSum.Requests += row.Requests
		roleSum.Errors += row.Errors
		roleSum.HTTP402 += row.HTTP402
		roleSum.HTTP429 += row.HTTP429
		roleSum.InputTokens += row.InputTokens
		roleSum.OutputTokens += row.OutputTokens
		roleSum.TotalLatencyMs += row.TotalLatencyMs
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate ai usage rows: %w", err)
	}

	byRole := make([]model.AIUsageRoleSummary, 0, len(byRoleMap))
	for _, s := range byRoleMap {
		byRole = append(byRole, *s)
	}
	sort.Slice(byRole, func(i, j int) bool {
		return byRole[i].Role < byRole[j].Role
	})

	return &model.AIUsageResponse{
		Days:             days,
		DailyTokenBudget: dailyBudget,
		TodayTokens:      todayTokens,
		Totals:           totals,
		ByRole:           byRole,
		Daily:            daily,
	}, nil
}
