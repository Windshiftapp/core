<script>
  import IconArchive from '@tabler/icons-svelte-runes/icons/archive';
  import IconMessageChatbot from '@tabler/icons-svelte-runes/icons/message-chatbot';
  import IconX from '@tabler/icons-svelte-runes/icons/x';
  import IconLoader2 from '@tabler/icons-svelte-runes/icons/loader-2';
  import IconSend from '@tabler/icons-svelte-runes/icons/send';
  import IconPlus from '@tabler/icons-svelte-runes/icons/plus';
  import IconRefresh from '@tabler/icons-svelte-runes/icons/refresh';
  import { useEventListener } from 'runed';
  import { onDestroy, untrack } from 'svelte';
  import MilkdownEditor from '../../editors/LazyMilkdownEditor.svelte';
  import ChatToolTrace from './ChatToolTrace.svelte';
  import { chatStore, preprocessItemKeys } from '../../stores/chatStore.svelte.js';
  import { workspacePermissions } from '../../stores/workspacePermissions.svelte.js';
  import { currentRoute } from '../../router.js';
  import Button from '../../components/Button.svelte';
  import Select from '../../components/Select.svelte';
  import Textarea from '../../components/Textarea.svelte';
  import EmptyState from '../../components/EmptyState.svelte';
  import { buildChatContext } from './chatContext.js';
  import { buildConversationOptions } from './conversationOptions.js';
  import { workspacesStore } from '../../stores/workspaces.svelte.js';
  import { t } from '../../stores/i18n.svelte.js';

  let {
    isOpen = $bindable(false),
    onclose = () => {},
  } = $props();

  let inputText = $state('');
  const composerText = $derived(chatStore.sessionType === 'general' ? chatStore.draft : inputText);
  let messagesContainer = $state(null);
  let textareaEl = $state(null);
  let previousFocusEl = $state(null);

  // Resize state
  let panelWidth = $state(400);
  let panelHeight = $state(500);
  let isResizing = $state(false);
  let resizeType = $state(null); // 'left' | 'top' | 'corner'
  let resizeStartX = $state(0);
  let resizeStartY = $state(0);
  let resizeStartWidth = $state(0);
  let resizeStartHeight = $state(0);

  // Position state (px from viewport edges)
  let panelRight = $state(16);
  let panelBottom = $state(16);

  // Drag state
  let isDragging = $state(false);
  let dragStartX = $state(0);
  let dragStartY = $state(0);
  let dragStartRight = $state(0);
  let dragStartBottom = $state(0);

  const isInteracting = $derived(isResizing || isDragging);
  const workspaceId = $derived.by(() => {
    if (!$currentRoute.path?.startsWith('/workspaces/')) return 0;
    return Number($currentRoute.params?.id) || 0;
  });
  const canUseStandard = $derived(
    workspaceId > 0 && workspacePermissions.canEdit(workspaceId)
  );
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

  function startResize(event, type) {
    isResizing = true;
    resizeType = type;
    resizeStartX = event.clientX;
    resizeStartY = event.clientY;
    resizeStartWidth = panelWidth;
    resizeStartHeight = panelHeight;
    event.preventDefault();
  }

  function handleResizeMove(event) {
    if (resizeType === 'left' || resizeType === 'corner') {
      panelWidth = Math.max(320, Math.min(700, resizeStartWidth + (resizeStartX - event.clientX)));
    }
    if (resizeType === 'top' || resizeType === 'corner') {
      const maxH = window.innerHeight - 32;
      panelHeight = Math.max(300, Math.min(maxH, resizeStartHeight + (resizeStartY - event.clientY)));
    }
  }

  function handleResizeUp() {
    isResizing = false;
    resizeType = null;
  }

  useEventListener(() => isResizing ? document : undefined, 'mousemove', handleResizeMove);
  useEventListener(() => isResizing ? document : undefined, 'mouseup', handleResizeUp);

  function startDrag(event) {
    if (event.target.closest('button, select')) return;
    isDragging = true;
    dragStartX = event.clientX;
    dragStartY = event.clientY;
    dragStartRight = panelRight;
    dragStartBottom = panelBottom;
    event.preventDefault();
  }

  function handleDragMove(event) {
    const deltaX = event.clientX - dragStartX;
    const deltaY = event.clientY - dragStartY;
    panelRight = Math.max(0, Math.min(window.innerWidth - panelWidth, dragStartRight - deltaX));
    panelBottom = Math.max(0, Math.min(window.innerHeight - panelHeight, dragStartBottom - deltaY));
  }

  function handleDragUp() {
    isDragging = false;
  }

  useEventListener(() => isDragging ? document : undefined, 'mousemove', handleDragMove);
  useEventListener(() => isDragging ? document : undefined, 'mouseup', handleDragUp);

  // Auto-scroll on new messages
  $effect(() => {
    const len = chatStore.messages.length;
    if (len && messagesContainer) {
      // Tick delay so DOM updates first
      requestAnimationFrame(() => {
        if (messagesContainer) messagesContainer.scrollTop = messagesContainer.scrollHeight;
      });
    }
  });

  // Auto-focus textarea on open
  $effect(() => {
    if (isOpen && textareaEl) {
      previousFocusEl = document.activeElement;
      requestAnimationFrame(() => textareaEl?.focus());
    }
  });

  $effect(() => {
    const identity = chatStore.identity;
    inputText = '';
    if (!isOpen || !identity) return;
    untrack(() => {
      void chatStore.loadConnections();
      void chatStore.resumeConversation(workspaceId, canUseStandard, (id) =>
        workspacePermissions.canEdit(id)
      );
    });
  });

  onDestroy(() => void chatStore.flushDraft());

  function handleClose() {
    isOpen = false;
    onclose();
    // Restore focus
    if (previousFocusEl && typeof previousFocusEl.focus === 'function') {
      previousFocusEl.focus();
    }
  }

  function handleKeydown(e) {
    if (e.key === 'Escape') {
      e.stopPropagation();
      handleClose();
    }
  }

  function handleTextareaKeydown(e) {
    if (e.key === 'Enter' && !e.shiftKey) {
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
    if (!composerText.trim() || !chatStore.ready) return;
    const general = chatStore.sessionType === 'general';
    const text = general ? composerText : inputText.trim();
    if (!general) inputText = '';
    void chatStore.sendMessage(text, buildContext());
    // Reset textarea height
    if (textareaEl) {
      textareaEl.style.height = 'auto';
    }
  }

  function setComposerText(value) {
    if (chatStore.sessionType === 'general') chatStore.setDraft(value);
    else inputText = value;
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

<!-- svelte-ignore a11y_no_static_element_interactions -->
{#if isOpen}
  <div
    class="fixed z-40 flex flex-col shadow-2xl rounded-lg overflow-hidden"
    class:select-none={isInteracting}
    style="background-color: var(--ds-surface-raised); border: 1px solid var(--ds-border); container-type: inline-size;
           width: {panelWidth}px; height: {panelHeight}px; max-height: calc(100vh - 32px);
           right: {panelRight}px; bottom: {panelBottom}px;"
    onkeydown={handleKeydown}
  >
    <!-- Resize handles -->
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div class="absolute left-0 top-0 bottom-0 w-1.5 cursor-ew-resize z-10" onmousedown={(e) => startResize(e, 'left')}></div>
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div class="absolute top-0 left-0 right-0 h-1.5 cursor-ns-resize z-10" onmousedown={(e) => startResize(e, 'top')}></div>
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div class="absolute top-0 left-0 w-3 h-3 cursor-nwse-resize z-20" onmousedown={(e) => startResize(e, 'corner')}></div>

    <!-- Header -->
    <div
      class="flex items-center justify-between px-4 py-3 border-b cursor-grab"
      class:cursor-grabbing={isDragging}
      style="border-color: var(--ds-border);"
      onmousedown={startDrag}
    >
      <div class="flex min-w-0 flex-1 items-center gap-2">
        <IconMessageChatbot size={20} stroke={1.5} style="color: var(--ds-text-subtle);" />
        <h2 class="text-sm font-semibold" style="color: var(--ds-text);">AI Chat</h2>
      </div>
      <div class="flex items-center gap-2">
        {#if chatStore.sessionType === 'general' && chatStore.connections.length > 1}
          <Select
            id="agent-chat-model"
            value={chatStore.connectionId}
            onchange={(v) => { chatStore.connectionId = parseInt(v) || 0; }}
            size="small"
            class="w-[clamp(8rem,55cqi,22rem)]"
            menuWidth="min(22rem, calc(100vw - 2rem))"
            options={[{ value: 0, label: 'Default' }, ...chatStore.connections.map(c => ({ value: c.id, label: c.name }))]}
          />
        {/if}
        {#if chatStore.sessionType === 'general'}
          <Button
            variant="ghost"
            size="small"
            icon={IconPlus}
            title={t('mobile.chat.newChat')}
            onclick={() => chatStore.startNewGeneralChat()}
            disabled={!chatStore.ready}
            dataTestid="agent-chat-new-general"
            class="!px-2"
          />
        {/if}
        <Button
          variant="ghost"
          size="small"
          icon={IconX}
          title="Close chat"
          onclick={handleClose}
          dataTestid="agent-chat-close"
          class="!px-2"
        />
      </div>
    </div>

    {#if conversationOptions.length > 1}
      <div class="flex items-center gap-2 border-b px-4 py-2" style="border-color: var(--ds-border);">
        <Select
          id="agent-chat-conversation"
          value={conversationValue}
          onchange={(value) => chatStore.selectConversation(value, workspaceId)}
          size="small"
          class="min-w-0 flex-1"
          options={conversationOptions}
          disabled={chatStore.loading || chatStore.conversationLoading}
        />
        {#if chatStore.sessionType === 'standard'}
          {#if canUseStandard}
            <Button
              variant="ghost"
              size="small"
              icon={IconPlus}
              title="New chat with this agent"
              onclick={() => chatStore.startStandardConversation(workspaceId)}
              dataTestid="agent-chat-new"
              class="!px-2"
            />
          {/if}
          <Button
            variant="ghost"
            size="small"
            icon={IconArchive}
            title="Archive this chat"
            onclick={() => chatStore.archiveCurrentSession()}
            dataTestid="agent-chat-archive"
            class="!px-2"
          />
        {/if}
      </div>
    {/if}

    {#if chatStore.sessionType === 'standard'}
      <div class="px-4 py-1.5 border-b text-xs" style="border-color: var(--ds-border); color: var(--ds-text-subtlest);">
        {activeStandardAgent?.name || 'Standard agent'}
        <span style="color: var(--ds-text-disabled);"> · fixed profile model and grants</span>
      </div>
    {:else if activeConnection}
      <div class="px-4 py-1.5 border-b text-xs" style="border-color: var(--ds-border); color: var(--ds-text-subtlest);">
        {activeConnection.model}
        {#if chatStore.connections.length > 1}
          <span style="color: var(--ds-text-disabled);">via {activeConnection.name}</span>
        {/if}
      </div>
    {/if}

    <!-- Messages -->
    <!-- svelte-ignore a11y_click_events_have_key_events -->
    <div
      bind:this={messagesContainer}
      class="flex-1 overflow-y-auto px-4 py-3 space-y-3"
      onclick={handleMessageClick}
    >
      {#if chatStore.messages.length === 0}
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
              <div class="max-w-[85%] rounded-lg px-3 py-2 text-sm" style="background-color: var(--ds-interactive); color: var(--ds-text-inverse);">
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
              <IconLoader2 size={16} stroke={1.5} class="animate-spin" />
              Thinking...
            </div>
          </div>
        {/if}
      {/if}
    </div>

    <!-- Input -->
    <div class="border-t px-4 py-3" style="border-color: var(--ds-border);">
      {#if chatStore.conversationError || (chatStore.sessionType === 'general' && chatStore.draftError)}
        <p class="mb-2 text-sm text-ds-text-danger" role="alert">
          {chatStore.conversationError || t('mobile.chat.draftSaveFailed')}
        </p>
      {/if}
      <div class="flex items-end gap-2">
        <Textarea
          bind:textareaRef={textareaEl}
          data-testid="chat-input"
          bind:value={() => composerText, setComposerText}
          oninput={autoResize}
          onkeydown={handleTextareaKeydown}
          placeholder="Ask a question..."
          rows={1}
          class="flex-1 resize-none rounded-lg px-3 py-2 text-sm border focus:outline-none focus:ring-1"
          style="background-color: var(--ds-surface); border-color: var(--ds-border); color: var(--ds-text); --tw-ring-color: var(--ds-border-focused);"
          disabled={!chatStore.ready}
        />
        <Button
          onclick={send}
          disabled={!chatStore.ready || !composerText.trim()}
          variant="primary"
          size="small"
          icon={IconSend}
          title="Send message"
          dataTestid="chat-send"
          class="!px-2.5 !py-2"
        />
      </div>
    </div>
  </div>
{/if}

<style>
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
