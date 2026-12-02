<script>
  import IconArchive from '@tabler/icons-svelte-runes/icons/archive';
  import IconHistory from '@tabler/icons-svelte-runes/icons/history';
  import IconLayoutSidebar from '@tabler/icons-svelte-runes/icons/layout-sidebar';
  import IconLayoutSidebarRight from '@tabler/icons-svelte-runes/icons/layout-sidebar-right';
  import IconMessageChatbot from '@tabler/icons-svelte-runes/icons/message-chatbot';
  import IconPictureInPicture from '@tabler/icons-svelte-runes/icons/picture-in-picture';
  import IconX from '@tabler/icons-svelte-runes/icons/x';
  import IconSend from '@tabler/icons-svelte-runes/icons/send';
  import IconPlus from '@tabler/icons-svelte-runes/icons/plus';
  import IconRefresh from '@tabler/icons-svelte-runes/icons/refresh';
  import { tick, untrack } from 'svelte';
  import MilkdownEditor from '../../editors/LazyMilkdownEditor.svelte';
  import ChatToolTrace from './ChatToolTrace.svelte';
  import { chatStore, preprocessItemKeys } from '../../stores/chatStore.svelte.js';
  import { workspacePermissions } from '../../stores/workspacePermissions.svelte.js';
  import { currentRoute } from '../../router.js';
  import AlertBox from '../../components/AlertBox.svelte';
  import Button from '../../components/Button.svelte';
  import Select from '../../components/Select.svelte';
  import Spinner from '../../components/Spinner.svelte';
  import Textarea from '../../components/Textarea.svelte';
  import EmptyState from '../../components/EmptyState.svelte';
  import { buildChatContext } from './chatContext.js';
  import { buildConversationOptions } from './conversationOptions.js';
  import { workspacesStore } from '../../stores/workspaces.svelte.js';
  import { t } from '../../stores/i18n.svelte.js';

  let {
    isOpen = false,
    side = 'right',
    floating = false,
    onpreferenceschange = () => {},
    onfloatdragstart = () => {},
    onclose = () => {},
  } = $props();

  let inputText = $state('');
  let messagesContainer = $state(null);
  let textareaEl = $state(null);
  let previousFocusEl = null;
  let historyOpen = $state(false);
  let newAgentValue = $state('');
  let newGeneralFailed = $state(false);
  let pendingFocus = $state(null);
  let opening = $state(0);
  let syncedScope = $state(null);
  let syncingScope = $state(false);
  const workspaceId = $derived.by(() => {
    if (!$currentRoute.path?.startsWith('/workspaces/')) return 0;
    return Number($currentRoute.params?.id) || 0;
  });
  const canUseStandard = $derived(
    workspaceId > 0 && workspacePermissions.canEdit(workspaceId)
  );
  const scope = $derived(`${opening}:${workspaceId}:${canUseStandard}`);
  const scopePending = $derived(syncingScope || syncedScope !== scope);
  const busy = $derived(chatStore.loading || chatStore.conversationLoading || scopePending);
  const composerDisabled = $derived(busy || chatStore.freshGeneralPending);
  const freshGeneralFailed = $derived(chatStore.freshGeneralPending && !busy);
  const conversationValue = $derived(
    chatStore.sessionType === 'standard' ? `session:${chatStore.sessionId}` : 'general'
  );
  const activeStandardAgent = $derived(
    chatStore.availableAgents.find((agent) => agent.id === chatStore.agentProfileId) || null
  );
  const conversationOptions = $derived(
    buildConversationOptions({
      sessions: chatStore.sessions,
      agents: chatStore.availableAgents,
      workspaceId,
      canChatIn: (id) => workspacePermissions.canEdit(id),
      workspaceName: (id) => $workspacesStore.allWorkspaces.find((ws) => ws.id === id)?.name,
    })
  );
  const historyOptions = $derived(conversationOptions.filter(({ value }) => !value.startsWith('new:')));
  const newAgentOptions = $derived(conversationOptions.filter(({ value }) => value.startsWith('new:')));
  const activeConversation = $derived(historyOptions.find(({ value }) => value === conversationValue));

  $effect(() => {
    void chatStore.sessionEpoch;
    inputText = '';
    historyOpen = false;
    newAgentValue = '';
    newGeneralFailed = false;
    syncingScope = false;
    syncedScope = null;
  });

  // Auto-scroll on new messages
  $effect(() => {
    const len = chatStore.messages.length;
    const container = messagesContainer;
    if (isOpen && len && container) {
      const frame = requestAnimationFrame(() => {
        container.scrollTop = container.scrollHeight;
      });
      return () => cancelAnimationFrame(frame);
    }
  });

  $effect(() => {
    if (!isOpen) return;
    untrack(() => {
      // Reopening must retry failed history loads, even in the same workspace.
      // An in-flight load only completes the opening it started in.
      opening += 1;
      previousFocusEl = document.activeElement;
      void chatStore.loadConnections();
    });
  });

  $effect(() => {
    if (!isOpen) return;
    let cancelled = false;
    // Wait for the composer to become usable without refocusing on later turns.
    pendingFocus = () => {
      if (!cancelled && document.activeElement === previousFocusEl) textareaEl?.focus();
    };
    return () => { cancelled = true; };
  });

  $effect(() => {
    if (!isOpen || composerDisabled || !pendingFocus) return;
    const focus = pendingFocus;
    pendingFocus = null;
    void tick().then(focus);
  });

  $effect(() => {
    if (!isOpen || syncingScope || syncedScope === scope || chatStore.loading || chatStore.conversationLoading) return;
    const target = scope;
    const epoch = chatStore.sessionEpoch;
    syncingScope = true;
    // A dock stays mounted while navigating. Finish the current turn before
    // loading the new workspace's sessions so its reply lands in the right chat.
    void untrack(() => chatStore.resumeConversation(workspaceId, canUseStandard, (id) =>
      workspacePermissions.canEdit(id)
    )).finally(() => {
      if (epoch !== chatStore.sessionEpoch) return;
      syncedScope = target;
      syncingScope = false;
    });
  });

  function handleClose() {
    onclose();
    previousFocusEl?.focus();
  }

  function selectConversation(value) {
    newGeneralFailed = false;
    void chatStore.selectConversation(value, workspaceId);
  }

  async function startNewConversation() {
    if (busy) return;
    if (chatStore.sessionType === 'standard') {
      await chatStore.startStandardConversation(workspaceId);
      return;
    }
    const epoch = chatStore.sessionEpoch;
    const wasFreshFallback = chatStore.freshGeneralPending;
    const started = await chatStore.startNewGeneralChat();
    if (epoch === chatStore.sessionEpoch) newGeneralFailed = !wasFreshFallback && started === false;
  }

  function handleKeydown(e) {
    if (e.key === 'Escape' && !e.defaultPrevented) {
      e.stopPropagation();
      if (historyOpen) {
        historyOpen = false;
        document.getElementById('agent-chat-history-toggle')?.focus();
        return;
      }
      handleClose();
    }
  }

  function handleTextareaKeydown(e) {
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      send();
    }
  }

  // Build a per-request context blob. The backend appends a narrow,
  // surface-specific hint only on supported object surfaces, so everywhere
  // else the chat stays unaware of the user's location to keep the prompt clean.
  function buildContext() {
    return buildChatContext($currentRoute);
  }

  function send() {
    const text = inputText.trim();
    if (!text || composerDisabled) return;
    inputText = '';
    chatStore.sendMessage(text, buildContext());
    // Reset textarea height
    if (textareaEl) {
      textareaEl.style.height = 'auto';
    }
  }

  function autoResize(e) {
    const el = e.target;
    el.style.height = 'auto';
    el.style.height = Math.min(el.scrollHeight, 120) + 'px';
  }

  function handleMessageClick(e) {
    // Let cmd/ctrl/shift/middle/right clicks use the native href to open a new tab.
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || (e.button !== undefined && e.button !== 0)) return;
    const link = e.target.closest('a');
    if (!link) return;
    const key = link.textContent.trim();
    if (!/^[A-Z]{2,10}-\d+$/.test(key)) return;
    // The router's global click interceptor already handles SPA navigation for
    // anchors whose href points to a real item URL, so no manual navigate() is
    // needed here. Only prevent the default when we have nothing resolvable.
    if (!chatStore.itemKeyMap[key]) {
      e.preventDefault();
    }
  }

  const activeConnection = $derived.by(() => {
    const conns = chatStore.connections;
    if (!conns.length) return null;
    if (chatStore.connectionId) {
      return conns.find(c => c.id === chatStore.connectionId) || null;
    }
    return conns.find(c => c.is_default) || conns[0] || null;
  });

</script>

{#if isOpen}
  <!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
  <aside
    id="agent-chat-panel"
    aria-labelledby="agent-chat-heading"
    data-testid="agent-chat-panel"
    class="chat-panel flex h-full min-w-0 flex-col overflow-hidden"
    onkeydown={handleKeydown}
  >
    <!-- svelte-ignore a11y_no_static_element_interactions (Only the floating window uses its header as a drag surface.) -->
    <header
      class="chat-divider flex shrink-0 items-center justify-between gap-2 border-b px-3 py-2"
      class:floating-header={floating}
      onpointerdown={(event) => { if (floating) onfloatdragstart(event); }}
    >
      <div class="flex min-w-0 items-center gap-2">
        <IconMessageChatbot size={20} stroke={1.5} class="shrink-0 text-ds-text-subtle" />
        <h2 id="agent-chat-heading" class="truncate text-sm font-semibold">{t('nav.aiChat')}</h2>
      </div>
      <div class="flex shrink-0 items-center gap-0.5">
        <Button
          id="agent-chat-history-toggle"
          variant="ghost"
          size="small"
          icon={IconHistory}
          title={t(historyOpen ? 'aiChat.hideHistory' : 'aiChat.showHistory')}
          ariaExpanded={historyOpen}
          ariaControls={historyOpen ? 'agent-chat-history' : undefined}
          onclick={() => historyOpen = !historyOpen}
          class="!px-2"
        />
        {#if !floating}
          <Button
            variant="ghost"
            size="small"
            icon={side === 'right' ? IconLayoutSidebar : IconLayoutSidebarRight}
            title={t(side === 'right' ? 'aiChat.dockLeft' : 'aiChat.dockRight')}
            onclick={() => onpreferenceschange({ side: side === 'right' ? 'left' : 'right' })}
            dataTestid="agent-chat-move"
            class="!px-2"
          />
        {/if}
        <Button
          variant="ghost"
          size="small"
          icon={IconPictureInPicture}
          title={t(floating ? 'aiChat.redock' : 'aiChat.float')}
          pressed={floating}
          onclick={() => onpreferenceschange({ floating: !floating })}
          dataTestid="agent-chat-float"
          class="!px-2"
        />
        <Button
          variant="ghost"
          size="small"
          icon={IconX}
          title={t('aiChat.close')}
          onclick={handleClose}
          dataTestid="agent-chat-close"
          class="!px-2"
        />
      </div>
    </header>

    {#if historyOpen}
      <section id="agent-chat-history" aria-labelledby="agent-chat-history-heading"
        class="history-drawer chat-divider shrink-0 overflow-y-auto border-b px-3 py-2">
        <h3 id="agent-chat-history-heading" class="px-2 py-1 text-xs font-semibold">{t('aiChat.history')}</h3>
        {#each historyOptions as option (option.value)}
          <Button
            variant="ghost"
            size="small"
            fullWidth
            pressed={conversationValue === option.value}
            disabled={busy}
            onclick={() => selectConversation(option.value)}
            dataTestid={`agent-chat-history-${option.value}`}
            class="history-entry !justify-start !px-2"
          >
            <span class="truncate">{option.label}</span>
          </Button>
        {/each}
      </section>
    {/if}

    <div class="chat-divider flex shrink-0 items-center gap-1 border-b px-3 py-2">
      <span class="min-w-0 flex-1 truncate text-xs font-medium" data-testid="agent-chat-conversation-title">
        {activeConversation?.label || 'Standard agent chat'}
      </span>
      {#if chatStore.sessionType === 'general' || canUseStandard}
        <!-- shortcut-guard-exempt: Starting a chat replaces the active transcript; keep it an explicit toolbar action. -->
        <Button
          variant="ghost"
          size="small"
          icon={IconPlus}
          title={chatStore.sessionType === 'standard' ? 'New chat with this agent' : t('aiChat.newGeneralChat')}
          onclick={startNewConversation}
          disabled={busy}
          dataTestid="agent-chat-new"
          class="!px-2"
        />
      {/if}
      {#if chatStore.sessionType === 'standard'}
        <Button
          variant="ghost"
          size="small"
          icon={IconArchive}
          title="Archive this chat"
          onclick={() => chatStore.archiveCurrentSession()}
          disabled={busy}
          dataTestid="agent-chat-archive"
          class="!px-2"
        />
      {/if}
    </div>

    {#if newAgentOptions.length}
      <div class="chat-divider shrink-0 border-b px-3 py-2">
        <Select
          id="agent-chat-conversation"
          bind:value={newAgentValue}
          onchange={(value) => {
            newAgentValue = '';
            selectConversation(value);
          }}
          size="small"
          class="w-full"
          placeholder={t('aiChat.newAgentChat')}
          ariaLabel={t('aiChat.newAgentChat')}
          options={newAgentOptions}
          disabled={busy}
        />
      </div>
    {/if}

    {#if newGeneralFailed || freshGeneralFailed}
      <AlertBox id={freshGeneralFailed ? 'agent-chat-fresh-failed' : 'agent-chat-new-failed'}
        role="alert" class="mx-3 mt-2 shrink-0 !px-2 !py-1.5"
      >
        <div class="flex flex-wrap items-center justify-between gap-1">
          <span>{t(freshGeneralFailed ? 'aiChat.freshGeneralChatFailed' : 'aiChat.newGeneralChatFailed')}</span>
          <Button variant="ghost" size="small" disabled={busy} onclick={startNewConversation}
            dataTestid={freshGeneralFailed ? 'agent-chat-fresh-retry' : 'agent-chat-new-retry'}
          >
            {t('common.retry')}
          </Button>
        </div>
      </AlertBox>
    {/if}

    {#if chatStore.sessionType === 'standard'}
      <div class="chat-divider shrink-0 border-b px-3 py-1.5 text-xs text-ds-text-subtlest">
        {activeStandardAgent?.name || 'Standard agent'}
        <span> · fixed profile model and grants</span>
      </div>
    {/if}

    <!-- Messages -->
    <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions (Links handle keyboard activation.) -->
    <div
      bind:this={messagesContainer}
      class="flex-1 min-h-0 overflow-y-auto overscroll-contain px-3 py-3 space-y-3"
      onclick={handleMessageClick}
    >
      {#if (scopePending && !chatStore.loading) || chatStore.conversationLoading}
        <div class="flex h-full items-center justify-center">
          <Spinner size="sm" />
        </div>
      {:else if chatStore.messages.length === 0}
        <div class="flex items-center justify-center h-full">
          <EmptyState
            icon={IconMessageChatbot}
            title={chatStore.sessionType === 'standard'
              ? `Start a private chat with ${activeStandardAgent?.name || 'this agent'}.`
              : 'Ask anything about your workspaces and items.'}
          />
        </div>
      {:else}
        {#each chatStore.messages as msg}
          {#if msg.role === 'user'}
            <div class="flex justify-end">
              <div class="max-w-[85%] [overflow-wrap:anywhere] rounded-lg px-3 py-2 text-sm" style="background-color: var(--ds-interactive); color: var(--ds-text-inverse);">
                {msg.content}
              </div>
            </div>
          {:else}
            <div class="flex justify-start">
              <div class="max-w-full rounded-lg px-3 py-2 text-sm" style="background-color: var(--ds-surface-sunken); color: var(--ds-text);">
                {#if msg.error}
                  <p class="text-sm" style="color: var(--ds-text-danger);">{msg.error}</p>
                  {#if msg.errorDetail}
                    <p
                      class="mt-1 text-xs break-words font-mono"
                      style="color: var(--ds-text-subtle);"
                      data-testid="chat-provider-error"
                    >
                      {msg.errorDetail}
                    </p>
                  {/if}
                  {#if msg === chatStore.messages[chatStore.messages.length - 1] && !chatStore.loading}
                    <button
                      onclick={() => chatStore.retryLastMessage()}
                      disabled={busy}
                      class="retry-btn mt-1.5 flex items-center gap-1 text-xs px-2 py-1 rounded transition-colors"
                    >
                      <IconRefresh size={12} stroke={1.5} />
                      Retry
                    </button>
                  {/if}
                {:else}
                  <div class="chat-message-content">
                    <MilkdownEditor content={preprocessItemKeys(msg.content)} readonly={true} showToolbar={false} compact={true} />
                  </div>
                  <ChatToolTrace
                    toolCalls={msg.toolCalls}
                    iterations={msg.iterations}
                    maxIterations={msg.maxIterations}
                    stopReason={msg.stopReason}
                    needsReview={msg.needsReview}
                    reviewReasons={msg.reviewReasons}
                    model={msg.model}
                    usage={msg.usage}
                  />
                {/if}
              </div>
            </div>
          {/if}
        {/each}

        {#if chatStore.loading}
          <div class="flex justify-start">
            <div class="flex items-center gap-2 rounded-lg px-3 py-2 text-sm" style="background-color: var(--ds-surface-sunken); color: var(--ds-text-subtle);">
              <Spinner size="sm" />
              Thinking...
            </div>
          </div>
        {/if}
      {/if}
    </div>

    <!-- Input -->
    <div class="chat-divider shrink-0 border-t px-3 py-3">
      <div class="flex items-end gap-2">
        <Textarea
          bind:textareaRef={textareaEl}
          data-testid="chat-input"
          bind:value={inputText}
          oninput={autoResize}
          onkeydown={handleTextareaKeydown}
          placeholder="Ask a question..."
          aria-label={t('aiChat.message')}
          rows={1}
          class="flex-1 resize-none rounded-lg px-3 py-2 text-sm border focus:outline-none focus:ring-1"
          style="background-color: var(--ds-surface); border-color: var(--ds-border); color: var(--ds-text); --tw-ring-color: var(--ds-border-focused);"
          disabled={composerDisabled}
        />
        <Button
          onclick={send}
          disabled={composerDisabled || !inputText.trim()}
          variant="primary"
          size="small"
          icon={IconSend}
          title="Send message"
          dataTestid="chat-send"
          class="!px-2.5 !py-2"
        />
      </div>
      {#if chatStore.sessionType === 'general' && chatStore.connections.length > 1}
        <Select
          id="agent-chat-model"
          ariaLabel={t('aiChat.model')}
          value={chatStore.connectionId}
          onchange={(v) => { chatStore.connectionId = parseInt(v) || 0; }}
          size="small"
          class="mt-2 w-[min(100%,clamp(12.5rem,65cqi,22rem))]"
          menuWidth="min(22rem, calc(100vw - 2rem))"
          options={[{ value: 0, label: 'Default' }, ...chatStore.connections.map(c => ({ value: c.id, label: c.name }))]}
        />
      {:else if chatStore.sessionType === 'general' && activeConnection}
        <p class="mt-2 truncate text-xs text-ds-text-subtle">{activeConnection.model}</p>
      {/if}
    </div>
  </aside>
{/if}

<style>
  .chat-panel {
    container-type: inline-size;
    color: var(--ds-text);
  }

  .chat-divider {
    border-color: var(--ds-border);
  }

  .floating-header {
    cursor: grab;
    touch-action: none;
    user-select: none;
  }

  .floating-header:active {
    cursor: grabbing;
  }

  .history-drawer {
    max-height: 35%;
    background: var(--ds-surface-sunken);
    overscroll-behavior: contain;
  }

  .history-drawer :global(.history-entry[aria-pressed='true']) {
    background: var(--ds-interactive-subtle);
    color: var(--ds-text-link);
  }

  .chat-message-content {
    overflow-wrap: anywhere;
  }

  .chat-message-content :global(pre) {
    overflow-x: auto;
  }

  .chat-message-content :global(a) {
    color: var(--ds-link);
    text-decoration: underline;
    cursor: pointer;
  }
  .chat-message-content :global(a:hover) {
    text-decoration-thickness: 2px;
  }
  .chat-message-content :global(.milkdown) {
    padding: 0 !important;
    min-height: unset !important;
    border: none !important;
  }
  .chat-message-content :global(.editor) {
    padding: 0 !important;
  }
  .retry-btn {
    color: var(--ds-text-subtle);
    background-color: var(--ds-surface);
  }

  .retry-btn:hover {
    background-color: var(--ds-background-neutral-hovered);
  }
</style>
