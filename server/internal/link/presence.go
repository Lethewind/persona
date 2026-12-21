package link

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/linkwire"
)

// Each node connection uses a separate WebSocket under the hub's base URL.
const (
	Path       = "/api/v1/link"
	StreamPath = "/api/v1/link/stream"
)

// StreamCompression negotiates independent deflate messages so idle streams release their windows.
const StreamCompression = websocket.CompressionNoContextTakeover

// Close codes on the link besides the standard ones (1001: the hub is stopping).
const (
	CloseReplaced websocket.StatusCode = 4001 // a newer link of the same machine took over
	CloseRevoked  websocket.StatusCode = 4002 // its credential was revoked
	CloseRefused  websocket.StatusCode = 4003 // the hello did not match the credential
)

// Heartbeat defaults apply until the peer negotiates its own timings.
const (
	PingEvery   = 10 * time.Second
	PingTimeout = 5 * time.Second
)

// Bounds shared by both ends of the heartbeat negotiation.
const (
	MinPing = 50 * time.Millisecond
	MaxPing = 10 * time.Minute
)

// PingTimes clamps two positive durations to the supported range.
func PingTimes(every, timeout time.Duration) (time.Duration, time.Duration, bool) {
	if every <= 0 || timeout <= 0 {
		return 0, 0, false
	}
	return min(max(every, MinPing), MaxPing), min(max(timeout, MinPing), MaxPing), true
}

// PingTimesMS clamps wire milliseconds before converting to durations to avoid overflow.
func PingTimesMS(every, timeout int64) (time.Duration, time.Duration, bool) {
	ms := func(n int64) time.Duration {
		return time.Duration(min(max(n, 0), MaxPing.Milliseconds())) * time.Millisecond
	}
	return PingTimes(ms(every), ms(timeout))
}

// Message is one JSON message on the link.
type Message struct {
	Type string `json:"type"` // hello | endpoints | node | open | open_failed | rename | renamed | attention | presence | rang
	// hello (persona-link → hub, the first message): which machine, which build, and the hub URL it went to.
	Machine  string   `json:"machine,omitempty"`
	Version  string   `json:"version,omitempty"`
	Address  string   `json:"address,omitempty"`
	Features []string `json:"features,omitempty"` // Omitted by peers predating feature negotiation
	// attention (hub → persona-link): the "Needs you" summary, to links whose hello listed FeatureAttention.
	Attention     *Attention `json:"attention,omitempty"`
	Endpoints     []Endpoint `json:"endpoints,omitempty"` // The hub advertises routes and optionally identifies its mesh
	FP            string     `json:"fp,omitempty"`        // The hub's active SPKI pin (endpoints)
	FPNext        string     `json:"fp_next,omitempty"`   // The hub's staged next SPKI pin during smooth rotation (endpoints)
	HubName       string     `json:"hub_name,omitempty"`
	MeshHubs      int        `json:"mesh_hubs,omitempty"`
	PingMS        int        `json:"ping_ms,omitempty"` // Omitted heartbeat fields retain the local defaults
	PingTimeoutMS int        `json:"ping_timeout_ms,omitempty"`
	Pending       bool       `json:"pending,omitempty"`      // cleared when the hub confirms this computer
	MachineName   string     `json:"machine_name,omitempty"` // Endpoints and rename responses supply the display name. A rename request may clear it
	Code          string     `json:"code,omitempty"`         // renamed: why the hub did not take the name, as a code (RenameCode*)
	Online        bool       `json:"online,omitempty"`       // node (hub → persona-link): whether the hub got through to the resident node
	ID            string     `json:"id,omitempty"`           // correlates stream opens and renames with their replies
	Error         string     `json:"error,omitempty"`        // open_failed, node, renamed: why not
	Active        bool       `json:"active,omitempty"`       // Presence TTL is the remaining validity of an active report in milliseconds
	Notifies      bool       `json:"notifies,omitempty"`
	TTLMS         int64      `json:"ttl_ms,omitempty"`
	InteractionID string     `json:"interaction_id,omitempty"` // The app acknowledges delivery using the advertised interaction ID
	// Via (endpoints): the hub's entry hubs now (Config.Via), empty when it has none; nil from a hub or manager that does
	// not say, which leaves the saved ones as they are.
	Via *[]Entry `json:"via,omitempty"`
}

// Peers advertise attention before exchanging full snapshots.
const (
	FeatureAttention       = "attention"
	ConnectorAttentionPath = "/api/v1/connector/attention"
	AttentionBodyMax       = 64 << 10
	AttentionMaxItems      = linkwire.AttentionMaxItems
)

// Attention is the manager's snapshot for this computer.
type Attention = linkwire.Attention

// AttentionItem is one agent in the snapshot.
type AttentionItem = linkwire.AttentionItem

// The menu bar app sends presence and notification receipts for phone notification routing.

// PresenceTTL expires an active report unless the app refreshes it.
const PresenceTTL = 2 * time.Minute

// Presence is one presence line of the app's.
type Presence struct {
	Active   bool `json:"active"`
	Notifies bool `json:"notifies"`
}

// PresenceInfo carries the remaining validity of an active report.
type PresenceInfo struct {
	Active   bool  `json:"active"`
	Notifies bool  `json:"notifies"`
	TTLMS    int64 `json:"ttl_ms"`
}

// ParsePresenceLine reads the app's presence envelope.
func ParsePresenceLine(line []byte) (Presence, bool) {
	var l struct {
		Presence *Presence `json:"presence"`
	}
	if json.Unmarshal(line, &l) != nil || l.Presence == nil {
		return Presence{}, false
	}
	return *l.Presence, true
}

// PresenceBox buffers the latest report and coalesces notifications to its reader.
type PresenceBox struct {
	mu   sync.Mutex
	p    Presence
	at   time.Time
	poke chan struct{}
}

func NewPresenceBox() *PresenceBox { return &PresenceBox{poke: make(chan struct{}, 1)} }

// Set refreshes the timestamp even when the presence flags match.
func (b *PresenceBox) Set(p Presence, now time.Time) {
	b.mu.Lock()
	b.p, b.at = p, now
	b.mu.Unlock()
	trySend(b.poke, struct{}{})
}

// Latest reports an expired active presence as inactive and preserves notification capability.
func (b *PresenceBox) Latest(now time.Time) (PresenceInfo, bool) {
	if b == nil {
		return PresenceInfo{}, false
	}
	b.mu.Lock()
	p, at := b.p, b.at
	b.mu.Unlock()
	if at.IsZero() {
		return PresenceInfo{}, false
	}
	left := PresenceTTL - now.Sub(at)
	if !p.Active || left < time.Millisecond { // ttl_ms is whole milliseconds, and an active one never says 0
		return PresenceInfo{Notifies: p.Notifies}, true
	}
	return PresenceInfo{Active: true, Notifies: p.Notifies, TTLMS: left.Milliseconds()}, true
}

// Poked receives once after each Set (a run of them may be one).
func (b *PresenceBox) Poked() <-chan struct{} { return b.poke }

// Confirm identifies a delivered card notification and its Link generation.
type Confirm struct {
	Card string
	Conn uint64
}

// ParseRangLine requires both a card ID and a connection generation.
func ParseRangLine(line []byte) (Confirm, bool) {
	var l struct {
		Rang *struct {
			InteractionID string `json:"interaction_id"`
			Conn          uint64 `json:"conn"`
		} `json:"rang"`
	}
	if json.Unmarshal(line, &l) != nil || l.Rang == nil || l.Rang.InteractionID == "" || l.Rang.Conn == 0 {
		return Confirm{}, false
	}
	return Confirm{Card: l.Rang.InteractionID, Conn: l.Rang.Conn}, true
}

// Confirms buffers delivery receipts. Overflow leaves the phone eligible for notification.
type Confirms struct{ ch chan Confirm }

func NewConfirms() *Confirms { return &Confirms{ch: make(chan Confirm, 64)} }

// Push queues c for the link.
func (q *Confirms) Push(c Confirm) {
	trySend(q.ch, c)
}

// C receives the queued confirmations.
func (q *Confirms) C() <-chan Confirm { return q.ch }

// trySend coalesces a wake or drops a receipt when its bounded queue is full.
func trySend[T any](ch chan<- T, value T) {
	select {
	case ch <- value:
	default:
	}
}

// SavedStatus is the last published status with its process identity and update time.
type SavedStatus struct {
	Status
	PID     int       `json:"pid"`
	Version string    `json:"version,omitempty"`
	Updated time.Time `json:"updated"`
}

// StatusPath is where the persona-link of the link.json at path keeps its status: link.status.json beside it.
func StatusPath(path string) string {
	return strings.TrimSuffix(path, ".json") + ".status.json"
}

// WriteStatus publishes the daemon's status under its run lock. Readers may open it at any time.
func WriteStatus(path string, s SavedStatus) error {
	return writeIndented(StatusPath(path), s)
}

// ReadStatus reads the saved status; the error wraps fs.ErrNotExist when no persona-link has run here yet.
func ReadStatus(path string) (*SavedStatus, error) {
	b, err := os.ReadFile(StatusPath(path))
	if err != nil {
		return nil, err
	}
	var s SavedStatus
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// Rename refusals are shared by the hub, CLI and tray.
const (
	RenameInvalidName = "invalid_name" // too long, or not one line
	RenamePending     = "pending"      // the hub waits for the user to confirm this computer first
	RenameNotRunning  = "not_running"  // no persona-link runs here to ask the hub
	RenamePassive     = "passive"      // passive mode: nothing here talks to the hub; rename it on the hub
	RenameOffline     = "offline"      // not connected to the hub now
	RenameUnsupported = "unsupported"  // the hub does not rename computers (an older one)
	RenameTimeout     = "timeout"      // no answer in time
)

// MaxMachineName is how long a computer's name may be, in characters (the hub's limit, hub checkMachineName).
const MaxMachineName = 40

const (
	renameFresh = 30 * time.Second
	renamePoll  = 500 * time.Millisecond
)

// RenameResult carries the accepted name or the hub's refusal for a request ID.
type RenameResult struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	Code  string `json:"code,omitempty"`
	Error string `json:"error,omitempty"`
}

// RenameError retains a known failure code and any detail supplied by the hub.
type RenameError struct {
	Code   string
	Detail string
}

func (e *RenameError) Error() string { return e.Text(i18n.Default) }

// Text is the error in l.
func (e *RenameError) Text(l i18n.Lang) string {
	if key := "link-rename." + e.Code; e.Code != "" && i18n.Has(key) {
		return i18n.T(l, key)
	}
	if e.Detail != "" {
		return i18n.T(l, "link-rename.refused", i18n.Args{"detail": e.Detail})
	}
	return i18n.T(l, "link-rename.failed")
}

// CheckMachineName trims a single-line name. An empty name restores the computer ID.
func CheckMachineName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > MaxMachineName || strings.ContainsFunc(name, unicode.IsControl) {
		return "", &RenameError{Code: RenameInvalidName}
	}
	return name, nil
}

// RenamePath is where a rename asked of the persona-link of the link.json at path waits for it: beside link.json.
func RenamePath(path string) string {
	return strings.TrimSuffix(path, ".json") + ".rename.json"
}

// renameRequest is a rename waiting for the running persona-link.
type renameRequest struct {
	ID   string    `json:"id"`
	Name string    `json:"name"`
	At   time.Time `json:"at"`
}

// takeRename takes the rename waiting for the running persona-link at path, when there is a fresh one.
func takeRename(path string, now time.Time) (renameRequest, bool) {
	file := RenamePath(path)
	b, err := os.ReadFile(file)
	if err != nil {
		return renameRequest{}, false
	}
	_ = os.Remove(file)
	var r renameRequest
	if json.Unmarshal(b, &r) != nil || r.ID == "" || now.Sub(r.At) > renameFresh || r.At.Sub(now) > renameFresh {
		return renameRequest{}, false
	}
	r.ID = clipText(r.ID, 64)
	return r, true
}

// RequestRename submits a name to the running Link and waits for the hub's response.
func RequestRename(ctx context.Context, path, name string) (string, error) {
	name, err := CheckMachineName(name)
	if err != nil {
		return "", err
	}
	if !Running(path) {
		return "", &RenameError{Code: RenameNotRunning}
	}
	st, err := ReadStatus(path)
	switch {
	case err == nil && st.Mode == ModePassive:
		return "", &RenameError{Code: RenamePassive}
	case err != nil || st.State != "connected":
		return "", &RenameError{Code: RenameOffline}
	}
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	req := renameRequest{ID: hex.EncodeToString(id), Name: name, At: time.Now().UTC()}
	b, _ := json.Marshal(req)
	file := RenamePath(path)
	if err := publishPrivate(file, b, true, false); err != nil {
		return "", err
	}
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			// Not taken in time: nobody takes it later.
			if b, err := os.ReadFile(file); err == nil && strings.Contains(string(b), req.ID) {
				_ = os.Remove(file)
			}
			return "", &RenameError{Code: RenameTimeout}
		case <-t.C:
		}
		st, err := ReadStatus(path) // may be being replaced right now: read again on the next tick
		if err != nil || st.Rename == nil || st.Rename.ID != req.ID {
			continue
		}
		if r := st.Rename; r.Code != "" || r.Error != "" || r.Name == "" {
			return "", &RenameError{Code: r.Code, Detail: r.Error}
		}
		return st.Rename.Name, nil
	}
}

// Status is the snapshot Run publishes to the CLI and tray.
type Status struct {
	State       string `json:"state"`          // unpaired, connecting, connected, waiting, refused, or listening
	Mode        string `json:"mode,omitempty"` // Mode: active (this computer dials the hub) | passive (the hub dials it)
	Machine     string `json:"machine,omitempty"`
	HubName     string `json:"hub_name,omitempty"` // Older hubs omit their name and mesh size
	MeshHubs    int    `json:"mesh_hubs,omitempty"`
	MachineName string `json:"machine_name,omitempty"` // the last name received from the hub
	// Rename: how the last rename asked of this persona-link went (RequestRename waits for it by its ID).
	Rename  *RenameResult `json:"rename,omitempty"`
	Pending bool          `json:"pending,omitempty"` // means the computer still needs confirmation from a signed-in device
	// connected: the hub URL in use, its kind (lan | ipv6 | name | ipv4, ssh, proxy, entry) and since when. Through an
	// entry hub (kind entry) the address is the entry hub's: the hub inside it has only a made-up name.
	Address string     `json:"address,omitempty"`
	Kind    string     `json:"kind,omitempty"`
	Since   *time.Time `json:"since,omitempty"`
	// Proxy, connected with kind proxy: the outbound proxy the link runs through, never its user name or password.
	Proxy string `json:"proxy,omitempty"`
	Trust string `json:"trust,omitempty"` // "system" for CA and hostname verification and empty for a pinned hub
	// connected: whether the hub got through to the resident node (online | offline | unknown), and why not.
	Node        string          `json:"node,omitempty"`
	NodeError   string          `json:"node_error,omitempty"`
	Error       string          `json:"error,omitempty"` // waiting, refused: why the last attempt or link failed, and when the next attempt is
	SSHError    *SSHStatusError `json:"ssh_error,omitempty"`
	Retry       *time.Time      `json:"retry,omitempty"`
	Endpoints   []Endpoint      `json:"endpoints,omitempty"` // The candidates, best first; never the credential
	SSH         *SSH            `json:"ssh,omitempty"`       // SSH: the optional SSH tunnel configured in link.json
	Attention   *Attention      `json:"attention,omitempty"` // belongs to the current active connection or recently contacted passive hub
	Conn        uint64          `json:"conn,omitempty"`      // identifies a connection across reconnects, mode changes and process restarts
	Listen      string          `json:"listen,omitempty"`    // Passive listener, advertised addresses and most recent authenticated contact
	Addrs       []string        `json:"addrs,omitempty"`
	LastSeen    *time.Time      `json:"last_seen,omitempty"`
	From        string          `json:"from,omitempty"`
	CodeExpires *time.Time      `json:"code_expires,omitempty"`
}
