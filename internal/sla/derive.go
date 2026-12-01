package sla

import (
	"encoding/json"
	"fmt"
	"time"

	"windshift/internal/businesstime"
	"windshift/internal/models"
)

func Derive(cycle *models.ItemSLACycle, now time.Time) (models.DerivedSLACycle, error) {
	derived := models.DerivedSLACycle{
		CycleNo:        cycle.CycleNo,
		Status:         cycle.Status,
		GoalID:         cycle.GoalID,
		StartedAt:      cycle.StartedAt,
		StoppedAt:      cycle.StoppedAt,
		BreachTime:     cycle.BreachTime,
		GoalDurationMs: cycle.GoalDurationMs,
		Paused:         cycle.PauseStartedAt != nil,
		PauseStartedAt: cycle.PauseStartedAt,
		NextDeadlineAt: cycle.NextDeadlineAt,
	}
	var calendar businesstime.RawCalendar
	if err := json.Unmarshal(cycle.CalendarSnapshot, &calendar); err == nil {
		derived.CalendarTimezone = calendar.Timezone
	}

	elapsed := time.Duration(cycle.ElapsedMs) * time.Millisecond
	if cycle.Status == models.SLACycleOngoing {
		calendar, err := businesstime.CompileJSON(string(cycle.CalendarSnapshot))
		if err != nil {
			return models.DerivedSLACycle{}, fmt.Errorf("compile cycle %d calendar: %w", cycle.ID, err)
		}
		if cycle.PauseStartedAt == nil && cycle.GoalDurationMs > 0 {
			elapsed += calendar.ElapsedCalendarTime(cycle.LastCalculatedAt, now)
		}
		derived.WithinCalendarHours = cycle.GoalDurationMs > 0 && calendar.WithinCalendarHours(now)
	} else {
		derived.WithinCalendarHours = cycle.WithinCalendarHours
	}
	derived.ElapsedMs = elapsed.Milliseconds()

	if cycle.GoalDurationMs <= 0 {
		derived.Breached = false
		return derived, nil
	}
	remaining := time.Duration(cycle.GoalDurationMs)*time.Millisecond - elapsed
	remainingMs := remaining.Milliseconds()
	derived.RemainingMs = &remainingMs
	derived.Breached = elapsed >= time.Duration(cycle.GoalDurationMs)*time.Millisecond
	return derived, nil
}
