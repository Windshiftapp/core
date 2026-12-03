<script>
  import { onMount } from 'svelte';
  import StateDisplay from '../components/StateDisplay.svelte';
  import { scmProviders } from '../api/scm.js';
  import { post } from '../api/core.js';
  import { t } from '../stores/i18n.svelte.js';
  import GitBranch from '@lucide/svelte/icons/git-branch';
  import Plus from '@lucide/svelte/icons/plus';
  import Edit from '@lucide/svelte/icons/edit';
  import Trash2 from '@lucide/svelte/icons/trash-2';
  import RefreshCw from '@lucide/svelte/icons/refresh-cw';
  import TestTube from '@lucide/svelte/icons/test-tube';
  import CheckCircle from '@lucide/svelte/icons/check-circle';
  import XCircle from '@lucide/svelte/icons/x-circle';
  import Github from '@tabler/icons-svelte-runes/icons/brand-github';
  import Button from '../components/Button.svelte';
  import CopyButton from '../components/CopyButton.svelte';
  import Modal from '../dialogs/Modal.svelte';
  import ModalHeader from '../dialogs/ModalHeader.svelte';
  import Spinner from '../components/Spinner.svelte';
  import Input from '../components/Input.svelte';
  import Textarea from '../components/Textarea.svelte';
  import FormField from '../components/FormField.svelte';
  import AlertBox from '../components/AlertBox.svelte';
  import Lozenge from '../components/Lozenge.svelte';
  import Label from '../components/Label.svelte';
  import Checkbox from '../components/Checkbox.svelte';
  import { successToast, errorToast } from '../stores/toasts.svelte.js';
  import WorkspacePicker from '../pickers/WorkspacePicker.svelte';
  import BasePicker from '../pickers/BasePicker.svelte';
  import { toHotkeyString } from '../utils/keyboardShortcuts.js';
  import PageHeader from '../layout/PageHeader.svelte';
  import Card from '../components/Card.svelte';
  import EmptyState from '../components/EmptyState.svelte';
  import DescriptionText from '../components/DescriptionText.svelte';
  import { confirm } from '../composables/useConfirm.js';
  import { publicBaseURL } from '../runtime/contextPath.js';

  // Workspace access options
  const workspaceAccessOptions = $derived([
    { value: 'unrestricted', label: t('settings.scmProviders.allWorkspaces') },
    { value: 'restricted', label: t('settings.scmProviders.restrictToWorkspaces') }
  ]);

  let providers = $state([]);
  let loading = $state(true);
  let error = $state(null);
  let showCreateModal = $state(false);
  let showEditModal = $state(false);
  let editingProvider = $state(null);
  let testResult = $state(null);
  let testLoading = $state(false);
  let saving = $state(false);

  // Workspace restriction state
  let allowedWorkspaceIds = $state([]);

  // Provider types
  const providerTypes = [
    { value: 'github', label: 'GitHub', icon: Github },
    { value: 'gitlab', label: 'GitLab', icon: GitBranch },
    { value: 'gitea', label: 'Gitea / Forgejo', icon: GitBranch },
  ];

  // Auth methods
  const authMethods = [
    { value: 'oauth', label: 'OAuth App', description: 'Users authorize via OAuth flow' },
    { value: 'pat', label: 'Access Token', description: 'Use an access token for all operations' },
    { value: 'github_app', label: 'GitHub App', description: 'Fine-grained permissions (GitHub only)' },
  ];

  // Filter auth methods based on provider type (GitHub App only for GitHub)
  const availableAuthMethods = $derived(authMethods.filter(m =>
    m.value !== 'github_app' || formData.provider_type === 'github'
  ));

  // Default OAuth scopes per provider type
  const defaultScopes = {
    github: 'repo read:user user:email',
    gitlab: 'api',
    gitea: 'read:user read:repository write:repository',
  };

  // Form state
  let formData = $state({
    slug: '',
    name: '',
    provider_type: 'github',
    auth_method: 'oauth',
    enabled: true,
    is_default: false,
    base_url: '',
    oauth_client_id: '',
    oauth_client_secret: '',
    personal_access_token: '',
    github_app_id: '',
    github_app_private_key: '',
    github_app_installation_id: '',
    github_org_id: null,
    scopes: defaultScopes.github,
    workspace_restriction_mode: 'unrestricted',
  });

  /** @type {Record<string, string>} */
  let formErrors = $state({});

  // Automatic GitHub App provisioning state
  let githubSetupOrg = $state('');
  let githubSetupBusy = $state(false);
  let githubSetupError = $state('');
  let githubInstallBusyId = $state(null);

  // GitHub App discovery state
  let discoveredInstallations = $state([]);
  let discoveringInstallations = $state(false);
  let discoveryError = $state(null);

  function handleProviderTypeChange(providerType) {
    if (formData.auth_method === 'github_app' && providerType !== 'github') {
      formData.auth_method = 'oauth';
    }
    if (Object.values(defaultScopes).includes(formData.scopes)) {
      formData.scopes = defaultScopes[providerType] || defaultScopes.github;
    }
  }

  onMount(async () => {
    // Surface OAuth callback errors redirected here by the backend
    // (/admin/scm-providers?oauth=error&message=...), then clean the URL.
    const params = new URLSearchParams(window.location.search);
    if (params.get('oauth') === 'error') {
      error = params.get('message') || t('settings.scmProviders.oauthCallbackError');
      window.history.replaceState({}, '', window.location.pathname);
    }
    const githubOutcome = params.get('github_app');
    if (githubOutcome) {
      if (githubOutcome === 'connected') {
        successToast(t('settings.scmProviders.githubSetupConnected'), t('settings.scmProviders.githubSetupTitle'));
      } else if (githubOutcome === 'pending') {
        successToast(t('settings.scmProviders.githubSetupPending'), t('settings.scmProviders.githubSetupTitle'));
      } else {
        const code = params.get('code') || 'unknown';
        error = `${t('settings.scmProviders.githubSetupFailed')} (${code})`;
      }
      window.history.replaceState({}, '', window.location.pathname);
    }
    await loadProviders();
  });

  async function loadProviders() {
    try {
      loading = true;
      error = null;
      const response = await scmProviders.getAll();
      providers = response || [];
    } catch (err) {
      console.error('Failed to load SCM providers:', err);
      error = t('settings.scmProviders.failedToLoad');
    } finally {
      loading = false;
    }
  }

  async function openCreateModal() {
    formData = {
      slug: '',
      name: '',
      provider_type: 'github',
      auth_method: 'oauth',
      enabled: true,
      is_default: false,
      base_url: '',
      oauth_client_id: '',
      oauth_client_secret: '',
      personal_access_token: '',
      github_app_id: '',
      github_app_private_key: '',
      github_app_installation_id: '',
      github_org_id: null,
      scopes: defaultScopes.github,
      workspace_restriction_mode: 'unrestricted',
    };
    formErrors = {};
    testResult = null;
    allowedWorkspaceIds = [];
    // Reset discovery state
    discoveredInstallations = [];
    discoveringInstallations = false;
    discoveryError = null;
    githubSetupOrg = '';
    githubSetupError = '';
    githubSetupBusy = false;
    showCreateModal = true;
  }

  async function openEditModal(provider) {
    editingProvider = provider;
    formData = {
      slug: provider.slug,
      name: provider.name,
      provider_type: provider.provider_type,
      auth_method: provider.auth_method,
      enabled: provider.enabled,
      is_default: provider.is_default,
      base_url: provider.base_url || '',
      oauth_client_id: provider.oauth_client_id || '',
      oauth_client_secret: '', // Never pre-fill secrets
      personal_access_token: '',
      github_app_id: provider.github_app_id || '',
      github_app_private_key: '',
      github_app_installation_id: provider.github_app_installation_id || '',
      github_org_id: provider.github_org_id || null,
      scopes: provider.scopes || defaultScopes[provider.provider_type] || defaultScopes.github,
      workspace_restriction_mode: provider.workspace_restriction_mode || 'unrestricted',
    };
    formErrors = {};
    testResult = null;
    // Reset discovery state
    discoveredInstallations = [];
    discoveringInstallations = false;
    discoveryError = null;
    showEditModal = true;
    await loadAllowedWorkspaces(provider.id);
  }

  function closeModals() {
    showCreateModal = false;
    showEditModal = false;
    editingProvider = null;
    testResult = null;
    formErrors = {};
  }

  function validateForm() {
    formErrors = {};

    if (!formData.slug.trim()) {
      formErrors.slug = 'Slug is required';
    } else if (!/^[a-z0-9-]+$/.test(formData.slug)) {
      formErrors.slug = 'Slug must be lowercase alphanumeric with hyphens only';
    }

    if (!formData.name.trim()) {
      formErrors.name = 'Name is required';
    }

    // Validate based on auth method
    if (formData.auth_method === 'oauth') {
      if (!editingProvider && !formData.oauth_client_id) {
        formErrors.oauth_client_id = 'Client ID is required for OAuth';
      }
      if (!editingProvider && !formData.oauth_client_secret) {
        formErrors.oauth_client_secret = 'Client Secret is required for OAuth';
      }
    } else if (formData.auth_method === 'pat') {
      if (!editingProvider && !formData.personal_access_token) {
        formErrors.personal_access_token = 'Access Token is required';
      }
    } else if (formData.auth_method === 'github_app') {
      if (!formData.github_app_id) {
        formErrors.github_app_id = 'App ID is required';
      }
      if (!editingProvider && !formData.github_app_private_key) {
        formErrors.github_app_private_key = 'Private Key is required';
      }
    }

    // Require base_url for Gitea
    if (formData.provider_type === 'gitea' && !formData.base_url) {
      formErrors.base_url = 'Base URL is required for self-hosted providers';
    }

    return Object.keys(formErrors).length === 0;
  }

  async function handleSubmit() {
    if (!validateForm()) return;

    saving = true;
    try {
      if (editingProvider) {
        await scmProviders.update(editingProvider.id, formData);
        // Update workspace allowlist if restriction mode is restricted
        if (formData.workspace_restriction_mode === 'restricted') {
          await scmProviders.updateAllowedWorkspaces(editingProvider.id, allowedWorkspaceIds);
        }
      } else {
        const newProvider = await scmProviders.create(formData);
        // Set workspace allowlist if restriction mode is restricted
        if (formData.workspace_restriction_mode === 'restricted' && allowedWorkspaceIds.length > 0) {
          await scmProviders.updateAllowedWorkspaces(newProvider.id, allowedWorkspaceIds);
        }
      }
      await loadProviders();
      closeModals();
    } catch (err) {
      console.error('Failed to save provider:', err);
      formErrors.submit = err.message || t('settings.scmProviders.failedToSave');
    } finally {
      saving = false;
    }
  }

  async function loadAllowedWorkspaces(providerId) {
    if (!providerId) {
      allowedWorkspaceIds = [];
      return;
    }
    try {
      const response = await scmProviders.getAllowedWorkspaces(providerId);
      allowedWorkspaceIds = (response || []).map(w => w.workspace_id);
    } catch (err) {
      console.error('Failed to load allowed workspaces:', err);
      allowedWorkspaceIds = [];
    }
  }

  async function deleteProvider(provider) {
    const ok = await confirm({
      title: t('common.delete'),
      message: t('common.confirmDelete') + ' ' + provider.name + '?',
      confirmText: t('common.delete'),
      variant: 'danger',
    });
    if (!ok) return;

    try {
      await scmProviders.delete(provider.id);
      await loadProviders();
    } catch (err) {
      console.error('Failed to delete provider:', err);
      error = t('settings.scmProviders.failedToDelete');
    }
  }

  async function testConnection(providerId) {
    testLoading = true;
    testResult = null;
    try {
      const result = await scmProviders.test(providerId || editingProvider?.id);
      testResult = result;
      // If testing from list (not modal), show result as toast
      if (providerId && !showEditModal) {
        if (result.success) {
          successToast(result.message || t('settings.scmProviders.connectionSuccessful'), 'Test Result');
        } else {
          errorToast(result.error || t('settings.scmProviders.connectionFailed'), 'Test Result');
        }
      }
    } catch (err) {
      testResult = { success: false, error: err.message || 'Test failed' };
      if (providerId && !showEditModal) {
        errorToast(err.message || 'Connection test failed', 'Test Result');
      }
    } finally {
      testLoading = false;
    }
  }

  async function createGitHubAppAutomatically() {
    githubSetupBusy = true;
    githubSetupError = '';
    try {
      const result = await scmProviders.startGitHubAppManifest({
        organization: githubSetupOrg.trim(),
        flow: 'settings',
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
      githubSetupError = err?.message || t('settings.scmProviders.githubSetupFailed');
      githubSetupBusy = false;
    }
  }

  async function installGitHubApp(provider) {
    githubInstallBusyId = provider.id;
    try {
      const result = await scmProviders.startGitHubAppInstall(provider.id, { flow: 'settings' });
      window.location.assign(result.install_url);
    } catch (err) {
      console.error('Failed to start GitHub App installation:', err);
      errorToast(err?.message || t('settings.scmProviders.githubInstallFailed'));
      githubInstallBusyId = null;
    }
  }

  async function discoverGitHubAppInstallations() {
    if (!formData.github_app_id || !formData.github_app_private_key) {
      discoveryError = 'App ID and Private Key are required for discovery';
      return;
    }

    discoveringInstallations = true;
    discoveryError = null;
    discoveredInstallations = [];

    try {
      const result = await post('/admin/scm-providers/github-app/discover-installations', {
        app_id: formData.github_app_id,
        private_key: formData.github_app_private_key
      });

      if (result.success) {
        discoveredInstallations = result.installations || [];
        if (discoveredInstallations.length === 0) {
          discoveryError = 'No installations found. Make sure the GitHub App is installed on at least one organization.';
        } else if (discoveredInstallations.length === 1) {
          // Auto-select if only one installation
          selectInstallation(discoveredInstallations[0]);
        }
      } else {
        discoveryError = result.error || 'Failed to discover installations';
      }
    } catch (err) {
      discoveryError = err.message || 'Failed to discover installations';
    } finally {
      discoveringInstallations = false;
    }
  }

  function selectInstallation(installation) {
    formData.github_app_installation_id = String(installation.id);
    formData.github_org_id = installation.account_id;
    // Clear discovery state after selection
    discoveredInstallations = [];
    discoveryError = null;
  }

  function getProviderIcon(type) {
    const providerType = providerTypes.find(p => p.value === type);
    return providerType?.icon || GitBranch;
  }

  function getProviderLabel(type) {
    const providerType = providerTypes.find(p => p.value === type);
    return providerType?.label || type;
  }

  function getAccessTokenHelp() {
    const helpKey = formData.provider_type === 'gitlab'
      ? 'settings.scmProviders.gitlabAccessTokenHelp'
      : 'settings.scmProviders.accessTokenHelp';
    const help = t(helpKey);
    return editingProvider ? `${help} ${t('settings.scmProviders.leaveEmptyToKeep')}` : help;
  }

  // Compute OAuth callback URL based on slug
  const oauthCallbackUrl = $derived(formData.slug
    ? `${publicBaseURL()}/api/scm/oauth/${formData.slug}/callback`
    : '');

  function handleCopyError() {
    errorToast('Failed to copy to clipboard');
  }

</script>

<div class="space-y-6">
  <!-- Header -->
  <PageHeader title={t('settings.scmProviders.title')} subtitle={t('settings.scmProviders.subtitle')} icon={GitBranch}>
    {#snippet actions()}
      <Button variant="primary" onclick={openCreateModal} keyboardHint="A" hotkeyConfig={{ key: toHotkeyString('scmProviders', 'addProvider'), guard: () => !showCreateModal && !showEditModal }} dataTestid="scm-provider-add">
        <Plus class="w-4 h-4 mr-2" />
        {t('settings.scmProviders.addProvider')}
      </Button>
    {/snippet}
  </PageHeader>

  <!-- Error -->
  {#if error}
    <AlertBox type="error" dismissible ondismiss={() => error = null}>
      {error}
    </AlertBox>
  {/if}

  <!-- Loading -->
  {#if loading}
    <StateDisplay type="loading" size="lg" />
  {:else if providers.length === 0}
    <EmptyState
      icon={GitBranch}
      title={t('settings.scmProviders.noProviders')}
      description={t('settings.scmProviders.getStarted')}
    >
      {#snippet action()}
        <Button variant="primary" icon={Plus} onclick={openCreateModal} keyboardHint="A">
          {t('settings.scmProviders.addProvider')}
        </Button>
      {/snippet}
    </EmptyState>
  {:else}
    <!-- Providers List -->
    <Card shadow padding="none" class="divide-y">
      {#each providers as provider (provider.id)}
        {@const ProviderIcon = getProviderIcon(provider.provider_type)}
        <div class="p-4 flex items-center justify-between" style="border-color: var(--ds-border);" data-testid={`scm-provider-row-${provider.id}`}>
          <div class="flex items-center space-x-4">
            <div class="flex-shrink-0">
              <ProviderIcon class="h-8 w-8" style="color: var(--ds-text-subtle);" />
            </div>
            <div>
              <div class="flex items-center space-x-2">
                <h3 class="text-sm font-medium" style="color: var(--ds-text);">{provider.name}</h3>
                {#if provider.enabled}
                  <Lozenge color="green">{t('settings.scmProviders.enabled')}</Lozenge>
                {:else}
                  <Lozenge color="gray">{t('settings.scmProviders.disabled')}</Lozenge>
                {/if}
                {#if provider.is_default}
                  <Lozenge color="blue">{t('settings.scmProviders.default')}</Lozenge>
                {/if}
                {#if provider.workspace_restriction_mode === 'restricted'}
                  <Lozenge color="purple">{t('settings.scmProviders.restricted')}</Lozenge>
                {/if}
              </div>
              <div class="flex items-center space-x-2 mt-1 text-sm" style="color: var(--ds-text-subtle);">
                <span>{getProviderLabel(provider.provider_type)}</span>
                <span>•</span>
                <span class="capitalize">{provider.auth_method}</span>
                {#if provider.base_url}
                  <span>•</span>
                  <span class="truncate max-w-xs">{provider.base_url}</span>
                {/if}
                {#if provider.auth_method === 'github_app' && provider.github_app_installation_login}
                  <span>•</span>
                  <span>{t('settings.scmProviders.githubInstalledOn', { account: provider.github_app_installation_login })}</span>
                {/if}
              </div>
              {#if provider.auth_method === 'pat'}
                <!-- PAT Configuration Status -->
                <div class="mt-1 flex items-center space-x-2 text-xs">
                  {#if provider.has_pat}
                    <span class="flex items-center" style="color: var(--ds-text-success);">
                      <CheckCircle class="w-3 h-3 mr-1" />
                      {t('settings.scmProviders.patConfigured')}
                    </span>
                  {:else}
                    <span class="flex items-center" style="color: var(--ds-text-danger);">
                      <XCircle class="w-3 h-3 mr-1" />
                      {t('settings.scmProviders.patNotConfigured')}
                    </span>
                  {/if}
                </div>
              {/if}
            </div>
          </div>
          <div class="flex items-center space-x-2">
            {#if provider.auth_method === 'github_app' && provider.github_app_id && !provider.github_app_installation_id}
              <Button variant="secondary" size="sm" onclick={() => installGitHubApp(provider)} disabled={githubInstallBusyId === provider.id} loading={githubInstallBusyId === provider.id}>
                {t('settings.scmProviders.githubInstallApp')}
              </Button>
            {/if}
            {#if provider.auth_method !== 'oauth'}
              <Button variant="ghost" size="sm" title={`${t('connections.testConnection')}: ${provider.name}`} onclick={() => testConnection(provider.id)} disabled={testLoading} dataTestid={`scm-provider-test-${provider.id}`}>
                <TestTube class="w-4 h-4" />
              </Button>
            {/if}
            <Button variant="ghost" size="sm" title={`${t('common.edit')}: ${provider.name}`} onclick={() => openEditModal(provider)} dataTestid={`scm-provider-edit-${provider.id}`}>
              <Edit class="w-4 h-4" />
            </Button>
            <Button variant="danger-ghost" size="sm" icon={Trash2} title={`${t('common.delete')}: ${provider.name}`} onclick={() => deleteProvider(provider)} dataTestid={`scm-provider-delete-${provider.id}`}></Button>
          </div>
        </div>
      {/each}
    </Card>
  {/if}
</div>

<!-- Create/Edit Modal -->
<Modal isOpen={showCreateModal || showEditModal} onclose={closeModals} maxWidth="max-w-2xl">
    <ModalHeader title={showCreateModal ? t('settings.scmProviders.addSCMProvider') : t('settings.scmProviders.editSCMProvider')} onClose={closeModals} />

    <form onsubmit={(e) => { e.preventDefault(); handleSubmit(); }} class="p-4 space-y-4">
      {#if formErrors.submit}
        <AlertBox type="error">{formErrors.submit}</AlertBox>
      {/if}

      <!-- Basic Info -->
      <div class="grid grid-cols-2 gap-4">
        <FormField label={t('settings.scmProviders.slug')} error={formErrors.slug} helper={t('settings.scmProviders.slugHelp')}>
          <Input
            bind:value={formData.slug}
            placeholder="github-main"
            disabled={!!editingProvider}
            dataTestid="scm-provider-slug"
          />
        </FormField>
        <FormField label={t('settings.scmProviders.name')} error={formErrors.name}>
          <Input
            bind:value={formData.name}
            placeholder={t('settings.scmProviders.namePlaceholder')}
            dataTestid="scm-provider-name"
          />
        </FormField>
      </div>

      <!-- Provider Type & Auth Method -->
      <div class="grid grid-cols-2 gap-4">
        <div>
          <span class="text-xs font-medium block mb-1" style="color: var(--ds-text);">{t('settings.scmProviders.providerType')}</span>
          <BasePicker
            bind:value={formData.provider_type}
            items={providerTypes}
            placeholder="Select provider type"
            getValue={(item) => item.value}
            getLabel={(item) => item.label}
            onSelect={(item) => handleProviderTypeChange(item.value)}
            inputTestid="scm-provider-type"
            optionTestid={(item) => `scm-provider-type-option-${item.value}`}
          />
        </div>
        <div>
          <span class="text-xs font-medium block mb-1" style="color: var(--ds-text);">{t('settings.scmProviders.authMethod')}</span>
          <BasePicker
            bind:value={formData.auth_method}
            items={availableAuthMethods}
            placeholder="Select auth method"
            getValue={(item) => item.value}
            getLabel={(item) => item.label}
            inputTestid="scm-provider-auth"
            optionTestid={(item) => `scm-provider-auth-option-${item.value}`}
          />
        </div>
      </div>

      <!-- Base URL (for self-hosted Gitea/Forgejo; optional for GitLab) -->
      {#if formData.provider_type === 'gitea'}
        <FormField label={t('settings.scmProviders.baseUrl')} error={formErrors.base_url} helper={t('settings.scmProviders.baseUrlPlaceholder')}>
          <Input
            bind:value={formData.base_url}
            placeholder="https://gitea.example.com"
          />
        </FormField>
      {:else if formData.provider_type === 'gitlab'}
        <FormField label={t('settings.scmProviders.baseUrl')} error={formErrors.base_url} helper={t('settings.scmProviders.baseUrlOptionalGitlab')}>
          <Input
            bind:value={formData.base_url}
            placeholder="https://gitlab.com"
          />
        </FormField>
      {/if}

      {#snippet callbackUrlBlock()}
        <div class="p-3 rounded-lg border" style="background-color: var(--ds-surface); border-color: var(--ds-border);">
          <div class="flex items-center justify-between mb-1">
            <span class="text-sm font-medium" style="color: var(--ds-text);">{t('settings.scmProviders.callbackUrl')}</span>
            {#if oauthCallbackUrl}
              <CopyButton
                text={oauthCallbackUrl}
                size="sm"
                label={t('settings.scmProviders.copy')}
                copiedLabel={t('settings.scmProviders.copied')}
                onError={handleCopyError}
              />
            {/if}
          </div>
          {#if oauthCallbackUrl}
            <code class="block text-xs p-2 rounded break-all" style="background-color: var(--ds-background-input); color: var(--ds-text);">
              {oauthCallbackUrl}
            </code>
          {:else}
            <p class="text-xs" style="color: var(--ds-text-subtle);">{t('settings.scmProviders.enterSlugForCallback')}</p>
          {/if}
          <DescriptionText variant="subtlest">
            {t('settings.scmProviders.useThisUrl')} {getProviderLabel(formData.provider_type)}
          </DescriptionText>
        </div>
      {/snippet}

      <!-- OAuth Settings -->
      {#if formData.auth_method === 'oauth'}
        {@render callbackUrlBlock()}

        <div class="grid grid-cols-2 gap-4">
          <FormField label={t('settings.scmProviders.oauthClientId')} error={formErrors.oauth_client_id}>
            <Input bind:value={formData.oauth_client_id} />
          </FormField>
          <FormField label={t('settings.scmProviders.oauthClientSecret')} error={formErrors.oauth_client_secret} helper={editingProvider ? t('settings.scmProviders.leaveEmptyToKeep') : ''}>
            <Input type="password" bind:value={formData.oauth_client_secret} />
          </FormField>
        </div>
      {/if}

      <!-- Access Token Settings (stored internally as PAT for API compatibility) -->
      {#if formData.auth_method === 'pat'}
        <FormField label={t('settings.scmProviders.accessToken')} error={formErrors.personal_access_token} helper={getAccessTokenHelp()}>
          <Input type="password" bind:value={formData.personal_access_token} dataTestid="scm-provider-token" />
        </FormField>
      {/if}

      <!-- GitHub App Settings -->
      {#if formData.auth_method === 'github_app'}
        {@render callbackUrlBlock()}

        {#if !editingProvider}
          <div class="p-3 rounded-lg border space-y-3 bg-ds-surface border-ds-interactive">
            <div>
              <h4 class="text-sm font-medium text-ds-text">{t('settings.scmProviders.githubSetupTitle')}</h4>
              <p class="text-xs mt-1 text-ds-text-subtle">{t('settings.scmProviders.githubSetupHelp')}</p>
            </div>
            <FormField label={t('settings.scmProviders.githubOrganizationOptional')} helper={t('settings.scmProviders.githubOrganizationHelp')}>
              <Input bind:value={githubSetupOrg} placeholder="windshift-hq" />
            </FormField>
            {#if githubSetupError}
              <AlertBox type="error" size="sm">{githubSetupError}</AlertBox>
            {/if}
            <Button type="button" variant="primary" size="sm" onclick={createGitHubAppAutomatically} disabled={githubSetupBusy} loading={githubSetupBusy}>
              {t('settings.scmProviders.githubCreateApp')}
            </Button>
          </div>
        {/if}

        <FormField label={t('settings.scmProviders.githubAppId')} error={formErrors.github_app_id}>
          <Input bind:value={formData.github_app_id} />
        </FormField>

        <FormField label={t('settings.scmProviders.privateKeyPem')} error={formErrors.github_app_private_key} helper={editingProvider ? t('settings.scmProviders.leaveEmptyToKeep') : ''}>
          <Textarea
            bind:value={formData.github_app_private_key}
            rows={4}
            class="font-mono"
            size="small"
            placeholder="-----BEGIN RSA PRIVATE KEY-----"
          />
        </FormField>

        <!-- Installation Discovery -->
        <div class="space-y-3 p-3 rounded-lg border" style="background-color: var(--ds-surface); border-color: var(--ds-border);">
          <div class="flex items-center justify-between">
            <div>
              <h4 class="text-sm font-medium" style="color: var(--ds-text);">{t('settings.scmProviders.orgInstallation')}</h4>
              <p class="text-xs mt-0.5" style="color: var(--ds-text-subtle);">
                {t('settings.scmProviders.discoverInstallations')}
              </p>
            </div>
            <Button
              type="button"
              variant="secondary"
              size="sm"
              onclick={discoverGitHubAppInstallations}
              disabled={discoveringInstallations || !formData.github_app_id || (!formData.github_app_private_key && !editingProvider)}
            >
              {#if discoveringInstallations}
                <Spinner size="sm" class="mr-2" />
              {:else}
                <RefreshCw class="w-4 h-4 mr-2" />
              {/if}
              {t('settings.scmProviders.discoverButton')}
            </Button>
          </div>

          {#if discoveryError}
            <AlertBox type="error" size="sm">{discoveryError}</AlertBox>
          {/if}

          {#if discoveredInstallations.length > 0}
            <div class="space-y-2">
              <p class="text-xs" style="color: var(--ds-text-subtle);">Select an organization:</p>
              <div class="grid gap-2">
                {#each discoveredInstallations as installation (installation.id)}
                  <button
                    type="button"
                    class="flex items-center p-2 rounded border hover:border-ds-interactive transition-colors text-left w-full"
                    style="background-color: var(--ds-surface-raised); border-color: var(--ds-border);"
                    onclick={() => selectInstallation(installation)}
                  >
                    {#if installation.account_avatar_url}
                      <img src={installation.account_avatar_url} alt="" class="w-8 h-8 rounded mr-3" />
                    {:else}
                      <div class="w-8 h-8 rounded mr-3 flex items-center justify-center" style="background-color: var(--ds-surface);">
                        <Github class="w-4 h-4" style="color: var(--ds-text-subtle);" />
                      </div>
                    {/if}
                    <div>
                      <p class="text-sm font-medium" style="color: var(--ds-text);">{installation.account_login}</p>
                      <p class="text-xs" style="color: var(--ds-text-subtle);">{installation.account_type} • ID: {installation.id}</p>
                    </div>
                  </button>
                {/each}
              </div>
            </div>
          {/if}

          {#if formData.github_app_installation_id}
            <div class="flex items-center p-2 rounded" style="background-color: var(--ds-background-success-subtle);">
              <CheckCircle class="w-4 h-4 mr-2" style="color: var(--ds-text-success);" />
              <span class="text-sm" style="color: var(--ds-text);">
                {t('settings.scmProviders.orgInstallationId')} {formData.github_app_installation_id})
              </span>
            </div>
          {/if}
        </div>
      {/if}

      <!-- Scopes (only for OAuth/PAT - GitHub Apps use permissions configured in GitHub) -->
      {#if formData.auth_method !== 'github_app'}
        <FormField label={t('settings.scmProviders.scopes')} helper={t('settings.scmProviders.scopesHelp')}>
          <Input bind:value={formData.scopes} placeholder="repo read:user user:email" />
        </FormField>
      {/if}

      <!-- Workspace Restrictions -->
      <div class="space-y-3">
        <div>
          <span class="text-xs font-medium block mb-1" style="color: var(--ds-text);">{t('settings.scmProviders.workspaceAccess')}</span>
          <BasePicker
            bind:value={formData.workspace_restriction_mode}
            items={workspaceAccessOptions}
            placeholder="Select access mode"
            getValue={(item) => item.value}
            getLabel={(item) => item.label}
          />
        </div>

        {#if formData.workspace_restriction_mode === 'restricted'}
          <div class="space-y-2">
            <WorkspacePicker
              bind:value={allowedWorkspaceIds}
              placeholder="Select allowed workspaces..."
              label={t('settings.scmProviders.allowedWorkspaces')}
            />
            {#if allowedWorkspaceIds.length === 0}
              <div class="text-xs p-2 rounded" style="background-color: var(--ds-background-warning-subtle); color: var(--ds-text-warning);">
                {t('settings.scmProviders.noWorkspacesWarning')}
              </div>
            {/if}
          </div>
        {/if}
      </div>

      <!-- Enabled & Default -->
      <div class="flex items-center space-x-6">
        <Checkbox
          bind:checked={formData.enabled}
          label={t('settings.scmProviders.enabled')}
          size="small"
        />
        <Checkbox
          bind:checked={formData.is_default}
          label={t('settings.scmProviders.default')}
          size="small"
        />
      </div>

      <!-- Test Result -->
      {#if testResult && formData.auth_method !== 'oauth'}
        <AlertBox type={testResult.success ? 'success' : 'error'}>
          {testResult.success ? testResult.message || t('settings.scmProviders.connectionSuccessful') : testResult.error}
        </AlertBox>
      {/if}

      <!-- Actions -->
      <div class="flex justify-between pt-4 border-t" style="border-color: var(--ds-border);">
        <div>
          {#if editingProvider && formData.auth_method !== 'oauth'}
            <Button
              type="button"
              variant="secondary"
              onclick={() => testConnection()}
              disabled={testLoading}
            >
              {#if testLoading}
                <Spinner size="sm" class="mr-2" />
              {:else}
                <TestTube class="w-4 h-4 mr-2" />
              {/if}
              Test Connection
            </Button>
          {/if}
        </div>
        <div class="flex space-x-2">
          <Button type="button" variant="secondary" onclick={closeModals}>
            {t('common.cancel')}
          </Button>
          <Button type="submit" variant="primary" disabled={saving} keyboardHint="⏎" dataTestid="scm-provider-submit">
            {#if saving}
              <Spinner size="sm" class="mr-2" />
            {/if}
            {showCreateModal ? t('common.create') : t('common.save')}
          </Button>
        </div>
      </div>
    </form>
</Modal>
