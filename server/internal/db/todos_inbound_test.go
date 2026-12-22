package db

import (
	"slices"
	"strings"
	"testing"
)

// TodoInventoryReader gives the external classification tests the same isolated
// Manager schema. Only the fixture connection can write.
func TodoInventoryReader(t *testing.T, fixture string) *DB {
	t.Helper()
	reader, err := AttachReadOnly(t.Context(), TodoInventoryDatabase(t, fixture), ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	return reader
}

// TodoInventoryDatabase also permits reconnecting a storage writer after a registry restart.
func TodoInventoryDatabase(t *testing.T, fixture string) string {
	t.Helper()
	ctx := t.Context()
	url := migratedDatabase(t, ManagerSet)
	if fixture != "" {
		d, err := Attach(ctx, url, ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		_, err = d.pool.Exec(ctx, fixture)
		d.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	return url
}

func TestTodosInboundCatalog(t *testing.T) {
	reader := TodoInventoryReader(t, "")
	var facts []string
	if err := reader.QueryRow(t.Context(), todosInboundCatalog).Scan(&facts); err != nil {
		t.Fatal(err)
	}
	want := strings.Split(strings.TrimSpace(todosInboundFacts), "\n")
	for i, fact := range facts {
		facts[i] = strings.Join(strings.Fields(fact), " ")
		if !slices.Contains(want, facts[i]) {
			t.Errorf("unclassified to-do dependency: %s", facts[i])
		}
	}
	for _, line := range want {
		if !slices.Contains(facts, line) {
			t.Errorf("missing to-do dependency: %s", line)
		}
	}
}

// Follow referencing tables recursively, including receipts behind appointments.
// Also inspect outbound constraints of those tables and the source claims that
// deliberately have no FK. PostgreSQL implements each FK with four internal
// triggers. Check their status without depending on generated trigger names.
const todosInboundCatalog = `SELECT ARRAY(
WITH RECURSIVE related(oid) AS (
    SELECT oid FROM pg_class WHERE relnamespace = current_schema()::regnamespace
        AND relkind IN ('r','p') AND (relname IN ('todos','todo_source_keys') OR starts_with(relname, 'pt_'))
    UNION
    SELECT conrelid FROM pg_constraint JOIN related ON confrelid = related.oid WHERE contype = 'f'
), edges AS (
    SELECT * FROM pg_constraint WHERE contype = 'f'
        AND (confrelid IN (SELECT oid FROM related) OR conrelid IN (SELECT oid FROM related))
)
SELECT conrelid::regclass || '.' || conname || ' ' || pg_get_constraintdef(oid) FROM edges
UNION ALL
SELECT 'inactive FK triggers ' || e.conrelid::regclass || '.' || e.conname
FROM edges e LEFT JOIN pg_trigger t ON t.tgconstraint = e.oid
GROUP BY e.oid, e.conrelid, e.conname
HAVING count(*) FILTER (WHERE t.tgisinternal AND t.tgenabled = 'O') <> 4
UNION ALL
SELECT tgenabled::text || ' ' || pg_get_triggerdef(oid) FROM pg_trigger
WHERE NOT tgisinternal AND (tgrelid IN (SELECT oid FROM related) OR tgconstrrelid IN (SELECT oid FROM related))
UNION ALL
SELECT pg_get_indexdef(indexrelid)
FROM pg_index WHERE indisvalid AND indisready AND indrelid IN (SELECT oid FROM related)
    AND (indisunique OR indexrelid = to_regclass('todo_decisions_card_lookup'))
UNION ALL
SELECT 'reference ' || c.relname || '.' || a.attname FROM pg_class c JOIN pg_attribute a ON a.attrelid = c.oid
WHERE c.relnamespace = current_schema()::regnamespace AND c.relkind IN ('r','p')
    AND (a.attname ~ '(^|_)todo_id$' OR a.attname = 'task_id' OR
        (c.relname = 'todos' AND a.attname IN ('after_ids','part_of','merged_into','split_from','covered_by','source')) OR
        (c.relname, a.attname) IN (('task_links','external_ref'), ('task_brief_todos','continues'),
            ('todo_blockers','target_ref'), ('task_plans','tasks')))
    AND NOT EXISTS (SELECT FROM edges WHERE conrelid = c.oid AND a.attnum = ANY(conkey))
UNION ALL
SELECT 'todo_imports.source ' || pg_get_constraintdef(oid) FROM pg_constraint
WHERE conrelid = 'todo_imports'::regclass AND conname = 'todo_imports_source_known'
UNION ALL
SELECT 'assistant_external_bindings.todo_target ' || pg_get_expr(adbin, adrelid)
FROM pg_attrdef JOIN pg_attribute ON attrelid = adrelid AND attnum = adnum
WHERE adrelid = 'assistant_external_bindings'::regclass AND attname = 'todo_target' AND attgenerated = 's'
UNION ALL
SELECT 'table ' || oid::regclass FROM related WHERE starts_with(oid::regclass::text, 'pt_')
)`

// PostgreSQL 16, after all Manager migrations. An omitted ON DELETE means NO ACTION.
const todosInboundFacts = `
CREATE UNIQUE INDEX appointment_call_receipts_call_id_key ON public.appointment_call_receipts USING btree (call_id)
CREATE UNIQUE INDEX appointment_call_receipts_pkey ON public.appointment_call_receipts USING btree (binding, due_at, approval_id)
CREATE UNIQUE INDEX appointment_call_receipts_receipt_key ON public.appointment_call_receipts USING btree (receipt)
CREATE UNIQUE INDEX assistant_external_binding_unique ON public.assistant_external_bindings USING btree (external_ref, target_kind, target_id)
CREATE UNIQUE INDEX assistant_external_bindings_pkey ON public.assistant_external_bindings USING btree (id)
CREATE UNIQUE INDEX decision_images_ask_position ON public.decision_images USING btree (todo_id, ask_key, "position") WHERE (ask_key <> ''::text)
CREATE UNIQUE INDEX decision_images_pkey ON public.decision_images USING btree (todo_id, evidence_id)
CREATE UNIQUE INDEX park_watches_pkey ON public.park_watches USING btree (todo_id, park_at)
CREATE UNIQUE INDEX pt_handoff_receipts_pkey ON public.pt_handoff_receipts USING btree (todo_id, op)
CREATE UNIQUE INDEX pt_items_pkey ON public.pt_items USING btree (todo_id)
CREATE UNIQUE INDEX task_brief_todos_pkey ON public.task_brief_todos USING btree (todo_id)
CREATE UNIQUE INDEX task_estimate_rounds_pkey ON public.task_estimate_rounds USING btree (round_id)
CREATE UNIQUE INDEX task_links_pkey ON public.task_links USING btree (id)
CREATE UNIQUE INDEX task_links_task_id_kind_external_ref_key ON public.task_links USING btree (task_id, kind, external_ref)
CREATE UNIQUE INDEX task_workspace_heads_pkey ON public.task_workspace_heads USING btree (todo_id)
CREATE UNIQUE INDEX task_workspace_operations_pkey ON public.task_workspace_operations USING btree (operation_id)
CREATE UNIQUE INDEX todo_agents_active ON public.todo_agents USING btree (machine_id, session_id) WHERE (released_at IS NULL)
CREATE UNIQUE INDEX todo_agents_pkey ON public.todo_agents USING btree (todo_id, machine_id, session_id)
CREATE UNIQUE INDEX todo_appointments_approval_id_key ON public.todo_appointments USING btree (approval_id)
CREATE UNIQUE INDEX todo_appointments_binding_key ON public.todo_appointments USING btree (binding)
CREATE UNIQUE INDEX todo_appointments_pkey ON public.todo_appointments USING btree (installation, installed_at, external_ref)
CREATE UNIQUE INDEX todo_appointments_todo_id_key ON public.todo_appointments USING btree (todo_id)
CREATE UNIQUE INDEX todo_blockers_live_logical_target_idx ON public.todo_blockers USING btree (todo_id, ( CASE WHEN (kind = ANY (ARRAY['external_pr'::text, 'pr_merged'::text])) THEN 'pr_merged'::text ELSE kind END), ( CASE WHEN (kind = ANY (ARRAY['external_pr'::text, 'pr_merged'::text])) THEN lower(rtrim(target_ref, '/'::text)) ELSE target_ref END)) WHERE (state <> 'cancelled'::text)
CREATE UNIQUE INDEX todo_blockers_live_target_idx ON public.todo_blockers USING btree (todo_id, kind, ( CASE WHEN (kind = 'pr_merged'::text) THEN lower(rtrim(target_ref, '/'::text)) ELSE target_ref END)) WHERE (state <> 'cancelled'::text)
CREATE UNIQUE INDEX todo_blockers_pkey ON public.todo_blockers USING btree (id)
CREATE UNIQUE INDEX todo_category_assignments_pkey ON public.todo_category_assignments USING btree (todo_id)
CREATE UNIQUE INDEX todo_conditions_pkey ON public.todo_conditions USING btree (todo_id)
CREATE UNIQUE INDEX todo_context_handoffs_op_idx ON public.todo_context_handoffs USING btree (todo_id, operation_id)
CREATE UNIQUE INDEX todo_context_handoffs_pkey ON public.todo_context_handoffs USING btree (id)
CREATE INDEX todo_decisions_card_lookup ON public.todo_decisions USING btree (todo_id, source_message, md5(question)) WHERE (source_message <> ''::text)
CREATE UNIQUE INDEX todo_decisions_pkey ON public.todo_decisions USING btree (id)
CREATE UNIQUE INDEX todo_decisions_todo_ask_id ON public.todo_decisions USING btree (todo_id, ask_id) WHERE (ask_id <> ''::text)
CREATE UNIQUE INDEX todo_freshness_signals_todo_id_source_kind_source_ref_key ON public.todo_freshness_signals USING btree (todo_id, source_kind, source_ref)
CREATE UNIQUE INDEX todo_images_pkey ON public.todo_images USING btree (todo_id, id)
CREATE UNIQUE INDEX todo_images_todo_id_position_key ON public.todo_images USING btree (todo_id, "position")
CREATE UNIQUE INDEX todo_imports_pkey ON public.todo_imports USING btree (source, external_id)
CREATE UNIQUE INDEX todo_imports_todo ON public.todo_imports USING btree (todo_id) WHERE (todo_id IS NOT NULL)
CREATE UNIQUE INDEX todo_pr_followups_pkey ON public.todo_pr_followups USING btree (followup_id)
CREATE UNIQUE INDEX todo_pr_followups_todo_id_pr_url_key ON public.todo_pr_followups USING btree (todo_id, pr_url)
CREATE UNIQUE INDEX todo_reconcile_proposals_pkey ON public.todo_reconcile_proposals USING btree (id)
CREATE UNIQUE INDEX todo_reconcile_proposals_todo_id_evidence_fingerprint_key ON public.todo_reconcile_proposals USING btree (todo_id, evidence_fingerprint)
CREATE UNIQUE INDEX todo_recovery_session_state_pkey ON public.todo_recovery_session_state USING btree (todo_id, machine_id, session_id)
CREATE UNIQUE INDEX todo_recovery_state_pkey ON public.todo_recovery_state USING btree (todo_id)
CREATE UNIQUE INDEX todo_reports_pkey ON public.todo_reports USING btree (todo_id, id)
CREATE UNIQUE INDEX todo_repository_link_receipts_pkey ON public.todo_repository_link_receipts USING btree (todo_id)
CREATE UNIQUE INDEX todo_repository_sets_pkey ON public.todo_repository_sets USING btree (todo_id)
CREATE UNIQUE INDEX todo_source_keys_pkey ON public.todo_source_keys USING btree (scope, source, source_key)
CREATE UNIQUE INDEX todo_spaces_pkey ON public.todo_spaces USING btree (todo_id, machine_id, space)
CREATE UNIQUE INDEX todo_spaces_unique_space ON public.todo_spaces USING btree (machine_id, space)
CREATE UNIQUE INDEX todo_supervision_pkey ON public.todo_supervision USING btree (todo_id)
CREATE UNIQUE INDEX todo_visuals_pkey ON public.todo_visuals USING btree (todo_id)
CREATE UNIQUE INDEX todo_workspace_rules_pkey ON public.todo_workspace_rules USING btree (todo_id)
CREATE UNIQUE INDEX matter_contracts_pkey ON public.matter_contracts USING btree (todo_id)
CREATE UNIQUE INDEX matter_handoffs_pkey ON public.matter_handoffs USING btree (todo_id)
CREATE UNIQUE INDEX todos_external_run_identity ON public.todos USING btree (((external_run ->> 'source'::text)), ((external_run ->> 'run_id'::text))) WHERE (external_run IS NOT NULL)
CREATE UNIQUE INDEX todos_pkey ON public.todos USING btree (id)
CREATE UNIQUE INDEX todos_thread ON public.todos USING btree (((thread ->> 'channel'::text)), ((thread ->> 'chat_id'::text)), ((thread ->> 'thread_id'::text))) WHERE (thread IS NOT NULL)
CREATE UNIQUE INDEX workspace_naming_plans_pkey ON public.workspace_naming_plans USING btree (operation_id)
O CREATE TRIGGER todo_blockers_legacy_pr_insert BEFORE INSERT ON public.todo_blockers FOR EACH ROW EXECUTE FUNCTION todo_blockers_legacy_pr_insert()
O CREATE TRIGGER todo_blockers_legacy_reactivation BEFORE UPDATE OF state ON public.todo_blockers FOR EACH ROW WHEN ((new.state = 'active'::text)) EXECUTE FUNCTION todo_blockers_legacy_reactivation()
O CREATE TRIGGER todo_recovery_intent_session BEFORE UPDATE OF machine_id, session_id ON public.todo_recovery_state FOR EACH ROW WHEN (((old.machine_id IS DISTINCT FROM new.machine_id) OR (old.session_id IS DISTINCT FROM new.session_id))) EXECUTE FUNCTION clear_moved_todo_recovery_intent()
O CREATE TRIGGER todo_visual_invalidate_legacy_write BEFORE UPDATE ON public.todo_visuals FOR EACH ROW EXECUTE FUNCTION todo_visual_invalidate_legacy_write()
appointment_call_receipts.appointment_call_receipts_binding_fkey FOREIGN KEY (binding) REFERENCES todo_appointments(binding) ON DELETE CASCADE
appointment_call_receipts.appointment_call_receipts_call_id_fkey FOREIGN KEY (call_id) REFERENCES urgent_calls(id)
assistant_external_bindings.assistant_external_binding_todo FOREIGN KEY (todo_target) REFERENCES todos(id) ON DELETE CASCADE
assistant_external_bindings.assistant_external_binding_watch FOREIGN KEY (watch_target) REFERENCES assistant_external_watches(id) ON DELETE CASCADE
decision_images.decision_images_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
matter_contracts.matter_contracts_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
matter_handoffs.matter_handoffs_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
park_watches.park_watches_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
pt_handoff_receipts.pt_handoff_receipts_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
pt_items.pt_items_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
assistant_external_bindings.todo_target CASE WHEN (target_kind = 'todo'::text) THEN target_id ELSE NULL::text END
todo_imports.source CHECK ((source = 'reminders'::text))
reference agent_placements.task_id
reference assistant_conversation_topics.todo_id
reference assistant_custody.todo_id
reference checkpoint_forks.parent_todo_id
reference dispatch_wait_records.todo_id
reference dispatch_wait_wake_outbox.todo_id
reference interactions.todo_id
reference model_routing.todo_id
reference supervised_jobs.todo_id
reference supervision_triage.todo_id
reference task_brief_todos.continues
reference task_links.external_ref
reference task_plans.tasks
reference task_workspace_tasks.task_id
reference task_workspace_utterances.task_id
reference todo_appointments.projected_todo_id
reference todo_blockers.target_ref
reference todo_role_pipelines.todo_id
reference todo_source_keys.todo_id
reference todos.after_ids
reference todos.covered_by
reference todos.merged_into
reference todos.part_of
reference todos.source
reference todos.split_from
reference workflow_budgets.root_todo_id
table pt_handoff_receipts
table pt_items
task_brief_todos.task_brief_todos_brief_id_fkey FOREIGN KEY (brief_id) REFERENCES task_briefs(id) ON DELETE CASCADE
task_brief_todos.task_brief_todos_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
task_estimate_rounds.task_estimate_rounds_brief_id_fkey FOREIGN KEY (brief_id) REFERENCES task_briefs(id) ON DELETE CASCADE
task_estimate_rounds.task_estimate_rounds_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
task_links.task_links_task_id_fkey FOREIGN KEY (task_id) REFERENCES todos(id) ON DELETE CASCADE
task_workspace_heads.task_workspace_heads_operation_id_fkey FOREIGN KEY (operation_id) REFERENCES task_workspace_operations(operation_id)
task_workspace_heads.task_workspace_heads_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
task_workspace_operations.task_workspace_operations_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_agents.todo_agents_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_appointments.todo_appointments_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE SET NULL
todo_blockers.todo_blockers_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_category_assignments.todo_category_assignments_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_conditions.todo_conditions_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_context_handoffs.todo_context_handoffs_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_decisions.todo_decisions_supersedes_id_fkey FOREIGN KEY (supersedes_id) REFERENCES todo_decisions(id) ON DELETE SET NULL
todo_decisions.todo_decisions_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_freshness_signals.todo_freshness_signals_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_images.todo_images_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_imports.todo_imports_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE SET NULL
todo_pr_followups.todo_pr_followups_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_reconcile_proposals.todo_reconcile_proposals_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_recovery_session_state.todo_recovery_session_state_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_recovery_state.todo_recovery_state_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_reports.todo_reports_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_repository_link_receipts.todo_repository_link_receipts_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_repository_sets.todo_repository_sets_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_spaces.todo_spaces_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_supervision.todo_supervision_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_visuals.todo_visuals_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
todo_workspace_rules.todo_workspace_rules_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
workspace_naming_plans.workspace_naming_plans_todo_id_fkey FOREIGN KEY (todo_id) REFERENCES todos(id) ON DELETE CASCADE
`
