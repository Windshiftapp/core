<script>
  import BookOpen from '@lucide/svelte/icons/book-open';
  import Search from '@lucide/svelte/icons/search';
  import GitBranch from '@lucide/svelte/icons/git-branch';
  import ChevronDown from '@lucide/svelte/icons/chevron-down';
  import { onClickOutside } from 'runed';
  import IconMessageChatbot from '@tabler/icons-svelte-runes/icons/message-chatbot';

  let {
    item = null,
    availableSubIssueTypes = [],
    canCreate = false,
    onaiaction,
  } = $props();

  let showMenu = $state(false);
  let menuRef = $state(null);

  onClickOutside(
    () => menuRef,
    () => { showMenu = false; }
  );

  function handleAction(action) {
    onaiaction?.({ action });
    showMenu = false;
  }

  let showDecompose = $derived(
    item?.description && availableSubIssueTypes.length > 0 && canCreate
  );
</script>

<div class="relative" bind:this={menuRef}>
  <button
    class="action-btn inline-flex items-center gap-1.5 px-2 py-1.5 rounded text-xs transition-all"
    data-testid="item-ai-actions"
    style="color: var(--ds-text-subtle);"
    onclick={(e) => { e.stopPropagation(); showMenu = !showMenu; }}
    title="AI Actions"
  >
    <IconMessageChatbot class="w-4 h-4 flex-shrink-0" />
    <span class="action-label">AI</span>
    <ChevronDown class="w-3 h-3 ml-0.5" />
  </button>

  {#if showMenu}
    <div class="absolute left-0 top-full mt-1 z-50 min-w-[220px] rounded-md shadow-lg py-1" style="background-color: var(--ds-surface-raised); border: 1px solid var(--ds-border);">
      <button
        class="ai-action-item w-full px-3 py-2 text-left text-sm flex items-center gap-2 transition-colors"
        data-testid="item-ai-catch-me-up"
        onclick={() => handleAction('catch-me-up')}
      >
        <BookOpen class="w-4 h-4 flex-shrink-0" style="color: var(--ds-interactive);" />
        Catch me up
      </button>

      <button
        class="ai-action-item w-full px-3 py-2 text-left text-sm flex items-center gap-2 transition-colors"
        onclick={() => handleAction('find-similar')}
      >
        <Search class="w-4 h-4 flex-shrink-0" style="color: var(--ds-interactive);" />
        Find similar items
      </button>

      {#if showDecompose}
        <button
          class="ai-action-item w-full px-3 py-2 text-left text-sm flex items-center gap-2 transition-colors"
          onclick={() => handleAction('decompose')}
        >
          <GitBranch class="w-4 h-4 flex-shrink-0" style="color: var(--ds-interactive);" />
          Break down into sub-tasks
        </button>
      {/if}
    </div>
  {/if}
</div>

<style>
  .action-btn {
    overflow: hidden;
    color: var(--ds-text-subtle);
  }
  .action-btn:hover {
    color: var(--ds-text-subtle);
  }

  .ai-action-item {
    color: var(--ds-text);
  }

  .ai-action-item:hover {
    background-color: var(--ds-background-neutral-hovered);
  }
  .action-label {
    max-width: 0;
    opacity: 0;
    overflow: hidden;
    white-space: nowrap;
    transition: max-width 0.2s ease, opacity 0.2s ease;
  }
  .action-btn:hover .action-label {
    max-width: 80px;
    opacity: 1;
  }
</style>


