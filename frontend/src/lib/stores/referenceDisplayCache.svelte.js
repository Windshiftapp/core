import { assets } from '../api/assets.js';
import {
  itemTypes as itemTypesApi,
  priorities as prioritiesApi,
  screens as screensApi,
} from '../api/configuration.js';
import { notificationSettings as notificationSettingsApi } from '../api/notifications.js';
import { getUsers } from '../api/users.js';
import { statuses as statusesApi, workflows as workflowsApi } from '../api/workflows.js';
import { i18n } from './i18n.svelte.js';
import { surfaceError } from './toasts.svelte.js';

const ASSET_CACHE_TTL_MS = 5 * 60_000;
const MAX_ASSET_CACHE_ENTRIES = 2000;
const ASSET_BATCH_SIZE = 500;

function validAssetID(value) {
  const id = Number.parseInt(String(value), 10);
  return Number.isFinite(id) && id > 0 ? id : null;
}

// Load state for one lazily loaded catalog. `revision` changes on invalidate or
// reset, and `locale` records which language the loaded labels belong to, so
// responses from an older request or another locale are never accepted.
function catalogState(load) {
  return { load, loaded: false, promise: null, revision: 0, retryAt: 0, locale: null };
}

// After a failed catalog load, labels fall back for this long before retrying.
const CATALOG_RETRY_DELAY_MS = 30_000;

// A document that is hidden is navigating away or in the background, so its
// cancelled prefetches are not reported as failures.
function documentIsHidden() {
  return typeof document !== 'undefined' && document.visibilityState === 'hidden';
}

class ReferenceDisplayCache {
  users = $state([]);
  usersLoading = $state(false);
  assets = $state(new Map());
  // Localized catalogs (display names include admin overrides), loaded lazily
  // the first time a label needs them.
  statuses = $state([]);
  screens = $state([]);
  workflows = $state([]);
  notification_settings = $state([]);
  item_types = $state([]);
  priorities = $state([]);

  #usersPromise = null;
  #catalogs = {
    statuses: catalogState((options) => statusesApi.getAll({}, options)),
    screens: catalogState((options) => screensApi.getAll({}, options)),
    workflows: catalogState((options) => workflowsApi.getAll({}, options)),
    notification_settings: catalogState((options) => notificationSettingsApi.getAll({}, options)),
    item_types: catalogState((options) => itemTypesApi.getAll({}, options)),
    priorities: catalogState((options) => prioritiesApi.getAll({}, options)),
  };
  // Only the authenticated app shell may fetch catalogs: the portal and public
  // boards share these label helpers but have no app session, and a 401 there
  // would be treated as an expired login.
  #catalogsEnabled = $state(false);
  #pendingAssetLoads = [];
  #flushScheduled = false;
  #generation = 0;
  #controller = new AbortController();
  #assetControllers = new Set();

  async loadUsers() {
    if (this.users.length > 0) return this.users;
    if (this.#usersPromise) return this.#usersPromise;

    const generation = this.#generation;
    this.usersLoading = true;
    const request = Promise.resolve(getUsers({ signal: this.#controller.signal }))
      .then((users) => {
        if (generation !== this.#generation) return [];
        this.users = users || [];
        return this.users;
      })
      .catch((error) => {
        if (generation !== this.#generation) return [];
        console.error('Failed to load user display references:', error);
        this.users = [];
        return this.users;
      })
      .finally(() => {
        if (generation !== this.#generation) return;
        this.usersLoading = false;
        if (this.#usersPromise === request) this.#usersPromise = null;
      });
    this.#usersPromise = request;
    return this.#usersPromise;
  }

  /** The localized catalog status with this id, or undefined (safe while rendering). */
  getStatus(id) {
    return this.#catalogEntry('statuses', id);
  }

  /** The localized catalog status with this stored name (names are unique). */
  getStatusByName(name) {
    return this.#getCatalogEntryByName('statuses', name);
  }

  /** The localized catalog screen with this id, or undefined (safe while rendering). */
  getScreen(id) {
    return this.#catalogEntry('screens', id);
  }

  /** The localized catalog workflow with this id, or undefined (safe while rendering). */
  getWorkflow(id) {
    return this.#catalogEntry('workflows', id);
  }

  /** The localized notification scheme with this id, or undefined (safe while rendering). */
  getNotificationSetting(id) {
    return this.#catalogEntry('notification_settings', id);
  }

  /** The localized item type with this id, or undefined (safe while rendering). */
  getItemType(id) {
    return this.#catalogEntry('item_types', id);
  }

  /** The localized item type with this stored name (names are unique). */
  getItemTypeByName(name) {
    return this.#getCatalogEntryByName('item_types', name);
  }

  /** The localized priority with this id, or undefined (safe while rendering). */
  getPriority(id) {
    return this.#catalogEntry('priorities', id);
  }

  /** The localized priority with this stored name (names are unique). */
  getPriorityByName(name) {
    return this.#getCatalogEntryByName('priorities', name);
  }

  /** Called by the authenticated shell once a signed-in session exists. */
  enableCatalogs() {
    this.#catalogsEnabled = true;
  }

  /**
   * Stop loading catalogs when the authenticated shell tears down. Ordinary
   * scope-navigation resets keep them enabled; only leaving the shell turns
   * this off, so a late lookup cannot reach an authenticated endpoint without
   * a session.
   */
  disableCatalogs() {
    this.#catalogsEnabled = false;
    this.#clearCatalogs();
  }

  /** Drop a catalog so the next lookup reloads it (after an admin edit). */
  invalidateCatalog(name) {
    const catalog = this.#catalogs[name];
    if (!catalog) return;
    catalog.loaded = false;
    catalog.promise = null;
    catalog.locale = null;
    // In-flight requests started before this point no longer apply.
    catalog.revision += 1;
    catalog.retryAt = 0;
    this[name] = [];
  }

  #getCatalogEntryByName(name, storedName) {
    if (!storedName) return undefined;
    return this.#catalogEntries(name)?.find((entry) => entry.name === storedName);
  }

  #catalogEntry(name, id) {
    const entryID = validAssetID(id);
    if (!entryID) return undefined;
    return this.#catalogEntries(name)?.find((entry) => entry.id === entryID);
  }

  #catalogEntries(name) {
    // Subscribe even on a cold or wrong-locale read so the response updates mounted labels.
    const entries = this[name];
    this.#ensureCatalog(name);
    return this.#catalogs[name].locale === i18n.getLocale() ? entries : undefined;
  }

  // A missing catalog is fetched once, outside the current render. A catalog
  // loaded for another locale is dropped and reloaded from a microtask, so
  // labels follow the active language without mutating state during a render.
  #ensureCatalog(name) {
    const catalog = this.#catalogs[name];
    const locale = i18n.getLocale();
    if (catalog.locale !== null && catalog.locale !== locale) {
      queueMicrotask(() => this.#reloadCatalogForLocale(name));
      return;
    }
    if (
      this.#catalogsEnabled &&
      !catalog.loaded &&
      !catalog.promise &&
      Date.now() >= catalog.retryAt
    ) {
      queueMicrotask(() => this.#loadCatalog(name));
    }
  }

  #reloadCatalogForLocale(name) {
    const catalog = this.#catalogs[name];
    // The language may have changed back, or another lookup may already have
    // restarted the load for the current language.
    if (catalog.locale === i18n.getLocale()) return;
    catalog.loaded = false;
    catalog.promise = null;
    // The in-flight request belongs to the old language; ignore its response.
    catalog.revision += 1;
    catalog.retryAt = 0;
    catalog.locale = null;
    this[name] = [];
    this.#ensureCatalog(name);
  }

  async #loadCatalog(name) {
    const catalog = this.#catalogs[name];
    if (!this.#catalogsEnabled || catalog.loaded) return this[name];
    if (catalog.promise) return catalog.promise;

    const generation = this.#generation;
    const revision = catalog.revision;
    const locale = i18n.getLocale();
    catalog.locale = locale;
    const current = () =>
      generation === this.#generation &&
      revision === catalog.revision &&
      locale === i18n.getLocale();
    const request = Promise.resolve(catalog.load({ signal: this.#controller.signal }))
      .then((list) => {
        if (!current()) return [];
        this[name] = list || [];
        catalog.loaded = true;
        catalog.locale = locale;
        return this[name];
      })
      .catch((error) => {
        if (!current()) return [];
        // Labels fall back to the stored or built-in names; retry after a
        // short delay rather than on every render.
        catalog.retryAt = Date.now() + CATALOG_RETRY_DELAY_MS;
        // A prefetch cancelled by the document going away is not a failure the
        // view can act on.
        if (!documentIsHidden()) {
          surfaceError(error, { context: `${name} display references`, silent: true });
        }
        return this[name];
      })
      .finally(() => {
        if (catalog.promise === request) catalog.promise = null;
      });
    catalog.promise = request;
    return request;
  }

  getAsset(id) {
    const assetID = validAssetID(id);
    if (!assetID) return undefined;
    const entry = this.assets.get(assetID);
    if (!entry) return undefined;
    if (entry.expiresAt <= Date.now()) {
      const next = new Map(this.assets);
      next.delete(assetID);
      this.assets = next;
      return undefined;
    }
    return entry.value;
  }

  /**
   * @param {Array<number|string>} ids
   * @param {{ signal?: AbortSignal }} [options]
   */
  loadAssets(ids, options = {}) {
    const { signal } = options;
    const missing = [...new Set(ids.map(validAssetID).filter(Boolean))].filter(
      (id) => this.getAsset(id) === undefined
    );
    if (missing.length === 0 || signal?.aborted) return Promise.resolve();

    return new Promise((resolve) => {
      this.#pendingAssetLoads.push({ ids: missing, resolve, signal });
      if (!this.#flushScheduled) {
        this.#flushScheduled = true;
        queueMicrotask(() => this.#flushAssetLoads());
      }
    });
  }

  async #flushAssetLoads() {
    const generation = this.#generation;
    this.#flushScheduled = false;
    const pending = this.#pendingAssetLoads.splice(0);
    const requests = pending.filter((request) => !request.signal?.aborted);
    pending.filter((request) => request.signal?.aborted).forEach((request) => request.resolve());
    const ids = [
      ...new Set(
        requests.flatMap((request) => request.ids).filter((id) => this.getAsset(id) === undefined)
      ),
    ];
    if (requests.length === 0 || ids.length === 0) {
      requests.forEach((request) => request.resolve());
      return;
    }

    const controller = new AbortController();
    this.#assetControllers.add(controller);
    const abortIfUnused = () => {
      if (requests.every((request) => request.signal?.aborted)) controller.abort();
    };
    requests.forEach((request) =>
      request.signal?.addEventListener('abort', abortIfUnused, { once: true })
    );

    try {
      const summaries = [];
      for (let start = 0; start < ids.length; start += ASSET_BATCH_SIZE) {
        if (generation !== this.#generation) return;
        const chunk = ids.slice(start, start + ASSET_BATCH_SIZE);
        summaries.push(
          ...((await assets.getSummaries(chunk, { signal: controller.signal })) || [])
        );
      }

      const byID = new Map(summaries.map((asset) => [asset.id, asset]));
      if (generation !== this.#generation) return;
      const next = new Map(this.assets);
      const expiresAt = Date.now() + ASSET_CACHE_TTL_MS;
      ids.forEach((id) => next.set(id, { value: byID.get(id) ?? null, expiresAt }));
      while (next.size > MAX_ASSET_CACHE_ENTRIES) next.delete(next.keys().next().value);
      this.assets = next;
    } catch (error) {
      if (error?.name !== 'AbortError' && generation === this.#generation) {
        console.error('Failed to batch asset display values:', error);
        const next = new Map(this.assets);
        const expiresAt = Date.now() + ASSET_CACHE_TTL_MS;
        ids.forEach((id) => next.set(id, { value: null, expiresAt }));
        this.assets = next;
      }
    } finally {
      this.#assetControllers.delete(controller);
      requests.forEach((request) => {
        request.signal?.removeEventListener('abort', abortIfUnused);
        request.resolve();
      });
    }
  }

  #clearCatalogs() {
    for (const [name, catalog] of Object.entries(this.#catalogs)) {
      catalog.loaded = false;
      catalog.promise = null;
      catalog.revision += 1;
      catalog.retryAt = 0;
      catalog.locale = null;
      this[name] = [];
    }
  }

  reset() {
    this.#generation += 1;
    this.#controller.abort();
    this.#controller = new AbortController();
    for (const controller of this.#assetControllers) controller.abort();
    this.#assetControllers.clear();
    this.users = [];
    this.usersLoading = false;
    this.assets = new Map();
    this.#usersPromise = null;
    this.#clearCatalogs();
    // #catalogsEnabled survives resets: scope navigation resets this cache
    // inside the authenticated shell, and only that shell ever enables it.
    // Shell teardown calls disableCatalogs() explicitly.
    this.#pendingAssetLoads.splice(0).forEach((request) => request.resolve());
    this.#flushScheduled = false;
  }
}

export const referenceDisplayCache = new ReferenceDisplayCache();

if (typeof window !== 'undefined') {
  // Unloading cancels every in-flight read; drop them with the rest of the
  // scope so a browser-reported transport error is not surfaced as a failure.
  window.addEventListener('pagehide', () => referenceDisplayCache.reset());
}
