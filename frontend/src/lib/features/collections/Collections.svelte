<script>
  import { onMount, onDestroy } from 'svelte';
  import { collections } from '../../api/collections.js';
  import { queryLanguage } from '../../api/queryLanguage.js';
  import { navigate } from '../../router.js';
  import { t } from '../../stores/i18n.svelte.js';
  import { errorToast, surfaceError, warningToast } from '../../stores/toasts.svelte.js';
  import Filter from '@tabler/icons-svelte-runes/icons/filter';
  import Search from '@tabler/icons-svelte-runes/icons/search';
  import Card from '../../components/Card.svelte';
  import Pagination from '../../components/Pagination.svelte';
  import CollectionsSidebar from './CollectionsSidebar.svelte';
  import CollectionsBreadcrumbs from './CollectionsBreadcrumbs.svelte';
  import { applyCollectionPrivacyToggle, buildCollectionAssociationUpdate } from './collectionService.js';
  import QlQueryBar from '../shared/QlQueryBar.svelte';
  import { createWorkItemSearchStore } from '../../stores/searchStore.svelte.js';
  import { filterRowsBlocking, markFilterRowsPending, resolveQlFilterRow } from '../../utils/qlCompletion.js';
  import { createWorkItemSearchHandlers } from '../../composables/useWorkItemSearch.svelte.js';
  import {
    decorateWorkItems,
    createDeleteItemHandler,
    createItemActionsBuilder,
    createSearchPaginationHandlers,
  } from '../../utils/workItemTableHelpers.js';
  import Modal from '../../dialogs/Modal.svelte';
  import WorkspacePicker from '../../pickers/WorkspacePicker.svelte';
  import { collectionCategoriesStore } from '../../stores/collectionCategories.js';
  import { permissionStore, isSystemAdmin } from '../../stores/permissions.svelte.js';
  import { authStore } from '../../stores/auth.svelte.js';
  import { workspaceDataStore } from '../../stores/workspaceDataStore.svelte.js';
  import ColumnSelector from './ColumnSelector.svelte';
  import WorkItemListTable from './WorkItemListTable.svelte';
  import {
    createCollectionReferenceDisplay,
    provideCollectionReferenceDisplay,
  } from './collectionReferenceDisplay.svelte.js';
  import {
    buildListColumnConfiguration,
    DEFAULT_LIST_COLUMNS,
    listColumnsFromConfig,
  } from '../../utils/workItemListColumns.js';
  import DialogFooter from '../../dialogs/DialogFooter.svelte';

  let { collectionId = null } = $props();

  // Each Collections instance owns a fresh search store — no cross-page leakage.
  const store = createWorkItemSearchStore({ allowEmptyQuery: true });
  /** @type {Record<string, any>} */
  let storeState = $state({});
  const unsubscribeStore = store.subscribe((value) => (storeState = value));
  onDestroy(unsubscribeStore);

  // Reactive views into the store
  let workspaces = $derived(storeState.workspaces ?? []);
  let allStatuses = $derived(storeState.allStatuses ?? []);
  let allPriorities = $derived(storeState.allPriorities ?? []);
  let selectedWorkspaces = $derived(storeState.selectedWorkspaces ?? []);
  let selectedStatuses = $derived(storeState.selectedStatuses ?? []);
  let selectedPriorities = $derived(storeState.selectedPriorities ?? []);
  let searchQuery = $derived(storeState.searchQuery ?? '');
  let dynamicFilters = $derived(storeState.dynamicFilters ?? []);
  let rawMode = $derived(storeState.rawMode ?? false);
  let qlQuery = $derived(storeState.qlQuery ?? '');
  let qlError = $derived(storeState.qlError ?? null);
  let workItems = $derived(storeState.workItems ?? []);
  let loadingItems = $derived(storeState.loadingItems ?? false);
  let itemsPagination = $derived(storeState.pagination ?? null);

  // Collection-editor specific state
  let currentCollection = $state(null);
  let loading = $state(true);
  let currentPage = $state(1);
  let itemsPerPage = $state(/** @type {number} */ (50));
  let sidebarCollapsed = $state(false);
  let boardConfig = $state(null);
  let listColumns = $state([...DEFAULT_LIST_COLUMNS]);
  // False until the collection's saved filter rows are installed. Metadata
  // PATCHes must keep the stored predicate until then, so a toggle during
  // hydration cannot write the empty draft editor.
  let filtersHydrated = $state(false);

  let itemTypes = $derived(workspaceDataStore.itemTypes);
  let customFieldDefinitions = $derived(workspaceDataStore.customFieldDefinitions);
  // Result cells read status, category, and priority labels from this one
  // source instead of receiving three lists through the table.
  provideCollectionReferenceDisplay(createCollectionReferenceDisplay(() => storeState));
  let canManageCollection = $derived(
    Boolean(
      currentCollection &&
        authStore.currentUser?.id != null &&
        String(currentCollection.created_by) === String(authStore.currentUser.id),
    ),
  );
  let canConfigureColumns = $derived(canManageCollection);

  // Workspace / sharing modals
  let returnWorkspaceId = $state(null);
  let returnPath = $state(null);
  let slugSaved = $state(false);
  let savingPublicSharing = $state(false);
  let showWorkspaceAssociationModal = $state(false);
  let workspaceAssociationSelection = $state([]);
  let workspaceAssociationError = $state(null);
  let workspaceAssociationSaving = $state(false);

  onMount(async () => {
    await Promise.all([
      store.loadReferenceData(),
      collectionCategoriesStore.init(),
      workspaceDataStore.initializeGlobal(),
    ]);

    const urlParams = new URLSearchParams(window.location.search);
    const hasURLQuery = [
      'raw',
      'ql',
      'workspaces',
      'statuses',
      'priorities',
      'search',
      'dynamicFilters',
    ].some((key) => urlParams.has(key));
    const wsParam = urlParams.get('workspace');
    if (wsParam) returnWorkspaceId = wsParam;

    const loadCollectionId = collectionId || urlParams.get('load');
    if (returnWorkspaceId && loadCollectionId) {
      returnPath = `/workspaces/${returnWorkspaceId}/collections/${loadCollectionId}`;
    } else if (returnWorkspaceId) {
      returnPath = `/workspaces/${returnWorkspaceId}`;
    }

    if (loadCollectionId) {
      await loadCollectionById(loadCollectionId, hasURLQuery);
    } else {
      boardConfig = null;
      listColumns = [...DEFAULT_LIST_COLUMNS];
      await store.restoreFromURL();
      filtersHydrated = true;
      if (storeState.hasFilters) {
        await store.executeSearch({ page: currentPage, limit: itemsPerPage });
      }
    }

    loading = false;
  });

  async function loadCollectionById(id, restoreURLQuery = false) {
    try {
      const collection = await collections.get(id);
      if (!collection) return;
      currentCollection = collection;
      slugSaved = !!(collection.is_public && collection.public_slug);
      await loadBoardConfiguration(collection.id);
      if (restoreURLQuery) {
        await store.restoreFromURL();
      } else {
        await hydrateFromCollection(collection);
      }
      filtersHydrated = true;
      await store.executeSearch({ page: 1, limit: itemsPerPage });

      const url = new URL(window.location.href);
      url.searchParams.delete('load');
      window.history.replaceState({}, '', url);
    } catch (error) {
      console.error('Failed to load collection:', error);
    }
  }

  async function loadBoardConfiguration(id) {
    try {
      const bootstrap = await collections.getBoardConfigurationBootstrap(id);
      const config = bootstrap?.board_configuration ?? null;
      boardConfig = config;
      listColumns = listColumnsFromConfig(config);
    } catch (error) {
      boardConfig = null;
      listColumns = [...DEFAULT_LIST_COLUMNS];
      if (error?.status !== 404) {
        console.error('Failed to load list column configuration:', error);
      }
    }
  }

  async function saveBoardConfiguration(newColumns) {
    if (!currentCollection) return;

    try {
      const configData = buildListColumnConfiguration(boardConfig, newColumns);
      const savedConfig = boardConfig?.id
        ? await collections.updateBoardConfiguration(
            currentCollection.id,
            boardConfig.id,
            configData,
          )
        : await collections.createBoardConfiguration(
            currentCollection.id,
            null,
            configData,
          );
      boardConfig = savedConfig;
      listColumns = listColumnsFromConfig(savedConfig);
    } catch (error) {
      console.error('Failed to save list column configuration:', error);
      errorToast(t('dialogs.alerts.failedToSave', { error: error.message || error }));
    }
  }

  function handleColumnChange({ columns }) {
    void saveBoardConfiguration(columns);
  }

  async function hydrateFromCollection(collection) {
    const storedQl = collection.ql_query || '';
    const filterState = parseFilterState(collection.filter_state);

    if (filterState) {
      const dynamicFields = await resolveSavedDynamicFilters(
        Array.isArray(filterState.dynamicFields) ? filterState.dynamicFields : []
      );
      store.hydrate({
        workspaces: Array.isArray(filterState.workspaces) ? filterState.workspaces : [],
        statuses: Array.isArray(filterState.statuses) ? filterState.statuses : [],
        priorities: Array.isArray(filterState.priorities) ? filterState.priorities : [],
        search: filterState.search || '',
        dynamicFields,
      });
    } else if (storedQl.trim()) {
      // Legacy collection with QL but no persisted builder state. Try to
      // recover into builder fields first (WI-6); tryHydrateFromQl falls back
      // to raw mode internally when the parser would drop clauses, so the
      // user never loses content.
      store.hydrate({});
      await store.tryHydrateFromQl(storedQl);
    } else {
      store.hydrate({});
    }
  }

  // Saved filter_state can carry a completion snapshot from an older catalog.
  // Refresh both the field identity and its operator set before the rows are
  // used for editing or execution. A catalog that is unavailable leaves the
  // rows pending so nothing unvalidated can run.
  async function resolveSavedDynamicFilters(fields) {
    if (!Array.isArray(fields) || fields.length === 0) return [];
    try {
      const catalog = await queryLanguage.getCatalog();
      if (!catalog) return markFilterRowsPending(fields, 'validation_failed');
      return fields.map((row) => resolveQlFilterRow(catalog, row));
    } catch (error) {
      surfaceError(error, { context: 'refreshSavedFilterMetadata', silent: true });
      return markFilterRowsPending(fields, 'validation_failed');
    }
  }

  function parseFilterState(value) {
    if (!value) return null;
    try {
      const parsed = typeof value === 'string' ? JSON.parse(value) : value;
      return parsed && typeof parsed === 'object' ? parsed : null;
    } catch (err) {
      console.warn('Failed to parse filter_state, falling back to raw mode:', err);
      return null;
    }
  }

  function serializeFilterState() {
    return JSON.stringify({
      workspaces: selectedWorkspaces,
      statuses: selectedStatuses,
      priorities: selectedPriorities,
      search: searchQuery,
      dynamicFields: dynamicFilters,
    });
  }

  // ===== Filter event handlers =====

  const {
    handleUpdateWorkspaces,
    handleUpdateStatuses,
    handleUpdatePriorities,
    handleUpdateSearch,
    handleUpdateDynamicFilters,
    handleExecuteQL,
    handleEnterRawMode,
    handleResetToBuilder,
    handleQueryChange,
  } = createWorkItemSearchHandlers(store, {
    getRawMode: () => rawMode,
    getItemsPerPage: () => itemsPerPage,
    onPageReset: () => {
      currentPage = 1;
    },
  });

  // ===== Table data =====

  let tableData = $derived(decorateWorkItems(workItems, workspaces));

  function viewItem(item) {
    navigate(`/workspaces/${item.workspace_id}/items/${item.id}`);
  }

  const deleteItem = createDeleteItemHandler({
    confirmMessage: (item) => t('collections.confirmDeleteItem', { title: item.title }),
    onDeleted: () => store.executeSearch({ page: currentPage, limit: itemsPerPage }),
  });

  const buildItemActions = createItemActionsBuilder({ viewItem, deleteItem });

  const { handlePageChange, handlePageSizeChange } = createSearchPaginationHandlers(store, {
    setPage: (page) => (currentPage = page),
    setItemsPerPage: (size) => (itemsPerPage = size),
  });

  // ===== Public sharing =====

  function buildCollectionUpdate(overrides = {}) {
    // A filter that needs repair (or has not been hydrated yet) must not be
    // written: metadata-only updates keep the stored predicate until the user
    // repairs it explicitly.
    const queryFields =
      hasBlockingFilters || !filtersHydrated
        ? { ql_query: currentCollection.ql_query, filter_state: currentCollection.filter_state }
        : { ql_query: qlQuery, filter_state: rawMode ? null : serializeFilterState() };
    return {
      name: currentCollection.name,
      description: currentCollection.description || null,
      ...queryFields,
      workspace_id: currentCollection.workspace_id ?? null,
      category_id: currentCollection.category_id ?? null,
      is_private: currentCollection.is_private ?? false,
      public_milestone_swimlanes: currentCollection.public_milestone_swimlanes ?? false,
      ...overrides,
    };
  }

  async function handlePrivacyToggle() {
    if (!currentCollection) return;
    const next = !currentCollection.is_private;
    try {
      const updated = await collections.update(
        currentCollection.id,
        buildCollectionUpdate({ is_private: next })
      );
      // Marking a collection private unpublishes its board server-side.
      currentCollection = applyCollectionPrivacyToggle(currentCollection, updated, next);
      slugSaved = Boolean(updated.is_public && updated.public_slug);
    } catch (error) {
      console.error('Failed to update collection privacy:', error);
      errorToast(t('dialogs.alerts.failedToUpdate', { error: error.message || error }));
    }
  }

  async function preparePublicSharing(revision) {
    if (!currentCollection) throw new Error('Collection not found.');
    const queryFields =
      hasBlockingFilters || !filtersHydrated
        ? { ql_query: currentCollection.ql_query, filter_state: currentCollection.filter_state }
        : { ql_query: qlQuery, filter_state: rawMode ? null : serializeFilterState() };
    if (currentCollection.ql_query === queryFields.ql_query) return;
    const collectionId = currentCollection.id;
    const update = queryFields;
    const updated = await collections.update(collectionId, update);
    if (currentCollection?.id === collectionId) {
      currentCollection = { ...currentCollection, ...update, sharing_revision: updated.sharing_revision };
    }
    if (updated.sharing_revision !== revision + 1) {
      throw Object.assign(new Error('Sharing changed while you were editing.'), { status: 409 });
    }
    return { revision: updated.sharing_revision };
  }

  async function handlePublicSharingSave({ isPublic, publicSlug, publicMilestoneSwimlanes, savedSharing = null }) {
    if (!currentCollection) return { ok: false, error: 'Collection not found.' };
    if (savedSharing) {
      currentCollection = { ...currentCollection,
        is_public: savedSharing.enabled && savedSharing.standalone_enabled,
        board_enabled: savedSharing.enabled,
        public_slug: savedSharing.slug,
        public_milestone_swimlanes: savedSharing.milestone_swimlanes,
        sharing_revision: savedSharing.revision,
      };
      slugSaved = Boolean(currentCollection.is_public && currentCollection.public_slug);
      return { ok: true };
    }
    savingPublicSharing = true;
    try {
      const update = buildCollectionUpdate({
        is_public: isPublic,
        public_slug: publicSlug,
        public_milestone_swimlanes: isPublic ? publicMilestoneSwimlanes === true : false,
      });
      await collections.update(currentCollection.id, update);
      currentCollection = {
        ...currentCollection,
        ql_query: update.ql_query,
        filter_state: update.filter_state,
        is_public: isPublic,
        public_slug: publicSlug,
        public_milestone_swimlanes: update.public_milestone_swimlanes,
      };
      slugSaved = Boolean(isPublic && publicSlug);
      return { ok: true };
    } catch (error) {
      console.error('Failed to save public sharing:', error);
      errorToast(error.message || 'Failed to save public sharing settings');
      return { ok: false, error: error.message || 'Failed to save public sharing settings.' };
    } finally {
      savingPublicSharing = false;
    }
  }

  // ===== Save / associate workspace =====

  async function updateCollectionDirectly() {
    if (!currentCollection) return;
    if (!qlQuery.trim()) {
      warningToast(t('collections.noQueryToSave'));
      return;
    }
    try {
      await collections.update(currentCollection.id, buildCollectionUpdate());
      navigate(returnPath || '/collections');
    } catch (error) {
      console.error('Failed to update collection:', error);
      errorToast(t('dialogs.alerts.failedToUpdate', { error: error.message || error }));
    }
  }

  function openAssociateWorkspaceModal() {
    if (!currentCollection) return;
    workspaceAssociationSelection = currentCollection.workspace_id ? [currentCollection.workspace_id] : [];
    workspaceAssociationError = null;
    showWorkspaceAssociationModal = true;
  }

  function closeAssociateWorkspaceModal() {
    showWorkspaceAssociationModal = false;
  }

  async function handleAssociateWorkspaceSave() {
    if (!currentCollection) return;
    workspaceAssociationError = null;
    workspaceAssociationSaving = true;
    const workspaceId =
      workspaceAssociationSelection.length === 1 ? workspaceAssociationSelection[0] : null;
    const clearedCategory = workspaceId != null && currentCollection.category_id != null;

    try {
      // Association is not a publishing operation: omit public-sharing fields so
      // an ordinary owner without public_board.manage can move the collection.
      await collections.update(
        currentCollection.id,
        buildCollectionAssociationUpdate({
          collection: currentCollection,
          workspaceId,
        })
      );
      currentCollection = {
        ...currentCollection,
        workspace_id: workspaceId,
        category_id: workspaceId ? null : currentCollection.category_id,
      };
      showWorkspaceAssociationModal = false;
      if (clearedCategory) {
        warningToast(t('collections.categoryClearedOnAssociation'));
      }
    } catch (error) {
      console.error('Failed to associate workspace:', error);
      workspaceAssociationError = error.message || 'Failed to associate workspace. Please try again.';
    } finally {
      workspaceAssociationSaving = false;
    }
  }

  let trimmedCollectionName = $derived((currentCollection?.name || '').trim());
  let trimmedQlQuery = $derived(qlQuery.trim());
  let hasBlockingFilters = $derived(filterRowsBlocking(dynamicFilters));
  let canSubmitCollection = $derived(
    Boolean(currentCollection && canManageCollection && trimmedCollectionName && trimmedQlQuery)
  );
  // Public-board sharing requires owning the collection (the backend enforces
  // requireOwner without a system-admin exception) plus the global
  // public_board.manage permission or system administration.
  let canManagePublicBoard = $derived(
    Boolean(
      canManageCollection &&
        ($isSystemAdmin ||
          ($permissionStore.userPermissionKeys?.has('public_board.manage') ?? false)),
    )
  );
  let associatedWorkspace = $derived(
    currentCollection?.workspace_id ? workspaces.find((w) => w.id === currentCollection.workspace_id) : null
  );

  $effect(() => {
    if (workspaceAssociationSelection.length > 1) {
      workspaceAssociationSelection = [
        workspaceAssociationSelection[workspaceAssociationSelection.length - 1],
      ];
    }
  });
</script>

<div class="min-h-screen flex" style="background-color: var(--ds-surface);">
  <CollectionsSidebar
    bind:collapsed={sidebarCollapsed}
    {workspaces}
    {allStatuses}
    {allPriorities}
    {selectedWorkspaces}
    {selectedStatuses}
    {selectedPriorities}
    {searchQuery}
    {dynamicFilters}
    {loading}
    disabled={rawMode}
    onupdateworkspaces={handleUpdateWorkspaces}
    onupdatestatuses={handleUpdateStatuses}
    onupdatepriorities={handleUpdatePriorities}
    onupdatesearch={handleUpdateSearch}
    onupdatedynamicfilters={handleUpdateDynamicFilters}
    onexecutesearch={handleExecuteQL}
  />

  <div class="flex-1 p-6 overflow-auto">
    <CollectionsBreadcrumbs
      collection={currentCollection}
      workspace={associatedWorkspace}
      isEditing={!!currentCollection}
      canEdit={canManageCollection}
      canSave={canSubmitCollection}
      categories={$collectionCategoriesStore}
      {returnPath}
      onsave={updateCollectionDirectly}
      onassociateworkspace={openAssociateWorkspaceModal}
      onnamechange={(value) => {
        if (currentCollection) currentCollection.name = value;
      }}
      ondescriptionchange={(value) => {
        if (currentCollection) currentCollection.description = value;
      }}
      oncategorychange={(value) => {
        if (currentCollection) currentCollection = { ...currentCollection, category_id: value };
      }}
      showPublicBoard={canManagePublicBoard}
      isPublic={currentCollection?.is_public || false}
      publicSlug={currentCollection?.public_slug || null}
      publicMilestoneSwimlanes={currentCollection?.public_milestone_swimlanes || false}
      {slugSaved}
      saving={savingPublicSharing}
      onpublicsave={handlePublicSharingSave}
      onpublicbeforesave={preparePublicSharing}
      isPrivate={currentCollection?.is_private || false}
      showPrivacyToggle={canManageCollection}
      onprivacytoggle={handlePrivacyToggle}
    />

    <QlQueryBar
      query={qlQuery}
      mode={rawMode ? 'raw' : 'builder'}
      error={qlError}
      onenterrawmode={handleEnterRawMode}
      onreset={handleResetToBuilder}
      onexecute={handleExecuteQL}
      onquerychange={handleQueryChange}
    />

    {#if loading}
      <Card rounded="xl" shadow padding="loose" class="text-center">
        <div class="animate-pulse" style="color: var(--ds-text-subtle);">{t('collections.loadingWorkspaces')}</div>
      </Card>
    {:else if !qlQuery.trim() && dynamicFilters.length === 0 && !currentCollection}
      <Card rounded="xl" shadow padding="generous" class="text-center">
        <Filter class="w-12 h-12 mx-auto mb-4" style="color: var(--ds-icon-subtle);" />
        <h3 class="text-lg font-medium mb-2" style="color: var(--ds-text);">{t('collections.addFiltersToStart')}</h3>
        <p style="color: var(--ds-text-subtle);">{t('collections.addFiltersDesc')}</p>
      </Card>
    {:else if loadingItems}
      <Card rounded="xl" shadow padding="loose" class="text-center">
        <div class="animate-pulse" style="color: var(--ds-text-subtle);">{t('collections.loadingWorkItems')}</div>
      </Card>
    {:else}
      {#if currentCollection}
        <div class="flex justify-end mb-4">
          <ColumnSelector
            columns={listColumns}
            {customFieldDefinitions}
            canConfigure={canConfigureColumns}
            testId="collection-column-selector-trigger"
            onchange={handleColumnChange}
          />
        </div>
      {/if}

      <WorkItemListTable
        data={tableData}
        columns={listColumns}
        {workspaces}
        {customFieldDefinitions}
        {itemTypes}
        includeWorkspace={true}
        canEdit={false}
        testId="collection-search-results-table"
        emptyMessage={t('collections.noWorkItemsFound')}
        emptyDescription={t('collections.tryAdjustingFilters')}
        emptyIcon={Search}
        actionItems={buildItemActions}
        onRowClick={viewItem}
        rowAttrs={(item) => ({ 'data-testid': `collection-result-${item.id}` })}
      />

      {#if itemsPagination && itemsPagination.total_items > 0}
        <div class="mt-6">
          <Pagination
            currentPage={itemsPagination.page}
            totalItems={itemsPagination.total_items}
            itemsPerPage={itemsPagination.page_size}
            maxItems={10000}
            onpageChange={handlePageChange}
            onpageSizeChange={handlePageSizeChange}
          />
        </div>
      {:else}
        <div class="mt-4 text-sm text-center" style="color: var(--ds-text-subtle);">
          {t('collections.showingWorkItems', { count: workItems.length })}
        </div>
      {/if}
    {/if}
  </div>
</div>

<Modal isOpen={showWorkspaceAssociationModal} onclose={closeAssociateWorkspaceModal} maxWidth="max-w-2xl">
  <div>
    <div class="px-8 py-6 border-b" style="border-color: var(--ds-border);">
      <h2 class="text-xl font-semibold" style="color: var(--ds-text);">
        {associatedWorkspace ? t('collections.changeWorkspaceAssociation') : t('collections.associateWithWorkspace')}
      </h2>
      <p class="text-sm mt-1" style="color: var(--ds-text-subtle);">
        {t('collections.workspaceAssociationDesc')}
      </p>
    </div>
    <div class="px-8 py-6 space-y-4">
      <WorkspacePicker
        bind:value={workspaceAssociationSelection}
        label={t('workspaces.workspace')}
        placeholder={t('collections.searchWorkspace')}
      />
      {#if workspaceAssociationError}
        <div class="text-sm" style="color: var(--ds-text-danger);">{workspaceAssociationError}</div>
      {/if}
      {#if currentCollection?.category_id && workspaceAssociationSelection.length === 1}
        <p class="text-xs" style="color: var(--ds-text-warning);" data-testid="category-cleared-note">
          {t('collections.categoryClearedOnAssociation')}
        </p>
      {/if}
      <p class="text-xs" style="color: var(--ds-text-subtle);">
        {t('collections.workspaceAssociationNote')}
      </p>
    </div>
    <DialogFooter
      onCancel={closeAssociateWorkspaceModal}
      onConfirm={handleAssociateWorkspaceSave}
      confirmLabel={t('collections.saveAssociation')}
      disabled={workspaceAssociationSaving}
      loading={workspaceAssociationSaving}
    />
  </div>
</Modal>
