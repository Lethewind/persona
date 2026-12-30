package hub

import (
	"cmp"
	"encoding/json"
	"math/rand/v2"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/hub/push/headsetalert"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/hub/sessioncache"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// clientMeta is what a client says about itself in client_hello. A zero value is a legacy iOS client.
// All access is protected by client.mu; identity here never replaces the authenticated device or role.
type clientMeta struct {
	DeviceID       string          `json:"device_id"`
	Instance       string          `json:"instance"`
	Platform       string          `json:"platform"`
	Channel        string          `json:"channel,omitempty"`
	FormFactor     string          `json:"device_form_factor"`
	Version        string          `json:"version"`
	Build          json.RawMessage `json:"build"`
	ClientProtocol int             `json:"client_protocol"`
	MinHubProtocol int             `json:"min_hub_protocol"`
	// Locale: the interface language the client shows (zh-Hans / en / ja, docs/protocol/i18n.md); kept when a later hello omits it.
	Locale string `json:"locale"`
	OS     struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		SDK     int    `json:"sdk"`
	} `json:"os"`
	features   map[string]bool
	notifyHold *pushburst.HelloBuffer // protected by Hub.mu during negotiation
	heartbeat  heartbeatConfig
	updates    chan heartbeatConfig
	done       <-chan struct{}
}

func (meta *clientMeta) fillVersion(previous clientMeta) {
	meta.Platform = cmp.Or(meta.Platform, previous.Platform)
	meta.Channel = cmp.Or(meta.Channel, previous.Channel)
	meta.FormFactor = cmp.Or(meta.FormFactor, previous.FormFactor)
	meta.Version = cmp.Or(meta.Version, previous.Version)
	meta.ClientProtocol = cmp.Or(meta.ClientProtocol, previous.ClientProtocol)
	meta.MinHubProtocol = cmp.Or(meta.MinHubProtocol, previous.MinHubProtocol)
	if len(meta.Build) == 0 && !strings.Contains(meta.Version, "+") {
		meta.Build = previous.Build
	}
}

func (client requestClient) socketMeta(done <-chan struct{}) clientMeta {
	meta := clientMeta{Platform: client.Platform, Channel: client.Channel, Version: client.Version, ClientProtocol: client.ClientProtocol,
		MinHubProtocol: client.MinHubProtocol, updates: make(chan heartbeatConfig, 1), done: done}
	if client.Build > 0 {
		meta.Build = json.RawMessage(strconv.FormatInt(client.Build, 10))
	}
	return meta
}

type heartbeatConfig struct {
	Interval    int `json:"interval"`
	PongTimeout int `json:"pong_timeout"`
	negotiated  bool
}

func defaultHeartbeat() heartbeatConfig {
	return heartbeatConfig{Interval: 20, PongTimeout: 15}
}

// has reports whether the client declared a capability in client_hello.
func (c *client) has(feature string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.meta.features[feature]
}

// isHeadset: an XR headset that reports whether it is worn (hub/push/headsetalert).
func (c *client) isHeadset() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.meta.features[headsetalert.Feature] && headsetalert.IsHeadset(c.meta.FormFactor)
}

// wants reports whether the client asked for feature on the WebSocket URL (?features=) or in client_hello: the
// check for opt-in events (toSubscribersWith). The older capabilities keep their own (has, client.delta).
func (c *client) wants(feature string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.urlFeatures[feature] || c.meta.features[feature]
}

// osName reports the client's OS name from client_hello (e.g. "iOS", "iPadOS").
func (c *client) osName() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.TrimSpace(c.meta.OS.Name)
}

// helloProtocolRejection is the single post-handshake fail-closed floor re-check. The handshake
// headers already admitted the socket, but fillVersion lets an explicit nonzero hello value
// override the seeded handshake value, so a downgrade hidden in client_hello must be caught here
// before c.meta is replaced or the app is recorded in client_apps. It applies to the same
// admission-constrained roles as admitClient; link/peer/extension keep their own negotiation.
// Direct unit callers have no live connection (c.conn == nil) and keep normal metadata handling.
func (h *Hub) helloProtocolRejection(c *client, meta clientMeta) (string, error) {
	if c.conn == nil || compat.ProtocolExemptRole(c.role) {
		return "", nil
	}
	build := compat.ParseClientBuild(buildText(meta.Build))
	channel := compat.ParseClientChannel(meta.Channel)
	// No effective floor declaration means no explicit override to re-check; the handshake already enforced presence.
	if meta.ClientProtocol == 0 && meta.MinHubProtocol == 0 && build == 0 {
		return "", nil
	}
	return requestClient{
		Platform:       meta.Platform,
		Channel:        channel,
		Build:          build,
		ClientProtocol: meta.ClientProtocol,
		MinHubProtocol: meta.MinHubProtocol,
	}.incompatibility(h.admissionPolicy())
}

func (h *Hub) onClientHello(c *client, data []byte) {
	var msg struct {
		clientMeta
		Features  []string `json:"features"`
		Heartbeat *struct {
			Interval    *int `json:"interval"`
			PongTimeout *int `json:"pong_timeout"`
		} `json:"heartbeat"`
	}
	if json.Unmarshal(data, &msg) != nil {
		return
	}
	wasElicitation := c.has("elicitation")
	wasApprovalMirrors := c.wants(featureApprovalMirrors)
	wasDesktopsLink := c.wants(featureDesktopsLink)
	wasLiveTools := c.wants(proto.FeatureSessionLiveTools)
	wasCounts := c.wants(proto.FeatureCountsView)
	wasLang := c.lang()
	h.mu.Lock()
	c.mu.Lock()
	hb := c.meta.heartbeat
	if hb.Interval == 0 {
		hb = defaultHeartbeat()
	}
	if msg.Heartbeat != nil {
		if msg.Heartbeat.Interval != nil {
			interval := max(10, min(900, *msg.Heartbeat.Interval))
			// Choose once per negotiation so the ack is the exact timer interval, in whole seconds.
			spread := min(interval-10, interval/10)
			hb.Interval = interval - rand.IntN(spread+1)
		}
		if msg.Heartbeat.PongTimeout != nil {
			hb.PongTimeout = max(5, min(60, *msg.Heartbeat.PongTimeout))
		}
		hb.negotiated = true
	}
	msg.features = make(map[string]bool, len(msg.Features))
	for _, f := range msg.Features {
		msg.features[f] = true
	}
	msg.heartbeat, msg.updates, msg.done = hb, c.meta.updates, c.meta.done
	msg.fillVersion(c.meta)
	if !i18n.Valid(i18n.Lang(msg.Locale)) {
		msg.Locale = c.meta.Locale
	}
	if code, reason := h.helloProtocolRejection(c, msg.clientMeta); code != "" {
		c.mu.Unlock()
		h.mu.Unlock()
		h.rejectClientHello(c, code, reason)
		return
	}
	c.canonicalContracts.Store(msg.features[compat.Feature])
	if c.role != roleReadOnly && c.role != roleScoped && msg.features["ws_notify"] {
		msg.notifyHold = pushburst.NewHelloBuffer(notifyRingMax)
	}
	c.meta = msg.clientMeta
	c.mu.Unlock()
	ring := h.rememberNotify(c, msg.features)
	var osChanged bool
	if osName := strings.TrimSpace(msg.OS.Name); osName != "" && c.device != "" && !strings.HasPrefix(c.device, "pair_") {
		osChanged = h.clientOS[c.device] != osName
		putEntry(&h.clientOS, c.device, osName)
		if c.phonePhysical {
			h.phoneReadyLocked(c, msg.Platform)
		}
	}
	h.mu.Unlock()
	if osChanged {
		h.phoneToolsChanged()
	}
	// The initial snapshot can precede client_hello. Refresh only affected
	// lists on a locale change, after releasing the client and hub locks.
	if lang := c.lang(); lang != wasLang && !c.listMode && (c.role == roleFull || c.role == roleReadOnly) {
		for _, m := range h.machinesNow() {
			if sessioncache.AttentionChanged(m.keptSessions(), wasLang, lang) {
				h.snapshotSessions(c, m)
			}
		}
	}
	if c.role != roleReadOnly {
		// Last, after the cards it can now answer: the notify events kept while it had no ws_notify socket (notifyring.go).
		defer h.replayNotifyRing(c, ring, msg.features)
		go h.fleetClientsChanged() // its features (elicitation) count now (fleet_link.go)
		h.noteClientApp(c)         // its version, for the assistant (client_apps.go)
		if c.role == roleFull && c.hub != nil {
			// Only this device changing its language changes the user's (locale.go); an invalid one changes nothing.
			c.hub.noteUserLang(deviceLangKey(c, msg.clientMeta), i18n.Lang(msg.Locale))
		}
		if c.role == roleFull && wasLang != c.lang() {
			c.sendJSON(proto.NewMachinesEvent(localizedMachines(c.lang(), h.machineList())))
		}
		if !wasElicitation && c.has("elicitation") {
			defer h.sendPendingInteractions(c, true)
		}
		if wasDesktopsLink != c.wants(featureDesktopsLink) {
			// The list it has left the Persona Link desktops out, or holds ones it will not hear end.
			defer h.sendDesktops(c)
		}
		if !wasLiveTools && c.wants(proto.FeatureSessionLiveTools) {
			// The hello may follow a subscribe. Send the ack before replaying any current snapshots.
			defer h.replaySubscribedLiveTools(c)
		}
	}
	if !wasApprovalMirrors && c.wants(featureApprovalMirrors) {
		defer h.sendPendingMirrorInteractions(c)
	}
	if !wasCounts && c.wants(proto.FeatureCountsView) {
		defer h.sendCountsViews(c) // the views kept so far; the new ones follow (counts_view.go)
	}
	h.featuresChanged() // it may listen only now
	c.helloAck(hb)
}

func (c *client) helloAck(hb heartbeatConfig) {
	c.mu.Lock()
	updates, done := c.meta.updates, c.meta.done
	c.mu.Unlock()
	if updates == nil {
		c.sendJSON(heartbeatAck{Heartbeat: hb, Type: "client_hello_ack"})
		return
	}
	// Only the app reader negotiates. Reserve the ack's place among ordinary
	// frames so the writer applies these settings at that point.
	select {
	case updates <- hb:
	case <-done:
		return
	}
	select {
	case c.out <- heartbeatMarker[:]:
	case <-done:
	}
}

// onAppPing echoes a string id, including an empty string, without interpreting it.
func (h *Hub) onAppPing(c *client, data []byte) {
	var msg struct {
		ID *string `json:"id"`
	}
	if json.Unmarshal(data, &msg) != nil || msg.ID == nil {
		return
	}
	c.sendJSON(map[string]any{"type": "pong", "id": *msg.ID})
}
