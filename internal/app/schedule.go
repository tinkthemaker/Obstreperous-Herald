package app

import (
	"time"

	"github.com/obra/edition/internal/config"
)

// NextScheduledSlot returns the earliest resolved wall-clock instant strictly
// after now in loc across all configured slots. Checking every candidate on
// both today and tomorrow preserves chronological order even when a
// spring-forward DST transition pushes an earlier clock label past a later
// valid slot (for example 02:30 -> 03:30 passing 03:00 in Europe/Berlin).
func NextScheduledSlot(now time.Time, loc *time.Location, slots []config.ScheduleTime) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	local := now.In(loc)
	y, m, d := local.Date()
	var best time.Time
	found := false
	for dayOffset := 0; dayOffset <= 2; dayOffset++ {
		for _, slot := range slots {
			candidate := time.Date(y, m, d+dayOffset, slot.Hour, slot.Minute, 0, 0, loc)
			if !candidate.After(local) {
				continue
			}
			if !found || candidate.Before(best) {
				best = candidate
				found = true
			}
		}
	}
	return best
}

// NextWeeklySlot returns the earliest weekly slot strictly after now in loc.
func NextWeeklySlot(now time.Time, loc *time.Location, sched config.WeeklySchedule) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	local := now.In(loc)
	y, m, d := local.Date()
	daysAhead := (int(sched.Weekday) - int(local.Weekday()) + 7) % 7
	candidate := time.Date(y, m, d+daysAhead, sched.Hour, sched.Minute, 0, 0, loc)
	if !candidate.After(local) {
		candidate = time.Date(y, m, d+daysAhead+7, sched.Hour, sched.Minute, 0, 0, loc)
	}
	return candidate
}
