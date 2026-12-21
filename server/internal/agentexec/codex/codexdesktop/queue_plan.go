package codexdesktop

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// queueInput is one input element of a persistent queue entry.
type queueInput = queueInputItem

// QueueItem is the planner-facing name for the canonical QueueEntry. The entry
// additionally carries the Persona client message id used by Send-now and
// withdrawal reconciliation.
type QueueItem = QueueEntry

// ExtractSnapshot returns display texts and Persona client message ids.
func ExtractSnapshot(entries []QueueItem) (texts, clientIDs []string) {
	texts = make([]string, 0, len(entries))
	clientIDs = make([]string, 0, len(entries))
	for _, e := range entries {
		if tx := e.Text(); tx != "" {
			texts = append(texts, tx)
		}
		if cid := e.ClientMsgID(); cid != "" {
			clientIDs = append(clientIDs, cid)
		}
	}
	return texts, clientIDs
}

// ContainsClientID reports whether ids contains target case-insensitively.
func ContainsClientID(ids []string, target string) bool {
	if target == "" {
		return false
	}
	for _, cid := range ids {
		if cid != "" && strings.EqualFold(cid, target) {
			return true
		}
	}
	return false
}

// FirstTrimmedNonEmpty returns the first non-whitespace value, trimmed.
func FirstTrimmedNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// PlanQueuedNow selects the unique persistent entry a Send-now for want must
// steer into the running turn. See the node nodekit planner for the matching
// and attachment-safety rules.
func PlanQueuedNow(want string, entries []QueueItem) (QueueItem, *rpc.Error) {
	return planQueuedEntry(want, entries, true)
}

// PlanQueuedStart selects the unique entry to start on an idle interrupted
// thread via thread/queue/start.
func PlanQueuedStart(want string, entries []QueueItem) (QueueItem, *rpc.Error) {
	var zero QueueItem
	if len(entries) == 0 {
		return zero, &rpc.Error{Code: "nothing_queued", Message: "Nothing is queued for the Codex conversation any more."}
	}
	if want == "" && len(entries) == 1 && entries[0].HasID() {
		return entries[0], nil
	}
	return planQueuedEntry(want, entries, false)
}

func planQueuedEntry(want string, entries []QueueItem, requireTextOnly bool) (QueueItem, *rpc.Error) {
	var zero QueueItem
	if want == "" {
		return zero, &rpc.Error{Code: "nothing_queued", Message: "Nothing is queued for the Codex conversation any more."}
	}
	if len(entries) == 0 {
		return zero, &rpc.Error{Code: "send_now_unsupported", Message: "This Codex surface keeps its queue in the terminal, so Persona cannot send it now without risking a duplicate."}
	}
	var matches []QueueItem
	for _, e := range entries {
		if !e.HasID() {
			continue
		}
		if QueueTextMatches(want, e.Text()) {
			if requireTextOnly && !e.TextOnly() {
				return zero, &rpc.Error{Code: "send_now_unsupported", Message: "The queued Codex entry carries an attachment or non-text input, so Persona cannot safely send only its text and remove it."}
			}
			matches = append(matches, e)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return zero, &rpc.Error{Code: "send_now_unrecognized", Message: "The queued Codex message is not in its app-server queue, so it cannot be sent safely."}
	default:
		return zero, &rpc.Error{Code: "send_now_unrecognized", Message: "Several identical Codex messages are queued; Persona cannot tell which one to send now."}
	}
}

// QueueTextMatches compares projected queue text with the stored text, tolerating
// the terminal's "↳ " prefix, whitespace and one-line truncation.
func QueueTextMatches(projected, stored string) bool {
	p := normalizeQueueText(projected)
	s := normalizeQueueText(stored)
	if p == "" || s == "" {
		return false
	}
	if p == s {
		return true
	}
	const minPrefix = 24
	if len(p) >= minPrefix && len(s) > len(p) && s[:len(p)] == p {
		return true
	}
	if len(s) >= minPrefix && len(p) > len(s) && p[:len(s)] == s {
		return true
	}
	return false
}

func normalizeQueueText(s string) string {
	out := make([]rune, 0, len(s))
	space := false
	for _, r := range s {
		if r == '↳' {
			continue
		}
		if r == ' ' || r == '\n' || r == '\t' || r == '\r' {
			space = true
			continue
		}
		if space && len(out) > 0 {
			out = append(out, ' ')
		}
		space = false
		out = append(out, r)
	}
	return string(out)
}

// ParseCodexSourceObject parses a Codex session_meta / state DB subagent source
// object, returning the parent thread id and guardian/subagent flags.
func ParseCodexSourceObject(raw json.RawMessage) (parent string, guardian, sub bool) {
	var top struct {
		Subagent json.RawMessage `json:"subagent"`
	}
	if json.Unmarshal(raw, &top) != nil || len(top.Subagent) == 0 || string(top.Subagent) == "null" {
		return "", false, false
	}
	var spawn struct {
		ThreadSpawn struct {
			Parent string `json:"parent_thread_id"`
		} `json:"thread_spawn"`
		Other string `json:"other"`
	}
	if top.Subagent[0] == '{' && json.Unmarshal(top.Subagent, &spawn) == nil {
		parent, guardian = spawn.ThreadSpawn.Parent, spawn.Other == "guardian"
	}
	return parent, guardian, true
}

// PickLatestQueueDB returns the highest-numbered queue_<N>.sqlite path inside
// home from directory entry names.
func PickLatestQueueDB(home string, names []string) string {
	db, version := "", -1
	for _, name := range names {
		if !strings.HasPrefix(name, "queue_") || !strings.HasSuffix(name, ".sqlite") {
			continue
		}
		v, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(name, "queue_"), ".sqlite"))
		if err == nil && v > version {
			db, version = filepath.Join(home, name), v
		}
	}
	return db
}

// LatestQueueDB returns the highest-numbered queue_*.sqlite path in home via glob.
func LatestQueueDB(home string) string {
	paths, _ := filepath.Glob(filepath.Join(home, "queue_*.sqlite"))
	db, version := "", -1
	for _, path := range paths {
		v, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "queue_"), ".sqlite"))
		if err == nil && v > version {
			db, version = path, v
		}
	}
	return db
}

// NativeSQLQuery reads queue rows through the node sqlite helper.
type NativeSQLQuery func(ctx context.Context, dbPath, sql string, into any) error

type nativeItem struct {
	text        string
	clientMsgID string
}

type nativeCacheEntry struct {
	sync.Mutex
	at    time.Time
	stamp string
	rows  map[string][]nativeItem
	err   error
}

// NativeQueueCache caches parsed queue_*.sqlite contents per home, keyed by a
// caller-supplied DB/WAL stamp. Its zero value is ready to use.
type NativeQueueCache struct {
	mu     sync.Mutex
	byHome map[string]*nativeCacheEntry
}

// Delete removes cached entries for the given homes.
func (c *NativeQueueCache) Delete(homes ...string) {
	c.mu.Lock()
	for _, home := range homes {
		delete(c.byHome, home)
	}
	c.mu.Unlock()
}

// Has reports whether a cached entry exists for home.
func (c *NativeQueueCache) Has(home string) bool {
	c.mu.Lock()
	_, ok := c.byHome[home]
	c.mu.Unlock()
	return ok
}

// ReadDB reads and projects the queue DB at db for home. An empty db clears the
// cache and reports no database.
func (c *NativeQueueCache) ReadDB(
	home, db string,
	errRetry time.Duration,
	stampFor func(dbPath string) string,
	query NativeSQLQuery,
) (texts map[string][]string, clientIDs map[string][]string, hasDB bool, err error) {
	if db == "" {
		c.Delete(home)
		return map[string][]string{}, map[string][]string{}, false, nil
	}
	c.mu.Lock()
	if c.byHome == nil {
		c.byHome = map[string]*nativeCacheEntry{}
	}
	entry := c.byHome[home]
	if entry == nil {
		entry = &nativeCacheEntry{}
		c.byHome[home] = entry
	}
	c.mu.Unlock()

	entry.Lock()
	defer entry.Unlock()

	stamp := stampFor(db)
	if stamp == entry.stamp && (entry.err == nil || time.Since(entry.at) < errRetry) {
		if entry.err != nil {
			return nil, nil, true, entry.err
		}
		tx, cids := projectNativeItems(entry.rows)
		return tx, cids, true, nil
	}

	entry.at, entry.stamp = time.Now(), stamp
	out, qerr := readNativeSQLite(db, query)
	entry.err = qerr
	if qerr != nil {
		entry.rows = nil
		return nil, nil, true, qerr
	}
	entry.rows = out
	tx, cids := projectNativeItems(out)
	return tx, cids, true, nil
}

func readNativeSQLite(db string, query NativeSQLQuery) (map[string][]nativeItem, error) {
	var rows []struct {
		Thread  string `json:"thread_id"`
		Payload string `json:"payload_json"`
	}
	if err := query(context.Background(), db, "SELECT thread_id, payload_json FROM queued_items ORDER BY thread_id, queue_order, created_at_ms, id", &rows); err != nil {
		return nil, err
	}
	out := map[string][]nativeItem{}
	for _, row := range rows {
		text, cid, ok := DecodePayload(row.Payload)
		if !ok {
			continue
		}
		out[row.Thread] = append(out[row.Thread], nativeItem{text: text, clientMsgID: cid})
	}
	return out, nil
}

// DecodePayload extracts display text and client id from one payload_json row.
func DecodePayload(raw string) (text, clientMsgID string, ok bool) {
	var payload struct {
		ClientID            string `json:"client_id"`
		ClientUserMessageID string `json:"client_user_message_id"`
		ClientUserMsgCamel  string `json:"clientUserMessageId"`
		UserInput           *struct {
			ClientID            string `json:"client_id"`
			ClientUserMessageID string `json:"client_user_message_id"`
			ClientUserMsgCamel  string `json:"clientUserMessageId"`
			Content             []struct {
				Type string `json:"type"`
				Text string `json:"text"`
				Path string `json:"path"`
			} `json:"content"`
		} `json:"UserInput"`
	}
	if json.Unmarshal([]byte(raw), &payload) != nil || payload.UserInput == nil {
		return "", "", false
	}
	var parts []string
	for _, input := range payload.UserInput.Content {
		switch input.Type {
		case "text":
			parts = append(parts, input.Text)
		case "localImage":
			parts = append(parts, "<attached_images>\n"+input.Path+"\n</attached_images>")
		}
	}
	cid := FirstTrimmedNonEmpty(
		payload.UserInput.ClientID,
		payload.UserInput.ClientUserMessageID,
		payload.UserInput.ClientUserMsgCamel,
		payload.ClientID,
		payload.ClientUserMessageID,
		payload.ClientUserMsgCamel,
	)
	return strings.Join(parts, "\n\n"), cid, true
}

func projectNativeItems(rows map[string][]nativeItem) (texts map[string][]string, clientIDs map[string][]string) {
	texts = make(map[string][]string, len(rows))
	clientIDs = make(map[string][]string, len(rows))
	for thread, list := range rows {
		if len(list) == 0 {
			continue
		}
		tx := make([]string, len(list))
		var cids []string
		for i, it := range list {
			tx[i] = it.text
			if it.clientMsgID != "" {
				cids = append(cids, it.clientMsgID)
			}
		}
		texts[thread] = tx
		if len(cids) > 0 {
			clientIDs[thread] = cids
		}
	}
	return texts, clientIDs
}
