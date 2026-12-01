// Worklog interval rules for the log-time form.
//
// The form has three values — start clock, end clock, raw duration text — of
// which the user supplies two; the third is derived. The API stores a clock pair
// on one civil date (an end at or before the start resolves on the following
// day) plus the elapsed minutes, so clocks are authoritative whenever both
// exist. A duration whose clock pair would read back as a different span (for
// example 24 hours across a DST change landing on a clock the pair cannot
// express) is reported instead of being silently shortened.

import { durationToString, parseWholeMinutes } from './timeUtils.js';
import {
  formatClockInZone,
  instantForCivilClock,
  minutesBetweenCivilClocks,
} from './worklogTimezone.js';

/** One worklog may not exceed a single day; mirrors the server's limit. */
export const MAX_WORKLOG_MINUTES = 24 * 60;

/**
 * @typedef {'start'|'end'|'duration'} WorklogValue
 * @typedef {null|'incomplete'|'invalid-duration'|'empty-interval'|'unrepresentable'} WorklogIntervalError
 * @typedef {{
 *   start: string,
 *   end: string,
 *   duration: string,
 *   minutes: number|null,
 *   derived: WorklogValue|null,
 *   error: WorklogIntervalError
 * }} WorklogInterval
 */

/**
 * Resolve the interval from the two values the user supplied.
 *
 * @param {{
 *   supplied?: WorklogValue[],
 *   date: string,
 *   timezone: string,
 *   start?: string,
 *   end?: string,
 *   duration?: string
 * }} input
 * @returns {WorklogInterval}
 */
export function resolveWorklogInterval({
  supplied = [],
  date,
  timezone,
  start = '',
  end = '',
  duration = '',
}) {
  const text = String(duration ?? '').trim();
  const values = new Set(supplied);
  const provided = {
    start: values.has('start') && !!start,
    end: values.has('end') && !!end,
    duration: values.has('duration') && !!text,
  };
  const result = (extra) => ({
    start,
    end,
    duration: text,
    minutes: null,
    derived: null,
    error: null,
    ...extra,
  });

  if (provided.duration) {
    const minutes = parseWholeMinutes(text);
    if (minutes == null || minutes <= 0 || minutes > MAX_WORKLOG_MINUTES) {
      return result({ error: 'invalid-duration' });
    }
  }

  if (provided.start && provided.end) {
    // Equal clocks read as a full day in the API. Only an explicit 24h duration
    // (the stored shape of such an entry) says the user means it; otherwise it
    // is the sub-minute draft shape.
    if (start === end) {
      return parseWholeMinutes(text) === MAX_WORKLOG_MINUTES
        ? result({ minutes: MAX_WORKLOG_MINUTES })
        : result({ error: 'empty-interval' });
    }
    const minutes = minutesBetweenCivilClocks(date, start, end, timezone);
    return minutes > 0
      ? result({ duration: durationToString(minutes), minutes, derived: 'duration' })
      : result({ error: 'empty-interval' });
  }

  if (provided.start && provided.duration) {
    const minutes = parseWholeMinutes(text);
    const startInstant = instantForCivilClock(date, start, timezone);
    if (startInstant == null) return result({ error: 'incomplete' });
    const endClock = formatClockInZone(startInstant + minutes * 60, timezone);
    return minutesBetweenCivilClocks(date, start, endClock, timezone) === minutes
      ? result({ end: endClock, minutes, derived: 'end' })
      : result({ minutes, error: 'unrepresentable' });
  }

  if (provided.end && provided.duration) {
    const minutes = parseWholeMinutes(text);
    const endInstant = instantForCivilClock(date, end, timezone);
    if (endInstant == null) return result({ error: 'incomplete' });
    const startClock = formatClockInZone(endInstant - minutes * 60, timezone);
    return minutesBetweenCivilClocks(date, startClock, end, timezone) === minutes
      ? result({ start: startClock, minutes, derived: 'start' })
      : result({ minutes, error: 'unrepresentable' });
  }

  if (provided.duration) {
    return result({ minutes: parseWholeMinutes(text) });
  }

  return result({ error: 'incomplete' });
}
