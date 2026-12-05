<script>
  import Modal from '../../dialogs/Modal.svelte';
  import ModalHeader from '../../dialogs/ModalHeader.svelte';
  import IconMessageChatbot from '@tabler/icons-svelte-runes/icons/message-chatbot';
  import { actionTemplates } from '../../api/actions.js';
  import { agentBindings } from '../../api/agentBindings.js';
  import { t } from '../../stores/i18n.svelte.js';
  import { permissionStore } from '../../stores/permissions.svelte.js';
  import Button from '../../components/Button.svelte';
  import Select from '../../components/Select.svelte';

  /** @type {{ workspaceId: number, onclose?: () => void, onapplied?: (result: any) => void }} */
  let { workspaceId, onclose, onapplied } = $props();

  /** @type {{ key: string, name: string, description?: string, category?: string, trigger_type: string, node_count: number, requires_coding_agent_binding?: boolean }[]} */
  let templates = $state([]);
  let bindings = $state([]);
  let selectedBindings = $state({});
  let loading = $state(true);
  let applyingKey = $state(/** @type {string | null} */ (null));
  let error = $state(/** @type {string | null} */ (null));

  let readyCodingAgents = $derived(bindings.filter(
    (binding) => binding.profile_type === 'coding' && binding.lifecycle === 'ready'
  ));
  let canApplyCodingAgentTemplate = $derived(
    readyCodingAgents.length > 0 && permissionStore.hasPermissionKey('action.set_actor')
  );
  let visibleTemplates = $derived(templates.filter(
    (template) => !template.requires_coding_agent_binding || canApplyCodingAgentTemplate
  ));

  $effect(() => {
    void loadTemplates();
  });

  async function loadTemplates() {
    loading = true;
    error = null;
    try {
      const [templateList, bindingList] = await Promise.all([
        actionTemplates.list(),
        agentBindings.listCatalog(workspaceId).catch(() => []),
      ]);
      templates = templateList || [];
      bindings = bindingList || [];
      const ready = bindings.filter(
        (binding) => binding.profile_type === 'coding' && binding.lifecycle === 'ready'
      );
      const defaults = {};
      for (const template of templates) {
        if (template.requires_coding_agent_binding) {
          defaults[template.key] = ready[0]?.id ? String(ready[0].id) : '';
        }
      }
      selectedBindings = defaults;
    } catch (e) {
      error = e?.message || 'Failed to load templates';
    } finally {
      loading = false;
    }
  }

  function bindingOptions() {
    if (readyCodingAgents.length === 0) {
      return [{ value: '', label: t('actions.config.noCodingAgents') }];
    }
    return [
      { value: '', label: t('actions.config.selectCodingAgent') },
      ...readyCodingAgents.map((binding) => ({
        value: String(binding.id),
        label: binding.name || binding.handle || `#${binding.id}`,
      })),
    ];
  }

  function canApply(template) {
    return !template.requires_coding_agent_binding || Number(selectedBindings[template.key]) > 0;
  }

  async function applyTemplate(template) {
    applyingKey = template.key;
    error = null;
    try {
      const result = await actionTemplates.apply(
        workspaceId,
        template.key,
        template.requires_coding_agent_binding ? Number(selectedBindings[template.key]) : undefined
      );
      onapplied?.(result);
      onclose?.();
    } catch (e) {
      error = e?.message || 'Failed to apply template';
      applyingKey = null;
    }
  }
</script>

<Modal isOpen={true} onclose={onclose} maxWidth="max-w-2xl">
  <ModalHeader
    title={t('actions.templates.pickTitle', 'Choose an action template')}
    icon={IconMessageChatbot}
    onClose={onclose}
  />
  <div class="p-6">
    {#if loading}
      <div class="state">{t('common.loading', 'Loading...')}</div>
    {:else if error}
      <div class="state error">{error}</div>
    {:else if visibleTemplates.length === 0}
      <div class="state">{t('actions.templates.empty', 'No templates available.')}</div>
    {:else}
      <p class="text-sm mb-4" style="color: var(--ds-text-subtle);">
        {t('actions.templates.help', 'Apply a blueprint to this workspace. Each apply creates a new action you can edit.')}
      </p>
      <div class="template-list">
        {#each visibleTemplates as tmpl (tmpl.key)}
          <div class="template-card">
            <div class="template-meta">
              <h4 class="template-name">{tmpl.name}</h4>
              {#if tmpl.category}
                <span class="category">{tmpl.category}</span>
              {/if}
            </div>
            {#if tmpl.description}
              <p class="description">{tmpl.description}</p>
            {/if}
            {#if tmpl.requires_coding_agent_binding}
              <div class="binding">
                <label for={`action-template-binding-${tmpl.key}`} class="binding-label">
                  {t('actions.templates.bindingHint')}
                </label>
                <Select
                  id={`action-template-binding-${tmpl.key}`}
                  options={bindingOptions()}
                  value={selectedBindings[tmpl.key] || ''}
                  onchange={(value) => {
                    selectedBindings = { ...selectedBindings, [tmpl.key]: value };
                  }}
                  size="small"
                />
                {#if !canApply(tmpl)}
                  <p class="binding-error">{t('actions.templates.bindingRequired')}</p>
                {/if}
              </div>
            {/if}
            <div class="footer">
              <span class="trigger">Trigger: <code>{tmpl.trigger_type}</code></span>
              <Button
                variant="primary"
                size="sm"
                disabled={applyingKey !== null || !canApply(tmpl)}
                dataTestid={`action-template-apply-${tmpl.key}`}
                onclick={() => applyTemplate(tmpl)}
              >
                {applyingKey === tmpl.key ? t('common.applying', 'Applying...') : t('actions.templates.apply', 'Apply')}
              </Button>
            </div>
          </div>
        {/each}
      </div>
    {/if}
  </div>
</Modal>

<style>
  .template-list {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }
  .template-card {
    border: 1px solid var(--ds-border);
    border-radius: 8px;
    padding: 12px 14px;
    background: var(--ds-surface);
    transition: background 120ms ease;
  }
  .template-card:hover {
    background: var(--ds-background-neutral-hovered);
  }
  .template-meta {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 12px;
  }
  .template-name {
    font-size: 14px;
    font-weight: 600;
    color: var(--ds-text);
    margin: 0;
  }
  .category {
    font-size: 11px;
    color: var(--ds-text-subtle);
    text-transform: uppercase;
    letter-spacing: 0.04em;
  }
  .description {
    color: var(--ds-text-subtle);
    font-size: 12px;
    margin: 6px 0 10px;
    white-space: pre-line;
  }
  .footer {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }
  .trigger {
    font-size: 12px;
    color: var(--ds-text-subtle);
  }
  code {
    background: var(--ds-background-neutral);
    padding: 1px 6px;
    border-radius: 4px;
    font-size: 11px;
  }
  .binding {
    margin: 8px 0 12px;
  }
  .binding-label {
    display: block;
    font-size: 12px;
    color: var(--ds-text-subtle);
    margin-bottom: 4px;
  }
  .binding-error {
    margin: 4px 0 0;
    font-size: 12px;
    color: var(--ds-text-danger);
  }
  .state {
    padding: 24px;
    text-align: center;
    color: var(--ds-text-subtle);
  }
  .state.error {
    color: var(--ds-text-danger);
  }
</style>
