package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	ErrMessageIdentityReused  = errors.New("message identity reused for different input")
	ErrConversationEpoch      = errors.New("conversation activation changed")
	ErrConversationSwitchBusy = errors.New("conversation switch is unfinished")
	// ErrConversationRowLocked is a lock conflict, not an unfinished switch: another transaction held a row this one
	// needed (SQLSTATE 55P03, a NOWAIT lock or a bounded lock wait that ran out). It is a kind of
	// ErrConversationSwitchBusy, so every caller that retries or reconciles on busy does so here too; only its text says
	// what happened.
	ErrConversationRowLocked error = conversationRowLocked{}
)

type conversationRowLocked struct{}

func (conversationRowLocked) Error() string {
	return "conversation row is locked by another transaction (a short lock conflict, not an unfinished switch)"
}

func (conversationRowLocked) Is(target error) bool { return target == ErrConversationSwitchBusy }

// rowLockedOr is ErrConversationRowLocked for a lock conflict (SQLSTATE 55P03) and err otherwise.
func rowLockedOr(err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "55P03" {
		return ErrConversationRowLocked
	}
	return err
}

type ConversationSwitch struct {
	// ExpectedPickRevision is set only on admission of a conditional return.
	ExpectedPickRevision *int64          `json:"-"`
	OperationID          string          `json:"operation_id"`
	ExpectedEpoch        int64           `json:"expected_epoch"`
	SourceSegment        string          `json:"source_segment"`
	TargetSegment        string          `json:"target_segment,omitempty"`
	Request              json.RawMessage `json:"request"`
	Phase                string          `json:"phase"`
	Error                string          `json:"error,omitempty"`
	CreatedAt            time.Time       `json:"-"`
	UpdatedAt            time.Time       `json:"-"`
}

type LogicalConversation struct {
	MachineID         string            `json:"machine_id"`
	SessionID         string            `json:"session_id"`
	Epoch             int64             `json:"epoch"`
	History           string            `json:"history"`
	ProjectionVersion int64             `json:"projection_version"`
	Revision          int64             `json:"revision"`
	ClearFloorOrdinal int               `json:"-"`
	ClearFloorSeq     *int              `json:"clear_floor_seq,omitempty"`
	ClearFloorAt      *time.Time        `json:"-"`
	UpdatedAt         time.Time         `json:"updated_at,omitempty"`
	Deleted           bool              `json:"deleted"`
	Segments          []logwire.Segment `json:"segments"`
	// Routes are the runtime and channel of each segment that has them, by segment ID: with the segment's model and
	// effort, the spec it runs (docs/assistant/execution-spec.md "Execution identity"). A segment written before specs
	// has none and is read through its launcher.
	Routes map[string]SegmentRoute `json:"routes,omitempty"`
	Switch *ConversationSwitch     `json:"switch,omitempty"`
}

// SegmentRoute is a segment's runtime and channel.
type SegmentRoute struct {
	Runtime string `json:"runtime,omitempty"`
	Channel string `json:"channel,omitempty"`
}

// Route is segment id's route; empty when it has none.
func (c LogicalConversation) Route(id string) SegmentRoute { return c.Routes[id] }

func (c LogicalConversation) Active() (logwire.Segment, bool) {
	for _, s := range c.Segments {
		if s.State == "active" {
			return s, true
		}
	}
	return logwire.Segment{}, false
}

type conversationQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// Clear boundaries are the accepted clear operations' target segments. Both the permanent receipt and the
// segment change commit in ActivateConversationSegment. Segment offsets alone cannot distinguish an empty clear.
const logicalClearFloorJoin = `LEFT JOIN LATERAL (
	SELECT segment.ordinal,segment.seq_offset,op.updated_at
	FROM conversation_switches op JOIN conversation_segments segment ON segment.id=op.target_segment
	WHERE op.logical_machine=c.machine_id AND op.logical_session=c.session_id AND op.phase='accepted'
	 AND jsonb_typeof(convert_from(op.request,'UTF8')::jsonb->'direction_clear')='object'
	ORDER BY op.expected_epoch DESC LIMIT 1
) clear_floor ON true`

// logicalRootActivityJoins gathers the logical root's latest persisted message timestamp and non-empty activity
// timestamps so offline logical placeholders keep their real last-activity time instead of Go's zero time.
// Extracting only the top-level JSON "ts" string in SQL avoids transferring up to 64 KiB bytea payloads per row.
const logicalRootActivityJoins = `
 LEFT JOIN LATERAL (SELECT h.updated_at FROM conversation_histories h
	WHERE h.machine_id=c.machine_id AND h.session_id=c.session_id AND h.tail_seq>0 LIMIT 1) root_hist ON true
 LEFT JOIN LATERAL (SELECT n.updated_at FROM node_sessions n
	WHERE n.machine_id=c.machine_id AND n.session_id=c.session_id LIMIT 1) root_ns ON true
 LEFT JOIN LATERAL (SELECT v.seen_at,v.last_user_msg_at FROM session_views v
	WHERE v.machine_id=c.machine_id AND v.session_id=c.session_id LIMIT 1) root_sv ON true
 LEFT JOIN LATERAL (
	SELECT CASE
		WHEN jsonb_typeof(p.doc)='object' THEN
			CASE WHEN jsonb_typeof(p.doc->'ts')='string' THEN p.doc->>'ts' END
	END AS ts
	FROM (
		SELECT CASE WHEN pg_input_is_valid(v.txt,'jsonb') THEN v.txt::jsonb END AS doc
		FROM (
			SELECT convert_from(ci.payload,'UTF8') AS txt
			FROM conversation_items ci
			WHERE ci.machine_id=c.machine_id AND ci.session_id=c.session_id
			ORDER BY ci.seq DESC, ci.position DESC, ci.item_id DESC LIMIT 1
		) v
	) p
 ) root_item ON true`

// logicalSegmentActivityJoins gathers each segment's latest persisted message timestamp and non-empty history timestamp.
const logicalSegmentActivityJoins = `
 LEFT JOIN LATERAL (SELECT h.updated_at FROM conversation_histories h
	WHERE h.machine_id=s.machine_id AND h.session_id=s.session_id AND h.tail_seq>0 LIMIT 1) seg_hist ON true
 LEFT JOIN LATERAL (
	SELECT CASE
		WHEN jsonb_typeof(p.doc)='object' THEN
			CASE WHEN jsonb_typeof(p.doc->'ts')='string' THEN p.doc->>'ts' END
	END AS ts
	FROM (
		SELECT CASE WHEN pg_input_is_valid(v.txt,'jsonb') THEN v.txt::jsonb END AS doc
		FROM (
			SELECT convert_from(ci.payload,'UTF8') AS txt
			FROM conversation_items ci
			WHERE ci.machine_id=s.machine_id AND ci.session_id=s.session_id
			ORDER BY ci.seq DESC, ci.position DESC, ci.item_id DESC LIMIT 1
		) v
	) p
 ) seg_item ON true`

type logicalActivityTracker struct {
	itemMax     time.Time
	fallbackMax time.Time
}

func (t *logicalActivityTracker) noteTimestamp(raw *string) {
	if raw == nil {
		return
	}
	ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*raw))
	if err != nil || ts.Year() < 2000 {
		return
	}
	ts = ts.UTC()
	if ts.After(t.itemMax) {
		t.itemMax = ts
	}
}

func (t *logicalActivityTracker) notePayload(payload []byte) {
	if len(payload) == 0 {
		return
	}
	var item struct {
		TS string `json:"ts"`
	}
	if json.Unmarshal(payload, &item) != nil {
		return
	}
	t.noteTimestamp(&item.TS)
}

func (t *logicalActivityTracker) noteFallback(at *time.Time) {
	if at == nil || at.IsZero() || at.Year() < 2000 {
		return
	}
	ts := at.UTC()
	if ts.After(t.fallbackMax) {
		t.fallbackMax = ts
	}
}

func (t logicalActivityTracker) best() time.Time {
	if !t.itemMax.IsZero() {
		return t.itemMax
	}
	return t.fallbackMax
}

// A physical alias is resolved only inside the manager. It grants no caller authority.
func readLogicalConversation(ctx context.Context, q conversationQuerier, machine, session string) (*LogicalConversation, error) {
	c := &LogicalConversation{}
	var activity logicalActivityTracker
	var rootItemTS *string
	var rootHistUpd, rootNsUpd, rootSeenAt, rootUserMsgAt *time.Time
	err := q.QueryRow(ctx, `SELECT c.machine_id,c.session_id,c.epoch,c.history,c.projection_version,c.revision,c.deleted_at IS NOT NULL,
	 coalesce(clear_floor.ordinal,0),clear_floor.seq_offset,clear_floor.updated_at,
	 root_item.ts,root_hist.updated_at,root_ns.updated_at,root_sv.seen_at,root_sv.last_user_msg_at
	 FROM logical_conversations c `+logicalClearFloorJoin+logicalRootActivityJoins+` WHERE (c.machine_id=$1 AND c.session_id=$2) OR EXISTS
	 (SELECT 1 FROM conversation_segments s WHERE s.logical_machine=c.machine_id AND s.logical_session=c.session_id AND s.machine_id=$1 AND s.session_id=$2)`, machine, session).
		Scan(&c.MachineID, &c.SessionID, &c.Epoch, &c.History, &c.ProjectionVersion, &c.Revision, &c.Deleted, &c.ClearFloorOrdinal, &c.ClearFloorSeq, &c.ClearFloorAt,
			&rootItemTS, &rootHistUpd, &rootNsUpd, &rootSeenAt, &rootUserMsgAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	activity.noteTimestamp(rootItemTS)
	activity.noteFallback(rootHistUpd)
	activity.noteFallback(rootNsUpd)
	activity.noteFallback(rootSeenAt)
	activity.noteFallback(rootUserMsgAt)
	rows, err := q.Query(ctx, `SELECT s.id,s.ordinal,s.machine_id,s.session_id,s.engine,s.runtime,s.channel,s.launcher,s.model,s.effort,s.permission_mode,s.source_history,s.source_revision,s.seq_offset,s.frozen_end,s.state,s.close_pending,
	 seg_item.ts,seg_hist.updated_at
	 FROM conversation_segments s`+logicalSegmentActivityJoins+` WHERE s.logical_machine=$1 AND s.logical_session=$2 ORDER BY s.ordinal`, c.MachineID, c.SessionID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var s logwire.Segment
		var route SegmentRoute
		var segItemTS *string
		var segHistUpd *time.Time
		if err = rows.Scan(&s.ID, &s.Ordinal, &s.MachineID, &s.SessionID, &s.Engine, &route.Runtime, &route.Channel, &s.Launcher, &s.Model, &s.Effort, &s.PermissionMode, &s.SourceHistory, &s.SourceRevision, &s.Offset, &s.FrozenEnd, &s.State, &s.ClosePending,
			&segItemTS, &segHistUpd); err != nil {
			rows.Close()
			return nil, err
		}
		activity.noteTimestamp(segItemTS)
		activity.noteFallback(segHistUpd)
		c.Segments = append(c.Segments, s)
		if route != (SegmentRoute{}) {
			if c.Routes == nil {
				c.Routes = map[string]SegmentRoute{}
			}
			c.Routes[s.ID] = route
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	c.UpdatedAt = activity.best()
	var op ConversationSwitch
	var request []byte
	err = q.QueryRow(ctx, `SELECT operation_id,expected_epoch,source_segment,coalesce(target_segment,''),request,phase,error,created_at
	 FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND phase IN ('preparing','prepared','active','in_doubt')`, c.MachineID, c.SessionID).
		Scan(&op.OperationID, &op.ExpectedEpoch, &op.SourceSegment, &op.TargetSegment, &request, &op.Phase, &op.Error, &op.CreatedAt)
	if err == nil {
		op.Request = json.RawMessage(request)
		c.Switch = &op
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	return c, nil
}

func (d *DB) LogicalConversation(ctx context.Context, machine, session string) (*LogicalConversation, error) {
	if d.sets&ManagerSet == 0 {
		return nil, nil
	}
	var out *LogicalConversation
	err := pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		out, err = readLogicalConversation(ctx, tx, machine, session)
		return err
	})
	return out, err
}

// LogicalConversations is every conversation not deleted, by machine and session, each as LogicalConversation reads
// it. One read-only snapshot answers all of them with three reads (the conversations, their segments, their
// unfinished switches), not a transaction per conversation (#18578).
func (d *DB) LogicalConversations(ctx context.Context) ([]LogicalConversation, error) {
	if d.sets&ManagerSet == 0 {
		return nil, nil
	}
	var out []LogicalConversation
	err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		var err error
		out, err = readLogicalConversations(ctx, tx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// LogicalSweepNeeded reports whether any conversation has an unfinished switch, undelivered input, or a segment
// waiting to close. The periodic sweep uses it to avoid reading every conversation (and its segment history) when
// there is nothing to advance. Each branch has a partial index; the union stops at the first pending row.
func (d *DB) LogicalSweepNeeded(ctx context.Context) (bool, error) {
	if d.sets&ManagerSet == 0 {
		return false, nil
	}
	var needed bool
	err := d.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM conversation_switches WHERE phase IN ('preparing', 'prepared', 'active', 'in_doubt')
		UNION ALL
		SELECT 1 FROM conversation_inputs WHERE state IN ('queued', 'sending', 'in_doubt')
		UNION ALL
		SELECT 1 FROM conversation_segments WHERE close_pending
		LIMIT 1)`).Scan(&needed)
	return needed, err
}

// LogicalConversationForPhysicalSession finds the logical conversation that owns a physical node session. Unlike
// LogicalConversations it uses the unique physical identity of conversation_segments, so a session-ending callback
// does not have to scan every logical conversation.
func (d *DB) LogicalConversationForPhysicalSession(ctx context.Context, machine, session string) (*LogicalConversation, error) {
	if d.sets&ManagerSet == 0 {
		return nil, nil
	}
	var logicalMachine, logicalSession string
	err := d.pool.QueryRow(ctx, `SELECT logical_machine, logical_session FROM conversation_segments
		WHERE machine_id=$1 AND session_id=$2`, machine, session).Scan(&logicalMachine, &logicalSession)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return d.LogicalConversation(ctx, logicalMachine, logicalSession)
}

// LogicalConversationsForSession reads every logical conversation with this session id (normally one). Model-pick
// updates know only the session, and the session partial index avoids loading the whole fleet for them.
func (d *DB) LogicalConversationsForSession(ctx context.Context, session string) ([]LogicalConversation, error) {
	if d.sets&ManagerSet == 0 || session == "" {
		return nil, nil
	}
	var out []LogicalConversation
	err := ReadSnapshot(ctx, d, func(tx pgx.Tx) error {
		var err error
		out, err = readLogicalConversationsSession(ctx, tx, session)
		return err
	})
	return out, err
}

// readLogicalConversations is LogicalConversations inside its snapshot.
func readLogicalConversations(ctx context.Context, q conversationQuerier) ([]LogicalConversation, error) {
	return readLogicalConversationsSession(ctx, q, "")
}

// readLogicalConversationsSession reads all live rows, or only session when it is non-empty.
func readLogicalConversationsSession(ctx context.Context, q conversationQuerier, session string) ([]LogicalConversation, error) {
	// Keep separate SQL texts for the fleet-wide and session-only reads. A shared "$1 = '' OR ..." predicate can
	// defeat the session partial index once PostgreSQL switches to a generic plan.
	scope := `c.deleted_at IS NULL`
	var args []any
	if session != "" {
		scope += ` AND c.session_id = $1`
		args = []any{session}
	}
	rows, err := q.Query(ctx, `SELECT c.machine_id,c.session_id,c.epoch,c.history,c.projection_version,c.revision,c.deleted_at IS NOT NULL,
	 coalesce(clear_floor.ordinal,0),clear_floor.seq_offset,clear_floor.updated_at,
	 root_item.ts,root_hist.updated_at,root_ns.updated_at,root_sv.seen_at,root_sv.last_user_msg_at
	 FROM logical_conversations c `+logicalClearFloorJoin+logicalRootActivityJoins+` WHERE `+scope+` ORDER BY c.machine_id,c.session_id`, args...)
	if err != nil {
		return nil, err
	}
	var out []LogicalConversation
	var activities []logicalActivityTracker
	index := map[[2]string]int{}
	for rows.Next() {
		var c LogicalConversation
		var activity logicalActivityTracker
		var rootItemTS *string
		var rootHistUpd, rootNsUpd, rootSeenAt, rootUserMsgAt *time.Time
		if err = rows.Scan(&c.MachineID, &c.SessionID, &c.Epoch, &c.History, &c.ProjectionVersion, &c.Revision, &c.Deleted, &c.ClearFloorOrdinal, &c.ClearFloorSeq, &c.ClearFloorAt,
			&rootItemTS, &rootHistUpd, &rootNsUpd, &rootSeenAt, &rootUserMsgAt); err != nil {
			rows.Close()
			return nil, err
		}
		activity.noteTimestamp(rootItemTS)
		activity.noteFallback(rootHistUpd)
		activity.noteFallback(rootNsUpd)
		activity.noteFallback(rootSeenAt)
		activity.noteFallback(rootUserMsgAt)
		index[[2]string{c.MachineID, c.SessionID}] = len(out)
		out = append(out, c)
		activities = append(activities, activity)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	rows, err = q.Query(ctx, `SELECT s.logical_machine,s.logical_session,s.id,s.ordinal,s.machine_id,s.session_id,s.engine,s.runtime,s.channel,s.launcher,s.model,s.effort,s.permission_mode,s.source_history,s.source_revision,s.seq_offset,s.frozen_end,s.state,s.close_pending,
	 seg_item.ts,seg_hist.updated_at
	 FROM conversation_segments s JOIN logical_conversations c ON c.machine_id=s.logical_machine AND c.session_id=s.logical_session`+logicalSegmentActivityJoins+`
	 WHERE `+scope+` ORDER BY s.logical_machine,s.logical_session,s.ordinal`, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key [2]string
		var s logwire.Segment
		var route SegmentRoute
		var segItemTS *string
		var segHistUpd *time.Time
		if err = rows.Scan(&key[0], &key[1], &s.ID, &s.Ordinal, &s.MachineID, &s.SessionID, &s.Engine, &route.Runtime, &route.Channel, &s.Launcher, &s.Model, &s.Effort, &s.PermissionMode, &s.SourceHistory, &s.SourceRevision, &s.Offset, &s.FrozenEnd, &s.State, &s.ClosePending,
			&segItemTS, &segHistUpd); err != nil {
			rows.Close()
			return nil, err
		}
		i, ok := index[key]
		if !ok {
			continue
		}
		activities[i].noteTimestamp(segItemTS)
		activities[i].noteFallback(segHistUpd)
		c := &out[i]
		c.Segments = append(c.Segments, s)
		if route != (SegmentRoute{}) {
			if c.Routes == nil {
				c.Routes = map[string]SegmentRoute{}
			}
			c.Routes[s.ID] = route
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].UpdatedAt = activities[i].best()
	}
	rows, err = q.Query(ctx, `SELECT w.logical_machine,w.logical_session,w.operation_id,w.expected_epoch,w.source_segment,coalesce(w.target_segment,''),w.request,w.phase,w.error,w.created_at
	 FROM conversation_switches w JOIN logical_conversations c ON c.machine_id=w.logical_machine AND c.session_id=w.logical_session
	 WHERE `+scope+` AND w.phase IN ('preparing','prepared','active','in_doubt')`, args...)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var key [2]string
		var op ConversationSwitch
		var request []byte
		if err = rows.Scan(&key[0], &key[1], &op.OperationID, &op.ExpectedEpoch, &op.SourceSegment, &op.TargetSegment, &request, &op.Phase, &op.Error, &op.CreatedAt); err != nil {
			rows.Close()
			return nil, err
		}
		if i, ok := index[key]; ok && out[i].Switch == nil {
			op.Request = json.RawMessage(request)
			out[i].Switch = &op
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (d *DB) AdoptConversation(ctx context.Context, machine, session, segment, engine, history string) error {
	return d.AdoptConversationAliases(ctx, machine, session, segment, engine, history, nil)
}

// Authenticated physical aliases must be adopted as one identity. Sorted advisory
// locks serialize concurrent first adoption even before either logical row exists.
// Aliases are manager-supplied device configuration, never client input.
func (d *DB) AdoptConversationAliases(ctx context.Context, machine, session, segment, engine, history string, aliases []string) error {
	if machine == "" || session == "" || segment == "" || engine == "" || history == "" {
		return errors.New("incomplete conversation identity")
	}
	aliases = append(slices.Clone(aliases), machine)
	slices.Sort(aliases)
	aliases = slices.Compact(aliases)
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		for _, alias := range aliases {
			if alias == "" {
				continue
			}
			key := "persona.logical.adopt:" + conversationDeletionKey(alias, session)
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, key); err != nil {
				return err
			}
		}
		for _, alias := range aliases {
			if alias == "" {
				continue
			}
			if err := conversationAvailableTx(ctx, tx, alias, session); err != nil {
				return err
			}
			c, err := readLogicalConversation(ctx, tx, alias, session)
			if err != nil {
				return err
			}
			if c != nil {
				if c.Deleted {
					return ErrConversationDeleted
				}
				if c.MachineID != machine || c.SessionID != session {
					return ErrConversationEpoch
				}
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO logical_conversations(machine_id,session_id,history,revision) VALUES($1,$2,$3,coalesce((SELECT revision FROM conversation_histories WHERE machine_id=$1 AND session_id=$2),0)) ON CONFLICT DO NOTHING`, machine, session, history)
		if err != nil {
			return err
		}
		var deleted bool
		if err = tx.QueryRow(ctx, `SELECT deleted_at IS NOT NULL FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 FOR UPDATE NOWAIT`, machine, session).Scan(&deleted); err != nil {
			return err
		}
		if deleted {
			return ErrConversationDeleted
		}
		_, err = tx.Exec(ctx, `INSERT INTO conversation_segments(id,logical_machine,logical_session,ordinal,machine_id,session_id,engine,source_history,seq_offset,state)
   VALUES($1,$2,$3,1,$2,$3,$4,$5,0,'active') ON CONFLICT(logical_machine,logical_session,ordinal) DO NOTHING`, segment, machine, session, engine, history)
		return err
	})
}

func (d *DB) BeginConversationSwitch(ctx context.Context, machine, session string, op ConversationSwitch) (result error) {
	defer func() { result = rowLockedOr(result) }()
	if op.OperationID == "" || len(op.OperationID) > 128 || !json.Valid(op.Request) || len(op.Request) > 65536 {
		return errors.New("invalid switch operation")
	}
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		var epoch int64
		var deleted bool
		if err := tx.QueryRow(ctx, `SELECT epoch,deleted_at IS NOT NULL FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 FOR UPDATE NOWAIT`, machine, session).Scan(&epoch, &deleted); err != nil {
			return err
		}
		if deleted {
			return ErrConversationDeleted
		}
		var old []byte
		var expected int64
		err := tx.QueryRow(ctx, `SELECT request,expected_epoch FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3`, machine, session, op.OperationID).Scan(&old, &expected)
		if err == nil {
			if expected != op.ExpectedEpoch || !bytes.Equal(old, op.Request) {
				return ErrConversationEpoch
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if epoch != op.ExpectedEpoch {
			return ErrConversationEpoch
		}
		if err := requireNoLiveExecutionLease(ctx, tx, machine, session); err != nil {
			return err
		}
		var unfinished bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND phase IN ('preparing','prepared','active','in_doubt'))`, machine, session).Scan(&unfinished); err != nil {
			return err
		}
		if unfinished {
			return ErrConversationSwitchBusy
		}
		var pending bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_interaction_routes r JOIN interactions i ON i.id=r.interaction_id WHERE r.logical_machine=$1 AND r.logical_session=$2 AND i.status='pending')`, machine, session).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return ErrConversationSwitchBusy
		}
		if err = requireNoUnresolvedConversationInput(ctx, tx, machine, session); err != nil {
			return err
		}
		var active string
		if err = tx.QueryRow(ctx, `SELECT id FROM conversation_segments WHERE logical_machine=$1 AND logical_session=$2 AND state='active'`, machine, session).Scan(&active); err != nil {
			return err
		}
		if active != op.SourceSegment {
			return ErrConversationEpoch
		}
		if err := checkPickRevision(ctx, tx, machine, session, op.ExpectedPickRevision); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO conversation_switches(logical_machine,logical_session,operation_id,expected_epoch,source_segment,request,phase,expected_pick_revision)
		 VALUES($1,$2,$3,$4,$5,$6,'preparing',$7)`, machine, session, op.OperationID, op.ExpectedEpoch, active, []byte(op.Request), op.ExpectedPickRevision)
		return err
	})
}

func (d *DB) PrepareConversationSegment(ctx context.Context, machine, session, operation string, target logwire.Segment, route SegmentRoute, frozen int) error {
	if _, err := logread.Seq(target, 0); err != nil {
		return err
	}
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		var epoch int64
		if err := tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 AND deleted_at IS NULL FOR UPDATE NOWAIT`, machine, session).Scan(&epoch); err != nil {
			return err
		}
		var source, phase string
		var expected int64
		if err := tx.QueryRow(ctx, `SELECT source_segment,phase,expected_epoch FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3`, machine, session, operation).Scan(&source, &phase, &expected); err != nil {
			return err
		}
		if expected != epoch || (phase != "preparing" && phase != "in_doubt") {
			return ErrConversationEpoch
		}
		var offset, ordinal int
		if err := tx.QueryRow(ctx, `SELECT seq_offset,ordinal FROM conversation_segments WHERE id=$1 AND state='active'`, source).Scan(&offset, &ordinal); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT max(ordinal) FROM conversation_segments WHERE logical_machine=$1 AND logical_session=$2`, machine, session).Scan(&ordinal); err != nil {
			return err
		}
		if frozen < 0 || offset >= logread.MaxLogicalSeq-frozen {
			return logread.ErrSequenceOverflow
		}
		_, err := tx.Exec(ctx, `UPDATE conversation_segments SET frozen_end=$2 WHERE id=$1`, source, frozen)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO conversation_segments(id,logical_machine,logical_session,ordinal,machine_id,session_id,engine,source_history,seq_offset,state,launcher,model,effort,permission_mode,runtime,channel)
		 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'prepared',$10,$11,$12,$13,$14,$15)`, target.ID, machine, session, ordinal+1, target.MachineID, target.SessionID, target.Engine, target.SourceHistory, offset+frozen, target.Launcher, target.Model, target.Effort, target.PermissionMode, route.Runtime, route.Channel)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE conversation_switches SET target_segment=$4,phase='prepared',updated_at=now() WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3`, machine, session, operation, target.ID)
		return err
	})
}

func (d *DB) ActivateConversationSegment(ctx context.Context, machine, session, operation string, expected int64) error {
	return d.activateConversationSegment(ctx, machine, session, operation, expected, nil)
}

// ActivateClearedConversationSegment keeps the final source end and the clear receipt in the activation transaction.
func (d *DB) ActivateClearedConversationSegment(ctx context.Context, machine, session, operation string, expected int64, frozen int) error {
	return d.activateConversationSegment(ctx, machine, session, operation, expected, &frozen)
}

func (d *DB) activateConversationSegment(ctx context.Context, machine, session, operation string, expected int64, frozen *int) error {
	var superseded bool
	err := conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		var epoch int64
		if err := tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 AND deleted_at IS NULL FOR UPDATE NOWAIT`, machine, session).Scan(&epoch); err != nil {
			return err
		}
		if epoch != expected {
			return ErrConversationEpoch
		}
		if err := requireNoLiveExecutionLease(ctx, tx, machine, session); err != nil {
			return err
		}
		var source, target, phase string
		var opEpoch int64
		var clear, rotation bool
		var pickRevision *int64
		if err := tx.QueryRow(ctx, `SELECT source_segment,target_segment,phase,expected_epoch,expected_pick_revision,
		 coalesce(jsonb_typeof(convert_from(request,'UTF8')::jsonb->'direction_clear')='object',false),
		 coalesce(convert_from(request,'UTF8')::jsonb->'auto_fresh_segment'='true'::jsonb,false)
		 FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3`, machine, session, operation).Scan(&source, &target, &phase, &opEpoch, &pickRevision, &clear, &rotation); err != nil {
			return err
		}
		if phase != "prepared" || opEpoch != expected {
			return ErrConversationEpoch
		}
		if err := requireNoUnresolvedConversationInput(ctx, tx, machine, session); err != nil {
			return err
		}
		// Enqueue takes the same root lock. Input that won before automatic rotation stays on its source.
		if rotation {
			pending, err := conversationInputPending(ctx, tx, machine, session)
			if err != nil {
				return err
			}
			if pending {
				superseded = true
				return resolveConversationSwitchTx(ctx, tx, machine, session, operation, "rejected", "input arrived before automatic rotation")
			}
		}
		// SetConversationPick and SetConversationSegmentModes lock the segment
		// before its pick version. A guarded return must do the same before
		// checking the revision, even if it will reject the prepared target.
		if pickRevision != nil {
			if _, err := tx.Exec(ctx, `SELECT 1 FROM conversation_segments WHERE id IN ($1,$2) FOR UPDATE`, source, target); err != nil {
				return err
			}
		}
		// A pick may have won while the target was being prepared. Commit the
		// rejection so recovery restores the retired source and never retries it.
		if err := checkPickRevision(ctx, tx, machine, session, pickRevision); err != nil {
			if !errors.Is(err, ErrConversationEpoch) {
				return err
			}
			superseded = true
			return resolveConversationSwitchTx(ctx, tx, machine, session, operation, "rejected", "the conversation's selection changed")
		}
		if frozen != nil {
			if !clear {
				return ErrConversationEpoch
			}
			var offset, preparedEnd int
			if err := tx.QueryRow(ctx, `SELECT seq_offset,frozen_end FROM conversation_segments WHERE id=$1 AND state='active'`, source).Scan(&offset, &preparedEnd); err != nil {
				return err
			}
			if *frozen < preparedEnd || offset >= logread.MaxLogicalSeq-*frozen {
				return logread.ErrSequenceOverflow
			}
			if _, err := tx.Exec(ctx, `UPDATE conversation_segments SET frozen_end=$2 WHERE id=$1`, source, *frozen); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE conversation_segments SET seq_offset=$2 WHERE id=$1 AND state='prepared'`, target, offset+*frozen); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE conversation_segments SET state='retired' WHERE id=$1 AND state='active'`, source); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE conversation_segments SET state='active' WHERE id=$1 AND state='prepared'`, target)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConversationEpoch
		}
		tag, err = tx.Exec(ctx, `UPDATE logical_conversations SET epoch=epoch+1,revision=revision+1,
		 projection_version=projection_version+CASE WHEN $4 THEN 1 ELSE 0 END,
		 history=CASE WHEN $4 THEN 'logical:'||md5(history||$5||(epoch+1)::text) ELSE history END
		 WHERE machine_id=$1 AND session_id=$2 AND epoch=$3 AND deleted_at IS NULL`, machine, session, expected, clear, operation)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConversationEpoch
		}
		if err := recordPick(ctx, tx, machine, session, PickVersion{OperationID: operation, Level: proto.SwitchHandoff, SegmentID: target, Epoch: epoch + 1}); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE conversation_switches SET phase='active',updated_at=now() WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3`, machine, session, operation)
		if err != nil || !clear {
			return err
		}
		// A successful clear stands on its own. A later rejected input must remain on the new segment.
		if err := resolveConversationSwitch(ctx, tx, machine, session, operation, "accepted", "", switchSettlement{keepHandoff: true}); err != nil {
			return err
		}
		_, err = pauseConversationSharesTx(ctx, tx, machine, session, "conversation_cleared")
		return err
	})
	if err == nil && superseded {
		return ErrConversationEpoch
	}
	return err
}

// AcceptIdleConversationSwitch accepts an activated batch operation only while
// no real input needs the first-turn delivery/rollback protocol. The input
// check and outcome share the logical row lock, so an input arriving at the
// boundary is either preserved for that protocol or queued after acceptance.
func (d *DB) AcceptIdleConversationSwitch(ctx context.Context, machine, session, operation string, expectedEpoch int64) (accepted bool, err error) {
	err = conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		var epoch int64
		if err := tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 AND deleted_at IS NULL FOR UPDATE NOWAIT`, machine, session).Scan(&epoch); err != nil {
			return err
		}
		if err := requireNoLiveExecutionLease(ctx, tx, machine, session); err != nil {
			return err
		}
		var phase string
		var recordedExpected int64
		if err := tx.QueryRow(ctx, `SELECT phase,expected_epoch FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3`, machine, session, operation).Scan(&phase, &recordedExpected); err != nil {
			return err
		}
		if phase == "accepted" {
			accepted = true
			return nil
		}
		if phase != "active" || recordedExpected != expectedEpoch || epoch != expectedEpoch+1 {
			return ErrConversationEpoch
		}
		pending, err := conversationInputPending(ctx, tx, machine, session)
		if err != nil || pending {
			return err
		}
		// No input carried the handoff: it stays for the conversation's next one (ConversationPendingHandoff, #14488).
		if err := resolveConversationSwitch(ctx, tx, machine, session, operation, "accepted", "", switchSettlement{keepHandoff: true}); err != nil {
			return err
		}
		accepted = true
		return nil
	})
	return accepted, err
}

// ResolveConversationSwitch is a forward-only outcome. The source is marked for
// closure only after acceptance; a definite rejection restores it at a new epoch.
func (d *DB) ResolveConversationSwitch(ctx context.Context, machine, session, operation, outcome, reason string) error {
	if outcome != "accepted" && outcome != "rejected" && outcome != "in_doubt" {
		return errors.New("invalid switch outcome")
	}
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		return resolveConversationSwitchTx(ctx, tx, machine, session, operation, outcome, reason)
	})
}

func resolveConversationSwitchTx(ctx context.Context, tx pgx.Tx, machine, session, operation, outcome, reason string) error {
	return resolveConversationSwitch(ctx, tx, machine, session, operation, outcome, reason, switchSettlement{})
}

// ResolveConversationPreparation applies a failed or unconfirmed preparation only while the operation still
// owns preparation at its expected epoch. Another manager may have mapped or activated the target during the RPC.
func (d *DB) ResolveConversationPreparation(ctx context.Context, machine, session, operation, outcome, reason string) error {
	if outcome != "rejected" && outcome != "in_doubt" {
		return errors.New("invalid preparation outcome")
	}
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		return resolveConversationSwitch(ctx, tx, machine, session, operation, outcome, reason, switchSettlement{preparationOnly: true})
	})
}

// RejectUnclaimedConversationPreparation rejects a switch preparation only while the operation still owns
// preparation at its expected epoch and no executor has claimed start_claimed yet. If another executor already
// claimed preparation (and may have dispatched assistant.segment.prepare), it returns ErrConversationEpoch.
func (d *DB) RejectUnclaimedConversationPreparation(ctx context.Context, machine, session, operation, reason string) error {
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		return resolveConversationSwitch(ctx, tx, machine, session, operation, "rejected", reason, switchSettlement{preparationOnly: true, unclaimedOnly: true})
	})
}

type switchSettlement struct {
	keepHandoff     bool
	preparationOnly bool
	unclaimedOnly   bool
	manual          bool
}

// An idle acceptance keeps its handoff for the conversation's next input. Accepting a switch discards
// the handoff an earlier idle acceptance kept for the newly retired source.
func resolveConversationSwitch(ctx context.Context, tx pgx.Tx, machine, session, operation, outcome, reason string, settlement switchSettlement) error {
	if err := checkFencedWriterTx(ctx, tx, "logical_conversations"); err != nil {
		return err
	}
	var epoch int64
	if err := tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 AND deleted_at IS NULL FOR UPDATE NOWAIT`, machine, session).Scan(&epoch); err != nil {
		return err
	}
	var source, target, phase string
	var expected int64
	var startClaimed bool
	if err := tx.QueryRow(ctx, `SELECT source_segment,coalesce(target_segment,''),phase,expected_epoch,start_claimed FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3 FOR UPDATE`, machine, session, operation).Scan(&source, &target, &phase, &expected, &startClaimed); err != nil {
		return err
	}
	if settlement.preparationOnly && (epoch != expected || phase != "preparing" && phase != "in_doubt") {
		return ErrConversationEpoch
	}
	if settlement.unclaimedOnly && startClaimed {
		return ErrConversationEpoch
	}
	if phase == outcome {
		return nil
	}
	if phase == "accepted" || phase == "rejected" {
		return ErrConversationEpoch
	}
	activated := phase == "active" || epoch == expected+1
	if activated && outcome == "in_doubt" {
		// A late preparation failure cannot undo activation. The reconciler
		// will observe the activated operation and finish or drain its input.
		return ErrConversationEpoch
	}
	if outcome == "accepted" {
		if !activated || epoch != expected+1 {
			return ErrConversationEpoch
		}
		if _, err := tx.Exec(ctx, `UPDATE conversation_segments SET close_pending=true WHERE id=$1 AND state='retired'`, source); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE conversation_switches SET handoff=NULL WHERE logical_machine=$1 AND logical_session=$2 AND operation_id<>$3 AND phase='accepted' AND handoff IS NOT NULL`, machine, session, operation); err != nil {
			return err
		}
	}
	if outcome == "rejected" {
		if target != "" {
			if _, err := tx.Exec(ctx, `UPDATE conversation_segments SET state='abandoned',frozen_end=0,close_pending=true WHERE id=$1`, target); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE conversation_segments SET state='active',frozen_end=NULL,close_pending=false WHERE id=$1`, source); err != nil {
			return err
		}
		if activated {
			// A definite first-turn refusal delivered no input. Restore its
			// original queue position for the recovered source, never retry
			// an ambiguous delivery on either engine.
			if _, err := tx.Exec(ctx, `UPDATE conversation_inputs SET state='queued' WHERE logical_machine=$1 AND logical_session=$2 AND epoch=$3 AND state='rejected' AND NOT $4::boolean`, machine, session, expected+1, settlement.manual); err != nil {
				return err
			}
			if epoch != expected+1 {
				return ErrConversationEpoch
			}
			// The abandoned target may already have published an empty span or
			// runtime metadata. A restored source can reuse those physical lines;
			// invalidate that projection before clients reconcile its backlog.
			if _, err := tx.Exec(ctx, `UPDATE logical_conversations SET epoch=epoch+1,revision=revision+1,projection_version=projection_version+1,history='logical:'||md5(history||$4||(epoch+1)::text) WHERE machine_id=$1 AND session_id=$2 AND epoch=$3`, machine, session, epoch, operation); err != nil {
				return err
			}
		}
	}
	_, err := tx.Exec(ctx, `UPDATE conversation_switches SET phase=$4,error=$5,handoff=CASE WHEN $4 IN ('accepted','rejected') AND NOT $6::boolean THEN NULL ELSE handoff END,updated_at=now() WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3`, machine, session, operation, outcome, reason, settlement.keepHandoff)
	return err
}

// CancelConversationSwitch settles an operation that has not activated its target as rejected, which keeps the
// source segment active at the same epoch and abandons a prepared target for closure. It cancels nothing and reports
// false once the operation activated, settled, or the conversation moved past expectedEpoch: the logical row lock
// orders it with ActivateConversationSegment, so a concurrent activation either finds the switch rejected or
// wins and is left alone.
func (d *DB) CancelConversationSwitch(ctx context.Context, machine, session, operation string, expectedEpoch int64, reason string) (cancelled bool, err error) {
	err = conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		var epoch int64
		if err := tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 AND deleted_at IS NULL FOR UPDATE NOWAIT`, machine, session).Scan(&epoch); err != nil {
			return err
		}
		if err := requireNoLiveExecutionLease(ctx, tx, machine, session); err != nil {
			return err
		}
		var source, phase string
		var opEpoch int64
		if err := tx.QueryRow(ctx, `SELECT source_segment,phase,expected_epoch FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3`, machine, session, operation).Scan(&source, &phase, &opEpoch); err != nil {
			return err
		}
		if phase != "preparing" && phase != "prepared" && phase != "in_doubt" || opEpoch != expectedEpoch || epoch != expectedEpoch {
			return nil
		}
		var active bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_segments WHERE id=$1 AND state='active')`, source).Scan(&active); err != nil {
			return err
		}
		if !active {
			return nil
		}
		if err := resolveConversationSwitchTx(ctx, tx, machine, session, operation, "rejected", reason); err != nil {
			return err
		}
		cancelled = true
		return nil
	})
	return cancelled, err
}

// NoteConversationSwitchError keeps the latest failure of an operation that has not activated, so the outcome of
// one that never finishes names its real cause. A settled or activated operation keeps its own error.
func (d *DB) NoteConversationSwitchError(ctx context.Context, machine, session, operation, reason string) error {
	return d.fencedWrite(ctx, "logical_conversations", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `UPDATE conversation_switches s SET error=$4 FROM logical_conversations c
		 WHERE s.logical_machine=$1 AND s.logical_session=$2 AND s.operation_id=$3 AND s.phase IN ('preparing','prepared','in_doubt')
		 AND c.machine_id=s.logical_machine AND c.session_id=s.logical_session AND c.epoch=s.expected_epoch`, machine, session, operation, reason)
		return err
	})
}

// FreshSessionBoundary marks a deliberate restart, excluding ordinary execution switches.
type FreshSessionBoundary struct {
	Ordinal   int       `json:"ordinal"`
	AfterSeq  int       `json:"after_seq"`
	Kind      string    `json:"kind"`
	StartedAt time.Time `json:"started_at"`
}

// FreshSessionBoundaries reads the committed offsets, including empty sessions with equal offsets.
// Manual switches are visible on activation. Automatic switches wait for acceptance.
func (d *DB) FreshSessionBoundaries(ctx context.Context, machine, session string, floor, active int) ([]FreshSessionBoundary, error) {
	rows, err := d.pool.Query(ctx, `SELECT seg.ordinal,seg.seq_offset,
	 CASE WHEN req->'auto_fresh_segment' = 'true'::jsonb THEN 'auto' ELSE req->>'carry' END,op.created_at
	 FROM conversation_switches op JOIN conversation_segments seg ON seg.id=op.target_segment
	 CROSS JOIN LATERAL (SELECT convert_from(op.request,'UTF8')::jsonb AS req) AS intent
	 WHERE op.logical_machine=$1 AND op.logical_session=$2
	 AND seg.state IN ('active','retired') AND seg.ordinal > $3 AND seg.ordinal <= $4
	 AND ((op.phase='accepted' AND req->'auto_fresh_segment' = 'true'::jsonb)
	      OR (op.phase IN ('active','accepted') AND req->'fresh_segment' = 'true'::jsonb
	          AND req->>'carry' IN ('reference','summary','none')))
	 ORDER BY seg.ordinal`, machine, session, floor, active)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[FreshSessionBoundary])
}

// LastAutoFreshSegment is the last automatically opened and accepted section still in the visible history.
// Old accepted operations can be identified by a retained batch receipt when the request has no origin marker.
func (d *DB) LastAutoFreshSegment(ctx context.Context, machine, session string, floor, active int, legacyOperations []string) (int, error) {
	var ordinal int
	err := d.pool.QueryRow(ctx, `SELECT COALESCE(MAX(seg.ordinal),0)
	 FROM conversation_switches op JOIN conversation_segments seg ON seg.id=op.target_segment
	 WHERE op.logical_machine=$1 AND op.logical_session=$2 AND op.phase='accepted'
	 AND seg.state IN ('active','retired') AND seg.ordinal > $3 AND seg.ordinal <= $4
	 AND (convert_from(op.request,'UTF8')::jsonb->'auto_fresh_segment' = 'true'::jsonb OR op.operation_id=ANY($5::text[]))`,
		machine, session, floor, active, legacyOperations).Scan(&ordinal)
	return ordinal, err
}

func (d *DB) ConversationSwitch(ctx context.Context, machine, session, operation string) (*ConversationSwitch, error) {
	var op ConversationSwitch
	var raw []byte
	err := d.pool.QueryRow(ctx, `SELECT operation_id,expected_epoch,source_segment,coalesce(target_segment,''),request,phase,error,created_at,updated_at FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3`, machine, session, operation).
		Scan(&op.OperationID, &op.ExpectedEpoch, &op.SourceSegment, &op.TargetSegment, &raw, &op.Phase, &op.Error, &op.CreatedAt, &op.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	op.Request = json.RawMessage(raw)
	return &op, err
}

// EquivalentSourceHistory reports whether two source history tokens describe the same
// structural transcript lineage. Runtimes may append transport-only observation suffixes
// (a native-error probe, native-read failure or auto-refusal notice) without a branch
// switch, rewind, truncation or prefix rewrite; those suffixes never justify invalidating
// earlier segments or the logical conversation's verified prefix.
//
// Two suffixes stay structural. Older JS Antigravity nodes encode their unsafe same-index
// rewrite generation in ":revision:<hash>" (":rewrite:<hash>" was introduced later), so a
// changed revision hash can be a real content rewrite that must rotate projection_version
// and logical history for rolling upgrades. A ":wake:<hash>" suffix marks a visible wake
// notice in the transcript, so a wake change must rotate too rather than be dropped as a
// transport-only refresh.
func EquivalentSourceHistory(previous, current string) bool {
	if previous == current {
		return true
	}
	return sourceHistoryStructuralKey(previous) == sourceHistoryStructuralKey(current)
}

func sourceHistoryStructuralKey(history string) string {
	if !strings.Contains(history, ":") {
		return history
	}
	parts := strings.Split(history, ":")
	out := make([]string, 0, len(parts))
	for i := 0; i < len(parts); i++ {
		switch parts[i] {
		case "native-errors", "auto-refusal":
			if i+1 < len(parts) {
				i++
			}
		case "native-read-failed":
		default:
			out = append(out, parts[i])
		}
	}
	return strings.Join(out, ":")
}

// ObserveConversationSource records a segment's source history generation. A structural
// change rotates the logical conversation history and projection version; an equivalent
// transport-only token update records the new literal token and revision while preserving
// the conversation's stable prefix and every frozen segment.
func (d *DB) ObserveConversationSource(ctx context.Context, machine, session, history string) error {
	return d.observeConversationSource(ctx, machine, session, history)
}

// ObserveConversationSourceEquivalent is the narrow counterpart used by read paths that
// already observed an equivalent source history token: it records the literal token for
// active segments without rotating history or invalidating frozen segments.
func (d *DB) ObserveConversationSourceEquivalent(ctx context.Context, machine, session, history string) error {
	return d.observeConversationSource(ctx, machine, session, history)
}

func (d *DB) observeConversationSource(ctx context.Context, machine, session, history string) error {
	if history == "" {
		return errors.New("missing source generation")
	}
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		c, err := readLogicalConversation(ctx, tx, machine, session)
		if err != nil || c == nil {
			return err
		}
		for _, seg := range c.Segments {
			if seg.MachineID == machine && seg.SessionID == session && seg.SourceHistory == history {
				return nil
			}
		}
		var epoch int64
		if err = tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 FOR UPDATE NOWAIT`, c.MachineID, c.SessionID).Scan(&epoch); err != nil {
			return err
		}
		var id, old, state string
		var frozenEnd *int
		if err = tx.QueryRow(ctx, `SELECT id,source_history,state,frozen_end FROM conversation_segments WHERE machine_id=$1 AND session_id=$2 FOR UPDATE NOWAIT`, machine, session).Scan(&id, &old, &state, &frozenEnd); err != nil {
			return err
		}
		if old == history {
			return nil
		}
		if old != "" && EquivalentSourceHistory(old, history) {
			if frozenEnd != nil {
				// A retired frozen segment's pinned generation is immutable; an equivalent
				// transport-only token update must not rewrite it or invalidate the prefix.
				return nil
			}
			if state != "abandoned" && state != "prepared" {
				if _, err = tx.Exec(ctx, `UPDATE logical_conversations SET revision=revision+1 WHERE machine_id=$1 AND session_id=$2`, c.MachineID, c.SessionID); err != nil {
					return err
				}
			}
			_, err = tx.Exec(ctx, `UPDATE conversation_segments SET source_history=$3 WHERE machine_id=$1 AND session_id=$2`, machine, session, history)
			return err
		}
		if old != "" && state != "abandoned" && state != "prepared" {
			if _, err = tx.Exec(ctx, `UPDATE logical_conversations SET projection_version=projection_version+1,revision=revision+1,history='logical:'||md5(history||$3||$4||(projection_version+1)::text) WHERE machine_id=$1 AND session_id=$2`, c.MachineID, c.SessionID, id, history); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE conversation_segments SET source_history=$3 WHERE machine_id=$1 AND session_id=$2`, machine, session, history)
		return err
	})
}

func (d *DB) ConversationSegmentClosed(ctx context.Context, id string) error {
	return d.fencedWrite(ctx, "logical_conversations", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `UPDATE conversation_segments SET close_pending=false WHERE id=$1 AND state IN ('retired','abandoned')`, id)
		return err
	})
}

func (d *DB) ObserveConversationRevision(ctx context.Context, machine, session string, revision int64) error {
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		c, err := readLogicalConversation(ctx, tx, machine, session)
		if err != nil || c == nil {
			return err
		}
		for _, seg := range c.Segments {
			if seg.MachineID == machine && seg.SessionID == session && seg.SourceRevision == revision {
				return nil
			}
		}
		var epoch int64
		if err = tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 FOR UPDATE NOWAIT`, c.MachineID, c.SessionID).Scan(&epoch); err != nil {
			return err
		}
		var old int64
		var state string
		if err = tx.QueryRow(ctx, `SELECT source_revision,state FROM conversation_segments WHERE machine_id=$1 AND session_id=$2`, machine, session).Scan(&old, &state); err != nil {
			return err
		}
		if old == revision {
			return nil
		}
		if state == "active" {
			if _, err = tx.Exec(ctx, `UPDATE logical_conversations SET revision=greatest(revision+1,$3) WHERE machine_id=$1 AND session_id=$2`, c.MachineID, c.SessionID, revision); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE conversation_segments SET source_revision=$3 WHERE machine_id=$1 AND session_id=$2`, machine, session, revision)
		return err
	})
}

type ConversationInput struct {
	ClientMsgID      string          `json:"client_msg_id"`
	Position         int64           `json:"position"`
	Epoch            int64           `json:"epoch"`
	Payload          json.RawMessage `json:"-"`
	State            string          `json:"state"`
	DispatchSegment  string          `json:"dispatch_segment"`
	DispatchMachine  string          `json:"dispatch_machine"`
	DispatchSession  string          `json:"dispatch_session"`
	DispatchEpoch    int64           `json:"dispatch_epoch"`
	Version          int64           `json:"version"`
	BlockedReason    string          `json:"blocked_reason,omitempty"`
	LastReconciledAt *time.Time      `json:"last_reconciled_at"`
	// ClaimedAt starts the attempt's delivery deadline (conversation_input_deadline.go). It is
	// not part of the CAS tuple: the attempt version already names exactly one claim.
	ClaimedAt time.Time `json:"claimed_at,omitzero"`
}

type conversationInputIdentityKey struct{}

// WithConversationInputIdentity binds the receipt digest for one enqueue. The
// queued payload still carries dispatch policy that can change between attempts.
func WithConversationInputIdentity(ctx context.Context, canonical json.RawMessage) context.Context {
	return context.WithValue(ctx, conversationInputIdentityKey{}, sha256.Sum256(canonical))
}

// Enqueue is idempotent by the original client message ID, not its text.
func (d *DB) EnqueueConversationInput(ctx context.Context, machine, session, id string, epoch int64, payload json.RawMessage) error {
	if id == "" || len(id) > 512 || len(payload) > 1048576 || !json.Valid(payload) {
		return errors.New("invalid conversation input")
	}
	digest, ok := ctx.Value(conversationInputIdentityKey{}).([sha256.Size]byte)
	if !ok {
		digest = sha256.Sum256(payload)
	}
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		var current int64
		if err := tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 AND deleted_at IS NULL FOR SHARE`, machine, session).Scan(&current); err != nil {
			return err
		}
		if current != epoch {
			return ErrConversationEpoch
		}
		_, err := tx.Exec(ctx, `INSERT INTO conversation_inputs(logical_machine,logical_session,client_msg_id,epoch,payload,payload_hash) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, machine, session, id, epoch, []byte(payload), digest[:])
		if err != nil {
			return err
		}
		var old []byte
		if err = tx.QueryRow(ctx, `SELECT payload_hash FROM conversation_inputs WHERE logical_machine=$1 AND logical_session=$2 AND client_msg_id=$3`, machine, session, id).Scan(&old); err != nil {
			return err
		}
		if !bytes.Equal(old, digest[:]) {
			return ErrMessageIdentityReused
		}
		return nil
	})
}

// A terminal receipt survives payload cleanup and later engine switches. Matching
// a previous input never replays it on a different physical engine.
func (d *DB) ConversationInputReceipt(ctx context.Context, machine, session, id string, payload json.RawMessage) (string, error) {
	var hash []byte
	var state string
	err := d.pool.QueryRow(ctx, `SELECT payload_hash,state FROM conversation_inputs WHERE logical_machine=$1 AND logical_session=$2 AND client_msg_id=$3`, machine, session, id).Scan(&hash, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(payload)
	if !bytes.Equal(hash, digest[:]) {
		return "", ErrMessageIdentityReused
	}
	return state, nil
}

// Claim exactly one queue head. A sending/in-doubt head fences later input until
// reconciled: process restarts cannot blindly repeat an ambiguous model turn.
func (d *DB) ClaimConversationInput(ctx context.Context, machine, session string, epoch int64) (*ConversationInput, error) {
	pending, err := conversationInputPending(ctx, d.pool, machine, session)
	if err != nil || !pending {
		return nil, err
	}
	var out *ConversationInput
	err = conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockConversationRootForDelivery(ctx, tx, machine, session); err != nil {
			return err
		}
		var current int64
		if err := tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 AND deleted_at IS NULL FOR UPDATE NOWAIT`, machine, session).Scan(&current); err != nil {
			return err
		}
		if current != epoch {
			return ErrConversationEpoch
		}
		var phase string
		err := tx.QueryRow(ctx, `SELECT phase FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND phase IN ('preparing','prepared','active','in_doubt')`, machine, session).Scan(&phase)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err == nil && phase != "active" {
			return nil
		}
		var row ConversationInput
		var raw []byte
		err = tx.QueryRow(ctx, `SELECT client_msg_id,position,epoch,payload,state FROM conversation_inputs WHERE logical_machine=$1 AND logical_session=$2 AND state IN ('queued','sending','in_doubt') ORDER BY position LIMIT 1 FOR UPDATE NOWAIT`, machine, session).
			Scan(&row.ClientMsgID, &row.Position, &row.Epoch, &raw, &row.State)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if row.State != "queued" {
			return nil
		}
		// Claim owns the root lock: target identity is immutable before the first RPC,
		// including a crash between claim and dispatch. Never derive it from active later.
		if err = tx.QueryRow(ctx, `SELECT id,machine_id,session_id FROM conversation_segments WHERE logical_machine=$1 AND logical_session=$2 AND state='active'`, machine, session).Scan(&row.DispatchSegment, &row.DispatchMachine, &row.DispatchSession); err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, `UPDATE conversation_inputs SET state='sending',epoch=$4,dispatch_segment=$5,dispatch_machine=$6,dispatch_session=$7,dispatch_epoch=$4,delivery_version=delivery_version+1,blocked_reason='',last_reconciled_at=NULL,claimed_at=now(),expired_at=NULL WHERE logical_machine=$1 AND logical_session=$2 AND client_msg_id=$3 RETURNING delivery_version,claimed_at`, machine, session, row.ClientMsgID, epoch, row.DispatchSegment, row.DispatchMachine, row.DispatchSession).Scan(&row.Version, &row.ClaimedAt); err != nil {
			return err
		}
		row.DispatchEpoch = epoch
		row.Payload = json.RawMessage(raw)
		row.State = "sending"
		row.Epoch = epoch
		out = &row
		return nil
	})
	return out, err
}

// RequeueConversationInput is only for a live manager that proves it never
// attempted the input RPC. A sending row left by a crash remains ambiguous and
// must use a positive runtime receipt instead. The epoch fences stale cleanup.
func (d *DB) RequeueConversationInput(ctx context.Context, machine, session, id string, epoch int64, operation string) error {
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		return requeueConversationInputTx(ctx, tx, machine, session, id, epoch, operation)
	})
}

func (d *DB) RequeueClaimedConversationInput(ctx context.Context, machine, session string, epoch int64, input ConversationInput, operation string) error {
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockConversationDelivery(ctx, tx, machine, session, epoch, input); err != nil {
			return err
		}
		return requeueConversationInputTx(ctx, tx, machine, session, input.ClientMsgID, epoch, operation)
	})
}

func requeueConversationInputTx(ctx context.Context, tx pgx.Tx, machine, session, id string, epoch int64, operation string) error {
	var current int64
	if err := tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 AND deleted_at IS NULL FOR UPDATE NOWAIT`, machine, session).Scan(&current); err != nil {
		return err
	}
	if current != epoch {
		return ErrConversationEpoch
	}
	tag, err := tx.Exec(ctx, `UPDATE conversation_inputs SET state='queued',dispatch_segment='',dispatch_machine='',dispatch_session='',dispatch_epoch=0,delivery_version=delivery_version+1 WHERE logical_machine=$1 AND logical_session=$2 AND client_msg_id=$3 AND epoch=$4 AND state='sending'`, machine, session, id, epoch)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrConversationEpoch
	}
	if operation != "" {
		return resolveConversationSwitchTx(ctx, tx, machine, session, operation, "rejected", "input refused before dispatch")
	}
	return nil
}

// ResolveConversationDelivery commits the physical input receipt and its first-
// turn switch outcome together. No second manager can release the next queued
// input on a rejected target between these two state transitions.
func (d *DB) ResolveConversationDelivery(ctx context.Context, machine, session, id string, epoch int64, operation, outcome string) error {
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		return resolveConversationDeliveryTx(ctx, tx, machine, session, id, epoch, operation, outcome)
	})
}

func (d *DB) ResolveClaimedConversationDelivery(ctx context.Context, machine, session string, epoch int64, input ConversationInput, operation, outcome string) error {
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		if err := lockConversationRootForDelivery(ctx, tx, machine, session); err != nil {
			return err
		}
		if err := lockConversationDelivery(ctx, tx, machine, session, epoch, input); err != nil {
			return err
		}
		if outcome == ConversationDeliveryStartupRefused {
			if input.Epoch != epoch || input.DispatchEpoch != epoch {
				return ErrConversationEpoch
			}
			// Keep the failed input out of the queue while preserving its payload for the owner's retry or delete.
			if _, err := tx.Exec(ctx, `UPDATE conversation_inputs SET state='expired',expired_at=now(),blocked_reason=$4,last_reconciled_at=now(),delivery_version=delivery_version+1 WHERE logical_machine=$1 AND logical_session=$2 AND client_msg_id=$3`, machine, session, input.ClientMsgID, outcome); err != nil {
				return err
			}
			if operation != "" {
				return resolveConversationDeliverySwitchTx(ctx, tx, machine, session, input.ClientMsgID, epoch, operation, "rejected")
			}
			return nil
		}
		return resolveConversationDeliveryTx(ctx, tx, machine, session, input.ClientMsgID, epoch, operation, outcome)
	})
}

func resolveConversationDeliveryTx(ctx context.Context, tx pgx.Tx, machine, session, id string, epoch int64, operation, outcome string) error {
	if outcome != "accepted" && outcome != "rejected" && outcome != "in_doubt" {
		return errors.New("invalid input outcome")
	}
	var current int64
	if err := tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 AND deleted_at IS NULL FOR UPDATE NOWAIT`, machine, session).Scan(&current); err != nil {
		return err
	}
	if current != epoch {
		return ErrConversationEpoch
	}
	tag, err := tx.Exec(ctx, `UPDATE conversation_inputs SET state=$4,delivery_version=delivery_version+1 WHERE logical_machine=$1 AND logical_session=$2 AND client_msg_id=$3 AND epoch=$5 AND dispatch_epoch=$5 AND state IN ('sending','in_doubt')`, machine, session, id, outcome, epoch)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		var state string
		var inputEpoch int64
		if err := tx.QueryRow(ctx, `SELECT state,epoch FROM conversation_inputs WHERE logical_machine=$1 AND logical_session=$2 AND client_msg_id=$3`, machine, session, id).Scan(&state, &inputEpoch); err != nil {
			return err
		}
		if state != outcome || inputEpoch != epoch {
			return ErrConversationEpoch
		}
	}
	if operation != "" && outcome != "in_doubt" {
		if err := resolveConversationDeliverySwitchTx(ctx, tx, machine, session, id, epoch, operation, outcome); err != nil {
			return err
		}
	}
	if outcome == "accepted" {
		// The input carried the handoff an idle acceptance kept (drainLogicalInput attaches it): it is used up.
		if _, err := tx.Exec(ctx, `UPDATE conversation_switches SET handoff=NULL WHERE logical_machine=$1 AND logical_session=$2 AND phase='accepted' AND handoff IS NOT NULL AND target_segment=(SELECT dispatch_segment FROM conversation_inputs WHERE logical_machine=$1 AND logical_session=$2 AND client_msg_id=$3)`, machine, session, id); err != nil {
			return err
		}
	}
	// A rejected first input can have been requeued by rollback above. Keep
	// that payload; only terminal states may discard content/provenance.
	_, err = tx.Exec(ctx, `UPDATE conversation_inputs SET payload='{}'::bytea WHERE logical_machine=$1 AND logical_session=$2 AND client_msg_id=$3 AND state IN ('accepted','rejected')`, machine, session, id)
	return err
}

// Resolve the switch only if it owns this input's dispatch, in the same transaction as the input's outcome.
func resolveConversationDeliverySwitchTx(ctx context.Context, tx pgx.Tx, machine, session, id string, epoch int64, operation, outcome string) error {
	var owns bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_switches w JOIN conversation_inputs i ON i.logical_machine=w.logical_machine AND i.logical_session=w.logical_session AND i.dispatch_segment=w.target_segment AND i.dispatch_epoch=w.expected_epoch+1 WHERE w.logical_machine=$1 AND w.logical_session=$2 AND w.operation_id=$3 AND i.client_msg_id=$4 AND i.dispatch_epoch=$5)`, machine, session, operation, id, epoch).Scan(&owns); err != nil {
		return err
	}
	if !owns {
		return ErrConversationEpoch
	}
	return resolveConversationSwitchTx(ctx, tx, machine, session, operation, outcome, "")
}

func (d *DB) ResolveConversationInput(ctx context.Context, machine, session, id, state string) error {
	if state != "accepted" && state != "rejected" && state != "in_doubt" {
		return errors.New("invalid input outcome")
	}
	return d.fencedWrite(ctx, "logical_conversations", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `UPDATE conversation_inputs SET state=$4,payload=CASE WHEN $4='accepted' THEN '{}'::bytea ELSE payload END WHERE logical_machine=$1 AND logical_session=$2 AND client_msg_id=$3 AND state IN ('sending','in_doubt')`, machine, session, id, state)
		return err
	})
}

type ConversationInteractionRoute struct {
	MachineID, SessionID, PhysicalMachine, PhysicalSession string
	Epoch                                                  int64
}

func (d *DB) PutConversationInteraction(ctx context.Context, id, machine, session, physicalMachine, physicalSession string, epoch int64) error {
	err := d.fencedWrite(ctx, "logical_conversations", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `INSERT INTO conversation_interaction_routes(interaction_id,logical_machine,logical_session,machine_id,session_id,epoch)
		 VALUES($1,$2,$3,$4,$5,$6)
		 ON CONFLICT (interaction_id) DO UPDATE SET pending = true
		 WHERE conversation_interaction_routes.logical_machine = EXCLUDED.logical_machine
		   AND conversation_interaction_routes.logical_session = EXCLUDED.logical_session
		   AND conversation_interaction_routes.machine_id = EXCLUDED.machine_id
		   AND conversation_interaction_routes.session_id = EXCLUDED.session_id
		   AND conversation_interaction_routes.epoch = EXCLUDED.epoch`, id, machine, session, physicalMachine, physicalSession, epoch)
		return err
	})
	if err != nil {
		return err
	}
	old, err := d.ConversationInteraction(ctx, id)
	if err != nil {
		return err
	}
	if old == nil || old.MachineID != machine || old.SessionID != session || old.PhysicalMachine != physicalMachine || old.PhysicalSession != physicalSession || old.Epoch != epoch {
		return ErrConversationEpoch
	}
	return nil
}

func (d *DB) ConversationInteraction(ctx context.Context, id string) (*ConversationInteractionRoute, error) {
	if d.sets&ManagerSet == 0 {
		return nil, nil
	}
	r := &ConversationInteractionRoute{}
	err := d.pool.QueryRow(ctx, `SELECT logical_machine,logical_session,machine_id,session_id,epoch FROM conversation_interaction_routes WHERE interaction_id=$1`, id).
		Scan(&r.MachineID, &r.SessionID, &r.PhysicalMachine, &r.PhysicalSession, &r.Epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return r, err
}

func (d *DB) PutConversationHandoff(ctx context.Context, machine, session, operation string, raw json.RawMessage) error {
	if !json.Valid(raw) || len(raw) > 262144 {
		return errors.New("invalid conversation handoff")
	}
	return d.fencedWrite(ctx, "logical_conversations", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `UPDATE conversation_switches SET handoff=coalesce(handoff,$4),updated_at=now() WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3 AND phase='preparing'`, machine, session, operation, []byte(raw))
		return err
	})
}

// ConversationPendingHandoff is the handoff an idle acceptance kept for segment, the conversation's active one: the
// next input the conversation is sent carries it, and its acceptance discards it (#14488). Nil when there is none.
func (d *DB) ConversationPendingHandoff(ctx context.Context, machine, session, segment string) (json.RawMessage, error) {
	var raw []byte
	err := d.pool.QueryRow(ctx, `SELECT handoff FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND target_segment=$3 AND phase='accepted' AND handoff IS NOT NULL ORDER BY updated_at DESC LIMIT 1`, machine, session, segment).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return json.RawMessage(raw), err
}

// ClearConversationPreparedSupervision settles the policy used by an accepted direct input without a queue receipt.
func (d *DB) ClearConversationPreparedSupervision(ctx context.Context, machine, session, segment string) error {
	return d.fencedWrite(ctx, "logical_conversations", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `UPDATE conversation_switches SET handoff=convert_to((convert_from(handoff,'UTF8')::jsonb - 'prepared_supervision')::text,'UTF8')
		 WHERE logical_machine=$1 AND logical_session=$2 AND target_segment=$3 AND phase='accepted'
		 AND convert_from(handoff,'UTF8')::jsonb ? 'prepared_supervision'`, machine, session, segment)
		return err
	})
}

func (d *DB) ConversationPreparation(ctx context.Context, machine, session, operation string) (json.RawMessage, bool, error) {
	var raw []byte
	var claimed bool
	err := d.pool.QueryRow(ctx, `SELECT handoff,start_claimed FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3`, machine, session, operation).Scan(&raw, &claimed)
	return json.RawMessage(raw), claimed, err
}

// ClaimConversationPreparation saves the policy sent by the winning preparation alongside its first-turn handoff.
// A retry can recover the prepared session without guessing which policy its preparation saw.
func (d *DB) ClaimConversationPreparation(ctx context.Context, machine, session, operation, policy string) (bool, error) {
	var claimed bool
	err := d.fencedWrite(ctx, "logical_conversations", func(ctx context.Context, q writerFenceQuerier) error {
		tag, err := q.Exec(ctx, `UPDATE conversation_switches SET start_claimed=true,updated_at=now(),
		 handoff=CASE WHEN $4::text='' AND NOT (convert_from(handoff,'UTF8')::jsonb ? 'prepared_supervision') THEN handoff
		 ELSE convert_to(((convert_from(handoff,'UTF8')::jsonb - 'prepared_supervision') ||
		 jsonb_strip_nulls(jsonb_build_object('prepared_supervision',NULLIF($4::text,''))))::text,'UTF8') END
		 WHERE logical_machine=$1 AND logical_session=$2 AND operation_id=$3 AND phase='preparing' AND handoff IS NOT NULL AND NOT start_claimed`,
			machine, session, operation, policy)
		if err != nil {
			return err
		}
		claimed = tag.RowsAffected() == 1
		return nil
	})
	return claimed, err
}

// ConversationPreparedSession returns a saved positive receipt for a current preparation,
// or an empty session if the node must be consulted. PrepareConversationSegment checks
// the epoch again under the row lock when mapping either receipt.
func (d *DB) ConversationPreparedSession(ctx context.Context, machine, session, operation, targetMachine string, epoch int64) (string, error) {
	var target string
	err := d.pool.QueryRow(ctx, `SELECT coalesce(p.session_id,'')
	 FROM conversation_switches s
	 JOIN logical_conversations c ON c.machine_id=s.logical_machine AND c.session_id=s.logical_session
	 LEFT JOIN conversation_prepared_candidates p ON p.logical_machine=s.logical_machine AND p.logical_session=s.logical_session
	 AND p.operation_id=s.operation_id AND p.machine_id=$4
	 WHERE s.logical_machine=$1 AND s.logical_session=$2 AND s.operation_id=$3
	 AND c.epoch=$5 AND c.deleted_at IS NULL AND s.expected_epoch=c.epoch AND s.phase IN ('preparing','in_doubt')
	 ORDER BY p.session_id LIMIT 1`, machine, session, operation, targetMachine, epoch).Scan(&target)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrConversationEpoch
	}
	return target, err
}

func (d *DB) ConversationClosures(ctx context.Context) ([][2]string, error) {
	rows, err := d.pool.Query(ctx, `SELECT machine_id,session_id FROM conversation_segment_closures ORDER BY machine_id,session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out [][2]string
	for rows.Next() {
		var k [2]string
		if err := rows.Scan(&k[0], &k[1]); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}
func (d *DB) ConversationClosureDone(ctx context.Context, machine, session string) error {
	return d.fencedWrite(ctx, "logical_conversations", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `DELETE FROM conversation_segment_closures WHERE machine_id=$1 AND session_id=$2`, machine, session)
		return err
	})
}

func (d *DB) ConversationInputPending(ctx context.Context, machine, session string) (bool, error) {
	return conversationInputPending(ctx, d.pool, machine, session)
}

// ConversationsWithPendingInput is every logical conversation, by machine and session, for which ConversationInputPending
// is true, in one read (the conversation_inputs_undelivered index covers it) instead of one for each conversation (#22290).
func (d *DB) ConversationsWithPendingInput(ctx context.Context) (map[[2]string]bool, error) {
	out := map[[2]string]bool{}
	if d.sets&ManagerSet == 0 {
		return out, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT DISTINCT logical_machine,logical_session FROM conversation_inputs WHERE state IN ('queued','sending','in_doubt')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k [2]string
		if err := rows.Scan(&k[0], &k[1]); err != nil {
			return nil, err
		}
		out[k] = true
	}
	return out, rows.Err()
}

// MarkConversationSegmentDispatched records durable dispatch evidence on segment
// before any physical send RPC is attempted on a non-root segment.
func (d *DB) MarkConversationSegmentDispatched(ctx context.Context, machine, session, segment string) error {
	if d.sets&ManagerSet == 0 {
		return errors.New("manager database unavailable")
	}
	var affected int64
	err := d.fencedWrite(ctx, "logical_conversations", func(ctx context.Context, q writerFenceQuerier) error {
		tag, err := q.Exec(ctx, `UPDATE conversation_segments SET dispatched=true WHERE id=$1 AND logical_machine=$2 AND logical_session=$3 AND state='active'`, segment, machine, session)
		if err != nil {
			return err
		}
		affected = tag.RowsAffected()
		return nil
	})
	if err != nil {
		return err
	}
	if affected != 1 {
		return ErrConversationEpoch
	}
	return nil
}

// ConversationSegmentDispatched reports whether segment has any durable dispatch
// evidence (a direct send marker, or any sending/in_doubt/accepted input since
// activation), or whether the segment or its activation switch cannot be verified.
func (d *DB) ConversationSegmentDispatched(ctx context.Context, machine, session, segment string) (bool, error) {
	if d.sets&ManagerSet == 0 {
		return true, nil
	}
	var dispatched bool
	err := d.pool.QueryRow(ctx, `SELECT
		NOT EXISTS(SELECT 1 FROM conversation_segments WHERE id=$3 AND logical_machine=$1 AND logical_session=$2)
		OR EXISTS(SELECT 1 FROM conversation_segments WHERE id=$3 AND logical_machine=$1 AND logical_session=$2 AND dispatched)
		OR EXISTS(SELECT 1 FROM conversation_inputs WHERE logical_machine=$1 AND logical_session=$2 AND state IN ('sending','in_doubt'))
		OR NOT EXISTS(SELECT 1 FROM conversation_switches WHERE logical_machine=$1 AND logical_session=$2 AND target_segment=$3)
		OR EXISTS(
			SELECT 1 FROM conversation_inputs i
			JOIN conversation_switches s
				ON s.logical_machine=i.logical_machine AND s.logical_session=i.logical_session
			WHERE s.logical_machine=$1 AND s.logical_session=$2 AND s.target_segment=$3
				AND i.epoch >= s.expected_epoch + 1
				AND i.state IN ('sending', 'in_doubt', 'accepted')
		)`, machine, session, segment).Scan(&dispatched)
	return dispatched, err
}

func conversationInputPending(ctx context.Context, q conversationQuerier, machine, session string) (bool, error) {
	var pending bool
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM conversation_inputs WHERE logical_machine=$1 AND logical_session=$2 AND state IN ('queued','sending','in_doubt'))`, machine, session).Scan(&pending)
	return pending, err
}

func (d *DB) FinishConversationInteraction(ctx context.Context, id string) error {
	if d.sets&ManagerSet == 0 {
		return nil
	}
	return d.fencedWrite(ctx, "logical_conversations", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `UPDATE conversation_interaction_routes SET pending=false WHERE interaction_id=$1`, id)
		return err
	})
}

// conversationTransaction runs fn in one transaction; fn's ctx is the transaction's, so a query through d on it is
// counted as a re-entrant acquire (guardedpool.go).
func conversationTransaction(ctx context.Context, d *DB, fn func(context.Context, pgx.Tx) error) error {
	return rowLockedOr(d.fencedWriteTx(ctx, "logical_conversations", fn))
}

// PickVersion identifies the last write, including a clear. Only a switch
// carries an operation ID. Revision zero is an unversioned conversation.
type PickVersion struct {
	Revision    int64
	OperationID string
	Level       proto.SwitchLevel
	SegmentID   string
	Epoch       int64
}

func (d *DB) ConversationPickVersion(ctx context.Context, machine, session string) (PickVersion, error) {
	var v PickVersion
	err := d.pool.QueryRow(ctx, `SELECT revision,operation_id,switch_level,segment_id,epoch FROM conversation_pick_versions
	 WHERE machine_id=$1 AND session_id=$2`, machine, session).Scan(&v.Revision, &v.OperationID, &v.Level, &v.SegmentID, &v.Epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return PickVersion{}, nil
	}
	return v, err
}

// A return always starts from a versioned pick. Lock it until admission or
// activation commits, including when the source still uses the original book.
func checkPickRevision(ctx context.Context, tx pgx.Tx, machine, session string, expected *int64) error {
	if expected == nil {
		return nil
	}
	var revision int64
	err := tx.QueryRow(ctx, `SELECT revision FROM conversation_pick_versions WHERE machine_id=$1 AND session_id=$2 FOR UPDATE NOWAIT`, machine, session).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && revision != *expected {
		return ErrConversationEpoch
	}
	return err
}

func recordInPlacePick(ctx context.Context, tx pgx.Tx, machine, session, segment string, epoch int64, sw *PickVersion) error {
	v := PickVersion{SegmentID: segment, Epoch: epoch}
	if sw != nil {
		if sw.Epoch != epoch || sw.SegmentID != segment {
			return ErrConversationEpoch
		}
		v = *sw
	}
	return recordPick(ctx, tx, machine, session, v)
}

func recordPick(ctx context.Context, tx pgx.Tx, machine, session string, v PickVersion) error {
	var revision int64
	err := tx.QueryRow(ctx, `INSERT INTO conversation_pick_versions(machine_id,session_id,revision,operation_id,switch_level,segment_id,epoch)
	 VALUES($1,$2,1,$3,$4,$5,$6) ON CONFLICT (machine_id,session_id) DO UPDATE SET
	 revision=conversation_pick_versions.revision+1, operation_id=$3,switch_level=$4,segment_id=$5,epoch=$6 RETURNING revision`,
		machine, session, v.OperationID, v.Level, v.SegmentID, v.Epoch).Scan(&revision)
	// The caller rolls back both writes if a newer choice got here first.
	if err == nil && v.Level != proto.SwitchHandoff && v.OperationID != "" && revision != v.Revision+1 {
		return ErrConversationEpoch
	}
	return err
}

const ModelPicksKey = "assistant.model_picks"

// PutOriginalConversationPick keeps the existing settings format. A reset
// removes the pick from the book and advances the same conversation's revision.
func (d *DB) PutOriginalConversationPick(ctx context.Context, machine, session string, book json.RawMessage, sw *PickVersion) error {
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		if err := conversationAvailableTx(ctx, tx, machine, session); err != nil {
			return err
		}
		if _, err := d.updateSettingTx(ctx, tx, ModelPicksKey, func(json.RawMessage) (json.RawMessage, error) { return book, nil }); err != nil {
			return err
		}
		var segment string
		var ordinal int
		epoch := int64(1)
		err := tx.QueryRow(ctx, `SELECT s.id, s.ordinal, c.epoch FROM logical_conversations c JOIN conversation_segments s ON
		 s.logical_machine=c.machine_id AND s.logical_session=c.session_id AND s.state='active'
		 WHERE c.machine_id=$1 AND c.session_id=$2 FOR UPDATE OF c NOWAIT`, machine, session).Scan(&segment, &ordinal, &epoch)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if ordinal > 1 {
			return ErrConversationEpoch
		}
		return recordInPlacePick(ctx, tx, machine, session, segment, epoch, sw)
	})
}

// ConversationPick is what a logical conversation's active segment is set to run on: the spec (runtime, channel, model,
// effort) and the launcher alias that runs it.
type ConversationPick struct {
	Launcher, Runtime, Channel, Model, Effort string
	Switch                                    *PickVersion
}

func (d *DB) SetConversationPick(ctx context.Context, machine, session string, epoch int64, pick ConversationPick) error {
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		var current int64
		if err := tx.QueryRow(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 AND deleted_at IS NULL FOR UPDATE NOWAIT`, machine, session).Scan(&current); err != nil {
			return err
		}
		if epoch != current {
			return ErrConversationEpoch
		}
		var segment string
		if err := tx.QueryRow(ctx, `UPDATE conversation_segments SET launcher=$3,model=$4,effort=$5,runtime=$6,channel=$7 WHERE logical_machine=$1 AND logical_session=$2 AND state='active' RETURNING id`,
			machine, session, pick.Launcher, pick.Model, pick.Effort, pick.Runtime, pick.Channel).Scan(&segment); err != nil {
			return err
		}
		return recordInPlacePick(ctx, tx, machine, session, segment, epoch, pick.Switch)
	})
}

type ConversationPreparedCandidate struct{ MachineID, SessionID, LogicalMachine, LogicalSession, OperationID string }

func (d *DB) RecordConversationPreparedCandidate(ctx context.Context, c ConversationPreparedCandidate) error {
	return d.fencedWrite(ctx, "logical_conversations", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `INSERT INTO conversation_prepared_candidates(machine_id,session_id,logical_machine,logical_session,operation_id) VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, c.MachineID, c.SessionID, c.LogicalMachine, c.LogicalSession, c.OperationID)
		return err
	})
}
func (d *DB) ConversationPreparedCandidates(ctx context.Context) ([]ConversationPreparedCandidate, error) {
	rows, err := d.pool.Query(ctx, `SELECT machine_id,session_id,logical_machine,logical_session,operation_id FROM conversation_prepared_candidates`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConversationPreparedCandidate
	for rows.Next() {
		var c ConversationPreparedCandidate
		if err = rows.Scan(&c.MachineID, &c.SessionID, &c.LogicalMachine, &c.LogicalSession, &c.OperationID); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
func (d *DB) ConversationPreparedCandidateDone(ctx context.Context, machine, session string) error {
	return d.fencedWrite(ctx, "logical_conversations", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `DELETE FROM conversation_prepared_candidates WHERE machine_id=$1 AND session_id=$2`, machine, session)
		return err
	})
}

// The caller holds a control execution lease (#18578) through the physical
// acknowledgement and this write, and the write is a compare-and-set on the epoch.
// It never locks the root row or changes execution authority; activation remains
// fenced by the lease and deletion wins.
func (d *DB) SetConversationSegmentModes(ctx context.Context, machine, session string, epoch int64, id string, model, effort, mode *string) error {
	return conversationTransaction(ctx, d, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE conversation_segments s SET model=coalesce($5,model),effort=coalesce($6,effort),permission_mode=coalesce($7,permission_mode)
 WHERE s.id=$4 AND s.logical_machine=$1 AND s.logical_session=$2 AND s.state='active' AND EXISTS(SELECT 1 FROM logical_conversations c WHERE c.machine_id=$1 AND c.session_id=$2 AND c.epoch=$3 AND c.deleted_at IS NULL)`, machine, session, epoch, id, model, effort, mode)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrConversationEpoch
		}
		if model == nil && effort == nil && mode == nil {
			return nil
		}
		return recordPick(ctx, tx, machine, session, PickVersion{SegmentID: id, Epoch: epoch})
	})
}

func (d *DB) ReserveConversationInteraction(ctx context.Context, ix proto.Interaction, machine, session, physicalMachine, physicalSession string, epoch int64) error {
	// Reserve identity only. Card content is persisted by the standard sanitized
	// publication pipeline under a fresh epoch fence, before it can be answered.
	return d.PutConversationInteraction(ctx, ix.ID, machine, session, physicalMachine, physicalSession, epoch)
}
