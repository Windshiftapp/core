<script>
  import { onMount } from 'svelte';
  import ChevronDown from '@lucide/svelte/icons/chevron-down';
  import X from '@lucide/svelte/icons/x';
  import { queryLanguage } from '../api/queryLanguage.js';
  import { t } from '../stores/i18n.svelte.js';
  import { getBuiltinField, BUILTIN_FIELDS } from '../stores/fieldConfig.js';
  import BasePicker from './BasePicker.svelte';
  import { controlSizeClasses } from '../utils/controlSizes.js';
  import { completionFieldToFilterField } from '../utils/qlCompletion.js';

  // 'ql-filter' is sourced from the backend query-language catalog; every
  // other context derives its choices from the shared built-in field catalog's
  // capability for that operation.
  const CONTEXT_CAPABILITIES = {
    'action-write': 'write',
    'action-condition': 'condition',
    'action-trigger': 'updateTrigger',
    'item-field-source': 'itemSource',
    screen: 'screen',
    card: 'card',
    'list-column': 'listColumn',
  };

  const CATEGORY_ORDER = ['basic', 'people', 'dates', 'workflow', 'automation', 'other'];

  let {
    placeholder = '',
    selectedField = $bindable(null),
    disabled = false,
    fieldGroups = null,
    customFieldItems = null,
    // Which capability decides the built-in field choices. Pass fieldGroups
    // when a caller owns a non-work-item catalog (assets).
    context = 'all',
    onSelect = () => {},
    onClear = () => {}
  } = $props();

  const resolvedPlaceholder = $derived(placeholder || t('pickers.selectField'));

  let customFields = $state([]);
  let completionCatalog = $state(null);

  $effect(() => {
    if (customFieldItems !== null) customFields = customFieldItems;
  });

  // Helper to get field translation (handles both object and string formats)
  function getFieldTranslation(fieldKey) {
    const field = t(`pickers.fields.${fieldKey}`);
    if (typeof field === 'object' && field !== null) {
      const f = /** @type {{ name?: string, description?: string }} */ (field);
      return { name: f.name || fieldKey, description: f.description || '' };
    }
    return { name: field || fieldKey, description: '' };
  }

  function translatedName(fieldKey, fallback) {
    const translated = getFieldTranslation(fieldKey).name;
    return translated === fieldKey ? fallback : translated;
  }

  function categoryLabel(categoryKey) {
    return categoryKey && categoryKey !== 'other'
      ? t(`pickers.fieldCategories.${categoryKey}`)
      : null;
  }

  function matchesContext(field, contextName) {
    const capability = CONTEXT_CAPABILITIES[contextName];
    if (!capability) return true;
    if (capability === 'screen') return Boolean(field.capabilities?.screen?.available);
    return Boolean(field.capabilities?.[capability]);
  }

  function fieldDescriptor(field) {
    const fieldKey = field.i18nKey || field.identifier;
    const translated = getFieldTranslation(fieldKey);
    return {
      id: field.identifier,
      name: translated.name === fieldKey ? field.name : translated.name,
      type: field.pickerType || field.type,
      description: translated.description,
      category: field.category || 'workflow',
    };
  }

  function groupDescriptors(fields) {
    const buckets = new Map();
    for (const field of fields) {
      const key = field.category || 'other';
      if (!buckets.has(key)) buckets.set(key, []);
      buckets.get(key).push(field);
    }
    return CATEGORY_ORDER.filter((key) => buckets.has(key)).map((key) => ({
      category: categoryLabel(key),
      fields: buckets.get(key),
    }));
  }

  // Built-in fields grouped by their catalog category.
  const builtinFieldGroups = $derived(
    groupDescriptors(
      BUILTIN_FIELDS.filter((field) => matchesContext(field, context)).map(fieldDescriptor)
    )
  );

  // Catalog-only fields (and operation-specific aliases such as statusId or
  // creator) have no shared picker translation. Keep their distinct catalog
  // identity visible instead of collapsing them onto one built-in label.
  const LABEL_ACRONYMS = new Set(['id', 'url', 'sla', 'api', 'ql', 'scm']);

  function humanizeFieldName(name) {
    return String(name)
      .replace(/([a-z0-9])([A-Z])/g, '$1 $2')
      .split(/[\s_]+/)
      .filter(Boolean)
      .map((word) => {
        const lower = word.toLowerCase();
        if (LABEL_ACRONYMS.has(lower)) return lower.toUpperCase();
        return word.charAt(0).toUpperCase() + word.slice(1);
      })
      .join(' ');
  }

  // Normalize the QL value type to the vocabulary the filter rows render.
  function catalogFilterType(field) {
    const source = field.value_help?.source;
    if (source === 'users' || source === 'teams') return 'user';
    if (source) return 'enum';
    if (field.value_type === 'string') return 'text';
    return field.value_type || 'text';
  }

  function builtinForCatalogField(field) {
    for (const name of [field.name, ...(field.aliases || [])]) {
      const builtin = getBuiltinField(name);
      if (builtin) return builtin;
    }
    return null;
  }

  function qlFieldName(field, builtin) {
    const canonical =
      builtin && (field.name === builtin.identifier || field.name === builtin.i18nKey);
    if (canonical) return translatedName(builtin.i18nKey || builtin.identifier, builtin.name);
    return humanizeFieldName(field.label || field.name);
  }

  // QL filter choices come from the backend catalog, so the picker can never
  // offer a field the generator cannot resolve. Built-in metadata only supplies
  // friendly labels and grouping.
  const qlFieldGroups = $derived.by(() => {
    if (!completionCatalog) return [];
    const descriptors = [];
    for (const field of completionCatalog.fields || []) {
      if (/^cfid_\d+$/i.test(field.name)) continue;
      const builtin = builtinForCatalogField(field);
      descriptors.push({
        ...completionFieldToFilterField(field),
        name: qlFieldName(field, builtin),
        type: catalogFilterType(field),
        category: builtin?.category || 'other',
      });
    }
    return groupDescriptors(descriptors);
  });

  const standardFields = $derived(
    fieldGroups || (context === 'ql-filter' ? qlFieldGroups : builtinFieldGroups)
  );

  // Flatten the grouped catalog for BasePicker, tagging each field with the
  // category header it renders under.
  const fieldItems = $derived.by(() => {
    const items = [];
    for (const group of standardFields) {
      for (const field of group.fields) {
        items.push({ ...field, group: group.category });
      }
    }
    const customGroup = t('pickers.customFields');
    for (const field of customFields) {
      items.push({ ...field, group: customGroup });
    }
    return items;
  });

  onMount(async () => {
    await loadCustomFields();
  });

  async function loadCustomFields() {
    if (customFieldItems) {
      customFields = customFieldItems;
      return;
    }
    try {
      completionCatalog = await queryLanguage.getCatalog();
      customFields = (completionCatalog?.fields || [])
        .filter((field) => /^cfid_\d+$/i.test(field.name))
        .map(completionFieldToFilterField);
    } catch (error) {
      console.error('Failed to load query-language fields:', error);
      customFields = [];
    }
  }

  function handleSelect(field) {
    selectedField = field;
    onSelect(field);
  }

  function clearSelection() {
    selectedField = null;
    onClear();
  }

  function getFieldTypeLabel(type) {
    const labels = {
      text: t('pickers.fieldTypes.text'),
      number: t('pickers.fieldTypes.number'),
      duration: t('pickers.fieldTypes.duration'),
      date: t('pickers.fieldTypes.date'),
      enum: t('pickers.fieldTypes.select'),
      boolean: t('pickers.fieldTypes.boolean'),
      user: t('pickers.fieldTypes.user'),
      reference: t('pickers.fieldTypes.reference'),
      select: t('pickers.fieldTypes.select'),
      multiselect: t('pickers.fieldTypes.select'),
      textarea: t('pickers.fieldTypes.textArea'),
      identifier: t('pickers.fieldTypes.identifier')
    };
    return labels[type] || type;
  }

  function getFieldTypeColor(type) {
    const colors = {
      text: 'bg-ds-accent-blue-subtle text-ds-text-accent-blue',
      number: 'bg-ds-accent-green-subtle text-ds-text-accent-green',
      duration: 'bg-ds-accent-green-subtle text-ds-text-accent-green',
      date: 'bg-ds-accent-purple-subtle text-ds-text-accent-purple',
      enum: 'bg-ds-accent-orange-subtle text-ds-text-accent-orange',
      boolean: 'bg-ds-background-neutral text-ds-text-subtle',
      user: 'bg-ds-accent-teal-subtle text-ds-text-accent-teal',
      reference: 'bg-ds-accent-red-subtle text-ds-text-accent-red',
      select: 'bg-ds-accent-orange-subtle text-ds-text-accent-orange',
      multiselect: 'bg-ds-accent-orange-subtle text-ds-text-accent-orange',
      textarea: 'bg-ds-accent-blue-subtle text-ds-text-accent-blue'
    };
    return colors[type] || 'bg-ds-background-neutral text-ds-text-subtle';
  }
</script>

<BasePicker
  items={fieldItems}
  value={selectedField?.id ?? null}
  placeholder={resolvedPlaceholder}
  {disabled}
  searchFields={['name', 'description']}
  groupBy={(field) => field.group}
  getValue={(field) => field.id}
  getLabel={(field) => field.name}
  optionTestid={(opt) => `field-option-${opt.value}`}
  searchTestid="field-selector-search"
  searchPlaceholder={t('pickers.searchFields')}
  menuTestid="field-selector-menu"
  scrollTestid="field-selector-scroll"
  onSelect={handleSelect}
>
  {#snippet children()}
    <div
      data-testid="field-selector-trigger"
      aria-disabled={disabled}
      class="w-full flex items-center justify-between {controlSizeClasses('medium')} border rounded transition-colors"
      style="border-color: var(--ds-border); background-color: {disabled ? 'var(--ds-background-neutral)' : 'var(--ds-surface)'}; {disabled ? 'opacity: 0.5; cursor: not-allowed;' : ''}"
    >
      {#if selectedField}
        <div class="flex items-center gap-2 flex-1 min-w-0">
          <span class="font-medium truncate" data-testid="field-selector-value" style="color: var(--ds-text);">{selectedField.name}</span>
          <span class="text-xs px-1.5 py-0.5 rounded {getFieldTypeColor(selectedField.type)}">
            {getFieldTypeLabel(selectedField.type)}
          </span>
          {#if selectedField.isCustom}
            <span class="text-xs px-1.5 py-0.5 rounded bg-ds-accent-purple-subtle text-ds-text-accent-purple">{t('pickers.custom')}</span>
          {/if}
        </div>
        <div class="flex items-center gap-1">
          <button
            type="button"
            onclick={(e) => { e.stopPropagation(); clearSelection(); }}
            class="p-1 rounded transition-colors hover-bg"
            title={t('pickers.clearSelection')}
          >
            <X class="w-4 h-4" style="color: var(--ds-text-subtle);" />
          </button>
          <ChevronDown class="w-4 h-4" style="color: var(--ds-text-subtle);" />
        </div>
      {:else}
        <span style="color: var(--ds-text-subtle);">{resolvedPlaceholder}</span>
        <ChevronDown class="w-4 h-4" style="color: var(--ds-text-subtle);" />
      {/if}
    </div>
  {/snippet}

  {#snippet itemSnippet({ item: field })}
    <div class="flex-1 min-w-0">
      <div class="flex items-center gap-2">
        <span class="font-medium" style="color: var(--ds-text);">{field.name}</span>
        <span class="text-xs px-1.5 py-0.5 rounded {getFieldTypeColor(field.type)}">
          {getFieldTypeLabel(field.type)}
        </span>
        {#if field.isCustom}
          <span class="text-xs px-1.5 py-0.5 rounded bg-ds-accent-purple-subtle text-ds-text-accent-purple">{t('pickers.custom')}</span>
        {/if}
      </div>
      {#if field.description}
        <p class="text-xs mt-0.5" style="color: var(--ds-text-subtle);">{field.description}</p>
      {/if}
    </div>
  {/snippet}

  {#snippet noResultsSnippet({ searchQuery })}
    <div class="p-4 text-center text-sm" style="color: var(--ds-text-subtle);">
      {t('pickers.noFieldsFound', { query: searchQuery })}
    </div>
  {/snippet}
</BasePicker>

<style>
  .hover-bg:hover {
    background-color: var(--ds-background-neutral-hovered);
  }
</style>
