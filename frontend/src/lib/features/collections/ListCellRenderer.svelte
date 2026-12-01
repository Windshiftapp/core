<script>
  import { t } from '../../stores/i18n.svelte.js';
  import { collectionEditorOptions } from '../../stores/collectionEditorOptions.svelte.js';
  import { collectionFieldLinks } from '../../stores/collectionFieldLinks.svelte.js';
  import { items } from '../../api/items.js';
  import { updateCustomFieldValue } from '../../utils/customFieldValueUpdates.js';
  import InlineFieldEditor from '../../editors/InlineFieldEditor.svelte';
  import ItemPicker from '../../pickers/ItemPicker.svelte';
  import UserPicker from '../../pickers/UserPicker.svelte';
  import MilestoneCombobox from '../../pickers/MilestoneCombobox.svelte';
  import ItemKey from '../../components/ItemKey.svelte';
  import Link from '../../components/Link.svelte';
  import ColorDot from '../../components/ColorDot.svelte';
  import Checkbox from '../../components/Checkbox.svelte';
  import ListCustomFieldCell from './ListCustomFieldCell.svelte';
  import Calendar from '@lucide/svelte/icons/calendar';
  import User from '@lucide/svelte/icons/user';
  import Target from '@lucide/svelte/icons/target';
  import FolderKanban from '@lucide/svelte/icons/folder-kanban';
  import ItemTypeIcon from '../../components/ItemTypeIcon.svelte';
  import { formatDate, formatDateOnly, formatDateTimeLocale } from '../../utils/dateFormatter.js';
  import { durationToString } from '../../utils/timeUtils.js';
  import {
    priorityPickerConfig as priorityConfig,
    projectPickerConfig as projectConfig,
  } from '../../pickers/pickerConfigs.js';
  import UserCellValue from './UserCellValue.svelte';
  import IterationCellEditor from './IterationCellEditor.svelte';
  import MilestoneCellValue from './MilestoneCellValue.svelte';
  import ItemStatusPicker from '../../pickers/ItemStatusPicker.svelte';
  import { objectDisplayName } from '../../utils/systemLabels.js';
  import { itemModalStore } from '../../stores/itemModalStore.svelte.js';
  import { useCollectionReferenceDisplay } from './collectionReferenceDisplay.svelte.js';

  let {
    item,
    column,
    workspace,
    canEdit = true,
    statuses: statusesProp = [],
    statusCategories: statusCategoriesProp = [],
    priorities: prioritiesProp = [],
    milestones = [],
    iterations = [],
    users = [],
    projects = [],
    itemTypes = [],
    customFieldDefinitions = [],
    onitemUpdated = undefined,
    onupdateError = undefined,
    // Rendered before the item key in the Key column. The tree view uses it for
    // the parent-reference chip so the parent context cannot push a row's
    // leading type icon and title past its children's.
    keyBefore = null,
    // The title opens the item unless the row is selecting instead of opening.
    titleLink = true,
  } = $props();

  // Collection results share one reactive display source; other list and
  // tree hosts keep passing their own catalogs.
  const referenceDisplay = useCollectionReferenceDisplay();
  let statuses = $derived(referenceDisplay?.statuses ?? statusesProp);
  let statusCategories = $derived(referenceDisplay?.statusCategories ?? statusCategoriesProp);
  let priorities = $derived(referenceDisplay?.priorities ?? prioritiesProp);

  // Get the field definition for custom fields
  let fieldDefinition = $derived(
    column.field_type === 'custom'
      ? customFieldDefinitions.find(f => String(f.id) === column.field_identifier)
      : null
  );

  // Never use page-level editable options for a row in a mixed-workspace
  // collection. The cache is keyed by the owning workspace and each family is
  // loaded only when its picker first opens.
  let editorOptions = $derived(collectionEditorOptions.get(item.workspace_id));
  let fieldLinks = $derived(
    fieldDefinition?.field_type === 'linking'
      ? collectionFieldLinks.getFieldLinks(item.id, fieldDefinition.id, fieldDefinition.options)
      : [],
  );

  // The title opens the item like the board card and the item key. Inline
  // editing stays in the detail view so a click never starts a rename.
  let itemHref = $derived.by(() => {
    const wsId = item?.workspace_id ?? workspace?.id;
    return item?.id != null && wsId != null ? `/workspaces/${wsId}/items/${item.id}` : null;
  });

  function openItem(event) {
    event.preventDefault();
    event.stopPropagation();
    itemModalStore.open(item.id, item.workspace_id ?? workspace?.id ?? null);
  }

  async function reloadFieldLinks(change) {
    await collectionFieldLinks.refreshForItems([item.id, ...(change?.itemIds || [])]);
  }

  // Get custom field value from item
  function getCustomFieldValue(item, fieldIdentifier) {
    if (!item.custom_field_values) return null;
    return item.custom_field_values[fieldIdentifier] ?? null;
  }

  // Handle item updates
  async function handleItemUpdate(field, value, fields = null) {
    try {
      const updatedItem = field === 'status_id'
        ? await items.transition(item.id, value, fields)
        : await items.update(item.id, { [field]: value });
      onitemUpdated?.({ item: updatedItem, field, value });
    } catch (error) {
      // A screen modal owns its errors so it can render screen_required fields
      // inline; direct moves surface through the caller's error handler.
      if (fields) throw error;
      onupdateError?.({ error: error.message, field, value });
    }
  }

  // Custom field updates merge per field server-side; only the edited field
  // is sent.
  async function handleCustomFieldUpdate(fieldIdentifier, value) {
    try {
      const updatedItem = await updateCustomFieldValue(item.id, fieldIdentifier, value);
      onitemUpdated?.({ item: updatedItem, field: fieldIdentifier, value });
    } catch (error) {
      onupdateError?.({ error: error.message, field: fieldIdentifier, value });
    }
  }

  // Handle task checkbox toggle. Personal tasks are workflow-less, so the
  // permitted transition endpoint toggles between the globally stable Open and
  // Done statuses, matching the mobile and personal views.
  async function toggleTaskStatus(isCompleted) {
    const PERSONAL_STATUS_OPEN = 1;
    const PERSONAL_STATUS_DONE = 3;
    try {
      const updatedItem = await items.transition(item.id, isCompleted ? PERSONAL_STATUS_DONE : PERSONAL_STATUS_OPEN);
      item = { ...item, status_id: updatedItem.status_id, status_name: updatedItem.status_name };
      onitemUpdated?.({ item, field: 'status', value: updatedItem.status_id });
    } catch (error) {
      onupdateError?.({ error: error.message, field: 'status', value: isCompleted });
    }
  }

</script>

{#if column.field_type === 'workspace'}
  <span class="block truncate text-sm" style="color: var(--ds-text);" title={workspace?.name || item.workspace_name || ''}>
    {workspace?.name || item.workspace_name || '-'}
  </span>

{:else if column.field_type === 'system'}
  {#if column.field_identifier === 'key'}
    <!-- Item Key, with the tree's parent reference in front when present -->
    <div class="flex items-center gap-1.5 min-w-0">
      {#if keyBefore}{@render keyBefore({ item })}{/if}
      <ItemKey
        {item}
        {workspace}
        dataTestid={`list-cell-key-${item.id}`}
      />
    </div>

  {:else if column.field_identifier === 'title'}
    <!-- Title with type icon -->
    <div class="flex items-center gap-2 min-w-0">
      {#if item.item_type_icon || item.item_type_id}
        {@const itemType = item.item_type_id
          ? itemTypes.find((type) => type.id === item.item_type_id) ?? null
          : null}
        {#if item.item_type_icon || itemType}
          <ItemTypeIcon
            {itemType}
            icon={item.item_type_icon}
            color={item.item_type_color}
            title={objectDisplayName(itemType ?? { id: item.item_type_id, name: item.item_type_name }, 'item_type') || undefined}
            testId={`list-cell-type-icon-${item.id}`}
          />
        {/if}
      {/if}
      <div class="flex-1 min-w-0" data-testid={`workspace-item-title-${item.id}`}>
        {#if titleLink && itemHref}
          <Link
            href={itemHref}
            onClick={openItem}
            class="text-sm line-clamp-2 hover:underline text-ds-text"
            title={item.title}
          >
            {item.title}
          </Link>
        {:else}
          <span class="text-sm line-clamp-2" dir="auto" style="color: var(--ds-text);">{item.title}</span>
        {/if}
      </div>
    </div>

  {:else if column.field_identifier === 'status'}
    <!-- Status / Task Checkbox -->
    {#if item.is_task}
      {@const taskDone = item.status_id === 3 || [...editorOptions.statuses, ...statuses].some((s) => s.id === item.status_id && s.is_completed)}
      <Checkbox
        checked={taskDone}
        onchange={(checked) => toggleTaskStatus(checked)}
        label={taskDone ? 'Done' : 'Todo'}
        size="small"
        disabled={!canEdit}
      />
    {:else}
      <ItemStatusPicker
        itemId={item.id}
        workspaceId={item.workspace_id}
        statusId={item.status_id}
        statusName={item.status_name}
        {statuses}
        {statusCategories}
        {canEdit}
        onselect={(statusId, fields) => handleItemUpdate('status_id', statusId, fields)}
      />
    {/if}

  {:else if column.field_identifier === 'priority'}
    <!-- Priority -->
    {@const selectedPriority = [...editorOptions.priorities, ...priorities].find(p => p.id === item.priority_id) || (item.priority_name ? { name: item.priority_name, color: item.priority_color } : null)}
    {#if canEdit}
      <ItemPicker
        value={item.priority_id}
        items={editorOptions.priorities}
        loading={editorOptions.loading.priorities}
        config={priorityConfig}
        placeholder="Select priority"
        showUnassigned={true}
        unassignedLabel="No priority"
        allowClear={true}
        onOpen={() => collectionEditorOptions.load(item.workspace_id, 'priorities')}
        onSelect={async (selected) => {
          const priorityId = selected?.id || null;
          await handleItemUpdate('priority_id', priorityId);
        }}
      >
        {#snippet children()}
          {#if selectedPriority}
            <span
              class="w-full flex items-center justify-start gap-2 text-sm text-left cursor-pointer"
              style="color: {selectedPriority.color || 'var(--ds-text-subtle)'};"
            >
              <ColorDot color={selectedPriority.color} />
              {objectDisplayName(selectedPriority, 'priority')}
            </span>
          {:else}
            <span
              class="w-full flex items-center justify-start gap-2 text-sm text-left cursor-pointer"
              style="color: var(--ds-text-subtle);"
            >
              {t('pickers.selectPriority')}
            </span>
          {/if}
        {/snippet}
      </ItemPicker>
    {:else}
      {#if selectedPriority}
        <span class="flex items-center gap-2 text-sm" style="color: {selectedPriority.color || 'var(--ds-text-subtle)'};">
          <ColorDot color={selectedPriority.color} />
          {objectDisplayName(selectedPriority, 'priority')}
        </span>
      {:else}
        <span class="text-sm" style="color: var(--ds-text-subtle);">-</span>
      {/if}
    {/if}

  {:else if column.field_identifier === 'assignee'}
    <!-- Assignee -->
    {@const assignee = [...editorOptions.users, ...users].find(u => u.id === item.assignee_id)}
    {#if canEdit}
      <UserPicker
        value={item.assignee_id}
        placeholder="Assign"
        showUnassigned={true}
        users={editorOptions.users}
        loading={editorOptions.loading.users}
        onOpen={() => collectionEditorOptions.load(item.workspace_id, 'users')}
        onSelect={async (selectedUser) => {
          const userId = selectedUser?.id || null;
          await handleItemUpdate('assignee_id', userId);
        }}
      >
        {#snippet children()}
          {#if assignee}
            <UserCellValue user={assignee} interactive testId={`list-cell-assignee-${item.id}`} />
          {:else}
            <span class="flex items-center gap-2 text-sm cursor-pointer" style="color: var(--ds-text-subtle);" data-testid={`list-cell-assignee-${item.id}`}>
              <User class="w-4 h-4" />
              {t('pickers.assignee')}
            </span>
          {/if}
        {/snippet}
      </UserPicker>
    {:else}
      {#if assignee}
        <UserCellValue user={assignee} />
      {:else if item.assignee_name}
        <UserCellValue fallbackName={item.assignee_name} />
      {:else}
        <span class="text-sm" style="color: var(--ds-text-subtle);">-</span>
      {/if}
    {/if}

  {:else if column.field_identifier === 'milestone'}
    <!-- Milestones (multi) -->
    {@const itemMs = item.milestones || []}
    {@const itemMsIds = itemMs.map(m => m.id)}
    {#if canEdit}
      <MilestoneCombobox
        multiple={true}
        value={itemMsIds}
        workspaceId={item.workspace_id}
        milestones={editorOptions.milestones}
        loading={editorOptions.loading.milestones}
        onOpen={() => collectionEditorOptions.load(item.workspace_id, 'milestones')}
        placeholder={t('pickers.selectMilestones')}
        onSelect={async ({ ids }) => {
          await handleItemUpdate('milestone_ids', ids);
        }}
      >
        {#snippet children()}
          {#if itemMs.length === 0}
            <span class="flex items-center gap-2 text-sm cursor-pointer" style="color: var(--ds-text-subtle);">
              <Target class="w-4 h-4" />
              {t('pickers.selectMilestones')}
            </span>
          {:else}
            <MilestoneCellValue milestones={itemMs} interactive />
          {/if}
        {/snippet}
      </MilestoneCombobox>
    {:else}
      {#if itemMs.length === 0}
        <span class="text-sm" style="color: var(--ds-text-subtle);">-</span>
      {:else}
        <MilestoneCellValue milestones={itemMs} />
      {/if}
    {/if}

  {:else if column.field_identifier === 'iteration'}
    <!-- Iteration -->
    {@const iteration = [...editorOptions.iterations, ...iterations].find(i => i.id === item.iteration_id) || (item.iteration_name ? { name: item.iteration_name, is_global: false } : null)}
    <IterationCellEditor
      {canEdit}
      value={item.iteration_id}
      {iteration}
      items={editorOptions.iterations}
      loading={editorOptions.loading.iterations}
      selectPrompt={t('items.selectIteration')}
      onOpen={() => collectionEditorOptions.load(item.workspace_id, 'iterations')}
      onSelect={async (selected) => {
        const iterationId = selected?.id || null;
        await handleItemUpdate('iteration_id', iterationId);
      }}
    />

  {:else if column.field_identifier === 'due_date'}
    <!-- Due Date -->
    {#if canEdit}
      <InlineFieldEditor
        {item}
        field="due_date"
        fieldType="date"
        placeholder="Set due date"
        onitemUpdated={(detail) => onitemUpdated?.(detail)}
        onupdateError={(detail) => onupdateError?.(detail)}
      />
    {:else}
      <div class="flex items-center gap-1 text-sm whitespace-nowrap" style="color: var(--ds-text-subtle);">
        <Calendar class="w-4 h-4 flex-shrink-0" />
        {item.due_date ? formatDateOnly(item.due_date) : '-'}
      </div>
    {/if}

  {:else if column.field_identifier === 'start_date'}
    <!-- Start Date -->
    {#if canEdit}
      <InlineFieldEditor
        {item}
        field="start_date"
        fieldType="date"
        placeholder={t('items.setField', { field: t('common.startDate').toLowerCase() })}
        onitemUpdated={(detail) => onitemUpdated?.(detail)}
        onupdateError={(detail) => onupdateError?.(detail)}
      />
    {:else}
      <div class="flex items-center gap-1 text-sm whitespace-nowrap" style="color: var(--ds-text-subtle);">
        <Calendar class="w-4 h-4 flex-shrink-0" />
        {item.start_date ? formatDateOnly(item.start_date) : '-'}
      </div>
    {/if}

  {:else if column.field_identifier === 'end_date'}
    <!-- End Date -->
    {#if canEdit}
      <InlineFieldEditor
        {item}
        field="end_date"
        fieldType="date"
        placeholder={t('items.setField', { field: t('common.endDate').toLowerCase() })}
        onitemUpdated={(detail) => onitemUpdated?.(detail)}
        onupdateError={(detail) => onupdateError?.(detail)}
      />
    {:else}
      <div class="flex items-center gap-1 text-sm whitespace-nowrap" style="color: var(--ds-text-subtle);">
        <Calendar class="w-4 h-4 flex-shrink-0" />
        {item.end_date ? formatDateOnly(item.end_date) : '-'}
      </div>
    {/if}

  {:else if column.field_identifier === 'story_points'}
    <!-- Story Points -->
    {#if canEdit}
      <InlineFieldEditor
        {item}
        field="story_points"
        fieldType="number"
        placeholder={t('items.setField', { field: t('items.storyPoints').toLowerCase() })}
        onitemUpdated={(detail) => onitemUpdated?.(detail)}
        onupdateError={(detail) => onupdateError?.(detail)}
      />
    {:else}
      <span class="text-sm tabular-nums" style="color: var(--ds-text-subtle);">
        {item.story_points ?? '-'}
      </span>
    {/if}

  {:else if column.field_identifier === 'estimate'}
    <!-- Estimate (stored in minutes, shown as a duration) -->
    {#if canEdit}
      <InlineFieldEditor
        {item}
        field="estimate_minutes"
        fieldType="duration"
        placeholder={t('items.setField', { field: t('items.estimate').toLowerCase() })}
        onitemUpdated={(detail) => onitemUpdated?.(detail)}
        onupdateError={(detail) => onupdateError?.(detail)}
      />
    {:else}
      <span class="text-sm" style="color: var(--ds-text-subtle);">
        {item.estimate_minutes != null && item.estimate_minutes > 0
          ? durationToString(item.estimate_minutes, { withDays: true })
          : '-'}
      </span>
    {/if}

  {:else if column.field_identifier === 'created_at'}
    <!-- Created Date (always read-only) -->
    <div class="flex items-center gap-1 text-sm whitespace-nowrap" style="color: var(--ds-text-subtle);">
      <Calendar class="w-4 h-4 flex-shrink-0" />
      {formatDate(item.created_at) || '-'}
    </div>

  {:else if column.field_identifier === 'updated_at'}
    <!-- Updated timestamp (always read-only) -->
    <div class="text-sm whitespace-nowrap" style="color: var(--ds-text-subtle);">
      {formatDateTimeLocale(item.updated_at) || '-'}
    </div>

  {:else if column.field_identifier === 'project'}
    <!-- Project -->
    {@const project = [...editorOptions.projects, ...projects].find(p => p.id === item.project_id) || (item.project_name ? { name: item.project_name } : null)}
    {#if canEdit}
      <ItemPicker
        value={item.project_id}
        items={editorOptions.projects}
        loading={editorOptions.loading.projects}
        config={projectConfig}
        placeholder="Set project"
        showUnassigned={true}
        unassignedLabel="No project"
        allowClear={true}
        onOpen={() => collectionEditorOptions.load(item.workspace_id, 'projects')}
        onSelect={async (selected) => {
          const projectId = selected?.id || null;
          await handleItemUpdate('project_id', projectId);
        }}
      >
        {#snippet children()}
          {#if project}
            <span class="flex items-center gap-2 text-sm cursor-pointer" style="color: var(--ds-text);">
              <FolderKanban class="w-4 h-4" style="color: var(--ds-text-subtle);" />
              {project.name}
            </span>
          {:else}
            <span class="flex items-center gap-2 text-sm cursor-pointer" style="color: var(--ds-text-subtle);">
              <FolderKanban class="w-4 h-4" />
              {t('pickers.selectProject')}
            </span>
          {/if}
        {/snippet}
      </ItemPicker>
    {:else}
      {#if project}
        <span class="flex items-center gap-2 text-sm" style="color: var(--ds-text);">
          <FolderKanban class="w-4 h-4" style="color: var(--ds-text-subtle);" />
          {project.name}
        </span>
      {:else}
        <span class="text-sm" style="color: var(--ds-text-subtle);">-</span>
      {/if}
    {/if}

  {:else}
    <!-- Unknown system field -->
    <span class="text-sm" style="color: var(--ds-text-subtle);">-</span>
  {/if}

{:else if column.field_type === 'custom' && fieldDefinition}
  <!-- Custom Field -->
  {@const customValue = getCustomFieldValue(item, column.field_identifier)}
  <ListCustomFieldCell
    field={fieldDefinition}
    value={customValue}
    {canEdit}
    milestones={editorOptions.loaded.milestones ? editorOptions.milestones : milestones}
    iterations={editorOptions.loaded.iterations ? editorOptions.iterations : iterations}
    users={editorOptions.loaded.users ? editorOptions.users : users}
    editorOptions={editorOptions}
    workspaceId={item.workspace_id}
    itemId={item.id}
    {fieldLinks}
    onFieldLinksChanged={reloadFieldLinks}
    onChange={(newValue) => handleCustomFieldUpdate(column.field_identifier, newValue)}
  />
{:else}
  <!-- Unknown field type or missing definition -->
  <span class="text-sm" style="color: var(--ds-text-subtle);">-</span>
{/if}
