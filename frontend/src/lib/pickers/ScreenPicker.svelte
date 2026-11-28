<script>
  import { BasePicker } from '.';
  import Layout from '@lucide/svelte/icons/layout';
  import { t } from '../stores/i18n.svelte.js';

  let {
    value = $bindable(null),
    items = [],
    placeholder = '',
    defaultScreenId = null,
    unassignedLabel: customUnassignedLabel = null,
    disabled = false,
    class: className = '',
    onSelect = () => {},
    onCancel = () => {}
  } = $props();

  const resolvedPlaceholder = $derived(placeholder || t('pickers.selectScreen'));

  function isDefaultSystemScreen(screen) {
    return Boolean(screen?.builtin_key);
  }

  // Prefer the server-resolved display value: it covers built-in names in the
  // request locale and an admin's rename (display-name override). Otherwise
  // built-in screens resolve from the locale by builtin key, then the stored value.
  function getScreenDisplayValue(screen, field) {
    const serverValue = screen?.[`display_${field}`];
    if (serverValue) return serverValue;
    if (isDefaultSystemScreen(screen)) {
      const key = `screensPage.defaults.${screen.builtin_key}.${field}`;
      const translated = t(key);
      if (translated !== key) return translated;
    }
    return screen?.[field] || '';
  }

  // Get the default screen name for the "Default" option label
  const defaultScreenName = $derived(() => {
    if (!defaultScreenId) return '';
    const screen = items.find(s => s.id === defaultScreenId);
    return screen ? getScreenDisplayValue(screen, 'name') : '';
  });

  // Dynamic label for the unassigned/default option (custom label takes precedence)
  const unassignedLabel = $derived(
    customUnassignedLabel
      ? customUnassignedLabel
      : defaultScreenId && defaultScreenName()
        ? `${t('common.default')} (${defaultScreenName()})`
        : t('common.default')
  );
</script>

<BasePicker
  bind:value
  {items}
  placeholder={resolvedPlaceholder}
  {disabled}
  class={className}
  showUnassigned={true}
  {unassignedLabel}
  searchFields={['name', 'description']}
  getValue={(screen) => screen?.id}
  getLabel={(screen) => getScreenDisplayValue(screen, 'name')}
  {onSelect}
  {onCancel}
>
  {#snippet itemSnippet({ item: screen, isSelected })}
    <div class="flex items-center gap-3 flex-1 min-w-0">
      <!-- Screen Icon -->
      <div class="flex-shrink-0">
        <div class="w-7 h-7 rounded flex items-center justify-center" style="background: var(--ds-background-neutral); color: var(--ds-text-subtle);">
          <Layout class="w-4 h-4" />
        </div>
      </div>

      <!-- Screen Info -->
      <div class="flex flex-col min-w-0">
        <span class="font-medium truncate">{getScreenDisplayValue(screen, 'name')}</span>
        {#if getScreenDisplayValue(screen, 'description')}
          <span class="text-xs truncate" style="color: var(--ds-text-subtle);">{getScreenDisplayValue(screen, 'description')}</span>
        {/if}
      </div>
    </div>
  {/snippet}
</BasePicker>
