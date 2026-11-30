import { actions } from '../api/actions.js';
import { hierarchyLevels as hierarchyLevelsApi, links as linksApi } from '../api/configuration.js';
import { items } from '../api/items.js';
import { getDiagrams } from '../api/misc.js';
import { time } from '../api/time.js';
import { childItemTypesForParent } from '../utils/hierarchy.js';
import { buildDetailScreenFieldConfig } from '../utils/screenFields.js';
import { authStore } from './auth.svelte.js';
import { workspaceDataStore } from './workspaceDataStore.svelte.js';

const FIELD_MAP = {
  description: 'description',
  status: 'status_id',
  priority: 'priority_id',
  milestone: 'milestones',
  iteration: 'iteration_id',
  assignee: 'assignee_id',
  team: 'team_id',
  project: 'project_id',
};

const STRING_FIELDS = new Set(['title', 'description']);

function isNumericID(value) {
  return /^\d+$/.test(String(value ?? ''));
}

function isAbortError(error) {
  return error?.name === 'AbortError';
}

// Outcome of a loadItem call. A superseded or failed load must not be treated
// as a successful item load: the shared store may already hold a different
// item by the time the caller resumes.
const LOAD_SUPERSEDED = Object.freeze({ status: 'superseded' });

function filterMilestonesByWorkspace(milestones = [], workspace) {
  const allowedCategoryIds = workspace?.milestone_categories;
  if (!allowedCategoryIds?.length) return milestones;
  return milestones.filter((milestone) => allowedCategoryIds.includes(milestone.category_id));
}

function childItemListsMatch(current = [], next = []) {
  if (current === next) return true;
  if (!Array.isArray(current) || !Array.isArray(next) || current.length !== next.length) {
    return false;
  }

  return current.every((item, index) => childItemSummariesMatch(item, next[index]));
}

function childItemSummariesMatch(current = {}, next = {}) {
  const fields = [
    'id',
    'workspace_id',
    'workspace_key',
    'workspace_item_number',
    'item_type_id',
    'title',
    'status_id',
    'status_name',
    'status_color',
    'frac_index',
  ];

  return fields.every((field) => (current?.[field] ?? null) === (next?.[field] ?? null));
}

const RELATED_ITEM_FIELDS = {
  status: ['status_id', 'status_name', 'status_color', 'status_category_id'],
  priority: ['priority_id', 'priority_name', 'priority_color'],
  iteration: ['iteration_id', 'iteration_name', 'iteration_end_date'],
  assignee: ['assignee_id', 'assignee_name', 'assignee_email'],
  team: ['team_id', 'team_name', 'team_color', 'team_avatar_url'],
  project: ['project_id', 'project_name', 'inherit_project'],
};

const DEFAULT_EDITING_STATE = {
  description: { active: false, value: '' },
  status: { active: false, value: null },
  priority: { active: false, value: null },
  milestone: { active: false, value: [] },
  iteration: { active: false, value: null },
  project: { active: false, value: null },
  assignee: { active: false, value: null },
  team: { active: false, value: null },
  // `owners` marks a field editor as open and records which part of the
  // detail view opened it; `values` holds its draft. The sidebar closes only
  // its own editors on outside click; main-column editors keep their draft
  // until Save or Cancel.
  customFields: { values: {}, owners: {} },
};

class ItemDetailStore {
  // Monotonic counter for in-flight loadItem calls; lets us discard results
  // from superseded calls when the user clicks rapidly through items.
  #loadToken = 0;
  #loadController = null;
  // Identity of the last requested item (see #identifyRequest), used to tell a
  // same-item refresh from a switch to a different item.
  #requestIdentity = null;
  #refreshToken = 0;
  #refreshController = null;
  #refreshInFlight = false;
  #refreshPending = false;
  #linksController = null;
  #worklogsController = null;
  #worklogsPromise = null;
  #worklogsPromiseItemId = null;
  #worklogsLoadedItemId = null;
  #diagramsController = null;
  #diagramsPromise = null;
  #diagramsPromiseItemId = null;
  #diagramsLoadedItemId = null;

  // === Current Item ===
  item = $state(null);
  itemId = $state(null);
  workspaceId = $state(null);
  loading = $state(true);
  error = $state(null);
  saving = $state(false);
  // Latest requested save per field while another save is in flight; replayed
  // on completion so rapid edits are not dropped.
  #pendingSaves = new Map();
  #drainingPendingSaves = false;
  #saveOwner = null;
  // The detail view closes when an SSE deletion or refresh 404 sets this.
  notFound = $state(false);

  // Workspace
  workspace = $state(null);

  // === Editing State (unified flag + value) ===
  editing = $state(structuredClone(DEFAULT_EDITING_STATE));

  // === Related Data (cached) ===
  parentHierarchy = $state([]);
  childItems = $state([]);
  loadingChildItems = $state(false);
  milestones = $state([]);
  iterations = $state([]);
  priorities = $state([]);
  statuses = $state([]);

  // Item types
  itemTypes = $state([]);
  currentItemType = $state(null);
  currentHierarchyLevel = $state(null);
  availableSubIssueTypes = $state([]);

  // Null editable fields preserve the legacy path: all visible fields are editable.
  customFieldDefinitions = $state([]);
  workspaceScreenFields = $state([]);
  // Edit screen's per-screen hint for the description editor ('' when unset).
  descriptionHint = $state('');
  workspaceScreenSystemFields = $state([]);
  // Recursive descendant story-point rollup from the detail summary (GH #256).
  storyPointsRollup = $state(null);
  // Virtual field metadata for the item's request type (read-only display only).
  requestTypeFields = $state([]);
  editableScreenFieldIds = $state(null);
  editableScreenSystemFields = $state(null);

  // Status
  availableStatusTransitions = $state([]);
  loadingStatusTransitions = $state(false);
  pendingApproval = $state(null);

  // Links
  itemLinks = $state([]);
  linkTypes = $state([]);
  loadingLinks = $state(false);

  // Watch
  isWatching = $state(false);
  watcherCount = $state(0);
  // Full watcher list; null until the watchers section asks for it.
  watchers = $state(null);
  // Set when the open ticket is a merged duplicate pointing at its canonical.
  mergedIntoItemId = $state(null);
  loadingWatchStatus = $state(false);

  // Time tracking
  timeProjects = $state([]);
  timeWorklogs = $state([]);
  timeWorklogsLoading = $state(false);
  // Cache the optional child-item rollup for the current item.
  includeChildItems = $state(false);
  timeRollup = $state(null);
  timeRollupLoading = $state(false);

  // Diagrams & Actions
  diagrams = $state([]);
  loadingDiagrams = $state(false);
  diagramsLoaded = $state(false);
  manualActions = $state([]);

  // Modals
  showDeleteDialog = $state(false);
  showLinkModal = $state(false);
  // Callers may preselect the link type before opening this modal.
  linkModalPreselectTypeId = $state(null);
  showTestCaseModal = $state(false);
  selectedTestCaseId = $state(null);
  // Numeric workspace id for the selected test case. Links can cross
  // workspaces, so this may differ from the item's workspace.
  selectedTestCaseWorkspaceId = $state(null);
  showTimeLogModal = $state(false);
  editingWorklog = $state(null);

  // Animation state
  transitioning = $state(false);

  // Dropdown items (computed from item state)
  dropdownItems = $state([]);

  // === Derived Values (getters) ===

  get statusOptions() {
    if (this.availableStatusTransitions.length > 0) {
      return this.availableStatusTransitions.map((transition) => ({
        id: transition.id,
        value: transition.value,
        label: transition.name,
        display_name: this.statuses.find((status) => status.id === transition.id)?.display_name,
        builtin_key: transition.builtin_key,
        categoryColor: transition.category_color || null,
        // Screen summary the transition modal opens before moving (WI-1835).
        screen: transition.screen || null,
      }));
    }
    return this.loadingStatusTransitions ? [{ value: '', label: 'Loading...' }] : [];
  }

  get filteredLinkTypes() {
    return this.linkTypes;
  }

  // === Data Loading Methods ===

  /**
   * Identity of a loadItem request: the workspace key plus the workspace item
   * number for key routes, otherwise the global item id. Item numbers repeat
   * across workspaces, so the number alone cannot identify a key-addressed
   * request.
   */
  #identifyRequest(itemId, lookupWorkspaceKey, lookupItemNumber) {
    return lookupWorkspaceKey
      ? `key:${String(lookupWorkspaceKey).toUpperCase()}\u0000${String(lookupItemNumber)}`
      : `id:${String(itemId)}`;
  }

  /**
   * Whether a request targets the item already on screen, i.e. a same-item
   * refresh rather than a switch to a different item. Key-addressed requests
   * cannot be compared by global id, so they match on workspace key + number.
   */
  #requestTargetsDisplayedItem(
    displayedItem,
    requestIdentity,
    itemId,
    lookupWorkspaceKey,
    lookupItemNumber
  ) {
    if (displayedItem == null) return false;
    if (requestIdentity === this.#requestIdentity) return true;
    if (!lookupWorkspaceKey) {
      return displayedItem.id != null && String(displayedItem.id) === String(itemId);
    }
    return (
      displayedItem.workspace_key != null &&
      String(displayedItem.workspace_key).toUpperCase() ===
        String(lookupWorkspaceKey).toUpperCase() &&
      String(displayedItem.workspace_item_number) === String(lookupItemNumber)
    );
  }

  /**
   * Resolve the key lookup of a request: the workspace key plus the workspace
   * item number for key routes, or nulls for global-id routes.
   */
  #resolveLookup(workspaceId, itemId, options = {}) {
    const lookupWorkspaceKey =
      options.workspaceKey || (workspaceId && !isNumericID(workspaceId) ? workspaceId : null);
    return {
      lookupWorkspaceKey,
      lookupItemNumber: options.itemNumber || (lookupWorkspaceKey ? itemId : null),
    };
  }

  /**
   * Claim the identity a detail view is about to request, before its first
   * render.
   *
   * The shared store outlives the views that use it, so a freshly mounted
   * detail can find the previously opened item still installed. Clearing it
   * here — synchronously, before any child renders — keeps that item's panels
   * from mounting and issuing their reads against the outgoing ID. A claim for
   * the item already on screen is a no-op, so reopening the same item keeps
   * its stale-while-revalidate path.
   */
  claimRequest(workspaceId, itemId, options = {}) {
    const { lookupWorkspaceKey, lookupItemNumber } = this.#resolveLookup(
      workspaceId,
      itemId,
      options
    );
    const requestIdentity = this.#identifyRequest(itemId, lookupWorkspaceKey, lookupItemNumber);
    if (
      this.#requestTargetsDisplayedItem(
        this.item,
        requestIdentity,
        itemId,
        lookupWorkspaceKey,
        lookupItemNumber
      )
    ) {
      return;
    }

    this.#requestIdentity = requestIdentity;
    // Invalidate whatever the outgoing view was still loading so it cannot
    // install its item between this claim and the destination's load.
    this.#loadToken += 1;
    this.#loadController?.abort();
    this.#loadController = null;
    this.#refreshToken += 1;
    this.#refreshController?.abort();
    this.#refreshController = null;
    this.#refreshInFlight = false;
    this.#refreshPending = false;
    this.item = null;
    this.itemId = itemId;
    this.error = null;
    this.notFound = false;
    this.loading = true;
    this.loadingLinks = true;
    this.loadingStatusTransitions = true;
    this.loadingWatchStatus = true;
    this.loadingChildItems = true;
  }

  /**
   * Load all item data and related data.
   *
   * Stale-while-revalidate applies to the item already on screen: a same-item
   * refresh keeps the rendered state and overwrites it only as new data
   * arrives, so a background reconcile doesn't flash a skeleton or remount
   * panels. Opening a different item drops the predecessor synchronously and
   * starts from the normal first-load placeholders; otherwise its panels would
   * mount and fetch against the outgoing ID while the destination summary is
   * pending. Rapid clicks are made race-safe by a monotonic load token;
   * superseded results are discarded.
   */
  async loadItem(workspaceId, itemId, options = {}) {
    this.#loadController?.abort();
    this.#refreshController?.abort();
    this.#linksController?.abort();
    this.#worklogsController?.abort();
    this.#diagramsController?.abort();
    const controller = new AbortController();
    this.#loadController = controller;
    this.#refreshController = null;
    this.#refreshToken += 1;
    this.#refreshInFlight = false;
    this.#refreshPending = false;
    const requestOptions = { signal: controller.signal };
    const token = ++this.#loadToken;

    let effectiveWorkspaceId = workspaceId;
    let effectiveItemId = itemId;
    const { lookupWorkspaceKey, lookupItemNumber } = this.#resolveLookup(
      workspaceId,
      itemId,
      options
    );

    const requestIdentity = this.#identifyRequest(
      effectiveItemId,
      lookupWorkspaceKey,
      lookupItemNumber
    );
    const isSwitch = this.#requestTargetsDisplayedItem(
      this.item,
      requestIdentity,
      effectiveItemId,
      lookupWorkspaceKey,
      lookupItemNumber
    );
    this.#requestIdentity = requestIdentity;
    if (!isSwitch) {
      // The rendered item belongs to a different ID. Drop it together with the
      // placeholders below so no panel mounts or loads against the previous
      // item while the destination summary is pending.
      this.item = null;
    }

    this.itemId = effectiveItemId;
    this.timeWorklogs = [];
    this.timeWorklogsLoading = false;
    this.#worklogsLoadedItemId = null;
    this.#worklogsPromise = null;
    this.#worklogsPromiseItemId = null;
    this.diagrams = [];
    this.loadingDiagrams = false;
    this.diagramsLoaded = false;
    this.#diagramsPromise = null;
    this.#diagramsPromiseItemId = null;
    this.#diagramsLoadedItemId = null;
    this.error = null;
    this.notFound = false;
    // Only the first load flashes placeholders. A background reconcile of the
    // item already on screen keeps its loaded sections in place; flipping
    // these flags replaces the linked/child lists with a loading message and
    // makes every field save flicker.
    if (!isSwitch) {
      this.loading = true;
      this.loadingLinks = true;
      this.loadingStatusTransitions = true;
      this.loadingWatchStatus = true;
      this.loadingChildItems = true;
    }

    try {
      // Do not activate a different scope (e.g. a global board) just because
      // the item lives in a workspace; the reference snapshot below handles it.
      const activeScope = workspaceDataStore.initialized
        ? Number(workspaceDataStore.workspaceId)
        : null;
      let workspaceInitPromise =
        isNumericID(effectiveWorkspaceId) &&
        (activeScope === null || activeScope === Number(effectiveWorkspaceId))
          ? workspaceDataStore.initialize(effectiveWorkspaceId)
          : null;
      const summary = lookupWorkspaceKey
        ? await items.getDetailSummaryByKey(lookupWorkspaceKey, lookupItemNumber, requestOptions)
        : await items.getDetailSummary(effectiveItemId, requestOptions);
      if (token !== this.#loadToken) return LOAD_SUPERSEDED;

      const itemData = summary?.item;
      if (!itemData) throw new Error('Item detail summary did not include an item');
      effectiveItemId = itemData.id;
      effectiveWorkspaceId = itemData.workspace_id;
      this.itemId = effectiveItemId;
      // A background reconcile of the same item (SSE `changed`) must not tear
      // down the editing UI: keep the resolved screen fields and merge the
      // incoming snapshot over the active local edits instead of replacing it.
      // A different item, workspace, or item type still gets a full reset.
      const previousItem = this.item;
      const sameItem =
        previousItem != null &&
        String(previousItem.id) === String(itemData.id) &&
        previousItem.workspace_id === itemData.workspace_id &&
        previousItem.item_type_id === itemData.item_type_id;
      if (!sameItem) {
        // Screen field state must never outlive the item that produced it: clear
        // it synchronously with the item assignment; #hydrateScreenFields refills
        // it from the summary or the workspace cache.
        this.workspaceScreenFields = [];
        this.workspaceScreenSystemFields = [];
        this.descriptionHint = '';
        this.editableScreenFieldIds = null;
        this.editableScreenSystemFields = null;
      }
      this.item = sameItem
        ? this.#mergeItemPreservingActiveEdits(previousItem, itemData)
        : itemData;
      if (this.item.assignee_id === undefined) {
        this.item.assignee_id = null;
      }

      // Use provided/resolved workspaceId or derive from item
      const wsId = effectiveWorkspaceId || itemData.workspace_id;
      this.workspaceId = wsId;

      // Activate the item's workspace only when no other scope is active. A
      // global board must keep its own references; the snapshot below is
      // fetched without clobbering it.
      const currentScope = workspaceDataStore.initialized
        ? Number(workspaceDataStore.workspaceId)
        : null;
      if (currentScope === null || currentScope === Number(wsId)) {
        workspaceInitPromise ??= workspaceDataStore.initialize(wsId);
        await workspaceInitPromise;
        if (token !== this.#loadToken) return LOAD_SUPERSEDED;
      }

      // One aggregate bootstrap request instead of six independent domain
      // reads when the shared store serves a different scope. A fresh
      // snapshot needs no recovery request.
      const references = await workspaceDataStore.getReferenceSnapshot(wsId);
      if (token !== this.#loadToken) return LOAD_SUPERSEDED;
      this.workspace = references?.workspace ?? null;
      this.customFieldDefinitions = references?.custom_field_definitions ?? [];
      this.milestones = filterMilestonesByWorkspace(references?.milestones ?? [], this.workspace);
      this.iterations = references?.iterations ?? [];
      this.timeProjects = references?.projects ?? [];
      this.itemTypes = references?.item_types ?? [];
      this.statuses = references?.statuses ?? [];
      // The loaded-scope priorities are only a valid fallback for the active
      // scope. A null snapshot for a foreign item must not borrow them.
      const referencesInActiveScope =
        workspaceDataStore.initialized && Number(workspaceDataStore.workspaceId) === Number(wsId);
      const fallbackPriorities = referencesInActiveScope
        ? (workspaceDataStore.priorities ?? [])
        : [];
      this.priorities = [
        ...(summary.priorities?.length
          ? summary.priorities
          : (references?.priorities ?? fallbackPriorities)),
      ].sort((a, b) => a.sort_order - b.sort_order);

      this.requestTypeFields = summary.request_type_fields || [];
      this.linkTypes = summary.link_types || [];
      this.#applyLinks(summary.links);
      this.availableStatusTransitions = summary.transitions?.available_transitions || [];
      this.pendingApproval = summary.transitions?.pending_approval || null;
      this.isWatching = summary.watching || false;
      this.watcherCount = summary.watcher_count || 0;
      this.watchers = null;
      this.mergedIntoItemId = summary.merged_into_item_id || null;
      const nextChildItems = summary.children || [];
      // Replacing the array on every reconcile re-runs the child list's
      // drag-and-drop setup; keep the reference when nothing display-relevant
      // changed.
      if (!childItemListsMatch(this.childItems, nextChildItems)) {
        this.childItems = nextChildItems;
      }
      this.currentItemType = summary.current_item_type || null;
      this.currentHierarchyLevel = summary.current_hierarchy_level || null;
      this.availableSubIssueTypes = summary.available_sub_issue_types || [];
      this.manualActions = summary.manual_actions || [];

      const fieldConfigPromise = sameItem
        ? Promise.resolve()
        : this.#hydrateScreenFields(summary.screen_context, itemData.item_type_id ?? null, token);

      this.storyPointsRollup = summary.story_points_rollup || null;

      this.parentHierarchy = (summary.ancestors || []).map((ancestor) => {
        const itemType = this.itemTypes.find((type) => type.id === ancestor.item_type_id);
        return itemType ? { ...ancestor, itemType } : ancestor;
      });

      // Heavy optional panels such as diagrams, worklogs, history, SCM detail,
      // and agent logs remain deferred behind their existing loaders.
      if (sameItem) {
        this.#syncInactiveEditingFromItem();
      } else {
        this.#syncEditingFromItem();
      }
      await fieldConfigPromise;
      // Screen-field hydration can outlive this request; a newer load that
      // started meanwhile owns the store now.
      if (token !== this.#loadToken) return LOAD_SUPERSEDED;
      return { status: 'success', item: this.item };
    } catch (err) {
      if (token !== this.#loadToken || isAbortError(err)) return LOAD_SUPERSEDED;
      console.error('Failed to load item or workspace:', err);
      this.error = err.message || 'Failed to load data';
      this.item = null;
      return { status: 'error', error: this.error };
    } finally {
      if (token === this.#loadToken) {
        if (this.#loadController === controller) this.#loadController = null;
        this.loading = false;
        this.loadingLinks = false;
        this.loadingStatusTransitions = false;
        this.loadingWatchStatus = false;
        this.loadingChildItems = false;
        this.transitioning = false;
        this.#runPendingRefresh();
      }
    }
  }

  // Refresh the item without overwriting fields being edited locally.
  async refreshCurrentItem() {
    if (!this.itemId) return;
    if (this.loading || this.saving || this.#refreshInFlight) {
      this.#refreshPending = true;
      return;
    }

    const itemId = this.itemId;
    const controller = new AbortController();
    const token = ++this.#refreshToken;
    this.#refreshController = controller;
    this.#refreshInFlight = true;

    try {
      // An SSE refresh must not share a pre-mutation GET that happens to still
      // be in flight. Otherwise the event can be consumed while the UI is
      // reconciled with the response captured before that mutation.
      const nextItem = await items.get(itemId, {
        cache: 'no-store',
        signal: controller.signal,
      });
      if (token !== this.#refreshToken || String(itemId) !== String(this.itemId)) return;
      if (!nextItem || String(nextItem.id) !== String(itemId)) return;

      const previousStatusID = this.item?.status_id;
      const previousItemTypeID = this.item?.item_type_id;
      const previousParentID = this.item?.parent_id;

      this.item = this.#mergeItemPreservingActiveEdits(this.item, nextItem);
      this.#syncInactiveEditingFromItem();

      if (previousStatusID !== this.item.status_id) {
        await this.#loadAvailableStatusTransitions();
        if (token !== this.#refreshToken) return;
      }
      if (previousItemTypeID !== this.item.item_type_id) {
        await this.#loadItemTypeData();
        if (token !== this.#refreshToken) return;
        await this.#hydrateScreenFields(null, this.item.item_type_id ?? null, this.#loadToken);
        if (token !== this.#refreshToken) return;
      }
      if (previousParentID !== this.item.parent_id) {
        if (this.item.parent_id) {
          await this.#loadParentHierarchy();
        } else {
          this.parentHierarchy = [];
        }
      }
    } catch (err) {
      if (token !== this.#refreshToken || isAbortError(err)) return;
      // A deleted item must close rather than remain stale.
      if (err?.status === 404) {
        this.markDeleted();
        return;
      }
      console.warn('Failed to refresh item detail:', err);
      // Let callers that own freshness (SSE handlers) observe the failure and
      // resume the polling fallback instead of leaving the view stale.
      throw err;
    } finally {
      if (token === this.#refreshToken) {
        if (this.#refreshController === controller) this.#refreshController = null;
        this.#refreshInFlight = false;
        this.#runPendingRefresh();
      }
    }
  }

  #runPendingRefresh() {
    if (!this.#refreshPending || this.loading || this.saving || this.#refreshInFlight) return;
    this.#refreshPending = false;
    const token = this.#loadToken;
    queueMicrotask(() => {
      if (token !== this.#loadToken) return;
      this.refreshCurrentItem().catch(() => {
        // refreshCurrentItem already logged the failure.
      });
    });
  }

  markDeleted() {
    // Tear down the rendered detail immediately so lazy panels abort their own
    // requests before the deleted resource starts returning 404s.
    this.#loadToken += 1;
    this.#refreshToken += 1;
    this.#loadController?.abort();
    this.#refreshController?.abort();
    this.#linksController?.abort();
    this.#worklogsController?.abort();
    this.#diagramsController?.abort();
    this.item = null;
    this.#refreshController = null;
    this.#refreshInFlight = false;
    this.#refreshPending = false;
    this.notFound = true;
  }

  // Single-flight per-item worklog loading prevents duplicate tab requests.
  async loadWorklogs({ force = false } = {}) {
    if (!this.itemId) return;
    const itemId = this.itemId;
    if (!force && this.#worklogsLoadedItemId === itemId) return this.timeWorklogs;
    if (!force && this.#worklogsPromise && this.#worklogsPromiseItemId === itemId) {
      return this.#worklogsPromise;
    }

    this.#worklogsController?.abort();
    const controller = new AbortController();
    this.#worklogsController = controller;
    this.#worklogsPromiseItemId = itemId;
    this.timeWorklogsLoading = true;

    const promise = time.worklogs
      .getByItem(itemId, { signal: controller.signal })
      .then((worklogs) => {
        if (
          this.#worklogsController === controller &&
          !controller.signal.aborted &&
          this.itemId === itemId
        ) {
          this.timeWorklogs = worklogs || [];
          this.#worklogsLoadedItemId = itemId;
        }
        return this.timeWorklogs;
      })
      .catch((err) => {
        if (isAbortError(err)) return this.timeWorklogs;
        console.error('Failed to load worklogs:', err);
        return this.timeWorklogs;
      })
      .finally(() => {
        if (this.#worklogsController === controller) {
          this.#worklogsController = null;
          this.#worklogsPromise = null;
          this.#worklogsPromiseItemId = null;
          this.timeWorklogsLoading = false;
        }
      });
    this.#worklogsPromise = promise;
    return promise;
  }

  /** Reload worklogs after a timer or manual time-entry mutation. */
  async reloadWorklogs() {
    const token = this.#loadToken;
    await this.loadWorklogs({ force: true });
    if (token !== this.#loadToken) return;
    if (this.includeChildItems) this.loadTimeRollup({ force: true });
  }

  // Fetch and cache the current item's descendant time rollup.
  async loadTimeRollup({ force = false } = {}) {
    const token = this.#loadToken;
    if (!this.itemId) return;
    if (this.timeRollup && !force) return;
    this.timeRollupLoading = true;
    try {
      const rollup = await items.getTimeRollup(this.itemId);
      if (token !== this.#loadToken) return;
      this.timeRollup = rollup;
    } catch (err) {
      if (token !== this.#loadToken) return;
      console.error('Failed to load time rollup:', err);
      this.timeRollup = null;
    } finally {
      if (token === this.#loadToken) this.timeRollupLoading = false;
    }
  }

  async loadChildItems(requestOptions = {}) {
    const token = this.#loadToken;
    if (!this.itemId) return;
    try {
      this.loadingChildItems = true;
      const response = await items.getChildren(this.itemId, requestOptions);
      if (token !== this.#loadToken) return;
      let nextChildItems = [];
      if (Array.isArray(response)) {
        nextChildItems = response;
      } else if (response?.items) {
        nextChildItems = response.items;
      } else if (response?.data) {
        nextChildItems = response.data;
      }

      if (!childItemListsMatch(this.childItems, nextChildItems)) {
        this.childItems = nextChildItems;
      }
    } catch (err) {
      if (token !== this.#loadToken) return;
      if (isAbortError(err)) return;
      console.error('Failed to load child items:', err);
      this.childItems = [];
    } finally {
      if (token === this.#loadToken && !requestOptions.signal?.aborted)
        this.loadingChildItems = false;
    }
  }

  // Link mutations and SSE link events refresh only links, not the full view.
  async loadLinks() {
    if (!this.itemId) return;
    this.#linksController?.abort();
    const controller = new AbortController();
    this.#linksController = controller;
    const itemId = this.itemId;
    try {
      this.loadingLinks = true;
      const links = await linksApi.getForItem('items', itemId, {
        signal: controller.signal,
      });
      if (
        this.#linksController !== controller ||
        controller.signal.aborted ||
        this.itemId !== itemId
      )
        return;
      this.#applyLinks(links);
    } catch (err) {
      if (isAbortError(err)) return;
      console.error('Failed to load item links:', err);
    } finally {
      if (this.#linksController === controller) {
        this.#linksController = null;
        this.loadingLinks = false;
      }
    }
  }

  async loadDiagrams({ force = false } = {}) {
    const itemId = this.item?.id;
    if (!itemId) return [];
    if (!force && this.#diagramsLoadedItemId === itemId) return this.diagrams;
    if (!force && this.#diagramsPromise && this.#diagramsPromiseItemId === itemId) {
      return this.#diagramsPromise;
    }

    this.#diagramsController?.abort();
    const controller = new AbortController();
    this.#diagramsController = controller;
    this.#diagramsPromiseItemId = itemId;
    this.loadingDiagrams = true;

    const promise = getDiagrams(itemId, { signal: controller.signal })
      .then((diagrams) => {
        if (
          this.#diagramsController === controller &&
          !controller.signal.aborted &&
          this.item?.id === itemId
        ) {
          this.diagrams = diagrams || [];
          this.diagramsLoaded = true;
          this.#diagramsLoadedItemId = itemId;
        }
        return this.diagrams;
      })
      .catch((err) => {
        if (isAbortError(err) || controller.signal.aborted || this.item?.id !== itemId) {
          return this.diagrams;
        }
        if (err?.status === 404) {
          this.markDeleted();
          return this.diagrams;
        }
        console.error('Failed to load diagrams:', err);
        if (this.item?.id === itemId) this.diagrams = [];
        return this.diagrams;
      })
      .finally(() => {
        if (this.#diagramsController === controller) {
          this.#diagramsController = null;
          this.#diagramsPromise = null;
          this.#diagramsPromiseItemId = null;
          this.loadingDiagrams = false;
        }
      });

    this.#diagramsPromise = promise;
    return promise;
  }

  // === Private Data Loading Methods ===

  #applyLinks(linksData) {
    const links = [];
    if (linksData?.outgoing) links.push(...linksData.outgoing);
    if (linksData?.incoming) links.push(...linksData.incoming);
    this.itemLinks = links;
  }

  async #loadAvailableStatusTransitions(requestOptions = {}) {
    const token = this.#loadToken;
    if (!this.item?.id) return;
    const itemId = this.item.id;
    try {
      this.loadingStatusTransitions = true;
      const result = await items.getAvailableStatusTransitions(itemId, requestOptions);
      if (token !== this.#loadToken || this.item?.id !== itemId) return;
      this.availableStatusTransitions = result.available_transitions || [];
      this.pendingApproval = result.pending_approval || null;
    } catch (err) {
      if (token !== this.#loadToken) return;
      if (isAbortError(err)) return;
      console.error('Failed to load status transitions:', err);
      this.availableStatusTransitions = [];
      this.pendingApproval = null;
    } finally {
      if (
        token === this.#loadToken &&
        !requestOptions.signal?.aborted &&
        this.item?.id === itemId
      ) {
        this.loadingStatusTransitions = false;
      }
    }
  }

  async refreshAvailableTransitions() {
    await this.#loadAvailableStatusTransitions();
  }

  async #loadParentHierarchy(requestOptions = {}) {
    const token = this.#loadToken;
    try {
      const ancestors = await items.getAncestors(this.item.id, requestOptions);
      if (token !== this.#loadToken) return;
      try {
        // The type list came with the workspace reference snapshot.
        this.parentHierarchy = ancestors.map((ancestor) => {
          if (ancestor.item_type_id) {
            const itemType = this.itemTypes.find((type) => type.id === ancestor.item_type_id);
            return { ...ancestor, itemType };
          }
          return ancestor;
        });
      } catch (err) {
        if (isAbortError(err)) throw err;
        console.warn('Failed to load item types for parent hierarchy:', err);
        this.parentHierarchy = ancestors;
      }
    } catch (err) {
      if (token !== this.#loadToken) return;
      if (isAbortError(err)) return;
      console.error('Failed to load ancestors:', err);
      this.parentHierarchy = [];
    }
  }

  async #loadItemTypeData(requestOptions = {}) {
    const token = this.#loadToken;
    try {
      // The type list already came with the workspace reference snapshot; only
      // the hierarchy-level catalog needs its own read here.
      const hierarchyLevels = await hierarchyLevelsApi.getAll({}, requestOptions);
      if (token !== this.#loadToken) return;

      if (this.item.item_type_id) {
        this.currentItemType = this.itemTypes.find((type) => type.id === this.item.item_type_id);
        if (this.currentItemType) {
          this.currentHierarchyLevel = hierarchyLevels.find(
            (level) => level.level === this.currentItemType.hierarchy_level
          );
        }
      }

      // Find available child types, including the level-independent generic
      // sub-task sentinel beneath every regular hierarchy item.
      if (this.currentItemType) {
        this.availableSubIssueTypes = childItemTypesForParent(this.itemTypes, this.currentItemType);
      } else {
        this.availableSubIssueTypes = [];
      }
    } catch (err) {
      if (token !== this.#loadToken) return;
      if (isAbortError(err)) return;
      console.error('Failed to load item type data:', err);
      this.currentItemType = null;
      this.currentHierarchyLevel = null;
      this.availableSubIssueTypes = [];
    }
  }

  /**
   * Resolve and apply the screen field configuration for the current item.
   *
   * Screen field state must never outlive the item that produced it, so the
   * state is cleared synchronously here and hydrated either from the detail
   * summary's screen context (same response as the item) or, when that section
   * is unavailable, from the workspace-scoped effective-config cache.
   *
   * `loadToken` guards against applying a superseded load's resolution.
   */
  async #hydrateScreenFields(screenContext, itemTypeId, loadToken) {
    this.workspaceScreenFields = [];
    this.workspaceScreenSystemFields = [];
    this.editableScreenFieldIds = null;
    this.editableScreenSystemFields = null;
    this.descriptionHint = '';

    let fieldConfig = null;
    if (screenContext?.edit) {
      fieldConfig = buildDetailScreenFieldConfig(screenContext.edit, screenContext.view);
    } else {
      try {
        const config = await workspaceDataStore.screenConfig(itemTypeId ?? null);
        if (config?.edit_screen) {
          fieldConfig = buildDetailScreenFieldConfig(config.edit_screen, config.view_screen);
        }
      } catch (err) {
        console.error('Failed to resolve effective screen configuration:', err);
      }
    }

    if (!fieldConfig || loadToken !== this.#loadToken) return;
    this.workspaceScreenFields = fieldConfig.visibleCustomFields;
    this.workspaceScreenSystemFields = fieldConfig.visibleSystemFields;
    this.editableScreenFieldIds = fieldConfig.editableCustomFieldIds;
    this.editableScreenSystemFields = fieldConfig.editableSystemFields;
    this.descriptionHint = fieldConfig.descriptionHint || '';
  }

  // === Editing Methods ===

  /**
   * Open an editor. Custom fields record whether the sidebar or the main
   * column owns the editor so each region can end its own edits.
   *
   * @param {string} field
   * @param {{ owner?: 'sidebar' | 'main' }} [options]
   */
  startEditing(field, { owner = 'main' } = {}) {
    if (field.startsWith('custom_field_')) {
      // Only one sidebar-style picker is open at a time; starting a custom
      // field edit closes the assignee picker as before.
      this.cancelEditing('assignee');
      const fieldId = field.replace('custom_field_', '');
      this.editing.customFields.owners[fieldId] = owner;
      const currentValue = this.item.custom_field_values?.[fieldId];
      this.editing.customFields.values[fieldId] =
        currentValue !== null && currentValue !== undefined ? currentValue : '';
      // Trigger reactivity
      this.editing = { ...this.editing };
    } else {
      // Sync value from item before activating edit mode
      this.#syncFieldFromItem(field);
      this.editing[field].active = true;
      // Trigger reactivity
      this.editing = { ...this.editing };
    }
  }

  /**
   * End custom field edits owned by the sidebar, which closes them whenever
   * another field starts editing. Main-column fields keep their editor (and
   * unsaved draft) until their own Save/Cancel, like the description.
   */
  cancelSidebarCustomFieldEditing() {
    const owners = this.editing.customFields.owners || {};
    const sidebarFieldIds = Object.keys(owners).filter((fieldId) => owners[fieldId] === 'sidebar');
    if (sidebarFieldIds.length === 0) return;
    for (const fieldId of sidebarFieldIds) {
      delete this.editing.customFields.values[fieldId];
      delete owners[fieldId];
    }
    this.editing = { ...this.editing };
  }

  /** Stage a custom-field draft without committing it. */
  setCustomFieldDraft(fieldId, value) {
    this.editing.customFields.values[fieldId] = value;
  }

  cancelEditing(field) {
    if (field.startsWith('custom_field_')) {
      const fieldId = field.replace('custom_field_', '');
      delete this.editing.customFields.values[fieldId];
      delete this.editing.customFields.owners[fieldId];
      this.editing = { ...this.editing };
    } else if (this.editing[field]) {
      this.editing[field].active = false;
      this.#syncFieldFromItem(field);
      // Trigger reactivity
      this.editing = { ...this.editing };
    }
  }

  async saveField(
    field,
    directValue = null,
    assigneeName = null,
    iterationName = null,
    teamName = null,
    transitionFields = null
  ) {
    if (!this.item) return;
    const token = this.#loadToken;
    const itemId = this.item.id;
    if (
      !this.#saveOwner ||
      this.#saveOwner.token !== token ||
      this.#saveOwner.store.item?.id !== this.item.id
    ) {
      const store = new ItemDetailStore();
      store.item = structuredClone($state.snapshot(this.item));
      store.availableStatusTransitions = this.availableStatusTransitions;
      store.pendingApproval = this.pendingApproval;
      this.#saveOwner = { token, store };
    }
    const owner = this.#saveOwner;
    const store = owner.store;
    if (!store.saving) store.item = structuredClone($state.snapshot(this.item));
    store.editing = structuredClone($state.snapshot(this.editing));
    store.milestones = structuredClone($state.snapshot(this.milestones));
    store.customFieldDefinitions = structuredClone($state.snapshot(this.customFieldDefinitions));
    const sync = () => {
      if (this.#saveOwner !== owner || this.#loadToken !== token) return;
      this.item = structuredClone($state.snapshot(store.item));
      this.saving = store.saving;
      this.availableStatusTransitions = store.availableStatusTransitions;
      this.pendingApproval = store.pendingApproval;
    };
    try {
      const pending = store.#saveField(
        field,
        structuredClone($state.snapshot(directValue)),
        assigneeName,
        iterationName,
        teamName,
        structuredClone($state.snapshot(transitionFields))
      );
      sync();
      await pending;
      // A live reconcile can reload the same item while the save is in flight
      // and bump #loadToken. The committed field must still close its editor;
      // only navigating to a different item should leave editing untouched.
      if (this.#saveOwner === owner && String(this.item?.id) === String(itemId)) {
        this.cancelEditing(field);
      }
    } finally {
      sync();
      if (this.#saveOwner === owner && this.#loadToken === token) this.#runPendingRefresh();
    }
  }

  async #saveField(
    field,
    directValue = null,
    assigneeName = null,
    iterationName = null,
    teamName = null,
    transitionFields = null
  ) {
    if (this.saving) {
      // A save is in flight; remember the latest requested value per field
      // and replay it when that save finishes so rapid edits are not lost.
      this.#pendingSaves.set(field, {
        directValue: this.#resolveSaveValue(field, directValue),
        assigneeName,
        iterationName,
        teamName,
        transitionFields,
      });
      return;
    }

    try {
      this.saving = true;
      let updateData = {};

      if (field === 'title') {
        const newTitle = directValue;
        if (newTitle === this.item.title) return;
        updateData.title = newTitle;
      } else if (field === 'description') {
        const newDescription = directValue !== null ? directValue : this.editing.description.value;
        if (newDescription === (this.item.description || '')) {
          this.cancelEditing('description');
          return;
        }
        updateData.description = newDescription;
      } else if (field === 'status_id') {
        const newStatusId = directValue !== null ? directValue : null;
        if (newStatusId === this.item.status_id) {
          this.cancelEditing('status');
          return;
        }
        // Status changes must use the transition endpoint for workflow validation.
        const updatedItem = transitionFields
          ? await items.transition(this.item.id, newStatusId, transitionFields)
          : await items.transition(this.item.id, newStatusId);
        this.item = { ...this.item, ...updatedItem };
        this.cancelEditing('status');
        await this.refreshAvailableTransitions();
        return;
      } else if (field === 'priority_id') {
        const newPriorityId = directValue !== null ? directValue : null;
        if (newPriorityId === this.item.priority_id) {
          this.cancelEditing('priority');
          return;
        }
        updateData.priority_id = newPriorityId;
        this.item = { ...this.item, priority_id: newPriorityId };
      } else if (field === 'due_date') {
        const newDueDate = directValue !== null ? directValue : null;
        if (newDueDate === this.item.due_date) return;
        updateData.due_date = newDueDate;
        this.item = { ...this.item, due_date: newDueDate };
      } else if (field === 'start_date') {
        const newStartDate = directValue !== null ? directValue : null;
        if (newStartDate === this.item.start_date) return;
        updateData.start_date = newStartDate;
        this.item = { ...this.item, start_date: newStartDate };
      } else if (field === 'end_date') {
        const newEndDate = directValue !== null ? directValue : null;
        if (newEndDate === this.item.end_date) return;
        updateData.end_date = newEndDate;
        this.item = { ...this.item, end_date: newEndDate };
      } else if (field === 'milestone') {
        // value is now an array of milestone IDs (multi-milestone). Treat
        // missing/non-array as empty set.
        const newIds = Array.isArray(directValue) ? [...directValue].sort((a, b) => a - b) : [];
        const currentIds = (this.item.milestones || []).map((m) => m.id).sort((a, b) => a - b);
        const sameSet =
          newIds.length === currentIds.length && newIds.every((id, i) => id === currentIds[i]);
        if (sameSet) {
          this.cancelEditing('milestone');
          return;
        }
        updateData.milestone_ids = newIds;
        // Optimistic local update: rebuild milestones array from the picker's
        // current cache so the UI reflects the new selection immediately.
        const nextMilestones = newIds
          .map((id) => this.milestones.find((m) => m.id === id))
          .filter(Boolean);
        this.item = { ...this.item, milestones: nextMilestones };
      } else if (field === 'story_points') {
        const newPoints = directValue !== undefined ? directValue : null;
        if (newPoints === (this.item.story_points ?? null)) {
          return;
        }
        updateData.story_points = newPoints;
        this.item = { ...this.item, story_points: newPoints };
      } else if (field === 'estimate_minutes' || field === 'estimate') {
        const newEstimate = directValue !== undefined ? directValue : null;
        if (newEstimate === (this.item.estimate_minutes ?? null)) {
          return;
        }
        updateData.estimate_minutes = newEstimate;
        this.item = { ...this.item, estimate_minutes: newEstimate };
      } else if (field === 'iteration') {
        const newIteration = directValue !== null ? directValue : null;
        if (newIteration === this.item.iteration_id) {
          return;
        }
        updateData.iteration_id = newIteration;
        this.item = {
          ...this.item,
          iteration_id: newIteration,
          iteration_name: iterationName !== undefined ? iterationName : this.item.iteration_name,
        };
      } else if (field === 'project') {
        const newProject = directValue !== null ? directValue : this.editing.project.value;
        if (typeof newProject === 'object' && newProject !== null) {
          updateData.project_id = newProject.project_id;
          updateData.inherit_project = newProject.inherit_project;
          this.item = {
            ...this.item,
            project_id: newProject.project_id,
            inherit_project: newProject.inherit_project,
          };
        } else {
          if (newProject === this.item.project_id) {
            this.cancelEditing('project');
            return;
          }
          updateData.project_id = newProject;
          this.item = { ...this.item, project_id: newProject };
        }
      } else if (field === 'assignee') {
        const newAssignee = directValue !== undefined ? directValue : this.editing.assignee.value;
        if (newAssignee === this.item.assignee_id) {
          this.cancelEditing('assignee');
          return;
        }
        updateData.assignee_id = newAssignee;
        this.item = {
          ...this.item,
          assignee_id: newAssignee,
          assignee_name: assigneeName !== undefined ? assigneeName : this.item.assignee_name,
        };
      } else if (field === 'team') {
        const newTeamId = directValue !== undefined ? directValue : this.editing.team.value;
        if (newTeamId === this.item.team_id) {
          this.cancelEditing('team');
          return;
        }
        updateData.team_id = newTeamId;
        this.item = {
          ...this.item,
          team_id: newTeamId,
          team_name: teamName !== undefined ? teamName : this.item.team_name,
        };
      } else if (field.startsWith('custom_field_')) {
        const fieldId = field.replace('custom_field_', '');
        let newValue =
          directValue !== null ? directValue : this.editing.customFields.values[fieldId];
        const currentValue = this.item.custom_field_values?.[fieldId] || '';

        // Convert number fields
        const fieldDef = this.customFieldDefinitions.find((f) => f.id === parseInt(fieldId, 10));
        if (
          fieldDef?.field_type === 'number' &&
          newValue !== null &&
          newValue !== undefined &&
          newValue !== ''
        ) {
          newValue = parseFloat(newValue);
          if (Number.isNaN(newValue)) {
            newValue =
              directValue !== null ? directValue : this.editing.customFields.values[fieldId];
          }
        }

        if (newValue === currentValue) {
          this.cancelEditing(field);
          return;
        }

        // Custom fields merge per field server-side; send only the edited field.
        updateData.custom_field_values = {
          [fieldId]: newValue,
        };
      }

      // Update via API
      const updatedItem = await items.update(this.item.id, updateData);
      this.item = { ...this.item, ...updatedItem };

      // Update assignee/iteration names if provided
      if (field === 'assignee' && assigneeName !== null) {
        this.item = { ...this.item, assignee_name: assigneeName };
      }
      if (field === 'iteration' && iterationName !== undefined) {
        this.item = { ...this.item, iteration_name: iterationName };
      }

      this.cancelEditing(field);
    } catch (err) {
      console.error('Failed to update item:', err);
      throw err;
    } finally {
      this.saving = false;
      await this.#drainPendingSaves();
      this.#runPendingRefresh();
    }
  }

  // Resolve an editing-state value into a direct value so a queued save keeps
  // writing the same content after the editor closes.
  #resolveSaveValue(field, directValue) {
    if (directValue === null && (field === 'description' || field === 'project')) {
      return structuredClone($state.snapshot(this.editing[field]?.value));
    }
    if (directValue !== null || !field.startsWith('custom_field_')) {
      return directValue;
    }
    const fieldId = field.replace('custom_field_', '');
    const value = this.editing.customFields.values[fieldId];
    return value !== undefined ? value : null;
  }

  // Replay queued saves sequentially; the nested saveField call re-enters
  // this drain in its own finally, so guard against double processing.
  async #drainPendingSaves() {
    if (this.#drainingPendingSaves) return;
    this.#drainingPendingSaves = true;
    const errors = [];
    try {
      while (this.#pendingSaves.size > 0) {
        const [field, pending] = this.#pendingSaves.entries().next().value;
        this.#pendingSaves.delete(field);
        try {
          await this.#saveField(
            field,
            pending.directValue,
            pending.assigneeName,
            pending.iterationName,
            pending.teamName,
            pending.transitionFields ?? null
          );
        } catch (error) {
          errors.push(error);
        }
      }
    } finally {
      this.#drainingPendingSaves = false;
    }
    if (errors.length > 0) throw new AggregateError(errors, 'Failed to save queued item edits');
  }

  // === Auto-sync editing values when item loads/changes ===

  #syncEditingFromItem() {
    if (!this.item) return;
    // A different item never inherits the previous item's open custom-field
    // editors or drafts. Same-item reconciles use #syncInactiveEditingFromItem.
    this.editing.customFields.owners = {};
    for (const [editKey, itemKey] of Object.entries(FIELD_MAP)) {
      if (editKey === 'milestone') {
        // milestones is an array of objects on the item; the editing value
        // tracks the array of IDs the picker binds to.
        this.editing[editKey].value = (this.item.milestones || []).map((m) => m.id);
        continue;
      }
      this.editing[editKey].value = STRING_FIELDS.has(editKey)
        ? this.item[itemKey] || ''
        : this.item[itemKey];
    }
    this.editing.customFields.values = { ...(this.item.custom_field_values || {}) };
  }

  #syncFieldFromItem(field) {
    if (!this.item) return;
    if (FIELD_MAP[field] && this.editing[field]) {
      if (field === 'milestone') {
        this.editing[field].value = (this.item.milestones || []).map((m) => m.id);
        return;
      }
      this.editing[field].value = this.item[FIELD_MAP[field]];
    }
  }

  #syncInactiveEditingFromItem() {
    if (!this.item) return;
    for (const [editKey, itemKey] of Object.entries(FIELD_MAP)) {
      if (this.editing[editKey]?.active) continue;
      if (editKey === 'milestone') {
        this.editing[editKey].value = (this.item.milestones || []).map((m) => m.id);
        continue;
      }
      this.editing[editKey].value = STRING_FIELDS.has(editKey)
        ? this.item[itemKey] || ''
        : this.item[itemKey];
    }

    const nextCustomValues = { ...(this.item.custom_field_values || {}) };
    for (const fieldId of Object.keys(this.editing.customFields.owners || {})) {
      nextCustomValues[fieldId] = this.editing.customFields.values[fieldId];
    }
    this.editing.customFields.values = nextCustomValues;
    this.editing = { ...this.editing };
  }

  #mergeItemPreservingActiveEdits(current, next) {
    if (!current) return next;
    const merged = { ...current, ...next };

    for (const [editKey, itemKey] of Object.entries(FIELD_MAP)) {
      if (!this.editing[editKey]?.active) continue;

      if (editKey === 'milestone') {
        merged.milestones = current.milestones;
        continue;
      }

      merged[itemKey] = current[itemKey];
      for (const relatedKey of RELATED_ITEM_FIELDS[editKey] || []) {
        if (relatedKey in current) merged[relatedKey] = current[relatedKey];
      }
    }

    const activeCustomFields = Object.keys(this.editing.customFields.owners || {});
    if (activeCustomFields.length > 0) {
      merged.custom_field_values = { ...(next.custom_field_values || {}) };
      for (const fieldId of activeCustomFields) {
        if (current.custom_field_values && fieldId in current.custom_field_values) {
          merged.custom_field_values[fieldId] = current.custom_field_values[fieldId];
        }
      }
    }

    return merged;
  }

  // === Watch Actions ===

  async toggleWatch() {
    const token = this.#loadToken;
    if (!this.item?.id) return;
    const itemId = this.item.id;
    try {
      const status = this.isWatching
        ? await items.removeWatch(itemId)
        : await items.addWatch(itemId);
      if (token !== this.#loadToken || this.item?.id !== itemId) return;
      this.isWatching = status?.watching ?? !this.isWatching;
      if (typeof status?.watcher_count === 'number') this.watcherCount = status.watcher_count;
      if (this.watchers !== null) await this.loadWatchers();
    } catch (err) {
      console.error('Failed to toggle watch:', err);
      throw err;
    }
  }

  async loadWatchers() {
    const token = this.#loadToken;
    if (!this.item?.id) return;
    const itemId = this.item.id;
    const watchers = (await items.listWatchers(itemId)) ?? [];
    if (token === this.#loadToken && this.item?.id === itemId) this.#applyWatchers(watchers);
  }

  async addWatcher(userId) {
    const token = this.#loadToken;
    if (!this.item?.id) return;
    const itemId = this.item.id;
    const watchers = (await items.addWatcher(itemId, userId)) ?? [];
    if (token === this.#loadToken && this.item?.id === itemId) this.#applyWatchers(watchers);
  }

  async removeWatcher(userId) {
    const token = this.#loadToken;
    if (!this.item?.id) return;
    const itemId = this.item.id;
    const watchers = (await items.removeWatcher(itemId, userId)) ?? [];
    if (token === this.#loadToken && this.item?.id === itemId) this.#applyWatchers(watchers);
  }

  // Adding or removing yourself from the watchers section also flips the
  // header watch toggle, so both derive from the same list.
  #applyWatchers(watchers) {
    this.watchers = watchers;
    this.watcherCount = watchers.length;
    const currentUserId = authStore.currentUser?.id;
    if (currentUserId != null) {
      this.isWatching = watchers.some((watcher) => watcher.user_id === currentUserId);
    }
  }

  // === Link Actions ===

  async createLink(linkTypeId, targetId, targetType = 'item') {
    const token = this.#loadToken;
    try {
      await linksApi.create({
        source_type: 'item',
        source_id: parseInt(this.itemId, 10),
        target_type: targetType,
        target_id: parseInt(targetId, 10),
        link_type_id: parseInt(linkTypeId, 10),
      });
      if (token === this.#loadToken) await this.loadLinks();
    } catch (err) {
      console.error('Error creating link:', err);
      throw err;
    }
  }

  async removeLink(linkId) {
    const token = this.#loadToken;
    try {
      await linksApi.delete(linkId);
      if (token === this.#loadToken) await this.loadLinks();
    } catch (err) {
      console.error('Error removing link:', err);
      throw err;
    }
  }

  // === Copy Item ===

  async copyItem() {
    try {
      const copiedItem = await items.copy(this.item.id);
      return copiedItem;
    } catch (err) {
      console.error('Failed to copy item:', err);
      throw err;
    }
  }

  // === Execute Action ===

  async executeAction(actionId) {
    try {
      await actions.execute(this.workspaceId, actionId, this.item.id);
    } catch (err) {
      console.error('Failed to execute action:', err);
      throw err;
    }
  }

  // === Modal Controls ===

  openDeleteDialog() {
    this.showDeleteDialog = true;
  }

  closeDeleteDialog() {
    this.showDeleteDialog = false;
  }

  openLinkModal(preselectLinkTypeId = null) {
    this.linkModalPreselectTypeId = preselectLinkTypeId;
    this.showLinkModal = true;
  }

  closeLinkModal() {
    this.showLinkModal = false;
    this.linkModalPreselectTypeId = null;
  }

  openTestCaseModal(testCaseId, workspaceId = null) {
    this.selectedTestCaseId = testCaseId;
    this.selectedTestCaseWorkspaceId = workspaceId;
    this.showTestCaseModal = true;
  }

  closeTestCaseModal() {
    this.showTestCaseModal = false;
    this.selectedTestCaseId = null;
    this.selectedTestCaseWorkspaceId = null;
  }

  openTimeLogModal(worklog = null) {
    this.editingWorklog = worklog;
    this.showTimeLogModal = true;
  }

  closeTimeLogModal() {
    this.showTimeLogModal = false;
    this.editingWorklog = null;
  }

  // === Get Default Project for Time Logging ===

  getDefaultProjectForTimeLogging() {
    if (this.item?.time_project_id) return this.item.time_project_id;
    if (this.item?.effective_project_id) return this.item.effective_project_id;
    if (this.workspace?.time_project_id) return this.workspace.time_project_id;
    return null;
  }

  // === Reset ===

  reset() {
    this.#loadToken += 1;
    this.#refreshToken += 1;
    this.#refreshPending = false;
    // Pending writes own detached snapshots and keep their original targets.
    this.#saveOwner = null;
    this.#requestIdentity = null;
    this.#loadController?.abort();
    this.#refreshController?.abort();
    this.#linksController?.abort();
    this.#worklogsController?.abort();
    this.#diagramsController?.abort();
    this.#loadController = null;
    this.#refreshController = null;
    this.#refreshInFlight = false;
    this.#linksController = null;
    this.#worklogsController = null;
    this.#worklogsPromise = null;
    this.#worklogsPromiseItemId = null;
    this.#worklogsLoadedItemId = null;
    this.#diagramsController = null;
    this.#diagramsPromise = null;
    this.#diagramsPromiseItemId = null;
    this.#diagramsLoadedItemId = null;
    this.item = null;
    this.itemId = null;
    this.workspaceId = null;
    this.loading = true;
    this.error = null;
    this.saving = false;
    this.notFound = false;
    this.workspace = null;

    this.editing = structuredClone(DEFAULT_EDITING_STATE);

    this.parentHierarchy = [];
    this.childItems = [];
    this.storyPointsRollup = null;
    this.loadingChildItems = false;
    this.milestones = [];
    this.iterations = [];
    this.priorities = [];
    this.statuses = [];
    this.itemTypes = [];
    this.currentItemType = null;
    this.currentHierarchyLevel = null;
    this.availableSubIssueTypes = [];
    this.customFieldDefinitions = [];
    this.workspaceScreenFields = [];
    this.workspaceScreenSystemFields = [];
    this.descriptionHint = '';
    this.requestTypeFields = [];
    this.editableScreenFieldIds = null;
    this.editableScreenSystemFields = null;
    this.availableStatusTransitions = [];
    this.loadingStatusTransitions = false;
    this.pendingApproval = null;
    this.itemLinks = [];
    this.linkTypes = [];
    this.loadingLinks = false;
    this.isWatching = false;
    this.watcherCount = 0;
    this.watchers = null;
    this.loadingWatchStatus = false;
    this.timeProjects = [];
    this.timeWorklogs = [];
    this.timeWorklogsLoading = false;
    this.includeChildItems = false;
    this.timeRollup = null;
    this.timeRollupLoading = false;
    this.diagrams = [];
    this.loadingDiagrams = false;
    this.diagramsLoaded = false;
    this.manualActions = [];
    this.showDeleteDialog = false;
    this.showLinkModal = false;
    this.linkModalPreselectTypeId = null;
    this.showTestCaseModal = false;
    this.selectedTestCaseId = null;
    this.selectedTestCaseWorkspaceId = null;
    this.showTimeLogModal = false;
    this.editingWorklog = null;
    this.transitioning = false;
    this.dropdownItems = [];
  }
}

export const itemDetailStore = new ItemDetailStore();
