const SAMPLE_COUNT = 5;
export const DRIFT_THRESHOLD_MS = 60_000;

/** @type {{id: number, at: number, serverTime: number, clientTime: number, offsetMs: number}[]} */
let samples = [];
let clockOffset = 0;
let nextSampleId = 1;

/** @param {string} serverDateHeader */
export function updateOffset(serverDateHeader) {
  if (!serverDateHeader) return;

  const serverTime = new Date(serverDateHeader).getTime();
  if (Number.isNaN(serverTime)) return;

  const clientTime = Date.now();
  samples.push({
    id: nextSampleId++,
    at: clientTime,
    serverTime,
    clientTime,
    offsetMs: serverTime - clientTime,
  });

  if (samples.length > SAMPLE_COUNT) {
    samples = samples.slice(-SAMPLE_COUNT);
  }

  const sorted = samples.map((s) => s.offsetMs).sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  clockOffset =
    sorted.length % 2 === 0 ? (sorted[middle - 1] + sorted[middle]) / 2 : sorted[middle];
}

/** @returns {Date} */
export function serverNow() {
  return new Date(Date.now() + clockOffset);
}

/** @returns {number} */
export function getClockOffset() {
  return clockOffset;
}

/** @returns {boolean} */
export function isClockDriftSignificant() {
  return Math.abs(clockOffset) > DRIFT_THRESHOLD_MS;
}

/** @returns {number} */
export function getSampleCount() {
  return samples.length;
}

/** @returns {{id: number, at: number, serverTime: number, clientTime: number, offsetMs: number}[]} */
export function getSamples() {
  return samples.slice();
}
