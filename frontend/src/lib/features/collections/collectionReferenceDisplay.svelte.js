import { getContext, setContext } from 'svelte';
import { workspaceDataStore } from '../../stores/workspaceDataStore.svelte.js';

const COLLECTION_REFERENCE_DISPLAY = Symbol('collection-reference-display');

/**
 * One reactive source for the display lookups shared by collection result
 * cells. The active workspace catalog wins; a cross-workspace search falls
 * back to the search store's reference catalog.
 *
 * @param {() => Record<string, any>} getSearchState
 */
export function createCollectionReferenceDisplay(getSearchState) {
  let statuses = $derived.by(() => {
    const workspaceStatuses = workspaceDataStore.statuses;
    return workspaceStatuses.length > 0 ? workspaceStatuses : (getSearchState().allStatuses ?? []);
  });
  let statusCategories = $derived.by(() => {
    const workspaceCategories = workspaceDataStore.statusCategories;
    return workspaceCategories.length > 0
      ? workspaceCategories
      : (getSearchState().statusCategories ?? []);
  });
  let priorities = $derived.by(() => {
    const workspacePriorities = workspaceDataStore.priorities;
    return workspacePriorities.length > 0
      ? workspacePriorities
      : (getSearchState().allPriorities ?? []);
  });

  return {
    get statuses() {
      return statuses;
    },
    get statusCategories() {
      return statusCategories;
    },
    get priorities() {
      return priorities;
    },
  };
}

export function provideCollectionReferenceDisplay(display) {
  setContext(COLLECTION_REFERENCE_DISPLAY, display);
}

export function useCollectionReferenceDisplay() {
  return getContext(COLLECTION_REFERENCE_DISPLAY) ?? null;
}
