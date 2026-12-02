// The Windshift brand gradient — also used as the setup-screen background
// (see WelcomeAssistant.svelte). Exported separately so consumers can use it
// as a fallback default without an array index lookup.
export const WINDSHIFT_GRADIENT = 'linear-gradient(135deg, #1d5a94 0%, #2874BB 50%, #1AB1BC 100%)';

/**
 * Build the CSS background paint for a container.
 *
 * `attachment` is the background-attachment keyword. `fixed` anchors an image
 * to the viewport, which makes the browser repaint the whole surface on every
 * scroll frame when the painted element is (or is inside) the scroll container
 * (WI-2515). A stationary layer that never scrolls gets the same "cover the
 * viewport" look with `scroll`, without the per-frame repaint (WI-2580).
 *
 * @param {{ imageUrl?: string | null, gradient?: string | null, attachment?: 'fixed' | 'scroll' }} options
 */
export function backgroundPaintStyle({ imageUrl, gradient, attachment = 'scroll' }) {
  if (imageUrl) {
    // Background image with dark overlay for readability
    return `background: linear-gradient(rgba(0,0,0,0.3), rgba(0,0,0,0.3)), url(${imageUrl}) center/cover no-repeat ${attachment};`;
  }
  if (gradient) {
    return `background: ${gradient};`;
  }
  return 'background-color: var(--ds-surface);';
}

// Shared gradient definitions used across Portal and Workspace customization
export const gradients = [
  { name: 'None', value: null }, // No gradient (transparent/default background)
  { name: 'Blue to Purple', value: 'linear-gradient(135deg, #667eea 0%, #764ba2 100%)' },
  { name: 'Deep Ocean', value: 'linear-gradient(135deg, #2E3192 0%, #1BFFFF 100%)' },
  { name: 'Sunset Warmth', value: 'linear-gradient(135deg, #FF6B6B 0%, #FFE66D 100%)' },
  { name: 'Forest Green', value: 'linear-gradient(135deg, #11998e 0%, #38ef7d 100%)' },
  { name: 'Deep Night', value: 'linear-gradient(135deg, #1e3c72 0%, #2a5298 100%)' },
  { name: 'Pink Blush', value: 'linear-gradient(135deg, #ec008c 0%, #fc6767 100%)' },
  { name: 'Teal to Cyan', value: 'linear-gradient(135deg, #13547a 0%, #80d0c7 100%)' },
  { name: 'Royal Purple', value: 'linear-gradient(135deg, #6a11cb 0%, #2575fc 100%)' },
  { name: 'Fire Orange', value: 'linear-gradient(135deg, #f83600 0%, #f9d423 100%)' },
  { name: 'Cool Blues', value: 'linear-gradient(135deg, #2b5876 0%, #4e4376 100%)' },
  { name: 'Rose Garden', value: 'linear-gradient(135deg, #ee0979 0%, #ff6a00 100%)' },
  { name: 'Midnight', value: 'linear-gradient(135deg, #000428 0%, #004e92 100%)' },
  { name: 'Emerald Water', value: 'linear-gradient(135deg, #348f50 0%, #56b4d3 100%)' },
  { name: 'Peach', value: 'linear-gradient(135deg, #ed4264 0%, #ffedbc 100%)' },
  { name: 'Purple Dream', value: 'linear-gradient(135deg, #bf5ae0 0%, #a811da 100%)' },
  { name: 'Cosmic', value: 'linear-gradient(135deg, #ff0844 0%, #ffb199 100%)' },
  { name: 'Sea Breeze', value: 'linear-gradient(135deg, #4facfe 0%, #00f2fe 100%)' },
  { name: 'Autumn', value: 'linear-gradient(135deg, #fa8bff 0%, #2bd2ff 90%, #2bff88 100%)' },
  { name: 'Windshift', value: WINDSHIFT_GRADIENT },
];
