// Built-in work-item field catalog.
//
// Each entry owns one stable identity plus the capabilities that decide where
// the field may be offered. Consumers (screen editor, board cards, list
// columns, action nodes, asset mappings) read these capabilities instead of
// keeping their own copies of the field list or exclusion rules. `identifier`
// is the identity persisted by screens, cards, and columns; operation-specific
// wire names live on the capability that needs them.
//
// Query-language filter choices are not duplicated here: the backend QL
// catalog (queryLanguage.getCatalog) is authoritative for what can be queried.
// fieldNameMapping.js resolves persisted action/QL keys back to these
// identifiers.
//
// Capabilities:
//   screen         field can be placed on an item screen
//   card           field can be shown on a board card
//   listColumn     field can be shown as a list column
//   write          field can be updated by a set_field action node
//   condition      field can be evaluated by a condition node
//   updateTrigger  field can filter an item-updated trigger
//   itemSource     field can be an item-field source for asset mappings

export const BUILTIN_FIELDS = [
  {
    identifier: 'key',
    name: 'Key',
    i18nKey: 'key',
    type: 'text',
    category: 'basic',
    aliases: [],
    capabilities: {
      screen: { available: true, autoManaged: true },
      listColumn: { required: true },
    },
  },
  {
    identifier: 'title',
    name: 'Title',
    i18nKey: 'title',
    type: 'text',
    category: 'basic',
    aliases: [],
    capabilities: {
      screen: { available: true, createRenderable: true, alwaysVisible: true },
      listColumn: { required: true },
      write: { fieldName: 'title' },
      condition: { fieldName: 'title' },
      updateTrigger: { fieldName: 'title' },
      itemSource: { fieldName: 'title' },
    },
  },
  {
    identifier: 'description',
    name: 'Description',
    i18nKey: 'description',
    type: 'textarea',
    category: 'basic',
    aliases: [],
    capabilities: {
      screen: { available: true, createRenderable: true, alwaysVisible: true, hint: true },
      write: { fieldName: 'description' },
      condition: { fieldName: 'description' },
      updateTrigger: { fieldName: 'description' },
      itemSource: { fieldName: 'description' },
    },
  },
  {
    identifier: 'status',
    name: 'Status',
    i18nKey: 'status',
    type: 'select',
    pickerType: 'enum',
    category: 'workflow',
    aliases: ['status_id', 'statusId'],
    capabilities: {
      screen: { available: true, autoManaged: true, alwaysVisible: true },
      card: { selectable: true },
      listColumn: { required: false },
      write: { fieldName: 'status_id' },
      condition: { fieldName: 'status_id' },
      // Status changes dispatch as status_transition, not item_updated.
      itemSource: { fieldName: 'status_id' },
    },
  },
  {
    identifier: 'priority',
    name: 'Priority',
    i18nKey: 'priority',
    type: 'select',
    pickerType: 'enum',
    category: 'workflow',
    aliases: ['priority_id', 'priorityId'],
    capabilities: {
      screen: { available: true, createRenderable: true },
      card: { selectable: true },
      listColumn: { required: false },
      write: { fieldName: 'priority_id' },
      condition: { fieldName: 'priority_id' },
      updateTrigger: { fieldName: 'priority_id' },
      itemSource: { fieldName: 'priority_id' },
    },
  },
  {
    identifier: 'assignee',
    name: 'Assignee',
    i18nKey: 'assignee',
    type: 'select',
    pickerType: 'user',
    category: 'people',
    aliases: ['assignee_id', 'assigneeId'],
    capabilities: {
      screen: { available: true, createRenderable: true },
      listColumn: { required: false },
      write: { fieldName: 'assignee_id' },
      condition: { fieldName: 'assignee_id' },
      updateTrigger: { fieldName: 'assignee_id' },
      itemSource: { fieldName: 'assignee_id' },
    },
  },
  {
    identifier: 'reporter',
    name: 'Reporter',
    i18nKey: 'reporter',
    type: 'select',
    pickerType: 'user',
    category: 'people',
    aliases: ['creator', 'creator_id', 'creatorId', 'reporter_id', 'reporterId'],
    capabilities: {
      write: { fieldName: 'creator_id' },
      condition: { fieldName: 'creator_id' },
      updateTrigger: { fieldName: 'creator_id' },
      itemSource: { fieldName: 'creator_id' },
    },
  },
  {
    identifier: 'team',
    name: 'Team',
    i18nKey: 'team',
    type: 'select',
    pickerType: 'enum',
    category: 'people',
    aliases: ['team_id', 'teamId'],
    capabilities: {
      screen: { available: true, createRenderable: true },
      condition: { fieldName: 'team_id' },
      itemSource: { fieldName: 'team_id' },
    },
  },
  {
    identifier: 'milestone',
    name: 'Milestone',
    i18nKey: 'milestone',
    type: 'select',
    pickerType: 'enum',
    category: 'workflow',
    aliases: ['milestone_id', 'milestone_ids', 'milestoneId', 'milestones'],
    capabilities: {
      screen: { available: true, createRenderable: true },
      card: { selectable: true },
      listColumn: { required: false },
      write: { fieldName: 'milestone_ids' },
      condition: { fieldName: 'milestone_ids' },
      // Update events key milestone changes as "milestones"; the trigger
      // matcher normalizes both spellings.
      updateTrigger: { fieldName: 'milestone_ids', eventKey: 'milestones' },
      itemSource: { fieldName: 'milestone_id' },
    },
  },
  {
    identifier: 'iteration',
    name: 'Iteration',
    i18nKey: 'iteration',
    type: 'select',
    pickerType: 'enum',
    category: 'workflow',
    aliases: ['iteration_id', 'iterationId'],
    capabilities: {
      screen: { available: true, createRenderable: true },
      card: { selectable: true },
      listColumn: { required: false },
      write: { fieldName: 'iteration_id' },
      condition: { fieldName: 'iteration_id' },
      updateTrigger: { fieldName: 'iteration_id' },
      itemSource: { fieldName: 'iteration_id' },
    },
  },
  {
    identifier: 'project',
    name: 'Project',
    i18nKey: 'project',
    type: 'select',
    pickerType: 'enum',
    category: 'workflow',
    aliases: ['project_id', 'projectId'],
    capabilities: {
      screen: { available: true, createRenderable: true },
      card: { selectable: true },
      listColumn: { required: false },
      write: { fieldName: 'project_id' },
      condition: { fieldName: 'project_id' },
      updateTrigger: { fieldName: 'project_id' },
      itemSource: { fieldName: 'project_id' },
    },
  },
  {
    identifier: 'parent',
    name: 'Parent',
    i18nKey: 'parent',
    type: 'text',
    pickerType: 'reference',
    category: 'workflow',
    aliases: ['parent_id', 'parentId'],
    capabilities: {
      screen: { available: true, autoManaged: true },
      card: { selectable: true },
      write: { fieldName: 'parent_id' },
      condition: { fieldName: 'parent_id' },
      updateTrigger: { fieldName: 'parent_id' },
      itemSource: { fieldName: 'parent_id' },
    },
  },
  {
    identifier: 'story_points',
    name: 'Story Points',
    i18nKey: 'storyPoints',
    type: 'number',
    category: 'workflow',
    aliases: ['storyPoints'],
    capabilities: {
      screen: { available: true, createRenderable: true },
      card: { selectable: true },
      listColumn: { required: false },
      write: { fieldName: 'story_points' },
      condition: { fieldName: 'story_points' },
      updateTrigger: { fieldName: 'story_points' },
      itemSource: { fieldName: 'story_points' },
    },
  },
  {
    identifier: 'estimate',
    name: 'Estimate',
    i18nKey: 'estimate',
    type: 'duration',
    category: 'workflow',
    aliases: ['estimate_minutes'],
    capabilities: {
      screen: { available: true, createRenderable: true },
      card: { selectable: true },
      listColumn: { required: false },
      write: { fieldName: 'estimate_minutes' },
      condition: { fieldName: 'estimate_minutes' },
      updateTrigger: { fieldName: 'estimate_minutes' },
      itemSource: { fieldName: 'estimate_minutes' },
    },
  },
  {
    identifier: 'labels',
    name: 'Labels',
    i18nKey: 'labels',
    type: 'multi-select',
    pickerType: 'enum',
    category: 'workflow',
    aliases: ['label', 'label_ids'],
    capabilities: {
      screen: { available: true, createRenderable: true },
      card: { selectable: true },
      // Label changes are recorded as an item_updated fact with key "labels".
      updateTrigger: { fieldName: 'labels' },
    },
  },
  {
    identifier: 'item_type',
    name: 'Type',
    i18nKey: 'type',
    type: 'select',
    pickerType: 'enum',
    category: 'basic',
    aliases: ['itemType', 'item_type_id', 'itemTypeId', 'type'],
    capabilities: {
      condition: { fieldName: 'item_type_id' },
      updateTrigger: { fieldName: 'item_type_id' },
      itemSource: { fieldName: 'item_type_id' },
    },
  },
  {
    identifier: 'due_date',
    name: 'Due Date',
    i18nKey: 'dueDate',
    type: 'date',
    category: 'dates',
    aliases: ['dueDate'],
    capabilities: {
      screen: { available: true, createRenderable: true },
      card: { selectable: true },
      listColumn: { required: false },
      write: { fieldName: 'due_date' },
      condition: { fieldName: 'due_date' },
      updateTrigger: { fieldName: 'due_date' },
      itemSource: { fieldName: 'due_date' },
    },
  },
  {
    identifier: 'start_date',
    name: 'Start Date',
    i18nKey: 'startDate',
    type: 'date',
    category: 'dates',
    aliases: ['startDate'],
    capabilities: {
      screen: { available: true, createRenderable: true },
      card: { selectable: true },
      listColumn: { required: false },
      write: { fieldName: 'start_date' },
      condition: { fieldName: 'start_date' },
      updateTrigger: { fieldName: 'start_date' },
      itemSource: { fieldName: 'start_date' },
    },
  },
  {
    identifier: 'end_date',
    name: 'End Date',
    i18nKey: 'endDate',
    type: 'date',
    category: 'dates',
    aliases: ['endDate'],
    capabilities: {
      screen: { available: true, createRenderable: true },
      card: { selectable: true },
      listColumn: { required: false },
      write: { fieldName: 'end_date' },
      condition: { fieldName: 'end_date' },
      updateTrigger: { fieldName: 'end_date' },
      itemSource: { fieldName: 'end_date' },
    },
  },
  {
    identifier: 'created_at',
    name: 'Created At',
    i18nKey: 'createdAt',
    type: 'date',
    category: 'dates',
    aliases: ['createdAt', 'created'],
    capabilities: {
      screen: { available: true, autoManaged: true },
      card: { selectable: true },
      listColumn: { required: false },
    },
  },
  {
    identifier: 'updated_at',
    name: 'Updated At',
    i18nKey: 'updatedAt',
    type: 'date',
    category: 'dates',
    aliases: ['updatedAt', 'updated'],
    capabilities: {
      listColumn: { required: false },
    },
  },
  {
    identifier: 'time_in_status',
    name: 'Time in Status',
    i18nKey: 'timeInStatus',
    type: 'text',
    category: 'workflow',
    aliases: ['timeInStatus'],
    capabilities: {
      screen: { available: true, autoManaged: true },
      card: { selectable: true },
    },
  },
  {
    identifier: 'sla',
    name: 'SLA',
    i18nKey: 'sla',
    type: 'text',
    category: 'workflow',
    aliases: [],
    capabilities: {
      card: { selectable: true },
    },
  },
  {
    identifier: 'open_child_count',
    name: 'Open Child Count',
    i18nKey: 'openChildCount',
    type: 'number',
    category: 'automation',
    aliases: ['openChildCount'],
    capabilities: {
      condition: { fieldName: 'open_child_count' },
      itemSource: { fieldName: 'open_child_count' },
    },
  },
  {
    identifier: 'open_descendant_count',
    name: 'Open Descendant Count',
    i18nKey: 'openDescendantCount',
    type: 'number',
    category: 'automation',
    aliases: ['openDescendantCount'],
    capabilities: {
      condition: { fieldName: 'open_descendant_count' },
      itemSource: { fieldName: 'open_descendant_count' },
    },
  },
];

// Backwards-compatible projections. New code should read BUILTIN_FIELDS and
// the capability helpers below; these stay for consumers that only need one
// context (screen editor, board configuration, list columns).
function withLegacyPredicates(field) {
  return {
    ...field,
    cardSelectable: Boolean(field.capabilities.card?.selectable),
    listColumn: field.capabilities.listColumn ?? null,
  };
}

// Fields the screen editor may place on an item screen.
export const SYSTEM_FIELDS = BUILTIN_FIELDS.filter(
  (field) => field.capabilities.screen?.available
).map(withLegacyPredicates);

// Board-only card fields, kept out of the screen editor.
export const BOARD_ONLY_CARD_FIELDS = BUILTIN_FIELDS.filter(
  (field) => field.capabilities.card?.selectable && !field.capabilities.screen?.available
).map(withLegacyPredicates);

// Read-only list-only fields, kept out of the screen editor and item model.
export const LIST_ONLY_FIELDS = BUILTIN_FIELDS.filter(
  (field) =>
    field.capabilities.listColumn &&
    !field.capabilities.screen?.available &&
    !field.capabilities.card?.selectable
).map(withLegacyPredicates);

export const CARD_SELECTABLE_FIELDS = BUILTIN_FIELDS.filter(
  (field) => field.capabilities.card?.selectable
).map(withLegacyPredicates);

export const LIST_COLUMN_FIELDS = BUILTIN_FIELDS.filter(
  (field) => field.capabilities.listColumn
).map(withLegacyPredicates);

// Resolve a built-in field from any stable identity, legacy picker id, or
// operation wire name.
export function getBuiltinField(identifier) {
  if (!identifier) return undefined;
  const wanted = String(identifier);
  return BUILTIN_FIELDS.find(
    (field) =>
      field.identifier === wanted ||
      field.i18nKey === wanted ||
      (field.aliases || []).includes(wanted)
  );
}

export function getSystemFieldIdentifiers(identifier) {
  const field = getBuiltinField(identifier);
  return field ? [field.identifier, ...(field.aliases || [])] : [identifier];
}

export function normalizeSystemFieldIdentifier(identifier) {
  return getBuiltinField(identifier)?.identifier ?? identifier;
}

export function getSystemFieldName(identifier) {
  return getBuiltinField(identifier)?.name || identifier;
}

export function getSystemFieldType(identifier) {
  return getBuiltinField(identifier)?.type || 'text';
}

export function getSystemFieldPickerType(identifier) {
  const field = getBuiltinField(identifier);
  return field?.pickerType || field?.type || 'text';
}

export function getSystemFieldI18nKey(identifier) {
  return getBuiltinField(identifier)?.i18nKey || identifier;
}

export function getSystemFieldCategory(identifier) {
  return getBuiltinField(identifier)?.category || 'workflow';
}

// The operation-specific wire name for a field, or '' when the field does not
// support that operation. `operation` matches the capability key.
export function getFieldWireName(identifier, operation) {
  const field = getBuiltinField(identifier);
  const capability = field?.capabilities?.[operation];
  return capability?.fieldName || '';
}

export function fieldsWithCapability(operation) {
  return BUILTIN_FIELDS.filter((field) => Boolean(field.capabilities?.[operation]));
}

export function hasFieldCapability(identifier, operation) {
  return Boolean(getBuiltinField(identifier)?.capabilities?.[operation]);
}
