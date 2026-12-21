package db

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// A closed step can still connect an open descendant to the root. Filter
// eligibility only after traversing the hierarchy, including the closing step.
const matterNodes = `SELECT id,part_of,done_at FROM todos WHERE kind <> 'concern' AND item_type IS DISTINCT FROM 'personal'
 AND NOT starts_with(id,'todo_ask_') AND NOT starts_with(id,'todo_od_')`

const openMatterNodes = matterNodes + ` AND done_at IS NULL`

const matterDescendants = ` UNION ALL
 SELECT p.root,n.id,n.done_at FROM nodes n JOIN tree p ON n.part_of=p.id)`

const activeJob = `j.enabled AND NOT j.shadow AND j.alert_state='healthy'
 AND j.observed_state IN ('running','resting')`

func (d *DB) MatterJobContinues(ctx context.Context, root, closing string) (bool, error) {
	var ok bool
	err := d.QueryRow(ctx, `WITH RECURSIVE nodes AS (`+matterNodes+`),
 tree(root,id,done_at) AS (SELECT id,id,done_at FROM nodes WHERE id=$1 AND part_of='' AND done_at IS NULL`+matterDescendants+`
 SELECT EXISTS(SELECT FROM tree JOIN supervised_jobs j ON j.todo_id=tree.id
 WHERE tree.done_at IS NULL AND tree.id<>$2 AND `+activeJob+`)`, root, closing).Scan(&ok)
	return ok, err
}

type MatterTransition struct {
	ID, Supervisor, State string
	At                    time.Time
}

// ReconcileMatters emits only committed incident transitions. Missing reads
// cannot start or escalate an incident. Positive facts can still resolve it.
func (d *DB) ReconcileMatters(ctx context.Context, seen, live []string, complete bool, now time.Time, hasMain bool) ([]MatterTransition, error) {
	lease := d.WriterLease()
	var out []MatterTransition
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `WITH RECURSIVE nodes AS (`+matterNodes+`),
 tree(root,id,done_at) AS (
 SELECT n.id,n.id,n.done_at FROM nodes n JOIN matter_contracts m ON m.todo_id=n.id
 JOIN todo_supervision s ON s.todo_id=n.id AND s.supervisor<>''
 WHERE n.part_of='' AND n.done_at IS NULL AND m.invariant_state<>'closed'`+matterDescendants+`,
 facts AS (SELECT root,
 bool_or(t.id=ANY($2::text[]) OR j.id IS NOT NULL) AS live,
 bool_and(t.id=ANY(coalesce($1::text[],ARRAY[]::text[]))) AS known
 FROM tree t LEFT JOIN supervised_jobs j ON j.todo_id=t.id AND `+activeJob+`
 WHERE t.done_at IS NULL GROUP BY root),
 verdict AS (SELECT f.root,s.supervisor,m.invariant_state AS prior,m.updated_at,
 CASE WHEN f.live THEN 'ok'
 WHEN $3 AND f.known AND m.invariant_state='ok' THEN 'violation'
 WHEN $3 AND f.known AND $5 AND m.invariant_state='violation'
 AND m.updated_at <= $4::timestamptz - interval '30 minutes' THEN 'escalated' END AS state
 FROM facts f JOIN matter_contracts m ON m.todo_id=f.root
 JOIN todo_supervision s ON s.todo_id=f.root),
 changed AS (UPDATE matter_contracts m SET invariant_state=v.state,updated_at=$4
 FROM verdict v WHERE m.todo_id=v.root AND m.invariant_state=v.prior
 AND m.updated_at=v.updated_at AND m.invariant_state<>v.state AND m.invariant_state<>'closed'
 RETURNING m.todo_id,v.supervisor,m.invariant_state,m.updated_at)
 SELECT * FROM changed WHERE invariant_state<>'ok' ORDER BY todo_id`, seen, live, complete, now, hasMain)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[MatterTransition])
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// MatterWakeCount rechecks the episode and its recipient. Escalation is a
// single aggregate for the tick, with no task or conversation data in the relay.
func (d *DB) MatterWakeCount(ctx context.Context, id, owner string, at time.Time) (int, error) {
	var count int
	err := d.QueryRow(ctx, `WITH nodes AS (`+openMatterNodes+`)
 SELECT count(*) FROM matter_contracts m JOIN nodes n ON n.id=m.todo_id AND n.part_of=''
 JOIN todo_supervision s ON s.todo_id=m.todo_id AND s.supervisor<>''
 WHERE m.updated_at=$3 AND (($1='' AND m.invariant_state='escalated')
 OR (m.todo_id=$1 AND s.supervisor=$2 AND m.invariant_state='violation'))`, id, owner, at).Scan(&count)
	return count, err
}

type MatterWakeRow struct {
	ID, Title, Supervisor, State string
	Minutes                      int
	DoneWhen                     []string
}

// MatterWakeDetails returns the facts behind the same episode MatterWakeCount
// validates. The state timestamp is when this violation or escalation opened;
// an escalation already waited the initial 30 minutes before it opened.
func (d *DB) MatterWakeDetails(ctx context.Context, id, owner string, at time.Time) ([]MatterWakeRow, error) {
	rows, err := d.pool.Query(ctx, `WITH nodes AS (`+openMatterNodes+`)
 SELECT t.id,t.title,s.supervisor,m.invariant_state,
 (CASE WHEN m.invariant_state='escalated' THEN 30 ELSE 0 END
  + GREATEST(0,FLOOR(EXTRACT(EPOCH FROM (now()-m.updated_at))/60))::int) AS minutes,
 s.done_when
 FROM matter_contracts m JOIN nodes n ON n.id=m.todo_id AND n.part_of=''
 JOIN todos t ON t.id=n.id
 JOIN todo_supervision s ON s.todo_id=m.todo_id AND s.supervisor<>''
 WHERE m.updated_at=$3 AND (($1='' AND m.invariant_state='escalated')
 OR (m.todo_id=$1 AND s.supervisor=$2 AND m.invariant_state='violation'))
 ORDER BY t.id`, id, owner, at)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MatterWakeRow
	for rows.Next() {
		var r MatterWakeRow
		var done []byte
		if err := rows.Scan(&r.ID, &r.Title, &r.Supervisor, &r.State, &r.Minutes, &done); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(done, &r.DoneWhen)
		out = append(out, r)
	}
	return out, rows.Err()
}

type MatterHealthRow struct {
	Kind, ID, Owner, Origin, Destination, Title, State, Reason string
	Since                                                      time.Time
}

// MatterHealth reads both inventories in one snapshot. Never select probe
// payloads, summaries or credentials into conversation context.
func (d *DB) MatterHealth(ctx context.Context, overdue time.Time) ([]MatterHealthRow, error) {
	rows, err := d.pool.Query(ctx, `WITH nodes AS (`+openMatterNodes+`)
 SELECT 'matter' AS kind,t.id,s.supervisor,t.origin,'' AS destination,t.title,m.invariant_state,'' AS reason,m.updated_at
 FROM nodes n JOIN todos t USING(id) JOIN matter_contracts m ON m.todo_id=n.id
 JOIN todo_supervision s ON s.todo_id=n.id AND s.supervisor<>''
 WHERE n.part_of='' AND m.invariant_state<>'closed'
 UNION ALL SELECT 'handoff',t.id,h.from_conversation,t.origin,h.to_conversation,t.title,'overdue','',h.updated_at
 FROM matter_handoffs h JOIN nodes n ON n.id=h.todo_id JOIN todos t ON t.id=n.id
 WHERE h.acked_at IS NULL AND h.updated_at <= $1
 UNION ALL SELECT 'job',j.id,j.supervisor_id,coalesce(t.origin,''),coalesce(s.supervisor,''),j.title,
 CASE WHEN `+activeJob+` THEN 'ok' WHEN j.alert_state='healthy' THEN j.observed_state ELSE j.alert_state END,
 coalesce(nullif(j.latest_reason_code,''),j.reason_code),coalesce(j.stopped_at,j.incident_opened_at,j.last_progress_at,j.updated_at)
 FROM supervised_jobs j LEFT JOIN todos t ON t.id=j.todo_id LEFT JOIN todo_supervision s ON s.todo_id=t.id
 WHERE j.enabled AND NOT j.shadow AND j.observed_state<>'completed' AND j.alert_state<>'completed'
 AND NOT (j.alert_state='healthy' AND j.reason_code='intentional_stop')
 ORDER BY 9,2`, overdue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[MatterHealthRow])
}
