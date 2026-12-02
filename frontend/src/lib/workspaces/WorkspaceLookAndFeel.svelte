<script>
  import { onMount } from 'svelte';
  import { useDebouncedAction } from '../composables/useDebouncedAction.svelte.js';
  import { workspaces } from '../api/workspaces.js';
  import { attachments } from '../api/misc.js';
  import { navigate } from '../router.js';
  import { workspacePermissions } from '../stores/workspacePermissions.svelte.js';
  import { currentWorkspace, workspacesStore } from '../stores/workspaces.svelte.js';
  import { attachmentStatus } from '../stores/attachmentStatus.svelte.js';
  import { workspaceDataStore } from '../stores/workspaceDataStore.svelte.js';
  import {
    workspaceGradientIndex,
    applyToAllViews as applyToAllViewsStore,
    workspaceBackgroundImageUrl,
    hydrateWorkspaceGradientLayout,
    loadWorkspaceGradient,
  } from '../stores/workspaceGradient.svelte.js';
  import { backgroundPaintStyle, gradients } from '../utils/gradients.js';
  import { workspaceIconMap } from '../utils/icons.js';
  import Palette from '@lucide/svelte/icons/palette';
  import Camera from '@lucide/svelte/icons/camera';
  import Trash2 from '@lucide/svelte/icons/trash-2';
  import Shield from '@lucide/svelte/icons/shield';
  import Package from '@lucide/svelte/icons/package';
  import IconSelector from '../pickers/IconSelector.svelte';
  import BackgroundImageSelector from '../components/BackgroundImageSelector.svelte';
  import GradientPicker from '../components/GradientPicker.svelte';
  import FileInput from '../components/FileInput.svelte';
  import Button from '../components/Button.svelte';
  import PageHeader from '../layout/PageHeader.svelte';
  import StaticViewBackground from '../layout/StaticViewBackground.svelte';
  import Label from '../components/Label.svelte';
  import Card from '../components/Card.svelte';
  import { successToast, errorToast } from '../stores/toasts.svelte.js';
  import { t } from '../stores/i18n.svelte.js';

  let { workspaceId = null } = $props();

  let workspace = $state(null);
  let loading = $state(true);

  // Gradient and background image
  let selectedGradient = $state(0);
  let backgroundImageUrl = $state(null);
  let currentLayout = $state(null);
  let uploadingBackground = $state(false);

  // Identity
  let icon = $state('Package');
  let color = $state('#3b82f6');
  let avatarUrl = $state(null);

  // Avatar upload state
  let uploadingAvatar = $state(false);
  let showAvatarUpload = $state(false);

  // Permission check
  const canAdmin = $derived(workspacePermissions.canAdminWorkspace(workspaceId));

  const iconMap = workspaceIconMap;

  function attachmentUnavailableMessage() {
    return attachmentStatus.unavailableReason === 'unwritable'
      ? t('settings.attachments.pathStatusUnknown')
      : t('workspaceSettings.attachmentsRequired');
  }

  // Background: image takes priority over gradient
  const hasBackgroundImage = $derived(backgroundImageUrl !== null && backgroundImageUrl !== '');
  const hasGradient = $derived(!hasBackgroundImage && selectedGradient > 0 && gradients[selectedGradient]?.value);
  const hasCustomBackground = $derived(hasBackgroundImage || hasGradient);

  // Paint for the shell's stationary background pane; the preview must not
  // scroll away or repaint per frame, so no fixed attachment (WI-2580).
  const backgroundStyle = $derived(
    backgroundPaintStyle({
      imageUrl: hasBackgroundImage ? backgroundImageUrl : null,
      gradient: hasGradient ? gradients[selectedGradient].value : null,
      attachment: 'scroll',
    })
  );

  // Debounced auto-save (cleanup runs automatically on component teardown)
  const debouncedSave = useDebouncedAction(() => save(), 1000);

  onMount(async () => {
    try {
      const [, layout] = await Promise.all([
        workspaceDataStore.initialize(workspaceId),
        loadWorkspaceGradient(workspaceId)
      ]);

      workspace = workspaceDataStore.workspace;
      if (workspace) {
        icon = workspace.icon || 'Package';
        color = workspace.color || '#3b82f6';
        avatarUrl = workspace.avatar_url || null;
      }

      currentLayout = layout;
      if (layout) {
        selectedGradient = layout.gradient ?? 0;
        backgroundImageUrl = layout.backgroundImageUrl ?? null;
      }
    } catch (error) {
      console.error('Failed to load look and feel data:', error);
    } finally {
      loading = false;
    }
  });

  async function save() {
    try {
      const layoutPayload = {
        sections: currentLayout?.sections || [],
        widgets: currentLayout?.widgets || [],
        gradient: selectedGradient,
        applyToAllViews: true,
        backgroundImageUrl: backgroundImageUrl || ''
      };

      await Promise.all([
        workspaces.update(workspaceId, {
          icon,
          color,
          avatar_url: avatarUrl
        }),
        workspaces.updateHomepageLayout(workspaceId, layoutPayload)
      ]);

      // Update currentWorkspace store immediately (no full reload)
      currentWorkspace.patch({
        icon,
        color,
        avatar_url: avatarUrl
      });

      // Also update the workspacesStore so the dropdown shows updated icon/color
      workspacesStore.updateWorkspace(workspaceId, {
        icon,
        color,
        avatar_url: avatarUrl
      });

      // Update gradient and background stores
      workspaceGradientIndex.set(selectedGradient);
      applyToAllViewsStore.set(true);
      workspaceBackgroundImageUrl.set(backgroundImageUrl);
      hydrateWorkspaceGradientLayout(workspaceId, layoutPayload);
    } catch (error) {
      console.error('Failed to save:', error);
      errorToast(t('lookAndFeel.failedToSave', { error: error.message || error }));
    }
  }

  async function handleAvatarUpload(files) {
    if (!files || files.length === 0) return;

    if (!attachmentStatus.enabled) {
      errorToast(attachmentUnavailableMessage());
      return;
    }

    const file = files[0];
    if (!file.type.startsWith('image/')) {
      errorToast(t('workspaceSettings.pleaseSelectImage'));
      return;
    }

    uploadingAvatar = true;
    try {
      const uploadFormData = new FormData();
      uploadFormData.append('file', file);
      uploadFormData.append('entity_id', workspaceId.toString());
      uploadFormData.append('entity_type', 'workspace_avatar');
      uploadFormData.append('category', 'workspace_avatar');

      const uploadResult = await attachments.upload(uploadFormData);

      if (uploadResult && uploadResult.success && uploadResult.avatar_url) {
        avatarUrl = uploadResult.avatar_url;
        showAvatarUpload = false;
        // Optimistic store update so sidebar dropdown reflects change immediately
        workspacesStore.updateWorkspace(workspaceId, { avatar_url: avatarUrl });
        currentWorkspace.patch({ avatar_url: avatarUrl });
        successToast(t('workspaceSettings.avatarUploadedSuccess'));
        save();
      }
    } catch (err) {
      errorToast(t('workspaceSettings.failedToUploadAvatar', { error: err.message || err }));
    } finally {
      uploadingAvatar = false;
    }
  }

  function removeAvatar() {
    avatarUrl = null;
    // Optimistic store update so sidebar dropdown reflects change immediately
    workspacesStore.updateWorkspace(workspaceId, { avatar_url: null });
    currentWorkspace.patch({ avatar_url: null });
    debouncedSave();
  }

  function handleIconChange(event) {
    icon = event.detail.icon;
    color = event.detail.color;
    // Optimistic store update so sidebar dropdown reflects change immediately
    workspacesStore.updateWorkspace(workspaceId, { icon, color });
    currentWorkspace.patch({ icon, color });
    debouncedSave();
  }

  function selectGradient(index) {
    selectedGradient = index;
    // Clear background image when selecting a gradient
    if (index > 0) {
      backgroundImageUrl = null;
      workspaceBackgroundImageUrl.set(null);
    }
    workspaceGradientIndex.set(index);
    applyToAllViewsStore.set(true);
    debouncedSave();
  }

  function selectBackgroundImage(url) {
    backgroundImageUrl = url;
    // Clear gradient when selecting a background image
    selectedGradient = 0;
    workspaceGradientIndex.set(0);
    workspaceBackgroundImageUrl.set(url);
    applyToAllViewsStore.set(true);
    debouncedSave();
  }

  function removeBackgroundImage() {
    backgroundImageUrl = null;
    workspaceBackgroundImageUrl.set(null);
    debouncedSave();
  }

  async function handleBackgroundUpload(files) {
    if (!files?.length) return;

    if (!attachmentStatus.enabled) {
      errorToast(attachmentUnavailableMessage());
      return;
    }

    const [file] = files;
    if (!file.type.startsWith('image/')) {
      errorToast(t('workspaceSettings.pleaseSelectImage'));
      return;
    }

    uploadingBackground = true;
    try {
      const uploadFormData = new FormData();
      uploadFormData.append('file', file);
      uploadFormData.append('entity_id', workspaceId.toString());
      uploadFormData.append('entity_type', 'workspace_background');
      uploadFormData.append('category', 'workspace_background');

      const uploadResult = await attachments.upload(uploadFormData);
      if (uploadResult?.success && uploadResult.background_url) {
        selectBackgroundImage(uploadResult.background_url);
        successToast(t('lookAndFeel.backgroundUploadedSuccess'));
      }
    } catch (err) {
      errorToast(t('lookAndFeel.failedToUploadBackground', { error: err.message || err }));
    } finally {
      uploadingBackground = false;
    }
  }
</script>

{#if loading}
  <Card rounded="xl" shadow padding="spacious">
    <div class="animate-pulse">
      <div class="h-4 rounded w-1/4 mb-4" style="background-color: var(--ds-surface);"></div>
      <div class="h-4 rounded w-3/4" style="background-color: var(--ds-surface);"></div>
    </div>
  </Card>
{:else if !canAdmin}
  <Card rounded="xl" shadow padding="loose">
    <div class="text-center py-8">
      <Shield class="w-12 h-12 mx-auto mb-4 text-ds-icon-warning" />
      <h2 class="text-lg font-semibold mb-2" style="color: var(--ds-text);">{t('workspaceSettings.accessDenied')}</h2>
      <p class="text-sm mb-4" style="color: var(--ds-text-subtle);">{t('workspaceSettings.accessDeniedDescription')}</p>
      <Button href={`/workspaces/${workspaceId}`} variant="primary">
        {t('workspaceSettings.backToWorkspace')}
      </Button>
    </div>
  </Card>
{:else if workspace}
  <StaticViewBackground
    dotGrid={false}
    backgroundStyle={backgroundStyle}
    class="look-and-feel-wrapper"
    testid="workspace-look-and-feel"
  >
  <div class="space-y-6 max-w-4xl">
    <!-- Header -->
    <PageHeader
      icon={Palette}
      title={t('lookAndFeel.title')}
      subtitle={t('lookAndFeel.subtitle')}
      textStyle={hasCustomBackground ? 'color: white;' : ''}
      subtitleStyle={hasCustomBackground ? 'color: rgba(255, 255, 255, 0.8);' : ''}
    />

    <!-- Section: Background & Gradient -->
    <Card rounded="xl" shadow padding="spacious" style="border-color: {hasCustomBackground ? 'transparent' : ''};">
      <h3 class="text-lg font-medium mb-2" style="color: var(--ds-text);">{t('lookAndFeel.gradientTitle')}</h3>
      <p class="text-sm mb-6" style="color: var(--ds-text-subtle);">{t('lookAndFeel.gradientDescription')}</p>

      <!-- Gradient Grid -->
      <div class="mb-6">
        <GradientPicker
          selectedGradient={selectedGradient}
          hasBackgroundImage={hasBackgroundImage}
          onSelect={selectGradient}
        />
      </div>

      <BackgroundImageSelector
        currentImageUrl={backgroundImageUrl}
        onSelectImage={selectBackgroundImage}
        onRemoveImage={removeBackgroundImage}
        onUploadImage={handleBackgroundUpload}
        uploading={uploadingBackground}
        presetAspectRatio="16 / 9"
      />
    </Card>

    <!-- Section 3: Workspace Identity -->
    <Card rounded="xl" shadow padding="spacious" style="border-color: {hasCustomBackground ? 'transparent' : ''};">
      <h3 class="text-lg font-medium mb-2" style="color: var(--ds-text);">{t('lookAndFeel.identityTitle')}</h3>
      <p class="text-sm mb-6" style="color: var(--ds-text-subtle);">{t('lookAndFeel.identityDescription')}</p>

      <div class="grid grid-cols-1 lg:grid-cols-2 gap-8">
        <!-- Icon and Color Selection -->
        <div>
          <IconSelector
            selectedIcon={icon}
            selectedColor={color}
            label={t('workspaceSettings.workspaceIconColor')}
            compact={true}
            onchange={handleIconChange}
          />
        </div>

        <!-- Avatar Upload -->
        <div>
          <Label class="mb-2">{t('workspaceSettings.workspaceAvatar')}</Label>

          <div class="space-y-4">
            {#if avatarUrl}
              <div class="flex items-center gap-4 p-4 rounded border" style="border-color: var(--ds-border); background-color: var(--ds-surface-raised);">
                <img src={avatarUrl} alt="Workspace avatar" class="w-16 h-16 rounded object-cover" />
                <div class="flex-1">
                  <div class="text-sm font-medium" style="color: var(--ds-text);">{t('workspaceSettings.customAvatar')}</div>
                  <div class="text-xs" style="color: var(--ds-text-subtle);">{t('workspaceSettings.imageUploadedSuccessfully')}</div>
                </div>
                <Button
                  variant="default"
                  size="sm"
                  onclick={removeAvatar}
                  icon={Trash2}
                >
                  {t('workspaceSettings.remove')}
                </Button>
              </div>
            {:else}
              {@const SelectedIcon = iconMap[icon] || Package}
              <div class="flex items-center gap-4 p-4 rounded border" style="border-color: var(--ds-border); background-color: var(--ds-surface-raised);">
                <div class="w-16 h-16 rounded flex items-center justify-center" style="background-color: {color};">
                  <SelectedIcon size={32} color="white" />
                </div>
                <div class="flex-1">
                  <div class="text-sm font-medium" style="color: var(--ds-text);">{t('workspaceSettings.defaultIcon')}</div>
                  <div class="text-xs" style="color: var(--ds-text-subtle);">{t('workspaceSettings.usingSelectedIconColor')}</div>
                </div>
              </div>
            {/if}

            <div>
              <Button
                variant="default"
                size="sm"
                onclick={() => showAvatarUpload = !showAvatarUpload}
                icon={Camera}
                disabled={!attachmentStatus.enabled}
              >
                {avatarUrl ? t('workspaceSettings.changeAvatar') : t('workspaceSettings.uploadAvatar')}
              </Button>
              {#if !attachmentStatus.enabled}
                <p class="text-xs mt-1" style="color: var(--ds-text-warning);">
                  {attachmentUnavailableMessage()}
                </p>
              {/if}
            </div>

            {#if showAvatarUpload && attachmentStatus.enabled}
              <div class="p-4 rounded border" style="border-color: var(--ds-border); background-color: var(--ds-surface-raised);">
                <FileInput
                  accept="image/*"
                  onchange={(e) => handleAvatarUpload(e.currentTarget.files)}
                  disabled={uploadingAvatar}
                  class="block w-full text-sm text-ds-text-subtle file:mr-4 file:py-2 file:px-4 file:rounded-md file:border-0 file:text-sm file:font-medium file:bg-ds-background-neutral file:text-ds-text-link hover:file:bg-ds-background-neutral-hovered disabled:opacity-50"
                />
                {#if uploadingAvatar}
                  <div class="mt-2 text-sm text-ds-interactive">{t('workspaceSettings.uploading')}</div>
                {/if}
                <p class="text-xs mt-2" style="color: var(--ds-text-subtle);">
                  {t('workspaceSettings.uploadRecommendation')}
                </p>
              </div>
            {/if}
          </div>

          <p class="text-xs mt-3" style="color: var(--ds-text-subtle);">
            {t('workspaceSettings.avatarOrIconNote')}
          </p>
        </div>
      </div>
    </Card>

  </div>
  </StaticViewBackground>
{:else}
  <div class="rounded-xl p-6 border shadow-sm" style="background-color: var(--ds-surface-raised); border-color: var(--ds-border);">
    <p class="text-center" style="color: var(--ds-text-subtle);">{t('workspaceSettings.workspaceNotFound')}</p>
  </div>
{/if}

<style>
  :global(.look-and-feel-wrapper) {
    width: 100%;
    min-height: 100vh;
    position: relative;
  }

</style>
