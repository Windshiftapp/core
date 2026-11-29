<script>
  import { referenceDisplayCache } from '../../stores/referenceDisplayCache.svelte.js';
  import { onMount } from 'svelte';
  import { statuses as statusesApi, workflows as workflowsApi } from '../../api/workflows.js';
  import { navigate } from '../../router.js';
  import Plus from '@lucide/svelte/icons/plus';
  import Edit from '@lucide/svelte/icons/edit';
  import Trash2 from '@lucide/svelte/icons/trash-2';
  import Workflow from '@lucide/svelte/icons/workflow';
  import ArrowRight from '@lucide/svelte/icons/arrow-right';
  import { t } from '../../stores/i18n.svelte.js';
  import { errorToast } from '../../stores/toasts.svelte.js';
  import { confirm } from '../../composables/useConfirm.js';
  import Button from '../../components/Button.svelte';
  import EmptyState from '../../components/EmptyState.svelte';
  import Card from '../../components/Card.svelte';
  import PageHeader from '../../layout/PageHeader.svelte';
  import DataTable from '../../components/DataTable.svelte';
  import TextField from '../../components/TextField.svelte';
  import Lozenge from '../../components/Lozenge.svelte';
  import Modal from '../../dialogs/Modal.svelte';
  import ModalHeader from '../../dialogs/ModalHeader.svelte';
  import Checkbox from '../../components/Checkbox.svelte';
  import SearchInput from '../../components/SearchInput.svelte';
  import { toHotkeyString } from '../../utils/keyboardShortcuts.js';
  import { objectDisplayValue } from '../../utils/systemLabels.js';
  import LocalizedObjectFields from '../../settings/LocalizedObjectFields.svelte';
	import TextareaField from '../../components/TextareaField.svelte';

  let workflows = $state([]);
  let searchQuery = $state('');
  let statuses = $state([]);
  let loading = $state(true);
  let loadingStatuses = $state(true);
  let creating = $state(false);
  let editingId = $state(null);
  let nameInput = $state(null);
  let editingObject = $state(null);
  let translationEditor = $state(null);
  let saving = $state(false);

  // Form state
  let newWorkflow = $state({
    name: '',
    description: '',
    is_default: false
  });

  let editWorkflow = $state({
    name: '',
    description: '',
    is_default: false
  });

  function getWorkflowDisplayValue(workflow, field) {
    return objectDisplayValue(workflow, field, 'workflow');
  }

  onMount(async () => {
    await loadStatuses();
    await loadWorkflows();
  });

  async function loadStatuses() {
    try {
      statuses = await statusesApi.getAll();
      loadingStatuses = false;
    } catch (error) {
      console.error('Failed to load statuses:', error);
      loadingStatuses = false;
    }
  }

  async function loadWorkflows() {
    try {
      const result = await workflowsApi.getAll();
      workflows = result;
      loading = false;
    } catch (error) {
      console.error('Failed to load workflows:', error);
      loading = false;
    }
  }

  function startCreate() {
    creating = true;
    newWorkflow = {
      name: '',
      description: '',
      is_default: false
    };
    // Focus the name input after the form is rendered
    setTimeout(() => {
      if (nameInput) {
        nameInput.focus();
      }
    }, 0);
  }

  function cancelCreate() {
    creating = false;
  }

  async function createWorkflow() {
    if (saving) return;
    if (!newWorkflow.name.trim()) {
      errorToast(t('workflows.enterWorkflowName'));
      return;
    }

    saving = true;
    try {
      const created = await workflowsApi.create(newWorkflow);
      workflows = [...workflows, created];
      creating = false;
      newWorkflow = { name: '', description: '', is_default: false };
    } catch (error) {
      console.error('Failed to create workflow:', error);
      errorToast(t('dialogs.alerts.failedToCreate', { error: error.message || error }));
    } finally {
      saving = false;
    }
  }

  function startEdit(workflow) {
    editingObject = workflow;
    editingId = workflow.id;
    editWorkflow = {
      name: workflow.name,
      description: workflow.description || '',
      is_default: workflow.is_default || false
    };
  }

  function cancelEdit() {
    editingId = null;
    editingObject = null;
  }

  async function updateWorkflow() {
    if (saving) return;
    if (!editWorkflow.name.trim()) {
      errorToast(t('workflows.enterWorkflowName'));
      return;
    }

    saving = true;
    try {
      translationEditor?.validate();
      await workflowsApi.update(editingId, editWorkflow);
      try {
        await translationEditor?.save();
      } finally {
        // Workflow labels elsewhere resolve from the cached catalog; refresh it
        // even if saving the display-name overrides failed.
        referenceDisplayCache.invalidateCatalog('workflows');
      }
      await loadWorkflows();
      editingId = null;
    } catch (error) {
      console.error('Failed to update workflow:', error);
      errorToast(t('dialogs.alerts.failedToUpdate', { error: error.message || error }));
    } finally {
      saving = false;
    }
  }

  async function deleteWorkflow(workflow) {
    const confirmed = await confirm({
      title: t('common.delete'),
      message: t('workflows.confirmDeleteWorkflow', { name: getWorkflowDisplayValue(workflow, 'name') }),
      confirmText: t('common.delete'),
      cancelText: t('common.cancel'),
      variant: 'danger'
    });
    if (!confirmed) return;

    try {
      await workflowsApi.delete(workflow.id);
      workflows = workflows.filter(wf => wf.id !== workflow.id);
      await loadWorkflows();
    } catch (error) {
      console.error('Failed to delete workflow:', error);
      errorToast(t('dialogs.alerts.failedToDelete', { error: error.message || error }));
    }
  }

  function buildWorkflowDropdownItems(workflow) {
    return [
      {
        id: 'design',
        type: 'regular',
        icon: ArrowRight,
        title: t('workflows.design'),
        hoverClass: 'hover:bg-ds-accent-blue-subtle',
        onClick: () => navigate(`/workflows/${workflow.id}/design`)
      },
      {
        id: 'edit',
        type: 'regular',
        icon: Edit,
        title: t('common.edit'),
        hoverClass: 'hover-bg',
        onClick: () => startEdit(workflow)
      },
      {
        id: 'delete',
        type: 'regular',
        icon: Trash2,
        title: t('common.delete'),
        color: 'var(--ds-text-danger)',
        hoverClass: 'hover-danger',
        onClick: () => deleteWorkflow(workflow)
      }
    ];
  }

  // Search filtering
  const filteredWorkflows = $derived(workflows.filter(wf => {
    if (!searchQuery.trim()) return true;
    const query = searchQuery.toLowerCase();
    return (
      wf.name?.toLowerCase().includes(query) ||
      wf.description?.toLowerCase().includes(query) ||
      getWorkflowDisplayValue(wf, 'name').toLowerCase().includes(query) ||
      getWorkflowDisplayValue(wf, 'description').toLowerCase().includes(query)
    );
  }));

  // Table column definitions (use $derived to make it reactive to language changes)
  let workflowColumns = $derived([
    {
      key: 'workflow',
      label: t('workflows.workflow'),
      slot: 'workflow',
      render: (workflow) => getWorkflowDisplayValue(workflow, 'name') // Fallback if slot doesn't work
    },
    {
      key: 'description',
      label: t('common.description'),
      render: (workflow) => getWorkflowDisplayValue(workflow, 'description') || '—',
      textColor: 'var(--ds-text-subtle)'
    },
    {
      key: 'actions',
      label: t('common.actions')
    }
  ]);
</script>

<div style="background-color: var(--ds-surface); min-height: 100vh;">
  <PageHeader
    icon={Workflow}
    title={t('workflows.title')}
    subtitle={t('workflows.subtitle')}
  >
    {#snippet actions()}
      <div class="flex items-center gap-3">
        <SearchInput
          bind:value={searchQuery}
          placeholder={t('workflows.searchWorkflows')}
          class="w-64"
        />
        <Button
          variant="primary"
          icon={Plus}
          onclick={startCreate}
          disabled={statuses.length === 0}
          keyboardHint="A"
          hotkeyConfig={{ key: toHotkeyString('workflow', 'add'), guard: () => !creating && !editingId }}
        >
          {t('workflows.createWorkflow')}
        </Button>
      </div>
    {/snippet}
  </PageHeader>

  {#if statuses.length === 0 && !loadingStatuses}
    <Card rounded="xl" shadow padding="generous">
      <EmptyState
        icon={Workflow}
        title={t('workflows.noStatusesAvailable')}
        description={t('workflows.createStatusesFirst')}
      >
        {#snippet action()}
          <Button variant="primary" onclick={() => navigate('/admin/statuses')}>
            {t('workflows.manageStatuses')}
          </Button>
        {/snippet}
      </EmptyState>
    </Card>
  {:else}
    <!-- Workflows Table -->
    <DataTable
      columns={workflowColumns}
      data={filteredWorkflows}
      keyField="id"
      emptyMessage={t('workflows.noWorkflowsFound')}
      emptyIcon={Workflow}
      actionItems={buildWorkflowDropdownItems}
      loading={loading}
      pagination={true}
      pageSize={15}
    >
      {#snippet workflow(item)}
        <div class="flex items-center gap-3">
          <h3 class="font-medium" style="color: var(--ds-text);">{getWorkflowDisplayValue(item, 'name')}</h3>
          {#if item.is_default}
            <Lozenge color="green" text={t('common.default')} />
          {/if}
        </div>
      {/snippet}
    </DataTable>  {/if}
</div>

<!-- Create Workflow Modal -->
<Modal isOpen={creating} onclose={cancelCreate} onSubmit={createWorkflow} submitDisabled={saving} maxWidth="max-w-lg">
  {#snippet children(submitHint)}
  <ModalHeader title={t('workflows.createWorkflow')} showCloseButton={false} />

  <div class="px-6 py-4">
    <form onsubmit={(e) => { e.preventDefault(); createWorkflow(); }}>
      <div class="space-y-4">
        <TextField
          label={t('common.name')}
          labelColor="default"
          labelClass="mb-2"
          type="text"
          bind:value={newWorkflow.name}
          bind:inputRef={nameInput}
          placeholder={t('workflows.workflowNamePlaceholder')}
          size="small"
          required
        />

        <div>
          <TextareaField
            label={t('common.description')}
            labelColor="default"
            placeholder={t('workflows.descriptionPlaceholder')}
            rows={2}
            bind:value={newWorkflow.description}
          />
        </div>

        <Checkbox
          bind:checked={newWorkflow.is_default}
          label={t('workflows.setAsDefault')}
          size="small"
        />
      </div>

      <div class="flex justify-end gap-3 mt-6 pt-4 border-t" style="border-color: var(--ds-border);">
        <Button type="button" onclick={cancelCreate}>
          {t('common.cancel')}
        </Button>
        <Button variant="primary" type="submit" keyboardHint={submitHint} loading={saving}>
          {t('workflows.createWorkflow')}
        </Button>
      </div>
    </form>
  </div>
  {/snippet}
</Modal>

<!-- Edit Workflow Modal -->
<Modal isOpen={editingId !== null} onclose={cancelEdit} onSubmit={updateWorkflow} submitDisabled={saving} maxWidth="max-w-lg">
  {#snippet children(submitHint)}
  <ModalHeader title={t('workflows.editWorkflow')} showCloseButton={false} />

  <div class="px-6 py-4">
    <form onsubmit={(e) => { e.preventDefault(); updateWorkflow(); }}>
      <div class="space-y-4">
        {#key editingId}
          <LocalizedObjectFields
            bind:this={translationEditor}
            objectType="workflow"
            objectId={editingId}
            bind:canonicalName={editWorkflow.name}
            bind:canonicalDescription={editWorkflow.description}
            displayName={editingObject?.display_name || editingObject?.name}
            displayDescription={editingObject?.display_description || editingObject?.description}
          />
        {/key}

        <Checkbox
          bind:checked={editWorkflow.is_default}
          label={t('workflows.setAsDefault')}
          size="small"
        />
      </div>

      <div class="flex justify-end gap-3 mt-6 pt-4 border-t" style="border-color: var(--ds-border);">
        <Button type="button" onclick={cancelEdit}>
          {t('common.cancel')}
        </Button>
        <Button variant="primary" type="submit" keyboardHint={submitHint} loading={saving}>
          {t('common.saveChanges')}
        </Button>
      </div>
    </form>
  </div>
  {/snippet}
</Modal>
