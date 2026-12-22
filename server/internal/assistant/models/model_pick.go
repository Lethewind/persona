package models

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A model picked for one of the assistant's conversations (#5033, docs/assistant/model-config.md "A conversation's own
// model"): the user switches a conversation to another launcher, model or reasoning effort in the chat's model panel,
// and its next messages run on that until they switch again or go back to the default. The pick lives with the
// conversation on the hub side (settings assistant.model_picks), so every device sees the same one (model_pick on the
// conversation) and a message carries none of it. With no pick, the main conversation and a scheduled task's follow
// Model configuration › Main chat and the others keep what they run, as before (sendModel). A launcher or model picked
// with a message (an older app) still wins for that message.
//
// Unlike the default, a pick is never replaced behind the user's back: a message to a conversation whose picked
// launcher is gone from the computer, out of its provider's device scope or unable to run the assistant is refused with
// why (modelPickRefusal), and the user picks again.

const (
	ModelPicksKey = db.ModelPicksKey
	// MaxModelPicks bounds the book (conversations come and go): the oldest picks go first.
	MaxModelPicks = 512
)

// ModelPick is a conversation's pick as kept.
type ModelPick struct {
	MachineID string    `json:"machine_id"`
	Launcher  string    `json:"launcher"`
	Model     string    `json:"model,omitempty"`
	Effort    string    `json:"effort,omitempty"`
	At        time.Time `json:"at"`
	// Source is how the conversation came to have this pick; "" for picks saved before sources were recorded.
	Source assistantwire.ModelPickSource `json:"source,omitempty"`
	// Runtime and Channel are what the pick was asked for in (docs/assistant/execution-spec.md), when it was: the
	// launcher is the alias that runs them.
	Runtime string `json:"runtime,omitempty"`
	// Channel: see Runtime.
	Channel string `json:"channel,omitempty"`
}

// ProtoPick is the pick as the apps get it.
func (p ModelPick) ProtoPick() *proto.ModelPick {
	return &proto.ModelPick{Launcher: p.Launcher, Model: p.Model, Effort: p.Effort, Runtime: p.Runtime, Channel: p.Channel}
}

// ModelPickBook is the book in memory. m is replaced, never changed in place, so a reader keeps the one it took; mu
// guards m and loaded, write makes changes one at a time and is held over the database write, which readers (every
// snapshot, every message) never wait on.
type ModelPickBook struct {
	mu     sync.Mutex
	Write  sync.Mutex `json:"-"`
	loaded bool
	m      map[string]ModelPick // by session id
}

// pickEfforts are the reasoning efforts a pick may carry: "auto" (the model's own default), Claude Code's levels and
// Codex's (node/codex_effort.go). Whether the model takes one is the node's to say when it runs.
var pickEfforts = append([]string{"auto", "none", "minimal", "ultra"}, proto.EffortLevels...)

// modelPicksLocked reads the book once; b.mu is held. A failed read leaves it unloaded (nothing is saved over it).
func (c *Component) modelPicksLocked(ctx context.Context) bool {
	b := &c.modelPicks
	if b.loaded {
		return true
	}
	m := map[string]ModelPick{}
	if st := c.host.Store(); st != nil {
		if _, err := st.Setting(ctx, ModelPicksKey, &m); err != nil {
			c.host.Logf("load conversation model picks: %v", err)
			return false
		}
	}
	if m == nil {
		m = map[string]ModelPick{}
	}
	b.m, b.loaded = m, true
	return true
}

// ModelPicksSet is every pick by session id; false while the book could not be read.
func (s *Component) ModelPicksSet() (map[string]ModelPick, bool) {
	b := &s.modelPicks
	b.mu.Lock()
	if !s.modelPicksLocked(context.Background()) {
		b.mu.Unlock()
		return nil, false
	}
	out := maps.Clone(b.m)
	b.mu.Unlock()
	if s.host.StoreInstalled() {
		rows, _, err := s.host.LogicalIndex()
		if err != nil {
			return out, false
		}
		for _, c := range rows {
			if c.Deleted {
				continue
			}
			if a, ok := c.Active(); ok && a.Ordinal > 1 {
				route := c.Route(a.ID)
				out[c.SessionID] = ModelPick{MachineID: c.MachineID, Launcher: a.Launcher, Model: a.Model, Effort: a.Effort, Source: assistantwire.ModelPickSourceSwitch, Runtime: route.Runtime, Channel: route.Channel}
			}
		}
	}
	return out, true
}

// ModelPickOf is conversation sid's pick on machine; false when it has none (or one kept for another computer), or when
// the book can't be read (a message then runs as if there were none: a pick that is not known can't be honored or
// refused). Every assistant conversation may have one (#9248; #6911 had limited it to the main conversation so that a
// pick nobody could see never ran a leader or the supervisor): what the apps show as the conversation's model_pick is
// exactly what its next message runs on.
func (c *Component) ModelPickOf(ctx context.Context, machine, sid string) (ModelPick, bool) {
	p, ok, _ := c.ReadModelPick(ctx, machine, sid)
	return p, ok
}

// ReadModelPick distinguishes an absent selection from an unreadable one at delivery boundaries.
// Store read errors (logical conversation lookup or model-picks book load) surface as the localized
// assistant-model_pick.err_unreadable error rather than a raw database error.
func (s *Component) ReadModelPick(ctx context.Context, machine, sid string) (ModelPick, bool, error) {
	if c, err := s.host.LogicalPickConversation(ctx, machine, sid); err != nil {
		s.host.Logf("load conversation model pick (%s/%s): %v", machine, textfmt.Short(sid), err)
		return ModelPick{}, false, i18n.Err("assistant-model_pick.err_unreadable")
	} else if c != nil {
		a, _ := c.Active()
		route := c.Route(a.ID)
		return ModelPick{MachineID: c.MachineID, Launcher: a.Launcher, Model: a.Model, Effort: a.Effort, Source: assistantwire.ModelPickSourceSwitch, Runtime: route.Runtime, Channel: route.Channel}, true, nil
	}
	b := &s.modelPicks
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.modelPicksLocked(ctx) {
		return ModelPick{}, false, i18n.Err("assistant-model_pick.err_unreadable")
	}
	p, ok := b.m[sid]
	return p, ok && p.MachineID == machine, nil
}

type ChatSendModel func(context.Context, string, string, map[string]any, i18n.Lang) error

// BotMainModel resolves the main conversation's launcher, model and effort for Lark bot model commands
// (/modellist, /modelchange). Unlike sendModel, a persisted external pick does not require its previously
// selected model to remain in the connection's catalog, so the owner can list currently available models and
// explicitly choose a replacement; external scope, connection usability and agent-kind checks still apply.
// Non-external conversations delegate to sendModel unchanged.
func (c *Component) BotMainModel(ctx context.Context, machine, sid string, lang i18n.Lang, sendModel ChatSendModel) (string, string, string, error) {
	pick, ok, err := c.ReadModelPick(ctx, machine, sid)
	if err != nil {
		return "", "", "", err
	}
	if ok && proto.IsExternalLauncher(pick.Launcher) {
		if !c.host.ExternalScope(ctx, machine, sid) && !c.host.ExternalStartScope(ctx, machine, sid, pick) {
			return "", "", "", i18n.Err("external-adapter.scope_required")
		}
		if err := c.ModelPickRefusal(ctx, machine, pick.Launcher, lang, true); err != nil {
			return "", "", "", err
		}
		if err := c.OtherKindPick(ctx, machine, sid, pick.Launcher); err != nil {
			return "", "", "", err
		}
		return pick.Launcher, pick.Model, pick.Effort, nil
	}
	params := map[string]any{}
	if err := sendModel(ctx, machine, sid, params, lang); err != nil {
		return "", "", "", err
	}
	launcher, _ := params["launcher"].(string)
	current, _ := params["model"].(string)
	effort, _ := params["effort"].(string)
	return launcher, current, effort, nil
}

// SetModelPick keeps p as conversation sid's pick (nil: drops it) and tells the apps. Dropping a pick that isn't there
// is no error.
func (c *Component) SetModelPick(ctx context.Context, sid string, p *ModelPick) error {
	return c.UpdateModelPick(ctx, sid, func(_ ModelPick, had bool) (*ModelPick, bool) {
		if p == nil {
			return nil, had
		}
		return p, true
	})
}

// The two persistence paths share one version per public conversation. Stores
// without durable versions cannot supply evidence for an automatic return.
type pickVersionStore interface {
	ConversationPickVersion(context.Context, string, string) (db.PickVersion, error)
	PutOriginalConversationPick(context.Context, string, string, json.RawMessage, *db.PickVersion) error
}

func (c *Component) PickVersion(ctx context.Context, machine, sid string) (db.PickVersion, error) {
	if st, ok := c.host.Store().(pickVersionStore); ok {
		return st.ConversationPickVersion(ctx, machine, sid)
	}
	return db.PickVersion{}, nil
}

type switchPickKey struct{}

// WithSwitchPick carries the expected revision and the operation that will
// own the next write through the same validation path as an app pick.
func WithSwitchPick(ctx context.Context, v db.PickVersion) context.Context {
	return context.WithValue(ctx, switchPickKey{}, &v)
}

func SwitchPick(ctx context.Context) *db.PickVersion {
	v, _ := ctx.Value(switchPickKey{}).(*db.PickVersion)
	return v
}

func savePicks(ctx context.Context, st platform.Store, sid, machine string, next map[string]ModelPick) error {
	if writer, ok := st.(pickVersionStore); ok {
		book, err := json.Marshal(next)
		if err != nil {
			return err
		}
		return writer.PutOriginalConversationPick(ctx, machine, sid, book, SwitchPick(ctx))
	}
	return st.PutSetting(ctx, ModelPicksKey, next)
}

// UpdateModelPick changes conversation sid's pick to what change makes of it (its pick, and whether it had one): the
// next pick (nil: none) and whether anything changed. A change is saved, then the apps are told.
func (c *Component) UpdateModelPick(ctx context.Context, sid string, change func(p ModelPick, had bool) (*ModelPick, bool)) error {
	if handled, err := c.host.LogicalUpdatePick(ctx, sid, change); handled {
		return err
	}
	st := c.host.Store()
	if st == nil {
		return i18n.Err("assistant-models.err_no_database")
	}
	b := &c.modelPicks
	b.Write.Lock()
	b.mu.Lock()
	if !c.modelPicksLocked(ctx) {
		b.mu.Unlock()
		b.Write.Unlock()
		return i18n.Err("assistant-model_pick.err_unreadable")
	}
	cur := b.m
	b.mu.Unlock()
	old, had := cur[sid]
	p, changed := change(old, had)
	if !changed {
		b.Write.Unlock()
		return nil
	}
	if p != nil && proto.IsExternalLauncher(p.Launcher) {
		resolved, err := c.ResolveExternalPick(ctx, sid, *p)
		if err != nil {
			b.Write.Unlock()
			return RefusePick(http.StatusBadRequest, err)
		}
		p = &resolved
	}
	machine := old.MachineID
	next := maps.Clone(cur)
	if p == nil {
		if !had {
			machine = c.host.ConversationMachine(ctx, sid, "")
		}
		delete(next, sid)
	} else {
		machine = p.MachineID
		next[sid] = *p
		c.evictModelPicks(ctx, next, sid)
	}
	if err := savePicks(ctx, st, sid, machine, next); err != nil {
		b.Write.Unlock()
		return err
	}
	b.mu.Lock()
	b.m = next
	b.mu.Unlock()
	b.Write.Unlock() // before publishing: the snapshot reads the book, and the next change need not wait for it
	if p != nil {
		c.DropFollowMark(ctx, sid) // a model picked again: it no longer follows the defaults
	}
	c.host.Publish(ctx) // the apps get the conversation with its model_pick now
	if r, ok := c.host.(interface{ ModelPickChanged(context.Context, string) }); ok {
		r.ModelPickChanged(ctx, sid)
	}
	return nil
}

// evictModelPicks bounds picks to maxModelPicks: the oldest go, but never the main conversation's, however long it has
// kept it, nor kept's (the one just set).
func (c *Component) evictModelPicks(ctx context.Context, picks map[string]ModelPick, kept string) {
	if len(picks) <= MaxModelPicks {
		return
	}
	main := c.host.Settings(ctx).main
	for len(picks) > MaxModelPicks {
		oldest := ""
		for id, p := range picks {
			if id != main && id != kept && (oldest == "" || p.At.Before(picks[oldest].At)) {
				oldest = id
			}
		}
		if oldest == "" {
			return
		}
		delete(picks, oldest)
	}
}

// ApplyPick puts conversation pick into p, a message's (or warm's) params, as a start with it runs: its launcher, its
// model, its effort unless p has one, checked and fingerprinted. A pick without a model runs what the start ran: Model
// configuration › Main chat's model when the launcher is the one configured there (applyModel, later changes there
// too), else the launcher's own default.
func (c *Component) ApplyPick(ctx context.Context, p map[string]any, pick ModelPick) error {
	return c.ApplyPickFor(ctx, "assistant", p, pick)
}

func (c *Component) ApplyPickFor(ctx context.Context, purpose string, p map[string]any, pick ModelPick) error {
	if proto.IsExternalLauncher(pick.Launcher) {
		scope, ok := ctx.Value(ExternalPickKey{}).(ExternalPickScope)
		if !ok || scope.Pick != pick {
			return i18n.Err("external-adapter.scope_required")
		}
	}
	p["launcher"] = pick.Launcher
	if e, _ := p["effort"].(string); e == "" && pick.Effort != "" {
		p["effort"] = pick.Effort
	}
	if !proto.IsExternalLauncher(pick.Launcher) {
		pick = c.WithExecTurn(ctx, p, pick)
	}
	if pick.Model == "" {
		delete(p, "model")
		return c.ApplyModel(ctx, purpose, p)
	}
	p["model"] = pick.Model
	if _, present := p["machine_id"]; !present && pick.MachineID != "" {
		p["machine_id"] = pick.MachineID
		defer delete(p, "machine_id")
	}
	return c.ApplyPickedModel(ctx, p)
}

// RelayOnPick puts conversation sid's pick into params, a message the hub relays to it (supervision, notices, another
// conversation's): it runs on the pick like one the user types, so the model the apps show is the next one's.
// Ordinary legacy picks keep the previous fallback behavior; an external refusal never reaches the old connection.
func (c *Component) RelayOnPick(ctx context.Context, machine, sid string, params map[string]any, pick ModelPick) error {
	p := maps.Clone(params)
	if err := c.host.SendOnPick(ctx, machine, sid, p, pick, c.host.Lang(ctx)); err != nil {
		if proto.IsExternalLauncher(pick.Launcher) {
			return err
		}
		c.host.Logf("[%s] %s: its pick can't run a relayed message: %v; it keeps what it ran last", machine, textfmt.Short(sid), err)
		return nil
	}
	maps.Copy(params, p)
	return nil
}

// RelayMainModel puts what Main chat runs on into a message the hub relays to an unpicked main conversation
// (relayDefaultModel), so an idle reload woken by a relay keeps the configured model.
func (s *Component) RelayMainModel(ctx context.Context, machine, sid string, params map[string]any) {
	s.relayDefaultModel(ctx, machine, sid, PurposeMain, params)
}

// RelayBackgroundModel puts what the background supervisor runs on (PurposeSupervise) into a message the hub relays to
// it (relayDefaultModel): a change of that purpose's model applies from its next message, as the main chat's does.
func (s *Component) RelayBackgroundModel(ctx context.Context, machine, sid string, params map[string]any) {
	s.relayDefaultModel(ctx, machine, sid, PurposeSupervise, params)
}

// relayDefaultModel puts what purpose runs on (its Default: its binding, its execution pool's candidate or a role
// fallback, resolved once for the checks and the apply) into params, a message the hub relays to conversation sid on
// machine, which has no pick. params are left as they are, and the conversation goes on with what it ran last, when the
// hub has no row for it yet or can't resolve the purpose, and when the default is an external adapter, another kind of
// agent, out of the managed private profile the conversation runs in (defaultLeaves, as for a message the owner types:
// the node would refuse it) or, for the main chat, a runtime adapter's. A runtime adapter's session only takes its own
// launcher's model and effort.
func (s *Component) relayDefaultModel(ctx context.Context, machine, sid, purpose string, params map[string]any) {
	c, known := s.host.Session(ctx, machine, sid)
	if !known {
		return
	}
	def := s.DefaultOf(purpose)
	b, err := def.resolve(ctx)
	if err != nil {
		s.host.Logf("[%s] %s: the relay model of %s: %v; it keeps what it ran last", machine, textfmt.Short(sid), purpose, err)
		return
	}
	target, ok := strings.CutPrefix(b.Provider, "launcher.")
	if !ok || target == "" || proto.IsExternalLauncher(target) {
		return
	}
	if c.SourceKind == proto.SourceRuntime {
		if c.Launcher == "" || c.Launcher != target || (b.Model == "" && b.Effort == "") {
			return
		}
	} else if s.OtherKindPick(ctx, machine, sid, target) != nil || s.defaultLeaves(ctx, machine, c.Launcher, target) ||
		purpose == PurposeMain && s.host.LogicalAdapterPick(ctx, machine, c, target) != nil {
		return // the adapter check reads the machine's launchers: the supervisor follows its model when they can't be read
	}
	p := maps.Clone(params)
	if err := PreservePermissionMode(p, func() error { return def.Apply(ctx, p) }); err != nil {
		s.host.Logf("[%s] %s: the relay model of %s: %v; it keeps what it ran last", machine, textfmt.Short(sid), purpose, err)
		return
	}
	maps.Copy(params, p)
}

// pickEffortSet makes effort the pick's effort of conversation sid on machine, when it has a pick: the apps set it
// through POST …/modes (#2416), and the next message would otherwise put the pick's back. A conversation without a
// pick keeps its modes on the node, so they change nothing here.
func (c *Component) pickEffortSet(ctx context.Context, machine, sid, effort string) {
	if !slices.Contains(pickEfforts, effort) {
		return
	}
	before, ok := c.ModelPickOf(ctx, machine, sid)
	if !ok || before.MachineID != machine {
		return
	}
	// Discovery can reach the node. Do it before serializing pick writes.
	nextModel, nextEffort := c.normalizeAgyVariantOn(ctx, machine, before.Launcher, before.Runtime, before.Model, effort)
	if nextModel == before.Model && nextEffort == before.Effort {
		return
	}
	err := c.UpdateModelPick(ctx, sid, func(p ModelPick, had bool) (*ModelPick, bool) {
		// Logical reads annotate Source, while the segment writer omits it.
		if !had || p.MachineID != machine || p.At != before.At || *p.ProtoPick() != *before.ProtoPick() {
			return nil, false
		}
		p.Model, p.Effort, p.At = nextModel, nextEffort, time.Now().UTC()
		return &p, true
	})
	if err != nil {
		c.host.Logf("[%s] %s: the pick's effort: %v", machine, textfmt.Short(sid), err)
	}
}

// NodeCallDone sees a node call the hub made through this manager's devices (devices.call, params) once it went
// through: an effort set on a conversation with a pick (session.modes) becomes the pick's (pickEffortSet). Anything else
// is left alone, without being decoded.
func (s *Component) NodeCallDone(ctx context.Context, params json.RawMessage) {
	if !bytes.Contains(params, []byte(`"session.modes"`)) {
		return
	}
	var c devicewire.NodeCall
	if json.Unmarshal(params, &c) != nil || c.Method != "session.modes" {
		return
	}
	var m struct {
		SessionID string `json:"session_id"`
		Effort    string `json:"effort"`
	}
	if json.Unmarshal(c.Params, &m) != nil || m.SessionID == "" || m.Effort == "" {
		return
	}
	s.pickEffortSet(ctx, c.MachineID, m.SessionID, m.Effort)
}

// PickError is a refused pick with the status the route answers.
type PickError struct {
	Status int   `json:"-"`
	Err    error `json:"-"`
}

func (e *PickError) Error() string { return e.Err.Error() }
func (e *PickError) Unwrap() error { return e.Err }

func RefusePick(status int, err error) error { return &PickError{Status: status, Err: err} }

// PickModel checks a pick for conversation sid (on machine, "" to find it) and keeps it: the launcher can run the
// assistant there (modelPickRefusal) and runs the conversation's agent kind (otherKindPick), the model is a model id
// the launcher takes, the effort one a pick may carry.
// lang is the app's, for the refusals that are worded here.
func (c *Component) PickModel(ctx context.Context, sid, machine string, in proto.ModelPick, lang i18n.Lang) (ModelPick, error) {
	return c.PickModelWithSource(ctx, sid, machine, in, lang, assistantwire.ModelPickSourceApp)
}

// PickModelWithSource is PickModel recording how the conversation's own model was set.
func (c *Component) PickModelWithSource(ctx context.Context, sid, machine string, in proto.ModelPick, lang i18n.Lang, source assistantwire.ModelPickSource) (ModelPick, error) {
	in.Launcher, in.Model, in.Effort = strings.TrimSpace(in.Launcher), strings.TrimSpace(in.Model), strings.TrimSpace(in.Effort)
	in.Runtime, in.Channel = strings.TrimSpace(in.Runtime), strings.TrimSpace(in.Channel)
	if in.Launcher != "" || in.Runtime != "" || in.Channel != "" {
		var err error
		if in, err = c.ProjectPick(ctx, sid, machine, in); err != nil {
			if StoredPickRefused(err) {
				return ModelPick{}, err
			}
			return ModelPick{}, RefusePick(http.StatusBadRequest, err)
		}
	}
	switch {
	case in.Launcher == "":
		return ModelPick{}, RefusePick(http.StatusBadRequest, i18n.Err("assistant-model_pick.err_launcher_required"))
	case in.Effort != "" && !slices.Contains(pickEfforts, in.Effort):
		return ModelPick{}, RefusePick(http.StatusBadRequest, i18n.Err("assistant-model_pick.err_effort", i18n.Args{"effort": in.Effort}))
	}
	if err := CheckModelID(in.Model); err != nil {
		return ModelPick{}, RefusePick(http.StatusBadRequest, err)
	}
	machine = c.host.ConversationMachine(ctx, sid, machine)
	if _, ok := c.host.Device(ctx, machine); !ok {
		return ModelPick{}, RefusePick(http.StatusNotFound, ErrUnknownMachine)
	}
	// Any assistant conversation may keep a pick (#9248), an Agent or an unknown id may not. The main conversation may
	// not have run yet, so it is told by the settings and its route machine; the others by being an assistant
	// conversation on machine.
	if !c.KeepsPickOn(ctx, sid, machine) {
		return ModelPick{}, RefusePick(http.StatusBadRequest, i18n.Err("assistant-model_pick.err_not_assistant"))
	}
	launcherMachine := c.host.LogicalExecutionMachine(ctx, machine, sid)
	external := proto.IsExternalLauncher(in.Launcher)
	if external {
		pick, err := c.ResolveExternalPick(ctx, sid, ModelPick{MachineID: machine, Launcher: in.Launcher, Model: in.Model})
		if err != nil {
			return ModelPick{}, RefusePick(http.StatusBadRequest, err)
		}
		in.Model = pick.Model
	} else if err := c.ModelPickRefusal(ctx, launcherMachine, in.Launcher, lang, false); err != nil {
		return ModelPick{}, err
	}
	var other *LauncherOtherKind
	if err := c.OtherKindPick(ctx, machine, sid, in.Launcher); err != nil {
		if errors.As(err, &other) {
			return ModelPick{}, other.RpcError(lang) // Claude Code can't resume a Codex thread, nor Codex a Claude transcript
		}
		var refusal *rpc.Error
		if errors.As(err, &refusal) && refusal.Code == assistantwire.CodeBadRequest {
			return ModelPick{}, err // Keep the logical refusal's non-delivery receipt.
		}
		return ModelPick{}, RefusePick(http.StatusBadRequest, err)
	}
	if err := c.privateProfilePickRefusal(ctx, machine, sid, in); err != nil {
		return ModelPick{}, err // explicit_switch_required with its non-delivery receipt, as on a switched conversation
	}
	if in.Model != "" && !external {
		model := in.Model // the launcher lists the upstream's ids: a spec's canonical model is checked as it goes out
		if out, ok := c.ExecDecl(WithLauncherPurpose(ctx, "assistant")).ExecTurnOn(proto.ExecutionSpec{Runtime: in.Runtime, Channel: in.Channel, Model: in.Model, Effort: in.Effort}, launcherMachine); ok && out.Turn.WireModel != "" {
			model = out.Turn.WireModel
		}
		if err := c.PickedModelEffortRefusal(ctx, launcherMachine, in.Launcher, model, in.Effort); err != nil {
			var re *rpc.Error
			if errors.As(err, &re) && re.Code != "" {
				return ModelPick{}, err
			}
			return ModelPick{}, RefusePick(http.StatusBadRequest, err)
		}
	}
	p := ModelPick{MachineID: machine, Launcher: in.Launcher, Model: in.Model, Effort: in.Effort, At: time.Now().UTC(),
		Source: source, Runtime: in.Runtime, Channel: in.Channel}
	if err := c.SetModelPick(ctx, sid, &p); err != nil {
		return ModelPick{}, err
	}
	return p, nil
}

// ResetLogicalPick builds the segment pick written when DELETE /api/v1/assistant/conversations/{id}/model clears a
// switched conversation's (epoch >= 2) pick. For conversations that follow a configured default (main, leaders,
// background supervisor, tasks), if the default purpose resolves to a runnable launcher on the same execution engine,
// the segment follows that launcher with no pinned model/effort so later turns track the default instead of remaining
// locked to the previous launcher; cross-engine defaults and non-default conversations keep the current segment's
// launcher and route while clearing pinned model/effort.
func (c *Component) ResetLogicalPick(ctx context.Context, purpose string, followsDefault bool, machine, execMachine, curLauncher, curEngine, curRuntime, curChannel string, checkEngine func(string) (string, error)) ModelPick {
	fallback := ModelPick{MachineID: machine, Launcher: curLauncher, Runtime: curRuntime, Channel: curChannel}
	if !followsDefault {
		return fallback
	}
	b, err := c.ResolveModel(ctx, purpose)
	if err != nil {
		return fallback
	}
	defLauncher, ok := strings.CutPrefix(b.Provider, "launcher.")
	if !ok || defLauncher == "" || proto.IsExternalLauncher(defLauncher) {
		return fallback
	}
	if defLauncher != curLauncher {
		if c.ModelPickRefusal(ctx, execMachine, defLauncher, c.host.Lang(ctx), false) != nil || checkEngine == nil {
			return fallback
		}
		eng, err := checkEngine(defLauncher)
		if err != nil || eng != curEngine || c.LeavesPrivateProfile(ctx, fallback, ModelPick{Launcher: defLauncher}) {
			return fallback // another engine, or a profile the current transcript cannot be resumed out of
		}
	}
	out := ModelPick{MachineID: machine, Launcher: defLauncher}
	if proj, err := c.ProjectPick(ctx, "", execMachine, proto.ModelPick{Launcher: defLauncher}); err == nil && (proj.Runtime != "" || proj.Channel != "") {
		out.Runtime, out.Channel = proj.Runtime, proj.Channel
	} else if defLauncher == curLauncher {
		out.Runtime, out.Channel = curRuntime, curChannel
	}
	return out
}

// KeepsPickOn: sid on machine is a conversation that may keep a pick: the main one on its route machine, or any other
// assistant conversation the computer has.
func (s *Component) KeepsPickOn(ctx context.Context, sid, machine string) bool {
	if cfg := s.host.Settings(ctx); cfg.main != "" && cfg.main == sid {
		return cfg.mainRouteMachine == machine
	}
	c, ok := s.host.Session(ctx, machine, sid)
	return ok && c.Assistant
}

// ModelPickRefusal is why launcher name can't be a conversation's pick on machine, nil when it can: it can't run the
// assistant there, or it is not there (a Persona-managed provider out of the computer's device scope, or skipping a
// computer with its own sign-in; any other launcher missing from the computer's list). sending: the refusal of a
// message that would have run on it (the words say the message was not sent). As mainChatFit, a list that can't be
// read refuses nothing.
func (c *Component) ModelPickRefusal(ctx context.Context, machine, name string, lang i18n.Lang, sending bool) error {
	if proto.IsExternalLauncher(name) {
		if ctx.Value(InboxAssistantFitKey{}) == true {
			err := c.inboxLauncherRefusal(ctx, name)
			if !sending {
				return RefusePick(http.StatusBadRequest, err)
			}
			return err
		}
		_, err := c.ExternalTarget(ctx, machine, name)
		if err != nil && !sending {
			return RefusePick(http.StatusBadRequest, err)
		}
		return err
	}
	fit, refusal := c.MainChatFit(ctx, machine, name)
	switch fit {
	case MainChatFits:
		return nil
	case MainChatRefused:
		if sending {
			return refusal
		}
		if errors.Is(refusal, ErrInboxLauncherIncompatible) {
			return RefusePick(http.StatusBadRequest, refusal)
		}
		d, _ := c.host.Device(ctx, machine)
		args := i18n.Args{"launcher": name, "machine": textfmt.FirstNonEmpty(d.Name, machine)}
		if picker, err := c.PickerLaunchers(ctx, machine); err == nil {
			if i := slices.IndexFunc(picker, func(l assistantwire.ConfiguredLauncher) bool { return l.Name == name }); i >= 0 {
				args["launcher"] = launcherLabel(picker[i])
			}
			if fits, err := c.AssistantLaunchersOf(ctx, machine, picker); err == nil {
				if f, ok := assistantFor(fits, name); ok { // the one set up to run the assistant for it
					args["instead"] = launcherLabel(f)
					return RefusePick(http.StatusBadRequest, i18n.Err("assistant-model_pick.err_not_main_chat_instead", args))
				}
			}
		}
		return RefusePick(http.StatusBadRequest, i18n.Err("assistant-model_pick.err_not_main_chat", args))
	}
	if l, managed := c.ManagedNamed(ctx, name); managed {
		if key := c.ScopeReason(l, machine); key != "" {
			return &rpc.Error{Code: proto.CodeLauncherOutOfScope, Message: c.scopeText(ctx, lang, key, l, machine)}
		}
		if l.SkipsOwnService() {
			return c.ownServiceErr(ctx, lang, l, machine)
		}
	}
	d, _ := c.host.Device(ctx, machine)
	payload := map[string]any{"delivered": "none", "retryable": false, "launcher": name, "machine_name": d.Name}
	if avail := c.availableLauncherNames(ctx, machine); len(avail) > 0 {
		payload["available_launchers"] = avail
	}
	data, _ := json.Marshal(payload) // the hub words it (apierr.Sentence)
	return &rpc.Error{Code: proto.CodeLauncherMissing, Message: fmt.Sprintf("launcher %s is not on %s", name, machine), Data: data}
}

// ExplicitLauncherRefusal verifies an explicitly requested launcher exists and is usable on machine. Unlike
// MainChatFit, it fails immediately with launcher_missing (plus available_launchers) when the machine's live launcher
// catalog is known and does not contain name, even when the machine defines no shell launchers of its own (it lists
// plain claude then). An answer that names none of the node's own launchers is no list (LaunchersHere): nothing is
// refused on it.
func (c *Component) ExplicitLauncherRefusal(ctx context.Context, machine, name string) error {
	return c.explicitLauncherRefusal(ctx, machine, name, true)
}

// ExplicitAgentLauncherRefusal is ExplicitLauncherRefusal for direct Agent session starts (POST /api/v1/sessions),
// reporting all launchers available on machine in available_launchers rather than only assistant-capable ones.
func (c *Component) ExplicitAgentLauncherRefusal(ctx context.Context, machine, name string) error {
	return c.explicitLauncherRefusal(ctx, machine, name, false)
}

func (c *Component) explicitLauncherRefusal(ctx context.Context, machine, name string, assistantOnly bool) error {
	name = strings.TrimSpace(name)
	if name == "" || proto.IsExternalLauncher(name) {
		return nil
	}
	lang := c.RequestCtxLang(ctx)
	if l, managed := c.ManagedNamed(ctx, name); managed {
		if key := c.ScopeReason(l, machine); key != "" {
			return &rpc.Error{Code: proto.CodeLauncherOutOfScope, Message: c.scopeText(ctx, lang, key, l, machine)}
		}
		if l.SkipsOwnService() {
			return c.ownServiceErr(ctx, lang, l, machine)
		}
		if l.Kind == "api" && !MessagesAPI(l.API) {
			return RefusePick(http.StatusBadRequest, i18n.Err("assistant-models.err_api_as_launcher"))
		}
		if l.Agent != "agy" {
			return nil
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	picker, known, err := c.PickerLaunchersKnown(cctx, machine, "")
	if err != nil || !known {
		return nil
	}
	if slices.ContainsFunc(picker, func(l assistantwire.ConfiguredLauncher) bool { return l.Name == name }) {
		return nil
	}
	if _, readable := c.LaunchersHere(cctx, machine); !readable {
		return nil // the hub-added built-in and managed launchers alone are no proof the node read its shell
	}
	avail := availablePickerLauncherNames(cctx, c, machine, picker, assistantOnly)
	d, _ := c.host.Device(ctx, machine)
	payload := map[string]any{
		"delivered":           "none",
		"retryable":           false,
		"launcher":            name,
		"machine_name":        d.Name,
		"available_launchers": avail,
	}
	data, _ := json.Marshal(payload)
	return &rpc.Error{Code: proto.CodeLauncherMissing, Message: fmt.Sprintf("launcher %s is not on %s", name, machine), Data: data}
}

func (c *Component) availableLauncherNames(ctx context.Context, machine string) []string {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	picker, known, err := c.PickerLaunchersKnown(cctx, machine, "")
	if err != nil || !known {
		return nil
	}
	return availablePickerLauncherNames(cctx, c, machine, picker, true)
}

func availablePickerLauncherNames(ctx context.Context, c *Component, machine string, picker []assistantwire.ConfiguredLauncher, assistantOnly bool) []string {
	source := picker
	if assistantOnly {
		if fits, err := c.AssistantLaunchersOf(ctx, machine, picker); err == nil && len(fits) > 0 {
			source = fits
		}
	}
	out := make([]string, 0, len(source))
	for _, l := range source {
		if l.Name != "" && !slices.Contains(out, l.Name) {
			out = append(out, l.Name)
		}
	}
	return out
}

// PickedModelRefusal reports why model cannot be picked with launcher on machine: the launcher fixes its own --model,
// its agent takes no model, or its channel uses a fixed model policy and does not offer model (returning a structured
// model_not_offered rpc.Error with available_models). Passthrough channels accept typed models (#1644).
func (c *Component) PickedModelRefusal(ctx context.Context, machine, launcher, model string) error {
	return c.PickedModelEffortRefusal(ctx, machine, launcher, model, "")
}

// PickedModelEffortRefusal validates a selection without changing its stored representation.
func (c *Component) PickedModelEffortRefusal(ctx context.Context, machine, launcher, model, effort string) error {
	_, err := c.ResolvePickedModelEffort(ctx, machine, launcher, model, effort)
	return err
}

// ResolvePickedModelEffort returns the same catalog decision used for validation
// so a scheduled run can dispatch the verified variant without a second lookup.
func (c *Component) ResolvePickedModelEffort(ctx context.Context, machine, launcher, model, effort string) (proto.CatalogModelMatch, error) {
	ctx = WithLauncherPurpose(ctx, "assistant")
	var empty proto.CatalogModelMatch
	if model == "" && effort == "" {
		return empty, nil
	}
	if proto.IsExternalLauncher(launcher) {
		e, err := c.ExternalTarget(ctx, machine, launcher)
		if err != nil {
			return empty, err
		}
		_, err = ExternalModel(e, model)
		return empty, err
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	match, res, err := c.ResolveLauncherModelEffort(cctx, machine, launcher, model, effort,
		proto.CatalogResolveOptions{AllowDefaultEffort: true, AllowAliasMatch: true})
	switch {
	case err != nil || res.Locked == "" && res.Agent == "" && len(res.Models) == 0:
		return empty, c.managedFixedChannelModelRefusal(ctx, machine, launcher, model)
	case res.Locked != "" && model != "":
		return empty, i18n.Err("assistant-model_pick.err_locked", i18n.Args{"launcher": launcher})
	case match.EffortUnsupported:
		return empty, i18n.Err("assistant-models.err_effort_unsupported")
	case model == "":
		return empty, nil
	case match.Matched:
		return match, nil
	case res.Agent == "agy" && len(res.Models) > 0:
		return empty, c.modelNotOfferedError(ctx, machine, launcher, model, availableAgentModelIDs(res.Models))
	case res.ModelPolicy != proto.ModelPolicyFixed && (takesTypedModel(res) || res.ModelPolicy == proto.ModelPolicyPassthrough):
		return empty, nil
	case len(res.Models) == 0 && !takesTypedModel(res):
		return empty, i18n.Err("assistant-model_pick.err_no_model", i18n.Args{"launcher": launcher})
	case c.managedChannelOffersModel(ctx, launcher, model):
		return empty, nil
	}
	avail := availableAgentModelIDs(res.Models)
	if len(avail) == 0 {
		if ch, ok := c.managedChannelSupply(ctx, launcher); ok {
			avail = availableChannelModelIDs(ch.Models)
		}
	}
	return empty, c.modelNotOfferedError(ctx, machine, launcher, model, avail)
}

func (c *Component) pickedModelRefusal(ctx context.Context, machine, launcher, model string, params map[string]any) error {
	turn, hasTurn := params["exec"].(proto.ExecTurn)
	effort, _ := params["effort"].(string)
	// A channel projection may have clamped the wire effort. Validate the
	// original choice unless this send explicitly replaced it.
	if turn.Spec.Effort != "" && (effort == "" || effort == turn.WireEffort) {
		effort = turn.Spec.Effort
	}
	match, err := c.ResolvePickedModelEffort(ctx, machine, launcher, cmp.Or(turn.WireModel, model), effort)
	if err != nil || !match.Folded || params == nil {
		return err
	}
	params["model"] = match.ConcreteModel
	delete(params, "effort")
	if hasTurn {
		turn.WireModel, turn.WireEffort = match.ConcreteModel, ""
		params["exec"] = turn
	}
	c.stampBindingFingerprints(ctx, params, assistantwire.ModelBinding{Provider: LauncherProvider(launcher), Model: match.ConcreteModel})
	return nil
}

func (c *Component) managedChannelSupply(ctx context.Context, launcher string) (proto.ChannelSupply, bool) {
	l, managed := c.ManagedNamed(ctx, launcher)
	if !managed {
		return proto.ChannelSupply{}, false
	}
	chName := cmp.Or(l.ChannelAlias, l.Channel, l.Name)
	if catalog, ok := c.channelCatalog(ctx); ok {
		if i := slices.IndexFunc(catalog, func(ch StoredChannel) bool { return ch.Name == chName }); i >= 0 {
			return catalog[i].supply(), true
		}
	}
	p := managedProtocol(l.ManagedLauncher, MergeRuntimeCaps(BuiltinRuntimeCaps(), nil))
	return proto.ChannelSupply{
		Name:        chName,
		DisplayName: l.DisplayName,
		Kind:        proto.ChannelManaged,
		Runtime:     l.AgentType(),
		Models:      channelModels(l.Models, p),
	}, true
}

func (c *Component) managedChannelOffersModel(ctx context.Context, launcher, model string) bool {
	ch, ok := c.managedChannelSupply(ctx, launcher)
	if !ok || len(ch.Models) == 0 {
		return false
	}
	_, _, listed := FindModel(ch, model)
	return listed
}

func (c *Component) managedFixedChannelModelRefusal(ctx context.Context, machine, launcher, model string) error {
	if model == "" {
		return nil // An effort-only choice follows the launcher's default.
	}
	ch, ok := c.managedChannelSupply(ctx, launcher)
	if !ok {
		return nil
	}
	if proto.EffectiveModelPolicy(ch.ModelPolicy, ch.Models) != proto.ModelPolicyFixed || len(ch.Models) == 0 {
		return nil
	}
	if _, _, listed := FindModel(ch, model); listed {
		return nil
	}
	return c.modelNotOfferedError(ctx, machine, launcher, model, availableChannelModelIDs(ch.Models))
}

func availableAgentModelIDs(rows []proto.AgentModel) []string {
	out := make([]string, 0, len(rows))
	var defaultResolved string
	for _, m := range rows {
		if m.Custom {
			continue
		}
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		if strings.EqualFold(id, "default") {
			if defaultResolved == "" && strings.TrimSpace(m.Resolved) != "" {
				defaultResolved = strings.TrimSpace(m.Resolved)
			}
			continue
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	if defaultResolved != "" && !slices.Contains(out, defaultResolved) {
		out = append([]string{defaultResolved}, out...)
	}
	return out
}

func availableChannelModelIDs(models []proto.ChannelModel) []string {
	out := make([]string, 0, len(models))
	for _, m := range models {
		id := strings.TrimSpace(m.Canonical)
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func (c *Component) modelNotOfferedError(ctx context.Context, machine, launcher, model string, available []string) *rpc.Error {
	if available == nil {
		available = []string{}
	}
	d, _ := c.host.Device(ctx, machine)
	payload := map[string]any{
		"delivered":        "none",
		"retryable":        false,
		"launcher":         launcher,
		"model":            model,
		"available_models": available,
	}
	if d.Name != "" {
		payload["machine_name"] = d.Name
	}
	data, _ := json.Marshal(payload)
	lang := c.RequestCtxLang(ctx)
	msg := apierr.Sentence(lang, proto.CodeModelNotOffered, payload)
	return &rpc.Error{Code: proto.CodeModelNotOffered, Message: msg, Data: data}
}

// ApplyAndCheckPickFor applies pick to p (ApplyPickFor) and validates any remembered non-external model against the
// launcher's and channel's model policy so a model removed from a fixed catalog is refused instead of silently changed.
func (c *Component) ApplyAndCheckPickFor(ctx context.Context, machine, purpose string, p map[string]any, pick ModelPick) error {
	if machine != "" && !proto.IsExternalLauncher(pick.Launcher) {
		pick.MachineID = machine
	}
	if err := c.ApplyPickFor(ctx, purpose, p, pick); err != nil {
		return err
	}
	if proto.IsExternalLauncher(pick.Launcher) || pick.Model == "" {
		return nil
	}
	used, _ := p["launcher"].(string)
	if pick.Channel != "" {
		if err := c.fixedChannelModelRefusal(ctx, machine, cmp.Or(used, pick.Launcher), pick.Channel, pick.Model); err != nil {
			return err
		}
	}
	return c.pickedModelRefusal(ctx, machine, cmp.Or(used, pick.Launcher), pick.Model, p)
}

func (c *Component) fixedChannelModelRefusal(ctx context.Context, machine, launcher, chName, model string) error {
	catalog, ok := c.channelCatalog(ctx)
	if !ok {
		return nil
	}
	i := slices.IndexFunc(catalog, func(ch StoredChannel) bool { return ch.Name == chName })
	if i < 0 {
		return nil
	}
	ch := catalog[i].supply()
	if proto.EffectiveModelPolicy(ch.ModelPolicy, ch.Models) != proto.ModelPolicyFixed || len(ch.Models) == 0 {
		return nil
	}
	if _, _, listed := FindModel(ch, model); listed {
		return nil
	}
	return c.modelNotOfferedError(ctx, machine, launcher, model, availableChannelModelIDs(ch.Models))
}

// FillRequestedModel sets sess.RequestedModel from sess.ModelPick when the conversation was explicitly given a model
// and the node has not yet reported a non-empty requested_model or transcript model, resolving legacy misaligned
// Antigravity variant picks and folded canonical picks via EffectiveRequestedModel.
func FillRequestedModel(sess *proto.Session) {
	if sess == nil || sess.ModelPick == nil || sess.ModelPick.Model == "" {
		return
	}
	eff := EffectiveRequestedModel(sess.Agent, sess.Model, sess.ModelPick)
	if eff == "" {
		return
	}
	if sess.RequestedModel == nil || (*sess.RequestedModel == "" && sess.Model == "") {
		sess.RequestedModel = &eff
		return
	}
	if *sess.RequestedModel != "" && sess.ModelPick.Effort != "" &&
		strings.EqualFold(strings.TrimSpace(*sess.RequestedModel), strings.TrimSpace(sess.ModelPick.Model)) &&
		!strings.EqualFold(eff, *sess.RequestedModel) {
		sess.RequestedModel = &eff
	}
}

// SetStartModel populates sess.Effort, sess.Model, and sess.RequestedModel from the resolved start params.
func SetStartModel(sess *proto.Session, params map[string]any) {
	sess.Effort, _ = params["effort"].(string)
	if sess.Effort == "" {
		if turn, ok := params["exec"].(proto.ExecTurn); ok && turn.WireEffort == "" && turn.Spec.Effort != "" {
			sess.Effort = turn.Spec.Effort
		}
	}
	requestedModel, _ := params["model"].(string)
	sess.Model = requestedModel // what it was started with ("": the launcher's default)
	sess.RequestedModel = &requestedModel
}

// KeepStartRoutePick persists an explicit runtime/channel execution route on a newly started conversation.
func (c *Component) KeepStartRoutePick(ctx context.Context, sess *proto.Session, runtime, channel, model, effort string) {
	if !ValidPickEffort(effort) {
		effort = ""
	}
	pick := ModelPick{MachineID: sess.MachineID, Launcher: sess.Launcher, Runtime: runtime, Channel: channel, Model: model, Effort: effort, At: time.Now().UTC(), Source: assistantwire.ModelPickSourceStart}
	if err := c.SetModelPick(ctx, sess.SessionID, &pick); err != nil {
		c.host.Logf("[%s] %s: keep the execution route it started on: %v", sess.MachineID, textfmt.Short(sess.SessionID), err)
		return
	}
	sess.ModelPick = pick.ProtoPick()
}

// ReconcileStartPick preserves or persists the start pick and requested_model on a reconciled start.status session.
func (c *Component) ReconcileStartPick(ctx context.Context, sess *proto.Session, launcher, model, effort, runtime, channel string, allowEffortOnly bool) {
	if existingPick, already := c.ModelPickOf(ctx, sess.MachineID, sess.SessionID); already {
		sess.ModelPick = existingPick.ProtoPick()
	} else {
		if sess.Launcher == "" && strings.TrimSpace(launcher) != "" {
			sess.Launcher = strings.TrimSpace(launcher)
		}
		if sess.Model == "" && sess.RequestedModel == nil && strings.TrimSpace(model) != "" {
			req := strings.TrimSpace(model)
			sess.RequestedModel = &req
		}
		c.KeepStartPick(ctx, sess, launcher, model, effort, runtime, channel, allowEffortOnly)
	}
	FillRequestedModel(sess)
}

// ResolveSendPick loads conversation sid's persisted pick for a follow-up message: enforcing external-pick scope,
// returning usePick=true when the message picks neither launcher nor model so the caller runs sendOnPick, inheriting
// the persisted launcher on non-global-following conversations when only model is sent, and carrying the persisted
// effort forward when re-sending the same launcher and model without an explicit effort.
func (c *Component) ResolveSendPick(ctx context.Context, machine, sid string, p map[string]any, launcher, askedEffort string, asked, picked, followsSetting bool) (string, ModelPick, bool, bool, error) {
	resolvedLauncher := launcher
	var existingPick ModelPick
	hasPick := false
	if !asked {
		var err error
		existingPick, hasPick, err = c.ReadModelPick(ctx, machine, sid)
		if err != nil {
			return "", ModelPick{}, false, false, err // an unreadable pick book is not permission to fall back to the default
		}
		if hasPick {
			if proto.IsExternalLauncher(existingPick.Launcher) {
				if model, _ := p["model"].(string); picked && model != existingPick.Model {
					return "", ModelPick{}, false, false, i18n.Err("external-adapter.scope_required") // change the persisted pick, not a message's model
				}
				return resolvedLauncher, existingPick, true, true, nil
			}
			if !picked {
				return resolvedLauncher, existingPick, true, true, nil
			}
			if !followsSetting && existingPick.Launcher != "" {
				resolvedLauncher = existingPick.Launcher
				p["launcher"] = resolvedLauncher
			}
		}
	} else if pick, ok, err := c.ReadModelPick(ctx, machine, sid); err == nil && ok {
		existingPick, hasPick = pick, true
	}
	if hasPick && (asked || picked) && askedEffort == "" && existingPick.Effort != "" {
		curModel, _ := p["model"].(string)
		if resolvedLauncher == existingPick.Launcher && curModel == existingPick.Model {
			p["effort"] = existingPick.Effort
		}
	}
	return resolvedLauncher, existingPick, hasPick, false, nil
}

// KeepSendPick persists a validated explicit launcher/model choice sent on a follow-up message so subsequent
// model-less turns stay on it instead of reverting to an earlier pick or the purpose default.
func (c *Component) KeepSendPick(ctx context.Context, machine, sid, askedLauncher string, asked, picked bool, p map[string]any) {
	if c.host.Store() == nil {
		return
	}
	used, _ := p["launcher"].(string)
	if used == "" || proto.IsExternalLauncher(used) {
		return
	}
	if asked && used != askedLauncher {
		return // FinishMainChatModel fell back to a substitute launcher; do not persist the unrun launcher
	}
	model, _ := p["model"].(string)
	effort, _ := p["effort"].(string)
	if turn, ok := p["exec"].(proto.ExecTurn); ok && turn.WireEffort == "" && turn.Spec.Effort != "" {
		if turn.Spec.Model != "" {
			model = turn.Spec.Model
		}
		effort = turn.Spec.Effort
	}
	if !picked {
		model = "" // message named only a launcher (launcher default)
	} else if model == "" {
		return // FinishMainChatModel dropped the explicit model during fallback
	}
	if !ValidPickEffort(effort) {
		effort = ""
	}
	pick := ModelPick{MachineID: machine, Launcher: used, Model: model, Effort: effort, At: time.Now().UTC(), Source: assistantwire.ModelPickSourceApp}
	if err := c.SetModelPick(ctx, sid, &pick); err != nil {
		c.host.Logf("[%s] %s: keep the message's model choice: %v", machine, textfmt.Short(sid), err)
	}
}

// FinishLogicalSendPick validates the active or explicit model on a switched logical conversation against fixed-channel
// catalogs and persists explicit follow-up overrides onto the active segment pick.
func (c *Component) FinishLogicalSendPick(ctx context.Context, machine, sid, execMachine, launcher, askedLauncher, askedModel string, inherited bool, p map[string]any) error {
	if inherited || proto.IsExternalLauncher(launcher) {
		return nil
	}
	if model, _ := p["model"].(string); model != "" {
		checkModel := model
		if turn, ok := p["exec"].(proto.ExecTurn); ok && turn.WireEffort == "" && turn.Spec.Model != "" {
			checkModel = turn.Spec.Model
		}
		if err := c.pickedModelRefusal(ctx, execMachine, launcher, checkModel, p); err != nil {
			return err
		}
	}
	if askedLauncher != "" || askedModel != "" {
		c.KeepSendPick(ctx, machine, sid, askedLauncher, askedLauncher != "", askedModel != "", p)
	}
	return nil
}

// CheckSendLauncherFit validates an explicit send launcher against MainChatFit and resolves or clears a carried-over
// non-picked model that is no longer in the launcher's list.
func (c *Component) CheckSendLauncherFit(ctx context.Context, machine, sid, launcher string, p map[string]any, asked, picked bool, lang i18n.Lang) error {
	if launcher == "" {
		return nil
	}
	model, _ := p["model"].(string)
	fit, refusal := c.MainChatFit(ctx, machine, launcher)
	switch {
	case fit == MainChatRefused && asked:
		return refusal
	case fit == MainChatFits && model != "" && !picked:
		resolved, ok := c.ResolveLauncherModel(ctx, machine, launcher, model)
		if !ok {
			c.host.Logf("[%s] %s: model %s is not in %s's list any more, using its default", machine, textfmt.Short(sid), model, launcher)
			delete(p, "model")
			LeaveLauncherNote(ctx, i18n.T(lang, "assistant-start.model_missing", i18n.Args{"model": model, "launcher": launcher}))
		} else if resolved != "" && resolved != model {
			// The gateway echoed a routed name for an older node's row: send the launcher's clean declared id.
			p["model"] = resolved
		}
	}
	return nil
}

// ValidPickEffort reports whether effort is one a conversation pick may carry.
func ValidPickEffort(effort string) bool {
	return slices.Contains(pickEfforts, strings.TrimSpace(effort))
}

// KeepStartPick keeps an explicit launcher / model / effort (or runtime / channel route) a conversation was started
// with (POST /api/v1/assistant/conversations) as its persisted pick, so follow-up messages without a model keep
// running on it, and shows it on sess. Nothing is kept when no explicit choice was named (an effort alone without a
// purpose is ignored because older mobile builds send their last effort with every start), or when the start fell back
// to another launcher or dropped the requested model; an effort a pick can't carry is left out.
func (c *Component) KeepStartPick(ctx context.Context, sess *proto.Session, launcher, model, effort, runtime, channel string, allowEffortOnly bool) {
	launcher, model, effort = strings.TrimSpace(launcher), strings.TrimSpace(model), strings.TrimSpace(effort)
	runtime, channel = strings.TrimSpace(runtime), strings.TrimSpace(channel)
	if sess == nil || sess.SessionID == "" || sess.Launcher == "" {
		return
	}
	hasRoute := launcher != "" || model != "" || runtime != "" || channel != ""
	if !hasRoute && (!allowEffortOnly || !ValidPickEffort(effort)) {
		return // an effort alone without a purpose (iOS sends its last one with every start) is no pick: Model configuration still holds
	}
	ranModel := sess.Model
	if ranModel == "" && sess.RequestedModel != nil {
		ranModel = *sess.RequestedModel
	}
	if launcher != "" && launcher != sess.Launcher {
		return // it fell back: the pick is not what runs
	}
	if model == "default" && ranModel == "" {
		model = ""
	} else if model != "" && !startModelMatches(model, effort, ranModel) {
		return // it fell back: the pick is not what runs
	}
	if !ValidPickEffort(effort) {
		effort = ""
	}
	if !hasRoute {
		model = ranModel
	}
	model, effort = c.normalizeAgyVariantOn(ctx, sess.MachineID, sess.Launcher, cmp.Or(runtime, sess.Agent), model, effort)
	p := ModelPick{MachineID: sess.MachineID, Launcher: sess.Launcher, Model: model, Effort: effort, Runtime: runtime, Channel: channel, At: time.Now().UTC(), Source: assistantwire.ModelPickSourceStart}
	if err := c.SetModelPick(ctx, sess.SessionID, &p); err != nil {
		c.host.Logf("[%s] %s: keep the model it started on: %v", sess.MachineID, textfmt.Short(sess.SessionID), err)
		return
	}
	sess.ModelPick = p.ProtoPick()
}

func startModelMatches(asked, effort, ran string) bool {
	if asked == ran {
		return true
	}
	if ran == "" {
		return false
	}
	if base, suffixEffort, ok := SplitEffortSuffix(proto.TrimModelWindow(ran)); ok {
		if base == proto.TrimModelWindow(asked) && (effort == "" || effort == suffixEffort) {
			return true
		}
	}
	if resolved, ok := proto.ResolveEffortVariantModel(asked, effort); ok &&
		strings.EqualFold(proto.TrimModelWindow(resolved), proto.TrimModelWindow(ran)) {
		return true
	}
	return false
}

// CheckStartLauncher checks an explicit start launcher, refusing missing launchers immediately when strict (extension
// and lark.agent starts) and enforcing MainChatFit otherwise.
func (c *Component) CheckStartLauncher(ctx context.Context, machine, launcher string, strict bool) error {
	if strict {
		if err := c.ExplicitLauncherRefusal(ctx, machine, launcher); err != nil {
			return err
		}
	}
	if fit, refusal := c.MainChatFit(ctx, machine, launcher); fit == MainChatRefused {
		return refusal
	}
	return nil
}

// CheckPickedStartModel validates an explicit start model against the settled launcher, returning structured rpc.Error
// refusals (e.g. model_not_offered) directly or wrapping other pick rejections as 400 PickError.
func (c *Component) CheckPickedStartModel(ctx context.Context, machine, launcher, askedModel string, params map[string]any) error {
	model, _ := params["model"].(string)
	if askedModel == "" || model == "" {
		return nil
	}
	turn, _ := params["exec"].(proto.ExecTurn)
	if model != askedModel && !c.launcherIsAgy(ctx, machine, launcher, turn.Spec.Runtime) {
		return nil
	}
	err := c.pickedModelRefusal(ctx, machine, launcher, model, params)
	if err == nil {
		return nil
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code != "" {
		return err
	}
	return RefusePick(http.StatusBadRequest, err)
}

// CheckAskedSendLauncher verifies an explicit launcher picked on a message send exists on machine, matches the
// conversation's agent kind and keeps it in the managed private profile it runs in (privateProfilePickRefusal): the
// node refuses one that leaves it, and KeepSendPick would keep it as the conversation's pick.
func (c *Component) CheckAskedSendLauncher(ctx context.Context, machine, sid, launcher string) error {
	if err := c.ExplicitLauncherRefusal(ctx, machine, launcher); err != nil {
		return err
	}
	if err := c.OtherKindPick(ctx, machine, sid, launcher); err != nil {
		return err
	}
	return c.privateProfilePickRefusal(ctx, machine, sid, proto.ModelPick{Launcher: launcher})
}

// FinishAndCheckSendModel finalizes the launcher/model parameters of a message to conversation sid on machine
// (finishConversationModel) and validates an explicit model pick against fixed-channel catalogs.
func (c *Component) FinishAndCheckSendModel(ctx context.Context, machine, sid, purpose string, p map[string]any, pickedLauncher, pickedModel bool) error {
	if _, err := c.finishConversationModel(ctx, machine, sid, purpose, p, pickedLauncher); err != nil {
		return err
	}
	if pickedModel {
		if model, _ := p["model"].(string); model != "" {
			used, _ := p["launcher"].(string)
			return c.pickedModelRefusal(ctx, machine, used, model, p)
		}
	}
	return nil
}

// ResolveAgentLaunch resolves a direct-session start via ResolveLaunch, mapping fixed-channel model refusals and
// missing explicit launchers to structured model_not_offered / launcher_missing rpc.Errors.
func (c *Component) ResolveAgentLaunch(ctx context.Context, req LaunchResolveReq, own StartPick) (assistantwire.ResolvedLaunchWire, error) {
	if own.Launcher != "" && req.Draft.Channel == "" && req.Draft.Runtime == "" {
		req.DeferUnhealthyKinds = []string{ErrKindNotInTerminal, ErrKindOther}
	}
	resolved, _, err := c.ResolveLaunch(WithPersonStart(ctx), req)
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && (re.Code == proto.CodeLauncherOutOfScope || re.Code == proto.CodeLauncherOwnService || re.Code == proto.CodeModelNotOffered) {
			return assistantwire.ResolvedLaunchWire{}, err
		}
		if structured := c.StructuredLaunchRefusal(ctx, req.Draft.Machine, own, err, req.Lang); structured != nil {
			return assistantwire.ResolvedLaunchWire{}, structured
		}
		return assistantwire.ResolvedLaunchWire{}, &rpc.Error{Code: assistantwire.CodeBadRequest, Message: i18n.Localize(err, req.Lang)}
	}
	if own.Launcher != "" && req.Draft.Host == "" && req.Draft.Runtime == "" && req.Draft.Channel == "" {
		name := own.Launcher
		if proto.IsAgyAccountLauncher(name) && proto.IsAgyAccountLauncher(resolved.LegacyLauncher) {
			name = resolved.LegacyLauncher
		}
		if err := c.ExplicitAgentLauncherRefusal(ctx, req.Draft.Machine, name); err != nil {
			return assistantwire.ResolvedLaunchWire{}, err
		}
	}
	return resolved, nil
}

// StructuredLaunchRefusal converts LaunchRefusalError and missing-launcher errors into coded rpc.Errors with
// available_models or available_launchers payloads.
func (c *Component) StructuredLaunchRefusal(ctx context.Context, machineID string, own StartPick, err error, lang i18n.Lang) error {
	devName := ""
	if d, ok := c.host.Device(ctx, machineID); ok {
		devName = d.Name
	}
	var lre *assistantwire.LaunchRefusalError
	if errors.As(err, &lre) {
		switch lre.Code {
		case assistantwire.LaunchFailModelNotFound:
			avail := lre.Available
			if avail == nil {
				avail = []string{}
			}
			payload := map[string]any{
				"delivered":        "none",
				"retryable":        false,
				"launcher":         cmp.Or(own.Launcher, lre.Launcher),
				"model":            cmp.Or(lre.Model, own.Model),
				"available_models": avail,
			}
			if devName != "" {
				payload["machine_name"] = devName
			}
			data, _ := json.Marshal(payload)
			return &rpc.Error{Code: proto.CodeModelNotOffered, Message: lre.Message, Data: data}
		case assistantwire.LaunchFailLauncherUnknown:
			launcher := cmp.Or(lre.Launcher, own.Launcher)
			payload := map[string]any{
				"delivered":           "none",
				"retryable":           false,
				"launcher":            launcher,
				"available_launchers": []string{},
			}
			if devName != "" {
				payload["machine_name"] = devName
			}
			data, _ := json.Marshal(payload)
			return &rpc.Error{Code: proto.CodeLauncherMissing, Message: lre.Message, Data: data}
		}
	}
	var msg *i18n.Message
	if errors.As(err, &msg) && (msg.Key == "assistant-tasks.launcher_not_on_machine" || msg.Key == "apierr-apierr.launcher_missing") {
		launcher, _ := msg.Args["launcher"].(string)
		launcher = cmp.Or(launcher, own.Launcher)
		avail := []string{}
		if raw, _ := msg.Args["launchers"].(string); strings.TrimSpace(raw) != "" {
			for _, name := range strings.Split(raw, ",") {
				if name = strings.TrimSpace(name); name != "" {
					avail = append(avail, name)
				}
			}
		}
		machineName, _ := msg.Args["machine"].(string)
		machineName = cmp.Or(devName, machineName)
		payload := map[string]any{
			"delivered":           "none",
			"retryable":           false,
			"launcher":            launcher,
			"available_launchers": avail,
		}
		if machineName != "" {
			payload["machine_name"] = machineName
		}
		data, _ := json.Marshal(payload)
		return &rpc.Error{Code: proto.CodeLauncherMissing, Message: i18n.Localize(err, lang), Data: data}
	}
	return nil
}

// StoredPickRefused: err refuses a pick, or a message on its conversation's pick, and carries a code the hub words and
// the apps act on (launcher_out_of_scope, launcher_own_service, launcher_missing, launcher_other_kind): it goes on as it
// is (409 with the code and the logical non-delivery receipt).
func StoredPickRefused(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && slices.Contains([]string{proto.CodeLauncherOutOfScope, proto.CodeLauncherOwnService,
		proto.CodeLauncherMissing, proto.CodeModelNotOffered, assistantwire.CodeLauncherOtherKind, assistantwire.CodeBadRequest}, re.Code)
}

// ModelPickRoutes: PUT /api/v1/assistant/conversations/{id}/model {launcher | runtime?+channel?, model?, effort?,
// machine_id?} keeps the pick
// ({ok, model_pick}); DELETE there drops it (the conversation follows the default again; {ok}).
func (c *Component) ModelPickRoutes() {
	c.host.Handle("PUT /api/v1/assistant/conversations/{id}/model", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		id := r.PathValue("id")
		if !validSessionID(id) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-model_pick.err_invalid_id"))
			return
		}
		var in struct {
			proto.ModelPick
			MachineID string `json:"machine_id"` // "": the conversation's machine, found (conversationMachine)
			// Pinned pins (true) or unpins (false) the pick (model_pick_pins.go); absent keeps the pin as it is, so an
			// app that knows no pins changes none. It shadows the embedded pick's output-only field.
			Pinned *bool `json:"pinned"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		var (
			p   ModelPick
			err error
		)
		if in.Launcher == "" && in.Runtime == "" && in.Channel == "" && in.Model == "" && in.Effort == "" && in.Pinned != nil {
			p, err = c.pinOnly(ctx, id, in.MachineID, *in.Pinned)
		} else if p, err = c.PickModel(ctx, id, in.MachineID, in.ModelPick, c.host.RequestLang(r)); err == nil {
			if in.Pinned != nil {
				err = c.SetConversationPin(ctx, id, p, *in.Pinned)
			} else {
				c.pickChangedPinned(ctx, id, p)
			}
			if err == nil && in.Pinned != nil {
				c.host.Publish(ctx) // the apps get model_pick.pinned now
			}
		}
		var pe *PickError
		switch {
		case errors.As(err, &pe):
			apierr.Write(w, pe.Status, pe.Err)
		case StoredPickRefused(err):
			apierr.Call(w, err) // 409 with its code; launcher_missing worded by apierr in the app's language
		case errors.Is(err, ErrModelConflict):
			apierr.Write(w, http.StatusConflict, err)
		case err != nil:
			apierr.Write(w, http.StatusInternalServerError, err)
		default:
			apierr.WriteJSON(w, map[string]any{"ok": true, "model_pick": c.PinnedProtoPick(ctx, id, p)})
		}
	})
	c.host.Handle("DELETE /api/v1/assistant/conversations/{id}/model", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		id := r.PathValue("id")
		if !validSessionID(id) {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-model_pick.err_invalid_id"))
			return
		}
		if err := c.ResetConversationPick(r.Context(), id); err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"ok": true})
	})
}

// ResetConversationPick uses logicalUpdatePick for active segments and releases any pin on the old pick.
func (c *Component) ResetConversationPick(ctx context.Context, id string) error {
	var dropped ModelPick
	var had bool
	if err := c.UpdateModelPick(ctx, id, func(p ModelPick, has bool) (*ModelPick, bool) {
		dropped, had = p, has
		return nil, true // an explicit reset is a choice even when already following defaults
	}); err != nil {
		return err
	}
	c.pickDroppedUnpin(ctx, id, dropped, had)
	return nil
}
