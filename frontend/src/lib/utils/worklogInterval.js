// Worklog interval rules for the log-time form.
//
// The form has three values — start clock, end clock, raw duration text — of
// which the user supplies two; the third is derived. Whatever the pair, the
// result is validated as the clock pair the API will store: both clocks must
// exist unambiguously in the selected date's timezone (the server rejects DST
// gaps and folds), the end resolves on the selected date or the following day,
// and the elapsed span has to be 1-1,440 minutes. A duration that cannot be
// read back from its generated pair — 24 hours landing past midnight on a
// spring-forward date, for example — is reported instead of being shortened,
// and a valid result reopens as the same interval.

import { durationToString, parseWholeMinutes } from './timeUtils.js';
import {
  addDaysToKey,
  formatClockInZone,
  instantForCivilClock,
  minutesBetweenCivilClocks,
} from './worklogTimezone.js';

/** One worklog may not exceed a single day; mirrors the server's limit. */
export const MAX_WORKLOG_MINUTES = 24 * 60;

/**
 * @typedef {'start'|'end'|'duration'} WorklogValue
 * @typedef {null|'incomplete'|'invalid-duration'|'invalid-clock'|'empty-interval'|'out-of-range'|'unrepresentable'} WorklogIntervalError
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
  // The result is authoritative: supplied values come back as given, the
  // derived one is filled in, and a value the pair neither supplied nor derived
  // is empty so the form cannot show a stale clock.
  const result = (extra) => ({
    start: provided.start ? start : '',
    end: provided.end ? end : '',
    duration: provided.duration ? text : '',
    minutes: null,
    derived: null,
    error: null,
    ...extra,
  });

  if (provided.duration) {
    const minutes = parseWholeMinutes(text);
    if (minutes == null || minutes <= 0 || minutes > MAX_WORKLOG_MINUTES) {
      // An unusable duration only invalidates the edit; the clocks the user can
      // see stay where they are.
      return {
        start,
        end,
        duration: text,
        minutes: null,
        derived: null,
        error: 'invalid-duration',
      };
    }
  }

  if (provided.start && provided.end) {
    // Two equal clocks read as a full day, which is the stored shape of a 24h
    // entry; without a duration they are the sub-minute draft shape instead.
    if (start === end && !text) return result({ error: 'empty-interval' });
    const minutes = minutesBetweenCivilClocks(date, start, end, timezone);
    if (minutes <= 0) return result({ error: 'invalid-clock' });
    if (minutes > MAX_WORKLOG_MINUTES) return result({ error: 'out-of-range' });
    return result({ duration: durationToString(minutes), minutes, derived: 'duration' });
  }

  if (provided.start && provided.duration) {
    const minutes = parseWholeMinutes(text);
    const startInstant = instantForCivilClock(date, start, timezone);
    if (startInstant == null) return result({ error: 'invalid-clock' });
    const endClock = formatClockInZone(startInstant + minutes * 60, timezone);
    // The API resolves the end on the selected date, or the following day when
    // it is not after the start. The derived clock has to read back as exactly
    // the requested span, otherwise the pair would store something else.
    const readBack = minutesBetweenCivilClocks(date, start, endClock, timezone);
    if (readBack <= 0) return result({ error: 'invalid-clock' });
    return readBack === minutes
      ? result({ end: endClock, minutes, derived: 'end' })
      : result({ minutes, error: 'unrepresentable' });
  }

  if (provided.end && provided.duration) {
    const minutes = parseWholeMinutes(text);
    // The supplied end may be today's occurrence or tomorrow's (an overnight
    // entry); keep the pair that reads back as the requested span.
    let resolvable = false;
    for (const day of [date, addDaysToKey(date, 1)]) {
      const endInstant = instantForCivilClock(day, end, timezone);
      if (endInstant == null) continue;
      resolvable = true;
      const startClock = formatClockInZone(endInstant - minutes * 60, timezone);
      if (minutesBetweenCivilClocks(date, startClock, end, timezone) === minutes) {
        return result({ start: startClock, end, minutes, derived: 'start' });
      }
    }
    return result({ minutes, error: resolvable ? 'unrepresentable' : 'invalid-clock' });
  }

  if (provided.duration) {
    return result({ minutes: parseWholeMinutes(text) });
  }

  return result({ error: 'incomplete' });
}
