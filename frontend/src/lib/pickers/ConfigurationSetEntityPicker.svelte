<script>
  import Search from '@lucide/svelte/icons/search';
  import Plus from '@lucide/svelte/icons/plus';
  import X from '@lucide/svelte/icons/x';
  import AlertCircle from '@lucide/svelte/icons/alert-circle';
  import { priorityIconMap } from '../utils/icons.js';
  import ItemTypeIcon from '../components/ItemTypeIcon.svelte';
  import { t } from '../stores/i18n.svelte.js';
  import { confirm } from '../composables/useConfirm.js';
  import { isGenericSubtaskType } from '../utils/hierarchy.js';
  import { objectDisplayName } from '../utils/systemLabels.js';
  import Input from '../components/Input.svelte';

  // Entity type determines rendering behavior
  let {
    entityType = 'priorities', // 'priorities' | 'item-types' | 'workspaces'
    allEntities = [],
    selectedIds = [],
    configurationSetId = null, // For conflict detection
    entityAssignments = {}, // Maps entity ID to other config sets (for workspaces)
    onchange
  } = $props();

  let searchQuery = $state('');

  function entityDisplayName(entity) {
    if (entityType === 'item-types') return objectDisplayName(entity, 'item_type');
    if (entityType === 'priorities') return objectDisplayName(entity, 'priority');
    return entity?.name || '';
  }

  // Filter entities by search query
  const filteredEntities = $derived(allEntities.filter(entity => {
    const name = entityDisplayName(entity);
    const key = entity.key || '';
    const description = entity.description || '';
    const query = searchQuery.toLowerCase();
    return name.toLowerCase().includes(query) ||
           key.toLowerCase().includes(query) ||
           description.toLowerCase().includes(query);
  }));

  // Split into assigned and available
  const assignedEntities = $derived(filteredEntities.filter(e => selectedIds.includes(e.id)));
  const availableEntities = $derived(filteredEntities.filter(e => !selectedIds.includes(e.id)));

  async function addEntity(entityId) {
    // Check for conflicts (workspaces assigned elsewhere)
    if (entityAssignments[entityId]) {
      const confirmed = await confirm({
        title: t('common.confirm'),
        message: t('pickers.entityAlreadyAssigned', { label: getEntityLabel() }),
        confirmText: t('common.confirm'),
        cancelText: t('common.cancel'),
        variant: 'warning'
      });
      if (!confirmed) return;
    }
    onchange?.([...selectedIds, entityId]);
  }

  function removeEntity(entityId) {
    onchange?.(selectedIds.filter(id => id !== entityId));
  }

  function getEntityLabel() {
    switch (entityType) {
      case 'priorities': return t('common.priority');
      case 'item-types': return t('pickers.itemType');
      case 'workspaces': return t('workspaces.workspace');
      default: return t('common.item');
    }
  }

  function getEntityLabelPlural() {
    switch (entityType) {
      case 'priorities': return t('pickers.priorities');
      case 'item-types': return t('pickers.itemTypes');
      case 'workspaces': return t('workspaces.title');
      default: return t('common.items');
    }
  }
</script>

<div class="space-y-4">
  <!-- Search input -->
  <div class="relative">
    <Search class="absolute left-3 top-1/2 -translate-y-1/2 w-4 h-4" style="color: var(--ds-icon-subtle);" />
    <Input
      dataTestid={`${entityType}-search`}
      type="text"
      placeholder={t('pickers.searchEntities', { entities: getEntityLabelPlural() })}
      bind:value={searchQuery}
      class="pl-9"
      size="small"
    />
  </div>

  <!-- Assigned entities -->
  <div>
    <h4 class="text-sm font-medium mb-2" style="color: var(--ds-text);">
      {t('pickers.assigned')} ({assignedEntities.length})
    </h4>
    {#if assignedEntities.length === 0}
      <div class="p-4 text-center border rounded-lg" style="border-color: var(--ds-border); color: var(--ds-text-subtle);">
        {t('pickers.noEntitiesAssigned', { entities: getEntityLabelPlural() })}
      </div>
    {:else}
      <div class="border rounded-lg" style="border-color: var(--ds-border);">
        {#each assignedEntities as entity, i}
          <div
            data-testid={`${entityType}-assigned-${entity.id}`}
            class="flex items-center justify-between p-3"
            style="background-color: var(--ds-surface);{i > 0 ? ' border-top: 1px solid var(--ds-border);' : ''}"
          >
            <div class="flex items-center gap-3 min-w-0">
              {#if entityType === 'priorities' || entityType === 'item-types'}
                {#if entityType === 'item-types'}
                  <ItemTypeIcon itemType={entity} />
                {:else}
                  <div
                    class="w-6 h-6 rounded flex items-center justify-center flex-shrink-0"
                    style="background-color: {(entity.color || '#3b82f6') + '20'};"
                  >
                    {#if entity.icon && priorityIconMap[entity.icon]}
                      {@const EntityIcon = priorityIconMap[entity.icon]}
                      <EntityIcon class="w-4 h-4" style="color: {entity.color || '#3b82f6'};" />
                    {:else}
                      <span style="color: {entity.color || '#3b82f6'}; font-size: 12px;" class="font-medium">
                        {entityDisplayName(entity).charAt(0) || '?'}
                      </span>
                    {/if}
                  </div>
                {/if}
              {/if}
              <div class="min-w-0">
                <div class="font-medium text-sm truncate" style="color: var(--ds-text);">
                  {entityDisplayName(entity)}
                </div>
                {#if entityType === 'workspaces' && entity.key}
                  <div class="text-xs truncate" style="color: var(--ds-text-subtle);">
                    {entity.key}
                  </div>
                {:else if entityType === 'item-types' && entity.hierarchy_level !== undefined}
                  <div class="text-xs" style="color: var(--ds-text-subtle);">
                    {isGenericSubtaskType(entity)
                      ? t('items.genericSubtaskLevelLabel')
                      : `${t('pickers.level')} ${entity.hierarchy_level}`}
                  </div>
                {/if}
              </div>
            </div>
            <button
              data-testid={`${entityType}-remove-${entity.id}`}
              type="button"
              onclick={() => removeEntity(entity.id)}
              class="p-1 rounded hover-danger transition-colors flex-shrink-0"
              style="color: var(--ds-text-subtle);"
              title={t('common.remove')}
            >
              <X class="w-4 h-4" />
            </button>
          </div>
        {/each}
      </div>
    {/if}
  </div>

  <!-- Available entities -->
  <div>
    <h4 class="text-sm font-medium mb-2" style="color: var(--ds-text);">
      {t('pickers.available')} ({availableEntities.length})
    </h4>
    {#if availableEntities.length === 0}
      <div class="p-4 text-center border rounded-lg" style="border-color: var(--ds-border); color: var(--ds-text-subtle);">
        {#if searchQuery}
          {t('pickers.noEntitiesMatchSearch', { entities: getEntityLabelPlural() })}
        {:else}
          {t('pickers.allEntitiesAssigned', { entities: getEntityLabelPlural() })}
        {/if}
      </div>
    {:else}
      <div class="border rounded-lg max-h-60 overflow-y-auto" style="border-color: var(--ds-border);">
        {#each availableEntities as entity, i}
          {@const otherAssignment = entityAssignments[entity.id]}
          <div
            data-testid={`${entityType}-available-${entity.id}`}
            class="flex items-center justify-between p-3"
            style="background-color: var(--ds-surface);{i > 0 ? ' border-top: 1px solid var(--ds-border);' : ''}"
          >
            <div class="flex items-center gap-3 min-w-0 flex-1">
              {#if entityType === 'priorities' || entityType === 'item-types'}
                {#if entityType === 'item-types'}
                  <ItemTypeIcon itemType={entity} />
                {:else}
                  <div
                    class="w-6 h-6 rounded flex items-center justify-center flex-shrink-0"
                    style="background-color: {(entity.color || '#3b82f6') + '20'};"
                  >
                    {#if entity.icon && priorityIconMap[entity.icon]}
                      {@const EntityIcon = priorityIconMap[entity.icon]}
                      <EntityIcon class="w-4 h-4" style="color: {entity.color || '#3b82f6'};" />
                    {:else}
                      <span style="color: {entity.color || '#3b82f6'}; font-size: 12px;" class="font-medium">
                        {entityDisplayName(entity).charAt(0) || '?'}
                      </span>
                    {/if}
                  </div>
                {/if}
              {/if}
              <div class="min-w-0 flex-1">
                <div class="font-medium text-sm truncate" style="color: var(--ds-text);">
                  {entityDisplayName(entity)}
                </div>
                {#if entityType === 'workspaces' && entity.key}
                  <div class="text-xs truncate" style="color: var(--ds-text-subtle);">
                    {entity.key}
                  </div>
                {:else if entityType === 'item-types' && entity.hierarchy_level !== undefined}
                  <div class="text-xs" style="color: var(--ds-text-subtle);">
                    {isGenericSubtaskType(entity)
                      ? t('items.genericSubtaskLevelLabel')
                      : `${t('pickers.level')} ${entity.hierarchy_level}`}
                  </div>
                {/if}
              </div>
              {#if otherAssignment}
                <div class="flex items-center gap-1 text-xs px-2 py-1 rounded flex-shrink-0" style="background-color: var(--ds-surface-warning); color: var(--ds-text-warning);">
                  <AlertCircle class="w-3 h-3" />
                  <span class="truncate max-w-32">{t('pickers.inConfigSet', { name: otherAssignment.configSetName })}</span>
                </div>
              {/if}
            </div>
            <button
              data-testid={`${entityType}-add-${entity.id}`}
              type="button"
              onclick={() => addEntity(entity.id)}
              class="p-1 rounded hover:bg-ds-accent-blue-subtle transition-colors flex-shrink-0 ml-2"
              style="color: var(--ds-interactive);"
              title={t('common.add')}
            >
              <Plus class="w-4 h-4" />
            </button>
          </div>
        {/each}
      </div>
    {/if}
  </div>
</div>
