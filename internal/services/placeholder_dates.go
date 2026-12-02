package services

import (
	"strconv"
	"strings"
	"time"
)

// Placeholder date math lets templates compute dates instead of hard-coding
// them: {{today}}, {{now}}, {{old.due_date+2d}}, {{item.due_date-1w}}.
// Offsets are written inside the braces without spaces so a single pass over
// the template stays unambiguous.

const (
	dateUnitHour  = 'h'
	dateUnitDay   = 'd'
	dateUnitWeek  = 'w'
	dateUnitMonth = 'm'
	dateUnitYear  = 'y'
)

// dateOffset is the signed step parsed from a placeholder suffix.
type dateOffset struct {
	amount int
	unit   byte
}

// splitDateOffset separates a trailing [+-]<count><unit> from expr, so
// old.due_date+2d resolves to base old.due_date plus two days. Units are
// h (hours), d (days), w (weeks), m (months), y (years). A sign is required
// so identifiers that merely end in a digit and a unit letter are untouched.
func splitDateOffset(expr string) (string, dateOffset, bool) {
	if len(expr) < 4 {
		return expr, dateOffset{}, false
	}
	unit := expr[len(expr)-1]
	switch unit {
	case dateUnitHour, dateUnitDay, dateUnitWeek, dateUnitMonth, dateUnitYear:
	default:
		return expr, dateOffset{}, false
	}

	start := len(expr) - 1
	for start > 0 && isASCIIDigit(expr[start-1]) {
		start--
	}
	if start == len(expr)-1 || start == 0 {
		return expr, dateOffset{}, false
	}
	sign := 1
	switch expr[start-1] {
	case '+':
	case '-':
		sign = -1
	default:
		return expr, dateOffset{}, false
	}

	base := expr[:start-1]
	if base == "" {
		return expr, dateOffset{}, false
	}
	amount, err := strconv.Atoi(expr[start : len(expr)-1])
	if err != nil {
		return expr, dateOffset{}, false
	}
	return base, dateOffset{amount: sign * amount, unit: unit}, true
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

// apply shifts t by the offset. Hours are exact durations; days and larger
// steps are calendar steps so wall-clock dates survive DST transitions.
func (o dateOffset) apply(t time.Time) time.Time {
	switch o.unit {
	case dateUnitHour:
		return t.Add(time.Duration(o.amount) * time.Hour)
	case dateUnitDay:
		return t.AddDate(0, 0, o.amount)
	case dateUnitWeek:
		return t.AddDate(0, 0, 7*o.amount)
	case dateUnitMonth:
		return t.AddDate(0, o.amount, 0)
	case dateUnitYear:
		return t.AddDate(o.amount, 0, 0)
	}
	return t
}

// executionNowValue resolves the {{today}} and {{now}} builtins. Dates use the
// instance's system time zone, matching every other date the server derives.
func executionNowValue(name string) (time.Time, bool) {
	now := time.Now()
	switch name {
	case "today":
		return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()), true
	case "now":
		return now, true
	}
	return time.Time{}, false
}

// itemDateEventFields are the item columns persisted as calendar dates.
var itemDateEventFields = map[string]struct{}{
	"due_date":   {},
	"start_date": {},
	"end_date":   {},
}

// normalizeItemEventDateValue keeps date columns in their YYYY-MM-DD form.
// Events that travel through durable storage lose their time.Time and arrive
// as RFC3339 strings, which no date field or date offset accepts as-is.
func normalizeItemEventDateValue(field string, value any) any {
	if _, ok := itemDateEventFields[field]; !ok {
		return value
	}
	stamp, ok := executionTimeValue(value)
	if !ok {
		return value
	}
	return stamp.Format(time.DateOnly)
}

// executionTimeValue coerces resolved placeholder values into a timestamp.
// Item date columns arrive as time.Time while stored date custom fields and
// changed-field values arrive as YYYY-MM-DD strings.
func executionTimeValue(value any) (time.Time, bool) {
	switch value := value.(type) {
	case time.Time:
		return value, true
	case *time.Time:
		if value == nil {
			return time.Time{}, false
		}
		return *value, true
	case string:
		trimmed := strings.TrimSpace(value)
		if parsed, err := time.Parse(time.DateOnly, trimmed); err == nil {
			return parsed, true
		}
		if parsed, err := time.Parse(time.RFC3339, trimmed); err == nil {
			return parsed, true
		}
	}
	return time.Time{}, false
}

// applyDateOffset shifts a resolved value and keeps its representation: calendar
// dates stay YYYY-MM-DD while hour offsets that leave midnight become RFC3339
// timestamps. Both matter because a date read from the repository arrives as
// time.Time while the same date in a trigger context is a YYYY-MM-DD string.
func applyDateOffset(value any, offset dateOffset) (any, bool) {
	stamp, ok := executionTimeValue(value)
	if !ok {
		return nil, false
	}
	shifted := offset.apply(stamp)
	if original, ok := value.(string); ok {
		if _, err := time.Parse(time.DateOnly, strings.TrimSpace(original)); err == nil {
			return formatExecutionTime(shifted), true
		}
		return shifted.Format(time.RFC3339), true
	}
	return shifted, true
}

// formatExecutionTime renders midnight timestamps as calendar dates so they
// satisfy date-field validation, and everything else as RFC3339.
func formatExecutionTime(t time.Time) string {
	if t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0 && t.Nanosecond() == 0 {
		return t.Format(time.DateOnly)
	}
	return t.Format(time.RFC3339)
}
