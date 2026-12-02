// User custom fields persist either bare user ids or `{ id, name }` objects.
// Card and list renderers resolve both shapes against the workspace user
// snapshot, falling back to the stored name when the account is not in it.

function isBlank(value) {
  return value === null || value === undefined || value === '';
}

export function customFieldUserEntries(value) {
  if (isBlank(value)) return [];
  const rawEntries = Array.isArray(value) ? value : [value];
  const entries = [];
  for (const entry of rawEntries) {
    if (isBlank(entry)) continue;
    if (typeof entry === 'object') {
      const id = Number(entry.id ?? entry.user_id);
      const name = typeof entry.name === 'string' ? entry.name.trim() : '';
      if (Number.isFinite(id)) entries.push({ id, name });
      else if (name) entries.push({ id: null, name });
      continue;
    }
    const id = Number(entry);
    if (Number.isFinite(id)) entries.push({ id, name: '' });
  }
  return entries;
}

export function customFieldUserName(user) {
  if (!user) return '';
  const fullName = [user.first_name, user.last_name].filter(Boolean).join(' ').trim();
  return fullName || user.username || user.name || '';
}

export function resolveCustomFieldUsers(value, users = []) {
  return customFieldUserEntries(value)
    .map((entry) => {
      const user = entry.id != null ? users.find((candidate) => candidate.id === entry.id) : null;
      if (user) return user;
      // Keep the stored name when the workspace catalog lacks the account.
      if (entry.name) return { id: entry.id, name: entry.name };
      return entry.id != null ? { id: entry.id } : null;
    })
    .filter(Boolean);
}
