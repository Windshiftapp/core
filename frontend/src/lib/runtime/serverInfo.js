const BASE_URL_KEY = '__WINDSHIFT_BASE_URL__';
const BASE_URL_CONFIGURED_KEY = '__WINDSHIFT_BASE_URL_CONFIGURED__';

/** @returns {string | null} */
export function serverBaseURL() {
  if (typeof window === 'undefined') return null;
  const raw = /** @type {any} */ (window)[BASE_URL_KEY];
  if (typeof raw !== 'string') return null;
  return raw.replace(/\/+$/, '');
}

/** @returns {boolean | null} */
export function isServerBaseURLConfigured() {
  if (typeof window === 'undefined') return null;
  const raw = /** @type {any} */ (window)[BASE_URL_CONFIGURED_KEY];
  return typeof raw === 'boolean' ? raw : null;
}
