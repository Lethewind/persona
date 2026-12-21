package db

import (
	"context"
	"encoding/json"
	"time"
)

// conversationArchivedKey is the assistant's archive map, keyed by session id. The catalog reads it only to mark
// rows; archive writes still belong to the assistant.
const conversationArchivedKey = "assistant.archived"
const conversationTitlesKey = "assistant.titles"

// The space each of the assistant's conversations is in (#10941, migrations/manager/
// 20261120232858_assistant_conversation_spaces.sql): what the manager noted when it started one or a computer listed
// one, read when no computer lists it any more.

// ConversationSpace is one conversation's space as noted: Space "" for the assistant's own, else a space's slug
// ("health" for the health space's).
type ConversationSpace struct {
	MachineID string
	SessionID string
	Space     string
}

// NoteConversationSpaces keeps the space of each of rows. A conversation noted in a space other than the assistant's
// own stays there whatever is noted after; one noted in the assistant's own moves to a space noted later. A
// conversation named twice in one call takes the first space other than the assistant's own it is named in: the
// manager puts the strictest first (noteConversationSpaces).
func (d *DB) NoteConversationSpaces(ctx context.Context, rows []ConversationSpace) error {
	if len(rows) == 0 {
		return nil
	}
	machines, sessions, spaces := make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows))
	for i, r := range rows {
		machines[i], sessions[i], spaces[i] = r.MachineID, r.SessionID, r.Space
	}
	_, err := d.pool.Exec(ctx, `INSERT INTO assistant_conversation_spaces (machine_id, session_id, space)
		SELECT DISTINCT ON (m, s) m, s, sp FROM unnest($1::text[], $2::text[], $3::text[]) WITH ORDINALITY AS r(m, s, sp, i)
		ORDER BY m, s, sp = '', i
		ON CONFLICT (machine_id, session_id) DO UPDATE SET space = EXCLUDED.space, noted_at = now()
			WHERE EXCLUDED.space <> '' AND assistant_conversation_spaces.space = ''`,
		machines, sessions, spaces)
	return err
}

// ConversationSpacesByRefs are the spaces noted for the exact (machine_id, session_id) pairs, keyed by the same
// composite. Unlike ConversationSpaces it never aggregates a session id across computers: the same id on two
// machines is two conversations and each keeps its own note. A pair with no note is absent.
func (d *DB) ConversationSpacesByRefs(ctx context.Context, refs [][2]string) (map[[2]string]string, error) {
	out := map[[2]string]string{}
	if len(refs) == 0 {
		return out, nil
	}
	machines, sessions := make([]string, len(refs)), make([]string, len(refs))
	for i, r := range refs {
		machines[i], sessions[i] = r[0], r[1]
	}
	rows, err := d.pool.Query(ctx, `SELECT sp.machine_id, sp.session_id, sp.space
		FROM unnest($1::text[], $2::text[]) AS ref(machine_id, session_id)
		JOIN assistant_conversation_spaces sp
			ON sp.machine_id = ref.machine_id AND sp.session_id = ref.session_id`, machines, sessions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var machine, session, space string
		if err := rows.Scan(&machine, &session, &space); err != nil {
			return nil, err
		}
		out[[2]string{machine, session}] = space
	}
	return out, rows.Err()
}

// ConversationSpaces are the spaces noted of the conversations sessions, by session id, on whichever computer each was
// noted: a space other than the assistant's own when any computer's note says so (the first by name when two do). A
// conversation never noted is left out.
func (d *DB) ConversationSpaces(ctx context.Context, sessions []string) (map[string]string, error) {
	out := map[string]string{}
	if len(sessions) == 0 {
		return out, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT session_id, coalesce(min(nullif(space, '')), '') FROM assistant_conversation_spaces
		WHERE session_id = ANY($1) GROUP BY session_id`, sessions)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, space string
		if err := rows.Scan(&id, &space); err != nil {
			return nil, err
		}
		out[id] = space
	}
	return out, rows.Err()
}

// SpaceConversation is a registered conversation for retention and read-only recovery. Activity is the newest of
// the durable history write, the node session report and the space registration; History is the durable source
// generation when the manager has one.
type SpaceConversation struct {
	MachineID  string
	SessionID  string
	Space      string
	NotedAt    time.Time
	Activity   time.Time
	History    string
	Revision   int64
	HasHistory bool
	Archived   bool
	Deleted    bool
	Title      string
}

const spaceConversationColumns = `ids.machine_id, ids.session_id, coalesce(sp.space, ''),
	coalesce(sp.noted_at, h.updated_at, now()),
	coalesce(GREATEST(h.updated_at, ns.updated_at, sp.noted_at), h.updated_at, sp.noted_at, now()),
	coalesce(h.history, ''), coalesce(h.revision, 0), h.session_id IS NOT NULL`

const spaceConversationJoins = `FROM ids
	LEFT JOIN assistant_conversation_spaces sp ON sp.machine_id = ids.machine_id AND sp.session_id = ids.session_id
	LEFT JOIN conversation_histories h ON h.machine_id = ids.machine_id AND h.session_id = ids.session_id
	LEFT JOIN node_sessions ns ON ns.machine_id = ids.machine_id AND ns.session_id = ids.session_id`

// SpaceConversations lists every conversation registered to a non-empty Space. The manager selects and bounds the
// retention set in memory; the table is small and the selection rules change independently of SQL.
func (d *DB) SpaceConversations(ctx context.Context) ([]SpaceConversation, error) {
	rows, err := d.pool.Query(ctx, `WITH ids AS (
		SELECT sp.machine_id, sp.session_id FROM assistant_conversation_spaces sp
		WHERE EXISTS (SELECT 1 FROM assistant_conversation_spaces any_space
			WHERE any_space.session_id = sp.session_id AND any_space.space <> '')
	)
	SELECT `+spaceConversationColumns+` `+spaceConversationJoins+`
	ORDER BY ids.machine_id, ids.session_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out, err := scanSpaceConversations(rows)
	if err != nil {
		return nil, err
	}
	if err := d.markSpaceConversationState(ctx, out); err != nil {
		return nil, err
	}
	return dedupeSpaceConversations(out), nil
}

// ConversationRegistrations finds space-noted conversations by full id or an id prefix of at least eight characters.
// A history row without a space note is deliberately not enough: its space is unknown and must fail closed rather
// than being treated as the assistant's own (main) space.
func (d *DB) ConversationRegistrations(ctx context.Context, id string) ([]SpaceConversation, error) {
	if id == "" {
		return nil, nil
	}
	rows, err := d.pool.Query(ctx, `WITH ids AS (
		SELECT machine_id, session_id FROM assistant_conversation_spaces
		WHERE session_id = $1::text OR (char_length($1::text) >= 8 AND starts_with(session_id, $1::text))
	)
	SELECT `+spaceConversationColumns+` `+spaceConversationJoins+`
	ORDER BY ids.machine_id, ids.session_id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out, err := scanSpaceConversations(rows)
	if err != nil {
		return nil, err
	}
	if err := d.markSpaceConversationState(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

type spaceConversationRows interface {
	Next() bool
	Scan(...any) error
	Err() error
}

func scanSpaceConversations(rows spaceConversationRows) ([]SpaceConversation, error) {
	var out []SpaceConversation
	for rows.Next() {
		var c SpaceConversation
		if err := rows.Scan(&c.MachineID, &c.SessionID, &c.Space, &c.NotedAt, &c.Activity, &c.History, &c.Revision, &c.HasHistory); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// markSpaceConversationState applies the archive map and deletion ledger. Both are manager settings; a failure to
// read them fails the catalog rather than exposing a deleted or archived conversation as eligible.
func (d *DB) markSpaceConversationState(ctx context.Context, rows []SpaceConversation) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.SessionID)
	}
	spaces, err := d.ConversationSpaces(ctx, ids)
	if err != nil {
		return err
	}
	var archivedRaw, titlesRaw []byte
	if err := d.pool.QueryRow(ctx, `SELECT
		coalesce((SELECT value FROM settings WHERE key = $1), '{}'::jsonb),
		coalesce((SELECT value FROM settings WHERE key = $2), '{}'::jsonb)`,
		conversationArchivedKey, conversationTitlesKey).Scan(&archivedRaw, &titlesRaw); err != nil {
		return err
	}
	var archived map[string]json.RawMessage
	var titles map[string]struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(archivedRaw, &archived); err != nil {
		return err
	}
	if err := json.Unmarshal(titlesRaw, &titles); err != nil {
		return err
	}
	// A session id is unique: a deletion recorded under any former machine alias removes every alias's registration.
	deleted := map[string]bool{}
	deletedRows, err := d.pool.Query(ctx, `SELECT DISTINCT entry.value->>'session_id'
		FROM settings s CROSS JOIN LATERAL jsonb_each(s.value) entry
		WHERE s.key = $1 AND entry.value->>'session_id' = ANY($2)`, ConversationDeletionsKey, ids)
	if err != nil {
		return err
	}
	for deletedRows.Next() {
		var id string
		if err := deletedRows.Scan(&id); err != nil {
			deletedRows.Close()
			return err
		}
		deleted[id] = true
	}
	deletedRows.Close()
	if err := deletedRows.Err(); err != nil {
		return err
	}
	for i := range rows {
		// The same id may have notes on several computers. Use the session-wide Space rule (any non-empty Space wins),
		// exactly as ordinary space reads do, rather than letting one empty machine note widen access.
		if space, ok := spaces[rows[i].SessionID]; ok {
			rows[i].Space = space
		}
		a := archived[rows[i].SessionID]
		rows[i].Archived = len(a) > 0 && string(a) != "null"
		rows[i].Deleted = deleted[rows[i].SessionID]
		rows[i].Title = titles[rows[i].SessionID].Title
	}
	return nil
}

// dedupeSpaceConversations keeps one catalog row per session so aliases cannot consume several per-Space slots.
// Deleted/archived remain true when any alias row carried the mark; the newest activity chooses the physical ref.
func dedupeSpaceConversations(rows []SpaceConversation) []SpaceConversation {
	pos := map[string]int{}
	out := make([]SpaceConversation, 0, len(rows))
	for _, row := range rows {
		i, exists := pos[row.SessionID]
		if !exists {
			pos[row.SessionID] = len(out)
			out = append(out, row)
			continue
		}
		prev := out[i]
		deleted, archived := prev.Deleted || row.Deleted, prev.Archived || row.Archived
		if row.Activity.After(prev.Activity) {
			prev = row
		}
		prev.Deleted, prev.Archived = deleted, archived
		out[i] = prev
	}
	return out
}
