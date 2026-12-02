import { ai, llmProviders } from '../api/ai.js';
import { agentRuns } from './agentRuns.svelte.js';
import { authStore } from './auth.svelte.js';

let open = $state(false);
let messages = $state([]);
let loading = $state(false);
let error = $state('');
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
let conversationLoading = $state(false);
let workspaceOptionsKey = '';
let historyLoaded = $state(false);
let historyPromise = null;
let historyAfterMessageId = $state(0);
let freshGeneralPending = $state(false);
// Set once a conversation has been started or loaded, so reopening the panel
// resumes it instead of starting over.
let conversationStarted = false;
let sessionEpoch = $state(0);
let authSessionKey = null;

authStore.subscribe(({ user, session, isAuthenticated }) => {
  const nextKey =
    isAuthenticated && user?.id != null
      ? `${user.id}:${session?.id || session?.created_at || session?.expires_at || 'active'}`
      : null;
  if (nextKey === authSessionKey) return;
  authSessionKey = nextKey;
  // Async work checks the epoch before publishing state or making follow-up requests.
  sessionEpoch += 1;
  applyGeneralSession(null, []);
  open = false;
  loading = false;
  error = '';
  connectionId = 0;
  connections = [];
  connectionsLoaded = false;
  itemKeyMap = {};
  sessions = [];
  availableAgents = [];
  conversationLoading = false;
  workspaceOptionsKey = '';
  historyLoaded = false;
  historyPromise = null;
  conversationStarted = false;
  freshGeneralPending = false;
});

function messageID(messagesToInspect) {
  return messagesToInspect.reduce(
    (highest, message) => Math.max(highest, Number(message.id) || 0),
    0
  );
}

function applyGeneralSession(session, storedMessages, afterMessageId = 0) {
  sessionId = session?.id || 0;
  sessionType = 'general';
  sessionWorkspaceId = 0;
  agentProfileId = 0;
  messages = (Array.isArray(storedMessages) ? storedMessages : []).map(toChatMessage);
  historyAfterMessageId = afterMessageId;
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

async function loadGeneralHistory() {
  if (historyLoaded && sessionType === 'general') return;
  if (historyPromise) return historyPromise;
  const epoch = sessionEpoch;
  historyPromise = (async () => {
    try {
      const session = await ai.getGeneralSession();
      if (epoch !== sessionEpoch) return;
      let stored = [];
      if (session?.id) {
        stored = await ai.getSessionMessages(session.id);
      }
      if (epoch !== sessionEpoch) return;
      applyGeneralSession(session, stored);
      historyLoaded = true;
      conversationStarted = true;
      freshGeneralPending = false;
    } catch (err) {
      if (epoch === sessionEpoch) console.error('Failed to load agent conversation:', err);
    } finally {
      if (epoch === sessionEpoch) historyPromise = null;
    }
  })();
  return historyPromise;
}

async function startNewGeneralChat() {
  if (conversationLoading) return;
  const epoch = sessionEpoch;
  conversationLoading = true;
  try {
    const session = await ai.getGeneralSession();
    if (epoch !== sessionEpoch) return;
    const stored = session?.id ? await ai.getSessionMessages(session.id) : [];
    if (epoch !== sessionEpoch) return;
    applyGeneralSession(session, stored, messageID(Array.isArray(stored) ? stored : []));
    messages = [];
    error = '';
    itemKeyMap = {};
    historyLoaded = true;
    conversationStarted = true;
    freshGeneralPending = false;
    return true;
  } catch (err) {
    if (epoch !== sessionEpoch) return;
    error = err.message || 'Conversation could not be started';
    return false;
  } finally {
    if (epoch === sessionEpoch) conversationLoading = false;
  }
}

async function loadSession(session) {
  if (!session?.id) return;
  const epoch = sessionEpoch;
  conversationLoading = true;
  historyLoaded = false;
  try {
    const stored = await ai.getSessionMessages(session.id);
    if (epoch !== sessionEpoch) return;
    sessionId = session.id;
    sessionType = session.session_type || 'standard';
    sessionWorkspaceId = session.workspace_id || 0;
    agentProfileId = session.agent_profile_id || 0;
    historyAfterMessageId = 0;
    messages = (Array.isArray(stored) ? stored : []).map(toChatMessage);
    error = '';
    itemKeyMap = {};
    historyLoaded = true;
    conversationStarted = true;
    freshGeneralPending = false;
  } catch (err) {
    if (epoch === sessionEpoch) error = err.message || 'Conversation could not be loaded';
  } finally {
    if (epoch === sessionEpoch) conversationLoading = false;
  }
}

/**
 * Called each time the chat panel opens. The first open starts a fresh general
 * chat; later opens keep whatever conversation the user last had. An agent
 * chat survives only where it can still be used: the backend rejects a turn
 * outside its workspace or without edit there, so it falls back to general.
 *
 * @param {number} workspaceId the route's workspace, 0 off workspace routes
 * @param {boolean} allowStandard user can use agent chats in that workspace
 * @param {(workspaceId: number) => boolean} canChatIn user may chat in a workspace
 */
async function resumeConversation(workspaceId, allowStandard, canChatIn) {
  const epoch = sessionEpoch;
  await prepareWorkspaceOptions(workspaceId, allowStandard);
  if (epoch !== sessionEpoch) return;
  if (!conversationStarted || freshGeneralPending) {
    freshGeneralPending = true;
    return startNewGeneralChat();
  }
  if (sessionType !== 'standard') return;
  const current = sessions.find((session) => session.id === sessionId);
  if (!current || !canChatIn(Number(current.workspace_id))) {
    // Leave the unavailable session even if fetching general history fails.
    applyGeneralSession(null, []);
    historyLoaded = false;
    itemKeyMap = {};
    freshGeneralPending = true;
    return startNewGeneralChat();
  }
}

async function prepareWorkspaceOptions(workspaceId, allowStandard) {
  const epoch = sessionEpoch;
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
      ai.listSessions(),
      allWorkspaces ? [] : ai.listAvailableStandardAgents(normalizedWorkspaceId),
    ]);
    if (epoch !== sessionEpoch) return;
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
    if (epoch !== sessionEpoch) return;
    console.error('Failed to load agent conversations:', err);
    // Forget the key so the next open retries instead of keeping the picker hidden.
    workspaceOptionsKey = '';
    sessions = [];
    availableAgents = [];
  }
}

async function selectConversation(value, workspaceId) {
  if (loading || conversationLoading) return;
  if (value === 'general') {
    const epoch = sessionEpoch;
    conversationLoading = true;
    historyLoaded = false;
    try {
      await loadGeneralHistory();
    } finally {
      if (epoch === sessionEpoch) conversationLoading = false;
    }
    return;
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
  if (!normalizedWorkspaceId || !normalizedProfileId || conversationLoading) return;
  const epoch = sessionEpoch;
  conversationLoading = true;
  try {
    const agent = availableAgents.find((candidate) => candidate.id === normalizedProfileId);
    const session = await ai.createStandardSession(normalizedWorkspaceId, {
      agent_profile_id: normalizedProfileId,
      ...(agent?.name ? { title: agent.name } : {}),
    });
    if (epoch !== sessionEpoch) return;
    sessions = [session, ...sessions.filter((candidate) => candidate.id !== session.id)];
    await loadSession(session);
  } catch (err) {
    if (epoch === sessionEpoch) error = err.message || 'Conversation could not be created';
  } finally {
    if (epoch === sessionEpoch) conversationLoading = false;
  }
}

async function archiveCurrentSession() {
  if (sessionType !== 'standard' || !sessionId || conversationLoading) return;
  const epoch = sessionEpoch;
  conversationLoading = true;
  const archivedID = sessionId;
  try {
    await ai.archiveSession(archivedID);
    if (epoch !== sessionEpoch) return;
    sessions = sessions.filter((session) => session.id !== archivedID);
    historyLoaded = false;
    await loadGeneralHistory();
  } catch (err) {
    if (epoch === sessionEpoch) error = err.message || 'Conversation could not be archived';
  } finally {
    if (epoch === sessionEpoch) conversationLoading = false;
  }
}

async function loadConnections() {
  if (connectionsLoaded) return;
  const epoch = sessionEpoch;
  try {
    const result = await llmProviders.getEnabled();
    if (epoch !== sessionEpoch) return;
    connections = Array.isArray(result) ? result : [];
    connectionsLoaded = true;
  } catch (err) {
    if (epoch === sessionEpoch) console.error('Failed to load LLM connections:', err);
  }
}

function toggle() {
  open = !open;
  if (open && !connectionsLoaded) {
    loadConnections();
  }
  if (open && !historyLoaded && !freshGeneralPending) {
    loadGeneralHistory();
  }
}

function show() {
  open = true;
  if (!connectionsLoaded) {
    loadConnections();
  }
  if (!historyLoaded && !freshGeneralPending) {
    loadGeneralHistory();
  }
}

function hide() {
  open = false;
}

async function sendMessage(text, context) {
  if (!text.trim() || loading) return;
  const epoch = sessionEpoch;
  loading = true;
  error = '';

  try {
    if (freshGeneralPending) {
      // An empty fallback chat must not send with saved General context.
      if (!(await startNewGeneralChat())) return;
    } else if (!historyLoaded) {
      await loadGeneralHistory();
    }
    if (epoch !== sessionEpoch) return;
    messages = [...messages, { role: 'user', content: text }];
    const result =
      sessionType === 'general'
        ? await ai.chat(
            text,
            connectionId || undefined,
            sessionId || undefined,
            context,
            historyAfterMessageId
          )
        : await ai.chat(text, undefined, sessionId || undefined, context);
    if (epoch !== sessionEpoch) return;
    sessionId = result.session_id || sessionId;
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
    if (epoch !== sessionEpoch) return;
    error = err.message || 'Failed to get a response';
    const errorMsg = {
      role: 'assistant',
      content: '',
      error: error,
      // The server attaches the provider's message only for system admins; it
      // is the actionable part of a rejected request.
      errorDetail: err?.details?.provider_error || '',
    };
    messages = [...messages, errorMsg];
  } finally {
    if (epoch === sessionEpoch) loading = false;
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
  if (loading) return;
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

function clearHistory() {
  if (sessionType === 'general') {
    historyAfterMessageId = Math.max(historyAfterMessageId, messageID(messages));
    historyLoaded = true;
  } else {
    historyLoaded = false;
  }
  messages = [];
  error = '';
  itemKeyMap = {};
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
  get sessionEpoch() {
    return sessionEpoch;
  },
  get freshGeneralPending() {
    return freshGeneralPending;
  },
  get open() {
    return open;
  },
  get messages() {
    return messages;
  },
  get loading() {
    return loading;
  },
  get error() {
    return error;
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
    return conversationLoading;
  },
  toggle,
  show,
  hide,
  sendMessage,
  retryLastMessage,
  clearHistory,
  loadConnections,
  loadGeneralHistory,
  startNewGeneralChat,
  prepareWorkspaceOptions,
  resumeConversation,
  selectConversation,
  startStandardConversation,
  archiveCurrentSession,
};
