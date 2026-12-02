// The board loads every page, but optional card reads stay viewport-scoped.
// These helpers keep that boundary explicit and testable.

import { customFieldUserEntries } from '../../utils/customFieldUsers.js';

/** @param {Iterable<number>} visibleItemIds @param {Map<number, object>} itemsById */
export function loadedVisibleItemIDs(visibleItemIds, itemsById) {
  const ids = [];
  for (const itemId of visibleItemIds) {
    if (itemsById.has(itemId)) ids.push(itemId);
  }
  return ids;
}

// Avatar-mode user fields need their referenced users in the shared display
// cache just like the primary assignee, including on global boards where the
// directory is not preloaded.
function avatarUserFieldIDs(cardFields, customFieldDefinitions) {
  const ids = [];
  for (const field of cardFields ?? []) {
    if (field.field_type !== 'custom' || field.display_mode !== 'avatar') continue;
    const id = Number(String(field.field_identifier).replace('custom_field_', ''));
    if (!Number.isFinite(id)) continue;
    const definition = (customFieldDefinitions ?? []).find((entry) => entry.id === id);
    if (definition?.field_type !== 'user' && definition?.field_type !== 'multi_user') continue;
    ids.push(id);
  }
  return ids;
}

/**
 * @param {Iterable<number>} visibleItemIds
 * @param {Map<number, object>} itemsById
 * @param {Array<object>} [cardFields]
 * @param {Array<object>} [customFieldDefinitions]
 */
export function visibleCardUserIDs(
  visibleItemIds,
  itemsById,
  cardFields = [],
  customFieldDefinitions = []
) {
  const fieldIDs = avatarUserFieldIDs(cardFields, customFieldDefinitions);
  const ids = new Set();
  for (const itemId of visibleItemIds) {
    const item = itemsById.get(itemId);
    if (!item) continue;
    if (item.assignee_id) ids.add(item.assignee_id);
    for (const fieldID of fieldIDs) {
      const value =
        item.custom_field_values?.[fieldID] ?? item.custom_field_values?.[String(fieldID)];
      for (const entry of customFieldUserEntries(value)) {
        if (entry.id != null) ids.add(entry.id);
      }
    }
  }
  return [...ids];
}
