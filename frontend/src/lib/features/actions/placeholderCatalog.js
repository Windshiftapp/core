/**
 * Placeholder catalog for action templates.
 *
 * Single source of truth for the in-app reference modal and the website
 * placeholder page, which the website repo generates with
 * scripts/generate-placeholder-reference.mjs. Add or reorder placeholders
 * here and both surfaces follow.
 *
 * `key` is the category key and `descKey` the item key under
 * `actions.placeholders` in the locale files (see locales/en/actions.js).
 */
export const PLACEHOLDER_CATEGORIES = [
  {
    key: 'item',
    items: [
      { placeholder: '{{item.title}}', descKey: 'item.title' },
      { placeholder: '{{item.id}}', descKey: 'item.id' },
      { placeholder: '{{item.status_id}}', descKey: 'item.statusId' },
      { placeholder: '{{item.assignee_id}}', descKey: 'item.assigneeId' },
      { placeholder: '{{item.*}}', descKey: 'item.any' },
    ],
  },
  {
    key: 'user',
    items: [
      { placeholder: '{{user.name}}', descKey: 'user.name' },
      { placeholder: '{{user.email}}', descKey: 'user.email' },
      { placeholder: '{{user.id}}', descKey: 'user.id' },
    ],
  },
  {
    key: 'old',
    items: [
      { placeholder: '{{old.status_id}}', descKey: 'old.description' },
      { placeholder: '{{old.*}}', descKey: 'old.example' },
    ],
  },
  {
    key: 'trigger',
    items: [
      { placeholder: '{{trigger.item_id}}', descKey: 'trigger.itemId' },
      { placeholder: '{{trigger.workspace_id}}', descKey: 'trigger.workspaceId' },
      { placeholder: '{{trigger.actor_user_id}}', descKey: 'trigger.actorUserId' },
      { placeholder: '{{trigger.new_<field>}}', descKey: 'trigger.newField' },
      { placeholder: '{{trigger.<field>}}', descKey: 'trigger.fieldFallback' },
      { placeholder: '{{trigger.old_<field>}}', descKey: 'trigger.oldField' },
    ],
  },
  {
    key: 'dates',
    items: [
      { placeholder: '{{today}}', descKey: 'dates.today' },
      { placeholder: '{{now}}', descKey: 'dates.now' },
      { placeholder: '{{old.due_date+2d}}', descKey: 'dates.offset' },
      { placeholder: '{{item.due_date-1w}}', descKey: 'dates.units' },
    ],
  },
  {
    key: 'parent',
    items: [
      { placeholder: '{{parent.open_child_count}}', descKey: 'parent.openChildCount' },
      { placeholder: '{{parent.*}}', descKey: 'parent.any' },
    ],
  },
];
