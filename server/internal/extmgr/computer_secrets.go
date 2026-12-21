package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/protectedapps"
	"github.com/nwverse/persona/server/internal/proto"
)

// Secret fills in computer_run (docs/extensions/secret-providers.md "Filling an app", #20352): run_steps whose
// type_text / set_value steps give {"secret": "op://…"} (with otp: true for a one-time code) instead of the text.
// Before anything is read:
//   - The call gives steps, not a script (a script cannot take references), names the app (not a pid or window), and
//     the Mac runs Cua Driver. The app is one Cua Driver knows (its bundle id is what the card and the Always rule
//     name), not a browser (browser_run fills pages, checking the site) and not a terminal, a password manager or
//     settings (askedEveryTime).
//   - The assistant's side says the computer can take them (Options.SecretFillReady), its node announces
//     computer_secret_fill, and each provider describes its item anew (fillFacts).
//   - The hand-off card names the computer, the app and each item, or Always rules per item, app and computer in a
//     turn the user sent themselves. It stands for the app approval the call would otherwise ask.
//
// Then each value is resolved (purpose fill, recorded on its provider), staged on the Mac's node as a browser fill's
// are (stageFill), and run_steps carries the ticket alone. The node holds the steps to the rules of node/computer_fill.go
// (targets by role and name in that app only, a password only into a field its probe proved to be a password field,
// no shortcuts, drags or value checks), puts the values in, and hides them in what comes back.

// computerFillApp is how an Always rule and the provider's record name an app: app://<bundle id>.
func computerFillApp(bundleID string) string { return "app://" + strings.ToLower(bundleID) }

// browserBundles start the bundle ids of browsers: a page is filled with browser_run, which checks its site.
var browserBundles = []string{
	"com.apple.safari", "com.google.chrome", "org.chromium.", "com.microsoft.edgemac", "com.brave.browser",
	"company.thebrowser.", "org.mozilla.", "com.operasoftware.", "com.vivaldi.", "app.zen-browser.", "com.kagi.kagimacos",
	"com.duckduckgo.macos.browser", "ai.perplexity.comet", "com.openai.atlas",
}

func isBrowserApp(bundleID string) bool {
	id := strings.ToLower(bundleID)
	return slices.ContainsFunc(browserBundles, func(p string) bool { return strings.HasPrefix(id, p) })
}

// stepSecretRefs are the references steps give as {"secret": …} in a step's arguments, in the order they first
// appear; an error when one is not a string.
func stepSecretRefs(steps json.RawMessage) ([]string, error) {
	if len(steps) == 0 {
		return nil, nil
	}
	var list []map[string]json.RawMessage
	if json.Unmarshal(steps, &list) != nil {
		return nil, nil // not steps Persona can read: Cua Driver says what is wrong
	}
	var refs []string
	for i, step := range list {
		for k, raw := range step {
			switch k {
			case "tool", "wait_for", "expect", "timeout_ms":
				continue
			}
			var args map[string]json.RawMessage
			if json.Unmarshal(raw, &args) != nil {
				continue
			}
			secret, ok := args["secret"]
			if !ok {
				continue
			}
			var ref string
			if json.Unmarshal(secret, &ref) != nil || strings.TrimSpace(ref) == "" {
				return nil, fmt.Errorf("step %d: secret is a reference such as \"op://vault/item/field\"", i+1)
			}
			if !slices.Contains(refs, ref) {
				refs = append(refs, ref)
			}
		}
	}
	return refs, nil
}

// computerFillCapable: m's node fills run_steps' secrets (nodeproto.ComputerSecretFill).
func (m *Machine) computerFillCapable() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.info.Protocol > 0 && slices.Contains(m.info.Capabilities, nodeproto.ComputerSecretFill)
}

// computerFillCall is computer_run's arguments for a call that fills.
type computerFillCall struct {
	app      string
	pid, win int
	steps    json.RawMessage
	observe  json.RawMessage
	delay    int
}

// callComputerWithSecrets is computer_run for steps that fill references (refs, in order).
func (h *Manager) callComputerWithSecrets(ctx context.Context, m *Machine, sessionID string, c computerFillCall, refs []string) proto.ToolResult {
	fail := func(format string, args ...any) proto.ToolResult {
		return proto.TextResult("Nothing was filled: "+fmt.Sprintf(format, args...), true)
	}
	switch {
	case len(refs) > proto.SecretFillMost:
		return fail("a call fills at most %d references", proto.SecretFillMost)
	case h.callBackend(m) == "lcu":
		return fail("secrets are filled through Cua Driver; %s's computer-use backend is LCU", m.name())
	case c.pid != 0 || c.win != 0:
		return fail("name the app (app), not a process or window: a call that fills runs in the app's frontmost window")
	case strings.TrimSpace(c.app) == "":
		return fail("name the app the fields are in (app)")
	case h.opts.SecretFillReady == nil || h.opts.ApproveSecretFill == nil || h.extensions == nil:
		return fail("this manager cannot fill secrets")
	}
	if err := h.opts.SecretFillReady(ctx, m.cfg.ID); err != nil {
		return fail("%v", err)
	}
	if !m.computerFillCapable() {
		return fail("%s's Persona Link is older than filling apps: update it first", m.name())
	}
	app := h.appsOn(ctx, m, []string{c.app}, nil)[0]
	switch {
	case strings.HasPrefix(app.BundleID, "name:"):
		return fail("Cua Driver on %s does not know an app %q: name it as computer_state lists it (open it first)", m.name(), clip(c.app, 80))
	case isBrowserApp(app.BundleID):
		return fail("%s is a browser: fill a page with browser_run, which checks the page's site against the item", app.Name)
	case askedEveryTime(app) || protectedapps.IsSensitiveApp(app.BundleID, app.Name):
		return fail("Persona does not fill secrets into %s", app.Name)
	}
	facts := make([]fillFact, 0, len(refs))
	for _, ref := range refs {
		f, err := h.extensions.fillFacts(ctx, ref)
		if err != nil {
			return fail("%s: %s", fillField(ref), secretText(err, h.userLang()))
		}
		facts = append(facts, f)
	}
	where := computerFillApp(app.BundleID)
	card := proto.SecretHandoffInput{Agent: app.Name, MachineName: m.name(), App: app.Name, AppID: proto.AppBundleID(app.BundleID)}
	items := make([]string, 0, len(facts))
	for _, f := range facts {
		if it := fillItem(f.ref); !slices.Contains(items, it) {
			items = append(items, it)
		}
		card.Variables = append(card.Variables, proto.SecretHandoffVariable{Name: fillField(f.ref), Provider: f.prov.Extension,
			ProviderName: f.prov.Name, Title: f.words})
	}
	by := h.assistantAsker(sessionID, m.cfg.ID)
	approvedBy, answer, err := h.opts.ApproveSecretFill(ctx, by.machine, by.session, m.cfg.ID, where, items, card)
	if err != nil {
		return fail("%v", err)
	}
	if approvedBy == "" {
		return proto.TextResult(answer, true)
	}
	session := cuaConversationLabel(sessionID)
	in := map[string]any{"app": app.BundleID, "steps": c.steps}
	if len(c.observe) > 0 {
		in["observe"] = c.observe
	}
	if c.delay > 0 {
		in["delay_ms"] = c.delay
	}
	// The card may have waited minutes: the Mac is looked at again (an app it must never operate in front now), and
	// the conversation's Cua Driver session started again if it lapsed, so the call that carries the ticket (one use)
	// runs once.
	raw, _ := json.Marshal(in)
	if v := h.protectedLook(ctx, m, nil).Check(m.name(), "run_steps", raw); v.Why != "" {
		h.logf("[%s] computer_run fill refused (%s): %s", m.cfg.ID, v.Rule, v.App)
		return proto.TextResult(v.Why, true)
	}
	if _, err := h.computerCall(ctx, m, session, sessionID, "list_windows", map[string]any{"app": app.BundleID}); err != nil {
		return fail("%v", err)
	}
	values := make([][]byte, 0, len(facts))
	defer func() {
		for _, v := range values {
			clear(v)
		}
	}()
	for _, f := range facts {
		if p, ok := h.SecretProviderOf(f.ref); !ok || p.Extension != f.prov.Extension {
			return fail("%s: its provider changed since the card", fillName(f))
		}
		v, err := h.ResolveSecret(ctx, f.ref, wire.SecretPurpose{Kind: proto.SecretFillPurpose, ID: where, Machine: m.cfg.ID}, approvedBy)
		if err != nil {
			return fail("%s could not be read after the approval: %s", fillName(f), secretText(err, h.userLang()))
		}
		b := []byte(v)
		if len(b) > proto.SecretFillValueMost || !utf8.Valid(b) || strings.ContainsRune(v, 0) {
			clear(b)
			return fail("%s is not text Persona can fill", fillName(f))
		}
		values = append(values, b)
	}
	ticket, err := h.stageFill(ctx, m, values)
	if err != nil {
		return fail("the values could not be handed to %s: %v", m.name(), err)
	}
	sec := proto.ComputerSecretFill{Ticket: ticket, App: proto.AppBundleID(app.BundleID)}
	for _, f := range facts {
		sec.Items = append(sec.Items, proto.BrowserSecretItem{Ref: f.ref, Kind: f.kind})
	}
	start := time.Now()
	res, callErr := h.computerCallWith(ctx, m, session, sessionID, "run_steps", in, map[string]any{"secrets": sec})
	h.logf("[%s] computer_run for %s with %d secret reference(s) in %s: %v, %s", m.cfg.ID, convID(sessionID), len(facts),
		app.BundleID, time.Since(start).Round(time.Millisecond), map[bool]string{true: "failed", false: "ok"}[callErr != nil])
	if callErr != nil {
		return proto.TextResult(callErr.Error(), true)
	}
	return computerResult(res)
}
