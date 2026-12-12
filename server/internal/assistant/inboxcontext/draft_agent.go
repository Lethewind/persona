package inboxcontext

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	maxDraftAgentInstructionRunes = 4000
	maxDraftAgentFieldRunes       = 256
)

var (
	// ErrDraftAgentBadRequest reports malformed or out-of-bounds draft-agent request payloads.
	ErrDraftAgentBadRequest = errors.New("invalid draft-agent request")
	// ErrDraftAgentInvalidEffort reports an unsupported reasoning effort value.
	ErrDraftAgentInvalidEffort = errors.New("unsupported effort level")
	// ErrDraftAgentUnknownMachine reports an explicitly requested machine_id that does not exist.
	ErrDraftAgentUnknownMachine = errors.New("unknown machine")
	// ErrDraftAgentNoMachine reports that no online machine can run the drafting agent.
	ErrDraftAgentNoMachine = errors.New("no online machine for drafting agent")
	// ErrDraftAgentInvalidSelection reports an unknown or incompatible tier/model selection.
	ErrDraftAgentInvalidSelection = errors.New("invalid drafting model selection")
	// ErrDraftAgentInProgress reports a concurrent on-demand draft agent start already in flight for the same item.
	ErrDraftAgentInProgress = errors.New("a drafting agent is already starting for this inbox item")
)

type draftAgentWireReq struct {
	Instruction string `json:"instruction"`
	Tier        string `json:"tier,omitempty"`
	Launcher    string `json:"launcher,omitempty"`
	Model       string `json:"model,omitempty"`
	Effort      string `json:"effort,omitempty"`
	MachineID   string `json:"machine_id,omitempty"`
}

// DraftAgentRequest is a validated, trimmed request for POST /api/v1/inbox/{id}/draft-agent.
// All fields are unexported to satisfy library domain rules.
type DraftAgentRequest struct {
	instruction string
	tier        string
	launcher    string
	model       string
	effort      string
	machineID   string
}

// NewDraftAgentRequest builds a trimmed DraftAgentRequest for tests and internal callers.
func NewDraftAgentRequest(instruction, tier, launcher, model, effort, machineID string) DraftAgentRequest {
	return DraftAgentRequest{
		instruction: strings.TrimSpace(instruction),
		tier:        strings.TrimSpace(tier),
		launcher:    strings.TrimSpace(launcher),
		model:       strings.TrimSpace(model),
		effort:      strings.TrimSpace(effort),
		machineID:   strings.TrimSpace(machineID),
	}
}

func (r DraftAgentRequest) Instruction() string { return r.instruction }
func (r DraftAgentRequest) Tier() string        { return r.tier }
func (r DraftAgentRequest) Launcher() string    { return r.launcher }
func (r DraftAgentRequest) Model() string       { return r.model }
func (r DraftAgentRequest) Effort() string      { return r.effort }
func (r DraftAgentRequest) MachineID() string   { return r.machineID }

// DecodeDraftAgentRequest decodes and validates one JSON object from r.
func DecodeDraftAgentRequest(r io.Reader) (DraftAgentRequest, error) {
	var raw draftAgentWireReq
	dec := json.NewDecoder(r)
	if err := dec.Decode(&raw); err != nil {
		return DraftAgentRequest{}, fmt.Errorf("%w: %v", ErrDraftAgentBadRequest, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return DraftAgentRequest{}, fmt.Errorf("%w: expected a single JSON object", ErrDraftAgentBadRequest)
	}
	req := NewDraftAgentRequest(raw.Instruction, raw.Tier, raw.Launcher, raw.Model, raw.Effort, raw.MachineID)
	if err := req.Validate(); err != nil {
		return DraftAgentRequest{}, err
	}
	return req, nil
}

// Validate checks UTF-8 validity, control-character hygiene, and length bounds.
func (r DraftAgentRequest) Validate() error {
	if !utf8.ValidString(r.instruction) || strings.ContainsRune(r.instruction, '\x00') {
		return fmt.Errorf("%w: instruction must be valid UTF-8", ErrDraftAgentBadRequest)
	}
	if utf8.RuneCountInString(r.instruction) > maxDraftAgentInstructionRunes {
		return fmt.Errorf("%w: instruction exceeds %d characters", ErrDraftAgentBadRequest, maxDraftAgentInstructionRunes)
	}
	for _, field := range []struct {
		name string
		val  string
	}{
		{"tier", r.tier},
		{"launcher", r.launcher},
		{"model", r.model},
		{"effort", r.effort},
		{"machine_id", r.machineID},
	} {
		if field.val == "" {
			continue
		}
		if !utf8.ValidString(field.val) || utf8.RuneCountInString(field.val) > maxDraftAgentFieldRunes || hasControlChar(field.val) {
			return fmt.Errorf("%w: invalid %s", ErrDraftAgentBadRequest, field.name)
		}
	}
	return nil
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// DraftAgentTracker tracks in-flight on-demand drafting Agent starts per inbox item ID.
// It prevents duplicate concurrent starts from double-clicks while letting inbox_suggest
// wait briefly when a fast agent calls back before Handoffs is committed.
// All fields are unexported to satisfy library domain rules.
type DraftAgentTracker struct {
	mu     sync.Mutex
	active map[string]bool
}

// TryBegin reserves an in-flight start slot for id; returns false if id already has one in flight.
func (t *DraftAgentTracker) TryBegin(id string) bool {
	if t == nil || id == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.active[id] {
		return false
	}
	if t.active == nil {
		t.active = map[string]bool{}
	}
	t.active[id] = true
	return true
}

// End releases the in-flight start slot for id (idempotent).
func (t *DraftAgentTracker) End(id string) {
	if t == nil || id == "" {
		return
	}
	t.mu.Lock()
	delete(t.active, id)
	t.mu.Unlock()
}

// Active reports whether id currently has an on-demand drafting Agent start in flight.
func (t *DraftAgentTracker) Active(id string) bool {
	if t == nil || id == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.active[id]
}

// Drop clears any tracked entry for id when the item is removed from memory.
func (t *DraftAgentTracker) Drop(id string) { t.End(id) }

// DraftAgentTierPick captures the resolved result of a model-profile tier lookup.
// All fields are unexported to satisfy library domain rules.
type DraftAgentTierPick struct {
	name          string
	launcher      string
	model         string
	effort        string
	resolvedModel string
	bypass        bool
}

// NewDraftAgentTierPick builds a DraftAgentTierPick from a tier-candidate pick result.
func NewDraftAgentTierPick(name, launcher, model, effort, resolvedModel string, bypass bool) DraftAgentTierPick {
	return DraftAgentTierPick{
		name:          strings.TrimSpace(name),
		launcher:      strings.TrimSpace(launcher),
		model:         strings.TrimSpace(model),
		effort:        strings.TrimSpace(effort),
		resolvedModel: strings.TrimSpace(resolvedModel),
		bypass:        bypass,
	}
}

// DraftAgentSelection holds the resolved machine, tier, launcher, model, and effort for a drafting start.
// All fields are unexported to satisfy library domain rules.
type DraftAgentSelection struct {
	machine  string
	tier     string
	launcher string
	model    string
	effort   string
}

func (s DraftAgentSelection) Machine() string  { return s.machine }
func (s DraftAgentSelection) Tier() string     { return s.tier }
func (s DraftAgentSelection) Launcher() string { return s.launcher }
func (s DraftAgentSelection) Model() string    { return s.model }
func (s DraftAgentSelection) Effort() string   { return s.effort }

// ResolveDraftAgentMachine selects an online execution machine.
// An explicitly named unknown machine returns ErrDraftAgentUnknownMachine (400);
// an offline machine or missing default returns ErrDraftAgentNoMachine (503).
func ResolveDraftAgentMachine(explicit, settingsMachine, agentCfgMachine string, lookup func(id string) (exists, online bool)) (string, error) {
	explicit = strings.TrimSpace(explicit)
	if explicit != "" {
		exists, online := lookup(explicit)
		if !exists {
			return "", fmt.Errorf("%w: %s", ErrDraftAgentUnknownMachine, explicit)
		}
		if !online {
			return "", ErrDraftAgentNoMachine
		}
		return explicit, nil
	}
	if cfgMachine := strings.TrimSpace(agentCfgMachine); cfgMachine != "" {
		if exists, online := lookup(cfgMachine); exists && online {
			return cfgMachine, nil
		}
	}
	if defMachine := strings.TrimSpace(settingsMachine); defMachine != "" {
		if exists, online := lookup(defMachine); exists && online {
			return defMachine, nil
		}
	}
	return "", ErrDraftAgentNoMachine
}

// ResolveDraftAgentSelection validates effort, resolves an optional profile tier, and enforces
// OriginInbox launcher compatibility before any Agent start RPC is dispatched.
func ResolveDraftAgentSelection(
	machine string,
	req DraftAgentRequest,
	validEffort func(string) bool,
	pickTier func(tier, launcher, model string) (DraftAgentTierPick, error),
	checkLauncher func(launcher string) error,
) (DraftAgentSelection, error) {
	tier := req.Tier()
	launcher := req.Launcher()
	model := req.Model()
	effort := req.Effort()
	if effort != "" && validEffort != nil && !validEffort(effort) {
		return DraftAgentSelection{}, fmt.Errorf("%w: %q", ErrDraftAgentInvalidEffort, effort)
	}
	if tier != "" {
		pick, err := pickTier(tier, launcher, model)
		if err != nil {
			return DraftAgentSelection{}, fmt.Errorf("%w: %v", ErrDraftAgentInvalidSelection, err)
		}
		if pick.name != "" {
			tier = pick.name
		}
		if !pick.bypass {
			launcher = pick.launcher
			if model == "" {
				model = pick.model
			} else if pick.resolvedModel != "" {
				model = pick.resolvedModel
			}
			if effort == "" && (req.Model() == "" || model == pick.model) {
				effort = pick.effort
			}
		}
	}
	if launcher != "" && checkLauncher != nil {
		if err := checkLauncher(launcher); err != nil {
			return DraftAgentSelection{}, err
		}
	}
	return DraftAgentSelection{
		machine:  machine,
		tier:     tier,
		launcher: launcher,
		model:    model,
		effort:   effort,
	}, nil
}

// AgentSourceRef holds the source-specific prompt metadata shared by InboxAgent and InboxDraftAgent.
// All fields are unexported to satisfy library domain rules.
type AgentSourceRef struct {
	kind          string // "lark" | "doc" | "moment" | "connector" | "mail" | ""
	larkFeedID    string
	larkAccount   int
	docURL        string
	docRows       bool
	momentPostID  string
	connSource    string
	connURL       string
	connReplyTo   string
	connName      string
	connVia       string
	connViaSource string
	mailAccount   string
	mailMailbox   string
	mailUID       uint32
}

// NewLarkAgentSourceRef constructs a Lark source ref (account is omitted when matching the default account).
func NewLarkAgentSourceRef(feedID string, account, larkDefault int) AgentSourceRef {
	ref := AgentSourceRef{kind: "lark", larkFeedID: feedID}
	if account != larkDefault {
		ref.larkAccount = account
	}
	return ref
}

// NewDocAgentSourceRef constructs a document source ref.
func NewDocAgentSourceRef(url string, hasRows bool) AgentSourceRef {
	return AgentSourceRef{kind: "doc", docURL: url, docRows: hasRows}
}

// NewMomentAgentSourceRef constructs a Moments post source ref.
func NewMomentAgentSourceRef(postID string) AgentSourceRef {
	return AgentSourceRef{kind: "moment", momentPostID: postID}
}

// NewConnectorAgentSourceRef constructs a connector (or subscription) source ref.
func NewConnectorAgentSourceRef(source, url, replyTo, name, via, viaSource string) AgentSourceRef {
	return AgentSourceRef{
		kind:          "connector",
		connSource:    source,
		connURL:       url,
		connReplyTo:   replyTo,
		connName:      name,
		connVia:       via,
		connViaSource: viaSource,
	}
}

// NewMailAgentSourceRef constructs a mail source ref.
func NewMailAgentSourceRef(account, mailbox string, uid uint32) AgentSourceRef {
	return AgentSourceRef{kind: "mail", mailAccount: account, mailMailbox: mailbox, mailUID: uid}
}

// ApplyToInboxAgent populates the source-specific pointer on a.
func (r AgentSourceRef) ApplyToInboxAgent(a *prompts.InboxAgent) {
	if a == nil {
		return
	}
	switch r.kind {
	case "lark":
		a.Lark = &prompts.InboxAgentLark{FeedID: r.larkFeedID, Account: r.larkAccount}
	case "doc":
		a.Doc = &prompts.InboxAgentDoc{URL: r.docURL, Rows: r.docRows}
	case "moment":
		a.Moment = &prompts.InboxAgentMoment{PostID: r.momentPostID}
	case "connector":
		a.Connector = &prompts.InboxAgentConnector{
			Source: r.connSource, URL: r.connURL, ReplyTo: r.connReplyTo,
			Name: r.connName, Via: r.connVia, ViaSource: r.connViaSource,
		}
	case "mail":
		a.Mail = &prompts.InboxAgentMail{Account: r.mailAccount, Mailbox: r.mailMailbox, UID: r.mailUID}
	}
}

// ApplyToDraftAgent populates the source-specific pointer on a.
func (r AgentSourceRef) ApplyToDraftAgent(a *prompts.InboxDraftAgent) {
	if a == nil {
		return
	}
	switch r.kind {
	case "lark":
		a.Lark = &prompts.InboxAgentLark{FeedID: r.larkFeedID, Account: r.larkAccount}
	case "doc":
		a.Doc = &prompts.InboxAgentDoc{URL: r.docURL, Rows: r.docRows}
	case "moment":
		a.Moment = &prompts.InboxAgentMoment{PostID: r.momentPostID}
	case "connector":
		a.Connector = &prompts.InboxAgentConnector{
			Source: r.connSource, URL: r.connURL, ReplyTo: r.connReplyTo,
			Name: r.connName, Via: r.connVia, ViaSource: r.connViaSource,
		}
	case "mail":
		a.Mail = &prompts.InboxAgentMail{Account: r.mailAccount, Mailbox: r.mailMailbox, UID: r.mailUID}
	}
}

// RenderDraftAgentPrompt builds and renders the first-turn prompt for an on-demand drafting Agent,
// reusing 0001's style-tag escaping, filtered owner style samples, and InboxDraftContext.
func RenderDraftAgentPrompt(
	language, owner, eventID, title string,
	item prompts.InboxItem,
	ref AgentSourceRef,
	bg *prompts.InboxDraftContext,
	notes string,
	extContext []prompts.ExtensionContext,
	instruction, knowledgeDir, chatID string,
	styleSamples []string,
	styleProfile, toneCard string,
	newTag func([]string, ...string) string,
	newProfileTag func(string, []string, string) string,
) string {
	data := prompts.InboxDraftAgent{
		Language:     language,
		Owner:        owner,
		EventID:      eventID,
		Title:        title,
		Item:         item,
		Background:   bg,
		ToneCard:     toneCard,
		Notes:        notes,
		Context:      extContext,
		Instruction:  instruction,
		KnowledgeDir: knowledgeDir,
		ChatID:       chatID,
	}
	ref.ApplyToDraftAgent(&data)
	filteredSamples := FilterOwnerStyleSamples(styleSamples)
	if len(filteredSamples) > 0 {
		tag := "owner-style-samples"
		if newTag != nil {
			tag = newTag(filteredSamples, styleProfile)
		}
		data.OwnerStyleSamples = filteredSamples
		data.OwnerStyleTag = tag
	}
	if trimmedProfile := strings.TrimSpace(styleProfile); trimmedProfile != "" {
		tag := "owner-style-profile"
		if newProfileTag != nil {
			tag = newProfileTag(data.OwnerStyleTag, filteredSamples, trimmedProfile)
		}
		data.OwnerStyleProfile = trimmedProfile
		data.OwnerStyleProfileTag = tag
	}
	return prompts.RenderInboxDraftAgent(data)
}

// FormatDraftAgentModelLabel formats a concise model/tier label for the inbox handling chain.
func FormatDraftAgentModelLabel(tier, launcher, model string) string {
	tier = strings.TrimSpace(tier)
	launcher = strings.TrimSpace(launcher)
	model = strings.TrimSpace(model)
	var parts []string
	if tier != "" {
		parts = append(parts, tier)
	}
	if launcher != "" && !strings.EqualFold(launcher, tier) {
		parts = append(parts, launcher)
	}
	if model != "" {
		shortModel := model
		if _, after, ok := strings.Cut(model, "/"); ok && after != "" {
			shortModel = after
		}
		parts = append(parts, shortModel)
	}
	return strings.Join(parts, " · ")
}

// DraftAgentChainText returns the localized chain entry copy for an on-demand Agent draft launch.
func DraftAgentChainText(lang i18n.Lang, tier, launcher, model string) string {
	if label := FormatDraftAgentModelLabel(tier, launcher, model); label != "" {
		return i18n.T(lang, "assistant-inbox_chain.draft_agent_model", i18n.Args{"model": label})
	}
	return i18n.T(lang, "assistant-inbox_chain.draft_agent")
}

// DraftAgentHTTPStatus maps draft-agent domain errors to HTTP status codes and optional wire codes.
func DraftAgentHTTPStatus(err error, isNoItem, isDone, isPolicyBlocked, isPolicyDenied, isCannotReply bool) (status int, code string, retryable bool, ok bool) {
	switch {
	case err == nil:
		return http.StatusOK, "", false, true
	case errors.Is(err, ErrDraftAgentBadRequest),
		errors.Is(err, ErrDraftAgentInvalidEffort),
		errors.Is(err, ErrDraftAgentUnknownMachine),
		errors.Is(err, ErrDraftAgentInvalidSelection):
		return http.StatusBadRequest, "", false, true
	case isNoItem:
		return http.StatusNotFound, "", false, true
	case isDone:
		return http.StatusConflict, "inbox_item_done", false, true
	case errors.Is(err, ErrDraftAgentInProgress):
		return http.StatusConflict, "draft_agent_in_progress", true, true
	case isPolicyBlocked:
		return http.StatusUnprocessableEntity, assistantwire.CodeInboxReplyPolicyBlocked, false, true
	case isPolicyDenied, isCannotReply:
		return http.StatusForbidden, "", false, true
	case errors.Is(err, ErrDraftAgentNoMachine):
		return http.StatusServiceUnavailable, "", true, true
	default:
		return 0, "", false, false
	}
}
