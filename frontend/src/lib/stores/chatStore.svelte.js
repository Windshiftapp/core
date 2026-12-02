import { ai, llmProviders } from '../api/ai.js';
import { agentRuns } from './agentRuns.svelte.js';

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
// Set once a conversation has been started or loaded, so reopening the panel
// resumes it instead of starting over.
let conversationStarted = false;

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
  historyPromise = (async () => {
    try {
      const session = await ai.getGeneralSession();
      let stored = [];
      if (session?.id) {
        stored = await ai.getSessionMessages(session.id);
      }
      applyGeneralSession(session, stored);
      historyLoaded = true;
    } catch (err) {
      console.error('Failed to load agent conversation:', err);
    } finally {
      historyPromise = null;
    }
  })();
  return historyPromise;
}

async function startNewGeneralChat() {
  if (conversationLoading) return;
  conversationLoading = true;
  try {
    const session = await ai.getGeneralSession();
    const stored = session?.id ? await ai.getSessionMessages(session.id) : [];
    applyGeneralSession(session, stored, messageID(Array.isArray(stored) ? stored : []));
    messages = [];
    error = '';
    itemKeyMap = {};
    historyLoaded = true;
    conversationStarted = true;
  } catch (err) {
    error = err.message || 'Conversation could not be started';
  } finally {
    conversationLoading = false;
  }
}

async function loadSession(session) {
  if (!session?.id) return;
  conversationLoading = true;
  historyLoaded = false;
  try {
    const stored = await ai.getSessionMessages(session.id);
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
  } catch (err) {
    error = err.message || 'Conversation could not be loaded';
  } finally {
    conversationLoading = false;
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
  await prepareWorkspaceOptions(workspaceId, allowStandard);
  if (!conversationStarted) {
    await startNewGeneralChat();
    return;
  }
  if (sessionType !== 'standard') return;
  const current = sessions.find((session) => session.id === sessionId);
  if (!current || !canChatIn(Number(current.workspace_id))) {
    // Leave the unavailable session even if fetching general history fails.
    applyGeneralSession(null, []);
    historyLoaded = false;
    await startNewGeneralChat();
  }
}

async function prepareWorkspaceOptions(workspaceId, allowStandard) {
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
    conversationLoading = true;
    historyLoaded = false;
    try {
      await loadGeneralHistory();
    } finally {
      conversationLoading = false;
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
  conversationLoading = true;
  try {
    const agent = availableAgents.find((candidate) => candidate.id === normalizedProfileId);
    const session = await ai.createStandardSession(normalizedWorkspaceId, {
      agent_profile_id: normalizedProfileId,
      ...(agent?.name ? { title: agent.name } : {}),
    });
    sessions = [session, ...sessions.filter((candidate) => candidate.id !== session.id)];
    await loadSession(session);
  } catch (err) {
    error = err.message || 'Conversation could not be created';
  } finally {
    conversationLoading = false;
  }
}

async function archiveCurrentSession() {
  if (sessionType !== 'standard' || !sessionId || conversationLoading) return;
  conversationLoading = true;
  const archivedID = sessionId;
  try {
    await ai.archiveSession(archivedID);
    sessions = sessions.filter((session) => session.id !== archivedID);
    historyLoaded = false;
    await loadGeneralHistory();
  } catch (err) {
    error = err.message || 'Conversation could not be archived';
  } finally {
    conversationLoading = false;
  }
}

async function loadConnections() {
  if (connectionsLoaded) return;
  try {
    const result = await llmProviders.getEnabled();
    connections = Array.isArray(result) ? result : [];
    connectionsLoaded = true;
  } catch (err) {
    console.error('Failed to load LLM connections:', err);
  }
}

function toggle() {
  open = !open;
  if (open && !connectionsLoaded) {
    loadConnections();
  }
  if (open && !historyLoaded) {
    loadGeneralHistory();
  }
}

function show() {
  open = true;
  if (!connectionsLoaded) {
    loadConnections();
  }
  if (!historyLoaded) {
    loadGeneralHistory();
  }
}

function hide() {
  open = false;
}

async function sendMessage(text, context) {
  if (!text.trim() || loading) return;
  if (!historyLoaded) {
    await loadGeneralHistory();
  }

  const userMsg = { role: 'user', content: text };
  messages = [...messages, userMsg];
  loading = true;
  error = '';

  try {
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
    loading = false;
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
