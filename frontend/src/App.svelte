<script>
  import { onMount, untrack } from 'svelte';
  import { currentRoute, initRouter, isMobileRoute, navigate } from './lib/router.js';
  import { authStore } from './lib/stores/auth.svelte.js';
  import { portalAuthStore } from './lib/stores/portalAuth.svelte.js';
  import { moduleSettings } from './lib/stores/moduleSettings.js';
  import { setup, themes } from './lib/api/admin.js';
  import { themeStore } from './lib/stores/theme.svelte.js';
  import { brandStore } from './lib/stores/brand.svelte.js';
  import { i18n, SUPPORTED_LOCALES, t } from './lib/stores/i18n.svelte.js';
  import { safeLoginReturnPath } from './lib/utils/loginReturnPath.js';
  import { consumeOAuthReturnURL } from './lib/utils/oauthReturn.js';
  import { getStartupCopy } from './lib/utils/startupCopy.js';
  import { toMobileUrl } from './lib/mobile/mobileUrls.js';
  import {
    loadAuthenticatedShellUI,
    resetAuthenticatedShellUILoad,
  } from './lib/services/authenticatedShellUI.js';
  import { installAppShellHandlers } from './lib/services/appShellHandlers.js';
  import BrandedLoader from './lib/components/BrandedLoader.svelte';
  import Button from './lib/components/Button.svelte';
  import LazyRootDialog from './lib/components/LazyRootDialog.svelte';
  import LazyRootView from './lib/components/LazyRootView.svelte';
  import { activateVirtualAudience } from './lib/virtualization/scrollRestoration';

  // Root surfaces are intentionally loaded only after startup has resolved the
  // route/auth boundary. Keep these as direct import() calls so Vite can split
  // public, login/setup, mobile, print, and desktop code into separate chunks.
  const ROOT_VIEW_LOADERS = {
    login: () => import('./lib/dialogs/LoginDialog.svelte'),
    welcome: () => import('./lib/pages/WelcomeAssistant.svelte'),
    portal: () => import('./lib/customer/CustomerPortal.svelte'),
    publicForm: () => import('./lib/features/forms/PublicFormPage.svelte'),
    setPassword: () => import('./lib/pages/SetPassword.svelte'),
    desktop: () => import('./lib/pages/MainApp.svelte'),
    enrollment: () => import('./lib/pages/Security.svelte'),
    mobile: () => import('./lib/mobile/MobileShell.svelte'),
    publicBoard: () => import('./lib/pages/PublicBoard.svelte'),
    pagePrint: () => import('./lib/features/pages/PagePrintView.svelte'),
    timeReportPrint: () => import('./lib/features/time/TimeReportPrintView.svelte'),
    testRunSummaryPrint: () => import('./lib/features/testing/TestRunSummaryPrintView.svelte'),
  };

  let showLoginDialog = $state(false);
  let setupCompleted = $state(false);
  let setupLoading = $state(true);
  let appInitialized = $state(false);
  let showWelcomeAssistant = $state(false);
  let setupContinuation = $state(false);
  let setupResumeStep = $state(1);
  let setupWizardState = $state(null);
  let setupWizardCheckedFor = null;
  let startupError = $state('');
  let startupSlow = $state(false);
  let i18nReady = $state(false);
  let authenticatedShellUIReady = $state(false);
  let authenticatedShellUILoading = $state(false);
  let authenticatedShellUIError = $state(false);
  let authenticatedShellUIAudience = $state(null);
  let authenticatedShellUILoadGeneration = 0;
  let startupAttempt = 0;
  let themeAudience = null;
  let themeLoadGeneration = 0;
  const enrollmentRequired = $derived(
    $authStore.isAuthenticated && $authStore.session?.enrollment_required === true
  );

  const BOOTSTRAP_TIMEOUT_MS = 10_000;
  const SLOW_START_MS = 4_000;

  async function withBootstrapDeadline(promise) {
    let timeout;
    const deadline = new Promise((_, reject) => {
      timeout = window.setTimeout(() => {
        reject(
          Object.assign(new Error('The server took too long to respond.'), {
            code: 'REQUEST_TIMEOUT',
          })
        );
      }, BOOTSTRAP_TIMEOUT_MS);
    });
    try {
      return await Promise.race([promise, deadline]);
    } finally {
      window.clearTimeout(timeout);
    }
  }

  onMount(() => {
    // Wire the API, service-worker and cross-tab side effects here rather than
    // in main.js so store, API and router edits stay hot updates.
    installAppShellHandlers();
    initRouter();
    themeStore.init();
    void initializeApp();
  });

  async function initializeApp() {
    const attempt = ++startupAttempt;
    setupLoading = true;
    appInitialized = false;
    startupError = '';
    startupSlow = false;
    showLoginDialog = false;

    const slowTimer = window.setTimeout(() => {
      if (attempt === startupAttempt) startupSlow = true;
    }, SLOW_START_MS);

    try {
      // Load locale, branding, and setup together. Apply startup copy and the
      // title even if the setup request is still pending or has failed.
      const [, setupComplete] = await Promise.all([
        Promise.all([
          withBootstrapDeadline(i18n.init()),
          brandStore.load({ timeout: BOOTSTRAP_TIMEOUT_MS }),
        ]).then(() => {
          if (attempt !== startupAttempt) return;
          i18nReady = true;
          if (typeof document !== 'undefined') {
            document.title = brandStore.siteTitle;
          }
        }),
        checkSetupStatus(),
      ]);
      if (attempt !== startupAttempt) return;

      setupCompleted = setupComplete;
      if (!setupCompleted) {
        showWelcomeAssistant = true;
      }

      // Only initialize auth if setup is completed. A transport error is not a
      // logout: authStore returns it so the startup UI can offer a retry.
      if (setupCompleted) {
        const authResult = await authStore.init({ timeout: BOOTSTRAP_TIMEOUT_MS });
        if (authResult?.status === 'error') throw authResult.error;
      }
      if (attempt !== startupAttempt) return;

      setupLoading = false;

      // The shell is ready once setup and session state are known. MainApp and
      // MobileShell own their subsequent data loading.
      appInitialized = true;
      if (!setupCompleted) {
        moduleSettings.ensureLoaded();
      } else if ($authStore.isAuthenticated) {
        void checkSetupWizardState();
        // An OAuth callback just landed here: send the user back to the
        // page that started the flow (replaces the callback redirect entry).
        const oauthReturn = consumeOAuthReturnURL(window.location.search);
        if (oauthReturn) {
          navigate(oauthReturn, { replace: true });
        }
        // Phone viewport landing on the desktop root → mobile surface. Runs here
        // for SSO returns, reload logins, and existing sessions too.
        maybeRedirectToMobile();
      }
    } catch (error) {
      if (attempt !== startupAttempt) return;
      console.error('Failed to initialize Windshift:', error);
      setupLoading = false;
      appInitialized = false;
      startupError =
        error?.code === 'REQUEST_TIMEOUT' ? 'errors.TIMEOUT' : 'errors.NETWORK_ERROR';
    } finally {
      window.clearTimeout(slowTimer);
    }
  }

  async function prepareAuthenticatedShellUI(userId, { force = false } = {}) {
    const audience = `user:${userId ?? 'authenticated'}`;
    if (
      !force &&
      authenticatedShellUIAudience === audience &&
      (authenticatedShellUIReady || authenticatedShellUILoading || authenticatedShellUIError)
    ) {
      return;
    }

    const generation = ++authenticatedShellUILoadGeneration;
    authenticatedShellUIAudience = audience;
    authenticatedShellUIReady = false;
    authenticatedShellUILoading = true;
    authenticatedShellUIError = false;
    // Bound the shell deadline: a stalled request must not leave the desktop
    // shell on an infinite spinner.
    const hydrated = await loadAuthenticatedShellUI(userId, {
      force,
      timeout: BOOTSTRAP_TIMEOUT_MS,
    });

    if (generation !== authenticatedShellUILoadGeneration) return;
    if (!$authStore.isAuthenticated || authStore.currentUser?.id !== userId) return;

    authenticatedShellUILoading = false;
    if (hydrated) {
      authenticatedShellUIReady = true;
    } else {
      // Keep the desktop shell unmounted and offer an in-place retry instead of
      // silently mounting degraded navigation.
      authenticatedShellUIError = true;
    }
  }

  function retryAuthenticatedShellUI() {
    void prepareAuthenticatedShellUI(authStore.currentUser?.id, { force: true });
  }

  // Show login dialog when setup is completed but user is not authenticated and app is initialized
  // But NOT for portal routes (they are public)
  const shouldShowLoginDialog = $derived(
    setupCompleted &&
      !$authStore.isAuthenticated &&
      !$authStore.loading &&
      appInitialized &&
      $currentRoute.view !== 'portal' &&
      $currentRoute.view !== 'public-form' &&
      $currentRoute.view !== 'set-password' &&
      $currentRoute.view !== 'public-board'
  );

  $effect(() => {
    if (shouldShowLoginDialog) {
      showLoginDialog = true;
    }
  });

  // Handle authentication state changes
  $effect(() => {
    activateVirtualAudience($authStore.isAuthenticated ? `user:${$authStore.user?.id}` : 'public');
  });

  $effect(() => {
    if ($authStore.isAuthenticated && setupCompleted && !enrollmentRequired) {
      // Auth can publish before the dialog's async submit finishes and unmount it.
      untrack(() => { if (showLoginDialog) handleLoginSuccess(); });
      showLoginDialog = false;
      appInitialized = true;
      void prepareAuthenticatedShellUI(authStore.currentUser?.id);
      void checkSetupWizardState();
    } else if (
      authenticatedShellUIAudience !== null ||
      authenticatedShellUIReady ||
      authenticatedShellUILoading ||
      authenticatedShellUIError
    ) {
      authenticatedShellUILoadGeneration += 1;
      authenticatedShellUIAudience = null;
      authenticatedShellUIReady = false;
      authenticatedShellUILoading = false;
      authenticatedShellUIError = false;
      resetAuthenticatedShellUILoad();
    }
  });

  function handleLoginSuccess() {
    showLoginDialog = false;
    const returnTo = safeLoginReturnPath(window.location.search);
    if (returnTo) navigate(returnTo);
    else maybeRedirectToMobile();
    void checkSetupWizardState();
  }

  async function checkSetupWizardState() {
    if (!setupCompleted || !$authStore.isAuthenticated || enrollmentRequired) return;
    const userId = $authStore.currentUser?.id ?? null;
    if (userId == null || setupWizardCheckedFor === userId) return;
    setupWizardCheckedFor = userId;
    try {
      const state = await setup.getWizardState();
      if (state?.pending) {
        setupContinuation = true;
        setupWizardState = state;
        setupResumeStep = state.step === 'workspace' ? 5 : 4;
        showWelcomeAssistant = true;
      }
    } catch {
      // Non-admin users and upgraded instances without the check endpoint
      // must not see the continuation assistant.
    }
  }

  // Theme loading follows the authenticated audience rather than only the
  // initial bootstrap. This covers interactive login/logout without delaying
  // shell rendering or requiring a page reload to pick up the active theme.
  $effect(() => {
    if (!appInitialized) return;
    if (enrollmentRequired) return;

    const nextAudience = $authStore.isAuthenticated
      ? `user:${$authStore.currentUser?.id ?? 'authenticated'}`
      : 'public';
    if (nextAudience === themeAudience) return;

    themeAudience = nextAudience;
    const generation = ++themeLoadGeneration;
    void loadAndApplyTheme($authStore.isAuthenticated, generation);
  });

  // Sync i18n locale with user's saved language preference
  $effect(() => {
    if ($authStore.isAuthenticated && authStore.currentUser?.language) {
      const userLang = authStore.currentUser.language;
      if (SUPPORTED_LOCALES.some(l => l.code === userLang) && i18n.locale !== userLang) {
        i18n.setLocale(userLang);
      }
    }
  });

  // Sync i18n locale with the authenticated portal customer's saved language.
  // Detection seeds the value on first contact; once set, this keeps the portal
  // UI in the customer's language across devices.
  $effect(() => {
    const customerLang = $portalAuthStore.customer?.language;
    if ($portalAuthStore.isAuthenticated && !$portalAuthStore.isInternal && customerLang) {
      if (SUPPORTED_LOCALES.some(l => l.code === customerLang) && i18n.locale !== customerLang) {
        i18n.setLocale(customerLang);
      }
    }
  });

  // Update document direction when locale changes (for RTL support)
  $effect(() => {
    if (typeof document !== 'undefined') {
      document.documentElement.dir = i18n.direction;
      document.documentElement.lang = i18n.locale;
    }
  });

  // Lock <html>/<body> to the visible viewport while the mobile PWA shell is
  // active, so the page can't scroll or rubber-band behind the notch / dynamic
  // browser chrome. Driven by route (the same signal that selects MobileShell)
  // rather than a viewport media query, so it also covers iPads/tablets whose
  // width exceeds the phone breakpoint but still render the mobile surface.
  // app.css scopes the lock to html.mobile-shell-active.
  $effect(() => {
    if (typeof document === 'undefined') return;
    document.documentElement.classList.toggle(
      'mobile-shell-active',
      isMobileRoute($currentRoute.view)
    );
  });

  // After an interactive login on a phone-sized viewport, send the user to the
  // mobile surface — unless they've opted into the desktop site, or they logged
  // in on a deep link (only redirect from the default landing page). Installed
  // PWAs already open at /m via the manifest start_url, so this only affects
  // plain browsers.
  function maybeRedirectToMobile() {
    if (enrollmentRequired) return;
    try {
      if (localStorage.getItem('windshift-prefer-desktop') === 'true') return;
    } catch {
      // localStorage unavailable — fall through and use the viewport check.
    }
    const onLanding = $currentRoute.view === 'homepage' || $currentRoute.path === '/';
    if (onLanding && window.matchMedia?.('(max-width: 768px)').matches) {
      navigate('/m');
    }
  }

  // WI-1322: a phone following a deep link (AI-chat link, push notification,
  // shared URL) must not land on the desktop shell. Whenever the route
  // resolves to a desktop view that has a mobile equivalent, and the viewport
  // is a phone and the user hasn't opted into desktop, redirect to /m. URLs
  // without a mobile equivalent (settings, boards, …) stay on the desktop
  // surface — those only exist there today. Public/auth/print surfaces are
  // never redirected.
  const MOBILE_REDIRECT_SKIP_VIEWS = new Set([
    '404',
    'portal',
    'public-form',
    'public-board',
    'set-password',
    'page-print',
    'time-report-print',
    'test-run-summary-print',
    'oauth-authorize',
    'cli-authorize',
    'zammad-resolve',
  ]);
  $effect(() => {
    if (enrollmentRequired) return;
    const route = $currentRoute;
    if (!route.view || isMobileRoute(route.view)) return;
    if (MOBILE_REDIRECT_SKIP_VIEWS.has(route.view)) return;
    try {
      if (localStorage.getItem('windshift-prefer-desktop') === 'true') return;
    } catch {
      // localStorage unavailable — fall through to the viewport check.
    }
    if (!window.matchMedia?.('(max-width: 768px)').matches) return;
    const target = toMobileUrl(route.path + window.location.search);
    if (target !== route.path + window.location.search) {
      navigate(target, { replace: true });
    }
  });

  async function checkSetupStatus() {
    // Always ask the backend. setup_completed is cheap to fetch and the
    // /setup/status rate-limit burst comfortably covers normal reloads. We
    // deliberately do NOT cache the result client-side: a cached "completed"
    // flag survives backend/DB swaps under the same origin (e.g. dev worktrees
    // behind the vite proxy), making a fresh, unconfigured instance look
    // already set up and silently skipping the setup wizard.
    const status = await setup.getStatus({ timeout: BOOTSTRAP_TIMEOUT_MS });
    return status.setup_completed;
  }

  async function loadAndApplyTheme(isAuthenticated, generation) {
    const defaultTheme = {
      nav_background_color_light: '#ffffff',
      nav_text_color_light: '#374151',
      nav_background_color_dark: '#1f2937',
      nav_text_color_dark: '#f3f4f6'
    };

    // Public pages have no authenticated theme to load. Applying defaults
    // locally avoids a guaranteed 401 request on portals, public forms, and
    // the login shell.
    if (!isAuthenticated) {
      if (generation !== themeLoadGeneration) return;
      themeStore.setActiveTheme(defaultTheme);
      applyNavColors(defaultTheme);
      return;
    }

    try {
      const activeTheme = await themes.getActive({ timeout: BOOTSTRAP_TIMEOUT_MS });
      if (generation !== themeLoadGeneration) return;
      // Store the active theme in the theme store
      themeStore.setActiveTheme(activeTheme);
      applyNavColors(activeTheme);
    } catch (error) {
      if (generation !== themeLoadGeneration) return;
      // 401 is expected when not logged in - don't spam console
      if (error.status !== 401) {
        console.error('Failed to load active theme:', error);
      }
      // Apply default theme if loading fails
      themeStore.setActiveTheme(defaultTheme);
      applyNavColors(defaultTheme);
    }
  }

  function applyNavColors(theme) {
    if (!theme) return;

    const root = document.documentElement;
    const isDark = themeStore.resolvedTheme === 'dark';

    root.style.setProperty(
      '--nav-bg-color',
      isDark ? theme.nav_background_color_dark : theme.nav_background_color_light
    );
    root.style.setProperty(
      '--nav-text-color',
      isDark ? theme.nav_text_color_dark : theme.nav_text_color_light
    );
  }
</script>

<a class="skip-link" href="#app-main">
  {getStartupCopy('common.skipToMainContent', i18nReady, t)}
</a>
<div
  id="app-main"
  tabindex="-1"
  class="flex flex-col {isMobileRoute($currentRoute.view) ? 'h-dvh overflow-hidden' : 'min-h-screen'}"
  style="background-color: var(--ds-surface);"
>
  {#if startupError}
    <div class="min-h-screen flex items-center justify-center w-full px-6" data-testid="startup-error">
      <div class="text-center max-w-sm">
        <img src="windshift-3.svg" alt={brandStore.siteTitle} width="64" height="64" class="w-16 h-16 mx-auto mb-4 opacity-75" />
        <h1 class="text-xl font-semibold mb-2">
          {getStartupCopy('errors.failedToLoad', i18nReady, t)} {brandStore.siteTitle}
        </h1>
        <p class="text-ds-text-subtle mb-5">{getStartupCopy(startupError, i18nReady, t)}</p>
        <Button variant="primary" size="large" class="min-h-11" onclick={() => initializeApp()} dataTestid="startup-retry">
          {getStartupCopy('common.retry', i18nReady, t)}
        </Button>
      </div>
    </div>
  <!-- Show loading screen during initial setup/session checks -->
  {:else if setupLoading}
    <BrandedLoader
      label={getStartupCopy('common.loading', i18nReady, t)}
      detail={startupSlow ? getStartupCopy('common.loadingSlow', i18nReady, t) : ''}
    />
  {:else if enrollmentRequired && appInitialized}
    <div class="w-full p-6" data-testid="passkey-enrollment">
      <LazyRootView loader={ROOT_VIEW_LOADERS.enrollment} label="passkey enrollment" />
    </div>
  <!-- Public board route - no authentication required -->
  {:else if $currentRoute.view === 'public-board'}
    <LazyRootView
      loader={ROOT_VIEW_LOADERS.publicBoard}
      label="public board"
      componentProps={{ slug: $currentRoute.params.slug }}
    />
  <!-- Portal route - public, no authentication required -->
  {:else if $currentRoute.view === 'portal'}
    <LazyRootView loader={ROOT_VIEW_LOADERS.portal} label="portal" />
  <!-- Public form route - no authentication required -->
  {:else if $currentRoute.view === 'public-form'}
    <LazyRootView loader={ROOT_VIEW_LOADERS.publicForm} label="form" />
  <!-- Set password route - public with token -->
  {:else if $currentRoute.view === 'set-password'}
    <LazyRootView loader={ROOT_VIEW_LOADERS.setPassword} label="password setup" />
  <!-- Empty background during setup - WelcomeAssistant modal will show on top -->
  {:else if !setupCompleted && appInitialized}
    <div class="flex-1"></div>
  <!-- Chrome-free print/PDF view for a single page (authenticated, no app shell) -->
  {:else if $authStore.isAuthenticated && appInitialized && $currentRoute.view === 'page-print'}
    <LazyRootView
      loader={ROOT_VIEW_LOADERS.pagePrint}
      label="print view"
      componentProps={{
        workspaceId: Number($currentRoute.params.id),
        pageId: Number($currentRoute.params.pageId),
      }}
    />
  {:else if $authStore.isAuthenticated && appInitialized && $currentRoute.view === 'time-report-print'}
    <LazyRootView loader={ROOT_VIEW_LOADERS.timeReportPrint} label="time report print view" />
  {:else if $authStore.isAuthenticated && appInitialized && $currentRoute.view === 'test-run-summary-print'}
    <LazyRootView
      loader={ROOT_VIEW_LOADERS.testRunSummaryPrint}
      label="test run summary print view"
      componentProps={{
        workspaceId: Number($currentRoute.params.id),
        runId: Number($currentRoute.params.runId),
      }}
    />
  <!-- Mobile PWA surface (phone-focused shell, bypasses desktop MainApp chrome) -->
  {:else if $authStore.isAuthenticated && appInitialized && isMobileRoute($currentRoute.view)}
    <LazyRootView loader={ROOT_VIEW_LOADERS.mobile} label="mobile workspace" />
  <!-- Shell capability bootstrap failed: recover in place instead of spinning. -->
  {:else if $authStore.isAuthenticated && appInitialized && authenticatedShellUIError}
    <div
      class="min-h-screen flex items-center justify-center w-full px-6"
      data-testid="shell-bootstrap-error"
    >
      <div class="text-center max-w-sm">
        <h1 class="text-xl font-semibold mb-2">
          {getStartupCopy('errors.failedToLoad', i18nReady, t)}
        </h1>
        <p class="text-ds-text-subtle mb-5">
          {getStartupCopy('errors.NETWORK_ERROR', i18nReady, t)}
        </p>
        <Button
          variant="primary"
          size="large"
          class="min-h-11"
          onclick={retryAuthenticatedShellUI}
          dataTestid="shell-bootstrap-retry"
        >
          {getStartupCopy('common.retry', i18nReady, t)}
        </Button>
      </div>
    </div>
  <!-- Mount desktop navigation only after its permission/capability snapshot is stable. -->
  {:else if $authStore.isAuthenticated && appInitialized && !authenticatedShellUIReady}
    <BrandedLoader
      label={getStartupCopy('common.loading', i18nReady, t)}
      fullViewport={false}
    />
  <!-- Show main app when user is authenticated -->
  {:else if $authStore.isAuthenticated && appInitialized}
    <LazyRootView loader={ROOT_VIEW_LOADERS.desktop} label="workspace" />
  {:else}
    <!-- Show loading or login screen while waiting for auth -->
    <div class="flex-1 flex items-center justify-center">
      {#if $authStore.loading}
        <BrandedLoader
          label={getStartupCopy('common.loading', i18nReady, t)}
          fullViewport={false}
        />
      {:else if showLoginDialog}
        <!-- Login dialog will show, but we can show a minimal background -->
        <div class="text-center">
          <img src="windshift-3.svg" alt={brandStore.siteTitle} width="64" height="64" class="w-16 h-16 mx-auto mb-4 opacity-50" />
          <h1 class="text-2xl font-bold text-ds-text-subtlest mb-2">{brandStore.siteTitle}</h1>
          <p class="text-ds-text-subtle">{t('footer.platformName')}</p>
        </div>
      {/if}
    </div>
  {/if}
</div>

<!-- Setup and login dialogs are split too; public routes never fetch them. -->
{#if showWelcomeAssistant}
  <LazyRootDialog
    loader={ROOT_VIEW_LOADERS.welcome}
    label="setup assistant"
    bind:isOpen={showWelcomeAssistant}
    componentProps={{
      'onsetup-completed': () => moduleSettings.reload(),
      resumeStep: setupResumeStep,
      continuation: setupContinuation,
      initialWizardState: setupWizardState,
    }}
  />
{/if}

{#if showLoginDialog}
  <LazyRootDialog
    loader={ROOT_VIEW_LOADERS.login}
    label="sign in"
    bind:isOpen={showLoginDialog}
    componentProps={{ onsuccess: handleLoginSuccess }}
  />
{/if}

<style>
  .skip-link {
    position: fixed;
    top: 0.75rem;
    left: 0.75rem;
    z-index: 1000;
    padding: 0.625rem 0.875rem;
    border-radius: 0.375rem;
    background: var(--ds-surface-raised);
    color: var(--ds-text);
    box-shadow: 0 4px 12px rgb(0 0 0 / 20%);
    transform: translateY(-200%);
    transition: transform 120ms ease;
  }

  .skip-link:focus-visible {
    transform: translateY(0);
  }

  /* Global CSS custom properties for theming - uses design tokens */
  :global(html) {
    --nav-bg-color: var(--ds-surface-raised);
    --nav-text-color: var(--ds-text);
  }

  /* Themed navigation styles */
  :global(.themed-nav) {
    background-color: var(--nav-bg-color);
    color: var(--nav-text-color);
  }

  /* Ensure child elements inherit the theme colors */
  :global(.themed-nav *) {
    color: inherit;
  }

  /* Override any specific text colors for navigation elements */
  :global(.themed-nav a),
  :global(.themed-nav button) {
    color: var(--nav-text-color);
  }

  /* Theme-aware navigation button classes */
  :global(.themed-nav .nav-button) {
    color: var(--nav-text-color);
    transition: all 0.2s ease;
  }

  :global(.themed-nav .nav-button:hover) {
    background-color: var(--ds-background-neutral-hovered);
  }

  /* Exception: Primary buttons should keep their original colors and hover behavior */
  :global(.themed-nav .bg-primary) {
    color: var(--ds-text-inverse) !important;
    background-color: var(--ds-interactive) !important;
  }

  :global(.themed-nav .bg-primary:hover) {
    background-color: var(--ds-interactive-hovered) !important;
  }
</style>
