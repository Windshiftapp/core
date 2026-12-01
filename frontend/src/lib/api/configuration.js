import { API_BASE, fetchAPI, fetchAPIV2, fetchV2Data } from './core.js';
import { createCrudClient } from './createCrudClient.js';
import { buildQueryString } from './utils.js';

export const configurationSets = {
  ...createCrudClient('/configuration-sets'),
  analyzeMigration: (id, workspaceId = null) => {
    const url = workspaceId
      ? `/configuration-sets/${id}/analyze-migration?workspace_id=${workspaceId}`
      : `/configuration-sets/${id}/analyze-migration`;
    return fetchAPI(url);
  },
  executeMigration: (data) =>
    fetchAPI('/configuration-sets/execute-migration', {
      method: 'POST',
      body: JSON.stringify(data),
    }),
  analyzeComprehensiveMigration: (targetConfigSetId, workspaceId) => {
    return fetchAPI(
      `/configuration-sets/${targetConfigSetId}/analyze-comprehensive-migration?workspace_id=${workspaceId}`
    );
  },
  executeComprehensiveMigration: (data) =>
    fetchAPI('/configuration-sets/execute-comprehensive-migration', {
      method: 'POST',
      body: JSON.stringify(data),
    }),
  assignToWorkspace: (workspaceId, configurationSetId) =>
    fetchAPI(`/workspaces/${workspaceId}/configuration-set`, {
      method: 'PUT',
      body: JSON.stringify({ configuration_set_id: configurationSetId }),
    }),
  exportUrl: (id) => `${API_BASE}/configuration-sets/${id}/export`,
  import: async (template) => {
    const document = await fetchAPIV2('/configuration-sets/import', {
      method: 'POST',
      body: JSON.stringify(template),
    });
    const payload = document?.data ?? {};
    return { data: payload.configuration_set, warnings: payload.warnings ?? [] };
  },
};

export const screens = {
  ...createCrudClient('/screens'),
  getPage: (filters = {}, requestOptions = {}) =>
    fetchAPIV2(`/screens${buildQueryString(filters)}`, requestOptions),
  getAllWithFields: () => fetchAPI('/screens?include_fields=true'),
  getFields: (id, requestOptions = {}) => fetchAPI(`/screens/${id}/fields`, requestOptions),
  updateFields: (id, data) =>
    fetchAPI(`/screens/${id}/fields`, {
      method: 'PUT',
      body: JSON.stringify(data),
    }),
};

export const catalogs = {
  getGlobalBootstrap: (requestOptions = {}) =>
    fetchV2Data('/catalogs/global-bootstrap', requestOptions),
};

export const customFields = {
  ...createCrudClient('/custom-fields', { v2: true }),
  getOverview: async (requestOptions = {}) => {
    const document = await fetchAPIV2('/custom-fields', requestOptions);
    return {
      customFields: document?.data ?? [],
      indexCounts: document?.meta?.index_counts ?? {},
    };
  },
  updateSettings: (data) =>
    fetchV2Data('/custom-fields/settings', {
      method: 'PUT',
      body: JSON.stringify(data),
    }),
};

export const itemTypes = createCrudClient('/item-types', { v2: true });

export const itemTemplates = createCrudClient('/item-templates', {
  parentPath: '/workspaces',
  v2: true,
});

export const cannedResponses = {
  getAll: (workspaceId, includeArchived = false) =>
    fetchV2Data(
      `/workspaces/${workspaceId}/canned-responses${includeArchived ? '?include_archived=true' : ''}`
    ),
  get: (workspaceId, responseId) =>
    fetchV2Data(`/workspaces/${workspaceId}/canned-responses/${responseId}`),
  create: (workspaceId, data) =>
    fetchV2Data(`/workspaces/${workspaceId}/canned-responses`, {
      method: 'POST',
      body: JSON.stringify({
        name: data.name,
        body: data.body,
        is_private: Boolean(data.is_private),
      }),
    }),
  update: (workspaceId, responseId, data) =>
    fetchV2Data(`/workspaces/${workspaceId}/canned-responses/${responseId}`, {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/merge-patch+json' },
      body: JSON.stringify(data),
    }),
  delete: (workspaceId, responseId) =>
    fetchV2Data(`/workspaces/${workspaceId}/canned-responses/${responseId}`, { method: 'DELETE' }),
  preview: (workspaceId, responseId, itemId = 0) =>
    fetchV2Data(`/workspaces/${workspaceId}/canned-responses/${responseId}/preview`, {
      method: 'POST',
      body: JSON.stringify({ item_id: itemId }),
    }),
};

export const priorities = createCrudClient('/priorities', { v2: true });

export const hierarchyLevels = createCrudClient('/hierarchy-levels');

export const linkTypes = {
  ...createCrudClient('/link-types', { v2: true }),
  getAll: (includeInactive = false, requestOptions = {}) =>
    fetchV2Data(`/link-types${includeInactive ? '?include_inactive=true' : ''}`, requestOptions),
};

export const links = {
  getForItem: (type, id, requestOptions = {}) =>
    fetchV2Data(`/${type}/${id}/links`, requestOptions),
  getForItems: async (ids, options = {}) => {
    const { includeCustomFields = false, ...requestOptions } = options;
    const customFields = includeCustomFields ? '&include_custom_fields=true' : '';
    const document = await fetchAPIV2(
      `/links/batch?ids=${ids.join(',')}&page_size=100${customFields}`,
      requestOptions
    );
    return Object.fromEntries((document?.data ?? []).map((group) => [group.item_id, group]));
  },
  getForPage: (pageId) => fetchV2Data(`/pages/${pageId}/links`),
  getFieldLinks: (itemId, fieldId) => fetchV2Data(`/items/${itemId}/fields/${fieldId}/links`),
  create: (data) =>
    fetchV2Data('/links', {
      method: 'POST',
      body: JSON.stringify(data),
    }),
  delete: (id) =>
    fetchV2Data(`/links/${id}`, {
      method: 'DELETE',
    }),
  search: (query, type = '', limit = 20, itemTypeIds = []) => {
    const params = new URLSearchParams();
    if (query) params.append('q', query);
    if (type) params.append('type', type);
    if (limit !== 20) params.append('limit', limit.toString());
    if (itemTypeIds.length > 0) params.append('item_type_ids', itemTypeIds.join(','));
    return fetchV2Data(`/links/search?${params.toString()}`);
  },
};
