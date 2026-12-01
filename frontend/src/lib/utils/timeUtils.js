// Shared helpers for time parsing and synchronization between duration strings and HH:MM values.

const FALLBACK_TIMEZONES = [
  'UTC',
  'Europe/Berlin',
  'Europe/London',
  'America/New_York',
  'America/Chicago',
  'America/Denver',
  'America/Los_Angeles',
  'America/Sao_Paulo',
  'Asia/Tokyo',
  'Australia/Sydney',
];

/**
 * Return the IANA timezone identifiers known to the runtime, so pickers can
 * offer every zone (including South America) instead of a hardcoded subset.
 * Falls back to a small curated set when Intl.supportedValuesOf is unavailable.
 */
export function listIanaTimezones() {
  try {
    if (typeof Intl !== 'undefined' && typeof Intl.supportedValuesOf === 'function') {
      return Intl.supportedValuesOf('timeZone');
    }
  } catch {
    // fall through to the curated list
  }
  return [...FALLBACK_TIMEZONES];
}

/**
 * Parse a duration string like "2h", "30m", "2h30m", "1d", or "3d 4h" (8 hours/day by default).
 * Returns total minutes.
 */
export function parseDuration(durationStr, hoursPerDay = 8) {
  if (!durationStr) return 0;

  const str = durationStr.toLowerCase().trim();
  let totalMinutes = 0;

  const daysMatch = str.match(/(\d+(?:\.\d+)?)\s*d/);
  const hoursMatch = str.match(/(\d+(?:\.\d+)?)\s*h/);
  const minutesMatch = str.match(/(\d+(?:\.\d+)?)\s*m/);

  if (daysMatch) {
    totalMinutes += parseFloat(daysMatch[1]) * hoursPerDay * 60;
  }
  if (hoursMatch) {
    totalMinutes += parseFloat(hoursMatch[1]) * 60;
  }
  if (minutesMatch) {
    totalMinutes += parseFloat(minutesMatch[1]);
  }

  return totalMinutes;
}

/**
 * Strict duration parse for values that become stored worklog minutes: the
 * whole trimmed string has to be a sequence of `number unit` tokens (d = 8h by
 * default, h, m) resolving to a whole number of minutes. Returns null for the
 * partial and sub-minute shapes the lenient parser would round away — "90ms"
 * (a stray "s") and "0.5m" (thirty seconds) are rejected, "0.5h" is 30 minutes.
 */
export function parseWholeMinutes(durationStr, hoursPerDay = 8) {
  const compact = String(durationStr ?? '')
    .toLowerCase()
    .replace(/\s+/g, '');
  if (!compact) return null;

  const token = /(\d+(?:\.\d+)?)([dhm])/g;
  let totalMinutes = 0;
  let offset = 0;
  for (const match of compact.matchAll(token)) {
    // A gap between tokens ("2h!30m") is a partial match, not a duration.
    if (match.index !== offset) return null;
    offset += match[0].length;
    const value = Number(match[1]);
    const unitMinutes = match[2] === 'd' ? hoursPerDay * 60 : match[2] === 'h' ? 60 : 1;
    totalMinutes += value * unitMinutes;
  }
  // Anything left over ("90ms", "2h!") means the string only partly matched.
  if (offset !== compact.length) return null;
  return Number.isInteger(totalMinutes) ? totalMinutes : null;
}

/**
 * Add minutes to an HH:MM time string and return the resulting HH:MM.
 */
export function addMinutesToTime(timeStr, minutes) {
  if (!timeStr) return '';

  const [hours, mins] = timeStr.split(':').map(Number);
  const date = new Date();
  date.setHours(hours, mins, 0, 0);
  date.setMinutes(date.getMinutes() + minutes);

  return date.toTimeString().slice(0, 5);
}

/**
 * Convert total minutes to a compact duration string.
 * Default: "1h30m" / "30m" / "8h".
 * With `withDays: true`, peels whole days (8h each by default) into a "Xd" prefix,
 * e.g. 1680 -> "3d 4h", 960 -> "2d".
 */
export function durationToString(totalMinutes, options = {}) {
  const { withDays = false, hoursPerDay = 8 } = options;
  const minutes = Math.max(0, Math.round(totalMinutes));

  if (withDays) {
    const minutesPerDay = hoursPerDay * 60;
    const days = Math.floor(minutes / minutesPerDay);
    const remainderMinutes = minutes - days * minutesPerDay;
    const hours = Math.floor(remainderMinutes / 60);
    const mins = remainderMinutes % 60;
    const parts = [];
    if (days > 0) parts.push(`${days}d`);
    if (hours > 0) parts.push(`${hours}h`);
    if (mins > 0) parts.push(`${mins}m`);
    return parts.length === 0 ? '0m' : parts.join(' ');
  }

  const hours = Math.floor(minutes / 60);
  const mins = minutes % 60;

  if (hours === 0) return `${mins}m`;
  if (mins === 0) return `${hours}h`;
  return `${hours}h${mins}m`;
}

/**
 * Convert total minutes to the spaced "1h 30m" form used by time reports,
 * timesheets, and the day planner. Returns '0m' for zero/negative input.
 */
export function formatDurationMinutes(totalMinutes) {
  const minutes = Math.max(0, Math.round(Number(totalMinutes) || 0));
  const hours = Math.floor(minutes / 60);
  const mins = minutes % 60;
  if (hours === 0) return `${mins}m`;
  if (mins === 0) return `${hours}h`;
  return `${hours}h ${mins}m`;
}

/**
 * Format an elapsed-millisecond span as "Nms" / "N.Ns". Callers pick the
 * decimal precision their surface needs (2 for compact log rows, 1 for
 * detail views). Returns '-' for non-finite input.
 */
export function formatElapsedMs(ms, decimals = 1) {
  if (!Number.isFinite(ms)) return '-';
  if (ms < 1000) return `${ms}ms`;
  return `${(ms / 1000).toFixed(decimals)}s`;
}

/**
 * Elapsed milliseconds between an action log's start and completion, or null
 * when either timestamp is missing.
 */
export function actionLogElapsedMs(log) {
  if (!log?.started_at || !log?.completed_at) return null;
  return new Date(log.completed_at).getTime() - new Date(log.started_at).getTime();
}

/**
 * Compute positive minutes between two HH:MM times; an end at or before the
 * start wraps to the next day (overnight entry). Returns 0 for invalid input.
 */
export function minutesBetweenTimes(startTime, endTime) {
  if (!startTime || !endTime) return 0;

  const [startHours, startMins] = startTime.split(':').map(Number);
  const [endHours, endMins] = endTime.split(':').map(Number);

  const startTotal = startHours * 60 + startMins;
  let endTotal = endHours * 60 + endMins;
  if (endTotal <= startTotal) {
    endTotal += 24 * 60;
  }

  return endTotal - startTotal;
}

/**
 * Provide guarded duration sync helpers to avoid infinite loops when updating start/end/duration.
 */
export function createDurationSync() {
  let isUpdating = false;

  function guard(fn) {
    if (isUpdating) return;
    isUpdating = true;
    try {
      fn();
    } finally {
      isUpdating = false;
    }
  }

  return {
    guard,
    isUpdating: () => isUpdating,
  };
}
