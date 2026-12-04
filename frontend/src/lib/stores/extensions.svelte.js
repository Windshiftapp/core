// Extensions store for plugin extension registry
// Uses Svelte 5 runes for proper reactivity tracking

export const EDITOR_MARKDOWN_POINT = 'editor.markdown';

let extensionsData = $state({});
// Cache flag kept apart from the registry size: a successful empty registry is
// still a cache hit, so reactive re-runs and remounts do not refetch forever.
let loaded = false;
// Single in-flight load shared by every consumer. The editor host mounts many
// times per page (item description, comment composers, page editors), so it
// cannot fetch per mount.
let loadPromise = null;
// Bumped on invalidation so a response that lands after a plugin change cannot
// repopulate the cache with the pre-change registry.
let generation = 0;

export const extensions = {
  get value() {
    return extensionsData;
  },
};

/**
 * Load extensions from the API once, sharing the in-flight request and caching
 * the result, including an empty registry. Only a successful response is
 * cached, so a failed load retries on the next call. Pass `{ force: true }` to
 * bypass the cache.
 * @param {{ force?: boolean }} [options]
 * @returns {Promise<any>}
 */
export async function ensureExtensionsLoaded({ force = false } = {}) {
  if (!force) {
    if (loaded) return extensionsData;
    if (loadPromise) return loadPromise;
  }

  const requestGeneration = generation;
  let requestPromise;
  requestPromise = (async () => {
    try {
      const response = await fetch('/api/plugins/extensions', {
        credentials: 'include',
      });

      if (!response.ok) {
        console.error('Failed to load extensions:', response.statusText);
        return extensionsData;
      }

      const data = await response.json();
      if (requestGeneration === generation) {
        extensionsData = data ?? {};
        loaded = true;
      }
      return extensionsData;
    } catch (error) {
      console.error('Error loading extensions:', error);
      return extensionsData;
    } finally {
      // Leave the slot alone when a plugin change invalidated this request; the
      // next caller must start a fresh load instead of reusing the stale one.
      if (requestGeneration === generation) loadPromise = null;
    }
  })();
  loadPromise = requestPromise;

  return requestPromise;
}

/**
 * Drop the cached registry so the next `ensureExtensionsLoaded` call refetches.
 * Call it after a successful server-side plugin change (upload, toggle,
 * reload, delete); editor mounts between changes keep sharing one request.
 */
export function invalidateExtensions() {
  loaded = false;
  loadPromise = null;
  generation += 1;
}

/**
 * Load extensions from the API
 * @returns {Promise<any>}
 */
export async function loadExtensions() {
  return ensureExtensionsLoaded({ force: true });
}

/**
 * Get extensions for a specific extension point
 * @param {object} data - The extensions data from the store
 * @param {string} point - Extension point name (e.g., "admin.tab")
 * @returns {Array} Array of extensions for the given point
 */
export function getExtensionsForPoint(data, point) {
  return data?.[point] || [];
}

/**
 * Get the editor providers a surface may use, ordered by `order`.
 *
 * A provider that declares no `entityTypes` applies to every surface; one that
 * declares a list applies only to those.
 *
 * @param {object} data - The extensions data from the store
 * @param {string|null} entityType - "item" | "page" | "comment"
 * @returns {Array} Ordered editor providers
 */
export function getEditorProviders(data, entityType) {
  return getExtensionsForPoint(data, EDITOR_MARKDOWN_POINT)
    .filter(
      (extension) =>
        !entityType || !extension.entityTypes?.length || extension.entityTypes.includes(entityType)
    )
    .sort((a, b) => (a.order ?? 0) - (b.order ?? 0));
}
