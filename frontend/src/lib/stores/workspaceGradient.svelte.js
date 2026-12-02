import { writable } from 'svelte/store';
import { workspaces } from '../api/workspaces.js';
import { backgroundPaintStyle, gradients } from '../utils/gradients.js';
import { workspaceDataStore } from './workspaceDataStore.svelte.js';

// Store for workspace gradient settings (using writable for compatibility with components using $ syntax)
export const workspaceGradientIndex = writable(0); // Default to 0 (None)
export const applyToAllViews = writable(false);
export const workspaceBackgroundImageUrl = writable(null); // Custom background image URL

// Internal runes-based state for useGradientStyles function
let _gradientIndex = $state(0);
let _applyToAll = $state(false);
let _backgroundImageUrl = $state(null);

let cachedWorkspaceKey = null;
let cachedLayout = null;
let loadPromise = null;
let loadPromiseKey = null;
let loadGeneration = 0;

// Sync stores to internal state
workspaceGradientIndex.subscribe((value) => {
  _gradientIndex = value;
});
applyToAllViews.subscribe((value) => {
  _applyToAll = value;
});
workspaceBackgroundImageUrl.subscribe((value) => {
  _backgroundImageUrl = value;
});

// Apply gradient/background fields from an already-fetched homepage layout
// to the reactive stores. Accepts null/undefined (resets to defaults).
function applyGradientFromLayout(layout) {
  workspaceGradientIndex.set(layout?.gradient ?? 0);
  applyToAllViews.set(layout?.applyToAllViews ?? false);
  workspaceBackgroundImageUrl.set(layout?.backgroundImageUrl ?? null);
}

// Load gradient settings from workspace homepage layout. Returns the fetched
// layout so callers that also need sections/widgets can avoid a second fetch.
export async function loadWorkspaceGradient(workspaceId, { force = false } = {}) {
  if (!workspaceId) return null;
  const workspaceKey = String(workspaceId);

  if (!force && cachedWorkspaceKey === workspaceKey) {
    applyGradientFromLayout(cachedLayout);
    return cachedLayout;
  }
  if (!force && loadPromise && loadPromiseKey === workspaceKey) {
    return loadPromise;
  }

  const generation = ++loadGeneration;
  loadPromiseKey = workspaceKey;
  const request = loadWorkspaceLayout(workspaceId, force, generation)
    .then((layout) => {
      if (generation === loadGeneration) {
        cachedWorkspaceKey = workspaceKey;
        cachedLayout = layout;
        workspaceDataStore.hydrateHomepageLayout(workspaceId, layout);
        applyGradientFromLayout(layout);
      }
      return layout;
    })
    .catch((error) => {
      console.error('Failed to load workspace gradient:', error);
      if (generation === loadGeneration) applyGradientFromLayout(null);
      return null;
    })
    .finally(() => {
      if (loadPromise === request) {
        loadPromise = null;
        loadPromiseKey = null;
      }
    });
  loadPromise = request;
  return request;
}

async function loadWorkspaceLayout(workspaceId, force, generation) {
  if (force) return workspaces.getHomepageLayout(workspaceId);
  await workspaceDataStore.initialize(workspaceId);
  if (generation !== loadGeneration) return null;
  const expectedID = Number.parseInt(String(workspaceId), 10);
  if (
    workspaceDataStore.initialized &&
    workspaceDataStore.workspaceId === expectedID &&
    workspaceDataStore.homepageLayout
  ) {
    return workspaceDataStore.homepageLayout;
  }
  // Keep standalone/error recovery behavior when the aggregate snapshot could
  // not initialize. A healthy workspace route never reaches this fallback.
  return workspaces.getHomepageLayout(workspaceId);
}

export function hydrateWorkspaceGradientLayout(workspaceId, layout) {
  if (!workspaceId) return;
  loadGeneration += 1;
  loadPromise = null;
  loadPromiseKey = null;
  cachedWorkspaceKey = String(workspaceId);
  cachedLayout = layout;
  workspaceDataStore.hydrateHomepageLayout(workspaceId, layout);
  applyGradientFromLayout(layout);
}

// Clear all gradient stores to defaults
export function clearWorkspaceGradient() {
  loadGeneration += 1;
  loadPromise = null;
  loadPromiseKey = null;
  cachedWorkspaceKey = null;
  cachedLayout = null;
  workspaceGradientIndex.set(0);
  applyToAllViews.set(false);
  workspaceBackgroundImageUrl.set(null);
}

// Get gradient CSS value from index
export function getGradientStyle(index) {
  // Index 0 is "None", no gradient
  if (index === 0 || !gradients[index]) {
    return null;
  }
  return gradients[index].value;
}

/**
 * Creates a reactive gradient styles object for use in Svelte 5 components.
 * Must be called at component initialization (top-level of <script>).
 *
 * Priority order:
 * 1. Background image (if set) → shows image with dark overlay
 * 2. Gradient (if index > 0) → shows gradient
 * 3. Default surface color
 *
 * @returns {Object} An object with reactive getters for all gradient-related styles
 *
 * @example
 * ```svelte
 * <script>
 *   import { useGradientStyles, loadWorkspaceGradient } from '../../stores/workspaceGradient.svelte.js';
 *
 *   const styles = useGradientStyles();
 *
 *   onMount(() => loadWorkspaceGradient(workspaceId));
 * </script>
 *
 * <!-- StaticViewBackground hands the paint to the shell pane. -->
 * <div style="{styles.stationaryBackgroundStyle}">
 *   <h1 style="{styles.textStyle}">Title</h1>
 *   <p style="{styles.subtleTextStyle}">Subtitle</p>
 *   <div style="{styles.glassStyle(12)}">Glass card</div>
 * </div>
 * ```
 */
export function useGradientStyles() {
  // Reactive gradient computation using Svelte 5 runes with internal state
  const gradientStyle = $derived(
    _applyToAll && _gradientIndex > 0 ? getGradientStyle(_gradientIndex) : null
  );

  // Background image takes priority over gradient
  const hasBackgroundImage = $derived(
    _applyToAll && _backgroundImageUrl !== null && _backgroundImageUrl !== ''
  );
  const hasGradient = $derived(!hasBackgroundImage && gradientStyle !== null);
  const hasCustomBackground = $derived(hasBackgroundImage || hasGradient);

  return {
    /** Whether a gradient is currently active (no background image) */
    get hasGradient() {
      return hasGradient;
    },

    /** Whether a background image is currently active */
    get hasBackgroundImage() {
      return hasBackgroundImage;
    },

    /** Whether any custom background (image or gradient) is active */
    get hasCustomBackground() {
      return hasCustomBackground;
    },

    /** The raw gradient CSS value (or null if no gradient) */
    get gradientStyle() {
      return gradientStyle;
    },

    /** The background image URL (or null if none) */
    get backgroundImageUrl() {
      return _backgroundImageUrl;
    },

    /**
     * Background paint for the shell's stationary pane (or any element that
     * never scrolls). It deliberately has no fixed attachment: a viewport-fixed
     * image is repainted on every scroll frame of the shell scroller (WI-2515,
     * WI-2580).
     */
    get stationaryBackgroundStyle() {
      return backgroundPaintStyle({
        imageUrl: hasBackgroundImage ? _backgroundImageUrl : null,
        gradient: hasGradient ? gradientStyle : null,
        attachment: 'scroll',
      });
    },

    /** Text color for content directly on gradient/image background */
    get textStyle() {
      return hasCustomBackground ? 'color: white;' : 'color: var(--ds-text);';
    },

    /** Subtle text color for secondary content on gradient/image background */
    get subtleTextStyle() {
      return hasCustomBackground
        ? 'color: rgba(255, 255, 255, 0.8);'
        : 'color: var(--ds-text-subtle);';
    },

    /** Empty state text color (more subtle than subtleTextStyle) */
    get emptyStateStyle() {
      return hasCustomBackground
        ? 'color: rgba(255, 255, 255, 0.6);'
        : 'color: var(--ds-text-subtlest);';
    },

    /** Text color for content inside glass containers */
    get glassTextStyle() {
      return 'color: var(--ds-text);';
    },

    /** Subtle text color for content inside glass containers */
    get glassSubtleTextStyle() {
      return 'color: var(--ds-text-subtle);';
    },

    /** Drag handle color */
    get dragHandleStyle() {
      return 'color: var(--ds-text-subtlest);';
    },

    /**
     * Glass container style with configurable blur
     * @param {number} blur - Blur amount in pixels (default: 12)
     * @returns {string} CSS style string for glass effect
     */
    glassStyle(blur = 12) {
      return hasCustomBackground
        ? `background-color: var(--ds-glass-bg); border-color: var(--ds-glass-border); backdrop-filter: blur(${blur}px);`
        : 'background-color: var(--ds-surface-raised); border-color: var(--ds-border);';
    },

    /**
     * Card background style with configurable blur (for smaller elements like cards)
     * @param {number} blur - Blur amount in pixels; use 0 to omit the filter
     * @returns {string} CSS style string for card background
     */
    cardStyle(blur = 8) {
      if (!hasCustomBackground) {
        return 'background-color: var(--ds-surface-raised); border-color: var(--ds-border);';
      }
      if (blur <= 0) {
        return 'background-color: var(--ds-surface-raised); border-color: var(--ds-glass-border);';
      }
      return `background-color: var(--ds-glass-bg-strong); backdrop-filter: blur(${blur}px); border-color: var(--ds-glass-border);`;
    },

    /**
     * Column background style (for board columns with higher blur)
     * @param {number} blur - Blur amount in pixels (default: 12)
     * @returns {string} CSS style string for column background
     */
    columnStyle(blur = 12) {
      return hasCustomBackground
        ? `backdrop-filter: blur(${blur}px); background-color: var(--ds-glass-bg); border-color: var(--ds-glass-border);`
        : 'background-color: var(--ds-surface); border-color: var(--ds-border);';
    },

    /**
     * Table container style
     * @param {number} blur - Blur amount in pixels (default: 12)
     * @returns {string} CSS style string for table container
     */
    tableStyle(blur = 12) {
      return hasCustomBackground
        ? `background-color: var(--ds-glass-bg-strong); backdrop-filter: blur(${blur}px); border-color: var(--ds-glass-border);`
        : 'background-color: var(--ds-surface-raised); border-color: var(--ds-border);';
    },

    /** Table header background style */
    get tableHeaderStyle() {
      return 'background-color: var(--ds-surface);';
    },

    /** Border color for separators and dividers */
    get borderColor() {
      return hasCustomBackground ? 'var(--ds-glass-border)' : 'var(--ds-border)';
    },

    /**
     * Context-scoped CSS custom properties that cascade to all children.
     * Apply on a container element to eliminate ternary expressions in descendants.
     * @returns {string} CSS style string of --ctx-* variable declarations
     */
    get contextVars() {
      if (hasCustomBackground) {
        return `${[
          '--ctx-surface: var(--ds-glass-bg)',
          '--ctx-surface-raised: var(--ds-glass-bg)',
          '--ctx-surface-strong: var(--ds-glass-bg-strong)',
          '--ctx-surface-overlay: var(--ds-glass-bg)',
          '--ctx-surface-info: var(--ds-glass-bg)',
          '--ctx-badge-bg: var(--ds-glass-bg)',
          '--ctx-border: var(--ds-glass-border)',
          '--ctx-border-focused: var(--ds-glass-border)',
          '--ctx-text: white',
          '--ctx-text-subtle: rgba(255, 255, 255, 0.8)',
          '--ctx-text-subtlest: rgba(255, 255, 255, 0.6)',
          '--ctx-text-interactive: white',
          '--ctx-backdrop: blur(12px)',
          '--ctx-active-bg: rgba(255, 255, 255, 0.16)',
          '--ctx-hover-bg: rgba(255, 255, 255, 0.85)',
          '--ctx-active-text: #ffffff',
          '--ctx-inactive-text: rgba(255, 255, 255, 0.55)',
        ].join('; ')};`;
      }
      return `${[
        '--ctx-surface: var(--ds-surface)',
        '--ctx-surface-raised: var(--ds-surface-raised)',
        '--ctx-surface-strong: var(--ds-surface)',
        '--ctx-surface-overlay: var(--ds-surface-overlay)',
        '--ctx-surface-info: var(--ds-surface-information)',
        '--ctx-badge-bg: var(--ds-background-neutral)',
        '--ctx-border: var(--ds-border)',
        '--ctx-border-focused: var(--ds-border-focused)',
        '--ctx-text: var(--ds-text)',
        '--ctx-text-subtle: var(--ds-text-subtle)',
        '--ctx-text-subtlest: var(--ds-text-subtlest)',
        '--ctx-text-interactive: var(--ds-interactive)',
        '--ctx-backdrop: none',
        '--ctx-active-bg: var(--ds-interactive-subtle)',
        '--ctx-hover-bg: var(--ds-surface-hovered)',
        '--ctx-active-text: var(--ds-interactive)',
        '--ctx-inactive-text: var(--ds-text-subtle)',
      ].join('; ')};`;
    },
  };
}
