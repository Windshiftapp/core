<script>
  import { onDestroy, onMount, untrack } from 'svelte';
  import { workspaceConditionOperators } from './conditionOperators.js';
  import { fetchV2Data } from '../../api/core.js';
  import { queryLanguage } from '../../api/queryLanguage.js';
  import { customFields as customFieldsApi } from '../../api/configuration.js';
  import { assetSets as assetSetsApi, assetTypes as assetTypesApi, assetCategories as assetCategoriesApi, assetStatuses as assetStatusesApi } from '../../api/assets.js';
  import { completionFieldToFilterField } from '../../utils/qlCompletion.js';
  import PlaceholderFieldLabel from './PlaceholderFieldLabel.svelte';
  import X from '@lucide/svelte/icons/x';
  import { toHotkeyString, getShortcutDisplay } from '../../utils/keyboardShortcuts.js';
  import { actionCapabilities } from '../../api/ai.js';
  import { agentBindings } from '../../api/agentBindings.js';
  import { actions } from '../../api/actions.js';
  import { milestones as milestonesApi } from '../../api/planning.js';
  import { teams as teamsApi } from '../../api/teams.js';
  import { cannedResponses as cannedResponsesApi, itemTypes as itemTypesApi, linkTypes as linkTypesApi } from '../../api/configuration.js';
  import { statusCategories as statusCategoriesApi } from '../../api/workflows.js';
  import { getAssignableUsers } from '../../api/users.js';
  import { labels } from '../../api/misc.js';
  import FieldSelector from '../../pickers/FieldSelector.svelte';
  import MilestoneCombobox from '../../pickers/MilestoneCombobox.svelte';
  import { actionNodeDefinitions, nodePresentation, triggerLabel, minimapNodeColor, minimapNodeStroke } from './shared/actionNodeDefinitions.js';
  import CreateMilestoneConfigPanel from './CreateMilestoneConfigPanel.svelte';
  import ScriptConfigPanel from './ScriptConfigPanel.svelte';
  import UpdateAssetConfigPanel from './UpdateAssetConfigPanel.svelte';
  import CreateAssetConfigPanel from './CreateAssetConfigPanel.svelte';
  import PlaceholderReferenceModal from './PlaceholderReferenceModal.svelte';
  import BaseActionFlowEditor from './shared/BaseActionFlowEditor.svelte';
  import HttpHeadersEditor from './shared/HttpHeadersEditor.svelte';
  import { getFieldSelectorValue, backendFieldName, standardFieldTypes, collectOutputFields, isValidOutputFieldName, conditionFieldScope, stripConditionScope, scopeConditionFieldName } from './shared/fieldNameMapping.js';
  import { t } from '../../stores/i18n.svelte.js';
  import { objectDisplayName } from '../../utils/systemLabels.js';
  import Checkbox from '../../components/Checkbox.svelte';
  import Input from '../../components/Input.svelte';
  import Select from '../../components/Select.svelte';
  import Textarea from '../../components/Textarea.svelte';
  import UserPicker from '../../pickers/UserPicker.svelte';
  import RolePicker from '../../pickers/RolePicker.svelte';
  import { actionFlowStore } from '../../stores/actionFlowStore.svelte.js';
  import { permissionStore } from '../../stores/permissions.svelte.js';
  import { agentRuns } from '../../stores/agentRuns.svelte.js';
  import { infoToast } from '../../stores/toasts.svelte.js';

  let {
    action,
    statuses = [],
    statusesState = 'ready',
    onSave,
    onCancel
  } = $props();

  let showPlaceholderModal = $state(false);
  const idleLookup = { items: [], state: 'idle' };
  let lookups = $state({});
  const lookup = (key) => lookups[key] ?? idleLookup;
  let milestones = $derived(lookup('milestones').items);
  let teams = $derived(lookup('teams').items);
  let linkTypes = $derived(lookup('linkTypes').items);
  let itemTypes = $derived(lookup('itemTypes').items);
  let statusCategories = $derived(lookup('statusCategories').items);
  let assignableUsers = $derived(lookup('users').items);
  let cannedResponses = $derived(lookup('cannedResponses').items.filter((response) => response.is_active !== false));
  let workspaceLabels = $derived(lookup('labels').items);
  let assetSets = $state({ items: [], state: 'idle' });
  let assetReferenceFields = $state({ items: [], state: 'idle' });
  let assetDestinations = $state({});
  let assetFieldsByType = $state({});
  const assetSetRequests = new Map();
  const assetFieldRequests = new Map();
  let hasAssetNodes = $derived(actionFlowStore.nodes.some((node) => ['create_asset', 'update_asset'].includes(node.type)));
  let hasAssetUpdates = $derived(actionFlowStore.nodes.some((node) => node.type === 'update_asset'));
  let hasRunnerPools = $derived(actionFlowStore.nodes.some((node) => node.type === 'container_run' && node.data?.config?.pool_capability_id));
  let runnerPools = $state({ items: [], state: 'idle' });
  let codingAgents = $derived((lookup('agentBindings').items || []).filter((binding) =>
    binding.profile_type === 'coding' && binding.lifecycle === 'ready'
  ));

  function sourceAssetSet(config) {
    if (!config?.source_field_id) return config?.asset_set_id || 0;
    const source = assetReferenceFields.items.find((field) => String(field.id) === String(config?.source_field_id) || field.field_name === config?.source_field_id);
    return config?.asset_set_id || source?.field_config?.asset_set_id || 0;
  }
  let assetScopes = $derived(actionFlowStore.nodes.filter((node) => ['create_asset', 'update_asset'].includes(node.type))
    .map((node) => ({ setId: sourceAssetSet(node.data?.config), typeId: node.data?.config?.asset_type_id || 0 })));
  let assetSetKeys = $derived([...new Set(assetScopes.map((scope) => scope.setId).filter(Boolean))].sort((a, b) => a - b).join(','));

  onDestroy(() => { assetSetRequests.clear(); assetFieldRequests.clear(); });

  $effect(() => {
    if (!hasAssetNodes) { assetSets = { items: [], state: 'idle' }; return; }
    let active = true;
    assetSets = { items: [], state: 'loading' };
    assetSetsApi.getAll().then((items) => { if (active) assetSets = { items: items || [], state: 'ready' }; })
      .catch(() => { if (active) assetSets = { items: [], state: 'error' }; });
    return () => { active = false; };
  });
  $effect(() => {
    if (!hasAssetUpdates) { assetReferenceFields = { items: [], state: 'idle' }; return; }
    let active = true;
    assetReferenceFields = { items: [], state: 'loading' };
    customFieldsApi.getAll().then((items) => { if (active) assetReferenceFields = { items: items || [], state: 'ready' }; })
      .catch(() => { if (active) assetReferenceFields = { items: [], state: 'error' }; });
    return () => { active = false; };
  });
  $effect(() => {
    const workspaceId = action?.workspace_id;
    if (!hasRunnerPools || !workspaceId) { runnerPools = { items: [], state: 'idle' }; return; }
    let active = true;
    runnerPools = { items: [], state: 'loading' };
    actionCapabilities.getForWorkspace(workspaceId, 'runner_pool').then((items) => { if (active) runnerPools = { items: items || [], state: 'ready' }; })
      .catch(() => { if (active) runnerPools = { items: [], state: 'error' }; });
    return () => { active = false; };
  });

  $effect(() => {
    const keys = assetSetKeys ? assetSetKeys.split(',') : [];
    untrack(() => {
      for (const key of assetSetRequests.keys()) if (!keys.includes(key)) assetSetRequests.delete(key);
      assetDestinations = Object.fromEntries(Object.entries(assetDestinations).filter(([key]) => keys.includes(key)));
      for (const key of keys) {
        if (assetSetRequests.has(key)) continue;
        const token = Symbol(key);
        assetSetRequests.set(key, token);
        assetDestinations[key] = {
          types: { items: [], state: 'loading' }, categories: { items: [], state: 'loading' }, statuses: { items: [], state: 'loading' },
        };
        const requests = { types: () => assetTypesApi.getAll(key), categories: () => assetCategoriesApi.getAll(key), statuses: () => assetStatusesApi.getAll(key) };
        for (const [kind, request] of Object.entries(requests)) {
          request().then((items) => {
            if (assetSetRequests.get(key) === token) assetDestinations[key][kind] = { items: items || [], state: 'ready' };
          }).catch(() => {
            if (assetSetRequests.get(key) === token) assetDestinations[key][kind] = { items: [], state: 'error' };
          });
        }
      }
    });
  });

  $effect(() => {
    const scopes = assetScopes.filter((scope) => scope.setId && scope.typeId).map((scope) => ({
      ...scope, key: `${scope.setId}:${scope.typeId}`, taxonomy: assetDestinations[String(scope.setId)]?.types,
    }));
    untrack(() => {
      const keys = scopes.map((scope) => scope.key);
      for (const key of assetFieldRequests.keys()) if (!keys.includes(key)) assetFieldRequests.delete(key);
      assetFieldsByType = Object.fromEntries(Object.entries(assetFieldsByType).filter(([key]) => keys.includes(key)));
      for (const { key, typeId, taxonomy } of scopes) {
        if (assetFieldRequests.has(key)) continue;
        if (!taxonomy || taxonomy.state === 'loading') { assetFieldsByType[key] = { items: [], state: 'loading' }; continue; }
        if (taxonomy.state !== 'ready' || !taxonomy.items.some((type) => String(type.id) === String(typeId))) {
          assetFieldsByType[key] = { items: [], state: 'error' }; continue;
        }
        const token = Symbol(key);
        assetFieldRequests.set(key, token);
        assetFieldsByType[key] = { items: [], state: 'loading' };
        assetTypesApi.getFields(typeId).then((items) => {
          if (assetFieldRequests.get(key) === token) assetFieldsByType[key] = { items: items || [], state: 'ready' };
        }).catch(() => {
          if (assetFieldRequests.get(key) === token) assetFieldsByType[key] = { items: [], state: 'error' };
        });
      }
    });
  });

  // Actor override: null means the action runs under the triggering user's
  // permissions. Only users with the global action.set_actor permission can
  // change this; others see a read-only display of the current value.
  // svelte-ignore state_referenced_locally
  let actorUserId = $state(action?.actor_user_id ?? null);
  let lastActorSource = $state(null);
  // svelte-ignore state_referenced_locally
  let allowedRoleIds = $state([...(action?.allowed_role_ids ?? [])]);
  let lastAllowedRolesSource = $state(null);
  let canSetActor = $derived(permissionStore.hasPermissionKey('action.set_actor'));

  $effect(() => {
    const source = `${action?.id ?? 'new'}:${action?.actor_user_id ?? ''}`;
    if (source === lastActorSource) return;
    lastActorSource = source;
    actorUserId = action?.actor_user_id ?? null;
  });

  $effect(() => {
    const roleIDs = action?.allowed_role_ids ?? [];
    const source = `${action?.id ?? 'new'}:${roleIDs.join(',')}`;
    if (source === lastAllowedRolesSource) return;
    lastAllowedRolesSource = source;
    allowedRoleIds = [...roleIDs];
  });

  let catalog = $state(null);
  let nodePalette = $derived((catalog?.nodes ?? [])
    .filter((node) => node.type !== 'trigger' && Object.hasOwn(actionNodeDefinitions, node.type))
    .map((node) => ({ type: node.type, ...nodePresentation(node.type, t, node.label) })));
  let triggerTypes = $derived((catalog?.triggers ?? [])
    .map((trigger) => ({ value: trigger.type, label: triggerLabel(trigger.type, t, trigger.label) })));

  function getEditorData() {
    return {
      domain: 'workspace', workspaceId: action?.workspace_id,
      statuses: { items: statuses, state: statusesState },
      teams: lookup('teams'), linkTypes: lookup('linkTypes'), itemTypes: lookup('itemTypes'),
      users: lookup('users'), cannedResponses: lookup('cannedResponses'), labels: lookup('labels'),
      customFields: lookup('customFields'), milestones: lookup('milestones'), roles: lookup('roles'),
      assetSets, assetDestinations, assetFieldsByType, assetReferenceFields, sourceAssetSet,
      capabilitiesByType: { docker_environment: lookup('docker_environment'), http_client: lookup('http_client'), llm_connection: lookup('llm_connection'), runner_pool: runnerPools },
      codingAgents: { items: codingAgents, state: lookup('agentBindings').state },
      allowedRoleIds,
      nodeLabels: Object.fromEntries((catalog?.nodes ?? []).map((node) => [node.type, node.label])),
    };
  }

  $effect(() => {
    const workspaceId = action?.workspace_id;
    let active = true;
    catalog = null;
    lookups = {};
    if (!workspaceId) return;
    actions.getCatalog(workspaceId).then((result) => {
      if (active) catalog = result;
    }).catch(() => {});
    // These collections also feed the existing pickers; never retry a denial elsewhere.
    const requests = {
      milestones: () => milestonesApi.getAll({ workspace_id: workspaceId, include_global: true }),
      teams: () => teamsApi.getAll(), linkTypes: () => linkTypesApi.getAll(),
      itemTypes: () => itemTypesApi.getAll({ workspace_id: workspaceId }),
      statusCategories: () => statusCategoriesApi.getAll(),
      users: () => getAssignableUsers(workspaceId),
      cannedResponses: () => cannedResponsesApi.getAll(workspaceId, true),
      labels: () => labels.getAll(workspaceId),
      roles: () => fetchV2Data('/workspace-roles'),
      customFields: async () => (await queryLanguage.getCatalog())?.fields
        ?.filter((field) => /^cfid_\d+$/i.test(field.name)).map(completionFieldToFilterField) || [],
      docker_environment: () => actionCapabilities.getForWorkspace(workspaceId, 'docker_environment'),
      http_client: () => actionCapabilities.getForWorkspace(workspaceId, 'http_client'),
      llm_connection: () => actionCapabilities.getForWorkspace(workspaceId, 'llm_connection'),
      agentBindings: () => agentBindings.listCatalog(workspaceId),
    };
    lookups = Object.fromEntries(Object.keys(requests).map((key) => [key, { items: [], state: 'loading' }]));
    for (const [key, request] of Object.entries(requests)) {
      request().then((items) => {
        if (active) lookups[key] = { items: items || [], state: 'ready' };
      }).catch(() => {
        if (active) lookups[key] = { items: [], state: 'error' };
      });
    }
    return () => { active = false; };
  });

  onMount(() => {
    // Live-reload after every AI chat agent run, regardless of tool calls:
    // any agent activity may have touched this action indirectly, so refetch
    // and rehydrate to reflect the latest server state.
    const unsub = agentRuns.subscribe(async () => {
      if (!action?.id) return;
      try {
        const fresh = await actions.get(action.workspace_id, action.id);
        actionFlowStore.init(fresh);
        infoToast(t('actions.aiUpdated', 'Action updated by AI'));
      } catch (err) {
        console.error('Failed to reload action after agent run:', err);
      }
    });
    return unsub;
  });

  function capabilityOptions(type) {
    const empty = [{ value: '', label: t('actions.config.selectCapability') }];
    const list = lookup(type).items;
    if (list.length === 0) {
      return [{ value: '', label: t('actions.config.noCapabilitiesForWorkspace') }];
    }
    return empty.concat(list.map((c) => ({ value: String(c.id), label: c.name })));
  }

  function codingAgentOptions() {
    if (codingAgents.length === 0) {
      return [{ value: '', label: t('actions.config.noCodingAgents') }];
    }
    return [
      { value: '', label: t('actions.config.selectCodingAgent') },
      ...codingAgents.map((binding) => ({
        value: String(binding.id),
        label: binding.name || binding.handle || `#${binding.id}`,
      })),
    ];
  }

  // Toggle a label ID in one of the adjust_labels config lists.
  function toggleLabelID(store, nodeId, config, field, labelId, checked) {
    const current = Array.isArray(config?.[field]) ? config[field] : [];
    const next = checked
      ? Array.from(new Set([...current, labelId]))
      : current.filter((id) => id !== labelId);
    store.updateNodeConfig(nodeId, { [field]: next });
  }

  // Block save on invalid or duplicate output field names. doSave() in
  // BaseActionFlowEditor wraps onSave in try/catch + error toast, so throwing
  // here surfaces the message and aborts the save.
  function flowOutputErrors() {
    const errors = [];
    const counts = {};
    for (const { name } of collectOutputFields(actionFlowStore.nodes)) {
      if (!isValidOutputFieldName(name)) {
        errors.push(`Invalid output field name: ${name}`);
      }
      counts[name] = (counts[name] || 0) + 1;
    }
    for (const [name, count] of Object.entries(counts)) {
      if (count > 1) {
        errors.push(`Output field "${name}" is produced by more than one node`);
      }
    }
    return errors;
  }

  async function handleSave(apiData) {
    const errors = flowOutputErrors();
    if (errors.length > 0) {
      throw new Error(errors[0]);
    }
    // Inject actor override before forwarding to the caller. Backend only
    // enforces action.set_actor when the value actually changes vs the stored
    // action, so passing through unchanged is a no-op.
    apiData.actor_user_id = actorUserId;
    apiData.allowed_role_ids = (apiData.triggers || []).some((trigger) => trigger.trigger_type === 'manual')
      ? allowedRoleIds
      : [];
    await onSave(apiData);
  }

  function setFieldConfigForSelection(field) {
    if (field.customFieldId) {
      return {
        target: 'custom_field',
        custom_field_id: field.customFieldId,
        field_name: '',
        field_display_name: field.name,
        field_type: field.type || '',
        value: '',
        value_display_name: '',
      };
    }
    const fieldName = backendFieldName(field, 'write');
    const updates = {
      target: 'column',
      custom_field_id: 0,
      field_name: fieldName,
      field_display_name: field.name,
      field_type: field.type || standardFieldTypes[field.id] || '',
      value: '',
      value_display_name: '',
    };
    if (fieldName === 'milestone_ids') updates.value = '[]';
    return updates;
  }

  // Condition fields can evaluate against the trigger item's parent — the
  // backend resolver honors a "parent." prefix (GH #267: "transition the
  // parent when all its children are done").
  function conditionScope(fieldName) {
    return conditionFieldScope(fieldName);
  }

  // Applies the chosen scope while preserving the selected backend field key.
  function applyConditionScope(fieldName, scope) {
    return scopeConditionFieldName(fieldName, scope);
  }

  // Keeps the current scope when a different field is picked.
  function withConditionScope(currentFieldName, backendName) {
    return scopeConditionFieldName(backendName, conditionScope(currentFieldName));
  }

  // Hydrates the condition's field selection with the scope prefix stripped.
  function getConditionSelectorValue(config) {
    return getFieldSelectorValue({ ...config, field_name: stripConditionScope(config?.field_name) });
  }

  function isMilestoneSetField(config) {
    return config?.field_name === 'milestone_ids' || config?.field_name === 'milestone_id';
  }

  function getSetFieldMilestoneIDs(config) {
    const value = config?.value;
    if (Array.isArray(value)) return value.map((id) => parseInt(id, 10)).filter(Boolean);
    if (typeof value === 'number') return [value];
    if (typeof value !== 'string' || value.trim() === '') return [];
    try {
      const parsed = JSON.parse(value);
      if (Array.isArray(parsed)) return parsed.map((id) => parseInt(id, 10)).filter(Boolean);
      const parsedID = parseInt(parsed, 10);
      return parsedID ? [parsedID] : [];
    } catch {
      return value.split(',').map((id) => parseInt(id.trim(), 10)).filter(Boolean);
    }
  }

  function updateSetFieldMilestones(nodeId, ids) {
    const safeIDs = Array.isArray(ids) ? ids : [];
    actionFlowStore.updateNodeConfig(nodeId, {
      field_name: 'milestone_ids',
      field_display_name: t('common.milestone', 'Milestone'),
      field_type: 'enum',
      value: JSON.stringify(safeIDs),
      value_display_name: safeIDs
        .map((id) => milestones.find((m) => m.id === id)?.name)
        .filter(Boolean)
        .join(', '),
    });
  }

  function isUserSetField(config) {
    return config?.field_type === 'user' || config?.field_name === 'assignee_id' || config?.field_name === 'creator_id';
  }

  function getSetFieldUserID(config) {
    const raw = config?.value;
    if (raw === null || raw === undefined || raw === '') return null;
    if (typeof raw === 'number') return raw;
    if (typeof raw === 'string') {
      const trimmed = raw.trim();
      if (/^\d+$/.test(trimmed)) return parseInt(trimmed, 10);
      try {
        const parsed = JSON.parse(trimmed);
        if (typeof parsed === 'number') return parsed;
        if (parsed?.id) return parseInt(parsed.id, 10) || null;
      } catch {
        // Template values like {{item.creator_id}} intentionally stay editable in the text input below.
      }
    }
    if (typeof raw === 'object' && raw?.id) return parseInt(raw.id, 10) || null;
    return null;
  }

  function getUserDisplayName(user) {
    if (!user) return '';
    const fullName = `${user.first_name || ''} ${user.last_name || ''}`.trim();
    return fullName || user.username || user.email || `User #${user.id}`;
  }

  function updateSetFieldUser(nodeId, user) {
    actionFlowStore.updateNodeConfig(nodeId, {
      value: user ? String(user.id) : '',
      value_display_name: user ? getUserDisplayName(user) : '',
    });
  }

  // notify_user "specific" recipients: recipients[] holds user-id strings.
  // The "assignee"/"creator" choices live in recipient_type, not this list, so
  // filter to numeric ids when rendering the recipient chips.
  function specificRecipientIds(config) {
    return (config?.recipients || []).filter((r) => /^\d+$/.test(String(r)));
  }

  function recipientDisplayName(idStr) {
    const user = assignableUsers.find((u) => String(u.id) === String(idStr));
    return user ? getUserDisplayName(user) : `#${idStr}`;
  }

  function addRecipient(nodeId, config, user) {
    if (!user?.id) return;
    const current = config?.recipients || [];
    const idStr = String(user.id);
    if (current.includes(idStr)) return;
    actionFlowStore.updateNodeConfig(nodeId, {
      recipient_type: 'specific',
      recipients: [...current, idStr],
    });
  }

  function removeRecipient(nodeId, config, idStr) {
    const current = config?.recipients || [];
    actionFlowStore.updateNodeConfig(nodeId, {
      recipients: current.filter((r) => String(r) !== String(idStr)),
    });
  }

  // Common execution-context fields offered as ai_agent input suggestions
  // alongside any output_field produced by upstream nodes.
  const COMMON_CONTEXT_FIELDS = [
    'item.id', 'item.title', 'item.description', 'item.status',
    'item.assignee_id', 'item.creator_id', 'item.priority',
  ];

  function inputFieldSuggestions(currentNodeId, config) {
    const outputs = collectOutputFields(actionFlowStore.nodes)
      .filter((o) => o.nodeId !== currentNodeId)
      .map((o) => o.name);
    const current = config?.input_fields || [];
    return [...new Set([...COMMON_CONTEXT_FIELDS, ...outputs])].filter((s) => !current.includes(s));
  }

  function addInputField(nodeId, config, name) {
    const v = (name || '').trim();
    if (!v) return;
    const current = config?.input_fields || [];
    if (current.includes(v)) return;
    actionFlowStore.updateNodeConfig(nodeId, { input_fields: [...current, v] });
  }

  function removeInputField(nodeId, config, name) {
    const current = config?.input_fields || [];
    actionFlowStore.updateNodeConfig(nodeId, { input_fields: current.filter((f) => f !== name) });
  }

  // Output-field validation (container_run / http_request / ai_extract /
  // ai_agent): the name becomes a {{context}} variable, so it must be a bare
  // identifier and unique across the flow.
  function outputFieldError(nodeId, config) {
    const name = (config?.output_field || '').trim();
    if (!name) return '';
    if (!isValidOutputFieldName(name)) {
      return 'Use letters, numbers and underscores (must start with a letter or underscore)';
    }
    const dupes = collectOutputFields(actionFlowStore.nodes)
      .filter((o) => o.nodeId !== nodeId && o.name === name);
    if (dupes.length > 0) {
      return 'Another node already produces this output name';
    }
    return '';
  }

  function updateRoundRobinTeam(nodeId, teamId) {
    const parsedTeamId = teamId ? parseInt(teamId, 10) : 0;
    actionFlowStore.updateNodeConfig(nodeId, {
      team_id: parsedTeamId,
      team_name: teams.find((team) => team.id === parsedTeamId)?.name || '',
    });
  }
</script>

<BaseActionFlowEditor
  {action}
  flowStore={actionFlowStore}
  {getEditorData}
  {nodePalette}
  {triggerTypes}
  sidebarTitle={t('actions.title')}
  addNodesLabel={t('actions.addNodes')}
  tipsLabel={t('actions.tips')}
  tips={[
    t('actions.tipDragToConnect'),
    t('actions.tipClickToEdit'),
    t('actions.tipConditionBranches'),
  ]}
  nodeConfigLabel={t('actions.nodeConfig')}
  newActionLabel={t('actions.newAction')}
  cancelLabel={t('common.cancel')}
  saveLabel={t('common.save')}
  switchToVerticalLabel={t('actions.switchToVertical')}
  switchToHorizontalLabel={t('actions.switchToHorizontal')}
  saveErrorMessage={t('actions.failedToSave')}
  cancelButtonProps={{
    keyboardHint: getShortcutDisplay('actions', 'cancel'),
    hotkeyConfig: { key: toHotkeyString('actions', 'cancel'), guard: () => !actionFlowStore.saving },
  }}
  saveButtonProps={{
    keyboardHint: getShortcutDisplay('actions', 'save'),
    hotkeyConfig: { key: toHotkeyString('actions', 'save'), guard: () => !actionFlowStore.saving },
  }}
  minimapClass="action-minimap"
  minimapNodeColor={minimapNodeColor}
  minimapNodeStrokeColor={minimapNodeStroke}
  minimapNodeStrokeWidth={2}
  minimapNodeBorderRadius={3}
  minimapMaskColor="var(--action-minimap-mask, rgba(15, 23, 42, 0.55))"
  onSave={handleSave}
  {onCancel}
>
  {#snippet sidebarTop()}
    <h3 class="text-sm font-medium sidebar-title mb-2">{t('actions.runAs')}</h3>
    {#if canSetActor}
      <UserPicker
        bind:value={actorUserId}
        placeholder={t('actions.runAsTriggerUser')}
        showUnassigned={true}
        unassignedLabel={t('actions.runAsTriggerUser')}
        onSelect={(user) => { actorUserId = user?.id ?? null; }}
      />
      <p class="mt-2 text-xs sidebar-hints">{t('actions.runAsHint')}</p>
    {:else if action?.actor_user_id && action?.actor_name}
      <div class="text-xs sidebar-subtitle">
        <div class="font-medium" style="color: var(--ds-text);">{action.actor_name}</div>
        <div class="mt-1">{t('actions.runAsReadonlyHint')}</div>
      </div>
    {:else}
      <p class="text-xs sidebar-hints">{t('actions.runAsTriggerUser')}</p>
    {/if}
  {/snippet}

  {#snippet triggerConfig(selectedNode, store)}
    <div class="space-y-4">
      {#each store.triggers as trigger, index (index)}
        <div class="rounded p-3 space-y-3 trigger-block">
          <div class="flex items-center justify-between gap-2">
            <span class="text-xs font-medium">{t('actions.config.triggerType')} {index + 1}</span>
            {#if store.triggers.length > 1}
              <button
                type="button"
                class="text-xs trigger-remove"
                data-testid="trigger-remove-{index}"
                onclick={() => store.removeTrigger(index)}
              >Remove</button>
            {/if}
          </div>
          <Select
            id="config-trigger-type-{index}"
            options={triggerTypes}
            value={trigger.trigger_type}
            onchange={(v) => store.setTriggerType(index, v)}
            size="small"
          />
          {#if trigger.trigger_type === 'status_transition'}
            <div>
              <label for="config-from-status-{index}" class="block text-xs font-medium mb-1">{t('actions.config.fromStatus')}</label>
              <Select
                id="config-from-status-{index}"
                options={[{ value: '', label: t('actions.config.anyStatus') }, ...statuses.map(s => ({ value: s.id, label: objectDisplayName(s, 'status') }))]}
                value={trigger.config?.from_status_id || ''}
                onchange={(v) => store.updateTriggerConfig(index, { from_status_id: v ? parseInt(v) : null })}
                size="small"
              />
            </div>
            <div>
              <label for="config-to-status-{index}" class="block text-xs font-medium mb-1">{t('actions.config.toStatus')}</label>
              <Select
                id="config-to-status-{index}"
                options={[{ value: '', label: t('actions.config.anyStatus') }, ...statuses.map(s => ({ value: s.id, label: objectDisplayName(s, 'status') }))]}
                value={trigger.config?.to_status_id || ''}
                disabled={trigger.config?.to_status_category_completed === true}
                onchange={(v) => store.updateTriggerConfig(index, { to_status_id: v ? parseInt(v) : null })}
                size="small"
              />
            </div>
            <div>
              <Checkbox
                checked={trigger.config?.to_status_category_completed === true}
                onchange={(checked) => store.updateTriggerConfig(index, {
                  to_status_category_completed: checked || undefined,
                  ...(checked ? { to_status_id: undefined } : {}),
                })}
                label="Any completed status"
                hint="Fire when moving into any status in a completed category"
                dataTestid="trigger-completed-toggle"
                size="small"
              />
            </div>
          {/if}
          {#if trigger.trigger_type === 'status_loop'}
            <div>
              <label for="config-loop-status-{index}" class="block text-xs font-medium mb-1">{t('actions.config.loopStatus')}</label>
              <Select
                id="config-loop-status-{index}"
                options={[{ value: '', label: t('actions.config.anyStatus') }, ...statuses.map(s => ({ value: s.id, label: objectDisplayName(s, 'status') }))]}
                value={trigger.config?.to_status_id || ''}
                onchange={(v) => store.updateTriggerConfig(index, { to_status_id: v ? parseInt(v) : null })}
                size="small"
              />
            </div>
            <div>
              <label for="config-loop-item-type-{index}" class="block text-xs font-medium mb-1">Item type</label>
              <Select
                id="config-loop-item-type-{index}"
                options={[{ value: '', label: 'Any item type' }, ...itemTypes.map(it => ({ value: it.id, label: objectDisplayName(it, 'item_type') }))]}
                value={trigger.config?.item_type_id || ''}
                onchange={(v) => store.updateTriggerConfig(index, { item_type_id: v ? parseInt(v) : null })}
                size="small"
              />
            </div>
          {/if}
          {#if trigger.trigger_type === 'item_updated'}
            <div>
              <div class="block text-xs font-medium mb-1">{t('actions.config.triggerField')}</div>
              <FieldSelector
                customFieldItems={lookup('customFields').items}
                placeholder={t('actions.config.anyField')}
                context="action-trigger"
                selectedField={getFieldSelectorValue(trigger.config)}
                onSelect={(field) => {
                  store.updateTriggerConfig(index, { field_name: backendFieldName(field, 'updateTrigger') });
                }}
                onClear={() => store.updateTriggerConfig(index, { field_name: '' })}
              />
            </div>
          {/if}
          {#if ['item_created', 'item_updated'].includes(trigger.trigger_type)}
            <div>
              <label for="config-item-type-{index}" class="block text-xs font-medium mb-1">Item type</label>
              <Select
                id="config-item-type-{index}"
                options={[{ value: '', label: 'Any item type' }, ...itemTypes.map(it => ({ value: it.id, label: objectDisplayName(it, 'item_type') }))]}
                value={trigger.config?.item_type_id || ''}
                onchange={(v) => store.updateTriggerConfig(index, { item_type_id: v ? parseInt(v) : null })}
                size="small"
              />
            </div>
          {/if}
          {#if trigger.trigger_type === 'item_linked'}
            <div>
              <label for="config-trigger-link-type-{index}" class="block text-xs font-medium mb-1">Link type</label>
              <Select
                id="config-trigger-link-type-{index}"
                options={[{ value: '', label: 'Any link type' }, ...linkTypes.map(lt => ({ value: lt.id, label: lt.name }))]}
                value={trigger.config?.link_type_id || ''}
                onchange={(v) => store.updateTriggerConfig(index, { link_type_id: v ? parseInt(v) : null })}
                size="small"
              />
            </div>
          {/if}
          {#if trigger.trigger_type === 'comment_created'}
            <div>
              <label for="config-comment-author-{index}" class="block text-xs font-medium mb-1">{t('actions.config.commentAuthor')}</label>
              <Select
                id="config-comment-author-{index}"
                options={[
                  { value: '', label: t('actions.config.commentAnyAuthor') },
                  { value: 'customer', label: t('actions.config.commentCustomer') },
                  { value: 'agent', label: t('actions.config.commentAgent') },
                ]}
                value={trigger.config?.from_customer === true ? 'customer' : trigger.config?.from_customer === false ? 'agent' : ''}
                onchange={(v) => store.updateTriggerConfig(index, { from_customer: v === '' ? null : v === 'customer' })}
                size="small"
              />
            </div>
            <p class="text-xs mt-1 sidebar-hints">{t('actions.config.commentPrivacyHint')}</p>
          {/if}
          {#if trigger.trigger_type === 'item_inactive'}
            <div>
              <label for="config-inactive-hours-{index}" class="block text-xs font-medium mb-1">{t('actions.config.inactiveHours')}</label>
              <Input
                id="config-inactive-hours-{index}"
                dataTestid="trigger-inactive-hours"
                type="number"
                min="1"
                value={trigger.config?.inactive_hours || ''}
                oninput={(e) => store.updateTriggerConfig(index, { inactive_hours: e.currentTarget.value ? parseInt(e.currentTarget.value) : 0 })}
                placeholder={t('actions.config.inactiveHoursPlaceholder')}
              />
              <p class="text-xs mt-1 sidebar-hints">{t('actions.config.inactiveHoursHint')}</p>
            </div>
          {/if}
          <div class="pt-2 border-t cascade-option">
            <Checkbox
              checked={trigger.config?.respond_to_cascades || false}
              onchange={(checked) => store.updateTriggerConfig(index, { respond_to_cascades: checked })}
              label={t('actions.trigger.respondToCascades')}
              hint={t('actions.trigger.respondToCascadesHint')}
              size="small"
            />
          </div>
        </div>
      {/each}
      <button
        type="button"
        class="text-xs trigger-add"
        data-testid="trigger-add"
        onclick={() => store.addTrigger()}
      >+ Add trigger</button>
    </div>
    {#if store.triggers.some((trigger) => trigger.trigger_type === 'manual')}
      <div
        id="manual-action-role-selector"
        class="pt-4 border-t cascade-option"
        role="group"
        aria-labelledby="manual-action-role-selector-label"
        aria-describedby="manual-action-role-selector-hint"
      >
        <label
          id="manual-action-role-selector-label"
          for="manual-action-role-selector-input"
          class="block text-xs font-medium mb-1"
        >
          {t('actions.manualAccess.label')}
        </label>
      <RolePicker
        roles={lookup('roles').items}
        rolesState={lookup('roles').state}
          bind:value={allowedRoleIds}
          id="manual-action-role-selector-input"
          multiple={true}
          placeholder={t('actions.manualAccess.allEditors')}
          onChange={(roleIDs) => { allowedRoleIds = roleIDs; }}
        />
        <p id="manual-action-role-selector-hint" class="mt-2 text-xs sidebar-hints">
          {allowedRoleIds.length > 0
            ? t('actions.manualAccess.restrictedHint')
            : t('actions.manualAccess.unrestrictedHint')}
        </p>
      </div>
    {/if}
  {/snippet}

  {#snippet nodeConfig(selectedNode, store, _handleDeleteNode)}
    {#snippet outputFieldErrorMsg(nodeId, config)}
      {@const err = outputFieldError(nodeId, config)}
      {#if err}
        <p class="output-field-error" data-testid="output-field-error">{err}</p>
      {/if}
    {/snippet}
    {#if selectedNode.type === 'set_status'}
      <div>
        <label for="config-target-status" class="block text-xs font-medium mb-1">{t('actions.config.targetStatus')}</label>
        <Select
          id="config-target-status"
          options={[{ value: '', label: t('actions.config.selectStatus') }, ...statuses.map(s => ({ value: s.id, label: objectDisplayName(s, 'status') }))]}
          value={selectedNode.data?.config?.status_id || ''}
          onchange={(v) => store.updateNodeConfig(selectedNode.id, { status_id: parseInt(v) })}
          size="small"
        />
      </div>
    {:else if selectedNode.type === 'set_field'}
      <div>
        <label for="config-set-field-name" class="block text-xs font-medium mb-1">{t('actions.config.fieldName')}</label>
        <FieldSelector
          customFieldItems={lookup('customFields').items}
          context="action-write"
          selectedField={getFieldSelectorValue(selectedNode.data?.config)}
          onSelect={(field) => {
            store.updateNodeConfig(selectedNode.id, setFieldConfigForSelection(field));
          }}
          onClear={() => store.updateNodeConfig(selectedNode.id, { target: 'column', custom_field_id: 0, field_name: '', field_display_name: '', field_type: '', value: '', value_display_name: '' })}
        />
      </div>
      <div>
        <PlaceholderFieldLabel
          forId="config-set-field-value"
          label={t('actions.config.value')}
          onShowReference={() => (showPlaceholderModal = true)}
        />
        {#if isMilestoneSetField(selectedNode.data?.config)}
          <MilestoneCombobox
            value={getSetFieldMilestoneIDs(selectedNode.data?.config)}
            workspaceId={action?.workspace_id}
            multiple={true}
            placeholder={t('pickers.selectMilestones', 'Select milestones')}
            onSelect={({ ids }) => updateSetFieldMilestones(selectedNode.id, ids)}
          />
          <p class="text-xs mt-1 sidebar-hints">
            {t('actions.config.milestonePickerHint')}
          </p>
        {:else if isUserSetField(selectedNode.data?.config)}
          <UserPicker
            value={getSetFieldUserID(selectedNode.data?.config)}
            workspaceId={action?.workspace_id}
            placeholder={t('pickers.selectUser')}
            showUnassigned={true}
            onSelect={(user) => updateSetFieldUser(selectedNode.id, user)}
          />
          <p class="text-xs mt-1 sidebar-hints">
            {t('actions.config.userPickerHint')}
          </p>
          <Input
            id="config-set-field-value"
            type="text"
            class="mt-2"
            value={selectedNode.data?.config?.value || ''}
            oninput={(e) => store.updateNodeConfig(selectedNode.id, { value: e.currentTarget.value, value_display_name: '' })}
            placeholder="{'{{'}item.creator_id{'}}'}"
          />
        {:else}
          <Input
            id="config-set-field-value"
            type="text"
            value={selectedNode.data?.config?.value || ''}
            oninput={(e) => store.updateNodeConfig(selectedNode.id, { value: e.currentTarget.value, value_display_name: '' })}
            placeholder="{'{{'}item.creator_id{'}}'}"
          />
        {/if}
      </div>
    {:else if selectedNode.type === 'add_comment'}
      <div>
        <PlaceholderFieldLabel
          forId="config-comment-content"
          label={t('actions.config.commentContent')}
          onShowReference={() => (showPlaceholderModal = true)}
        />
        <Textarea
          id="config-comment-content"
          rows={4}
          value={selectedNode.data?.config?.content || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { content: e.currentTarget.value })}
          placeholder={t('actions.config.commentPlaceholder')}
          size="small"
        />
      </div>
      <Checkbox
        checked={selectedNode.data?.config?.is_private || false}
        onchange={(checked) => store.updateNodeConfig(selectedNode.id, { is_private: checked })}
        label={t('actions.config.privateComment')}
        size="small"
      />
    {:else if selectedNode.type === 'condition'}
      <div>
        <label for="config-condition-field" class="block text-xs font-medium mb-1">{t('actions.config.fieldToCheck')}</label>
        <div class="flex items-center gap-2">
          <Select
            id="config-condition-scope"
            options={[
              { value: 'item', label: t('actions.config.scopeThisItem') },
              { value: 'parent', label: t('actions.config.scopeParentItem') }
            ]}
            value={conditionScope(selectedNode.data?.config?.field_name)}
            onchange={(v) => store.updateNodeConfig(selectedNode.id, { field_name: applyConditionScope(selectedNode.data?.config?.field_name || '', v) })}
            size="small"
          />
          <FieldSelector
            customFieldItems={lookup('customFields').items}
            context="action-condition"
            selectedField={getConditionSelectorValue(selectedNode.data?.config)}
            onSelect={(field) => store.updateNodeConfig(selectedNode.id, { field_name: withConditionScope(selectedNode.data?.config?.field_name, backendFieldName(field, 'condition')) })}
            onClear={() => store.updateNodeConfig(selectedNode.id, { field_name: '' })}
          />
        </div>
      </div>
      <div>
        <label for="config-condition-operator" class="block text-xs font-medium mb-1">{t('actions.config.operator')}</label>
        <Select
          id="config-condition-operator"
          options={workspaceConditionOperators(t)}
          value={selectedNode.data?.config?.operator || 'eq'}
          onchange={(v) => store.updateNodeConfig(selectedNode.id, { operator: v })}
          size="small"
        />
      </div>
      <div>
        <label for="config-condition-value" class="block text-xs font-medium mb-1">{t('actions.config.compareValue')}</label>
        <Input
          id="config-condition-value"
          type="text"
          value={selectedNode.data?.config?.value || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { value: e.currentTarget.value })}
        />
      </div>
    {:else if selectedNode.type === 'notify_user'}
      <div>
        <label for="config-recipient-type" class="block text-xs font-medium mb-1">{t('actions.config.recipientType')}</label>
        <Select
          id="config-recipient-type"
          options={[
            { value: 'assignee', label: t('actions.recipients.assignee') },
            { value: 'creator', label: t('actions.recipients.creator') },
            { value: 'specific', label: t('actions.recipients.specific') }
          ]}
          value={selectedNode.data?.config?.recipient_type || selectedNode.data?.config?.recipients?.[0] || 'assignee'}
          onchange={(v) => store.updateNodeConfig(selectedNode.id, { recipient_type: v, recipients: v === 'specific' ? specificRecipientIds(selectedNode.data?.config) : [v] })}
          size="small"
        />
      </div>
      {#if (selectedNode.data?.config?.recipient_type || selectedNode.data?.config?.recipients?.[0]) === 'specific'}
        {@const recipientIds = specificRecipientIds(selectedNode.data?.config)}
        <div>
          <span class="block text-xs font-medium mb-1">Recipients</span>
          {#if recipientIds.length > 0}
            <div class="flex flex-wrap gap-1.5 mb-2">
              {#each recipientIds as idStr (idStr)}
                <span class="chip" data-testid={`notify-recipient-chip-${idStr}`}>
                  {recipientDisplayName(idStr)}
                  <button
                    type="button"
                    class="chip-remove"
                    onclick={() => removeRecipient(selectedNode.id, selectedNode.data?.config, idStr)}
                    aria-label={t('aria.removeRecipient')}
                  >
                    <X class="w-3 h-3" />
                  </button>
                </span>
              {/each}
            </div>
          {/if}
          <div data-testid="notify-recipient-add">
            <UserPicker
              value={null}
              users={assignableUsers}
              workspaceId={action?.workspace_id}
              placeholder="Add recipient"
              showSelectedInTrigger={false}
              allowClear={false}
              onSelect={(user) => addRecipient(selectedNode.id, selectedNode.data?.config, user)}
            />
          </div>
          <p class="text-xs mt-1 sidebar-hints">These specific users are notified.</p>
        </div>
      {/if}
      <div>
        <PlaceholderFieldLabel
          forId="config-notify-message"
          label={t('actions.config.notifyMessage')}
          onShowReference={() => (showPlaceholderModal = true)}
        />
        <Textarea
          id="config-notify-message"
          rows={4}
          value={selectedNode.data?.config?.message || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { message: e.currentTarget.value })}
          placeholder={t('actions.config.notifyPlaceholder')}
          size="small"
        />
      </div>
      <Checkbox
        checked={selectedNode.data?.config?.include_link ?? true}
        onchange={(checked) => store.updateNodeConfig(selectedNode.id, { include_link: checked })}
        label={t('actions.config.includeLink')}
        size="small"
      />
    {:else if selectedNode.type === 'update_asset'}
      <UpdateAssetConfigPanel {selectedNode} flowStore={store} bind:showPlaceholderModal />
    {:else if selectedNode.type === 'create_asset'}
      <CreateAssetConfigPanel {selectedNode} flowStore={store} bind:showPlaceholderModal />
    {:else if selectedNode.type === 'create_milestone'}
      <CreateMilestoneConfigPanel {selectedNode} flowStore={store} bind:showPlaceholderModal />
    {:else if selectedNode.type === 'execute_script'}
      <ScriptConfigPanel {selectedNode} flowStore={store} />
    {:else if selectedNode.type === 'notify_customer'}
      <div>
        <label for="config-notify-customer-subject" class="block text-xs font-medium mb-1">{t('actions.config.notifySubject')}</label>
        <Input
          id="config-notify-customer-subject"
          dataTestid="notify-customer-subject"
          type="text"
          value={selectedNode.data?.config?.subject || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { subject: e.currentTarget.value })}
          placeholder={t('actions.config.notifySubjectPlaceholder')}
        />
      </div>
      <div>
        <PlaceholderFieldLabel
          forId="config-notify-customer-message"
          label={t('actions.config.notifyMessage')}
          onShowReference={() => (showPlaceholderModal = true)}
        />
        <Textarea
          id="config-notify-customer-message"
          data-testid="notify-customer-message"
          rows={4}
          value={selectedNode.data?.config?.message || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { message: e.currentTarget.value })}
          placeholder={t('actions.config.notifyPlaceholder')}
          size="small"
        />
      </div>
      <p class="text-xs sidebar-hints">{t('actions.config.notifyCustomerPrivacyHint')}</p>
    {:else if selectedNode.type === 'insert_canned_response'}
      <div>
        <label for="config-canned-response" class="block text-xs font-medium mb-1">{t('actions.config.cannedResponse')}</label>
        <Select
          id="config-canned-response"
          options={[
            { value: '', label: t('actions.config.selectCannedResponse') },
            ...cannedResponses.map((response) => ({
              value: String(response.id),
              label: response.is_private ? `${response.name} (${t('actions.config.private')})` : response.name,
            })),
          ]}
          value={selectedNode.data?.config?.canned_response_id ? String(selectedNode.data.config.canned_response_id) : ''}
          onchange={(v) => store.updateNodeConfig(selectedNode.id, { canned_response_id: v ? parseInt(v) : 0 })}
          size="small"
        />
      </div>
      <p class="text-xs mt-1 sidebar-hints">{t('actions.config.cannedResponseHint')}</p>
    {:else if selectedNode.type === 'adjust_labels'}
      {@const addLabelIDs = selectedNode.data?.config?.add_label_ids || []}
      {@const removeLabelIDs = selectedNode.data?.config?.remove_label_ids || []}
      <div>
        <span class="block text-xs font-medium mb-1">{t('actions.config.addLabels')}</span>
        {#if workspaceLabels.length === 0}
          <p class="text-xs sidebar-hints">{t('actions.config.noLabels')}</p>
        {:else}
          <div class="flex flex-col gap-1" data-testid="adjust-labels-add">
            {#each workspaceLabels as label (label.id)}
              <Checkbox
                checked={addLabelIDs.includes(label.id)}
                onchange={(checked) => toggleLabelID(store, selectedNode.id, selectedNode.data?.config, 'add_label_ids', label.id, checked)}
                label={label.name}
                dataTestid={`adjust-label-add-${label.id}`}
                size="small"
              />
            {/each}
          </div>
        {/if}
      </div>
      <div>
        <span class="block text-xs font-medium mb-1">{t('actions.config.removeLabels')}</span>
        <div class="flex flex-col gap-1" data-testid="adjust-labels-remove">
          {#each workspaceLabels as label (label.id)}
            <Checkbox
              checked={removeLabelIDs.includes(label.id)}
              onchange={(checked) => toggleLabelID(store, selectedNode.id, selectedNode.data?.config, 'remove_label_ids', label.id, checked)}
              label={label.name}
              dataTestid={`adjust-label-remove-${label.id}`}
              size="small"
            />
          {/each}
        </div>
      </div>
      <p class="text-xs sidebar-hints">{t('actions.config.adjustLabelsHint')}</p>
    {:else if selectedNode.type === 'related_items'}
      <div>
        <label for="config-related-relation" class="block text-xs font-medium mb-1">Relation</label>
        <Select
          id="config-related-relation"
          options={[
            { value: 'descendants', label: 'Descendants' },
            { value: 'direct_children', label: 'Direct children' },
            { value: 'ancestors', label: 'Ancestors' },
            { value: 'linked', label: 'Linked items' },
          ]}
          value={selectedNode.data?.config?.relation || 'descendants'}
          onchange={(v) => store.updateNodeConfig(selectedNode.id, { relation: v })}
          size="small"
        />
      </div>
      {#if (selectedNode.data?.config?.relation || 'descendants') === 'linked'}
        <div>
          <label for="config-related-link-type" class="block text-xs font-medium mb-1">Link type</label>
          <Select
            id="config-related-link-type"
            options={[{ value: '', label: 'Any link type' }, ...linkTypes.map(lt => ({ value: lt.id, label: lt.name }))]}
            value={selectedNode.data?.config?.link_type_id ?? ''}
            onchange={(v) => store.updateNodeConfig(selectedNode.id, { link_type_id: v ? parseInt(v) : null })}
            size="small"
          />
        </div>
        <div>
          <label for="config-related-direction" class="block text-xs font-medium mb-1">Direction</label>
          <Select
            id="config-related-direction"
            options={[
              { value: 'both', label: 'Both directions' },
              { value: 'outgoing', label: 'Outgoing' },
              { value: 'incoming', label: 'Incoming' },
            ]}
            value={selectedNode.data?.config?.link_direction || 'both'}
            onchange={(v) => store.updateNodeConfig(selectedNode.id, { link_direction: v })}
            size="small"
          />
        </div>
      {/if}
      <!-- cross_workspace is relation-independent in the backend config, so it
           applies to linked relations too, not only the hierarchy relations. -->
      <Checkbox
        checked={selectedNode.data?.config?.cross_workspace || false}
        onchange={(checked) => store.updateNodeConfig(selectedNode.id, { cross_workspace: checked })}
        label="Cross workspace"
        size="small"
        dataTestid="related-cross-workspace"
      />
      <div>
        <label for="config-related-max-items" class="block text-xs font-medium mb-1">Max items</label>
        <Input
          id="config-related-max-items"
          dataTestid="related-max-items"
          type="number"
          min="0"
          value={selectedNode.data?.config?.max_items || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { max_items: e.currentTarget.value ? parseInt(e.currentTarget.value) : 0 })}
          placeholder="Engine default"
        />
      </div>
    {:else if selectedNode.type === 'round_robin_assign'}
      <div>
        <label for="config-round-robin-team" class="block text-xs font-medium mb-1">Team</label>
        <Select
          id="config-round-robin-team"
          options={[{ value: '', label: 'Select team' }, ...teams.map(team => ({ value: team.id, label: team.name }))]}
          value={selectedNode.data?.config?.team_id || ''}
          onchange={(v) => updateRoundRobinTeam(selectedNode.id, v)}
          size="small"
        />
      </div>
      <Checkbox
        checked={selectedNode.data?.config?.skip_on_leave_members ?? true}
        onchange={(checked) => store.updateNodeConfig(selectedNode.id, { skip_on_leave_members: checked })}
        label="Skip members on leave"
        size="small"
      />
      <Checkbox
        checked={selectedNode.data?.config?.use_leave_substitutes ?? true}
        onchange={(checked) => store.updateNodeConfig(selectedNode.id, { use_leave_substitutes: checked })}
        label="Use leave substitutes"
        size="small"
      />
    {:else if selectedNode.type === 'transition_item'}
      {@const target = selectedNode.data?.config?.target || { mode: 'matching_terminal' }}
      <div>
        <label for="config-transition-mode" class="block text-xs font-medium mb-1">Transition target</label>
        <Select
          id="config-transition-mode"
          options={[
            { value: 'matching_terminal', label: 'Match trigger terminal category' },
            { value: 'explicit', label: 'Explicit status' },
            { value: 'category_name', label: 'Terminal by category name' },
          ]}
          value={target.mode || 'matching_terminal'}
          onchange={(v) => store.updateNodeConfig(selectedNode.id, { target: { ...target, mode: v } })}
          size="small"
        />
      </div>
      {#if (target.mode || 'matching_terminal') === 'explicit'}
        <div>
          <label for="config-transition-status" class="block text-xs font-medium mb-1">{t('actions.config.targetStatus')}</label>
          <Select
            id="config-transition-status"
            options={[{ value: '', label: t('actions.config.selectStatus') }, ...statuses.map(s => ({ value: s.id, label: objectDisplayName(s, 'status') }))]}
            value={target.status_id || ''}
            onchange={(v) => store.updateNodeConfig(selectedNode.id, { target: { ...target, status_id: v ? parseInt(v) : 0 } })}
            size="small"
          />
        </div>
      {:else if target.mode === 'category_name'}
        <div>
          <label for="config-transition-category" class="block text-xs font-medium mb-1">Category name</label>
          {#if statusCategories.length > 0}
            <Select
              id="config-transition-category"
              options={[{ value: '', label: 'Select category' }, ...statusCategories.map(c => ({ value: c.name, label: c.name }))]}
              value={target.category_name || ''}
              onchange={(v) => store.updateNodeConfig(selectedNode.id, { target: { ...target, category_name: v } })}
              size="small"
            />
          {:else}
            <Input
              id="config-transition-category"
              type="text"
              value={target.category_name || ''}
              oninput={(e) => store.updateNodeConfig(selectedNode.id, { target: { ...target, category_name: e.currentTarget.value } })}
              placeholder="Done"
            />
          {/if}
        </div>
      {/if}
      <Checkbox
        checked={selectedNode.data?.config?.skip_if_already_matching ?? true}
        onchange={(checked) => store.updateNodeConfig(selectedNode.id, { skip_if_already_matching: checked })}
        label="Skip if already matching"
        size="small"
      />
    {:else if selectedNode.type === 'run_coding_agent'}
      <div>
        <label for="config-coding-agent-binding" class="block text-xs font-medium mb-1">{t('actions.config.codingAgent')}</label>
        <Select
          id="config-coding-agent-binding"
          options={codingAgentOptions()}
          value={selectedNode.data?.config?.binding_id ? String(selectedNode.data.config.binding_id) : ''}
          onchange={(v) => store.updateNodeConfig(selectedNode.id, { binding_id: v ? parseInt(v, 10) : 0 })}
          size="small"
        />
        <p class="mt-2 text-xs sidebar-hints">{t('actions.config.runCodingAgentHint')}</p>
      </div>
    {:else if selectedNode.type === 'container_run'}
      <div>
        <label for="config-container-cap" class="block text-xs font-medium mb-1">{t('actions.config.dockerCapability')}</label>
        <Select
          id="config-container-cap"
          options={capabilityOptions('docker_environment')}
          value={selectedNode.data?.config?.capability_id ? String(selectedNode.data.config.capability_id) : ''}
          onchange={(v) => store.updateNodeConfig(selectedNode.id, { capability_id: v ? parseInt(v) : null })}
          size="small"
        />
      </div>
      <div>
        <label for="config-container-output" class="block text-xs font-medium mb-1">{t('actions.config.outputField')}</label>
        <Input
          id="config-container-output"
          type="text"
          value={selectedNode.data?.config?.output_field || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { output_field: e.currentTarget.value })}
          placeholder={t('actions.config.outputFieldPlaceholder')}
        />
        {@render outputFieldErrorMsg(selectedNode.id, selectedNode.data?.config)}
      </div>
      <div>
        <label for="config-container-timeout" class="block text-xs font-medium mb-1">{t('actions.config.timeoutSecs')}</label>
        <Input
          id="config-container-timeout"
          type="number"
          min="1"
          value={selectedNode.data?.config?.timeout_secs || 60}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { timeout_secs: parseInt(e.currentTarget.value) || 60 })}
        />
      </div>
    {:else if selectedNode.type === 'http_request'}
      <div>
        <label for="config-http-cap" class="block text-xs font-medium mb-1">{t('actions.config.httpCapability')}</label>
        <Select
          id="config-http-cap"
          options={capabilityOptions('http_client')}
          value={selectedNode.data?.config?.capability_id ? String(selectedNode.data.config.capability_id) : ''}
          onchange={(v) => store.updateNodeConfig(selectedNode.id, { capability_id: v ? parseInt(v) : undefined })}
          size="small"
        />
      </div>
      <div>
        <label for="config-http-method" class="block text-xs font-medium mb-1">{t('actions.config.httpMethod')}</label>
        <Select
          id="config-http-method"
          options={[
            { value: 'GET', label: 'GET' },
            { value: 'POST', label: 'POST' },
            { value: 'PUT', label: 'PUT' },
            { value: 'PATCH', label: 'PATCH' },
            { value: 'DELETE', label: 'DELETE' },
          ]}
          value={selectedNode.data?.config?.method || 'GET'}
          onchange={(v) => store.updateNodeConfig(selectedNode.id, { method: v })}
          size="small"
        />
      </div>
      <div>
        <PlaceholderFieldLabel
          forId="config-http-url"
          label={t('actions.config.urlTemplate')}
          onShowReference={() => (showPlaceholderModal = true)}
        />
        <Input
          id="config-http-url"
          type="text"
          value={selectedNode.data?.config?.url_template || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { url_template: e.currentTarget.value })}
          placeholder="https://example.com/api/items/{'{{'}item.id{'}}'}"
        />
      </div>
      <div>
        <label for="config-http-body" class="block text-xs font-medium mb-1">{t('actions.config.requestBody')}</label>
        <Textarea
          id="config-http-body"
          rows={3}
          value={selectedNode.data?.config?.body || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { body: e.currentTarget.value })}
          placeholder={t('actions.config.requestBodyPlaceholder')}
          size="small"
        />
      </div>
      <div>
        <span class="block text-xs font-medium mb-1">{t('actions.config.httpHeaders')}</span>
        <HttpHeadersEditor
          headers={selectedNode.data?.config?.headers || {}}
          nodeId={selectedNode.id}
          onchange={(headers) => store.updateNodeConfig(selectedNode.id, { headers })}
        />
      </div>
      <div>
        <label for="config-http-output" class="block text-xs font-medium mb-1">{t('actions.config.outputField')}</label>
        <Input
          id="config-http-output"
          type="text"
          value={selectedNode.data?.config?.output_field || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { output_field: e.currentTarget.value })}
          placeholder="response"
        />
        {@render outputFieldErrorMsg(selectedNode.id, selectedNode.data?.config)}
      </div>
    {:else if selectedNode.type === 'ai_extract'}
      <div>
        <label for="config-aix-cap" class="block text-xs font-medium mb-1">{t('actions.config.llmCapability')}</label>
        <Select
          id="config-aix-cap"
          options={capabilityOptions('llm_connection')}
          value={selectedNode.data?.config?.capability_id ? String(selectedNode.data.config.capability_id) : ''}
          onchange={(v) => store.updateNodeConfig(selectedNode.id, { capability_id: v ? parseInt(v) : null })}
          size="small"
        />
      </div>
      <div>
        <label for="config-aix-input" class="block text-xs font-medium mb-1">{t('actions.config.inputField')}</label>
        <Input
          id="config-aix-input"
          type="text"
          value={selectedNode.data?.config?.input_field || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { input_field: e.currentTarget.value })}
          placeholder={t('actions.config.inputFieldPlaceholder')}
        />
      </div>
      <div>
        <label for="config-aix-prompt" class="block text-xs font-medium mb-1">{t('actions.config.aiPrompt')}</label>
        <Textarea
          id="config-aix-prompt"
          rows={4}
          value={selectedNode.data?.config?.prompt || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { prompt: e.currentTarget.value })}
          placeholder={t('actions.config.aiExtractPromptPlaceholder')}
          size="small"
        />
      </div>
      <div>
        <label for="config-aix-schema" class="block text-xs font-medium mb-1">{t('actions.config.outputSchema')}</label>
        <Textarea
          id="config-aix-schema"
          rows={4}
          value={selectedNode.data?.config?.output_schema || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { output_schema: e.currentTarget.value })}
          placeholder={'{"type":"object","properties":{...}}'}
          style="font-family: monospace;"
          size="small"
        />
      </div>
      <div>
        <label for="config-aix-output" class="block text-xs font-medium mb-1">{t('actions.config.outputField')}</label>
        <Input
          id="config-aix-output"
          type="text"
          value={selectedNode.data?.config?.output_field || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { output_field: e.currentTarget.value })}
          placeholder="extracted_data"
        />
        {@render outputFieldErrorMsg(selectedNode.id, selectedNode.data?.config)}
      </div>
    {:else if selectedNode.type === 'ai_agent'}
      <div>
        <label for="config-aia-cap" class="block text-xs font-medium mb-1">{t('actions.config.llmCapability')}</label>
        <Select
          id="config-aia-cap"
          options={capabilityOptions('llm_connection')}
          value={selectedNode.data?.config?.capability_id ? String(selectedNode.data.config.capability_id) : ''}
          onchange={(v) => store.updateNodeConfig(selectedNode.id, { capability_id: v ? parseInt(v) : null })}
          size="small"
        />
      </div>
      <div>
        <label for="config-aia-prompt" class="block text-xs font-medium mb-1">{t('actions.config.systemPrompt')}</label>
        <Textarea
          id="config-aia-prompt"
          rows={4}
          value={selectedNode.data?.config?.prompt || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { prompt: e.currentTarget.value })}
          placeholder={t('actions.config.systemPromptPlaceholder')}
          size="small"
        />
      </div>
      <div>
        <label for="config-aia-input-fields" class="block text-xs font-medium mb-1">{t('actions.config.inputFields')}</label>
        {#if (selectedNode.data?.config?.input_fields || []).length > 0}
          <div class="flex flex-wrap gap-1.5 mb-2">
            {#each selectedNode.data?.config?.input_fields as fieldName (fieldName)}
              <span class="chip" data-testid={`ai-input-chip-${fieldName}`}>
                {fieldName}
                <button
                  type="button"
                  class="chip-remove"
                  onclick={() => removeInputField(selectedNode.id, selectedNode.data?.config, fieldName)}
                  aria-label={t('aria.removeInputField')}
                >
                  <X class="w-3 h-3" />
                </button>
              </span>
            {/each}
          </div>
        {/if}
        <Input
          id="config-aia-input-fields"
          dataTestid="ai-input-field-add"
          type="text"
          list={`ai-input-suggestions-${selectedNode.id}`}
          placeholder={t('actions.config.inputFieldsPlaceholder')}
          onkeydown={(e) => { if (e.key === 'Enter') { e.preventDefault(); addInputField(selectedNode.id, selectedNode.data?.config, e.currentTarget.value); e.currentTarget.value = ''; } }}
          onchange={(e) => { if (e.currentTarget.value) { addInputField(selectedNode.id, selectedNode.data?.config, e.currentTarget.value); e.currentTarget.value = ''; } }}
        />
        <datalist id={`ai-input-suggestions-${selectedNode.id}`}>
          {#each inputFieldSuggestions(selectedNode.id, selectedNode.data?.config) as s (s)}
            <option value={s}></option>
          {/each}
        </datalist>
      </div>
      <div>
        <label for="config-aia-tools" class="block text-xs font-medium mb-1">{t('actions.config.agentTools')}</label>
        <p class="text-xs mb-2" style="color: var(--ds-text-subtle);">{t('actions.config.agentToolsHint')}</p>
        {#if lookup('http_client').items.length === 0}
          <p class="text-xs" style="color: var(--ds-text-subtle); font-style: italic;">{t('actions.config.noToolsAvailable')}</p>
        {:else}
          {#each lookup('http_client').items as cap}
            <Checkbox
                checked={(selectedNode.data?.config?.tools || []).includes(String(cap.id))}
                onchange={(checked) => {
                  const current = selectedNode.data?.config?.tools || [];
                  const next = checked
                    ? [...current.filter((id) => id !== String(cap.id)), String(cap.id)]
                    : current.filter((id) => id !== String(cap.id));
                  store.updateNodeConfig(selectedNode.id, { tools: next });
                }}
                label={cap.name}
                class="py-1"
                size="small"
              />
          {/each}
        {/if}
      </div>
      <div>
        <label for="config-aia-max-steps" class="block text-xs font-medium mb-1">{t('actions.config.maxSteps')}</label>
        <Input
          id="config-aia-max-steps"
          type="number"
          min="1"
          max="50"
          value={selectedNode.data?.config?.max_steps || 10}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { max_steps: parseInt(e.currentTarget.value) || 10 })}
        />
      </div>
      <div>
        <label for="config-aia-output" class="block text-xs font-medium mb-1">{t('actions.config.outputField')}</label>
        <Input
          id="config-aia-output"
          type="text"
          value={selectedNode.data?.config?.output_field || ''}
          oninput={(e) => store.updateNodeConfig(selectedNode.id, { output_field: e.currentTarget.value })}
          placeholder="agent_answer"
        />
        {@render outputFieldErrorMsg(selectedNode.id, selectedNode.data?.config)}
      </div>
    {/if}
  {/snippet}
</BaseActionFlowEditor>

{#if showPlaceholderModal}
  <PlaceholderReferenceModal onclose={() => showPlaceholderModal = false} />
{/if}

<style>
  :global(.action-minimap) {
    background-color: var(--ds-surface-raised) !important;
    border: 1px solid var(--ds-border) !important;
    border-radius: 8px !important;
    box-shadow: var(--shadow-md) !important;
    overflow: hidden;
  }

  :global(.action-minimap .svelte-flow__minimap-mask) {
    fill: var(--action-minimap-mask, rgba(15, 23, 42, 0.55));
  }

  .cascade-option {
    border-color: var(--ds-border);
  }

  .trigger-block {
    border: 1px solid var(--ds-border);
    background-color: var(--ds-background-neutral);
  }

  .trigger-add {
    color: var(--ds-text-link, var(--ds-text));
    cursor: pointer;
  }

  .trigger-remove {
    color: var(--ds-text-subtle);
    cursor: pointer;
  }

  .trigger-remove:hover {
    color: var(--ds-text-danger, #dc2626);
  }

  .chip {
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 2px 4px 2px 8px;
    font-size: 12px;
    border-radius: 9999px;
    background-color: var(--ds-background-neutral);
    color: var(--ds-text);
    border: 1px solid var(--ds-border);
  }

  .chip-remove {
    display: inline-flex;
    align-items: center;
    border-radius: 9999px;
    color: var(--ds-text-subtle);
    cursor: pointer;
  }

  .chip-remove:hover {
    color: var(--ds-icon-danger);
  }

  .output-field-error {
    margin-top: 4px;
    font-size: 11px;
    color: var(--ds-text-danger, #dc2626);
  }
</style>
