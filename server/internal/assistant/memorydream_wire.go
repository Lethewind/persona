package assistant

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memorydream"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/privacy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// The memory dreaming's side of the root package (internal/assistant/memorydream): the component and its Host; the two
// privacy gates the Host answers (the origin isolation and the knowledge base write check), which read the guests',
// the origins' and the to-dos' books under their locks, the info tags and the categories, and so stay with them; the
// switch the settings' view and tool read; and the root's names for what service_run.go and profile.go call.

// memoryDreams is the Service's memory dreaming (internal/assistant/memorydream). A Service gets it at its first use,
// including a Service a test builds as a literal, so Loop, Routes, and recovery share in-flight operation tracking.
func (s *Service) memoryDreams() *memorydream.Component {
	if c := s.backgroundComponents.memoryDream.Load(); c != nil {
		return c
	}
	c := memorydream.New(memoryDreamHost{s, s, s})
	if s.backgroundComponents.memoryDream.CompareAndSwap(nil, c) {
		return c
	}
	return s.backgroundComponents.memoryDream.Load()
}

// memoryDreamLoop runs the memory dreaming until ctx ends (service_run.go).
func (s *Service) memoryDreamLoop(ctx context.Context) { s.memoryDreams().Loop(ctx) }

// memoryDreamRoutes serves the memory dreaming's review routes (profile.go).
func (s *Service) memoryDreamRoutes() { s.memoryDreams().Routes() }

// memoryDreamingOn says whether memory dreaming is on in settings v: a saved choice wins over the manager's default,
// which is false unless configured.
func (s *Service) memoryDreamingOn(ctx context.Context, v Settings) bool {
	if v.MemoryDreaming != nil {
		return *v.MemoryDreaming
	}
	return s.hello(ctx).Assistant.MemoryDreaming
}

// memoryDreaming says whether memory dreaming is on now.
func (s *Service) memoryDreaming(ctx context.Context) bool {
	return s.memoryDreamingOn(ctx, s.settings(ctx))
}

// memoryDreamUserText is the text the owner typed in item it, as a conversation's extension reads it; false for
// anything else.
func memoryDreamUserText(it proto.Item) (string, bool) {
	msg, ok := extensionMessage(it)
	return msg.Text, ok
}

// memoryDreamHost is the memory dreaming's Host: the Service it forwards to, held in a field (platform_host.go says
// why).
type memoryDreamHost struct {
	platform.Base
	platform.Routes
	s *Service
}

var _ memorydream.Host = memoryDreamHost{}

// Binding reads the settings once: the confirmed main computer is worked out from that same read, when a pass asks.
func (h memoryDreamHost) Binding(ctx context.Context) memorydream.Binding {
	s := h.s
	cfg := s.settings(ctx)
	return memorydream.NewBinding(cfg.MachineID, cfg.Main, s.memoryDreamingOn(ctx, cfg), func(ctx context.Context) string {
		return s.confirmedMainMachine(ctx, cfg)
	}).WithLeaderSources(s.supervisors(ctx), s.directionMachineNow)
}

func (h memoryDreamHost) ConversationAvailable(ctx context.Context, machine, id string) error {
	return h.s.conversationAvailable(ctx, machine, id)
}

func (h memoryDreamHost) ConversationIDAvailable(ctx context.Context, id string) error {
	return h.s.conversationIDAvailable(ctx, id)
}

func (h memoryDreamHost) ConversationRowSpace(ctx context.Context, row proto.Session) (string, bool) {
	return h.s.logicalHistory().ConversationRowSpace(ctx, row)
}

func (h memoryDreamHost) HasBotInboxItem(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool) bool {
	return h.s.ownerStyleHasBotInboxItem(ctx, target, chats, targetIDs)
}

func (h memoryDreamHost) HistorySession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	return h.s.historySession(ctx, machine, sid)
}

func (h memoryDreamHost) HoldDeletes() func() { return h.s.conversationGuard.HoldRead() }

func (h memoryDreamHost) InboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.s.inboxConfigFresh(ctx)
}

func (h memoryDreamHost) IsAssistantRow(c proto.Session) bool { return h.s.isAssistantRow(c) }

func (h memoryDreamHost) JustMeNow(machine, session string) bool {
	return h.s.justMeNow(machine, session)
}

func (h memoryDreamHost) KBWriteAllowed(ctx context.Context, text, session string) bool {
	return h.s.memoryDreamStyleKBWriteAllowed(ctx, text, session)
}

func (h memoryDreamHost) Knowledge() *knowledge.Component { return h.s.knowledge }

func (h memoryDreamHost) LogicalIndex() (map[[2]string]*db.LogicalConversation, error) {
	_, rows, err := h.s.logicalHistory().ReadLogicalIndex(false)
	return rows, err
}

func (h memoryDreamHost) ManagerID() string { return h.s.id }

func (h memoryDreamHost) Models() *models.Component { return h.s.models() }

func (h memoryDreamHost) OriginBlocked(ctx context.Context, machine, session string, visCfg *assistantwire.InboxVisibilityConfig, devices []Device) bool {
	return h.s.checkDreamStyleOriginBlocked(ctx, machine, session, visCfg, devices)
}

func (h memoryDreamHost) OwnerStyle() *ownerstyle.Component { return h.s.ownerstyle() }

func (h memoryDreamHost) PhysicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error) {
	return h.s.physicalLogicalIndex(index, machine, session)
}

func (h memoryDreamHost) QueryInboxConfig(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.s.queryInboxConfig(ctx)
}

func (h memoryDreamHost) ReadNotedSpaces(ctx context.Context, ids []string) (map[string]string, error) {
	return h.s.readNotedSpaces(ctx, ids)
}

func (h memoryDreamHost) SameMachine(a, b string) bool { return h.s.sameMachine(a, b) }

func (h memoryDreamHost) SessionBusy(ctx context.Context, machine, session string) bool {
	return h.s.schedule().SessionBusy(ctx, machine, session)
}

// ShadowedAssistant reads the settings when it runs.
func (h memoryDreamHost) ShadowedAssistant(ctx context.Context, machine, id string) bool {
	s := h.s
	return s.isShadowedAssistant(s.settings(ctx), machine, id)
}

func (h memoryDreamHost) SpaceCwd(ctx context.Context, d Device, space string) string {
	return h.s.spaceCwd(ctx, d, space)
}

func (h memoryDreamHost) UserText(it proto.Item) (string, bool) { return memoryDreamUserText(it) }

// checkDreamStyleOriginBlocked is the memory dreaming's origin isolation (the Host's OriginBlocked: the style pass, and
// the filter of the sources the status and the proposals show, ask it), failing closed: the session must be on the
// owner's own assistant computer and positively verified as personal, not a guest's, an extension's or a Lark agent's,
// not in a space, not Health, not Just me, with no info tag pending, no excluded Inbox item as its origin, no to-do
// tied to it in a space or isolated, and no sensitive conversation category. It reads the settings when it runs.
func (s *Service) checkDreamStyleOriginBlocked(
	ctx context.Context,
	machine, session string,
	visCfg *assistantwire.InboxVisibilityConfig,
	devices []Device,
) bool {
	cfg := s.settings(ctx)
	if !s.sameMachine(machine, cfg.MachineID) {
		return true
	}
	if s.dreamStyleOriginSessionIsGuest(ctx, session) {
		return true
	}
	originKind, originRef, untrusted := s.dreamStyleOriginSessionInfo(ctx, session)
	if untrusted {
		return true
	}
	if originKind == OriginInbox && originRef != "" && s.ownerStyleInboxItemIDExcluded(ctx, originRef, visCfg) {
		return true
	}
	if s.infoTagWaiting.Has(session) {
		return true
	}

	verifiedPersonal := false
	if sp, _ := s.selfSpace(ctx, session); sp != "" {
		return true
	}
	dirMach := s.directionMachine(ctx, cfg, session)
	if cwd := s.callerCwd(ctx, dirMach, session); cwd != "" {
		if runSpace(proto.Session{Cwd: cwd}) != "" {
			return true
		}
		verifiedPersonal = true
	}
	noted, err := s.readNotedSpaces(ctx, []string{session})
	if err != nil {
		return true
	}
	if sp, ok := noted[session]; ok {
		if sp != "" {
			return true
		}
		verifiedPersonal = true
	}

	seenMachines := map[string]bool{}
	checkMachine := func(mid string) bool {
		mid = s.canonical(strings.TrimSpace(mid))
		if mid == "" || seenMachines[mid] {
			return false
		}
		seenMachines[mid] = true
		if s.justMeNow(mid, session) {
			return true
		}
		if c, ok := s.session(ctx, mid, session); ok {
			if spaceOf(c) != "" || runSpace(c) != "" {
				return true
			}
			if !(s.logicalHistory().IsLogicalOfflineRow(c) && c.Space == "" && c.Cwd == "") &&
				!(c.Status == proto.StatusOffline && c.Space == "" && c.Cwd == "") {
				verifiedPersonal = true
			}
		}
		if del, ok, delErr := s.deletedConversation(ctx, mid, session); delErr != nil || (ok && del.Space != "") {
			return true
		} else if ok {
			verifiedPersonal = true
		}
		return false
	}
	if checkMachine(machine) || checkMachine(cfg.MachineID) || checkMachine(cfg.mainRouteMachine()) || checkMachine(dirMach) {
		return true
	}
	for _, d := range devices {
		if checkMachine(d.ID) {
			return true
		}
	}
	if !verifiedPersonal {
		// Fail closed whenever no authoritative source confirms personal space "".
		return true
	}

	// If durable conversation categories exist, reject any conversation carrying sensitive categories
	// (or fail closed if the category store cannot be read).
	if st, durable := s.store().(infotag.CategoryStore); durable {
		rctx, cancel := context.WithTimeout(ctx, infotag.StoreTimeout)
		rows, catErr := st.InfoCategories(rctx, db.InfoCategoryConversation, []string{session})
		cancel()
		if catErr != nil {
			return true
		}
		var cats []string
		for _, r := range rows[session] {
			if !r.RemovedByUser {
				cats = append(cats, r.Category)
			}
		}
		if len(cats) > 0 {
			norm, _ := normalCategories(cats)
			if pol := policyOf(infoUse{Categories: norm, Known: true}); pol.NoKBWrite || pol.Redact || pol.ConfirmOutbound {
				return true
			}
		}
	}

	// Check every Todo (open or completed) tied to this session so a completed health/isolated
	// task cannot bypass isolation during the daily dream pass.
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return true
	}
	var related []Todo
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil {
			continue
		}
		matched := t.Origin == session || (t.Supervision != nil && t.Supervision.Supervisor == session)
		if !matched {
			for _, ag := range t.Agents {
				if ag.SessionID == session {
					matched = true
					break
				}
			}
		}
		if matched {
			related = append(related, *t)
		}
	}
	s.todos.mu.RUnlock()
	for _, t := range related {
		for _, sp := range t.Spaces {
			if strings.TrimSpace(sp.Space) != "" {
				return true
			}
		}
		if s.ownerStyleTodoBlocked(ctx, t) {
			return true
		}
	}
	return false
}

func (s *Service) dreamStyleOriginSessionIsGuest(ctx context.Context, session string) bool {
	if session == "" {
		return true
	}
	isGuest, err := s.meetingSession().GuestExists(ctx, session)
	if err != nil {
		return true
	}
	return isGuest
}

func (s *Service) dreamStyleOriginSessionInfo(ctx context.Context, session string) (origin, ref string, untrusted bool) {
	b := &s.origins
	b.mu.Lock()
	if !s.originsLocked(ctx) {
		b.mu.Unlock()
		return "", "", true
	}
	o := b.m[session]
	b.mu.Unlock()
	if o == nil {
		return "", "", false
	}
	if o.Origin == OriginLarkAgent || o.Origin == OriginExtension || o.Ext != "" {
		return o.Origin, o.Ref, true
	}
	return o.Origin, strings.TrimSpace(o.Ref), false
}

// memoryDreamStyleKBWriteAllowed is the memory dreaming's check before text may become part of the knowledge base:
// the write check in ctx, the session's pending info tag and space, and the text's own info tag, failing closed.
func (s *Service) memoryDreamStyleKBWriteAllowed(ctx context.Context, text, session string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	if check := kb.WriteCheckOf(ctx); check != nil {
		if err := check(text); err != nil {
			return false
		}
	}
	if session != "" {
		if s.infoTagWaiting.Has(session) {
			return false
		}
		if space, _ := s.selfSpace(ctx, session); space != "" {
			return false
		}
	}
	// Background dreaming fails closed when info.tag fails or times out, rather than writing untagged
	// content into the knowledge base.
	info, tagState := s.exitUseTagged(ctx, text, "", "")
	if tagState == privacy.TagTimedOut() {
		return false
	}
	pol := policyOf(info)
	return !pol.NoKBWrite && !pol.Redact
}
