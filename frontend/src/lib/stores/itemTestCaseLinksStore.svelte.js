import { links } from '../api/configuration.js';
import { BACKGROUND_READ } from '../api/readScheduler.js';
import { BaseCacheStore } from './BaseCacheStore.svelte.js';

const TTL_MS = 10 * 60 * 1000;
const LINK_BATCH_CHUNK = 100;

class ItemTestCaseLinksStore extends BaseCacheStore {
  get(itemId) {
    if (!itemId) return null;
    const entry = this._cache.get(itemId);
    if (!entry) return null;
    if (Date.now() - entry.fetchedAt > TTL_MS) return null;
    return entry.testCases;
  }

  async loadForItems(itemIds) {
    if (!itemIds || itemIds.length === 0) return;

    const toFetch = itemIds.filter((id) => {
      if (this._pending.has(id)) return false;
      const entry = this._cache.get(id);
      if (entry && Date.now() - entry.fetchedAt <= TTL_MS) return false;
      return true;
    });

    if (toFetch.length === 0) {
      const pending = itemIds.map((id) => this._pending.get(id)).filter(Boolean);
      if (pending.length > 0) await Promise.all(pending);
      return;
    }

    const chunks = [];
    for (let i = 0; i < toFetch.length; i += LINK_BATCH_CHUNK) {
      chunks.push(toFetch.slice(i, i + LINK_BATCH_CHUNK));
    }
    await Promise.all(chunks.map((chunk) => this._fetchChunk(chunk)));
  }

  /** @private */
  _fetchChunk(chunk) {
    const generation = this._generation;
    const scopedWorkspaceId = this.workspaceId;
    const promise = (async () => {
      try {
        const groups = await links.getForItems(chunk, BACKGROUND_READ);
        if (generation !== this._generation || scopedWorkspaceId !== this.workspaceId) return;
        const now = Date.now();
        for (const itemId of chunk) {
          const group = groups[itemId] || {};
          this._cache.set(itemId, {
            testCases: this._extractTestCases(itemId, group.outgoing, group.incoming),
            fetchedAt: now,
          });
        }
      } catch (err) {
        console.error('ItemTestCaseLinksStore: failed to fetch links for items', chunk, err);
        if (generation !== this._generation || scopedWorkspaceId !== this.workspaceId) return;
        const now = Date.now();
        for (const itemId of chunk) this._cache.set(itemId, { testCases: [], fetchedAt: now });
      } finally {
        for (const itemId of chunk) {
          if (this._pending.get(itemId) === promise) this._pending.delete(itemId);
        }
      }
    })();

    for (const itemId of chunk) this._pending.set(itemId, promise);
    return promise;
  }

  /** @private */
  _extractTestCases(itemId, outgoing, incoming) {
    const allLinks = [...(outgoing || []), ...(incoming || [])];
    return allLinks
      .filter((link) => link.link_type_id === 1)
      .map((link) => {
        const isSource = link.source_type === 'item' && link.source_id === itemId;
        const testCaseData = isSource
          ? {
              id: link.target_id,
              title: link.target_title,
              type: link.target_type,
              workspaceId: link.target_workspace_id,
            }
          : {
              id: link.source_id,
              title: link.source_title,
              type: link.source_type,
              workspaceId: link.source_workspace_id,
            };
        return testCaseData.type === 'test_case' ? testCaseData : null;
      })
      .filter((tc) => tc !== null);
  }
}

export const itemTestCaseLinksStore = new ItemTestCaseLinksStore();
