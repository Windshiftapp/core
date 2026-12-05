<script>
  import { setContext } from 'svelte';
  import Menu from '@lucide/svelte/icons/menu';
  import { useEventListener } from 'runed';
  import { auth } from '../api/auth.js';
  import Button from '../components/Button.svelte';
  import LazyRootView from '../components/LazyRootView.svelte';
  import Spinner from '../components/Spinner.svelte';
  import StateDisplay from '../components/StateDisplay.svelte';
  import EmailVerificationBanner from '../features/notifications/EmailVerificationBanner.svelte';
  import CollectionNavigation from '../features/collections/CollectionNavigation.svelte';
  import MainSidebar from '../layout/MainSidebar.svelte';
  import SidebarResizeHandle from '../layout/SidebarResizeHandle.svelte';
  import { isCollectionContentView, VIEW_BACKGROUND_CONTEXT } from '../layout/viewBackgroundContext.js';
  import '../layout/viewBackground.css';
  import {
    GLOBAL_COLLECTION_VIEWS,
    currentRoute,
    isWorkspaceRoute,
    matchRoute,
    navigate,
  } from '../router.js';
  import { toLogical } from '../runtime/contextPath.js';
  import { authStore } from '../stores/auth.svelte.js';
  import { currentWorkspace, workspacesStore } from '../stores/workspaces.svelte.js';
  import { uiStore } from '../stores/ui.svelte.js';
  import { workspaceDataStore } from '../stores/workspaceDataStore.svelte.js';
  import { aiStore } from '../stores/aiStore.svelte.js';
  import { terminalStore } from '../stores/terminalStore.svelte.js';
  import { t } from '../stores/i18n.svelte.js';
  import { useGradientStyles } from '../stores/workspaceGradient.svelte.js';
  import { toHotkeyString } from '../utils/keyboardShortcuts.js';
  import { LazyComponentLoader } from '../utils/lazyComponentLoader.svelte.js';
  import { hasSessionExpired, reloadIfBuildChanged } from '../utils/lazyLoadRecovery.js';
  import WorkspaceNavigation from '../workspaces/WorkspaceNavigation.svelte';
  import WorkspaceBreadcrumbs from '../workspaces/WorkspaceBreadcrumbs.svelte';
  import MainAppOverlays from './MainAppOverlays.svelte';
  import MainRouteContent from './MainRouteContent.svelte';
  import { useMainAppLifecycle } from './useMainAppLifecycle.js';
  import { useMainAppWorkspaceContext } from './useMainAppWorkspaceContext.svelte.js';
  import {
    CREATE_MODAL_WORKSPACE_VIEWS,
    getMainAppLazyState,
    MAIN_APP_COMPONENT_LOADERS,
    MAIN_APP_TEST_VIEWS,
    prefetchIdleMainAppComponents,
    prefetchMainAppForView,
    resolveEffectiveMainAppView,
  } from './mainAppRoutes.js';
  import { getMainAppWorkspaceRedirect } from './mainAppWorkspaceContext.js';
  import { getDisabledViewRedirect } from './mainAppViewGuard.js';
  import { viewSettingsStore } from '../stores/viewSettings.svelte.js';
  import { VIRTUAL_SCROLL_CONTEXT } from '../virtualization/types';
  import {
    paneBackground,
    VIEW_BACKGROUND_PANE_CONTEXT,
  } from '../layout/viewBackgroundPane.svelte.js';

  const backgroundStyles = useGradientStyles();
  const sharedBackgroundActive = $derived(isCollectionContentView($currentRoute.view));
  setContext(VIEW_BACKGROUND_CONTEXT, {
    get active() {
      return sharedBackgroundActive;
    },
  });
  setContext(VIEW_BACKGROUND_PANE_CONTEXT, true);

  let showCommandPalette = $state(false);
  let showCreateModal = $state(false);
  let showChatPanel = $state(false);
  const chatPreferencesKey = 'windshift.chat-dock';
  let chatPreferences = $state(readChatPreferences());
  const chatVisible = $derived(showChatPanel && aiStore.chatAvailable && !$uiStore.reviewFullscreen);
  let viewportWidth = $state(0);
  let contentWidth = $state(0);
  let contextNavElement = $state(null);
  let contextNavWidth = $state(0);
  const terminalState = $derived($terminalStore);
  const minChatWidth = 320;
  const minMainWidth = 360;
  const minSplitWidth = $derived(
    terminalState.visible ? Math.ceil(minMainWidth * 100 / terminalState.splitPercent) : minMainWidth
  );
  const availableDockWidth = $derived(contentWidth - (contextNavElement ? contextNavWidth : 0) - minSplitWidth);
  const chatOverlaysContent = $derived(viewportWidth < 1024 || availableDockWidth < minChatWidth);
  const maxChatWidth = $derived(Math.max(minChatWidth, Math.min(680, availableDockWidth)));
  const defaultChatWidth = $derived(Math.max(minChatWidth, Math.min(480, maxChatWidth, Math.round(viewportWidth * 0.29))));
  let resizingChatWidth = $state(null);
  const chatWidth = $derived(Math.min(maxChatWidth, Math.max(minChatWidth,
    resizingChatWidth ?? chatPreferences.width ?? defaultChatWidth
  )));
  let chatDockElement = $state(null);
  let floatingChatPosition = $state(null);
  let floatingChatSize = $state(null);
  let floatingChatDrag = $state.raw(null);
  let activeSidebarSurface = $state(null);
  let createModalInitialType = $state('work-item');
  let createModalSkipNavigate = $state(false);
  let createModalWorkspaceId = $state(null);
  let createModalParentContext = $state(null);
  let showEmailVerificationBanner = $state(false);
  let mobileWorkspaceNavOpen = $state(false);
  let mainScrollElement = $state(null);
  setContext(VIRTUAL_SCROLL_CONTEXT, {
    get element() { return mainScrollElement; },
    get revision() {
      return `${showEmailVerificationBanner}|${mobileWorkspaceNavOpen}|${$uiStore.reviewFullscreen}|${$currentRoute.view}`;
    },
  });

  const mainPaneStyle = $derived(
    terminalState.visible
      ? `width: ${terminalState.splitPercent}%; flex-shrink: 0;`
      : 'flex: 1;'
  );
  // Views paint their appearance on a pane outside the scroller so a custom
  // image is not repainted on every scroll frame (WI-2515). Collection views
  // share one appearance; other views register theirs while mounted (WI-2580).
  const registeredBackground = $derived(paneBackground());
  const paneBackgroundStyle = $derived(
    sharedBackgroundActive
      ? backgroundStyles.stationaryBackgroundStyle
      : (registeredBackground?.style() ?? '')
  );
  const paneDotGrid = $derived(
    sharedBackgroundActive
      ? !backgroundStyles.hasCustomBackground
      : (registeredBackground?.dotGrid() ?? false)
  );
  let isResizingTerminal = $state(false);
  let resizeStartX = $state(0);
  let resizeStartPercent = $state(50);

  let sessionRevalidationPromise = null;

  const lazyComponents = new LazyComponentLoader(MAIN_APP_COMPONENT_LOADERS, {
    onError: (view, error) => {
      console.error(`Failed to load component for ${view}:`, error);
      void recoverFromLazyLoadFailure();
    },
  });
  const chatPanelState = $derived(getMainAppLazyState(lazyComponents, 'chat-panel'));

  $effect(() => {
    if (chatVisible) void lazyComponents.load('chat-panel');
  });

  $effect(() => {
    if (!aiStore.chatAvailable) showChatPanel = false;
  });

  // Warm the likely next routes once the browser is idle (WI-1761).
  prefetchIdleMainAppComponents();

  /** Hover/focus prefetch: load the route chunk behind a link before the
   * click, so warm navigations resolve without ever showing a spinner. */
  function prefetchRouteChunkFromLink(target) {
    const anchor = target?.closest?.('a[href]');
    if (!anchor) return;
    try {
      const url = new URL(anchor.href, window.location.href);
      const { view } = matchRoute(toLogical(url.pathname)) ?? {};
      if (view) prefetchMainAppForView(view);
    } catch {
      // Unparseable href — navigation itself will surface the problem.
    }
  }

  function toggleTerminal() {
    closeAllSidebarSurfaces();
    terminalStore.toggle();
  }

  function handleTerminalResizeStart(event) {
    event.preventDefault();
    resizeStartX = event.clientX;
    resizeStartPercent = terminalState.splitPercent;
    isResizingTerminal = true;
  }

  function onTerminalMouseMove(event) {
    const container = document.querySelector('.main-split-container');
    if (!container) return;
    const rect = container.getBoundingClientRect();
    const deltaX = event.clientX - resizeStartX;
    terminalStore.setSplitPercent(resizeStartPercent + (deltaX / rect.width) * 100);
  }

  function onTerminalMouseUp() {
    isResizingTerminal = false;
  }

  useEventListener(() => (isResizingTerminal ? document : null), 'mousemove', onTerminalMouseMove);
  useEventListener(() => (isResizingTerminal ? document : null), 'mouseup', onTerminalMouseUp);
  useEventListener(() => floatingChatDrag ? window : null, 'pointermove', moveFloatingChat);
  useEventListener(() => floatingChatDrag ? window : null, 'pointerup', endFloatingChatDrag);
  useEventListener(() => floatingChatDrag ? window : null, 'pointercancel', endFloatingChatDrag);
  useEventListener(() => floatingChatDrag?.handle, 'lostpointercapture', endFloatingChatDrag);

  $effect(() => {
    if (!chatVisible || !chatPreferences.floating) floatingChatDrag = null;
  });

  let lastDisplayCacheUserID = null;
  $effect(() => {
    const userID = $authStore.user?.id ?? null;
    if (lastDisplayCacheUserID !== null && userID !== lastDisplayCacheUserID) {
      workspaceDataStore.resetUserDisplayCache();
      closeChatPanel();
    }
    lastDisplayCacheUserID = userID;
  });

  $effect(() => {
    if (!isResizingTerminal) return;
    document.body.style.cursor = 'col-resize';
    document.body.style.userSelect = 'none';
    return () => {
      document.body.style.cursor = '';
      document.body.style.userSelect = '';
    };
  });

  async function recoverFromLazyLoadFailure() {
    if (!authStore.isAuthenticated) return;

    sessionRevalidationPromise ??= hasSessionExpired(auth.getCurrentUser);
    const sessionExpired = await sessionRevalidationPromise;
    sessionRevalidationPromise = null;

    if (sessionExpired) {
      authStore.clearAuth();
      showCommandPalette = false;
      closeCreateModal();
      showChatPanel = false;
      return;
    }

    await reloadIfBuildChanged();
  }

  function closeCreateModal() {
    showCreateModal = false;
    if (activeSidebarSurface === 'create') activeSidebarSurface = null;
    createModalInitialType = 'work-item';
    createModalSkipNavigate = false;
    createModalWorkspaceId = null;
    createModalParentContext = null;
  }

  function closeAllSidebarSurfaces() {
    activeSidebarSurface = null;
    showCommandPalette = false;
    showCreateModal = false;
    createModalInitialType = 'work-item';
    createModalSkipNavigate = false;
    createModalWorkspaceId = null;
    createModalParentContext = null;
  }

  function activateSidebarSurface(surface) {
    const shouldClose = activeSidebarSurface === surface;
    closeAllSidebarSurfaces();
    if (shouldClose) return;

    activeSidebarSurface = surface;
    showCommandPalette = surface === 'search';
    showCreateModal = surface === 'create';
  }

  function handleSidebarSurfaceChange(surface) {
    if (surface === null) {
      if (['workspaces', 'notifications', 'profile'].includes(activeSidebarSurface)) {
        activeSidebarSurface = null;
      }
      return;
    }
    activateSidebarSurface(surface);
  }

  function closeCommandPalette() {
    showCommandPalette = false;
    if (activeSidebarSurface === 'search') activeSidebarSurface = null;
  }

  function toggleChatPanel() {
    if (showChatPanel) {
      closeChatPanel();
    } else {
      closeAllSidebarSurfaces();
      showChatPanel = true;
    }
  }

  function closeChatPanel() {
    showChatPanel = false;
  }

  function readChatPreferences() {
    try {
      const saved = JSON.parse(localStorage.getItem(chatPreferencesKey) ?? '{}');
      return {
        side: saved?.side === 'left' ? 'left' : 'right',
        floating: saved?.floating === true,
        width: Number.isFinite(saved?.width) ? saved.width : null,
      };
    } catch {
      return { side: 'right', floating: false, width: null };
    }
  }

  function updateChatPreferences(changes) {
    chatPreferences = { ...chatPreferences, ...changes };
    try {
      localStorage.setItem(chatPreferencesKey, JSON.stringify(chatPreferences));
    } catch {
      // Preferences still apply for this session.
    }
  }

  function startFloatingChatDrag(event, mode = 'move') {
    if (
      event.button !== 0 || floatingChatDrag || !chatDockElement ||
      event.target.closest('button, a, input, select')
    ) return;

    const handle = event.currentTarget;
    const dock = chatDockElement.getBoundingClientRect();
    const area = chatDockElement.parentElement.getBoundingClientRect();
    floatingChatDrag = {
      handle,
      mode,
      pointerId: event.pointerId,
      x: event.clientX,
      y: event.clientY,
      right: area.right - dock.right,
      bottom: area.bottom - dock.bottom,
      width: dock.width,
      height: dock.height,
    };
    handle.setPointerCapture(event.pointerId);
    event.preventDefault();
  }

  function moveFloatingChat(event) {
    const drag = floatingChatDrag;
    if (!drag || event.pointerId !== drag.pointerId || !chatDockElement) return;

    const area = chatDockElement.parentElement;
    if (drag.mode === 'resize') {
      floatingChatPosition = { right: drag.right, bottom: drag.bottom };
      floatingChatSize = {
        width: Math.min(area.clientWidth - drag.right, Math.max(minChatWidth, drag.width + drag.x - event.clientX)),
        height: Math.min(area.clientHeight - drag.bottom, Math.max(280, drag.height + drag.y - event.clientY)),
      };
      return;
    }

    floatingChatPosition = {
      right: Math.min(Math.max(0, area.clientWidth - chatDockElement.offsetWidth), Math.max(0, drag.right + drag.x - event.clientX)),
      bottom: Math.min(Math.max(0, area.clientHeight - chatDockElement.offsetHeight), Math.max(0, drag.bottom + drag.y - event.clientY)),
    };
  }

  function endFloatingChatDrag(event) {
    if (event.pointerId === floatingChatDrag?.pointerId) floatingChatDrag = null;
  }

  function showCreateDropdown() {
    closeAllSidebarSurfaces();
    createModalWorkspaceId = null;
    createModalParentContext = null;
    const currentWorkspaceId = $currentRoute.params?.id;
    if (currentWorkspaceId && CREATE_MODAL_WORKSPACE_VIEWS.has($currentRoute.view)) {
      createModalWorkspaceId = Number.parseInt(currentWorkspaceId, 10);
    }
    activeSidebarSurface = 'create';
    showCreateModal = true;
  }

  function showCreateModalFromEvent(detail) {
    closeAllSidebarSurfaces();
    if (detail.type) createModalInitialType = detail.type;
    createModalSkipNavigate = detail.skipNavigate || false;
    createModalParentContext = detail.parentContext ?? null;
    createModalWorkspaceId = detail.workspaceId
      ? Number.parseInt(String(detail.workspaceId), 10)
      : null;
    activeSidebarSurface = 'create';
    showCreateModal = true;
  }

  useMainAppLifecycle({
    onEmailVerificationChange: (show) => showEmailVerificationBanner = show,
    onShowCommandPalette: () => activateSidebarSurface('search'),
    onShowCreateModal: showCreateModalFromEvent,
  });

  const effectiveView = $derived(
    resolveEffectiveMainAppView($currentRoute, $workspacesStore.personalWorkspace?.id)
  );
  // Route-only predicate for surfaces that frame workspace content. The
  // breadcrumb bar must not wait for workspace hydration: mounting it late
  // shifts the whole app content down and breaks scroll positions.
  const onWorkspaceSurfaceRoute = $derived(
    $currentRoute.view !== 'workspaces' &&
      (isWorkspaceRoute($currentRoute.view) ||
        effectiveView === 'personal-task-detail' ||
        MAIN_APP_TEST_VIEWS.has($currentRoute.view))
  );
  const showWorkspaceNav = $derived(
    !$uiStore.reviewFullscreen && !!$currentWorkspace && onWorkspaceSurfaceRoute
  );
  const showWorkspaceBreadcrumbs = $derived(
    !$uiStore.reviewFullscreen &&
      (onWorkspaceSurfaceRoute || ['homepage', 'workspaces'].includes($currentRoute.view))
  );
  const showCollectionNav = $derived(
    !$uiStore.reviewFullscreen && GLOBAL_COLLECTION_VIEWS.has($currentRoute.view)
  );

  let previousRoutePath = $state(null);
  $effect(() => {
    const routePath = $currentRoute.path;
    if (previousRoutePath !== null && previousRoutePath !== routePath) {
      closeAllSidebarSurfaces();
    }
    previousRoutePath = routePath;
  });

  const navigationLifetime = useMainAppWorkspaceContext(
    () => $currentRoute,
    () => $workspacesStore.personalWorkspace?.id
  );

  $effect(() => {
    const redirect = getMainAppWorkspaceRedirect($currentRoute, $currentWorkspace);
    if (redirect) navigate(redirect, { replace: true });
  });

  // Redirect direct navigation to a collection view the scope has disabled.
  // The load is awaited through the reactive entry so the decision uses real
  // settings, and waits for the workspace record so the default view is
  // known. Workspace-only tools entries are visibility toggles and stay
  // reachable, so they are not part of this guard.
  $effect(() => {
    const route = $currentRoute;
    const viewId = route.view?.startsWith('workspace-') ? route.view.slice('workspace-'.length) : route.view;
    if (!viewId || !viewSettingsStore.allViewIds.includes(viewId)) return;
    const workspaceId = route.params?.id;
    if (!workspaceId) return;
    if (!$currentWorkspace?.id) return; // hydration re-runs this effect
    const collectionId = route.params?.collectionId ?? null;

    void viewSettingsStore.load(workspaceId, collectionId);
    const entry = viewSettingsStore.entryFor(workspaceId, collectionId);
    if (!entry?.loaded) return;

    const redirect = getDisabledViewRedirect(route, $currentWorkspace);
    if (redirect) navigate(redirect, { replace: true });
  });

</script>

<svelte:window bind:innerWidth={viewportWidth} />

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div
  class="desktop-app-shell h-dvh min-h-0 overflow-hidden flex flex-col"
  style="background-color: var(--ds-surface);"
  onpointerover={(event) => prefetchRouteChunkFromLink(event.target)}
  onfocusin={(event) => prefetchRouteChunkFromLink(event.target)}
>
  <EmailVerificationBanner
    show={showEmailVerificationBanner}
    ondismiss={() => showEmailVerificationBanner = false}
  />

  {#if !$uiStore.reviewFullscreen}
    <MainSidebar
      onShowCommandPalette={() => activateSidebarSurface('search')}
      onShowCreateModal={showCreateDropdown}
      onShowChatPanel={toggleChatPanel}
      chatOpen={chatVisible}
      onToggleTerminal={toggleTerminal}
      activeSurface={activeSidebarSurface}
      onSurfaceChange={handleSidebarSurfaceChange}
    />
  {/if}

  <Button class="sr-only" onclick={() => activateSidebarSurface('search')} hotkeyConfig={{ key: toHotkeyString('global', 'commandPalette') }}>Command Palette</Button>
  <Button class="sr-only" onclick={showCreateDropdown} hotkeyConfig={{ key: toHotkeyString('global', 'create') }}>Create</Button>
  {#if aiStore.chatAvailable}
    <Button class="sr-only" onclick={toggleChatPanel} hotkeyConfig={{ key: toHotkeyString('global', 'aiChat') }}>AI Chat</Button>
  {/if}
  <Button id="global-terminal-toggle" class="sr-only" onclick={toggleTerminal} hotkeyConfig={{ key: 'Mod+`' }}>Toggle Terminal</Button>

  <div
    class="authenticated-content relative flex flex-1 min-h-0 overflow-hidden transition-[margin] duration-200 ease-[cubic-bezier(0.25,1,0.5,1)] motion-reduce:transition-none"
    bind:clientWidth={contentWidth}
    style={!$uiStore.reviewFullscreen ? `margin-left: ${$uiStore.navExpanded ? '200px' : '64px'}` : ''}
  >
    <div class="flex flex-col flex-1 min-w-0 min-h-0 overflow-hidden" class:has-mobile-context-nav={showWorkspaceNav}>
    {#if showWorkspaceBreadcrumbs}
      <WorkspaceBreadcrumbs
        workspace={showWorkspaceNav ? $currentWorkspace : null}
        onOpen={closeAllSidebarSurfaces}
      />
    {/if}
    <div class="authenticated-body flex flex-1 min-h-0 overflow-hidden">
      {#if showWorkspaceNav && navigationLifetime.ready}
        {#key navigationLifetime.generation}
        <Button
          class="mobile-workspace-nav-trigger"
          variant="default"
          size="small"
          icon={Menu}
          title={mobileWorkspaceNavOpen ? 'Close workspace navigation' : 'Open workspace navigation'}
          dataTestid="mobile-workspace-nav-trigger"
          onclick={() => mobileWorkspaceNavOpen = !mobileWorkspaceNavOpen}
        >
          Workspace
        </Button>
        {#if mobileWorkspaceNavOpen}
          <button
            type="button"
            class="mobile-workspace-nav-backdrop"
            aria-label={t('aria.closeWorkspaceNavigation')}
            data-testid="mobile-workspace-nav-backdrop"
            onclick={() => mobileWorkspaceNavOpen = false}
          ></button>
        {/if}
        <div
          class="workspace-context-nav h-full min-h-0 shrink-0"
          class:mobile-open={mobileWorkspaceNavOpen}
          bind:this={contextNavElement}
          bind:clientWidth={contextNavWidth}
        >
          <WorkspaceNavigation
            workspaceId={$currentRoute.path?.startsWith('/personal')
              ? $workspacesStore.personalWorkspace?.id
              : $currentRoute.params.id}
          />
        </div>
        {/key}
      {:else if showCollectionNav && navigationLifetime.ready}
        {#key navigationLifetime.generation}
        <div class="h-full min-h-0 shrink-0" bind:this={contextNavElement} bind:clientWidth={contextNavWidth}>
          <CollectionNavigation collectionId={$currentRoute.params.id} />
        </div>
        {/key}
      {/if}

      <div class="flex-1 flex min-w-0 min-h-0 overflow-hidden main-split-container">
        <!--
          The appearance is painted on this non-scrolling pane rather than on
          <main>: a fixed background on the scroll container forces a repaint of
          the whole surface on every scroll frame (WI-2515). The pane keeps the
          paint stationary, and its element identity survives route swaps.
        -->
        <div
          class="flex flex-col min-w-0 min-h-0"
          class:view-dot-grid={paneDotGrid}
          data-testid="main-content-background"
          style={`${mainPaneStyle} ${paneBackgroundStyle}`.trim()}
        >
          <main
            bind:this={mainScrollElement}
            data-testid="main-content-scroll"
            class="flex-1 min-h-0 overflow-y-auto overscroll-contain"
            style={sharedBackgroundActive ? backgroundStyles.contextVars : ''}
          >
            {#if navigationLifetime.ready}
              {#key navigationLifetime.generation}
                <!-- Remount the wiki editor so it flushes its draft without resetting the shell. -->
                {#key effectiveView === 'workspace-pages' ? $currentRoute.params.pageId : null}
                  <MainRouteContent view={effectiveView} route={$currentRoute} {lazyComponents} />
                {/key}
              {/key}
            {/if}
          </main>
        </div>

        {#if terminalState.visible}
          <!-- svelte-ignore a11y_no_static_element_interactions -->
          <div
            class="terminal-resize-handle w-1 cursor-col-resize hover:bg-ds-interactive/40 active:bg-ds-interactive/60 transition-colors flex-shrink-0"
            style="background-color: var(--ds-border);"
            onmousedown={handleTerminalResizeStart}
          ></div>
          <div
            class="flex flex-col min-w-0"
            style="width: {100 - terminalState.splitPercent}%; flex-shrink: 0;"
          >
            <LazyRootView loader={MAIN_APP_COMPONENT_LOADERS['terminal-panel']} label={t('nav.terminal')} />
          </div>
        {/if}
      </div>
    </div>
    </div>

    {#if chatVisible || chatPanelState.component}
      <div id="agent-chat-dock" class="chat-dock"
        bind:this={chatDockElement}
        class:dock-left={chatPreferences.side === 'left'}
        class:chat-overlay={chatOverlaysContent}
        class:floating={chatPreferences.floating}
        style:--chat-dock-width={`${chatWidth}px`}
        style:--chat-float-right={floatingChatPosition ? `${floatingChatPosition.right}px` : null}
        style:--chat-float-bottom={floatingChatPosition ? `${floatingChatPosition.bottom}px` : null}
        style:--chat-float-width={floatingChatSize ? `${floatingChatSize.width}px` : null}
        style:--chat-float-height={floatingChatSize ? `${floatingChatSize.height}px` : null}
        hidden={!chatVisible}
      >
        {#if chatPanelState.component}
          {@const ChatPanel = chatPanelState.component}
          <ChatPanel
            isOpen={chatVisible}
            side={chatPreferences.side}
            floating={chatPreferences.floating}
            onpreferenceschange={updateChatPreferences}
            onfloatdragstart={startFloatingChatDrag}
            onclose={closeChatPanel}
          />
          {#if chatVisible && chatPreferences.floating}
            <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
            <div
              class="floating-chat-resize"
              role="separator"
              aria-label={t('nav.aiChat')}
              title={t('aria.sidebarResizeHint')}
              data-testid="agent-chat-floating-resize"
              onpointerdown={(event) => startFloatingChatDrag(event, 'resize')}
              ondblclick={() => floatingChatSize = null}
            ></div>
          {:else if chatVisible && !chatOverlaysContent}
            <SidebarResizeHandle
              width={chatWidth}
              minWidth={minChatWidth}
              maxWidth={maxChatWidth}
              defaultWidth={defaultChatWidth}
              edge={chatPreferences.side === 'left' ? 'right' : 'left'}
              label={t('nav.aiChat')}
              title={t('aria.sidebarResizeHint')}
              testId="agent-chat-resize"
              onresize={(width) => resizingChatWidth = width}
              onresizeend={(width) => {
                updateChatPreferences({ width });
                resizingChatWidth = null;
              }}
            />
          {/if}
        {:else if chatPanelState.error}
          <StateDisplay
            type="error"
            size="sm"
            title={t('aiChat.loadFailed')}
          >
            {#snippet action()}
              <Button onclick={() => lazyComponents.retry('chat-panel')}>{t('common.retry')}</Button>
              <Button variant="ghost" onclick={closeChatPanel}>{t('aiChat.close')}</Button>
            {/snippet}
          </StateDisplay>
        {:else}
          <div class="flex h-full items-center justify-center">
            <Spinner size="sm" />
          </div>
        {/if}
      </div>
    {/if}
  </div>

</div>

<MainAppOverlays
  {lazyComponents}
  bind:showCommandPalette
  bind:showCreateModal
  {createModalInitialType}
  {createModalWorkspaceId}
  {createModalParentContext}
  {createModalSkipNavigate}
  onclosecreate={closeCreateModal}
  onclosecommand={closeCommandPalette}
/>

<style>
  .chat-dock {
    position: relative;
    flex: 0 0 var(--chat-dock-width);
    min-width: 0;
    min-height: 0;
    background: var(--ds-surface-raised);
    border-left: 1px solid var(--ds-border);
  }

  .chat-dock.dock-left {
    order: -1;
    border-left: 0;
    border-right: 1px solid var(--ds-border);
  }

  .chat-dock:dir(rtl) {
    order: -1;
  }

  .chat-dock.dock-left:dir(rtl) {
    order: 0;
  }

  .chat-dock.chat-overlay {
    position: absolute;
    /* Above workspace navigation, below the shared modal backdrop. */
    z-index: 49;
    inset: 0 0 0 auto;
    width: min(100%, 27rem);
    box-shadow: var(--ds-shadow-overlay);
  }

  .chat-dock.chat-overlay.dock-left:not(.floating) {
    inset: 0 auto 0 0;
  }

  .chat-dock.floating {
    --floating-width: min(var(--chat-float-width, 27rem), calc(100% - 1.5rem));
    --floating-height: min(var(--chat-float-height, 38rem), calc(100% - 1.5rem));
    position: absolute;
    z-index: 49;
    inset: auto clamp(0px, var(--chat-float-right, 0.75rem), calc(100% - var(--floating-width)))
      clamp(0px, var(--chat-float-bottom, 0.75rem), calc(100% - var(--floating-height))) auto;
    width: var(--floating-width);
    height: var(--floating-height);
    border: 1px solid var(--ds-border);
    border-radius: 0.75rem;
    overflow: hidden;
    box-shadow: var(--ds-shadow-overlay);
  }

  .floating-chat-resize {
    position: absolute;
    inset: 0 auto auto 0;
    z-index: 10;
    width: 1rem;
    height: 1rem;
    cursor: nwse-resize;
    touch-action: none;
    border-top: 2px solid var(--ds-border-bold);
    border-left: 2px solid var(--ds-border-bold);
    border-top-left-radius: 0.75rem;
  }

  :global(html) {
    --nav-bg-color: var(--ds-surface-raised);
    --nav-text-color: var(--ds-text);
  }

  :global(.mobile-workspace-nav-trigger),
  .mobile-workspace-nav-backdrop {
    display: none;
  }

  @media (max-width: 767px) {
    .authenticated-content {
      margin-left: 4rem !important;
      min-width: 0;
    }

    .has-mobile-context-nav .authenticated-body {
      padding-top: 3.5rem;
    }

    .workspace-context-nav {
      position: fixed;
      z-index: 45;
      top: 3rem;
      bottom: 0;
      left: 4rem;
      transform: translateX(-100%);
      transition: transform var(--duration-normal, 200ms) var(--ease-smooth, ease);
    }

    .workspace-context-nav.mobile-open {
      transform: translateX(0);
    }

    :global(.mobile-workspace-nav-trigger) {
      display: inline-flex;
      position: fixed;
      z-index: 46;
      top: 3.75rem;
      left: 4.75rem;
    }

    .mobile-workspace-nav-backdrop {
      display: block;
      position: fixed;
      z-index: 30;
      inset: 3rem 0 0 4rem;
      border: 0;
      background: color-mix(in srgb, var(--ds-blanket, #091e42) 54%, transparent);
    }
  }

  :global(.themed-nav) {
    background-color: var(--nav-bg-color);
    color: var(--nav-text-color);
  }

  :global(.themed-nav *) {
    color: inherit;
  }

  :global(.themed-nav a),
  :global(.themed-nav button) {
    color: var(--nav-text-color);
  }

  :global(.themed-nav .nav-button) {
    color: var(--nav-text-color);
    position: relative;
    transition:
      background-color var(--duration-normal, 200ms) var(--ease-smooth, ease),
      box-shadow var(--duration-normal, 200ms) var(--ease-smooth, ease);
  }

  :global(.themed-nav .nav-button:hover) {
    background-color: var(--ds-background-neutral-hovered);
  }

  :global(.themed-nav .nav-button.nav-button-accent) {
    color: var(--ds-text-link);
    background-color: color-mix(in srgb, var(--ds-interactive-subtle) 72%, transparent);
  }

  :global(.themed-nav .nav-button.nav-button-accent:hover),
  :global(.themed-nav .nav-button.nav-button-accent.nav-button-selected) {
    color: var(--ds-text-link-hovered);
    background-color: var(--ds-interactive-subtle);
  }

  :global(.themed-nav .nav-shortcut) {
    display: inline-flex;
    flex-shrink: 0;
    align-items: center;
    gap: 0.1875rem;
  }

  :global(.themed-nav .nav-shortcut-key) {
    display: inline-flex;
    min-width: 1.5rem;
    height: 1.5rem;
    padding-inline: 0.3125rem;
    align-items: center;
    justify-content: center;
    border: 1px solid var(--ds-border);
    border-radius: 0.25rem;
    color: var(--ds-text-subtle);
    background: color-mix(in srgb, var(--ds-surface) 65%, transparent);
    box-shadow: 0 1px 0 var(--ds-border-bold);
    font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
    font-weight: 600;
    font-size: 0.6875rem;
    line-height: 1rem;
    text-align: center;
  }

  :global(.themed-nav .nav-button:focus-visible) {
    outline: 2px solid var(--ds-border-focused);
    outline-offset: 2px;
  }

  :global(.themed-nav .bg-primary) {
    color: var(--ds-text-inverse) !important;
    background-color: var(--ds-interactive) !important;
    transition:
      background-color var(--duration-normal, 200ms) var(--ease-smooth, ease),
      transform var(--duration-fast, 100ms) var(--ease-spring, cubic-bezier(0.34, 1.56, 0.64, 1)),
      box-shadow var(--duration-normal, 200ms) var(--ease-smooth, ease);
  }

  :global(.themed-nav .bg-primary:hover) {
    background-color: var(--ds-interactive-hovered) !important;
    transform: scale(1.05);
    box-shadow: var(--ds-glow-primary);
  }

  :global(.themed-nav .bg-primary:active) {
    transform: scale(0.95);
  }

  @media (prefers-reduced-motion: reduce) {
    :global(.themed-nav .nav-button),
    :global(.themed-nav .bg-primary) {
      transition: none;
    }

    :global(.themed-nav .bg-primary:hover),
    :global(.themed-nav .bg-primary:active) {
      transform: none;
    }
  }

  .terminal-resize-handle {
    position: relative;
    z-index: 10;
  }

  .terminal-resize-handle::before {
    content: '';
    position: absolute;
    top: 0;
    bottom: 0;
    left: -3px;
    right: -3px;
  }
</style>
