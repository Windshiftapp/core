<script>
  import { objectDisplayName } from '../../utils/systemLabels.js';
  import { untrack } from 'svelte';
  import {
    SvelteFlow,
    Controls,
    MiniMap,
    Background,
    BackgroundVariant,
    ConnectionMode,
    addEdge
  } from '@xyflow/svelte';
  import '@xyflow/svelte/dist/style.css';
  import StatusNode from './StatusNode.svelte';
  import ReconnectableEdge from './ReconnectableEdge.svelte';
  import AllIncomingEdge from './AllIncomingEdge.svelte';
  import {
    statusesToNodes,
    transitionsToEdges,
    nodesToStatuses,
    edgesToTransitions,
    allIncomingEdgesToTransitions,
    createEdge,
    createAllIncomingEdge,
    isAllIncomingEdge,
    addPreservationTransitions,
    positionPersistence,
    DEFAULT_WORKFLOW_POSITIONS
  } from '../../utils/dataTransformers.js';
  import { t } from '../../stores/i18n.svelte.js';
  import { errorToast } from '../../stores/toasts.svelte.js';
  import { useEventListener } from 'runed';
  import { statuses as statusesApi } from '../../api/workflows.js';
  import HelpCircle from '@lucide/svelte/icons/help-circle';
  import Plus from '@lucide/svelte/icons/plus';
  import SearchInput from '../../components/SearchInput.svelte';
  import StatusModal from '../../dialogs/StatusModal.svelte';
  import TransitionInspector from './TransitionInspector.svelte';
  import { transitions as transitionsApi } from '../../api/transitions.js';

  let { workflow, statuses = [], statusCategories = [], onSave, onSaved = null, onCancel } = $props();

  // Local state
  let nodes = $state([]);
  let edges = $state([]);
  let workflowStatuses = $state([]);
  let workingTransitions = $state([]);
  // Selected transition (edge) for the right-hand inspector and the screen
  // binding map that drives the edge badges (WI-1835).
  let selectedTransition = $state(null);
  let screenByTransition = $state({});
  // Screens chosen for edges drawn in this session. They have no transition id
  // until the graph is saved, so the binding is staged here and applied after
  // the transitions commit.
  let pendingScreens = $state({});
  let savingTransitions = $state(false);
  let initialStatusId = $state(null);

  // Node and edge types configuration
  const nodeTypes = {
    status: StatusNode
  };

  const edgeTypes = {
    reconnectable: ReconnectableEdge,
    'all-incoming': AllIncomingEdge
  };

  // Flow options
  const flowOptions = {
    connectionMode: ConnectionMode.Loose,
    attributionPosition: 'bottom-left',
    defaultViewport: { x: 0, y: 0, zoom: 0.7 },
    minZoom: 0.2,
    maxZoom: 1.5,
    defaultEdgeOptions: {
      type: 'reconnectable'
    }
  };

  useEventListener(() => window, 'workflow-edge-swap', (event) => handleEdgeSwap(event));
  useEventListener(() => window, 'workflow-set-initial', (/** @type {CustomEvent<{statusId?: any}>} */ event) => handleSetInitial(event.detail?.statusId));
  useEventListener(() => window, 'workflow-status-remove', (event) => onStatusRemove(event));
  useEventListener(() => window, 'workflow-toggle-all-incoming', (/** @type {CustomEvent<{statusId?: any}>} */ event) => handleToggleAllIncoming(event.detail?.statusId));

  $effect(() => {
    const w = workflow;
    const s = statuses;
    if (w && s.length > 0) {
      untrack(() => loadWorkflowData());
    }
  });

  function loadWorkflowData() {
    // Build list of statuses currently in workflow
    const statusIds = new Set();
    workflow.transitions?.forEach(t => {
      if (t.from_status_id) statusIds.add(t.from_status_id);
      statusIds.add(t.to_status_id);
    });

    // Load saved positions
    const savedPositions = positionPersistence.load(workflow.id);

    workflowStatuses = Array.from(statusIds).map(id => {
      const status = statuses.find(s => s.id === id);
      const savedPos = savedPositions[id];
      // Use saved position, or default position for standard workflow, or random
      const defaultPos = DEFAULT_WORKFLOW_POSITIONS[status?.name];
      return {
        ...status,
        x: savedPos?.x ?? defaultPos?.x ?? Math.random() * 600 + 100,
        y: savedPos?.y ?? defaultPos?.y ?? Math.random() * 400 + 100
      };
    }).filter(Boolean);

    // Detect initial status from transition where from_status_id is NULL.
    // From-all rows also have a NULL from status but are not initial.
    const initialTransition = (workflow.transitions || []).find(
      (t) => t.from_status_id === null && !t.from_all_statuses
    );
    initialStatusId = initialTransition?.to_status_id || null;

    // Statuses reachable from every other status get the special loop arrow
    const allIncomingStatusIds = new Set(
      (workflow.transitions || [])
        .filter((t) => t.from_all_statuses)
        .map((t) => t.to_status_id)
    );

    // Load existing transitions (exclude self-preservation transitions)
    workingTransitions = workflow.transitions?.filter(t =>
      t.from_status_id !== null && t.from_status_id !== t.to_status_id
    ) || [];

    // Convert to Svelte Flow format
    nodes = statusesToNodes(workflowStatuses, initialStatusId).map((node) => ({
      ...node,
      data: { ...node.data, fromAll: allIncomingStatusIds.has(node.data.statusId) }
    }));
    edges = [
      ...calculateEdgeOffsets(transitionsToEdges(workingTransitions)),
      ...[...allIncomingStatusIds]
        .filter((statusId) => nodes.some((node) => node.data.statusId === statusId))
        .map((statusId) => createAllIncomingEdge(statusId, workflow.id))
    ];

    // If no initial status set, default to first node (if any)
    if (!initialStatusId && nodes.length > 0) {
      initialStatusId = nodes[0].data.statusId;
      nodes = markInitialNode(nodes, initialStatusId);
    }

    void loadTransitionScreens();
  }

  // The graph payload deliberately omits screen_id, so the designer resolves
  // the binding per transition through governance and badges the edges.
  async function loadTransitionScreens() {
    const ids = edges.map((edge) => edge.data?.transitionId).filter(Boolean);
    if (ids.length === 0) {
      screenByTransition = {};
      return;
    }
    const entries = await Promise.all(
      ids.map(async (id) => {
        try {
          const governance = await transitionsApi.governance(id);
          return [id, governance?.screen || null];
        } catch {
          return [id, null];
        }
      })
    );
    screenByTransition = Object.fromEntries(entries);
    applyScreenBadges();
  }

  // Mirror the resolved bindings onto the edge data so ReconnectableEdge can
  // render a badge without another lookup. Edges without a transition id read
  // their staged binding instead.
  function applyScreenBadges() {
    edges = edges.map((edge) => ({
      ...edge,
      data: {
        ...edge.data,
        screen: edge.data?.transitionId
          ? screenByTransition[edge.data.transitionId] || null
          : pendingScreens[edge.id] || null,
      },
    }));
  }

  function handleScreenChanged({ edgeId, transitionId, screen }) {
    if (transitionId) {
      screenByTransition = { ...screenByTransition, [transitionId]: screen };
    } else if (edgeId) {
      pendingScreens = { ...pendingScreens, [edgeId]: screen };
      if (selectedTransition?.edgeId === edgeId) {
        selectedTransition = { ...selectedTransition, screen };
      }
    }
    applyScreenBadges();
  }

  // @xyflow/svelte invokes onedgeclick with `{ event, edge }`, not a
  // CustomEvent, so read `edge` directly. The from-all loop is edited through
  // its status checkbox, not the inspector.
  function handleEdgeClick({ edge }) {
    if (!edge || isAllIncomingEdge(edge)) return;
    selectedTransition = { ...edge.data, edgeId: edge.id };
  }

  function onConnect(params) {
    // Auto-correct direction based on handle types (source vs target)
    let { source, target, sourceHandle, targetHandle } = params;
    const fromIsTarget = sourceHandle?.startsWith('target') || sourceHandle === 'target';
    const toIsSource = targetHandle?.startsWith('target') === false && targetHandle !== undefined && targetHandle !== null;

    // If drag started on a target handle and ended on a source handle, swap to keep flow direction intuitive
    if (fromIsTarget && toIsSource) {
      [source, target] = [target, source];
      [sourceHandle, targetHandle] = [targetHandle, sourceHandle];
    }

    // Normalize handles to match actual handle IDs on nodes
    const normalizeSourceHandle = (handle) => (handle ? handle.replace(/^target-/, '') : handle);
    const normalizeTargetHandle = (handle) => {
      if (!handle) return handle;
      return handle.startsWith('target-') ? handle : `target-${handle}`;
    };

    const finalSourceHandle = normalizeSourceHandle(sourceHandle);
    const finalTargetHandle = normalizeTargetHandle(targetHandle);

    const fromStatusId = parseInt(source.replace('status-', ''));
    const toStatusId = parseInt(target.replace('status-', ''));

    // Check if transition already exists
    const existingEdge = edges.find(edge =>
      edge.source === source && edge.target === target
    );

    if (!existingEdge) {
      const newEdge = {
        ...createEdge(fromStatusId, toStatusId, workflow.id),
        sourceHandle: finalSourceHandle,
        targetHandle: finalTargetHandle
      };
      edges = calculateEdgeOffsets(addEdge(newEdge, edges));
    }
  }

  function onNodesChange(event) {
    // With bind:nodes, the changes should be handled automatically
    // This is just for debugging
  }

  /** @type {any} */
  const legacyChangeHandlers = { onnodeschange: onNodesChange, onedgeschange: onEdgesChange };

  function onEdgesChange(event) {
    const changes = event.detail;
    edges = edges.filter(edge => {
      const deleteChange = changes.find(c => c.id === edge.id && c.type === 'remove');
      return !deleteChange;
    });
    // Recalculate offsets after edge changes
    edges = calculateEdgeOffsets(edges);
    // Deleting the special arrow (e.g. via Delete key) unticks the checkbox
    nodes = syncFromAllNodes(nodes, edges);
  }

  function handleEdgeSwap(event) {
    const edgeId = event.detail?.id;
    if (!edgeId) return;

    edges = calculateEdgeOffsets(
      edges.map((edge) => {
        const edgeMatches =
          edge.id === edgeId ||
          edge.data?.transitionId === edgeId ||
          edge.data?.id === edgeId;

        if (!edgeMatches) {
          return edge;
        }

        const fromId = edge.data?.from_status_id ?? parseInt(edge.source.replace('status-', ''));
        const toId = edge.data?.to_status_id ?? parseInt(edge.target.replace('status-', ''));

        return {
          ...edge,
          source: edge.target,
          target: edge.source,
          sourceHandle: edge.targetHandle ? edge.targetHandle.replace(/^target-/, '') : edge.targetHandle,
          targetHandle: edge.sourceHandle ? (edge.sourceHandle.startsWith('target-') ? edge.sourceHandle : `target-${edge.sourceHandle}`) : edge.sourceHandle,
          data: {
            ...edge.data,
            from_status_id: toId,
            to_status_id: fromId
          }
        };
      })
    );
  }

  /**
   * Calculate offsets for edges that share the same source or target handle
   * so they don't overlap visually
   */
  function calculateEdgeOffsets(edgeList) {
    const OFFSET_STEP = 12; // pixels between parallel edges

    // Group edges by their connection points. The special all-statuses loop
    // stays out of the grouping so it does not displace regular arrows.
    const sourceGroups = {}; // key: "nodeId-handle" -> array of edge indices
    const targetGroups = {};

    edgeList.forEach((edge, index) => {
      if (isAllIncomingEdge(edge)) return;

      const sourceKey = `${edge.source}-${edge.sourceHandle}`;
      const targetKey = `${edge.target}-${edge.targetHandle}`;

      if (!sourceGroups[sourceKey]) sourceGroups[sourceKey] = [];
      if (!targetGroups[targetKey]) targetGroups[targetKey] = [];

      sourceGroups[sourceKey].push(index);
      targetGroups[targetKey].push(index);
    });

    // Calculate offsets for each edge
    return edgeList.map((edge, index) => {
      if (isAllIncomingEdge(edge)) {
        return { ...edge, data: { ...edge.data, offset: 0 } };
      }

      const sourceKey = `${edge.source}-${edge.sourceHandle}`;
      const targetKey = `${edge.target}-${edge.targetHandle}`;

      const sourceGroup = sourceGroups[sourceKey];
      const targetGroup = targetGroups[targetKey];

      // Use the larger group to determine offset
      const group = sourceGroup.length >= targetGroup.length ? sourceGroup : targetGroup;

      if (group.length <= 1) {
        // No offset needed for single edges
        return { ...edge, data: { ...edge.data, offset: 0 } };
      }

      // Calculate offset: center the group around 0
      const groupIndex = group.indexOf(index);
      const totalWidth = (group.length - 1) * OFFSET_STEP;
      const offset = (groupIndex * OFFSET_STEP) - (totalWidth / 2);

      return { ...edge, data: { ...edge.data, offset } };
    });
  }


  function addStatusToWorkflow(status) {
    // Check if status is already in workflow
    const existingNode = nodes.find(node => node.data.statusId === status.id);
    if (existingNode) return;

    const newNode = {
      id: `status-${status.id}`,
      type: 'status',
      position: { 
        x: Math.random() * 600 + 100, 
        y: Math.random() * 400 + 100 
      },
      data: {
        statusId: status.id,
        name: status.name,
        category_color: status.category_color,
        category_name: status.category_name,
        description: status.description,
        fromAll: false
      }
    };

    nodes = [...nodes, newNode];
    
    // Set initial automatically if none exists
    if (!initialStatusId) {
      initialStatusId = status.id;
      nodes = markInitialNode(nodes, initialStatusId);
    }
    
    // Save positions
    positionPersistence.save(workflow.id, nodes);
  }

  function removeStatusFromWorkflow(statusId) {
    // Remove node
    nodes = nodes.filter(node => node.data.statusId !== statusId);
    
    // Remove all edges involving this status
    edges = edges.filter(edge => 
      edge.data.from_status_id !== statusId && 
      edge.data.to_status_id !== statusId
    );

    // If we removed the initial status, choose a new one
    if (initialStatusId === statusId) {
      initialStatusId = nodes[0]?.data.statusId || null;
      nodes = markInitialNode(nodes, initialStatusId);
    }
  }

  function onStatusRemove(event) {
    removeStatusFromWorkflow(event.detail.statusId);
  }

  // Keep the node checkbox in sync with the presence of its special arrow.
  function syncFromAllNodes(nodeList, edgeList) {
    const allEdgeTargets = new Set(
      edgeList.filter(isAllIncomingEdge).map((edge) => parseInt(edge.target.replace('status-', ''), 10))
    );
    return nodeList.map((node) => ({
      ...node,
      data: { ...node.data, fromAll: allEdgeTargets.has(node.data.statusId) }
    }));
  }

  function handleToggleAllIncoming(statusId) {
    if (!statusId) return;
    const nodeId = `status-${statusId}`;
    const existing = edges.find((edge) => isAllIncomingEdge(edge) && edge.target === nodeId);
    if (existing) {
      edges = edges.filter((edge) => edge !== existing);
    } else {
      edges = [...edges, createAllIncomingEdge(statusId, workflow.id)];
    }
    nodes = syncFromAllNodes(nodes, edges);
  }

  async function saveWorkflowDesign() {
    if (!workflow) return;

    try {
      savingTransitions = true;

      // Convert Svelte Flow data back to API format
      const currentStatuses = nodesToStatuses(nodes);
      const currentTransitions = edgesToTransitions(edges, workflow.id);

      // Ensure there is a single initial transition (from_status_id NULL)
      const transitionsWithInitial = addInitialTransition(
        currentTransitions,
        initialStatusId || nodes[0]?.data.statusId || null,
        workflow.id
      );

      // From-all rows power the special "every other status" arrows and are
      // appended after the initial row so they are never stripped as NULL-from
      const transitionsWithAll = [
        ...transitionsWithInitial,
        ...allIncomingEdgesToTransitions(edges, workflow.id)
      ];

      // Add preservation transitions for disconnected statuses
      const allTransitions = addPreservationTransitions(
        currentStatuses,
        transitionsWithAll,
        workflow.id
      );

      const persisted = await onSave(allTransitions);
      await applyPendingScreens(persisted);
      onSaved?.();
    } catch (error) {
      console.error('Failed to save workflow design:', error);
      errorToast(t('workflows.failedToSaveDesign') + ': ' + (error.message || error));
    } finally {
      savingTransitions = false;
    }
  }

  // Screens staged on edges drawn in this session are bound to the transition
  // rows the save just created, matched by the from/to status pair.
  async function applyPendingScreens(persisted) {
    const edgeIds = Object.keys(pendingScreens).filter((id) => pendingScreens[id]?.id);
    if (edgeIds.length === 0 || !Array.isArray(persisted)) return;

    const byKey = new Map(
      persisted.map((transition) => [
        `${transition.from?.id ?? 'null'}:${transition.to?.id}`,
        transition,
      ])
    );
    const bindings = edgeIds
      .map((edgeId) => {
        const edge = edges.find((candidate) => candidate.id === edgeId);
        const transition = byKey.get(
          `${edge?.data?.from_status_id ?? 'null'}:${edge?.data?.to_status_id}`
        );
        return transition ? { id: transition.id, screenId: pendingScreens[edgeId].id } : null;
      })
      .filter(Boolean);

    try {
      await Promise.all(
        bindings.map((binding) => transitionsApi.setScreen(binding.id, binding.screenId))
      );
    } catch (error) {
      errorToast(t('workflows.failedToSaveScreen') + ': ' + (error.message || error));
    }
  }

  // Filter statuses not already in workflow. Statuses created inline are kept
  // in their own list rather than appended to the `statuses` prop, which
  // would re-run the workflow load effect and reset the canvas.
  let createdStatuses = $state([]);
  let lastCreatedStatusId = $state(null);
  let availableStatuses = $derived.by(() => {
    const available = [...statuses, ...createdStatuses].filter(status =>
      !nodes.some(node => node.data.statusId === status.id)
    );
    // A freshly created status pins to the top so it cannot get buried in a
    // long list; once added to the workflow it leaves the palette anyway.
    if (lastCreatedStatusId == null) return available;
    const created = available.filter(status => status.id === lastCreatedStatusId);
    const rest = available.filter(status => status.id !== lastCreatedStatusId);
    return [...created, ...rest];
  });

  // Palette filtering — large catalogs need a quick way to find a status.
  let statusFilter = $state('');
  let filteredAvailableStatuses = $derived.by(() => {
    const query = statusFilter.trim().toLowerCase();
    if (!query) return availableStatuses;
    return availableStatuses.filter(status =>
      status.name?.toLowerCase().includes(query) ||
      status.display_name?.toLowerCase().includes(query)
    );
  });

  // Inline status creation reuses the shared status dialog.
  let showStatusModal = $state(false);
  let creatingStatus = $state(false);
  let statusFormData = $state({ name: '', description: '', category_id: null, is_default: false });
  let showTransitionHints = $state(false);

  function openStatusModal() {
    statusFormData = {
      name: '',
      description: '',
      category_id: statusCategories[0]?.id ?? null,
      is_default: false
    };
    showStatusModal = true;
  }

  async function createStatusFromDesigner() {
    if (creatingStatus || !statusFormData.name.trim() || statusFormData.category_id == null) return;
    creatingStatus = true;
    try {
      const created = await statusesApi.create(statusFormData);
      createdStatuses = [...createdStatuses, created];
      lastCreatedStatusId = created.id;
      showStatusModal = false;
      statusFilter = '';
    } catch (error) {
      console.error('Failed to create status:', error);
      errorToast(t('dialogs.alerts.failedToCreate', { error: error.message || error }));
    } finally {
      creatingStatus = false;
    }
  }

  // Watch for node count changes and save positions to localStorage
  $effect(() => {
    const nodeCount = nodes.length;
    const wfId = workflow?.id;
    if (nodeCount > 0 && wfId) {
      const timeout = setTimeout(() => {
        untrack(() => positionPersistence.save(wfId, nodes));
      }, 500);
      return () => clearTimeout(timeout);
    }
  });

  function onNodeDragStop() {
    if (workflow?.id) {
      positionPersistence.save(workflow.id, nodes);
    }
  }

  function markInitialNode(nodeList, statusId) {
    return nodeList.map((node) => ({
      ...node,
      data: {
        ...node.data,
        initial: node.data.statusId === statusId
      }
    }));
  }

  function handleSetInitial(statusId) {
    if (!statusId) return;
    initialStatusId = statusId;
    nodes = markInitialNode(nodes, statusId);
  }

  function addInitialTransition(transitions, statusId, workflowId) {
    if (!statusId) return transitions;
    // Remove existing null-from transitions
    const filtered = transitions.filter((t) => t.from_status_id !== null);
    return [
      {
        workflow_id: workflowId,
        from_status_id: null,
        to_status_id: statusId,
        display_order: -1
      },
      ...filtered
    ];
  }
</script>

<div class="flex h-full">
  <!-- Status Palette -->
  <div class="w-80 workflow-sidebar border-r p-6 overflow-y-auto flex-shrink-0">
    <div class="flex items-center justify-between gap-2 mb-3">
      <h3 class="text-lg font-medium sidebar-title">{t('workflows.availableStatuses')}</h3>
      <div class="flex items-center gap-1">
        <button
          type="button"
          data-testid="workflow-status-help"
          class="p-1.5 rounded border workflow-icon-button cursor-pointer transition-colors"
          aria-expanded={showTransitionHints}
          title={t('workflows.transitionHelp')}
          aria-label={t('workflows.transitionHelp')}
          onclick={() => (showTransitionHints = !showTransitionHints)}
        >
          <HelpCircle class="w-4 h-4" />
        </button>
        <button
          type="button"
          data-testid="workflow-status-add"
          class="p-1.5 rounded border workflow-icon-button cursor-pointer transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
          disabled={statusCategories.length === 0}
          title={statusCategories.length === 0 ? t('categories.noCategories') : t('statuses.createStatus')}
          aria-label={t('statuses.createStatus')}
          onclick={openStatusModal}
        >
          <Plus class="w-4 h-4" />
        </button>
      </div>
    </div>

    {#if showTransitionHints}
      <div class="mb-4 p-3 sidebar-hint border rounded-md" data-testid="workflow-transition-hints">
        <div class="text-xs font-medium hint-heading">{t('workflows.transitionHintTitle')}</div>
        <div class="text-xs hint-body">
          {t('workflows.transitionHint1')}<br/>
          {t('workflows.transitionHint2')}<br/>
          {t('workflows.transitionHint3')}<br/>
          {t('workflows.transitionHint4')}
        </div>
      </div>
    {/if}

    <div class="mb-3">
      <SearchInput
        bind:value={statusFilter}
        placeholder={t('workflows.filterStatuses')}
        size="small"
        dataTestid="workflow-status-filter"
      />
    </div>

    <div class="space-y-3">
      {#each filteredAvailableStatuses as status (status.id)}
        <button
          type="button"
          data-testid={`workflow-status-option-${status.id}`}
          class="appearance-none bg-transparent border-none font-[inherit] text-[inherit] text-left w-full p-3 rounded border status-card cursor-pointer transition-colors"
          onclick={() => addStatusToWorkflow(status)}
        >
          <div class="flex items-center gap-3">
            <div 
              class="w-4 h-4 rounded border-2 status-dot"
              style="background-color: {status.category_color};"
            ></div>
            <div class="flex-1">
              <div class="font-medium text-sm status-title">{objectDisplayName(status, 'status')}</div>
              <div class="text-xs status-subtitle">{status.category_name}</div>
            </div>
          </div>
        </button>
      {/each}
      
      {#if filteredAvailableStatuses.length === 0}
        <div class="text-center py-8 status-empty" data-testid="workflow-status-empty">
          <p class="text-sm">
            {availableStatuses.length === 0 ? t('workflows.allStatusesAdded') : t('workflows.noStatusesMatchFilter')}
          </p>
        </div>
      {/if}
    </div>

    <!-- Status Count Info -->
    <div class="mt-6 pt-4 border-t sidebar-footer">
      <div class="text-sm sidebar-counts">
        <div>{t('workflows.statusesInWorkflow', { count: nodes.length })}</div>
        <div>{t('workflows.transitionsDefined', { count: edges.length })}</div>
      </div>
    </div>
  </div>

  <!-- Svelte Flow Canvas -->
  <div class="flex-1 min-w-0 relative" data-testid="workflow-canvas">
    <SvelteFlow
      bind:nodes
      bind:edges
      {nodeTypes}
      {edgeTypes}
      onconnect={onConnect}
      onnodedragstop={onNodeDragStop}
      onedgeclick={handleEdgeClick}
      {...legacyChangeHandlers}
      {...flowOptions}
      fitView
      class="workflow-flow"
    >
      <Controls />
      <MiniMap nodeColor="var(--workflow-minimap-node, #e2e8f0)" maskColor="var(--workflow-minimap-mask, rgba(0, 0, 0, 0.2))" />
      <Background variant={BackgroundVariant.Dots} gap={20} size={1} />
      
      <!-- SVG marker definitions for arrowheads -->
      <svg style="position: absolute; top: 0; left: 0; width: 0; height: 0;">
        <defs>
          <marker
            id="workflow-arrowhead"
            markerWidth="4"
            markerHeight="4"
            refX="3.5"
            refY="2"
            orient="auto"
            markerUnits="strokeWidth"
          >
            <polygon
              points="0,0 4,2 0,4 1,2"
              fill="var(--workflow-edge-stroke, #d1d5db)"
              stroke="var(--workflow-edge-stroke, #d1d5db)"
              stroke-width="1"
            />
          </marker>
          <marker
            id="workflow-all-arrowhead"
            markerWidth="5"
            markerHeight="5"
            refX="4"
            refY="2.5"
            orient="auto"
            markerUnits="strokeWidth"
          >
            <polygon
              points="0,0.4 4.4,2.5 0,4.6 1.2,2.5"
              fill="var(--workflow-accent, #3b82f6)"
            />
          </marker>
        </defs>
      </svg>
    </SvelteFlow>
    
    <!-- Instructions overlay when empty -->
    {#if nodes.length === 0}
      <div class="absolute inset-0 flex items-center justify-center pointer-events-none">
        <div class="text-center workflow-hint">
          <p class="text-lg mb-2">{t('workflows.startDesigning')}</p>
          <p class="text-sm">{t('workflows.clickStatusesToAdd')}</p>
          <p class="text-sm">{t('workflows.connectByDragging')}</p>
        </div>
      </div>
    {/if}

    <!-- Save/Cancel buttons overlay -->
    <div class="absolute top-4 right-4 flex gap-2 z-10">
      <button
        class="px-4 py-2 text-sm font-medium border rounded-md workflow-button-secondary focus:outline-none focus:ring-2 focus:ring-offset-2 focus:ring-ds-border-focused"
        onclick={onCancel}
        disabled={savingTransitions}
      >
        {t('common.cancel')}
      </button>
      <button
        data-testid="workflow-save"
        class="px-4 py-2 text-sm font-medium text-white bg-ds-interactive border border-transparent rounded-md hover:bg-ds-interactive-hovered focus:outline-none focus:ring-2 focus:ring-offset-2 focus:ring-ds-border-focused disabled:opacity-50"
        onclick={saveWorkflowDesign}
        disabled={savingTransitions || nodes.length === 0}
      >
        {savingTransitions ? t('common.saving') : t('workflows.saveWorkflow')}
      </button>
    </div>
  </div>

  <!-- Shared create-status dialog -->
  {#if selectedTransition}
    <TransitionInspector
      transition={selectedTransition}
      {statuses}
      onClose={() => (selectedTransition = null)}
      onChanged={handleScreenChanged}
    />
  {/if}

  <StatusModal
    isOpen={showStatusModal}
    bind:formData={statusFormData}
    categories={statusCategories}
    saving={creatingStatus}
    onsave={createStatusFromDesigner}
    oncancel={() => (showStatusModal = false)}
  />
</div>

<style>
  :global(.workflow-theme) {
    --workflow-surface: var(--ds-surface);
    --workflow-panel: var(--ds-surface-raised);
    --workflow-panel-hover: var(--ds-surface-hovered);
    --workflow-text: var(--ds-text);
    --workflow-text-subtle: var(--ds-text-subtle);
    --workflow-border: var(--ds-border);
    --workflow-edge-stroke: var(--ds-border-bold);
    --workflow-accent: var(--ds-interactive);
    --workflow-accent-strong: var(--ds-interactive-hovered);
    --workflow-grid: var(--ds-background-neutral);
    --workflow-minimap-bg: var(--ds-surface-raised);
    --workflow-minimap-mask: var(--ds-surface-overlay);
    --workflow-minimap-node: var(--ds-border);
    --workflow-hint-bg: var(--ds-accent-blue-subtle);
    --workflow-hint-border: var(--ds-accent-blue-subtler);
  }

  .workflow-sidebar {
    background-color: var(--workflow-panel);
    border-color: var(--workflow-border);
    color: var(--workflow-text);
  }

  .sidebar-title {
    color: var(--workflow-text);
  }

  .sidebar-hint {
    background-color: var(--workflow-hint-bg);
    border-color: var(--workflow-hint-border);
  }

  .hint-heading {
    color: var(--workflow-accent);
  }

  .hint-body {
    color: var(--workflow-text-subtle);
  }

  .status-card {
    background-color: var(--workflow-panel);
    border-color: var(--workflow-border);
  }

  .status-card:hover {
    border-color: var(--workflow-accent);
    box-shadow: var(--shadow-md);
  }

  .status-title {
    color: var(--workflow-text);
  }

  .status-subtitle,
  .status-empty {
    color: var(--workflow-text-subtle);
  }

  .status-dot {
    border-color: var(--workflow-border);
  }

  .sidebar-footer {
    border-color: var(--workflow-border);
  }

  .sidebar-counts {
    color: var(--workflow-text-subtle);
  }

  .workflow-icon-button {
    color: var(--workflow-text-subtle);
    background-color: var(--workflow-panel);
    border-color: var(--workflow-border);
  }

  .workflow-icon-button:hover:enabled {
    color: var(--workflow-text);
    background-color: var(--workflow-panel-hover);
    border-color: var(--workflow-accent);
  }

  .workflow-hint {
    color: var(--workflow-text-subtle);
  }

  .workflow-button-secondary {
    color: var(--workflow-text);
    background-color: var(--workflow-panel);
    border-color: var(--workflow-border);
  }

  .workflow-button-secondary:hover:enabled {
    background-color: var(--workflow-panel-hover);
  }

  :global(.workflow-flow) {
    background-color: var(--workflow-surface);
    --xy-background-color: var(--workflow-surface);
    --xy-grid-color: var(--workflow-grid);
    --xy-minimap-background: var(--workflow-minimap-bg);
    --xy-minimap-mask: var(--workflow-minimap-mask);
  }

  :global(.workflow-flow .svelte-flow__background) {
    background-color: var(--workflow-surface);
  }

  :global(.workflow-flow .svelte-flow__edge-path) {
    stroke: var(--workflow-edge-stroke);
    stroke-width: 1;
  }

  :global(.workflow-flow .svelte-flow__edge.selected .svelte-flow__edge-path) {
    stroke: var(--workflow-accent);
    stroke-width: 1.5;
  }

  :global(.workflow-flow .svelte-flow__controls button) {
    background-color: var(--workflow-panel);
    color: var(--workflow-text);
    border: 1px solid var(--workflow-border);
  }

  :global(.workflow-flow .svelte-flow__controls button:hover) {
    background-color: var(--workflow-panel-hover);
  }

  :global(.workflow-flow .svelte-flow__minimap) {
    background-color: var(--workflow-minimap-bg);
    border: 1px solid var(--workflow-border);
  }

  :global(.workflow-flow .svelte-flow__attribution) {
    background-color: var(--workflow-panel);
    color: var(--workflow-text-subtle);
    border: 1px solid var(--workflow-border);
    border-radius: 6px;
    padding: 2px 6px;
  }

  :global(.workflow-flow .svelte-flow__attribution a) {
    color: var(--workflow-accent);
  }
</style>
