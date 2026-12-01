<script>
  import FormField from '../components/FormField.svelte';
  import { createOwnedPopup } from '../utils/overlayScope.js';
  const ownedPopup = createOwnedPopup();
  import MoreHorizontal from '@lucide/svelte/icons/more-horizontal';
  import Calendar from '@lucide/svelte/icons/calendar';
  import Flag from '@lucide/svelte/icons/flag';
  import User from '@lucide/svelte/icons/user';
  import Users from '@lucide/svelte/icons/users';
  import Layers from '@lucide/svelte/icons/layers';
  import ChevronDown from '@lucide/svelte/icons/chevron-down';
  import FileText from '@lucide/svelte/icons/file-text';
  import Briefcase from '@lucide/svelte/icons/briefcase';
  import Hash from '@lucide/svelte/icons/hash';
  import Clock from '@lucide/svelte/icons/clock';
  import ItemTypeIcon from '../components/ItemTypeIcon.svelte';
  import { workItemFormStore } from '../stores/workItemFormStore.svelte.js';
  import { workspacesStore } from '../stores/workspaces.svelte.js';
  import { workspacePermissions } from '../stores/workspacePermissions.svelte.js';
  import { t } from '../stores/i18n.svelte.js';
  import { objectDisplayName } from '../utils/systemLabels.js';
  import { formatDateOnly, formatDueDate } from '../utils/dateFormatter.js';
  import MilkdownEditor from '../editors/LazyMilkdownEditor.svelte';
  import ChipPicker from '../pickers/ChipPicker.svelte';
  import DatePicker from '../pickers/DatePicker.svelte';
  import CustomFieldRenderer from '../features/items/CustomFieldRenderer.svelte';
  import { screenFieldHint } from '../utils/screenFields.js';
  import PriorityPicker from '../pickers/PriorityPicker.svelte';
  import MilestoneCombobox from '../pickers/MilestoneCombobox.svelte';
  import UserPicker from '../pickers/UserPicker.svelte';
  import TeamPicker from '../pickers/TeamPicker.svelte';
  import WorkspaceLabelCombobox from '../pickers/WorkspaceLabelCombobox.svelte';
  import Label from '../components/Label.svelte';
  import Input from '../components/Input.svelte';
  import TextField from '../components/TextField.svelte';
  import NativeSelect from '../components/NativeSelect.svelte';
  import AlertBox from '../components/AlertBox.svelte';
  import { createPopover, melt } from '@melt-ui/svelte'; // used for dueDateTrigger/dueDateContent
  import MilestoneIcon from '@lucide/svelte/icons/milestone';

  let {
    nameInputRef = $bindable(null),
    formStore = workItemFormStore,
  } = $props();

  // Use the store
  let store = $derived(formStore);

  // Track priority object for display (not persisted)
  let selectedPriorityObj = $state(null);

  // Derived state for UI
  // Additional fields toggle
  let showAdditionalFields = $state(false);

  // A milestone created inline must invalidate the form store's cached
  // milestone options so reopening the picker does not show a stale list.
  function handleMilestoneCreated() {
    void store.loadMilestones(store.formData.workspace_id, true);
  }

  // Due date popover
  const {
    elements: { trigger: dueDateTrigger, content: dueDateContent },
    states: { open: dueDateOpen }
  } = createPopover({
    disableFocusTrap: ownedPopup.withinModal,
    closeFocus: ownedPopup.withinModal ? null : undefined,
    positioning: { placement: 'bottom-start', gutter: 4 },
    portal: 'body',
    forceVisible: true
  });

  // Start date popover
  const {
    elements: { trigger: startDateTrigger, content: startDateContent },
    states: { open: startDateOpen }
  } = createPopover({
    disableFocusTrap: ownedPopup.withinModal,
    closeFocus: ownedPopup.withinModal ? null : undefined,
    positioning: { placement: 'bottom-start', gutter: 4 },
    portal: 'body',
    forceVisible: true
  });

  // End date popover
  const {
    elements: { trigger: endDateTrigger, content: endDateContent },
    states: { open: endDateOpen }
  } = createPopover({
    disableFocusTrap: ownedPopup.withinModal,
    closeFocus: ownedPopup.withinModal ? null : undefined,
    positioning: { placement: 'bottom-start', gutter: 4 },
    portal: 'body',
    forceVisible: true
  });

  // Optional dates are presented as chips that open a popover holding the
  // calendar-aware date field. Native locales open the OS picker on mount so
  // setting a date stays a one-click interaction.

  // Reactive effects for data loading based on form state

  // Load workspace details when workspace changes
  $effect(() => {
    if (store.selectedWorkspace) {
      store.loadWorkspaceDetails(store.selectedWorkspace.id);
    }
  });

  // Load config set when workspace_id changes
  $effect(() => {
    if (store.formData.workspace_id && store.configSetLoadedForWorkspace !== store.formData.workspace_id) {
      store.loadConfigSetForWorkspace(store.formData.workspace_id);
    }
  });

  // Load screen fields when workspace and item type are ready. The custom
  // field definitions load with them.
  $effect(() => {
    if (
      store.formData.workspace_id &&
      store.formData.item_type_id &&
      store.configSetLoadedForWorkspace === store.formData.workspace_id
    ) {
      const key = `${store.formData.workspace_id}-${store.formData.item_type_id}`;
      if (store.screenFieldsLoadedForKey !== key) {
        store.loadScreenFieldsForItemType(store.formData.workspace_id, store.formData.item_type_id);
      }
    }
  });

  // Apply stored workspace when workspaces are available, restricted to
  // workspaces where item.create is held (the create endpoint denies the
  // rest with 404).
  $effect(() => {
    if (!store.formData.workspace_id && store.storedWorkspaceId && $workspacesStore.regularWorkspaces.length > 0) {
      store.applyStoredWorkspace($workspacesStore.regularWorkspaces.filter((workspace) => workspacePermissions.canCreate(workspace.id)));
    }
  });

  // Apply stored item type when available types are loaded
  $effect(() => {
    store.applyStoredItemType();
  });

  // Apply config set default item type
  $effect(() => {
    store.applyConfigSetDefault();
  });

  // Persist workspace selection
  $effect(() => {
    if (store.selectedWorkspace?.id) {
      // Persistence is handled in setWorkspace method
    }
  });

  // Persist item type selection
  $effect(() => {
    if (store.formData.item_type_id && store.formData.item_type_id !== store.lastPersistedItemTypeId) {
      store.setItemType(store.formData.item_type_id);
    }
  });

  // Auto-select first workspace if only one exists
  $effect(() => {
    if ($workspacesStore.regularWorkspaces.length === 1 && !store.formData.workspace_id) {
      store.setWorkspace($workspacesStore.regularWorkspaces[0]);
    }
  });

  // Sync selectedWorkspace when formData.workspace_id changes externally
  $effect(() => {
    if (store.formData.workspace_id && $workspacesStore.regularWorkspaces.length > 0) {
      const workspace = $workspacesStore.regularWorkspaces.find(w => w.id === store.formData.workspace_id);
      if (workspace && (!store.selectedWorkspace || store.selectedWorkspace.id !== workspace.id)) {
        store.selectedWorkspace = workspace;
      }
    }
  });
</script>

<div class="space-y-3">
  <!-- Validation Errors -->
  {#if store.validationErrors.length > 0}
    <AlertBox variant="error">
      <p class="font-medium mb-1">{t('createModal.fillRequiredFields')}</p>
      <ul class="list-disc list-inside">
        {#each store.validationErrors as error}
          <li>{error}</li>
        {/each}
      </ul>
    </AlertBox>
  {/if}

  <!-- Parent Item Info -->
  {#if store.parentItem}
    <div class="text-xs px-2 py-1.5 rounded" style="background-color: var(--ds-background-neutral); color: var(--ds-text-subtle);">
      {t('createModal.parent')}: {store.parentItem.title}
    </div>
  {/if}

  <!-- Title Input -->
  <Input
    bind:inputRef={nameInputRef}
    bind:value={store.formData.name}
    type="text"
    id="work-item-title"
    ariaLabel={t('createModal.issueTitle')}
    variant="ghost"
    class="w-full text-lg font-medium border-0 outline-none bg-transparent"
    style="color: var(--ds-text);"
    placeholder={t('createModal.issueTitle')}
  />

  <!-- Description. Keyed on templateApplyNonce so applying a template body
       (selectable pick or mandatory auto-apply) re-mounts the editor with the
       new content — the editable Milkdown editor does not sync external
       content changes otherwise (WI-438). -->
  <div class="min-h-[60px]">
    {#key store.templateApplyNonce}
      <MilkdownEditor
        bind:content={store.formData.description}
        placeholder={screenFieldHint(store.screenFields, { system: 'description' }) || t('createModal.addDescription')}
        compact={true}
        showToolbar={true}
        hideToolbarUntilFocus={true}
        readonly={false}
        itemId={null}
        deferImageUploads={true}
        onDeferredImageUpload={(image) => store.addPendingDescriptionImage(image)}
      />
    {/key}
  </div>

  <!-- Main-column custom fields sit with the description, always visible, in
       the same place they render on the item detail page. -->
  {#each store.mainColumnCustomFields as { field, screenField } (field.id)}
    <div class="space-y-1" data-testid={`create-main-custom-field-${field.id}`}>
      <Label color="default">
        {field.name}
        {#if screenField?.is_required}<span class="text-ds-text-danger">*</span>{/if}
      </Label>
      <CustomFieldRenderer
        {field}
        hint={screenField?.hint}
        bind:value={store.customFieldValues[field.id]}
        readonly={false}
        onChange={(val) => store.customFieldValues[field.id] = val}
        onDeferredImageUpload={(image) => store.addPendingCustomFieldImage(field.id, image)}
        isDarkMode={false}
        workspaceId={store.formData.workspace_id}
      />
    </div>
  {/each}

  <!-- Field Chips Row -->
  <div class="flex flex-wrap items-center gap-2 pt-2 border-t" style="border-color: var(--ds-border);">
    <!-- Item Type Chip -->
    {#if store.availableItemTypes.length >= 1}
      <!-- Keep the picker inert until the workspace's config set resolves:
           applying its item-type restrictions late re-renders the option list
           (and can switch the selection), which hijacks an in-flight click
           onto the wrong option. -->
      <ChipPicker
        value={store.formData.item_type_id}
        items={store.availableItemTypes}
        getValue={(t) => t.id}
        getLabel={(itemType) => objectDisplayName(itemType, 'item_type')}
        icon={Layers}
        placeholder={t('createModal.type')}
        testId="create-item-type-chip"
        disabled={!!store.formData.workspace_id && store.configSetLoadedForWorkspace !== store.formData.workspace_id}
        onSelect={(itemType) => store.setItemType(itemType.id)}
      >
        {#snippet triggerSnippet({ item })}
          <ItemTypeIcon itemType={item} />
        {/snippet}
        {#snippet itemSnippet({ item })}
          <ItemTypeIcon itemType={item} />
          <span>{objectDisplayName(item, 'item_type')}</span>
        {/snippet}
      </ChipPicker>
    {/if}

    <!-- Template Chip (WI-438). When the selected type enforces a mandatory
         template the picker is locked (body already auto-applied); otherwise it
         offers the selectable templates valid for the type plus globals. -->
    {#if store.templateLocked}
      <span
        class="inline-flex items-center gap-1.5 px-2 py-1 rounded text-sm"
        style="color: var(--ds-text-subtle); background-color: var(--ds-background-neutral); opacity: 0.8;"
        title={`This item type enforces the "${store.mandatoryTemplate?.name}" template`}
        data-testid="template-picker-locked"
      >
        <FileText size={14} style="flex-shrink: 0;" />
        <span>{store.mandatoryTemplate?.name} (enforced)</span>
      </span>
    {:else if store.templateOptions.length >= 1}
      <ChipPicker
        value={store.selectedTemplateId}
        items={store.templateOptions}
        getValue={(tmpl) => tmpl.id}
        getLabel={(tmpl) => tmpl.name}
        icon={FileText}
        placeholder={t('createModal.template')}
        testId="template-picker"
        onSelect={(tmpl) => store.applyTemplate(tmpl.id)}
      />
    {/if}

    <!-- Priority Chip -->
    {#if store.isFieldConfigured('priority') && !store.isFieldRequired('priority')}
      {#if store.selectedWorkspace}
        <PriorityPicker
          workspaceId={store.selectedWorkspace.id}
          items={store.configSetPriorities}
          selectedPriorityId={store.formData.priority_id}
          onChange={(priorityId, priority) => {
            store.formData.priority_id = priorityId;
            selectedPriorityObj = priority;
          }}
          showUnassigned={true}
          unassignedLabel={t('createModal.noPriority')}
        >
          {#snippet children()}
            <!-- svelte-ignore a11y_no_static_element_interactions a11y_no_noninteractive_element_to_interactive_role -->
            <div
              role="button"
              tabindex="0"
              class="chip inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-sm transition-colors"
              style="color: {store.formData.priority_id ? 'var(--ds-text)' : 'var(--ds-text-subtle)'};"
            >
              <Flag size={14} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
              <span class="truncate max-w-[120px]">{objectDisplayName(selectedPriorityObj, 'priority') || t('createModal.priority')}</span>
              <ChevronDown size={12} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
            </div>
          {/snippet}
        </PriorityPicker>
      {:else}
        <div
          class="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-sm cursor-not-allowed opacity-50"
          style="background-color: var(--ds-surface); border: 1px solid var(--ds-border); color: var(--ds-text-subtle);"
        >
          <Flag size={14} style="flex-shrink: 0;" />
          <span>{t('createModal.priority')}</span>
          <ChevronDown size={12} style="flex-shrink: 0;" />
        </div>
      {/if}
    {/if}

    <!-- Assignee Chip -->
    {#if store.isFieldConfigured('assignee') && !store.isFieldRequired('assignee') && store.selectedWorkspace}
      <UserPicker
        bind:value={store.formData.assignee_id}
        showUnassigned={true}
        unassignedLabel={t('createModal.unassigned')}
        workspaceId={store.formData.workspace_id}
      >
        {#snippet children()}
          <!-- svelte-ignore a11y_no_static_element_interactions a11y_no_noninteractive_element_to_interactive_role -->
          <div
            role="button"
            tabindex="0"
            data-testid="create-assignee-chip"
            class="chip inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-sm transition-colors"
            style="color: {store.formData.assignee_id ? 'var(--ds-text)' : 'var(--ds-text-subtle)'};"
          >
            <User size={14} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
            <span class="truncate max-w-[120px]">{store.selectedAssignee?.name || store.selectedAssignee?.email || t('createModal.assignee')}</span>
            <ChevronDown size={12} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
          </div>
        {/snippet}
      </UserPicker>
    {/if}

    <!-- Team Chip -->
    {#if store.isFieldConfigured('team') && !store.isFieldRequired('team')}
      <TeamPicker bind:value={store.formData.team_id} placeholder={t('createModal.team')}>
        {#snippet children()}
          <!-- svelte-ignore a11y_no_static_element_interactions a11y_no_noninteractive_element_to_interactive_role -->
          <div
            role="button"
            tabindex="0"
            data-testid="create-team-chip"
            class="chip inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-sm transition-colors"
            style="color: {store.formData.team_id ? 'var(--ds-text)' : 'var(--ds-text-subtle)'};"
          >
            <Users size={14} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
            <span class="truncate max-w-[120px]">{store.selectedTeam?.name || t('createModal.team')}</span>
            <ChevronDown size={12} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
          </div>
        {/snippet}
      </TeamPicker>
    {/if}

    <!-- Due Date Chip -->
    {#if store.isFieldConfigured('due_date') && !store.isFieldRequired('due_date')}
      <button
        use:melt={$dueDateTrigger}
        data-testid="create-due-date-chip"
        data-value={store.formData.due_date}
        class="chip inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-sm transition-colors"
        style="color: {store.formData.due_date ? 'var(--ds-text)' : 'var(--ds-text-subtle)'};"
      >
        <Calendar size={14} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
        <span class="truncate max-w-[120px]">{store.formData.due_date ? formatDueDate(store.formData.due_date) : t('createModal.dueDate')}</span>
        <ChevronDown size={12} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
      </button>

      {#if $dueDateOpen}
        <div
          use:melt={$dueDateContent}
          use:ownedPopup={{ close: () => { $dueDateOpen = false; } }}
          class="z-[70] rounded-lg shadow-lg p-3"
          style="background-color: var(--ds-surface-raised); border: 1px solid var(--ds-border);"
        >
          <DatePicker
            inline
            autoOpen
            bind:value={store.formData.due_date}
            dataTestid="create-due-date-input"
            ariaLabel={t('createModal.dueDate')}
          />
        </div>
      {/if}
    {/if}

    <!-- Start Date Chip -->
    {#if store.isFieldConfigured('start_date') && !store.isFieldRequired('start_date')}
      <button
        use:melt={$startDateTrigger}
        data-testid="create-start-date-chip"
        class="chip inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-sm transition-colors"
        style="color: {store.formData.start_date ? 'var(--ds-text)' : 'var(--ds-text-subtle)'};"
      >
        <Calendar size={14} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
        <span class="truncate max-w-[120px]">{store.formData.start_date ? formatDateOnly(store.formData.start_date) : t('common.startDate')}</span>
        <ChevronDown size={12} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
      </button>

      {#if $startDateOpen}
        <div
          use:melt={$startDateContent}
          use:ownedPopup={{ close: () => { $startDateOpen = false; } }}
          class="z-[70] rounded-lg shadow-lg p-3"
          style="background-color: var(--ds-surface-raised); border: 1px solid var(--ds-border);"
        >
          <DatePicker
            inline
            autoOpen
            bind:value={store.formData.start_date}
            dataTestid="create-start-date-input"
            ariaLabel={t('common.startDate')}
          />
        </div>
      {/if}
    {/if}

    <!-- End Date Chip -->
    {#if store.isFieldConfigured('end_date') && !store.isFieldRequired('end_date')}
      <button
        use:melt={$endDateTrigger}
        data-testid="create-end-date-chip"
        class="chip inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-sm transition-colors"
        style="color: {store.formData.end_date ? 'var(--ds-text)' : 'var(--ds-text-subtle)'};"
      >
        <Calendar size={14} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
        <span class="truncate max-w-[120px]">{store.formData.end_date ? formatDateOnly(store.formData.end_date) : t('common.endDate')}</span>
        <ChevronDown size={12} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
      </button>

      {#if $endDateOpen}
        <div
          use:melt={$endDateContent}
          use:ownedPopup={{ close: () => { $endDateOpen = false; } }}
          class="z-[70] rounded-lg shadow-lg p-3"
          style="background-color: var(--ds-surface-raised); border: 1px solid var(--ds-border);"
        >
          <DatePicker
            inline
            autoOpen
            bind:value={store.formData.end_date}
            dataTestid="create-end-date-input"
            ariaLabel={t('common.endDate')}
          />
        </div>
      {/if}
    {/if}

    <!-- Iteration Chip -->
    {#if store.isFieldConfigured('iteration') && !store.isFieldRequired('iteration')}
      <ChipPicker
        value={store.formData.iteration_id}
        items={[{ id: null, name: t('common.none') }, ...store.iterations]}
        getValue={(iteration) => iteration.id}
        getLabel={(iteration) => iteration.name}
        icon={Calendar}
        placeholder={t('items.iteration')}
        searchable={true}
        searchFields={['name', 'description']}
        onSelect={(iteration) => store.formData.iteration_id = iteration?.id || null}
      />
    {/if}

    <!-- Project Chip -->
    {#if store.isFieldConfigured('project') && !store.isFieldRequired('project')}
      <ChipPicker
        value={store.formData.project_id}
        items={[{ id: null, name: t('common.none') }, ...store.timeProjects]}
        getValue={(project) => project.id}
        getLabel={(project) => project.name}
        icon={Briefcase}
        placeholder={t('items.project')}
        searchable={true}
        searchFields={['name']}
        onSelect={(project) => store.formData.project_id = project?.id || null}
      />
    {/if}

    <!-- Story Points Chip -->
    {#if store.isFieldConfigured('story_points') && !store.isFieldRequired('story_points')}
      <label
        class="chip inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-sm transition-colors"
        style="color: var(--ds-text-subtle);"
      >
        <Hash size={14} style="flex-shrink: 0;" />
        <Input
          type="number"
          min="0"
          step="0.5"
          bind:value={store.formData.story_points}
          variant="ghost"
          class="w-20 bg-transparent outline-none text-sm"
          style="color: var(--ds-text);"
          placeholder={t('items.storyPoints')}
          ariaLabel={t('items.storyPoints')}
        />
      </label>
    {/if}

    <!-- Estimate Chip -->
    {#if store.isFieldConfigured('estimate') && !store.isFieldRequired('estimate')}
      <label
        class="chip inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-sm transition-colors"
        style="color: var(--ds-text-subtle);"
      >
        <Clock size={14} style="flex-shrink: 0;" />
        <Input
          type="text"
          bind:value={store.formData.estimate}
          variant="ghost"
          class="w-20 bg-transparent outline-none text-sm"
          style="color: var(--ds-text);"
          placeholder={t('items.estimate') || 'Estimate'}
          ariaLabel={t('items.estimate') || 'Estimate'}
        />
      </label>
    {/if}

    <!-- Milestones Chip (multi) -->
    {#if store.isFieldConfigured('milestone') && !store.isFieldRequired('milestone')}
      <MilestoneCombobox
        multiple={true}
        bind:value={store.formData.milestone_ids}
        workspaceId={store.selectedWorkspace?.id}
        milestones={store.milestones}
        loading={store.milestonesLoading}
        placeholder={t('createModal.noMilestone')}
        onCreated={handleMilestoneCreated}
      >
        {#snippet children()}
          {@const selectedIds = Array.isArray(store.formData.milestone_ids) ? store.formData.milestone_ids : []}
          {@const selected = store.selectedMilestones}
          <!-- svelte-ignore a11y_no_static_element_interactions a11y_no_noninteractive_element_to_interactive_role -->
          <div
            role="button"
            tabindex="0"
            data-testid="create-milestone-chip"
            class="chip inline-flex items-center gap-1.5 px-2.5 py-1 rounded-full text-sm transition-colors"
            style="color: {selectedIds.length > 0 ? 'var(--ds-text)' : 'var(--ds-text-subtle)'};"
          >
            {#if selectedIds.length === 1 && selected[0]?.category_color}
              <div class="w-2 h-2 rounded-full flex-shrink-0" style="background-color: {selected[0].category_color};"></div>
            {:else}
              <MilestoneIcon size={14} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
            {/if}
            <span class="truncate max-w-[160px]">
              {#if selectedIds.length === 0}
                {t('createModal.milestoneField')}
              {:else if selectedIds.length === 1 && selected[0]?.name}
                {selected[0].name}
              {:else}
                {t('pickers.milestonesSelected', { count: selectedIds.length })}
              {/if}
            </span>
            <ChevronDown size={12} style="color: var(--ds-text-subtle); flex-shrink: 0;" />
          </div>
        {/snippet}
      </MilestoneCombobox>
    {/if}

    <!-- Toggle for additional non-required full-width fields -->
    {#if store.nonRequiredFullSystemFields.length > 0 || store.nonRequiredCustomFields.length > 0}
      <button
        onclick={() => showAdditionalFields = !showAdditionalFields}
        aria-label={t('createModal.additionalFields')}
        data-testid="create-additional-fields-toggle"
        class="inline-flex items-center px-2 py-1 rounded-full text-sm transition-colors"
        style="background-color: var(--ds-surface); border: 1px solid var(--ds-border); color: var(--ds-text-subtle);"
        onmouseover={(e) => e.currentTarget.style.backgroundColor = 'var(--ds-background-neutral-hovered)'}
        onmouseout={(e) => e.currentTarget.style.backgroundColor = 'var(--ds-surface)'}
        onfocus={(e) => e.currentTarget.style.backgroundColor = 'var(--ds-background-neutral-hovered)'}
        onblur={(e) => e.currentTarget.style.backgroundColor = 'var(--ds-surface)'}
      >
        <MoreHorizontal size={14} />
      </button>
    {/if}
  </div>

  <!-- Additional Fields (inline, shown on toggle) -->
  {#if showAdditionalFields && (store.nonRequiredFullSystemFields.length > 0 || store.nonRequiredCustomFields.length > 0)}
    <div class="space-y-3 pt-3 border-t" style="border-color: var(--ds-border);">
      <div class="text-xs font-medium" style="color: var(--ds-text-subtle);">
        {t('createModal.additionalFields')}
      </div>
      {#each store.nonRequiredFullSystemFields as field}
        {#if field.field_identifier === 'labels'}
          <div class="space-y-1">
            <Label color="default">{t('items.labels') || 'Labels'}</Label>
            <WorkspaceLabelCombobox
              id="create-label-picker-input"
              testidPrefix="create-label-picker"
              workspaceId={store.formData.workspace_id}
              bind:value={store.formData.label_names}
              placeholder={t('items.selectOrCreateLabels') || 'Select or create labels...'}
              onSelect={(result) => {
                store.formData.label_names = result?.value || [];
                store.selectedLabels = result?.labels || [];
              }}
            />
          </div>
        {/if}
      {/each}
      {#each store.nonRequiredCustomFields as field}
        <div class="space-y-1">
          <Label color="default">{field.name}</Label>
          <CustomFieldRenderer
            {field}
            hint={screenFieldHint(store.screenFields, { customFieldId: field.id })}
            bind:value={store.customFieldValues[field.id]}
            readonly={false}
            onChange={(val) => store.customFieldValues[field.id] = val}
            onDeferredImageUpload={(image) => store.addPendingCustomFieldImage(field.id, image)}
            milestones={store.milestones}
            iterations={store.iterations}
            isDarkMode={false}
            workspaceId={store.formData.workspace_id}
          />
        </div>
      {/each}
    </div>
  {/if}

  <!-- Required System Fields Section -->
  {#if store.requiredSystemFields.length > 0}
    <div class="space-y-3 pt-3 border-t" style="border-color: var(--ds-border);">
      {#each store.requiredSystemFields as field}
        {#if field.field_identifier === 'priority'}
          <div class="space-y-1">
            <Label color="default">
              {t('createModal.priority')} <span style="color: var(--ds-text-danger, #ef4444);">*</span>
            </Label>
            {#if store.selectedWorkspace}
              <PriorityPicker
                workspaceId={store.selectedWorkspace.id}
                items={store.configSetPriorities}
                selectedPriorityId={store.formData.priority_id}
                onChange={(priorityId) => store.formData.priority_id = priorityId}
                placeholder={t('createModal.noPriority')}
              />
            {:else}
              <div class="px-3 py-2 text-sm rounded border" style="background-color: var(--ds-background-input); border-color: var(--ds-border); color: var(--ds-text-subtle);">
                {t('createModal.selectWorkspaceFirst')}
              </div>
            {/if}
          </div>
        {:else if field.field_identifier === 'due_date'}
          <TextField
            class="space-y-1"
            label={t('createModal.dueDate')}
            requiredMark
            labelColor="default"
            labelClass=""
            type="date"
            id="work-item-due-date-required"
            bind:value={store.formData.due_date}
            size="medium"
          />
        {:else if field.field_identifier === 'start_date'}
          <TextField
            class="space-y-1"
            label={t('common.startDate')}
            requiredMark
            labelColor="default"
            labelClass=""
            type="date"
            id="work-item-start-date-required"
            bind:value={store.formData.start_date}
            size="medium"
          />
        {:else if field.field_identifier === 'end_date'}
          <TextField
            class="space-y-1"
            label={t('common.endDate')}
            requiredMark
            labelColor="default"
            labelClass=""
            type="date"
            id="work-item-end-date-required"
            bind:value={store.formData.end_date}
            size="medium"
          />
        {:else if field.field_identifier === 'milestone'}
          <div class="space-y-1">
            <Label color="default">
              {t('createModal.milestoneField')} <span style="color: var(--ds-text-danger, #ef4444);">*</span>
            </Label>
            <MilestoneCombobox
              multiple={true}
              bind:value={store.formData.milestone_ids}
              workspaceId={store.selectedWorkspace?.id}
              milestones={store.milestones}
              loading={store.milestonesLoading}
              placeholder={t('createModal.noMilestone')}
              onCreated={handleMilestoneCreated}
            />
          </div>
        {:else if field.field_identifier === 'assignee'}
          <div class="space-y-1">
            <Label color="default">
              {t('createModal.assignee')} <span style="color: var(--ds-text-danger, #ef4444);">*</span>
            </Label>
            {#if store.selectedWorkspace}
              <UserPicker
                bind:value={store.formData.assignee_id}
                placeholder={t('createModal.unassigned')}
                workspaceId={store.formData.workspace_id}
              />
            {:else}
              <div class="px-3 py-2 text-sm rounded border" style="background-color: var(--ds-background-input); border-color: var(--ds-border); color: var(--ds-text-subtle);">
                {t('createModal.selectWorkspaceFirst')}
              </div>
            {/if}
          </div>
        {:else if field.field_identifier === 'team'}
          <div class="space-y-1">
            <FormField class="contents" requiredMark>
            <Label color="default" required>
              {t('createModal.team')}
            </Label>
            <TeamPicker bind:value={store.formData.team_id} placeholder={t('items.noTeam')} />
            </FormField>
          </div>
        {:else if field.field_identifier === 'iteration'}
          <div class="space-y-1">
            <Label color="default" for="work-item-iteration-required">
              {t('items.iteration')} <span style="color: var(--ds-text-danger, #ef4444);">*</span>
            </Label>
            <NativeSelect
              id="work-item-iteration-required"
              value={store.formData.iteration_id == null ? '' : String(store.formData.iteration_id)}
              options={store.iterations.map((iteration) => ({ value: String(iteration.id), label: iteration.name }))}
              placeholder={t('items.selectIteration')}
              onchange={(value) => store.formData.iteration_id = value ? Number(value) : null}
            />
          </div>
        {:else if field.field_identifier === 'project'}
          <div class="space-y-1">
            <Label color="default" for="work-item-project-required">
              {t('items.project')} <span style="color: var(--ds-text-danger, #ef4444);">*</span>
            </Label>
            <NativeSelect
              id="work-item-project-required"
              value={store.formData.project_id == null ? '' : String(store.formData.project_id)}
              options={store.timeProjects.map((project) => ({ value: String(project.id), label: project.name }))}
              placeholder={t('pickers.selectProject')}
              onchange={(value) => store.formData.project_id = value ? Number(value) : null}
            />
          </div>
        {:else if field.field_identifier === 'labels'}
          <div class="space-y-1">
            <Label color="default">
              {t('items.labels') || 'Labels'} <span style="color: var(--ds-text-danger, #ef4444);">*</span>
            </Label>
            <WorkspaceLabelCombobox
              id="create-label-picker-input"
              testidPrefix="create-label-picker"
              workspaceId={store.formData.workspace_id}
              bind:value={store.formData.label_names}
              placeholder={t('items.selectOrCreateLabels') || 'Select or create labels...'}
              onSelect={(result) => {
                store.formData.label_names = result?.value || [];
                store.selectedLabels = result?.labels || [];
              }}
            />
          </div>
        {:else if field.field_identifier === 'story_points'}
          <TextField
            class="space-y-1"
            label={t('items.storyPoints')}
            requiredMark
            labelColor="default"
            labelClass=""
            id="work-item-story-points-required"
            type="number"
            min="0"
            step="0.5"
            bind:value={store.formData.story_points}
            size="medium"
          />
        {:else if field.field_identifier === 'estimate' || field.field_identifier === 'estimate_minutes'}
          <TextField
            class="space-y-1"
            label={t('items.estimate') || 'Estimate'}
            requiredMark
            labelColor="default"
            labelClass=""
            id="work-item-estimate-required"
            type="text"
            bind:value={store.formData.estimate}
            placeholder="3d 4h"
            size="medium"
          />
        {/if}
      {/each}
    </div>
  {/if}

  <!-- Required Custom Fields Section -->
  {#if store.requiredCustomFields.length > 0}
    <div class="space-y-3 pt-3 border-t" style="border-color: var(--ds-border);">
      {#each store.requiredCustomFields as field}
        <div class="space-y-1">
          <Label color="default">
            {field.name} <span style="color: var(--ds-text-danger, #ef4444);">*</span>
          </Label>
          <CustomFieldRenderer
            {field}
            hint={screenFieldHint(store.screenFields, { customFieldId: field.id })}
            bind:value={store.customFieldValues[field.id]}
            readonly={false}
            onChange={(val) => store.customFieldValues[field.id] = val}
            onDeferredImageUpload={(image) => store.addPendingCustomFieldImage(field.id, image)}
            milestones={store.milestones}
            iterations={store.iterations}
            isDarkMode={false}
            workspaceId={store.formData.workspace_id}
          />
        </div>
      {/each}
    </div>
  {/if}
</div>

<style>
  /* Form chips: neutral surface chip that lifts on hover. */
  .chip {
    background-color: var(--ds-surface);
    border: 1px solid var(--ds-border);
  }

  .chip:hover {
    background-color: var(--ds-background-neutral-hovered);
  }
</style>
