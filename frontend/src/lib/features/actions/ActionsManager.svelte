<script>
  import { t } from '../../stores/i18n.svelte.js';
  import StateDisplay from '../../components/StateDisplay.svelte';
  import { confirm } from '../../composables/useConfirm.js';
  import { toHotkeyString, getShortcutDisplay } from '../../utils/keyboardShortcuts.js';
  import Button from '../../components/Button.svelte';
  import EmptyState from '../../components/EmptyState.svelte';
  import TestActionModal from './TestActionModal.svelte';
  import Plus from '@lucide/svelte/icons/plus';
  import Play from '@lucide/svelte/icons/play';
  import Zap from '@lucide/svelte/icons/zap';
  import MoreHorizontal from '@lucide/svelte/icons/more-horizontal';
  import History from '@lucide/svelte/icons/history';
  import Pencil from '@lucide/svelte/icons/pencil';
  import Copy from '@lucide/svelte/icons/copy';
  import Trash2 from '@lucide/svelte/icons/trash-2';
  import DropdownMenu from '../../layout/DropdownMenu.svelte';
  import IconMessageChatbot from '@tabler/icons-svelte-runes/icons/message-chatbot';
  import PageHeader from '../../layout/PageHeader.svelte';
  import Badge from '../../components/Badge.svelte';

  /** @type {{ workspaceId: any, actions?: any[], loading?: boolean, oncreate?: () => void, onfromtemplate?: () => void, onedit?: (action: any) => void, onrename?: (action: any) => void, onduplicate?: (action: any) => void, ontoggle?: (action: any) => void, ondelete?: (action: any) => void, onviewlogs?: (action: any) => void, onviewhistory?: (action: any) => void, ontestexecuted?: (action: any) => void }} */
  let {
    workspaceId,
    actions = [],
    loading = false,
    oncreate,
    onfromtemplate,
    onedit,
    onrename,
    onduplicate,
    ontoggle,
    ondelete,
    onviewlogs,
    onviewhistory,
    ontestexecuted,
  } = $props();

  // Test action modal state
  let showTestModal = $state(false);
  let testAction = $state(null);

  function handleTest(action) {
    testAction = action;
    showTestModal = true;
  }

  function closeTestModal() {
    showTestModal = false;
    testAction = null;
  }

  function getTriggerTypeLabel(triggerType) {
    const labels = {
      'status_transition': t('actions.trigger.statusTransition'),
      'status_loop': t('actions.trigger.statusLoop'),
      'item_created': t('actions.trigger.itemCreated'),
      'sla_breached': t('actions.trigger.slaBreached'),
      'sla_warning': t('actions.trigger.slaWarning'),
      'item_updated': t('actions.trigger.itemUpdated'),
      'item_linked': t('actions.trigger.itemLinked'),
      'scm_tag_created': 'SCM: Tag created',
      'scm_release_branch_created': 'SCM: Release branch created',
      'scm_pr_linked': 'SCM: Pull request linked',
      'scm_pr_merged': 'SCM: Pull request merged',
      'scm_pr_head_updated': 'SCM: Pull request head updated'
    };
    return labels[triggerType] || triggerType;
  }

  function getTriggerSummary(action) {
    const count = action.triggers?.length || 1;
    const primary = getTriggerTypeLabel(action.trigger_type);
    return count > 1 ? `${primary} +${count - 1}` : primary;
  }

  function handleCreate() {
    oncreate?.();
  }

  function handleFromTemplate() {
    onfromtemplate?.();
  }

  function handleEdit(action) {
    onedit?.(action);
  }

  function handleToggle(action) {
    ontoggle?.(action);
  }

  async function handleDelete(action) {
    const confirmed = await confirm({
      title: t('common.delete'),
      message: t('actions.confirmDelete', { name: action.name }),
      confirmText: t('common.delete'),
      cancelText: t('common.cancel'),
      variant: 'danger'
    });
    if (confirmed) {
      ondelete?.(action);
    }
  }

  function handleViewLogs(action) {
    onviewlogs?.(action);
  }

  function handleViewHistory(action) {
    onviewhistory?.(action);
  }

  function moreItems(action) {
    return [
      ...(onrename ? [{ id: 'rename', title: t('actions.rename'), icon: Pencil, testid: `action-rename-${action.id}`, onClick: () => onrename(action) }] : []),
      ...(onduplicate ? [{ id: 'duplicate', title: t('common.duplicate'), icon: Copy, testid: `action-duplicate-${action.id}`, onClick: () => onduplicate(action) }] : []),
      { type: 'divider' },
      { id: 'delete', title: t('common.delete'), icon: Trash2, color: 'var(--ds-danger)', testid: `action-delete-${action.id}`, onClick: () => handleDelete(action) },
    ];
  }
</script>

<div class="actions-manager">
  <PageHeader
    title={t('actions.title')}
    subtitle={t('actions.description')}
  >
    {#snippet actions()}
      {#if onfromtemplate}
        <Button
          variant="ghost"
          icon={IconMessageChatbot}
          dataTestid="actions-from-template"
          onclick={handleFromTemplate}
        >
          {t('actions.templates.fromTemplate', 'From template')}
        </Button>
      {/if}
      <Button
        variant="primary"
        icon={Plus}
        keyboardHint={getShortcutDisplay('actions', 'add')}
        hotkeyConfig={{ key: toHotkeyString('actions', 'add') }}
        dataTestid="actions-create"
        onclick={handleCreate}
      >
        {t('actions.create')}
      </Button>
    {/snippet}
  </PageHeader>

  {#if loading}
    <StateDisplay type="loading" />
  {:else if actions.length === 0}
    <EmptyState
      icon={Zap}
      title={t('actions.noActions')}
      description={t('actions.noActionsDescription')}
    >
      {#snippet action()}
        <Button
          variant="primary"
          icon={Plus}
          keyboardHint={getShortcutDisplay('actions', 'add')}
          onclick={handleCreate}
        >
          {t('actions.createFirst')}
        </Button>
      {/snippet}
    </EmptyState>
  {:else}
    <div class="actions-list space-y-3">
      {#each actions as action}
        <div class="action-card p-4 border rounded-lg" data-testid={`action-card-${action.id}`}>
          <div class="flex items-center justify-between">
            <div class="flex-1">
              <div class="flex items-center gap-3">
                <Badge variant={action.is_enabled ? 'success' : 'neutral'}>
                  {action.is_enabled ? t('actions.enabled') : t('actions.disabled')}
                </Badge>
                <h3 class="text-base font-medium action-name">{action.name}</h3>
              </div>
              {#if action.description}
                <p class="mt-1 text-sm action-description">{action.description}</p>
              {/if}
              <div class="mt-2 flex items-center gap-4 text-xs action-meta">
                <span class="flex items-center gap-1">
                  <svg class="h-4 w-4" fill="none" viewBox="0 0 24 24" stroke="currentColor">
                    <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M13 10V3L4 14h7v7l9-11h-7z" />
                  </svg>
                  {getTriggerSummary(action)}
                </span>
                {#if action.creator_name}
                  <span class="flex items-center gap-1">
                    <svg class="h-4 w-4" fill="none" viewBox="0 0 24 24" stroke="currentColor">
                      <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M16 7a4 4 0 11-8 0 4 4 0 018 0zM12 14a7 7 0 00-7 7h14a7 7 0 00-7-7z" />
                    </svg>
                    {action.creator_name}
                  </span>
                {/if}
              </div>
            </div>
            <div class="flex items-center gap-2">
              <button
                class="p-2 rounded-md action-button"
                onclick={() => handleTest(action)}
                title={t('actions.test.run')}
                data-testid="action-test"
              >
                <Play class="h-5 w-5" />
              </button>
              <button
                class="p-2 rounded-md action-button"
                onclick={() => handleViewLogs(action)}
                title={t('actions.viewLogs')}
                data-testid="action-view-logs"
              >
                <svg class="h-5 w-5" fill="none" viewBox="0 0 24 24" stroke="currentColor">
                  <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M9 12h6m-6 4h6m2 5H7a2 2 0 01-2-2V5a2 2 0 012-2h5.586a1 1 0 01.707.293l5.414 5.414a1 1 0 01.293.707V19a2 2 0 01-2 2z" />
                </svg>
              </button>
              <button
                class="p-2 rounded-md action-button"
                onclick={() => handleViewHistory(action)}
                title={t('actions.history.title', 'History')}
                data-testid={`action-view-history-${action.id}`}
              >
                <History class="h-5 w-5" />
              </button>
              <button
                class="p-2 rounded-md action-button"
                onclick={() => handleToggle(action)}
                title={action.is_enabled ? t('actions.disable') : t('actions.enable')}
                data-testid="action-toggle"
              >
                {#if action.is_enabled}
                  <svg class="h-5 w-5" fill="none" viewBox="0 0 24 24" stroke="currentColor">
                    <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M10 9v6m4-6v6m7-3a9 9 0 11-18 0 9 9 0 0118 0z" />
                  </svg>
                {:else}
                  <svg class="h-5 w-5" fill="none" viewBox="0 0 24 24" stroke="currentColor">
                    <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M14.752 11.168l-3.197-2.132A1 1 0 0010 9.87v4.263a1 1 0 001.555.832l3.197-2.132a1 1 0 000-1.664z" />
                    <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M21 12a9 9 0 11-18 0 9 9 0 0118 0z" />
                  </svg>
                {/if}
              </button>
              <button
                class="p-2 rounded-md action-button"
                onclick={() => handleEdit(action)}
                title={t('common.edit')}
                data-testid={`action-edit-${action.id}`}
              >
                <svg class="h-5 w-5" fill="none" viewBox="0 0 24 24" stroke="currentColor">
                  <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M11 5H6a2 2 0 00-2 2v11a2 2 0 002 2h11a2 2 0 002-2v-5m-1.414-9.414a2 2 0 112.828 2.828L11.828 15H9v-2.828l8.586-8.586z" />
                </svg>
              </button>
              <DropdownMenu
                triggerIcon={MoreHorizontal}
                triggerLabel={t('actions.moreActions')}
                triggerTestid={`action-more-${action.id}`}
                triggerClass="p-2 rounded-md action-button"
                showChevron={false}
                placement="bottom-end"
                items={moreItems(action)}
              />
            </div>
          </div>
        </div>
      {/each}
    </div>
  {/if}
</div>

{#if showTestModal && testAction}
  <TestActionModal
    action={testAction}
    {workspaceId}
    onclose={closeTestModal}
    onsuccess={() => {
      // Optionally refresh logs or show toast
      ontestexecuted?.(testAction);
    }}
  />
{/if}

<style>
  .actions-manager {
    padding: 1.5rem;
  }

  .action-card {
    background-color: var(--ds-surface-raised);
    border-color: var(--ds-border);
  }

  .action-card:hover {
    border-color: var(--ds-border-bold);
  }

  .action-name {
    color: var(--ds-text);
  }

  .action-description {
    color: var(--ds-text-subtle);
  }

  .action-meta {
    color: var(--ds-text-subtlest);
  }

  .action-button {
    color: var(--ds-text-subtle);
    background-color: transparent;
  }

  .action-button:hover {
    color: var(--ds-text);
    background-color: var(--ds-background-neutral-hovered);
  }

</style>
