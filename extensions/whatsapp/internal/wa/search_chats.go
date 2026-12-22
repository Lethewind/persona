package wa

import (
	"errors"
	"sort"
	"strings"
	"unicode"
)

// SparseChatThreshold is the largest local message count at which a chat is
// considered sparsely synced: the primary phone very likely holds older history
// that whatsapp_history_backfill can pull into the local index.
const SparseChatThreshold = 5

// Fields a chat can be matched by in SearchChats (reported in ChatMatch.MatchedBy).
const (
	MatchChatName     = "chat_name"
	MatchFullName     = "full_name"
	MatchFirstName    = "first_name"
	MatchPushName     = "push_name"
	MatchBusinessName = "business_name"
	MatchPhone        = "phone"
)

// matchFieldOrder keeps MatchedBy deterministic.
var matchFieldOrder = []string{MatchChatName, MatchFullName, MatchFirstName, MatchPushName, MatchBusinessName, MatchPhone}

// ChatMatch is a chat whose name, linked contact names or phone match a search query.
type ChatMatch struct {
	Chat            Chat
	MatchedBy       []string
	LocalMessages   int
	MayNeedBackfill bool
}

// NeedsBackfill reports whether a chat with n local messages is sparse enough that
// older history should be backfilled before concluding a search found nothing.
// A chat with no local message has no anchor to backfill from and is not flagged.
func NeedsBackfill(n int) bool {
	return n > 0 && n <= SparseChatThreshold
}

// nameField is one searchable name/phone value with the field it came from.
type nameField struct {
	field string
	value string
}

// chatCandidate accumulates the searchable fields of one (possibly contact-only) chat.
type chatCandidate struct {
	chat   Chat
	exists bool // a chats row exists
	fields []nameField
}

// LocalMessageCounts returns the number of locally stored messages per chat JID.
// JIDs without any stored message map to 0.
func (s *Store) LocalMessageCounts(jids []string) (map[string]int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.localMessageCountsLocked(jids)
}

func (s *Store) localMessageCountsLocked(jids []string) (map[string]int, error) {
	out := make(map[string]int, len(jids))
	var uniq []any
	for _, j := range jids {
		if _, ok := out[j]; ok || j == "" {
			continue
		}
		out[j] = 0
		uniq = append(uniq, j)
	}
	if len(uniq) == 0 {
		return out, nil
	}
	q := `SELECT chat_jid, COUNT(*) FROM messages WHERE chat_jid IN (?` + strings.Repeat(",?", len(uniq)-1) + `) GROUP BY chat_jid`
	rows, err := s.db.Query(q, uniq...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var jid string
		var n int
		if err := rows.Scan(&jid, &n); err != nil {
			return nil, err
		}
		out[jid] = n
	}
	return out, rows.Err()
}

// SearchChats matches query against chat names (chats.name, chats.phone) and the
// names of linked contacts (contacts.full_name, first_name, push_name,
// business_name, phone), following jid, lid and the LID <-> phone mapping, so a
// chat whose own name is only a number is still found by its contact or business
// name, and a contact without a chats row is still reported.
//
// Matching is case-insensitive substring matching; with several whitespace
// separated terms every term must occur in at least one field of the chat. A
// phone-like query (digits with optional + - ( ) and spaces, at least 5 digits)
// matches phone numbers by their digits. When chatJID is set only that chat is
// considered. Results are ordered by latest activity and bounded by limit.
func (s *Store) SearchChats(query, chatJID string, limit int) ([]ChatMatch, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, errors.New("query is required")
	}
	if limit <= 0 {
		limit = 20
	}
	if chatJID != "" {
		chatJID = CanonicalizeChatJID(chatJID, s)
	}
	terms, phoneDigits := chatSearchTerms(query)
	if len(terms) == 0 && phoneDigits == "" {
		return nil, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	cands := map[string]*chatCandidate{}
	if err := s.collectChatCandidatesLocked(terms, phoneDigits, chatJID, cands); err != nil {
		return nil, err
	}
	if err := s.collectContactCandidatesLocked(terms, phoneDigits, chatJID, cands); err != nil {
		return nil, err
	}

	var matches []ChatMatch
	for jid, cand := range cands {
		if err := s.addLinkedContactFieldsLocked(jid, cand); err != nil {
			return nil, err
		}
		by := matchFields(cand.fields, terms, phoneDigits)
		if len(by) == 0 {
			continue
		}
		matches = append(matches, ChatMatch{Chat: cand.chat, MatchedBy: by})
	}
	sort.SliceStable(matches, func(i, j int) bool {
		a, b := matches[i].Chat, matches[j].Chat
		if !a.LastMsgTS.Equal(b.LastMsgTS) {
			return a.LastMsgTS.After(b.LastMsgTS)
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.JID < b.JID
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	jids := make([]string, 0, len(matches))
	for _, m := range matches {
		jids = append(jids, m.Chat.JID)
	}
	counts, err := s.localMessageCountsLocked(jids)
	if err != nil {
		return nil, err
	}
	for i := range matches {
		n := counts[matches[i].Chat.JID]
		matches[i].LocalMessages = n
		matches[i].MayNeedBackfill = NeedsBackfill(n)
	}
	return matches, nil
}

// chatSearchTerms lower-cases and splits query into terms. A phone-like query
// additionally yields its digits for phone matching.
func chatSearchTerms(query string) ([]string, string) {
	// Double quotes are dropped, as in buildFTSQuery, so "clean" matches like clean.
	var terms []string
	for _, f := range strings.Fields(strings.ToLower(query)) {
		if f = strings.ReplaceAll(f, `"`, ""); f != "" {
			terms = append(terms, f)
		}
	}
	digits := ""
	phoneLike := true
	for _, r := range query {
		switch {
		case r >= '0' && r <= '9':
			digits += string(r)
		case r == '+' || r == '-' || r == '(' || r == ')' || unicode.IsSpace(r):
		default:
			phoneLike = false
		}
	}
	if !phoneLike || len(digits) < 5 {
		digits = ""
	}
	return terms, digits
}

// likeAnyTerm builds "(lower(col) LIKE ? OR ...)" over every column and term, plus
// a digits pattern for the phone columns when the query is phone-like.
func likeAnyTerm(cols, phoneCols []string, terms []string, phoneDigits string) (string, []any) {
	var ors []string
	var args []any
	for _, t := range terms {
		p := "%" + escapeLike(t) + "%"
		for _, c := range cols {
			ors = append(ors, "lower("+c+`) LIKE ? ESCAPE '\'`)
			args = append(args, p)
		}
	}
	if phoneDigits != "" {
		p := "%" + phoneDigits + "%"
		for _, c := range phoneCols {
			ors = append(ors, c+" LIKE ?")
			args = append(args, p)
		}
	}
	return "(" + strings.Join(ors, " OR ") + ")", args
}

func (s *Store) collectChatCandidatesLocked(terms []string, phoneDigits, chatJID string, cands map[string]*chatCandidate) error {
	cond, args := likeAnyTerm([]string{"name", "phone"}, []string{"phone"}, terms, phoneDigits)
	q := `SELECT jid, kind, name, phone, unread_count, mention_count, muted_until, archived,
		last_msg_id, last_msg_ts, last_msg_text, last_msg_from, last_msg_mine,
		last_mention_id, last_mention_ts, avatar_id, avatar_url, member_count, updated_at
		FROM chats WHERE ` + cond
	if chatJID != "" {
		q += " AND jid = ?"
		args = append(args, chatJID)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		c, err := scanChat(rows)
		if err != nil {
			return err
		}
		cands[c.JID] = &chatCandidate{chat: c, exists: true}
	}
	return rows.Err()
}

func (s *Store) collectContactCandidatesLocked(terms []string, phoneDigits, chatJID string, cands map[string]*chatCandidate) error {
	cond, args := likeAnyTerm([]string{"full_name", "first_name", "push_name", "business_name", "phone"}, []string{"phone"}, terms, phoneDigits)
	rows, err := s.db.Query(`SELECT jid, lid, phone, push_name, full_name, first_name, business_name FROM contacts WHERE `+cond, args...)
	if err != nil {
		return err
	}
	var contacts []Contact
	for rows.Next() {
		var c Contact
		if err := rows.Scan(&c.JID, &c.LID, &c.Phone, &c.PushName, &c.FullName, &c.FirstName, &c.BusinessName); err != nil {
			rows.Close()
			return err
		}
		contacts = append(contacts, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, ct := range contacts {
		ch, exists, err := s.chatForContactLocked(ct)
		if err != nil {
			return err
		}
		if ch.JID == "" || (chatJID != "" && ch.JID != chatJID) {
			continue
		}
		if _, ok := cands[ch.JID]; ok {
			continue
		}
		cands[ch.JID] = &chatCandidate{chat: ch, exists: exists}
	}
	return nil
}

// chatForContactLocked finds the chat a contact belongs to through its jid, lid and
// the LID <-> phone mapping. Without a chats row it returns a synthetic DM summary
// keyed by the contact's canonical JID (exists = false).
func (s *Store) chatForContactLocked(ct Contact) (Chat, bool, error) {
	jid := NormalizeJID(ct.JID)
	lid := NormalizeJID(ct.LID)
	var keys []string
	add := func(k string) {
		if k == "" {
			return
		}
		for _, have := range keys {
			if have == k {
				return
			}
		}
		keys = append(keys, k)
	}
	add(s.lidToPN[jid])
	add(jid)
	add(s.lidToPN[lid])
	add(lid)
	add(s.pnToLID[jid])
	for _, k := range keys {
		c, ok, err := getChatDB(s.db, k)
		if err != nil {
			return Chat{}, false, err
		}
		if ok {
			return c, true, nil
		}
	}
	if len(keys) == 0 {
		return Chat{}, false, nil
	}
	canon := keys[0]
	return Chat{
		JID:   canon,
		Kind:  ChatKind(canon),
		Name:  ct.DisplayName(),
		Phone: firstNonEmpty(PhoneFromJID(canon), ct.Phone),
	}, false, nil
}

// addLinkedContactFieldsLocked fills cand.fields with the chat's own name and phone
// and those of every contact linked to it.
func (s *Store) addLinkedContactFieldsLocked(jid string, cand *chatCandidate) error {
	if cand.exists {
		cand.fields = append(cand.fields,
			nameField{MatchChatName, cand.chat.Name},
			nameField{MatchPhone, cand.chat.Phone})
	}
	keys := []string{jid}
	if pn, ok := s.lidToPN[jid]; ok {
		keys = append(keys, pn)
	}
	if lid, ok := s.pnToLID[jid]; ok {
		keys = append(keys, lid)
	}
	ph := make([]string, len(keys))
	args := make([]any, 0, 2*len(keys))
	for i, k := range keys {
		ph[i] = "?"
		args = append(args, k)
	}
	for _, k := range keys {
		args = append(args, k)
	}
	in := strings.Join(ph, ",")
	rows, err := s.db.Query(`SELECT phone, push_name, full_name, first_name, business_name FROM contacts
		WHERE jid IN (`+in+`) OR (lid != '' AND lid IN (`+in+`))`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var phone, push, full, first, biz string
		if err := rows.Scan(&phone, &push, &full, &first, &biz); err != nil {
			return err
		}
		cand.fields = append(cand.fields,
			nameField{MatchFullName, full},
			nameField{MatchFirstName, first},
			nameField{MatchPushName, push},
			nameField{MatchBusinessName, biz},
			nameField{MatchPhone, phone})
	}
	return rows.Err()
}

// matchFields reports which fields matched, or nil when some term is not found in
// any field (every term must match somewhere).
func matchFields(fields []nameField, terms []string, phoneDigits string) []string {
	hit := map[string]bool{}
	if phoneDigits != "" {
		for _, f := range fields {
			if f.field == MatchPhone && f.value != "" && strings.Contains(digitsOf(f.value), phoneDigits) {
				hit[MatchPhone] = true
			}
		}
	}
	if !hit[MatchPhone] {
		allFound := len(terms) > 0
		termHit := map[string]bool{}
		for _, t := range terms {
			found := false
			for _, f := range fields {
				if f.value != "" && strings.Contains(strings.ToLower(f.value), t) {
					found = true
					termHit[f.field] = true
				}
			}
			if !found {
				allFound = false
				break
			}
		}
		if allFound {
			for k := range termHit {
				hit[k] = true
			}
		}
	}
	if len(hit) == 0 {
		return nil
	}
	out := make([]string, 0, len(hit))
	for _, f := range matchFieldOrder {
		if hit[f] {
			out = append(out, f)
		}
	}
	return out
}

func digitsOf(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
