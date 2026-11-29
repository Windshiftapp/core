<script>
  import { objectDisplayName } from '../../utils/systemLabels.js';
  import { Handle, Position } from '@xyflow/svelte';
  import X from '@lucide/svelte/icons/x';
  import { t } from '../../stores/i18n.svelte.js';

  let { data, selected = false, dragging = false, ...rest } = $props();

  // Nodes store the status's stored name; show its display name (locale label
  // or an admin's rename) like every other status label.
  const label = $derived(objectDisplayName({ id: data.statusId, name: data.name }, 'status'));

  function handleRemove(event) {
    event.stopPropagation();
    window.dispatchEvent(new CustomEvent('workflow-status-remove', { detail: { statusId: data.statusId } }));
  }

  function handleSetInitial(event) {
    event.stopPropagation();
    const statusId = data.statusId;
    if (!statusId) return;
    window.dispatchEvent(new CustomEvent('workflow-set-initial', { detail: { statusId } }));
  }

  function handleToggleAllIncoming(event) {
    event.stopPropagation();
    const statusId = data.statusId;
    if (!statusId) return;
    window.dispatchEvent(
      new CustomEvent('workflow-toggle-all-incoming', { detail: { statusId } })
    );
  }
</script>

<div 
  data-testid={`workflow-status-node-${data.statusId}`}
  class="status-node rounded border-2 shadow-lg select-none transition-all duration-200 group relative"
  class:border-ds-interactive={selected}
  class:border-ds-border={!selected}
  style="width: 100px; height: 32px;"
>
  <!-- Source handles (visible) - for initiating connections -->
  <Handle type="source" position={Position.Top} id="top" class="handle-source" />
  <Handle type="source" position={Position.Right} id="right" class="handle-source" />
  <Handle type="source" position={Position.Bottom} id="bottom" class="handle-source" />
  <Handle type="source" position={Position.Left} id="left" class="handle-source" />

  <!-- Target handles (invisible) - for receiving connections -->
  <Handle type="target" position={Position.Top} id="target-top" class="handle-target" />
  <Handle type="target" position={Position.Right} id="target-right" class="handle-target" />
  <Handle type="target" position={Position.Bottom} id="target-bottom" class="handle-target" />
  <Handle type="target" position={Position.Left} id="target-left" class="handle-target" />

  <div class="p-1 h-full flex flex-col justify-center relative">
    <!-- Initial marker / button -->
    <button
      class="initial-chip"
      class:initial-active={data.initial}
      onclick={handleSetInitial}
      title={data.initial ? t('workflows.initialStatus') : t('workflows.setAsInitialStatus')}
    >
      {#if data.initial}
        {t('workflows.initial')}
      {:else}
        {t('workflows.setStart')}
      {/if}
    </button>

    <!-- All-statuses checkbox: allow transitions from every other status -->
    <button
      class="all-incoming-chip"
      class:all-incoming-active={data.fromAll}
      role="checkbox"
      aria-checked={data.fromAll ? 'true' : 'false'}
      data-testid="status-all-toggle"
      onclick={handleToggleAllIncoming}
      title={t('workflows.fromAllStatuses')}
    >
      <span class="all-incoming-box" aria-hidden="true">
        {#if data.fromAll}
          <svg viewBox="0 0 10 10" width="8" height="8">
            <path d="M1.5 5.5 L4 8 L8.5 2" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" />
          </svg>
        {/if}
      </span>
      {t('workflows.allStatuses')}
    </button>

    <!-- Remove button - positioned in top-right corner -->
    <button
      class="absolute top-1 right-1 opacity-0 group-hover:opacity-100 group-focus-within:opacity-100 pointer-coarse:opacity-100 text-ds-text-danger hover:opacity-80 p-1 transition-opacity duration-200 z-10"
      onclick={handleRemove}
      title={t('workflows.removeFromWorkflow')}
    >
      <X class="w-3 h-3" />
    </button>
    
    <!-- Status content -->
    <div class="flex items-center justify-center gap-1">
      <div 
        class="w-2 h-2 rounded border flex-shrink-0 status-dot"
        style="background-color: {data.category_color};"
      ></div>
      <div class="font-medium text-xs truncate status-label" title={label} style="font-size: 8px;">
        {label}
      </div>
    </div>
  </div>
</div>

<style>
  .status-node {
    background-color: var(--workflow-panel);
    border-color: var(--workflow-border);
    color: var(--workflow-text);
  }

  .status-node:hover {
    box-shadow: 0 10px 25px rgba(0, 0, 0, 0.15);
  }

  .status-label {
    color: var(--workflow-text);
  }

  .status-dot {
    border-color: var(--workflow-border);
  }

  .initial-chip {
    position: absolute;
    top: -12px;
    left: -8px;
    font-size: 9px;
    line-height: 1;
    padding: 2px 6px;
    border-radius: 999px;
    border: 1px solid var(--workflow-border);
    background: var(--workflow-panel);
    color: var(--workflow-text-subtle);
    cursor: pointer;
    opacity: 0;
    transition: opacity 0.15s ease, background-color 0.15s ease, color 0.15s ease, border-color 0.15s ease;
    pointer-events: auto;
    z-index: 12;
  }

  .status-node:hover .initial-chip {
    opacity: 1;
  }

  .initial-chip:hover {
    background: var(--workflow-panel-hover);
    color: var(--workflow-accent);
    border-color: var(--workflow-accent);
  }

  .initial-active {
    opacity: 1 !important;
    background: rgba(59, 130, 246, 0.12);
    color: var(--workflow-accent);
    border-color: var(--workflow-accent);
  }

  .all-incoming-chip {
    position: absolute;
    bottom: -12px;
    left: -8px;
    display: flex;
    align-items: center;
    gap: 4px;
    font-size: 9px;
    line-height: 1;
    padding: 2px 6px;
    border-radius: 999px;
    border: 1px solid var(--workflow-border);
    background: var(--workflow-panel);
    color: var(--workflow-text-subtle);
    cursor: pointer;
    opacity: 0;
    transition: opacity 0.15s ease, background-color 0.15s ease, color 0.15s ease, border-color 0.15s ease;
    pointer-events: auto;
    z-index: 12;
  }

  .status-node:hover .all-incoming-chip {
    opacity: 1;
  }

  .all-incoming-chip:hover {
    background: var(--workflow-panel-hover);
    color: var(--workflow-accent);
    border-color: var(--workflow-accent);
  }

  .all-incoming-active {
    opacity: 1 !important;
    background: rgba(59, 130, 246, 0.12);
    color: var(--workflow-accent);
    border-color: var(--workflow-accent);
  }

  .all-incoming-box {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 9px;
    height: 9px;
    border: 1px solid currentColor;
    border-radius: 2px;
    flex-shrink: 0;
  }

  /* Source handles - visible, higher z-index to capture clicks first */
  :global(.handle-source) {
    width: 12px !important;
    height: 12px !important;
    background: var(--workflow-accent) !important;
    border: 2px solid var(--workflow-panel) !important;
    opacity: 0.3 !important;
    transition: opacity 0.2s ease !important;
    pointer-events: auto !important;
    z-index: 10 !important;
  }

  .status-node:hover :global(.handle-source) {
    opacity: 1 !important;
  }

  :global(.handle-source:hover) {
    background: var(--workflow-accent-strong) !important;
    transform: scale(1.2) !important;
  }

  /* Target handles - invisible but functional, lower z-index */
  :global(.handle-target) {
    width: 12px !important;
    height: 12px !important;
    background: transparent !important;
    border: none !important;
    opacity: 0 !important;
    pointer-events: auto !important;
    z-index: 5 !important;
  }
</style>
