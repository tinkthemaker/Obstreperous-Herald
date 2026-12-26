package config

import (
	"testing"
	"time"
)

func TestParseEditionSchedule(t *testing.T) {
	slots, err := parseEditionSchedule("19:00, 07:00, 13:30, 07:00")
	if err != nil {
		t.Fatalf("parseEditionSchedule: %v", err)
	}
	if len(slots) != 3 {
		t.Fatalf("len(slots) = %d, want 3: %+v", len(slots), slots)
	}
	if slots[0] != (ScheduleTime{Hour: 7, Minute: 0}) ||
		slots[1] != (ScheduleTime{Hour: 13, Minute: 30}) ||
		slots[2] != (ScheduleTime{Hour: 19, Minute: 0}) {
		t.Fatalf("unexpected slots: %+v", slots)
	}

	if _, err := parseEditionSchedule("25:00"); err == nil {
		t.Fatal("expected error for invalid hour")
	}
	if _, err := parseEditionSchedule("07:9"); err == nil {
		t.Fatal("expected error for malformed minute")
	}
}

func TestParseWeeklySchedule(t *testing.T) {
	sched, err := parseWeeklySchedule("Sun 08:15")
	if err != nil {
		t.Fatalf("parseWeeklySchedule: %v", err)
	}
	if sched == nil || sched.Weekday != time.Sunday || sched.Hour != 8 || sched.Minute != 15 {
		t.Fatalf("unexpected weekly schedule: %+v", sched)
	}
	if _, err := parseWeeklySchedule("funday 08:00"); err == nil {
		t.Fatal("expected error for invalid weekday")
	}
	empty, err := parseWeeklySchedule("")
	if err != nil || empty != nil {
		t.Fatalf("expected (nil, nil) for empty, got (%+v, %v)", empty, err)
	}
}
