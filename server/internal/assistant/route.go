package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	directionowner "github.com/nwverse/persona/server/internal/assistant/conversation/direction"
	"github.com/nwverse/persona/server/internal/assistant/convpins"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisionrole"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Older managers offered to turn new chats into directions. Their stored offers can still be
// read, accepted or dismissed. An ordinary pin never accepts an offer.
const routeOffersKey = "assistant.route_offers"

// routeTimeout is all one routing may take (the proposal's "about 2 s"); tests change it.
var routeTimeout = 2 * time.Second

const (
	// routeMaxTokens: the answer is one small JSON object.
	routeMaxTokens = 400
	// routeOfferKeep: an offer nobody answered in this long is dropped.
	routeOfferKeep = 7 * 24 * time.Hour
	// leadersMost is the hard limit on resident leaders across Pinned, custom sidebar tag groups, and outside directions.
	leadersMost = convpins.ResidentLimit
)

// routeLeader is a current leader as the model and the rules see it.
type routeLeader struct{ ID, Title, Project string }

// routeOffer is a direction offered for a New chat, waiting for the owner's Start direction or Just a quick chat.
type routeOffer struct {
	MachineID string `json:"machine_id"`
	// Title: the direction's suggested name.
	Title string `json:"title"`
	// Project: the slug of the existing knowledge-base project the sentence names; NewProject: else the name of the
	// project Start direction makes ("" both: none).
	Project    string `json:"project,omitempty"`
	NewProject string `json:"new_project,omitempty"`
	// Closest is the existing leader suggested by the manager that made the offer.
	Closest string    `json:"closest,omitempty"`
	At      time.Time `json:"at"`
}

func (o *routeOffer) current() bool {
	return o != nil && time.Since(o.At) <= routeOfferKeep
}

type routeBook struct {
	mu     sync.Mutex
	loaded bool
	m      map[string]*routeOffer // by conversation id
	// ask is the model call (nil: assistant.route's model); tests set it.
	ask func(ctx context.Context, system, input string, out any) error
}

// askRouteModel asks the model (or the test's stand-in).
func (s *Service) askRouteModel(ctx context.Context, system, input string, out any) error {
	if ask := s.offers.ask; ask != nil {
		return ask(ctx, system, input, out)
	}
	return s.models().PurposeModel("assistant.route").JSONMax(ctx, system, input, routeMaxTokens, out)
}

// routeLeaders lists the conversation-backed directions a new Agent can be assigned to.
func (s *Service) routeLeaders(ctx context.Context) []routeLeader {
	cfg := s.settings(ctx)
	titles, _ := s.titles.Snapshot()
	return convpins.FilterRouteLeaders(cfg.Leaders, cfg.Main, func(id string) (bool, bool, routeLeader) {
		d, _, loaded := s.directions().Snapshot(ctx, id)
		return loaded, d.Outside != nil, routeLeader{ID: id, Title: titles[id].Title(), Project: d.Project}
	})
}

// ---- the offers ----

func (s *Service) routeOffersLocked(ctx context.Context) bool {
	return convpins.OfferBookLoad(ctx, s.store(), routeOffersKey, &s.offers.loaded, &s.offers.m, s.logf)
}

func (s *Service) saveRouteOffersLocked(ctx context.Context) {
	convpins.OfferBookSave(ctx, s.store(), routeOffersKey, s.offers.m, (*routeOffer).current, s.logf)
}

// takeRouteOffer removes conversation id's offer and returns it (nil: none). told: the apps hear it is gone.
func (s *Service) takeRouteOffer(ctx context.Context, id string) (*routeOffer, error) {
	b := &s.offers
	b.mu.Lock()
	if !s.routeOffersLocked(ctx) {
		b.mu.Unlock()
		return nil, errors.New("the direction offers could not be read")
	}
	o := b.m[id]
	if !o.current() {
		b.mu.Unlock()
		return nil, nil
	}
	delete(b.m, id)
	s.saveRouteOffersLocked(ctx)
	b.mu.Unlock()
	s.event(context.WithoutCancel(ctx), map[string]any{"type": "direction_offer", "conversation": id, "offer": nil})
	return o, nil
}

// ---- the owner's taps ----

// makeDirection makes assistant conversation id a leader as the owner chose: filed under project (a slug of an existing
// knowledge-base project), or a new project named newProject, or none; title, when given, names it unless the owner
// named it already. The record says by "user"; leader.changed follows (directionsSync).
func (s *Service) makeDirection(ctx context.Context, id, project, newProject, title string) (*leaderView, error) {
	if err := s.repairDirectionLeaders(ctx); err != nil {
		return nil, err
	}
	cfg := s.settings(ctx)
	if id == cfg.Main {
		return nil, errors.New("the main conversation supervises already: a direction is a side conversation")
	}
	if id == cfg.BackgroundSupervisor {
		return nil, errors.New("the background supervisor is built in: a direction is another side conversation")
	}
	if err := checkNotRouterRole(ctx, s, id, "a direction leader"); err != nil {
		return nil, err
	}
	c, machine, ok := s.leaderCandidateSession(ctx, cfg, id)
	if !ok {
		return nil, fmt.Errorf("%s is not a Persona conversation on any computer of this assistant", id)
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	if project != "" {
		var err error
		if project, err = s.todoProject(ctx, project); err != nil {
			return nil, err
		}
	}
	// The leaders first (the limit is checked again there, against a tap at the same moment): what follows only adds to
	// a direction that exists.
	added := false
	if _, err := s.updateProfile(context.WithoutCancel(ctx), func(v *Settings, write settings.ProfileEdit) error {
		if id == v.Main || id == v.BackgroundSupervisor || isRouterSessionRestricted(ctx, s, id) {
			return convpins.ErrRole
		}
		var err error
		added, err = convpins.Promote(ctx, write, &v.PinnedConversations, &v.Leaders, id, machine, leadersMost, s.sameMachine)
		if err == nil && convpins.DropPlacement(&v.AgentConversations, id) {
			added = true
		}
		return err
	}, profileEditOptions{changed: &added}); err != nil {
		return nil, err
	}
	if added {
		s.settingsChanged(ctx)
	}
	if project == "" && newProject != "" {
		if e, err := s.knowledge.Get(ctx); err == nil && e != nil {
			if slug, err := e.Apply(kb.KindProject, newProject, kb.Update{Name: newProject, Kind: "long"}); err != nil {
				s.logf("direction %s: project %q: %v (filed under none)", short(id), newProject, err)
			} else {
				project = slug
			}
		}
	}
	record, previouslyEndedAt, err := s.directions().Promote(ctx, id, machine, project, title)
	if err != nil {
		return nil, err
	}
	view := leaderView{By: record.By, At: record.At}
	view.ID, view.Project = id, record.Project
	if added {
		convpins.FinishPinPromotion(context.WithoutCancel(ctx), id, short(id), previouslyEndedAt, s.directionTodoOps(), s.directionTreeSoon, s.directionsSoon)
	} else {
		s.directionTreeSoon()
		s.directionsSoon()
	}
	if title = strings.TrimSpace(title); title != "" {
		if by, _ := s.titleOf(id); by != titleByUser {
			s.titleSet(c.MachineID, id, title, titleByAssistant)
		}
	}
	if titles, ok := s.titles.Snapshot(); ok {
		view.Title = titles[id].Title()
	}
	if d := s.directions().Of(id); d != nil {
		pn, pok := s.projectNames(ctx, d.Project)
		view.Name = d.ShownName(view.Title, pn, pok)
	}
	_, _ = s.takeRouteOffer(ctx, id)
	return &view, nil
}

// endDirection takes leader id out of assistant.leaders and hands its open tasks back to main.
func (s *Service) endDirection(ctx context.Context, id string) (bool, error) {
	defer s.moduleRuntime.CommitWrite()() // fence the seat-ending CAS against ownership record commits
	var ended bool
	if _, err := s.updateSettingsSaveChecked(ctx, func(v *Settings) error {
		ended = convpins.End(&v.Leaders, id)
		return nil
	}, profileEditOptions{changed: &ended}); err != nil {
		return false, err
	}
	if ended {
		s.afterDirectionEnd(context.WithoutCancel(ctx), id)
	}
	return ended, nil
}

func (s *Service) afterDirectionEnd(ctx context.Context, id string) {
	s.endDirectionAfter(ctx, id, true)
}
func (s *Service) finishEndedDirection(ctx context.Context, id string) {
	s.finishEndedDirectionWithHandBack(ctx, id, true)
}
func (s *Service) endDirectionAfter(ctx context.Context, id string, handBack bool) {
	s.finishEndedDirectionWithHandBack(ctx, id, handBack)
	s.settingsChanged(ctx)
	s.directionsSoon()
}

func (s *Service) finishEndedDirectionWithHandBack(ctx context.Context, id string, handBack bool) {
	if s.isLeader(ctx, id) {
		return
	}
	cp := s.directions().End(ctx, id)
	s.preserveDirectionTitle(ctx, s.settings(ctx), id, cp)
	if handBack {
		s.handBackDirectionTasks(ctx, id)
	}
}

func (s *Service) preserveDirectionTitle(ctx context.Context, cfg Settings, id string, cp *directionowner.Direction) {
	if cp == nil || cp.Outside != nil {
		return
	}
	titles, _ := s.titles.Snapshot()
	curTitle := titles[id].Title()
	var pnames map[string]string
	var pok bool
	if cp.Project != "" {
		pnames, pok = s.projectNames(ctx, cp.Project)
	}
	convpins.PreserveDirectionTitle(id, curTitle, cp.ShownName(curTitle, pnames, pok), cp.MachineID, cfg.MachineID, cp.Name, cp.NameBy, directionowner.ByUser, titleByAssistant,
		func(cid, fallback string) string { return s.conversationMachine(ctx, cid, fallback) }, s.titleSet)
}

func (s *Service) directionTodoOps() convpins.DirectionTodoOps {
	return convpins.NewDirectionTodoOps(
		s.ensureTodosLoaded, s.isLeader,
		func() []tododir.ClaimCandidate {
			all := s.treeTodos()
			owners := s.directionOwners(all)
			out := make([]tododir.ClaimCandidate, 0, len(all))
			for _, item := range all {
				t := item.Todo
				if isAskTodo(t.ID) || isOutsideDecisionTodo(t.ID) || t.closedForGood() || t.Cancelled() {
					continue
				}
				sup := supervisorOf(t)
				if _, _, ref := parseLeaderRef(sup); ref {
					sup = cmp.Or(owners.taskOwner(t), sup)
				}
				out = append(out, tododir.NewClaimCandidate(t.ID, t.PartOf, t.Origin, t.ConversationID, t.DirectionID, sup, t.CreatedAt, t.UpdatedAt))
			}
			return out
		},
		func(id string) []string {
			var ids []string
			s.todos.mu.RLock()
			for _, t := range s.todos.todos {
				if t != nil && !isAskTodo(t.ID) && !t.closedForGood() && supervisorOf(*t) == "" && t.DirectionID == id {
					ids = append(ids, t.ID)
				}
			}
			s.todos.mu.RUnlock()
			return ids
		},
		func(tid, dir string) bool {
			cur, ok := s.todoNow(tid)
			return ok && !cur.closedForGood() && supervisorOf(cur) == "" && cur.DirectionID == dir
		},
		func(ctx context.Context, tid string, edit db.TodoEdit, check func() error) error {
			_, err := s.editTodoChecked(ctx, tid, edit, false, todoBlockerBindings{}, func(Todo) error { return check() })
			return err
		},
		s.logf,
	).WithSyncWriters(func() { s.todos.writing.Lock(); s.todos.writing.Unlock() }).WithAfterClaim(func(ctx context.Context, dirID string, claimed []string) {
		cfg, lists := s.settings(ctx), machineSessions{}
		convpins.SuperviseClaimedDirectionTasks(ctx, dirID, claimed,
			s.runtimeWithoutSupervisionPolicy(ctx, s.directionMachine(ctx, cfg, dirID), dirID),
			func(tid string) (bool, bool, bool, bool, bool, bool) {
				cur, ok := s.todoNow(tid)
				_, rep := s.reporterOf(ctx, cur.Origin)
				return cur.Supervision != nil, cur.DoneAt != nil, cur.Cancelled(), slices.ContainsFunc(cur.Agents, func(a TodoAgent) bool { return a.active() }), rep, ok
			},
			func(ctx context.Context, tid, dir string) (bool, error) {
				return s.superviseTodoGuarded(ctx, tid, dir, nil, 0, true, "plan")
			},
			func(ctx context.Context, tid string) {
				if updated, ok := s.todoNow(tid); ok && updated.DoneAt == nil {
					s.watchTurn(ctx, updated, s.taskAgentsIn(ctx, updated, lists))
				}
			})
	})
}

func (s *Service) handBackDirectionTasks(ctx context.Context, id string) int {
	cfg := s.settings(ctx)
	return convpins.HandBackDirectionTasks(ctx, id, short(id), cfg.Main, cfg.Leaders,
		func(ctx context.Context, main string) error { return s.transferTarget(ctx, cfg, main) },
		func(ctx context.Context, dir string) []Todo {
			return s.todosWhere(ctx, "*", func(t *Todo) bool {
				return !t.closedForGood() && t.Supervision != nil && t.Supervision.Supervisor == dir
			})
		},
		func(t Todo) string { return t.ID },
		func(ctx context.Context, tid, main, dir string) (bool, error) {
			s.supervise.routingMu.Lock()
			defer s.supervise.routingMu.Unlock()
			cur, ok := s.todoNow(tid)
			if !ok || cur.closedForGood() {
				return false, nil
			}
			_, blockedBy, err := s.transferTaskLocked(ctx, cur, main, dir)
			return blockedBy == "", err
		},
		s.directionTodoOps(),
	)
}

func (s *Service) backfillPromotedDirectionTodos(ctx context.Context) {
	leaders, ok := s.directionLeadIDs(ctx)
	if !ok {
		return
	}
	convpins.BackfillPromotedDirectionTodos(ctx, s.settings(ctx).Main, leaders, short, func(ctx context.Context, id string) (time.Time, time.Time, bool) {
		d, known, loaded := s.directions().Snapshot(ctx, id)
		return d.At, convpins.DerefTime(d.LastEndedAt), loaded && known && d.Outside == nil && d.EndedAt == nil
	}, s.directionTodoOps())
}

// routeRoutes are the owner's taps on a direction (docs/protocol/protocol.md "REST (App → hub)").
func (s *Service) routeRoutes() {
	type offerView struct {
		Conversation string `json:"conversation"`
		routeOffer
	}
	convpins.OfferRoutes(s.handle, func(ctx context.Context) ([]offerView, bool) {
		b := &s.offers
		b.mu.Lock()
		defer b.mu.Unlock()
		if !s.routeOffersLocked(ctx) {
			return nil, false
		}
		return convpins.OfferList(b.m, (*routeOffer).current,
			func(id string, o *routeOffer) offerView { return offerView{id, *o} },
			func(a, b offerView) int { return b.At.Compare(a.At) }), true
	}, func(ctx context.Context, id string) (bool, error) {
		o, err := s.takeRouteOffer(ctx, id)
		return o != nil, err
	})
	convpins.Directions(s.handle, s.makeDirection, s.endDirection, func(ctx context.Context, id string) (string, string, string, bool, error) {
		s.offers.mu.Lock()
		defer s.offers.mu.Unlock()
		if !s.routeOffersLocked(ctx) {
			return "", "", "", false, convpins.ErrUnavailable
		}
		if offer := s.offers.m[id]; offer.current() {
			return offer.Project, offer.NewProject, offer.Title, true, nil
		}
		return "", "", "", false, nil
	})
	convpins.RegisterAll(s.handle, s.managerIdentity(), validSessionID, s.editPin, func(ctx context.Context, id string, listed bool) (receipt assistantwire.ConversationPlacementReceipt, err error) {
		var touched string
		_, err = s.updateProfile(ctx, func(value *Settings, write settings.ProfileEdit) error {
			value.PinnedConversations = value.normalizedPins()
			value.AgentConversations = convpins.NormalizePlacements(value.AgentConversations, value.Main, value.BackgroundSupervisor, validSessionID)
			receipt, touched, err = convpins.ApplyPlacementWithChannel(ctx, write, &value.AgentConversations, &value.PinnedConversations, s.supervisors(ctx).ActiveIDs(ctx), value.Main, value.BackgroundSupervisor, id, listed, false, s.sameMachine, func(id string) (string, string, string, error) {
				return resolveEditableConversation(ctx, s, *value, id, convpins.ErrPlacementRole, convpins.ErrPlacementRole)
			}, func(ref string) bool {
				v, ok := s.pluginChannel(ctx, ref)
				return ok && (v.Kind == channel.KindMention || v.EffectiveDefaultPurpose() == models.PurposeLarkAgent)
			})
			return err
		}, profileEditOptions{changed: &receipt.Changed})
		if err == nil {
			cctx := context.WithoutCancel(ctx)
			convpins.FinishPlacement(receipt.Changed, touched, func() { s.publishSnapshot(cctx, false) }, s.sessionsChanged)
		}
		return receipt, err
	})
	convpins.DirectionHandoffRoute(s.handle, validSessionID, func(ctx context.Context, id string, req assistantwire.DirectionHandoffRequest) (assistantwire.DirectionHandoffResponse, error) {
		if err := s.repairDirectionLeaders(ctx); err != nil {
			return assistantwire.DirectionHandoffResponse{}, err
		}
		return s.directions().Handoffs().Run(ctx, directionHandoffHost{s}, id, req)
	})
}

func resolveEditableConversation(ctx context.Context, s *Service, value Settings, id string, outsideErr, ineligibleErr error) (string, string, string, error) {
	direction, _, loaded := s.directions().Snapshot(ctx, id)
	cfg := s.effective(ctx, value)
	readLogical := func() ([]db.LogicalConversation, error) {
		l, _, err := s.logicalHistory().ReadLogicalIndex(false)
		return l, err
	}
	lookup := func(machine string) (proto.Session, bool) {
		if s.devs == nil {
			return s.session(ctx, machine, id)
		}
		session, ok := s.devs.Session(machine, id)
		host, known := s.fleetMachine(machine)
		return convpins.ClassifyAssistant(session, ok && known, func() bool { return fleetIsAssistant(host, session) })
	}
	inspect := func(machine string, row proto.Session) (string, string, string, bool, bool, bool) {
		_, guest, guestErr := s.guestOf(ctx, machine, id)
		origin, ref, _, _, recorded, originErr := s.conversationOriginOf(ctx, machine, id)
		origin, ref = convpins.EffectiveOrigin(row, origin, ref, recorded)
		space, known := s.logicalHistory().ConversationRowSpace(ctx, row)
		return origin, ref, space, guest, isMeetingRoomCwd(row.Cwd), known && originErr == nil && guestErr == nil
	}
	return convpins.ResolveConversation(id, cfg.MachineID, direction.MachineID, s.managerIdentity(), loaded, direction.Outside != nil, outsideErr, ineligibleErr, s.assistantMachines(ctx, cfg), readLogical, s.sameMachine, lookup, s.canonical, inspect)
}

func (s *Service) editPin(ctx context.Context, command convpins.Command) (receipt assistantwire.ConversationPinReceipt, err error) {
	var promotedMachine string
	var promotedLeader bool
	var committedTags convtags.Records
	_, err = s.updateProfile(ctx, func(value *Settings, write settings.ProfileEdit) error {
		committedTags = nil
		value.PinnedConversations = value.normalizedPins()
		receipt, err = command.ApplyTrackedWithLimit(ctx, write, &value.PinnedConversations, &value.Leaders, value.Main, value.BackgroundSupervisor, leadersMost, s.sameMachine, func(id string) (string, error) {
			if isRouterSessionRestricted(ctx, s, id) {
				return "", convpins.ErrRole
			}
			promotedMachine, _, _, err = resolveEditableConversation(ctx, s, *value, id, convpins.ErrRole, convpins.ErrMissing)
			return promotedMachine, err
		}, &promotedLeader)
		if err != nil {
			return err
		}
		if (receipt.Pinned || command.IsInternal()) && convpins.DropPlacement(&value.AgentConversations, string(receipt.ConversationID)) {
			receipt.Changed = true
		}
		if command.IsPin() {
			if book, stripped, err := convtags.StripGroupsForPin(ctx, write, string(receipt.ConversationID), convtags.Groups(value.ConversationGroups, value.ConversationTagFilters)); err != nil {
				return err
			} else if stripped {
				committedTags, receipt.Changed = book, true
			}
		}
		return nil
	}, profileEditOptions{
		changed: &receipt.Changed,
		onCommitBook: func() {
			if committedTags != nil {
				s.tags.ReplaceCommitted(committedTags)
				return
			}
			s.tags.Unpair()
		},
	})
	if err == nil {
		ctx = context.WithoutCancel(ctx)
		command.FinishPin(receipt, promotedLeader, func(id string) {
			if _, prev, err := s.directions().Promote(ctx, id, promotedMachine, "", ""); err == nil {
				convpins.FinishPinPromotion(ctx, id, short(id), prev, s.directionTodoOps(), s.directionTreeSoon, s.directionsSoon)
			}
		}, func(id string, handBack bool) { s.endDirectionAfter(ctx, id, handBack) },
			func() { s.settingsChanged(ctx) }, func() { s.publishSnapshot(ctx, false) })
	}
	return receipt, err
}

type directionHandoffHost struct{ s *Service }

var _ convpins.HandoffHost = directionHandoffHost{}

func (h directionHandoffHost) Store() platform.Store                       { return h.s.store() }
func (h directionHandoffHost) Logf(f string, args ...any)                  { h.s.logf(f, args...) }
func (h directionHandoffHost) Lang(ctx context.Context) i18n.Lang          { return h.s.lang(ctx) }
func (h directionHandoffHost) Location(ctx context.Context) *time.Location { return h.s.location(ctx) }
func (h directionHandoffHost) ConversationAvailable(ctx context.Context, machine, id string) error {
	return h.s.conversationAvailable(ctx, machine, id)
}

func (h directionHandoffHost) ValidateSource(ctx context.Context, oldID string) (string, string, string, bool, error) {
	s := h.s
	seat, ok := s.activeSupervisor(ctx, oldID)
	d, _, loaded := s.directions().Snapshot(ctx, oldID)
	if err := convpins.CheckHandoffSource(ok && seat.IsDirection(), loaded, d.Outside != nil, d.EndedAt != nil, false, false); err != nil {
		return "", "", "", false, err
	}
	machine := s.directionMachine(ctx, s.settings(ctx), oldID)
	foundMachine, c, found := s.findSession(ctx, oldID, machine)
	if found {
		machine = foundMachine
	}
	busy := c.Status == proto.StatusWorking || (c.Compaction != nil && c.Compaction.State == proto.CompactionRunning)
	if err := convpins.CheckHandoffSource(true, true, false, false, found, busy); err != nil {
		return "", "", "", false, err
	}
	name := d.Name
	if n := s.leaderNames(ctx, []string{oldID})[oldID]; n != "" && n != oldID {
		name = n
	}
	return machine, name, d.Project, found || s.historyKnown(ctx, machine, oldID), nil
}

func (h directionHandoffHost) ReadContext(ctx context.Context, machine, oldID string) (string, []prompts.HandoffTurn, error) {
	s := h.s
	read, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	params := map[string]any{"session_id": oldID}
	if s.settings(ctx).MainHandoffSkipsBackground {
		params["skip_background"] = true // a node from before it ignores the flag and hands over every round
	}
	var raw mainHandoff
	err := s.call(read, machine, DeviceAssistantHandoff, params, &raw)
	raw = boundLogicalHandoff(raw, true)
	return raw.Summary, convpins.HandoffTurns(len(raw.Recent), func(i int) (string, string) { return raw.Recent[i].Role, raw.Recent[i].Text }), err
}

func (h directionHandoffHost) ValidateTarget(ctx context.Context, oldID, targetID string) (string, string, string, error) {
	s, cfg := h.s, h.s.settings(ctx)
	seat, ok := s.activeSupervisor(ctx, targetID)
	if err := convpins.CheckHandoffTargetID(oldID, targetID, cfg.Main, cfg.BackgroundSupervisor, ok && (seat.IsDirection() || seat.IsSpace())); err != nil {
		return "", "", "", err
	}
	c, machine, ok := s.leaderCandidateSession(ctx, cfg, targetID)
	if !ok || s.runtimeWithoutSupervisionPolicy(ctx, machine, targetID) {
		return "", "", "", convpins.ErrHandoffConflict
	}
	return c.SessionID, machine, c.Agent, nil
}

func (h directionHandoffHost) StartReplacement(ctx context.Context, machine, text, launcher, model, effort, runtime, channel string) (string, string, string, error) {
	sess, err := h.s.startConversationOn(context.WithValue(ctx, supervisionStartup{}, supervisionrole.RoleLeader()), StartParams{
		MachineID: machine, Text: text, Launcher: launcher, Model: model, Effort: effort, Runtime: runtime, Channel: channel, Origin: OriginUser,
	}, false)
	if err != nil {
		return "", "", "", err
	}
	if !validSessionID(sess.SessionID) || h.s.runtimeWithoutSupervisionPolicy(ctx, sess.MachineID, sess.SessionID) {
		return "", "", "", convpins.ErrHandoffConflict
	}
	return sess.SessionID, sess.MachineID, sess.Agent, nil
}

func (h directionHandoffHost) CommitSwap(ctx context.Context, oldID, oldMachine, newID, newMachine string, now time.Time, archiveOld bool, swap convpins.Swap) (string, string, bool, error) {
	s := h.s
	var dirName, project string
	var filed archive.Edit // none while the old conversation is kept
	_, err := s.updateProfile(context.WithoutCancel(ctx), func(v *Settings, write settings.ProfileEdit) error {
		if err := swap.Guard(write); err != nil {
			return err
		}
		if oldID == v.Main || oldID == v.BackgroundSupervisor || newID == v.Main || newID == v.BackgroundSupervisor {
			return convpins.ErrRole
		}
		if err := convpins.CheckLeaders(ctx, write, []string{newID}, s.sameMachine, func(string) string { return newMachine }); err != nil {
			return err
		}
		if !archiveOld {
			return nil
		}
		convpins.DropPin(&v.PinnedConversations, oldID)
		var err error
		filed, err = s.archive().StageEntry(ctx, write, archive.NewEntry(oldMachine, oldID, now, titleByUser))
		return err
	}, profileEditOptions{
		leaders: func(leaders *[]string, _ settings.ProfileEdit) error { return convpins.Replace(leaders, oldID, newID) },
		save: func(ctx context.Context, w settings.ProfileEdit, profile storedSettings) error {
			titles, _ := s.titles.Snapshot()
			var err error
			dirName, project, err = s.directions().Replace(ctx, w, profile, oldID, oldMachine, titles[oldID].Title(), newID, newMachine, now, filed, swap)
			return err
		},
	})
	if err != nil {
		return "", "", false, err
	}
	if err := s.models().MigrateDirectionPin(ctx, oldID, newID); err != nil {
		s.logf("direction handoff %s -> %s: migrate model pin: %v", short(oldID), short(newID), err)
	}
	if archiveOld {
		s.archive().Replaced(ctx, oldMachine, oldID)
	}
	return dirName, project, archiveOld, nil
}

func (h directionHandoffHost) TransferSupervision(ctx context.Context, oldID, newID, newMachine string, at time.Time) (int, error) {
	s := h.s
	toTask := func(t Todo) convpins.HandoffTransferTask {
		return convpins.NewHandoffTransferTask(t.ID, t.Origin, t.DirectionID, t.ConversationID, supervisorOf(t), t.Supervision != nil, s.agentSupervised(t))
	}
	return convpins.RunHandoffTransfer(ctx, oldID, short(oldID), newID, short(newID), newMachine, at, convpins.NewHandoffTransferOps(
		s.ensureTodosLoaded,
		func() []convpins.HandoffTransferTask {
			var out []convpins.HandoffTransferTask
			s.todos.mu.RLock()
			for _, t := range s.todos.todos {
				sup := supervisorOf(*t)
				if !isAskTodo(t.ID) && !t.closedForGood() && !t.Cancelled() &&
					(sup == oldID || (t.Origin == oldID && sup == "") || ((t.DirectionID == oldID || t.ConversationID == oldID) && (sup == "" || s.agentSupervised(*t)))) {
					out = append(out, toTask(copyTodoLocked(t)))
				}
			}
			s.todos.mu.RUnlock()
			return out
		},
		s.supervise.routingMu.Lock, s.supervise.routingMu.Unlock,
		func(id string) (convpins.HandoffTransferTask, bool) {
			cur, ok := s.todoNow(id)
			if !ok || cur.closedForGood() || cur.Cancelled() {
				return convpins.HandoffTransferTask{}, false
			}
			return toTask(cur), true
		},
		func(ctx context.Context, taskID, oldID, newID string) (bool, string, error) {
			var cur Todo
			wasPending := false
			v, changed, err := s.updateSupervisionGuarded(ctx, taskID, func(live Todo) bool {
				cur = live
				return !live.closedForGood() && !live.Cancelled()
			}, func(v *Supervision) bool {
				if v.Supervisor != oldID && !(v.Supervisor == "" && cur.Origin == oldID) {
					return false
				}
				v.assignSupervisor(newID)
				wasPending = v.state(cur) == reviewPending
				return true
			}, db.TodoSupervisionGuard{DirectionID: &newID})
			if err != nil || !changed || !wasPending {
				return changed, "", err
			}
			return true, reviewKey(&v), nil
		},
		func(ctx context.Context, taskID, newID string, setOrigin, setDirection, setConversation bool) error {
			var edit db.TodoEdit
			if setOrigin {
				edit.Origin = &newID
			}
			if setDirection {
				edit.DirectionID = &newID
			}
			if setConversation {
				edit.ConversationID = &newID
			}
			if _, err := s.editTodo(ctx, taskID, edit); err != nil {
				return err
			}
			if setOrigin {
				s.todos.mu.Lock()
				if m := s.todos.todos[taskID]; m != nil {
					m.Origin = newID
				}
				s.todos.unlockMutated(taskID)
				s.todosChanged(ctx)
			}
			return nil
		},
		func(ctx context.Context, newID, taskID string, cardAt time.Time) error {
			_, err := s.appendFeedAt(ctx, newID, feedTask, taskID, taskCardBody{Wake: wakeActive, Reason: "handover"}, cardAt)
			return err
		},
		s.tasks.replyWaits.Retarget, s.retargetDirectionSignalsLocked,
		func(taskID, newID, key string) {
			s.signalHandedOverReview(taskID, newID, key, "方向对话已交接，这个任务转给你验收") // i18n-ignore: the supervision message is the assistant's prompt
		},
		s.handOverScheduledTasks, s.logf,
	))
}

func (h directionHandoffHost) FinishHandoff(ctx context.Context, _, _ string) {
	h.s.settingsChanged(ctx)
	h.s.directionsSoon()
	h.s.directionTreeSoon()
	h.s.publish(ctx)
}
