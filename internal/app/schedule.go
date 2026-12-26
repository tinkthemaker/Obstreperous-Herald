package app

import (
	"time"

	"github.com/obra/edition/internal/config"
)

// NextScheduledSlot returns the earliest wall-clock slot strictly after now in
// loc. slots must be non-empty and sorted by Hour, Minute.
func NextScheduledSlot(now time.Time, loc *time.Location, slots []config.ScheduleTime) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	local := now.In(loc)
	y, m, d := local.Date()
	for _, slot := range slots {
		candidate := time.Date(y, m, d, slot.Hour, slot.Minute, 0, 0, loc)
		if candidate.After(local) {
			return candidate
		}
	}
	first := slots[0]
	return time.Date(y, m, d+1, first.Hour, first.Minute, 0, 0, loc)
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
