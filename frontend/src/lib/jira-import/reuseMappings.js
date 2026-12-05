function normalize(value) {
  return value.trim().toLowerCase();
}

export function customFieldTypesCompatible(targetType, sourceType) {
  const canonical = (type) => (type === 'checkbox' ? 'boolean' : type);
  const target = canonical(targetType);
  const source = canonical(sourceType);
  if (target === source) return true;
  const textish = (type) => ['text', 'textarea', 'richtext'].includes(type);
  return textish(target) && textish(source);
}

const statusCategories = new Map([
  ['new', 1],
  ['indeterminate', 2],
  ['done', 3],
]);

function workspaceCandidates(mapping, targets) {
  const keyMatch = targets.find((target) => normalize(target.key) === normalize(mapping.jiraKey));
  const byName = targets.filter((target) => normalize(target.name) === normalize(mapping.jiraName));
  const keyConflict = keyMatch && !byName.includes(keyMatch);
  return {
    matches: keyMatch && !keyConflict ? [keyMatch] : byName,
    needsReview: keyConflict || (mapping.workspaceKeyCollisionFound && !keyMatch),
  };
}

function savedChoice(ids, choices, targets, requireAll = false) {
  const saved = ids.filter((id) => Object.hasOwn(choices, id)).map((id) => choices[id]);
  if (!saved.length) return null;
  if (requireAll && saved.length !== ids.length) return { needsReview: true };
  const first = saved[0];
  if (
    saved.some((choice) => choice.skip !== first.skip || choice.windshift_id !== first.windshift_id)
  ) {
    return { needsReview: true };
  }
  if (first.skip) return { skip: true };
  if (targets.some((target) => target.id === first.windshift_id)) return { id: first.windshift_id };
  return { needsReview: true };
}

function propose(mapping, targets, options) {
  const { ids, history, previous, infer, compatible, matches } = options;
  const eligible = targets.filter((target) => compatible(mapping, target));
  const jiraIDs = ids(mapping);
  if (previous) {
    const restored = savedChoice(jiraIDs, previous, eligible, true);
    if (restored) return restored;
    if (!infer) return { needsReview: true };
  }

  const known = savedChoice(jiraIDs, history, eligible, mapping.mixedSourceTypes);
  if (known) return known;
  const candidates = matches(mapping, eligible, targets);
  if (candidates.needsReview || candidates.matches.length > 1) return { needsReview: true };
  if (candidates.matches.length === 1) return { id: candidates.matches[0].id, inferred: true };
  return { needsReview: Boolean(previous) };
}

function applyGroup(rows, targets, options) {
  const proposed = rows.map((row) =>
    row.edited ? { id: row.windshiftId } : propose(row, targets, options)
  );
  const targetUses = new Map();
  for (const { id } of proposed) {
    if (id != null) targetUses.set(id, (targetUses.get(id) || 0) + 1);
  }

  let applied = 0;
  for (const [index, row] of rows.entries()) {
    if (row.edited) continue;
    const { id, skip, inferred, needsReview } = proposed[index];
    const conflicts = (options.exclusive || inferred) && targetUses.get(id) > 1;
    row.needsReview = Boolean(needsReview || conflicts);
    const mapped = id != null && !row.needsReview;
    row.windshiftId = mapped ? id : null;
    if (options.field) row.action = skip ? 'skip' : mapped ? 'map' : 'create';
    else row.createNew = !mapped;
    if (mapped || skip) applied++;
  }
  return applied;
}

/** @param {(mapping: any, target: any) => boolean} [matchesType] */
function sameName(matchesType) {
  return (mapping, eligible, targets) => {
    const isSameName = (target) => normalize(target.name) === normalize(mapping.jiraName);
    const matches = eligible.filter(
      (target) => isSameName(target) && (!matchesType || matchesType(mapping, target))
    );
    return { matches, needsReview: matches.length === 0 && targets.some(isSameName) };
  };
}

// Restore the selected job first. Only the explicit auto-map action may fill
// the remaining rows from other jobs or from unique compatible name matches.
export function applyMappingSuggestions(mappings, targets, history, previous, infer) {
  const apply = (kind, rows, available, options) =>
    applyGroup(rows, available ?? [], {
      history: history?.[kind] ?? {},
      previous: previous ? (previous[kind] ?? {}) : null,
      infer,
      ids: (mapping) => mapping.jiraIds,
      compatible: () => true,
      ...options,
    });

  return (
    apply('workspace', mappings.workspaces, targets.workspaces, {
      ids: (mapping) => [mapping.jiraKey.trim().toUpperCase()],
      matches: workspaceCandidates,
      exclusive: true,
    }) +
    apply('item_type', mappings.issueTypes, targets.item_types, {
      matches: sameName(
        (mapping, target) =>
          !mapping.mixedSourceTypes && mapping.hierarchyLevel === target.hierarchy_level
      ),
    }) +
    apply('status', mappings.statuses, targets.statuses, {
      matches: sameName(
        (mapping, target) =>
          !mapping.mixedSourceTypes &&
          statusCategories.get(mapping.categoryKey) === target.category_id
      ),
    }) +
    apply(
      'custom_field',
      mappings.customFields.filter((mapping) => mapping.canMap),
      targets.custom_fields,
      {
        ids: (mapping) => [mapping.jiraId],
        // Native Assets mappings depend on the operator's schema selection.
        compatible: (mapping, target) =>
          mapping.windshiftType !== 'asset' &&
          customFieldTypesCompatible(target.field_type, mapping.windshiftType),
        matches: sameName(),
        field: true,
      }
    )
  );
}
