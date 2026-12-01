import {
  BUILTIN_FIELDS,
  getBuiltinField,
  getFieldWireName,
  getSystemFieldI18nKey,
  getSystemFieldPickerType,
} from '../../../stores/fieldConfig.js';
import { t } from '../../../stores/i18n.svelte.js';

// Field metadata is derived from the shared built-in catalog. Wire names are
// operation-specific: set_field, conditions, item-updated triggers, and asset
// mapping sources do not all persist the same backend key for one field (for
// example milestone_ids vs milestone_id).
const OPERATIONS = ['write', 'condition', 'updateTrigger', 'itemSource'];

function fieldEntriesWithCapability(operation) {
  return BUILTIN_FIELDS.filter((field) => Boolean(field.capabilities?.[operation]));
}

function namesForField(field) {
  return [field.identifier, ...(field.aliases || [])];
}

function buildOperationMap(operation) {
  const map = {};
  for (const field of fieldEntriesWithCapability(operation)) {
    const wireName = field.capabilities[operation].fieldName;
    for (const name of namesForField(field)) map[name] = wireName;
  }
  return map;
}

// Mapping from picker identities to the backend column written by set_field.
export const fieldIdToBackendName = buildOperationMap('write');

// Every persisted spelling (any operation, plus legacy trigger event keys)
// resolves back to the catalog entry that owns it.
export const backendNameToFieldId = (() => {
  const map = {};
  for (const field of BUILTIN_FIELDS) {
    for (const name of namesForField(field)) map[name] = field.identifier;
    for (const operation of OPERATIONS) {
      const capability = field.capabilities?.[operation];
      if (capability?.fieldName) map[capability.fieldName] = field.identifier;
      if (capability?.eventKey) map[capability.eventKey] = field.identifier;
    }
  }
  return map;
})();

export const standardFieldTypes = (() => {
  const map = {};
  for (const field of BUILTIN_FIELDS) {
    for (const name of namesForField(field)) map[name] = getSystemFieldPickerType(field.identifier);
  }
  return map;
})();

export function resolveBuiltinField(identifier) {
  if (!identifier) return undefined;
  return getBuiltinField(identifier) || getBuiltinField(backendNameToFieldId[identifier]);
}

function translatedFieldName(field, translate) {
  const key = `pickers.fields.${getSystemFieldI18nKey(field.identifier)}`;
  const translated = /** @type {any} */ (translate(key));
  if (typeof translated === 'object' && translated) return translated.name || field.name;
  if (typeof translated === 'string' && translated && translated !== key) return translated;
  return field.name;
}

export function friendlyStandardFieldName(fieldId, translate = t) {
  const field = resolveBuiltinField(fieldId);
  return field ? translatedFieldName(field, translate) : fieldId;
}

// Convert a stored config (field_name / custom_field_id) into the object shape
// FieldSelector expects, hydrating raw backend keys back to friendly labels.
export function getFieldSelectorValue(config, translate = t) {
  if (config?.target === 'custom_field' && config?.custom_field_id) {
    return {
      id: `cf_${config.custom_field_id}`,
      customFieldId: config.custom_field_id,
      name: config.field_display_name || `Custom field ${config.custom_field_id}`,
      type: config.field_type || '',
      isCustom: true,
    };
  }
  const backendName = config?.field_name;
  if (!backendName) return null;
  if (backendName.startsWith('custom_field_')) {
    const customFieldId = parseInt(backendName.slice('custom_field_'.length), 10);
    return {
      id: `cf_${customFieldId}`,
      customFieldId,
      name: config.field_display_name || backendName,
      type: config.field_type || '',
      isCustom: true,
    };
  }
  if (backendName.startsWith('cf_')) {
    return { id: backendName, name: backendName.slice(3), isCustom: true };
  }

  // Parent-scoped condition fields are stored with a "parent." prefix.
  const bareName = backendName.startsWith('parent.')
    ? backendName.slice('parent.'.length)
    : backendName;
  const field = resolveBuiltinField(bareName);
  if (field) {
    return {
      id: field.identifier,
      name: translatedFieldName(field, translate),
      type: getSystemFieldPickerType(field.identifier),
    };
  }
  return {
    id: bareName,
    name: config?.field_display_name || bareName,
    type: config?.field_type || '',
  };
}

// Inverse of getFieldSelectorValue: resolve a FieldSelector selection back to
// the backend column / custom-field key persisted in node config. The
// operation defaults to set_field writes; callers that persist a different
// node read the matching capability.
export function backendFieldName(field, operation = 'write') {
  if (!field) return '';
  if (field.customFieldId) return `custom_field_${field.customFieldId}`;
  const fieldName = getFieldWireName(field.id, operation);
  if (fieldName) return fieldName;
  // A selection without the requested capability should not reach a picker.
  // Fall back to the field's write wire name (or its identity) so legacy
  // configs still round-trip instead of becoming empty.
  return (
    getFieldWireName(field.id, 'write') || resolveBuiltinField(field.id)?.identifier || field.id
  );
}

// Collect every output_field name produced by nodes in the flow. Used to offer
// downstream input-field suggestions and to flag duplicate output names.
export function collectOutputFields(nodes = []) {
  const out = [];
  for (const node of nodes) {
    const name = node?.data?.config?.output_field;
    if (typeof name === 'string' && name.trim()) {
      out.push({ nodeId: node.id, name: name.trim() });
    }
  }
  return out;
}

// A backend context variable name must be a bare identifier so it can be
// referenced as {{name}} / {{name.field}} downstream.
export const OUTPUT_FIELD_PATTERN = /^[a-z_][a-z0-9_]*$/;

// Condition fields can evaluate against the trigger item's parent — the
// backend resolver honors a "parent." prefix (GH #267: "transition the parent
// when all its children are done").
export const CONDITION_SCOPE_PREFIX = 'parent.';

export function conditionFieldScope(fieldName) {
  return fieldName?.startsWith(CONDITION_SCOPE_PREFIX) ? 'parent' : 'item';
}

export function stripConditionScope(fieldName) {
  return fieldName?.startsWith(CONDITION_SCOPE_PREFIX)
    ? fieldName.slice(CONDITION_SCOPE_PREFIX.length)
    : fieldName || '';
}

// Applies the chosen scope while preserving the selected backend field key.
export function scopeConditionFieldName(fieldName, scope) {
  const bare = stripConditionScope(fieldName);
  return scope === 'parent' ? `${CONDITION_SCOPE_PREFIX}${bare}` : bare;
}

export function isValidOutputFieldName(name) {
  return typeof name === 'string' && OUTPUT_FIELD_PATTERN.test(name.trim());
}
