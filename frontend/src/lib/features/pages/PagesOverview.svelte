<script>
  import Book from '@tabler/icons-svelte-runes/icons/book';
  import FileText from '@tabler/icons-svelte-runes/icons/file-text';
  import { pages as pagesApi } from '../../api/pages.js';
  import Card from '../../components/Card.svelte';
  import EmptyState from '../../components/EmptyState.svelte';
  import Spinner from '../../components/Spinner.svelte';
  import { formatRelativeCompact } from '../../utils/dateFormatter.js';
  import { workspaceIconMap } from '../../utils/icons.js';
  import { t } from '../../stores/i18n.svelte.js';
  import { pagesTreeRefresh } from './pagesTreeRefresh.svelte.js';
  import { selectOverviewPages } from './pageState.js';

  let { workspaceId } = $props();

  const OVERVIEW_LIMIT = 8;

  let allPages = $state([]);
  let loading = $state(true);
  let error = $state('');
  let loadSeq = 0;

  let items = $derived(selectOverviewPages(allPages, OVERVIEW_LIMIT));

  $effect(() => {
    pagesTreeRefresh.tick;
    const targetWorkspaceId = workspaceId;
    void load(targetWorkspaceId);
  });

  async function load(targetWorkspaceId) {
    const seq = ++loadSeq;
    loading = true;
    error = '';
    try {
      const result = await pagesApi.getAll(targetWorkspaceId);
      if (seq !== loadSeq) return;
      allPages = Array.isArray(result) ? result : [];
    } catch (err) {
      if (seq !== loadSeq) return;
      allPages = [];
      error = err?.message || t('pages.overviewError');
    } finally {
      if (seq === loadSeq) loading = false;
    }
  }
</script>

<div
  class="mx-auto flex w-full max-w-[1280px] flex-col gap-6 px-(--page-gutter) py-8"
  data-testid="pages-overview"
>
  <header>
    <h1 class="m-0 text-xl font-semibold text-ds-text">{t('pages.overviewHeading')}</h1>
    <p class="mt-1 mb-0 text-[0.875rem] text-ds-text-subtle">
      {t('pages.overviewDescription')}
    </p>
  </header>

  {#if loading}
    <div class="flex justify-center py-12" data-testid="pages-overview-loading">
      <Spinner />
    </div>
  {:else if error}
    <div
      class="rounded-sm bg-ds-status-danger-bg px-4 py-3 text-[0.875rem] text-ds-text-danger"
      role="alert"
      data-testid="pages-overview-error"
    >
      {error}
    </div>
  {:else if items.length === 0}
    <EmptyState
      icon={Book}
      title={t('pages.overviewEmptyTitle')}
      description={t('pages.overviewEmptyDescription')}
    />
  {:else}
    <ul class="m-0 grid list-none grid-cols-1 gap-4 p-0 sm:grid-cols-2 xl:grid-cols-4">
      {#each items as page (page.id)}
        {@const PageIcon = page.metadata?.icon ? workspaceIconMap[page.metadata.icon] : null}
        <li class="min-w-0">
          <Card
            href={`/workspaces/${workspaceId}/pages/${page.id}`}
            hoverable
            padding="default"
            rounded="lg"
            class="h-full"
            dataTestid={`pages-overview-card-${page.id}`}
          >
            <div class="flex h-full min-w-0 flex-col gap-2">
              {#if PageIcon}
                <PageIcon
                  size={20}
                  class="text-[var(--page-icon-color)]"
                  style="--page-icon-color: {page.metadata?.color || 'var(--ds-text-subtle)'};"
                  aria-hidden="true"
                />
              {:else}
                <FileText size={20} class="text-ds-text-subtle" aria-hidden="true" />
              {/if}
              <h2 class="m-0 line-clamp-2 text-[1.0625rem] font-semibold text-ds-text">
                {page.title || t('pages.untitled')}
              </h2>
              {#if page.updated_at}
                <p class="m-0 text-xs text-ds-text-subtle">
                  {t('pages.overviewUpdated', { time: formatRelativeCompact(page.updated_at) })}
                </p>
              {/if}
              {#if page.excerpt}
                <p class="m-0 line-clamp-6 text-[0.875rem] leading-relaxed text-ds-text-subtle">
                  {page.excerpt}
                </p>
              {/if}
            </div>
          </Card>
        </li>
      {/each}
    </ul>
  {/if}
</div>
