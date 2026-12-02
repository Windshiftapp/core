<script>
  import { untrack } from 'svelte';
  import { fieldControl } from '../utils/fieldContext.svelte.js';
  import { createCombobox, melt } from '@melt-ui/svelte';
  import Check from '@lucide/svelte/icons/check';
  import ChevronDown from '@lucide/svelte/icons/chevron-down';
  import X from '@lucide/svelte/icons/x';
  import Search from '@lucide/svelte/icons/search';
  import Spinner from '../components/Spinner.svelte';
  import Tooltip from '../components/Tooltip.svelte';
  import { t } from '../stores/i18n.svelte.js';
  import { controlSizeClasses } from '../utils/controlSizes.js';
  import { useRowRetention } from '../virtualization/useRowRetention.svelte';
  import { createOwnedPopup } from '../utils/overlayScope.js';
  const ownedPopup = createOwnedPopup();

  let {
    // Core props
    value = $bindable(null),
    items = [],
    loading = false,
    error = null,
    disabled = false,

    // Display props
    id = undefined,
    placeholder = '',
    label = '',
    ariaLabel = undefined,
    ariaDescribedby = undefined,
    ariaInvalid = undefined,
    required = false,
    class: className = '',

    // Feature toggles
    allowClear = false,
    showUnassigned = false,
    unassignedLabel = '',
    multiple = false,
    maxSelections = null,
    showSelectedInTrigger = true,

    // Item configuration
    searchFields = ['name'],
    // (item) => string | null. When set, options are rendered under a header
    // per returned label (first-appearance order); null/empty leaves the item
    // ungrouped and without a header.
    groupBy = null,
    getValue = (item) => item?.id,
    getLabel = (item) => item?.name ?? '',
    // (value) => string | null. Labels a selected value that is not present in
    // items (options load lazily in pickers/editors); null falls back to the
    // empty label/placeholder behavior.
    resolveMissingLabel = null,

    // Snippets for customization
    itemSnippet = null,
    triggerSnippet = null,
    iconSnippet = null,
    chipSnippet = null,
    noResultsSnippet = null,
    createOptionSnippet = null,
    children = null,    // popover mode: custom trigger content
    footer = null,      // popover mode: rendered below items in dropdown
    keepOpenOnFooterTab = false,

    // E2E instrumentation. BasePicker is shared by UserPicker/ItemPicker, so
    // picker-specific testids are threaded as props rather than hardcoded:
    //   inputTestid — applied to the combobox-mode input
    //   triggerTestid — applied to the multi-select trigger wrapper (and the
    //     popover-mode combobox container)
    //   searchTestid — applied to the popover-mode search input
    //   optionTestid — (opt) => string, applied per option row
    //   menuTestid — the portalled menu container
    //   scrollTestid — the option-list scroll container
    inputTestid = undefined,
    triggerTestid = undefined,
    searchTestid = undefined,
    searchPlaceholder = '',
    optionTestid = null,
    menuTestid = undefined,
    scrollTestid = undefined,

    // Create functionality
    allowCreate = false,
    onCreate = null,

    // Server-side search
    serverSearch = false,
    onSearchChange = null,
    searchDebounce = 300,

    // Render cap: mount at most this many options and hint to narrow the
    // search instead (WI-1445). ArrowDown past the cap reveals more.
    maxVisibleOptions = 100,

    // Popover mode: open on mount
    autoOpen = false,

    // Floating-menu positioning override (melt positioning config). Null keeps
    // the default bottom-start. Callers pass e.g. { sameWidth: true } for a
    // full-width dropdown anchored under a wide trigger (mobile field rows).
    positioning = null,

    // Multi-select values bindable (used in popover mode)
    values = $bindable([]),

    // Event callbacks
    onOpen = () => {},
    onClose = () => {},
    onSelect = () => {},
    onCancel = () => {},
    onChange = () => {}
  } = $props();
  const field = fieldControl(() => ({ id, ariaDescribedby, ariaInvalid, required, ariaLabel }));

  // Popover mode: when a children snippet is provided the trigger is custom
  // and the search input lives inside the dropdown.
  const popoverMode = $derived(children != null);

  const resolvedPlaceholder = $derived(placeholder || t('pickers.select'));
  const resolvedUnassignedLabel = $derived(unassignedLabel || t('pickers.unassigned'));

  // Expose input value for create functionality
  export function getInputValue() {
    return $inputValue;
  }

  // Create Melt combobox
  // Melt builds the positioning action once with the component. Callers pass
  // a static layout policy; changing it requires remounting the picker.
  // svelte-ignore state_referenced_locally
  const {
    elements: { menu, input, option, label: labelEl },
    states: { open, inputValue, touchedInput, selected },
    helpers: { isSelected }
  } = createCombobox({
    forceVisible: true,
    // Keep the page scrollable and fit the menu around its moving trigger.
    preventScroll: false,
    multiple: false, // We handle multi-select manually
    positioning: {
      strategy: 'fixed',
      placement: 'bottom-start',
      sameWidth: false,
      ...positioning,
      fitViewport: true
    },
    portal: 'body'
  });

  // In popover mode we maintain our own search term inside the dropdown.
  useRowRetention(() => $open, 'picker');
  let popoverSearchTerm = $state('');

  // Debounced server-side search notifications. Providing onSearchChange
  // alone activates them; the caller decides when to switch from local
  // filtering to server results via the serverSearch prop.
  let debounceTimer;
  $effect(() => {
    if (!onSearchChange) return;
    const query = popoverMode ? popoverSearchTerm : $inputValue;
    clearTimeout(debounceTimer);
    if (!popoverMode && !$touchedInput) return;
    debounceTimer = setTimeout(() => {
      onSearchChange(query || '');
    }, searchDebounce);
    return () => clearTimeout(debounceTimer);
  });

  // Filter items based on search input
  const filteredItems = $derived.by(() => {
    if (serverSearch) return items;

    // Ignore displayed selected labels until typing begins; otherwise preselected
    // items lacking default search fields can filter every option. Popovers own
    // a cleared search term.
    if (!popoverMode && !$touchedInput) return items;

    const query = popoverMode ? popoverSearchTerm : $inputValue;
    if (!query) return items;

    const search = query.toLowerCase();
    return items.filter(item =>
      // Always match visible labels, even without the default name field.
      getLabel(item)?.toString().toLowerCase().includes(search) ||
      searchFields.some(field => {
        const fieldValue = typeof field === 'function' ? field(item) : item[field];
        return fieldValue?.toString().toLowerCase().includes(search);
      })
    );
  });

  // Create options for Melt combobox
  const options = $derived.by(() => {
    const opts = filteredItems.map(item => ({
      value: getValue(item),
      label: getLabel(item),
      item: item,
      isUnassigned: false
    }));

    if (showUnassigned && !multiple) {
      opts.unshift({
        value: null,
        label: resolvedUnassignedLabel,
        item: null,
        isUnassigned: true
      });
    }

    return opts;
  });

  // Rendered slice of options: the DOM mounts at most maxVisibleOptions rows.
  // Narrowing the search resets the reveal window; ArrowDown past the end of
  // the slice grows it, so keyboard users can still reach every option.
  // Initial reveal window only; later changes to the prop must not reset it.
  let revealedCount = $state(untrack(() => maxVisibleOptions));
  const visibleOptions = $derived(options.slice(0, revealedCount));
  const hiddenOptionCount = $derived(options.length - visibleOptions.length);

  // Group the rendered slice for display. The keyboard highlight index still
  // refers to visibleOptions, so headers never shift selection.
  const groupedVisibleOptions = $derived.by(() => {
    const groups = [];
    const byLabel = new Map();
    visibleOptions.forEach((opt, index) => {
      const label = groupBy && !opt.isUnassigned ? groupBy(opt.item) : null;
      const key = label || '__ungrouped__';
      let group = byLabel.get(key);
      if (!group) {
        group = { key, label, items: [] };
        byLabel.set(key, group);
        groups.push(group);
      }
      group.items.push({ opt, index });
    });
    return groups;
  });

  $effect(() => {
    // New filter results collapse the reveal window back to the first page.
    void filteredItems;
    revealedCount = maxVisibleOptions;
  });

  function labelFor(item) {
    if (item && item.__unresolved) return item.label;
    return getLabel(item);
  }

  // Unresolved chips carry their raw value in .value; resolved ones go through
  // the picker's getValue. Both removal and the each key must use this so a
  // chip is never identified as undefined. An unresolved value can never
  // collide with a resolved key: it is a value no item's getValue matched.
  function itemKey(item) {
    return itemValue(item);
  }

  function itemValue(item) {
    if (item && item.__unresolved) return item.value;
    return getValue(item);
  }

  // For multi-select: get array of selected items. Values missing from items
  // render as unresolved chips labeled via resolveMissingLabel so a set value
  // never silently disappears from the trigger.
  const selectedItems = $derived.by(() => {
    if (!multiple) return [];
    const valueArray = popoverMode ? (Array.isArray(values) ? values : []) : (Array.isArray(value) ? value : []);
    return valueArray
      .map(v => {
        const found = items.find(item => getValue(item) === v);
        if (found) return found;
        const missingLabel = resolveMissingLabel?.(v);
        return missingLabel ? { __unresolved: true, value: v, label: missingLabel } : null;
      })
      .filter(Boolean);
  });

  // Current number of selected values (multi-select)
  const selectedCount = $derived.by(() => {
    if (!multiple) return 0;
    const valueArray = popoverMode ? values : value;
    return Array.isArray(valueArray) ? valueArray.length : 0;
  });

  // Whether the multi-select cap has been reached
  const atMaxSelections = $derived(
    multiple && maxSelections != null && selectedCount >= maxSelections
  );

  // Track highlighted index for keyboard navigation
  let highlightedIndex = $state(0);

  // Check if an item is selected (multi-select)
  function isItemSelected(itemValue) {
    if (popoverMode && multiple) {
      return Array.isArray(values) && values.includes(itemValue);
    }
    if (!multiple) return value === itemValue;
    return Array.isArray(value) && value.includes(itemValue);
  }

  // Set display value when value changes externally (single-select, combobox mode)
  $effect(() => {
    if (!multiple && !$touchedInput && !popoverMode) {
      if (value != null && showSelectedInTrigger) {
        const item = items.find(i => getValue(i) === value);
        $inputValue = item ? getLabel(item) : (resolveMissingLabel?.(value) ?? '');
      } else {
        $inputValue = '';
      }
    }
  });

  // Auto-open
  $effect(() => {
    if (autoOpen) {
      $open = true;
    }
  });

  function getCreateQuery() {
    return (popoverMode ? popoverSearchTerm : ($inputValue || '')).trim();
  }

  function canCreateCurrentInput() {
    const query = getCreateQuery().toLowerCase();
    if (!allowCreate || !onCreate || query.length === 0) return false;
    return !options.some((opt) => (opt.label ?? '').trim().toLowerCase() === query);
  }

  async function handleCreateOption() {
    const query = getCreateQuery();
    if (!canCreateCurrentInput()) return;
    await onCreate?.(query);
    popoverSearchTerm = '';
    $open = false;
  }

  // Perform selection on an option
  function selectOption(opt) {
    if (multiple) {
      const itemValue = opt.value;
      if (isItemSelected(itemValue)) {
        if (popoverMode) {
          values = (values || []).filter(v => v !== itemValue);
        } else {
          value = (value || []).filter(v => v !== itemValue);
        }
      } else {
        // Enforce the selection cap when adding a new value. Leave the
        // dropdown open so the user can deselect to make room.
        if (maxSelections != null && selectedCount >= maxSelections) {
          return;
        }
        if (popoverMode) {
          values = [...(values || []), itemValue];
        } else {
          value = [...(value || []), itemValue];
        }
      }
      if (popoverMode) {
        popoverSearchTerm = '';
        onChange(values);
      } else {
        $inputValue = '';
        onChange(value);
      }
    } else {
      value = opt.value;
      if (!popoverMode) {
        $inputValue = opt.isUnassigned ? '' : opt.label;
      }
      onSelect(opt.item);
    }
    // Keep the dropdown open while building a multi-selection in popover mode
    // (matches the pre-refactor ItemPicker); single-select always closes.
    if (!(multiple && popoverMode)) {
      // Return focus to the in-modal trigger after selecting so the next Tab
      // continues inside the dialog instead of escaping behind it — the core
      // WI-455 case (e.g. picking an assignee on the create screen).
      restoreFocusToTrigger();
      $open = false;
    }
  }

  // Handle keyboard navigation
  async function handleKeydown(event) {
    // A closed picker owns no keys. Consuming Escape here (preventDefault)
    // would make Modal.svelte's defaultPrevented guard swallow it, so an
    // enclosing dialog could never close while a picker had focus.
    if (!$open) return;

    if (event.key === 'Escape') {
      event.preventDefault();
      // Return focus to the in-modal trigger so the next Tab continues inside
      // the dialog instead of escaping behind it (WI-455).
      restoreFocusToTrigger();
      $open = false;
      if ($selected || multiple) onCancel();
      return;
    }

    // The modal scope handles Tab across the popup and its in-dialog trigger.
    if (event.key === 'Tab') return;

    const totalItems = visibleOptions.length;

    if (event.key === 'ArrowDown') {
      if (totalItems === 0) return;
      event.preventDefault();
      event.stopPropagation();
      highlightViaKeyboard = true;
      if (highlightedIndex === totalItems - 1 && hiddenOptionCount > 0) {
        // Reveal the next page instead of wrapping; the highlight follows.
        revealedCount += maxVisibleOptions;
      }
      highlightedIndex = (highlightedIndex + 1) % visibleOptions.length;
    } else if (event.key === 'ArrowUp') {
      if (totalItems === 0) return;
      event.preventDefault();
      event.stopPropagation();
      highlightViaKeyboard = true;
      highlightedIndex = highlightedIndex === 0 ? totalItems - 1 : highlightedIndex - 1;
    } else if (event.key === 'Enter' || (event.key === ' ' && event.target.tagName !== 'INPUT')) {
      event.preventDefault();
      event.stopPropagation();

      if (event.key === 'Enter' && totalItems === 0 && canCreateCurrentInput()) {
        await handleCreateOption();
        return;
      }

      if (highlightedIndex >= 0 && highlightedIndex < totalItems) {
        selectOption(visibleOptions[highlightedIndex]);
      }
    }
  }

  // Notify callers whenever the dropdown closes. Preserve the legacy
  // single-select cancellation callback for closes without a selection.
  let wasOpen = false;
  $effect(() => {
    const isOpen = $open;
    let focusTimer;
    untrack(() => {
      if (wasOpen && !isOpen) {
        onClose();
        if (!$selected && !multiple) onCancel();
      }
      if (!wasOpen && isOpen) {
        highlightedIndex = 0;
        onOpen();
        activeElementBeforeOpen = document.activeElement;
        if (popoverMode) {
          focusTimer = setTimeout(() => { if ($open) searchInputRef?.focus({ preventScroll: true }); }, 50);
        }
      }
      wasOpen = isOpen;
    });
    return () => clearTimeout(focusTimer);
  });

  // Restore focus after unmount so portalled menus cannot drop Tab navigation
  // outside the owning dialog.
  function restoreFocusToTrigger() {
    const target = activeElementBeforeOpen;
    if (target instanceof HTMLElement && !menuRef?.contains(target)) {
      requestAnimationFrame(() => {
        const active = document.activeElement;
        // Recover focus only when closing the portalled menu left it nowhere
        // useful. A user may already have moved to the next field before this
        // frame runs; never steal focus back from that newer target.
        if (!active || active === document.body || menuRef?.contains(active)) {
          target.focus({ preventScroll: true });
        }
      });
    }
  }

  // Reset highlighted index when the visible options change
  $effect(() => {
    const len = visibleOptions.length;
    if (highlightedIndex >= len) {
      highlightedIndex = Math.max(0, len - 1);
    }
  });

  // Clear selection
  function handleClear(e) {
    e.stopPropagation();
    if (multiple) {
      if (popoverMode) {
        values = [];
        onChange([]);
      } else {
        value = [];
        onChange([]);
      }
    } else {
      value = null;
      if (!popoverMode) {
        $inputValue = '';
        $selected = null;
      }
      onSelect(null);
    }
  }

  // Remove a single item (multi-select)
  function removeItem(e, itemValue) {
    e.stopPropagation();
    if (popoverMode) {
      values = (values || []).filter(v => v !== itemValue);
      onChange(values);
    } else {
      value = (value || []).filter(v => v !== itemValue);
      onChange(value);
    }
  }

  // Focus input and open dropdown (combobox mode)
  let inputRef = $state(null);
  function focusInput() {
    inputRef?.focus();
    $open = true;
  }

  // Search input inside popover dropdown
  let searchInputRef = $state(null);

  // Restore prior focus when leaving the portalled menu to keep dialog Tab flow.
  let activeElementBeforeOpen = null;

  // Reference to dropdown menu for scrolling
  let menuRef = $state(null);

  // Scroll only keyboard highlights: hover scrolling closes the menu. Query
  // option nodes directly rather than menu wrapper children.
  let highlightViaKeyboard = false;

  $effect(() => {
    if (!highlightViaKeyboard || !$open || !menuRef) return;
    const opts = menuRef.querySelectorAll('[data-melt-combobox-option]');
    opts[highlightedIndex]?.scrollIntoView({ block: 'nearest' });
  });

  // Popover mode trigger handler
  function handleTriggerClick() {
    if (disabled) return;
    const opening = !$open;
    if (opening) {
      // Reset before exposing the search input. Clearing from the later open
      // effect can erase text entered immediately after the trigger click.
      popoverSearchTerm = '';
    }
    $open = opening;
  }
</script>

<div class="relative {className}">
  {#if label}
    <label use:melt={$labelEl} class="block text-sm font-medium mb-1" style="color: var(--ds-text);">
      {label}
    </label>
  {/if}

  {#if popoverMode}
    <!-- Popover mode: custom trigger (children) toggles dropdown.
         The melt combobox floats its menu relative to the $input element, so
         the input must have a real bounding box. Lay it invisibly over the
         trigger rather than using type="hidden"/display:none — a zero-size
         anchor sends the portaled dropdown to the viewport origin (WI-403). -->
    <div class="relative">
      <input use:melt={$input} tabindex="-1" aria-hidden="true"
             class="absolute inset-0 w-full h-full opacity-0 pointer-events-none" />
      <div
        role="combobox"
        id={field.id}
        aria-label={ariaLabel}
        aria-labelledby={field.labelledby}
        aria-describedby={field.describedby}
        aria-invalid={field.invalid}
        aria-required={field.ariaRequired || undefined}
        data-testid={triggerTestid}
        tabindex={disabled ? -1 : 0}
        aria-expanded={$open}
        aria-controls={$menu.id}
        aria-haspopup="listbox"
        aria-disabled={disabled}
        onclick={handleTriggerClick}
        onkeydown={(e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handleTriggerClick(); } }}
      >
        {@render children()}
      </div>
    </div>
  {:else if multiple}
    <!-- Multi-select: Container with chips + input (original behavior) -->
    <div
      class="w-full min-h-[38px] {controlSizeClasses('medium')} pr-10 rounded border transition-all duration-200
             focus-within:outline-none focus-within:ring-2 focus-within:ring-ds-border-focused
             disabled:opacity-50 disabled:cursor-not-allowed flex flex-wrap items-center gap-1.5"
      style="background-color: var(--ds-background-input); border-color: var(--ds-border);"
      onclick={focusInput}
      onkeydown={(e) => (e.key === 'Enter' || e.key === ' ') && focusInput()}
      role="button" tabindex="-1"
      data-testid={triggerTestid}
    >
      {#each selectedItems as item (itemKey(item))}
        <div class="inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-xs border"
             style="background-color: var(--ds-surface-raised); border-color: var(--ds-border); color: var(--ds-text);">
          {#if chipSnippet}
            {@render chipSnippet({ item })}
          {:else}
            <span class="font-medium truncate max-w-[150px]" dir="auto">{labelFor(item)}</span>
          {/if}
          <Tooltip content={t('pickers.removeSelection', { label: labelFor(item) })}>
            <button type="button" onclick={(e) => removeItem(e, itemValue(item))}
                    aria-label={t('pickers.removeSelection', { label: labelFor(item) })}
                    class="picker-clear rounded p-0.5 transition-colors" {disabled}>
              <X class="w-3 h-3" style="color: var(--ds-text-subtle);" />
            </button>
          </Tooltip>
        </div>
      {/each}
      <input bind:this={inputRef} use:melt={$input} id={field.id} type="text"
             aria-labelledby={field.labelledby} aria-describedby={field.describedby} aria-invalid={field.invalid} aria-required={field.ariaRequired || undefined}
             data-testid={inputTestid}
             placeholder={selectedItems.length === 0 ? resolvedPlaceholder : ''}
             {disabled} aria-label={ariaLabel} onkeydowncapture={handleKeydown}
             class="min-w-0 basis-[120px] flex-1 px-1 py-0.5 bg-transparent border-0 outline-none text-sm"
             style="color: var(--ds-text);" />
    </div>
    <div class="absolute right-2 top-1/2 transform -translate-y-1/2 flex items-center gap-1 pointer-events-none">
      {#if loading}<Spinner size="sm" />
      {:else}<ChevronDown size={16} class="transition-transform duration-200 {$open ? 'rotate-180' : ''}" style="color: var(--ds-text-subtle);" />{/if}
    </div>
  {:else}
    <!-- Single-select: Input/Trigger (original combobox mode) -->
    <input use:melt={$input} id={field.id} type="text" placeholder={resolvedPlaceholder} {disabled}
           aria-labelledby={field.labelledby} aria-describedby={field.describedby} aria-invalid={field.invalid} aria-required={field.ariaRequired || undefined}
           data-testid={inputTestid}
           aria-label={ariaLabel}
           onkeydowncapture={handleKeydown}
           class="w-full {controlSizeClasses('medium')} pr-16 rounded border transition-all duration-200
                  focus:outline-none focus:ring-2 focus:ring-ds-border-focused
                  disabled:opacity-50 disabled:cursor-not-allowed"
           style="background-color: var(--ds-background-input); border-color: var(--ds-border); color: var(--ds-text);" />
    <div class="absolute right-2 top-1/2 transform -translate-y-1/2 flex items-center gap-1">
      {#if allowClear && value != null && !disabled && showSelectedInTrigger}
        <button type="button" onclick={handleClear}
                class="picker-clear p-0.5 rounded transition-colors" style="color: var(--ds-text-subtle);"
                aria-label={t('pickers.clearSelection')}>
          <X size={14} />
        </button>
      {/if}
      {#if loading}<Spinner size="sm" />
      {:else}<div class="pointer-events-none"><ChevronDown size={16} class="transition-transform duration-200 {$open ? 'rotate-180' : ''}" style="color: var(--ds-text-subtle);" /></div>{/if}
    </div>
  {/if}

  <!-- Dropdown Menu -->
  {#if $open}
    <div bind:this={menuRef} use:melt={$menu}
         use:ownedPopup={{ trigger: () => activeElementBeforeOpen, close: () => { $open = false; }, keepTabStops: keepOpenOnFooterTab }}
         data-testid={menuTestid || 'picker-dropdown'}
         class="fixed z-[70] min-w-[250px] max-w-[calc(100vw-1rem)] rounded border shadow-lg flex flex-col overflow-y-auto overscroll-contain"
         style="background-color: var(--ds-surface-raised); border-color: var(--ds-border);">
      {#if popoverMode}
        <!-- Search input inside dropdown -->
        <div class="p-2 border-b shrink-0" style="border-color: var(--ds-border);">
          <div class="relative">
            <Search size={14} class="absolute left-2.5 top-1/2 -translate-y-1/2" style="color: var(--ds-text-subtle);" />
            <input bind:this={searchInputRef} bind:value={popoverSearchTerm} type="text"
                   data-testid={searchTestid}
                   placeholder={searchPlaceholder || t('pickers.search')}
                   onkeydown={handleKeydown}
                   class="w-full pl-8 pr-3 py-2 rounded text-sm outline-none"
                   style="background-color: var(--ds-background-input); border: 1px solid var(--ds-border); color: var(--ds-text);"
                   aria-autocomplete="list" />
          </div>
        </div>
      {/if}

      {#if loading}
        <div class="p-4 text-center" style="color: var(--ds-text-subtle);">{t('common.loading')}</div>
      {:else if options.length > 0}
        <div role="listbox" data-testid={scrollTestid || 'picker-option-list'} class="min-h-0 max-h-60 overflow-y-auto overscroll-contain">
          {#each groupedVisibleOptions as group (group.key)}
            {#if group.label}
              <div class="px-3 py-2 text-xs font-semibold uppercase tracking-wide" style="background-color: var(--ds-background-neutral); color: var(--ds-text-subtle);">
                {group.label}
              </div>
            {/if}
            {#each group.items as { opt, index } (opt.value ?? 'unassigned')}
              {@const itemSelected = multiple ? isItemSelected(opt.value) : $isSelected(opt)}
              {@const isHighlighted = highlightedIndex === index}
              {@const disabledByMax = atMaxSelections && !itemSelected}
              <div use:melt={$option(opt)} data-option-value={opt.value ?? ''}
                   data-option-id={opt.value ?? ''}
                   data-testid={optionTestid ? optionTestid(opt) : undefined}
                   onclick={() => { if (!disabledByMax) selectOption(opt); }}
                   onmouseenter={() => { highlightViaKeyboard = false; highlightedIndex = index; }}
                   class="px-4 py-3 cursor-pointer border-b last:border-b-0 transition-colors duration-150"
                   style="border-color: var(--ds-border); {disabledByMax ? 'opacity: 0.4; pointer-events: none;' : ''} {itemSelected ? 'background-color: var(--ds-background-selected); color: var(--ds-text);' : isHighlighted ? 'background-color: var(--ds-surface-raised-hovered); color: var(--ds-text);' : 'color: var(--ds-text);'}">
                <div class="flex items-center justify-between">
                  <div class="flex items-center gap-3 flex-1 min-w-0">
                    {#if opt.isUnassigned}
                      <span class="font-medium truncate" style="color: var(--ds-text-subtle);">{resolvedUnassignedLabel}</span>
                    {:else if itemSnippet}
                      {@render itemSnippet({ item: opt.item, isSelected: itemSelected })}
                    {:else}
                      {#if iconSnippet}{@render iconSnippet({ item: opt.item })}{/if}
                      <div class="flex flex-col min-w-0">
                        <span class="font-medium truncate" dir="auto">{opt.label}</span>
                      </div>
                    {/if}
                  </div>
                  {#if itemSelected}<Check class="w-4 h-4 text-ds-interactive flex-shrink-0" />{/if}
                </div>
              </div>
            {/each}
          {/each}
          {#if hiddenOptionCount > 0}
            <div data-testid="picker-more-hint" class="px-4 py-2.5 text-xs text-center border-t" style="border-color: var(--ds-border); color: var(--ds-text-subtle);">
              {t('pickers.showingOfTotal', { shown: visibleOptions.length, total: options.length })}
            </div>
          {/if}
          {#if canCreateCurrentInput()}
            <div role="button" tabindex="0"
                 data-testid="picker-create-option"
                 class="px-4 py-3 cursor-pointer border-t hover:bg-ds-background-neutral-hovered transition-colors duration-150 flex items-center gap-2"
                 style="border-color: var(--ds-border); color: var(--ds-interactive);"
                 onclick={handleCreateOption}
                 onkeydown={(e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handleCreateOption(); } }}>
              {#if createOptionSnippet}{@render createOptionSnippet({ searchQuery: getCreateQuery(), onCreate })}
              {:else if onCreate}<span class="text-sm">+ {t('pickers.createItem', { value: getCreateQuery() })}</span>{/if}
            </div>
          {/if}
        </div>
      {:else if noResultsSnippet && getCreateQuery()}
        <!-- Custom no-results content (for example, inline label creation). -->
        {@render noResultsSnippet({ searchQuery: getCreateQuery(), onCreate: handleCreateOption })}
      {:else if canCreateCurrentInput()}
        <!-- Keep creation discoverable when filtering leaves no options. -->
        <div role="button" tabindex="0"
             class="px-4 py-3 cursor-pointer hover:bg-ds-background-neutral-hovered transition-colors duration-150 flex items-center gap-2"
             style="color: var(--ds-interactive);"
             onclick={handleCreateOption}
             onkeydown={(e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); handleCreateOption(); } }}>
          {#if createOptionSnippet}{@render createOptionSnippet({ searchQuery: getCreateQuery(), onCreate })}
          {:else if onCreate}<span class="text-sm">+ {t('pickers.createItem', { value: getCreateQuery() })}</span>{/if}
        </div>
      {:else if popoverMode && popoverSearchTerm && !loading}
        <!-- No results (popover mode with search) -->
        <div class="p-4 text-center text-sm" style="color: var(--ds-text-subtle);">
          {t('pickers.noResultsFor', { query: popoverSearchTerm })}
        </div>
      {:else if !popoverMode}
        <!-- No results (combobox mode) -->
        <div class="p-4 text-center text-sm" style="color: var(--ds-text-subtle);">
          {t('pickers.noItemsFound')}
        </div>
      {/if}

      {#if footer}
        <div class="border-t" style="border-color: var(--ds-border);">{@render footer()}</div>
      {/if}
    </div>
  {/if}

  <!-- Error State (combobox mode) -->
  {#if error && !popoverMode}
    <div class="absolute z-50 w-full mt-2 rounded border shadow-lg"
         style="background-color: var(--ds-surface-raised); border-color: var(--ds-border);">
      <div class="px-4 py-4 text-center text-sm text-ds-text-danger">{error}</div>
    </div>
  {/if}
</div>

<style>
  .picker-clear:hover {
    background-color: var(--ds-background-neutral-hovered);
  }
</style>
