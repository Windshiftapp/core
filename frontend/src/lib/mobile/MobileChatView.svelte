<script>
  import { onDestroy, tick, untrack } from 'svelte';
  import ChevronLeft from '@lucide/svelte/icons/chevron-left';
  import Send from '@lucide/svelte/icons/send';
  import IconMessageChatbot from '@tabler/icons-svelte-runes/icons/message-chatbot';
  import Loader from '@lucide/svelte/icons/loader';
  import Plus from '@lucide/svelte/icons/plus';
  import { chatStore, preprocessItemKeys } from '../stores/chatStore.svelte.js';
  import { buildChatContext } from '../features/chat/chatContext.js';
  import { currentRoute, navigate } from '../router.js';
  import LazyMilkdownEditor from '../editors/LazyMilkdownEditor.svelte';
  import Textarea from '../components/Textarea.svelte';
  import { t } from '../stores/i18n.svelte.js';

  let scrollEl = $state(null);

  const isGeneral = $derived(chatStore.sessionType === 'general');
  const messages = $derived(isGeneral ? chatStore.messages : []);
  const loading = $derived(isGeneral && chatStore.loading);
  const ready = $derived(isGeneral && chatStore.ready);

  function back() {
    if (window.history.length > 1) window.history.back();
    else navigate('/m');
  }

  function send() {
    if (!chatStore.draft.trim() || !ready) return;
    // Same global chatStore the desktop drives; context is derived from the
    // current route (general assistant on the mobile surface).
    void chatStore.sendMessage(chatStore.draft, buildChatContext($currentRoute));
  }

  function onKeydown(e) {
    // Enter sends; Shift+Enter for a newline.
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      send();
    }
  }

  // Keep the latest message in view.
  $effect(() => {
    void messages.length;
    void loading;
    tick().then(() => {
      if (scrollEl) scrollEl.scrollTop = scrollEl.scrollHeight;
    });
  });

  $effect(() => {
    if (!chatStore.identity) return;
    // A pending Standard switch from the desktop can complete after we mount.
    void chatStore.sessionType;
    untrack(() => {
      void chatStore.loadConnections();
      void chatStore.loadGeneralHistory();
    });
  });

  onDestroy(() => void chatStore.flushDraft());
</script>

<div class="chat">
<header class="chat-header" data-testid="mobile-chat-header">
  <button class="back" onclick={back} aria-label={t('common.back')} type="button"><ChevronLeft size={24} /></button>
  <span class="title"><IconMessageChatbot size={17} /> {t('mobile.chat.title')}</span>
  <button class="new-chat" onclick={() => chatStore.startNewGeneralChat()} disabled={!ready}
    aria-label={t('mobile.chat.newChat')} data-testid="agent-chat-new-general" type="button"><Plus size={20} /></button>
</header>

<div class="messages" bind:this={scrollEl} data-testid="mobile-chat-messages">
  {#if messages.length === 0}
    <div class="empty" data-testid="chat-empty">
      <IconMessageChatbot size={28} />
      <p>{t('mobile.chat.intro')}</p>
      <span>{t('mobile.chat.help')}</span>
    </div>
  {:else}
    {#each messages as msg, i (i)}
      {#if msg.role === 'user'}
        <div class="msg user" data-testid="chat-msg-user">{msg.content}</div>
      {:else}
        <div class="msg assistant" data-testid="chat-msg-assistant">
          {#if msg.error}
            <p class="err">{msg.error}</p>
            {#if msg.errorDetail}
              <p class="err-detail" data-testid="chat-provider-error">{msg.errorDetail}</p>
            {/if}
          {:else}
            <div class="html-content">
              <LazyMilkdownEditor
                content={preprocessItemKeys(msg.content)}
                readonly={true}
                showToolbar={false}
                compact={true}
              />
            </div>
            {#if msg.needsReview}
              <p class="review">⚠ {t('mobile.chat.review')}</p>
            {/if}
          {/if}
        </div>
      {/if}
    {/each}
  {/if}
  {#if loading}
    <div class="msg assistant thinking" data-testid="chat-thinking"><Loader class="spin" size={16} /> {t('mobile.chat.thinking')}</div>
  {/if}
  {#if chatStore.conversationError || chatStore.draftError}
    <p class="err" role="alert">{chatStore.conversationError || t('mobile.chat.draftSaveFailed')}</p>
  {/if}
</div>

<form class="composer" onsubmit={(e) => { e.preventDefault(); send(); }}>
  <Textarea
    bind:value={() => chatStore.draft, chatStore.setDraft}
    onkeydown={onKeydown}
    placeholder={t('mobile.chat.placeholder')}
    rows={1}
    data-testid="chat-input"
    class="mobile-chat-input"
    disabled={!ready}
  />
  <button class="send" disabled={!chatStore.draft.trim() || !ready} data-testid="chat-send" aria-label={t('mobile.chat.send')} type="submit">
    <Send size={18} />
  </button>
</form>
</div>

<style>
  /* Fill the shell's content area: header + scrollable messages + pinned
     composer, so the input sits at the bottom regardless of message count. */
  .chat { height: 100%; display: flex; flex-direction: column; min-height: 0; }

  .chat-header {
    flex-shrink: 0;
    display: flex; align-items: center; gap: 0.5rem;
    min-height: 52px; padding: 0.5rem 0.75rem;
    padding-top: calc(env(safe-area-inset-top, 0px) + 0.5rem);
    background-color: var(--ds-surface); border-bottom: 1px solid var(--ds-border);
  }
  .back, .new-chat {
    display: inline-flex; align-items: center; justify-content: center;
    width: 36px; height: 36px; border: none; background: transparent; color: var(--ds-text); cursor: pointer; flex-shrink: 0;
  }
  .back { margin-left: -6px; }
  .title { flex: 1; display: inline-flex; align-items: center; gap: 0.4rem; font-size: 1.0625rem; font-weight: var(--font-semibold, 600); color: var(--ds-text); }
  .new-chat:disabled { opacity: 0.5; }

  .messages {
    flex: 1 1 auto; min-height: 0; overflow-y: auto; -webkit-overflow-scrolling: touch;
    display: flex; flex-direction: column; gap: 0.6rem; padding: 0.85rem;
  }

  .msg { max-width: 85%; padding: 0.6rem 0.8rem; border-radius: var(--radius-lg, 8px); font-size: 0.9375rem; line-height: 1.5; overflow-wrap: anywhere; }
  .user { align-self: flex-end; background-color: var(--ds-interactive); color: var(--ds-text-inverse, #fff); border-bottom-right-radius: var(--radius-sm, 4px); white-space: pre-wrap; }
  .assistant { align-self: flex-start; background-color: var(--ds-surface-raised); color: var(--ds-text); border: 1px solid var(--ds-border); border-bottom-left-radius: var(--radius-sm, 4px); }
  .assistant :global(.html-content) { font-size: 0.9375rem; }
  .err { margin: 0; color: var(--ds-text-danger, var(--ds-danger)); }
  .err-detail { margin: 4px 0 0; font-size: 12px; word-break: break-word; color: var(--ds-text-subtle); }
  .review { margin: 0.4rem 0 0; font-size: 0.75rem; color: var(--ds-text-warning, var(--ds-text-subtle)); }
  .thinking { display: inline-flex; align-items: center; gap: 0.4rem; color: var(--ds-text-subtle); }
  :global(.spin) { animation: spin 1s linear infinite; }
  @keyframes spin { to { transform: rotate(360deg); } }

  .empty { display: flex; flex-direction: column; align-items: center; gap: 0.4rem; padding: 3rem 1rem; color: var(--ds-text-subtle); text-align: center; }
  .empty p { margin: 0.25rem 0 0; font-weight: var(--font-medium, 500); color: var(--ds-text); }
  .empty span { font-size: 0.8125rem; }

  .composer {
    flex-shrink: 0;
    display: flex; align-items: flex-end; gap: 0.5rem;
    padding: 0.6rem 0.75rem; padding-bottom: calc(env(safe-area-inset-bottom, 0px) + 0.6rem);
    background-color: var(--ds-surface); border-top: 1px solid var(--ds-border);
  }
  .composer :global(.mobile-chat-input) {
    flex: 1; min-width: 0; max-height: 8rem; resize: none;
    padding: 0.55rem 0.7rem; border: 1px solid var(--ds-border); border-radius: var(--radius-lg, 8px);
    background-color: var(--ds-background-input, var(--ds-surface)); color: var(--ds-text);
    font-size: 1rem; font-family: inherit; line-height: 1.4;
  }
  .send {
    flex-shrink: 0; width: 40px; height: 40px; display: inline-flex; align-items: center; justify-content: center;
    border: none; border-radius: var(--radius-full, 9999px);
    background-color: var(--ds-interactive); color: var(--ds-text-inverse, #fff); cursor: pointer;
  }
  .send:disabled { opacity: 0.5; }
</style>
