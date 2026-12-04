-- migration: 20261219_action_trigger_mark_position

-- Per-(action, item, trigger) inactivity marks (WI-1132, WI-2595). The
-- inactivity sweeper records the item activity timestamp each trigger fired
-- for, so each trigger on an action re-fires only after the item sees new
-- activity and goes stale again. The trigger key is derived from the trigger's
-- type and config so it survives reordering and removal of other triggers.
-- Rows cascade away with their action or item.

CREATE TABLE IF NOT EXISTS action_trigger_marks (
    action_id BIGINT NOT NULL,
    item_id BIGINT NOT NULL,
    trigger_key TEXT NOT NULL DEFAULT '',
    last_activity_at TIMESTAMPTZ NOT NULL,
    marked_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (action_id, item_id, trigger_key),
    FOREIGN KEY (action_id) REFERENCES actions(id) ON DELETE CASCADE,
    FOREIGN KEY (item_id) REFERENCES items(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_action_trigger_marks_item ON action_trigger_marks(item_id);
