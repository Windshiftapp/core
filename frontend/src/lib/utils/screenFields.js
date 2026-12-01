import {
  BUILTIN_FIELDS,
  normalizeSystemFieldIdentifier,
  getSystemFieldIdentifiers as systemFieldIdentifiers,
} from '../stores/fieldConfig.js';

// Screen capabilities live on the shared field catalog, so a field added there
// automatically participates in the create/create-required/hint contracts.
function identifiersWithScreenCapability(capability) {
  return BUILTIN_FIELDS.filter((field) => Boolean(field.capabilities?.screen?.[capability])).map(
    (field) => field.identifier
  );
}

// System fields that are shown in the desktop create form and can be submitted
// through the existing work-item create API.
export const CREATE_RENDERABLE_SYSTEM_FIELDS = new Set(
  identifiersWithScreenCapability('createRenderable')
);

export const CREATE_AUTO_MANAGED_SYSTEM_FIELDS = new Set(
  identifiersWithScreenCapability('autoManaged')
);

// These are rendered in fixed item UI locations regardless of screen layout;
// keep them present and locked in screen configuration.
export const ALWAYS_VISIBLE_SYSTEM_FIELDS = identifiersWithScreenCapability('alwaysVisible');

export const SYSTEM_FIELD_ALIASES = Object.fromEntries(
  BUILTIN_FIELDS.map((field) => [field.identifier, [field.identifier, ...(field.aliases || [])]])
);

export { normalizeSystemFieldIdentifier, systemFieldIdentifiers };

export function isSystemFieldConfigured(configuredFields, fieldName) {
  if (!Array.isArray(configuredFields)) return false;
  return systemFieldIdentifiers(fieldName).some((identifier) =>
    configuredFields.includes(identifier)
  );
}

export function isCreateSystemFieldRenderable(fieldName) {
  return systemFieldIdentifiers(fieldName).some((identifier) =>
    CREATE_RENDERABLE_SYSTEM_FIELDS.has(identifier)
  );
}

export function isCreateSystemFieldAutoManaged(fieldName) {
  return systemFieldIdentifiers(fieldName).some((identifier) =>
    CREATE_AUTO_MANAGED_SYSTEM_FIELDS.has(identifier)
  );
}

export function isAlwaysVisibleSystemField(fieldName) {
  return systemFieldIdentifiers(fieldName).some((identifier) =>
    ALWAYS_VISIBLE_SYSTEM_FIELDS.includes(identifier)
  );
}

export function canSystemFieldBeRequiredOnCreate(fieldName) {
  return isCreateSystemFieldRenderable(fieldName) && !isCreateSystemFieldAutoManaged(fieldName);
}

export function splitScreenFields(fields = []) {
  const customFields = [];
  const systemFields = [];

  for (const field of fields || []) {
    if (field?.field_type === 'custom') {
      customFields.push(field);
    } else if (field?.field_type === 'system') {
      systemFields.push(field);
    }
  }

  return {
    customFields,
    systemFields,
    systemFieldIdentifiers: systemFields.map((field) => field.field_identifier),
  };
}

export function dedupeScreenFields(fields = [], keyForField = defaultScreenFieldKey) {
  const seen = new Set();
  const out = [];
  for (const field of fields || []) {
    const key = keyForField(field);
    if (!key || seen.has(key)) continue;
    seen.add(key);
    out.push(field);
  }
  return out;
}

function defaultScreenFieldKey(field) {
  if (!field) return '';
  if (field.field_type === 'system') {
    return `system:${normalizeSystemFieldIdentifier(field.field_identifier)}`;
  }
  return `${field.field_type}:${field.field_identifier}`;
}

// The server only stores "main" for long-form custom fields, so the placement
// alone decides whether the item detail renders the field under the description.
export function isMainColumnScreenField(field) {
  return field?.field_type === 'custom' && field?.placement === 'main';
}

// System fields that can show a per-screen hint. Custom fields qualify by type
// (text, multi-line, rich text; see supportsScreenHint).
export function systemFieldSupportsHint(identifier) {
  return Boolean(
    BUILTIN_FIELDS.find((field) => field.identifier === normalizeSystemFieldIdentifier(identifier))
      ?.capabilities?.screen?.hint
  );
}

// The per-screen hint for the description system field or a custom
// field (by definition id), or '' when the screen sets none.
export function screenFieldHint(screenFields, { system = null, customFieldId = null } = {}) {
  const match = (screenFields || []).find((field) =>
    system
      ? field?.field_type === 'system' &&
        normalizeSystemFieldIdentifier(field.field_identifier) === system
      : field?.field_type === 'custom' && String(field.field_identifier) === String(customFieldId)
  );
  return match?.hint?.trim() || '';
}

export function customFieldDefinitionIdFromScreenField(field) {
  const id = parseInt(field?.field_identifier, 10);
  return Number.isFinite(id) ? id : null;
}

export function withAlwaysVisibleSystemFields(systemFields = []) {
  const out = [...ALWAYS_VISIBLE_SYSTEM_FIELDS];
  for (const field of systemFields || []) {
    const normalized = normalizeSystemFieldIdentifier(field);
    if (!out.includes(normalized)) out.push(field);
  }
  return out;
}

export function systemFieldsFromScreen(screen) {
  const fields = screen?.fields || [];
  const identifiers = fields
    .filter((field) => field.field_type === 'system')
    .map((field) => field.field_identifier);
  return withAlwaysVisibleSystemFields(
    identifiers.length > 0 ? identifiers : screen?.system_fields || []
  );
}

export function customFieldsFromScreen(screen) {
  return (screen?.fields || []).filter((field) => field.field_type === 'custom');
}

/**
 * Checks whether a system field is configured on the effective edit screen of
 * a resolved effective configuration. A missing config or screen means the
 * configuration is unresolved, which reads as unavailable rather than false.
 */
export function isSystemFieldAvailableInEffectiveConfig(effectiveConfig, fieldName) {
  const screen = effectiveConfig?.edit_screen;
  if (!screen) return false;
  return isSystemFieldConfigured(systemFieldsFromScreen(screen), fieldName);
}

/** Resolve inline-detail visibility as edit ∪ view; view-only fields remain
 * read-only, while edit fields use effective identifiers. */
export function buildDetailScreenFieldConfig(editScreen, viewScreen = null) {
  const sameScreen = !viewScreen || viewScreen.id === editScreen?.id;
  const editCustom = customFieldsFromScreen(editScreen);
  const editSystem = systemFieldsFromScreen(editScreen);

  // Per-screen description hint from the edit screen (system rows are not kept
  // in visibleCustomFields, so it is carried separately).
  const descriptionHint = screenFieldHint(editScreen?.fields, { system: 'description' });

  if (sameScreen) {
    return {
      visibleCustomFields: editCustom,
      visibleSystemFields: editSystem,
      editableCustomFieldIds: null,
      editableSystemFields: null,
      descriptionHint,
    };
  }

  const viewCustom = customFieldsFromScreen(viewScreen);
  const viewSystem = systemFieldsFromScreen(viewScreen);

  return {
    visibleCustomFields: dedupeScreenFields([...editCustom, ...viewCustom]),
    visibleSystemFields: Array.from(new Set([...editSystem, ...viewSystem])),
    editableCustomFieldIds: new Set(
      editCustom.map(customFieldDefinitionIdFromScreenField).filter((id) => id !== null)
    ),
    editableSystemFields: new Set(withAlwaysVisibleSystemFields(editSystem)),
    descriptionHint,
  };
}
