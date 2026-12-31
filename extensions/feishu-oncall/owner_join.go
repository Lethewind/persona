package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

const ownerJoinEvent = "im.chat.member.user.added_v1"

type membership struct {
	ID       string
	Chat     string
	Inviter  string
	Profile  string
	Owner    string
	Received int64
	State    string
	Reason   string
}

func (c extConfig) watchJoins() bool {
	return c.JoinMode != "" && c.JoinMode != "off" && c.JoinProfile != "" && strings.HasPrefix(c.OwnerUnionID, "on_") && workflowID.MatchString(c.OwnerUnionID)
}

// Only the dedicated CLI subscription may call this entry. Group messages
// and archive text never supply membership changes or operator identities.
func (b *feishuBot) ownerJoin(ctx context.Context, raw map[string]any) {
	if !b.cfg.watchJoins() {
		return
	}
	header, _ := raw["header"].(map[string]any)
	event, _ := raw["event"].(map[string]any)
	id, chat := strField(header, "event_id"), strField(event, "chat_id")
	app := strField(header, "app_id")
	if strField(header, "event_type") != ownerJoinEvent || !workflowID.MatchString(id) || !appIDConfigRe.MatchString(app) || !validFeishuOpenChatIDRe.MatchString(chat) {
		return
	}
	users, _ := event["users"].([]any)
	found := false
	for _, u := range users {
		user, _ := u.(map[string]any)
		uid, _ := user["user_id"].(map[string]any)
		if strField(uid, "union_id") == b.cfg.OwnerUnionID {
			found = true
			break
		}
	}
	if !found {
		return
	}
	op, _ := event["operator_id"].(map[string]any)
	stamp, err := strconv.ParseInt(strField(header, "create_time"), 10, 64)
	if err != nil || time.UnixMilli(stamp).Before(b.now().Add(-24*time.Hour)) || time.UnixMilli(stamp).After(b.now().Add(5*time.Minute)) {
		return
	}
	m := membership{ID: traceDigest(app + "/" + chat + "/" + id)[:32], Chat: chat, Inviter: strField(op, "union_id"), Profile: b.joinTarget(), Owner: b.cfg.OwnerUnionID, Received: stamp, State: "checking"}
	external, known := event["external"].(bool)
	if !workflowID.MatchString(m.Inviter) || !strings.HasPrefix(m.Inviter, "on_") {
		m.Inviter = ""
	}
	switch {
	case !known || external:
		m.State, m.Reason = "skipped", "external"
	case m.Inviter == "" || m.Inviter == m.Owner:
		m.State, m.Reason = "skipped", "unknown"
	case !b.allowedJoin(m, strField(event, "name")):
		m.State, m.Reason = "skipped", "policy"
	}
	var inserted int64
	err = b.store.workflow(func(db *sql.DB) error {
		res, e := db.Exec("INSERT OR IGNORE INTO owner_joins(id,chat,inviter,profile,owner,received,state,reason) VALUES(?,?,?,?,?,?,?,?)", m.ID, m.Chat, m.Inviter, m.Profile, m.Owner, m.Received, m.State, m.Reason)
		if e == nil {
			inserted, e = res.RowsAffected()
		}
		return e
	})
	if err != nil || inserted == 0 {
		return
	}
	if m.State == "checking" {
		b.processJoin(ctx, m.ID, false)
	} else if b.onCaseMutated != nil {
		b.onCaseMutated("")
	}
}

func (b *feishuBot) joinTarget() string {
	return traceDigest(b.cfg.JoinProfile + "/" + b.Status().AppID)
}

func (b *feishuBot) allowedJoin(m membership, names ...string) bool {
	c := b.cfg
	if !c.watchJoins() || m.Owner != c.OwnerUnionID || m.Profile != b.joinTarget() || !configuredIDs(c.JoinChats)[m.Chat] || !configuredIDs(c.JoinInviters)[m.Inviter] || !b.isAllowedChat(m.Chat) {
		return false
	}
	if b.policyLoader != nil {
		p := b.policyLoader.Load()
		if blocked, _ := p.CheckChatBlocked("", m.Chat, names...); blocked {
			return false
		}
		if ignored, _ := p.CheckSenderIgnored(m.Inviter, ""); ignored {
			return false
		}
	}
	return true
}

func (b *feishuBot) joinSuppressed(chat string) bool {
	var seen bool
	_ = b.store.workflow(func(db *sql.DB) error {
		return db.QueryRow(`SELECT EXISTS(SELECT 1 FROM owner_joins WHERE chat=? AND received>=? AND state IN ('inviting','invited','uncertain'))`, chat, b.now().Add(-24*time.Hour).UnixMilli()).Scan(&seen)
	})
	return seen
}

func (s *oncallStore) joinRecords(id string) []membership {
	var result []membership
	_ = s.workflow(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT id,chat,inviter,profile,owner,received,state,reason FROM owner_joins
 WHERE (?1='' OR id=?1) ORDER BY received DESC,rowid DESC LIMIT 12`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m membership
			if err = rows.Scan(&m.ID, &m.Chat, &m.Inviter, &m.Profile, &m.Owner, &m.Received, &m.State, &m.Reason); err != nil {
				return err
			}
			result = append(result, m)
		}
		return rows.Err()
	})
	return result
}

func (b *feishuBot) processJoin(ctx context.Context, id string, confirmed bool) {
	if id == "" || b.bridge == nil {
		return
	}
	b.joinLock.Lock()
	defer b.joinLock.Unlock()
	rows := b.store.joinRecords(id)
	if len(rows) != 1 {
		return
	}
	m := rows[0]
	if !confirmed && m.State != "checking" {
		return
	}
	if confirmed {
		if b.cfg.JoinMode != "confirm" && b.cfg.JoinMode != "auto" {
			return
		}
		switch m.State {
		case "review", "failed", "checking", "uncertain", "inviting":
		default:
			return
		}
	}
	defer func() {
		if b.onCaseMutated != nil {
			b.onCaseMutated("")
		}
	}()
	change := func(state, reason string) bool {
		err := b.store.workflow(func(db *sql.DB) error {
			_, e := db.Exec("UPDATE owner_joins SET state=?,reason=? WHERE id=?", state, reason, id)
			return e
		})
		return err == nil
	}
	if !b.allowedJoin(m) || b.now().Sub(time.UnixMilli(m.Received)) > 24*time.Hour {
		change("skipped", "policy")
		return
	}
	status := b.Status()
	if status.BotOpenID == "" || status.AppID == "" {
		if m.State != "uncertain" && m.State != "inviting" {
			change("failed", "identity")
		}
		return
	}
	uncertain := m.State == "inviting" || m.State == "uncertain"
	if !b.bridge.verifiedOwner(ctx, m.Owner) {
		if m.State != "uncertain" && m.State != "inviting" {
			change("failed", "identity")
		}
		return
	}
	group, err := inspectGroupChatForBot(ctx, b.bridge, m.Chat, status.AppID)
	if err != nil {
		if !uncertain {
			change("failed", "group")
		}
		return
	}
	if group.IsExternal || group.MemberCount > b.cfg.MaxGroupMembers || !b.allowedJoin(m, group.ChatName, group.ZhName, group.EnName) {
		change("skipped", "policy")
		return
	}
	if group.BotAlreadyInChat {
		if uncertain {
			b.verifyJoin(ctx, m, change)
			return
		}
		change("present", "present")
		return
	}
	if uncertain {
		change("uncertain", "verify")
		return
	}
	switch b.cfg.JoinMode {
	case "observe":
		change("observe", "observe")
		return
	case "confirm":
		if !confirmed {
			change("review", "review")
			return
		}
	case "auto":
	default:
		return
	}
	if b.joinSuppressed(m.Chat) {
		change("skipped", "duplicate")
		return
	}
	if ctx.Err() != nil || !b.allowedJoin(m, group.ChatName, group.ZhName, group.EnName) {
		change("skipped", "policy")
		return
	}
	// Commit the attempt before the external write. A lost acknowledgment is
	// checked by reading group membership, never by repeating the invitation.
	if !change("inviting", "verify") {
		return
	}
	b.mu.Lock()
	b.suppressBotAddedUntil[m.Chat] = b.now().Add(10 * time.Minute)
	b.mu.Unlock()
	ok, _, err := b.bridge.InviteBotToChat(ctx, m.Chat, status.AppID)
	if err != nil {
		change("uncertain", "verify")
		return
	}
	if !ok {
		change("failed", "invite")
		return
	}
	b.verifyJoin(ctx, m, change)
}

func (b *feishuBot) verifyJoin(ctx context.Context, m membership, change func(string, string) bool) {
	name, kind := b.lookupChat(ctx, m.Chat)
	if name == "" || kind != "group" || !b.allowedJoin(m, name) {
		change("uncertain", "verify")
		return
	}
	_ = b.store.RecordChatType(m.Chat, kind)
	change("invited", "invited")
}

func (b *cliFeishuBridge) verifiedOwner(ctx context.Context, owner string) bool {
	raw, err := runLarkCLIJSON(ctx, 8*time.Second, "api", "GET", "/open-apis/authen/v1/user_info", "--as", "user")
	var info struct {
		Data struct {
			Union string `json:"union_id"`
		} `json:"data"`
	}
	return err == nil && json.Unmarshal(raw, &info) == nil && info.Data.Union == owner
}
