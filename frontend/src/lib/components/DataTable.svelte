<script>
  import MoreHorizontal from '@lucide/svelte/icons/more-horizontal';
  import ChevronLeft from '@lucide/svelte/icons/chevron-left';
  import ChevronRight from '@lucide/svelte/icons/chevron-right';
  import ArrowUp from '@lucide/svelte/icons/arrow-up';
  import ArrowDown from '@lucide/svelte/icons/arrow-down';
  import ArrowUpDown from '@lucide/svelte/icons/arrow-up-down';
  import DropdownMenu from '../layout/DropdownMenu.svelte';
  import EmptyState from './EmptyState.svelte';
  import Tooltip from './Tooltip.svelte';
  import { t } from '../stores/i18n.svelte.js';
  import { sanitizeHtml } from '../utils/sanitize.ts';
  import { isMenuTriggerEvent } from '../utils/menuTrigger.js';
  import { activeColumnSort, nextColumnSort } from './dataTableSort.js';

  let {
    columns = [],
    data = [],
    keyField = 'id',
    loading = false,
    emptyMessage = '',
    emptyDescription = '',
    emptyIcon = null,
    actionItems = null,
    actionTriggerTestid = null,
    /** Localized name/tooltip for the row-actions menu trigger. A string or a
     *  function `(item) => string` for row-specific context (e.g. "Actions for WI-123"). */
    actionLabel = null,
    onRowClick = null,
    selectedItemId = null,
    pagination = false,
    pageSize = 25,
    currentPage = $bindable(1),
    totalItems = null,
    onPageChange = null,
    rowAttrs = null,
    // Active column sort: { key, direction: 'asc' | 'desc' } or null. Pass a
    // value to start sorted; bind it to read the sort the user picks.
    sort = $bindable(null),
    // Called after the user picks a column sort, for callers that page and
    // order on the server instead of sorting the rows they already hold.
    onSortChange = null,
    class: containerClass = 'rounded-lg border',
    ...slotProps
  } = $props();

  // Sort state. A sort without a key or a valid direction counts as none.
  let activeSort = $derived(activeColumnSort(sort));
  let sortKey = $derived(activeSort?.key ?? null);
  let sortDirection = $derived(activeSort?.direction ?? null); // 'asc' | 'desc' | null

  function getRawSortValue(item, column) {
    if (column.sortValue) return column.sortValue(item);
    const keys = column.key.split('.');
    let value = item;
    for (const k of keys) value = value?.[k];
    return value;
  }

  function toggleSort(column) {
    if (!column.sortable) return;
    sort = nextColumnSort(activeSort, column);
    onSortChange?.(sort);
  }

  let sortedData = $derived.by(() => {
    if (!sortKey || !sortDirection) return data;
    const col = columns.find(c => c.key === sortKey);
    if (!col) return data;
    return [...data].sort((a, b) => {
      let va = getRawSortValue(a, col);
      let vb = getRawSortValue(b, col);
      if (va == null && vb == null) return 0;
      if (va == null) return 1;
      if (vb == null) return -1;
      if (typeof va === 'string') va = va.toLowerCase();
      if (typeof vb === 'string') vb = vb.toLowerCase();
      if (va < vb) return sortDirection === 'asc' ? -1 : 1;
      if (va > vb) return sortDirection === 'asc' ? 1 : -1;
      return 0;
    });
  });

  let totalCount = $derived(totalItems ?? data.length);
  let totalPages = $derived(Math.ceil(totalCount / pageSize) || 1);
  let startItem = $derived(totalCount > 0 ? (currentPage - 1) * pageSize + 1 : 0);
  let endItem = $derived(Math.min(currentPage * pageSize, totalCount));
  let showPagination = $derived(pagination && totalCount > pageSize);

  let displayData = $derived((pagination && totalItems == null)
    ? sortedData.slice((currentPage - 1) * pageSize, currentPage * pageSize)
    : sortedData);

  function prevPage() {
    if (currentPage > 1) {
      currentPage--;
      onPageChange?.(currentPage);
    }
  }

  function nextPage() {
    if (currentPage < totalPages) {
      currentPage++;
      onPageChange?.(currentPage);
    }
  }
  
  // Default styling classes
  let tableClass = 'w-full';
  let theadClass = '';
  let tbodyClass = 'divide-y';
  let trClass = 'transition-colors duration-150';
  let thClass = 'px-6 py-4 text-xs font-semibold tracking-wide';
  let tdClass = 'px-6 py-4';
  
  function getColumnWidth(column) {
    // If width contains %, px, rem, etc., return as inline style
    if (column.width && (column.width.includes('%') || column.width.includes('px') || column.width.includes('rem'))) {
      return '';  // Don't add to class, will be handled as style
    }
    if (column.width) {
      return column.width;  // Assume it's a Tailwind class like 'w-24'
    }
    if (column.key === 'actions') {
      return 'w-24';
    }
    return '';
  }

  function getColumnWidthStyle(column) {
    // Return inline style for widths with units
    if (column.width && (column.width.includes('%') || column.width.includes('px') || column.width.includes('rem'))) {
      return `width: ${column.width};`;
    }
    return '';
  }
  
  function getColumnAlign(column) {
    return column.align || 'text-start';
  }
  
  function getColumnPadding(column) {
    // Use less padding for narrow icon columns
    // Only reduce padding for pixel widths less than 60, not percentages
    if (column.key === 'icon' || (column.width && column.width.includes('px') && parseInt(column.width) < 60)) {
      return 'px-2 py-4';
    }
    return tdClass;
  }
  
  function getCellValue(item, column) {
    if (column.render) {
      return column.render(item);
    }
    
    // Handle nested properties like 'user.name'
    const keys = column.key.split('.');
    let value = item;
    for (const key of keys) {
      value = value?.[key];
    }
    return value;
  }
  
  function handleRowClick(item, event) {
    if (onRowClick && !isMenuTriggerEvent(event)) {
      onRowClick(item);
    }
  }

  function getActionLabel(item) {
    if (typeof actionLabel === 'function') return actionLabel(item);
    return actionLabel || t('components.dataTable.rowActions');
  }
</script>

<div class="overflow-hidden {containerClass}" style="background-color: var(--ds-surface-raised); border-color: var(--ds-border);">
  {#if displayData.length === 0}
    <EmptyState
      icon={emptyIcon}
      title={emptyMessage || t('common.noData')}
      description={emptyDescription}
    />
  {:else}
    <div class="overflow-x-auto">
      <table class={tableClass}>
        <thead class={theadClass} style="background-color: var(--ds-surface);">
          <tr>
            {#each columns as column, colIndex}
              <th
                data-testid={`table-column-${column.key}`}
                aria-sort={column.sortable ? (sortKey === column.key ? (sortDirection === 'asc' ? 'ascending' : 'descending') : 'none') : undefined}
                class="{thClass} {getColumnAlign(column)} {getColumnWidth(column)} {column.sortable ? 'group cursor-pointer select-none' : ''}"
                style="color: var(--ds-text); {getColumnWidthStyle(column)} {column.headerStyle || ''}"
                onclick={() => toggleSort(column)}
              >
                <span class="inline-flex items-center gap-1">
                  {column.label}
                  {#if column.sortable}
                    {#if sortKey === column.key && sortDirection === 'asc'}
                      <ArrowUp class="w-3.5 h-3.5" style="color: var(--ds-text-subtle);" />
                    {:else if sortKey === column.key && sortDirection === 'desc'}
                      <ArrowDown class="w-3.5 h-3.5" style="color: var(--ds-text-subtle);" />
                    {:else}
                      <ArrowUpDown class="w-3.5 h-3.5 opacity-0 group-hover:opacity-100 group-focus-within:opacity-100 pointer-coarse:opacity-100" style="color: var(--ds-text-subtlest);" />
                    {/if}
                  {/if}
                </span>
              </th>
            {/each}
          </tr>
        </thead>
        <tbody class={tbodyClass} style="--tw-divide-opacity: 1; border-color: var(--ds-border);">
          {#each displayData as item (item[keyField])}
            <tr
              class="data-row {trClass} {onRowClick ? 'cursor-pointer' : ''}"
              class:selected={item[keyField] === selectedItemId}
              style="border-color: var(--ds-border);"
              onclick={(e) => handleRowClick(item, e)}
              {...rowAttrs ? rowAttrs(item) : {}}
            >
              {#each columns as column, colIndex}
                <td class="{getColumnPadding(column)} {getColumnAlign(column)} {getColumnWidth(column)}" style="{getColumnWidthStyle(column)}">
                  {#if column.key === 'actions' && actionItems}
                    <div class="dropdown-trigger">
                      <DropdownMenu
                        triggerIcon={MoreHorizontal}
                        triggerClass="w-7 h-7 flex items-center justify-center rounded-md transition-colors"
                        triggerStyle="background-color: var(--ds-surface); color: var(--ds-text-subtle);"
                        items={actionItems(item)}
                        maxWidth="max-w-48"
                        showChevron={false}
                        iconOnly={true}
                        triggerLabel={getActionLabel(item)}
                        triggerTooltip={getActionLabel(item)}
                        triggerTestid={actionTriggerTestid ? actionTriggerTestid(item) : ''}
                      />
                    </div>
                  {:else if column.slot && slotProps[column.slot]}
                    {@render slotProps[column.slot](item, column)}
                  {:else}
                    <!-- Default cell content -->
                    {#if column.render && column.html}
                      <!-- Only render as HTML if explicitly opted-in with html:true -->
                      {@html sanitizeHtml(getCellValue(item, column)) || '—'}
                    {:else if column.render}
                      <!-- Render function output as text (safe by default) -->
                      <span dir="auto">{getCellValue(item, column) || '—'}</span>
                    {:else}
                      <span dir="auto" style="color: {column.textColor || 'var(--ds-text)'};">
                        {getCellValue(item, column) || '—'}
                      </span>
                    {/if}
                  {/if}
                </td>
              {/each}
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
    {#if showPagination}
      <div class="flex items-center justify-between px-4 py-3 border-t" style="border-color: var(--ds-border);">
        <span class="text-sm" style="color: var(--ds-text-subtle);">
          {t('components.dataTable.showingRange', { start: startItem, end: endItem, total: totalCount })}
        </span>
        <div class="flex items-center gap-2">
          <Tooltip content={t('components.pagination.previousPage')}>
            <button
              onclick={prevPage}
              disabled={currentPage === 1}
              aria-label={t('components.pagination.previousPage')}
              data-testid="table-pagination-prev"
              class="p-1.5 rounded transition-colors disabled:opacity-40 disabled:cursor-not-allowed"
              style="background: var(--ds-background-neutral); color: var(--ds-text);"
            >
              <ChevronLeft class="w-4 h-4" />
            </button>
          </Tooltip>
          <span class="text-sm px-2" style="color: var(--ds-text-subtle);" data-testid="table-pagination-status">
            {t('components.pagination.pageOf', { current: currentPage, total: totalPages })}
          </span>
          <Tooltip content={t('components.pagination.nextPage')}>
            <button
              onclick={nextPage}
              disabled={currentPage >= totalPages}
              aria-label={t('components.pagination.nextPage')}
              data-testid="table-pagination-next"
              class="p-1.5 rounded transition-colors disabled:opacity-40 disabled:cursor-not-allowed"
              style="background: var(--ds-background-neutral); color: var(--ds-text);"
            >
              <ChevronRight class="w-4 h-4" />
            </button>
          </Tooltip>
        </div>
      </div>
    {/if}
  {/if}
</div>

<style>
  .data-row {
    border-color: var(--ds-border);
  }

  .data-row:hover:not(.selected) {
    background-color: var(--ds-surface-raised-hovered);
  }

  .data-row.selected {
    background-color: var(--ds-surface-selected);
  }
</style>
