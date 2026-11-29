import { objectDisplayName } from '../utils/systemLabels.js';

// Human-readable "From" side of a workflow transition. Both initial
// transitions (from_status_id IS NULL) and from_all_statuses rows have no
// from_status_name, so the from_all_statuses flag is what tells them apart.
export function transitionFromLabel(transition) {
  if (!transition) return '';
  if (transition.from_all_statuses) return 'Any status';
  if (!transition.from_status_name) return 'Initial';
  return objectDisplayName(
    { id: transition.from_status_id, name: transition.from_status_name },
    'status'
  );
}

// Display name of a transition's target status (locale label or an admin's rename).
export function transitionToLabel(transition) {
  if (!transition?.to_status_name) return '';
  return objectDisplayName(
    { id: transition.to_status_id, name: transition.to_status_name },
    'status'
  );
}
