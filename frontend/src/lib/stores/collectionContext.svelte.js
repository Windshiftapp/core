import { collections } from '../api/collections.js';
import { items as itemsApi } from '../api/items.js';
import { BACKGROUND_READ, FOREGROUND_READ } from '../api/readScheduler.js';
import {
  buildBacklogPartitionQueries,
  normalizeBacklogIterationIds,
} from '../features/collections/backlogPartitions.js';
import { normalizeCompletedLimit } from '../features/collections/boardConfigPayload.js';
import { collectionSubFilterQL } from '../features/collections/collectionFilters.js';
import {
  fetchCollectionBacklog,
  fetchCollectionItemChanges,
  fetchCollectionItems,
  fetchCollectionTotal,
  fetchItemsById,
  getCollection,
} from '../features/collections/collectionService.js';
import {
  buildHierarchyLevels,
  defaultHierarchyLevel,
} from '../features/collections/hierarchyLevels.js';
import {
  canRunBackgroundSync,
  isExpectedBackgroundSyncError,
  onBackgroundSyncAvailable,
} from '../utils/backgroundSync.js';
import { onCollectionsChanged } from '../utils/collectionChanges.js';
import { calcHasMore } from '../utils/paginationUtils.js';
import { collectionPreferences } from './collectionPreferences.svelte.js';
import { surfaceError } from './toasts.svelte.js';
import { workspaceDataStore } from './workspaceDataStore.svelte.js';

const BOARD_VIEWS = new Set(['workspace-board', 'collection-board']);
const LIST_VIEWS = new Set(['workspace-list', 'collection-list']);
const BACKLOG_VIEWS = new Set(['workspace-backlog', 'collection-backlog']);
// Tree/map/roadmap build a hierarchy from the loaded set. They are rooted at one
// item-type level (see docs/400-tree-hierarchy-level-design.md).
const HIERARCHY_VIEWS = new Set([
  'workspace-tree',
  'collection-tree',
  'workspace-map',
  'collection-map',
  'workspace-roadmap',
  'collection-roadmap',
]);

const DEFAULT_PAGE_SIZE = 100;
const LIST_INITIAL_PAGE_SIZE = 50;
// Tree pages stay smaller than map/roadmap: every loaded item can require an
// ancestors lookup, so the page bounds the hierarchy-repair fan-out.
const TREE_PAGE_SIZE = 100;
const LARGE_COLLECTION_PAGE_SIZE = 250;
const BOARD_UNFINISHED_PAGE_SIZE = 1000;
const BOARD_UNTHROTTLED_ITEM_COUNT = 1000;
// The items API clamps `page_size` to this. A hierarchy refresh that has
// accumulated more rows than this must replay its pages instead of one request.
const MAX_ITEMS_PAGE_SIZE = 1000;
const BOARD_BACKGROUND_PAGE_DELAY_MS = 250;
const SEARCH_PAGE_SIZE = 100;
// Local refresh-work-items bursts coalesce into one authoritative delta
// reconciliation instead of one visibility query per item.
const LOCAL_RECONCILE_DEBOUNCE_MS = 200;

function delay(ms, signal) {
  signal.throwIfAborted();
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      signal.removeEventListener('abort', abort);
      resolve();
    }, ms);
    function abort() {
      clearTimeout(timer);
      reject(signal.reason);
    }
    signal.addEventListener('abort', abort, { once: true });
  });
}

function appendUniqueItems(existing, incoming) {
  const ids = new Set();
  return [...existing, ...incoming].filter((item) => {
    if (ids.has(item.id)) return false;
    ids.add(item.id);
    return true;
  });
}

function initialItemsPageSize(view) {
  if (view === 'workspace-list' || view === 'collection-list') return LIST_INITIAL_PAGE_SIZE;
  if (view === 'workspace-tree' || view === 'collection-tree') return TREE_PAGE_SIZE;
  if (
    view === 'workspace-map' ||
    view === 'collection-map' ||
    view === 'workspace-roadmap' ||
    view === 'collection-roadmap'
  ) {
    return LARGE_COLLECTION_PAGE_SIZE;
  }
  return DEFAULT_PAGE_SIZE;
}

function loadsItems(view) {
  return !BACKLOG_VIEWS.has(view);
}

function loadsBacklog(view) {
  return BOARD_VIEWS.has(view) || BACKLOG_VIEWS.has(view);
}

function minimumWatermark(...values) {
  const watermarks = values
    .filter((value) => value != null)
    .map(Number)
    .filter(Number.isFinite);
  return watermarks.length > 0 ? Math.min(...watermarks) : null;
}

// Parallel item/backlog reads can start on opposite sides of a concurrent
// mutation. Retaining the oldest response watermark guarantees the delta poll
// will replay anything that was not present in every returned snapshot.
function snapshotWatermark(...results) {
  return minimumWatermark(...results.filter(Boolean).map((result) => result.watermark ?? 0));
}

class CollectionStore {
  // Reactive state
  items = $state([]);
  backlogItems = $state([]);
  collectionName = $state('Default');
  collectionTotal = $state(null);
  // Deferred count coalescing: at most one in-flight count per scope
  // generation, plus a dirty flag that turns any number of invalidations into
  // a single follow-up read. The generation changes on scope change so a late
  // response from a previous scope cannot write the current one.
  #countPending = null;
  #countPendingGeneration = -1;
  #countDirty = false;
  #countGeneration = 0;
  publicSlug = $state(null);
  loading = $state(false);

  // Items pagination
  itemsPagination = $state(null);
  itemsHasMore = $state(false);
  itemsLoadingMore = $state(false);
  boardBackgroundLoading = $state(false);
  // Bumped whenever an authoritative read replaces the base item page, so
  // hierarchy consumers can re-fetch their loaded subtrees (a refresh with the
  // same base rows still picks up newly created descendants).
  dataGeneration = $state(0);

  // Board views load every unfinished item separately from completed work.
  boardDeferred = $state(null);

  // View search is a separate server-scoped result set, shared by the board
  // and list views. Keeping it apart prevents a search from changing the
  // view's normal pagination or completed-item trimming.
  searchItems = $state([]);
  searchPagination = $state(null);
  searchLoading = $state(false);
  searchLoadingMore = $state(false);
  searchError = $state(false);

  // Backlog pagination
  backlogPagination = $state(null);
  backlogHasMore = $state(false);
  backlogLoadingMore = $state(false);

  get backlogTotal() {
    const remainderTotal =
      this.backlogPagination?.total_items ??
      (this.#backlogIterationTotal === null ? this.backlogItems.length : 0);
    return (this.#backlogIterationTotal ?? 0) + remainderTotal;
  }

  get backlogRemaining() {
    const remainderTotal = this.backlogPagination?.total_items ?? 0;
    const loadedCount =
      this.#backlogIterationTotal === null
        ? this.backlogItems.length
        : this.#backlogRemainderLoadedCount;
    return Math.max(0, remainderTotal - loadedCount);
  }

  // Sub-filter QL (clears on navigation)
  subFilterQL = $state('');
  // Raw filter rows backing the QL — kept so the SubFilterBar UI can hydrate
  // its builder when remounted on a different view of the same collection.
  subFilterRows = $state([]);
  showCompleted = $state(false);

  get effectiveSubFilterQL() {
    return collectionSubFilterQL(this.subFilterQL, { hideCompleted: !this.showCompleted });
  }

  get effectiveBacklogSubFilterQL() {
    return collectionSubFilterQL(this.subFilterQL, { hideCompleted: false });
  }

  #completionPreferenceKey(wsId, colId, view) {
    const scope = colId ? `collection-${colId}` : `workspace-${wsId}`;
    return `collection-show-completed:${scope}:${view?.split('-').at(-1)}`;
  }

  // View state lives in user preferences; the localStorage key is only the
  // fallback for settings saved before that moved to the server.
  #showCompletedFor(wsId, colId, view) {
    const stored = collectionPreferences.getViewState(wsId, colId, view?.split('-').at(-1));
    if (stored && typeof stored.show_completed === 'boolean') return stored.show_completed;
    try {
      return localStorage.getItem(this.#completionPreferenceKey(wsId, colId, view)) === 'true';
    } catch {
      return false;
    }
  }

  async setShowCompleted(value) {
    this.showCompleted = value;
    collectionPreferences.patchViewState(
      this.#wsId,
      this.#colId,
      this.#currentView?.split('-').at(-1),
      {
        show_completed: value,
      }
    );
    this.clearSearch();
    if (this.#wsId || this.#colId) {
      await this.load(this.#wsId, this.#colId, this.#currentView);
    }
  }

  // Persisted hierarchy level for a scope/view, or null when none is stored.
  #persistedHierarchyLevel(wsId, colId, view) {
    const stored = collectionPreferences.getViewState(
      wsId,
      colId,
      view?.split('-').at(-1)
    )?.hierarchy_level;
    const value = Number(stored);
    return Number.isFinite(value) ? value : null;
  }

  /**
   * Select the item-type hierarchy level for a hierarchy view and reload the
   * level-scoped base page. Persists the choice per scope so the next load
   * applies it before the first item fetch.
   */
  setHierarchyLevel(level) {
    const normalized = Number.isFinite(Number(level)) ? Number(level) : null;
    if (normalized === this.hierarchyLevel) return;
    this.hierarchyLevel = normalized;
    if (normalized != null)
      this.#persistHierarchyLevel(this.#wsId, this.#colId, this.#currentView, normalized);
    if (this.#wsId || this.#colId) {
      this.load(this.#wsId, this.#colId, this.#currentView);
    }
  }

  #persistHierarchyLevel(wsId, colId, view, level) {
    if (level == null || (!wsId && !colId)) return;
    collectionPreferences.patchViewState(wsId, colId, view?.split('-').at(-1), {
      hierarchy_level: level,
    });
  }

  /**
   * Filtered level counts for a scope, cached and single-flight. A different
   * workspace, collection, or sub-filter is a different scope and starts fresh,
   * so counts cannot leak across workspace boundaries.
   */
  ensureLevelCounts(wsId = this.#wsId, colId = this.#colId, subQl = this.effectiveSubFilterQL) {
    const generation = this.#generation;
    const scope = `${wsId ?? ''}|${colId ?? ''}|${subQl ?? ''}`;
    if (this.#levelCountsScope === scope) {
      if (this.#levelCountsLoaded) return Promise.resolve(this.levelCounts);
      if (this.#levelCountsPromise) return this.#levelCountsPromise;
    }

    this.#levelCountsScope = scope;
    this.#levelCountsLoaded = false;
    this.levelCounts = [];
    this.levelCountsLoading = true;

    const promise = itemsApi
      .getLevelCounts(
        {
          workspace_id: wsId || undefined,
          collection_id: colId || undefined,
          sub_ql: subQl || undefined,
        },
        this.#readOptions(BACKGROUND_READ)
      )
      .then((result) => {
        if (generation !== this.#generation || this.#levelCountsScope !== scope)
          return this.levelCounts;
        this.levelCounts = Array.isArray(result) ? result : [];
        this.#levelCountsLoaded = true;
        return this.levelCounts;
      })
      .catch((error) => {
        if (generation !== this.#generation) return this.levelCounts;
        // Leave the scope unloaded so a later mount retries instead of pinning
        // an empty level set for the session. Background work with a visible
        // fallback, so log without a toast.
        if (this.#levelCountsScope === scope) this.levelCounts = [];
        surfaceError(error, { context: 'collectionStore', silent: true });
        return this.levelCounts;
      })
      .finally(() => {
        if (this.#levelCountsPromise === promise) {
          this.#levelCountsPromise = null;
          if (this.#levelCountsScope === scope) this.levelCountsLoading = false;
        }
      });
    this.#levelCountsPromise = promise;
    return promise;
  }

  /**
   * Resolve a hierarchy level before the first item fetch when the scope has
   * no stored choice. Resolving here instead of after the item page prevents a
   * mixed-level page from painting first.
   */
  async #ensureHierarchyLevel(wsId, colId, view, loadId) {
    if (this.hierarchyLevel != null) return;
    const counts = await this.ensureLevelCounts(wsId, colId, this.effectiveSubFilterQL);
    if (loadId !== this.#loadId) return;
    const level = defaultHierarchyLevel(buildHierarchyLevels(workspaceDataStore.itemTypes, counts));
    if (level == null) return;
    this.hierarchyLevel = level;
    this.#persistHierarchyLevel(wsId, colId, view, level);
  }

  // Server-side sort state
  sortableFields = $state([]);
  boardConfiguration = $state(null);
  boardCollection = $state(null);
  boardWorkspaceIds = $state([]);
  boardStatuses = $state([]);
  boardWorkspaceScopeLoaded = $state(false);
  #sortBy = null;
  #sortDirection = null;
  // Matches the board's default ("Collection default"): the server applies the
  // collection's imported order, falling back to native rank. Starting at rank
  // would make the first board mount reload the page it just fetched.
  #boardSortMode = 'default';
  #boardPlacement = new Map();
  // Selected item-type hierarchy level for tree/map/roadmap. Null until the
  // view resolves a persisted or default level; hierarchy item fetches are
  // level-scoped and opt into has_children while it is set.
  hierarchyLevel = $state(null);
  // Filtered level counts for the active scope, shared by the picker and the
  // default-level resolution. Cached per scope so remounting a hierarchy view
  // does not re-issue the lookup.
  levelCounts = $state([]);
  levelCountsLoading = $state(false);

  // Internal tracking
  #wsId = null;
  #colId = null;
  #loadId = 0;
  #generation = 0;
  #controller = new AbortController();
  #searchController = new AbortController();
  #changesWatermark = null;
  #currentView = null;
  #boardConfigurationKey = null;
  #boardConfigurationPromise = null;
  #boardConfigurationLoaded = false;
  #searchId = 0;
  #searchQuery = '';
  #reconcileTimer = null;
  #stopReconcileRecovery = null;
  #reconcileInFlight = null;
  #reconcilePending = false;
  #levelCountsScope = null;
  #levelCountsPromise = null;
  #levelCountsLoaded = false;
  #backlogIterationIds = null;
  #backlogIterationTotal = null;
  #backlogRemainderLoadedCount = 0;

  reset() {
    this.#generation += 1;
    this.#loadId += 1;
    this.#controller.abort();
    this.#controller = new AbortController();
    this.#clearScheduledReconciliation();
    this.#reconcileInFlight = null;
    this.#reconcilePending = false;
    this.#wsId = null;
    this.#colId = null;
    this.#currentView = null;
    this.items = [];
    this.backlogItems = [];
    this.collectionName = 'Default';
    this.collectionTotal = null;
    this.publicSlug = null;
    this.loading = false;
    this.itemsPagination = null;
    this.itemsHasMore = false;
    this.itemsLoadingMore = false;
    this.boardBackgroundLoading = false;
    this.boardDeferred = null;
    this.backlogPagination = null;
    this.backlogHasMore = false;
    this.backlogLoadingMore = false;
    this.#backlogIterationIds = null;
    this.#backlogIterationTotal = null;
    this.#backlogRemainderLoadedCount = 0;
    this.subFilterQL = '';
    this.subFilterRows = [];
    this.showCompleted = false;
    this.#sortBy = null;
    this.#sortDirection = null;
    this.#boardSortMode = 'default';
    this.#boardPlacement.clear();
    this.sortableFields = [];
    this.boardConfiguration = null;
    this.boardCollection = null;
    this.boardWorkspaceIds = [];
    this.boardStatuses = [];
    this.boardWorkspaceScopeLoaded = false;
    this.#boardConfigurationKey = null;
    this.#boardConfigurationPromise = null;
    this.#boardConfigurationLoaded = false;
    this.#changesWatermark = null;
    this.#countGeneration += 1;
    this.#countPending = null;
    this.#countPendingGeneration = -1;
    this.#countDirty = false;
    this.hierarchyLevel = null;
    this.levelCounts = [];
    this.levelCountsLoading = false;
    this.#levelCountsScope = null;
    this.#levelCountsPromise = null;
    this.#levelCountsLoaded = false;
    this.clearSearch();
    this.dataGeneration += 1;
  }

  /** @param {typeof FOREGROUND_READ | typeof BACKGROUND_READ} [policy] */
  #readOptions(policy = FOREGROUND_READ) {
    return { ...policy, signal: this.#controller.signal };
  }

  /**
   * Initial load: fetches page 1 of items and backlog, resets all pagination state.
   * @param {{ backlogIterationIds?: Array<number|string> }} [options]
   */
  async load(wsId, colId, view = this.#currentView, options = {}) {
    const { backlogIterationIds } = options;
    if (wsId !== this.#wsId || colId !== this.#colId || view !== this.#currentView) this.reset();
    if (backlogIterationIds !== undefined) {
      this.#backlogIterationIds = normalizeBacklogIterationIds(backlogIterationIds);
    }
    this.#clearScheduledReconciliation();
    const sameCollection = wsId === this.#wsId && colId === this.#colId;
    const viewChanged = view !== this.#currentView;
    const targetInitialLimit = initialItemsPageSize(view);
    if (BOARD_VIEWS.has(view)) {
      this.showCompleted = true;
    } else if (!sameCollection || viewChanged) {
      this.showCompleted = this.#showCompletedFor(wsId, colId, view);
    }

    // Hierarchy views always carry a level. Reuse a persisted choice so the
    // first fetch is already level-scoped; otherwise the picker resolves the
    // default from the level counts and calls setHierarchyLevel.
    if (HIERARCHY_VIEWS.has(view) && (!sameCollection || viewChanged)) {
      this.hierarchyLevel = this.#persistedHierarchyLevel(wsId, colId, view);
    }

    this.#wsId = wsId;
    this.#colId = colId;
    this.#currentView = view;
    const loadId = ++this.#loadId;

    this.boardBackgroundLoading = false;
    this.backlogLoadingMore = false;
    this.loading = true;

    try {
      // Hierarchy views are always rooted at one level. Resolve and persist it
      // before the item page so an unscoped mixed-level page never paints.
      if (HIERARCHY_VIEWS.has(view)) {
        await this.#ensureHierarchyLevel(wsId, colId, view, loadId);
        if (loadId !== this.#loadId) return;
      }
      const boardPartition = await this.#resolveBoardPartition(wsId, colId, view);
      if (loadId !== this.#loadId) return;
      // Reuse the collection already fetched for this scope. A hierarchy level
      // change reloads the item page and must not repeat the metadata read.
      const collection = colId
        ? (this.boardCollection ?? (await getCollection(colId, this.#readOptions())))
        : null;
      if (loadId !== this.#loadId) return; // stale
      // Keep the collection record available to view-scoped controls (shared
      // named views, configure affordances) on every collection view, not just
      // the board where the board bootstrap normally populates it.
      if (collection) this.boardCollection = collection;

      const [itemsResult, backlogResult, deferredResult] = await Promise.all([
        loadsItems(view)
          ? this.#fetchMainItems(
              wsId,
              colId,
              targetInitialLimit,
              boardPartition,
              collection,
              BOARD_VIEWS.has(view)
            )
          : Promise.resolve(null),
        loadsBacklog(view)
          ? BACKLOG_VIEWS.has(view) && this.#backlogIterationIds !== null
            ? this.#fetchPartitionedBacklog(wsId, colId, DEFAULT_PAGE_SIZE, collection, loadId)
            : fetchCollectionBacklog(wsId, colId, {
                page: 1,
                limit: DEFAULT_PAGE_SIZE,
                sub_ql: this.effectiveBacklogSubFilterQL || undefined,
                collection,
                requestOptions: this.#readOptions(),
              })
          : Promise.resolve(null),
        loadsItems(view)
          ? this.#fetchBoardDeferredItems(wsId, colId, boardPartition, collection)
          : Promise.resolve(null),
      ]);

      if (loadId !== this.#loadId) return; // stale

      this.#applyResults({
        itemsResult,
        backlogResult,
        deferredResult,
        boardPartition,
        collection,
      });
      this.dataGeneration += 1;
      // Reuse a known or pending scope total, but fetch it if a newer load
      // superseded the initial rows before their count request could start.
      if (!sameCollection || (this.collectionTotal === null && !this.#countPending)) {
        void this.#requestCollectionTotal();
      }
      if (itemsResult && BOARD_VIEWS.has(view)) {
        void this.#loadRemainingBoardItems({
          first: itemsResult,
          wsId,
          colId,
          boardPartition,
          collection,
          loadId,
        });
      }
    } catch (error) {
      if (loadId !== this.#loadId) return;
      // Page teardown and session replacement abort in-flight reads; that is
      // expected control flow, not a load failure to surface.
      if (!isExpectedBackgroundSyncError(error)) {
        console.error('[collectionStore] Load failed:', error);
      }
    } finally {
      if (loadId === this.#loadId) {
        this.loading = false;
      }
      // Local events that arrived during the initial load get one trailing run.
      if (this.#reconcilePending) {
        this.#reconcilePending = false;
        void this.refreshDeltas();
      }
    }
  }

  /**
   * Apply one round of fetched results to store state. Load and refresh share
   * this so their state shapes cannot drift apart.
   */
  #applyResults({ itemsResult, backlogResult, deferredResult, boardPartition, collection }) {
    this.boardCollection = collection;
    if (itemsResult) {
      this.items = deferredResult
        ? [...itemsResult.items, ...deferredResult.items]
        : itemsResult.items;
      this.#boardPlacement.clear();
      if (BOARD_VIEWS.has(this.#currentView)) this.#recordBoardPlacement(this.items);
      this.boardDeferred = deferredResult
        ? {
            ...boardPartition,
            pagination: deferredResult.pagination,
            total: deferredResult.pagination?.total_items ?? deferredResult.items.length,
          }
        : null;
      this.collectionName = itemsResult.collectionName;
      this.publicSlug = itemsResult.publicSlug ?? null;
      this.itemsPagination = itemsResult.pagination;
      this.itemsHasMore = this.#hasMoreItems();
      if (itemsResult.sortableFields?.length) {
        this.sortableFields = itemsResult.sortableFields;
      }
    }

    if (backlogResult) {
      this.backlogItems = backlogResult.items;
      if (BOARD_VIEWS.has(this.#currentView)) this.#recordBoardPlacement(this.backlogItems);
      this.backlogPagination = backlogResult.pagination;
      this.backlogHasMore = calcHasMore(backlogResult.pagination);
      if (backlogResult.partition) {
        this.#backlogIterationTotal = backlogResult.partition.iterationTotal;
        this.#backlogRemainderLoadedCount = backlogResult.partition.remainderLoadedCount;
      } else {
        this.#backlogIterationTotal = null;
        this.#backlogRemainderLoadedCount = backlogResult.items.length;
      }
      if (!itemsResult) {
        this.collectionName = backlogResult.collectionName;
        this.publicSlug =
          collection?.is_public && collection?.public_slug ? collection.public_slug : null;
      }
    }
    this.#changesWatermark = snapshotWatermark(itemsResult, backlogResult, deferredResult);
  }

  /**
   * Request the unfiltered collection count without blocking item paint. One
   * read is in flight per scope generation; any invalidation that arrives
   * while it is pending is folded into a single follow-up read. A response
   * from a previous scope is discarded.
   */
  #requestCollectionTotal() {
    if (!this.#wsId && !this.#colId) return null;
    const generation = this.#countGeneration;
    if (this.#countPending && this.#countPendingGeneration === generation) {
      this.#countDirty = true;
      return this.#countPending;
    }
    this.#countDirty = false;
    const run = this.#runCollectionTotal(generation);
    this.#countPending = run;
    this.#countPendingGeneration = generation;
    return run;
  }

  async #runCollectionTotal(generation) {
    try {
      const result = await fetchCollectionTotal(
        this.#wsId,
        this.#colId,
        this.#readOptions(BACKGROUND_READ)
      );
      if (generation !== this.#countGeneration) return;
      if (result?.total != null) this.collectionTotal = result.total;
      this.#changesWatermark = minimumWatermark(this.#changesWatermark, result?.watermark);
    } catch (error) {
      if (generation !== this.#countGeneration) return;
      // Keep the last known count as stale. An unavailable count is never 0.
      if (!isExpectedBackgroundSyncError(error)) {
        console.error('[collectionStore] Count refresh failed:', error);
      }
    } finally {
      if (this.#countPendingGeneration === generation) {
        this.#countPending = null;
        this.#countPendingGeneration = -1;
        if (this.#countDirty) {
          this.#countDirty = false;
          void this.#requestCollectionTotal();
        }
      }
    }
  }

  /**
   * Resolves the statuses deferred from the board's full unfinished fetch so
   * completed statuses are paged separately and cannot hide active work.
   */
  async #resolveBoardPartition(wsId, colId, view) {
    const generation = this.#generation;
    if (!BOARD_VIEWS.has(view) || !this.showCompleted) return null;
    try {
      const config = await this.getBoardConfiguration(wsId, colId);
      if (generation !== this.#generation) return null;
      let statuses = this.boardStatuses;
      if (statuses.length === 0) {
        if (wsId) {
          await workspaceDataStore.initialize(wsId);
        } else {
          await workspaceDataStore.initializeGlobal();
        }
        statuses = workspaceDataStore.statuses;
      }

      const completedStatusIds = statuses
        .filter((status) => status.is_completed)
        .map((status) => status.id);
      const visibility = config?.view_settings?.completed_visibility ?? '';

      // Explicit presets select how much completed work to load.
      if (visibility === 'none') {
        // Keep completed statuses out of the main fetch without a second
        // request; the board renders no completed work at all.
        return completedStatusIds.length
          ? { statusIds: completedStatusIds, limit: 0, hidden: true }
          : null;
      }
      if (visibility === 'limit') {
        if (completedStatusIds.length === 0) return null;
        // The cap is the whole completed set: one page, no further paging.
        return {
          statusIds: completedStatusIds,
          limit: normalizeCompletedLimit(config?.view_settings?.completed_limit),
          capped: true,
        };
      }
      if (visibility === 'all' || visibility === 'last_day' || visibility === 'last_week') {
        if (completedStatusIds.length === 0) return null;
        const activityDays = visibility === 'last_day' ? 1 : visibility === 'last_week' ? 7 : null;
        return {
          statusIds: completedStatusIds,
          limit: DEFAULT_PAGE_SIZE,
          completedActivityDays: activityDays,
        };
      }

      const retentionDays = Number(config?.completed_item_retention_days);
      const completedActivityDays =
        Number.isInteger(retentionDays) && retentionDays >= 1 && retentionDays <= 3650
          ? retentionDays
          : null;
      return completedStatusIds.length
        ? {
            statusIds: completedStatusIds,
            limit: DEFAULT_PAGE_SIZE,
            completedActivityDays,
          }
        : null;
    } catch (error) {
      if (generation !== this.#generation || isExpectedBackgroundSyncError(error)) return null;
      if (error?.status !== 404) {
        console.error('[collectionStore] board configuration lookup failed:', error);
      }
      return null;
    }
  }

  async getBoardConfiguration(wsId = this.#wsId, colId = this.#colId, { force = false } = {}) {
    const generation = this.#generation;
    const key = `${colId ?? ''}|${wsId ?? ''}`;
    if (!force && this.#boardConfigurationLoaded && this.#boardConfigurationKey === key) {
      return this.boardConfiguration;
    }
    if (!force && this.#boardConfigurationPromise && this.#boardConfigurationKey === key) {
      return this.#boardConfigurationPromise;
    }

    this.#boardConfigurationKey = key;
    this.#boardConfigurationLoaded = false;
    this.boardWorkspaceScopeLoaded = false;
    const request = collections
      .getBoardConfigurationBootstrap(colId || null, wsId || null, this.#readOptions())
      .catch((error) => {
        if (error?.status !== 404) throw error;
        return null;
      })
      .then((bootstrap) => {
        const config = bootstrap?.board_configuration ?? null;
        if (generation === this.#generation && this.#boardConfigurationKey === key) {
          this.boardConfiguration = config;
          this.boardCollection = bootstrap?.collection ?? null;
          this.boardWorkspaceIds = Array.isArray(bootstrap?.referenced_workspace_ids)
            ? bootstrap.referenced_workspace_ids
            : [];
          this.boardStatuses = Array.isArray(bootstrap?.statuses) ? bootstrap.statuses : [];
          this.boardWorkspaceScopeLoaded = true;
          this.#boardConfigurationLoaded = true;
        }
        return config;
      })
      .finally(() => {
        if (this.#boardConfigurationPromise === request) {
          this.#boardConfigurationPromise = null;
        }
      });
    this.#boardConfigurationPromise = request;
    return request;
  }

  /**
   * Non-starting view of the board-configuration request for a scope. Returns
   * the cached config, the in-flight bootstrap promise, or null when this store
   * has not loaded that scope. Navigation joins this instead of issuing a
   * duplicate plain-config request.
   */
  peekBoardConfiguration(wsId = this.#wsId, colId = this.#colId) {
    const key = `${colId ?? ''}|${wsId ?? ''}`;
    if (this.#boardConfigurationKey !== key) return null;
    if (this.#boardConfigurationLoaded) return { config: this.boardConfiguration };
    if (this.#boardConfigurationPromise) return { pending: this.#boardConfigurationPromise };
    return null;
  }

  invalidateBoardConfiguration(wsId = this.#wsId, colId = this.#colId) {
    const key = `${colId ?? ''}|${wsId ?? ''}`;
    if (this.#boardConfigurationKey !== key) return;
    this.#boardConfigurationKey = null;
    this.#boardConfigurationPromise = null;
    this.#boardConfigurationLoaded = false;
    this.boardConfiguration = null;
    this.boardCollection = null;
    this.boardWorkspaceIds = [];
    this.boardStatuses = [];
    this.boardWorkspaceScopeLoaded = false;
  }

  #boardExclusionFilter(statusIds = this.boardDeferred?.statusIds) {
    return statusIds?.length ? { status_id_not: statusIds.join(',') } : {};
  }

  #fetchMainItems(wsId, colId, limit, boardPartition, collection, isBoard = false, page = 1) {
    const fetchPage = (fetchPageNumber, pageLimit) =>
      fetchCollectionItems(wsId, colId, {
        page: fetchPageNumber,
        limit: pageLimit,
        sub_ql: this.effectiveSubFilterQL || undefined,
        collection,
        requestOptions: this.#readOptions(),
        ...this.#hierarchyFilters(),
        ...this.#itemSortOptions(),
        ...this.#boardExclusionFilter(boardPartition?.statusIds ?? null),
      });

    if (!isBoard) return fetchPage(page, limit);
    return fetchPage(1, BOARD_UNFINISHED_PAGE_SIZE);
  }

  async #loadRemainingBoardItems({ first, wsId, colId, boardPartition, collection, loadId }) {
    const totalPages = first.pagination?.total_pages ?? 1;
    if (totalPages <= 1 || loadId !== this.#loadId) return;

    this.boardBackgroundLoading = true;
    let loadedCount = first.items.length;
    try {
      for (let page = 2; page <= totalPages; page++) {
        if (loadedCount >= BOARD_UNTHROTTLED_ITEM_COUNT) {
          await delay(BOARD_BACKGROUND_PAGE_DELAY_MS, this.#controller.signal);
        }
        if (loadId !== this.#loadId) return;

        const result = await fetchCollectionItems(wsId, colId, {
          page,
          limit: BOARD_UNFINISHED_PAGE_SIZE,
          sub_ql: this.effectiveSubFilterQL || undefined,
          collection,
          requestOptions: this.#readOptions(BACKGROUND_READ),
          ...this.#itemSortOptions(),
          ...this.#boardExclusionFilter(boardPartition?.statusIds),
        });
        if (loadId !== this.#loadId) return;

        this.items = appendUniqueItems(this.items, result.items);
        this.#recordBoardPlacement(result.items);
        this.itemsPagination = result.pagination;
        if (!this.boardDeferred) this.itemsHasMore = calcHasMore(result.pagination);
        this.#changesWatermark = minimumWatermark(this.#changesWatermark, result.watermark ?? 0);
        loadedCount += result.items.length;
      }
    } catch (error) {
      if (loadId === this.#loadId && !isExpectedBackgroundSyncError(error)) {
        console.error('[collectionStore] background board load failed:', error);
      }
    } finally {
      if (loadId === this.#loadId) {
        this.boardBackgroundLoading = false;
      }
    }
  }

  // The backlog API clamps page_size to 100, so a single request cannot return
  // an accumulated backlog larger than that. Fetch the pages needed to cover
  // the loaded range and merge them.
  async #fetchBacklogPages(
    wsId,
    colId,
    minimumItems,
    subQL,
    collection,
    loadId,
    { all = false } = {}
  ) {
    const first = await fetchCollectionBacklog(wsId, colId, {
      page: 1,
      limit: minimumItems,
      sub_ql: subQL,
      collection,
      requestOptions: this.#readOptions(),
    });
    const totalPages = first.pagination?.total_pages ?? 1;
    const pages = [first];
    let loadedCount = first.items.length;
    for (let page = 2; (all || loadedCount < minimumItems) && page <= totalPages; page++) {
      if (loadId !== this.#loadId) return first;
      const result = await fetchCollectionBacklog(wsId, colId, {
        page,
        limit: minimumItems,
        sub_ql: subQL,
        collection,
        requestOptions: this.#readOptions(BACKGROUND_READ),
      });
      pages.push(result);
      if (result.items.length === 0) break;
      loadedCount += result.items.length;
    }
    return {
      ...first,
      items: pages.flatMap((result) => result.items),
      pagination: pages.at(-1).pagination,
      watermark: snapshotWatermark(...pages),
    };
  }

  async #fetchPartitionedBacklog(wsId, colId, remainderLimit, collection, loadId) {
    const { iterationQL, remainderQL } = buildBacklogPartitionQueries(
      this.effectiveBacklogSubFilterQL,
      this.#backlogIterationIds
    );
    const [iterationResult, remainderResult] = await Promise.all([
      iterationQL
        ? this.#fetchBacklogPages(wsId, colId, DEFAULT_PAGE_SIZE, iterationQL, collection, loadId, {
            all: true,
          })
        : Promise.resolve(null),
      this.#fetchBacklogPages(wsId, colId, remainderLimit, remainderQL, collection, loadId),
    ]);
    const iterationItems = iterationResult?.items ?? [];
    return {
      ...remainderResult,
      items: appendUniqueItems(iterationItems, remainderResult.items),
      watermark: snapshotWatermark(iterationResult, remainderResult),
      partition: {
        iterationTotal: iterationResult?.pagination?.total_items ?? iterationItems.length,
        remainderLoadedCount: remainderResult.items.length,
      },
    };
  }

  async #fetchCompleteMainItems(
    wsId,
    colId,
    limit,
    boardPartition,
    collection,
    loadId,
    isBoard,
    page = 1
  ) {
    // A hierarchy view accumulates pages. While the loaded set fits one request
    // it reloads from page 1 in one go; past the API page cap it replays the
    // accumulated pages with the view's own page size, so the pagination cursor
    // stays aligned with the loaded set instead of offsetting past it.
    const replaysHierarchyPages =
      !isBoard && HIERARCHY_VIEWS.has(this.#currentView) && limit > MAX_ITEMS_PAGE_SIZE;
    const firstLimit = replaysHierarchyPages ? initialItemsPageSize(this.#currentView) : limit;
    const first = await this.#fetchMainItems(
      wsId,
      colId,
      firstLimit,
      boardPartition,
      collection,
      isBoard,
      page
    );
    const totalPages = first.pagination?.total_pages ?? 1;

    if (replaysHierarchyPages) {
      const target = Math.min(limit, first.pagination?.total_items ?? limit);
      const pages = [first];
      let loadedCount = first.items.length;
      for (let next = 2; loadedCount < target && next <= totalPages; next += 1) {
        if (loadId !== this.#loadId) return first;
        const result = await this.#fetchMainItems(
          wsId,
          colId,
          firstLimit,
          boardPartition,
          collection,
          false,
          next
        );
        if (result.items.length === 0) break;
        pages.push(result);
        loadedCount += result.items.length;
      }
      return {
        ...first,
        items: pages.flatMap((result) => result.items),
        pagination: pages.at(-1).pagination,
        watermark: snapshotWatermark(...pages),
      };
    }

    if (!isBoard || totalPages <= 1) return first;

    const pages = [first];
    let loadedCount = first.items.length;
    for (let page = 2; page <= totalPages; page++) {
      if (loadedCount >= BOARD_UNTHROTTLED_ITEM_COUNT) {
        await delay(BOARD_BACKGROUND_PAGE_DELAY_MS, this.#controller.signal);
      }
      if (loadId !== this.#loadId) return first;

      const result = await fetchCollectionItems(wsId, colId, {
        page,
        limit: BOARD_UNFINISHED_PAGE_SIZE,
        sub_ql: this.effectiveSubFilterQL || undefined,
        collection,
        requestOptions: this.#readOptions(BACKGROUND_READ),
        ...this.#itemSortOptions(),
        ...this.#boardExclusionFilter(boardPartition?.statusIds),
      });
      pages.push(result);
      loadedCount += result.items.length;
    }
    return {
      ...first,
      items: pages.flatMap((result) => result.items),
      pagination: pages.at(-1).pagination,
      watermark: snapshotWatermark(...pages),
    };
  }

  #fetchBoardDeferredItems(wsId, colId, boardPartition, collection, limitOverride = null) {
    if (!boardPartition?.statusIds?.length || boardPartition.hidden) return Promise.resolve(null);
    const requested = limitOverride ?? boardPartition.limit ?? 0;
    // A capped preset fixes the completed set at the configured limit; a
    // refresh reloads at most what is already loaded. Uncapped presets keep
    // at least one full page so paging still works.
    const limit = boardPartition.capped
      ? requested > 0
        ? Math.min(requested, boardPartition.limit)
        : boardPartition.limit
      : Math.max(DEFAULT_PAGE_SIZE, requested);
    return fetchCollectionItems(wsId, colId, {
      page: 1,
      limit,
      sub_ql: this.effectiveSubFilterQL || undefined,
      collection,
      requestOptions: this.#readOptions(),
      status_id: boardPartition.statusIds.join(','),
      completed_activity_days: boardPartition.completedActivityDays || undefined,
      ...this.#itemSortOptions(),
    });
  }

  /**
   * Number of loaded items outside the board's deferred status partition.
   */
  get mainItemsLoadedCount() {
    if (!this.boardDeferred) return this.items.length;
    const deferredSet = new Set(this.boardDeferred.statusIds);
    return this.items.filter((item) => !deferredSet.has(item.status_id)).length;
  }

  get itemsRemainingCount() {
    if (this.boardDeferred) {
      const deferredSet = new Set(this.boardDeferred.statusIds);
      const loaded = this.items.filter((item) => deferredSet.has(item.status_id)).length;
      return Math.max(0, this.boardDeferred.total - loaded);
    }
    return Math.max(0, (this.itemsPagination?.total_items ?? 0) - this.mainItemsLoadedCount);
  }

  get itemsTotalCount() {
    const mainTotal = this.itemsPagination?.total_items ?? this.mainItemsLoadedCount;
    return mainTotal + (this.boardDeferred?.total ?? 0);
  }

  get searchHasMore() {
    return calcHasMore(this.searchPagination);
  }

  get searchRemainingCount() {
    const loaded = this.searchItems.length;
    return Math.max(0, (this.searchPagination?.total_items ?? loaded) - loaded);
  }

  clearSearch() {
    this.#searchController.abort();
    this.#searchController = new AbortController();
    this.#searchId++;
    this.#searchQuery = '';
    this.searchItems = [];
    this.searchPagination = null;
    this.searchLoading = false;
    this.searchLoadingMore = false;
    this.searchError = false;
  }

  async runSearch(query) {
    this.clearSearch();
    const normalized = query.trim();
    if (!normalized) {
      this.clearSearch();
      return;
    }

    const searchId = ++this.#searchId;
    this.#searchQuery = normalized;
    this.searchItems = [];
    this.searchPagination = null;
    this.searchLoading = true;
    this.searchError = false;

    try {
      const result = await this.#fetchSearchPage(normalized, 1);
      if (searchId !== this.#searchId || normalized !== this.#searchQuery) return;
      this.searchItems = result.items;
      this.searchPagination = result.pagination;
    } catch (error) {
      if (searchId !== this.#searchId) return;
      console.error('[collectionStore] search failed:', error);
      this.searchError = true;
    } finally {
      if (searchId === this.#searchId) {
        this.searchLoading = false;
      }
    }
  }

  async loadMoreSearchItems() {
    if (!this.#searchQuery || !this.searchHasMore || this.searchLoadingMore) return;

    const searchId = ++this.#searchId;
    const query = this.#searchQuery;
    const nextPage = (this.searchPagination?.page ?? 0) + 1;
    this.searchLoadingMore = true;
    this.searchError = false;

    try {
      const result = await this.#fetchSearchPage(query, nextPage);
      if (searchId !== this.#searchId || query !== this.#searchQuery) return;
      this.searchItems = [...this.searchItems, ...result.items];
      this.searchPagination = result.pagination;
    } catch (error) {
      if (searchId !== this.#searchId) return;
      console.error('[collectionStore] loading more search results failed:', error);
      this.searchError = true;
    } finally {
      if (searchId === this.#searchId) {
        this.searchLoadingMore = false;
      }
    }
  }

  #fetchSearchPage(query, page) {
    return fetchCollectionItems(this.#wsId, this.#colId, {
      page,
      limit: SEARCH_PAGE_SIZE,
      search: query,
      sub_ql: this.effectiveSubFilterQL || undefined,
      collection: this.boardCollection ?? undefined,
      requestOptions: { ...FOREGROUND_READ, signal: this.#searchController.signal },
      ...this.#itemSortOptions(),
    });
  }

  #hasMoreItems() {
    if (this.boardDeferred) {
      if (this.boardDeferred.capped) return false;
      return calcHasMore(this.boardDeferred.pagination);
    }
    return calcHasMore(this.itemsPagination);
  }

  /**
   * Append mode: fetch next items page and append to existing items.
   */
  async loadMoreItems() {
    if (
      !this.itemsHasMore ||
      this.itemsLoadingMore ||
      (this.boardBackgroundLoading && !this.boardDeferred)
    ) {
      return;
    }

    const deferred = this.boardDeferred;
    const pagination = deferred?.pagination ?? this.itemsPagination;
    const nextPage = (pagination?.page ?? 0) + 1;
    const loadId = this.#loadId;
    this.itemsLoadingMore = true;

    try {
      const result = await fetchCollectionItems(this.#wsId, this.#colId, {
        page: nextPage,
        collection: this.boardCollection ?? undefined,
        limit: pagination?.limit ?? DEFAULT_PAGE_SIZE,
        sub_ql: this.effectiveSubFilterQL || undefined,
        requestOptions: this.#readOptions(BACKGROUND_READ),
        ...this.#hierarchyFilters(),
        ...this.#itemSortOptions(),
        ...(deferred
          ? {
              status_id: deferred.statusIds.join(','),
              completed_activity_days: deferred.completedActivityDays || undefined,
            }
          : this.#boardExclusionFilter()),
      });

      if (loadId !== this.#loadId) return;
      this.items = [...this.items, ...result.items];
      if (deferred) {
        this.boardDeferred = {
          ...deferred,
          pagination: result.pagination,
          total: result.pagination?.total_items ?? deferred.total,
        };
      } else {
        this.itemsPagination = result.pagination;
      }
      this.itemsHasMore = this.#hasMoreItems();
      this.#changesWatermark = minimumWatermark(this.#changesWatermark, result.watermark ?? 0);
    } catch (error) {
      if (loadId !== this.#loadId || isExpectedBackgroundSyncError(error)) return;
      console.error('[collectionStore] loadMoreItems failed:', error);
    } finally {
      if (loadId === this.#loadId) {
        this.itemsLoadingMore = false;
      }
    }
  }

  /**
   * Append mode: fetch next backlog page and append to existing backlog items.
   */
  async loadMoreBacklog() {
    if (!this.backlogHasMore || this.backlogLoadingMore || this.loading) return;

    const nextPage = (this.backlogPagination?.page ?? 0) + 1;
    const loadId = this.#loadId;
    this.backlogLoadingMore = true;

    try {
      const partitionQueries = buildBacklogPartitionQueries(
        this.effectiveBacklogSubFilterQL,
        this.#backlogIterationIds
      );
      const result = await fetchCollectionBacklog(this.#wsId, this.#colId, {
        page: nextPage,
        collection: this.boardCollection ?? undefined,
        limit: this.backlogPagination?.limit ?? DEFAULT_PAGE_SIZE,
        sub_ql:
          BACKLOG_VIEWS.has(this.#currentView) && this.#backlogIterationIds !== null
            ? partitionQueries.remainderQL
            : this.effectiveBacklogSubFilterQL || undefined,
        requestOptions: this.#readOptions(BACKGROUND_READ),
      });

      if (loadId !== this.#loadId) return;
      this.backlogItems = appendUniqueItems(this.backlogItems, result.items);
      if (BOARD_VIEWS.has(this.#currentView)) this.#recordBoardPlacement(result.items);
      this.backlogPagination = result.pagination;
      this.backlogHasMore = result.pagination
        ? result.pagination.page < result.pagination.total_pages
        : false;
      this.#backlogRemainderLoadedCount += result.items.length;
      this.#changesWatermark = minimumWatermark(this.#changesWatermark, result.watermark ?? 0);
    } catch (error) {
      if (loadId !== this.#loadId || isExpectedBackgroundSyncError(error)) return;
      console.error('[collectionStore] loadMoreBacklog failed:', error);
    } finally {
      if (loadId === this.#loadId) {
        this.backlogLoadingMore = false;
      }
    }
  }

  /**
   * Replace mode: fetch a specific page of items (replaces current items).
   * Used by List view for page-based navigation and by Tree/Map for large fetches.
   */
  async setItemsPage(page, limit = DEFAULT_PAGE_SIZE) {
    this.loading = true;
    const loadId = ++this.#loadId;

    try {
      const result = await fetchCollectionItems(this.#wsId, this.#colId, {
        page,
        limit,
        collection: this.boardCollection ?? undefined,
        sub_ql: this.effectiveSubFilterQL || undefined,
        requestOptions: this.#readOptions(),
        ...this.#itemSortOptions(),
      });

      if (loadId !== this.#loadId) return;

      this.items = result.items;
      this.boardDeferred = null;
      this.collectionName = result.collectionName;
      this.publicSlug = result.publicSlug ?? null;
      this.itemsPagination = result.pagination;
      this.itemsHasMore = result.pagination
        ? result.pagination.page < result.pagination.total_pages
        : false;
      if (result.sortableFields?.length) {
        this.sortableFields = result.sortableFields;
      }
      this.#changesWatermark = minimumWatermark(this.#changesWatermark, result.watermark ?? 0);
      void this.#requestCollectionTotal();
    } catch (error) {
      if (loadId !== this.#loadId) return;
      console.error('[collectionStore] setItemsPage failed:', error);
    } finally {
      if (loadId === this.#loadId) {
        this.loading = false;
      }
    }
  }

  /**
   * Refresh rows without resetting pagination. Item-only deltas can reuse
   * collection metadata; an explicit refresh can pick up remote edits to it.
   */
  async refresh({ reuseCollectionMetadata = false } = {}) {
    if (!this.#wsId && !this.#colId) return false;
    const loadId = ++this.#loadId;
    this.boardBackgroundLoading = false;

    const itemsLimit = Math.max(initialItemsPageSize(this.#currentView), this.mainItemsLoadedCount);
    // Page-based list views replace their rows per page, so a background
    // refresh must reload the page the user is on instead of jumping to the
    // first page. Board and hierarchy views accumulate their pages, so a
    // refresh must reload from page 1; otherwise page N with limit = loaded
    // count offsets past the loaded set and blanks the view.
    const accumulatesPages =
      BOARD_VIEWS.has(this.#currentView) || HIERARCHY_VIEWS.has(this.#currentView);
    const itemsPage = accumulatesPages ? 1 : (this.itemsPagination?.page ?? 1);
    const backlogLimit = Math.max(
      DEFAULT_PAGE_SIZE,
      BACKLOG_VIEWS.has(this.#currentView) && this.#backlogIterationIds !== null
        ? this.#backlogRemainderLoadedCount
        : this.backlogItems.length
    );

    try {
      const boardPartition = await this.#resolveBoardPartition(
        this.#wsId,
        this.#colId,
        this.#currentView
      );
      if (loadId !== this.#loadId) return false;
      const collection = this.#colId
        ? reuseCollectionMetadata || BOARD_VIEWS.has(this.#currentView)
          ? (this.boardCollection ?? (await getCollection(this.#colId, this.#readOptions())))
          : await getCollection(this.#colId, this.#readOptions())
        : null;
      if (loadId !== this.#loadId) return false;

      const deferredLoadedCount = this.items.length - this.mainItemsLoadedCount;
      const [itemsResult, backlogResult, deferredResult] = await Promise.all([
        loadsItems(this.#currentView)
          ? this.#fetchCompleteMainItems(
              this.#wsId,
              this.#colId,
              itemsLimit,
              boardPartition,
              collection,
              loadId,
              BOARD_VIEWS.has(this.#currentView),
              itemsPage
            )
          : Promise.resolve(null),
        loadsBacklog(this.#currentView)
          ? BACKLOG_VIEWS.has(this.#currentView) && this.#backlogIterationIds !== null
            ? this.#fetchPartitionedBacklog(
                this.#wsId,
                this.#colId,
                backlogLimit,
                collection,
                loadId
              )
            : this.#fetchBacklogPages(
                this.#wsId,
                this.#colId,
                backlogLimit,
                this.effectiveBacklogSubFilterQL || undefined,
                collection,
                loadId
              )
          : Promise.resolve(null),
        loadsItems(this.#currentView)
          ? this.#fetchBoardDeferredItems(
              this.#wsId,
              this.#colId,
              boardPartition,
              collection,
              deferredLoadedCount
            )
          : Promise.resolve(null),
      ]);
      if (loadId !== this.#loadId) return false;

      this.#applyResults({
        itemsResult,
        backlogResult,
        deferredResult,
        boardPartition,
        collection,
      });
      this.dataGeneration += 1;
      void this.#requestCollectionTotal();
      return true;
    } catch (error) {
      if (loadId !== this.#loadId) return false;
      if (!isExpectedBackgroundSyncError(error)) {
        console.error('[collectionStore] Refresh failed:', error);
      }
      return false;
    }
  }

  /**
   * Apply a sub-filter QL query and reload items.
   */
  setSubFilter(ql, rows = []) {
    this.subFilterQL = ql;
    this.subFilterRows = rows;
    if (this.#wsId || this.#colId) {
      this.load(this.#wsId, this.#colId, this.#currentView);
    }
  }

  /**
   * Configure the iteration sections rendered by a backlog view. Their items
   * are fetched independently from the paginated remainder so every visible
   * section is complete on first paint.
   */
  async setBacklogIterationScope(iterationIds) {
    const normalized = normalizeBacklogIterationIds(iterationIds);
    if (
      this.#backlogIterationIds !== null &&
      normalized.length === this.#backlogIterationIds.length &&
      normalized.every((id, index) => id === this.#backlogIterationIds[index])
    ) {
      return;
    }

    this.#backlogIterationIds = normalized;
    if (BACKLOG_VIEWS.has(this.#currentView) && (this.#wsId || this.#colId)) {
      await this.load(this.#wsId, this.#colId, this.#currentView);
    }
  }

  /**
   * Initial backlog load. The component owns this entry point because it must
   * restore iteration visibility before the first backlog request is issued.
   */
  loadBacklog(wsId, colId, iterationIds) {
    const view = wsId != null ? 'workspace-backlog' : 'collection-backlog';
    return this.load(wsId, colId, view, { backlogIterationIds: iterationIds });
  }

  /**
   * Clear the sub-filter and reload items.
   */
  clearSubFilter() {
    this.subFilterQL = '';
    this.subFilterRows = [];
    if (this.#wsId || this.#colId) {
      this.load(this.#wsId, this.#colId, this.#currentView);
    }
  }

  /**
   * Set server-side sort and reload from page 1.
   */
  setSorting(sortBy, sortDirection) {
    this.#sortBy = sortBy;
    this.#sortDirection = sortDirection;
    if (this.#wsId || this.#colId) {
      this.setItemsPage(1);
    }
  }

  /**
   * Set the board's effective server-side ordering and reload from page 1.
   * Bubble Mode must be applied before pagination so recently active items
   * cannot be hidden on a later frac_index-ordered page.
   */
  setBoardSortMode(mode) {
    const nextMode = mode === 'bubble' ? 'bubble' : mode === 'rank' ? 'rank' : 'default';
    if (nextMode === this.#boardSortMode) return;

    this.#boardSortMode = nextMode;
    if (BOARD_VIEWS.has(this.#currentView) && (this.#wsId || this.#colId)) {
      this.load(this.#wsId, this.#colId, this.#currentView);
    }
  }

  /**
   * Re-trigger load() with current wsId/colId.
   */
  reload() {
    if (this.#wsId || this.#colId) {
      this.load(this.#wsId, this.#colId, this.#currentView);
    }
  }

  /**
   * Discard the active read projection.
   */
  invalidate() {
    this.reset();
  }

  invalidateCollectionMetadata() {
    if (!this.#colId) return;
    const workspace = this.#wsId;
    const collection = this.#colId;
    const view = this.#currentView;
    const backlogIterationIds = this.#backlogIterationIds ?? undefined;
    this.reset();
    void this.load(workspace, collection, view, { backlogIterationIds });
  }

  async refreshItem(itemId) {
    const generation = this.#generation;
    try {
      const updated = await itemsApi.get(itemId, this.#readOptions());
      if (generation !== this.#generation) return;
      this.#applyUpdatedItem(updated);
      await this.#requestCollectionTotal();
    } catch (e) {
      if (generation !== this.#generation || isExpectedBackgroundSyncError(e)) return;
      console.error('[collectionStore] refreshItem failed:', e);
    }
  }

  applyItem(item) {
    if (!item?.id) return;
    void this.#requestCollectionTotal();
    if (this.#hideCompletedItem(item)) return;
    const index = this.items.findIndex((current) => current.id === item.id);
    if (index === -1) {
      this.items = [...this.items, item];
      return;
    }
    this.items = this.items.map((current, currentIndex) =>
      currentIndex === index ? item : current
    );
  }

  /**
   * Insert a just-created item into the loaded projection. `backlog` targets
   * the backlog array, otherwise the main items array. Deduplicates by id so
   * repeated create events (modal plus delta or cross-tab frame) cannot append
   * the same row twice.
   */
  insertCreatedItem(item, { backlog = false } = {}) {
    if (!item?.id) return;
    const target = backlog ? this.backlogItems : this.items;
    if (target.some((existing) => existing.id === item.id)) return;
    if (backlog) this.backlogItems = [...this.backlogItems, item];
    else this.items = [...this.items, item];
  }

  /**
   * Merge a patch into every loaded projection that holds the item. This is the
   * only path components use to reflect a confirmed mutation. Update-only: a
   * missing row is off-page or filtered out, so the next reconciliation owns it.
   */
  patchItem(itemId, patch) {
    if (itemId == null || !patch) return;
    const apply = (list) => {
      let found = false;
      const next = list.map((item) => {
        if (item.id !== itemId) return item;
        found = true;
        return { ...item, ...patch };
      });
      return found ? next : list;
    };
    const items = apply(this.items);
    if (items !== this.items) this.items = items;
    const backlog = apply(this.backlogItems);
    if (backlog !== this.backlogItems) this.backlogItems = backlog;
    const search = apply(this.searchItems);
    if (search !== this.searchItems) this.searchItems = search;
  }

  /**
   * Move a loaded backlog row to the start or end of the backlog list after the
   * server confirmed the new rank.
   */
  moveBacklogItemToBoundary(item, boundary) {
    if (!item?.id) return;
    const others = this.backlogItems.filter((existing) => existing.id !== item.id);
    this.backlogItems = boundary === 'start' ? [item, ...others] : [...others, item];
  }

  /**
   * Replace the cached board configuration for a scope after a successful save.
   * A scope that is not currently loaded is left alone; its next load fetches
   * the saved config.
   */
  setBoardConfiguration(config, workspaceId = this.#wsId, collectionId = this.#colId) {
    const key = `${collectionId ?? ''}|${workspaceId ?? ''}`;
    if (this.#boardConfigurationKey !== key) return;
    this.boardConfiguration = config;
    this.#boardConfigurationLoaded = true;
  }

  /**
   * The single reconciliation entry point. Local events, SSE invalidations and
   * cross-tab broadcasts all funnel here; callers must not fetch deltas on
   * their own. Single-flight: concurrent requests join the active run, and a
   * request that arrives during a run or the initial load is replayed exactly
   * once after it settles.
   */
  refreshDeltas() {
    const generation = this.#generation;
    if (!canRunBackgroundSync()) {
      this.scheduleLocalReconciliation();
      return Promise.resolve(false);
    }
    if (this.loading || this.#reconcileInFlight) {
      this.#reconcilePending = true;
      return this.#reconcileInFlight ?? Promise.resolve(false);
    }
    const run = this.#fetchDeltas();
    this.#reconcileInFlight = run;
    const settle = () => {
      if (generation !== this.#generation) return;
      if (this.#reconcileInFlight === run) this.#reconcileInFlight = null;
      if (this.#reconcilePending) {
        this.#reconcilePending = false;
        void this.refreshDeltas();
      }
    };
    void run.then(settle, settle);
    return run;
  }

  /**
   * Fetch cheap deltas and patch loaded rows by ID. Falls back to a full
   * refresh when the delta implies structural uncertainty (new visible item,
   * server-side sort, or backlog membership changes).
   */
  async #fetchDeltas() {
    if (!this.#wsId && !this.#colId) return false;

    const loadId = this.#loadId;
    try {
      if (this.#changesWatermark === null) {
        await this.#primeChangesWatermark();
        return true;
      }

      const changes = await fetchCollectionItemChanges(this.#wsId, this.#colId, {
        requestOptions: this.#readOptions(BACKGROUND_READ),
        since: this.#changesWatermark,
        sub_ql:
          (BACKLOG_VIEWS.has(this.#currentView)
            ? this.effectiveBacklogSubFilterQL
            : this.effectiveSubFilterQL) || undefined,
      });
      if (loadId !== this.#loadId) return false;
      const nextWatermark = changes?.watermark ?? this.#changesWatermark;

      if (changes?.requires_full_reload) {
        return await this.refresh();
      }

      const removedIds = new Set(changes?.removed_item_ids ?? []);
      if (removedIds.size > 0) {
        // Removed IDs may be off-page or outside the saved query altogether.
        return await this.refresh({ reuseCollectionMetadata: true });
      }

      const changedIds = [...new Set(changes?.changed_item_ids ?? [])].filter(
        (id) => !removedIds.has(id)
      );
      if (changedIds.length === 0) {
        // Nothing to patch; advancing the cursor is safe.
        this.#changesWatermark = nextWatermark;
        return true;
      }

      const loadedMainIds = new Set(this.items.map((item) => item.id));
      const loadedBacklogIds = new Set(this.backlogItems.map((item) => item.id));
      const loadedChangedIds = changedIds.filter(
        (id) => loadedMainIds.has(id) || loadedBacklogIds.has(id)
      );

      const hasNewVisibleItem = loadedChangedIds.length !== changedIds.length;
      const touchesBacklog = loadedChangedIds.some((id) => loadedBacklogIds.has(id));
      if (BOARD_VIEWS.has(this.#currentView) && !hasNewVisibleItem) {
        const patched = await this.#patchStableBoardRows(loadedChangedIds, loadId);
        if (loadId !== this.#loadId) return false;
        if (patched) {
          this.#changesWatermark = nextWatermark;
          return true;
        }
      }
      const usesServerOrderedItems =
        BOARD_VIEWS.has(this.#currentView) ||
        (LIST_VIEWS.has(this.#currentView) && (this.#sortBy || this.#sortDirection));
      if (hasNewVisibleItem || touchesBacklog || usesServerOrderedItems) {
        return await this.refresh({ reuseCollectionMetadata: true });
      }

      const updatedItems = await fetchItemsById(
        loadedChangedIds,
        this.#readOptions(BACKGROUND_READ)
      );
      if (loadId !== this.#loadId) return false;
      for (const updated of updatedItems) {
        this.#applyUpdatedItem(updated);
      }
      // Nudge consumers that depend on array identity while preserving item
      // object identity for rows/cards that were patched in place.
      this.items = [...this.items];
      this.backlogItems = [...this.backlogItems];
      await this.#requestCollectionTotal();
      if (loadId !== this.#loadId) return false;
      // Commit the cursor only after the patch applied successfully so a
      // failure preserves the previous cursor for replay.
      this.#changesWatermark = nextWatermark;
      return true;
    } catch (error) {
      if (loadId !== this.#loadId) return false;
      if (!isExpectedBackgroundSyncError(error)) {
        console.error('[collectionStore] Delta refresh failed:', error);
      }
      return false;
    }
  }

  /**
   * Debounce local refresh-work-items, SSE and cross-tab bursts into one
   * reconciliation. refreshDeltas() remains the single owner that serializes
   * runs and retains a trailing run.
   */
  scheduleLocalReconciliation() {
    this.#clearScheduledReconciliation();
    if (!canRunBackgroundSync()) {
      this.#stopReconcileRecovery = onBackgroundSyncAvailable(() =>
        this.scheduleLocalReconciliation()
      );
      return;
    }
    this.#reconcileTimer = setTimeout(() => {
      this.#reconcileTimer = null;
      if (!canRunBackgroundSync()) {
        this.scheduleLocalReconciliation();
        return;
      }
      void this.refreshDeltas();
    }, LOCAL_RECONCILE_DEBOUNCE_MS);
  }

  #clearScheduledReconciliation() {
    if (this.#reconcileTimer) clearTimeout(this.#reconcileTimer);
    this.#reconcileTimer = null;
    this.#stopReconcileRecovery?.();
    this.#stopReconcileRecovery = null;
  }

  async #primeChangesWatermark() {
    const loadId = this.#loadId;
    const wsId = this.#wsId;
    const colId = this.#colId;
    const changes = await fetchCollectionItemChanges(wsId, colId, {
      requestOptions: this.#readOptions(BACKGROUND_READ),
      sub_ql:
        (BACKLOG_VIEWS.has(this.#currentView)
          ? this.effectiveBacklogSubFilterQL
          : this.effectiveSubFilterQL) || undefined,
    });
    if (loadId !== this.#loadId || wsId !== this.#wsId || colId !== this.#colId) return;
    this.#changesWatermark = changes?.watermark ?? 0;
  }

  #applyUpdatedItem(updated) {
    if (this.#hideCompletedItem(updated)) return;
    const idx = this.items.findIndex((i) => i.id === updated.id);
    if (idx !== -1) Object.assign(this.items[idx], updated);
    const bIdx = this.backlogItems.findIndex((i) => i.id === updated.id);
    if (bIdx !== -1) Object.assign(this.backlogItems[bIdx], updated);
    const searchIdx = this.searchItems.findIndex((i) => i.id === updated.id);
    if (searchIdx !== -1) Object.assign(this.searchItems[searchIdx], updated);
  }

  #placementKey(item) {
    if (item?.workspace_id == null || item?.status_id == null || !item?.frac_index) return null;
    return JSON.stringify([
      item.workspace_id,
      item.status_id,
      item.frac_index,
      item.parent_id ?? null,
      item.item_type_id ?? null,
    ]);
  }

  #recordBoardPlacement(items) {
    for (const item of items) this.#boardPlacement.set(item.id, this.#placementKey(item));
  }

  // A row patch proves nothing when the page is ordered by Bubble activity or
  // an imported collection default. "Collection default" without a saved order
  // falls back to native rank, so those boards keep the cheap scoped read.
  #boardRowsAreRankOrdered() {
    if (this.#boardSortMode === 'rank') return true;
    return (
      this.#boardSortMode === 'default' && (this.boardCollection?.default_sort?.length ?? 0) === 0
    );
  }

  async #patchStableBoardRows(ids, loadId) {
    // Rank and partition keys must still match the last authoritative page,
    // not an optimistic mutation of its rows. Bubble/partial partitions reload.
    if (
      !this.#boardRowsAreRankOrdered() ||
      this.boardBackgroundLoading ||
      this.itemsLoadingMore ||
      this.backlogLoadingMore
    )
      return false;
    const deferred = new Set(this.boardDeferred?.statusIds ?? []);
    const loaded = new Map([...this.backlogItems, ...this.items].map((item) => [item.id, item]));
    if (ids.some((id) => !this.#boardPlacement.get(id) || deferred.has(loaded.get(id)?.status_id)))
      return false;
    const idFilter = `id IN (${ids.join(',')})`;
    const subQL = this.effectiveSubFilterQL;
    const result = await fetchCollectionItems(this.#wsId, this.#colId, {
      page: 1,
      limit: ids.length,
      collection: this.boardCollection ?? undefined,
      sub_ql: subQL ? `(${subQL}) AND (${idFilter})` : idFilter,
      requestOptions: this.#readOptions(BACKGROUND_READ),
    });
    if (loadId !== this.#loadId) return false;
    const snapshots = new Map(result.items.map((item) => [item.id, item]));
    if (
      snapshots.size !== ids.length ||
      result.pagination?.total_items !== ids.length ||
      ids.some((id) => this.#placementKey(snapshots.get(id)) !== this.#boardPlacement.get(id))
    )
      return false;
    // The scoped v2 list proves current membership; equal rank/partition keys
    // prove this patch cannot move page boundaries or change board totals.
    const searched = new Map(this.searchItems.map((item) => [item.id, item]));
    const backlog = new Map(this.backlogItems.map((item) => [item.id, item]));
    for (const id of ids) {
      Object.assign(loaded.get(id), snapshots.get(id));
      if (backlog.has(id)) Object.assign(backlog.get(id), snapshots.get(id));
      if (searched.has(id)) Object.assign(searched.get(id), snapshots.get(id));
    }
    this.items = [...this.items];
    this.backlogItems = [...this.backlogItems];
    return true;
  }

  #hideCompletedItem(item) {
    // Backlog membership is defined by the configured status IDs, which may
    // intentionally include completed statuses.
    if (BACKLOG_VIEWS.has(this.#currentView)) return false;
    if (this.showCompleted) return false;
    const status =
      workspaceDataStore.statuses.find((candidate) => candidate.id === item.status_id) ??
      this.boardStatuses.find((candidate) => candidate.id === item.status_id);
    if (!status?.is_completed) return false;
    this.#removeItemsById(new Set([item.id]));
    return true;
  }

  #removeItemsById(ids) {
    const beforeBacklog = this.backlogItems.length;
    const deferredSet = new Set(this.boardDeferred?.statusIds ?? []);
    let removedItems = 0;
    let removedDeferredItems = 0;
    this.items = this.items.filter((item) => {
      if (!ids.has(item.id)) return true;
      if (deferredSet.has(item.status_id)) {
        removedDeferredItems++;
      } else {
        removedItems++;
      }
      return false;
    });
    this.backlogItems = this.backlogItems.filter((item) => !ids.has(item.id));
    this.searchItems = this.searchItems.filter((item) => !ids.has(item.id));

    const removedBacklog = beforeBacklog - this.backlogItems.length;
    if (removedItems > 0 && this.itemsPagination) {
      this.itemsPagination = {
        ...this.itemsPagination,
        total_items: Math.max(0, (this.itemsPagination.total_items ?? 0) - removedItems),
      };
    }
    if (removedDeferredItems > 0 && this.boardDeferred) {
      const total = Math.max(0, this.boardDeferred.total - removedDeferredItems);
      const limit = this.boardDeferred.pagination?.limit ?? this.boardDeferred.limit;
      const pagination = this.boardDeferred.pagination
        ? {
            ...this.boardDeferred.pagination,
            total_items: total,
            total_pages: Math.ceil(total / limit),
          }
        : null;
      this.boardDeferred = {
        ...this.boardDeferred,
        total,
        pagination,
      };
    }
    this.itemsHasMore = this.#hasMoreItems();
    if (removedBacklog > 0 && this.backlogPagination) {
      this.backlogPagination = {
        ...this.backlogPagination,
        total_items: Math.max(0, (this.backlogPagination.total_items ?? 0) - removedBacklog),
      };
      this.backlogHasMore = calcHasMore(this.backlogPagination);
    }
  }

  #itemSortOptions() {
    if (BOARD_VIEWS.has(this.#currentView)) {
      if (this.#boardSortMode === 'bubble') {
        return { order_by: 'last_active_at', sort_direction: 'desc' };
      }
      if (this.#boardSortMode === 'rank') {
        return { order_by: 'frac_index', sort_direction: 'asc' };
      }
      // Collection default: send no sort so the server applies the imported
      // default sort before paging, falling back to native rank when absent.
      return {};
    }

    if (LIST_VIEWS.has(this.#currentView)) {
      const opts = {};
      if (this.#sortBy) opts.order_by = this.#sortBy;
      if (this.#sortDirection) opts.sort_direction = this.#sortDirection;
      return opts;
    }

    return {};
  }

  // Level scope for hierarchy item reads. Only applied once a level is
  // resolved; has_children rides along so expanders render before any subtree
  // load.
  #hierarchyFilters() {
    if (HIERARCHY_VIEWS.has(this.#currentView) && this.hierarchyLevel != null) {
      return { level: this.hierarchyLevel, include_has_children: true };
    }
    return {};
  }

  destroy() {
    this.reset();
  }
}

export const collectionStore = new CollectionStore();
onCollectionsChanged(() => collectionStore.invalidateCollectionMetadata());

/** Trigger a background refresh preserving current pagination */
export function reloadCollection() {
  collectionStore.refresh();
}

/** Coalesce local refresh-work-items, SSE and cross-tab events into one reconciliation. */
export function scheduleCollectionReconciliation() {
  collectionStore.scheduleLocalReconciliation();
}

/** Refresh a single item in the store without reloading the entire collection */
export function refreshCollectionItem(itemId) {
  return collectionStore.refreshItem(itemId);
}

/** Apply a mutation response directly to the loaded collection page. */
export function applyCollectionItem(item) {
  collectionStore.applyItem(item);
}

/**
 * Backward-compatible derived-like store object.
 * Components using $collectionData will continue to work.
 */
export const collectionData = {
  subscribe(fn) {
    // Use $effect.root for reactive subscriptions to the class-based store
    let cleanup;
    const run = () => {
      const value = {
        items: collectionStore.items,
        backlogItems: collectionStore.backlogItems,
        collectionName: collectionStore.collectionName,
        loading: collectionStore.loading,
      };
      fn(value);
    };

    cleanup = $effect.root(() => {
      $effect(() => {
        run();
      });
    });

    return () => {
      if (cleanup) cleanup();
    };
  },
};
