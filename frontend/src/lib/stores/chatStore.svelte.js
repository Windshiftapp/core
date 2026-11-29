import { ai, llmProviders } from '../api/ai.js';
import { agentRuns } from './agentRuns.svelte.js';
import { authStore } from './auth.svelte.js';

let messages = $state([]);
let loading = $state(false);
let conversationError = $state('');
let connectionId = $state(0);
let connections = $state([]);
let connectionsLoaded = $state(false);
let itemKeyMap = $state({});
let sessionId = $state(0);
let sessionType = $state('general');
let sessionWorkspaceId = $state(0);
let agentProfileId = $state(0);
let sessions = $state([]);
let availableAgents = $state([]);
let switchingConversation = $state(false);
let workspaceOptionsKey = '';
let historyLoaded = $state(false);
let historyPromise = $state.raw(null);
let identity = $state(null);
let controller = new AbortController();
let generalSessionId = 0;
let draft = $state('');
let savedDraft = '';
let draftError = $state(false);
let draftTimer;
let draftSave = null;

function applyGeneralSession(session, storedMessages, savedBeforeLoad = savedDraft) {
  const sameSession = sessionId === session.id;
  // Keep the live tool trace for turns that are already on screen.
  const liveTurns = sameSession
    ? new Map(
        messages
          .filter((message) => message.id && message.toolCalls)
          .map((message) => [message.id, message])
      )
    : new Map();
  if (!sameSession) itemKeyMap = {};

  if (generalSessionId !== session.id) {
    clearTimeout(draftTimer);
    draftSave = null;
    generalSessionId = session.id;
    draft = savedDraft = session.draft ?? '';
    draftError = false;
  } else if (!draftSave && draft === savedDraft && savedDraft === savedBeforeLoad) {
    draft = savedDraft = session.draft ?? '';
  }

  sessionId = session.id;
  sessionType = 'general';
  sessionWorkspaceId = 0;
  agentProfileId = 0;
  messages = (Array.isArray(storedMessages) ? storedMessages : []).map(
    (message) => liveTurns.get(message.id) ?? toChatMessage(message)
  );
  historyLoaded = true;
}

/**
 * Normalize a stored or live message into the shape the panel renders. Model
 * and usage are carried through so a turn's metering survives a reload — the
 * fields are absent on user turns, which is why this maps defensively rather
 * than spreading.
 */
function toChatMessage(message) {
  const normalized = {
    id: message.id,
    role: message.role,
    content: message.content,
  };
  if (message.model) normalized.model = message.model;
  if (message.usage) normalized.usage = message.usage;
  return normalized;
}

function loadGeneralHistory(force = false) {
  if (!identity || (!force && (switchingConversation || (loading && sessionType === 'general'))))
    return;
  if (historyPromise) return historyPromise;
  const { signal } = controller;
  const savedBeforeLoad = savedDraft;
  historyPromise = (async () => {
    try {
      let session = await ai.getGeneralSession({ signal });
      let stored;
      try {
        stored = await ai.getSessionMessages(session.id, { signal });
      } catch (err) {
        // Another client may replace the session between the two reads.
        if (err.status !== 404 || signal.aborted) throw err;
        session = await ai.getGeneralSession({ signal });
        stored = await ai.getSessionMessages(session.id, { signal });
      }
      if (signal.aborted) return;
      applyGeneralSession(session, stored, savedBeforeLoad);
      conversationError = '';
    } catch (err) {
      if (!signal.aborted) conversationError = err.message || 'Conversation could not be loaded';
    } finally {
      if (!signal.aborted) historyPromise = null;
    }
  })();
  return historyPromise;
}

function setDraft(value) {
  if (!identity || !generalSessionId || value === draft) return;
  draft = value;
  clearTimeout(draftTimer);
  draftTimer = setTimeout(() => void flushDraft(), 300);
}

function flushDraft() {
  clearTimeout(draftTimer);
  if (draftSave) return draftSave;
  if (!identity || !generalSessionId || draft === savedDraft) {
    draftError = false;
    return Promise.resolve(true);
  }

  const id = generalSessionId;
  const { signal } = controller;
  const isCurrent = () => !signal.aborted && id === generalSessionId;
  draftSave = (async () => {
    try {
      while (isCurrent() && draft !== savedDraft) {
        const text = draft;
        await ai.saveGeneralDraft(id, text, { signal, timeout: 2500 });
        if (!isCurrent()) return false;
        savedDraft = text;
      }
      draftError = false;
      return true;
    } catch (err) {
      if (isCurrent()) {
        draftError = true;
        if (err.status === 404 && sessionType === 'general' && !switchingConversation) {
          void loadGeneralHistory(true);
        }
      }
      return false;
    } finally {
      if (isCurrent()) draftSave = null;
    }
  })();
  return draftSave;
}

async function startNewGeneralChat() {
  if (loading || switchingConversation || historyPromise || !sessionId || sessionType !== 'general')
    return;
  switchingConversation = true;
  conversationError = '';
  clearTimeout(draftTimer);
  const { signal } = controller;
  try {
    const session = await ai.resetGeneralSession(sessionId, { signal });
    if (signal.aborted) return;
    applyGeneralSession(session, []);
    await loadGeneralHistory(true);
  } catch (err) {
    if (!signal.aborted) {
      conversationError = err.message || 'Conversation could not be started';
      void flushDraft();
    }
  } finally {
    if (!signal.aborted) switchingConversation = false;
  }
}

async function loadSession(session) {
  if (!session?.id) return;
  switchingConversation = true;
  const { signal } = controller;
  try {
    const stored = await ai.getSessionMessages(session.id, { signal });
    if (signal.aborted) return;
    sessionId = session.id;
    sessionType = session.session_type || 'standard';
    sessionWorkspaceId = session.workspace_id || 0;
    agentProfileId = session.agent_profile_id || 0;
    messages = (Array.isArray(stored) ? stored : []).map(toChatMessage);
    conversationError = '';
    itemKeyMap = {};
    historyLoaded = true;
  } catch (err) {
    if (!signal.aborted) conversationError = err.message || 'Conversation could not be loaded';
  } finally {
    if (!signal.aborted) switchingConversation = false;
  }
}

/**
 * Called each time the chat panel opens. General is restored from the server. An agent
 * chat survives only where it can still be used: the backend rejects a turn
 * outside its workspace or without edit there, so it falls back to general.
 *
 * @param {number} workspaceId the route's workspace, 0 off workspace routes
 * @param {boolean} allowStandard user can use agent chats in that workspace
 * @param {(workspaceId: number) => boolean} canChatIn user may chat in a workspace
 */
async function resumeConversation(workspaceId, allowStandard, canChatIn) {
  const options = prepareWorkspaceOptions(workspaceId, allowStandard);
  if (
    sessionType !== 'standard' ||
    (workspaceId && workspaceId !== sessionWorkspaceId) ||
    !canChatIn(sessionWorkspaceId)
  ) {
    await loadGeneralHistory();
  }
  await options;
}

async function prepareWorkspaceOptions(workspaceId, allowStandard) {
  if (!identity) return;
  const { signal } = controller;
  const normalizedWorkspaceId = Number(workspaceId) || 0;
  // Off workspace routes ('all') the picker offers the user's existing agent
  // chats from every workspace; agents and new chats stay workspace-scoped.
  let key = 'all';
  if (normalizedWorkspaceId) key = allowStandard ? String(normalizedWorkspaceId) : 'none';
  if (workspaceOptionsKey === key) return;
  workspaceOptionsKey = key;

  if (key === 'none') {
    sessions = [];
    availableAgents = [];
    return;
  }

  const allWorkspaces = key === 'all';
  try {
    const [sessionResult, agentResult] = await Promise.all([
      ai.listSessions(false, { signal }),
      allWorkspaces ? [] : ai.listAvailableStandardAgents(normalizedWorkspaceId, { signal }),
    ]);
    if (signal.aborted || workspaceOptionsKey !== key) return;
    sessions = (Array.isArray(sessionResult) ? sessionResult : []).filter(
      (session) =>
        session.session_type === 'standard' &&
        !session.archived_at &&
        (allWorkspaces
          ? Boolean(session.workspace_id)
          : Number(session.workspace_id) === normalizedWorkspaceId)
    );
    availableAgents = Array.isArray(agentResult) ? agentResult : [];
  } catch (err) {
    if (signal.aborted || workspaceOptionsKey !== key) return;
    console.error('Failed to load agent conversations:', err);
    // Forget the key so the next open retries instead of keeping the picker hidden.
    workspaceOptionsKey = '';
    sessions = [];
    availableAgents = [];
  }
}

async function selectConversation(value, workspaceId) {
  if (loading || switchingConversation || historyPromise) return;
  if (value === 'general') {
    return loadGeneralHistory();
  }
  if (String(value).startsWith('session:')) {
    const id = Number(String(value).slice('session:'.length));
    const session = sessions.find((candidate) => candidate.id === id);
    if (session) return loadSession(session);
    return;
  }
  if (String(value).startsWith('new:')) {
    const profileId = Number(String(value).slice('new:'.length));
    return startStandardConversation(workspaceId, profileId);
  }
}

async function startStandardConversation(workspaceId, profileId = agentProfileId) {
  const normalizedWorkspaceId = Number(workspaceId) || 0;
  const normalizedProfileId = Number(profileId) || 0;
  if (
    !identity ||
    !normalizedWorkspaceId ||
    !normalizedProfileId ||
    loading ||
    switchingConversation ||
    historyPromise
  )
    return;
  switchingConversation = true;
  const { signal } = controller;
  try {
    const agent = availableAgents.find((candidate) => candidate.id === normalizedProfileId);
    const session = await ai.createStandardSession(
      normalizedWorkspaceId,
      { agent_profile_id: normalizedProfileId, ...(agent?.name ? { title: agent.name } : {}) },
      { signal }
    );
    if (signal.aborted) return;
    sessions = [session, ...sessions.filter((candidate) => candidate.id !== session.id)];
    await loadSession(session);
  } catch (err) {
    if (!signal.aborted) conversationError = err.message || 'Conversation could not be created';
  } finally {
    if (!signal.aborted) switchingConversation = false;
  }
}

async function archiveCurrentSession() {
  if (
    sessionType !== 'standard' ||
    !sessionId ||
    loading ||
    switchingConversation ||
    historyPromise
  )
    return;
  switchingConversation = true;
  const archivedID = sessionId;
  const { signal } = controller;
  try {
    await ai.archiveSession(archivedID, { signal });
    if (signal.aborted) return;
    sessions = sessions.filter((session) => session.id !== archivedID);
    historyLoaded = false;
    await loadGeneralHistory(true);
  } catch (err) {
    if (!signal.aborted) conversationError = err.message || 'Conversation could not be archived';
  } finally {
    if (!signal.aborted) switchingConversation = false;
  }
}

async function loadConnections() {
  if (!identity || connectionsLoaded) return;
  const { signal } = controller;
  try {
    const result = await llmProviders.getEnabled({ signal });
    if (signal.aborted) return;
    connections = Array.isArray(result) ? result : [];
    connectionsLoaded = true;
  } catch (err) {
    if (!signal.aborted) console.error('Failed to load LLM connections:', err);
  }
}

async function sendMessage(text, context) {
  if (!text.trim() || !historyLoaded || loading || switchingConversation || historyPromise) return;
  const { signal } = controller;
  const id = sessionId;
  const general = sessionType === 'general';
  const isCurrent = () => !signal.aborted && sessionId === id;
  loading = true;
  conversationError = '';

  try {
    if (general && draft === text && !(await flushDraft())) return;
    if (!isCurrent()) return;
    messages = [...messages, { role: 'user', content: text }];

    // Let an admitted turn finish on the server even if its account signs out.
    const result = await ai.chat(
      text,
      general ? connectionId || undefined : undefined,
      id,
      context
    );
    if (!isCurrent()) return;
    if (general && draft === text) {
      draft = savedDraft = '';
      draftError = false;
    }
    const assistantMsg = {
      id: result.message_id,
      role: 'assistant',
      content: result.answer || '',
      toolCalls: result.tool_calls || [],
      iterations: result.iterations || 0,
      maxIterations: result.max_iterations || 0,
      stopReason: result.stop_reason || '',
      needsReview: result.needs_review || false,
      reviewReasons: result.review_reasons || [],
      model: result.model || '',
      usage: result.usage || null,
    };
    messages = [...messages, assistantMsg];
    extractItemKeys(assistantMsg.toolCalls);
    agentRuns.emit();
  } catch (err) {
    if (!isCurrent()) return;
    if (general && err.status === 409) {
      await loadGeneralHistory(true);
      if (isCurrent()) conversationError = err.message;
      return;
    }
    const errorMsg = {
      role: 'assistant',
      content: '',
      error: err.message || 'Failed to get a response',
      // The server attaches the provider's message only for system admins; it
      // is the actionable part of a rejected request.
      errorDetail: err?.details?.provider_error || '',
    };
    messages = [...messages, errorMsg];
  } finally {
    if (!signal.aborted) loading = false;
  }
}

function extractItemKeys(toolCalls) {
  if (!Array.isArray(toolCalls)) return;
  const newEntries = {};
  for (const tc of toolCalls) {
    if (!tc.result) continue;
    let parsed;
    try {
      parsed = JSON.parse(tc.result);
    } catch {
      continue;
    }
    // Collect items from list/search results or single-item detail
    const items = parsed.items || (parsed.key ? [parsed] : []);
    for (const item of items) {
      if (item.key && item.id && item.workspace_id) {
        newEntries[item.key] = { id: item.id, workspaceId: item.workspace_id };
      }
    }
  }
  if (Object.keys(newEntries).length > 0) {
    itemKeyMap = { ...itemKeyMap, ...newEntries };
  }
}

function retryLastMessage() {
  if (loading || switchingConversation || historyPromise) return;
  // Remove the last assistant error message
  const lastMsg = messages[messages.length - 1];
  if (!lastMsg?.error) return;
  const withoutError = messages.slice(0, -1);
  // Find the last user message to re-send
  let userText = '';
  for (let i = withoutError.length - 1; i >= 0; i--) {
    if (withoutError[i].role === 'user') {
      userText = withoutError[i].content;
      break;
    }
  }
  if (!userText) return;
  // Remove both the error and the user message, then re-send
  messages = withoutError.slice(0, -1);
  sendMessage(userText);
}

const unsubscribeAuth = authStore.subscribe(({ user, session, isAuthenticated }) => {
  const nextIdentity =
    isAuthenticated && user?.id != null
      ? `${user.id}:${session?.id || session?.created_at || 'active'}`
      : null;
  if (identity === nextIdentity) return;

  controller.abort();
  controller = new AbortController();
  clearTimeout(draftTimer);
  draftSave = null;
  historyPromise = null;
  generalSessionId = 0;
  draft = savedDraft = '';
  draftError = false;
  messages = [];
  loading = false;
  conversationError = '';
  itemKeyMap = {};
  connectionId = 0;
  connections = [];
  connectionsLoaded = false;
  sessionId = 0;
  sessionType = 'general';
  sessionWorkspaceId = 0;
  agentProfileId = 0;
  sessions = [];
  availableAgents = [];
  switchingConversation = false;
  workspaceOptionsKey = '';
  historyLoaded = false;
  identity = nextIdentity;
});

const unregisterSignOut = authStore.onBeforeSignOut(flushDraft);
if (import.meta.hot) {
  import.meta.hot.dispose(() => {
    unsubscribeAuth();
    unregisterSignOut();
    controller.abort();
    clearTimeout(draftTimer);
  });
}

// Rewrite bare item keys (ACME-123) into markdown links when a prior item
// search resolved the key, so read-only chat rendering links them.
export function preprocessItemKeys(text) {
  if (!text) return '';
  return text.replace(/\b([A-Z]{2,10}-\d+)\b/g, (_match, key) => {
    const item = itemKeyMap?.[key];
    const href = item ? `/workspaces/${item.workspaceId}/items/${item.id}` : '#';
    return `[${key}](${href})`;
  });
}

export const chatStore = {
  get identity() {
    return identity;
  },
  get messages() {
    return messages;
  },
  get loading() {
    return loading;
  },
  get conversationError() {
    return conversationError;
  },
  get draft() {
    return draft;
  },
  get draftError() {
    return draftError;
  },
  get ready() {
    return historyLoaded && !loading && !switchingConversation && !historyPromise;
  },
  get connectionId() {
    return connectionId;
  },
  set connectionId(val) {
    connectionId = val;
  },
  get connections() {
    return connections;
  },
  get itemKeyMap() {
    return itemKeyMap;
  },
  get sessionId() {
    return sessionId;
  },
  get sessionType() {
    return sessionType;
  },
  get sessionWorkspaceId() {
    return sessionWorkspaceId;
  },
  get agentProfileId() {
    return agentProfileId;
  },
  get sessions() {
    return sessions;
  },
  get availableAgents() {
    return availableAgents;
  },
  get conversationLoading() {
    return switchingConversation || Boolean(historyPromise);
  },
  setDraft,
  flushDraft,
  sendMessage,
  retryLastMessage,
  loadConnections,
  loadGeneralHistory,
  startNewGeneralChat,
  resumeConversation,
  selectConversation,
  startStandardConversation,
  archiveCurrentSession,
};
