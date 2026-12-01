import { links, linkTypes } from '../../api/configuration.js';

export function createPageLinksState() {
  let pageLinks = $state(/** @type {any[]} */ ([]));
  let loading = $state(false);
  let activePageId = null;
  let requestSeq = 0;

  let linkTypesCache = $state(/** @type {any[]} */ ([]));
  let pageLinkTypeId = $derived(linkTypesCache.find((lt) => lt?.name === 'Page')?.id ?? null);

  async function loadFor(pageId) {
    activePageId = pageId;
    const seq = ++requestSeq;
    loading = true;
    try {
      const resp = await links.getForPage(pageId);
      if (seq !== requestSeq || activePageId !== pageId) return;
      const outgoing = Array.isArray(resp?.outgoing) ? resp.outgoing : [];
      const incoming = Array.isArray(resp?.incoming) ? resp.incoming : [];
      const seen = new Set();
      const merged = [];
      for (const link of [...incoming, ...outgoing]) {
        if (link && link.id != null && !seen.has(link.id)) {
          seen.add(link.id);
          merged.push(link);
        }
      }
      pageLinks = merged;
    } catch (err) {
      if (seq !== requestSeq || activePageId !== pageId) return;
      console.error('failed to load page links', err);
      pageLinks = [];
    } finally {
      if (seq === requestSeq) loading = false;
    }
  }

  async function ensureLinkTypesLoaded() {
    if (linkTypesCache.length > 0) return;
    try {
      const resp = await linkTypes.getAll();
      linkTypesCache = Array.isArray(resp) ? resp : (resp?.data ?? []);
    } catch (err) {
      console.error('failed to load link types', err);
    }
  }

  function handleCreated(link) {
    if (link && !pageLinks.some((l) => l.id === link.id)) {
      pageLinks = [link, ...pageLinks];
    }
    if (activePageId != null) {
      loadFor(activePageId);
    }
  }

  function handleRemoved(linkId) {
    pageLinks = pageLinks.filter((l) => l.id !== linkId);
  }

  function clear() {
    requestSeq++;
    activePageId = null;
    pageLinks = [];
    loading = false;
  }

  return {
    get pageLinks() {
      return pageLinks;
    },
    get loading() {
      return loading;
    },
    get pageLinkTypeId() {
      return pageLinkTypeId;
    },
    loadFor,
    ensureLinkTypesLoaded,
    handleCreated,
    handleRemoved,
    clear,
  };
}
