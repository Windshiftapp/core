import { toLogical } from '../runtime/contextPath.js';
import {
  getClockOffset,
  getSampleCount,
  isClockDriftSignificant,
  updateOffset,
} from '../utils/serverClock.js';
import { READ_PRIORITY, scheduleRead } from './readScheduler.js';

const RETRY_MAX_ATTEMPTS = 3;
const RETRY_MAX_ELAPSED_MS = 30000;
const RETRY_DEFAULT_DELAYS_MS = [1000, 2000];
const RETRY_JITTER_MS = 250;

export const API_BASE = '/api';
export const API_V2_BASE = '/api/v2';
export const ADMIN_UI_MUTATION_EVENT = 'windshift:admin-ui-mutation';
export const API_MUTATION_EVENT = 'windshift:api-mutation';

let driftWarningShown = false;

const apiEventHandlers = {
  /** @type {null | (() => void)} */
  onAuthExpired: null,
  /** @type {null | ((event: { offsetMs: number }) => void)} */
  onClockDrift: null,
};

/**
 * @param {{ onAuthExpired?: (() => void) | null, onClockDrift?: ((event: { offsetMs: number }) => void) | null }} [handlers]
 */
export function configureAPIEventHandlers(handlers = {}) {
  if ('onAuthExpired' in handlers) apiEventHandlers.onAuthExpired = handlers.onAuthExpired ?? null;
  if ('onClockDrift' in handlers) apiEventHandlers.onClockDrift = handlers.onClockDrift ?? null;
}

const SAFE_METHODS = ['GET', 'HEAD', 'OPTIONS'];

let documentUnloading = false;
if (typeof window !== 'undefined') {
  window.addEventListener('pagehide', () => {
    documentUnloading = true;
  });
  window.addEventListener('pageshow', () => {
    documentUnloading = false;
  });
}

function requestLocale() {
  if (typeof document !== 'undefined' && document.documentElement.lang) {
    return document.documentElement.lang;
  }
  if (typeof localStorage !== 'undefined') {
    const saved = localStorage.getItem('windshift-locale');
    if (saved) return saved;
  }
  return typeof navigator !== 'undefined' ? navigator.language : 'en';
}

let apiRequestSessionKey = null;
const inFlightGetRequests = new Map();

function normalizeGETEndpoint(endpoint) {
  try {
    const url = new URL(endpoint, 'https://windshift.invalid');
    url.searchParams.sort();
    return `${url.pathname}${url.search}`;
  } catch {
    return endpoint;
  }
}

function inFlightGETKey(base, endpoint, options) {
  if (!apiRequestSessionKey) return null;
  const method = String(options?.method || 'GET').toUpperCase();
  if (method !== 'GET') return null;

  const optionKeys = Object.keys(options || {});
  if (optionKeys.some((key) => key !== 'method' && key !== 'readPolicy')) return null;

  return `${apiRequestSessionKey}|${requestLocale()}|${base}|${normalizeGETEndpoint(endpoint)}`;
}

function isAdminUIPath() {
  if (typeof window === 'undefined') return false;
  const pathname = toLogical(window.location.pathname);
  return pathname === '/admin' || pathname.startsWith('/admin/');
}

function notifyAPIMutation(endpoint, method) {
  if (typeof window === 'undefined') return;
  const detail = { endpoint, method };
  window.dispatchEvent(new CustomEvent(API_MUTATION_EVENT, { detail }));
  if (isAdminUIPath()) {
    window.dispatchEvent(new CustomEvent(ADMIN_UI_MUTATION_EVENT, { detail }));
  }
}

export function setAPIRequestSessionKey(sessionKey) {
  const nextKey = sessionKey == null ? null : String(sessionKey);
  if (nextKey === apiRequestSessionKey) return;
  apiRequestSessionKey = nextKey;
  inFlightGetRequests.clear();
}

export function clearAPIRequestSessionKey() {
  setAPIRequestSessionKey(null);
}

function isCanceledRequest(error) {
  const code = String(error?.code ?? error?.errorCode ?? '').toLowerCase();
  return code === 'request_canceled';
}

/**
 * @param {Response} response
 * @param {string} responseText
 * @returns {Error}
 */
function createApiError(response, responseText) {
  let fallbackMessage = `Request failed: ${response.statusText}`;
  if (!responseText && (response.status === 502 || response.status === 504)) {
    fallbackMessage = 'The server took too long to respond. Please try again shortly.';
  }
  const error = new Error(responseText || fallbackMessage);

  try {
    const parsed = JSON.parse(responseText);
    const payload =
      typeof parsed.error === 'object' && parsed.error !== null ? parsed.error : parsed;
    /** @type {any} */ (error).code = payload.code;
    /** @type {any} */ (error).errorCode = payload.code;
    /** @type {any} */ (error).details = payload.details || {};
    /** @type {any} */ (error).requestId = parsed.request_id;
    /** @type {any} */ (error).body = parsed;
    /** @type {any} */ (error).passkey_required = parsed.passkey_required === true;
    /** @type {any} */ (error).enrollment_required = parsed.enrollment_required === true;
    /** @type {any} */ (error).sso_required = parsed.sso_required === true;
    /** @type {any} */ (error).policy_message = parsed.policy_message;
    error.message =
      (typeof parsed.error === 'string' ? parsed.error : payload.message) || error.message;
  } catch {}

  /** @type {any} */ (error).status = response.status;
  /** @type {any} */ (error).statusText = response.statusText;
  /** @type {any} */ (error).retryAfter = response.headers?.get?.('Retry-After') ?? null;
  /** @type {any} */ (error).serverDate = response.headers?.get?.('Date') ?? null;

  return error;
}

/**
 * @param {string} base
 * @param {string} endpoint
 * @param {RequestInit & { timeout?: number; text?: boolean }} [options]
 */
async function performFetchAPI(base, endpoint, options = {}) {
  const {
    timeout: requestedTimeout = 0,
    signal: callerSignal,
    text: asText = false,
    ...fetchOptions
  } = options;
  const isFormData = typeof FormData !== 'undefined' && fetchOptions.body instanceof FormData;
  const headers = isFormData
    ? { 'Accept-Language': requestLocale(), ...fetchOptions.headers }
    : {
        'Content-Type': 'application/json',
        'Accept-Language': requestLocale(),
        ...fetchOptions.headers,
      };

  const timeoutMs = Number(requestedTimeout);
  const hasTimeout = Number.isFinite(timeoutMs) && timeoutMs > 0;
  const controller = hasTimeout ? new AbortController() : null;
  let timedOut = false;
  let timeoutId;
  let removeCallerAbortListener = () => {};

  if (controller && callerSignal) {
    const abortFromCaller = () => controller.abort();
    if (callerSignal.aborted) abortFromCaller();
    else {
      callerSignal.addEventListener('abort', abortFromCaller, { once: true });
      removeCallerAbortListener = () => callerSignal.removeEventListener('abort', abortFromCaller);
    }
  }
  if (controller) {
    timeoutId = setTimeout(() => {
      timedOut = true;
      controller.abort();
    }, timeoutMs);
  }

  const cleanup = () => {
    if (timeoutId !== undefined) clearTimeout(timeoutId);
    removeCallerAbortListener();
  };

  const timeoutError = () => {
    const error = new Error(
      'The server took too long to respond. Check your connection and try again.'
    );
    /** @type {any} */ (error).status = 0;
    /** @type {any} */ (error).code = 'REQUEST_TIMEOUT';
    return error;
  };

  let response;
  try {
    response = await fetch(`${base}${endpoint}`, {
      ...fetchOptions,
      credentials: 'same-origin',
      headers,
      signal: controller?.signal ?? callerSignal,
    });
  } catch (err) {
    cleanup();
    if (timedOut) throw timeoutError();
    if (err?.name === 'AbortError') throw err;
    if (err instanceof TypeError && documentUnloading) {
      throw new DOMException('The document was unloaded', 'AbortError');
    }
    const networkError = new Error(
      'Unable to connect to the server. Check your connection and try again.'
    );
    /** @type {any} */ (networkError).status = 0;
    /** @type {any} */ (networkError).code = 'NETWORK_ERROR';
    throw networkError;
  }

  try {
    updateOffset(response.headers.get('Date'));

    if (!driftWarningShown && getSampleCount() >= 3 && isClockDriftSignificant()) {
      driftWarningShown = true;
      apiEventHandlers.onClockDrift?.({ offsetMs: getClockOffset() });
    }

    if (!response.ok) {
      let errorData = '';
      try {
        errorData = await response.text();
      } catch (_e) {}
      const apiError = createApiError(response, errorData);
      if (isCanceledRequest(apiError)) {
        throw new DOMException('The request was canceled', 'AbortError');
      }
      if (
        response.status === 401 &&
        !endpoint.startsWith('/customer-access/') &&
        !endpoint.startsWith('/portal/') &&
        !endpoint.startsWith('/public/board/') &&
        /** @type {any} */ (apiError).code !== 'AUTHENTICATION_PENDING'
      ) {
        apiEventHandlers.onAuthExpired?.();
      }
      throw apiError;
    }

    let result = null;
    if (response.status !== 204) {
      const contentType = response.headers.get('content-type');
      if (asText) {
        result = await response.text();
      } else if (contentType?.includes('application/json')) {
        result = await response.json();
      }
    }

    const method = String(fetchOptions.method || 'GET').toUpperCase();
    if (!SAFE_METHODS.includes(method)) {
      notifyAPIMutation(endpoint, method);
    }

    return result;
  } catch (error) {
    if (timedOut) throw timeoutError();
    throw error;
  } finally {
    cleanup();
  }
}

export function fetchAPI(endpoint, options = {}) {
  return fetchFromAPI(API_BASE, endpoint, options);
}

export function fetchAPIV2(endpoint, options = {}) {
  return fetchFromAPI(API_V2_BASE, endpoint, options);
}

function isSafeReadMethod(options) {
  return SAFE_METHODS.includes(String(options?.method || 'GET').toUpperCase());
}

/**
 * @param {any} error
 * @param {number} attempt
 * @param {() => number} [random]
 */
export function concurrencyRetryDelayMs(error, attempt, random = Math.random) {
  return parseRetryAfterMs(error, attempt) + random() * RETRY_JITTER_MS;
}

function parseRetryAfterMs(error, attemptIndex) {
  const fallback = RETRY_DEFAULT_DELAYS_MS[attemptIndex] ?? RETRY_DEFAULT_DELAYS_MS.at(-1);
  const header = error?.retryAfter;
  if (header == null || String(header).trim() === '') return fallback;

  const seconds = Number(header);
  if (Number.isFinite(seconds) && seconds >= 0) return seconds * 1000;

  const dateMs = Date.parse(header);
  if (Number.isNaN(dateMs)) return fallback;

  const serverNow = Date.parse(error?.serverDate);
  const now = Number.isNaN(serverNow) ? Date.now() : serverNow;
  return Math.max(0, dateMs - now);
}

function abortError() {
  return new DOMException('The read was aborted', 'AbortError');
}

function sleepWithAbort(ms, signal) {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(abortError());
      return;
    }
    let timer;
    const onAbort = () => {
      clearTimeout(timer);
      signal?.removeEventListener('abort', onAbort);
      reject(abortError());
    };
    timer = setTimeout(() => {
      signal?.removeEventListener('abort', onAbort);
      resolve();
    }, ms);
    signal?.addEventListener('abort', onAbort, { once: true });
  });
}

function performFetchAttempt(base, endpoint, options) {
  const { readPolicy, ...rest } = options;
  const priority = readPolicy?.priority;
  if (priority !== READ_PRIORITY.FOREGROUND && priority !== READ_PRIORITY.BACKGROUND) {
    return performFetchAPI(base, endpoint, rest);
  }
  return scheduleRead(priority, rest.signal, (signal) =>
    performFetchAPI(base, endpoint, { ...rest, signal })
  );
}

async function performFetchWithRetry(base, endpoint, options) {
  if (!isSafeReadMethod(options)) {
    return performFetchAttempt(base, endpoint, options);
  }

  const startedAt = Date.now();
  const sessionKey = apiRequestSessionKey;
  let lastError;

  for (let attempt = 0; attempt < RETRY_MAX_ATTEMPTS; attempt += 1) {
    try {
      return await performFetchAttempt(base, endpoint, options);
    } catch (error) {
      lastError = error;
      if (/** @type {any} */ (error)?.status !== 429) throw error;
      const isLastAttempt = attempt >= RETRY_MAX_ATTEMPTS - 1;
      const sessionReplaced = sessionKey !== null && apiRequestSessionKey !== sessionKey;
      if (isLastAttempt || sessionReplaced) throw error;

      const delayMs = parseRetryAfterMs(error, attempt);
      const remainingMs = RETRY_MAX_ELAPSED_MS - (Date.now() - startedAt);
      if (delayMs > remainingMs) throw error;

      await sleepWithAbort(concurrencyRetryDelayMs(error, attempt), options?.signal);

      if (sessionKey !== null && apiRequestSessionKey !== sessionKey) throw lastError;
    }
  }

  throw lastError;
}

export async function fetchV2Data(endpoint, options = {}) {
  const document = await fetchAPIV2(endpoint, options);
  return document?.data;
}

export async function fetchV2Text(endpoint, options = {}) {
  return fetchAPIV2(endpoint, { ...options, text: true });
}

export async function fetchAllV2Pages(endpoint, options = {}) {
  const { pageSize = 100, ...fetchOptions } = options;
  const url = new URL(endpoint, 'https://windshift.invalid');
  url.searchParams.set('page_size', String(pageSize));
  const items = [];
  const seenIds = new Set();
  let page = 1;
  let totalPages = 1;
  do {
    url.searchParams.set('page', String(page));
    const document = await fetchAPIV2(`${url.pathname}${url.search}`, fetchOptions);
    for (const item of document?.data ?? []) {
      const key = item?.id ?? item?.key;
      if (key !== undefined && key !== null) {
        const dedupeKey = String(key);
        if (seenIds.has(dedupeKey)) continue;
        seenIds.add(dedupeKey);
      }
      items.push(item);
    }
    totalPages = document?.pagination?.total_pages ?? 0;
    page += 1;
  } while (page <= totalPages);
  return items;
}

function fetchFromAPI(base, endpoint, options) {
  const key = inFlightGETKey(base, endpoint, options);
  if (!key) return performFetchWithRetry(base, endpoint, options);

  const existing = inFlightGetRequests.get(key);
  if (existing) return existing;

  let trackedRequest;
  trackedRequest = performFetchWithRetry(base, endpoint, options).finally(() => {
    if (inFlightGetRequests.get(key) === trackedRequest) {
      inFlightGetRequests.delete(key);
    }
  });
  inFlightGetRequests.set(key, trackedRequest);
  return trackedRequest;
}

export const get = (endpoint) => fetchAPI(endpoint);
export const post = (endpoint, data) =>
  fetchAPI(endpoint, {
    method: 'POST',
    body: JSON.stringify(data),
  });
export const put = (endpoint, data) =>
  fetchAPI(endpoint, {
    method: 'PUT',
    body: JSON.stringify(data),
  });
export const del = (endpoint) =>
  fetchAPI(endpoint, {
    method: 'DELETE',
  });
