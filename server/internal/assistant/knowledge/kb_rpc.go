package knowledge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// defaultRPCParamsLimit is the ordinary KB call's object budget.
const defaultRPCParamsLimit = 1 << 20

// DecodeParams is strict so a misspelled update cannot silently succeed without applying the intended change.
func DecodeParams(method string, raw json.RawMessage, out any) error {
	return DecodeParamsLimit(method, raw, out, defaultRPCParamsLimit)
}

// DecodeParamsLimit is DecodeParams with an explicit object budget for a call whose payload legitimately exceeds the
// ordinary limit (a speaker timeline).
func DecodeParamsLimit(method string, raw json.RawMessage, out any, limit int64) error {
	if int64(len(raw)) > limit || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		if limit == defaultRPCParamsLimit {
			return kbInvalidParams(method, "expected an object of at most 1 MiB")
		}
		return kbInvalidParams(method, fmt.Sprintf("expected an object of at most %d bytes", limit))
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return kbInvalidParams(method, err.Error())
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return kbInvalidParams(method, "expected one object")
	}
	return nil
}

func kbInvalidParams(method, message string) error {
	return &rpc.Error{Code: bus.CodeInvalidParams, Message: method + ": " + message}
}

func RPCKind(kind string) bool {
	return assistantwire.KBEntityKind(kind).Valid()
}

func kbRPCError(err error) error {
	var conflict *kb.ConflictError
	if errors.As(err, &conflict) {
		data, _ := json.Marshal(assistantwire.KBConflict{Owners: conflict.Owners})
		return &rpc.Error{Code: assistantwire.CodeKBConflict, Message: "kb.update: " + conflict.Error(), Data: data}
	}
	if errors.Is(err, kb.ErrNotFound) {
		return &rpc.Error{Code: "not_found", Message: err.Error()}
	}
	if errors.Is(err, kb.ErrInvalidProfile) || errors.Is(err, kb.ErrInvalidProjectSource) || errors.Is(err, kb.ErrReferenceOnly) {
		return &rpc.Error{Code: bus.CodeInvalidParams, Message: "kb.update: " + err.Error()}
	}
	return kbError(err)
}

// handleKBRPC binds the request and reply types while keeping the existing error prefix for enveloped calls.
func handleKBRPC[P, R any](ctx context.Context, method buswire.Method[P, R], errorMethod string, raw json.RawMessage, run func(context.Context, P) (*R, error)) (any, bool, error) {
	return handleKBRPCLimit(ctx, method, errorMethod, raw, defaultRPCParamsLimit, run)
}

// handleKBRPCLimit is handleKBRPC with a larger raw-object budget for a speaker timeline envelope.
func handleKBRPCLimit[P, R any](ctx context.Context, method buswire.Method[P, R], errorMethod string, raw json.RawMessage, limit int64, run func(context.Context, P) (*R, error)) (any, bool, error) {
	var params P
	if err := DecodeParamsLimit(errorMethod, raw, &params, limit); err != nil {
		return nil, true, err
	}
	return rpcAnswer(run(ctx, params))
}

// rpcAnswer is RPCRequest's answer of a call's result and error: the result when there is one, with the error.
func rpcAnswer[R any](result *R, err error) (any, bool, error) {
	if result == nil {
		return nil, true, err
	}
	return *result, true, err
}

// RPCRequest shares the engine with the apps and MCP tools, without invoking an HTTP handler or exposing agents: the
// kb.* calls that decode as their entry does (DecodeParams), answered with the functions the kernel answers them with
// (module.go); false for any other, one assistantwire does not list as the module's included. A test hook, as Request
// is (kb_bus.go).
func (c *Component) RPCRequest(ctx context.Context, method string, raw json.RawMessage) (any, bool, error) {
	if !assistantwire.IsModuleMethod(method) {
		return nil, false, nil
	}
	switch method {
	case assistantwire.MethodKBProviderCheckpoint:
		return handleKBRPC(ctx, assistantwire.KBProviderCheckpointMethod, method, raw, c.kbProviderCheckpointRPC)
	case assistantwire.MethodKBProviderSentMarkers:
		return handleKBRPC(ctx, assistantwire.KBProviderSentMarkersMethod, method, raw, c.kbProviderSentMarkersRPC)
	case assistantwire.MethodKBBodylessItems:
		return handleKBRPC(ctx, assistantwire.KBBodylessItemsMethod, method, raw, c.kbBodylessItemsRPC)
	case assistantwire.MethodKBList:
		return handleKBRPC(ctx, assistantwire.KBListMethod, method, raw, c.kbListRPC)
	case assistantwire.MethodKBRecent:
		return handleKBRPC(ctx, assistantwire.KBRecentMethod, method, raw, c.kbRecentRPC)
	case assistantwire.MethodKBGet:
		return handleKBRPC(ctx, assistantwire.KBGetMethod, method, raw, c.kbGetRPC)
	case assistantwire.MethodKBDay:
		return handleKBRPC(ctx, assistantwire.KBDayMethod, method, raw, c.kbDayOwnRPC)
	case assistantwire.MethodKBExtensionDay: // its errors name kb.day, the call the extension made
		return handleKBRPC(ctx, assistantwire.KBExtensionDayMethod, assistantwire.MethodKBDay, raw, c.kbDaySentRPC)
	case assistantwire.MethodKBSearch:
		return handleKBRPC(ctx, assistantwire.KBSearchMethod, method, raw, c.kbSearchRPC)
	case assistantwire.MethodKBUpdate:
		return rpcAnswer(c.kbUpdateCall(ctx, raw))
	case assistantwire.MethodKBExtensionUpdate:
		return handleKBRPC(ctx, assistantwire.KBExtensionUpdateMethod, method, raw, c.kbExtensionUpdateRPC)
	case assistantwire.MethodKBExtensionPutRecording:
		return handleKBRPC(ctx, assistantwire.KBExtensionPutRecordingMethod, assistantwire.MethodKBPutRecording, raw, c.kbPutRecording)
	case assistantwire.MethodKBPutRecording:
		return rpcAnswer(c.kbBarePutRecording(ctx, raw))
	case assistantwire.MethodKBExtensionPutDoc:
		return handleKBRPC(ctx, assistantwire.KBExtensionPutDocMethod, assistantwire.MethodKBPutDoc, raw, c.kbPutDoc)
	case assistantwire.MethodKBPutDoc:
		return rpcAnswer(c.kbBarePutDoc(ctx, raw))
	case assistantwire.MethodKBExtensionPutSpeakerTurns:
		return handleKBRPCLimit(ctx, assistantwire.KBExtensionPutSpeakerTurnsMethod, assistantwire.MethodKBPutSpeakerTurns,
			raw, maxSpeakerEnvelope, c.kbExtensionPutSpeakerTurnsRPC)
	case assistantwire.MethodKBPutSpeakerTurns:
		return rpcAnswer(c.kbBarePutSpeakerTurns(ctx, raw))
	case assistantwire.MethodKBReadRecordingAudio:
		return handleKBRPC(ctx, assistantwire.KBReadRecordingAudioMethod, assistantwire.MethodKBReadRecordingAudio, raw, c.kbReadRecordingAudioRPC)
	case assistantwire.MethodKBExtensionAckRecordingAudio:
		return handleKBRPC(ctx, assistantwire.KBExtensionAckRecordingAudioMethod, assistantwire.MethodKBAckRecordingAudio, raw, c.kbExtensionAckRecordingAudioRPC)
	case assistantwire.MethodKBAckRecordingAudio:
		return rpcAnswer(c.kbBareAckRecordingAudio(ctx, raw))
	case assistantwire.MethodKBExtensionRegenerateRecap:
		return handleKBRPC(ctx, assistantwire.KBExtensionRegenerateRecapMethod, assistantwire.MethodKBRegenerateRecap, raw, c.kbExtensionRegenerateRecapRPC)
	case assistantwire.MethodKBRegenerateRecap:
		return rpcAnswer(c.kbBareRegenerateRecap(ctx, raw))
	case assistantwire.MethodKBCLIPutDoc: // personad kb put-doc: owner write over the node's local channel
		return handleKBRPC(ctx, assistantwire.KBCLIPutDocMethod, method, raw, c.kbCLIPutDocRPC)
	default:
		return nil, false, nil
	}
}

// kbDayOwnRPC is kb.day: a chat's messages of one day as the knowledge base keeps them.
func (c *Component) kbDayOwnRPC(ctx context.Context, p assistantwire.KBDayParams) (*assistantwire.KBDayResult, error) {
	return c.kbDayRPC(ctx, p, false)
}

// kbDaySentRPC is kb.extension_day: kb.day with the marks of what the owner sent (kbDayRPC's sentOrigin).
func (c *Component) kbDaySentRPC(ctx context.Context, p assistantwire.KBDayParams) (*assistantwire.KBDayResult, error) {
	return c.kbDayRPC(ctx, p, true)
}

// kbUpdateCall is kb.update from the hub or an app, refused while the knowledge base is read-only before its params
// are read.
func (c *Component) kbUpdateCall(ctx context.Context, raw json.RawMessage) (*assistantwire.KBUpdateResult, error) {
	if c.ReadOnly(ctx) {
		return nil, kbError(kb.ErrReadOnly)
	}
	var p assistantwire.KBUpdateParams
	if err := DecodeParams(assistantwire.MethodKBUpdate, raw, &p); err != nil {
		return nil, err
	}
	return c.kbUpdateRPC(ctx, p, "")
}

// kbBarePutRecording is kb.put_recording without the manager's envelope: nobody's, so refused (the apps and the hub
// have no such write; an extension's comes as kb.extension_put_recording).
func (c *Component) kbBarePutRecording(context.Context, json.RawMessage) (*recordingwire.RecordingWriteResult, error) {
	return nil, kbInvalidParams(assistantwire.MethodKBPutRecording, "only an extension writes its own recordings")
}

// kbBarePutDoc is kb.put_doc without the manager's envelope, refused as kbBarePutRecording is.
func (c *Component) kbBarePutDoc(context.Context, json.RawMessage) (*kbwire.DocWriteResult, error) {
	return nil, kbInvalidParams(assistantwire.MethodKBPutDoc, "only an extension writes its own documents over RPC")
}

func (c *Component) kbListRPC(ctx context.Context, list assistantwire.KBListParams) (*assistantwire.KBListResult, error) {
	const method = assistantwire.MethodKBList
	if !kbwire.ValidBodyFilter(list.BodyState) {
		return nil, kbInvalidParams(method, "invalid body_state filter")
	}
	maxLimit := 200
	if list.BodylessOnly {
		maxLimit = 2000
	}
	if list.Limit < 0 || list.Limit > maxLimit || list.Offset < 0 {
		return nil, kbInvalidParams(method, "limit must be between 0 and 200 (2000 with bodyless_only); offset must be nonnegative")
	}
	var bodylessKinds []string
	if list.BodylessOnly {
		var ok bool
		if bodylessKinds, ok = kb.BodylessKinds(list.Kind.String()); !ok {
			return nil, kbInvalidParams(method, "bodyless_only kind must be docs, meetings or events, or empty for docs and meetings")
		}
	} else if !list.Kind.Valid() {
		return nil, kbInvalidParams(method, "kind must name an entity kind")
	}
	if list.BodylessOnly && (len(list.BodyState) > 0 || strings.TrimSpace(list.Tag) != "" || strings.TrimSpace(list.Since) != "") ||
		!list.BodylessOnly && strings.TrimSpace(list.ExcludeSource) != "" {
		return nil, kbInvalidParams(method, "body_state, tag and since require ordinary list; exclude_source requires bodyless_only")
	}
	if list.Limit == 0 {
		list.Limit = 30
		if list.BodylessOnly {
			list.Limit = 500
		}
	}
	observedSince, observedErr := time.Parse(time.RFC3339, list.ObservedSince)
	if list.ObservedSince != "" && observedErr != nil {
		return nil, kbInvalidParams(method, "observed_since must be an RFC 3339 time")
	}
	var since time.Time
	if list.Since != "" {
		var err error
		if since, err = time.Parse(time.RFC3339, list.Since); err != nil {
			return nil, kbInvalidParams(method, "since must be an RFC 3339 time")
		}
	}
	e, err := c.Get(ctx)
	if err != nil {
		return nil, kbRPCError(err)
	}
	hider := &grantHider{e: e, grant: c.kbRPCReaderGrant(ctx)}
	if list.BodylessOnly {
		page, total, listErr := e.BodylessEntriesPage(ctx, bodylessKinds, strings.TrimSpace(list.ExcludeSource), observedSince,
			hider.entryHidden, list.Offset, list.Limit)
		if listErr != nil {
			return nil, kbRPCError(listErr)
		}
		_, _, next := kb.Page(total, list.Offset, list.Limit)
		return &assistantwire.KBListResult{Items: page, Tags: []string{}, Total: total, NextOffset: next, BodylessOnly: true}, nil
	}
	page, tags, total, err := e.ListPage(ctx, list.Kind.String(), list.Tag, list.IncludeUntitled, list.BodyState, since, observedSince, list.Offset, list.Limit, hider.entryHidden)
	if err != nil {
		return nil, kbRPCError(err)
	}
	_, _, next := kb.Page(total, list.Offset, list.Limit)
	return &assistantwire.KBListResult{Items: kb.ScrubEntryEvidence(page, hider.hidden), Tags: tags, Total: total, NextOffset: next}, nil
}

func (c *Component) kbBodylessItemsRPC(ctx context.Context, p assistantwire.KBBodylessItemsParams) (*assistantwire.KBBodylessItemsResult, error) {
	const method = assistantwire.MethodKBBodylessItems
	if p.Limit < 0 || p.Limit > 2000 {
		return nil, kbInvalidParams(method, "limit must be between 0 and 2000")
	}
	if p.Limit == 0 {
		p.Limit = 500
	}
	var kinds []string
	if len(p.Kinds) == 0 {
		kinds = []string{kb.KindDoc, kb.KindMeeting}
	} else {
		for _, k := range p.Kinds {
			switch k.String() {
			case kb.KindDoc, kb.KindMeeting, kb.KindEvent:
				if !slices.Contains(kinds, k.String()) {
					kinds = append(kinds, k.String())
				}
			default:
				return nil, kbInvalidParams(method, "kinds must be docs, meetings or events")
			}
		}
	}
	observedSince, parseErr := time.Parse(time.RFC3339, p.ObservedSince)
	if p.ObservedSince != "" && parseErr != nil {
		return nil, kbInvalidParams(method, "observed_since must be an RFC 3339 time")
	}
	e, err := c.Get(ctx)
	if err != nil {
		return nil, kbRPCError(err)
	}
	// Host backfill has no extension reader and must discover sensitive stubs too.
	var hide func(bool, string) bool
	if assistantwire.EntriesReader(ctx) != "" {
		hide = (&grantHider{grant: c.kbRPCReaderGrant(ctx)}).entryHidden
	}
	found, err := e.BodylessItemsFiltered(ctx, kinds, strings.TrimSpace(p.ExcludeSource), p.Limit, observedSince, hide)
	if err != nil {
		return nil, kbRPCError(err)
	}
	out := make([]assistantwire.KBBodylessItem, 0, len(found))
	for _, it := range found {
		row := assistantwire.KBBodylessItem{
			Kind:   assistantwire.KBEntityKind(it.Kind),
			ID:     assistantwire.KBEntityID(it.ID),
			Source: it.Source,
			URL:    it.URL,
		}
		at := it.At
		if at.IsZero() {
			at = it.Seen
		}
		if !at.IsZero() {
			row.At = at.UTC().Format(time.RFC3339)
		}
		if !it.Seen.IsZero() {
			row.Seen = it.Seen.UTC().Format(time.RFC3339)
		}
		out = append(out, row)
	}
	return &assistantwire.KBBodylessItemsResult{Items: out}, nil
}

func (s *Component) kbRecentRPC(ctx context.Context, recent assistantwire.KBRecentParams) (*assistantwire.KBRecentResult, error) {
	const method = assistantwire.MethodKBRecent
	since, err := time.Parse(time.RFC3339, recent.Since)
	if err != nil {
		return nil, kbInvalidParams(method, "since must be an RFC 3339 time")
	}
	var until time.Time
	if recent.Until != "" {
		if until, err = time.Parse(time.RFC3339, recent.Until); err != nil {
			return nil, kbInvalidParams(method, "until must be an RFC 3339 time")
		}
	}
	if len(recent.Kinds) == 0 {
		recent.Kinds = []string{kb.KindChat, kb.KindDoc, kb.KindMeeting, kb.KindEvent, kb.KindRecording}
	}
	for _, k := range recent.Kinds {
		if !RPCKind(k) {
			return nil, kbInvalidParams(method, "kinds must name entity kinds")
		}
	}
	if recent.Limit < 0 || recent.Limit > 200 || recent.Offset < 0 {
		return nil, kbInvalidParams(method, "limit must be between 0 and 200; offset must be nonnegative")
	}
	if recent.Limit == 0 {
		recent.Limit = 50
	}
	e, err := s.Get(ctx)
	if err != nil {
		return nil, kbRPCError(err)
	}
	hider := &grantHider{e: e, grant: s.kbRPCReaderGrant(ctx)}
	items := []kb.Entry{}
	for _, k := range slices.Compact(slices.Sorted(slices.Values(recent.Kinds))) {
		entries, listErr := e.ListContext(ctx, k, "")
		if listErr != nil {
			return nil, kbRPCError(listErr)
		}
		for _, en := range kb.FilterVisibleSensitive(entries, hider.entryHidden) {
			if e.EntryInRange(en, recent.ByModified, since, until) {
				items = append(items, en)
			}
		}
	}
	slices.SortStableFunc(items, func(a, b kb.Entry) int {
		if c := kb.EntryTime(b, recent.ByModified).Compare(kb.EntryTime(a, recent.ByModified)); c != 0 {
			return c
		}
		return b.Updated.Compare(a.Updated)
	})
	total := len(items)
	start, end, next := kb.Page(total, recent.Offset, recent.Limit)
	return &assistantwire.KBRecentResult{Items: kb.ScrubEntryEvidence(items[start:end], hider.hidden), Total: total, NextOffset: next}, nil
}

func (c *Component) kbGetRPC(ctx context.Context, get assistantwire.KBGetParams) (*assistantwire.KBGetResult, error) {
	const method = assistantwire.MethodKBGet
	if problem := get.Validate(); problem != "" {
		return nil, kbInvalidParams(method, problem)
	}
	e, err := c.Get(ctx)
	if err != nil {
		return nil, kbRPCError(err)
	}
	grant := c.kbRPCReaderGrant(ctx)
	if get.IDs != nil {
		return e.Store.GetDocuments(ctx, get, (&grantHider{grant: grant}).entryHidden)
	}
	if kbEntityHiddenForGrant(e, grant, get.Kind.String(), get.ID.String()) {
		return nil, kbRPCError(kb.ErrNotFound)
	}
	detail, err := e.Get(get.Kind.String(), get.ID.String(), *get.RecentChars)
	if err == nil {
		kb.FilterDetail(detail, hideForGrant(e, grant))
	}
	return &assistantwire.KBGetResult{Detail: detail}, kbRPCError(err)
}

func (c *Component) kbDayRPC(ctx context.Context, day assistantwire.KBDayParams, sentOrigin bool) (*assistantwire.KBDayResult, error) {
	const method = assistantwire.MethodKBDay
	if strings.TrimSpace(day.ID.String()) == "" {
		return nil, kbInvalidParams(method, "id is required")
	}
	if _, err := time.Parse("2006-01-02", day.Day); err != nil {
		return nil, kbInvalidParams(method, "day must be YYYY-MM-DD")
	}
	e, err := c.Get(ctx)
	if err != nil {
		return nil, kbRPCError(err)
	}
	if kbEntityHiddenForGrant(e, c.kbRPCReaderGrant(ctx), kb.KindChat, day.ID.String()) {
		return nil, kbRPCError(kb.ErrNotFound)
	}
	if sentOrigin { // the marks are the core's (assistant/kbsent), with or without the knowledge-history module
		out, err := c.host.DaySent(ctx, e, day)
		return &out, kbRPCError(err)
	}
	messages, prev, next, err := e.Day(day.ID.String(), day.Day)
	if messages == nil {
		messages = []kb.DayMessage{}
	}
	return &assistantwire.KBDayResult{SentOrigin: "unavailable", Day: day.Day, Messages: messages, Prev: prev, Next: next}, kbRPCError(err)
}

func (c *Component) kbSearchRPC(ctx context.Context, search assistantwire.KBSearchParams) (*assistantwire.KBSearchResult, error) {
	const method = assistantwire.MethodKBSearch
	if strings.TrimSpace(search.Query) == "" || search.Limit < 0 || search.Limit > 200 {
		return nil, kbInvalidParams(method, "query is required; limit must be between 0 and 200")
	}
	if search.Limit == 0 {
		search.Limit = 40
	}
	e, err := c.Get(ctx)
	if err != nil {
		return nil, kbRPCError(err)
	}
	grant := c.kbRPCReaderGrant(ctx)
	skipPath := kb.DocSkipPath(e, func(sensitive bool, category string) bool {
		return kbDocHiddenForGrant(grant, sensitive, category)
	})
	hits := e.SearchFiltered(search.Query, search.Messages == nil || *search.Messages, search.Limit, skipPath)
	if hits == nil {
		hits = []kb.Hit{}
	}
	return &assistantwire.KBSearchResult{Hits: hits}, nil
}

func (c *Component) kbExtensionUpdateRPC(ctx context.Context, env assistantwire.KBExtensionUpdate) (*assistantwire.KBUpdateResult, error) {
	if strings.TrimSpace(env.Extension) == "" {
		return nil, kbInvalidParams(assistantwire.MethodKBExtensionUpdate, "extension is required")
	}
	if c.ReadOnly(ctx) {
		return nil, kbError(kb.ErrReadOnly)
	}
	var update assistantwire.KBUpdateParams
	if err := DecodeParams(assistantwire.MethodKBUpdate, env.Params, &update); err != nil {
		return nil, err
	}
	if strings.TrimSpace(update.ID.String()) != "" {
		e, err := c.Get(ctx)
		if err != nil {
			return nil, kbRPCError(err)
		}
		if kbEntityHiddenForGrant(e, c.host.ExtensionGrant(ctx, env.Extension), update.Kind.String(), update.ID.String()) {
			return nil, kbRPCError(kb.ErrNotFound)
		}
	}
	return c.kbUpdateRPC(ctx, update, env.StorageKey())
}

func (c *Component) kbUpdateRPC(ctx context.Context, update assistantwire.KBUpdateParams, extension string) (*assistantwire.KBUpdateResult, error) {
	const method = assistantwire.MethodKBUpdate
	if !update.Kind.Valid() || strings.TrimSpace(update.ID.String()) == "" {
		return nil, kbInvalidParams(method, "kind and id are required")
	}
	if extension == "" && (len(update.Evidence) > 0 || len(update.Unlock) > 0) {
		return nil, kbInvalidParams(method, "evidence and unlock are for extensions' writes")
	}
	if msg := kbCheckEvidence(update.Evidence); msg != "" {
		return nil, kbInvalidParams(method, msg)
	}
	for _, f := range update.Unlock {
		if !kb.LockableField(f) {
			return nil, kbInvalidParams(method, "unlock: unknown field "+f)
		}
	}
	e, err := c.Get(ctx)
	if err != nil {
		return nil, kbRPCError(err)
	}
	if update.Kind == kb.KindTopic && organizing(update, extension) {
		return topicOrganizeRPC(e, update, extension) // kb_topic_organize.go
	}
	if organizing(update, "") {
		return nil, kbInvalidParams(method, "parent, move_points, rename_path, fold_path and the batch fields are for topics")
	}
	if extension != "" {
		res, err := e.ApplyExtension(update.Kind.String(), update.ID.String(), update.Update,
			kb.ExtensionWrite{Extension: extension, Evidence: update.Evidence, Unlock: update.Unlock})
		if err != nil {
			return nil, kbRPCError(err)
		}
		return &assistantwire.KBUpdateResult{ID: assistantwire.KBEntityID(res.ID), Before: res.Before, Ignored: res.Ignored}, nil
	}
	ignored := kb.Unsupported(update.Kind.String(), update.Update)
	id, err := e.Apply(update.Kind.String(), update.ID.String(), update.Update)
	return &assistantwire.KBUpdateResult{ID: assistantwire.KBEntityID(id), Ignored: ignored}, kbRPCError(err)
}

// kbPutRecording is an extension's kb.put_recording, in the manager's envelope that names the extension.
func (c *Component) kbPutRecording(ctx context.Context, env assistantwire.KBExtensionUpdate) (*recordingwire.RecordingWriteResult, error) {
	const method = assistantwire.MethodKBPutRecording
	if strings.TrimSpace(env.Extension) == "" {
		return nil, kbInvalidParams(method, "extension is required")
	}
	var w recordingwire.RecordingWrite
	if err := DecodeParams(method, env.Params, &w); err != nil {
		return nil, err
	}
	if c.ReadOnly(ctx) {
		return nil, kbError(kb.ErrReadOnly)
	}
	e, err := c.Get(ctx)
	if err != nil {
		return nil, kbRPCError(err)
	}
	res, err := e.PutExtensionRecording(w, env.StorageKey(), time.Now())
	switch {
	case err == nil:
		return &res, nil
	case errors.Is(err, kb.ErrNotRecordingWriter):
		return nil, &rpc.Error{Code: assistantwire.CodeKBNotWriter, Message: method + ": " + err.Error()}
	case errors.Is(err, kb.ErrRecordingDeleted):
		return nil, &rpc.Error{Code: assistantwire.CodeKBDeleted, Message: method + ": " + err.Error()}
	case errors.Is(err, kb.ErrBadRecording):
		return nil, kbInvalidParams(method, err.Error())
	}
	return nil, kbRPCError(err)
}

// kbPutDoc is an extension's kb.put_doc, in the manager's envelope that names the extension.
func (c *Component) kbPutDoc(ctx context.Context, env assistantwire.KBExtensionUpdate) (*kbwire.DocWriteResult, error) {
	const method = assistantwire.MethodKBPutDoc
	if strings.TrimSpace(env.Extension) == "" {
		return nil, kbInvalidParams(method, "extension is required")
	}
	var w kbwire.DocWrite
	if err := DecodeParams(method, env.Params, &w); err != nil {
		return nil, err
	}
	if c.ReadOnly(ctx) {
		return nil, kbError(kb.ErrReadOnly)
	}
	e, err := c.Get(ctx)
	if err != nil {
		return nil, kbRPCError(err)
	}
	res, err := e.PutExtensionDoc(w, env.StorageKey(), time.Now())
	switch {
	case err == nil:
		return &res, nil
	case errors.Is(err, kb.ErrNotDocWriter):
		return nil, &rpc.Error{Code: assistantwire.CodeKBNotWriter, Message: method + ": " + err.Error()}
	case errors.Is(err, kb.ErrDocConflict):
		return nil, &rpc.Error{Code: assistantwire.CodeKBConflict, Message: method + ": " + err.Error()}
	case errors.Is(err, kb.ErrBadDoc):
		return nil, kbInvalidParams(method, err.Error())
	}
	return nil, kbRPCError(err)
}

// kbCLIPutDocRPC is `personad kb put-doc` arriving over the node's local script channel (kb.cli_put_doc): the
// owner's own write, the same engine call the full-role HTTP route makes (e.PutUserDoc, writer "user"). It keeps
// every #19192 contract — SHA-256 idempotency, revision increments, project existence, finance/health sensitive
// forcing and ErrNotDocWriter — and maps engine failures to the same rpc codes as the extension path.
func (c *Component) kbCLIPutDocRPC(ctx context.Context, w kbwire.DocWrite) (*kbwire.DocWriteResult, error) {
	const method = assistantwire.MethodKBCLIPutDoc
	if c.ReadOnly(ctx) {
		return nil, kbError(kb.ErrReadOnly)
	}
	e, err := c.Get(ctx)
	if err != nil {
		return nil, kbRPCError(err)
	}
	res, err := e.PutUserDoc(w, time.Now())
	switch {
	case err == nil:
		return &res, nil
	case errors.Is(err, kb.ErrNotDocWriter):
		return nil, &rpc.Error{Code: assistantwire.CodeKBNotWriter, Message: method + ": " + err.Error()}
	case errors.Is(err, kb.ErrDocConflict):
		return nil, &rpc.Error{Code: assistantwire.CodeKBConflict, Message: method + ": " + err.Error()}
	case errors.Is(err, kb.ErrBadDoc):
		return nil, kbInvalidParams(method, err.Error())
	}
	return nil, kbRPCError(err)
}

// kbCheckEvidence is why an update's evidence is invalid; "" when it is fine.
func kbCheckEvidence(list []kb.Evidence) string {
	if len(list) > 20 {
		return "at most 20 evidence entries"
	}
	for _, ev := range list {
		if strings.TrimSpace(ev.Chat) == "" || ev.N < 0 || utf8.RuneCountInString(ev.Note) > 200 {
			return "evidence needs a chat, a nonnegative n and a note of at most 200 characters"
		}
		if _, err := time.Parse("2006-01-02", ev.Day); err != nil {
			return "evidence day must be YYYY-MM-DD"
		}
	}
	return ""
}
