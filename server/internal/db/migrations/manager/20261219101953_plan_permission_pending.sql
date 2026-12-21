-- Pending reads must not walk or detoast every historical start to find
-- the few batches with tasks that are still waiting for an owner decision.
CREATE INDEX IF NOT EXISTS task_plans_pending_permission ON task_plans (created_at, id)
WHERE state = 'open' OR (state = 'started' AND tasks @> '[{"permission_deferred":true}]'::jsonb);
