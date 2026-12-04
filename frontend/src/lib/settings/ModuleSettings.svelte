<script>
  import { onMount } from 'svelte';
  import StateDisplay from '../components/StateDisplay.svelte';
  import Bot from '@lucide/svelte/icons/bot';
  import CheckSquare from '@lucide/svelte/icons/square-check';
  import Puzzle from '@lucide/svelte/icons/puzzle';
  import Upload from '@lucide/svelte/icons/upload';
  import RefreshCw from '@lucide/svelte/icons/refresh-cw';
  import Trash2 from '@lucide/svelte/icons/trash-2';
  import ToggleLeft from '@lucide/svelte/icons/toggle-left';
  import ToggleRight from '@lucide/svelte/icons/toggle-right';
  import Package from '@lucide/svelte/icons/package';
  import { moduleSettings } from '../stores/moduleSettings.js';
  import Toggle from '../components/Toggle.svelte';
  import Button from '../components/Button.svelte';
  import PageHeader from '../layout/PageHeader.svelte';
  import AlertBox from '../components/AlertBox.svelte';
  import Panel from '../components/Panel.svelte';
  import { getSecuritySettings } from '../api/admin.js';
  import { invalidateExtensions } from '../stores/extensions.svelte.js';
  import { fetchAPI } from '../api/core.js';
  import { t } from '../stores/i18n.svelte.js';
  import { surfaceError } from '../stores/toasts.svelte.js';
  import { confirm } from '../composables/useConfirm.js';
  import DescriptionText from '../components/DescriptionText.svelte';
  import EmptyState from '../components/EmptyState.svelte';
  import FileInput from '../components/FileInput.svelte';
  import CopyButton from '../components/CopyButton.svelte';

  let saving = $state(false);
  let error = $state('');
  let successMessage = $state('');

  // Plugin management
  let plugins = $state([]);
  let loadingPlugins = $state(false);
  let uploadingPlugin = $state(false);
  let selectedFile = $state(null);
  let selectedManifest = $state(null);
  let dragActive = $state(false);
  let fileInput = $state(null);
  let manifestInput = $state(null);
  let licenseInput = $state(null);
  let selectedLicense = $state(null);
  let instanceId = $state('');

  // Local toggle state
  let testManagementEnabled = $state(false);
  let workspaceManagedAgents = $state(true);
  let initialLoad = $state(true);

  // Plugin system state (from server startup flag)
  let pluginsDisabled = $state(false);

  // Sync toggle state with store when loaded
  $effect(() => {
    if ($moduleSettings.loaded && initialLoad) {
      testManagementEnabled = $moduleSettings.test_management_enabled;
      workspaceManagedAgents = $moduleSettings.workspace_managed_agents ?? true;
      initialLoad = false;
    }
  });

  onMount(() => {
    moduleSettings.ensureLoaded().then(() => {
      initialLoad = false; // Enable auto-save after initial load
    });
    loadPlugins();
    loadSecuritySettings();
    loadInstanceID();
  });

  async function loadInstanceID() {
    try {
      const data = await fetchAPI('/plugins/instance-id');
      instanceId = data?.instance_id || '';
    } catch (err) {
      surfaceError(err, { context: 'loadInstanceId' });
    }
  }

  function handleLicenseSelect(event) {
    const files = event.target.files;
    if (files.length > 0) {
      selectedLicense = files[0];
    }
  }

  async function loadSecuritySettings() {
    try {
      const settings = await getSecuritySettings();
      pluginsDisabled = settings.plugins_disabled ?? false;
    } catch (err) {
      surfaceError(err, { context: 'loadSecuritySettings' });
    }
  }
  
  // Plugin management functions
  async function loadPlugins() {
    loadingPlugins = true;
    try {
      const data = await fetchAPI('/plugins');
      plugins = Array.isArray(data) ? data : [];
    } catch (err) {
      surfaceError(err, { context: 'loadPlugins' });
      plugins = [];
    } finally {
      loadingPlugins = false;
    }
  }
  
  function handleFileDrop(event) {
    event.preventDefault();
    dragActive = false;
    
    const files = event.dataTransfer.files;
    if (files.length > 0) {
      selectedFile = files[0];
      // Check if there's a manifest.json as well
      for (let i = 1; i < files.length; i++) {
        if (files[i].name === 'manifest.json') {
          selectedManifest = files[i];
          break;
        }
      }
    }
  }
  
  function handleFileSelect(event) {
    const files = event.target.files;
    if (files.length > 0) {
      selectedFile = files[0];
    }
  }
  
  function handleManifestSelect(event) {
    const files = event.target.files;
    if (files.length > 0) {
      selectedManifest = files[0];
    }
  }
  
  async function uploadPlugin() {
    if (!selectedFile) {
      error = t('settings.modules.pleaseSelectPlugin');
      return;
    }

    if (selectedFile.name.endsWith('.wasm') && !selectedManifest) {
      error = t('settings.modules.wasmNeedsManifest');
      return;
    }

    uploadingPlugin = true;
    error = '';

    const formData = new FormData();
    formData.append('plugin', selectedFile);
    if (selectedManifest) {
      formData.append('manifest', selectedManifest);
    }
    if (selectedLicense) {
      formData.append('license', selectedLicense);
    }

    try {
      const response = await fetch('/api/plugins/upload', {
        method: 'POST',
        credentials: 'same-origin',
        body: formData
      });

      if (!response.ok) {
        const errorData = await response.text();
        throw new Error(errorData || 'Upload failed');
      }

      successMessage = t('settings.modules.pluginUploadedSuccess');
      selectedFile = null;
      selectedManifest = null;
      selectedLicense = null;
      invalidateExtensions();
      await loadPlugins();

      setTimeout(() => {
        successMessage = '';
      }, 3000);
    } catch (err) {
      error = t('settings.modules.failedToUpload', { error: err.message });
    } finally {
      uploadingPlugin = false;
    }
  }
  
  async function togglePlugin(plugin) {
    try {
      await fetchAPI(`/plugins/${plugin.name}/toggle`, {
        method: 'PUT',
        body: JSON.stringify({ enabled: !plugin.enabled })
      });
      invalidateExtensions();
      await loadPlugins();
    } catch (err) {
      surfaceError(err, { context: `togglePlugin:${plugin.name}` });
    }
  }
  
  async function reloadPlugin(plugin) {
    try {
      await fetchAPI(`/plugins/${plugin.name}/reload`, {
        method: 'POST'
      });

      successMessage = t('settings.modules.pluginReloadedSuccess', { name: plugin.name });
      invalidateExtensions();
      await loadPlugins();
      setTimeout(() => successMessage = '', 3000);
    } catch (err) {
      error = t('settings.modules.failedToReload', { error: err.message });
    }
  }

  async function deletePlugin(plugin) {
    const confirmed = await confirm({
      title: t('common.delete'),
      message: t('settings.modules.confirmDeletePlugin', { name: plugin.name }),
      confirmText: t('common.delete'),
      cancelText: t('common.cancel'),
      variant: 'danger'
    });
    if (!confirmed) return;

    try {
      await fetchAPI(`/plugins/${plugin.name}`, {
        method: 'DELETE'
      });

      successMessage = t('settings.modules.pluginDeletedSuccess', { name: plugin.name });
      invalidateExtensions();
      await loadPlugins();
      setTimeout(() => successMessage = '', 3000);
    } catch (err) {
      error = t('settings.modules.failedToDelete', { error: err.message });
    }
  }

  async function saveSettings() {
    saving = true;
    error = '';
    successMessage = '';

    try {
      const newSettings = {
        time_tracking_enabled: true, // Always enabled
        test_management_enabled: testManagementEnabled,
        workspace_managed_agents: workspaceManagedAgents,
      };

      await moduleSettings.update(newSettings);
      successMessage = t('settings.modules.settingsSavedSuccess');

      // Clear success message after 3 seconds
      setTimeout(() => {
        successMessage = '';
      }, 3000);
    } catch (err) {
      error = t('settings.modules.failedToSave');
      surfaceError(err, { context: 'saveModuleSettings' });
    } finally {
      saving = false;
    }
  }

  async function autoSave() {
    if (saving) return; // Prevent concurrent saves

    try {
      saving = true;
      error = '';

      const newSettings = {
        time_tracking_enabled: true, // Always enabled
        test_management_enabled: testManagementEnabled,
        workspace_managed_agents: workspaceManagedAgents,
      };

      await moduleSettings.update(newSettings);
    } catch (err) {
      error = t('settings.modules.failedToSave');
      surfaceError(err, { context: 'autoSaveModuleSettings' });
    } finally {
      saving = false;
    }
  }

</script>

<PageHeader
  icon={Puzzle}
  title={t('settings.modules.title')}
  subtitle={t('settings.modules.subtitle')}
/>

  {#if $moduleSettings.loading}
    <StateDisplay type="loading" />
  {:else}
    <!-- Success Message -->
    {#if successMessage}
      <div class="mb-6">
        <AlertBox type="success">{successMessage}</AlertBox>
      </div>
    {/if}

    <!-- Error Message -->
    {#if error}
      <div class="mb-6">
        <AlertBox type="error">{error}</AlertBox>
      </div>
    {/if}

    <div class="space-y-6">
      <!-- Test Management Module -->
      <Panel padding="spacious">
        <div class="flex items-center justify-between">
          <div class="flex items-center gap-3">
            <CheckSquare class="w-5 h-5" style="color: var(--ds-text-subtle);" />
            <div>
              <h3 class="text-lg font-medium" style="color: var(--ds-text);">{t('testing.title')}</h3>
              <p class="text-sm mt-1" style="color: var(--ds-text-subtle);">
                {t('testing.subtitle')}
              </p>
            </div>
          </div>
          <Toggle
            bind:checked={testManagementEnabled}
            onchange={autoSave}
            dataTestid="module-test-management-toggle"
          />
        </div>
      </Panel>

      <Panel padding="spacious">
        <div class="flex items-center justify-between gap-4">
          <div class="flex items-center gap-3">
            <Bot class="w-5 h-5" style="color: var(--ds-text-subtle);" />
            <div>
              <h3 class="text-lg font-medium" style="color: var(--ds-text);">Workspace-Managed Agents</h3>
              <p class="text-sm mt-1" style="color: var(--ds-text-subtle);">
                Allow workspace admins to create agent identities owned by their workspace. Existing agents remain available when disabled; new agents can instead use enabled centralized service identities.
              </p>
            </div>
          </div>
          <Toggle
            bind:checked={workspaceManagedAgents}
            dataTestid="workspace-managed-agents-toggle"
            onchange={autoSave}
          />
        </div>
      </Panel>

    </div>

    <!-- Plugin Management Section -->
    <div class="mt-8">
      <h2 class="text-xl font-semibold mb-4 flex items-center gap-2" style="color: var(--ds-text);">
        <Package class="w-5 h-5" />
        {t('settings.modules.plugins')}
      </h2>

      {#if pluginsDisabled}
        <!-- Plugins Disabled Notice -->
        <div class="mb-4">
          <AlertBox variant="info" message={t('settings.modules.pluginsDisabledMessage')} />
        </div>
      {:else}
        <!-- Instance ID (plugin licensing) -->
        <div
          class="mb-4 rounded-lg border p-4"
          style="border-color: var(--ds-border); background: var(--ds-background-neutral);"
          data-testid="plugins-instance-id"
        >
          <div class="flex flex-wrap items-center justify-between gap-3">
            <div>
              <p class="text-sm font-medium" style="color: var(--ds-text);">
                {t('settings.modules.instanceId')}
              </p>
              <p class="mt-0.5 text-xs" style="color: var(--ds-text-subtle);">
                {t('settings.modules.instanceIdDescription')}
              </p>
            </div>
            <div class="flex items-center gap-2">
              <code
                class="rounded px-2 py-1 text-sm font-mono"
                style="background: var(--ds-surface-raised); border: 1px solid var(--ds-border); color: var(--ds-text);"
              >
                {instanceId || '…'}
              </code>
              {#if instanceId}
                <CopyButton text={instanceId} />
              {/if}
            </div>
          </div>
        </div>

        <!-- Plugin Upload -->
        <div class="mb-4">
          <Panel padding="spacious">
          <h3 class="text-lg font-medium mb-4" style="color: var(--ds-text);">{t('settings.modules.uploadPlugin')}</h3>

          <!-- Drag and Drop Area -->
          <!-- svelte-ignore a11y_no_static_element_interactions -->
          <div
            class="border-2 border-dashed rounded p-8 text-center transition-colors drop-zone"
            class:drop-zone-active={dragActive}
            ondrop={handleFileDrop}
            ondragover={(e) => { e.preventDefault(); dragActive = true; }}
            ondragleave={(e) => { e.preventDefault(); dragActive = false; }}
          >
            <Upload class="w-12 h-12 mx-auto mb-4" style="color: var(--ds-text-subtle);" />
            <p class="text-sm mb-2" style="color: var(--ds-text);">
              {t('settings.modules.dropOrSelect')}
            </p>
            <p class="text-xs mb-4" style="color: var(--ds-text-subtle);">
              {t('settings.modules.supportedFormats')}
            </p>
            <FileInput
              accept=".wasm,.zip"
              onchange={handleFileSelect}
              class="hidden"
              bind:inputRef={fileInput}
            />
            <Button variant="primary" onclick={() => fileInput?.click()}>
              {t('common.select')}
            </Button>

            {#if selectedFile}
              <p class="mt-4 text-sm" style="color: var(--ds-text-subtle);">
                Selected: {selectedFile.name}
              </p>
            {/if}

            {#if selectedFile && selectedFile.name.endsWith('.zip')}
              <div class="mt-4">
                <FileInput
                  accept=".license,.txt,.token"
                  onchange={handleLicenseSelect}
                  class="hidden"
                  bind:inputRef={licenseInput}
                />
                <Button variant="primary" size="sm" onclick={() => licenseInput?.click()}>
                  {selectedLicense ? t('settings.modules.changeLicense') : t('settings.modules.chooseLicense')}
                </Button>
                {#if selectedLicense}
                  <p class="mt-2 text-xs" style="color: var(--ds-text-success);">
                    ✓ {t('settings.modules.licenseSelected', { name: selectedLicense.name })}
                  </p>
                {:else}
                  <p class="mt-2 text-xs" style="color: var(--ds-text-subtle);">
                    {t('settings.modules.licenseOptional')}
                  </p>
                {/if}
              </div>
            {/if}

            {#if selectedFile && selectedFile.name.endsWith('.wasm')}
              <div class="mt-4">
                <AlertBox type="warning">
                  <p class="text-sm mb-2 font-medium">
                    {t('settings.modules.wasmManifestRequired')}
                  </p>
                  <p class="text-xs mb-3">
                    {t('settings.modules.wasmManifestRequiredDesc')}
                  </p>
                  <FileInput
                    accept=".json"
                    onchange={handleManifestSelect}
                    class="hidden"
                    bind:inputRef={manifestInput}
                  />
                  <Button variant="primary" size="sm" onclick={() => manifestInput?.click()}>
                    {selectedManifest ? t('settings.modules.changeManifest') : t('settings.modules.chooseManifest')}
                  </Button>
                  {#if selectedManifest}
                    <p class="mt-2 text-xs" style="color: var(--ds-text-success);">
                      ✓ {t('settings.modules.manifestSelected', { name: selectedManifest.name })}
                    </p>
                  {/if}
                </AlertBox>
              </div>
            {/if}
          </div>

          {#if selectedFile}
            <div class="mt-4">
              <Button
                variant="primary"
                onclick={uploadPlugin}
                disabled={uploadingPlugin}
              >
                {uploadingPlugin ? t('common.uploading') : t('common.upload')}
              </Button>
            </div>
          {/if}
          </Panel>
        </div>
      {/if}

      <!-- Installed Plugins -->
      <Panel padding="spacious">
        <h3 class="text-lg font-medium mb-4" style="color: var(--ds-text);">{t('settings.modules.installedPlugins')}</h3>

        {#if loadingPlugins}
          <StateDisplay type="loading" />
        {:else if plugins.length === 0}
          <EmptyState icon={Puzzle} title={t('settings.modules.noPluginsInstalled')} />
        {:else}
          <div class="divide-y" style="border-color: var(--ds-border);">
            {#each plugins as plugin}
              <div class="py-4 first:pt-0 last:pb-0" style="border-color: var(--ds-border);">
                <div class="flex items-start justify-between">
                  <div class="flex-1">
                    <h4 class="font-medium" style="color: var(--ds-text);">
                      {plugin.name} <span class="text-sm" style="color: var(--ds-text-subtle);">v{plugin.version}</span>
                    </h4>
                    {#if plugin.description}
                      <p class="text-sm mt-1" style="color: var(--ds-text-subtle);">{plugin.description}</p>
                    {/if}
                    {#if plugin.author}
                      <DescriptionText>{t('settings.modules.by')} {plugin.author}</DescriptionText>
                    {/if}

                    {#if plugin.routes && plugin.routes.length > 0}
                      <div class="mt-3">
                        <p class="text-xs font-medium mb-1" style="color: var(--ds-text-subtle);">{t('settings.modules.registeredRoutes')}:</p>
                        <div class="space-y-1">
                          {#each plugin.routes as route, routeIndex}
                            <div class="text-xs font-mono rounded px-2 py-1" style="background-color: var(--ds-interactive-subtle); color: var(--ds-text);">
                              <span class="font-semibold">{route.method || 'ANY'}</span> /api/plugins/{plugin.name}{route.path}
                              {#if route.auth}
                                <span
                                  class="ml-2 px-1.5 py-0.5 rounded text-[10px] font-sans font-medium uppercase align-middle"
                                  data-testid={`plugin-route-auth-${plugin.name}-${routeIndex}`}
                                  data-auth={route.auth}
                                  style={route.auth === 'none'
                                    ? 'background-color: var(--ds-accent-red-subtle); color: var(--ds-accent-red);'
                                    : 'background-color: var(--ds-background-neutral); color: var(--ds-text-subtle);'}
                                >
                                  {t(`settings.modules.routeAuth_${route.auth}`)}
                                </span>
                              {/if}
                              {#if route.description}
                                <span class="ml-2" style="color: var(--ds-text-subtle);">- {route.description}</span>
                              {/if}
                            </div>
                          {/each}
                        </div>
                      </div>
                    {/if}

                    {#if plugin.requested_permissions && plugin.requested_permissions.length > 0}
                      <div class="mt-3">
                        <p class="text-xs font-medium mb-1" style="color: var(--ds-text-subtle);">{t('settings.modules.hostFunctionPermissions')}:</p>
                        <div class="flex flex-wrap gap-1">
                          {#each plugin.requested_permissions as permission, permissionIndex}
                            {@const granted = (plugin.effective_permissions || []).includes(permission)}
                            <span
                              class="text-xs font-mono rounded px-2 py-1"
                              data-testid={`plugin-permission-${plugin.name}-${permissionIndex}`}
                              data-permission={permission}
                              data-granted={granted}
                              title={granted ? t('settings.modules.permissionGranted') : t('settings.modules.permissionDenied')}
                              style={granted
                                ? 'background-color: var(--ds-background-neutral); color: var(--ds-text);'
                                : 'background-color: var(--ds-accent-red-subtle); color: var(--ds-accent-red);'}
                            >
                              {permission}
                            </span>
                          {/each}
                        </div>
                        {#if (plugin.effective_permissions || []).length < plugin.requested_permissions.length}
                          <p class="text-xs mt-1" style="color: var(--ds-accent-red);">{t('settings.modules.permissionsDeniedNote')}</p>
                        {/if}
                      </div>
                    {/if}
                  </div>

                  {#if !pluginsDisabled}
                    <div class="flex items-center gap-2 ml-4">
                      <button
                        onclick={() => togglePlugin(plugin)}
                        class="p-2 rounded plugin-action-btn"
                        title={plugin.enabled ? t('common.disable') : t('common.enable')}
                      >
                        {#if plugin.enabled}
                          <ToggleRight class="w-5 h-5" style="color: var(--ds-text-success);" />
                        {:else}
                          <ToggleLeft class="w-5 h-5" style="color: var(--ds-icon-subtle);" />
                        {/if}
                      </button>

                      <button
                        onclick={() => reloadPlugin(plugin)}
                        class="p-2 rounded plugin-action-btn"
                        title={t('common.reload')}
                      >
                        <RefreshCw class="w-4 h-4" style="color: var(--ds-text-subtle);" />
                      </button>

                      <Button
                        variant="danger-ghost"
                        size="small"
                        icon={Trash2}
                        onclick={() => deletePlugin(plugin)}
                        title={t('common.delete')}
                      ></Button>
                    </div>
                  {/if}
                </div>
              </div>
            {/each}
          </div>
        {/if}
      </Panel>
    </div>


    <!-- Information Notice -->
    <div class="mt-6">
      <AlertBox type="info">
        {t('settings.modules.moduleSettingsNote')}
      </AlertBox>
    </div>
  {/if}

<style>
  .drop-zone {
    border-color: var(--ds-border);
  }

  .drop-zone-active {
    border-color: var(--ds-border-focused);
    background-color: var(--ds-background-selected);
  }

  .plugin-action-btn:hover {
    background-color: var(--ds-background-neutral-hovered);
  }
</style>
