/** Merge an update while preserving separately hydrated labels. */
export function mergePageUpdate(currentPage, updatedPage, contentOverride) {
  return {
    ...updatedPage,
    labels: updatedPage?.labels ?? currentPage?.labels ?? [],
    ...(contentOverride === undefined ? {} : { content: contentOverride }),
  };
}

/**
 * Overview selection for the workspace pages landing surface. The overview
 * leads with the documents the user most recently touched, so the first
 * screen answers "where was I?". When no page carries a usable update
 * timestamp, the incoming order is kept — the sidebar already sorts pages
 * depth-first, so the first entries are the top-level documents.
 *
 * @typedef {object} OverviewPage
 * @property {number} id
 * @property {string} [title]
 * @property {string} [excerpt]
 * @property {string} [updated_at]
 * @property {{ icon?: string, color?: string }} [metadata]
 */

/**
 * @param {OverviewPage[]} pages
 * @param {number} [limit]
 * @returns {OverviewPage[]}
 */
export function selectOverviewPages(pages, limit = 8) {
  const list = (pages || []).filter((page) => page && page.id != null);
  const updatedAt = (page) => {
    if (!page.updated_at) return null;
    const time = new Date(page.updated_at).getTime();
    return Number.isNaN(time) ? null : time;
  };

  const dated = list.filter((page) => updatedAt(page) != null);
  if (dated.length === 0) return list.slice(0, limit);

  const undated = list.filter((page) => updatedAt(page) == null);
  dated.sort((a, b) => updatedAt(b) - updatedAt(a));
  return [...dated, ...undated].slice(0, limit);
}
