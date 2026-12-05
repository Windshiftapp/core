<script>
  import { onMount } from 'svelte';
  import ArrowLeft from '@lucide/svelte/icons/arrow-left';
  import Globe from '@lucide/svelte/icons/globe';
  import KeyRound from '@lucide/svelte/icons/key-round';
  import Plus from '@lucide/svelte/icons/plus';
  import Trash2 from '@lucide/svelte/icons/trash-2';
  import ShieldCheck from '@lucide/svelte/icons/shield-check';
  import X from '@lucide/svelte/icons/x';
  import { portalCustomizationStore as portalStore } from '../stores/portal.svelte.js';
  import { portalAuthStore } from '../stores/portalAuth.svelte.js';
  import { t, i18n, SUPPORTED_LOCALES } from '../stores/i18n.svelte.js';
  import { portalAuth, portalPasskey } from '../api/portal.js';
  import { confirm } from '../composables/useConfirm.js';
  import { navigate } from '../router.js';
  import {
    isWebAuthnSupported,
    prepareCredentialCreationOptions,
    processCredentialCreationResponse,
    getWebAuthnErrorMessage,
  } from '../utils/webauthn-utils.js';
  import Button from '../components/Button.svelte';
  import Input from '../components/Input.svelte';
  import AlertBox from '../components/AlertBox.svelte';
  import FormField from '../components/FormField.svelte';
  import BasePicker from '../pickers/BasePicker.svelte';
  import ModalBackdrop from '../components/ModalBackdrop.svelte';
  import PageHeader from '../layout/PageHeader.svelte';
  import { formatInstant } from '../utils/dateFormatter.js';

  let credentials = $state([]);
  let loadingCredentials = $state(false);
  let listError = $state('');
  let actionError = $state('');

  let showAddModal = $state(false);
  let newCredentialName = $state('');
  let registering = $state(false);

  let removingId = $state(null);

  // Browser support for passkeys (recomputed client-side).
  let passkeySupported = $state(false);
  $effect(() => {
    if (typeof window !== 'undefined') {
      passkeySupported = isWebAuthnSupported();
    }
  });

  let slug = $derived(portalStore.currentSlug);

  const languages = SUPPORTED_LOCALES.map((locale) => ({ value: locale.code, label: locale.name }));
  let selectedLanguage = $state('en');
  let savingLanguage = $state(false);
  let languageSaved = $state(false);
  let languageError = $state('');
  let hydratedLanguage = '';

  $effect(() => {
    const customer = $portalAuthStore.customer;
    const key = `${customer?.id ?? ''}:${customer?.language || i18n.locale || 'en'}`;
    if (key === hydratedLanguage) return;
    hydratedLanguage = key;
    selectedLanguage = customer?.language || i18n.locale || 'en';
  });

  async function saveLanguage() {
    if (!slug) return;
    savingLanguage = true;
    languageSaved = false;
    languageError = '';
    try {
      const updated = await portalAuth.updateCurrentCustomer(slug, { language: selectedLanguage });
      const savedLanguage = updated?.language || selectedLanguage;
      portalAuthStore.patchCustomer({ language: savedLanguage });
      await i18n.setLocale(savedLanguage);
      languageSaved = true;
    } catch (err) {
      languageError = err?.message || 'Failed to save language';
    } finally {
      savingLanguage = false;
    }
  }

  onMount(async () => {
    await loadCredentials();
  });

  async function loadCredentials() {
    if (!slug) return;
    loadingCredentials = true;
    listError = '';
    try {
      const result = await portalPasskey.list(slug);
      credentials = Array.isArray(result) ? result : [];
      portalAuthStore.setPasskeyCount(credentials.length);
    } catch (err) {
      listError = err?.message || 'Failed to load passkeys';
    } finally {
      loadingCredentials = false;
    }
  }

  function openAddModal() {
    newCredentialName = '';
    actionError = '';
    showAddModal = true;
  }

  function closeAddModal() {
    if (registering) return;
    showAddModal = false;
    newCredentialName = '';
    actionError = '';
  }

  async function handleRegister(e) {
    e?.preventDefault?.();
    const name = newCredentialName.trim();
    if (!name) {
      actionError = 'Please give this passkey a name.';
      return;
    }
    if (!passkeySupported) {
      actionError = 'Passkeys are not supported in this browser.';
      return;
    }
    registering = true;
    actionError = '';
    try {
      const startResponse = await portalPasskey.startRegistration(slug, name);
      const creationOptions = prepareCredentialCreationOptions(startResponse);
      const credential = await navigator.credentials.create(creationOptions);
      if (!credential) throw new Error('No credential returned from authenticator');
      const processed = processCredentialCreationResponse(/** @type {any} */ (credential));
      await portalPasskey.completeRegistration(slug, {
        sessionId: startResponse.sessionId,
        credentialName: name,
        response: processed,
      });
      showAddModal = false;
      newCredentialName = '';
      await loadCredentials();
    } catch (err) {
      actionError = getWebAuthnErrorMessage(err);
    } finally {
      registering = false;
    }
  }

  async function handleRemove(credential) {
    const ok = await confirm({
      message: `Remove passkey "${credential.credential_name}"? You won't be able to sign in with this device anymore.`,
      confirmText: 'Remove',
    });
    if (!ok) return;
    removingId = credential.id;
    actionError = '';
    try {
      await portalPasskey.remove(slug, credential.id);
      await loadCredentials();
    } catch (err) {
      actionError = err?.message || 'Failed to remove passkey';
    } finally {
      removingId = null;
    }
  }

  function formatDate(value) {
    return formatInstant(value, 'UTC', {
      year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit'
    });
  }

  function backToPortal() {
    if (slug) navigate(`/portal/${slug}`);
  }
</script>

<div class="max-w-4xl">
  <button
    onclick={backToPortal}
    class="flex items-center gap-2 text-sm mb-6 hover:underline"
    style="color: var(--ds-text-link);"
  >
    <ArrowLeft class="w-4 h-4" />
    {t('portal.backToPortal') || 'Back to portal'}
  </button>

  <PageHeader
    title={t('portal.profileTitle') || 'Profile'}
    subtitle={t('portal.profileSubtitle') || 'Manage how you sign in to this portal.'}
  />

  <!-- Profile section -->
  <section
    class="pt-7 mt-7 border-t"
    style="border-color: var(--ds-border);"
  >
    <h2 class="text-lg font-semibold mb-4" style="color: var(--ds-text);">
      {t('portal.profileSection') || 'Account'}
    </h2>
    {#if $portalAuthStore.customer}
      <dl class="grid grid-cols-1 sm:grid-cols-3 gap-y-3 text-sm">
        <dt style="color: var(--ds-text-subtle);">{t('common.name') || 'Name'}</dt>
        <dd class="sm:col-span-2" style="color: var(--ds-text);">
          {$portalAuthStore.customer.name || '—'}
        </dd>
        <dt style="color: var(--ds-text-subtle);">{t('common.email') || 'Email'}</dt>
        <dd class="sm:col-span-2" style="color: var(--ds-text);">
          {$portalAuthStore.customer.email}
        </dd>
      </dl>
    {:else}
      <p class="text-sm" style="color: var(--ds-text-subtle);">
        {t('portal.notSignedIn') || 'Not signed in.'}
      </p>
    {/if}
  </section>

  <!-- Language preference section -->
  <section
    class="pt-8 mt-8 border-t"
    style="border-color: var(--ds-border);"
  >
    <h2 class="text-lg font-semibold flex items-center gap-2 mb-1" style="color: var(--ds-text);">
      <Globe class="w-5 h-5" />
      {t('portal.languageTitle') || 'Language'}
    </h2>
    <p class="text-sm mb-4" style="color: var(--ds-text-subtle);">
      {t('portal.languageSubtitle') ||
        'Choose the language for this portal and the emails you receive.'}
    </p>

    {#if languageError}
      <AlertBox variant="error" class="mb-4" message={languageError} />
    {/if}

    <div class="max-w-sm">
      <FormField label={t('portal.languageLabel') || 'Language'} id="portal-language">
        <BasePicker
          id="portal-language"
          bind:value={selectedLanguage}
          items={languages}
          placeholder={t('portal.languageLabel') || 'Language'}
          disabled={!$portalAuthStore.customer || savingLanguage}
          getValue={(item) => item.value}
          getLabel={(item) => item.label}
        />
      </FormField>
    </div>

    <div class="mt-4 flex items-center gap-4">
      <Button
        variant="primary"
        onclick={saveLanguage}
        disabled={!$portalAuthStore.customer || savingLanguage}
        dataTestid="portal-language-save"
      >
        {savingLanguage ? t('common.saving') : t('common.save')}
      </Button>
      {#if languageSaved}
        <AlertBox variant="success" message={t('portal.languageSaved') || 'Language updated'} />
      {/if}
    </div>
  </section>

  <!-- Security / passkeys section -->
  <section
    class="pt-8 mt-8 border-t"
    style="border-color: var(--ds-border);"
  >
    <div class="flex flex-col sm:flex-row sm:items-start justify-between gap-4 mb-1">
      <div>
        <h2 class="text-lg font-semibold flex items-center gap-2" style="color: var(--ds-text);">
          <ShieldCheck class="w-5 h-5" />
          {t('portal.passkeysTitle') || 'Passkeys'}
        </h2>
        <p class="text-sm mt-1" style="color: var(--ds-text-subtle);">
          {t('portal.passkeysSubtitle') ||
            'Sign in faster and more securely without an email link.'}
        </p>
      </div>
      {#if passkeySupported}
        <Button
          variant="primary"
          icon={Plus}
          onclick={openAddModal}
          disabled={loadingCredentials}
          dataTestid="portal-add-passkey"
        >
          {t('portal.addPasskey') || 'Add a passkey'}
        </Button>
      {/if}
    </div>

    {#if !passkeySupported}
      <AlertBox
        variant="warning"
        class="mt-4"
        message={t('portal.passkeysUnsupported') ||
          'Your browser does not support passkeys. Use a recent version of Chrome, Safari, Edge, or Firefox.'}
      />
    {/if}

    {#if listError}
      <AlertBox variant="error" class="mt-4" message={listError} />
    {/if}
    {#if actionError && !showAddModal}
      <AlertBox variant="error" class="mt-4" message={actionError} />
    {/if}

    {#if loadingCredentials}
      <p class="text-sm mt-4" style="color: var(--ds-text-subtle);">
        {t('common.loading') || 'Loading…'}
      </p>
    {:else if credentials.length === 0}
      <div class="mt-6 py-5 flex items-start gap-3">
        <KeyRound class="w-5 h-5 mt-0.5" style="color: var(--ds-text-subtle);" />
        <div>
          <h3 class="font-medium" style="color: var(--ds-text);">No passkeys yet</h3>
          <p class="text-sm mt-1" style="color: var(--ds-text-subtle);">
            Add a passkey to sign in without waiting for an email link.
          </p>
        </div>
      </div>
    {:else}
      <ul class="mt-4 divide-y" style="border-color: var(--ds-border);" data-testid="portal-passkey-list">
        {#each credentials as cred (cred.id)}
          <li class="py-3 flex items-center justify-between gap-4">
            <div class="min-w-0">
              <div class="font-medium truncate" style="color: var(--ds-text);">
                {cred.credential_name}
              </div>
              <div class="text-xs" style="color: var(--ds-text-subtle);">
                {t('portal.passkeyAdded') || 'Added'}
                {formatDate(cred.created_at)}
                {#if cred.last_used_at}
                  · {t('portal.passkeyLastUsed') || 'last used'}
                  {formatDate(cred.last_used_at)}
                {/if}
              </div>
            </div>
            <button
              type="button"
              class="p-2 rounded hover:bg-ds-danger-subtle transition-colors disabled:opacity-50"
              style="color: var(--ds-text-danger, #b91c1c);"
              disabled={removingId === cred.id}
              onclick={() => handleRemove(cred)}
              aria-label={t('common.remove') || 'Remove'}
            >
              <Trash2 class="w-4 h-4" />
            </button>
          </li>
        {/each}
      </ul>
    {/if}
  </section>
</div>

<!-- Add passkey modal -->
<ModalBackdrop
  show={showAddModal}
  closeOnClick={!registering}
  closeOnEscape={!registering}
  onclose={closeAddModal}
>
  <div
    class="relative w-full max-w-md rounded-lg shadow-2xl overflow-hidden"
    style="background-color: var(--ds-surface-card);"
  >
    <button
      type="button"
      onclick={closeAddModal}
      class="absolute top-3 right-3 p-2 rounded hover:bg-black/5 transition-colors"
      aria-label={t('aria.close')}
      disabled={registering}
    >
      <X class="w-4 h-4" style="color: var(--ds-text);" />
    </button>
    <form onsubmit={handleRegister} class="p-6">
      <h3 class="text-lg font-semibold mb-1" style="color: var(--ds-text);">
        {t('portal.addPasskeyTitle') || 'Add a passkey'}
      </h3>
      <p class="text-sm mb-4" style="color: var(--ds-text-subtle);">
        {t('portal.addPasskeyHint') ||
          'Give this device a name so you can recognise it later.'}
      </p>

      {#if actionError}
        <AlertBox variant="error" class="mb-4" message={actionError} />
      {/if}

      <label for="passkey-name" class="block text-sm font-medium mb-2" style="color: var(--ds-text);">
        {t('portal.passkeyName') || 'Passkey name'}
      </label>
      <Input
        id="passkey-name"
        type="text"
        bind:value={newCredentialName}
        placeholder="e.g. Personal MacBook"
        maxlength={100}
        autocomplete="off"
        disabled={registering}
        size="small"
      />

      <div class="mt-6 flex items-center justify-end gap-2">
        <Button variant="secondary" type="button" onclick={closeAddModal} disabled={registering}>
          {t('common.cancel') || 'Cancel'}
        </Button>
        <Button
          variant="primary"
          type="submit"
          loading={registering}
          disabled={registering || !newCredentialName.trim()}
          dataTestid="portal-passkey-register-submit"
        >
          <KeyRound class="w-4 h-4 mr-2" />
          {t('portal.addPasskey') || 'Add a passkey'}
        </Button>
      </div>
    </form>
  </div>
</ModalBackdrop>
