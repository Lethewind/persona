package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// ---- which launchers can run the assistant's conversations ----
//
// The main chat, a scheduled task's conversation and the side conversations run headless on their machine: claude -p
// or a Codex/TRAE app-server started through the launcher's shell command (node/assistant_start.go), or a runtime that
// declared caps.assistant. The picker (?purpose=assistant) lists assistantLaunchers (modelProviderCompatible), and the
// check before each message (sendModel) holds a launcher to the same list through mainChatFit. On top of that, the
// pickers separate launchers whose latest health check failed into unavailable (launcher_health_check.go, withHealth): health keeps a
// message from being refused as launcher_missing on a wrong read, but a failing launcher is not refused here, and a
// model configuration that names one is left alone.

// mainChatFit is whether launcher name can run an assistant conversation on machine: in the main chat's list (fit),
// one the machine has that can't run it (refused, with why in the user's language), or not there at all (gone).
// Plain claude fits without asking; a list that can't be read fits too, as launchersHere has it: nothing is refused
// or replaced on a guess.
type InboxAssistantFitKey struct{}

type mainChatFit int

const (
	MainChatFits mainChatFit = iota
	MainChatRefused
	MainChatGone
)

var ErrInboxLauncherIncompatible = i18n.Err("rpc-errors.inbox_launcher_unsupported")

type inboxIncompatibleErr struct {
	rpc *rpc.Error
}

func (e inboxIncompatibleErr) Error() string   { return e.rpc.Message }
func (e inboxIncompatibleErr) Unwrap() []error { return []error{e.rpc, ErrInboxLauncherIncompatible} }

type inboxIncompatibleData struct {
	Delivered string `json:"delivered"`
	Retryable bool   `json:"retryable"`
	Reason    string `json:"reason"`
	Launcher  string `json:"launcher,omitempty"`
}

func (c *Component) inboxLauncherRefusal(ctx context.Context, launcher string) error {
	data, _ := json.Marshal(inboxIncompatibleData{
		Delivered: "none",
		Retryable: false,
		Reason:    "inbox_launcher_unsupported",
		Launcher:  launcher,
	})
	return inboxIncompatibleErr{
		rpc: &rpc.Error{
			Code:    proto.CodeLauncherIncompatible,
			Message: i18n.T(c.host.Lang(ctx), "rpc-errors.inbox_launcher_unsupported"),
			Data:    data,
		},
	}
}

func knownNonInboxLauncherName(name string) bool {
	return slices.Contains([]string{"agy", "omp", "pi", "cursor", ClaudeDesktopLauncher, "codex-app"}, name)
}

type MainChatFitResult struct {
	Fit           mainChatFit `json:"-"`
	refusal       error
	configRefusal error
	Transient     bool                               `json:"-"`
	Verified      bool                               `json:"-"`
	Launchers     []assistantwire.ConfiguredLauncher `json:"-"`
	DiscoveryErr  error                              `json:"-"`
}

func (c *Component) MainChatFit(ctx context.Context, machine, name string) (mainChatFit, error) {
	r := c.MainChatFitState(ctx, machine, name, false)
	return r.Fit, r.refusal
}

// MainChatFitState also reports whether gone is a discovery miss that may recover, the Assistant-compatible catalog
// from this read, and a discovery error. Recovery reuses that catalog at its deadline instead of starting an unbudgeted
// final read. A stored provider outside the machine's scope is not a transient miss and must not hold a message.
func (c *Component) MainChatFitState(ctx context.Context, machine, name string, refresh bool) MainChatFitResult {
	inboxFit := ctx.Value(InboxAssistantFitKey{}) == true
	if proto.IsExternalLauncher(name) {
		if inboxFit {
			return MainChatFitResult{
				Fit:           MainChatRefused,
				refusal:       c.inboxLauncherRefusal(ctx, name),
				configRefusal: errInboxAgentLauncher,
			}
		}
		_, err := c.ExternalTarget(ctx, machine, name)
		if err != nil {
			return MainChatFitResult{Fit: MainChatRefused, refusal: err}
		}
		return MainChatFitResult{Fit: MainChatFits, Verified: true}
	}
	if name == "" || name == "claude" {
		return MainChatFitResult{Fit: MainChatFits, Verified: true}
	}
	ctx = WithUnhidden(WithSettingsMemo(ctx), name)
	if m, managed := c.ManagedNamed(ctx, name); managed { // the same on every machine in its scope, except managed agy (needs the agy runtime there)
		if !c.UsableOn(ctx, m, machine) {
			return MainChatFitResult{Fit: MainChatGone}
		}
		if m.Kind == "api" || m.Agent != "agy" {
			purposeID := "assistant"
			if inboxFit {
				purposeID = PurposeAgent
			}
			allowed, err := c.purposeProviders(ctx, machine, purposeID, nil)
			if err != nil || allowed[name] {
				return MainChatFitResult{Fit: MainChatFits, Verified: err == nil}
			}
			if inboxFit {
				return MainChatFitResult{
					Fit:           MainChatRefused,
					refusal:       c.inboxLauncherRefusal(ctx, cmp.Or(m.DisplayName, name)),
					configRefusal: errInboxAgentLauncher,
				}
			}
			return MainChatFitResult{
				Fit:           MainChatRefused,
				refusal:       c.MainChatRefusal(ctx, machine, name, ""),
				configRefusal: c.mainChatConfigRefusal(ctx, machine, name, ""),
			}
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if refresh {
		cctx = WithLauncherRefresh(cctx)
	}
	picker, err := c.PickerLaunchers(cctx, machine)
	if err != nil {
		if refresh {
			return MainChatFitResult{Fit: MainChatGone, Transient: true, DiscoveryErr: err} // a failed retry is not recovery
		}
		return MainChatFitResult{Fit: MainChatFits, DiscoveryErr: err} // an ordinary unreadable list is not proof of a miss
	}
	var (
		fits   []assistantwire.ConfiguredLauncher
		fitErr error
	)
	if inboxFit {
		fits, fitErr = c.inboxLaunchersOf(cctx, machine, picker)
	} else {
		fits, fitErr = c.AssistantLaunchersOf(cctx, machine, picker)
	}
	hasOwnCatalog := slices.ContainsFunc(picker, func(l assistantwire.ConfiguredLauncher) bool {
		source := compat.Source(l.Source)
		return l.Source != "" && source != "persona" && source != "builtin"
	})
	named := func(l assistantwire.ConfiguredLauncher) bool { return l.Name == name }
	if fitErr != nil {
		if refresh {
			return MainChatFitResult{Fit: MainChatGone, Transient: true, DiscoveryErr: fitErr}
		}
		return MainChatFitResult{Fit: MainChatFits}
	}
	if !hasOwnCatalog {
		if inboxFit {
			if slices.ContainsFunc(fits, named) {
				return MainChatFitResult{Fit: MainChatFits, Verified: true, Launchers: fits}
			}
			if idx := slices.IndexFunc(picker, named); idx >= 0 {
				return MainChatFitResult{
					Fit:           MainChatRefused,
					refusal:       c.inboxLauncherRefusal(ctx, launcherLabel(picker[idx])),
					configRefusal: errInboxAgentLauncher,
					Launchers:     fits,
				}
			}
			if knownNonInboxLauncherName(name) {
				return MainChatFitResult{
					Fit:           MainChatRefused,
					refusal:       c.inboxLauncherRefusal(ctx, name),
					configRefusal: errInboxAgentLauncher,
					Launchers:     fits,
				}
			}
		}
		if refresh {
			// Managed/built-in entries can be valid substitutes, but their presence alone is not evidence that the
			// requested shell launcher recovered. Older nodes and hidden shell catalogs must not release the send early.
			return MainChatFitResult{Fit: MainChatGone, Transient: true, Launchers: fits, DiscoveryErr: fitErr}
		}
		return MainChatFitResult{Fit: MainChatFits} // the machine's own ordinary list did not come
	}
	switch {
	case slices.ContainsFunc(fits, named):
		return MainChatFitResult{Fit: MainChatFits, Verified: true, Launchers: fits}
	case slices.ContainsFunc(picker, named):
		label := launcherLabel(picker[slices.IndexFunc(picker, named)])
		if inboxFit {
			return MainChatFitResult{
				Fit:           MainChatRefused,
				refusal:       c.inboxLauncherRefusal(ctx, label),
				configRefusal: errInboxAgentLauncher,
				Launchers:     fits,
			}
		}
		instead, _ := assistantFor(fits, name)
		return MainChatFitResult{
			Fit:           MainChatRefused,
			refusal:       c.MainChatRefusal(ctx, machine, label, launcherLabel(instead)),
			configRefusal: c.mainChatConfigRefusal(ctx, machine, label, launcherLabel(instead)),
			Launchers:     fits,
		}
	}
	return MainChatFitResult{Fit: MainChatGone, Transient: true, Launchers: fits}
}

// A missing launcher's rediscovery waits its machine's recovery WaitSeconds (defaultLauncherRecoverySeconds without
// one, never more than maxLauncherRecoverySeconds), each launcherRecoverySecond long, and looks again every
// launcherRecoveryPoll. TestMain shortens the second and the poll, so a test that only passes a missing launcher does
// not wait out whole seconds.
const (
	defaultLauncherRecoverySeconds = 30
	maxLauncherRecoverySeconds     = 120
)

var launcherRecoveryPoll, launcherRecoverySecond = time.Second, time.Second

func (c *Component) LauncherRecovery(ctx context.Context, machine, name string) (time.Duration, []string) {
	cfg := c.host.Hello(ctx).Models.LauncherRecovery[machine]
	wait := defaultLauncherRecoverySeconds * launcherRecoverySecond
	if cfg.WaitSeconds > 0 {
		wait = time.Duration(cfg.WaitSeconds) * launcherRecoverySecond
	}
	if most := maxLauncherRecoverySeconds * launcherRecoverySecond; wait > most {
		wait = most
	}
	return wait, cfg.Fallbacks[name]
}

// WaitMainChatLauncher retries fresh discovery inside one total budget, starting immediately. Request cancellation
// wins. The last successful fresh result, including its catalog, is retained at exhaustion so fallback selection needs
// no read after the deadline and a launcher found by the last successful read is used rather than replaced. If no
// catalog arrived, the latest discovery error is returned; an earlier discovery error is preserved if the final retry
// was cut off only by the recovery budget expiring.
func (c *Component) WaitMainChatLauncher(ctx context.Context, machine, name string, wait time.Duration) MainChatFitResult {
	wctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	ticker := time.NewTicker(launcherRecoveryPoll)
	defer ticker.Stop()
	last := MainChatFitResult{Fit: MainChatGone, Transient: true}
	haveCatalog := false
	for {
		if wctx.Err() != nil {
			return last
		}
		r := c.MainChatFitState(wctx, machine, name, true)
		if ctx.Err() != nil {
			return MainChatFitResult{Fit: MainChatGone, Transient: true, DiscoveryErr: ctx.Err()}
		}
		if r.Fit != MainChatGone {
			return r
		}
		if r.DiscoveryErr == nil {
			last, haveCatalog = r, true
		} else if !haveCatalog && (last.DiscoveryErr == nil || wctx.Err() == nil || !errors.Is(r.DiscoveryErr, wctx.Err())) {
			// Report the discovery failure only when no fresh catalog ever arrived, and do not let the budget's own
			// DeadlineExceeded overwrite a real discovery error from an earlier retry.
			last = r
		}
		select {
		case <-wctx.Done():
			return last
		case <-ticker.C:
		}
	}
}

// mainChatOffers: p is one of the main chat's purposes (its own, a scheduled task's, the background supervisor's; not
// the In-meeting conversation's, which has its own rule, models_room.go) and its computer's main-chat picker offers p's
// launcher, by the picker's rule (assistantProviders) over that computer's picker as last seen (pickerLaunchersSeen):
// no node is asked, not even whether a provider that skips a computer with its own service is used there (an answer
// missing or out of date counts as no service, usableOnAsking), so reading Model settings never waits on one. This is
// how Model settings' status tells a launcher the provider list leaves out from one that is not there: a runtime's
// launcher that runs the assistant (a runtime declaring caps.assistant, #11772) or a hub.json wrapper only that
// computer names. One gone from the list, or there but unable to run the assistant (a runtime without the capability),
// is not offered, and neither is the computer's own launcher by the name of a Persona-managed provider in its scope:
// the picker and mainChatFit run the provider, so its own compatibility is the answer. A hidden one is still offered,
// as mainChatFit has it: hiding takes it out of the pickers only.
func (c *Component) mainChatOffers(ctx context.Context, p ModelPurpose) bool {
	if !headlessPurpose(p) || p.ID == kb.PurposeMeetingRoom || p.ID == PurposeAgent || p.MachineID == "" {
		return false
	}
	return c.purposeMachineOffersFor(ctx, p, "assistant")
}

func (c *Component) purposeMachineOffers(ctx context.Context, p ModelPurpose) bool {
	if !headlessPurpose(p) || p.ID == kb.PurposeMeetingRoom || p.MachineID == "" {
		return false
	}
	if p.ID == PurposeAgent {
		return c.purposeMachineOffersFor(ctx, p, PurposeAgent)
	}
	return c.purposeMachineOffersFor(ctx, p, "assistant")
}

func (c *Component) purposeMachineOffersFor(ctx context.Context, p ModelPurpose, purposeID string) bool {
	name, ok := strings.CutPrefix(p.Effective.Provider, "launcher.")
	if !ok || name == "" || proto.IsExternalLauncher(name) {
		return false
	}
	ctx = WithUnhidden(ctx, name)
	var seen []proto.Launcher
	snapshot, _ := c.ZshrcLaunchersLastSeen(ctx)
	for _, m := range snapshot {
		if m.MachineID == p.MachineID {
			seen = m.Launchers
		}
	}
	picker := c.pickerLaunchersSeen(ctx, p.MachineID, seen, false)
	if !slices.ContainsFunc(picker, func(l assistantwire.ConfiguredLauncher) bool { return l.Name == name }) {
		return false
	}
	allowed, err := c.purposeProviders(ctx, p.MachineID, purposeID, picker)
	return err == nil && allowed[name]
}

// FinishMainChatModel validates the binding after model resolution, including a default or a legacy fallback that
// was not the caller's explicit pick. A discovery miss gets one bounded rediscovery window. If the launcher still
// cannot run Assistant there, only launchers explicitly named in its recovery policy may replace it, and only ones of
// the same agent kind (mainChatInstead): a Codex conversation started on Claude, or the other way round, would run
// without the configured model or credentials (#4659). Built-in claude has no implicit priority or eligibility. The
// model stays when an approved substitute's list has it. With no approved substitute, nothing is sent and the user is
// told why. note says which launcher runs instead, in the user's language. It is for a new conversation (or none): a
// message to an existing one goes through finishConversationModel.
func (c *Component) FinishMainChatModel(ctx context.Context, machine, purpose string, params map[string]any, picked bool) (note string, err error) {
	return c.finishConversationModel(ctx, machine, "", purpose, params, picked)
}

// finishConversationModel is FinishMainChatModel for a message to conversation sid on machine ("" for a new one): a
// substitute that would move it out of the managed private profile its session runs in is passed over for the next
// (mainChatInsteadFrom). With only such substitutes nothing is sent, and the refusal says the substitute can't continue
// the conversation as it is.
func (c *Component) finishConversationModel(ctx context.Context, machine, sid, purpose string, params map[string]any, picked bool) (note string, err error) {
	name, _ := params["launcher"].(string)
	if proto.IsExternalLauncher(name) {
		if _, ok := ctx.Value(ExternalPickKey{}).(ExternalPickScope); !ok {
			return "", i18n.Err("external-adapter.scope_required")
		}
		_, err := c.ExternalTarget(ctx, machine, name)
		return "", err // never swap an explicit external selection
	}
	r := c.MainChatFitState(ctx, machine, name, false)
	wait, fallbacks := c.LauncherRecovery(ctx, machine, name)
	recovered := r.Fit == MainChatGone && r.Transient && wait > 0
	if recovered {
		c.host.Logf("[%s] resolved assistant launcher %s is missing; refreshing discovery for up to %s", machine, name, wait)
		r = c.WaitMainChatLauncher(ctx, machine, name, wait)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if r.Fit == MainChatFits {
		model, _ := params["model"].(string)
		if _, blocked := c.ModelQuotaUnavailableNow(ctx, machine, name, model); blocked {
			return "", i18n.Err("assistant-start.model_quota_unavailable", i18n.Args{"model": model})
		}
		return "", nil
	}
	if r.DiscoveryErr != nil {
		return "", r.DiscoveryErr
	}
	d, _ := c.host.Device(ctx, machine)
	where := textfmt.FirstNonEmpty(d.Name, machine)
	if len(fallbacks) == 0 {
		if r.refusal != nil {
			return "", r.refusal
		}
		return "", i18n.Err("assistant-start.launcher_no_substitute", i18n.Args{"launcher": name, "machine": where})
	}
	launchers := r.Launchers
	if !recovered && launchers == nil {
		// A non-transient managed-provider miss has no picker snapshot to reuse. This is not a post-deadline retry.
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		var err error
		if ctx.Value(InboxAssistantFitKey{}) == true {
			var picker []assistantwire.ConfiguredLauncher
			if picker, err = c.PickerLaunchers(WithLauncherRefresh(cctx), machine); err == nil {
				launchers, err = c.inboxLaunchersOf(cctx, machine, picker)
			}
		} else {
			launchers, err = c.AssistantLaunchers(WithLauncherRefresh(cctx), machine)
		}
		if err != nil {
			if r.refusal != nil {
				return "", r.refusal
			}
			return "", err
		}
	}
	kind := c.MainChatLauncherKind(ctx, machine, name)
	var from proto.Session // the session a message continues; a new conversation has none, nor a profile to keep
	if sid != "" {
		from, _ = c.host.Session(ctx, machine, sid)
	}
	to, left := c.mainChatInsteadFrom(ctx, d, name, kind, launchers, fallbacks, from.Launcher)
	model, _ := params["model"].(string)
	// An unreadable catalog normally keeps the requested model. A canceled request must never authorize a fallback.
	kept := to != "" && model != "" && c.LauncherHasModel(WithLauncherPurpose(ctx, "assistant"), machine, to, model)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if to == "" {
		if left != "" {
			return "", i18n.Err("assistant-start.launcher_substitute_leaves_profile", i18n.Args{"launcher": name, "machine": where, "to": left})
		}
		if r.refusal != nil {
			return "", r.refusal
		}
		return "", i18n.Err("assistant-start.launcher_no_substitute", i18n.Args{"launcher": name, "machine": where})
	}
	next := maps.Clone(params)
	next["launcher"] = to
	if !kept {
		delete(next, "model")
	}
	if picked {
		err = c.ApplyPickedModel(ctx, next)
	} else {
		err = c.ApplyModel(ctx, purpose, next)
	}
	if err != nil {
		return "", err
	}
	args := i18n.Args{"launcher": name, "machine": where, "to": to, "model": model}
	key := "assistant-start.launcher_swapped"
	if model != "" && !kept {
		key = "assistant-start.launcher_swapped_model"
	}
	note = i18n.T(c.host.Lang(ctx), key, args)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	clear(params)
	maps.Copy(params, next)
	c.host.Logf("[%s] resolved assistant launcher %s can't run it, using %s (model kept: %v)", machine, name, to, kept)
	LeaveLauncherNote(ctx, note)
	return note, nil
}

// LeaveLauncherNote puts note where withLauncherNote's caller reads it, if it asked.
func LeaveLauncherNote(ctx context.Context, note string) {
	if slot, ok := ctx.Value(launcherNoteKey{}).(*string); ok && note != "" {
		*slot = note
	}
}

type launcherNoteKey struct{}

// WithLauncherNote gives finishMainChatModel somewhere to leave its note (which launcher runs instead, and why) for
// the caller that answers the app: the start route and assistant.send_params, whose answers carry it as
// launcher_note for the app to show (#4659).
func WithLauncherNote(ctx context.Context) (context.Context, *string) {
	n := new(string)
	return context.WithValue(ctx, launcherNoteKey{}, n), n
}

// MainChatInstead chooses only from names, the resolved launcher's explicitly configured ordered substitutes. Every
// candidate must currently run Assistant on the machine, have the same agent kind, and have no failed health check.
// In particular, plain claude is not implicitly preferred or eligible. "" when no approved substitute fits.
func (c *Component) MainChatInstead(ctx context.Context, d assistantwire.Device, name, kind string, launchers []assistantwire.ConfiguredLauncher, names []string) string {
	to, _ := c.mainChatInsteadFrom(ctx, d, name, kind, launchers, names, "")
	return to
}

// mainChatInsteadFrom is MainChatInstead for a conversation whose session runs on from ("" for a new one): a substitute
// that would move it out of from's managed private profile (LeavesPrivateProfile) is passed over for the next, as the
// node would refuse every message on it (assistant_launcher_profile_switch). left is the first one passed over so.
func (c *Component) mainChatInsteadFrom(ctx context.Context, d assistantwire.Device, name, kind string, launchers []assistantwire.ConfiguredLauncher, names []string, from string) (to, left string) {
	if kind == "" {
		return "", "" // a disappeared launcher's kind is unknown: no substitute can be proven to be the same agent
	}
	for _, n := range names {
		if n == name || proto.IsExternalLauncher(n) {
			continue
		}
		i := slices.IndexFunc(launchers, func(l assistantwire.ConfiguredLauncher) bool { return l.Name == n })
		if i < 0 {
			continue
		}
		l := launchers[i]
		if l.Source == proto.ExternalLauncherSource || agentKind(cmp.Or(l.AgentType, l.Agent)) != kind {
			continue
		}
		if _, bad := c.LauncherUnusable(ctx, d.ID, n); bad {
			continue
		}
		if c.LeavesPrivateProfile(ctx, ModelPick{Launcher: from}, ModelPick{Launcher: n}) {
			left = cmp.Or(left, n)
			continue
		}
		return n, left
	}
	return "", left
}

// MainChatLauncherKind keeps the agent identity of a launcher that has just disappeared from discovery. The last
// successful per-machine snapshot is evidence, including an empty agent (the snapshot's Claude default). With no such
// evidence it returns "": a missing custom Codex alias must not become Claude merely because its catalog entry is gone.
func (c *Component) MainChatLauncherKind(ctx context.Context, machine, name string) string {
	if agent := c.LauncherAgent(WithUnhidden(ctx, name), machine, name); agent != "" {
		return agentKind(agent)
	}
	seen, _ := c.ZshrcLaunchersLastSeen(ctx)
	for _, m := range seen {
		if m.MachineID != machine {
			continue
		}
		for _, l := range m.Launchers {
			if l.Name == name {
				return agentKind(l.Agent)
			}
		}
	}
	return ""
}

// agentKind is the agent a launcher starts: claude when it names none. A gone launcher needs mainChatLauncherKind's
// positive evidence before this default applies.
func agentKind(agent string) string { return cmp.Or(agent, "claude") }

// MainChatRefusal says that launcher can't run the assistant on machine, for the user's language, and names instead
// when a launcher there declares it runs the assistant for that one (assistantFor; "" when none does).
func (c *Component) MainChatRefusal(ctx context.Context, machine, launcher, instead string) error {
	d, _ := c.host.Device(ctx, machine)
	args := i18n.Args{"launcher": launcher, "machine": textfmt.FirstNonEmpty(d.Name, machine), "instead": instead}
	if instead != "" {
		return i18n.Err("assistant-start.launcher_not_main_chat_instead", args)
	}
	return i18n.Err("assistant-start.launcher_not_main_chat", args)
}

// mainChatConfigRefusal says that launcher can't run the assistant on machine when validating settings changes,
// avoiding the send-message wording ("this message wasn't sent").
func (c *Component) mainChatConfigRefusal(ctx context.Context, machine, launcher, instead string) error {
	d, _ := c.host.Device(ctx, machine)
	args := i18n.Args{"launcher": launcher, "machine": textfmt.FirstNonEmpty(d.Name, machine), "instead": instead}
	if instead != "" {
		return i18n.Err("assistant-model_pick.err_not_main_chat_instead", args)
	}
	return i18n.Err("assistant-model_pick.err_not_main_chat", args)
}

// assistantFor is the launcher in fits (the main chat's list on a computer) that declares it runs the assistant for
// that computer's Agent launcher name (proto.Launcher.AssistantFor): integrations/grok's grok-chat for the Paseo provider
// grok when its companion was set up so. Only a declaration counts, never a likeness of names or agents: two launchers
// of one agent may run another account or gateway. The picker points name at it; nothing runs on it in name's place.
func assistantFor(fits []assistantwire.ConfiguredLauncher, name string) (assistantwire.ConfiguredLauncher, bool) {
	i := slices.IndexFunc(fits, func(f assistantwire.ConfiguredLauncher) bool {
		return f.Assistant && f.AssistantFor == name && f.Name != name
	})
	if i < 0 {
		return assistantwire.ConfiguredLauncher{}, false
	}
	return fits[i], true
}

// launcherLabel is the name people know l by: its display name (a runtime's or Paseo's for its provider) or its own;
// "" for none.
func launcherLabel(l assistantwire.ConfiguredLauncher) string { return cmp.Or(l.DisplayName, l.Name) }

// ---- what can't run the assistant's conversations, and why ----

// Why a launcher or provider is in the main chat picker's unavailable list (GET /api/v1/machines/{mid}/launchers?purpose=
// assistant, #5033), besides proto.CodeLauncherOutOfScope and proto.CodeLauncherOwnService.
const (
	unavailableAPIProtocol = "api_protocol"       // a direct API provider speaking Responses or Chat Completions, not Messages
	UnavailableNotMainChat = "not_main_chat"      // its agent or engine can't run the assistant (a Paseo provider, managed Codex…)
	UnavailableUnhealthy   = "launcher_unhealthy" // its latest health check on the computer failed (withHealth, #14535)
)

// UnavailableLauncher is one launcher or provider the main chat can't run on a machine, and why in the user's words.
type UnavailableLauncher struct {
	Name        string     `json:"name"`
	DisplayName string     `json:"display_name,omitempty"` // a Persona-managed provider's own name, or a runtime's for its provider ("" shows Name)
	Kind        string     `json:"kind"`                   // launcher | api
	Agent       string     `json:"agent,omitempty"`
	API         string     `json:"api,omitempty"` // a direct API provider's protocol: messages | responses | chat
	Code        string     `json:"code"`
	Reason      string     `json:"reason"`
	ResetsAt    *time.Time `json:"resets_at,omitempty"` // known subscription reset; unavailable entries remain unselectable
	Instead     string     `json:"instead,omitempty"`   // the launcher set up to run the assistant for this one here (assistantFor), by name
}

// mainChatUnavailable lists what the main chat's model panel shows as unavailable on machine, with why in lang: the
// machine's launchers (picker, pickerLaunchers) that can't run the assistant (fits, assistantLaunchersOf, are the ones
// that can), then Settings › Model providers' providers that can't run it here: a direct API that speaks Responses or
// Chat Completions, one whose agent can't, one out of the computer's device scope or skipping a computer with its
// own sign-in. Hidden launchers stay out, and so does a provider that would run here but is not listed for another
// reason (a failed health check, a list that has not come yet): nothing here refuses it.
func (c *Component) mainChatUnavailable(ctx context.Context, machine string, picker, fits []assistantwire.ConfiguredLauncher, lang i18n.Lang) []UnavailableLauncher {
	return c.purposeUnavailable(ctx, machine, "assistant", picker, fits, lang)
}

func (c *Component) purposeUnavailable(ctx context.Context, machine, purpose string, picker, fits []assistantwire.ConfiguredLauncher, lang i18n.Lang) []UnavailableLauncher {
	ctx = WithSettingsMemo(ctx)
	out := []UnavailableLauncher{}
	seen := map[string]bool{}
	for _, l := range fits {
		seen[l.Name] = true
	}
	for _, name := range c.HiddenLaunchers(ctx) {
		seen[name] = true
	}
	stored := c.StoredLaunchers(ctx)
	managed := func(name string) (StoredLauncher, bool) {
		i := slices.IndexFunc(stored, func(l StoredLauncher) bool { return l.Name == name })
		if i < 0 {
			return StoredLauncher{}, false
		}
		return stored[i], true
	}
	d, _ := c.host.Device(ctx, machine)
	where := textfmt.FirstNonEmpty(d.Name, machine)
	inboxOnly := purpose == PurposeAgent
	incompatCode := UnavailableNotMainChat
	incompatReason := i18n.T(lang, "assistant-model_pick.unavailable_not_main_chat", i18n.Args{"machine": where})
	if inboxOnly {
		incompatCode = proto.CodeLauncherIncompatible
		incompatReason = i18n.T(lang, "rpc-errors.inbox_launcher_unsupported")
	}
	for _, l := range picker {
		if seen[l.Name] {
			continue
		}
		seen[l.Name] = true
		// named as the picker names it: a runtime's provider by the runtime's name for it (#8261)
		u := UnavailableLauncher{Name: l.Name, DisplayName: l.DisplayName, Kind: "launcher", Agent: cmp.Or(l.AgentType, l.Agent), Code: incompatCode,
			Reason: incompatReason}
		if proto.IsExternalLauncher(l.Name) || l.Source == proto.ExternalLauncherSource {
			if l.External != nil {
				u.DisplayName = cmp.Or(l.External.Name, l.DisplayName)
			}
			if !inboxOnly {
				if err := c.externalLauncherRefusal(ctx, l.Launcher); err != nil {
					u.Reason = i18n.Localize(err, lang)
				}
			}
		}
		if m, ok := managed(l.Name); ok {
			u.DisplayName = m.DisplayName
		} else if !inboxOnly {
			if f, ok := assistantFor(fits, l.Name); ok { // the launcher set up to run the assistant for this one
				u.Instead = f.Name
				u.Reason = i18n.T(lang, "assistant-model_pick.unavailable_not_main_chat_instead", i18n.Args{"machine": where, "instead": launcherLabel(f)})
			}
		}
		out = append(out, u)
	}
	p, err := c.ModelPurposeDef(ctx, purpose)
	p.MachineID = "" // what the provider is, its scope apart: that is the next reason
	for _, l := range stored {
		if seen[l.Name] {
			continue
		}
		seen[l.Name] = true
		kind := cmp.Or(l.Kind, "launcher")
		u := UnavailableLauncher{Name: l.Name, DisplayName: l.DisplayName, Kind: kind, Agent: l.Agent}
		if kind == "api" {
			u.Agent, u.API = "", cmp.Or(l.API, "messages")
		}
		switch {
		case kind == "api" && !MessagesAPI(l.API):
			u.Code, u.Reason = unavailableAPIProtocol, apiProtocolText(lang, l.API)
		case err == nil && !c.ModelProviderCompatible(p, ModelProvider{ID: "launcher." + l.Name, Kind: kind, Agent: l.Agent, API: l.API}, stored):
			u.Code, u.Reason = incompatCode, incompatReason
		case c.ScopeReason(l, machine) != "":
			u.Code, u.Reason = proto.CodeLauncherOutOfScope, c.scopeText(ctx, lang, c.ScopeReason(l, machine), l, machine)
		case !c.UsableOn(ctx, l, machine): // its own-service rule, as the node said
			u.Code, u.Reason = proto.CodeLauncherOwnService, c.ownServiceErr(ctx, lang, l, machine).Error()
		default:
			continue
		}
		out = append(out, u)
	}
	return out
}

// ownServiceSkipped lists what New Agent's picker shows as unavailable on machine, with why in lang (#8109): the
// Persona-managed providers in the computer's scope that its own-service rule leaves out there, where the node said
// the harness has a service of its own. A provider added with the defaults (own_service skip) would otherwise just be
// missing from the picker on a computer where Claude Code is signed in. Those out of scope stay out (the scope is
// what the user chose for the provider), and so do hidden names, direct API connections (never in this picker) and
// what the picker lists already (a launcher of the computer's own by the same name).
func (s *Component) ownServiceSkipped(ctx context.Context, machine string, listed []assistantwire.ConfiguredLauncher, lang i18n.Lang) []UnavailableLauncher {
	hidden := s.HiddenLaunchers(ctx)
	out := []UnavailableLauncher{}
	for _, l := range s.StoredLaunchers(ctx) {
		if l.Kind == "api" || !l.SkipsOwnService() || slices.Contains(hidden, l.Name) ||
			slices.ContainsFunc(listed, func(c assistantwire.ConfiguredLauncher) bool { return c.Name == l.Name }) {
			continue
		}
		if s.ScopeReason(l, machine) != "" || s.UsableOn(ctx, l, machine) {
			continue
		}
		out = append(out, UnavailableLauncher{Name: l.Name, DisplayName: l.DisplayName, Kind: "launcher", Agent: l.Agent,
			Code: proto.CodeLauncherOwnService, Reason: s.ownServiceErr(ctx, lang, l, machine).Error()})
	}
	return out
}

// apiProtocolText says in lang why a direct API provider speaking api can't run the assistant's conversations.
func apiProtocolText(lang i18n.Lang, api string) string {
	switch api {
	case "responses":
		return i18n.T(lang, "assistant-model_pick.unavailable_api_responses")
	case "chat":
		return i18n.T(lang, "assistant-model_pick.unavailable_api_chat")
	}
	return i18n.T(lang, "assistant-model_pick.unavailable_api_other", i18n.Args{"api": api})
}
