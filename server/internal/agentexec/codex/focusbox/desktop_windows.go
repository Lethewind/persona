package focusbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexrewrite"
)

// Each opt-in chat has an independent sealed outbox. Unknown, missing
// or conflicting bindings must never silently turn privacy off.
func focusBinding(dirs, id, thread string) (Store, Box, error) {
	var selected Store
	var result Box
	for _, dir := range filepath.SplitList(dirs) {
		store := Open(dir)
		box, err := store.Read()
		if err != nil {
			return Store{}, result, err
		}
		if box.Target.Session == id || box.Target.Thread == thread {
			if selected.dir != "" || box.Target.Session != id || (thread != "" && thread != box.Target.Thread) {
				return Store{}, result, ErrConflict
			}
			selected, result = store, box
		}
	}
	return selected, result, nil
}

// Intercept never reports an unsupported bound send as a normal send.
func (c Client) Intercept(id, text string, allowed func() bool) (string, bool, error) {
	s, b, err := focusBinding(os.Getenv("PERSONA_FOCUS_LAB_DIR"), c.session, c.thread)
	if err != nil {
		return "", true, err
	}
	if s.dir == "" {
		return "", false, nil
	}
	if !c.known || c.home != b.Target.Home || b.RetiredID(id) {
		return "", true, ErrConflict
	}
	if b.Disabled {
		for _, m := range b.Rows {
			if string(m.ID) == id {
				return "", true, ErrConflict
			}
		}
		return "", false, nil
	}
	if !c.eligible() || c.tainted() || !allowed() || id == "" {
		return "", true, ErrBlocked
	}
	state, err := s.Hold(b.Target, id, text)
	return state, true, err
}

type focusNative struct {
	ctx          context.Context
	call         Call
	client       Client
	home, thread string
}

func focusLiteral(v string) string { return "CAST(X'" + hex.EncodeToString([]byte(v)) + "' AS TEXT)" }
func (f focusNative) Probe(t Target, m Message) (string, error) {
	if t.Home != f.home || t.Thread != f.thread || !codexrewrite.IsUUID(t.Thread) {
		return "", ErrConflict
	}
	// Only native history, never a local text match, may confirm consumption.
	db := f.client.historyDB(t.Home)
	if db == "" {
		return "", errors.New("no history database")
	}
	query := fmt.Sprintf("SELECT count(*) AS n, sum(CASE WHEN json_array_length(item_json,'$.content')=1 AND json_extract(item_json,'$.content[0].type')='text' AND json_extract(item_json,'$.content[0].text')=%s THEN 1 ELSE 0 END) AS matched FROM thread_items WHERE thread_id=%s AND item_type='userMessage' AND json_extract(item_json,'$.clientId')=%s;", focusLiteral(m.Text), focusLiteral(t.Thread), focusLiteral(string(m.ID)))
	var rows []struct{ N, Matched int }
	if err := f.client.read(f.ctx, db, strings.NewReader(query+"\n"), &rows); err != nil {
		return "", err
	}
	if len(rows) != 1 || rows[0].N > 1 || rows[0].N != rows[0].Matched {
		return "", ErrConflict
	}
	count := 0
	params := struct {
		Thread string `json:"threadId"`
		Cursor string `json:"cursor,omitempty"`
	}{Thread: t.Thread}
	for pages := 0; ; pages++ {
		if pages >= 32 {
			return "", errors.New("queue snapshot incomplete")
		}
		var page struct {
			Data []struct {
				ID, ClientUserMessageID string
				Input                   []struct{ Type, Text string }
			}
			NextCursor string
		}
		if err := f.call(f.ctx, "thread/queue/list", params, &page); err != nil {
			return "", err
		}
		if page.Data == nil {
			return "", errors.New("missing queue data")
		}
		for _, v := range page.Data {
			if v.ClientUserMessageID != string(m.ID) {
				continue
			}
			if v.ID == "" || len(v.Input) != 1 || v.Input[0].Type != "text" || v.Input[0].Text != m.Text {
				return "", ErrConflict
			}
			count++
		}
		if page.NextCursor == "" {
			break
		}
		params.Cursor = page.NextCursor
	}
	if count+rows[0].N > 1 {
		return "", ErrConflict
	}
	if rows[0].N == 1 {
		return Consumed, nil
	}
	if count == 1 {
		return Queued, nil
	}
	return "", nil
}
func (f focusNative) Add(t Target, m Message) error {
	if t.Home != f.home || t.Thread != f.thread {
		return ErrConflict
	}
	input := codexdesktop.SteerInput(m.Text)
	return codexdesktop.AddSubmission(f.ctx, func(ctx context.Context, method string, params, into any) error {
		return f.call(ctx, method, params, into)
	}, t.Thread, string(m.ID), input)
}

func (client Client) Control(params []byte) (any, error) {
	var c Command
	dirs := os.Getenv("PERSONA_FOCUS_LAB_DIR")
	id := client.session
	fail := ErrConflict
	if dirs == "" || !client.known || !client.eligible() || json.Unmarshal(params, &c) != nil {
		return nil, fail
	}
	// A positively identified different chat may keep its ordinary composer.
	// A missing or unreadable store is never an indication that privacy is off.
	s, _, err := focusBinding(dirs, id, client.thread)
	if err != nil {
		return nil, fail
	}
	if s.dir == "" {
		if c.Action == "status" {
			return struct {
				View
				Bound bool `json:"bound"`
			}{View: View{Session: id, Revision: "unbound", Rows: []Entry{}}}, nil
		}
		return nil, fail
	}
	// Recheck the session at release as its provenance may have changed while held.
	if (c.Action == "hold" || c.Action == "release-once") && client.tainted() {
		return nil, fail
	}
	v, e := s.Control(Target{Session: id, Home: client.home, Thread: client.thread}, c, func(b Box, id, action string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		home, err := os.UserHomeDir()
		if err != nil || !strings.EqualFold(filepath.Clean(client.home), filepath.Join(home, ".codex")) {
			return ErrConflict
		}
		cli := client.verifiedCLI()
		if cli == "" || (action == "release-once" && client.paused(ctx)) {
			return ErrBlocked
		}
		call, close, err := client.open(ctx, cli)
		if err != nil {
			return err
		}
		defer close()
		_, err = s.Manual(b, id, action, NewNative(ctx, call, client))
		return err
	})
	if e != nil {
		return nil, fail
	}
	if v.Enabled && (c.Action == "status" || c.Action == "check") {
		client.syncFocus(s, &v, client.home)
	}
	return v, nil
}

// A queue receipt says nothing about a reply. Only show the final agent item
// designated by a completed, single-input turn. Never copy history into the box.
func (c Client) Result(ctx context.Context, home, thread string, m Message) (string, string) {
	db := c.historyDB(home)
	if db == "" || !codexrewrite.IsUUID(thread) {
		return "", ""
	}
	query := fmt.Sprintf(`SELECT
 CASE WHEN json_array_length(u.item_json,'$.content')=1 AND json_extract(u.item_json,'$.content[0].type')='text'
 AND json_type(u.item_json,'$.content[0].text')='text' THEN json_extract(u.item_json,'$.content[0].text') END AS body,
 CASE WHEN t.status='completed' AND t.completed_at IS NOT NULL AND t.first_user_item_id=u.item_id
 AND a.item_type='agentMessage' AND a.rollout_ordinal>u.rollout_ordinal
 AND json_extract(a.item_json,'$.phase')='final_answer' AND json_type(a.item_json,'$.text')='text'
 AND length(CAST(json_extract(a.item_json,'$.text') AS BLOB))<=65536
 AND (SELECT count(*) FROM thread_items x WHERE x.thread_id=u.thread_id AND x.turn_id=u.turn_id AND x.item_type='userMessage')=1
 THEN json_extract(a.item_json,'$.text') END AS reply
 FROM thread_items u LEFT JOIN thread_turns t USING(thread_id,turn_id)
 LEFT JOIN thread_items a ON a.thread_id=u.thread_id AND a.turn_id=u.turn_id AND a.item_id=t.final_agent_item_id
 WHERE u.thread_id=%s AND u.item_type='userMessage' AND json_extract(u.item_json,'$.clientId')=%s LIMIT 2;
`, focusLiteral(thread), focusLiteral(string(m.ID)))
	var rows []struct{ Body, Reply string }
	if c.read(ctx, db, strings.NewReader(query), &rows) != nil || len(rows) != 1 || rows[0].Body == "" || sha256.Sum256([]byte(rows[0].Body)) != m.Digest {
		return "", ""
	}
	return rows[0].Body, rows[0].Reply
}

func (c Client) syncFocus(s Store, v *View, home string) {
	b, err := s.Read()
	if err != nil || b.Disabled || b.Target.Session != v.Session || strconv.FormatUint(b.Revision, 10) != v.Revision || len(b.Rows) != len(v.Rows) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	terminal := 0
	for i := len(b.Rows) - 1; i >= 0; i-- {
		m := b.Rows[i]
		if m.State == Held {
			continue
		}
		if m.State == Cancelled {
			continue
		}
		if m.State == Consumed {
			terminal++
			if terminal > 3 {
				continue
			}
		}
		body, reply := c.Result(ctx, home, b.Target.Thread, m)
		if body == "" {
			continue
		}
		if m.State != Consumed {
			if s.Confirm(b, string(m.ID)) != nil {
				return
			}
			b.Revision++
			v.Revision = strconv.FormatUint(b.Revision, 10)
			v.Rows[i].State = Consumed
		}
		v.Rows[i].Body = body
		v.Rows[i].Reply = reply
	}
}

func NewNative(ctx context.Context, call Call, c Client) Transport {
	return focusNative{ctx, call, c, c.home, c.thread}
}
