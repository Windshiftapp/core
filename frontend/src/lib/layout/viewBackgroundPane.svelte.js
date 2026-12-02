import { untrack } from 'svelte';

/**
 * Appearance requests for the shell's stationary background pane.
 *
 * The pane lives in the app shell, outside the scrolling <main> surface, so a
 * custom workspace or dashboard image is painted once instead of being repainted
 * on every scroll frame (WI-2515, WI-2580). Views describe what to paint; the
 * shell owns the paint so its element identity survives route swaps and the
 * appearance never flashes between views.
 *
 * Registrations form a stack: the most recently registered view wins, and
 * unmounting it falls back to the view underneath.
 *
 * Requests are read-only closures so the shell re-evaluates them with the
 * owning view's reactivity instead of the view writing state on every change.
 *
 * @typedef {Object} PaneBackgroundRequest
 * @property {() => string} style CSS declarations for the pane. Use the
 *   stationary (non-fixed) variant so the image does not repaint while content
 *   scrolls.
 * @property {() => boolean} dotGrid Whether the pane may show the default dot
 *   grid. An inline `background` shorthand in `style` supersedes it, matching
 *   the behaviour of the views that used to paint this themselves.
 */

/**
 * Context flag set by the app shell. Views render standalone (the design-system
 * viewer) fall back to painting their own background.
 */
export const VIEW_BACKGROUND_PANE_CONTEXT = 'windshift:view-background-pane';

/** @type {PaneBackgroundRequest[]} */
let stack = $state([]);

/**
 * @param {PaneBackgroundRequest} request
 * @returns {() => void} unregister callback, safe to call more than once
 */
export function registerPaneBackground(request) {
  // `untrack`: registering from a `$effect.pre` must not make the effect depend
  // on the stack it just mutated, or the effect would invalidate itself forever.
  stack = untrack(() => [...stack, request]);
  let registered = true;
  return () => {
    if (!registered) return;
    registered = false;
    stack = untrack(() => stack.filter((entry) => entry !== request));
  };
}

/** @returns {PaneBackgroundRequest | null} */
export function paneBackground() {
  return stack.at(-1) ?? null;
}
