package businesstime

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

const AddHorizon = 5 * 366 * 24 * time.Hour

type ClockInterval struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

type Holiday struct {
	Date      string `json:"date,omitempty"`
	MonthDay  string `json:"month_day,omitempty"`
	Recurring bool   `json:"recurring,omitempty"`
	Name      string `json:"name,omitempty"`
}

type RawCalendar struct {
	Timezone        string                     `json:"timezone"`
	WeeklyIntervals map[string][]ClockInterval `json:"weekly_intervals"`
	Holidays        []Holiday                  `json:"holidays,omitempty"`
}

type Calendar struct {
	location *time.Location

	weekly [7][]minuteInterval

	weeklyDuration time.Duration

	holidays    map[int]struct{}
	recurring   map[[2]int]struct{}
	holidayList []Holiday
}

type minuteInterval struct {
	start int
	end   int
}

var weekdayNames = [7]string{
	"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday",
}

func Compile(raw RawCalendar) (*Calendar, error) {
	name := strings.TrimSpace(raw.Timezone)
	if name == "" {
		name = "UTC"
	}
	location, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("invalid IANA timezone %q", raw.Timezone)
	}

	calendar := &Calendar{
		location:    location,
		holidays:    make(map[int]struct{}),
		recurring:   make(map[[2]int]struct{}),
		holidayList: append([]Holiday(nil), raw.Holidays...),
	}

	seenWeekday := make(map[int]string, len(raw.WeeklyIntervals))
	for day, intervals := range raw.WeeklyIntervals {
		index, ok := weekdayIndex(day)
		if !ok {
			return nil, fmt.Errorf("unknown weekday %q", day)
		}
		if previous, ok := seenWeekday[index]; ok {
			return nil, fmt.Errorf("duplicate weekday %q (already defined as %q)", day, previous)
		}
		seenWeekday[index] = day
		for _, interval := range intervals {
			start, err := parseClock(interval.Start)
			if err != nil {
				return nil, fmt.Errorf("%s interval start: %w", day, err)
			}
			end, err := parseClock(interval.End)
			if err != nil {
				return nil, fmt.Errorf("%s interval end: %w", day, err)
			}
			if end <= start {
				return nil, fmt.Errorf("%s interval %s-%s must end after it starts", day, interval.Start, interval.End)
			}
			calendar.weekly[index] = append(calendar.weekly[index], minuteInterval{start: start, end: end})
		}
		sort.Slice(calendar.weekly[index], func(a, b int) bool {
			return calendar.weekly[index][a].start < calendar.weekly[index][b].start
		})
		calendar.weekly[index] = mergeIntervals(calendar.weekly[index])
	}
	for index := range calendar.weekly {
		calendar.weeklyDuration += weekdaySeconds(calendar.weekly[index])
	}

	for _, holiday := range raw.Holidays {
		if holiday.Recurring {
			month, day, err := parseMonthDay(holiday)
			if err != nil {
				return nil, fmt.Errorf("recurring holiday: %w", err)
			}
			calendar.recurring[[2]int{month, day}] = struct{}{}
			continue
		}
		date, err := time.Parse(time.DateOnly, strings.TrimSpace(holiday.Date))
		if err != nil {
			return nil, fmt.Errorf("holiday %q: use YYYY-MM-DD", holiday.Date)
		}
		calendar.holidays[civilDayNumber(date)] = struct{}{}
	}

	return calendar, nil
}

func CompileJSON(encoded string) (*Calendar, error) {
	raw, err := ParseRaw(encoded)
	if err != nil {
		return nil, err
	}
	return Compile(raw)
}

func FromStored(timezone string, weeklyIntervals, holidays json.RawMessage) (RawCalendar, error) {
	raw := RawCalendar{Timezone: timezone}
	if len(weeklyIntervals) > 0 {
		if err := json.Unmarshal(weeklyIntervals, &raw.WeeklyIntervals); err != nil {
			return RawCalendar{}, fmt.Errorf("decode weekly_intervals: %w", err)
		}
	}
	if len(holidays) > 0 {
		if err := json.Unmarshal(holidays, &raw.Holidays); err != nil {
			return RawCalendar{}, fmt.Errorf("decode holidays: %w", err)
		}
	}
	return raw, nil
}

func AlwaysOpenRaw(timezone string) RawCalendar {
	if strings.TrimSpace(timezone) == "" {
		timezone = "UTC"
	}
	allDay := []ClockInterval{{Start: "00:00", End: "24:00"}}
	weekly := make(map[string][]ClockInterval, 7)
	for _, day := range weekdayNames {
		weekly[day] = allDay
	}
	return RawCalendar{Timezone: timezone, WeeklyIntervals: weekly}
}

func ParseRaw(encoded string) (RawCalendar, error) {
	trimmed := strings.TrimSpace(encoded)
	if trimmed == "" {
		return AlwaysOpenRaw("UTC"), nil
	}
	var raw RawCalendar
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return RawCalendar{}, fmt.Errorf("decode calendar: %w", err)
	}
	return raw, nil
}

func (c *Calendar) Location() *time.Location { return c.location }

func (c *Calendar) WithinCalendarHours(instant time.Time) bool {
	local := instant.In(c.location)
	if c.isHoliday(local) {
		return false
	}
	for _, interval := range c.weekly[int(local.Weekday())] {
		start, end := c.intervalInstants(local, interval)
		if !instant.Before(start) && instant.Before(end) {
			return true
		}
	}
	return false
}

func (c *Calendar) AddCalendarTime(from time.Time, duration time.Duration) (time.Time, bool) {
	if duration <= 0 {
		return from, true
	}
	remaining := duration
	cursor := from
	horizon := from.Add(AddHorizon)
	for cursor.Before(horizon) {
		local := cursor.In(c.location)
		day := local
		advanced := false
		if !c.isHoliday(day) {
			for _, interval := range c.weekly[int(day.Weekday())] {
				start, end := c.intervalInstants(day, interval)
				if !end.After(cursor) {
					continue
				}
				segmentStart := start
				if segmentStart.Before(cursor) {
					segmentStart = cursor
				}
				if !end.After(segmentStart) {
					continue
				}
				segment := end.Sub(segmentStart)
				if remaining <= segment {
					return segmentStart.Add(remaining), true
				}
				remaining -= segment
				cursor = end
				advanced = true
			}
		}
		next := startOfNextDay(day.In(c.location))
		if !next.After(cursor) {
			if advanced {
				continue
			}
			next = cursor.Add(time.Second)
		}
		cursor = next
	}
	return time.Time{}, false
}

func (c *Calendar) ElapsedCalendarTime(from, to time.Time) time.Duration {
	if !to.After(from) {
		return 0
	}
	localFrom := from.In(c.location)
	localTo := to.In(c.location)

	cursor := localFrom
	firstDayEnd := startOfNextDay(cursor)
	total := time.Duration(0)
	if firstDayEnd.Before(localTo) {
		total += c.businessOnDay(cursor, firstDayEnd)
		cursor = firstDayEnd
	}

	lastDayStart := dayAtMidnight(localTo)
	days := civilDayNumber(lastDayStart) - civilDayNumber(cursor)
	if days > 0 {
		fullWeeks := days / 7
		if fullWeeks > 0 {
			interiorEnd := addCalendarDays(cursor, fullWeeks*7)
			total += time.Duration(fullWeeks) * c.weeklyDuration
			total -= c.holidaySeconds(cursor, interiorEnd)
			total += c.dstAdjustment(cursor, interiorEnd)
			cursor = interiorEnd
		}
		for cursor.Before(lastDayStart) {
			next := startOfNextDay(cursor)
			total += c.businessOnDay(cursor, next)
			cursor = next
		}
	}
	if cursor.Before(localTo) {
		total += c.businessOnDay(cursor, localTo)
	}
	return total
}

func (c *Calendar) NextOpening(from time.Time) (time.Time, bool) {
	if c.WithinCalendarHours(from) {
		return from, true
	}
	cursor := dayAtMidnight(from.In(c.location))
	horizon := from.Add(AddHorizon)
	for cursor.Before(horizon) {
		local := cursor.In(c.location)
		if !c.isHoliday(local) {
			for _, interval := range c.weekly[int(local.Weekday())] {
				start, end := c.intervalInstants(local, interval)
				if start.After(from) {
					return start, true
				}
				if from.Before(end) {
					return from, true
				}
			}
		}
		cursor = startOfNextDay(cursor)
	}
	return time.Time{}, false
}

func (c *Calendar) businessOnDay(windowStart, windowEnd time.Time) time.Duration {
	local := dayAtMidnight(windowStart.In(c.location))
	if c.isHoliday(local) {
		return 0
	}
	var total time.Duration
	for _, interval := range c.weekly[int(local.Weekday())] {
		start, end := c.intervalInstants(local, interval)
		if start.Before(windowStart) {
			start = windowStart
		}
		if end.After(windowEnd) {
			end = windowEnd
		}
		if end.After(start) {
			total += end.Sub(start)
		}
	}
	return total
}

func (c *Calendar) holidaySeconds(start, end time.Time) time.Duration {
	startDay := civilDayNumber(dayAtMidnight(start.In(c.location)))
	endDay := civilDayNumber(dayAtMidnight(end.In(c.location)))
	var total time.Duration
	seen := make(map[int]struct{})
	addHoliday := func(midnight time.Time) {
		day := civilDayNumber(midnight)
		if day < startDay || day >= endDay {
			return
		}
		if _, ok := seen[day]; ok {
			return
		}
		seen[day] = struct{}{}
		total += weekdaySeconds(c.weekly[int(midnight.Weekday())])
	}
	for day := range c.holidays {
		startDayTime := time.Unix(int64(day)*86400, 0).UTC()
		if midnight, ok := civilDayStart(startDayTime.Year(), startDayTime.Month(), startDayTime.Day(), c.location); ok {
			addHoliday(midnight)
		}
	}
	startYear := start.In(c.location).Year()
	endYear := end.In(c.location).Year()
	for monthDay := range c.recurring {
		for year := startYear; year <= endYear; year++ {
			midnight, ok := civilDayStart(year, time.Month(monthDay[0]), monthDay[1], c.location)
			if !ok {
				continue
			}
			addHoliday(midnight)
		}
	}
	return total
}

func (c *Calendar) dstAdjustment(start, end time.Time) time.Duration {
	const step = 7 * 24 * time.Hour
	loc := c.location
	var total time.Duration
	apply := func(instant time.Time) {
		day := dayAtMidnight(instant.In(loc))
		if c.isHoliday(day) {
			return
		}
		nominal := weekdaySeconds(c.weekly[int(day.Weekday())])
		total += c.businessOnDay(day, startOfNextDay(day)) - nominal
	}
	findTransition := func(lo, hi time.Time, previousOffset int) time.Time {
		for hi.Sub(lo) > time.Second {
			mid := lo.Add(hi.Sub(lo) / 2)
			if _, midOffset := mid.In(loc).Zone(); midOffset == previousOffset {
				lo = mid
			} else {
				hi = mid
			}
		}
		return hi
	}

	_, startOffset := start.In(loc).Zone()
	if _, beforeOffset := start.Add(-time.Second).In(loc).Zone(); beforeOffset != startOffset {
		apply(start)
	}
	cursor := start
	previousOffset := startOffset
	for cursor.Before(end) {
		next := cursor.Add(step)
		if next.After(end) {
			next = end
		}
		_, offset := next.In(loc).Zone()
		if offset != previousOffset {
			hi := findTransition(cursor, next, previousOffset)
			if hi.Before(end) {
				apply(hi)
			}
			previousOffset = offset
		}
		cursor = next
	}
	return total
}

func (c *Calendar) isHoliday(local time.Time) bool {
	if _, ok := c.holidays[civilDayNumber(local)]; ok {
		return true
	}
	if len(c.recurring) == 0 {
		return false
	}
	_, ok := c.recurring[[2]int{int(local.Month()), local.Day()}]
	return ok
}

func (c *Calendar) intervalInstants(day time.Time, interval minuteInterval) (start, end time.Time) {
	year, month, date := day.In(c.location).Date()
	start = resolveWallClock(year, month, date, interval.start, c.location)
	if interval.end >= 24*60 {
		end = startOfNextDay(start)
	} else {
		end = resolveWallClock(year, month, date, interval.end, c.location)
	}
	return start, end
}

func resolveWallClock(year int, month time.Month, day, minutes int, loc *time.Location) time.Time {
	hour, minute := minutes/60, minutes%60
	candidate := time.Date(year, month, day, hour, minute, 0, 0, loc)
	local := candidate.In(loc)
	if local.Year() == year && local.Month() == month && local.Day() == day && local.Hour() == hour && local.Minute() == minute {
		return candidate
	}
	cursor := dayStart(year, month, day, loc)
	for i := 0; i < 24*60; i++ {
		local := cursor.In(loc)
		if local.Year() == year && local.Month() == month && local.Day() == day && local.Hour()*60+local.Minute() >= minutes {
			return cursor
		}
		cursor = cursor.Add(time.Minute)
	}
	return candidate
}

func mergeIntervals(intervals []minuteInterval) []minuteInterval {
	if len(intervals) < 2 {
		return intervals
	}
	merged := make([]minuteInterval, 0, len(intervals))
	for _, interval := range intervals {
		if len(merged) == 0 || interval.start > merged[len(merged)-1].end {
			merged = append(merged, interval)
			continue
		}
		last := &merged[len(merged)-1]
		if interval.end > last.end {
			last.end = interval.end
		}
	}
	return merged
}

func weekdaySeconds(intervals []minuteInterval) time.Duration {
	var total time.Duration
	for _, interval := range intervals {
		total += time.Duration(interval.end-interval.start) * time.Minute
	}
	return total
}

func weekdayIndex(name string) (int, bool) {
	normalized := strings.ToLower(strings.TrimSpace(name))
	for index, candidate := range weekdayNames {
		if normalized == candidate || normalized == candidate[:3] {
			return index, true
		}
	}
	return 0, false
}

func parseClock(value string) (int, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "24:00" {
		return 24 * 60, nil
	}
	parsed, err := time.Parse("15:04", trimmed)
	if err != nil {
		return 0, fmt.Errorf("time %q must be HH:MM", value)
	}
	return parsed.Hour()*60 + parsed.Minute(), nil
}

func parseMonthDay(holiday Holiday) (month, day int, err error) {
	value := strings.TrimSpace(holiday.MonthDay)
	if value == "" {
		date, err := time.Parse(time.DateOnly, strings.TrimSpace(holiday.Date))
		if err != nil {
			return 0, 0, fmt.Errorf("recurring holiday needs month_day or a date")
		}
		return int(date.Month()), date.Day(), nil
	}
	parsed, err := time.Parse("01-02", value)
	if err != nil {
		return 0, 0, fmt.Errorf("month_day %q must be MM-DD", value)
	}
	return int(parsed.Month()), parsed.Day(), nil
}

func dayAtMidnight(t time.Time) time.Time {
	year, month, day := t.Date()
	return dayStart(year, month, day, t.Location())
}

func dayStart(year int, month time.Month, day int, loc *time.Location) time.Time {
	start := time.Date(year, month, day, 0, 0, 0, 0, loc)
	for i := 0; i < 4; i++ {
		y, m, d := start.In(loc).Date()
		if y == year && m == month && d == day {
			break
		}
		start = start.Add(time.Hour)
	}
	return start
}

func civilDayStart(year int, month time.Month, day int, loc *time.Location) (time.Time, bool) {
	noon := time.Date(year, month, day, 12, 0, 0, 0, loc)
	y, m, d := noon.In(loc).Date()
	if y != year || m != month || d != day {
		return time.Time{}, false
	}
	return dayStart(year, month, day, loc), true
}

func addCalendarDays(t time.Time, days int) time.Time {
	year, month, day := t.Date()
	noon := time.Date(year, month, day, 12, 0, 0, 0, t.Location()).AddDate(0, 0, days)
	y, m, d := noon.Date()
	return dayStart(y, m, d, t.Location())
}

func startOfNextDay(t time.Time) time.Time {
	return addCalendarDays(t, 1)
}

func civilDayNumber(t time.Time) int {
	year, month, day := t.Date()
	return int(time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Unix() / 86400)
}
