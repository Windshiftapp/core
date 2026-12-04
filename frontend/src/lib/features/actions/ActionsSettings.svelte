<script>
  import { onDestroy, onMount } from 'svelte';
  import { actions as actionsApi } from '../../api/actions.js';
  import { workspaces } from '../../api/workspaces.js';
  import { t } from '../../stores/i18n.svelte.js';
  import { successToast, errorToast } from '../../stores/toasts.svelte.js';
  import { statusCategoriesStore } from '../../stores/statusCategories.svelte.js';
  import { workspacePermissions } from '../../stores/workspacePermissions.svelte.js';
  import { navigate } from '../../router.js';
  import ActionsManager from './ActionsManager.svelte';
  import ActionFlowEditor from './ActionFlowEditor.svelte';
  import ActionLogs from './ActionLogs.svelte';
  import ActionHistory from './ActionHistory.svelte';
  import ActionTemplatePicker from './ActionTemplatePicker.svelte';
  import Modal from '../../dialogs/Modal.svelte';
  import Button from '../../components/Button.svelte';
  import Input from '../../components/Input.svelte';
  import Textarea from '../../components/Textarea.svelte';
  import TextField from '../../components/TextField.svelte';
  import TextareaField from '../../components/TextareaField.svelte';
  import DescriptionText from '../../components/DescriptionText.svelte';
  import ModalHeader from '../../dialogs/ModalHeader.svelte';
  import { permissionStore } from '../../stores/permissions.svelte.js';
  import UnauthorizedAccess from '../../pages/UnauthorizedAccess.svelte';

  let { workspaceId, actionId = 0 } = $props();
  const readController = new AbortController();
  onDestroy(() => readController.abort());

  // Permission check
  let canManageActions = $derived(workspacePermissions.canManageActions(workspaceId));

  let actions = $state([]);
  let statuses = $state([]);
  let statusesState = $state('idle');
  let loading = $state(true);
  let editingAction = $state(null);
  let viewingLogsAction = $state(null);
  let viewingHistoryAction = $state(null);
  let showCreateModal = $state(false);
  let showTemplatePicker = $state(false);
  let detailsAction = $state(null);
  let detailsMode = $state('rename');
  let detailsName = $state('');
  let detailsDescription = $state('');
  let savingDetails = $state(false);

  function openDetails(action, mode) {
    detailsAction = action;
    detailsMode = mode;
    detailsName = mode === 'duplicate' ? t('actions.copyName', { name: action.name }) : action.name;
    detailsDescription = action.description || '';
  }

  function closeDetails() {
    if (!savingDetails) detailsAction = null;
  }

  async function saveDetails() {
    if (!detailsAction || savingDetails || !detailsName.trim() || !canManageActions) return;
    savingDetails = true;
    try {
      const metadata = { name: detailsName.trim(), description: detailsDescription.trim() };
      if (detailsMode === 'rename') {
        await actionsApi.update(workspaceId, detailsAction.id, metadata);
        detailsAction = null;
        successToast(t('common.saved'));
        await loadActions();
      } else {
        const source = await actionsApi.get(workspaceId, detailsAction.id);
        if (source.actor_user_id && !permissionStore.hasPermissionKey('action.set_actor')) {
          errorToast(t('actions.duplicateActorDenied'));
          return;
        }
        const copy = await actionsApi.create(workspaceId, {
          ...metadata,
          trigger_type: source.trigger_type,
          trigger_config: source.trigger_config,
          triggers: source.triggers || [],
          is_enabled: false,
          actor_user_id: source.actor_user_id || undefined,
          allowed_role_ids: source.allowed_role_ids || [],
          nodes: (source.nodes || []).map((node) => ({
            id: node.id,
            node_type: node.node_type,
            node_config: node.node_config,
            position_x: node.position_x,
            position_y: node.position_y,
          })),
          edges: (source.edges || []).map((edge) => ({
            source_node_id: edge.source_node_id,
            target_node_id: edge.target_node_id,
            edge_type: edge.edge_type,
            source_handle: edge.source_handle,
            target_handle: edge.target_handle,
          })),
        });
        detailsAction = null;
        successToast(t('common.created'));
        await loadActions();
        navigate(`/workspaces/${workspaceId}/actions/${copy.id}`);
      }
    } catch (error) {
      console.error('Failed to save action details:', error);
      errorToast(t(detailsMode === 'duplicate' ? 'errors.failedToCreate' : 'errors.failedToSave'));
    } finally {
      savingDetails = false;
    }
  }

  // URL is the source of truth for which action is being edited, so the id is
  // recoverable on refresh / share and visible to the AI chat context builder.
  // Sync editingAction from the route param.
  $effect(() => {
    const id = Number(actionId) || 0;
    if (id === 0) {
      editingAction = null;
      return;
    }
    if (editingAction?.id === id) return;
    let cancelled = false;
    actionsApi
      .get(workspaceId, id)
      .then((full) => {
        if (!cancelled) editingAction = full;
      })
      .catch((err) => {
        if (cancelled) return;
        console.error('Failed to load action details:', err);
        errorToast(t('errors.failedToLoad'));
        navigate(`/workspaces/${workspaceId}/actions`, { replace: true });
      });
    return () => {
      cancelled = true;
    };
  });

  // New action form data
  let newActionName = $state('');
  let newActionDescription = $state('');

  function handleFromTemplate() {
    showTemplatePicker = true;
  }

  async function handleTemplateApplied(result) {
    showTemplatePicker = false;
    successToast(t('common.created'));
    await loadActions();
    // Open the freshly created action in the editor. The URL effect will fetch
    // and hydrate editingAction once the route updates.
    if (!readController.signal.aborted && result?.action_id) {
      navigate(`/workspaces/${workspaceId}/actions/${result.action_id}`);
    }
  }

  onMount(async () => {
    await Promise.all([loadActions(), loadStatuses(), statusCategoriesStore.init()]);
    loading = false;
  });

  async function loadActions() {
    if (readController.signal.aborted) return;
    try {
      actions = await actionsApi.getAll(workspaceId, { signal: readController.signal }) || [];
    } catch (error) {
      if (error?.name === 'AbortError') return;
      console.error('Failed to load actions:', error);
      errorToast(t('errors.failedToLoad'));
      actions = [];
    }
  }

  async function loadStatuses() {
    if (readController.signal.aborted) return;
    statusesState = 'loading';
    try {
      statuses = await workspaces.getStatuses(workspaceId, null, { signal: readController.signal }) || [];
      statusesState = 'ready';
    } catch (error) {
      if (readController.signal.aborted) return;
      console.error('Failed to load statuses:', error);
      statuses = [];
      statusesState = 'error';
    }
  }

  function handleCreate() {
    showCreateModal = true;
    newActionName = '';
    newActionDescription = '';
  }

  async function createAction() {
    if (!newActionName.trim()) {
      errorToast(t('validation.required', { field: t('common.name') }));
      return;
    }

    try {
      const newAction = await actionsApi.create(workspaceId, {
        name: newActionName.trim(),
        description: newActionDescription.trim(),
        trigger_type: 'status_transition',
        is_enabled: false
      });

      showCreateModal = false;
      successToast(t('common.created'));
      await loadActions();
      if (!readController.signal.aborted) navigate(`/workspaces/${workspaceId}/actions/${newAction.id}`);
    } catch (error) {
      console.error('Failed to create action:', error);
      errorToast(t('errors.failedToCreate'));
    }
  }

  function handleEdit(action) {
    navigate(`/workspaces/${workspaceId}/actions/${action.id}`);
  }

  async function handleToggle(action) {
    try {
      await actionsApi.update(workspaceId, action.id, { is_enabled: !action.is_enabled });
      await loadActions();
      successToast(action.is_enabled ? t('actions.disabled') : t('actions.enabled'));
    } catch (error) {
      console.error('Failed to toggle action:', error);
      errorToast(t('errors.failedToUpdate'));
    }
  }

  async function handleDelete(action) {
    try {
      await actionsApi.delete(workspaceId, action.id);
      await loadActions();
      successToast(t('common.deleted'));
    } catch (error) {
      console.error('Failed to delete action:', error);
      errorToast(t('errors.failedToDelete'));
    }
  }

  function handleViewLogs(action) {
    viewingLogsAction = action;
  }

  function handleBackFromLogs() {
    viewingLogsAction = null;
  }

  function handleViewHistory(action) {
    viewingHistoryAction = action;
  }

  function handleBackFromHistory() {
    viewingHistoryAction = null;
  }

  async function handleSaveAction(updatedAction) {
    try {
      await actionsApi.update(workspaceId, updatedAction.id, updatedAction);
      await loadActions();
      successToast(t('common.saved'));
      navigate(`/workspaces/${workspaceId}/actions`);
    } catch (error) {
      console.error('Failed to save action:', error);
      errorToast(t('errors.failedToSave'));
      throw error;
    }
  }

  function handleCancelEdit() {
    navigate(`/workspaces/${workspaceId}/actions`);
  }
</script>

{#if !canManageActions}
  <UnauthorizedAccess requiredPermission="action.manage" showBackButton={false} />
{:else if editingAction}
  <div class="h-full">
    <ActionFlowEditor
      action={editingAction}
      {statuses}
      {statusesState}
      onSave={handleSaveAction}
      onCancel={handleCancelEdit}
    />
  </div>
{:else if viewingLogsAction}
  <div class="h-full">
    <ActionLogs
      {workspaceId}
      action={viewingLogsAction}
      onBack={handleBackFromLogs}
    />
  </div>
{:else if viewingHistoryAction}
  <div class="h-full">
    <ActionHistory
      {workspaceId}
      action={viewingHistoryAction}
      onBack={handleBackFromHistory}
    />
  </div>
{:else}
  <ActionsManager
    {workspaceId}
    {actions}
    {loading}
    oncreate={handleCreate}
    onfromtemplate={handleFromTemplate}
    onedit={handleEdit}
    onrename={(action) => openDetails(action, 'rename')}
    onduplicate={(action) => openDetails(action, 'duplicate')}
    ontoggle={handleToggle}
    ondelete={handleDelete}
    onviewlogs={handleViewLogs}
    onviewhistory={handleViewHistory}
  />
{/if}

<Modal
  isOpen={!!detailsAction && canManageActions}
  onSubmit={saveDetails}
  submitDisabled={savingDetails || !detailsName.trim()}
  preventClose={savingDetails}
  closeOnBackdropClick={false}
  maxWidth="max-w-md"
  dataTestid="action-details-modal"
  onclose={closeDetails}
>
  {#snippet children(submitHint)}
    <ModalHeader
      title={t(detailsMode === 'duplicate' ? 'actions.duplicate' : 'actions.rename')}
      showCloseButton={!savingDetails}
      onclose={closeDetails}
    />
    <div class="p-6 space-y-4">
      <TextField
        id="action-details-name"
        dataTestid="action-details-name"
        label={t('common.name')}
        bind:value={detailsName}
        required
        disabled={savingDetails}
      />
      <TextareaField
        id="action-details-description"
        dataTestid="action-details-description"
        label={t('common.description')}
        bind:value={detailsDescription}
        rows={2}
        disabled={savingDetails}
      />
      {#if detailsMode === 'duplicate'}
        <DescriptionText>{t('actions.duplicateHint')}</DescriptionText>
      {/if}
      <div class="flex justify-end gap-3">
        <Button variant="default" dataTestid="action-details-cancel" disabled={savingDetails} onclick={closeDetails}>
          {t('common.cancel')}
        </Button>
        <Button
          variant="primary"
          dataTestid="action-details-submit"
          loading={savingDetails}
          disabled={savingDetails || !detailsName.trim()}
          keyboardHint={submitHint}
          onclick={saveDetails}
        >
          {t(detailsMode === 'duplicate' ? 'common.duplicate' : 'common.save')}
        </Button>
      </div>
    </div>
  {/snippet}
</Modal>

{#if showTemplatePicker}
  <ActionTemplatePicker
    {workspaceId}
    onclose={() => (showTemplatePicker = false)}
    onapplied={handleTemplateApplied}
  />
{/if}

<!-- Create Action Modal -->
<Modal
  isOpen={showCreateModal}
  onSubmit={createAction}
  submitDisabled={!newActionName.trim()}
  maxWidth="max-w-md"
  onclose={() => showCreateModal = false}
>
  {#snippet children(submitHint)}
  <div class="p-6">
    <h2 class="text-lg font-semibold mb-4 modal-title">{t('actions.create')}</h2>

    <div class="space-y-4">
      <div>
        <label for="action-name" class="block text-sm font-medium mb-1 modal-label">{t('common.name')}</label>
        <Input
          id="action-name"
          type="text"
          bind:value={newActionName}
          placeholder={t('actions.newAction')}
          size="small"
        />
      </div>

      <div>
        <label for="action-description" class="block text-sm font-medium mb-1 modal-label">{t('common.description')}</label>
        <Textarea
          id="action-description"
          rows={2}
          bind:value={newActionDescription}
          style="background-color: var(--ds-surface);"
          size="small"
        />
      </div>
    </div>

    <div class="flex justify-end gap-3 mt-6">
      <Button
        variant="default"
        onclick={() => showCreateModal = false}
        keyboardHint="Esc"
      >
        {t('common.cancel')}
      </Button>
      <Button
        variant="primary"
        onclick={createAction}
        dataTestid="action-create-submit"
        disabled={!newActionName.trim()}
        keyboardHint={submitHint}
      >
        {t('common.create')}
      </Button>
    </div>
  </div>
  {/snippet}
</Modal>

<style>
  .modal-title {
    color: var(--ds-text);
  }

  .modal-label {
    color: var(--ds-text);
  }

</style>
