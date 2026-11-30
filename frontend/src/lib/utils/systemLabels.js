import { t } from '../stores/i18n.svelte.js';
import { referenceDisplayCache } from '../stores/referenceDisplayCache.svelte.js';

function builtinLocaleKey(recordOrKey) {
  const key = typeof recordOrKey === 'string' ? recordOrKey : recordOrKey?.builtin_key;
  return key?.replace(/_([a-z])/g, (_, letter) => letter.toUpperCase()) || '';
}

function objectLocalePath(objectType, key, field) {
  if (!key) return '';
  if (objectType === 'workspace_role') return `workspaceMembers.roles.${key}.${field}`;
  if (field !== 'name') return '';
  if (objectType === 'status') return `systemCatalog.statuses.${key}`;
  if (objectType === 'status_category') return `systemCatalog.statusCategories.${key}`;
  if (objectType === 'priority') return `priorities.${key}`;
  return '';
}

// Records often carry only a status's or screen's stored name (items, workflow
// transitions). Resolve the display value (locale label or an admin's rename)
// from the localized catalog. The stored names must match, so a record that
// merely shares the id (such as a board column) never borrows another label.
const CATALOG_LOOKUPS = {
  // Status names are unique, so records without an id resolve by stored name.
  status: (record) => {
    // A board column owns its id; it may only borrow the label of the single
    // status it explicitly represents. Multi-status columns keep their own
    // name even when their column id happens to match a status id.
    if (Array.isArray(record.status_ids)) {
      return record.status_ids.length === 1
        ? referenceDisplayCache.getStatus(record.status_ids[0])
        : undefined;
    }
    const id = record.status_id ?? record.id;
    return id != null
      ? referenceDisplayCache.getStatus(id)
      : referenceDisplayCache.getStatusByName(record.name);
  },
  screen: (record) => referenceDisplayCache.getScreen(record.screen_id ?? record.id),
  // Workflow names are not unique, so workflows resolve by id only.
  workflow: (record) => referenceDisplayCache.getWorkflow(record.workflow_id ?? record.id),
  notification_setting: (record) =>
    referenceDisplayCache.getNotificationSetting(record.notification_setting_id ?? record.id),
  // Item types and priorities have globally unique names, so records without
  // an id can resolve by stored name.
  item_type: (record) => {
    const id = record.item_type_id ?? record.id;
    return id != null
      ? referenceDisplayCache.getItemType(id)
      : referenceDisplayCache.getItemTypeByName(record.name);
  },
  priority: (record) => {
    const id = record.priority_id ?? record.id;
    return id != null
      ? referenceDisplayCache.getPriority(id)
      : referenceDisplayCache.getPriorityByName(record.name);
  },
};

function catalogMatch(record, objectType) {
  const lookup = CATALOG_LOOKUPS[objectType];
  if (!lookup || !record?.name) return undefined;
  const match = lookup(record);
  return match && match.name === record.name ? match : undefined;
}

function catalogDisplayValue(record, objectType, displayField) {
  return catalogMatch(record, objectType)?.[displayField] || '';
}

/**
 * Whether the localized catalog resolves this record. Unlike comparing the
 * display value with the stored name, this distinguishes "no catalog match"
 * from "the catalog matched and kept the stored name".
 */
export function hasCatalogMatch(record, objectType = '') {
  return Boolean(catalogMatch(record, objectType));
}

export function objectDisplayValue(record, field = 'name', objectType = '') {
  if (typeof record === 'string') return field === 'name' ? record : '';
  if (!record || typeof record !== 'object') return '';
  const displayField = field === 'name' ? 'display_name' : `display_${field}`;
  if (record[displayField]) return record[displayField];
  const catalogValue = catalogDisplayValue(record, objectType, displayField);
  if (catalogValue) return catalogValue;
  const localePath = objectLocalePath(objectType, builtinLocaleKey(record), field);
  return localePath ? t(localePath) : record[field] || '';
}

export function objectDisplayName(record, objectType = '') {
  return objectDisplayValue(record, 'name', objectType);
}

export function objectDisplayDescription(record, objectType = '') {
  return objectDisplayValue(record, 'description', objectType);
}

function permissionLocaleKey(permissionKey) {
  return permissionKey.replaceAll('.', '_');
}

export function systemPermissionName(permission) {
  const key = permission?.permission_key;
  return permission?.is_system && key
    ? t(`systemCatalog.permissions.${permissionLocaleKey(key)}.name`)
    : permission?.permission_name;
}

export function systemPermissionDescription(permission) {
  const key = permission?.permission_key;
  return permission?.is_system && key
    ? t(`systemCatalog.permissions.${permissionLocaleKey(key)}.description`)
    : permission?.description;
}
