package assistant

import (
	"context"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// nextActorExternal is the evidence.next_actor of a wait on a third party, a system or a date: no owner action.
const nextActorExternal = "external"

// ParkEvidence records the supervisor's source-backed account of an external wait. It is not a provider receipt
// fetched by the hub: the supervisor must inspect the linked source before recording it. nil means a legacy park
// without recorded evidence, not a verified contact. RecordedBy is set by task_review, never trusted from its input.
type ParkEvidence struct {
	Kind   string     `json:"kind"`
	Watch  *parkWatch `json:"watch,omitempty"`
	Target string     `json:"target"`
	URL    string     `json:"url,omitempty"`
	Wake   string     `json:"wake"`
	// NextActor is required on admission. Old reviews can have typed evidence without it.
	NextActor string `json:"next_actor,omitempty"`
	// WatchFallback records a timed recheck whose command watch required approval.
	WatchFallback assistantwire.WatchFallbackReason `json:"watch_fallback,omitempty"`
	// InteractionID names an existing pending owner request.
	InteractionID string                        `json:"interaction_id,omitempty"`
	Deploy        *parkDeployment               `json:"deploy_contains,omitempty"`
	PREvent       string                        `json:"pr_event,omitempty"`
	Contact       *ParkContact                  `json:"contact,omitempty"`
	Ready         bool                          `json:"ready,omitempty"`
	RecordedBy    string                        `json:"recorded_by,omitempty"`
	Reply         *connectorwire.LarkReplyWatch `json:"reply,omitempty"`
	WakeOn        *schedule.TaskWakeOn          `json:"wake_on,omitempty"`
	// SupervisorInitiated marks an explicit supervisor park (#33522); automatic parks keep the strict #15578 rule. Transient.
	SupervisorInitiated bool `json:"-"`
}

func (e *ParkEvidence) isScheduledRecheck() bool {
	return e != nil && e.WatchFallback == assistantwire.WatchFallbackApprovalRequired
}

// ParkContact names an already sent request, not a draft, a proposed reminder or a send whose outcome is unknown.
type ParkContact struct {
	Channel string    `json:"channel"`
	URL     string    `json:"url"`
	Sender  string    `json:"sender"`
	SentAt  time.Time `json:"sent_at"`
	Request string    `json:"request"`
	Status  string    `json:"status"`
}

func (e *ParkEvidence) clone() *ParkEvidence {
	if e == nil {
		return nil
	}
	out := *e
	if e.Watch != nil {
		w := *e.Watch
		w.MatchAny = slices.Clone(w.MatchAny)
		out.Watch = &w
	}
	out.WakeOn = e.WakeOn.Clone()
	if e.Contact != nil {
		c := *e.Contact
		out.Contact = &c
	}
	if e.Deploy != nil {
		d := *e.Deploy
		out.Deploy = &d
	}
	if e.Reply != nil {
		w := *e.Reply
		out.Reply = &w
	}
	return &out
}

// readParkEvidence checks structure and sent-outcome consistency, without network reads or any state changes.
func readParkEvidence(input *ParkEvidence, waitingOn, until string, now time.Time, deployAdmission parkDeploymentAdmission) (*ParkEvidence, []string) {
	if input == nil {
		return nil, []string{"evidence (person_reply, merge_review, external_event or date, with its source and wake condition)"}
	}
	e := input.clone()
	e.Kind, e.Target, e.URL, e.Wake = strings.TrimSpace(e.Kind), strings.TrimSpace(e.Target), strings.TrimSpace(e.URL), strings.TrimSpace(e.Wake)
	e.InteractionID = strings.TrimSpace(e.InteractionID)
	e.NextActor = strings.TrimSpace(e.NextActor)
	e.RecordedBy, e.WatchFallback = "", ""
	if e.Kind == "external_event" && e.InteractionID != "" && len(e.InteractionID) <= 200 && e.URL == "" &&
		(e.NextActor == "" || e.NextActor == "owner") && e.PREvent == "" && e.Deploy == nil &&
		e.Watch == nil && e.WakeOn == nil && e.Reply == nil && e.Contact == nil && !e.Ready &&
		waitingOn == parkExternalEvent {
		e.NextActor = "owner"
		return e, nil
	}
	var missing []string
	text := func(name, value string, limit int) {
		if value == "" || utf8.RuneCountInString(value) > limit {
			missing = append(missing, name+" (nonblank, at most "+strconv.Itoa(limit)+" characters)")
		}
	}
	text("evidence.target (the named person/reviewer or external object)", e.Target, 200)
	text("evidence.wake (the observable change that ends this wait)", e.Wake, 600)
	switch e.NextActor {
	case nextActorExternal:
	case nextActorInternal:
		// Only a date wait can be the supervisor's own postponement. Admission turns it into an explicit owner
		// consent card (park_delay_consent.go); it is not treated as an external dependency.
		if e.Kind != "date" {
			missing = append(missing, "evidence.next_actor: internal applies only to a date wait; use external for a third party, a system or an observable event")
		}
	case "owner":
		missing = append(missing, "evidence.next_actor: only the owner can take the next step: use needs_user with why_owner, reason, recommend, options and cost_of_waiting")
	default:
		missing = append(missing, "evidence.next_actor (external for a third party, a system or a date that needs no owner action; use needs_user for owner action)")
	}
	if e.Watch != nil && e.Kind != "watch" {
		missing = append(missing, "evidence.watch applies only to watch")
	}
	want := ""
	switch e.Kind {
	case "person_reply", "merge_review":
		want = parkSomeoneElse
		if c := e.Contact; c == nil {
			missing = append(missing, "evidence.contact (the request already sent: channel, url, sender, sent_at, request and status sent)")
		} else {
			c.Channel, c.URL, c.Sender = strings.TrimSpace(c.Channel), strings.TrimSpace(c.URL), strings.TrimSpace(c.Sender)
			c.Request, c.Status = strings.TrimSpace(c.Request), strings.TrimSpace(c.Status)
			text("evidence.contact.channel", c.Channel, 100)
			text("evidence.contact.sender", c.Sender, 200)
			text("evidence.contact.request", c.Request, 600)
			if !parkwatch.ContactURL(c.URL) {
				missing = append(missing, "evidence.contact.url (an http(s) or larkx sent-message/receipt link, not a channel homepage)")
			}
			if c.Status != "sent" {
				missing = append(missing, "evidence.contact.status (must be sent, not draft, failed or unknown)")
			}
			if c.SentAt.IsZero() || c.SentAt.After(now) {
				missing = append(missing, "evidence.contact.sent_at (the actual sent time, not in the future)")
			}
			c.SentAt = c.SentAt.UTC()
		}
		if e.Kind == "merge_review" {
			if !e.Ready {
				missing = append(missing, "evidence.ready (the PR/MR is ready for the named reviewer)")
			}
			if !parkwatch.ReviewURL(e.URL) {
				missing = append(missing, "evidence.url (the ready PR/MR link)")
			}
		} else if e.URL != "" || e.Ready {
			missing = append(missing, "evidence.url and ready apply to merge_review or an external-event object, not person_reply")
		}
	case "external_event":
		want = parkExternalEvent
		if e.Deploy == nil && !parkwatch.SourceURL(e.URL) {
			missing = append(missing, "evidence.url (the observable external object)")
		}
	case "watch":
		want = parkExternalEvent
		if err := readParkWatch(e.Watch); err != nil {
			missing = append(missing, err.Error())
		}
		if e.URL != "" || e.PREvent != "" || e.Deploy != nil || e.Reply != nil || e.WakeOn != nil || e.InteractionID != "" {
			missing = append(missing, "watch must be the sole external binding")
		}
	case "date":
		want = parkDate
		if _, err := time.Parse(time.RFC3339, strings.TrimSpace(until)); err != nil {
			missing = append(missing, "until (date waits require an explicit RFC 3339 date, not a duration or default)")
		}
	default:
		missing = append(missing, "evidence.kind (person_reply, merge_review, external_event or date; owner/internal work cannot be parked)")
	}
	if want != "" && waitingOn != want {
		missing = append(missing, "waiting_on must be "+want+" for evidence.kind "+e.Kind)
	}
	if e.Kind != "person_reply" && e.Kind != "merge_review" && (e.Contact != nil || e.Ready) {
		missing = append(missing, "evidence.contact and ready apply to person_reply/merge_review only")
	}
	if e.InteractionID != "" && e.Kind != "external_event" {
		missing = append(missing, "evidence.interaction_id (an existing pending owner request on an external_event only)")
	}
	if e.Reply != nil && (e.Kind != "person_reply" || !parkReplyBinding(e)) {
		missing = append(missing, "evidence.reply (person_reply only: larkcli source, brand, app_id, account_open_id, person_open_id, chat_id, thread_id and request_message_id matching the sent topic link)")
	}
	if e.WakeOn != nil {
		if e.Kind != "person_reply" && e.Kind != "merge_review" {
			missing = append(missing, "evidence.wake_on applies to person_reply or merge_review (waiting_on someone_else) only")
		} else if e.Reply != nil {
			missing = append(missing, "evidence.wake_on and evidence.reply are mutually exclusive")
		} else if w, err := schedule.NormalizeWakeOn(e.WakeOn); err != nil {
			missing = append(missing, err.Error())
		} else {
			e.WakeOn = w
		}
	}
	if e.PREvent != "" && (!(e.Kind == parkExternalEvent && externalPREvent(e.PREvent) ||
		e.Kind == "merge_review" && (e.PREvent == prEventMerged || e.PREvent == prEventTerminalOrReview && schedule.BareMergeRequestURL(e.URL))) ||
		githubParkPRURL(e.URL) == "" && !schedule.BareMergeRequestURL(e.URL) && (!repository.OtherReviewLink(e.URL) || e.PREvent == prEventTerminalOrReview)) {
		missing = append(missing, "evidence.pr_event (PR/MR URL: merged or terminal states; terminal_or_review requires GitHub, otherwise use watch)")
	}
	if d := e.Deploy; d != nil {
		d.Commit = strings.ToLower(strings.TrimSpace(d.Commit))
		if !deployAdmission.Allows(*d) || e.Kind != parkExternalEvent || e.URL != "" || e.PREvent != "" || e.InteractionID != "" {
			missing = append(missing, deployAdmission.Requirement(*d))
		}
	}
	return e, missing
}

// verifyParkInteraction binds a park only to a live request of its own worker. Releasing the worker does not resolve
// its request; dismissing the link or a failed start does make it ineligible. Projection checks liveness again on every read.
func (s *Service) verifyParkInteraction(ctx context.Context, t Todo, self string, e *ParkEvidence) error {
	if e == nil || e.InteractionID == "" {
		return nil
	}
	ix, ok := s.pendingIx(e.InteractionID)
	if !ok || e.NextActor == "owner" && (ix.Delegating || s.directoryHiddenSession(ix.MachineID, ix.SessionID) ||
		ix.TodoID != "" && string(ix.TodoID) != t.ID) {
		return fmt.Errorf("evidence.interaction_id %q is not a pending owner request", e.InteractionID)
	}
	for _, a := range t.Agents {
		if a.DismissedAt == nil && a.StartError == "" && a.MachineID == ix.MachineID && a.SessionID == ix.SessionID {
			return nil
		}
	}
	if e.NextActor == "owner" && ix.SessionID == self && (self == supervisorOf(t) || self == s.settings(ctx).Main) {
		return nil
	}
	return fmt.Errorf("evidence.interaction_id %q is not a pending owner request for task %s", e.InteractionID, t.ID)
}

type parkTarget struct {
	segments []string
	queryID  string
	lists    machineSessions
}

// resolveParkTarget reads tab sessions outside the supervision write lock. Admission checks the current todo
// against those lists inside the write boundary.
func (s *Service) resolveParkTarget(ctx context.Context, t Todo, e *ParkEvidence) (parkTarget, error) {
	if e == nil || e.Kind != "external_event" {
		return parkTarget{}, nil
	}
	u, err := url.Parse(e.URL)
	if err != nil {
		return parkTarget{}, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return parkTarget{}, nil
	}
	path := u.EscapedPath()
	if strings.Contains(u.RawPath, `\`) {
		// Browsers treat literal backslashes in HTTP paths as separators and keep escaped ones in their segment.
		path = strings.ReplaceAll(u.RawPath, `\`, "/")
	}
	target := parkTarget{segments: schedule.ParkPathSegments(path), queryID: u.Query().Get("id")}
	refs := parkSessionRefs(t)
	for i, segment := range target.segments {
		if segment != "t" || i+3 >= len(target.segments) {
			continue
		}
		machine := target.segments[i+1]
		if !slices.ContainsFunc(refs, func(ref SessionRef) bool { return ref.MachineID == machine }) {
			continue
		}
		if target.lists == nil {
			target.lists = make(machineSessions)
		}
		if _, ok := target.lists[machine]; !ok {
			list, err := s.sessions(ctx, machine)
			target.lists[machine] = machineList{list: list, err: err}
		}
	}
	return target, nil
}
func parkSessionRefs(t Todo) []SessionRef {
	refs := make([]SessionRef, 0, len(t.Agents))
	for _, a := range t.Agents {
		refs = append(refs, SessionRef{MachineID: a.MachineID, SessionID: a.SessionID})
	}
	if r := t.Responsible; r != nil && r.Kind == db.ResponsibleSession && r.SessionID != "" {
		refs = append(refs, SessionRef{MachineID: r.MachineID, SessionID: r.SessionID})
	}
	return refs
}
func verifyParkTarget(t Todo, target parkTarget) error {
	if len(target.segments) == 0 {
		return nil
	}
	refs := parkSessionRefs(t)
	var supervisor string
	if t.Supervision != nil {
		supervisor = t.Supervision.Supervisor
	}
	for i, segment := range target.segments {
		// The hub may be served below a base path, and the web router ignores extra trailing segments.
		p := target.segments[i:]
		switch segment {
		case "todos":
			if t.ID != "" && (len(p) > 1 && p[1] == t.ID || len(p) == 1 && target.queryID == t.ID) {
				return fmt.Errorf("parked is refused: evidence.url points to task %s's own page, not an observable external event; owner/internal waits cannot be parked. %s", t.ID, parkElse)
			}
		case "persona", "j":
			if len(p) < 2 || p[1] == "new" && len(p) == 2 {
				continue
			}
			id := p[1]
			if id == t.Origin || id == supervisor || slices.ContainsFunc(refs, func(ref SessionRef) bool { return ref.SessionID == id }) {
				return fmt.Errorf("parked is refused: evidence.url points to a Persona conversation linked to task %s. %s", t.ID, parkElse)
			}
		case "s":
			if len(p) >= 3 && slices.Contains(refs, SessionRef{MachineID: p[1], SessionID: p[2]}) {
				return parkAgentTargetError(t.ID)
			}
		case "t":
			if len(p) >= 4 {
				if err := verifyParkTab(t.ID, refs, p, target.lists); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
func verifyParkTab(todoID string, refs []SessionRef, path []string, lists machineSessions) error {
	machine, space, slot := path[1], path[2], path[3]
	if !slices.ContainsFunc(refs, func(ref SessionRef) bool { return ref.MachineID == machine }) {
		return nil
	}
	list, loaded := lists[machine]
	var id string
	if len(path) >= 5 {
		id = path[4]
		if slices.Contains(refs, SessionRef{MachineID: machine, SessionID: id}) {
			return parkAgentTargetError(todoID)
		}
	}
	if !loaded || list.err != nil {
		return fmt.Errorf("parked is refused: evidence.url's Agent tab could not be verified for task %s. %s", todoID, parkElse)
	}
	// resolveTab opens a known non-assistant session ID even if the tab IDs changed.
	asked := id != "" && slices.ContainsFunc(list.list, func(c proto.Session) bool { return !c.Assistant && c.SessionID == id })
	for _, ref := range refs {
		if ref.MachineID != machine {
			continue
		}
		c, ok := findListedSession(list.list, ref.SessionID)
		if ok && !c.Assistant && (asked && c.SessionID == id || !asked && c.SpaceID == space && c.SlotID == slot) {
			return parkAgentTargetError(todoID)
		}
	}
	return nil
}
func parkAgentTargetError(todoID string) error {
	return parkwatch.TargetSelfError(todoID, parkElse)
}
