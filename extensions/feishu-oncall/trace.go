package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

const traceTTL = 14 * 24 * time.Hour

func traceDigest(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func (b *feishuBot) traceTarget(c oncallCase) string {
	if b.cfg.TraceRoot == "" || !configuredIDs(b.cfg.TraceChats)[c.ChatID] || !validFeishuOpenChatIDRe.MatchString(c.ChatID) || !b.canReadHistory(c.ChatID, c.ChatName) {
		return ""
	}
	return traceDigest(b.cfg.TraceRoot)
}

type traceRun struct {
	id, caseID, issueID, chatID, name, kind, status, executor, trigger, output, raw string
	started, finished, elapsed                                                      int64
	queries                                                                         []map[string]any
}

func (t traceRun) folder() string { return "oncall-" + traceDigest(t.caseID+"/"+t.id) }

func (s *oncallStore) traceRun(id string) (t traceRun, err error) {
	err = s.workflow(func(db *sql.DB) error {
		e := db.QueryRow(`SELECT r.id,r.case_id,e.issue_id,c.chat_id,c.chat_name,h.chat_type,r.status,
 CASE WHEN j.persona_session_id<>'' OR j.persona_todo_id<>'' OR json_extract(e.evidence_json,'$.agy_conversation_id') IS NOT NULL THEN 'delegate' ELSE 'main' END,
 CASE WHEN j.message_id<>'' AND j.message_id=r.trigger_message_id THEN j.trigger_text ELSE '' END,
 CASE WHEN r.status='completed' THEN r.output_text ELSE '' END,
 e.evidence_json,r.started_at,r.finished_at,r.duration_ms
 FROM oncall_runs r JOIN oncall_cases c ON c.id=r.case_id JOIN oncall_chats h ON h.chat_id=c.chat_id
 JOIN oncall_evidence e ON e.run_id=r.id JOIN persona_jobs j ON j.run_id=r.id AND j.case_id=c.id AND j.chat_id=c.chat_id AND j.thread_id=c.thread_id
 WHERE r.id=? AND r.status IN ('completed','failed') AND r.finished_at IS NOT NULL`, id).Scan(
			&t.id, &t.caseID, &t.issueID, &t.chatID, &t.name, &t.kind, &t.status, &t.executor, &t.trigger, &t.output, &t.raw, &t.started, &t.finished, &t.elapsed)
		if e != nil {
			return e
		}
		rows, e := db.Query("SELECT source,started,elapsed,status,summary FROM run_queries WHERE run_id=? ORDER BY rowid LIMIT 128", id)
		if e != nil {
			return e
		}
		defer rows.Close()
		for rows.Next() {
			var source, status, summary string
			var at, elapsed int64
			if e = rows.Scan(&source, &at, &elapsed, &status, &summary); e != nil {
				return e
			}
			action := map[string]any{"tool": diagnosticTool, "source": source, "started_ms": at, "duration_ms": elapsed, "status": status}
			if summary != "" {
				action["evidence"] = json.RawMessage(summary)
			}
			t.queries = append(t.queries, action)
		}
		return rows.Err()
	})
	return
}

func traceText(text string) string {
	text, _ = splitAttachmentsSection(text)
	if checkVisible(text) != nil || strings.Contains(strings.ToLower(text), "<think") || strings.Contains(strings.ToLower(text), "<oncall_meta>") {
		return "[REDACTED]"
	}
	return truncRunesRaw(text, 12000)
}

// Export the current trigger and reviewed answer only. No transcript, grant,
// private note, command line, attachment, model reasoning or raw reader output.
func (t traceRun) files() (map[string][]byte, error) {
	var e runEvidence
	if err := json.Unmarshal([]byte(t.raw), &e); err != nil {
		return nil, err
	}
	var meta, messages, actions bytes.Buffer
	if err := json.NewEncoder(&meta).Encode(map[string]any{
		"format": "feishu-oncall/v1", "chat_type": "group", "chat_id": t.chatID, "case_id": t.caseID, "issue_id": t.issueID, "run_id": t.id,
		"event_key": t.caseID + "/" + t.id, "updated_at": time.UnixMilli(t.finished).UTC().Format(time.RFC3339Nano), "status": t.status,
	}); err != nil {
		return nil, err
	}
	for _, m := range []struct{ role, body string }{{"user", t.trigger}, {"assistant", t.output}} {
		if m.body != "" {
			if err := json.NewEncoder(&messages).Encode(map[string]string{"role": m.role, "text": traceText(m.body)}); err != nil {
				return nil, err
			}
		}
	}
	enc := json.NewEncoder(&actions)
	if err := enc.Encode(map[string]any{"executor": t.executor, "started_ms": t.started, "duration_ms": t.elapsed, "status": t.status, "kind": e.Kind}); err != nil {
		return nil, err
	}
	for _, a := range t.queries {
		if err := enc.Encode(a); err != nil {
			return nil, err
		}
	}
	for _, tool := range e.Tools {
		if tool.Name == diagnosticTool && len(t.queries) > 0 {
			continue
		}
		if err := enc.Encode(map[string]string{"tool": tool.Name, "status": tool.Status, "source": "report"}); err != nil {
			return nil, err
		}
	}
	return map[string][]byte{"meta.json": meta.Bytes(), "messages.jsonl": messages.Bytes(), "actions.jsonl": actions.Bytes()}, nil
}

func privateDirectory(path string) bool {
	fi, err := os.Lstat(path)
	return err == nil && fi.IsDir() && fi.Mode().Perm()&0077 == 0
}

func (t traceRun) writeTrace(dir string, expire bool) error {
	if !privateDirectory(dir) {
		return errors.New("choose a private trace directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if !expire {
		if err = root.Mkdir("cases", 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	fi, err := root.Lstat("cases")
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0077 != 0 {
		return errors.New("unsafe trace directory")
	}
	target := "cases/" + t.folder()
	files, err := t.files()
	if err != nil {
		return err
	}
	info, err := root.Lstat(target)
	if err == nil {
		if !info.IsDir() {
			return errors.New("unexpected trace entry")
		}
		// A crash may leave a committed folder before the queue receipt. Accept
		// only this run's immutable files. Never replace an unrelated directory.
		for name, want := range files {
			path := target + "/" + name
			f, e := root.Lstat(path)
			if e != nil || !f.Mode().IsRegular() || f.Size() != int64(len(want)) {
				return errors.New("incomplete trace")
			}
			got, e := root.ReadFile(path)
			if e != nil || !bytes.Equal(got, want) {
				return errors.New("different trace content")
			}
		}
		if expire {
			retired := ".retired-" + newStoreID("trace")
			if err = root.Rename(target, retired); err != nil {
				return err
			}
			for name := range files {
				if err = root.Remove(retired + "/" + name); err != nil {
					return err
				}
			}
			return root.Remove(retired)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if expire {
		return nil
	}
	// Staging is a sibling of cases, outside the collector's recursive walk.
	tmp := ".write-" + newStoreID("trace")
	if err = root.Mkdir(tmp, 0700); err != nil {
		return err
	}
	defer root.RemoveAll(tmp)
	for name, data := range files {
		if err = root.WriteFile(tmp+"/"+name, data, 0600); err != nil {
			return err
		}
	}
	return root.Rename(tmp, target)
}

func (b *feishuBot) flushTraces(ctx context.Context) {
	now := b.now()
	root := traceDigest(b.cfg.TraceRoot)
	type item struct{ id, state string }
	var due []item
	err := b.store.workflow(func(db *sql.DB) error {
		rows, e := db.Query(`UPDATE trace_exports SET retry_at=? WHERE run_id IN
 (SELECT run_id FROM trace_exports WHERE root_key=? AND state IN ('pending','failed','exported') AND retry_at<=? ORDER BY retry_at LIMIT 16)
 RETURNING run_id,state`, now.Add(time.Minute).UnixMilli(), root, now.UnixMilli())
		if e != nil {
			return e
		}
		defer rows.Close()
		for rows.Next() {
			var row item
			if e = rows.Scan(&row.id, &row.state); e != nil {
				return e
			}
			due = append(due, row)
		}
		return rows.Err()
	})
	if err != nil {
		return
	}
	for _, row := range due {
		if ctx.Err() != nil {
			return
		}
		t, err := b.store.traceRun(row.id)
		state, next := "failed", now.Add(time.Minute)
		if row.state == "exported" {
			state = "exported"
			if err == nil && t.writeTrace(b.cfg.TraceRoot, true) == nil {
				state = "expired"
			}
		} else if err == nil {
			if t.kind != "group" || b.traceTarget(oncallCase{ChatID: t.chatID, ChatName: t.name}) != root {
				state = "skipped"
			} else if t.writeTrace(b.cfg.TraceRoot, false) == nil {
				state = "exported"
				next = now.Add(traceTTL)
			}
		}
		_ = b.store.workflow(func(db *sql.DB) error {
			_, e := db.Exec("UPDATE trace_exports SET state=?,retry_at=? WHERE run_id=? AND root_key=?", state, next.UnixMilli(), row.id, root)
			return e
		})
		if state != row.state && b.onCaseMutated != nil {
			b.onCaseMutated(t.caseID)
		}
	}
}
