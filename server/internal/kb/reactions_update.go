package kb

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

const (
	defaultReactionLinePrefix       = "[Reactions] "
	legacyChineseReactionLinePrefix = "[表情回复] " // i18n-ignore: archive data
	maxChatReactionRefs             = 50
	maxReactionRefSnippetRunes      = 120
)

var reactionSingleLineReplacer = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

func sanitizeReactionField(s string) string {
	return strings.TrimSpace(reactionSingleLineReplacer.Replace(s))
}

func ownerReactionKeys(m SourceMessage) []string {
	if len(m.Reactions) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(m.Reactions))
	var out []string
	for _, r := range m.Reactions {
		if !r.Mine {
			continue
		}
		k := sanitizeReactionField(r.Key)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	return out
}

func hasOwnerReaction(m SourceMessage) bool {
	for _, r := range m.Reactions {
		if r.Mine && sanitizeReactionField(r.Key) != "" {
			return true
		}
	}
	return false
}

func reactionSnippetFromText(text string) string {
	var body []string
	for _, raw := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if trimmed == "" || hasReactionLinePrefix(trimmed) {
			continue
		}
		body = append(body, trimmed)
	}
	return clipRunes(strings.Join(body, " "), maxReactionRefSnippetRunes)
}

func reactionRefFromLine(mid string, at time.Time, sender, text string, keys []string) ReactionRef {
	return ReactionRef{
		MessageID: ReactionMessageID(mid),
		At:        at,
		Sender:    sanitizeReactionField(sender),
		Snippet:   reactionSnippetFromText(text),
		Reactions: slices.Clone(keys),
	}
}

func reactionRefFromBlockRows(mid string, at time.Time, origRows []string, keys []string) ReactionRef {
	sender := ""
	var body []string
	if len(origRows) > 0 {
		first := strings.TrimSpace(strings.TrimPrefix(origRows[0], "- "))
		if len(first) > 6 && first[5] == ' ' {
			rest := first[6:]
			if s, txt, ok := strings.Cut(rest, ": "); ok {
				sender = sanitizeReactionField(s)
				if t := strings.TrimSpace(txt); t != "" && !hasReactionLinePrefix(t) {
					body = append(body, t)
				}
			} else if t := strings.TrimSpace(rest); t != "" {
				body = append(body, t)
			}
		}
	}
	for _, row := range origRows[1:] {
		trimmed := strings.TrimSpace(row)
		if trimmed == "" || hasReactionLinePrefix(trimmed) {
			continue
		}
		body = append(body, trimmed)
	}
	return ReactionRef{
		MessageID: ReactionMessageID(mid),
		At:        at,
		Sender:    sender,
		Snippet:   clipRunes(strings.Join(body, " "), maxReactionRefSnippetRunes),
		Reactions: slices.Clone(keys),
	}
}

func upsertChatReactionRef(refs []ReactionRef, ref ReactionRef) ([]ReactionRef, bool) {
	if ref.MessageID == "" || len(ref.Reactions) == 0 {
		return refs, false
	}
	next := make([]ReactionRef, len(refs))
	copy(next, refs)
	found := false
	for i := range next {
		if next[i].MessageID != ref.MessageID {
			continue
		}
		found = true
		if ref.Sender == "" {
			ref.Sender = next[i].Sender
		}
		if ref.Snippet == "" {
			ref.Snippet = next[i].Snippet
		}
		if ref.At.IsZero() {
			ref.At = next[i].At
		}
		if next[i].At.Equal(ref.At) && next[i].Sender == ref.Sender && next[i].Snippet == ref.Snippet && slices.Equal(next[i].Reactions, ref.Reactions) {
			return refs, false
		}
		next[i] = ref
		break
	}
	if !found {
		next = append(next, ref)
	}
	sort.SliceStable(next, func(i, j int) bool {
		if !next[i].At.Equal(next[j].At) {
			return next[i].At.After(next[j].At)
		}
		return next[i].MessageID > next[j].MessageID
	})
	if len(next) > maxChatReactionRefs {
		next = next[:maxChatReactionRefs]
	}
	if len(next) == len(refs) {
		same := true
		for i := range next {
			if next[i].MessageID != refs[i].MessageID || !next[i].At.Equal(refs[i].At) || next[i].Sender != refs[i].Sender || next[i].Snippet != refs[i].Snippet || !slices.Equal(next[i].Reactions, refs[i].Reactions) {
				same = false
				break
			}
		}
		if same {
			return refs, false
		}
	}
	return next, true
}

func removeChatReactionRef(refs []ReactionRef, messageID string) ([]ReactionRef, bool) {
	id := ReactionMessageID(messageID)
	if id == "" || len(refs) == 0 {
		return refs, false
	}
	for i := range refs {
		if refs[i].MessageID == id {
			next := make([]ReactionRef, 0, len(refs)-1)
			next = append(next, refs[:i]...)
			next = append(next, refs[i+1:]...)
			return next, true
		}
	}
	return refs, false
}

// hasReactionLinePrefix reports whether a trimmed continuation row carries a recognized reaction marker
// (English "[Reactions] " or legacy Chinese "[表情回复] ").
func hasReactionLinePrefix(trimmed string) bool {
	if len(trimmed) >= len(defaultReactionLinePrefix) &&
		strings.EqualFold(trimmed[:len(defaultReactionLinePrefix)], defaultReactionLinePrefix) {
		return true
	}
	return strings.HasPrefix(trimmed, legacyChineseReactionLinePrefix)
}

// extractExplicitReactionLine returns the last explicit reaction continuation line embedded in text, if any.
func extractExplicitReactionLine(text string) string {
	var found string
	for _, raw := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if hasReactionLinePrefix(trimmed) {
			found = trimmed
		}
	}
	return found
}

// appendFallbackReactions appends a formatted reaction continuation line during initial ingest when structured
// Reactions are present and m.Text does not already include an explicit reaction line.
func appendFallbackReactions(text string, m SourceMessage) string {
	if len(m.Reactions) == 0 || strings.TrimSpace(text) == "" || extractExplicitReactionLine(m.Text) != "" {
		return text
	}
	rx := formatFallbackReactionsLine(m.Reactions)
	if rx == "" {
		return text
	}
	return strings.TrimSpace(text) + "\n" + rx
}

// updateMessageReactions refreshes the indented reaction continuation line ("  [Reactions] ..." or
// legacy "  [表情回复] ...") in place for already-archived messages that arrive with updated emoji
// reactions. It preserves the original message body and attachment links untouched, updates the
// receipt body hash and retention ledger key atomically via ingestIntent (Version 1), and reopens
// chat compression coverage so summary.md picks up the new reaction confirmation.
//
// Idempotent: replaying the same reaction state produces no writes and no pending-count bump.
// Caller holds e.Store.ingestMu.
// pruneChatReactionRefsLocked removes any Chat.ReactionRefs whose archived day file no longer exists
// or whose receipt/message line has been pruned from the day file, persisting meta.json if changed.
// Caller holds s.chatMu and s.lockArchive().
func (s *Store) pruneChatReactionRefsLocked(id string, fallbackZone *time.Location) bool {
	c, ok := s.Chat(id)
	if !ok || len(c.ReactionRefs) == 0 {
		return false
	}
	zone := fallbackZone
	if rawZone, zerr := os.ReadFile(s.path(KindChat, id, "messages", zoneFile)); zerr == nil {
		if loaded, lerr := loadZone(strings.TrimSpace(string(rawZone))); lerr == nil {
			zone = loaded
		}
	}
	if zone == nil {
		zone = time.UTC
	}
	r, hasReceipts, _ := s.readReceipts(id)
	dayCache := map[string][]dayLine{}
	dayExists := map[string]bool{}
	loadLines := func(day string) ([]dayLine, bool) {
		if exists, cached := dayExists[day]; cached {
			return dayCache[day], exists
		}
		raw, err := os.ReadFile(s.path(KindChat, id, "messages", day+".md"))
		if err != nil {
			dayExists[day] = false
			return nil, false
		}
		_, _, dl := dayLines(string(raw))
		dayExists[day] = true
		dayCache[day] = dl
		return dl, true
	}
	kept := make([]ReactionRef, 0, len(c.ReactionRefs))
	for _, ref := range c.ReactionRefs {
		if ref.MessageID == "" || ref.At.IsZero() {
			continue
		}
		localAt := ref.At.In(zone)
		day := localAt.Format("2006-01-02")
		lines, exists := loadLines(day)
		if !exists {
			continue
		}
		hhmm := localAt.Format("15:04")
		if hasReceipts {
			if lr, hasLine := r.Lines[string(ref.MessageID)]; hasLine && lr.Hash != "" {
				matched := false
				for _, dl := range lines {
					ms := messages(dl.text)
					if len(ms) == 1 && len(ms[0].text) >= 6 && ms[0].text[5] == ' ' &&
						ms[0].text[:5] == hhmm && receiptBodyHash(ms[0].text[6:]) == lr.Hash {
						matched = true
						break
					}
				}
				if !matched {
					continue
				}
				kept = append(kept, ref)
				continue
			}
		}
		// History-imported refs (not in .receipts.json) and ID-only receipts without a hash
		// (e.g. receiveOnly duplicates or alignment-deleted lines): validate liveness directly
		// against the retained day-file message blocks.
		if !dayLinesContainReactionRef(lines, hhmm, ref) {
			continue
		}
		kept = append(kept, ref)
	}
	if len(kept) == len(c.ReactionRefs) {
		return false
	}
	if len(kept) == 0 {
		c.ReactionRefs = nil
	} else {
		c.ReactionRefs = kept
	}
	current := map[string]json.RawMessage{}
	if _, err := readJSON(s.entityPath(KindChat, id), &current); err != nil {
		return false
	}
	incoming := protectedEntity(c, &c.Tagging, current, false)
	if len(kept) == 0 {
		delete(incoming, "reaction_refs")
	}
	metaRaw, err := json.MarshalIndent(incoming, "", "  ")
	if err != nil {
		return false
	}
	metaPath := s.entityPath(KindChat, id)
	if err := writeFile(metaPath, metaRaw); err != nil {
		return false
	}
	s.meta.drop(metaPath)
	return true
}

func dayLinesContainReactionRef(lines []dayLine, hhmm string, ref ReactionRef) bool {
	for _, dl := range lines {
		rows := strings.Split(dl.text, "\n")
		if len(rows) == 0 {
			continue
		}
		first := strings.TrimSpace(strings.TrimPrefix(rows[0], "- "))
		if len(first) < 6 || first[5] != ' ' || first[:5] != hhmm {
			continue
		}
		parsed := reactionRefFromBlockRows(string(ref.MessageID), ref.At, rows, ref.Reactions)
		if parsed.Sender == ref.Sender && parsed.Snippet == ref.Snippet {
			return true
		}
	}
	return false
}

func (e *Engine) updateMessageReactions(src Source, sc SourceChat, cut time.Time, updates []SourceMessage, allowRefAdd bool) (bool, error) {
	if len(updates) == 0 {
		return false, nil
	}
	// Deduplicate by message ID, keeping the latest update in the batch for each ID.
	order := make([]string, 0, len(updates))
	byID := make(map[string]SourceMessage, len(updates))
	for _, m := range updates {
		if m.ID == "" {
			continue
		}
		if _, exists := byID[m.ID]; !exists {
			order = append(order, m.ID)
		}
		byID[m.ID] = m
	}
	if len(order) == 0 {
		return false, nil
	}

	s := e.Store
	id := ChatID(src.Name(), sc.ID)

	modifiedCount := 0
	refsChanged := false
	var finalChat Chat
	commitErr := func() error {
		s.chatMu.Lock()
		defer s.chatMu.Unlock()
		s.lockArchive()
		defer s.unlockArchive()
		if s.archiveClosed {
			return errArchiveClosed
		}
		if err := s.recoverIngestLocked(id); err != nil {
			return err
		}
		if _, err := s.settleChatLocked(id); err != nil {
			return err
		}
		r, err := s.receipts(src.Name(), sc.ID, id)
		if err != nil {
			return err
		}
		var chat Chat
		exists, err := readJSON(s.entityPath(KindChat, id), &chat)
		if err != nil || !exists {
			return err
		}
		if chat.Source != src.Name() || chat.SourceID != sc.ID {
			return fmt.Errorf("archive identity mismatch for %s", id)
		}
		c := &chat
		if err := attributeChat(c, src); err != nil {
			return err
		}
		zone := s.zoneLocked()
		for key, at := range r.IDs {
			if at.Before(cut) {
				_, serr := os.Stat(s.path(KindChat, id, "messages", at.In(zone).Format("2006-01-02")+".md"))
				if os.IsNotExist(serr) {
					delete(r.IDs, key)
					delete(r.Lines, key)
				}
			}
		}
		if rawZone, zerr := os.ReadFile(s.path(KindChat, id, "messages", zoneFile)); zerr == nil {
			if loaded, lerr := loadZone(strings.TrimSpace(string(rawZone))); lerr == nil {
				zone = loaded
			}
		}
		ledger, hasLedger, lerr := s.readLedger(id)

		type blockReplacement struct {
			last int
			rows []string
		}
		type dayState struct {
			rows         []string
			endsNL       bool
			lines        []dayLine
			handled      map[int]bool
			replacements map[int]blockReplacement
			modified     bool
		}
		days := map[string]*dayState{}
		loadDay := func(day string) (*dayState, error) {
			if ds, ok := days[day]; ok {
				return ds, nil
			}
			raw, rerr := os.ReadFile(s.path(KindChat, id, "messages", day+".md"))
			if rerr != nil {
				if os.IsNotExist(rerr) {
					days[day] = nil
					return nil, nil
				}
				return nil, rerr
			}
			rows, endsNL, lines := dayLines(string(raw))
			ds := &dayState{
				rows:         rows,
				endsNL:       endsNL,
				lines:        lines,
				handled:      map[int]bool{},
				replacements: map[int]blockReplacement{},
			}
			days[day] = ds
			return ds, nil
		}

		ledgerChanged := false
		var earliestAt time.Time

		for _, mid := range order {
			m := byID[mid]
			at, ok := r.IDs[mid]
			if !ok {
				continue
			}
			lr, hasLine := r.Lines[mid]
			if !hasLine || lr.Hash == "" {
				continue
			}
			wantRxLine := extractReactionLine(m)
			ownerKeys := ownerReactionKeys(m)
			if wantRxLine == "" && len(ownerKeys) == 0 && !m.ReactionsUpdated {
				continue
			}
			day := at.In(zone).Format("2006-01-02")
			hhmm := at.In(zone).Format("15:04")
			ds, derr := loadDay(day)
			if derr != nil {
				return derr
			}
			if ds == nil {
				continue
			}
			for i := range ds.lines {
				dl := &ds.lines[i]
				if dl.key == "" || ds.handled[dl.first] {
					continue
				}
				ms := messages(dl.text)
				if len(ms) != 1 || len(ms[0].text) < 6 || ms[0].text[5] != ' ' {
					continue
				}
				if ms[0].text[:5] != hhmm || receiptBodyHash(ms[0].text[6:]) != lr.Hash {
					continue
				}
				origRows := ds.rows[dl.first : dl.last+1]
				newBlockRows, blockChanged := upsertReactionBlockRows(origRows, wantRxLine)
				ds.handled[dl.first] = true
				if len(ownerKeys) > 0 {
					if allowRefAdd {
						ref := reactionRefFromBlockRows(mid, at, origRows, ownerKeys)
						if nextRefs, changed := upsertChatReactionRef(c.ReactionRefs, ref); changed {
							c.ReactionRefs = nextRefs
							refsChanged = true
						}
					}
				} else if m.ReactionsUpdated || len(m.Reactions) > 0 {
					if nextRefs, changed := removeChatReactionRef(c.ReactionRefs, mid); changed {
						c.ReactionRefs = nextRefs
						refsChanged = true
					}
				}
				if !blockChanged {
					break
				}
				newBlockText := strings.Join(newBlockRows, "\n")
				newMS := messages(newBlockText)
				if len(newMS) != 1 || len(newMS[0].text) < 6 {
					break
				}
				ds.replacements[dl.first] = blockReplacement{last: dl.last, rows: newBlockRows}
				ds.modified = true
				r.Lines[mid] = messageReceiptLine{Hash: receiptBodyHash(newMS[0].text[6:]), Mine: lr.Mine}
				if hasLedger && lerr == nil {
					if rule, ok := ledger.Lines[day][dl.key]; ok {
						delete(ledger.Lines[day], dl.key)
						if ledger.Lines[day] == nil {
							ledger.Lines[day] = map[string]string{}
						}
						ledger.Lines[day][lineKey(newBlockText)] = rule
						ledgerChanged = true
					}
				}
				modifiedCount++
				if earliestAt.IsZero() || at.Before(earliestAt) {
					earliestAt = at
				}
				break
			}
		}

		if modifiedCount == 0 && !refsChanged {
			return nil
		}

		updatedDays := map[string][]byte{}
		for day, ds := range days {
			if ds == nil || !ds.modified {
				continue
			}
			outRows := make([]string, 0, len(ds.rows)+len(ds.replacements))
			for i := 0; i < len(ds.rows); {
				if rep, ok := ds.replacements[i]; ok {
					outRows = append(outRows, rep.rows...)
					i = rep.last + 1
					continue
				}
				outRows = append(outRows, ds.rows[i])
				i++
			}
			out := strings.Join(outRows, "\n")
			if ds.endsNL && out != "" {
				out += "\n"
			}
			updatedDays[day] = []byte(out)
		}

		if modifiedCount > 0 {
			c.Pending += modifiedCount
			if !c.CoveredUntil.IsZero() && !earliestAt.IsZero() && earliestAt.Before(c.CoveredUntil) {
				c.CoveredUntil = earliestAt.Truncate(time.Minute)
			}
		}
		current := map[string]json.RawMessage{}
		if _, err := readJSON(s.entityPath(KindChat, id), &current); err != nil {
			return err
		}
		incoming := protectedEntity(c, &c.Tagging, current, false)
		if len(c.ReactionRefs) == 0 {
			delete(incoming, "reaction_refs")
		}
		metaRaw, err := json.MarshalIndent(incoming, "", "  ")
		if err != nil {
			return err
		}
		in := ingestIntent{Version: 1, ChatID: id, Days: updatedDays, Receipts: &r, Meta: metaRaw}
		if hasLedger && lerr == nil && ledgerChanged {
			if lraw, err := marshalLedgerBaseline(ledger); err == nil {
				in.Retention = lraw
			}
		}
		if err := s.installIngestLocked(&in, c); err != nil {
			return err
		}
		if err := json.Unmarshal(in.Meta, &finalChat); err != nil {
			return err
		}
		return nil
	}()
	if commitErr != nil {
		return false, commitErr
	}
	if modifiedCount == 0 && !refsChanged {
		return false, nil
	}
	if modifiedCount > 0 {
		s.notify(KindChat, id, "messages")
	}
	s.notify(KindChat, id, "metadata")
	if finalChat.ID != "" {
		e.index(KindChat, finalChat.ID, finalChat.Name, finalChat.Tagging, finalChat.OneLine, finalChat.LastAt)
	}
	return refsChanged, nil
}

// extractReactionLine returns the normalized single-line reaction annotation from m,
// preferring an explicit reaction line in m.Text and falling back to formatting m.Reactions.
// Returns "" when m carries no reactions (used to clear the continuation line on cancellation).
func extractReactionLine(m SourceMessage) string {
	if found := extractExplicitReactionLine(m.Text); found != "" {
		return found
	}
	if len(m.Reactions) == 0 {
		return ""
	}
	return formatFallbackReactionsLine(m.Reactions)
}

func formatFallbackReactionsLine(groups []history.SourceReaction) string {
	if len(groups) == 0 {
		return ""
	}
	formatTok := func(key, label string) string {
		key = sanitizeReactionField(key)
		label = sanitizeReactionField(label)
		if key == "" {
			return ""
		}
		if label == "" || strings.EqualFold(label, key) {
			return key
		}
		return key + "(" + label + ")"
	}
	uniqueOps := map[string]struct{}{}
	truncated := false
	for _, g := range groups {
		if g.Count > len(g.Operators) || len(g.Operators) == 0 {
			truncated = true
		}
		for _, op := range g.Operators {
			uniqueOps[cmp.Or(sanitizeReactionField(string(op.UserID)), sanitizeReactionField(op.UserName))] = struct{}{}
		}
	}
	if !truncated && len(uniqueOps) > 0 && len(uniqueOps) <= 5 {
		type personEntry struct {
			key    string
			name   string
			tokens []string
		}
		order := []string{}
		byUser := map[string]*personEntry{}
		for _, g := range groups {
			tok := formatTok(g.Key, g.Label)
			if tok == "" {
				continue
			}
			for _, op := range g.Operators {
				uid := sanitizeReactionField(string(op.UserID))
				uname := sanitizeReactionField(op.UserName)
				uk := cmp.Or(uid, uname, "?")
				pe := byUser[uk]
				if pe == nil {
					pe = &personEntry{key: uk, name: cmp.Or(uname, uid, "?")}
					byUser[uk] = pe
					order = append(order, uk)
				}
				pe.tokens = append(pe.tokens, tok)
			}
		}
		parts := make([]string, 0, len(order))
		for _, uk := range order {
			pe := byUser[uk]
			parts = append(parts, pe.name+": "+strings.Join(pe.tokens, ", "))
		}
		if len(parts) == 0 {
			return ""
		}
		return defaultReactionLinePrefix + strings.Join(parts, "; ")
	}
	parts := make([]string, 0, len(groups))
	for _, g := range groups {
		tok := formatTok(g.Key, g.Label)
		if tok == "" {
			continue
		}
		cnt := max(g.Count, len(g.Operators))
		if cnt > 1 {
			tok += fmt.Sprintf(" ×%d", cnt)
		}
		names := make([]string, 0, min(len(g.Operators), 3))
		for i, op := range g.Operators {
			if i >= 3 {
				break
			}
			names = append(names, cmp.Or(sanitizeReactionField(op.UserName), sanitizeReactionField(string(op.UserID)), "?"))
		}
		if len(names) > 0 {
			suffix := strings.Join(names, ", ")
			if cnt > len(names) {
				suffix += fmt.Sprintf(" +%d", cnt-len(names))
			}
			if g.Mine {
				suffix = "mine; " + suffix
			}
			tok += " (" + suffix + ")"
		} else if g.Mine {
			tok += " (mine)"
		}
		parts = append(parts, tok)
	}
	if len(parts) == 0 {
		return ""
	}
	return defaultReactionLinePrefix + strings.Join(parts, "; ")
}

// upsertReactionBlockRows keeps origRows[0] and every non-reaction continuation row intact,
// and inserts, replaces, or removes the single reaction continuation row.
func upsertReactionBlockRows(origRows []string, wantRxLine string) ([]string, bool) {
	if len(origRows) == 0 {
		return origRows, false
	}
	wantRxLine = sanitizeReactionField(wantRxLine)
	out := make([]string, 0, len(origRows)+1)
	out = append(out, origRows[0])
	for _, row := range origRows[1:] {
		if hasReactionLinePrefix(strings.TrimSpace(row)) {
			continue
		}
		out = append(out, row)
	}
	if wantRxLine != "" {
		out = append(out, "  "+wantRxLine)
	}
	return out, !slices.Equal(origRows, out)
}
