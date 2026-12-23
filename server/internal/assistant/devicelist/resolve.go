package devicelist

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// DeviceFromSummary converts an in-process devices.Summary into an assistantwire.Device.
func DeviceFromSummary(m devices.Summary) assistantwire.Device {
	return assistantwire.Device{
		ID:             m.ID,
		Name:           m.Name,
		Kind:           m.Kind,
		SSHHost:        m.SSHHost,
		Home:           m.Home,
		DataDir:        m.DataDir,
		HomeReal:       m.HomeReal,
		Online:         m.Online,
		Reachable:      m.Reachable,
		RepoAdapters:   m.RepoAdapters,
		TodoCreationID: m.TodoCreationID,
	}
}

// IsInventoryTransient reports whether an inventory fetch failure is transient (such as a hub bus
// disconnect, RPC transport drop, or timeout) and must not be collapsed into a missing configuration.
func IsInventoryTransient(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, botcard.ErrDeviceInventoryUnavailable) ||
		errors.Is(err, bus.ErrOffline) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, rpc.ErrClosed) ||
		errors.Is(err, rpc.ErrNotSent) {
		return true
	}
	return botcard.IsInboundTransient(err)
}

// Find returns the device with the given ID from list, preserving any fetch error instead of
// collapsing a failed inventory query into a missing device.
func Find(list []assistantwire.Device, id string, fetchErr error) (assistantwire.Device, bool, error) {
	if fetchErr != nil {
		return assistantwire.Device{}, false, fetchErr
	}
	for _, d := range list {
		if d.ID == id {
			return d, true, nil
		}
	}
	return assistantwire.Device{}, false, nil
}

// Lookup resolves machine id preferring an online/reachable in-process device before falling back
// to the hub inventory. When the local summary exists but reports offline/unreachable, Lookup checks
// the hub inventory in case the machine is connected elsewhere and falls back to the local summary
// if the hub fetch fails or omits it. Hub inventory errors without a local match are preserved as
// botcard.ErrDeviceInventoryUnavailable instead of being swallowed into an empty list.
func Lookup(
	ctx context.Context,
	id string,
	local func(string) (devices.Summary, bool),
	fetch func(context.Context) ([]assistantwire.Device, error),
) (assistantwire.Device, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return assistantwire.Device{}, false, nil
	}
	var localDev assistantwire.Device
	localOK := false
	if local != nil {
		if m, ok := local(id); ok {
			localDev, localOK = DeviceFromSummary(m), true
			if localDev.Online || localDev.Reachable {
				return localDev, true, nil
			}
		}
	}
	if fetch == nil {
		return localDev, localOK, nil
	}
	list, err := fetch(ctx)
	for _, d := range list {
		if d.ID == id {
			return d, true, nil
		}
	}
	if localOK {
		return localDev, true, nil
	}
	if err != nil {
		return assistantwire.Device{}, false, fmt.Errorf("%w: %w", botcard.ErrDeviceInventoryUnavailable, err)
	}
	return assistantwire.Device{}, false, nil
}

// ResolveTargetMachine picks the target machine for a chat route while preserving explicit bindings
// and transient inventory errors.
//
// Rules:
//   - An explicit binding (explicitMachine != "") takes precedence over primaryMachine.
//   - Without an explicit binding, the route uses primaryMachine (matching startConversationOn).
//   - Transient inventory failures are returned verbatim (wrapped with ErrDeviceInventoryUnavailable),
//     never converted into ErrNoAssistantMachine.
func ResolveTargetMachine(
	ctx context.Context,
	explicitMachine, primaryMachine string,
	lookup func(context.Context, string) (assistantwire.Device, bool, error),
) (assistantwire.Device, error) {
	id := strings.TrimSpace(explicitMachine)
	if id == "" {
		id = strings.TrimSpace(primaryMachine)
	}
	if id == "" {
		return assistantwire.Device{}, botcard.ErrNoAssistantMachine
	}
	d, ok, err := lookup(ctx, id)
	if err != nil {
		return assistantwire.Device{}, err
	}
	if !ok {
		return assistantwire.Device{}, botcard.ErrNoAssistantMachine
	}
	return d, nil
}

// FormatUndeliveredAlert formats a low-noise structured alert for the owner and main conversation
// when an inbound Lark message could not be delivered after recovery and retries.
func FormatUndeliveredAlert(lang i18n.Lang, chatID, threadID, messageID, space, code string) (title, body string) {
	title = i18n.T(lang, "assistant-feishu.undelivered_alert_title")
	body = i18n.T(lang, "assistant-feishu.undelivered_alert_body", i18n.Args{
		"chat_id":    cmp.Or(strings.TrimSpace(chatID), "-"),
		"thread_id":  cmp.Or(strings.TrimSpace(threadID), "-"),
		"message_id": cmp.Or(strings.TrimSpace(messageID), "-"),
		"space":      cmp.Or(strings.TrimSpace(space), "-"),
		"code":       cmp.Or(strings.TrimSpace(code), "delivery_failed"),
	})
	return title, body
}

// PickChannelStartMachine chooses the starting machine for an inbound channel message from explicit
// or candidate machine preferences, preferring a reachable explicit machine or a recommended candidate.
func PickChannelStartMachine(
	devices []assistantwire.Device,
	requested string,
	candidatesList []string,
	named func([]assistantwire.Device, string) (assistantwire.Device, bool),
	dedicated func(string) bool,
	managed func(string) bool,
	recommend func(func(assistantwire.Device) bool) (assistantwire.Device, bool),
) string {
	if id := strings.TrimSpace(requested); id != "" {
		if machine, found := named(devices, id); found && machine.Reachable {
			return machine.ID
		}
	}
	candidates := make(map[string]bool, len(candidatesList))
	var unmeasured string
	for _, raw := range candidatesList {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		machine, found := named(devices, id)
		if !found || !machine.Reachable || (dedicated != nil && dedicated(machine.ID)) {
			continue
		}
		candidates[machine.ID] = true
		if managed != nil && !managed(machine.ID) && unmeasured == "" {
			unmeasured = machine.ID
		}
	}
	if len(candidates) > 0 && recommend != nil {
		if machine, found := recommend(func(d assistantwire.Device) bool { return candidates[d.ID] }); found {
			return machine.ID
		}
	}
	return unmeasured
}

// CheckAgentTarget returns a localized user-facing error if sess cannot accept an inbound chat turn.
func CheckAgentTarget(l i18n.Lang, sess proto.Session, stopped bool) error {
	if sess.SourceKind != "" && (sess.Capabilities == nil || !sess.Capabilities.Send) {
		return botcard.WrapUserError("agent_read_only", i18n.T(l, "assistant-feishu.agent_read_only", i18n.Args{"reason": sess.ReadOnlyReason}))
	}
	if stopped { // read-only (#4754)
		return botcard.WrapUserError("agent_stopped", i18n.T(l, "assistant-feishu.agent_stopped"))
	}
	return nil
}

// HubConnected reports whether hub's optional Connected() probe is currently connected (default true).
func HubConnected(hub any) bool {
	if c, ok := hub.(interface{ Connected() bool }); ok {
		return c.Connected()
	}
	return true
}

// WaitHubConnected blocks on hub's optional WaitConnected(ctx) probe until connected or ctx ends.
func WaitHubConnected(ctx context.Context, hub any) error {
	if w, ok := hub.(interface{ WaitConnected(context.Context) error }); ok {
		return w.WaitConnected(ctx)
	}
	return nil
}

// AlertUndelivered formats and dispatches a structured owner alert for an undelivered inbound message.
func AlertUndelivered(
	lang i18n.Lang,
	main, chatID, threadID, messageID, space, code string,
	redact bool,
	logf func(string, ...any),
	appendFeed func(body string) error,
	push func(title, body string),
) {
	if space != "" && redact {
		space = ""
	}
	title, body := FormatUndeliveredAlert(lang, chatID, threadID, messageID, space, code)
	if logf != nil {
		logf("bots: undelivered alert: chat=%s thread=%s message=%s space=%s code=%s", chatID, threadID, messageID, space, code)
	}
	if main == "" {
		return
	}
	if appendFeed != nil {
		if err := appendFeed(body); err != nil && logf != nil {
			logf("bots: undelivered alert feed: %v", err)
		}
	}
	if push != nil {
		push(title, body)
	}
}

// ParseExtensionTrackKinds decodes extension-contributed track kinds JSON and invokes visit for each
// non-reserved valid slug. It returns false if decoding fails.
func ParseExtensionTrackKinds(
	raw []byte,
	reserved []string,
	validSlug func(string) bool,
	logf func(string, ...any),
	visit func(id, title, owner string, cfg assistantwire.TrackKindConfig),
) bool {
	var items []struct {
		ID     string                        `json:"id"`
		Title  string                        `json:"title"`
		Config assistantwire.TrackKindConfig `json:"config"`
		// Extension is the extension contributing the kind, as the hub knows it (extmgr/track_kinds.go).
		Extension string `json:"extension"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		if logf != nil {
			logf("track kinds: extensions: %v", err)
		}
		return false
	}
	for _, item := range items {
		if !validSlug(item.ID) || slices.Contains(reserved, item.ID) {
			if logf != nil {
				logf("track kinds: extension kind %q is reserved or invalid", item.ID)
			}
			continue
		}
		visit(item.ID, item.Title, item.Extension, item.Config)
	}
	return true
}

// ExtensionTrackKindInstallations indexes the manager-supplied installation generation of extension track kinds by
// contributing extension and kind id. The manifest never supplies these fields; a missing entry leaves a new track
// unbound and therefore denied to space tools and extension-origin session actions.
func ExtensionTrackKindInstallations(raw []byte) map[string]string {
	var items []struct {
		ID           string `json:"id"`
		Extension    string `json:"extension"`
		Installation string `json:"installation"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	out := make(map[string]string, len(items))
	for _, item := range items {
		out[item.Extension+"/"+item.ID] = item.Installation
	}
	return out
}
