package main

import (
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"modernc.org/sqlite"
)

type oncallBotChannels struct {
	MessageReceive bool `json:"message_receive"`
	BotAdded       bool `json:"bot_added"`
	CardCallback   bool `json:"card_callback"`
}

type oncallBotStatus struct {
	Connected     bool              `json:"connected"`
	ExecMode      string            `json:"exec_mode"`
	BotName       string            `json:"bot_name"`
	AppID         string            `json:"app_id"`
	Profile       string            `json:"profile"`
	BotOpenID     string            `json:"bot_open_id"`
	Channels      oncallBotChannels `json:"channels"`
	ActiveRuns    int               `json:"active_runs"`
	QueuedRuns    int               `json:"queued_runs"`
	MaxConcurrent int               `json:"max_concurrent"`
	LastError     string            `json:"last_error"`
}

type oncallHealth struct {
	OK          bool            `json:"ok"`
	ExecMode    string          `json:"exec_mode,omitempty"`
	BotName     string          `json:"bot_name"`
	Status      string          `json:"status"`
	Bot         oncallBotStatus `json:"bot"`
	TotalCases  int             `json:"total_cases"`
	ActiveCases int             `json:"active_cases"`
	MemoryDir   string          `json:"memory_dir"`
}

type oncallCase struct {
	ID                string   `json:"id"`
	Seq               int      `json:"seq"`
	ChatID            string   `json:"chat_id"`
	ChatURL           string   `json:"chat_url,omitempty"`
	ChatName          string   `json:"chat_name"`
	ThreadID          string   `json:"thread_id"`
	RootMessageID     string   `json:"root_message_id"`
	TriggerType       string   `json:"trigger_type"`
	Title             string   `json:"title"`
	Severity          string   `json:"severity"`
	Status            string   `json:"status"`
	BusinessIDs       []string `json:"business_ids"`
	LogIDs            []string `json:"log_ids"`
	Service           string   `json:"service"`
	Region            string   `json:"region"`
	Summary           string   `json:"summary"`
	RootCause         string   `json:"root_cause"`
	RecommendedAction string   `json:"recommended_action"`
	NeedsCodeChange   bool     `json:"needs_code_change"`
	AgyConversationID string   `json:"agy_conversation_id"`
	PersonaTodoID     string   `json:"persona_todo_id,omitempty"`
	PersonaSessionID  string   `json:"persona_session_id,omitempty"`
	LastCardMessageID string   `json:"last_card_message_id"`
	CorrectionNotes   string   `json:"correction_notes"`
	FeedbackUp        int      `json:"feedback_up"`
	FeedbackDown      int      `json:"feedback_down"`
	TurnCount         int      `json:"turn_count"`
	CreatedAt         int64    `json:"created_at"`
	UpdatedAt         int64    `json:"updated_at"`
	ClosedAt          *int64   `json:"closed_at"`
}

type oncallRun struct {
	ID               string `json:"id"`
	CaseID           string `json:"case_id"`
	TriggerMessageID string `json:"trigger_message_id"`
	SenderName       string `json:"sender_name"`
	TriggerSenderID  string `json:"-"`
	Model            string `json:"model"`
	Status           string `json:"status"`
	OutputText       string `json:"output_text"`
	Error            string `json:"error"`
	DurationMs       int64  `json:"duration_ms"`
	StartedAt        int64  `json:"started_at"`
	FinishedAt       *int64 `json:"finished_at"`
}

type oncallPersonaJob struct {
	callerConversationID string
	ID                   string   `json:"id"`
	CaseID               string   `json:"case_id"`
	CaseSeq              int      `json:"case_seq"`
	RunID                string   `json:"run_id"`
	ChatID               string   `json:"chat_id"`
	ChatName             string   `json:"chat_name"`
	ThreadID             string   `json:"thread_id"`
	MessageID            string   `json:"message_id"`
	SenderName           string   `json:"sender_name"`
	TriggerType          string   `json:"trigger_type"`
	TriggerText          string   `json:"trigger_text"`
	RecentChatLines      []string `json:"recent_chat_lines"`
	IsFollowup           bool     `json:"is_followup"`
	PersonaTodoID        string   `json:"persona_todo_id"`
	PersonaSessionID     string   `json:"persona_session_id"`
	ProgressMessageID    string   `json:"progress_message_id"`
	Status               string   `json:"status"`
	CreatedAt            int64    `json:"created_at"`
	UpdatedAt            int64    `json:"updated_at"`
}

type oncallCaseDetail struct {
	OK         bool        `json:"ok"`
	Case       oncallCase  `json:"case"`
	Runs       []oncallRun `json:"runs"`
	ReportPath string      `json:"report_path"`
	ReportMD   string      `json:"report_md"`
}

type oncallMemorySnapshot struct {
	MemoryDir    string `json:"memory_dir"`
	CasesIndexMD string `json:"cases_index_md"`
	PitfallsMD   string `json:"pitfalls_md"`
}

type oncallDispatchReq struct {
	callerConversationID string
	caseID               string   // Set by the case UI only, never by MCP input.
	clientID             string   // Stable request ID scoped to this UI case.
	CaseRef              string   `json:"case_ref,omitempty"`
	ForceNewCase         bool     `json:"force_new_case,omitempty"`
	ChatID               string   `json:"chat_id"`
	ChatName             string   `json:"chat_name,omitempty"`
	ThreadID             string   `json:"thread_id,omitempty"`
	MessageID            string   `json:"message_id,omitempty"`
	ParentID             string   `json:"parent_id,omitempty"`
	RootID               string   `json:"root_id,omitempty"`
	SenderName           string   `json:"sender_name,omitempty"`
	TriggerSenderID      string   `json:"trigger_sender_id,omitempty"`
	TriggerType          string   `json:"trigger_type,omitempty"`
	Text                 string   `json:"text"`
	Title                string   `json:"title,omitempty"`
	Severity             string   `json:"severity,omitempty"`
	RecentChatLines      []string `json:"recent_chat_lines,omitempty"`
	AttachmentPaths      []string `json:"attachment_paths,omitempty"`
	SkipPersonaEvent     *bool    `json:"skip_persona_event,omitempty"`
}

type oncallReplyReq struct {
	ThreadID         string   `json:"thread_id,omitempty"`
	ChatID           string   `json:"chat_id"`
	Text             string   `json:"text"`
	ReplyToMessageID string   `json:"reply_to_message_id,omitempty"`
	ReplyInThread    bool     `json:"reply_in_thread,omitempty"`
	Format           string   `json:"format,omitempty"`
	Title            string   `json:"title,omitempty"`
	CaseRef          string   `json:"case_ref,omitempty"`
	MentionNames     []string `json:"mention_names,omitempty"`
	MentionOpenIDs   []string `json:"mention_open_ids,omitempty"`
}

type oncallReplyMention struct {
	OpenID string `json:"open_id"`
	Name   string `json:"name,omitempty"`
}

type oncallReplyResp struct {
	OK              bool                 `json:"ok"`
	MessageID       string               `json:"message_id,omitempty"`
	ChatID          string               `json:"chat_id"`
	ChatURL         string               `json:"chat_url,omitempty"`
	Format          string               `json:"format"`
	CaseID          string               `json:"case_id,omitempty"`
	CaseSeq         int                  `json:"case_seq,omitempty"`
	Mentions        []oncallReplyMention `json:"mentions,omitempty"`
	MentionWarnings []string             `json:"mention_warnings,omitempty"`
}

type oncallDispatchResp struct {
	OK                 bool         `json:"ok"`
	Accepted           bool         `json:"accepted"`
	Deduped            bool         `json:"deduped"`
	CaseID             string       `json:"case_id"`
	Seq                int          `json:"seq"`
	CaseSeq            int          `json:"case_seq"`
	ChatURL            string       `json:"chat_url,omitempty"`
	RunID              string       `json:"run_id,omitempty"`
	IsFollowup         bool         `json:"is_followup,omitempty"`
	PersonaTodoID      string       `json:"persona_todo_id,omitempty"`
	PersonaSessionID   string       `json:"persona_session_id,omitempty"`
	AgyConversationID  string       `json:"agy_conversation_id,omitempty"`
	EvidencePlan       evidencePlan `json:"evidence_plan"`
	WorkerPlaybookPath string       `json:"worker_playbook_path,omitempty"`
	RecentChatLines    []string     `json:"recent_chat_lines,omitempty"`
	AttachmentPaths    []string     `json:"attachment_paths,omitempty"`
	ExecMode           string       `json:"exec_mode,omitempty"`
	Status             string       `json:"status"`
	Error              string       `json:"error,omitempty"`
}

func (r *oncallDispatchResp) EffectiveSeq() int {
	if r == nil {
		return 0
	}
	if r.CaseSeq > 0 {
		return r.CaseSeq
	}
	return r.Seq
}

type createCaseInput struct {
	incident      *incidentBinding
	alert         *alertTopic
	ChatID        string
	ChatName      string
	ThreadID      string
	RootMessageID string
	TriggerType   string
	Title         string
	Severity      string
	BusinessIDs   []string
	LogIDs        []string
	Service       string
	Region        string
}

type casePatch struct {
	ChatName          *string
	ThreadID          *string
	Title             *string
	Severity          *string
	Status            *string
	BusinessIDs       *[]string
	LogIDs            *[]string
	Service           *string
	Region            *string
	Summary           *string
	RootCause         *string
	RecommendedAction *string
	NeedsCodeChange   *bool
	AgyConversationID *string
	PersonaTodoID     *string
	PersonaSessionID  *string
	LastCardMessageID *string
	CorrectionNotes   *string
	FeedbackUp        *int
	FeedbackDown      *int
	ClosedAt          *int64
	ClearClosedAt     bool
}

type createRunInput struct {
	CaseID           string
	TriggerMessageID string
	SenderName       string
	TriggerSenderID  string
	Model            string
}

type createPersonaJobInput struct {
	callerConversationID string
	TriggeredAt          int64
	CaseID               string
	CaseSeq              int
	RunID                string
	ChatID               string
	ChatName             string
	ThreadID             string
	MessageID            string
	SenderName           string
	TriggerType          string
	TriggerText          string
	RecentChatLines      []string
	IsFollowup           bool
	PersonaTodoID        string
	PersonaSessionID     string
	ProgressMessageID    string
	Status               string
}

type personaJobPatch struct {
	PersonaTodoID     *string
	PersonaSessionID  *string
	ProgressMessageID *string
	Status            *string
}

type oncallStore struct {
	matcher     alertMatcher
	intakeLocks sync.Map
	archiveMu   sync.Mutex
	indexMu     sync.Mutex
	mu          sync.Mutex
	db          *sql.DB
	dbPath      string
}

func newStoreID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	ts := strconv.FormatInt(time.Now().UnixMilli(), 36)
	return fmt.Sprintf("%s_%s_%s", prefix, ts, hex.EncodeToString(b[:]))
}

func safeStringSlice(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return []string{}
	}
	var arr []any
	if err := json.Unmarshal([]byte(raw), &arr); err != nil {
		return []string{}
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		s := strings.TrimSpace(fmt.Sprint(item))
		if s != "" && s != "<nil>" {
			out = append(out, s)
		}
	}
	return out
}

func marshalStringSlice(in []string) string {
	if in == nil {
		in = []string{}
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func openOncallStore(dbPath string) (*oncallStore, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("mkdir for oncall.db: %w", err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", dbPath, err)
	}
	// Serialize access within the Go process so concurrent goroutines never hit SQLITE_BUSY internally,
	// while WAL + busy_timeout ensures seamless concurrency with external read-only readers.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	s := &oncallStore{db: db, dbPath: dbPath}
	if err := s.initSchema(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *oncallStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

func (s *oncallStore) initSchema() error {
	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA synchronous = NORMAL;",
		"PRAGMA busy_timeout = 10000;",
	}
	for _, p := range pragmas {
		if _, err := s.db.Exec(p); err != nil {
			return fmt.Errorf("exec %q: %w", p, err)
		}
	}

	const ddl = `
CREATE TABLE IF NOT EXISTS oncall_chats (
	chat_id TEXT PRIMARY KEY,
	chat_type TEXT NOT NULL CHECK (chat_type IN ('group','p2p'))
);

CREATE TABLE IF NOT EXISTS oncall_evidence (
	run_id TEXT PRIMARY KEY,
	issue_id TEXT NOT NULL,
	evidence_json TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS oncall_cases (
	id TEXT PRIMARY KEY,
	seq INTEGER NOT NULL,
	chat_id TEXT NOT NULL,
	chat_name TEXT NOT NULL DEFAULT '',
	thread_id TEXT NOT NULL DEFAULT '',
	root_message_id TEXT NOT NULL DEFAULT '',
	trigger_type TEXT NOT NULL DEFAULT 'mention',
	title TEXT NOT NULL DEFAULT '',
	severity TEXT NOT NULL DEFAULT 'P1',
	status TEXT NOT NULL DEFAULT 'open',
	business_ids_json TEXT NOT NULL DEFAULT '[]',
	log_ids_json TEXT NOT NULL DEFAULT '[]',
	service TEXT NOT NULL DEFAULT '',
	region TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	root_cause TEXT NOT NULL DEFAULT '',
	recommended_action TEXT NOT NULL DEFAULT '',
	needs_code_change INTEGER NOT NULL DEFAULT 0,
	agy_conversation_id TEXT NOT NULL DEFAULT '',
	last_card_message_id TEXT NOT NULL DEFAULT '',
	correction_notes TEXT NOT NULL DEFAULT '',
	feedback_up INTEGER NOT NULL DEFAULT 0,
	feedback_down INTEGER NOT NULL DEFAULT 0,
	turn_count INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	closed_at INTEGER
);
CREATE INDEX IF NOT EXISTS idx_cases_chat_thread ON oncall_cases(chat_id, thread_id);
CREATE INDEX IF NOT EXISTS idx_cases_seq ON oncall_cases(seq);
CREATE INDEX IF NOT EXISTS idx_cases_updated ON oncall_cases(updated_at DESC);

CREATE TABLE IF NOT EXISTS oncall_incidents (
    chat_id TEXT PRIMARY KEY,
    case_id TEXT NOT NULL UNIQUE,
    alert_chat_id TEXT NOT NULL DEFAULT '',
    incident_id TEXT NOT NULL DEFAULT ''
);

CREATE TABLE IF NOT EXISTS oncall_runs (
	id TEXT PRIMARY KEY,
	case_id TEXT NOT NULL,
	trigger_message_id TEXT NOT NULL DEFAULT '',
	sender_name TEXT NOT NULL DEFAULT '',
	trigger_sender_id TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'running',
	output_text TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT '',
	duration_ms INTEGER NOT NULL DEFAULT 0,
	started_at INTEGER NOT NULL,
	finished_at INTEGER
);

CREATE INDEX IF NOT EXISTS idx_oncall_runs_case ON oncall_runs(case_id, started_at);

CREATE TABLE IF NOT EXISTS processed_events (
	event_key TEXT PRIMARY KEY,
	created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS bot_messages (
	message_id TEXT PRIMARY KEY,
	case_id TEXT NOT NULL,
	chat_id TEXT NOT NULL,
	thread_id TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS kv_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS persona_jobs (
	id TEXT PRIMARY KEY,
	case_id TEXT NOT NULL,
	case_seq INTEGER NOT NULL,
	run_id TEXT NOT NULL,
	chat_id TEXT NOT NULL,
	chat_name TEXT NOT NULL DEFAULT '',
	thread_id TEXT NOT NULL DEFAULT '',
	message_id TEXT NOT NULL DEFAULT '',
	sender_name TEXT NOT NULL DEFAULT '',
	trigger_type TEXT NOT NULL DEFAULT 'mention',
	trigger_text TEXT NOT NULL DEFAULT '',
	recent_chat_lines_json TEXT NOT NULL DEFAULT '[]',
	is_followup INTEGER NOT NULL DEFAULT 0,
	persona_todo_id TEXT NOT NULL DEFAULT '',
	persona_session_id TEXT NOT NULL DEFAULT '',
	progress_message_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL DEFAULT 'pending',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_persona_jobs_message ON persona_jobs(message_id);
CREATE INDEX IF NOT EXISTS idx_persona_jobs_status_created ON persona_jobs(status, created_at ASC);
CREATE INDEX IF NOT EXISTS idx_persona_jobs_case_run ON persona_jobs(case_id, run_id);
`
	if _, err := s.db.Exec(ddl); err != nil {
		return fmt.Errorf("init schema: %w", err)
	}

	if err := s.initAlertSchema(); err != nil {
		return err
	}
	cols := map[string]bool{}
	rows, err := s.db.Query("PRAGMA table_info(oncall_cases)")
	if err != nil {
		return fmt.Errorf("pragma table_info: %w", err)
	}
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
			cols[name] = true
		}
	}
	_ = rows.Close()

	if !cols["persona_todo_id"] {
		if _, err := s.db.Exec("ALTER TABLE oncall_cases ADD COLUMN persona_todo_id TEXT NOT NULL DEFAULT ''"); err != nil {
			return fmt.Errorf("alter persona_todo_id: %w", err)
		}
	}
	if !cols["persona_session_id"] {
		if _, err := s.db.Exec("ALTER TABLE oncall_cases ADD COLUMN persona_session_id TEXT NOT NULL DEFAULT ''"); err != nil {
			return fmt.Errorf("alter persona_session_id: %w", err)
		}
	}

	for _, init := range []func(*sql.DB) error{initIntakeSchema, initDeliverySchema, initFeedbackSchema, initWorkflowSchema} {
		if err := init(s.db); err != nil {
			return fmt.Errorf("init oncall queue: %w", err)
		}
	}

	runCols := map[string]bool{}
	rrows, err := s.db.Query("PRAGMA table_info(oncall_runs)")
	if err != nil {
		return fmt.Errorf("pragma table_info(oncall_runs): %w", err)
	}
	for rrows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rrows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil {
			runCols[name] = true
		}
	}
	_ = rrows.Close()
	if !runCols["trigger_sender_id"] {
		if _, err := s.db.Exec("ALTER TABLE oncall_runs ADD COLUMN trigger_sender_id TEXT NOT NULL DEFAULT ''"); err != nil {
			return fmt.Errorf("alter oncall_runs.trigger_sender_id: %w", err)
		}
	}
	if err := initReadyHandoffSchema(s.db); err != nil {
		return fmt.Errorf("init ready handoff schema: %w", err)
	}
	return nil
}

const selectCaseCols = `
	id, seq, chat_id, COALESCE(chat_name,''), COALESCE(thread_id,''), COALESCE(root_message_id,''),
	COALESCE(trigger_type,'mention'), COALESCE(title,''), COALESCE(severity,'P1'), COALESCE(status,'open'),
	COALESCE(business_ids_json,'[]'), COALESCE(log_ids_json,'[]'), COALESCE(service,''), COALESCE(region,''),
	COALESCE(summary,''), COALESCE(root_cause,''), COALESCE(recommended_action,''),
	COALESCE(needs_code_change,0), COALESCE(agy_conversation_id,''),
	COALESCE(persona_todo_id,''), COALESCE(persona_session_id,''),
	COALESCE(last_card_message_id,''), COALESCE(correction_notes,''),
	COALESCE(feedback_up,0), COALESCE(feedback_down,0), COALESCE(turn_count,0),
	created_at, updated_at, closed_at
`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanCaseRow(sc rowScanner) (oncallCase, error) {
	var c oncallCase
	var businessJSON, logJSON string
	var needsCode int
	var closedAt sql.NullInt64
	err := sc.Scan(
		&c.ID, &c.Seq, &c.ChatID, &c.ChatName, &c.ThreadID, &c.RootMessageID,
		&c.TriggerType, &c.Title, &c.Severity, &c.Status,
		&businessJSON, &logJSON, &c.Service, &c.Region,
		&c.Summary, &c.RootCause, &c.RecommendedAction,
		&needsCode, &c.AgyConversationID,
		&c.PersonaTodoID, &c.PersonaSessionID,
		&c.LastCardMessageID, &c.CorrectionNotes,
		&c.FeedbackUp, &c.FeedbackDown, &c.TurnCount,
		&c.CreatedAt, &c.UpdatedAt, &closedAt,
	)
	if err != nil {
		return oncallCase{}, err
	}
	c.ChatURL = feishuChatApplink(c.ChatID)
	c.BusinessIDs = safeStringSlice(businessJSON)
	c.LogIDs = safeStringSlice(logJSON)
	c.NeedsCodeChange = needsCode != 0
	if closedAt.Valid {
		v := closedAt.Int64
		c.ClosedAt = &v
	}
	return c, nil
}

func (s *oncallStore) MarkEventProcessedOnce(eventKey string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil || strings.TrimSpace(eventKey) == "" {
		return false
	}
	now := time.Now().UnixMilli()
	_, err := s.db.Exec("INSERT INTO processed_events (event_key, created_at) VALUES (?, ?)", eventKey, now)
	if err != nil {
		return false
	}
	// Periodically prune old dedupe entries (>7 days)
	if n, rErr := rand.Int(rand.Reader, big.NewInt(20)); rErr == nil && n.Int64() == 0 {
		_, _ = s.db.Exec("DELETE FROM processed_events WHERE created_at < ?", now-7*86400*1000)
	}
	return true
}

func (s *oncallStore) RecordBotMessage(messageID, caseID, chatID, threadID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil || strings.TrimSpace(messageID) == "" {
		return
	}
	_, _ = s.db.Exec(
		"INSERT OR REPLACE INTO bot_messages (message_id, case_id, chat_id, thread_id, created_at) VALUES (?, ?, ?, ?, ?)",
		messageID, caseID, chatID, threadID, time.Now().UnixMilli(),
	)
}

// RecordChatType accepts only verified platform data. A private chat cannot be
// reclassified as a group by a conflicting event or metadata lookup.
func (s *oncallStore) RecordChatType(chatID, kind string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return fmt.Errorf("store closed")
	}
	if chatID == "" || (kind != "group" && kind != "p2p") {
		return fmt.Errorf("invalid chat identity")
	}
	result, err := s.db.Exec(`INSERT INTO oncall_chats (chat_id, chat_type) VALUES (?, ?)
        ON CONFLICT(chat_id) DO UPDATE SET chat_type=excluded.chat_type
        WHERE oncall_chats.chat_type!='p2p' OR excluded.chat_type='p2p'`, chatID, kind)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n == 0 {
		return fmt.Errorf("conflicting chat type")
	}
	return nil
}

// A quoted human message may identify the case but is never a summons by itself.
// Allows main-stream cases (thread_id == ”) to match when escalated into a new Feishu
// topic (threadID != ”), while strictly forbidding cross-chat and distinct non-empty
// thread_id matches.
func (s *oncallStore) FindCaseByMessage(chatID, threadID, messageID string, includeUser bool) (*oncallCase, error) {
	chatID = strings.TrimSpace(chatID)
	threadID = strings.TrimSpace(threadID)
	messageID = strings.TrimSpace(messageID)
	if chatID == "" || messageID == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	row := s.db.QueryRow("SELECT "+selectCaseCols+` FROM oncall_cases
        WHERE chat_id = ?1
          AND (thread_id = ?2 OR (?2 != '' AND thread_id = ''
               AND NOT EXISTS (SELECT 1 FROM oncall_incidents i WHERE i.case_id=oncall_cases.id)))
          AND (
              last_card_message_id = ?3
              OR id IN (
                  SELECT case_id FROM bot_messages
                  WHERE message_id = ?3 AND chat_id = ?1
                    AND (thread_id = ?2 OR (?2 != '' AND thread_id = ''))
              )
              OR (?4 AND (
                  root_message_id = ?3
                  OR id IN (
                      SELECT case_id FROM persona_jobs
                      WHERE message_id = ?3 AND chat_id = ?1
                        AND (thread_id = ?2 OR (?2 != '' AND thread_id = ''))
                  )
              ))
          )
        ORDER BY (thread_id = ?2) DESC, updated_at DESC LIMIT 1`, chatID, threadID, messageID, includeUser)
	c, err := scanCaseRow(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// BackfillCaseThreadID atomically promotes a main-stream case (thread_id = ”) to
// threadID when a reply to its card/root message is escalated into a Feishu topic.
// Never overwrites an already-assigned non-empty thread_id.
func (s *oncallStore) BackfillCaseThreadID(caseID, chatID, threadID string) (*oncallCase, error) {
	caseID = strings.TrimSpace(caseID)
	chatID = strings.TrimSpace(chatID)
	threadID = strings.TrimSpace(threadID)
	if caseID == "" || chatID == "" || threadID == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := backfillCaseThread(tx, caseID, chatID, threadID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.getCaseLocked(caseID)
}

func backfillCaseThread(tx *sql.Tx, caseID, chatID, threadID string) error {
	now := time.Now().UnixMilli()
	res, err := tx.Exec(
		`UPDATE oncall_cases SET thread_id = ?, updated_at = ? WHERE id = ? AND chat_id = ? AND thread_id = ''
            AND NOT EXISTS (SELECT 1 FROM oncall_incidents i WHERE i.case_id=oncall_cases.id)`,
		threadID, now, caseID, chatID,
	)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		if _, err := tx.Exec(
			`UPDATE bot_messages SET thread_id = ? WHERE case_id = ? AND chat_id = ? AND thread_id = ''`,
			threadID, caseID, chatID,
		); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`UPDATE persona_jobs SET thread_id = ?, updated_at = ? WHERE case_id = ? AND chat_id = ? AND thread_id = ''`,
			threadID, now, caseID, chatID,
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *oncallStore) ListRecentCasesByChat(chatID string, limit int) ([]oncallCase, error) {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return []oncallCase{}, nil
	}
	if limit <= 0 {
		limit = 5
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	rows, err := s.db.Query(
		"SELECT "+selectCaseCols+" FROM oncall_cases WHERE chat_id = ? ORDER BY updated_at DESC LIMIT ?",
		chatID, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]oncallCase, 0, limit)
	for rows.Next() {
		c, err := scanCaseRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *oncallStore) FindCaseByThread(chatID, threadID string) (*oncallCase, error) {
	if strings.TrimSpace(chatID) == "" || strings.TrimSpace(threadID) == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	row := s.db.QueryRow("SELECT "+selectCaseCols+" FROM oncall_cases WHERE chat_id = ? AND thread_id = ? ORDER BY updated_at DESC LIMIT 1", chatID, threadID)
	c, err := scanCaseRow(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *oncallStore) CreateCase(in createCaseInput) (*oncallCase, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	c, err := insertCase(tx, in)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return c, nil
}

type storeWriter interface {
	Exec(string, ...any) (sql.Result, error)
	QueryRow(string, ...any) *sql.Row
}

func insertCase(tx *sql.Tx, in createCaseInput) (*oncallCase, error) {
	var maxSeq int
	if err := tx.QueryRow("SELECT COALESCE(MAX(seq), 0) FROM oncall_cases").Scan(&maxSeq); err != nil {
		return nil, err
	}
	seq := maxSeq + 1
	id := newStoreID("rcase")
	now := time.Now().UnixMilli()
	sev := strings.TrimSpace(in.Severity)
	if sev != "P0" && sev != "P1" && sev != "P2" {
		sev = "P1"
	}
	trig := strings.TrimSpace(in.TriggerType)
	if trig == "" {
		trig = "mention"
	}
	title := truncRunesRaw(in.Title, 200)
	_, err := tx.Exec(
		`INSERT INTO oncall_cases (
			id, seq, chat_id, chat_name, thread_id, root_message_id, trigger_type,
			title, severity, status, business_ids_json, log_ids_json, service, region,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'investigating', ?, ?, ?, ?, ?, ?)`,
		id, seq, in.ChatID, in.ChatName, in.ThreadID, in.RootMessageID, trig,
		title, sev, marshalStringSlice(in.BusinessIDs), marshalStringSlice(in.LogIDs),
		strings.TrimSpace(in.Service), strings.TrimSpace(in.Region), now, now,
	)
	if err != nil {
		return nil, err
	}
	if in.alert != nil {
		if err := in.alert.bind(tx, in.ChatID, id); err != nil {
			return nil, err
		}
	}
	if in.incident != nil {
		if err := in.incident.bind(tx, in.ChatID, id); err != nil {
			return nil, err
		}
	}
	return queryCase(tx, id)
}

func (s *oncallStore) getCaseLocked(id string) (*oncallCase, error) {
	return queryCase(s.db, id)
}

func queryCase(db storeWriter, id string) (*oncallCase, error) {
	row := db.QueryRow("SELECT "+selectCaseCols+" FROM oncall_cases WHERE id = ?", id)
	c, err := scanCaseRow(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *oncallStore) GetCase(id string) (*oncallCase, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	return s.getCaseLocked(strings.TrimSpace(id))
}

func (s *oncallStore) GetCaseBySeq(seq int) (*oncallCase, error) {
	if seq <= 0 {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	row := s.db.QueryRow("SELECT "+selectCaseCols+" FROM oncall_cases WHERE seq = ?", seq)
	c, err := scanCaseRow(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (s *oncallStore) GetCaseByRef(ref string) (*oncallCase, error) {
	clean := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ref), "#"))
	if clean == "" {
		return nil, nil
	}
	if seq, err := strconv.Atoi(clean); err == nil && seq > 0 && strconv.Itoa(seq) == clean {
		return s.GetCaseBySeq(seq)
	}
	return s.GetCase(clean)
}

func (s *oncallStore) UpdateCase(id string, p casePatch) (*oncallCase, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	if err := p.apply(s.db, id); err != nil {
		return nil, err
	}
	return s.getCaseLocked(id)
}

func (p casePatch) apply(db interface {
	Exec(string, ...any) (sql.Result, error)
}, id string) error {
	sets := make([]string, 0, 12)
	args := make([]any, 0, 14)
	add := func(col string, val any) {
		sets = append(sets, col+" = ?")
		args = append(args, val)
	}
	if p.ChatName != nil {
		add("chat_name", *p.ChatName)
	}
	if p.ThreadID != nil {
		add("thread_id", *p.ThreadID)
	}
	if p.Title != nil {
		add("title", truncRunesRaw(*p.Title, 200))
	}
	if p.Severity != nil {
		add("severity", *p.Severity)
	}
	if p.Status != nil {
		add("status", *p.Status)
	}
	if p.BusinessIDs != nil {
		add("business_ids_json", marshalStringSlice(*p.BusinessIDs))
	}
	if p.LogIDs != nil {
		add("log_ids_json", marshalStringSlice(*p.LogIDs))
	}
	if p.Service != nil {
		add("service", *p.Service)
	}
	if p.Region != nil {
		add("region", *p.Region)
	}
	if p.Summary != nil {
		add("summary", *p.Summary)
	}
	if p.RootCause != nil {
		add("root_cause", *p.RootCause)
	}
	if p.RecommendedAction != nil {
		add("recommended_action", *p.RecommendedAction)
	}
	if p.NeedsCodeChange != nil {
		v := 0
		if *p.NeedsCodeChange {
			v = 1
		}
		add("needs_code_change", v)
	}
	if p.AgyConversationID != nil {
		add("agy_conversation_id", *p.AgyConversationID)
	}
	if p.PersonaTodoID != nil {
		add("persona_todo_id", *p.PersonaTodoID)
	}
	if p.PersonaSessionID != nil {
		add("persona_session_id", *p.PersonaSessionID)
	}
	if p.LastCardMessageID != nil {
		add("last_card_message_id", *p.LastCardMessageID)
	}
	if p.CorrectionNotes != nil {
		add("correction_notes", *p.CorrectionNotes)
	}
	if p.FeedbackUp != nil {
		add("feedback_up", *p.FeedbackUp)
	}
	if p.FeedbackDown != nil {
		add("feedback_down", *p.FeedbackDown)
	}
	if p.ClearClosedAt {
		add("closed_at", nil)
	} else if p.ClosedAt != nil {
		add("closed_at", *p.ClosedAt)
	}
	if len(sets) == 0 {
		return nil
	}
	add("updated_at", time.Now().UnixMilli())
	args = append(args, id)
	_, err := db.Exec("UPDATE oncall_cases SET "+strings.Join(sets, ", ")+" WHERE id = ?", args...)
	return err
}

// SQLite lower() only folds ASCII. Keep the same Unicode and decoded ID
// matching as the original Go search, including literal '%' and '_'.
func init() {
	sqlite.MustRegisterDeterministicScalarFunction("oncall_search_text", 3, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		text, _ := args[0].(string)
		business, _ := args[1].(string)
		logs, _ := args[2].(string)
		return strings.ToLower(strings.Join([]string{text, strings.Join(safeStringSlice(business), " "), strings.Join(safeStringSlice(logs), " ")}, " ")), nil
	})
	sqlite.MustRegisterDeterministicScalarFunction("oncall_lower", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		text, _ := args[0].(string)
		return strings.ToLower(text), nil
	})
}

type caseFilter struct {
	Seq                         int
	ChatID, Status, Query       string
	NeedsCodeChange, Actionable bool
}

const actionableSQL = "status != 'closed' AND (needs_code_change != 0 OR severity = 'P0' OR status = 'needs_correction')"

func (s *oncallStore) ListCases(limit int, status string) ([]oncallCase, error) {
	return s.searchCases(caseFilter{Status: status}, limit, nil)
}

func (s *oncallStore) searchCases(f caseFilter, limit int, after *oncallCase) ([]oncallCase, error) {
	if limit <= 0 {
		limit = 60
	}
	query := "SELECT " + selectCaseCols + " FROM oncall_cases WHERE 1"
	var args []any
	if f.Seq > 0 {
		query += " AND seq = ?"
		args = append(args, f.Seq)
	}
	if chat := strings.TrimSpace(f.ChatID); chat != "" {
		query += " AND chat_id = ?"
		args = append(args, chat)
	}
	switch status := strings.ToLower(strings.TrimSpace(f.Status)); status {
	case "", "all":
	case "active":
		query += " AND status != 'closed'"
	default:
		query += " AND lower(status) = ?"
		args = append(args, status)
	}
	if f.NeedsCodeChange {
		query += " AND needs_code_change != 0"
	}
	if f.Actionable {
		query += " AND " + actionableSQL
	}
	if q := strings.ToLower(strings.TrimSpace(f.Query)); q != "" {
		query += ` AND instr(oncall_search_text(concat_ws(' ', '#'||seq, id, title, chat_name,
			chat_id, service, region, summary, root_cause, recommended_action),
			business_ids_json, log_ids_json), ?) > 0`
		args = append(args, q)
	}
	if after != nil {
		query += " AND (updated_at, id) < (?, ?)"
		args = append(args, after.UpdatedAt, after.ID)
	}
	query += " ORDER BY updated_at DESC, id DESC LIMIT ?"
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	rows, err := s.db.Query(query, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]oncallCase, 0)
	for rows.Next() {
		c, err := scanCaseRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *oncallStore) CountCases() (total int, active int, err error) {
	total, active, _, err = s.caseCounts()
	return
}

func (s *oncallStore) caseCounts() (total, active, actionable int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return 0, 0, 0, fmt.Errorf("store closed")
	}
	err = s.db.QueryRow(`SELECT COUNT(*), COUNT(*) FILTER (WHERE status != 'closed'),
		COUNT(*) FILTER (WHERE `+actionableSQL+`) FROM oncall_cases`).Scan(&total, &active, &actionable)
	return
}

func (s *oncallStore) CreateRun(in createRunInput) (*oncallRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	return insertRun(s.db, in)
}

func insertRun(db storeWriter, in createRunInput) (*oncallRun, error) {
	id := newStoreID("rrun")
	now := time.Now().UnixMilli()
	trigSenderID := strings.TrimSpace(in.TriggerSenderID)
	_, err := db.Exec(
		`INSERT INTO oncall_runs (id, case_id, trigger_message_id, sender_name, trigger_sender_id, model, status, started_at)
		 VALUES (?, ?, ?, ?, ?, ?, 'running', ?)`,
		id, in.CaseID, in.TriggerMessageID, in.SenderName, trigSenderID, in.Model, now,
	)
	if err != nil {
		return nil, err
	}
	return &oncallRun{
		ID:               id,
		CaseID:           in.CaseID,
		TriggerMessageID: in.TriggerMessageID,
		SenderName:       in.SenderName,
		TriggerSenderID:  trigSenderID,
		Model:            in.Model,
		Status:           "running",
		StartedAt:        now,
	}, nil
}

const selectRunCols = `
	id, case_id, COALESCE(trigger_message_id,''), COALESCE(sender_name,''),
	COALESCE(trigger_sender_id,''),
	COALESCE(model,''), COALESCE(status,'running'), COALESCE(output_text,''),
	COALESCE(error,''), COALESCE(duration_ms,0), COALESCE(started_at,0), finished_at
`

func scanRunRow(sc rowScanner) (oncallRun, error) {
	var r oncallRun
	var finishedAt sql.NullInt64
	err := sc.Scan(
		&r.ID, &r.CaseID, &r.TriggerMessageID, &r.SenderName,
		&r.TriggerSenderID,
		&r.Model, &r.Status, &r.OutputText,
		&r.Error, &r.DurationMs, &r.StartedAt, &finishedAt,
	)
	if err != nil {
		return oncallRun{}, err
	}
	if finishedAt.Valid {
		v := finishedAt.Int64
		r.FinishedAt = &v
	}
	return r, nil
}

func (s *oncallStore) ListRuns(caseID string, limit int) ([]oncallRun, error) {
	if limit <= 0 {
		limit = 50
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listRunsLocked(strings.TrimSpace(caseID), limit, 0)
}

func (s *oncallStore) listRunsLocked(caseID string, limit, offset int) ([]oncallRun, error) {
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	var rows *sql.Rows
	var err error
	if caseID != "" {
		rows, err = s.db.Query("SELECT "+selectRunCols+" FROM oncall_runs WHERE case_id = ? ORDER BY started_at DESC, id DESC LIMIT ? OFFSET ?", caseID, limit, offset)
	} else {
		rows, err = s.db.Query("SELECT "+selectRunCols+" FROM oncall_runs ORDER BY started_at DESC LIMIT ?", limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]oncallRun, 0)
	for rows.Next() {
		r, err := scanRunRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if caseID != "" {
		slices.Reverse(out)
	}
	return out, rows.Err()
}

func (s *oncallStore) GetRun(id string) (*oncallRun, error) {
	if strings.TrimSpace(id) == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	row := s.db.QueryRow("SELECT "+selectRunCols+" FROM oncall_runs WHERE id = ?", strings.TrimSpace(id))
	r, err := scanRunRow(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

const selectPersonaJobCols = `
	id, case_id, case_seq, run_id, chat_id, COALESCE(chat_name,''), COALESCE(thread_id,''),
	COALESCE(message_id,''), COALESCE(sender_name,''), COALESCE(trigger_type,'mention'),
	COALESCE(trigger_text,''), COALESCE(recent_chat_lines_json,'[]'), COALESCE(is_followup,0),
	COALESCE(persona_todo_id,''), COALESCE(persona_session_id,''), COALESCE(progress_message_id,''),
	COALESCE(status,'pending'), created_at, updated_at, caller_conversation_id
`

func scanPersonaJobRow(sc rowScanner) (oncallPersonaJob, error) {
	var j oncallPersonaJob
	var recentJSON string
	var isFollowup int
	err := sc.Scan(
		&j.ID, &j.CaseID, &j.CaseSeq, &j.RunID, &j.ChatID, &j.ChatName, &j.ThreadID,
		&j.MessageID, &j.SenderName, &j.TriggerType,
		&j.TriggerText, &recentJSON, &isFollowup,
		&j.PersonaTodoID, &j.PersonaSessionID, &j.ProgressMessageID,
		&j.Status, &j.CreatedAt, &j.UpdatedAt, &j.callerConversationID,
	)
	if err != nil {
		return oncallPersonaJob{}, err
	}
	j.RecentChatLines = safeStringSlice(recentJSON)
	j.IsFollowup = isFollowup != 0
	return j, nil
}

func (s *oncallStore) CreatePersonaJob(in createPersonaJobInput) (*oncallPersonaJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	return insertPersonaJob(s.db, in)
}

func insertPersonaJob(db storeWriter, in createPersonaJobInput) (*oncallPersonaJob, error) {
	id := newStoreID("pjob")
	now := time.Now().UnixMilli()
	status := strings.TrimSpace(in.Status)
	if status == "" {
		status = "dispatched"
	}
	trig := strings.TrimSpace(in.TriggerType)
	if trig == "" {
		trig = "mention"
	}
	followupInt := 0
	if in.IsFollowup {
		followupInt = 1
	}
	_, err := db.Exec(
		`INSERT INTO persona_jobs (
			id, case_id, case_seq, run_id, chat_id, chat_name, thread_id, message_id,
			sender_name, trigger_type, trigger_text, recent_chat_lines_json, is_followup,
			persona_todo_id, persona_session_id, progress_message_id, status, created_at, updated_at, triggered_at, caller_conversation_id
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, in.CaseID, in.CaseSeq, in.RunID, in.ChatID, in.ChatName, in.ThreadID, in.MessageID,
		in.SenderName, trig, in.TriggerText, marshalStringSlice(in.RecentChatLines), followupInt,
		in.PersonaTodoID, in.PersonaSessionID, in.ProgressMessageID, status, now, now, in.TriggeredAt, in.callerConversationID,
	)
	if err != nil {
		return nil, err
	}
	return queryPersonaJob(db, id)
}

func (s *oncallStore) getPersonaJobLocked(id string) (*oncallPersonaJob, error) {
	return queryPersonaJob(s.db, id)
}

func queryPersonaJob(db storeWriter, id string) (*oncallPersonaJob, error) {
	row := db.QueryRow("SELECT "+selectPersonaJobCols+" FROM persona_jobs WHERE id = ?", id)
	j, err := scanPersonaJobRow(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func (s *oncallStore) GetPersonaJobByRun(runID string) (*oncallPersonaJob, error) {
	if strings.TrimSpace(runID) == "" {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	row := s.db.QueryRow("SELECT "+selectPersonaJobCols+" FROM persona_jobs WHERE run_id = ? ORDER BY created_at DESC LIMIT 1", strings.TrimSpace(runID))
	j, err := scanPersonaJobRow(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func (s *oncallStore) UpdatePersonaJob(id string, p personaJobPatch) (*oncallPersonaJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	if p.PersonaTodoID == nil && p.PersonaSessionID == nil && p.ProgressMessageID == nil && p.Status == nil {
		return s.getPersonaJobLocked(id)
	}
	if _, err := s.db.Exec(`UPDATE persona_jobs SET
 persona_todo_id=COALESCE(?,persona_todo_id),persona_session_id=COALESCE(?,persona_session_id),
 progress_message_id=COALESCE(?,progress_message_id),status=COALESCE(?,status),updated_at=? WHERE id=?`,
		p.PersonaTodoID, p.PersonaSessionID, p.ProgressMessageID, p.Status, time.Now().UnixMilli(), id); err != nil {
		return nil, err
	}
	return s.getPersonaJobLocked(id)
}

func (s *oncallStore) ListActiveInvestigatingCases() ([]activeInvestigatingCase, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil, fmt.Errorf("store closed")
	}
	const q = `
SELECT c.id,c.seq,c.chat_name,CASE WHEN c.status='closed' THEN '' ELSE COALESCE(json_extract(e.evidence_json,'$.agy_conversation_id'),'') END,
 COALESCE(j.persona_todo_id,''),COALESCE(j.persona_session_id,''),r.id,r.started_at
FROM oncall_runs r JOIN oncall_cases c ON c.id=r.case_id
 LEFT JOIN oncall_evidence e ON e.run_id=r.id
 LEFT JOIN persona_jobs j ON j.run_id=r.id AND j.case_id=c.id
WHERE r.status='running' ORDER BY r.started_at`
	rows, err := s.db.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]activeInvestigatingCase, 0)
	for rows.Next() {
		var c activeInvestigatingCase
		if err := rows.Scan(
			&c.CaseID,
			&c.CaseSeq,
			&c.ChatName,
			&c.AgyConversationID,
			&c.PersonaTodoID,
			&c.PersonaSessionID,
			&c.RunID,
			&c.RunStartedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func truncRunesRaw(s string, maxLen int) string {
	r := []rune(s)
	if maxLen <= 0 || len(r) <= maxLen {
		return s
	}
	return string(r[:maxLen])
}
