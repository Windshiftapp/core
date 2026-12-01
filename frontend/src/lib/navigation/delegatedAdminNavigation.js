import IconLifebuoy from '@tabler/icons-svelte-runes/icons/lifebuoy';
import IconPackage from '@tabler/icons-svelte-runes/icons/package';
import { derived } from 'svelte/store';
import { permissionStore } from '../stores/permissions.svelte.js';

/**
 * @typedef {Object} DelegatedAdminItem
 * @property {string} id
 * @property {any} icon
 * @property {string} labelKey   i18n key resolved at render time via t().
 * @property {string} href
 * @property {string} permission
 */

/** @type {DelegatedAdminItem[]} */
export const delegatedAdminItems = [
  {
    id: 'channels',
    icon: IconLifebuoy,
    labelKey: 'nav.channels',
    href: '/manage/channels',
    permission: 'canManageChannels',
  },
  {
    id: 'assets',
    icon: IconPackage,
    labelKey: 'nav.assets',
    href: '/manage/assets',
    permission: 'canManageAssets',
  },
];

/**
 * @param {any} permissionState
 * @returns {DelegatedAdminItem[]}
 */
export function filterDelegatedAdminItems(permissionState) {
  if (!permissionState || permissionState.isSystemAdmin) return [];
  return delegatedAdminItems.filter((item) => permissionState[item.permission] === true);
}

export const visibleDelegatedAdminItems = derived(permissionStore, filterDelegatedAdminItems);
export const hasDelegatedAdmin = derived(visibleDelegatedAdminItems, ($items) => $items.length > 0);
