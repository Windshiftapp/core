<script>
  import CalendarDays from '@lucide/svelte/icons/calendar-days';
  import CheckSquare from '@lucide/svelte/icons/square-check';
  import MoreHorizontal from '@lucide/svelte/icons/more-horizontal';
  import Square from '@lucide/svelte/icons/square';
  import Avatar from '../../components/Avatar.svelte';
  import DropIndicator from '../../layout/DropIndicator.svelte';
  import DropdownMenu from '../../layout/DropdownMenu.svelte';
  import { formatDateOnly } from '../../utils/dateFormatter.js';
  import { isMenuTriggerEvent } from '../../utils/menuTrigger.js';
  import ItemTypeIcon from '../../components/ItemTypeIcon.svelte';
  import ItemKey from '../../components/ItemKey.svelte';
  import { t } from '../../stores/i18n.svelte.js';
  import { objectDisplayName } from '../../utils/systemLabels.js';
  import { customFieldUserName, resolveCustomFieldUsers } from '../../utils/customFieldUsers.js';
  import CardFieldChip from './CardFieldChip.svelte';
  import DependencySummary from './DependencySummary.svelte';
  import SLABadge from '../sla/SLABadge.svelte';

  let {
    item,
    workspace = null,
    itemTypes = [],
    cardFields = [],
    priorities = [],
    statuses = [],
    iterations = [],
    projects = [],
    labels = [],
    customFieldDefinitions = [],
    users = [],
    dependencyLinks = [],
    moveMenuItems = [],
    closestEdge = null,
    swimlaneDimension = '',
    swimlaneKey = '',
    cardStyle = 'background-color: var(--ds-surface-raised); border-color: var(--ds-border);',
    textStyle = 'color: var(--ds-text);',
    showMoveMenu = true,
    // Registered with pragmatic-drag-and-drop only when the user may edit the
    // item; the action re-runs when this flips (e.g. permissions finish loading).
    canDrag = true,
    dndAction = () => {},
    refreshToken = 0,
    focused = false,
    selected = false,
    // Board-wide selection mode: cards dim until selected and expose their
    // checkbox. Outside this mode no selection control is rendered at all.
    selectionMode = false,
    visible = true,
    onvisibilitychange = null,
    registerElement = null,
    onselect = null,
    onshiftselect = null,
    onopen = null,
  } = $props();

  const resolvedMoveMenuItems = $derived(
    moveMenuItems.length > 0
      ? moveMenuItems
      : [{ id: `no-moves-${item.id}`, type: 'text', text: 'No available moves' }],
  );

  const dndConfig = $derived([item.id, canDrag]);

  // Real href so the key keeps new-tab affordances; the modal handles plain clicks.
  const itemHref = $derived(
    item.workspace_id ?? workspace?.id
      ? `/workspaces/${item.workspace_id ?? workspace?.id}/items/${item.id}`
      : null,
  );

  // Board-only fields rendered outside the body chip row.
  const FOOTER_CARD_FIELDS = new Set(['due_date', 'sla']);
  // User custom fields may render as footer avatars instead of body chips.
  const MAX_CARD_AVATARS = 3;

  function customFieldDefinitionFor(field) {
    if (field.field_type !== 'custom') return null;
    const id = Number(String(field.field_identifier).replace('custom_field_', ''));
    if (!Number.isFinite(id)) return null;
    return customFieldDefinitions.find((definition) => definition.id === id) ?? null;
  }

  function isUserCustomFieldDefinition(definition) {
    return definition?.field_type === 'user' || definition?.field_type === 'multi_user';
  }

  const avatarCardFields = $derived(
    cardFields.filter(
      (field) =>
        field.display_mode === 'avatar' &&
        isUserCustomFieldDefinition(customFieldDefinitionFor(field)),
    ),
  );
  const avatarCardFieldIdentifiers = $derived(
    new Set(avatarCardFields.map((field) => field.field_identifier)),
  );
  const bodyCardFields = $derived(
    cardFields.filter(
      (field) =>
        !(field.field_type === 'system' && FOOTER_CARD_FIELDS.has(field.field_identifier)) &&
        !avatarCardFieldIdentifiers.has(field.field_identifier),
    ),
  );
  // SLA state is only read when the board configures the SLA card field.
  const showsSLA = $derived(
    cardFields.some(
      (field) => field.field_type === 'system' && field.field_identifier === 'sla',
    ),
  );
  const itemType = $derived(
    item.item_type_id ? itemTypes.find((type) => type.id === item.item_type_id) : null,
  );
  const showsDueDate = $derived(
    Boolean(
      item.due_date &&
        cardFields.some(
          (field) => field.field_type === 'system' && field.field_identifier === 'due_date',
        ),
    ),
  );

  const avatarVariants = ['blue', 'teal', 'purple', 'green', 'orange'];

  let rootElement = $state(null);

  // Let the board own a card-element registry for roving keyboard focus.
  $effect(() => {
    const element = rootElement;
    if (!element || !registerElement) return;
    const registration = registerElement(element, item.id);
    return () => registration?.destroy?.();
  });

  // Optional card reads (assignee hydration, dependencies, SLA) are owned by
  // the board and only run for cards near the viewport.
  $effect(() => {
    const element = rootElement;
    if (!element || !onvisibilitychange) return;
    if (typeof IntersectionObserver === 'undefined') {
      onvisibilitychange(item.id, true);
      return () => onvisibilitychange(item.id, false);
    }

    let lastVisible = null;
    const observer = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          if (entry.target !== element) continue;
          const nextVisible = entry.isIntersecting;
          if (nextVisible === lastVisible) continue;
          lastVisible = nextVisible;
          onvisibilitychange(item.id, nextVisible);
        }
      },
      { rootMargin: '200px', threshold: 0 }
    );
    observer.observe(element);
    return () => {
      observer.disconnect();
      if (lastVisible !== false) onvisibilitychange(item.id, false);
    };
  });

  function avatarVariant(userId) {
    return avatarVariants[Math.abs(Number(userId) || 0) % avatarVariants.length];
  }

  // The primary assignee and avatar-mode user fields share one compact group,
  // de-duplicated so a user assigned in both places appears once.
  const cardUsers = $derived.by(() => {
    const seenIDs = new Set();
    const seenNames = new Set();
    const result = [];

    function addUser(user) {
      const name = customFieldUserName(user);
      if (!name) return;
      if (user.id != null) {
        // Identified accounts are distinct even when their display names match;
        // the id is the only reliable identity here.
        if (seenIDs.has(user.id)) return;
        seenIDs.add(user.id);
      } else {
        // Name fallback applies only to entries without an id.
        const normalizedName = name.toLowerCase();
        if (seenNames.has(normalizedName)) return;
        seenNames.add(normalizedName);
      }
      result.push({ ...user, name });
    }

    if (item.assignee_id) {
      addUser(users.find((user) => user.id === item.assignee_id));
    }
    for (const field of avatarCardFields) {
      const definition = customFieldDefinitionFor(field);
      if (!definition) continue;
      const value =
        item.custom_field_values?.[definition.id] ??
        item.custom_field_values?.[String(definition.id)];
      for (const user of resolveCustomFieldUsers(value, users)) addUser(user);
    }
    return result;
  });
  const visibleCardUsers = $derived(cardUsers.slice(0, MAX_CARD_AVATARS));
  const hiddenCardUsers = $derived(cardUsers.slice(MAX_CARD_AVATARS));

  function open(event) {
    onopen?.(item.id, event);
  }

  // In selection mode the whole card toggles its selection; otherwise
  // shift-click extends the board selection and a plain click opens the card.
  function handleCardClick(event) {
    // The card owns the click, but a menu trigger inside it does not.
    if (isMenuTriggerEvent(event)) return;
    if (selectionMode && onselect) {
      event.preventDefault();
      onselect(item.id, event);
      return;
    }
    if (event.shiftKey && onshiftselect) {
      event.preventDefault();
      onshiftselect(item.id, event);
      return;
    }
    open(event);
  }

  function handleKeydown(event) {
    if (event.key === 'Enter') {
      open(event);
    }
  }

  function handleSelectClick(event) {
    event.stopPropagation();
    onselect?.(item.id, event);
  }
</script>

<div
  use:dndAction={dndConfig}
  bind:this={rootElement}
  class="board-card relative rounded-[4px] border px-3 py-2.5"
  style={cardStyle}
  data-testid={`board-item-${item.id}`}
  data-item-card
  data-item-id={item.id}
  data-swimlane-dimension={swimlaneDimension}
  data-swimlane-key={swimlaneKey}
  data-selected={selected ? 'true' : 'false'}
  data-selection-mode={selectionMode ? 'true' : 'false'}
  role="button"
  tabindex={focused ? 0 : -1}
  onclick={handleCardClick}
  onkeydown={handleKeydown}
>
  {#if closestEdge}
    <DropIndicator edge={closestEdge} />
  {/if}

  <div class={canDrag ? 'cursor-grab active:cursor-grabbing' : ''}>
    <div class="min-w-0">
      <div class="flex items-start gap-2">
        {#if onselect && selectionMode}
          <button
            type="button"
            class="board-card-select -ml-0.5 mt-0.5 shrink-0 rounded p-0.5"
            style="color: {selected ? 'var(--ds-border-focused)' : 'var(--ds-icon-subtle)'};"
            data-testid={`board-card-select-${item.id}`}
            aria-pressed={selected}
            aria-label={t('collections.toggleSelection')}
            title={t('collections.toggleSelection')}
            onclick={handleSelectClick}
            onkeydown={(event) => event.stopPropagation()}
          >
            {#if selected}
              <CheckSquare class="h-4 w-4" />
            {:else}
              <Square class="h-4 w-4" />
            {/if}
          </button>
        {/if}
        <h4 class="min-w-0 flex-1 break-words text-sm font-medium leading-5" dir="auto" style={textStyle}>
          {item.title}
        </h4>
        {#if showMoveMenu}
          <div class="board-card-menu -mr-1 -mt-1 shrink-0 transition-opacity">
            <DropdownMenu
              items={resolvedMoveMenuItems}
              placement="bottom-end"
              maxWidth="max-w-xs"
              triggerIcon={MoreHorizontal}
              triggerClass="p-1 rounded hover:bg-[var(--ds-background-neutral-hovered)] focus:ring-2 focus:ring-[var(--ds-border-focused)]"
              triggerStyle="color: var(--ds-text-subtle);"
              iconOnly
              showChevron={false}
              triggerLabel={t('collections.boardCardActions', { title: item.title })}
              triggerTooltip={t('collections.boardCardActions', { title: item.title })}
              triggerTestid={`board-card-move-menu-${item.id}`}
            />
          </div>
        {/if}
      </div>

      {#if bodyCardFields.length > 0}
        <div class="mt-2 flex flex-wrap gap-1.5">
          {#each bodyCardFields as cardField}
            <CardFieldChip
              {cardField}
              {item}
              {priorities}
              {statuses}
              {iterations}
              {projects}
              {labels}
              {customFieldDefinitions}
              {users}
            />
          {/each}
        </div>
      {/if}

      <div
        class="mt-2.5 flex min-h-6 items-center gap-2 pt-2"
        data-testid={`board-card-footer-${item.id}`}
      >
        <span class="inline-flex shrink-0 items-center gap-1.5">
          {#if item.item_type_icon || itemType}
            <ItemTypeIcon
              {itemType}
              icon={item.item_type_icon}
              color={item.item_type_color}
              title={objectDisplayName(itemType ?? { id: item.item_type_id, name: item.item_type_name }, 'item_type') || undefined}
              testId={`board-card-type-icon-${item.id}`}
            />
          {/if}
          <ItemKey
            {item}
            {workspace}
            href={itemHref}
            onClick={(event) => {
              event.preventDefault();
              event.stopPropagation();
              open(event);
            }}
            size="compact"
            monospace={false}
            style="color: var(--ds-text-subtlest);"
          />
        </span>
        {#if showsDueDate}
          <span
            class="inline-flex items-center gap-1 text-[11px] leading-4"
            style="color: var(--ds-text-subtle);"
            title="Due date"
          >
            <CalendarDays class="h-3 w-3 shrink-0" />
            {formatDateOnly(item.due_date)}
          </span>
        {/if}
        <DependencySummary {item} links={dependencyLinks} />
        {#if showsSLA}
          <span class="inline-flex shrink-0" data-testid={`board-card-sla-${item.id}`}>
            {#if visible}
              <SLABadge itemId={item.id} workspaceId={item.workspace_id} {refreshToken} />
            {/if}
          </span>
        {/if}
        <span class="flex-1"></span>
        {#if cardUsers.length > 0}
          <span
            class="inline-flex shrink-0 items-center gap-1"
            data-testid={`board-card-avatars-${item.id}`}
          >
            {#each visibleCardUsers as user (user.id ?? user.name)}
              <Avatar
                src={user.avatar_url || (user.id === item.assignee_id ? item.assignee_avatar : null)}
                firstName={user.first_name}
                lastName={user.last_name}
                name={user.name}
                size="2xs"
                variant={avatarVariant(user.id)}
                title={customFieldUserName(user)}
              />
            {/each}
            {#if hiddenCardUsers.length > 0}
              <span
                class="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded-full bg-ds-background-neutral text-[9px] font-medium text-ds-text-subtle"
                title={hiddenCardUsers.map(customFieldUserName).join(', ')}
                data-testid={`board-card-avatar-overflow-${item.id}`}
              >
                +{hiddenCardUsers.length}
              </span>
            {/if}
          </span>
        {/if}
      </div>
    </div>
  </div>
</div>

<style>
  .board-card {
    box-shadow: none;
    transition:
      border-color 140ms ease-in-out,
      background-color 140ms ease-in-out,
      box-shadow 140ms ease-in-out,
      opacity 200ms ease;
  }

  .board-card:hover {
    background-color: var(--ds-surface-raised-hovered) !important;
    border-color: var(--ds-border-bold) !important;
    box-shadow: var(--ds-shadow-raised);
  }

  .board-card:focus-visible {
    outline: 2px solid var(--ds-border-focused);
    outline-offset: 1px;
  }

  .board-card-menu {
    opacity: 0.35;
  }

  .board-card:hover .board-card-menu,
  .board-card:focus-within .board-card-menu {
    opacity: 1;
  }

  /* Selection mode dims every card so the selected subset stands out. The
     selected card stays fully opaque and carries the focus accent. */
  .board-card[data-selection-mode='true']:not([data-selected='true']) {
    opacity: 0.5;
  }

  .board-card[data-selection-mode='true']:not([data-selected='true']):hover {
    opacity: 0.8;
  }

  .board-card[data-selected='true'] {
    opacity: 1;
    border-color: var(--ds-border-focused) !important;
    box-shadow: 0 0 0 1px var(--ds-border-focused);
  }
</style>
