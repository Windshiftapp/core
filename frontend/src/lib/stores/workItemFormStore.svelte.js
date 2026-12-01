// Centralized reactive state for the work-item create form.

import {
  customFields,
  hierarchyLevels,
  itemTemplates,
  itemTypes,
  screens,
} from '../api/configuration.js';
import { iterations, milestones } from '../api/planning.js';
import { FOREGROUND_READ } from '../api/readScheduler.js';
import { teams } from '../api/teams.js';
import { time } from '../api/time.js';
import { getAssignableUsers, getUsers } from '../api/users.js';
import { workspaces } from '../api/workspaces.js';
import {
  defaultCustomFieldValue,
  isBooleanCustomFieldType,
  isCreateRenderableCustomFieldType,
} from '../utils/customFieldTypes.js';
import { dateInputToISOString } from '../utils/dateFormatter.js';
import { isGenericSubtaskType, sortItemTypesByHierarchy } from '../utils/hierarchy.js';
import {
  isCreateSystemFieldAutoManaged,
  isCreateSystemFieldRenderable,
  isMainColumnScreenField,
  isSystemFieldConfigured,
  systemFieldIdentifiers,
} from '../utils/screenFields.js';
import { isUntouchedTemplateText } from '../utils/templateText.js';
import { parseDuration } from '../utils/timeUtils.js';
import { getSystemFieldName } from './fieldConfig.js';
import { workspaceDataStore } from './workspaceDataStore.svelte.js';

const STORAGE_KEYS = {
  workspace: 'vertex_create_modal_workspace',
  itemType: 'vertex_create_modal_item_type',
};

// System fields managed or rendered outside generated form sections.
const EXCLUDED_SYSTEM_FIELDS = ['status'];

const FIXED_SYSTEM_FIELDS = ['title', 'description'];

/**
 * Default work-item form values. Single source of truth for both initial
 * state and form resets so the create modal starts and restarts the same way.
 * @param {{ itemTypeId?: number|null }} [opts]
 */
function defaultFormData({ itemTypeId = null } = {}) {
  return {
    name: '',
    description: '',
    due_date: '',
    start_date: '',
    end_date: '',
    workspace_id: null,
    priority_id: null,
    milestone_ids: [],
    assignee_id: null,
    team_id: null,
    iteration_id: null,
    project_id: null,
    label_names: [],
    story_points: '',
    estimate: '',
    item_type_id: itemTypeId,
  };
}

class WorkItemFormStore {
  // === Form Data ===
  formData = $state(defaultFormData());
  customFieldValues = $state({});
  selectedLabels = $state([]);
  validationErrors = $state([]);
  pendingDescriptionImages = $state([]);
  // Images pasted into rich-text custom fields before the item exists, keyed by
  // custom field id. Uploaded and reconciled after creation (mirrors the
  // description's deferred-image flow).
  pendingCustomFieldImages = $state({});

  // === Selection Context ===
  selectedWorkspace = $state(null);
  parentItem = $state(null);
  restrictedItemTypes = $state(null);

  // === Data Loading State ===
  users = $state([]);
  usersLoaded = $state(false);

  teams = $state([]);
  teamsLoaded = $state(false);

  allMilestones = $state([]);
  milestones = $state([]);
  milestonesLoading = $state(false);
  milestonesLoaded = $state(false);
  milestonesLoadedForKey = $state(null);

  iterations = $state([]);
  iterationsLoading = $state(false);
  iterationsLoaded = $state(false);
  iterationsLoadedForKey = $state(null);

  timeProjects = $state([]);
  timeProjectsLoading = $state(false);
  timeProjectsLoaded = $state(false);
  timeProjectsLoadedForKey = $state(null);

  itemTypes = $state([]);
  hierarchyLevels = $state([]);
  availableItemTypes = $state([]);
  itemTypesLoaded = $state(false);

  // Templates for the selected type; mandatory bodies lock the picker.
  templateOptions = $state([]);
  mandatoryTemplate = $state(null);
  selectedTemplateId = $state(null);
  templatesLoading = $state(false);
  templateApplyNonce = $state(0);
  // Body of the template last written into the description, and whether it was
  // a mandatory one. Lets a type change swap untouched template text for the
  // new type's template without ever overwriting text the user wrote.
  #appliedTemplateBody = null;
  #appliedTemplateMandatory = false;
  // Deduplicates only the current template fetch.
  #templatesInFlightKey = null;

  customFields = $state([]);

  screenFields = $state([]);
  screenSystemFields = $state([]);
  loadingScreenFields = $state(false);

  workspaceDetails = $state(null);
  currentConfigSet = $state(null);

  // === Cache Keys ===
  configSetLoadedForWorkspace = $state(null);
  screenFieldsLoadedForKey = $state(null);

  // === Persistence State ===
  storedWorkspaceId = $state(null);
  storedItemTypeId = $state(null);
  lastPersistedWorkspaceId = $state(null);
  lastPersistedItemTypeId = $state(null);
  storedItemTypeApplied = $state(false);
  configSetDefaultApplied = $state(false);

  // === Initialization Flag ===
  #initialized = false;
  #generation = 0;
  #controller = new AbortController();

  #readOptions() {
    return { signal: this.#controller.signal };
  }
  #milestonesLoadToken = 0;
  #iterationsLoadToken = 0;
  #timeProjectsLoadToken = 0;

  // === Derived Values (getters) ===

  /**
   * Get the currently selected item type object.
   */
  get selectedItemType() {
    return this.availableItemTypes.find((t) => t.id === this.formData.item_type_id) || null;
  }

  /**
   * Whether the current item type enforces a mandatory template (so the
   * create-modal template picker is disabled and its body auto-applied).
   */
  get templateLocked() {
    return !!this.mandatoryTemplate;
  }

  /**
   * Get priorities from the loaded config set.
   */
  get configSetPriorities() {
    return this.currentConfigSet?.priorities_detailed?.length > 0
      ? this.currentConfigSet.priorities_detailed
      : null;
  }

  /**
   * Get the currently selected assignee object.
   */
  get selectedAssignee() {
    return this.users.find((u) => u.id === this.formData.assignee_id) || null;
  }

  /**
   * Get the currently selected team object.
   */
  get selectedTeam() {
    return this.teams.find((team) => team.id === this.formData.team_id) || null;
  }

  /**
   * Get the currently selected milestone objects (multi-select).
   */
  get selectedMilestones() {
    const ids = this.formData.milestone_ids || [];
    return ids
      .map((id) => this.milestones.find((milestone) => String(milestone.id) === String(id)))
      .filter(Boolean);
  }

  /**
   * Get the currently selected iteration object.
   */
  get selectedIteration() {
    return this.iterations.find((iteration) => iteration.id === this.formData.iteration_id) || null;
  }

  /**
   * Get the currently selected time project object.
   */
  get selectedProject() {
    return this.timeProjects.find((project) => project.id === this.formData.project_id) || null;
  }

  /**
   * Get selected global label IDs for post-create assignment.
   */
  get selectedLabelIds() {
    return (this.selectedLabels || [])
      .map((label) => label?.id)
      .filter((id) => Number.isFinite(id));
  }

  /**
   * Get non-required custom fields for the overflow menu.
   */
  get nonRequiredCustomFields() {
    return this.customFields.filter((cf) => {
      const screenField = this.#screenFieldFor(cf);
      return !screenField?.is_required && !isMainColumnScreenField(screenField);
    });
  }

  /**
   * Long-form custom fields the create screen places in the main column. They
   * render under the description, always visible, required or not.
   */
  get mainColumnCustomFields() {
    return this.customFields
      .map((cf) => ({ field: cf, screenField: this.#screenFieldFor(cf) }))
      .filter(({ screenField }) => isMainColumnScreenField(screenField));
  }

  #screenFieldFor(customField) {
    return this.screenFields.find(
      (f) => f.field_type === 'custom' && parseInt(f.field_identifier, 10) === customField.id
    );
  }

  /**
   * Get optional system fields that should be rendered as full-width controls
   * instead of compact chips.
   */
  get nonRequiredFullSystemFields() {
    return this.screenFields.filter(
      (f) => f.field_type === 'system' && !f.is_required && f.field_identifier === 'labels'
    );
  }

  /**
   * Get required system fields that should be shown as full inputs.
   */
  get requiredSystemFields() {
    return this.screenFields.filter(
      (f) =>
        f.is_required &&
        f.field_type === 'system' &&
        isCreateSystemFieldRenderable(f.field_identifier) &&
        !EXCLUDED_SYSTEM_FIELDS.includes(f.field_identifier) &&
        !FIXED_SYSTEM_FIELDS.includes(f.field_identifier)
    );
  }

  /**
   * Get required custom fields that should be shown as full inputs.
   */
  get requiredCustomFields() {
    return this.customFields.filter((cf) => {
      const screenField = this.screenFields.find(
        (f) => f.field_type === 'custom' && parseInt(f.field_identifier, 10) === cf.id
      );
      return screenField?.is_required === true && !isMainColumnScreenField(screenField);
    });
  }

  // === Data Loading Methods ===

  /**
   * Load assignable users. When workspaceId is provided, fetches only active users
   * via the assignable-users endpoint; otherwise falls back to the general users endpoint.
   */
  async loadTeams() {
    const generation = this.#generation;
    if (this.teamsLoaded) return;
    try {
      const result = await teams.getAll({}, this.#readOptions());
      if (generation !== this.#generation) return;
      this.teams = result || [];
    } catch (error) {
      if (generation !== this.#generation) return;
      if (error?.name === 'AbortError') return;
      console.error('Failed to load teams:', error);
      this.teams = [];
    } finally {
      if (generation === this.#generation) this.teamsLoaded = true;
    }
  }

  async loadUsers(workspaceId = null) {
    const generation = this.#generation;
    if (this.usersLoaded) return;
    try {
      const result = workspaceId
        ? await getAssignableUsers(workspaceId, this.#readOptions())
        : await getUsers(this.#readOptions());
      if (generation !== this.#generation) return;
      this.users = result || [];
      this.usersLoaded = true;
    } catch (error) {
      if (generation !== this.#generation) return;
      if (error?.name === 'AbortError') return;
      console.error('Failed to load users:', error);
      this.users = [];
      this.usersLoaded = true;
    }
  }

  /**
   * Load all milestones.
   */
  async loadMilestones(workspaceId = null, forceReload = false) {
    const numericWorkspaceId = workspaceId ? Number(workspaceId) : null;
    const loadKey = numericWorkspaceId || 'global';
    if (!forceReload && this.milestonesLoaded && this.milestonesLoadedForKey === loadKey) return;

    const token = ++this.#milestonesLoadToken;
    try {
      this.milestonesLoading = true;
      const filters = numericWorkspaceId
        ? { workspace_id: numericWorkspaceId, include_global: true }
        : {};
      const result = await milestones.getAll(filters, this.#readOptions());
      if (token !== this.#milestonesLoadToken) return;

      this.allMilestones = result || [];
      this.milestonesLoaded = true;
      this.milestonesLoadedForKey = loadKey;
      this.#filterMilestones();
    } catch (error) {
      if (token !== this.#milestonesLoadToken) return;
      console.error('Failed to load milestones:', error);
      this.allMilestones = [];
      this.milestones = [];
      this.milestonesLoaded = true;
      this.milestonesLoadedForKey = loadKey;
    } finally {
      if (token === this.#milestonesLoadToken) {
        this.milestonesLoading = false;
      }
    }
  }

  /**
   * Load iterations scoped to the current workspace plus globals.
   */
  async loadIterations(workspaceId = null, forceReload = false) {
    const numericWorkspaceId = workspaceId ? Number(workspaceId) : null;
    const loadKey = numericWorkspaceId || 'global';
    if (!forceReload && this.iterationsLoaded && this.iterationsLoadedForKey === loadKey) return;

    const token = ++this.#iterationsLoadToken;
    try {
      this.iterationsLoading = true;
      const filters = numericWorkspaceId
        ? { workspace_id: numericWorkspaceId, include_global: true }
        : {};
      const result = await iterations.getAll(filters, this.#readOptions());
      if (token !== this.#iterationsLoadToken) return;

      this.iterations = result || [];
      this.iterationsLoaded = true;
      this.iterationsLoadedForKey = loadKey;
    } catch (error) {
      if (token !== this.#iterationsLoadToken) return;
      console.error('Failed to load iterations:', error);
      this.iterations = [];
      this.iterationsLoaded = true;
      this.iterationsLoadedForKey = loadKey;
    } finally {
      if (token === this.#iterationsLoadToken) {
        this.iterationsLoading = false;
      }
    }
  }

  /**
   * Load time projects available to the selected workspace.
   */
  async loadTimeProjects(workspaceId = null, forceReload = false) {
    const numericWorkspaceId = workspaceId ? Number(workspaceId) : null;
    const loadKey = numericWorkspaceId || 'none';
    if (!numericWorkspaceId) {
      this.timeProjects = [];
      this.timeProjectsLoaded = false;
      this.timeProjectsLoadedForKey = null;
      return;
    }
    if (!forceReload && this.timeProjectsLoaded && this.timeProjectsLoadedForKey === loadKey)
      return;

    const token = ++this.#timeProjectsLoadToken;
    try {
      this.timeProjectsLoading = true;
      const result = await time.projects.getByWorkspace(numericWorkspaceId, this.#readOptions());
      if (token !== this.#timeProjectsLoadToken) return;

      this.timeProjects = result || [];
      this.timeProjectsLoaded = true;
      this.timeProjectsLoadedForKey = loadKey;
    } catch (error) {
      if (token !== this.#timeProjectsLoadToken) return;
      console.error('Failed to load time projects:', error);
      this.timeProjects = [];
      this.timeProjectsLoaded = true;
      this.timeProjectsLoadedForKey = loadKey;
    } finally {
      if (token === this.#timeProjectsLoadToken) {
        this.timeProjectsLoading = false;
      }
    }
  }

  /**
   * Filter milestones based on workspace categories, while always keeping
   * global milestones available in workspace-scoped forms.
   */
  #filterMilestones() {
    if (!this.workspaceDetails?.milestone_categories?.length) {
      this.milestones = this.allMilestones;
    } else {
      const allowedCategoryIds = this.workspaceDetails.milestone_categories;
      this.milestones = this.allMilestones.filter(
        (m) => m.is_global || allowedCategoryIds.includes(m.category_id)
      );
    }
  }

  /**
   * Load workspace details and filter milestones.
   */
  async loadWorkspaceDetails(workspaceId) {
    const generation = this.#generation;
    if (!workspaceId) {
      this.workspaceDetails = null;
      this.iterations = [];
      this.timeProjects = [];
      this.#filterMilestones();
      return;
    }
    try {
      const workspace = await workspaces.get(workspaceId, this.#readOptions());
      if (generation !== this.#generation) return;
      this.workspaceDetails = workspace;
      await Promise.all([
        this.loadMilestones(workspaceId),
        this.loadIterations(workspaceId),
        this.loadTimeProjects(workspaceId),
      ]);
    } catch (error) {
      if (generation !== this.#generation) return;
      console.error('Failed to load workspace details:', error);
      this.workspaceDetails = null;
      this.#filterMilestones();
    }
  }

  /**
   * Load all item types and hierarchy levels.
   */
  async loadItemTypes(forceReload = false) {
    const generation = this.#generation;
    if (this.itemTypesLoaded && !forceReload) return;
    try {
      const [itemTypesResult, hierarchyLevelsResult] = await Promise.all([
        itemTypes.getAll({}, this.#readOptions()),
        hierarchyLevels.getAll({}, this.#readOptions()),
      ]);
      if (generation !== this.#generation) return;
      this.itemTypes = itemTypesResult || [];
      this.hierarchyLevels = hierarchyLevelsResult || [];

      this.#updateAvailableItemTypes();
      this.itemTypesLoaded = true;
    } catch (error) {
      if (generation !== this.#generation) return;
      console.error('Failed to load item types:', error);
      this.itemTypes = [];
      this.hierarchyLevels = [];
      this.availableItemTypes = [];
      this.itemTypesLoaded = true;
    }
  }

  /**
   * Update available item types based on restrictions and config set.
   */
  #updateAvailableItemTypes() {
    let baseTypes = this.itemTypes;

    // Apply restricted item types if set (child item creation)
    if (this.restrictedItemTypes?.length > 0) {
      baseTypes = this.restrictedItemTypes;
    } else if (!this.parentItem) {
      // A level -1 generic sub-task is invalid without a parent. The API also
      // enforces this, but hiding it prevents an avoidable failed submission.
      baseTypes = baseTypes.filter((type) => !isGenericSubtaskType(type));
    }

    // Apply config set item type restrictions
    if (this.currentConfigSet?.item_type_configs?.length > 0) {
      const allowedItemTypeIds = this.currentConfigSet.item_type_configs.map((c) => c.item_type_id);
      baseTypes = baseTypes.filter((t) => allowedItemTypeIds.includes(t.id));
    }

    this.availableItemTypes = sortItemTypesByHierarchy(baseTypes);

    // Auto-select first item type if current is invalid
    if (
      this.availableItemTypes.length > 0 &&
      !this.availableItemTypes.find((t) => t.id === this.formData.item_type_id)
    ) {
      this.formData.item_type_id = this.availableItemTypes[0].id;
    }

    // Load templates for the resolved type so a mandatory template auto-applies
    // before the create modal's editor mounts (WI-438).
    this.loadTemplatesForCurrentType();
  }

  /**
   * Resolve a workspace's effective configuration without disturbing the
   * active route scope. The shared cache only holds the route's workspace;
   * activating it here for another workspace would fight the app shell's
   * route hydration and can ping-pong forever when the create modal targets
   * a workspace other than the one behind it.
   */
  #effectiveConfig(workspaceId, itemTypeId = null) {
    if (Number(workspaceDataStore.workspaceId) === Number(workspaceId)) {
      return workspaceDataStore.screenConfig(itemTypeId);
    }
    return workspaces.getEffectiveConfig(workspaceId, itemTypeId, {
      ...FOREGROUND_READ,
      ...this.#readOptions(),
    });
  }

  /**
   * Load the workspace's effective configuration (resolved once per workspace
   * by the backend: assigned config set, else the global default) and project
   * the parts the create flow needs onto currentConfigSet.
   */
  async loadConfigSetForWorkspace(workspaceId) {
    const generation = this.#generation;
    if (this.configSetLoadedForWorkspace === workspaceId) return;
    try {
      const config = await this.#effectiveConfig(workspaceId, null);
      if (generation !== this.#generation) return;
      this.currentConfigSet = config
        ? {
            priorities_detailed: config.priorities || [],
            item_type_configs: (config.item_type_ids || []).map((id) => ({ item_type_id: id })),
            default_item_type_id: config.default_item_type_id ?? null,
          }
        : null;
      this.configSetLoadedForWorkspace = workspaceId;
      this.#updateAvailableItemTypes();
    } catch (error) {
      if (generation !== this.#generation) return;
      console.error('Failed to load config set:', error);
      this.currentConfigSet = null;
      this.configSetLoadedForWorkspace = workspaceId;
      this.#updateAvailableItemTypes();
    }
  }

  /**
   * Resolve the create screen ID for an item type in the given workspace.
   */
  async #resolveCreateScreenId(workspaceId, itemTypeId) {
    const config = await this.#effectiveConfig(workspaceId, itemTypeId);
    return config?.screens?.create ?? 1;
  }

  /**
   * Load the create screen and the custom field definitions it references in
   * one pass, so the rendered fields and their required flags cannot disagree.
   */
  async loadScreenFieldsForItemType(workspaceId, itemTypeId) {
    const generation = this.#generation;
    const key = `${workspaceId}-${itemTypeId}`;
    if (this.loadingScreenFields || this.screenFieldsLoadedForKey === key) return;
    try {
      this.loadingScreenFields = true;
      const createScreenId = await this.#resolveCreateScreenId(workspaceId, itemTypeId);
      if (generation !== this.#generation) return;
      const [fields, definitions] = await Promise.all([
        createScreenId ? screens.getFields(createScreenId, this.#readOptions()) : [],
        customFields.getAll({}, this.#readOptions()),
      ]);
      if (generation !== this.#generation) return;
      this.screenFields = fields || [];

      this.screenSystemFields = this.screenFields
        .filter((field) => field.field_type === 'system')
        .map((field) => field.field_identifier);

      const customFieldIds = new Set(
        this.screenFields
          .filter((field) => field.field_type === 'custom')
          .map((field) => parseInt(field.field_identifier, 10))
      );

      // Linking fields need an existing item and cannot be filled during
      // create, so keep them out of the rendered fields and the payload.
      this.customFields = (definitions || []).filter(
        (field) =>
          customFieldIds.has(field.id) && isCreateRenderableCustomFieldType(field.field_type)
      );

      // Keep values the user already entered for fields that remain configured
      // across the workspace/type change; only fields new to the screen get
      // their default. Resetting wholesale silently discarded picks when the
      // item type changed after a field was filled.
      const previousValues = this.customFieldValues;
      this.customFieldValues = {};
      this.customFields.forEach((field) => {
        const previous = previousValues[field.id];
        this.customFieldValues[field.id] =
          previous !== undefined && previous !== null && previous !== ''
            ? previous
            : defaultCustomFieldValue(field.field_type);
      });

      this.screenFieldsLoadedForKey = key;
    } catch (error) {
      if (generation !== this.#generation) return;
      console.error('Failed to load screen fields:', error);
      this.screenSystemFields = ['priority', 'milestone'];
      this.screenFields = [];
      this.customFields = [];
      this.customFieldValues = {};
      this.screenFieldsLoadedForKey = key;
    } finally {
      if (generation === this.#generation) this.loadingScreenFields = false;
    }
  }

  // === Field Helpers ===

  /**
   * Check if a system field is required.
   */
  isFieldRequired(fieldIdentifier) {
    const screenField = this.screenFields.find(
      (f) =>
        f.field_type === 'system' &&
        systemFieldIdentifiers(fieldIdentifier).includes(f.field_identifier)
    );
    return screenField?.is_required === true;
  }

  /**
   * Check if a system field is configured (in screen fields).
   */
  isFieldConfigured(fieldIdentifier) {
    return isSystemFieldConfigured(this.screenSystemFields, fieldIdentifier);
  }

  // === Selection Methods ===

  /**
   * Set the selected workspace.
   */
  setWorkspace(workspace) {
    const nextWorkspaceID = workspace?.id || null;
    if (this.formData.workspace_id && this.formData.workspace_id !== nextWorkspaceID) {
      this.formData.label_names = [];
      this.selectedLabels = [];
    }
    this.selectedWorkspace = workspace;
    this.formData.workspace_id = nextWorkspaceID;

    if (workspace?.id) {
      this.#persistWorkspaceSelection(workspace.id);
      this.loadWorkspaceDetails(workspace.id);
      this.loadConfigSetForWorkspace(workspace.id);
    } else {
      this.workspaceDetails = null;
      this.#filterMilestones();
    }
  }

  /**
   * Set the selected item type.
   */
  setItemType(itemTypeId) {
    this.formData.item_type_id = itemTypeId;
    this.#persistItemTypeSelection(itemTypeId);
    this.loadTemplatesForCurrentType();
  }

  // True when the description is empty or still holds the last applied
  // template body exactly as applied (ignoring editor formatting).
  #descriptionIsUntouchedTemplate() {
    return isUntouchedTemplateText(this.formData.description, this.#appliedTemplateBody);
  }

  #setDescriptionFromTemplate(body, mandatory) {
    this.formData.description = body;
    this.#appliedTemplateBody = body || null;
    this.#appliedTemplateMandatory = mandatory && !!body;
    this.templateApplyNonce += 1;
  }

  // Load selectable and mandatory templates for the current workspace and type.
  async loadTemplatesForCurrentType() {
    const generation = this.#generation;
    const workspaceId = this.formData.workspace_id;
    const itemTypeId = this.formData.item_type_id;
    if (!workspaceId || !itemTypeId) {
      this.templateOptions = [];
      this.mandatoryTemplate = null;
      this.selectedTemplateId = null;
      this.#templatesInFlightKey = null;
      return;
    }
    // Wait for the workspace's effective configuration first: the unfiltered
    // global catalog can hold a type this workspace does not bind, and a
    // request for its templates 404s before the config set filters it out.
    if (this.configSetLoadedForWorkspace !== workspaceId) return;

    const key = `${workspaceId}:${itemTypeId}`;
    // Never cache resolved keys: templates can change while the modal is open.
    if (this.#templatesInFlightKey === key) return;
    this.#templatesInFlightKey = key;

    this.templatesLoading = true;
    try {
      const list =
        (await itemTemplates.getAll(
          workspaceId,
          { item_type_id: itemTypeId },
          this.#readOptions()
        )) ?? [];
      // Guard against an out-of-order response after another type change.
      if (
        generation !== this.#generation ||
        `${this.formData.workspace_id}:${this.formData.item_type_id}` !== key
      )
        return;

      const mandatory = list.find((t) => t.mode === 'mandatory') || null;
      this.templateOptions = list.filter((t) => t.mode === 'selectable');
      this.mandatoryTemplate = mandatory;
      if (mandatory) {
        this.selectedTemplateId = mandatory.id;
        // Replace an empty description or untouched template text (e.g. the
        // previous type's template); never overwrite text the user wrote.
        if (this.#descriptionIsUntouchedTemplate()) {
          this.#setDescriptionFromTemplate(mandatory.description_body || '', true);
        }
      } else {
        this.selectedTemplateId = null;
        // The new type has no mandatory template: drop the previous type's
        // untouched mandatory text instead of carrying it over.
        if (
          this.#appliedTemplateMandatory &&
          this.formData.description?.trim() &&
          this.#descriptionIsUntouchedTemplate()
        ) {
          this.#setDescriptionFromTemplate('', false);
        }
      }
    } catch (err) {
      if (generation !== this.#generation) return;
      console.error('Failed to load item templates:', err);
      this.templateOptions = [];
      this.mandatoryTemplate = null;
    } finally {
      if (generation === this.#generation) {
        if (this.#templatesInFlightKey === key) this.#templatesInFlightKey = null;
        this.templatesLoading = false;
      }
    }
  }

  /**
   * Apply a selectable template's body into the description (from the picker).
   */
  applyTemplate(templateId) {
    const tmpl = this.templateOptions.find((t) => t.id === templateId);
    if (!tmpl) return;
    this.selectedTemplateId = templateId;
    this.#setDescriptionFromTemplate(tmpl.description_body || '', false);
  }

  /**
   * Set the parent item context (for child item creation).
   */
  setParentItem(parent, allowedItemTypes = null) {
    this.parentItem = parent;
    this.restrictedItemTypes = allowedItemTypes;
    this.#updateAvailableItemTypes();
  }

  // === Persistence ===

  /**
   * Load stored selections from localStorage.
   */
  loadStoredSelections() {
    if (typeof window === 'undefined') return;
    try {
      const workspaceValue = window.localStorage.getItem(STORAGE_KEYS.workspace);
      if (workspaceValue) {
        const parsedWorkspace = parseInt(workspaceValue, 10);
        this.storedWorkspaceId = Number.isNaN(parsedWorkspace) ? null : parsedWorkspace;
      }
    } catch {
      this.storedWorkspaceId = null;
    }
    try {
      const itemTypeValue = window.localStorage.getItem(STORAGE_KEYS.itemType);
      if (itemTypeValue) {
        const parsedItemType = parseInt(itemTypeValue, 10);
        this.storedItemTypeId = Number.isNaN(parsedItemType) ? null : parsedItemType;
      }
    } catch {
      this.storedItemTypeId = null;
    }
  }

  #persistWorkspaceSelection(workspaceId) {
    if (typeof window === 'undefined' || !workspaceId) return;
    if (workspaceId === this.lastPersistedWorkspaceId) return;
    try {
      window.localStorage.setItem(STORAGE_KEYS.workspace, String(workspaceId));
      this.storedWorkspaceId = workspaceId;
      this.lastPersistedWorkspaceId = workspaceId;
    } catch {
      // Ignore localStorage errors
    }
  }

  #persistItemTypeSelection(itemTypeId) {
    if (typeof window === 'undefined' || !itemTypeId) return;
    if (itemTypeId === this.lastPersistedItemTypeId) return;
    try {
      window.localStorage.setItem(STORAGE_KEYS.itemType, String(itemTypeId));
      this.storedItemTypeId = itemTypeId;
      this.lastPersistedItemTypeId = itemTypeId;
    } catch {
      // Ignore localStorage errors
    }
  }

  /**
   * Apply stored workspace selection if available.
   */
  applyStoredWorkspace(workspaces) {
    if (!this.formData.workspace_id && this.storedWorkspaceId && workspaces.length > 0) {
      const storedWorkspace = workspaces.find((w) => w.id === this.storedWorkspaceId);
      if (storedWorkspace) {
        this.setWorkspace(storedWorkspace);
      }
    }
  }

  /**
   * Apply stored item type selection if available.
   */
  applyStoredItemType() {
    // Don't apply stored item type when creating child items
    if (
      this.storedItemTypeId &&
      this.availableItemTypes.length > 0 &&
      !this.storedItemTypeApplied &&
      !this.restrictedItemTypes
    ) {
      const storedItemType = this.availableItemTypes.find(
        (type) => type.id === this.storedItemTypeId
      );
      if (storedItemType) {
        this.formData.item_type_id = storedItemType.id;
      }
      this.storedItemTypeApplied = true;
    }
  }

  /**
   * Apply config set default item type if no valid stored type.
   */
  applyConfigSetDefault() {
    if (
      this.availableItemTypes.length > 0 &&
      this.currentConfigSet?.default_item_type_id &&
      !this.configSetDefaultApplied
    ) {
      const hasValidStoredType =
        this.storedItemTypeId &&
        this.availableItemTypes.find((type) => type.id === this.storedItemTypeId);
      if (!hasValidStoredType) {
        const configDefault = this.availableItemTypes.find(
          (type) => type.id === this.currentConfigSet.default_item_type_id
        );
        if (configDefault) {
          this.formData.item_type_id = configDefault.id;
        }
      }
      this.configSetDefaultApplied = true;
    }
  }

  // === Deferred Description Image Uploads ===

  /**
   * Track an image inserted before the item exists so it can be uploaded after creation.
   */
  addPendingDescriptionImage(image) {
    if (!image?.file || !image?.url) return;
    this.pendingDescriptionImages = [...this.pendingDescriptionImages, image];
  }

  /**
   * Clear tracked pending images and optionally revoke their local preview URLs.
   */
  clearPendingDescriptionImages(revokeUrls = true) {
    if (revokeUrls && typeof URL !== 'undefined') {
      this.pendingDescriptionImages.forEach((image) => {
        if (image?.url?.startsWith('blob:')) {
          URL.revokeObjectURL(image.url);
        }
      });
    }
    this.pendingDescriptionImages = [];
  }

  /**
   * Track an image pasted into a rich-text custom field before the item exists.
   * Keyed by field id so each field's deferred images reconcile independently.
   */
  addPendingCustomFieldImage(fieldId, image) {
    if (!image?.file || !image?.url || fieldId == null) return;
    const existing = this.pendingCustomFieldImages[fieldId] || [];
    this.pendingCustomFieldImages = {
      ...this.pendingCustomFieldImages,
      [fieldId]: [...existing, image],
    };
  }

  /**
   * Clear tracked pending custom-field images and optionally revoke their local
   * preview URLs.
   */
  clearPendingCustomFieldImages(revokeUrls = true) {
    if (revokeUrls && typeof URL !== 'undefined') {
      for (const images of Object.values(this.pendingCustomFieldImages)) {
        (images || []).forEach((image) => {
          if (image?.url?.startsWith('blob:')) {
            URL.revokeObjectURL(image.url);
          }
        });
      }
    }
    this.pendingCustomFieldImages = {};
  }

  // === Validation ===

  #getSystemFieldValue(identifier) {
    switch (identifier) {
      case 'title':
        return this.formData.name;
      case 'milestone':
        return this.formData.milestone_ids;
      case 'labels':
        return this.selectedLabelIds;
      case 'estimate_minutes':
      case 'estimate':
        return this.formData.estimate;
      default:
        return this.formData[identifier] ?? this.formData[`${identifier}_id`];
    }
  }

  #isEmptyValue(value) {
    if (Array.isArray(value)) return value.length === 0;
    return value === undefined || value === null || value === '';
  }

  #parsedStoryPoints() {
    const raw = this.formData.story_points;
    if (raw === undefined || raw === null || raw === '') return null;
    const parsed = parseFloat(raw);
    return Number.isFinite(parsed) && parsed >= 0 ? parsed : null;
  }

  #parsedEstimateMinutes() {
    const raw = (this.formData.estimate || '').trim();
    if (!raw) return null;
    const minutes = parseDuration(raw);
    return Number.isFinite(minutes) && minutes > 0 ? Math.round(minutes) : null;
  }

  /**
   * Validate the form and return whether it's valid.
   */
  validate() {
    const errors = [];

    for (const field of this.screenFields) {
      if (field.is_required) {
        if (field.field_type === 'system') {
          const identifier = field.field_identifier;
          // Skip fields that create manages automatically or cannot currently
          // submit. The screen editor is being tightened separately so admins
          // cannot create impossible required-field states.
          if (
            isCreateSystemFieldAutoManaged(identifier) ||
            !isCreateSystemFieldRenderable(identifier)
          ) {
            continue;
          }
          const value = this.#getSystemFieldValue(identifier);
          const labelIdentifier = identifier === 'estimate_minutes' ? 'estimate' : identifier;
          const label = getSystemFieldName(labelIdentifier);
          if (this.#isEmptyValue(value)) {
            errors.push(`${label} is required`);
          } else if (identifier === 'story_points' && this.#parsedStoryPoints() === null) {
            errors.push(`${label} must be a valid number`);
          } else if (
            (identifier === 'estimate' || identifier === 'estimate_minutes') &&
            this.#parsedEstimateMinutes() === null
          ) {
            errors.push(`${label} must be a valid duration`);
          }
        } else if (field.field_type === 'custom') {
          const fieldId = parseInt(field.field_identifier, 10);
          // Only renderable fields are in customFields; a linking field or a
          // definition that did not load cannot be filled on create, so a
          // legacy required flag must not block submission forever.
          const fieldDef = this.customFields.find((f) => f.id === fieldId);
          if (!fieldDef || isBooleanCustomFieldType(fieldDef.field_type)) continue;
          if (this.#isEmptyValue(this.customFieldValues[fieldId])) {
            errors.push(`${fieldDef.name} is required`);
          }
        }
      }
    }

    this.validationErrors = errors;
    return errors.length === 0;
  }

  // === Form Data for API ===

  /**
   * Get form data formatted for the API.
   */
  getFormData() {
    return {
      workspace_id: this.selectedWorkspace?.id || this.formData.workspace_id,
      title: this.formData.name,
      description: this.formData.description || '',
      priority_id: this.formData.priority_id || null,
      milestone_ids: Array.isArray(this.formData.milestone_ids) ? this.formData.milestone_ids : [],
      assignee_id: this.formData.assignee_id || null,
      team_id: this.formData.team_id || null,
      label_ids: this.selectedLabelIds,
      iteration_id: this.formData.iteration_id || null,
      project_id: this.formData.project_id || null,
      story_points: this.#parsedStoryPoints(),
      estimate_minutes: this.#parsedEstimateMinutes(),
      due_date: dateInputToISOString(this.formData.due_date),
      start_date: dateInputToISOString(this.formData.start_date),
      end_date: dateInputToISOString(this.formData.end_date),
      item_type_id: this.formData.item_type_id,
      parent_id: this.parentItem?.id || null,
      custom_field_values: this.customFieldValues,
    };
  }

  // === Reset ===

  /**
   * Reset form state while keeping loaded reference data.
   */
  resetForm() {
    this.formData = defaultFormData({
      itemTypeId: this.availableItemTypes.length > 0 ? this.availableItemTypes[0].id : null,
    });
    // Keep one defined value per rendered field. Blanking the map to {} while
    // customFields still holds the old screen leaves `bind:value` undefined on
    // reopen, which makes Svelte throw props_invalid_value.
    this.customFieldValues = Object.fromEntries(
      this.customFields.map((field) => [field.id, defaultCustomFieldValue(field.field_type)])
    );
    this.selectedLabels = [];
    this.validationErrors = [];
    this.clearPendingDescriptionImages();
    this.clearPendingCustomFieldImages();
    this.selectedWorkspace = null;
    this.parentItem = null;
    this.restrictedItemTypes = null;
    this.workspaceDetails = null;

    // Reset cache keys to force reload for new workspace/item type
    this.configSetLoadedForWorkspace = null;
    this.screenFieldsLoadedForKey = null;
    this.storedItemTypeApplied = false;
    this.configSetDefaultApplied = false;

    // Reset template state (WI-438) so a new modal doesn't inherit the prior
    // type's picker options / mandatory lock.
    this.templateOptions = [];
    this.mandatoryTemplate = null;
    this.selectedTemplateId = null;
    this.#templatesInFlightKey = null;
    this.#appliedTemplateBody = null;
    this.#appliedTemplateMandatory = false;

    // Keep loaded data (users, milestones, itemTypes, customFields, etc.)
  }

  /**
   * Full reset including all loaded data.
   */
  reset() {
    this.#generation += 1;
    this.#controller.abort();
    this.#controller = new AbortController();
    this.#milestonesLoadToken += 1;
    this.#iterationsLoadToken += 1;
    this.#timeProjectsLoadToken += 1;
    this.resetForm();
    this.formData = defaultFormData();
    this.customFieldValues = {};
    this.teams = [];
    this.teamsLoaded = false;
    this.templatesLoading = false;

    // Reset all loaded data
    this.users = [];
    this.usersLoaded = false;
    this.allMilestones = [];
    this.milestones = [];
    this.milestonesLoading = false;
    this.milestonesLoaded = false;
    this.milestonesLoadedForKey = null;
    this.iterations = [];
    this.iterationsLoading = false;
    this.iterationsLoaded = false;
    this.iterationsLoadedForKey = null;
    this.timeProjects = [];
    this.timeProjectsLoading = false;
    this.timeProjectsLoaded = false;
    this.timeProjectsLoadedForKey = null;
    this.itemTypes = [];
    this.hierarchyLevels = [];
    this.availableItemTypes = [];
    this.itemTypesLoaded = false;
    this.customFields = [];
    this.selectedLabels = [];
    this.screenFields = [];
    this.screenSystemFields = [];
    this.loadingScreenFields = false;
    this.currentConfigSet = null;
    this.#initialized = false;
  }

  // === Initialize ===

  /**
   * Initialize the store (called when form opens).
   * Loads reference data if not already loaded.
   */
  async init() {
    const generation = this.#generation;
    if (this.#initialized) return;

    this.loadStoredSelections();
    await Promise.all([
      this.loadUsers(),
      this.loadTeams(),
      this.loadMilestones(),
      this.loadItemTypes(),
    ]);
    if (generation === this.#generation) this.#initialized = true;
  }

  /**
   * Ensure store is ready to use (call before rendering form).
   */
  async ensureReady() {
    await this.init();
  }
}

export const workItemFormStore = new WorkItemFormStore();
