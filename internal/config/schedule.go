package config

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

func parseClockTime(raw string) (int, int, error) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 2 || len(parts[0]) == 0 || len(parts[1]) != 2 {
		return 0, 0, fmt.Errorf("invalid time %q (expected HH:MM)", raw)
	}
	hour, err := strconv.Atoi(parts[0])
	if err != nil || hour < 0 || hour > 23 {
		return 0, 0, fmt.Errorf("invalid hour in %q (expected 00-23)", raw)
	}
	minute, err := strconv.Atoi(parts[1])
	if err != nil || minute < 0 || minute > 59 {
		return 0, 0, fmt.Errorf("invalid minute in %q (expected 00-59)", raw)
	}
	return hour, minute, nil
}

func parseEditionSchedule(raw string) ([]ScheduleTime, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	seen := make(map[ScheduleTime]struct{})
	slots := make([]ScheduleTime, 0)
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		hour, minute, err := parseClockTime(entry)
		if err != nil {
			return nil, fmt.Errorf("EDITION_SCHEDULE: %w", err)
		}
		slot := ScheduleTime{Hour: hour, Minute: minute}
		if _, dup := seen[slot]; dup {
			continue
		}
		seen[slot] = struct{}{}
		slots = append(slots, slot)
	}
	if len(slots) == 0 {
		return nil, nil
	}
	sort.Slice(slots, func(i, j int) bool {
		if slots[i].Hour != slots[j].Hour {
			return slots[i].Hour < slots[j].Hour
		}
		return slots[i].Minute < slots[j].Minute
	})
	return slots, nil
}

func parseWeekday(raw string) (time.Weekday, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "sun", "sunday":
		return time.Sunday, nil
	case "mon", "monday":
		return time.Monday, nil
	case "tue", "tues", "tuesday":
		return time.Tuesday, nil
	case "wed", "wednesday":
		return time.Wednesday, nil
	case "thu", "thur", "thurs", "thursday":
		return time.Thursday, nil
	case "fri", "friday":
		return time.Friday, nil
	case "sat", "saturday":
		return time.Saturday, nil
	default:
		return 0, fmt.Errorf("invalid weekday %q", raw)
	}
}

func parseWeeklySchedule(raw string) (*WeeklySchedule, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	fields := strings.Fields(raw)
	if len(fields) != 2 {
		return nil, fmt.Errorf("EDITION_WEEKLY_SCHEDULE: expected '<weekday> HH:MM', got %q", raw)
	}
	day, err := parseWeekday(fields[0])
	if err != nil {
		return nil, fmt.Errorf("EDITION_WEEKLY_SCHEDULE: %w", err)
	}
	hour, minute, err := parseClockTime(fields[1])
	if err != nil {
		return nil, fmt.Errorf("EDITION_WEEKLY_SCHEDULE: %w", err)
	}
	return &WeeklySchedule{Weekday: day, Hour: hour, Minute: minute}, nil
}
