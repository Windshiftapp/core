<script>
  import { onMount, tick } from 'svelte';
  import { setup } from '../api/admin.js';
  import { scmProviders, workspaceSCM } from '../api/scm.js';
  import { workspaces } from '../api/workspaces.js';
  import User from '@lucide/svelte/icons/user';
  import Blocks from '@lucide/svelte/icons/blocks';
  import ClipboardList from '@lucide/svelte/icons/clipboard-list';
  import AlertCircle from '@lucide/svelte/icons/alert-circle';
  import Languages from '@lucide/svelte/icons/languages';
  import GitBranch from '@lucide/svelte/icons/git-branch';
  import Search from '@lucide/svelte/icons/search';
  import Check from '@lucide/svelte/icons/check';
  import ExternalLink from '@lucide/svelte/icons/external-link';
  import Modal from '../dialogs/Modal.svelte';
  import Button from '../components/Button.svelte';
  import Seagulls from '../components/Seagulls.svelte';
  import Checkbox from '../components/Checkbox.svelte';
  import { brandStore } from '../stores/brand.svelte.js';
  import Toggle from '../components/Toggle.svelte';
  import Progress from '../components/Progress.svelte';
  import { i18n, SUPPORTED_LOCALES, t } from '../stores/i18n.svelte.js';
  import { surfaceError } from '../stores/toasts.svelte.js';
  import TextField from '../components/TextField.svelte';
  import SelectField from '../components/SelectField.svelte';
  import Github from '@tabler/icons-svelte-runes/icons/brand-github';

  let {
    isOpen = $bindable(true),
    'onsetup-completed': onsetupCompleted = null,
    resumeStep = 1,
    continuation = false,
    initialWizardState = null,
  } = $props();

  const totalSteps = 5;
  const steps = $derived([
    { number: 1, key: 'language', label: t('setup.stepLanguage') },
    { number: 2, key: 'admin', label: t('setup.stepAdmin') },
    { number: 3, key: 'modules', label: t('setup.stepModules') },
    { number: 4, key: 'source', label: t('setup.stepSourceControl') },
    { number: 5, key: 'workspace', label: t('setup.stepWorkspace') },
  ]);

  let currentStep = $state(continuation ? Math.min(totalSteps, Math.max(4, resumeStep || 4)) : 1);
  let submitting = $state(false);
  let error = $state('');
  /** @type {Record<string, string>} */
  let fieldErrors = $state({});
  let selectedLanguage = $state(i18n.locale);
  const languageOptions = SUPPORTED_LOCALES.map(locale => ({
    value: locale.code,
    label: locale.name,
  }));

  /** @type {{email: string, username: string, first_name: string, last_name: string, password: string, confirmPassword: string}} */
  let adminUser = $state({
    email: '',
    username: 'admin',
    first_name: '',
    last_name: '',
    password: '',
    confirmPassword: '',
  });

  let moduleSettings = $state({
    test_management_enabled: true,
  });

  // Setup continuation state. Steps 4-5 run after the admin session exists.
  let setupCompletedLocally = $state(continuation);
  let wizardLoading = $state(continuation && !initialWizardState);
  let wizardStateLoaded = $state(!continuation || Boolean(initialWizardState));
  let githubProvider = $state(null);
  let githubOrganization = $state('');
  let githubBusy = $state(false);
  let githubError = $state('');
  let repositories = $state([]);
  let repositoriesLoading = $state(false);
  let repositoriesLoadingMore = $state(false);
  let repositoriesLoaded = $state(false);
  let repositoriesPage = $state(0);
  let repositoriesHasMore = $state(false);
  let repoSearch = $state('');
  let selectedRepoIds = $state([]);
  let useRepoForWorkspace = $state(true);
  /** @type {{name: string, key: string, description: string}} */
  let workspaceForm = $state({ name: '', key: '', description: '' });
  let createdWorkspaceId = $state(null);
  let workspaceBusy = $state(false);

  let keyboardDiv = $state(null);

  const filteredRepositories = $derived.by(() => {
    const query = repoSearch.trim().toLowerCase();
    if (!query) return repositories;
    return repositories.filter((repo) =>
      `${repo.full_name || ''} ${repo.name || ''}`.toLowerCase().includes(query)
    );
  });

  const selectedRepositories = $derived(
    repositories.filter((repo) => selectedRepoIds.includes(String(repo.id)))
  );

  const primaryRepo = $derived(selectedRepositories[0] || null);

  const unresolvedRepoIds = $derived(
    selectedRepoIds.filter((id) => !repositories.some((repo) => String(repo.id) === id))
  );

  onMount(() => {
    keyboardDiv?.focus();
    if (!continuation) return;
    if (initialWizardState) {
      applyWizardState(initialWizardState);
      if (githubProvider?.installed) void loadRepositories();
      return;
    }
    void loadWizardState();
  });

  function applyWizardState(state) {
    githubProvider = state?.github_provider || null;
    setupCompletedLocally = true;
    selectedRepoIds = Array.isArray(state?.repository_ids) ? state.repository_ids : [];
    const canResumeWorkspace =
      state?.step === 'workspace' && state.repository_ids_set !== false;
    currentStep = canResumeWorkspace ? 5 : 4;
    wizardStateLoaded = true;
  }

  async function loadWizardState() {
    wizardLoading = true;
    githubError = '';
    try {
      const state = await setup.getWizardState();
      applyWizardState(state);
      if (githubProvider?.installed) {
        await loadRepositories();
      }
    } catch (err) {
      console.error('Failed to load setup assistant state:', err);
      githubError = t('setup.githubStateLoadFailed');
      wizardStateLoaded = false;
    } finally {
      wizardLoading = false;
    }
  }

  async function fetchRepositoryPage(page, perPage = 100) {
    const result = await scmProviders.getProviderRepositories(githubProvider.id, {
      page,
      per_page: perPage,
    });
    return result?.repositories || [];
  }

  async function loadRepositories() {
    if (!githubProvider?.id) return;
    repositoriesLoading = true;
    githubError = '';
    try {
      const perPage = 100;
      const pageRepositories = await fetchRepositoryPage(1, perPage);
      repositories = pageRepositories;
      repositoriesPage = 1;
      repositoriesHasMore = pageRepositories.length === perPage;

      // A resumed workspace step may reference repositories beyond page one.
      // Resolve saved IDs before allowing Finish, but keep the walk bounded.
      let page = 1;
      while (
        selectedRepoIds.some((id) => !repositories.some((repo) => String(repo.id) === id)) &&
        repositoriesHasMore &&
        page < 100
      ) {
        page += 1;
        const nextRepositories = await fetchRepositoryPage(page, perPage);
        repositories = [...repositories, ...nextRepositories];
        repositoriesPage = page;
        repositoriesHasMore = nextRepositories.length === perPage;
      }

      repositoriesLoaded = true;
      if (repositories.length > 0 && !workspaceForm.name) {
        applyPrimaryRepo(true);
      }
    } catch (err) {
      console.error('Failed to load repositories:', err);
      githubError = err?.message || t('setup.githubRepositoriesLoadFailed');
      repositoriesLoaded = false;
    } finally {
      repositoriesLoading = false;
    }
  }

  async function loadMoreRepositories() {
    if (!githubProvider?.id || !repositoriesHasMore || repositoriesLoadingMore) return;
    repositoriesLoadingMore = true;
    githubError = '';
    try {
      const nextPage = repositoriesPage + 1;
      const pageRepositories = await fetchRepositoryPage(nextPage);
      const seen = new Set(repositories.map((repo) => String(repo.id)));
      repositories = [
        ...repositories,
        ...pageRepositories.filter((repo) => !seen.has(String(repo.id))),
      ];
      repositoriesPage = nextPage;
      repositoriesHasMore = pageRepositories.length === 100;
      repositoriesLoaded = true;
      if (!workspaceForm.name) applyPrimaryRepo(true);
    } catch (err) {
      console.error('Failed to load more repositories:', err);
      githubError = err?.message || t('setup.githubRepositoriesLoadFailed');
    } finally {
      repositoriesLoadingMore = false;
    }
  }

  function changeRepositorySelection() {
    selectedRepoIds = selectedRepoIds.filter((id) =>
      repositories.some((repo) => String(repo.id) === id)
    );
    githubError = '';
    currentStep = 4;
    void setup.updateWizardState('source_control', [...selectedRepoIds]).catch(() => {});
  }

  function handleKeyDown(event) {
    const target = event.target;
    const isTyping =
      target?.tagName === 'INPUT' ||
      target?.tagName === 'TEXTAREA' ||
      target?.isContentEditable === true;
    const isInteractive = Boolean(
      target?.closest?.(
        'button, a, input, textarea, select, [role="button"], [role="link"], [contenteditable="true"]'
      )
    );

    if (event.key === 'Enter') {
      // Let focused buttons and links handle their own activation. The
      // shortcut is for the wizard background only.
      if (isTyping || isInteractive || event.defaultPrevented) return;
      if (submitting || githubBusy || workspaceBusy) return;
      event.preventDefault();
      if (currentStep < totalSteps) handleNext();
      else if (currentStep === totalSteps) finishSetup();
    } else if (event.key === 'Escape') {
      event.preventDefault();
      previousStep();
    }
  }

  function canGoBack() {
    if (currentStep <= 1) return false;
    if (currentStep <= 3 && setupCompletedLocally) return false;
    return true;
  }

  function nextStep() {
    if (currentStep < totalSteps) currentStep++;
  }

  function previousStep() {
    if (!canGoBack()) return;
    if (currentStep === 5 && setupCompletedLocally) {
      void setup.updateWizardState('source_control', [...selectedRepoIds]).catch(() => {});
    }
    currentStep--;
    error = '';
    githubError = '';
  }

  function validateCurrentStep() {
    error = '';
    fieldErrors = {};

    if (currentStep === 2) {
      /** @type {Record<string, string>} */
      const nextErrors = {};
      if (!adminUser.first_name?.trim()) nextErrors.first_name = t('setup.requiredField');
      if (!adminUser.last_name?.trim()) nextErrors.last_name = t('setup.requiredField');
      if (!adminUser.email?.trim()) nextErrors.email = t('setup.requiredField');
      else if (!adminUser.email.includes('@')) nextErrors.email = t('setup.invalidEmail');
      if (!adminUser.username?.trim()) nextErrors.username = t('setup.requiredField');
      if (!adminUser.password) nextErrors.password = t('setup.requiredField');
      if (!adminUser.confirmPassword) nextErrors.confirmPassword = t('setup.requiredField');
      else if (adminUser.password !== adminUser.confirmPassword) {
        nextErrors.confirmPassword = t('setup.passwordsMustMatch');
      }
      fieldErrors = nextErrors;
      if (Object.keys(nextErrors).length > 0) {
        error = t('setup.fillAllRequired');
        return false;
      }
    }

    if (currentStep === 5) {
      if (!workspaceForm.name?.trim()) {
        fieldErrors = { name: t('setup.requiredField') };
        error = t('setup.workspaceNameRequired');
        return false;
      }
      if (!workspaceForm.key?.trim()) {
        fieldErrors = { key: t('setup.requiredField') };
        error = t('setup.workspaceKeyRequired');
        return false;
      }
      if (workspaceForm.key.length < 2 || workspaceForm.key.length > 10) {
        fieldErrors = { key: t('setup.workspaceKeyInvalid') };
        error = t('setup.workspaceKeyInvalid');
        return false;
      }
    }

    return true;
  }

  function handleNext() {
    if (!validateCurrentStep()) return;
    if (currentStep === 3 && !setupCompletedLocally) {
      void completeInitialSetup();
      return;
    }
    if (currentStep === 4) {
      void advanceToWorkspace();
      return;
    }
    nextStep();
  }

  async function handleLanguageChange(localeCode) {
    selectedLanguage = localeCode;
    await i18n.setLocale(localeCode);
  }

  async function completeInitialSetup(continueWizard = true) {
    submitting = true;
    error = '';
    try {
      const result = await setup.complete({
        admin_user: {
          email: adminUser.email,
          username: adminUser.username,
          first_name: adminUser.first_name,
          last_name: adminUser.last_name,
          language: selectedLanguage,
          password: adminUser.password,
        },
        module_settings: moduleSettings,
        continue_wizard: continueWizard,
      });
      try {
        onsetupCompleted?.(result);
      } catch (callbackError) {
        console.error('Error calling setup-completed callback:', callbackError);
      }
      if (!continueWizard) {
        isOpen = false;
        window.location.reload();
        return;
      }
      setupCompletedLocally = true;
      currentStep = 4;
    } catch (err) {
      console.error('Setup error:', err);
      error = err?.message || t('setup.setupError');
    } finally {
      submitting = false;
    }
  }

  async function createGitHubApp() {
    githubBusy = true;
    githubError = '';
    try {
      const result = await scmProviders.startGitHubAppManifest({
        organization: githubOrganization.trim(),
        flow: 'setup',
      });
      const form = document.createElement('form');
      form.method = 'POST';
      form.action = result.action_url;
      form.style.display = 'none';
      const input = document.createElement('input');
      input.type = 'hidden';
      input.name = 'manifest';
      input.value = JSON.stringify(result.manifest);
      form.appendChild(input);
      document.body.appendChild(form);
      form.submit();
    } catch (err) {
      console.error('Failed to start GitHub App registration:', err);
      githubError = err?.message || t('setup.githubStartFailed');
      githubBusy = false;
    }
  }

  async function installGitHubApp() {
    if (!githubProvider?.id) return;
    githubBusy = true;
    githubError = '';
    try {
      const result = await scmProviders.startGitHubAppInstall(githubProvider.id, {
        flow: 'setup',
      });
      window.location.assign(result.install_url);
    } catch (err) {
      console.error('Failed to start GitHub App installation:', err);
      githubError = err?.message || t('setup.githubInstallFailed');
      githubBusy = false;
    }
  }

  function toggleRepository(repo) {
    const id = String(repo.id);
    if (selectedRepoIds.includes(id)) {
      selectedRepoIds = selectedRepoIds.filter((value) => value !== id);
    } else {
      selectedRepoIds = [...selectedRepoIds, id];
    }
    applyPrimaryRepo(true);
  }

  function applyPrimaryRepo(force = false) {
    if (!useRepoForWorkspace && !force) return;
    const repo = primaryRepo;
    if (!repo) return;
    const nextKey = deriveKey(repo.name || repo.full_name || '');
    workspaceForm = {
      name: repo.name || repo.full_name || '',
      key: nextKey,
      description: repo.description || '',
    };
  }

  function deriveKey(name) {
    let key = String(name).replace(/[^A-Za-z0-9]/g, '').toUpperCase().slice(0, 10);
    if (key.length < 2) key = (key + 'WS').slice(0, 2);
    return key;
  }

  async function advanceToWorkspace() {
    if (!wizardStateLoaded) {
      githubError = t('setup.githubStateLoadFailed');
      return;
    }
    if (selectedRepoIds.length > 0 && (!repositoriesLoaded || unresolvedRepoIds.length > 0)) {
      githubError = t('setup.githubRepositoriesUnresolved', {
        count: unresolvedRepoIds.length || selectedRepoIds.length,
      });
      return;
    }
    if (selectedRepositories.length > 0) applyPrimaryRepo();
    submitting = true;
    githubError = '';
    try {
      await setup.updateWizardState('workspace', [...selectedRepoIds]);
      currentStep = 5;
    } catch (err) {
      // The workspace step still works; the server will be advanced on finish.
      surfaceError(err, { context: 'advanceToWorkspace', silent: true });
    } finally {
      submitting = false;
    }
  }

  async function skipSourceControl() {
    if (selectedRepoIds) selectedRepoIds = [];
    await advanceToWorkspace();
  }

  async function finishSetup() {
    if (!validateCurrentStep()) return;
    if (!wizardStateLoaded) {
      error = t('setup.githubStateLoadFailed');
      return;
    }
    if (selectedRepoIds.length > 0 && (!repositoriesLoaded || unresolvedRepoIds.length > 0)) {
      error = t('setup.githubRepositoriesUnresolved', {
        count: unresolvedRepoIds.length || selectedRepoIds.length,
      });
      return;
    }
    workspaceBusy = true;
    error = '';

    try {
      if (!createdWorkspaceId) {
        const payload = {
          name: workspaceForm.name.trim(),
          key: workspaceForm.key.trim().toUpperCase(),
          description: workspaceForm.description || '',
          active: true,
        };
        const workspace = await workspaces.create(payload);
        createdWorkspaceId = workspace.id;
      }

      if (githubProvider?.id && selectedRepositories.length > 0) {
        await linkSelectedRepositories(createdWorkspaceId, githubProvider.id);
      }

      await setup.updateWizardState('done');
      isOpen = false;
      window.location.assign(`/workspaces/${createdWorkspaceId}`);
    } catch (err) {
      console.error('Failed to finish setup assistant:', err);
      error = err?.message || t('setup.workspaceCreateFailed');
      workspaceBusy = false;
    }
  }

  async function linkSelectedRepositories(workspaceId, providerId) {
    let connectionId = null;
    try {
      const connection = await workspaceSCM.createConnection(workspaceId, {
        scm_provider_id: providerId,
      });
      connectionId = connection.id;
    } catch (err) {
      // Retrying after a partial failure reuses the connection created on the
      // previous attempt instead of surfacing the unique-constraint conflict.
      const connections = await workspaceSCM.getConnections(workspaceId);
      const existing = (connections || []).find((conn) => conn.scm_provider_id === providerId);
      if (!existing) throw err;
      connectionId = existing.id;
    }

    for (const repo of selectedRepositories) {
      let linked = null;
      try {
        linked = await workspaceSCM.linkRepo(workspaceId, connectionId, {
          repository_external_id: String(repo.id),
          repository_name: repo.full_name || repo.name,
          repository_url: repo.url || repo.clone_url,
          default_branch: repo.default_branch || 'main',
        });
      } catch (err) {
        if (!String(err?.message || '').toLowerCase().includes('already')) {
          throw err;
        }
      }
      if (linked?.id) {
        try {
          await workspaceSCM.rotateWebhookSecret(linked.id);
        } catch (err) {
          // Webhooks are best-effort here: a manual GitHub App may not have the
          // Webhooks permission yet. The repository is still linked.
          surfaceError(err, { context: 'setup.enableWebhook', silent: true });
        }
      }
    }
  }

  async function skipWorkspace() {
    workspaceBusy = true;
    error = '';
    try {
      await setup.updateWizardState('done');
      isOpen = false;
      window.location.reload();
    } catch (err) {
      console.error('Failed to skip workspace step:', err);
      error = err?.message || t('setup.setupError');
      workspaceBusy = false;
    }
  }

  let progressPercentage = $derived(((currentStep - 1) / (totalSteps - 1)) * 100);

  $effect(() => {
    currentStep;
    if (keyboardDiv) {
      tick().then(() => keyboardDiv?.focus({ preventScroll: true }));
    }
  });
</script>

{#if isOpen}
  <div class="fixed inset-0 z-40 setup-hero overflow-hidden">
    <div class="setup-hero-dots"></div>
    <Seagulls />
  </div>
  <Modal bind:isOpen={isOpen} maxWidth="max-w-2xl" preventClose={true} noBackdrop={true} zIndexClass="z-50 !items-center !pt-0 setup-modal" dataTestid="setup-modal">
    <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
    <div bind:this={keyboardDiv} role="form" tabindex="0" onkeydown={handleKeyDown} class="outline-none">
      <div class="px-6 py-6 sm:py-8">
        <!-- Header -->
        <div class="text-center mb-6">
          <div class="flex justify-center mb-3">
            <img src="windshift-3.svg" alt={brandStore.siteTitle} class="w-14 h-14" />
          </div>
          <h1 class="text-2xl sm:text-3xl font-bold mb-2 text-ds-text" >{t('setup.welcomeTo', { appName: brandStore.siteTitle })}</h1>
          <p class="text-base sm:text-lg text-ds-text-subtle" >{t('setup.setupMessage')}</p>
        </div>

        <!-- Progress + step rail -->
        <div class="mb-6 rounded-lg border p-3 sm:p-4 bg-ds-surface-raised border-ds-border" >
          <div class="flex items-center justify-between mb-2">
            <span class="text-sm font-medium text-ds-text" >{t('setup.setupProgress')}</span>
            <span class="text-sm text-ds-text-subtle" >{t('setup.step')} {currentStep} {t('setup.of')} {totalSteps}</span>
          </div>
          <Progress value={progressPercentage} />
          <div class="hidden sm:flex items-start justify-between gap-1 mt-3">
            {#each steps as step (step.key)}
              <div class="flex-1 flex flex-col items-center text-center gap-1">
                <div
                  class="w-6 h-6 rounded-full flex items-center justify-center text-xs font-semibold border"
                  style={step.number < currentStep
                    ? 'background-color: var(--ds-interactive); border-color: var(--ds-interactive); color: white;'
                    : step.number === currentStep
                      ? 'background-color: var(--ds-surface-information); border-color: var(--ds-interactive); color: var(--ds-text-information);'
                      : 'background-color: var(--ds-surface); border-color: var(--ds-border); color: var(--ds-text-subtle);'}
                >
                  {#if step.number < currentStep}
                    <Check class="w-3.5 h-3.5" />
                  {:else}
                    {step.number}
                  {/if}
                </div>
                <span
                  class="text-[11px] leading-tight"
                  style={step.number === currentStep ? 'color: var(--ds-text); font-weight: 600;' : 'color: var(--ds-text-subtle);'}
                >{step.label}</span>
              </div>
            {/each}
          </div>
          <div class="sm:hidden text-xs mt-2 text-ds-text-subtle" >{steps[currentStep - 1]?.label}</div>
        </div>

        {#if error}
          <div data-testid="setup-validation-error" class="mb-5 p-3 rounded flex items-center gap-2 bg-ds-danger-subtle border border-ds-border-danger text-ds-text-danger" >
            <AlertCircle class="w-5 h-5 flex-shrink-0" />
            <span>{error}</span>
          </div>
        {/if}

        <!-- Step 1: Language -->
        {#if currentStep === 1}
          <div class="space-y-6">
            <div class="text-center">
              <div class="w-12 h-12 rounded-full flex items-center justify-center mx-auto mb-3 bg-ds-surface-information" >
                <Languages class="w-6 h-6 text-ds-icon-info"  />
              </div>
              <h2 class="text-xl font-semibold mb-2 text-ds-text" >{t('setup.chooseLanguage')}</h2>
              <p  class="text-ds-text-subtle">{t('setup.chooseLanguageDesc')}</p>
            </div>
            <div class="max-w-sm mx-auto">
              <SelectField
                label={t('setup.language')}
                id="setup-language"
                labelColor="default"
                options={languageOptions}
                onchange={handleLanguageChange}
                ariaLabel={t('setup.language')}
                bind:value={selectedLanguage}
              />
            </div>
          </div>
        {/if}

        <!-- Step 2: Admin account -->
        {#if currentStep === 2}
          <div class="space-y-5">
            <div class="text-center">
              <div class="w-12 h-12 rounded-full flex items-center justify-center mx-auto mb-3 bg-ds-surface-information" >
                <User class="w-6 h-6 text-ds-icon-info"  />
              </div>
              <h2 data-testid="setup-admin-heading" class="text-xl font-semibold mb-2 text-ds-text" >{t('setup.createAdminAccount')}</h2>
              <p  class="text-ds-text-subtle">{t('setup.adminAccountDesc', { appName: brandStore.siteTitle })}</p>
            </div>

            <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
              <TextField label={t('setup.firstName')} id="first_name" required labelColor="default" type="text" placeholder={t('setup.firstName')} size="small" autocomplete="given-name" bind:value={adminUser.first_name} error={fieldErrors.first_name} />
              <TextField label={t('setup.lastName')} id="last_name" required labelColor="default" type="text" placeholder={t('setup.lastName')} size="small" autocomplete="family-name" bind:value={adminUser.last_name} error={fieldErrors.last_name} />
            </div>
            <TextField label={t('setup.emailAddress')} id="email" required labelColor="default" type="email" placeholder={t('setup.emailAddress')} size="small" autocomplete="email" bind:value={adminUser.email} error={fieldErrors.email} />
            <TextField label={t('setup.username')} id="username" required labelColor="default" type="text" placeholder={t('setup.username')} size="small" autocomplete="username" bind:value={adminUser.username} error={fieldErrors.username} />
            <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
              <TextField label={t('setup.password')} id="password" required labelColor="default" type="password" placeholder="••••••••" size="small" autocomplete="new-password" bind:value={adminUser.password} error={fieldErrors.password} />
              <TextField label={t('setup.confirmPassword')} id="confirm_password" required labelColor="default" type="password" placeholder="••••••••" size="small" autocomplete="new-password" bind:value={adminUser.confirmPassword} error={fieldErrors.confirmPassword} />
            </div>
          </div>
        {/if}

        <!-- Step 3: Modules -->
        {#if currentStep === 3}
          <div class="space-y-6">
            <div class="text-center">
              <div class="w-12 h-12 rounded-full flex items-center justify-center mx-auto mb-3 bg-ds-surface-information" >
                <Blocks class="w-6 h-6 text-ds-icon-info"  />
              </div>
              <h2 data-testid="setup-modules-heading" class="text-xl font-semibold mb-2 text-ds-text" >{t('setup.configureModules')}</h2>
              <p  class="text-ds-text-subtle">{t('setup.configureModulesDesc')}</p>
            </div>

            <div class="border rounded p-4 border-ds-border bg-ds-surface-raised" >
              <div class="flex items-center justify-between gap-4">
                <div class="flex items-center gap-3">
                  <div class="w-10 h-10 rounded flex items-center justify-center bg-ds-surface-information" >
                    <ClipboardList class="w-5 h-5 text-ds-icon-info"  />
                  </div>
                  <div>
                    <h3 class="font-medium text-ds-text" >{t('setup.testManagement')}</h3>
                    <p class="text-sm text-ds-text-subtle" >{t('setup.testManagementDesc')}</p>
                  </div>
                </div>
                <Toggle bind:checked={moduleSettings.test_management_enabled} dataTestid="setup-test-management" />
              </div>
            </div>
          </div>
        {/if}

        <!-- Step 4: Source control -->
        {#if currentStep === 4}
          <div class="space-y-5">
            <div class="flex items-start gap-3">
              <div class="w-12 h-12 rounded-full flex items-center justify-center flex-shrink-0 bg-ds-surface-information" >
                <GitBranch class="w-6 h-6 text-ds-icon-info"  />
              </div>
              <div>
                <h2 data-testid="setup-source-control-heading" class="text-xl font-semibold mb-1 text-ds-text">{t('setup.connectSourceControl')}</h2>
                <p class="text-sm text-ds-text-subtle" >{t('setup.connectSourceControlDesc')}</p>
              </div>
            </div>

            {#if wizardLoading}
              <div class="p-4 rounded border text-sm border-ds-border text-ds-text-subtle" >{t('setup.githubLoading')}</div>
            {:else}
              <div class="rounded-lg border p-4 border-ds-border bg-ds-surface-raised" >
                <div class="flex items-center gap-3">
                  <Github class="w-7 h-7 text-ds-text"  />
                  <div class="flex-1">
                    <h3 class="font-medium text-ds-text" >GitHub</h3>
                    {#if githubProvider?.installed}
                      <p class="text-sm text-ds-text-success" >
                        {t('setup.githubConnectedAs', { account: githubProvider.account_login || githubProvider.name })}
                      </p>
                    {:else if githubProvider?.github_app_id}
                      <p class="text-sm text-ds-text-subtle" >{t('setup.githubAppCreated')}</p>
                    {:else}
                      <p class="text-sm text-ds-text-subtle" >{t('setup.githubRecommended')}</p>
                    {/if}
                  </div>
                  {#if githubProvider?.installed}
                    <Check class="w-5 h-5 text-ds-text-success"  />
                  {/if}
                </div>

                {#if githubError}
                  <div class="mt-3 p-3 rounded text-sm flex flex-wrap items-center gap-2 bg-ds-danger-subtle text-ds-text-danger">
                    <span class="flex-1">{githubError}</span>
                    {#if !wizardStateLoaded}
                      <Button variant="secondary" size="sm" onclick={loadWizardState} disabled={wizardLoading} loading={wizardLoading}>
                        {t('setup.githubRetry')}
                      </Button>
                    {:else if githubProvider?.installed}
                      <Button variant="secondary" size="sm" onclick={loadRepositories} disabled={repositoriesLoading} loading={repositoriesLoading}>
                        {t('setup.githubRetry')}
                      </Button>
                    {/if}
                    {#if unresolvedRepoIds.length > 0}
                      <Button variant="ghost" size="sm" onclick={changeRepositorySelection}>
                        {t('setup.githubChangeSelection')}
                      </Button>
                    {/if}
                  </div>
                {/if}

                {#if !githubProvider?.github_app_id}
                  <div class="mt-4 space-y-3">
                    <TextField
                      label={t('setup.githubOrganization')}
                      id="github-organization"
                      labelColor="default"
                      placeholder={t('setup.githubOrganizationPlaceholder')}
                      size="small"
                      bind:value={githubOrganization}
                    />
                    <p class="text-xs text-ds-text-subtle" >{t('setup.githubOrganizationHelp')}</p>
                    <Button variant="primary" onclick={createGitHubApp} disabled={githubBusy} loading={githubBusy}>
                      {t('setup.githubCreateApp')}
                    </Button>
                  </div>
                {:else if !githubProvider?.installed}
                  <div class="mt-4 space-y-3">
                    <p class="text-sm text-ds-text-subtle" >{t('setup.githubInstallHelp')}</p>
                    <Button variant="primary" onclick={installGitHubApp} disabled={githubBusy} loading={githubBusy}>
                      {t('setup.githubInstallApp')}
                    </Button>
                  </div>
                {:else}
                  <div class="mt-4 flex flex-wrap items-center gap-2">
                    <Button variant="secondary" size="sm" onclick={installGitHubApp} disabled={githubBusy}>
                      {t('setup.githubManageAccess')}
                    </Button>
                    {#if githubProvider.html_url}
                      <a class="text-xs inline-flex items-center gap-1 hover:underline text-ds-interactive"  href={githubProvider.html_url} target="_blank" rel="noopener noreferrer">
                        {t('setup.githubOpenApp')} <ExternalLink class="w-3 h-3" />
                      </a>
                    {/if}
                  </div>

                  <div class="mt-4">
                    <div class="flex items-center justify-between gap-2 mb-2">
                      <h4 class="text-sm font-medium text-ds-text" >{t('setup.githubRepositories')}</h4>
                      <div class="relative">
                        <Search class="w-4 h-4 absolute left-2 top-1/2 -translate-y-1/2 text-ds-text-subtle"  />
                        <input
                          class="w-48 sm:w-60 pl-7 pr-2 py-1.5 text-sm rounded border bg-ds-background-input border-ds-border text-ds-text"
                          
                          placeholder={t('setup.githubRepositorySearch')}
                          bind:value={repoSearch}
                        />
                      </div>
                    </div>

                    {#if repositoriesLoading}
                      <p class="text-sm py-3 text-ds-text-subtle" >{t('setup.githubRepositoriesLoading')}</p>
                    {:else if repositories.length === 0}
                      <div class="text-sm p-3 rounded bg-ds-surface text-ds-text-subtle" >
                        {t('setup.githubNoRepositories')}
                      </div>
                    {:else}
                      <div class="max-h-64 overflow-y-auto rounded border divide-y border-ds-border" >
                        {#each filteredRepositories as repo (repo.id)}
                          <label class="flex items-center gap-3 px-3 py-2 cursor-pointer border-ds-border" >
                            <Checkbox
                              checked={selectedRepoIds.includes(String(repo.id))}
                              onchange={() => toggleRepository(repo)}
                              size="small"
                            />
                            <div class="min-w-0 flex-1">
                              <p class="text-sm truncate text-ds-text" >{repo.full_name || repo.name}</p>
                              <p class="text-xs truncate text-ds-text-subtle" >
                                {repo.default_branch || 'main'}
                                {#if repo.is_private}<span> • {t('setup.githubPrivate')}</span>{:else}<span> • {t('setup.githubPublic')}</span>{/if}
                              </p>
                            </div>
                          </label>
                        {/each}
                      </div>
                      <div class="flex flex-wrap items-center justify-between gap-2 mt-2">
                        <p class="text-xs text-ds-text-subtle">{t('setup.githubSelectedCount', { count: selectedRepoIds.length })}</p>
                        {#if repositoriesHasMore}
                          <Button variant="ghost" size="sm" onclick={loadMoreRepositories} disabled={repositoriesLoadingMore} loading={repositoriesLoadingMore} dataTestid="setup-load-more-repos">
                            {t('setup.githubLoadMore')}
                          </Button>
                        {/if}
                      </div>
                      {#if repositoriesHasMore && repoSearch.trim()}
                        <p class="text-xs mt-1 text-ds-text-subtle">{t('setup.githubSearchLoadedOnly')}</p>
                      {/if}
                    {/if}
                  </div>
                {/if}
              </div>

              <p class="text-xs text-ds-text-subtle" >{t('setup.githubPermissionsNote')}</p>
            {/if}
          </div>
        {/if}

        <!-- Step 5: Workspace -->
        {#if currentStep === 5}
          <div class="space-y-5">
            <div class="text-center">
              <div class="w-12 h-12 rounded-full flex items-center justify-center mx-auto mb-3 bg-ds-surface-information" >
                <Blocks class="w-6 h-6 text-ds-icon-info"  />
              </div>
              <h2 data-testid="setup-workspace-heading" class="text-xl font-semibold mb-2 text-ds-text">{t('setup.createWorkspaceTitle')}</h2>
              <p class="text-sm text-ds-text-subtle" >{t('setup.createWorkspaceDesc')}</p>
            </div>

            {#if !wizardStateLoaded}
              <div class="p-3 rounded text-sm space-y-2 bg-ds-danger-subtle text-ds-text-danger" data-testid="setup-state-load-failed">
                <p>{t('setup.githubStateLoadFailed')}</p>
                <Button variant="secondary" size="sm" onclick={loadWizardState} disabled={wizardLoading} loading={wizardLoading}>
                  {t('setup.githubRetry')}
                </Button>
              </div>
            {:else if selectedRepoIds.length > 0 && unresolvedRepoIds.length > 0}
              <div class="p-3 rounded text-sm space-y-2 bg-ds-danger-subtle text-ds-text-danger" data-testid="setup-unresolved-repositories">
                <p>{t('setup.githubRepositoriesUnresolved', { count: unresolvedRepoIds.length })}</p>
                <div class="flex flex-wrap gap-2">
                  <Button variant="secondary" size="sm" onclick={loadRepositories} disabled={repositoriesLoading} loading={repositoriesLoading}>
                    {t('setup.githubRetry')}
                  </Button>
                  <Button variant="ghost" size="sm" onclick={changeRepositorySelection}>
                    {t('setup.githubChangeSelection')}
                  </Button>
                </div>
              </div>
            {/if}

            {#if selectedRepositories.length > 0}
              <div class="rounded-lg border p-3 border-ds-border bg-ds-surface-raised" >
                <div class="flex items-center justify-between gap-3">
                  <div>
                    <p class="text-sm font-medium text-ds-text" >{t('setup.useRepoForWorkspace')}</p>
                    <p class="text-xs text-ds-text-subtle" >{primaryRepo?.full_name || primaryRepo?.name}</p>
                  </div>
                  <Toggle
                    bind:checked={useRepoForWorkspace}
                    onchange={(value) => { if (value) applyPrimaryRepo(true); }}
                  />
                </div>
              </div>
            {/if}

            <TextField label={t('setup.workspaceName')} id="workspace-name" required labelColor="default" placeholder={t('setup.workspaceNamePlaceholder')} size="small" bind:value={workspaceForm.name} error={fieldErrors.name} />
            <div class="grid grid-cols-1 sm:grid-cols-3 gap-3 items-start">
              <div class="sm:col-span-1">
                <TextField label={t('setup.workspaceKey')} id="workspace-key" labelColor="default" placeholder="WS" size="small" bind:value={workspaceForm.key} error={fieldErrors.key} />
              </div>
              <div class="sm:col-span-2">
                <TextField label={t('setup.workspaceDescription')} id="workspace-description" labelColor="default" placeholder={t('setup.workspaceDescriptionPlaceholder')} size="small" bind:value={workspaceForm.description} />
              </div>
            </div>
            <p class="text-xs text-ds-text-subtle" >{t('setup.workspaceKeyHelp')}</p>

            {#if selectedRepositories.length > 0}
              <div class="rounded-lg border p-3 border-ds-border" >
                <p class="text-sm font-medium mb-2 text-ds-text" >{t('setup.repositoriesToLink', { count: selectedRepositories.length })}</p>
                <ul class="space-y-1">
                  {#each selectedRepositories as repo (repo.id)}
                    <li class="text-sm flex items-center gap-2 text-ds-text-subtle" >
                      <GitBranch class="w-3.5 h-3.5" /> {repo.full_name || repo.name}
                    </li>
                  {/each}
                </ul>
              </div>
            {/if}
          </div>
        {/if}

        <!-- Actions -->
        <div class="flex flex-wrap justify-between items-center gap-3 mt-7 pt-5 border-t border-ds-border" >
          <div>
            {#if canGoBack()}
              <Button variant="ghost" onclick={previousStep} title={t('setup.goBackEsc')} keyboardHint="Esc">
                {t('setup.back')}
              </Button>
            {/if}
          </div>

          <div class="flex flex-wrap gap-2 justify-end">
            {#if currentStep === 4}
              <Button variant="ghost" onclick={skipSourceControl} disabled={submitting || githubBusy}>
                {t('setup.skipForNow')}
              </Button>
              <Button variant="primary" onclick={handleNext} disabled={submitting || repositoriesLoading} loading={submitting} keyboardHint="↵" dataTestid="setup-next">
                {t('setup.continue')}
              </Button>
            {:else if currentStep === 5}
              <Button variant="ghost" onclick={skipWorkspace} disabled={workspaceBusy}>
                {t('setup.skipForNow')}
              </Button>
              <Button variant="primary" onclick={finishSetup} disabled={workspaceBusy || !wizardStateLoaded || repositoriesLoading || (selectedRepoIds.length > 0 && (unresolvedRepoIds.length > 0 || !repositoriesLoaded))} loading={workspaceBusy} title={t('setup.completeSetupEnter')} keyboardHint={workspaceBusy ? null : '↵'} dataTestid="setup-complete">
                {workspaceBusy ? t('setup.settingUp') : t('setup.createWorkspaceAndFinish')}
              </Button>
            {:else if currentStep === 3 && !setupCompletedLocally}
              <Button variant="ghost" onclick={() => completeInitialSetup(false)} disabled={submitting} dataTestid="setup-skip-and-open">
                {t('setup.skipSetupAndOpen', { appName: brandStore.siteTitle })}
              </Button>
              <Button variant="primary" onclick={() => completeInitialSetup()} disabled={submitting} loading={submitting} title={t('setup.continueNextStepEnter')} keyboardHint="↵" dataTestid="setup-next">
                {submitting ? t('setup.settingUp') : t('setup.continue')}
              </Button>
            {:else}
              <Button variant="primary" onclick={handleNext} title={t('setup.continueNextStepEnter')} keyboardHint="↵" dataTestid="setup-next">
                {t('setup.continue')}
              </Button>
            {/if}
          </div>
        </div>
      </div>
    </div>
  </Modal>
{/if}

<style>
  :global(.setup-modal > div) {
    box-shadow:
      0 0 60px 5px rgba(14, 165, 233, 0.4),
      0 0 100px 20px rgba(14, 116, 144, 0.35),
      0 25px 50px -12px rgba(0, 0, 0, 0.5) !important;
  }

  .setup-hero {
    background:
      radial-gradient(ellipse 90% 75% at 12% 10%, rgba(125, 211, 252, 0.2) 0%, transparent 58%),
      radial-gradient(ellipse 85% 90% at 95% 100%, rgba(14, 116, 144, 0.7) 0%, transparent 62%),
      linear-gradient(135deg, #0ea5e9 0%, #0284c7 48%, #0e7490 100%);
  }

  .setup-hero-dots {
    position: absolute;
    inset: 0;
    pointer-events: none;
    opacity: 0.5;
    background-image: radial-gradient(circle, rgba(255, 255, 255, 0.22) 0 1.4px, transparent 1.5px);
    background-size: 22px 22px;
    -webkit-mask-image: radial-gradient(
      ellipse 72% 72% at 50% 44%,
      #000 0%,
      rgba(0, 0, 0, 0.85) 45%,
      rgba(0, 0, 0, 0.25) 78%,
      transparent 100%
    );
    mask-image: radial-gradient(
      ellipse 72% 72% at 50% 44%,
      #000 0%,
      rgba(0, 0, 0, 0.85) 45%,
      rgba(0, 0, 0, 0.25) 78%,
      transparent 100%
    );
  }
</style>
