import { getBuiltinField } from '../stores/fieldConfig.js';
import { t } from '../stores/i18n.svelte.js';

// The backend QL catalog labels every built-in field with its wire name
// (`title`, `createdAt`). Filter pickers show the friendly catalog name instead,
// so a restored or refreshed row reads the same as the option the user picked.
const LABEL_ACRONYMS = new Set(['id', 'url', 'sla', 'api', 'ql', 'scm']);

function translatedFieldName(fieldKey) {
  const key = `pickers.fields.${fieldKey}`;
  const translated = t(key);
  // A translation that only echoes the key or the bare field name is a
  // placeholder, not a label: fall back to the built-in display name.
  const isPlaceholder = (name) => !name || name === key || name === fieldKey;
  // Some picker groups translate to `{ name, description }` objects.
  if (typeof translated === 'object' && translated !== null) {
    const { name } = /** @type {{ name?: string }} */ (translated);
    return isPlaceholder(name) ? null : name;
  }
  return isPlaceholder(translated) ? null : translated;
}

/** The shared built-in field a QL catalog entry describes, or null. */
export function builtinFieldForCompletion(field) {
  for (const name of [field?.name, ...(field?.aliases || [])]) {
    const builtin = getBuiltinField(name);
    if (builtin) return builtin;
  }
  return null;
}

/** Turn a catalog-only wire name (`statusCategory`) into a readable label. */
export function humanizeFieldName(name) {
  return String(name ?? '')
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

/**
 * Display label for one QL catalog field: the translated built-in name when the
 * field is a built-in, the catalog label for custom fields, and a humanized wire
 * name for catalog-only fields (statusId, creator, ...).
 */
export function completionFieldLabel(field) {
  if (/^cfid_\d+$/i.test(field?.name || '')) return field?.label || field?.name || '';
  const builtin = builtinFieldForCompletion(field);
  // An operation-specific alias (`statusId`, `creator`) keeps its own catalog
  // identity so two filter rows cannot collapse onto one built-in label.
  const canonical =
    builtin && (field.name === builtin.identifier || field.name === builtin.i18nKey);
  if (!canonical) return humanizeFieldName(field?.label || field?.name);
  return translatedFieldName(builtin.i18nKey || builtin.identifier) ?? builtin.name;
}
