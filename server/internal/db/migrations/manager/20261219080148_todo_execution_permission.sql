-- Empty values retain the original grants_execute contract (prompt before writing).
ALTER TABLE todo_decisions
    ADD COLUMN execution_mode text NOT NULL DEFAULT '',
    ADD COLUMN execution_source text NOT NULL DEFAULT '',
    ADD COLUMN execution_role_id text NOT NULL DEFAULT '',
    ADD COLUMN execution_launcher text NOT NULL DEFAULT '',
    ADD COLUMN execution_host text NOT NULL DEFAULT '',
    ADD COLUMN execution_agent text NOT NULL DEFAULT '',
    ADD COLUMN execution_workspace text NOT NULL DEFAULT '';
