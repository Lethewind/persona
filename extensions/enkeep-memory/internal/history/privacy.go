package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"sync"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

// Policy skip reasons recorded in UnitOutcome.Reason. They are fixed enum-like
// strings and never contain chat text, keywords, sender labels or paths.
const (
	skipReasonPrivacyNoVisibleLines = "privacy_no_visible_lines"
	skipReasonUnsafeArchivedAnswer  = "unsafe_archived_answer"
	skipReasonModelRefused          = "model_refused"
)

// InputPrivacy is the history lane's per-unit content filter. The matchers are
// the same ones used by regular triage and the fast path: privacy keywords are
// canonical substring matches and blocked senders use the shared speaker
// equality/substring rules. DisplayName is the readable chat name when metadata
// was available; it is used only to decide whether the legacy ChatName field
// must be blanked.
type InputPrivacy struct {
	Keywords     []string
	BlockSenders []string
	DisplayName  string
}

func (p InputPrivacy) contentActive() bool {
	for _, list := range [][]string{p.Keywords, p.BlockSenders} {
		for _, value := range list {
			if strings.TrimSpace(value) != "" {
				return true
			}
		}
	}
	return false
}

// admit applies the privacy predicate before event-word scoring and before a
// message can enter the model request. Parsed speaker labels are checked too,
// so a blocked label cannot survive in the request's speaker field.
func (p InputPrivacy) admit(m KBMessage) bool {
	if !p.contentActive() {
		return true
	}
	l := norm.Parse(m.N, m.Text)
	if len(p.Keywords) > 0 && (triage.PrivateLine(l.Body, p.Keywords) || triage.PrivateLine(l.Speaker, p.Keywords)) {
		return false
	}
	if len(p.BlockSenders) > 0 && triage.BlockedSender(l.Speaker, p.BlockSenders) {
		return false
	}
	return true
}

// filterMessages returns the admitted messages and the number removed. With no
// content lists it returns the original slice unchanged, preserving the legacy
// scan and request path byte for byte.
func (p InputPrivacy) filterMessages(messages []KBMessage) ([]KBMessage, int) {
	if !p.contentActive() {
		return messages, 0
	}
	kept := make([]KBMessage, 0, len(messages))
	removed := 0
	for _, m := range messages {
		if p.admit(m) {
			kept = append(kept, m)
		} else {
			removed++
		}
	}
	return kept, removed
}

// privateChatIdentity reports which model-facing chat fields must be blanked.
// Chat is the stable queue id and ChatName historically carried the same value;
// a separately readable display name can also be the sensitive label even
// though this lane does not otherwise replace ChatName with it.
func (p InputPrivacy) privateChatIdentity(chat string) (chatPrivate, namePrivate bool) {
	if len(p.Keywords) == 0 {
		return false, false
	}
	chatPrivate = triage.PrivateLine(chat, p.Keywords)
	namePrivate = chatPrivate || (p.DisplayName != "" && triage.PrivateLine(p.DisplayName, p.Keywords))
	return chatPrivate, namePrivate
}

// privacyGuardID fingerprints the exact privacy/sender lists used for a fresh
// extraction. Only a hash is persisted in the done marker, never the configured
// words themselves. An empty result means no content filter was active.
func privacyGuardID(keywords, senders []string) string {
	kw := normalizedGuardList(keywords)
	bs := normalizedGuardList(senders)
	if len(kw) == 0 && len(bs) == 0 {
		return ""
	}
	h := sha256.New()
	for _, list := range [][]string{kw, bs} {
		for _, value := range list {
			// Length framing keeps the two list sections unambiguous.
			_, _ = h.Write([]byte{byte(len(value) >> 24), byte(len(value) >> 16), byte(len(value) >> 8), byte(len(value))})
			_, _ = h.Write([]byte(value))
		}
		_, _ = h.Write([]byte{0})
	}
	return "history-input-v1:" + hex.EncodeToString(h.Sum(nil))
}

func normalizedGuardList(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, raw := range values {
		v := strings.TrimSpace(raw)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// chatNameResolver reads each chat's display name at most once per executor
// round. Blocked-chat prefiltering resolves names only when BlockChats is
// non-empty; privacy-only runs resolve lazily for fresh-extraction units that
// actually reach a model request. Concurrent workers may share one resolver.
type chatNameResolver struct {
	kb KBReader

	mu      sync.Mutex
	entries map[string]*chatNameEntry
}

type chatNameEntry struct {
	once sync.Once
	name string
	err  error
}

func newChatNameResolver(kb KBReader) *chatNameResolver {
	return &chatNameResolver{kb: kb, entries: make(map[string]*chatNameEntry)}
}

func (r *chatNameResolver) resolve(ctx context.Context, chat string) (string, error) {
	r.mu.Lock()
	e := r.entries[chat]
	if e == nil {
		e = &chatNameEntry{}
		r.entries[chat] = e
	}
	r.mu.Unlock()
	e.once.Do(func() {
		meta, err := r.kb.GetChatMeta(ctx, chat)
		if err == nil {
			e.name = meta.Name
		}
		e.err = err
	})
	return e.name, e.err
}

func (r *chatNameResolver) name(ctx context.Context, chat string) string {
	name, _ := r.resolve(ctx, chat)
	return name
}

// filterBlockedChats removes queue items whose chat id or readable display name
// matches BlockChats before shadow-done filtering, planning reads, replay,
// extraction and commit. Excluded items stay pending, exactly like source-scope
// exclusions, so a later configuration change can admit them without a new
// discovery pass.
//
// An id match needs no metadata. If the id does not match and metadata lookup
// fails with anything other than ErrKBChatNotFound, the unit is excluded
// fail-closed and counted separately: a transient lookup error must not turn a
// display-name-only block into an allow decision. ErrKBChatNotFound keeps the
// legacy id-only behavior because the chat itself is gone.
func filterBlockedChats(ctx context.Context, items []QueueItem, block []string, names *chatNameResolver) (kept []QueueItem, excluded, metaFailed int) {
	if len(block) == 0 {
		return items, 0, 0
	}
	kept = make([]QueueItem, 0, len(items))
	for _, it := range items {
		if triage.BlockedChat(block, it.Chat, "") {
			excluded++
			continue
		}
		name, err := names.resolve(ctx, it.Chat)
		if err != nil && !errors.Is(err, ErrKBChatNotFound) {
			metaFailed++
			continue
		}
		if triage.BlockedChat(block, it.Chat, name) {
			excluded++
			continue
		}
		kept = append(kept, it)
	}
	return kept, excluded, metaFailed
}

// dayHasVisibleText reports whether any canonical message text remains after
// filtering. It is used to prevent an empty model request.
func dayHasVisibleText(messages []KBMessage) bool {
	return strings.TrimSpace(strings.Join(CanonicalDayLines(messages), "\n")) != ""
}
