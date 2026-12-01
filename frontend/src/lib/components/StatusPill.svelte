<script>
  import { objectDisplayName } from '../utils/systemLabels.js';

  /**
   * Compact work-item status pill. Encapsulates the `${color}1f` (12% alpha)
   * tinted-background convention so the magic alpha + neutral fallback live in
   * one place instead of being hand-rolled per row.
   * @type {{ name?: string | null, statusId?: number | null, color?: string | null }}
   */
  let { name = null, statusId = null, color = null } = $props();

  // Resolve an admin rename through the shared catalog; when the catalog is
  // unavailable (portal/public board), this falls back to the stored name.
  const localizedName = $derived(
    name ? objectDisplayName({ id: statusId, name }, 'status') : null
  );
</script>

{#if localizedName}
  <span
    class="status-pill"
    style={color ? `background-color: ${color}1f; color: ${color};` : ''}
    data-testid="status-pill"
  >{localizedName}</span>
{/if}

<style>
  .status-pill {
    display: inline-flex;
    align-items: center;
    border-radius: var(--radius-sm, 4px);
    padding: 1px 8px;
    font-size: 0.75rem;
    font-weight: var(--font-medium, 500);
    white-space: nowrap;
    background-color: var(--ds-background-neutral);
    color: var(--ds-text-subtle);
  }
</style>
