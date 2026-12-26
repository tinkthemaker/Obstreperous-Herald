package service

import (
	"context"
	"errors"
	"testing"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

func TestCorroborationCount(t *testing.T) {
	two := 2
	zero := 0
	if got := corroborationCount(model.StreamItem{DistinctFeedCount: 6, IndependentSourceCount: &two}); got != 2 {
		t.Fatalf("got %d, want 2", got)
	}
	if got := corroborationCount(model.StreamItem{DistinctFeedCount: 6, IndependentSourceCount: nil}); got != 6 {
		t.Fatalf("nil fallback got %d, want 6", got)
	}
	if got := corroborationCount(model.StreamItem{DistinctFeedCount: 6, IndependentSourceCount: &zero}); got != 6 {
		t.Fatalf("zero fallback got %d, want 6", got)
	}
}

func TestEditionServiceCadenceFiltering(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)
	if _, err := d.Exec(ctx, `
		INSERT INTO editions (cadence, title, period_start, period_end, summary_md, summary_html, source_article_count)
		VALUES
			('edition', 'Daily', '2026-12-25T00:00:00Z', '2026-12-26T00:00:00Z', 'd', '<p>d</p>', 5),
			('weekly', 'Weekly', '2026-12-19T00:00:00Z', '2026-12-26T01:00:00Z', 'w', '<p>w</p>', 20)`); err != nil {
		t.Fatalf("seed editions: %v", err)
	}

	svc := NewEditionService(d, nil, true)

	daily, err := svc.GetLatest(ctx)
	if err != nil || daily.Edition == nil || daily.Edition.Title != "Daily" {
		t.Fatalf("GetLatest = (%+v, %v), want Daily", daily, err)
	}
	weekly, err := svc.GetLatestByCadence(ctx, "weekly")
	if err != nil || weekly.Edition == nil || weekly.Edition.Title != "Weekly" {
		t.Fatalf("GetLatestByCadence(weekly) = (%+v, %v), want Weekly", weekly, err)
	}
	all, err := svc.ListEditionsByCadence(ctx, "all", 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("ListEditionsByCadence(all) = (%d, %v), want 2", len(all), err)
	}
	if _, err := svc.GetLatestByCadence(ctx, "monthly"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("invalid cadence err = %v, want ErrInvalidInput", err)
	}
}
