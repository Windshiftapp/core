import { getContext, setContext } from 'svelte';

const BACKLOG_SELECTION_CONTEXT = Symbol('backlog-selection');

/**
 * Share the mounted backlog's selection instance with its rows.
 *
 * The selection belongs to one CollectionBacklog instance, so a context keeps
 * rows from forwarding selection mode, ids, and callbacks through every
 * iteration section. Rows read the same instance the toolbar uses, and it is
 * discarded with the view.
 *
 * @param {{ selection: any, selectRangeTo: (itemId: any) => void }} context
 */
export function provideBacklogSelection(context) {
  setContext(BACKLOG_SELECTION_CONTEXT, context);
}

export function useBacklogSelection() {
  return getContext(BACKLOG_SELECTION_CONTEXT) ?? null;
}
