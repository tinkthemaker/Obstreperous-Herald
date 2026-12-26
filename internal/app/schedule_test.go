package app

import (
	"testing"
	"time"

	"github.com/obra/edition/internal/config"
)

func TestNextScheduledSlot(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	slots := []config.ScheduleTime{
		{Hour: 7, Minute: 0},
		{Hour: 13, Minute: 30},
		{Hour: 19, Minute: 0},
	}

	cases := []struct {
		name string
		now  time.Time
		want time.Time
	}{
		{
			name: "before first slot",
			now:  time.Date(2026, 12, 26, 6, 15, 0, 0, loc),
			want: time.Date(2026, 12, 26, 7, 0, 0, 0, loc),
		},
		{
			name: "exact boundary advances to next slot",
			now:  time.Date(2026, 12, 26, 7, 0, 0, 0, loc),
			want: time.Date(2026, 12, 26, 13, 30, 0, 0, loc),
		},
		{
			name: "after last slot rolls to tomorrow",
			now:  time.Date(2026, 12, 26, 20, 0, 0, 0, loc),
			want: time.Date(2026, 12, 27, 7, 0, 0, 0, loc),
		},
		{
			name: "utc input converted to timezone",
			now:  time.Date(2026, 12, 26, 17, 0, 0, 0, time.UTC), // 12:00 EST
			want: time.Date(2026, 12, 26, 13, 30, 0, 0, loc),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NextScheduledSlot(tc.now, loc, slots)
			if !got.Equal(tc.want) {
				t.Fatalf("NextScheduledSlot(%s) = %s, want %s", tc.now, got, tc.want)
			}
		})
	}
}

func TestNextWeeklySlot(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	sched := config.WeeklySchedule{Weekday: time.Sunday, Hour: 8, Minute: 0}

	// Saturday Dec 26 2026 -> Sunday Dec 27 2026 08:00 EST
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, loc)
	want := time.Date(2026, 12, 27, 8, 0, 0, 0, loc)
	if got := NextWeeklySlot(now, loc, sched); !got.Equal(want) {
		t.Fatalf("NextWeeklySlot(sat) = %s, want %s", got, want)
	}

	// Exact boundary Sunday Dec 27 08:00 -> next Sunday Jan 3 2027 08:00 EST
	wantNext := time.Date(2027, 1, 3, 8, 0, 0, 0, loc)
	if got := NextWeeklySlot(want, loc, sched); !got.Equal(wantNext) {
		t.Fatalf("NextWeeklySlot(exact) = %s, want %s", got, wantNext)
	}
}

func TestNextScheduledSlotSpringForwardBerlin(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("load tz: %v", err)
	}
	slots := []config.ScheduleTime{
		{Hour: 2, Minute: 30},
		{Hour: 3, Minute: 0},
	}

	// 2026-03-29 is Europe/Berlin spring-forward (02:00 CET -> 03:00 CEST).
	// 02:30 resolves to 03:30 CEST, so 03:00 CEST is strictly earlier.
	want := time.Date(2026, 3, 29, 3, 0, 0, 0, loc)

	prevEvening := time.Date(2026, 3, 28, 22, 0, 0, 0, loc)
	if got := NextScheduledSlot(prevEvening, loc, slots); !got.Equal(want) {
		t.Fatalf("from prev evening = %s, want %s", got, want)
	}
	beforeTransition := time.Date(2026, 3, 29, 1, 30, 0, 0, loc)
	if got := NextScheduledSlot(beforeTransition, loc, slots); !got.Equal(want) {
		t.Fatalf("from before transition = %s, want %s", got, want)
	}
}
