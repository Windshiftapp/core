function combineQL(baseQL, partitionQL) {
  return baseQL ? `(${baseQL}) AND (${partitionQL})` : partitionQL;
}

export function normalizeBacklogIterationIds(iterationIds) {
  return [
    ...new Set((iterationIds || []).map(Number).filter((id) => Number.isInteger(id) && id > 0)),
  ].sort((left, right) => left - right);
}

/**
 * Split the backlog into disjoint server-side projections. Visible iteration
 * items are loaded completely; everything else remains in the paginated
 * Backlog section.
 */
export function buildBacklogPartitionQueries(baseQL, iterationIds) {
  const ids = normalizeBacklogIterationIds(iterationIds);
  if (ids.length === 0) {
    return { iterationQL: null, remainderQL: baseQL || undefined };
  }

  const idList = ids.join(', ');
  return {
    iterationQL: combineQL(baseQL, `iterationId IN (${idList})`),
    remainderQL: combineQL(baseQL, `iterationId IS NULL OR iterationId NOT IN (${idList})`),
  };
}
