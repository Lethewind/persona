package knowledge

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The apps' knowledge-base routes (docs/protocol/protocol.md "Knowledge base API", docs/assistant/knowledge.md "App API"): the hub relays them
// here unchanged (assistantwire.Routes), the same shapes as when the hub answered them.

var (
	errKBRouteOff     = i18n.Err("assistant-kb_routes.disabled")
	errKBRouteNotOpen = i18n.Err("assistant-kb_routes.not_open")
)

func (s *Component) routes() {
	kinds := map[string]bool{kb.KindProject: true, kb.KindChat: true, kb.KindPerson: true, kb.KindDoc: true, kb.KindMeeting: true, kb.KindEvent: true, kb.KindRecording: true, kb.KindTopic: true}
	engine := func(w http.ResponseWriter, r *http.Request) *kb.Engine {
		if r.Method != http.MethodGet && s.ReadOnly(r.Context()) {
			apierr.WriteCode(w, http.StatusForbidden, assistantwire.CodeKBReadOnly, i18n.Err("assistant-kb_routes.read_only"))
			return nil
		}
		e, err := s.Get(r.Context())
		switch {
		case errors.Is(err, ErrKBOff):
			apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeKBDisabled, errKBRouteOff)
		case err != nil:
			apierr.WriteCode(w, http.StatusServiceUnavailable, assistantwire.CodeKBUnavailable, errKBRouteNotOpen)
		}
		return e
	}
	extHide := func(r *http.Request, e *kb.Engine) (func(bool, string) bool, func(string, string) bool) {
		if r.Header.Get(assistantwire.RoleHeader) != roleExtension {
			return nil, nil
		}
		h := &grantHider{e: e, grant: s.host.ExtensionGrant(r.Context(), r.Header.Get(assistantwire.ExtensionHeader))}
		return h.entryHidden, h.hidden
	}
	denyHidden := func(w http.ResponseWriter, r *http.Request, e *kb.Engine, kind, id string) (func(string, string) bool, bool) {
		_, hidden := extHide(r, e)
		if hidden != nil && hidden(kind, id) {
			apierr.Write(w, http.StatusNotFound, kb.ErrNotFound)
			return nil, true
		}
		return hidden, false
	}
	s.host.RecordingRoutes(engine)
	s.kbSelectionRoutes()
	s.kbOrganizingRoutes()
	s.host.TaskLessonRoutes(engine)
	s.kbRecordingRoutes(engine)
	s.kbRecordingMediaRoutes(engine)
	s.kbStatsRoutes(engine)
	s.route("GET /api/v1/kb/{kind}", func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		kind := r.PathValue("kind")
		if e == nil {
			return
		}
		if kind == kb.KindAgentProjects { // which projects each placed Agent session works for (kb/agent_projects.go)
			apierr.WriteJSON(w, map[string]any{"items": e.AgentPlacements()})
			return
		}
		if !kinds[kind] {
			apierr.Write(w, http.StatusNotFound, errors.New("unknown kind"))
			return
		}
		// The tags offered are this kind's (all of them, not only the filtered list's): a tag from another kind
		// filtered to nothing.
		all, listErr := e.ListContext(r.Context(), kind, "")
		if listErr != nil {
			if !kb.IsCanceled(listErr) {
				apierr.Write(w, http.StatusServiceUnavailable, listErr)
			}
			return
		}
		hideEntry, hidden := extHide(r, e)
		all = kb.FilterVisibleSensitive(all, hideEntry)
		list := kb.ScrubEntryEvidence(kb.Tagged(all, r.URL.Query().Get("tag")), hidden)
		if list == nil {
			list = []kb.Entry{}
		}
		if kind == kb.KindProject { // each with the parent it shows under and its milestones (#12927)
			apierr.WriteJSON(w, map[string]any{"items": projectItems(e, list, hidden), "tags": kb.KindTags(all, 30)})
			return
		}
		if kind == kb.KindTopic { // each with the topic it sits under (the topic tree, Labs)
			if r.URL.Query().Get("groups") == "1" { // a client drawing the tree: the groups above the listed topics too
				list = append(slices.Clone(list), kb.FilterEntries(e.TopicGroups(list), hidden)...)
			}
			apierr.WriteJSON(w, map[string]any{"items": topicItems(e, list, hidden), "tags": kb.KindTags(all, 30)})
			return
		}
		apierr.WriteJSON(w, map[string]any{"items": list, "tags": kb.KindTags(all, 30)})
	})
	// One archived Moments post (a project's related Moments): what the crawler kept, text and comments as Markdown.
	s.route("GET /api/v1/kb/moments/{id}", func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		if e == nil {
			return
		}
		p, md, ok := e.Store.MomentArchived(r.PathValue("id"))
		if !ok {
			apierr.Write(w, http.StatusNotFound, kb.ErrNotFound)
			return
		}
		apierr.WriteJSON(w, map[string]any{"post": p, "markdown": md})
	})
	s.route("GET /api/v1/kb/{kind}/{id}", func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		if e == nil {
			return
		}
		hidden, denied := denyHidden(w, r, e, r.PathValue("kind"), r.PathValue("id"))
		if denied {
			return
		}
		d, err := e.Get(r.PathValue("kind"), r.PathValue("id"), 20000)
		if errors.Is(err, kb.ErrNotFound) {
			apierr.Write(w, http.StatusNotFound, err)
			return
		} else if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		kb.FilterDetail(d, hidden)
		out := map[string]any{"detail": d}
		if d.Kind == kb.KindRecording {
			out["supports_expected_pinned"] = true
		}
		// Opened from a search: every place the query is in it, so the page can start there.
		if q := strings.TrimSpace(r.URL.Query().Get("q")); q != "" {
			m := e.Matches(d.Kind, d.ID, q, 40)
			if m == nil {
				m = []kb.Match{}
			}
			out["matches"] = m
		}
		// A project's place in the project tree: parent, the way down to it, children, milestones (#12927).
		if d.Kind == kb.KindProject {
			if t, ok := e.ProjectTreeOf(d.ID); ok {
				out["tree"] = kb.FilterProjectTree(t, hidden)
			}
		}
		// A project's Agents: the live sessions working in its code directories.
		if d.Kind == kb.KindProject {
			if p, ok := e.Store.Project(d.ID); ok && (len(p.Dirs) > 0 || e.HasAgentPlacements(p.Slug)) {
				var agents []any
				for _, m := range s.host.DeviceList(r.Context()) {
					list, _ := s.host.Sessions(r.Context(), m.ID)
					for _, sess := range list {
						if sess.Assistant || sess.Status == proto.StatusOffline {
							continue
						}
						for _, pp := range e.ProjectsForAgent(m.ID, sess.SessionID, sess.Cwd) {
							if pp.Slug == p.Slug {
								agents = append(agents, sess)
								break
							}
						}
					}
				}
				out["agents"] = agents
			}
		}
		// A chat's Inbox items (kb_inbox.go), for the user's own apps: none, nothing said.
		if d.Kind == kb.KindChat && s.full(r) {
			if c, ok := e.Store.Chat(d.ID); ok {
				if items := s.kbChatInbox(r.Context(), c, d.Recent, e.Store.ChatZone(c.ID)); len(items) > 0 {
					out["inbox"] = items
				}
			}
		}
		apierr.WriteJSON(w, out)
	})
	// What the knowledge base knows about one chat, for a prompt about it (a plugin's /agent): the chat's summary and
	// its first three projects' (the same the inbox's AI twin starts with, kbContext). Read only.
	s.route("GET /api/v1/kb/chats/{id}/context", func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		if e == nil {
			return
		}
		hidden, denied := denyHidden(w, r, e, kb.KindChat, r.PathValue("id"))
		if denied {
			return
		}
		c, ok := e.Store.Chat(r.PathValue("id"))
		if !ok {
			apierr.Write(w, http.StatusNotFound, kb.ErrNotFound)
			return
		}
		kc := kbContext(e, c, hidden)
		projects := []map[string]string{}
		for _, p := range kc.Projects {
			projects = append(projects, map[string]string{"name": p.Name, "summary": p.Summary})
		}
		apierr.WriteJSON(w, map[string]any{"chat_id": kc.ChatID, "chat_name": kc.ChatName, "kind": c.Kind, "summary": kc.Summary, "projects": projects})
	})
	// One day of a chat's archive, for reading a found message in place.
	s.route("GET /api/v1/kb/chats/{id}/days/{day}", func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		if e == nil {
			return
		}
		if _, denied := denyHidden(w, r, e, kb.KindChat, r.PathValue("id")); denied {
			return
		}
		msgs, prev, next, err := e.Day(r.PathValue("id"), r.PathValue("day"))
		if err != nil {
			apierr.Write(w, http.StatusNotFound, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"day": r.PathValue("day"), "messages": msgs, "prev": prev, "next": next})
	})
	s.route("PUT /api/v1/kb/{kind}/{id}", func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		if e == nil {
			return
		}
		hidden, denied := denyHidden(w, r, e, r.PathValue("kind"), r.PathValue("id"))
		if denied {
			return
		}
		var u kb.UserUpdate
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		var payload json.RawMessage
		if err := decoder.Decode(&payload); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := DecodeParams("kb_update", payload, &u); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if err := kb.ValidateTimelineAckPayload(payload); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if r.PathValue("kind") == kb.KindAgentProjects { // place one Agent session: {"projects": [...]}, none removes it
			machine, session, ok := kb.SplitAgentPlacementID(r.PathValue("id"))
			if !ok {
				apierr.Write(w, http.StatusBadRequest, errors.New("id is <machine>~<session>"))
				return
			}
			slugs, err := e.PlaceAgent(machine, session, u.Projects)
			if errors.Is(err, kb.ErrNotFound) {
				apierr.Write(w, http.StatusNotFound, err)
				return
			} else if err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
			if slugs == nil {
				slugs = []string{}
			}
			apierr.WriteJSON(w, map[string]any{"id": kb.AgentPlacementID(machine, session), "projects": slugs})
			return
		}
		if (u.ProjectMode != nil || u.SourceURLs != nil) && !s.full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-kb_routes.source_settings_forbidden"))
			return
		}
		if u.Refresh && !s.full(r) { // a rewrite now skips the rewrite pacing's cooldown: the owner's call (kb/pacing.go)
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-kb_routes.refresh_forbidden"))
			return
		}
		// Anyone but the owner (an extension's token): a merge or unmerge it makes waits for the rewrite cooldown.
		u.NotOwner = !s.full(r)
		ignored := kb.UserUnsupported(r.PathValue("kind"), u) // not applied: said, not dropped silently
		var undo *kb.UserUpdate
		if r.PathValue("kind") == kb.KindProject {
			undo = e.TreeUndo(r.PathValue("id"), u)
		}
		id, err := e.ApplyUser(r.PathValue("kind"), r.PathValue("id"), u)
		var treeErr *kb.TreeError
		if errors.As(err, &treeErr) {
			apierr.WriteCode(w, http.StatusBadRequest, treeErr.Code, i18n.Err("assistant-kb_routes."+treeErr.Code))
			return
		}
		if errors.Is(err, kb.ErrNotFound) {
			apierr.Write(w, http.StatusNotFound, err)
			return
		} else if u.ExpectedPinned != nil && errors.Is(err, kb.ErrConflict) {
			apierr.Write(w, http.StatusConflict, err)
			return
		} else if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		out := map[string]any{"id": id}
		if len(ignored) > 0 {
			out["ignored"] = ignored
		}
		if undo = kb.FilterTreeUndo(undo, hidden); undo != nil { // what puts the parent or milestones back (the app's Undo)
			out["undo"] = undo
		}
		if r.PathValue("kind") == kb.KindProject && (u.Parent != nil || u.Milestones != nil || u.Milestone != nil) {
			if t, ok := e.ProjectTreeOf(id); ok {
				out["tree"] = kb.FilterProjectTree(t, hidden)
			}
		}
		apierr.WriteJSON(w, out)
	})
	// A topic's organizing batch: the user's yes, no or undo. Not an extension's (kb_rpc.go); kb.update without an
	// extension takes the same answers.
	s.route("PUT /api/v1/kb/topics/{id}/organizing", func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		if e == nil {
			return
		}
		var u struct {
			Action string `json:"action"` // confirm | reject | undo
			Batch  string `json:"batch"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&u); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		var res kb.TopicOrganizeResult
		var err error
		now := time.Now().UTC()
		switch {
		case u.Action == kb.TopicBatchConfirm:
			res, err = e.ConfirmTopicBatch(r.PathValue("id"), kb.TopicBatchID(u.Batch), now)
		case u.Action == kb.TopicBatchReject:
			res, err = e.RejectTopicBatch(r.PathValue("id"), kb.TopicBatchID(u.Batch), now)
		case u.Action == kb.TopicBatchUndo:
			res, err = e.UndoTopicBatch(r.PathValue("id"), kb.TopicBatchID(u.Batch), kb.UserWriter, now)
		default:
			apierr.Write(w, http.StatusBadRequest, errors.New("action is confirm, reject or undo"))
			return
		}
		if errors.Is(err, kb.ErrNotFound) {
			apierr.Write(w, http.StatusNotFound, err)
			return
		} else if errors.Is(err, kb.ErrInvalidOrganize) {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		} else if errors.Is(err, kb.ErrConflict) { // a topic of the batch waits for a stopped write to be settled
			apierr.Write(w, http.StatusConflict, err)
			return
		} else if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, res)
	})
	// Every organizing batch kept, newest first: the user's list, those no topic names any more included.
	s.route("GET /api/v1/kb-organizing", func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		if e == nil {
			return
		}
		batches, err := e.AllTopicBatches()
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"batches": batches})
	})
	// Controlled, idempotent periodic summary document write (kb.put_doc HTTP entry).
	s.route("PUT /api/v1/kb/docs/{id}/content", func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		if e == nil {
			return
		}
		isFull := s.full(r)
		extID := ""
		if !isFull {
			if r.Header.Get(assistantwire.RoleHeader) != roleExtension {
				apierr.Write(w, http.StatusForbidden, errors.New("forbidden"))
				return
			}
			extID = strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader))
			if extID == "" {
				apierr.Write(w, http.StatusForbidden, errors.New("extension identity required"))
				return
			}
		}
		var body kbwire.DocWrite
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&body); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		pathID := r.PathValue("id")
		if body.ID != "" && string(body.ID) != pathID {
			apierr.Write(w, http.StatusBadRequest, errors.New("body id does not match path id"))
			return
		}
		body.ID = kbwire.DocID(pathID)
		var res kbwire.DocWriteResult
		var err error
		if isFull {
			res, err = e.PutUserDoc(body, time.Now())
		} else {
			res, err = e.PutExtensionDoc(body, extID, time.Now())
		}
		switch {
		case err == nil:
			apierr.WriteJSON(w, res)
		case errors.Is(err, kb.ErrNotDocWriter):
			apierr.Write(w, http.StatusForbidden, err)
		case errors.Is(err, kb.ErrDocConflict):
			apierr.Write(w, http.StatusConflict, err)
		case errors.Is(err, kb.ErrBadDoc):
			apierr.Write(w, http.StatusBadRequest, err)
		default:
			apierr.Write(w, http.StatusInternalServerError, err)
		}
	})
	// A project's soft delete and its Undo (#4412, docs/assistant/knowledge.md "Deleting a project").
	s.route("DELETE /api/v1/kb/projects/{id}", func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		if e == nil {
			return
		}
		entry, err := e.DeleteProject(r.PathValue("id"), time.Now())
		if errors.Is(err, kb.ErrNotFound) {
			apierr.Write(w, http.StatusNotFound, err)
			return
		} else if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, entry)
	})
	s.route("GET /api/v1/kb-trash", func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		if e == nil {
			return
		}
		apierr.WriteJSON(w, map[string]any{"items": e.Trash()})
	})
	s.route("POST /api/v1/kb-trash/{id}/restore", func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		if e == nil {
			return
		}
		entry, err := e.RestoreProject(r.PathValue("id"))
		switch {
		case errors.Is(err, kb.ErrNotFound):
			apierr.Write(w, http.StatusNotFound, err)
		case errors.Is(err, kb.ErrConflict):
			apierr.Write(w, http.StatusConflict, err)
		case err != nil:
			apierr.Write(w, http.StatusInternalServerError, err)
		default:
			apierr.WriteJSON(w, entry)
		}
	})
	s.route("GET /api/v1/kb-search", func(w http.ResponseWriter, r *http.Request) {
		e := engine(w, r)
		if e == nil {
			return
		}
		// kind: one kind only, as kb_search takes it (#3862 phase 6: recordings for meetings); an older hub ignores it.
		q, kind := r.URL.Query().Get("q"), r.URL.Query().Get("kind")
		if kind != "" && !kinds[kind] {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-kb_routes.unknown_kind"))
			return
		}
		// results=1: entries ranked, a few lines each (the app since 2026-10-31); otherwise the lines as found.
		isExt := r.Header.Get(assistantwire.RoleHeader) == roleExtension || strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader)) != ""
		var searchGrant DocGrant
		var skipPath func(rel string) bool
		if isExt {
			searchGrant = s.host.ExtensionGrant(r.Context(), r.Header.Get(assistantwire.ExtensionHeader))
			skipPath = kb.DocSkipPath(e, func(sensitive bool, category string) bool {
				return kbDocHiddenForGrant(searchGrant, sensitive, category)
			})
		}
		if r.URL.Query().Get("results") == "1" {
			type kbSearchResultsResponse struct {
				Results          []kb.Result `json:"results"`
				MeetingNoMatched bool        `json:"meeting_no_matched,omitempty"`
			}
			filterMeetingNo := func(res []kb.Result) ([]kb.Result, bool) {
				if kind != kb.KindRecording {
					return res, false
				}
				want := strings.TrimSpace(r.URL.Query().Get("meeting_no"))
				if want == "" {
					return res, false
				}
				var matched, unlinked []kb.Result
				for _, item := range res {
					ok, conflict := e.Store.RecordingMeetingNoMatch(item.Entry.ID, want)
					switch {
					case ok:
						matched = append(matched, item)
					case !conflict:
						unlinked = append(unlinked, item)
					}
				}
				if len(matched) > 0 {
					return matched, true
				}
				return unlinked, false
			}
			if r.URL.Query().Get("tiered") == "1" {
				messages := r.URL.Query().Get("messages") != "0"
				res := e.SearchTieredResults(q, kind, messages, 80, skipPath)
				res, matched := filterMeetingNo(res)
				if res == nil {
					res = []kb.Result{}
				}
				apierr.WriteJSON(w, kbSearchResultsResponse{Results: res, MeetingNoMatched: matched})
				return
			}
			var res []kb.Result
			if kind == "" && !isExt {
				res = e.Find(q, 80)
			} else { // ranked over every kind (Find's order does not depend on its limit), then filtered
				res = e.Find(q, math.MaxInt)
				if kind != "" {
					res = slices.DeleteFunc(res, func(x kb.Result) bool { return x.Entry.Kind != kind })
				}
				if isExt {
					res = slices.DeleteFunc(res, func(x kb.Result) bool {
						return kbDocHiddenForGrant(searchGrant, x.Entry.Sensitive, x.Entry.Category) || kbEntityHiddenForGrant(e, searchGrant, x.Entry.Kind, x.Entry.ID)
					})
				}
				res = res[:min(len(res), 80)]
			}
			res, matched := filterMeetingNo(res)
			if res == nil {
				res = []kb.Result{}
			}
			apierr.WriteJSON(w, kbSearchResultsResponse{Results: res, MeetingNoMatched: matched})
			return
		}
		messages := r.URL.Query().Get("messages") != "0"
		var hits []kb.Hit
		if kind == "" {
			hits = e.SearchFiltered(q, messages, 60, skipPath)
		} else {
			hits = e.SearchKindFiltered(q, kind, messages, 60, skipPath)
		}
		if hits == nil {
			hits = []kb.Hit{}
		}
		apierr.WriteJSON(w, map[string]any{"hits": hits})
	})
}

// kbProjectItem is a project row of GET /api/v1/kb/projects: the entry, the parent it shows under (a merged parent
// followed to the project kept; none at the top level) and its milestones.
type kbProjectItem struct {
	kb.Entry
	Parent     string         `json:"parent,omitempty"`
	Milestones []kb.Milestone `json:"milestones,omitempty"`
}

// kbTopicItem is a topic row of GET /api/v1/kb/topics: the entry and the slug of the topic it sits under (none at
// the top level). Always a string: older iOS and Android clients decode the row's `parent` as one.
type kbTopicItem struct {
	kb.Entry
	Parent string `json:"parent,omitempty"`
}

func topicItems(e *kb.Engine, list []kb.Entry, hidden func(string, string) bool) []kbTopicItem {
	parents := e.TopicParentIndex()
	out := make([]kbTopicItem, 0, len(list))
	for _, x := range list {
		out = append(out, kbTopicItem{Entry: x, Parent: kb.VisibleParent(parents[x.ID], kb.KindTopic, hidden)})
	}
	return out
}

func projectItems(e *kb.Engine, list []kb.Entry, hidden func(string, string) bool) []kbProjectItem {
	parents, milestones := e.ProjectTreeIndex()
	out := make([]kbProjectItem, 0, len(list))
	for _, x := range list {
		out = append(out, kbProjectItem{Entry: x, Parent: kb.VisibleParent(parents[x.ID], kb.KindProject, hidden), Milestones: milestones[x.ID]})
	}
	return out
}
