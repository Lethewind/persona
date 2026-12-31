package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/activityread"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Extension assistant.read: the assistant's own conversations, only the user's and assistant's words; the hub checked the grant (#1288).

const (
	conversationsLimit     = 50
	conversationsLimitMost = 200
	messagesLimit          = 200
	messagesLimitMost      = 500
	// messagesScanPages bounds the node pages (500 items each) one call reads before returning next_seq.
	messagesScanPages = 8
)

// conversationsRequest answers assistant.conversations and assistant.messages; false for any other method.
func (s *Service) conversationsRequest(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	decode := func(out any) error { return strictParams(method, params, out) }
	switch method {
	case assistantwire.MethodExtensionTrustForget: // an extension was removed (internal/assistant/infoaccess)
		return models.HandleAssistantRequest(ctx, assistantwire.ExtensionTrustForgetMethod, decode, func(ctx context.Context, p assistantwire.ExtensionTrustForget) (buswire.None, error) {
			return buswire.None{}, s.infoAccess().ForgetExtensionTrust(ctx, p.Extension)
		})
	case assistantwire.MethodAssistantExtensionRead: // one of them for an extension the extension manager names
		return models.HandleAssistantRequest(ctx, assistantwire.AssistantExtensionReadMethod, decode, s.extensionRead)
	case assistantwire.MethodExtensionText: // whether the extensions are told the words of an event of the hub
		return models.HandleAssistantRequest(ctx, assistantwire.ExtensionTextMethod, decode, feedOf(s).TextTold(s.todosSaid))
	case assistantwire.MethodAssistantConversations:
		return models.HandleAssistantRequest(ctx, assistantwire.AssistantConversationsMethod, decode, s.extensionConversations)
	case assistantwire.MethodAssistantMessages:
		return models.HandleAssistantRequest(ctx, assistantwire.AssistantMessagesMethod, decode, s.extensionMessages)
	case assistantwire.MethodAssistantSessionPlaces:
		return models.HandleAssistantRequest(ctx, assistantwire.AssistantSessionPlacesMethod, decode, s.extensionSessionPlaces)
	case assistantwire.MethodAssistantEntriesList:
		return models.HandleAssistantRequest(ctx, assistantwire.AssistantEntriesListMethod, decode, s.entries().ExtensionEntries)
	case assistantwire.MethodAssistantMemoryDeliveriesList:
		out, err := s.entries().MemoryDeliveries(ctx, params)
		return out, true, err
	case assistantwire.MethodAssistantMemory:
		return models.HandleAssistantRequest(ctx, assistantwire.AssistantMemoryMethod, decode, s.extensionMemory)
	}
	return nil, false, nil
}

func (s *Service) extensionRead(ctx context.Context, p assistantwire.AssistantExtensionRead) (json.RawMessage, error) {
	switch p.Method {
	case assistantwire.MethodActivityRead:
		var request wire.ActivityReadParams
		if p.Extension == "" || strictParams(p.Method, p.Params, &request) != nil {
			return nil, conversationsInvalid(p.Method, "invalid activity request")
		}
		result, err := activityread.Read(s.withExtensionReader(ctx, p.Extension), ownerWordsHost{s, s}, request)
		if err != nil {
			return nil, err
		}
		return rpc.Marshal(result)
	case assistantwire.MethodAssistantConversations, assistantwire.MethodAssistantMessages, assistantwire.MethodAssistantSessionPlaces, assistantwire.MethodAssistantMemory:
	default:
		return nil, conversationsInvalid(assistantwire.MethodAssistantExtensionRead, "method must be an assistant read")
	}
	if len(p.Params) == 0 {
		p.Params = json.RawMessage("{}")
	}
	out, _, err := s.conversationsRequest(s.withExtensionReader(ctx, p.Extension), p.Method, p.Params)
	if err != nil {
		return nil, err
	}
	return rpc.Marshal(out)
}

func strictParams(method string, raw json.RawMessage, out any) error {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return conversationsInvalid(method, err.Error())
	}
	return nil
}

func conversationsInvalid(method, message string) error {
	return &rpc.Error{Code: bus.CodeInvalidParams, Message: method + ": " + message}
}

// ownConversations lists the assistant's non-guest conversations the reader's grant and category visibility allow.
func (s *Service) ownConversations(ctx context.Context, archived bool) ([]proto.Session, string, error) {
	return conversationReader{service: s}.list(ctx, archived)
}

func (reader conversationReader) list(ctx context.Context, archived bool) ([]proto.Session, string, error) {
	s := reader.service
	here := s.settings(ctx)
	if here.MachineID == "" {
		return nil, "", nil
	}
	all, err := s.sessions(ctx, here.MachineID)
	if err != nil {
		return nil, "", conversationsCallError(err)
	}
	var out []proto.Session
	addList := func(machine string, list []proto.Session) {
		for _, c := range list {
			mid := cmp.Or(c.MachineID, machine)
			if !c.Assistant || c.IsAssistantSubagent() || c.IsDeleted() || c.Archived && !archived || s.isGuest(ctx, mid, c.SessionID) ||
				reader.hides(ctx, c) {
				continue
			}
			c.MachineID = mid
			out = append(out, c)
		}
	}
	addList(here.MachineID, all)
	primaryCanon := s.canonical(here.MachineID)
	for _, mid := range s.assistantMachines(ctx, here) {
		canon := s.canonical(mid)
		if canon == "" || canon == primaryCanon {
			continue
		}
		if extra, err := s.sessions(ctx, mid); err == nil {
			addList(mid, extra)
		}
	}
	return s.dedupeAssistantConversations(here, out), here.Main, nil
}

func conversationsCallError(err error) error {
	var re *rpc.Error
	switch {
	case isLogicalRefusal(err, "private_segment"):
		// A merge or segment switch can land after Find resolved the root; old cached ids stay "not found".
		return &rpc.Error{Code: assistantwire.CodeConversationNotFound, Message: "conversation is not available"}
	case errors.Is(err, apierr.ErrOffline), errors.Is(err, rpc.ErrClosed), errors.As(err, &re) && re.Code == assistantwire.CodeMachineOffline:
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "the assistant's computer is not connected"}
	case errors.Is(err, ErrNoDevice):
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "the assistant's computer is not set up"}
	}
	return err
}

func (s *Service) extensionConversations(ctx context.Context, p assistantwire.AssistantConversationsParams) (assistantwire.AssistantConversationsResult, error) {
	m := assistantwire.MethodAssistantConversations
	out := assistantwire.AssistantConversationsResult{Items: []assistantwire.AssistantConversation{}}
	since, err := conversationhistory.ParseTimeParam(m, "since", p.Since, true)
	if err != nil {
		return out, err
	}
	until, err := conversationhistory.ParseTimeParam(m, "until", p.Until, false)
	if err != nil {
		return out, err
	}
	if p.Limit < 0 || p.Limit > conversationsLimitMost || p.Offset < 0 {
		return out, conversationsInvalid(m, fmt.Sprintf("limit is 0 to %d, offset nonnegative", conversationsLimitMost))
	}
	if p.Limit == 0 {
		p.Limit = conversationsLimit
	}
	list, main, err := s.ownConversations(ctx, p.IncludeArchived)
	if err != nil {
		return out, err
	}
	// Live inventory has offline caps; conversationhistory adds the history window and owns mapping and paging.
	return conversationhistory.Run(ctx, s.conversationHistoryOptions(ctx, p.IncludeArchived).Read(since, until, p.Limit, p.Offset, main), list), nil
}

// extensionSessionPlaces uses the same logical index and placeFacts as assistant.conversations, without a history scan.
func (s *Service) extensionSessionPlaces(ctx context.Context, p assistantwire.AssistantSessionPlacesParams) (assistantwire.AssistantSessionPlacesResult, error) {
	return s.conversationHistoryOptions(ctx, false).SessionPlaces(ctx, p.IDs)
}

func (s *Service) memorySessionPlaces(ctx context.Context, ext string, p assistantwire.AssistantSessionPlacesParams) (assistantwire.AssistantSessionPlacesResult, error) {
	return s.extensionSessionPlaces(s.withExtensionReader(ctx, ext), p)
}

func (s *Service) conversationHistoryOptions(ctx context.Context, includeArchived bool) conversationhistory.Options {
	here := s.settings(ctx)
	machines := s.assistantMachines(ctx, here)
	opened, _ := s.origins().All(context.Background())
	_, logicalIndex, logicalErr := s.logicalHistory().ReadLogicalIndex(false)
	logical := func(machine, id string) (*db.LogicalConversation, error) {
		if logicalErr != nil {
			return nil, logicalErr
		}
		return s.physicalLogicalIndex(logicalIndex, machine, id)
	}
	return conversationhistory.NewOptions(includeArchived, machines, s.canonical, s.call, time.Now).Ledgers(s.isGuest, s.extensionHidesConversation, s.archive().Has, func(ctx context.Context, machine, id string) bool {
		_, ok, err := s.deletedConversation(ctx, machine, id)
		return err == nil && ok
	}).Logical(logical, s.physicalSameMachine).Kept(s.durableHistory()).Book(
		func(id string) (string, bool) { o, ok := opened[id]; return o.Kind(), ok },
		func(id string) (time.Time, bool) { _, t := s.titles.Of(id); return t, !t.IsZero() },
	).Places(func(ctx context.Context, ids []string) (map[string]string, map[string]string) {
		told := s.conversationSpaces(ctx, ids)
		spaces, leaders := map[string]string{}, map[string]string{}
		for _, id := range ids {
			if t := told[id]; t.known {
				spaces[id] = t.space
			}
			if s.supervisionRoleOf(ctx, id).IsLeader() {
				leaders[id], _ = s.leaderBoundProject(ctx, id)
			}
		}
		return spaces, leaders
	}).SpaceDomain(func(ctx context.Context, sp string) string {
		e, _ := s.trackEntryOf(ctx, sp)
		return conversationhistory.ResolvedSpaceDomain(sp, e.Config.Domain)
	}).Read(time.Time{}, time.Time{}, 0, 0, here.Main)
}

func ownTitle(c proto.Session) string { return conversationhistory.OwnTitle(c) }

func (s *Service) extensionMessages(ctx context.Context, p assistantwire.AssistantMessagesParams) (assistantwire.AssistantMessagesResult, error) {
	m := assistantwire.MethodAssistantMessages
	out := assistantwire.AssistantMessagesResult{Messages: []assistantwire.AssistantMessage{}}
	if row, ok, err := s.deletedConversation(ctx, s.directionMachine(ctx, s.settings(ctx), p.ID), p.ID); err != nil {
		return out, err
	} else if ok && row.Space == "" {
		return out, s.conversationAvailable(ctx, row.Machine, row.ID)
	}
	if strings.TrimSpace(p.ID) == "" {
		return out, conversationsInvalid(m, "id is required")
	}
	since, err := conversationhistory.ParseTimeParam(m, "since", p.Since, false)
	if err != nil {
		return out, err
	}
	until, err := conversationhistory.ParseTimeParam(m, "until", p.Until, false)
	if err != nil {
		return out, err
	}
	if p.Limit < 0 || p.Limit > messagesLimitMost || p.AfterSeq != nil && *p.AfterSeq < 0 {
		return out, conversationsInvalid(m, fmt.Sprintf("limit is 0 to %d, after_seq nonnegative", messagesLimitMost))
	}
	if p.Limit == 0 {
		p.Limit = messagesLimit
	}
	list, _, err := s.ownConversations(ctx, true)
	if err != nil {
		return out, err
	}
	// Find covers live and history rows, old and archived conversations included, and the durable copy (#28304).
	opts := s.conversationHistoryOptions(ctx, true)
	c, err := conversationhistory.Find(ctx, opts, list, p.ID)
	if err != nil {
		return out, &rpc.Error{Code: assistantwire.CodeConversationNotFound, Message: m + ": no conversation " + p.ID + " in the assistant's own space"}
	}
	after := 0
	if p.AfterSeq != nil {
		after = *p.AfterSeq
	}
	out, err = opts.ReadMessages(ctx, s.store(), *c, after, since, until, p.Limit, messagesScanPages)
	if err != nil {
		return out, conversationsCallError(err)
	}
	return out, nil
}
