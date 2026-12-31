package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// The command-line event stream has no nack. Persist accepted work before
// enqueueing it. Only confirmed receipts belong in processed_events.
func initIntakeSchema(db *sql.DB) error {
	var hasCaller bool
	if err := db.QueryRow("SELECT EXISTS (SELECT 1 FROM pragma_table_info('persona_jobs') WHERE name='caller_conversation_id')").Scan(&hasCaller); err != nil {
		return err
	}
	if !hasCaller {
		if _, err := db.Exec("ALTER TABLE persona_jobs ADD COLUMN caller_conversation_id TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	var hasTime bool
	if err := db.QueryRow("SELECT EXISTS (SELECT 1 FROM pragma_table_info('persona_jobs') WHERE name='triggered_at')").Scan(&hasTime); err != nil {
		return err
	}
	if !hasTime {
		if _, err := db.Exec("ALTER TABLE persona_jobs ADD COLUMN triggered_at INTEGER NOT NULL DEFAULT 0"); err != nil {
			return err
		}
	}
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS intake_pending (
 event_key TEXT PRIMARY KEY, payload TEXT NOT NULL, retry_at INTEGER NOT NULL DEFAULT 0);
 CREATE INDEX IF NOT EXISTS idx_intake_retry ON intake_pending(retry_at);
 CREATE INDEX IF NOT EXISTS idx_processed_expiry ON processed_events(created_at);`)
	return err
}

type intakeRecord struct {
	Confirmed         bool
	ChatID, ThreadID  string
	Raw               map[string]any
	AddedMinute       int64
	CaseID, RunID     string
	Paths             []string
	History           []feishuBotMessageItem
	TodoID, SessionID string
}

// One in-flight attempt per key. A dispatch caller needs the outcome of an
// existing attempt, whereas the background sweep can skip busy entries.
func (s *oncallStore) lockIntake(ctx context.Context, key string, wait bool) func() {
	done := make(chan struct{})
	for {
		prior, loaded := s.intakeLocks.LoadOrStore(key, done)
		if !loaded {
			return func() { s.intakeLocks.Delete(key); close(done) }
		}
		if !wait {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-prior.(chan struct{}):
		}
	}
}

func (s *oncallStore) beginInbound(ctx context.Context, key string, rec intakeRecord) (func(), error) {
	unlock := s.lockIntake(ctx, key, false)
	if unlock == nil {
		return nil, nil
	}
	ok, err := s.reserveInbound(key, rec)
	if err != nil || !ok {
		unlock()
		return nil, err
	}
	return unlock, nil
}

func (s *oncallStore) reserveInbound(key string, rec intakeRecord) (bool, error) {
	raw, err := json.Marshal(rec)
	if err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return false, errors.New("store closed")
	}
	// Repeated frames can drive an immediate retry, but cannot replace the
	// original scope or body with a different payload.
	res, err := s.db.Exec(`INSERT INTO intake_pending(event_key,payload)
 SELECT ?1,?2 WHERE NOT EXISTS(SELECT 1 FROM processed_events WHERE event_key=?1)
 ON CONFLICT(event_key) DO UPDATE SET retry_at=retry_at WHERE payload=excluded.payload`, key, string(raw))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *oncallStore) intakeStatus(key string) (bool, intakeRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rec intakeRecord
	if s.db == nil {
		return false, rec, errors.New("store closed")
	}
	var done bool
	var payload string
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM processed_events WHERE event_key=?1),
 COALESCE((SELECT payload FROM intake_pending WHERE event_key=?1),'')`, key).Scan(&done, &payload)
	if err == nil && payload != "" {
		err = json.Unmarshal([]byte(payload), &rec)
	}
	return done, rec, err
}

func (s *oncallStore) finishIntake(key, runID string, accepted bool) (result error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("store closed")
	}
	// If the normal receipt transaction fails after successful delivery,
	// preserve a receipt in the queue itself. Retry the bookkeeping only.
	defer func() {
		if accepted && result != nil {
			_, err := s.db.Exec(`UPDATE intake_pending SET payload=json_set(payload,'$.Confirmed',json('true')) WHERE event_key=?`, key)
			result = errors.Join(result, err)
		}
	}()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	if accepted {
		if _, err = tx.Exec(`INSERT OR IGNORE INTO processed_events(event_key,created_at) VALUES(?,?)`, key, now); err != nil {
			return err
		}
	}
	if runID != "" {
		if _, err = tx.Exec(`UPDATE persona_jobs SET status='dispatched',updated_at=? WHERE run_id=? AND status='pending'`, now, runID); err != nil {
			return err
		}
	}
	if _, err = tx.Exec("DELETE FROM intake_pending WHERE event_key=?", key); err != nil {
		return err
	}
	return tx.Commit()
}

func (b *feishuBot) finishInbound(key string, accepted bool) {
	if err := b.store.finishIntake(key, "", accepted); err != nil {
		log.Printf("[feishu-oncall] intake receipt failed (%T)", err)
	}
}

func (s *oncallStore) dueIntake(now time.Time) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("store closed")
	}
	if _, err := s.db.Exec("DELETE FROM processed_events WHERE created_at < ?", now.Add(-7*24*time.Hour).UnixMilli()); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`UPDATE intake_pending SET retry_at=? WHERE event_key IN
 (SELECT event_key FROM intake_pending WHERE retry_at<=? ORDER BY retry_at,rowid LIMIT 16)
 RETURNING event_key`, now.Add(30*time.Second).UnixMilli(), now.UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (b *feishuBot) retryPendingIntake(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	keys, err := b.store.dueIntake(b.now())
	if err != nil {
		log.Printf("[feishu-oncall] intake recovery unavailable (%T)", err)
		return
	}
	for _, key := range keys {
		if ctx.Err() != nil {
			return
		}
		unlock := b.store.lockIntake(ctx, key, false)
		if unlock == nil {
			continue
		}
		done, rec, err := b.store.intakeStatus(key)
		if err != nil {
			var syntaxErr *json.SyntaxError
			var typeErr *json.UnmarshalTypeError
			if errors.As(err, &syntaxErr) || errors.As(err, &typeErr) {
				_ = b.store.finishIntake(key, "", false)
			}
			unlock()
			continue
		}
		switch {
		case done:
			err = b.store.finishIntake(key, rec.RunID, false)
			unlock()
		case rec.Confirmed:
			err = b.store.finishIntake(key, rec.RunID, true)
			unlock()
		case rec.ChatID == "" || b.isChatBlocked(rec.ChatID):
			err = b.store.finishIntake(key, "", false)
			unlock()
		case rec.RunID != "":
			_, _, err = b.resumeIntakeJob(ctx, key, rec)
			unlock()
		case strings.HasPrefix(key, "bot_added:"):
			unlock()
			err = b.handleBotAddedEvent(ctx, rec.Raw, rec.AddedMinute)
		case strings.HasPrefix(key, "event:msg:"):
			unlock()
			err = b.HandleMessageEvent(ctx, rec.Raw)
		default:
			err = b.store.finishIntake(key, "", false)
			unlock()
		}
		if err != nil {
			log.Printf("[feishu-oncall] intake retry deferred (%T)", err)
		}
	}
}

func (b *feishuBot) sendIntakeEvent(ctx context.Context, target conversationTarget, ev wire.AssistantEventParams) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.sender == nil {
		return errors.New("missing Main Agent sender")
	}
	if b.isChatBlocked(target.chatID) {
		return errors.New("blocked_chat_id")
	}
	receipt, err := b.sender.sendEvent(ctx, target, ev)
	if err != nil {
		return err
	}
	if !slices.Contains(wire.AssistantEventDeliveries, receipt.Delivery) {
		return errors.New("unconfirmed assistant event")
	}
	return nil
}

// Freeze the case, run, job and either an acknowledged direct dispatch or
// the exact run to deliver in one commit. No network call runs under s.mu.
func (s *oncallStore) createIntakeRun(p startRunParams) (*oncallCase, *oncallRun, *oncallPersonaJob, intakeRecord, error) {
	var rec intakeRecord
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, nil, nil, rec, errors.New("store closed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, nil, nil, rec, err
	}
	defer tx.Rollback()
	c := &p.CaseItem
	if c.ID == "" {
		c, err = insertCase(tx, createCaseInput{
			alert: p.Alert, incident: p.Incident,
			ChatID: p.ChatID, ChatName: p.ChatName, ThreadID: p.ThreadID, RootMessageID: c.RootMessageID, Title: c.Title, Severity: c.Severity, TriggerType: p.TriggerType,
		})
	} else {
		if c.ThreadID == "" && p.ThreadID != "" {
			if err = backfillCaseThread(tx, c.ID, p.ChatID, p.ThreadID); err != nil {
				return nil, nil, nil, rec, err
			}
		}
		c, err = queryCase(tx, c.ID)
		if err == nil {
			if c == nil || c.ChatID != p.ChatID || c.ThreadID != p.ThreadID {
				return nil, nil, nil, rec, errors.New("case scope mismatch")
			}
			c.Status = "investigating"
			patch := casePatch{Status: &c.Status}
			if p.CaseItem.Status == "needs_correction" {
				txt, _ := splitAttachmentsSection(p.TriggerText)
				c.CorrectionNotes = strings.TrimSpace(c.CorrectionNotes + "\n" + truncRunesRaw(txt, 500))
				patch.CorrectionNotes = &c.CorrectionNotes
			}
			err = patch.apply(tx, c.ID)
		}
	}
	if err != nil {
		return nil, nil, nil, rec, err
	}
	run, err := insertRun(tx, createRunInput{CaseID: c.ID, TriggerMessageID: p.MessageID, SenderName: p.SenderName, TriggerSenderID: p.TriggerSenderID, Model: "persona-managed"})
	if err != nil {
		return nil, nil, nil, rec, err
	}
	if p.machine != "" {
		if _, err = tx.Exec("INSERT INTO run_routes(run_id,machine,event_key,waiting) VALUES(?,?,?,?)", run.ID, p.machine, p.DispatchKey, p.waitForMachine); err != nil {
			return nil, nil, nil, rec, err
		}
	}
	status := "pending"
	if p.SkipPersonaEvent {
		status = "dispatched"
	}
	txt, _ := splitAttachmentsSection(p.TriggerText)
	job, err := insertPersonaJob(tx, createPersonaJobInput{
		callerConversationID: p.callerConversationID,
		TriggeredAt:          p.TriggeredAt,
		CaseID:               c.ID, CaseSeq: c.Seq, RunID: run.ID, ChatID: p.ChatID, ChatName: p.ChatName,
		ThreadID: p.ThreadID, MessageID: p.MessageID, SenderName: p.SenderName,
		TriggerType: p.TriggerType, TriggerText: txt, RecentChatLines: p.RecentLines, IsFollowup: p.IsFollowup, Status: status,
	})
	if err != nil {
		return nil, nil, nil, rec, err
	}
	if p.SkipPersonaEvent {
		_, err = tx.Exec("INSERT INTO processed_events(event_key,created_at) VALUES(?,?)", p.DispatchKey, time.Now().UnixMilli())
	} else {
		rec = intakeRecord{ChatID: p.ChatID, ThreadID: p.ThreadID, CaseID: c.ID, RunID: run.ID, Paths: p.AttachmentPaths, TodoID: c.PersonaTodoID, SessionID: c.PersonaSessionID}
		for _, m := range p.RecentItems {
			rec.History = append(rec.History, feishuBotMessageItem{MessageID: m.MessageID, CreateTime: m.CreateTime})
		}
		var raw []byte
		raw, err = json.Marshal(rec)
		if err == nil {
			_, err = tx.Exec("INSERT INTO intake_pending(event_key,payload) VALUES(?,?)", p.DispatchKey, string(raw))
		}
	}
	if err != nil {
		return nil, nil, nil, rec, err
	}
	return c, run, job, rec, tx.Commit()
}

// Never allocate another run or send a second placeholder on redelivery.
func (b *feishuBot) resumeIntakeJob(ctx context.Context, key string, rec intakeRecord) (*oncallCase, *oncallPersonaJob, error) {
	job, err := b.store.GetPersonaJobByRun(rec.RunID)
	if err != nil {
		return nil, nil, err
	}
	if job == nil || job.ChatID != rec.ChatID || job.CaseID != rec.CaseID || rec.ThreadID != "" && job.ThreadID != rec.ThreadID {
		return nil, nil, errors.New("missing scoped intake job")
	}
	c, err := b.store.GetCase(job.CaseID)
	if err != nil {
		return nil, nil, err
	}
	if c == nil || c.ChatID != rec.ChatID || c.ThreadID != job.ThreadID {
		return nil, nil, errors.New("intake case scope mismatch")
	}
	if !rec.Confirmed && job.Status == "pending" && job.PersonaSessionID == "" && job.PersonaTodoID == "" {
		if route, e := b.store.route(job.RunID); e != nil {
			return nil, nil, e
		} else if route.machine != "" && (c.Status == "closed" || !b.canReadHistory(c.ChatID, c.ChatName)) {
			return nil, nil, errors.New("paused by case or group policy")
		}
		if err = b.deliverIntakeJob(ctx, key, rec, *job); err != nil {
			return nil, nil, err
		}
	} else if err = b.store.finishIntake(key, job.RunID, true); err != nil {
		return nil, nil, err
	}
	return c, job, nil
}

func (b *feishuBot) deliverIntakeJob(ctx context.Context, key string, rec intakeRecord, job oncallPersonaJob) error {
	ready, err := b.readyForDispatch(ctx, job)
	if err != nil || !ready {
		return err
	}
	job.PersonaTodoID, job.PersonaSessionID = rec.TodoID, rec.SessionID
	job.TriggerText = appendAttachmentsSection(job.TriggerText, b.filterValidAttachmentPaths(rec.Paths))
	var prefs string
	if b.policyLoader != nil {
		prefs = b.policyLoader.Load().RoutingPreferences()
	}
	ev := buildOncallJobAssistantEvent(job, b.cfg, prefs)
	ev.Body = truncRunes(ev.Body+b.store.issueContext(job), 3900)
	target := conversationTarget{chatID: job.ChatID, threadID: job.ThreadID, runID: job.RunID}
	if err := b.sendIntakeEvent(ctx, target, ev); err != nil {
		return errors.New("主 Agent 投递未确认，已保留本轮等待重试")
	}
	if err := b.store.finishIntake(key, job.RunID, true); err != nil {
		return err
	}
	b.rememberHistory(startRunParams{ChatID: job.ChatID, ThreadID: job.ThreadID, MessageID: job.MessageID, RecentItems: rec.History})
	return nil
}
