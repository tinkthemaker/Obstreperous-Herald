package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/lunaroute"
)

func TestAIUsageRecordSummaryAndBudget(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	svc := NewAIUsageService(d)
	now := time.Now().UTC()

	if err := svc.RecordAt(ctx, lunaroute.UsageEvent{
		Role: "llm", Provider: "openai", Model: "mistral-5-flash",
		StatusCode: http.StatusOK, InputTokens: 400, OutputTokens: 100, LatencyMs: 250,
	}, now); err != nil {
		t.Fatalf("record ok: %v", err)
	}
	if err := svc.RecordAt(ctx, lunaroute.UsageEvent{
		Role: "llm", Provider: "openai", Model: "mistral-5-flash",
		StatusCode: http.StatusPaymentRequired, LatencyMs: 50, Err: errors.New("402"),
	}, now); err != nil {
		t.Fatalf("record 402: %v", err)
	}
	if err := svc.RecordAt(ctx, lunaroute.UsageEvent{
		Role: "embed", Provider: "lunaroute", Model: "qwen3",
		StatusCode: http.StatusTooManyRequests, InputTokens: 200, LatencyMs: 80, Err: errors.New("429"),
	}, now); err != nil {
		t.Fatalf("record 429: %v", err)
	}

	summary, err := svc.Summary(ctx, 7, 600)
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if summary.Totals.Requests != 3 || summary.Totals.Errors != 2 || summary.Totals.HTTP402 != 1 || summary.Totals.HTTP429 != 1 {
		t.Fatalf("unexpected totals: %+v", summary.Totals)
	}
	if summary.TodayTokens != 700 {
		t.Fatalf("TodayTokens = %d, want 700", summary.TodayTokens)
	}
	if len(summary.ByRole) != 2 {
		t.Fatalf("len(ByRole) = %d, want 2", len(summary.ByRole))
	}
	if err := svc.CheckBudget(ctx, 700); !errors.Is(err, lunaroute.ErrBudgetExceeded) {
		t.Fatalf("CheckBudget(700) = %v, want ErrBudgetExceeded", err)
	}
	if err := svc.CheckBudget(ctx, 701); err != nil {
		t.Fatalf("CheckBudget(701) = %v, want nil", err)
	}
}
