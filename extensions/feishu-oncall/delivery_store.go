package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The outbox is owned by a run, never by the mutable case. Keep the target
// separate from the confirmed message ID: a progress card is not a receipt.
func initDeliverySchema(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS oncall_deliveries (
 run_id TEXT PRIMARY KEY, case_id TEXT NOT NULL, chat_id TEXT NOT NULL, thread_id TEXT NOT NULL,
 method TEXT NOT NULL, target_id TEXT NOT NULL, message_id TEXT NOT NULL DEFAULT '',
 status TEXT NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '',
 next_attempt_at INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL, sent_at INTEGER NOT NULL DEFAULT 0,
 body TEXT NOT NULL, payload TEXT NOT NULL, source TEXT NOT NULL, report_path TEXT NOT NULL DEFAULT '',
 handoff_status TEXT NOT NULL DEFAULT '', mentioned TEXT NOT NULL DEFAULT '[]', suggested TEXT NOT NULL DEFAULT '[]'
);
CREATE INDEX IF NOT EXISTS idx_delivery_due ON oncall_deliveries(status,next_attempt_at);
CREATE INDEX IF NOT EXISTS idx_delivery_handoff ON oncall_deliveries(handoff_status) WHERE handoff_status='pending';`)
	return err
}

type deliveryOptions struct {
	traceRoot               string
	source, triggerSenderID string
	live, silent            bool
	reviewFinishedAtMs      int64
}

// A successful placeholder POST can lose its response before the job gets
// its message ID. Remember this window across restarts so the final card will
// never be posted a second time in that situation.
func (s *oncallStore) reserveProgressPost(runID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return false
	}
	res, err := s.db.Exec(`INSERT OR IGNORE INTO kv_meta(key,value)
 SELECT 'progress-post:'||id,'reserved' FROM oncall_runs WHERE id=? AND status='running'`, runID)
	if err != nil {
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1
}

// Persist only the inputs to card rendering and handoff resolution. Recheck
// the local allowlist and group members on recovery; never persist an @ list.
type deliveryPayload struct {
	Card                            oncallCase
	DurationMs                      int64
	Error, ReplyTo, TriggerSenderID string
	Handoff                         *parsedOncallMeta `json:",omitempty"`
}

func enqueueDelivery(tx *sql.Tx, c oncallCase, r oncallRun, meta parsedOncallMeta, opt deliveryOptions, latest bool, now int64) error {
	// Read the original message ID inside the finishing transaction. A creation
	// callback racing this transaction can still attach it to the pending row.
	var target string
	err := tx.QueryRow(`SELECT COALESCE((SELECT progress_message_id FROM persona_jobs
 WHERE run_id=? AND case_id=? AND chat_id=? AND (thread_id='' OR thread_id=?) ORDER BY rowid DESC LIMIT 1),'')`, r.ID, c.ID, c.ChatID, c.ThreadID).Scan(&target)
	if err != nil {
		return err
	}
	target = strings.TrimSpace(target)
	reservation, err := tx.Exec("DELETE FROM kv_meta WHERE key='progress-post:'||?", r.ID)
	if err != nil {
		return err
	}
	reserved, err := reservation.RowsAffected()
	if err != nil {
		return err
	}
	if latest {
		current, err := queryCase(tx, c.ID)
		if err != nil {
			return err
		}
		if current == nil {
			return sql.ErrNoRows
		}
		c = *current
	}
	method, status, reason := "PATCH", "pending", ""
	p := deliveryPayload{Card: c, DurationMs: r.DurationMs, Error: r.Error, ReplyTo: nonEmpty(r.TriggerMessageID, c.RootMessageID)}
	switch {
	case opt.silent:
		method, status = "SKIP", "skipped"
	case target == "" && !opt.live && reserved != 0:
		status, reason = "uncertain", "missing_progress_message"
	case r.Status == "failed":
		if target == "" && !opt.live {
			status, reason = "failed", "missing_progress_message"
		}
	case noReplyOnlyRe.MatchString(r.OutputText):
		method = "DELETE"
		if target == "" && !opt.live {
			status = "skipped"
		}
	default:
		if target == "" && !opt.live {
			method = "POST"
		}
		if meta.Kind == "clarification" {
			p.Card.Status = "clarification"
		}
		if meta.Kind == "diagnosis" && hasHandoffIntent(meta) {
			p.TriggerSenderID = nonEmpty(r.TriggerSenderID, opt.triggerSenderID)
			p.Handoff = &parsedOncallMeta{HandoffService: meta.HandoffService, HandoffTargets: meta.HandoffTargets, HandoffReason: meta.HandoffReason}
		}
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO oncall_deliveries(run_id,case_id,chat_id,thread_id,method,target_id,status,last_error,updated_at,body,payload,source)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, r.ID, c.ID, c.ChatID, c.ThreadID, method, target, status, reason, now, r.OutputText, string(raw), opt.source)
	return err
}

// Update the case pointer only if the run is still latest at write time.
// Older runs may update their own card, never the newer run's case pointer.
func recordRunMessage(tx *sql.Tx, caseID, runID, chatID, messageID string, progress bool, now int64) error {
	_, err := tx.Exec(`INSERT INTO bot_messages(message_id,case_id,chat_id,thread_id,created_at)
 SELECT ?,id,chat_id,thread_id,? FROM oncall_cases WHERE id=? AND chat_id=?
 ON CONFLICT(message_id) DO NOTHING`, messageID, now, caseID, chatID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE oncall_cases SET last_card_message_id=?,updated_at=?
 WHERE id=? AND chat_id=? AND ?=(SELECT id FROM oncall_runs WHERE case_id=? ORDER BY rowid DESC LIMIT 1)
 AND (NOT ? OR EXISTS(SELECT 1 FROM oncall_runs WHERE id=? AND status='running'))`,
		messageID, now, caseID, chatID, runID, caseID, progress, runID)
	return err
}

func (s *oncallStore) recordProgressCard(jobID, caseID, runID, chatID, messageID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("store closed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	err = tx.QueryRow(`UPDATE persona_jobs SET progress_message_id=?,updated_at=?
 WHERE id=? AND case_id=? AND run_id=? AND chat_id=? AND progress_message_id IN ('',?)
 RETURNING progress_message_id`, messageID, now, jobID, caseID, runID, chatID, messageID).Scan(&messageID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE oncall_deliveries SET target_id=?,updated_at=?
 WHERE run_id=? AND case_id=? AND chat_id=? AND method IN ('PATCH','DELETE') AND target_id='' AND status='pending'`, messageID, now, runID, caseID, chatID)
	if err != nil {
		return err
	}
	if err = recordRunMessage(tx, caseID, runID, chatID, messageID, true, now); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM kv_meta WHERE key='progress-post:'||?", runID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *oncallStore) recordDeliveryReport(runID, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_, _ = s.db.Exec("UPDATE oncall_deliveries SET report_path=? WHERE run_id=?", path, runID)
	}
}

func (b *feishuBot) deliveryResult(c oncallCase, runID string) (*completeInvestigationResult, error) {
	s := b.store
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, errors.New("store closed")
	}
	out := &completeInvestigationResult{RunID: runID}
	var mentioned, suggested string
	err := s.db.QueryRow(`SELECT r.status,d.status,d.message_id,d.last_error,d.attempts,d.source,d.report_path,d.handoff_status,d.mentioned,d.suggested
 FROM oncall_deliveries d JOIN oncall_runs r ON r.id=d.run_id AND r.case_id=d.case_id
 WHERE d.run_id=? AND d.case_id=? AND d.chat_id=? AND r.status IN ('completed','failed')`, runID, c.ID, c.ChatID).
		Scan(&out.RunStatus, &out.DeliveryStatus, &out.MessageID, &out.DeliveryError, &out.Attempts, &out.Source, &out.ReportPath, &out.HandoffStatus, &mentioned, &suggested)
	if err != nil {
		return nil, fmt.Errorf("missing delivery receipt: %w", err)
	}
	updated, err := s.getCaseLocked(c.ID)
	if err != nil {
		return nil, err
	}
	if updated == nil {
		return nil, errors.New("case not found")
	}
	out.Case = *updated
	out.Delivered = out.DeliveryStatus == "sent" && out.MessageID != ""
	out.HandoffMentioned = safeStringSlice(mentioned)
	if out.Delivered {
		out.HandoffSuggested = safeStringSlice(suggested)
	}
	return out, nil
}
