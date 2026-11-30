<script>
  import { untrack } from 'svelte';
  import AlertCircle from '@lucide/svelte/icons/alert-circle';
  import ChevronDown from '@lucide/svelte/icons/chevron-down';
  import ChevronUp from '@lucide/svelte/icons/chevron-up';
  import MoreHorizontal from '@lucide/svelte/icons/more-horizontal';
  import Briefcase from '@lucide/svelte/icons/briefcase';
  import Globe from '@lucide/svelte/icons/globe';
  import Building2 from '@lucide/svelte/icons/building-2';
  import Repeat from '@lucide/svelte/icons/repeat';
  import Shield from '@lucide/svelte/icons/shield';
  import { priorityIconMap } from '../../utils/icons.js';
  import { buildIterationPickerConfig } from '../iterations/iterationPickerUtils.js';
  import { rruleToText } from '../../editors/rruleUtils.js';
  import Lozenge from '../../components/Lozenge.svelte';
  import Avatar from '../../components/Avatar.svelte';
  import Input from '../../components/Input.svelte';
  import Text from '../../components/Text.svelte';
  import TruncatedFieldValue from '../../components/TruncatedFieldValue.svelte';
  import ClampedBlock from '../../components/ClampedBlock.svelte';
  import EditableField from '../../editors/EditableField.svelte';
  import DropdownMenu from '../../layout/DropdownMenu.svelte';
  import ItemPicker from '../../pickers/ItemPicker.svelte';
  import UserPicker from '../../pickers/UserPicker.svelte';
  import TeamPicker from '../../pickers/TeamPicker.svelte';
  import CustomFieldRenderer from '../items/CustomFieldRenderer.svelte';
  import WorkspaceLabelCombobox from '../../pickers/WorkspaceLabelCombobox.svelte';
  import MilestoneCombobox from '../../pickers/MilestoneCombobox.svelte';
  import PersonalTasksPanel from '../personal/PersonalTasksPanel.svelte';
  import { approvals } from '../../api/approvals.js';
  import { labels } from '../../api/misc.js';
  import { errorToast } from '../../stores/toasts.svelte.js';
  import ItemSCMLinks from './ItemSCMLinks.svelte';
  import ItemIntegrationLinks from './ItemIntegrationLinks.svelte';
  import ItemSLAPanel from './ItemSLAPanel.svelte';
  import ZammadItemPanel from './ZammadItemPanel.svelte';
	import RequesterOpenTickets from './RequesterOpenTickets.svelte';
  import CustomerContextSection from './CustomerContextSection.svelte';
  import ParticipantsSection from './ParticipantsSection.svelte';
  import WatchersSection from './WatchersSection.svelte';
  import AddSCMLinkModal from '../../dialogs/AddSCMLinkModal.svelte';
  import AddIntegrationLinkModal from '../../dialogs/AddIntegrationLinkModal.svelte';
  import CreateBranchModal from '../../dialogs/CreateBranchModal.svelte';
  import CreatePRFromBranchModal from '../../dialogs/CreatePRFromBranchModal.svelte';
  import { getShortcutDisplay } from '../../utils/keyboardShortcuts.js';
  import { workspacePermissions } from '../../stores/workspacePermissions.svelte.js';
  import { workspaceDataStore } from '../../stores/workspaceDataStore.svelte.js';
  import { collectionEditorOptions } from '../../stores/collectionEditorOptions.svelte.js';
  import { itemDetailStore } from '../../stores/itemDetailStore.svelte.js';
  import { t } from '../../stores/i18n.svelte.js';
  import { formatDateOnly } from '../../utils/dateFormatter.js';
  import { parseDuration, durationToString } from '../../utils/timeUtils.js';
  import { isMainColumnScreenField, isSystemFieldConfigured, systemFieldIdentifiers } from '../../utils/screenFields.js';
  import { isExternalRequest } from '../../utils/requestOrigin.js';
  import StatusBadge from '../../components/StatusBadge.svelte';
  import { objectDisplayName } from '../../utils/systemLabels.js';
  import Badge from '../../components/Badge.svelte';
  import ApprovalsTimeline from './ApprovalsTimeline.svelte';
  import SidebarDateField from './SidebarDateField.svelte';
  import SidebarStoryPointsField from './SidebarStoryPointsField.svelte';
  import { clickOutside } from '../../actions/clickOutside.js';
  
  const iterationConfig = buildIterationPickerConfig({
    icon: {
      type: 'component',
      source: (item) => (item.is_global ? Globe : Building2),
    },
    searchFields: ['name', 'description'],
  });

  // Priority picker configuration
  const priorityConfig = {
    icon: {
      type: 'component',
      source: (item) => priorityIconMap[item.icon] || AlertCircle
    },
    primary: {
      text: (item) => objectDisplayName(item, 'priority')
    },
    searchFields: ['display_name', 'name'],
    getValue: (item) => item.id,
    getLabel: (item) => objectDisplayName(item, 'priority')
  };

  // Status picker configuration
  const statusConfig = {
    icon: {
      type: 'color-dot',
      source: (item) => item.categoryColor || '#9CA3AF',
      size: 'w-2 h-2'
    },
    primary: {
      text: (item) => objectDisplayName({ ...item, name: item.label }, 'status')
    },
    searchFields: ['display_name', 'label', 'value'],
    getValue: (item) => item.id,
    getLabel: (item) => objectDisplayName({ ...item, name: item.label }, 'status')
  };

  // Project picker configuration
  const projectConfig = {
    icon: {
      type: 'component',
      source: () => Briefcase
    },
    primary: {
      text: (item) => item.name
    },
    searchFields: ['name'],
    getValue: (item) => item.id,
    getLabel: (item) => item.name
  };

  // Props
  let {
    item,
    workspace = null,
    statusOptions = [],
    pendingApproval = null,
    onapprovalsChanged = null,
    editingStatus = false,
    editingPriority = false,
    editingProject = false,
    editingAssignee = false,
    editingMilestone = false,
    editingIteration = false,
    storyPointsRollup = null,
    workspaceScreenFields = [],
    workspaceScreenSystemFields = [],
    editableScreenFieldIds = null,
    editableScreenSystemFields = null,
    customFieldDefinitions = [],
    requestTypeFields = [],
    milestones = [],
    iterations = [],
    priorities = [],
    timeProjects = [],
    moduleSettings = {},
    dropdownItems = [],
    onsaveField = null,
    oncancelEdit = null,
    onstartEditingAssignee = null,
    onstartEditingMilestone = null,
    onstartEditingPriority = null,
    onstartEditingStatus = null,
    onstartEditingProject = null,
    onstartEditingIteration = null,
    recurrenceRule = null,
    onsetupRecurrence = null,
    oneditRecurrence = null,
    onrequestmerge = null,
  } = $props();

  // Detail owns one scoped milestone options loader. Complete workspace
  // snapshots seed it; partial/unknown lists load every page on first open.
  function filterMilestonesByWorkspace(list = [], scope) {
    const allowedCategoryIds = scope?.milestone_categories;
    if (!allowedCategoryIds?.length) return list;
    return list.filter((milestone) => allowedCategoryIds.includes(milestone.category_id));
  }

  // Field saves replace the item object. Panel loaders depend on its IDs.
  const detailItemId = $derived(item?.id);
  const detailWorkspaceId = $derived(item?.workspace_id ?? workspace?.id ?? null);
  const editorOptionsEntry = $derived(collectionEditorOptions.get(detailWorkspaceId));

  $effect(() => {
    const wsId = detailWorkspaceId;
    if (!wsId || !Array.isArray(milestones)) return;
    // While an item switch is in flight the store keeps the previous item's
    // references, so `item.workspace_id` can already be the new workspace
    // while `milestones` still belong to the old one. Priming that foreign
    // list as complete would poison the scoped option cache and leave the
    // picker empty. Only seed options once the loaded references match the
    // item's workspace; the scoped snapshot fetches them alongside iterations.
    if (Number(workspace?.id) !== Number(wsId)) return;
    const isActiveWorkspace = Number(workspaceDataStore.workspaceId) === Number(wsId);
    const complete =
      isActiveWorkspace && workspaceDataStore.planningCompleteness?.milestones === true;
    const isPersonal = workspace?.is_personal === true;
    untrack(() =>
      collectionEditorOptions.prime(
        wsId,
        { milestones: milestones.filter((milestone) => !isPersonal || !milestone.is_global) },
        { milestones: complete }
      )
    );
  });

  async function openMilestoneOptions() {
    if (detailWorkspaceId) {
      await collectionEditorOptions.load(detailWorkspaceId, 'milestones');
    }
  }

  // Assignee and team options load on first open only. The authorized
  // assignable-users endpoint (not the user-display cache) keeps agent
  // presence and assignability semantics intact.
  async function openAssigneeOptions() {
    if (detailWorkspaceId) {
      await collectionEditorOptions.load(detailWorkspaceId, 'users');
    }
  }

  async function openTeamOptions() {
    if (detailWorkspaceId) {
      await collectionEditorOptions.load(detailWorkspaceId, 'teams');
    }
  }

  const milestonePickerOptions = $derived(
    filterMilestonesByWorkspace(editorOptionsEntry.milestones, workspace)
  );
  const milestonePickerLoading = $derived(editorOptionsEntry.loading.milestones === true);
  const assigneeOptions = $derived(editorOptionsEntry.users);
  const assigneeOptionsLoading = $derived(editorOptionsEntry.loading.users === true);
  const teamOptions = $derived(editorOptionsEntry.teams);
  const teamOptionsLoading = $derived(editorOptionsEntry.loading.teams === true);

  // State for SCM Link modals
  let showAddSCMLinkModal = $state(false);
  let showCreateBranchModal = $state(false);
  let showCreatePRFromBranchModal = $state(false);
  let selectedBranchLink = $state(null);
  let scmLinksRef = $state(null);

  // State for Integration Link modals
  let showAddIntegrationLinkModal = $state(false);
  let integrationLinksRef = $state(null);

  // Approvals section collapse state
  const APPROVALS_COLLAPSED_KEY = 'windshift-approvals-collapsed';
  let approvalsUserPref = $state(
    typeof localStorage !== 'undefined'
      ? localStorage.getItem(APPROVALS_COLLAPSED_KEY) === 'true'
      : false
  );
  let approvalsForcedOpen = $derived(!!pendingApproval);
  let approvalsExpanded = $derived(approvalsForcedOpen ? true : !approvalsUserPref);

  function toggleApprovals() {
    if (approvalsForcedOpen) return;
    approvalsUserPref = !approvalsUserPref;
    localStorage.setItem(APPROVALS_COLLAPSED_KEY, String(approvalsUserPref));
  }

  // Skip rendering the Approvals section entirely when the item has no
  // approval activity (current or historical). Keep the fetched list so the
  // timeline can render it without downloading the same payload again.
  let approvalRequests = $state(null);

  async function loadApprovalRequests(id) {
    try {
      approvalRequests = (await approvals.forItem(id)) ?? [];
    } catch {
      approvalRequests = [];
    }
  }

  // Re-fetch when the item changes OR after a transition (status_id change),
  // since a transition into an approval-bound status opens a new request.
  $effect(() => {
    const id = item?.id;
    void item?.status_id;
    if (id) {
      loadApprovalRequests(id);
    } else {
      approvalRequests = null;
    }
  });

  let showApprovalsSection = $derived(
    !!pendingApproval || (approvalRequests != null && approvalRequests.length > 0)
  );

  // Scheduling section collapse state
  const SCHEDULING_COLLAPSED_KEY = 'windshift-scheduling-collapsed';
  let schedulingUserPref = $state(
    typeof localStorage !== 'undefined'
      ? localStorage.getItem(SCHEDULING_COLLAPSED_KEY) === 'true'
      : false
  );
  let hasDateCustomFields = $derived(
    !!(workspaceScreenFields && workspaceScreenFields.some(f => f.field_type === 'custom' && getCustomFieldDefinition(f.field_identifier)?.field_type === 'date'))
  );
  let schedulingExpanded = $derived(
    (item?.due_date || item?.end_date || hasDateCustomFields) ? true : schedulingUserPref
  );
  let schedulingForcedOpen = $derived(!!(item?.due_date || item?.end_date || hasDateCustomFields));

  function toggleScheduling() {
    if (schedulingForcedOpen) return;
    schedulingUserPref = !schedulingUserPref;
    localStorage.setItem(SCHEDULING_COLLAPSED_KEY, String(schedulingUserPref));
  }

  // Estimate inline editing (duration string parsed to minutes)

  // Workspace labels inline editing
  let editingLabels = $state(false);

  async function saveLabels(result) {
    const labelIds = (result?.labels || [])
      .map((l) => l?.id)
      .filter((id) => Number.isFinite(id));

    if (item) item.labels = result?.labels || [];
    editingLabels = false;

    try {
      const updated = await labels.setForItem(item.id, labelIds);
      if (item) item.labels = updated || [];
    } catch (err) {
      console.error('Failed to save labels:', err);
      errorToast(err?.message || t('items.failedToSaveLabels'));
    }
  }

  // Recursive descendant story-point rollup from the detail summary
  // (GH #256), shown as a hint on the story-points row. Display-only —
  // the parent's own points stay manually editable.
  const childStoryPointRollup = $derived(storyPointsRollup);

  function commitEstimate(draft) {
    const raw = String(draft ?? '').trim();
    if (raw === '') {
      if ((item?.estimate_minutes ?? null) !== null) {
        onsaveField?.({ field: 'estimate_minutes', value: null });
      }
      return;
    }
    const minutes = parseDuration(raw);
    if (!Number.isFinite(minutes) || minutes <= 0) {
      throw new Error(t('validation.pattern'));
    }
    const rounded = Math.round(minutes);
    if (rounded === (item?.estimate_minutes ?? null)) return;
    onsaveField?.({ field: 'estimate_minutes', value: rounded });
  }

  function estimateToDraft(stored) {
    return stored != null ? durationToString(stored, { withDays: true }) : '';
  }

  // Computed item key for SCM operations
  const itemKey = $derived(
    workspace?.key && item?.workspace_item_number
      ? `${workspace.key}-${item.workspace_item_number}`
      : null
  );

  // Permission-based editability
  const canEdit = $derived.by(() => {
    const wsId = workspace?.id || item?.workspace_id;
    return wsId ? workspacePermissions.canEdit(wsId) : false;
  });

  function getCustomFieldDefinition(fieldId) {
    return customFieldDefinitions.find(field => field.id === parseInt(fieldId));
  }

  function formatVirtualFieldValue(field, value) {
    if (field.virtual_field_type === 'checkbox') {
      return value ? t('common.yes') : t('common.no');
    }
    if (field.virtual_field_type === 'select') {
      try {
        const opts = JSON.parse(field.virtual_field_options || '[]');
        const match = Array.isArray(opts) ? opts.find(o => o.value === value) : null;
        return match?.label ?? value;
      } catch {
        return value;
      }
    }
    return value;
  }

  function startEditingCustomField(fieldId) {
    if (!canEdit || !isCustomFieldEditable(parseInt(fieldId))) return;
    itemDetailStore.startEditing(`custom_field_${fieldId}`, { owner: 'sidebar' });
  }

  function cancelEditingCustomField(fieldId) {
    itemDetailStore.cancelEditing(`custom_field_${fieldId}`);
  }

  function stageCustomFieldValue(fieldId, value) {
    itemDetailStore.setCustomFieldDraft(fieldId, value);
  }

  function startEditingAssignee() {
    if (!canEdit || !isSystemFieldEditable('assignee')) return;
    onstartEditingAssignee?.();
  }

  // Milestone helpers
  function startEditingMilestone() {
    if (!canEdit || !isSystemFieldEditable('milestone')) return;
    onstartEditingMilestone?.();
  }

  // Priority helpers
  function startEditingPriority() {
    if (!canEdit || !isSystemFieldEditable('priority')) return;
    onstartEditingPriority?.();
  }

  let selectedPriority = $derived(
    item?.priority_id && priorities
      ? priorities.find(p => p.id === item.priority_id)
      : null
  );

  // Helper to check if a system field should be shown. Keep the legacy
  // "show all" fallback only when no field configuration at all was resolved.
  // A custom-only screen is still a configured screen and should not leak every
  // system field into the sidebar.
  function shouldShowSystemField(fieldName) {
    const hasConfiguredFields =
      (workspaceScreenSystemFields && workspaceScreenSystemFields.length > 0) ||
      (workspaceScreenFields && workspaceScreenFields.length > 0);
    if (!hasConfiguredFields) {
      return true;
    }
    if (!workspaceScreenSystemFields || workspaceScreenSystemFields.length === 0) {
      return false;
    }
    return isSystemFieldConfigured(workspaceScreenSystemFields, fieldName);
  }

  // Status sits at the top of the sidebar and the date fields live in the
  // collapsible Scheduling section below, so the "middle group" is everything
  // else that the screen wants to surface. Their order follows the screen
  // configuration; when no screen is configured we fall back to a default.
  const MIDDLE_FIELDS_DEFAULT = [
    'priority', 'project', 'assignee', 'milestone', 'iteration',
    'labels', 'estimate', 'story_points',
  ];
  const MIDDLE_FIELDS_EXCLUDED = new Set([
    'title', 'description', 'status', 'due_date', 'start_date', 'end_date', 'created_at',
  ]);
  const orderedMiddleFields = $derived.by(() => {
    if (!workspaceScreenSystemFields || workspaceScreenSystemFields.length === 0) {
      return MIDDLE_FIELDS_DEFAULT;
    }
    // Normalize the estimate_minutes alias and drop anything that belongs to
    // a fixed section. Preserves the screen's display_order.
    const seen = new Set();
    const out = [];
    for (const raw of workspaceScreenSystemFields) {
      const ident = raw === 'estimate_minutes' ? 'estimate' : raw;
      if (MIDDLE_FIELDS_EXCLUDED.has(ident) || seen.has(ident)) continue;
      seen.add(ident);
      out.push(ident);
    }
    return out;
  });

  // When the workspace has separate Edit and View screens, fields on the
  // view screen but not the edit screen are visible-but-read-only. The
  // editable* sets are null when no separation is in play (backwards
  // compatible: every visible field is editable).
  function isSystemFieldEditable(fieldName) {
    if (!editableScreenSystemFields) return true;
    return systemFieldIdentifiers(fieldName).some((identifier) =>
      editableScreenSystemFields.has(identifier)
    );
  }
  function isCustomFieldEditable(fieldId) {
    if (!editableScreenFieldIds) return true;
    return editableScreenFieldIds.has(fieldId);
  }

  // Free-form controls hold focus while the user types and only save when the
  // edit is committed (Enter or blur), so partial values are never persisted.
  const DEFERRED_SAVE_CUSTOM_FIELD_TYPES = new Set(['text', 'textarea', 'richtext', 'number', 'money', 'email', 'url']);

  // Status helpers
  function startEditingStatus() {
    if (!canEdit || !isSystemFieldEditable('status')) return;
    onstartEditingStatus?.();
  }

  let selectedStatus = $derived(
    item?.status_id && statusOptions
      ? statusOptions.find(s => s.id === item.status_id)
      : null
  );

  // Project helpers
  function startEditingProject() {
    if (!canEdit || !isSystemFieldEditable('project')) return;
    onstartEditingProject?.();
  }

  // Create merged project items array with special items
  let projectItems = $derived.by(() => {
    const items = [];

    // Add "None" special item
    items.push({
      id: 'none',
      name: t('common.none'),
      isSpecial: true,
      specialType: 'none'
    });

    // Add "Inherit" special item if item has a parent
    if (item?.parent_id) {
      items.push({
        id: 'inherit',
        name: getInheritLabel(item),
        isSpecial: true,
        specialType: 'inherit'
      });
    }

    // Add actual projects
    items.push(...timeProjects);

    return items;
  });

  // Get selected project (handling special cases)
  let selectedProject = $derived.by(() => {
    if (item?.inherit_project) {
      return {
        id: 'inherit',
        name: getInheritLabel(item),
        isSpecial: true,
        specialType: 'inherit'
      };
    } else if (item?.project_id === null || item?.project_id === undefined) {
      return {
        id: 'none',
        name: t('common.none'),
        isSpecial: true,
        specialType: 'none'
      };
    } else if (item?.project_id && timeProjects) {
      return timeProjects.find(p => p.id === item.project_id) || null;
    }
    return null;
  });

  // Iteration helpers
  function startEditingIteration() {
    if (!canEdit || !isSystemFieldEditable('iteration')) return;
    onstartEditingIteration?.();
  }

  let selectedIteration = $derived(
    item?.iteration_id && iterations
      ? iterations.find(i => i.id === item.iteration_id)
      : null
  );

  // Project display helpers
  function getProjectDisplayText(item) {
    if (item.inherit_project) {
      // Inheriting
      return item.effective_project_name
        ? t('items.projectInherited', { name: item.effective_project_name })
        : t('items.inheritProject');
    }
    if (item.project_id === null || item.project_id === undefined) {
      // None
      return t('items.noProject');
    }
    // Direct assignment
    return item.project_name || t('items.setProject');
  }

  function getInheritLabel(item) {
    if (item.effective_project_name) {
      return t('items.inheritProjectFrom', { name: item.effective_project_name });
    }
    return t('items.inheritProject');
  }

  function handleClickOutsideSidebar() {
    // Only sidebar-owned custom-field editors end on an outside click. The
    // store tracks ownership, so the sidebar no longer inspects main-column
    // placement to decide which drafts it may close.
    itemDetailStore.cancelSidebarCustomFieldEditing();
  }
</script>

<!-- Linear-style Right Panel -->
<div
  class="h-full border-l flex flex-col"
  style="background-color: var(--ds-surface); border-color: var(--ds-border);"
  use:clickOutside={{ capture: false }}
  onclickOutside={handleClickOutsideSidebar}
>
  <!-- Panel Content -->
  <div class="flex-1 px-3 py-3 overflow-y-auto">
    {#snippet customFieldLabel(name)}
      <Text variant="subtle" size="sm">{name}</Text>
    {/snippet}

    <!-- One renderer per custom field: it owns the row chrome and the
         display→editor swap. Pickers and dates save on change; free-form text
         types stage keystrokes and save on commit (Enter/blur). -->
    {#snippet customFieldRow(fieldDef, screenField, currentValue, fieldEditable)}
      {@const isEditing = Boolean(itemDetailStore.editing.customFields.owners[screenField.field_identifier])}
      {#if fieldDef.field_type === 'richtext'}
        <!-- Rich text gets a full-width block so formatted content is readable;
             the label is the edit affordance, leaving links clickable. -->
        <div class="px-2 py-1.5" data-testid={`item-custom-field-${fieldDef.id}`}>
          <button
            type="button"
            onclick={() => startEditingCustomField(screenField.field_identifier)}
            data-testid={`item-custom-field-edit-${fieldDef.id}`}
            class="mb-1 rounded-sm text-left focus-visible:outline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ds-border-focused disabled:cursor-default"
            disabled={!canEdit || !fieldEditable}
          >
            {@render customFieldLabel(fieldDef.name)}
          </button>
          <ClampedBlock maxHeight={160} enabled={!isEditing} testId={`item-custom-field-expand-${fieldDef.id}`}>
            <CustomFieldRenderer
              field={fieldDef}
              value={currentValue}
              readonly={!isEditing}
              disabled={!canEdit || !fieldEditable}
              renderRichText
              allowImageUpload={false}
              {milestones}
              {iterations}
              itemId={item?.id}
              workspaceId={item?.workspace_id}
              required={screenField.is_required}
              hint={screenField.hint}
              onChange={(val) => stageCustomFieldValue(screenField.field_identifier, val)}
              onCommit={(val) => onsaveField?.({ field: `custom_field_${screenField.field_identifier}`, value: val })}
              onCancel={() => cancelEditingCustomField(screenField.field_identifier)}
            />
          </ClampedBlock>
        </div>
      {:else}
        <CustomFieldRenderer
          field={fieldDef}
          value={currentValue}
          label={customFieldLabel}
          rowTestIdPrefix="item-custom-field"
          readonly={!isEditing}
          disabled={!canEdit || !fieldEditable}
          onStartEdit={() => startEditingCustomField(screenField.field_identifier)}
          {milestones}
          {iterations}
          itemId={item?.id}
          required={screenField.is_required}
          hint={screenField.hint}
          onChange={(val) => {
            stageCustomFieldValue(screenField.field_identifier, val);
            if (!DEFERRED_SAVE_CUSTOM_FIELD_TYPES.has(fieldDef.field_type)) {
              onsaveField?.({ field: `custom_field_${screenField.field_identifier}` });
            }
          }}
          onCommit={DEFERRED_SAVE_CUSTOM_FIELD_TYPES.has(fieldDef.field_type)
            ? (val) => onsaveField?.({ field: `custom_field_${screenField.field_identifier}`, value: val })
            : null}
          onCancel={() => cancelEditingCustomField(screenField.field_identifier)}
        />
      {/if}
    {/snippet}
    {#if item?.id}
      <ItemSLAPanel itemId={item.id} workspaceId={item.workspace_id} />
    {/if}
    <!-- DETAILS Section Header -->
    <div class="flex items-center justify-between mb-2">
      <Text variant="subtle" size="xs" weight="semibold" class="uppercase tracking-wider">{t('common.details')}</Text>
      <div class="flex items-center gap-1" data-testid="item-detail-actions">
        <DropdownMenu
          triggerText=""
          triggerIcon={MoreHorizontal}
          triggerTestid="item-detail-actions-menu"
          triggerLabel={t('common.actions')}
          triggerTooltip={t('common.actions')}
          triggerClass="flex items-center justify-center p-1.5 rounded-md transition-colors"
          triggerStyle="color: var(--ds-text-subtle);"
          items={dropdownItems}
          align="right"
        />
      </div>
    </div>
    <!-- Approvals Section -->
    {#if item?.id && showApprovalsSection}
      <div class="mb-2" data-testid="approvals-sidebar">
        <button
          type="button"
          class="w-full flex items-center justify-between px-2 py-1.5 text-sm transition-colors rounded"
          onclick={toggleApprovals}
          disabled={approvalsForcedOpen}
        >
          <div class="flex items-center gap-2">
            <Shield class="w-3.5 h-3.5" style="color: var(--ds-text-subtle);" />
            <Text variant="subtle" size="sm">{t('items.approvals.title')}</Text>
            {#if pendingApproval?.you_can_decide}
              <Badge variant="warning" size="xs">{t('items.approvals.actionRequired')}</Badge>
            {:else if pendingApproval}
              <Badge variant="neutral" size="xs">{t('items.approvals.statuses.pending')}</Badge>
            {/if}
          </div>
          {#if !approvalsForcedOpen}
            {#if approvalsExpanded}
              <ChevronUp class="w-4 h-4" style="color: var(--ds-text-subtle);" />
            {:else}
              <ChevronDown class="w-4 h-4" style="color: var(--ds-text-subtle);" />
            {/if}
          {/if}
        </button>
        {#if approvalsExpanded}
          <div class="mt-2 px-1">
            <ApprovalsTimeline
              itemId={item.id}
              canCancel={canEdit}
              initialRequests={approvalRequests}
              ondecisionMade={(requests) => {
                approvalRequests = requests;
                onapprovalsChanged?.();
              }}
            />
          </div>
        {/if}
      </div>
    {/if}

    <!-- Status Field -->
    {#if shouldShowSystemField('status')}
    <div class="mb-1" data-testid="status-field">
      <ItemPicker
        value={item?.status_id ?? null}
        items={statusOptions}
        config={statusConfig}
        placeholder={t('pickers.selectStatus')}
        optionTestid={(option) => `item-detail-status-option-${option.value}`}
        showUnassigned={false}
        autoOpen={editingStatus}
        disabled={!canEdit || !isSystemFieldEditable('status')}
        class="w-full"
        onSelect={(selectedStatus) => {
          onsaveField?.({
            field: 'status_id',
            value: selectedStatus?.id || null,
            screen: selectedStatus?.screen || null,
            statusName: selectedStatus?.label || ''
          });
        }}
        onCancel={() => {
          oncancelEdit?.({ field: 'status_id' });
        }}
      >
        {#snippet children()}
          <!-- svelte-ignore a11y_no_static_element_interactions -->
          <div
            class="hover-bg w-full flex items-center justify-between px-2 py-1.5 text-sm transition-colors rounded group"
          >
            <div class="flex items-center gap-2">
              <Text variant="subtle" size="sm">{t('common.status')}</Text>
              <kbd class="px-1.5 py-0.5 text-xs font-medium rounded opacity-0 group-hover:opacity-70 transition-opacity"
                   style="background-color: var(--ds-background-neutral-subtle); box-shadow: inset 0 0 0 1px var(--ds-border); color: var(--ds-text-subtle);">
                {getShortcutDisplay('itemDetail', 'focusStatus')}
              </kbd>
            </div>
            {#if selectedStatus}
              <StatusBadge
                status={{
                  ...selectedStatus,
                  label: objectDisplayName({ ...selectedStatus, name: selectedStatus.label }, 'status'),
                }}
              />
            {:else}
              <Text variant="subtle" size="sm">{t('items.setStatus')}</Text>
            {/if}
          </div>
        {/snippet}
        {#snippet footer()}
          {#if pendingApproval}
            <div
              class="px-3 py-2 text-xs flex items-start gap-1.5"
              style="color: var(--ds-text-accent-yellow);"
              data-testid="status-approval-hint"
            >
              <Shield class="w-3 h-3 mt-0.5 flex-shrink-0" />
              <span>
                {#if pendingApproval.you_can_decide}
                  {t('items.approvals.decisionRequiredHint')}
                {:else}
                  {t('items.approvals.transitionsHiddenHint')}
                {/if}
              </span>
            </div>
          {/if}
        {/snippet}
      </ItemPicker>
    </div>
    {/if}
    {#snippet priorityField()}
      <div class="mb-1" data-testid="priority-field">
        <ItemPicker
          value={item?.priority_id ?? null}
          items={priorities}
          config={priorityConfig}
          placeholder={t('pickers.selectPriority')}
          showUnassigned={true}
          unassignedLabel={t('pickers.noPriority')}
          disabled={!canEdit || !isSystemFieldEditable('priority')}
          class="w-full"
          onSelect={(selectedPriority) => {
            onsaveField?.({
              field: 'priority_id',
              value: selectedPriority?.id || null
            });
          }}
        >
          {#snippet children()}
            <!-- svelte-ignore a11y_no_static_element_interactions -->
            <div
              class="hover-bg w-full min-w-0 flex items-center justify-between gap-2 px-2 py-1.5 text-sm transition-colors rounded group"
            >
              <Text variant="subtle" size="sm" class="max-w-[45%] shrink-0 truncate">{t('common.priority')}</Text>
              <div class="flex min-w-0 flex-1 items-center justify-end gap-2">
                {#if selectedPriority}
                  {@const PriorityIcon = priorityIconMap[selectedPriority.icon] || AlertCircle}
                  <PriorityIcon size={14} class="flex-shrink-0" style="color: {selectedPriority.color};" />
                  <TruncatedFieldValue value={objectDisplayName(selectedPriority, 'priority')} />
                {:else}
                  <Text variant="subtle" size="sm">{t('common.none')}</Text>
                {/if}
              </div>
            </div>
          {/snippet}
        </ItemPicker>
      </div>
    {/snippet}

    {#snippet projectField()}
      {#if moduleSettings.time_tracking_enabled}
        <div class="mb-1">
          <ItemPicker
            value={selectedProject?.id ?? null}
            items={projectItems}
            config={projectConfig}
            placeholder={t('pickers.selectProject')}
            showUnassigned={false}
            disabled={!canEdit || !isSystemFieldEditable('project')}
            class="w-full"
            onSelect={(selectedProject) => {
              // Handle special items
              if (selectedProject?.specialType === 'none') {
                onsaveField?.({
                  field: 'project',
                  value: { project_id: null, inherit_project: false }
                });
              } else if (selectedProject?.specialType === 'inherit') {
                onsaveField?.({
                  field: 'project',
                  value: { project_id: null, inherit_project: true }
                });
              } else if (selectedProject) {
                // Regular project
                onsaveField?.({
                  field: 'project',
                  value: { project_id: selectedProject.id, inherit_project: false }
                });
              }
            }}
          >
            {#snippet children()}
              <!-- svelte-ignore a11y_no_static_element_interactions -->
              <div
                class="hover-bg w-full min-w-0 flex items-center justify-between gap-2 px-2 py-1.5 text-sm transition-colors rounded group"
              >
                <Text variant="subtle" size="sm" class="max-w-[45%] shrink-0 truncate">{t('items.project')}</Text>
                <div class="flex min-w-0 flex-1 items-center justify-end gap-2">
                  {#if item.effective_project_name || item.project_name}
                    <Briefcase size={14} class="flex-shrink-0" style="color: var(--ds-text-subtle);" />
                    <TruncatedFieldValue value={getProjectDisplayText(item)} />
                  {:else}
                    <Text variant="subtle" size="sm">{t('common.none')}</Text>
                  {/if}
                </div>
              </div>
            {/snippet}
          </ItemPicker>
        </div>
      {/if}
    {/snippet}

    {#snippet assigneeField()}
      <div class="mb-1">
        <UserPicker
          value={item.assignee_id ?? null}
          placeholder={t('items.selectAssignee')}
          showUnassigned={true}
          disabled={!canEdit || !isSystemFieldEditable('assignee')}
          workspaceId={item?.workspace_id}
          users={assigneeOptions}
          loading={assigneeOptionsLoading}
          onOpen={openAssigneeOptions}
          autoOpen={editingAssignee}
          class="w-full"
          onSelect={(selectedUser) => {
            onsaveField?.({
              field: 'assignee',
              value: selectedUser?.id || null,
              assigneeName: selectedUser ? `${selectedUser.first_name} ${selectedUser.last_name}`.trim() : null
            });
          }}
        >
          {#snippet children()}
            <!-- svelte-ignore a11y_no_static_element_interactions -->
            <div
              class="hover-bg w-full min-w-0 flex items-center justify-between gap-2 px-2 py-1.5 text-sm transition-colors rounded group"
            >
              <Text variant="subtle" size="sm" class="max-w-[45%] shrink-0 truncate">{t('common.assignee')}</Text>
              <div class="flex min-w-0 flex-1 items-center justify-end gap-2">
                {#if item.assignee_id && item.assignee_name}
                  <Avatar src={item.assignee_avatar} name={item.assignee_name} size="2xs" variant="teal" />
                  <TruncatedFieldValue value={item.assignee_name} />
                {:else}
                  <Text variant="subtle" size="sm">{t('items.unassigned')}</Text>
                {/if}
              </div>
            </div>
          {/snippet}
        </UserPicker>
      </div>
    {/snippet}

    {#snippet teamField()}
      <div class="mb-1" data-testid="item-team-field">
        <TeamPicker
          value={item.team_id ?? null}
          placeholder={t('items.selectTeam')}
          disabled={!canEdit || !isSystemFieldEditable('team')}
          teams={teamOptions}
          loading={teamOptionsLoading}
          onOpen={openTeamOptions}
          class="w-full"
          onSelect={(selectedTeam) => {
            onsaveField?.({
              field: 'team',
              value: selectedTeam?.id || null,
              teamName: selectedTeam ? selectedTeam.name : null
            });
          }}
        >
          {#snippet children()}
            <!-- svelte-ignore a11y_no_static_element_interactions -->
            <div
              class="hover-bg w-full min-w-0 flex items-center justify-between gap-2 px-2 py-1.5 text-sm transition-colors rounded group"
            >
              <Text variant="subtle" size="sm" class="max-w-[45%] shrink-0 truncate">{t('common.team')}</Text>
              <div class="flex min-w-0 flex-1 items-center justify-end gap-2">
                {#if item.team_id && item.team_name}
                  <span
                    class="inline-block w-2.5 h-2.5 rounded-full flex-shrink-0"
                    style="background-color: {item.team_color || '#9ca3af'};"
                  ></span>
                  <TruncatedFieldValue value={item.team_name} />
                {:else}
                  <Text variant="subtle" size="sm">{t('items.noTeam')}</Text>
                {/if}
              </div>
            </div>
          {/snippet}
        </TeamPicker>
      </div>
    {/snippet}

    {#snippet milestoneField()}
      {@const itemMilestones = (item.milestones || []).map(m => m.id)}
      {@const selectedMilestones = (item.milestones || [])}
      <div class="mb-1" data-testid="milestone-field">
        <MilestoneCombobox
          multiple={true}
          value={itemMilestones}
          workspaceId={item.workspace_id}
          milestones={milestonePickerOptions}
          loading={milestonePickerLoading}
          onOpen={openMilestoneOptions}
          disabled={!canEdit || !isSystemFieldEditable('milestone')}
          class="w-full"
          onSelect={({ ids }) => {
            onsaveField?.({
              field: 'milestone',
              value: ids
            });
          }}
        >
          {#snippet children()}
            <!-- svelte-ignore a11y_no_static_element_interactions -->
            <div
              class="hover-bg w-full min-w-0 flex items-center justify-between gap-2 px-2 py-1.5 text-sm transition-colors rounded group"
            >
              <Text variant="subtle" size="sm" class="max-w-[45%] shrink-0 truncate">{t('items.milestone')}</Text>
              <div class="flex min-w-0 flex-1 items-center gap-1 flex-wrap justify-end">
                {#if selectedMilestones.length === 0}
                  <span style="color: var(--ds-text-subtle);">{t('common.none')}</span>
                {:else}
                  {#each selectedMilestones as ms (ms.id)}
                    <span
                      class="inline-flex max-w-full min-w-0 items-center gap-1 px-1.5 py-0.5 rounded text-xs"
                      title={ms.name}
                      style="background-color: {ms.category_color || '#9CA3AF'}1A; box-shadow: inset 0 0 0 1px {ms.category_color || '#9CA3AF'}; color: var(--ds-text);"
                    >
                      <span class="truncate" dir="auto">{ms.name}</span>
                    </span>
                  {/each}
                {/if}
              </div>
            </div>
          {/snippet}
        </MilestoneCombobox>
      </div>
    {/snippet}

    {#snippet iterationField()}
      <div class="mb-1" data-testid="iteration-field">
        <ItemPicker
          value={item?.iteration_id ?? null}
          items={iterations}
          config={iterationConfig}
          placeholder={t('pickers.selectIteration')}
          showUnassigned={true}
          unassignedLabel={t('pickers.noIteration')}
          disabled={!canEdit || !isSystemFieldEditable('iteration')}
          class="w-full"
          onSelect={(selectedIteration) => {
            onsaveField?.({
              field: 'iteration',
              value: selectedIteration?.id || null,
              iterationName: selectedIteration?.name || null
            });
          }}
        >
          {#snippet children()}
            <!-- svelte-ignore a11y_no_static_element_interactions -->
            <div
              class="hover-bg w-full min-w-0 flex items-center justify-between gap-2 px-2 py-1.5 text-sm transition-colors rounded group"
            >
              <Text variant="subtle" size="sm" class="max-w-[45%] shrink-0 truncate">{t('items.iteration')}</Text>
              <div class="flex min-w-0 flex-1 items-center justify-end gap-2">
                {#if selectedIteration}
                  {#if selectedIteration.is_global}
                    <Globe size={14} class="flex-shrink-0" style="color: var(--ds-text-subtle);" />
                  {:else}
                    <Building2 size={14} class="flex-shrink-0" style="color: var(--ds-text-subtle);" />
                  {/if}
                  <TruncatedFieldValue value={selectedIteration.name} />
                {:else}
                  <Text variant="subtle" size="sm">{t('common.none')}</Text>
                {/if}
              </div>
            </div>
          {/snippet}
        </ItemPicker>
      </div>
    {/snippet}

    {#snippet labelsField()}
      {#if item?.id}
        <div class="mb-1" data-testid="labels-field">
          {#if editingLabels}
            <div class="px-2 py-1.5">
              <WorkspaceLabelCombobox
                workspaceId={item?.workspace_id || workspace?.id}
                value={(item?.labels || []).map((l) => l.name)}
                placeholder={t('items.selectOrCreateLabels') || 'Select or create labels...'}
                disabled={!canEdit || !isSystemFieldEditable('labels')}
                onSelect={saveLabels}
                onClose={() => (editingLabels = false)}
                onCancel={() => (editingLabels = false)}
              />
            </div>
          {:else}
            <button
              onclick={() => canEdit && isSystemFieldEditable('labels') && (editingLabels = true)}
              class="hover-bg w-full flex items-start justify-between gap-2 px-2 py-1.5 text-sm transition-colors rounded group text-left"
              disabled={!canEdit || !isSystemFieldEditable('labels')}
            >
              <Text variant="subtle" size="sm" class="shrink-0">{t('items.labels') || 'Labels'}</Text>
              <div class="flex flex-wrap justify-end gap-1.5 min-w-0">
                {#each (item?.labels || []) as label (label.id)}
                  <span
                    class="inline-flex max-w-full min-w-0 items-center gap-1.5 px-2 py-0.5 rounded-full text-xs"
                    title={label.name}
                    style="background-color: {label.color || '#3B82F6'}1A; color: var(--ds-text); box-shadow: inset 0 0 0 1px {label.color || '#3B82F6'};"
                    data-testid="item-label"
                  >
                    <span
                      class="inline-block w-2 h-2 rounded-full flex-shrink-0"
                      style="background-color: {label.color || '#3B82F6'};"
                      aria-hidden="true"
                    ></span>
                    <span class="truncate" dir="auto">{label.name}</span>
                  </span>
                {:else}
                  <Text variant="subtle" size="sm">
                    {canEdit ? (t('items.addLabel') || '+ Add label') : (t('common.none') || 'None')}
                  </Text>
                {/each}
              </div>
            </button>
          {/if}
        </div>
      {/if}
    {/snippet}

    {#snippet estimateField()}
      <div class="mb-1" data-testid="item-estimate-field">
        <EditableField
          value={item?.estimate_minutes ?? null}
          editable={canEdit && isSystemFieldEditable('estimate')}
          oncommit={commitEstimate}
          toDraft={estimateToDraft}
        >
          {#snippet display()}
            <div class="hover-bg w-full flex items-center justify-between px-2 py-1.5 text-sm transition-colors rounded group">
              <Text variant="subtle" size="sm">{t('items.estimate') || 'Estimate'}</Text>
              <div class="flex items-center gap-2">
                {#if item?.estimate_minutes != null && item?.estimate_minutes > 0}
                  <span style="color: var(--ds-text);">{durationToString(item.estimate_minutes, { withDays: true })}</span>
                {:else}
                  <Text variant="subtle" size="sm">{t('common.none')}</Text>
                {/if}
              </div>
            </div>
          {/snippet}
          {#snippet editor({ draft, setDraft, error })}
            <div class="w-full flex items-center justify-between px-2 py-1.5 text-sm">
              <Text variant="subtle" size="sm">{t('items.estimate') || 'Estimate'}</Text>
              <Input
                type="text"
                placeholder="3d 4h"
                variant="ghost"
                class="w-24 text-right text-sm px-1.5 py-0.5"
                style="color: {error ? 'var(--ds-text-danger, #cc3344)' : 'var(--ds-text)'};"
                value={draft ?? ''}
                onfocus={(e) => e.currentTarget.select()}
                oninput={(e) => setDraft(e.currentTarget.value)}
                autofocus
                size="small"
              />
            </div>
          {/snippet}
        </EditableField>
      </div>
    {/snippet}

    {#snippet storyPointsField()}
      <SidebarStoryPointsField
        value={item?.story_points ?? null}
        editable={canEdit && isSystemFieldEditable('story_points')}
        rollup={childStoryPointRollup}
        onSave={(value) => onsaveField?.({ field: 'story_points', value })}
      />
    {/snippet}

    {#each orderedMiddleFields as ident (ident)}
      {#if ident === 'priority'}{@render priorityField()}
      {:else if ident === 'project'}{@render projectField()}
      {:else if ident === 'assignee'}{@render assigneeField()}
      {:else if ident === 'team'}{@render teamField()}
      {:else if ident === 'milestone'}{@render milestoneField()}
      {:else if ident === 'iteration'}{@render iterationField()}
      {:else if ident === 'labels'}{@render labelsField()}
      {:else if ident === 'estimate'}{@render estimateField()}
      {:else if ident === 'story_points'}{@render storyPointsField()}
      {/if}
    {/each}

    <!-- Recurrence Section -->
    {#if recurrenceRule}
    <div class="mb-1">
      <div
        data-testid="item-recurrence-summary"
        class="hover-bg w-full min-w-0 flex items-center justify-between gap-2 px-2 py-1.5 text-sm transition-colors rounded group"
        role="button"
        tabindex="0"
        onclick={() => oneditRecurrence?.()}
        onkeydown={(e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); oneditRecurrence?.(); } }}
              >
        <div class="flex shrink-0 items-center gap-1.5">
          <Repeat class="w-3.5 h-3.5" style="color: var(--ds-icon-subtle);" />
          <Text variant="subtle" size="sm" class="whitespace-nowrap">{t('recurrence.title')}</Text>
        </div>
        <div class="flex min-w-0 flex-1 items-center justify-end gap-2">
            <Lozenge color={recurrenceRule.is_active ? 'green' : 'neutral'} text={recurrenceRule.is_active ? t('recurrence.active') : t('recurrence.inactive')} />
            <TruncatedFieldValue value={rruleToText(recurrenceRule.rrule)} />
        </div>
      </div>
    </div>
    {/if}

    <!-- Scheduling Section (collapsible) -->
    {#if shouldShowSystemField('due_date') || shouldShowSystemField('start_date') || shouldShowSystemField('end_date') || hasDateCustomFields}
      <div class="border-t my-3" style="border-color: var(--ds-border);"></div>

      <!-- Scheduling Header -->
      <button
        class="flex items-center justify-between w-full mb-2"
        onclick={toggleScheduling}
        disabled={schedulingForcedOpen}
        style="cursor: {schedulingForcedOpen ? 'default' : 'pointer'};"
      >
        <Text variant="subtle" size="xs" weight="semibold" class="uppercase tracking-wider">{t('common.scheduling')}</Text>
        {#if !schedulingForcedOpen}
          <ChevronDown
            size={14}
            class="transition-transform duration-200 flex-shrink-0"
            style="color: var(--ds-text-subtle); transform: rotate({schedulingExpanded ? '0' : '-90'}deg);"
          />
        {/if}
      </button>

      {#if schedulingExpanded}
      {#if shouldShowSystemField('due_date')}
        <SidebarDateField
          fieldKey="due_date"
          label={t('common.dueDate')}
          value={item?.due_date}
          editable={canEdit && isSystemFieldEditable('due_date')}
          onCancel={() => oncancelEdit?.({ field: 'due_date' })}
          onSave={(value) => onsaveField?.({ field: 'due_date', value })}
        />
      {/if}

      {#if shouldShowSystemField('start_date')}
        <SidebarDateField
          fieldKey="start_date"
          label={t('common.startDate')}
          value={item?.start_date}
          editable={canEdit && isSystemFieldEditable('start_date')}
          onCancel={() => oncancelEdit?.({ field: 'start_date' })}
          onSave={(value) => onsaveField?.({ field: 'start_date', value })}
        />
      {/if}

      {#if shouldShowSystemField('end_date')}
        <SidebarDateField
          fieldKey="end_date"
          label={t('common.endDate')}
          value={item?.end_date}
          editable={canEdit && isSystemFieldEditable('end_date')}
          onCancel={() => oncancelEdit?.({ field: 'end_date' })}
          onSave={(value) => onsaveField?.({ field: 'end_date', value })}
        />
      {/if}

      <!-- Date-type Custom Fields in Scheduling -->
      {#if workspaceScreenFields && workspaceScreenFields.length > 0}
        {@const dateCustomFields = workspaceScreenFields.filter(f => f.field_type === 'custom' && getCustomFieldDefinition(f.field_identifier)?.field_type === 'date')}
        {#each dateCustomFields as screenField}
          {@const fieldDef = getCustomFieldDefinition(screenField.field_identifier)}
          {@const storedValue = item.custom_field_values?.[screenField.field_identifier]}
          {@const isEditing = Boolean(itemDetailStore.editing.customFields.owners[screenField.field_identifier])}
          {@const currentValue = isEditing ? itemDetailStore.editing.customFields.values[screenField.field_identifier] : storedValue}
          {#if fieldDef}
            {@const fieldEditable = isCustomFieldEditable(fieldDef.id)}
            <div class="mb-1">
              {@render customFieldRow(fieldDef, screenField, currentValue, fieldEditable)}
            </div>
          {/if}
        {/each}
      {/if}
      {/if}
    {/if}

    <!-- Custom Fields Section (non-date) -->
    {#if workspaceScreenFields && workspaceScreenFields.length > 0}
      <!-- Main-column fields render under the description instead. -->
      {@const configuredCustomFields = workspaceScreenFields.filter(field => field.field_type === 'custom' && !isMainColumnScreenField(field))}
      {@const nonDateCustomFields = configuredCustomFields.filter(f => getCustomFieldDefinition(f.field_identifier)?.field_type !== 'date')}
      {#if nonDateCustomFields.length > 0}
        <!-- Divider before Custom Fields -->
        <div class="border-t my-3" style="border-color: var(--ds-border);"></div>

        <!-- Custom Fields Header -->
        <div class="flex items-center justify-between mb-2">
          <Text variant="subtle" size="xs" weight="semibold" class="uppercase tracking-wider">{t('fields.title')}</Text>
        </div>

        <div class="space-y-1">
          {#each nonDateCustomFields as screenField}
            {@const fieldDef = getCustomFieldDefinition(screenField.field_identifier)}
            {@const storedValue = item.custom_field_values?.[screenField.field_identifier]}
            {@const isEditing = Boolean(itemDetailStore.editing.customFields.owners[screenField.field_identifier])}
            {@const currentValue = isEditing ? itemDetailStore.editing.customFields.values[screenField.field_identifier] : storedValue}
            {#if fieldDef}
              {@const fieldEditable = isCustomFieldEditable(fieldDef.id)}
              {#if fieldDef.field_type === 'linking'}
                <div class="px-2 py-1.5" data-testid={`item-custom-field-${fieldDef.id}`}>
                  <Text variant="subtle" size="sm" class="mb-1">{fieldDef.name}</Text>
                  <CustomFieldRenderer
                    field={fieldDef}
                    value={currentValue}
                    readonly={!canEdit || !fieldEditable}
                    disabled={!canEdit || !fieldEditable}
                    itemId={item?.id}
                  />
                </div>
              {:else}
                {@render customFieldRow(fieldDef, screenField, currentValue, fieldEditable)}
              {/if}
            {/if}
          {/each}
        </div>
      {/if}
    {/if}

    <!-- Virtual Fields Section (read-only, from request portal submission) -->
    {#if item?.request_type_id && requestTypeFields.length > 0}
      {@const visibleVirtualFields = requestTypeFields.filter(f => {
        if (f.field_type !== 'virtual') return false;
        const v = item.virtual_field_data?.[f.field_identifier];
        return v !== undefined && v !== null && v !== '';
      })}
      {#if visibleVirtualFields.length > 0}
        <div class="border-t my-3" style="border-color: var(--ds-border);"></div>
        <div class="flex items-center justify-between mb-2">
          <Text variant="subtle" size="xs" weight="semibold" class="uppercase tracking-wider">{t('fields.requestFormFields')}</Text>
        </div>
        <div class="space-y-1">
          {#each visibleVirtualFields as field (field.id)}
            {@const value = item.virtual_field_data[field.field_identifier]}
            {@const label = field.display_name || field.field_label || field.field_name || field.field_identifier}
            <div class="px-2 py-1.5 flex items-start justify-between gap-3 text-sm">
              <Text variant="subtle" size="sm">{label}</Text>
              <span class="text-right break-words" style="color: var(--ds-text); white-space: pre-wrap;">
                {formatVirtualFieldValue(field, value)}
              </span>
            </div>
          {/each}
        </div>
      {/if}
    {/if}

    <!-- Development Links (SCM) - only show for non-personal workspaces -->
    {#if workspace && !workspace.is_personal && item?.id}
      <ItemSCMLinks
        bind:this={scmLinksRef}
        itemId={item.id}
        onaddlink={() => showAddSCMLinkModal = true}
        oncreatebranch={() => showCreateBranchModal = true}
        oncreatepr={(detail) => {
          selectedBranchLink = detail.link;
          showCreatePRFromBranchModal = true;
        }}
      />
    {/if}

    <!-- Integration Links (Notion, etc.) -->
    {#if detailItemId && item?.workspace_id}
      <ZammadItemPanel itemId={detailItemId} workspaceId={detailWorkspaceId} {canEdit} />
    {/if}

    <!-- Customer context (WI-1139): requester, organisation history, and
         linked assets. External requests only; expands on demand. The
         WI-1548 duplicate-candidates panel belongs to the same customer
         context, so it shares the guard. -->
    {#if item?.id && isExternalRequest(item)}
      <RequesterOpenTickets itemId={item.id} {canEdit} {onrequestmerge} />
      <CustomerContextSection {item} />
    {/if}

    <!-- Internal users watching the item. Editors can add or remove other
         users; everyone else can only manage their own watch. -->
    {#if item?.id}
      <WatchersSection itemId={item.id} workspaceId={item.workspace_id} {canEdit} />
    {/if}

    <!-- External request participants (WI-1136). Internal items have no
         external audience, so the section only appears for requests that
         originated from the portal or a helpdesk mailbox. -->
    {#if item?.id && isExternalRequest(item)}
      <ParticipantsSection itemId={item.id} {canEdit} />
    {/if}

    {#if item?.id}
      <ItemIntegrationLinks
        bind:this={integrationLinksRef}
        itemId={item.id}
        onaddlink={() => showAddIntegrationLinkModal = true}
      />
    {/if}

    <!-- Personal Tasks (only show for non-personal workspaces) -->
    {#if workspace && !workspace.is_personal}
      <PersonalTasksPanel
        itemId={item?.id}
        workspaceId={item?.workspace_id}
      />
    {/if}
  </div>
</div>

<!-- Add Integration Link Modal -->
{#if showAddIntegrationLinkModal && item?.id}
  <AddIntegrationLinkModal
    itemId={item.id}
    onclose={() => showAddIntegrationLinkModal = false}
    oncreated={() => {
      showAddIntegrationLinkModal = false;
      if (integrationLinksRef) {
        integrationLinksRef.loadLinks?.();
      }
    }}
  />
{/if}

<!-- Add SCM Link Modal -->
{#if showAddSCMLinkModal && item?.id}
  <AddSCMLinkModal
    itemId={item.id}
    onclose={() => showAddSCMLinkModal = false}
    oncreated={() => {
      showAddSCMLinkModal = false;
      // Refresh the links
      if (scmLinksRef) {
        scmLinksRef.loadLinks?.();
      }
    }}
  />
{/if}

<!-- Create Branch Modal -->
{#if showCreateBranchModal && item?.id && itemKey}
  <CreateBranchModal
    itemId={item.id}
    itemKey={itemKey}
    itemTitle={item.title || ''}
    onclose={() => showCreateBranchModal = false}
    oncreated={() => {
      showCreateBranchModal = false;
      // Refresh the links
      if (scmLinksRef) {
        scmLinksRef.loadLinks?.();
      }
    }}
  />
{/if}

<!-- Create PR from Branch Modal -->
{#if showCreatePRFromBranchModal && selectedBranchLink}
  <CreatePRFromBranchModal
    branchLink={selectedBranchLink}
    itemKey={itemKey}
    itemTitle={item?.title || ''}
    onclose={() => {
      showCreatePRFromBranchModal = false;
      selectedBranchLink = null;
    }}
    oncreated={() => {
      showCreatePRFromBranchModal = false;
      selectedBranchLink = null;
      // Refresh the links
      if (scmLinksRef) {
        scmLinksRef.loadLinks?.();
      }
    }}
  />
{/if}
