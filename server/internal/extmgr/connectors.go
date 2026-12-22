package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/cliport"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr/mailhost"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/githubwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// Connectors: each source of the user's information plugs in as a connector, and the hub's pipes pick up what it
// implements — the assistant's tools (writes behind the gate), Settings › Connectors' status, realtime kicks
// (internal/connector, docs/plans/plan-connectors.md).

// addConnector registers c, refusing one that offers a tool the hub has itself ("kb_search", "phone_…"): calls go
// to the connector first. A connector may share a prefix with the hub's tools ("lark") as long as it does not offer
// them; the hub's own then move to it (docs/plans/plan-connectors.md M4).
func (h *Manager) addConnector(c connector.Connector) error {
	if err := h.checkConnectorTools(c); err != nil {
		return err
	}
	return h.connectors.Add(c)
}

// Check tool names before switching the registered Messages program atomically.
func (h *Manager) replaceConnector(c connector.Connector) error {
	if err := h.checkConnectorTools(c); err != nil {
		return err
	}
	_, err := h.connectors.Replace(c)
	return err
}

// checkConnectorTools refuses a connector that offers a tool the hub has itself ("kb_search", "phone_…").
func (h *Manager) checkConnectorTools(c connector.Connector) error {
	for _, t := range connector.ToolNames(c) {
		for _, b := range h.builtinTools() {
			if t == b || strings.HasSuffix(b, "_") && strings.HasPrefix(t, b) {
				return fmt.Errorf("connector %q: %s would shadow the hub's own", c.ID(), t)
			}
		}
	}
	return nil
}

// builtinTools are the names of every tool the hub offers besides connectors', whether or not it is set up to offer
// them now (the phone's by their prefix: they come and go with the app), the assistant's as it last listed them (none
// while it has not connected yet: connectors register as the hub starts, and do not wait for it).
func (h *Manager) builtinTools() []string {
	names := []string{"phone_"}
	for _, t := range h.assistantToolsNow() {
		names = append(names, t.Name)
	}
	return names
}

// connectorChanged is a connector's realtime event: collect its inbox or archive soon, and run the subscriptions that
// read it (#6247), in the background: the event's caller never waits on their store.
func (h *Manager) connectorChanged(id string, scope connector.Scope) {
	switch scope {
	case connector.ScopeInbox:
		h.kickInboxForConnector(id)
	case connector.ScopeChats, connector.ScopeItems:
		h.kbKick(id, scope)
	}
	if subs := h.subsLive.Load(); subs != nil {
		go func() {
			ctx, cancel := context.WithTimeout(db.Background(context.Background()), subscriptionKickWait)
			defer cancel()
			subs.ConnectorChanged(ctx, id)
		}()
	}
}

// subscriptionKickWait bounds how long a changed event's look at the subscriptions may take.
const subscriptionKickWait = 10 * time.Second

// callConnector runs a connector's tool for an agent or assistant conversation (by: none when the user acts in a
// connector's thread); a write the gate leaves to the user is asked on the phone like mail_send, in that conversation.
func (h *Manager) callConnector(ctx context.Context, by asker, name string, args json.RawMessage) proto.ToolResult {
	if h.drQuarantined() {
		return proto.TextResult("blocked: manager is in disaster-recovery quarantine safe mode ("+assistantwire.CodeDRQuarantined+")", true)
	}
	h.requestLarkCLIRecovery(ctx)
	// Same-source /agent duplicate guard: refuse before PrepareCall so no phone
	// approval card is opened and nothing is sent twice (#35082).
	if res, blocked := h.sourceChatSendRefusal(ctx, by, name, args); blocked {
		return res
	}
	if by.machine == "" || by.session == "" {
		ctx = connector.WithoutOwnerCaller(ctx)
		if cc, ok := connector.CallContextOf(ctx); ok && cc.ConversationID != "" {
			cc.ConversationID = ""
			ctx = connector.WithCallContext(ctx, cc)
		}
	} else if connector.OwnerCallerOf(ctx) {
		// Backfill from asker.session only when no CallContext was attached at all.
		// An explicitly attached CallContext with an empty ConversationID (for example,
		// background supervisor calls from assistant.mcpCallWithOrigin) must stay empty.
		if _, ok := connector.CallContextOf(ctx); !ok {
			ctx = connector.WithCallContext(ctx, connector.CallContext{ConversationID: by.session})
		}
	}
	// Snapshot the authenticated call context before any card waits: Apply may run later under the owner-resolution
	// or durable-replay context, which carries neither (connector_call_origin.go).
	origin := snapshotConnectorCallOrigin(ctx)
	// The pending write must own its inputs across detachment. Neither the
	// caller's buffer nor the displayed card can change the approved targets.
	args = slices.Clone(args)
	// A standing send rule never releases files. Ask about this send first,
	// then confirm the exact files and recipients in the mail connector.
	files := mailHasAttachments(name, args)
	if inSpace(h.askerCwd(by)) || files {
		ctx = connector.ConfirmEach(ctx)
	}
	// The ledger of what went out (sent_ledger.go) is told of the write with this ctx: who asked, and the card the user answered.
	trace := &sentTrace{by: by}
	ctx = context.WithValue(ctx, sentTraceKey{}, trace)
	var moveCall *mailMoveCall
	if name == mailwire.ToolMove {
		moveCall = newMailMoveCall()
		ctx = context.WithValue(ctx, mailMoveKey{}, moveCall)
	}
	class := connectorApprovalDecisionClass(name, args)
	privacyReview := false
	if class == proto.DecisionOutward {
		if content := connectorPrivacyText(args); content != "" {
			ctx = connector.WithOutboundPrivacy(ctx, func(ctx context.Context) bool {
				check, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				res, err := buswire.Call(check, assistantCaller(h.callAssistant), assistantwire.OutboundPrivacyMethod,
					assistantwire.OutboundPrivacyParams{Text: content})
				if err != nil {
					h.logf("outbound privacy check unavailable for %s: %v", name, err)
					privacyReview = false
					return false
				}
				privacyReview = !res.Clear
				return privacyReview
			})
		}
	}
	prep, immediate := h.connectors.PrepareCall(ctx, name, args)
	if moveCall != nil {
		moveCall.seal() // the gate has decided: a move from here on runs only as the approval path prepared it
	}
	if immediate != nil {
		return *immediate
	}
	summary := prep.Summary()
	workspace := connector.WorkspaceOperation(name) != ""
	if workspace {
		var change wire.WorkspaceApplyRequest
		if json.Unmarshal(prep.Input(), &change) != nil {
			return workspaceRefused()
		}
		summary = string(change.ObjectRef) + " · " + string(change.ApprovalSummary) + "\n\n" + summary
	}
	if privacyReview {
		summary = i18n.T(h.userLang(), "assistant-outbound.privacy_review") + "\n\n" + summary
	}
	now := time.Now().UTC()
	ix := proto.Interaction{
		ID: "ix_" + randomHex(6), MachineID: by.machine, SessionID: by.session,
		Kind: proto.IxPermission, ToolName: name, Summary: summary, Format: prep.Format(), ToolInput: prep.Input(),
		SessionTitle: "Persona", Cwd: h.askerCwd(by),
		DecisionClass: class, OutwardWrite: class == proto.DecisionOutward, Private: privacyReview || files,
		CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute),
	}
	var (
		followRule connector.UserRule
		canFollow  bool
	)
	if !privacyReview {
		followRule, canFollow = h.clubFollowCardRule(ctx, by, name, prep.Input())
	}
	if canFollow {
		yes := true
		ix.AlwaysLabel = clubFollowAlwaysLabel
		ix.AlwaysHonored = &yes
	} else if !workspace && !files {
		ix.AutoAllowOptions = h.autoAllowOptions(ctx, by, name, prep.Input(), privacyReview)
	}
	confirmEach := connector.ConfirmsEach(ctx)
	moveSummary := ""
	if moveCall != nil {
		moveSummary = moveCall.summary
	}
	approvedPayloadHash := prep.ApprovedPayloadHash()
	deniedText := "The user declined " + name + "."
	unansweredText := prompts.RenderOutboundUnanswered(prompts.OutboundUnanswered{Outcome: proto.OutcomeUnanswered, Nothing: name + " did not run"})
	durable := buildConnectorDurable(by, name, prep, origin, class, confirmEach, privacyReview, canFollow, summary, moveSummary, ix, deniedText, unansweredText)
	var (
		applyMu     sync.Mutex
		applyResult *proto.ToolResult
		appliedOK   bool
	)
	op := approval.Operation{
		Denied:     deniedText,
		Unanswered: unansweredText,
		Durable:    durable,
		Discard: func(_ context.Context, _ string) {
			prep.Discard()
		},
		Apply: func(applyCtx context.Context, r proto.Resolution) (string, error) {
			if err := applyCtx.Err(); err != nil {
				return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
			}
			if !r.UserAllowed() && !proto.MaintenanceAllowed(ix, r, time.Now()) && !(!privacyReview && !confirmEach && !inSpace(ix.Cwd) && proto.AutonomousAllowed(ix, r, time.Now())) {
				return "", fmt.Errorf("%w: owner confirmation is required", approval.ErrNotApplied)
			}
			if (privacyReview || files) && r.Remembered {
				return "", fmt.Errorf("%w: outbound privacy review requires a fresh owner decision", approval.ErrNotApplied)
			}
			// Restore call context values needed by connector execution and sent-ledger recording.
			// After a 75s detach, applyCtx comes from the owner resolution request rather than the original caller.
			applyCtx = i18n.With(applyCtx, h.userLang())
			// actions.do and the follow-up rule check run as the original call: its CallContext (origin device,
			// conversation, track, categories) and owner mark, never the resolution request's.
			applyCtx = origin.restore(applyCtx)
			if confirmEach {
				applyCtx = connector.ConfirmEach(applyCtx)
			}
			applyInput := prep.Input()
			sentPayloadHash := connector.PayloadHash(prep.ConnectorID(), name, applyInput)
			if err := visiblewrite.VerifyPayloadHash(approvedPayloadHash, sentPayloadHash); err != nil {
				prep.Discard()
				return "", fmt.Errorf("%w: %w", approval.ErrNotApplied, err)
			}
			applyTrace := &sentTrace{by: by, card: ix.ID, answeredBy: r.AnsweredBy}
			applyCtx = context.WithValue(applyCtx, sentTraceKey{}, applyTrace)
			if moveCall != nil {
				applyCtx = context.WithValue(applyCtx, mailMoveKey{}, moveCall)
			}
			pick, picked := autoAllowPick(r, ix.AutoAllowOptions)
			picked = picked && !privacyReview && !confirmEach
			var (
				res      proto.ToolResult
				applyErr error
				handled  bool
			)
			if picked {
				if res, handled, applyErr = h.applyDelegatedPick(applyCtx, prep.ConnectorID(), name, applyInput, approvedPayloadHash, true, pick); handled {
					prep.Discard() // the write ran with always_allow instead of the prepared arguments
				}
			}
			if !handled {
				res, applyErr = h.applyConnector(applyCtx, by, name, applyInput, ix.ExpiresAt, r, func(checked context.Context) (proto.ToolResult, error) {
					return prep.Apply(checked, ix.ID)
				})
			}
			if applyErr != nil {
				applyMu.Lock()
				applyResult = &res
				applyMu.Unlock()
				if errors.Is(applyErr, connector.ErrPrecheckFailed) || errors.Is(applyErr, connector.ErrAlreadyApplied) {
					return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, applyErr)
				}
				return "", applyErr
			}
			if picked {
				h.grantAutoAllow(applyCtx, prep.ConnectorID(), name, prep.Input(), ix.ID, summary, pick)
			}
			if canFollow && r.Always && r.AnsweredBy == "" && !r.Remembered && !r.Late && !privacyReview {
				if freshRule, ok := h.clubFollowCardRule(applyCtx, by, name, prep.Input()); ok {
					h.grantClubFollowCardRule(applyCtx, freshRule, summary)
				} else if followRule.ID() != "" {
					// Rule eligibility changed while waiting; fail closed and skip granting.
					h.logf("user rules: club follow-up rule no longer eligible for %s", name)
				}
			}
			applyMu.Lock()
			applyResult = &res
			appliedOK = true
			applyMu.Unlock()
			text, _ := toolText(res)
			return text, nil
		},
	}
	outcome, err := h.waitPrepared(ctx, ix, op)
	if outcome.Clarifying {
		prep.Detach()
		return proto.TextResult(outcome.Text, false)
	}
	applyMu.Lock()
	res := applyResult
	ok := appliedOK
	applyMu.Unlock()
	if ok && res != nil {
		return *res
	}
	if res != nil {
		return *res
	}
	prep.Discard()
	if err == nil && strings.HasPrefix(outcome.Text, op.Denied) {
		return proto.ErrorResult(proto.ToolErrorDeclined, outcome.Text, 0)
	}
	text := outcome.Text
	if text == "" {
		text = op.Unanswered
	}
	return proto.ErrorResult(proto.ToolErrorUnanswered, text, 0)
}

func connectorPrivacyText(args json.RawMessage) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return ""
	}
	var parts []string
	for _, key := range []string{"subject", "title", "body", "text", "html", "message", "content", "comment"} {
		if raw := fields[key]; len(raw) > 0 {
			var value string
			if json.Unmarshal(raw, &value) != nil {
				value = string(raw) // also screen structured connector message payloads
			}
			parts = append(parts, value)
		}
	}
	return strings.Join(parts, "\n")
}

// connectorApprovalDecisionClass stamps genuine external connector writes with their owner decision class
// while leaving explicit local maintenance operations (InternalMaintenanceApproval) untagged for supervisor routing.
func connectorApprovalDecisionClass(name string, input json.RawMessage) proto.DecisionClass {
	if proto.InternalMaintenanceApproval(proto.Interaction{Kind: proto.IxPermission, ToolName: name, ToolInput: input}) {
		return ""
	}
	if class := proto.ConnectorVerbDecisionClass(connector.WriteVerb(name)); class.Valid() {
		return class
	}
	return proto.DecisionOutward
}

func (h *Manager) connectorRoutes(api *http.ServeMux) {
	h.githubAuthRoutes(api)
	h.connectorThreadRoutes(api)
	h.sentRoutes(api)
	h.sentRecallRoutes(api)
	h.chatRuleRoutes(api)
	h.autoAllowRoutes(api)
	api.HandleFunc("GET /api/v1/connectors", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"connectors": h.listedConnectors(r.Context(), r.URL.Query().Get("all") == "1")})
	})
	// Signing in, a step at a time (connector.Login): the app shows each Prompt's fields and sends them back. The
	// values (a phone number, a code, a password) go to the connector only: never into a log or a response.
	api.HandleFunc("POST /api/v1/connectors/{id}/login", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		l, ok := h.connectorLogin(w, id)
		if !ok {
			return
		}
		var body struct {
			Step   string            `json:"step"`
			Values map[string]string `json:"values"`
		}
		if err := decodeJSONBody(w, r, &body, 16<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		if body.Step == "" {
			h.connectorOAuth.cancel(id)
		}
		if len(body.Values) == 0 && body.Step != "" {
			if pending, ok := h.connectorOAuth.poll(id, actor(r), body.Step); ok {
				writeJSON(w, pending)
				return
			}
		}
		ctx := r.Context()
		callbackURL := ""
		if origin, ok := extwire.OAuthOrigin(r.Header.Get(extwire.HeaderOAuthOrigin)); ok {
			callbackURL = origin + extwire.OAuthCallbackPath
			ctx = connectorwire.WithLoginCallbackURL(ctx, callbackURL)
		}
		p, err := h.connectorLoginStep(ctx, id, l, body.Step, body.Values)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		if p.Kind == connectorwire.PromptOAuth2 {
			if callbackURL == "" || len(p.State) < 43 || !extwire.ValidLoopbackToken(p.State) || (!strings.HasPrefix(strings.ToLower(p.URL), "https://") || !extwire.IsSafeAuthWebURL(p.URL)) {
				writeErr(w, http.StatusBadGateway, errors.New("invalid OAuth authorization prompt"))
				return
			}
			if p.Link == "" {
				p.Link = callbackURL
			}
			if p.Interval <= 0 {
				p.Interval = 2
			}
			expires := time.Now().Add(3 * time.Minute)
			if !p.ExpiresAt.IsZero() && p.ExpiresAt.Before(expires) {
				expires = p.ExpiresAt
			}
			if !expires.After(time.Now()) {
				writeErr(w, http.StatusBadGateway, errors.New("expired OAuth authorization prompt"))
				return
			}
			p.ExpiresAt = expires
		}
		if err := withQR(&p); err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		if p.Kind == connectorwire.PromptOAuth2 {
			if err := h.connectorOAuth.register(&connectorOAuthSession{lang: i18n.From(r.Context()), id: id, actor: actor(r), state: p.State, callback: callbackURL, step: p.Step, expires: p.ExpiresAt, prompt: p, login: l}); err != nil {
				writeErr(w, http.StatusTooManyRequests, err)
				return
			}
		}
		writeJSON(w, p)
	})
	api.HandleFunc("POST /api/v1/connectors/{id}/logout", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		l, ok := h.connectorLogin(w, id)
		if !ok {
			return
		}
		h.connectorOAuth.cancel(id)
		if err := h.connectorLogout(r.Context(), id, l); err != nil {
			writeErr(w, http.StatusBadGateway, err)
			return
		}
		writeJSON(w, map[string]any{"ok": true})
	})
	// Settings › Connectors' switch: off, the connector stops and brings nothing in (Registry.SetEnabled); kept in
	// settings. An extension's connector restarts the extension (setConnectorEnabled).
	api.HandleFunc("PUT /api/v1/connectors/{id}/settings", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if h.connectors.Get(id) == nil {
			writeErr(w, http.StatusNotFound, fmt.Errorf("no connector %q", id))
			return
		}
		var patch connectorPatch
		if err := decodeJSONBody(w, r, &patch, 64<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		if err := h.changeConnectorSettings(r.Context(), id, patch); err != nil {
			writeConnectorChangeErr(w, http.StatusBadRequest, err)
			return
		}
		for _, info := range h.listedConnectors(r.Context(), true) {
			if info.ID == id {
				writeJSON(w, info)
				return
			}
		}
	})
	// "Delete saved data" for any connector: switched off first (and kept off: on, the next sync would bring it back),
	// then what the hub kept of it goes (forgetSource, as for iMessage). Signing out is apart (/logout).
	api.HandleFunc("DELETE /api/v1/connectors/{id}/data", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id == imessagewire.ID {
			h.deleteIMessage(w, r, false)
			return
		}
		if h.connectors.Get(id) == nil {
			writeErr(w, http.StatusNotFound, fmt.Errorf("no connector %q", id))
			return
		}
		finish, err := h.startConnectorCleanup(r.Context(), id, false)
		if err != nil {
			writeConnectorChangeErr(w, http.StatusInternalServerError, err)
			return
		}
		defer finish()
		res, err := h.forgetSource(r.Context(), id)
		if err != nil {
			h.logf("connector %s: delete: %v", id, err)
			writeForgetErr(w, err)
			return
		}
		h.logf("connector %s: deleted %d chat(s), %d person(s), %d post(s), %d knowledge item(s), %d inbox item(s)", id, res.Chats, res.People, res.Posts, res.Items, res.Inbox)
		writeJSON(w, res)
	})
	// "Delete saved knowledge base content": "Add to knowledge base" turned off first (and kept off: on, the next round
	// would bring it back), then its knowledge-base content goes. The connector keeps running: the inbox
	// and the tools are untouched.
	api.HandleFunc("DELETE /api/v1/connectors/{id}/archive", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id == imessagewire.ID {
			h.deleteIMessage(w, r, true)
			return
		}
		if h.connectors.Get(id) == nil {
			writeErr(w, http.StatusNotFound, fmt.Errorf("no connector %q", id))
			return
		}
		finish, err := h.startConnectorCleanup(r.Context(), id, true)
		if err != nil {
			writeConnectorChangeErr(w, http.StatusConflict, err)
			return
		}
		defer finish()
		h.deleteConnectorArchive(w, r.Context(), id)
	})
	h.imessageRoutes(api)
}

type connectorCleanup struct{ archiveOnly bool }

func (c *connectorCleanup) blocks(patch connectorPatch) bool {
	if c == nil {
		return false
	}
	if c.archiveOnly {
		return patch.Archive != nil && *patch.Archive
	}
	return patch.Enabled != nil && *patch.Enabled
}

// startConnectorCleanup reserves the transition and waits for the switch to be
// committed and applied. A failed cleanup leaves the switch off for a retry.
func (h *Manager) startConnectorCleanup(ctx context.Context, id string, archiveOnly bool) (func(), error) {
	ch := h.connectorChange(id)
	ch.mu.Lock()
	if ch.cleanup != nil {
		ch.mu.Unlock()
		return nil, errConnectorCleanupRunning
	}
	ch.cleanup = &connectorCleanup{archiveOnly: archiveOnly}
	ch.mu.Unlock()
	finish := func() {
		ch.mu.Lock()
		ch.cleanup = nil
		ch.mu.Unlock()
	}
	off := false
	patch := connectorPatch{Enabled: &off}
	if archiveOnly {
		patch = connectorPatch{Archive: &off}
	}
	if err := h.changeConnectorSettings(ctx, id, patch); err != nil {
		finish()
		return nil, err
	}
	return finish, nil
}

func (h *Manager) deleteConnectorArchive(w http.ResponseWriter, ctx context.Context, id string) {
	out, err := h.forgetArchive(ctx, id)
	h.auditConnector(ctx, id, auditConnectorArchiveDeleted, forgotten(map[string]any{"chats": out.Chats, "people": out.People, "posts": out.Posts, "items": out.Items}, err))
	if err != nil {
		h.logf("connector %s: delete the archive: %v", id, err)
		writeForgetErr(w, err)
		return
	}
	h.logf("connector %s: deleted %d chat(s), %d person(s), %d post(s), %d item(s) from the knowledge base", id, out.Chats, out.People, out.Posts, out.Items)
	writeJSON(w, sourceForgotten{KBForgotten: out})
}

// sourceForgotten is what deleting a source's data removed (DELETE /api/v1/connectors/{id}/data,
// DELETE /api/v1/imessage/data).
type sourceForgotten struct {
	assistantwire.KBForgotten
	Inbox int `json:"inbox"`
}

// forgetSource removes what the hub kept of a source (a connector's id): its knowledge-base content (and
// its index rows, project associations and cursors), and has the manager remove the inbox's items. The caller
// stops the source first. The inbox's items go whatever the knowledge base answers, and either part fails while the
// assistant (the manager) is away: asked again, the deletion finishes what is left.
func (h *Manager) forgetSource(ctx context.Context, source string) (sourceForgotten, error) {
	var out sourceForgotten
	var kerr, ierr error
	out.KBForgotten, kerr = h.forgetArchive(ctx, source)
	out.Inbox, ierr = h.forgetConnectorInbox(ctx, source)
	h.avatars.Drop(source) // the pictures its rows and pages showed
	err := errors.Join(kerr, ierr)
	h.auditConnector(ctx, source, auditConnectorDataDeleted, forgotten(map[string]any{"chats": out.Chats, "people": out.People, "posts": out.Posts, "items": out.Items, "inbox": out.Inbox}, err))
	return out, err
}

// Drain an admitted Inbox round and discard any undelivered rows of the
// stopped connector before asking the assistant to delete what it kept.
func (h *Manager) forgetConnectorInbox(ctx context.Context, source string) (int, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), inboxRoundWait)
	defer cancel()
	h.inbox.init()
	if err := h.inbox.lock(ctx); err != nil {
		return 0, err
	}
	defer h.inbox.unlock()
	if held := h.inbox.held.Load(); held != nil {
		retained := *held
		retained.Sources = slices.DeleteFunc(slices.Clone(held.Sources), func(s assistantwire.InboxSource) bool {
			return s.ID == source
		})
		if source == "mail" {
			retained.Mail = nil
		}
		h.inbox.held.Store(&retained)
	}
	return h.forgetInbox(ctx, source)
}

// forgetArchive removes a connector's knowledge-base content, including its declared archive sources.
func (h *Manager) forgetArchive(ctx context.Context, source string) (assistantwire.KBForgotten, error) {
	if h.kbOff() {
		return assistantwire.KBForgotten{}, nil
	}
	// A big source takes a while (every chat's directory, the projects' timelines): longer than a call's default, and
	// not cut short when the app gives up waiting.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), kbForgetWait)
	defer cancel()
	p := assistantwire.KBForget{Source: source}
	if c := h.connectorByID(source); c != nil {
		p.ArchiveSources = h.forgetArchiveSources(c)
	}
	f, err := buswire.Call(ctx, h.kbCaller(), assistantwire.KBForgetMethod, p)
	if err != nil {
		return assistantwire.KBForgotten{}, err
	}
	return f, nil
}

// kbForgetWait is how long deleting a source's data waits for the knowledge base.
const kbForgetWait = 10 * time.Minute

// writeForgetErr answers a deletion that failed: 503 assistant_offline while the knowledge base (the assistant's)
// is not there (its part was not deleted: the user tries again), else 500.
func writeForgetErr(w http.ResponseWriter, err error) {
	var re *rpc.Error
	switch {
	case errors.As(err, &re) && re.Code == assistantwire.CodeKBUnavailable: // connected, its knowledge base not open yet
		writeErrCode(w, http.StatusServiceUnavailable, re.Code, errors.New(re.Message))
	case kbOffline(err):
		writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
	default:
		writeErr(w, http.StatusInternalServerError, err)
	}
}

// withQR draws a QR step's code for the app (whatever the connector sent as QR is replaced: the code is always URL's).
// A device-code step whose URL already carries its code (`user_code=` in the query, as Lark's does) gets one too, so
// the phone can scan it instead of the code being typed (#5818); one whose page asks for the code (GitHub's) does not.
func withQR(p *connector.Prompt) error {
	p.QR = nil
	if p.Kind == connector.PromptDeviceCode {
		if !urlCarriesCode(p.URL, p.UserCode) {
			return nil
		}
	} else if p.Kind != connector.PromptQRCode && p.Kind != connectorwire.PromptOAuth2 {
		return nil
	}
	if p.URL == "" {
		return errors.New("a QR sign-in step without a URL")
	}
	rows, size, err := qrRows(p.URL)
	if err != nil {
		return err
	}
	p.QR = &connector.QRCode{Size: size, Rows: rows}
	return nil
}

// urlCarriesCode: raw is an https URL whose query's user_code is code, so opening it needs nothing typed.
func urlCarriesCode(raw, code string) bool {
	if code == "" {
		return false
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.Query().Get("user_code") == code
}

// connectorLogin is connector id's sign-in, or writes why there is none.
func (h *Manager) connectorLogin(w http.ResponseWriter, id string) (connector.Login, bool) {
	c := h.connectors.Get(id)
	if c == nil {
		writeErr(w, http.StatusNotFound, fmt.Errorf("no connector %q", id))
		return nil, false
	}
	l, ok := connector.As[connector.Login](c)
	if !ok {
		writeErr(w, http.StatusConflict, fmt.Errorf("%s has no sign-in", c.Name()))
		return nil, false
	}
	return l, true
}

// restoreConnectorSwitches applies the user's switches before the connectors start. One the user never switched is
// on, unless it was added to start off (addConnectorOff: a built-in plugin's waits for the user to turn it on).
func (h *Manager) restoreConnectorSwitches(ctx context.Context) {
	cs, err := h.readConnectorSettings(ctx)
	if err != nil {
		h.logf("connectors: settings: %v", err)
	}
	for _, c := range h.connectors.All() {
		if c.ID() == "larkcli" {
			h.larkCLIRecovery.preferencesUnread.Store(err != nil)
			if err != nil {
				h.deferLarkCLIRecovery()
				_ = h.connectors.SetEnabled(c.ID(), false)
				_ = h.connectors.SetFeed(c.ID(), connector.FeedInbox, false)
				continue
			}
		}
		ch := h.connectorChange(c.ID())
		ch.mu.Lock()
		// Startup runs applyIMessage (which publishes the Messages bridge and reconciles the switch) before this
		// restore (startConnectors order); the single imessage derivation then applies the regime equation with
		// readiness as an input.
		h.restoreConnectorPreferences(c, cs, err, ch)
		ch.mu.Unlock()
	}
}

// readConnectorSettings distinguishes missing/default preferences from an unread
// record. Decode only into a temporary value and bound database I/O.
func (h *Manager) readConnectorSettings(ctx context.Context) (connectorSettings, error) {
	var cs connectorSettings
	if h.store != nil {
		readCtx, cancel := context.WithTimeout(ctx, botSettingsReadTimeout)
		defer cancel()
		if _, err := h.store.Setting(readCtx, connectorSettingsKey, &cs); err != nil {
			return connectorSettings{}, err
		}
	}
	return cs, nil
}

// connectorOn says whether the user wants connector id on (their switch, or its default).
func (h *Manager) connectorOn(cs connectorSettings, id string) bool {
	on, chosen := cs.Switch[id]
	if !chosen {
		_, off := h.connectorsOff.Load(id)
		on = !off
	}
	return on
}

// restoreSwitchesOf applies one registered connector's saved options and feeds, then its effective main switch.
// For id imessage the switch is the single regime derivation imessageSwitchLocked (package equation with readiness
// as an input; the built-in/other regimes keep the base stored-generic value), so every restore path computes the
// same E and a pre-bridge package with no bridge stays off without a caller-supplied hold flag.
func (h *Manager) restoreSwitchesOf(c connector.Connector, cs connectorSettings) {
	if raw, ok := cs.Options[c.ID()]; ok {
		if o, ok := connector.As[connector.Options](c); ok {
			if err := o.SetOptions(raw); err != nil {
				h.logf("connectors: %s settings: %v", c.ID(), err)
			}
		}
	}
	for _, f := range []connector.Feed{connector.FeedArchive, connector.FeedInbox} {
		on, chosen := (*cs.feeds(f))[c.ID()]
		on = !chosen || on
		if h.connectors.Feeds(c.ID(), f) != on {
			if err := h.connectors.SetFeed(c.ID(), f, on); err != nil {
				h.logf("connectors: %s %s: %v", c.ID(), f, err)
			}
		}
	}
	on := h.connectorOn(cs, c.ID())
	if c.ID() == imessagewire.ID {
		on = h.imessageSwitchLocked(c, on, false)
	}
	if h.connectors.Enabled(c.ID()) != on {
		_ = h.connectors.SetEnabled(c.ID(), on)
	}
}

// addConnectorOff registers a connector that starts switched off until the user turns it on.
func (h *Manager) addConnectorOff(c connector.Connector) error {
	if err := h.addConnector(c); err != nil {
		return err
	}
	h.connectorsOff.Store(c.ID(), true)
	return nil
}

// connectorSecrets is where connector id keeps its secret (connector.Secrets): one row of connector_secrets, sealed
// with secret.key like launchers' keys and mail passwords. Each connector is handed its own; the plain text is only
// ever in memory.
type connectorSecrets struct {
	h  *Manager
	id string
}

func (h *Manager) secretsFor(id string) connector.Secrets { return connectorSecrets{h: h, id: id} }

var errNoDatabase = errors.New("no database: nothing can be kept")

func (s connectorSecrets) Load(ctx context.Context) ([]byte, error) {
	st, _ := s.h.store.(secretStore)
	if st == nil {
		return nil, errNoDatabase
	}
	sealed, ok, err := st.ConnectorSecret(ctx, s.id)
	if err != nil || !ok {
		return nil, err
	}
	plain, err := s.h.openKey(sealed)
	if err != nil {
		return nil, fmt.Errorf("%s: the stored secret does not open (secret.key replaced?)", s.id)
	}
	return []byte(plain), nil
}

func (s connectorSecrets) Save(ctx context.Context, data []byte) error {
	st, _ := s.h.store.(secretStore)
	if st == nil {
		return errNoDatabase
	}
	sealed, err := s.h.sealKey(string(data))
	if err != nil {
		return err
	}
	if err := st.PutConnectorSecret(ctx, s.id, sealed); err != nil {
		return err
	}
	if s.id == "github" {
		s.h.clearGitHubExtToken()
	}
	if s.id == "wechat" {
		return s.h.reportWeChatIdentity(ctx, data)
	}
	return nil
}

func (s connectorSecrets) Delete(ctx context.Context) error {
	st, _ := s.h.store.(secretStore)
	if st == nil {
		return nil
	}
	if err := st.DeleteConnectorSecret(ctx, s.id); err != nil {
		return err
	}
	if s.id == "github" {
		s.h.clearGitHubExtToken()
	}
	if s.id == "wechat" {
		return s.h.reportWeChatIdentity(ctx, nil)
	}
	return nil
}

// startConnectors registers the connectors, applies the user's switches and runs them.
func (h *Manager) startConnectors(ctx context.Context) {
	// Recovery cannot replace the placeholder until options and switches have
	// been restored, before Registry.Start can launch its watchers.
	h.larkCLIRefreshMu.Lock()
	defer func() { h.larkCLIRefreshMu.Unlock(); h.requestLarkCLIRecovery(ctx) }()
	if h.cfg.Lark.CLI != nil {
		h.larkCLIRecovery.preferencesUnread.Store(true)
	}
	h.registerConfiguredConnectors()
	h.attachExtensions(ctx) // the plugins' connectors, after the hub's own: those ids are taken
	h.migrateIMessage(ctx)  // manager.json's imessage.machine into Settings › Extensions › Messages, once (imessage_extension.go)
	h.applyIMessage()       // Messages on the Mac picked there, else manager.json's
	h.restoreConnectorSwitches(ctx)
	h.connectors.Start(db.Background(ctx), h.connectorChanged, h.logf) // GitHub's old muted repositories move when the manager connects
}

// registerConfiguredConnectors registers the connectors hub.json sets up.
func (h *Manager) registerConfiguredConnectors() {
	// lark-cli is a separate source from the optional Lark gateway extension. It
	// is deliberately absent when lark.cli is unset, preserving existing hubs.
	if h.cfg.Lark.CLI != nil && cliport.Available(h.modules()) {
		if err := h.syncLarkCLIProfile(context.Background()); err != nil {
			if !errors.Is(err, errBotSettingsUnread) {
				h.deferLarkCLIRecovery()
			}
			h.logf("larkcli profile sync: %v", err)
		}
		lc := h.newLarkCLIConnector(h.effectiveLarkCLIProfile(context.Background()))
		if err := h.addConnector(lc); err != nil {
			h.logf("larkcli connector: %v", err)
		}
	}
	// The Lark user sync's reads reach the knowledge base through its own connector (internal/modules/lark/larksync):
	// on every hub with the lark module; it hands over nothing until a binding has run.
	if c := h.larkSyncConnector(); c != nil {
		if err := h.addConnector(c); err != nil {
			h.logf("larksync connector: %v", err)
		}
	}
	// Messages (imessage) is registered once the extensions are there: its Mac is the extension's, else manager.json's
	// (applyIMessage, startConnectors).
}

// ghToken reads the token of machine's gh login (credential.gh_token); it never goes to a log.
func (h *Manager) ghToken(machine string) githubwire.TokenSource {
	return func(ctx context.Context, host string) (string, error) {
		m := h.localMachine(machine)
		if m == nil {
			return "", githubwire.ErrNoMachine
		}
		var out struct {
			Token string `json:"token"`
		}
		err := m.call(ctx, "credential.gh_token", map[string]any{"host": host}, &out)
		var re *rpc.Error
		switch {
		case errors.Is(err, errOffline):
			return "", githubwire.ErrOffline
		case errors.As(err, &re) && strings.HasPrefix(re.Message, "unknown method"):
			return "", githubwire.ErrNodeTooOld
		case errors.As(err, &re) && re.Code == proto.CodeNoGh:
			return "", githubwire.ErrNoGh
		case errors.As(err, &re) && re.Code == proto.CodeNotSignedIn:
			return "", githubwire.ErrNotSignedIn
		case err != nil:
			return "", fmt.Errorf("%s: %s", m.name(), githubwire.Scrub(err.Error()))
		case out.Token == "":
			return "", githubwire.ErrNotSignedIn
		}
		return out.Token, nil
	}
}

// The host gate uses the same verified process for the preview and write.
// The program owns the tool catalog, IMAP session and move tokens.
type hostedMail struct {
	h *Manager
	*mailhost.Client
}

func (c hostedMail) Describe(ctx context.Context, name string, args json.RawMessage) (connector.Action, string, error) {
	return describeMail(ctx, c, name, args)
}

func (c hostedMail) DoRef(ctx context.Context, name string, args json.RawMessage) (connector.DoResult, error) {
	return c.h.applyMail(ctx, c, name, args)
}

func isMailAction(name string) bool { return name == mailwire.ToolSend || name == mailwire.ToolMove }

// mailMoveCall carries the prepared move from Describe to DoRef within this connector call. The registry invokes
// them synchronously around the confirmation step. Ungated paths never acquire a prepared move.
//
// inPlace marks a call the gate has not decided yet (newMailMoveCall, made only by callConnector). A write that
// reaches applyMail on such a call without Describe is the one the gate let through by a rule (connector.Allow), so
// applyMail prepares and applies it there, once (#38350). Describe, applyMail and callConnector, once PrepareCall
// returns, clear it, so a card, a replay or a second write never prepares a move of its own. The zero call never does.
type mailMoveCall struct {
	apply   mailwire.PreparedMove
	summary string
	inPlace bool
}

func newMailMoveCall() *mailMoveCall { return &mailMoveCall{inPlace: true} }

// seal ends in-place preparation: the move runs only as Describe prepared it, or not at all.
func (c *mailMoveCall) seal() { c.inPlace = false }

type mailMoveKey struct{}

// describeMail refuses an invalid write before the user is asked.
func describeMail(ctx context.Context, client Mail, name string, args json.RawMessage) (connector.Action, string, error) {
	act := connector.Action{Name: name}
	if name == mailwire.ToolMove {
		call, _ := ctx.Value(mailMoveKey{}).(*mailMoveCall)
		if call == nil {
			return act, "", mailMoveNeedsApproval(ctx)
		}
		call.seal()
		summary, move, err := client.PrepareMove(ctx, args)
		if err != nil {
			return act, "", mailMoveError(ctx, err)
		}
		call.apply = move
		call.summary = summary
		return act, summary, nil
	}
	summary, err := client.SendSummary(args)
	return act, summary, err
}

func mailMoveNeedsApproval(ctx context.Context) error {
	return errors.New(i18n.T(i18n.From(ctx), "mail-errors.move_approval_required"))
}

func mailMoveError(ctx context.Context, err error) error {
	text := i18n.Localize(err, i18n.From(ctx))
	var coded interface{ Code() string }
	if errors.As(err, &coded) {
		return fmt.Errorf("%s: %s", coded.Code(), text)
	}
	return errors.New(text)
}

func mailHasAttachments(name string, args json.RawMessage) bool {
	if name != mailwire.ToolSend {
		return false
	}
	var req struct {
		Attachments []json.RawMessage `json:"attachments"`
	}
	return json.Unmarshal(args, &req) == nil && len(req.Attachments) > 0
}

func (h *Manager) applyMail(ctx context.Context, client Mail, name string, args json.RawMessage) (connector.DoResult, error) {
	if name == mailwire.ToolMove {
		call, _ := ctx.Value(mailMoveKey{}).(*mailMoveCall)
		if call == nil || ctx.Err() != nil {
			return connector.DoResult{}, mailMoveNeedsApproval(ctx)
		}
		if call.apply == nil && call.inPlace {
			// The gate let this move through by a rule, without a card: prepare it as Describe would, with the
			// same checks and errors, and apply it now.
			call.seal()
			summary, move, err := client.PrepareMove(ctx, args)
			if err != nil {
				return connector.DoResult{}, mailMoveError(ctx, err)
			}
			call.apply, call.summary = move, summary
		}
		if call.apply == nil {
			return connector.DoResult{}, mailMoveNeedsApproval(ctx)
		}
		call.seal()
		apply := call.apply
		call.apply = nil
		result, err := apply(ctx)
		if err != nil {
			return connector.DoResult{}, mailMoveError(ctx, err)
		}
		raw, err := json.Marshal(result)
		if err != nil {
			return connector.DoResult{}, mailMoveError(ctx, err)
		}
		return connector.DoResult{Text: string(raw)}, nil
	}

	if name != mailwire.ToolSend {
		return connector.DoResult{}, errors.New("unknown mail action")
	}
	var files func(context.Context, string, json.RawMessage) bool
	if mailHasAttachments(name, args) {
		trace, _ := ctx.Value(sentTraceKey{}).(*sentTrace)
		if trace == nil || trace.card == "" || trace.answeredBy != "" || !connector.ConfirmsEach(ctx) {
			return connector.DoResult{}, errors.New(i18n.T(i18n.From(ctx), "mail-errors.attachments_declined"))
		}
		files = func(ctx context.Context, summary string, input json.RawMessage) bool {
			answer, _ := h.approveCardWithClass(ctx, trace.by, name, summary, input, proto.DecisionOutward, true)
			return answer.UserAllowed() && !answer.Remembered
		}
	}
	res, messageID := client.CallApprovedSend(ctx, args, files)
	text, err := toolText(res)
	return connector.DoResult{Text: text, MessageRef: messageID}, err
}

// toolText is a tool result as text, its error as an error (connector.ReadTools / Actions return them that way).
func toolText(r proto.ToolResult) (string, error) {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	if r.IsError {
		return "", errors.New(b.String())
	}
	return b.String(), nil
}
