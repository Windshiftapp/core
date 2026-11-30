<script>
	// Shared CLI/OAuth consent shell for flow content, scopes, errors, and choices.

	import Check from '@lucide/svelte/icons/check';
	import ChevronRight from '@lucide/svelte/icons/chevron-right';
	import Button from './Button.svelte';

	let {
		icon: Icon = null,
		title = 'Authorize',
		// Plain text is escaped; use subtitleSnippet for rich markup.
		subtitle = '',
		subtitleSnippet = null,
		scopes = /** @type {string[]} */ ([]),
		// scopeMeta maps a requested scope to its entry in the server scope
		// catalog (resource, resource_label, action, label, description).
		// Unknown scopes still render, grouped under a derived label.
		scopeMeta = /** @type {Record<string, any>} */ ({}),
		error = '',
		onAllow = () => {},
		onDeny = () => {},
		loading = false,
		disabled = false,
		denyLabel = 'Deny',
		allowLabel = 'Allow',
		children = null,
	} = $props();

	const ACTION_ORDER = { read: 0, write: 1, delete: 2 };
	const ACTION_CLASSES = {
		read: 'bg-ds-background-neutral text-ds-text-subtle',
		write: 'bg-ds-status-warning-bg text-ds-status-warning-text',
		delete: 'bg-ds-status-danger-bg text-ds-status-danger-text',
	};
	const OTHER_ACTION_CLASS = 'bg-ds-surface-selected text-ds-text-subtle';

	// Short requests stay fully visible; long ones start summarized so the
	// consent card does not turn into a wall of scope descriptions.
	const DETAIL_VISIBLE_LIMIT = 6;

	function humanizeResource(key) {
		const words = key.replace(/:.*$/, '').split(/[-_]/).filter(Boolean);
		if (words.length === 0) {
			return 'Other';
		}
		const label = words.join(' ');
		return label.charAt(0).toUpperCase() + label.slice(1);
	}

	function buildGroups(items, meta) {
		const groups = new Map();
		for (const scope of items) {
			const info = meta[scope];
			const key = info?.resource || 'other';
			let group = groups.get(key);
			if (!group) {
				group = {
					key,
					label: info?.resource_label || humanizeResource(scope),
					count: 0,
					actions: [],
					scopes: [],
				};
				groups.set(key, group);
			}
			const action = info?.action || '';
			if (action && !group.actions.includes(action)) {
				group.actions.push(action);
			}
			group.count += 1;
			group.scopes.push({
				scope,
				action,
				label: info?.label || '',
				description: info?.description || '',
			});
		}
		for (const group of groups.values()) {
			group.actions.sort((a, b) => (ACTION_ORDER[a] ?? 9) - (ACTION_ORDER[b] ?? 9));
		}
		return [...groups.values()];
	}

	let groups = $derived(buildGroups(scopes, scopeMeta));
	let actionSummary = $derived(
		[...new Set(scopes.map((scope) => scopeMeta[scope]?.action).filter(Boolean))].sort(
			(a, b) => (ACTION_ORDER[a] ?? 9) - (ACTION_ORDER[b] ?? 9)
		)
	);
	// Large requests start summarized; small ones stay fully visible. User
	// toggles win over the size-based default from then on.
	let detailOverride = $state(/** @type {boolean | null} */ (null));
	let groupsDefaultOpen = $derived(scopes.length <= DETAIL_VISIBLE_LIMIT);
	let detailOpen = $derived(detailOverride ?? groupsDefaultOpen);
	let expandedGroups = $state(/** @type {Record<string, boolean>} */ ({}));
	let allGroupsOpen = $derived(
		groups.length > 0 && groups.every((group) => expandedGroups[group.key] ?? groupsDefaultOpen)
	);

	function groupOpen(key) {
		return expandedGroups[key] ?? groupsDefaultOpen;
	}

	function toggleGroup(key) {
		expandedGroups[key] = !groupOpen(key);
	}

	function toggleAllGroups() {
		const next = !allGroupsOpen;
		for (const group of groups) {
			expandedGroups[group.key] = next;
		}
	}

	function actionClass(action) {
		return ACTION_CLASSES[action] || OTHER_ACTION_CLASS;
	}
</script>

<div
	class="min-h-screen flex items-center justify-center px-4 py-10 bg-ds-surface"
	data-testid="consent-page"
>
	<div class="w-full max-w-lg rounded-lg border border-ds-border bg-ds-surface-raised p-6 shadow-sm">
		<div class="flex items-center gap-3 mb-5">
			{#if Icon}
				<div class="p-2 rounded-md bg-ds-surface text-ds-text-subtle">
					<Icon size={22} />
				</div>
			{/if}
			<div>
				<h1 class="text-lg font-semibold text-ds-text">
					{title}
				</h1>
				{#if subtitleSnippet}
					<p class="text-sm text-ds-text-subtle">
						{@render subtitleSnippet()}
					</p>
				{:else if subtitle}
					<p class="text-sm text-ds-text-subtle">
						{subtitle}
					</p>
				{/if}
			</div>
		</div>

		<div class="space-y-4">
			{#if children}
				{@render children()}
			{/if}

			{#if scopes.length > 0}
				<div class="rounded-md border border-ds-border bg-ds-surface" data-testid="consent-scopes">
					<div class="flex items-start justify-between gap-3 px-4 pt-3">
						<div class="min-w-0">
							<div class="text-xs uppercase tracking-wide text-ds-text-subtle">
								Permissions requested
							</div>
							<div class="mt-1 flex flex-wrap items-center gap-1.5" data-testid="consent-scope-summary">
								<span class="text-xs text-ds-text">
									{scopes.length}
									{scopes.length === 1 ? 'permission' : 'permissions'}
									across
									{groups.length}
									{groups.length === 1 ? 'area' : 'areas'}
								</span>
								{#each actionSummary as action}
									<span
										class="rounded px-1.5 py-0.5 text-[10px] font-semibold uppercase tracking-wide {actionClass(action)}"
									>
										{action}
									</span>
								{/each}
							</div>
						</div>
						<button
							type="button"
							class="shrink-0 rounded px-2 py-1 text-xs font-medium text-ds-text-link underline-offset-2 hover:underline"
							onclick={() => (detailOverride = !detailOpen)}
							aria-expanded={detailOpen}
							aria-controls="consent-scope-detail"
							data-testid="consent-scopes-toggle"
						>
							{detailOpen ? 'Hide details' : 'Review'}
						</button>
					</div>

					{#if detailOpen}
						<div id="consent-scope-detail" class="px-2 pb-2 pt-2">
							{#if groups.length > 1}
								<div class="flex justify-end px-1 pb-1">
									<button
										type="button"
										class="rounded px-2 py-0.5 text-xs font-medium text-ds-text-link underline-offset-2 hover:underline"
										onclick={toggleAllGroups}
										aria-expanded={allGroupsOpen}
										data-testid="consent-scope-expand-all"
									>
										{allGroupsOpen ? 'Collapse all' : 'Expand all'}
									</button>
								</div>
							{/if}

							<ul class="space-y-1">
								{#each groups as group (group.key)}
									<li class="rounded border border-ds-border bg-ds-surface-raised">
										<button
											type="button"
											class="flex w-full items-center gap-2 px-3 py-2 text-left"
											onclick={() => toggleGroup(group.key)}
											aria-expanded={groupOpen(group.key)}
											data-testid="consent-scope-group"
										>
											<ChevronRight
												size={14}
												class="shrink-0 transition-transform"
												style={groupOpen(group.key) ? 'transform: rotate(90deg);' : ''}
											/>
											<span class="min-w-0 truncate text-sm font-medium text-ds-text">
												{group.label}
											</span>
											<span class="text-xs text-ds-text-subtle">{group.count}</span>
											<span class="ml-auto flex flex-wrap justify-end gap-1">
												{#each group.actions as action}
													<span
														class="rounded px-1.5 py-0.5 text-[10px] font-semibold uppercase tracking-wide {actionClass(
															action
														)}"
													>
														{action}
													</span>
												{/each}
											</span>
										</button>

										{#if groupOpen(group.key)}
											<ul class="space-y-2 px-3 pb-3">
												{#each group.scopes as item (item.scope)}
													<li
														class="grid grid-cols-[0.875rem_minmax(0,auto)_minmax(0,1fr)] items-start gap-x-2"
														data-testid="consent-scope"
													>
														<Check size={12} class="mt-0.5 shrink-0 text-ds-icon-subtle" />
														<code class="whitespace-nowrap text-xs text-ds-text">
															{item.scope}
														</code>
														<span class="min-w-0 text-xs leading-relaxed text-ds-text-subtle">
															{item.description || item.label}
														</span>
													</li>
												{/each}
											</ul>
										{/if}
									</li>
								{/each}
							</ul>
						</div>
					{/if}
				</div>
			{/if}

			{#if error}
				<div
					class="text-sm rounded-md border border-ds-border bg-ds-surface p-3 text-ds-text"
					data-testid="consent-error"
				>
					{error}
				</div>
			{/if}

			<div class="flex items-center justify-end gap-2 pt-2">
				<Button variant="default" dataTestid="consent-deny" onclick={onDeny} disabled={loading || disabled}>
					{denyLabel}
				</Button>
				<Button variant="primary" dataTestid="consent-allow" onclick={onAllow} disabled={loading || disabled}>
					{#if loading}Authorising…{:else}{allowLabel}{/if}
				</Button>
			</div>
		</div>
	</div>
</div>
