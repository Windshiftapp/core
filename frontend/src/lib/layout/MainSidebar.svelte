<script>
  import { onMount } from 'svelte';
  import { currentRoute, isWorkspaceRoute } from '../router.js';
  import { permissionStore } from '../stores/permissions.svelte.js';
  import { uiStore } from '../stores/ui.svelte.js';
  import { workspacesStore } from '../stores/workspaces.svelte.js';
  import { homepageStore } from '../stores/homepageStore.svelte.js';
  import { timeLogStore } from '../stores/timeLogStore.svelte.js';
  import { t } from '../stores/i18n.svelte.js';
  import { themeStore } from '../stores/theme.svelte.js';
  import { brandStore, resolveBrandLockup } from '../stores/brand.svelte.js';
  import { aiStore } from '../stores/aiStore.svelte.js';
  import { getShortcutDisplay } from '../utils/keyboardShortcuts.js';
  import { workspaceMenuItems } from '../navigation/workspaceMenu.js';
  import { isTauri as getIsTauri } from '../utils/isTauri.js';
  import DropdownMenu from './DropdownMenu.svelte';
  import TimeNavMenu from './TimeNavMenu.svelte';
  import Tooltip from '../components/Tooltip.svelte';
  import NavLink from './NavLink.svelte';
  import UserAvatar from '../components/UserAvatar.svelte';
  import NotificationTray from '../features/notifications/NotificationTray.svelte';
  import ScrollableSidebar from './ScrollableSidebar.svelte';
  import IconSearch from '@tabler/icons-svelte-runes/icons/search';
  import IconPlus from '@tabler/icons-svelte-runes/icons/plus';
  import IconGridDots from '@tabler/icons-svelte-runes/icons/grid-dots';
  import IconUserScan from '@tabler/icons-svelte-runes/icons/user-scan';
  import IconFolders from '@tabler/icons-svelte-runes/icons/folders';
  import IconLayoutSidebarLeftExpand from '@tabler/icons-svelte-runes/icons/layout-sidebar-left-expand';
  import IconLayoutSidebarLeftCollapse from '@tabler/icons-svelte-runes/icons/layout-sidebar-left-collapse';
  import IconMessageChatbot from '@tabler/icons-svelte-runes/icons/message-chatbot';
  import IconTerminal2 from '@tabler/icons-svelte-runes/icons/terminal-2';
  import { mainNavItems, bottomNavItems } from '../navigation/mainNavigation.js';

  let {
    onShowCommandPalette = () => {},
    onShowCreateModal = () => {},
    onShowChatPanel = () => {},
    chatOpen = false,
    onToggleTerminal = () => {},
    activeSurface = null,
    onSurfaceChange = () => {},
  } = $props();

  const isTauri = getIsTauri();

  let workspaceSearchQuery = $state('');
  let searchedWorkspaces = $state(null);
  let recentWorkspaceIds = $state([]);
  let workspaceSearchGeneration = 0;
  let workspaceSearchTimer = null;

  // When the cached directory page is partial, typing extends the matches to
  // the rest of the directory via the server. Until the first server result
  // arrives, the local filter over the cached page still applies.
  const directoryWorkspaces = $derived(
    workspaceSearchQuery && $workspacesStore.truncated && searchedWorkspaces
      ? searchedWorkspaces
      : ($workspacesStore.regularWorkspaces || [])
  );

  const workspacesDropdownItems = $derived(workspaceMenuItems(
    directoryWorkspaces,
    workspaceSearchQuery,
    onWorkspaceSearchInput,
    t,
    recentWorkspaceIds
  ));

  async function loadRecentWorkspaceOrder() {
    try {
      const snapshot = await homepageStore.getSnapshot();
      const visits = Array.isArray(snapshot?.recent_workspaces) ? snapshot.recent_workspaces : [];
      recentWorkspaceIds = visits
        .filter((visit) => visit?.workspace_id)
        .sort((left, right) => visitedAt(right) - visitedAt(left))
        .map((visit) => visit.workspace_id);
    } catch (error) {
      console.error('Failed to load recent workspaces:', error);
    }
  }

  function visitedAt(visit) {
    const timestamp = Date.parse(visit?.last_visited ?? '');
    return Number.isNaN(timestamp) ? 0 : timestamp;
  }

  // Resolve the visit order before the menu is first opened. Loading it in
  // onOpen sorted an already-visible list and flashed from directory order to
  // recency order. onOpen still refreshes it so recent navigation is reflected.
  onMount(() => {
    void loadRecentWorkspaceOrder();
    void timeLogStore.refreshDrafts();
  });

  function onWorkspaceSearchInput(value) {
    workspaceSearchQuery = value;
    if (workspaceSearchTimer) {
      clearTimeout(workspaceSearchTimer);
      workspaceSearchTimer = null;
    }
    workspaceSearchGeneration += 1;
    const generation = workspaceSearchGeneration;
    const query = value.trim();
    if (!query || !$workspacesStore.truncated) {
      searchedWorkspaces = null;
      return;
    }
    workspaceSearchTimer = setTimeout(async () => {
      workspaceSearchTimer = null;
      const result = await workspacesStore.searchWorkspaces(query);
      if (generation !== workspaceSearchGeneration) return;
      searchedWorkspaces = result.workspaces;
    }, 150);
  }

  // Filter nav items based on permissions (registry: navigation/mainNavigation.js)
  const filteredMainNav = $derived(
    mainNavItems.filter(item => !item.permission || $permissionStore[item.permission])
  );

  const filteredBottomNav = $derived(
    bottomNavItems.filter(item => !item.permission || $permissionStore[item.permission])
  );

  const brandLockup = $derived(
    resolveBrandLockup(
      { isDark: themeStore.isDarkMode, expanded: $uiStore.navExpanded },
      brandStore.snapshot
    )
  );

  // The full-logo wordmark spans the sidebar, so center it to keep its margins
  // even. Mark-based lockups align with the navigation icons on the left, and
  // the collapsed sidebar always centers the mark.
  const brandLinkClass = $derived(
    !$uiStore.navExpanded
      ? 'justify-center'
      : brandLockup.variant === 'full'
        ? 'justify-center px-4'
        : 'justify-start px-4'
  );

  function showCreateDropdown() {
    onShowCreateModal();
  }

  function setPopoverSurface(surface, open) {
    if (open) {
      onSurfaceChange(surface);
    } else if (activeSurface === surface) {
      onSurfaceChange(null);
    }
  }

  function closePopoverSurface() {
    if (activeSurface === 'workspaces' || activeSurface === 'notifications' || activeSurface === 'profile') {
      onSurfaceChange(null);
    }
  }
</script>

{#snippet sidebarHeader()}
  <!-- Brand lockup: mark + site title, mark only, or full logo per brand_layout -->
  <Tooltip content={brandLockup.text} placement="right" disabled={$uiStore.navExpanded}>
    <a
      href="/"
      onclick={closePopoverSurface}
      data-testid="nav-logo-link"
      class="flex items-center {brandLinkClass} w-full h-10 mb-2 hover:opacity-80 transition-opacity cursor-pointer"
    >
      {#if brandLockup.src}
        <img
          src={brandLockup.src}
          alt={brandLockup.text}
          data-testid="nav-logo"
          class={brandLockup.variant === 'full'
            ? 'max-h-8 max-w-full object-contain flex-shrink-0'
            : 'max-w-8 max-h-8 object-contain flex-shrink-0'}
        />
      {:else}
        <img
          src="windshift-3.svg"
          alt={brandLockup.text}
          data-testid="nav-logo"
          class="w-8 h-8 flex-shrink-0"
        />
      {/if}
      {#if brandLockup.showText}
        <span class="ml-3 font-semibold text-sm whitespace-nowrap truncate" data-testid="nav-brand-title">{brandLockup.text}</span>
      {/if}
    </a>
  </Tooltip>
{/snippet}

{#snippet sidebarContent()}
  <!-- Main Navigation -->
  <div class="flex flex-col items-stretch px-2.5 space-y-1 py-4">

    <!-- Workspaces -->
    <div class="w-full">
      <DropdownMenu
        triggerIcon={IconGridDots}
        triggerIconClass="w-5 h-5"
        triggerGap="gap-3"
        triggerText={$uiStore.navExpanded ? t('nav.workspaces') : ''}
        triggerLabel={t('nav.workspaces')}
        triggerTooltipPlacement="right"
        triggerClass="w-full h-10 rounded flex items-center {$uiStore.navExpanded
          ? 'justify-start px-3'
          : 'justify-center'} cursor-pointer nav-button {isWorkspaceRoute($currentRoute.view) ? 'nav-button-selected' : ''} {!$workspacesStore.loaded ? 'opacity-50 cursor-wait' : ''}"
        triggerTestid="workspaces-dropdown-trigger"
        items={workspacesDropdownItems}
        maxWidth="max-w-xs"
        showChevron={false}
        placement="right-start"
        iconOnly={!$uiStore.navExpanded}
        triggerAlignment={$uiStore.navExpanded ? 'start' : 'center'}
        isOpen={activeSurface === 'workspaces'}
        onOpen={loadRecentWorkspaceOrder}
        onOpenChange={(open) => setPopoverSurface('workspaces', open)}
      />
    </div>

    <!-- Main Nav Links -->
    {#each filteredMainNav as item (item.id)}
      {#if item.id === 'time'}
        <TimeNavMenu {activeSurface} {onSurfaceChange} />
      {:else}
        <NavLink
          id="nav-{item.id}"
          icon={item.icon}
          label={t(item.labelKey)}
          href={item.href}
          isActive={item.activeViews.includes($currentRoute.view)}
          expanded={$uiStore.navExpanded}
          onclick={closePopoverSurface}
        />
      {/if}
    {/each}

    <!-- Global actions share the same rhythm as navigation, but remain a
         distinct task group instead of a second navigation section. -->
    <div class="sidebar-quick-actions flex flex-col items-stretch space-y-1 my-3 py-3 border-y">
      <NavLink
        id="global-create-button"
        icon={IconPlus}
        label={t('nav.create')}
        onclick={showCreateDropdown}
        expanded={$uiStore.navExpanded}
        variant="primary"
        isActive={activeSurface === 'create'}
        shortcut={getShortcutDisplay('global', 'create')}
        tooltipSuffix=" ({getShortcutDisplay('global', 'create')})"
      />
      <NavLink
        id="global-search-button"
        icon={IconSearch}
        label={t('nav.search')}
        onclick={onShowCommandPalette}
        expanded={$uiStore.navExpanded}
        isActive={activeSurface === 'search'}
        shortcut={getShortcutDisplay('global', 'commandPalette')}
        tooltipSuffix=" ({getShortcutDisplay('global', 'commandPalette')} or Space Space)"
      />
      {#if aiStore.chatAvailable}
        <NavLink
          id="chat-toggle-button"
          icon={IconMessageChatbot}
          label={t('nav.aiChat')}
          onclick={onShowChatPanel}
          expanded={$uiStore.navExpanded}
          isActive={chatOpen}
          ariaExpanded={chatOpen}
          ariaControls={chatOpen ? 'agent-chat-dock' : undefined}
          shortcut={getShortcutDisplay('global', 'aiChat')}
          tooltipSuffix=" ({getShortcutDisplay('global', 'aiChat')})"
        />
      {/if}
      {#if isTauri}
      <NavLink
        icon={IconTerminal2}
        label={t('nav.terminal')}
        onclick={onToggleTerminal}
        expanded={$uiStore.navExpanded}
        tooltipSuffix=" (Cmd+`)"
      />
      {/if}
    </div>
  </div>
{/snippet}

{#snippet sidebarFooter()}
  <!-- Bottom Section -->
  <div class="flex flex-col items-stretch px-2.5 space-y-1 pt-2">
    <!-- Nav Toggle Button -->
    <Tooltip content={$uiStore.navExpanded ? t('nav.collapse') : t('nav.expand')} placement="right" class="contents">
      <button
        data-testid="nav-toggle-button"
        onclick={() => uiStore.toggleNavExpanded()}
        class="flex items-center {$uiStore.navExpanded ? 'justify-start px-3' : 'justify-center'} w-full h-10 mb-2 rounded cursor-pointer nav-button"
        aria-label={$uiStore.navExpanded ? t('nav.collapse') : t('nav.expand')}
      >
        {#if $uiStore.navExpanded}
          <IconLayoutSidebarLeftCollapse class="w-5 h-5 flex-shrink-0" />
          <span class="ml-3 text-sm whitespace-nowrap">{t('nav.collapse')}</span>
        {:else}
          <IconLayoutSidebarLeftExpand class="w-5 h-5" />
        {/if}
      </button>
    </Tooltip>
    <!-- Bottom Nav Links -->
    {#each filteredBottomNav as item (item.id)}
      <NavLink
        id="nav-{item.id}"
        icon={item.icon}
        label={t(item.labelKey)}
        href={item.href}
        isActive={item.activeViews.includes($currentRoute.view)}
        expanded={$uiStore.navExpanded}
        onclick={closePopoverSurface}
      />
    {/each}

    <!-- Notification Tray -->
    <Tooltip content={t('nav.notifications')} placement="right" disabled={$uiStore.navExpanded}>
      <NotificationTray
        expanded={$uiStore.navExpanded}
        label={t('nav.notifications')}
        isOpen={activeSurface === 'notifications'}
        onOpenChange={(open) => setPopoverSurface('notifications', open)}
      />
    </Tooltip>

    <!-- User Profile Avatar -->
    <UserAvatar
      expanded={$uiStore.navExpanded}
      label={t('nav.profile')}
      tooltipPlacement="right"
      isOpen={activeSurface === 'profile'}
      onOpenChange={(open) => setPopoverSurface('profile', open)}
    />
  </div>
{/snippet}

<ScrollableSidebar
  as="nav"
  class="main-sidebar {$uiStore.navExpanded ? 'w-[200px]' : 'w-16'} shadow-lg border-r py-4 fixed inset-y-0 left-0 z-40 themed-nav transition-[width] duration-200 ease-[cubic-bezier(0.25,1,0.5,1)] motion-reduce:transition-none"
  style="border-color: var(--ds-border);"
  data-testid="main-sidebar"
  aria-label={t('aria.mainNavigation')}
  header={sidebarHeader}
  footer={sidebarFooter}
  scrollTestid="main-navigation-scroll"
>
  {@render sidebarContent()}
</ScrollableSidebar>

<style>
  :global(.main-sidebar) {
    height: 100vh;
    height: 100dvh;
    --scrollable-sidebar-fade-color: var(--nav-bg-color);
  }

  .sidebar-quick-actions {
    border-color: color-mix(in srgb, var(--ds-border) 75%, transparent);
  }

  @media (max-width: 767px) {
    :global(.main-sidebar) {
      width: 4rem;
    }
  }
</style>
