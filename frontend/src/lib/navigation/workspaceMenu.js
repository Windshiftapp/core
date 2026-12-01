import IconSettings from '@tabler/icons-svelte-runes/icons/settings';
import { workspaceIconMap } from '../utils/icons.js';

export function workspaceMenuItems(workspaces, searchQuery, onSearch, t, recentWorkspaceIds = []) {
  const items = [];

  items.push({
    type: 'search',
    id: 'search',
    testid: 'workspaces-search',
    placeholder: t('nav.searchWorkspaces'),
    value: searchQuery,
    onInput: (value) => {
      onSearch(value);
    },
  });

  const activeRegularWorkspaces = workspaces.filter((ws) => ws.active);
  const search = searchQuery?.trim().toLowerCase();
  const filteredWorkspaces = !search
    ? activeRegularWorkspaces
    : activeRegularWorkspaces.filter((workspace) => {
        const nameMatch = workspace.name?.toLowerCase().includes(search);
        const keyMatch = workspace.key?.toLowerCase().includes(search);
        const descriptionMatch = workspace.description?.toLowerCase().includes(search);
        return nameMatch || keyMatch || descriptionMatch;
      });

  const orderedWorkspaces = orderByRecent(filteredWorkspaces, recentWorkspaceIds);

  if (orderedWorkspaces.length > 0) {
    const maxVisible = 10;
    const hasMore = orderedWorkspaces.length > maxVisible;
    const visibleWorkspaces = orderedWorkspaces.slice(0, maxVisible);
    const workspaceItems = visibleWorkspaces.map((workspace) => {
      const hasAvatar = workspace.avatar_url;
      const workspaceIcon = workspaceIconMap[workspace.icon] || workspaceIconMap.Package;

      return {
        id: workspace.id,
        type: 'regular',
        testid: 'workspace-dropdown-item',
        icon: hasAvatar ? null : workspaceIcon,
        iconColor: hasAvatar ? null : workspace.color,
        avatarUrl: hasAvatar ? workspace.avatar_url : null,
        title: workspace.name,
        subtitle: workspace.description,
        href: `/workspaces/${workspace.id}`,
      };
    });

    items.push({ type: 'group', items: workspaceItems });
    if (hasMore) {
      items.push({ type: 'text', text: t('nav.searchToFindMore') });
    }
    items.push({ type: 'divider' });
  } else if (activeRegularWorkspaces.length > 0 && searchQuery) {
    items.push({ type: 'text', text: t('nav.noWorkspacesMatch') }, { type: 'divider' });
  } else if (activeRegularWorkspaces.length === 0) {
    items.push({ type: 'text', text: t('nav.noWorkspacesFound') }, { type: 'divider' });
  }

  items.push({
    id: 'manage',
    type: 'regular',
    icon: IconSettings,
    title: t('nav.manageWorkspaces'),
    subtitle: t('nav.manageWorkspacesSubtitle'),
    color: 'var(--ds-text-link)',
    class: 'font-medium',
    href: '/workspaces',
  });

  return items;
}

function orderByRecent(workspaces, recentWorkspaceIds) {
  if (recentWorkspaceIds.length === 0) return workspaces;

  const rank = new Map();
  for (const id of recentWorkspaceIds) {
    if (!rank.has(id)) rank.set(id, rank.size);
  }

  return [...workspaces].sort((left, right) => {
    const leftRank = rank.get(left.id);
    const rightRank = rank.get(right.id);
    if (leftRank === undefined && rightRank === undefined) return 0;
    if (leftRank === undefined) return 1;
    if (rightRank === undefined) return -1;
    return leftRank - rightRank;
  });
}
