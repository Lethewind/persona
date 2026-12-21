package peer

import (
	"sync"
	"sync/atomic"
	"time"
)

// Plugin protocol constants for Persona's Claude Code plugin bridge
// (integrations/claude-code-plugin). The node adapter owns the HTTP transport
// and the permission ledger; this package owns the typed session/delivery state
// machine and its pure rules.

// PluginProtocol is the plugin protocol this node speaks (claude-plugin.status).
const PluginProtocol = 1

// PluginPrefix leads the plugin's endpoints.
const PluginPrefix = "/claude-plugin/v1/"

const (
	// PluginPollMost bounds how long a poll is held: under the 30 s after which
	// Claude Code's fetch gives up.
	PluginPollMost = 25 * time.Second
	// PluginOtherRetry is how long a claude whose session the node does not
	// deliver to this way waits before it asks again.
	PluginOtherRetry = 5 * time.Minute
	// PluginStrangerRetry is how long a caller the node does not take for the
	// session it names waits.
	PluginStrangerRetry = 15 * time.Second
	// PluginBodyMost bounds a request's body and PluginRequestMost the whole
	// request with its headers.
	PluginBodyMost    = 64 << 10
	PluginRequestMost = 256 << 10
	// PluginStale is how long after its last poll a plugin still counts.
	PluginStale = 90 * time.Second
	// PluginQueuedTTL bounds how long pre-queued session settings wait for a
	// newly opened desktop session to poll.
	PluginQueuedTTL = 2 * time.Minute
)

// PluginPickupWait is how long a message waits for the session's plugin to take
// it: an idle plugin's next poll comes within moments of the last one ending.
// It is a variable so tests can shorten it.
var PluginPickupWait = 3 * time.Second

const (
	// PluginRejoinWindow and PluginRejoinWait: for this long after the node
	// started, a session whose claude can have the plugin but has not polled yet
	// gets up to PluginRejoinWait for its first poll.
	PluginRejoinWindow = 3 * time.Minute
	PluginRejoinWait   = 10 * time.Second
	// PluginSubmitWait is the deadline the plugin gets.
	PluginSubmitWait = 5 * time.Second
	// PluginConfirmWait is how long the node looks for the prompt in the
	// transcript past PluginSubmitWait.
	PluginConfirmWait = 10 * time.Second

	// PluginCompactionTTL is the defensive end for a compaction report whose
	// matching end never arrived.
	PluginCompactionTTL = 15 * time.Minute
	// PluginCompactionEveryS is how often a running compaction's live line is
	// refreshed.
	PluginCompactionEveryS = 3

	// PluginPersonaHookTTL bounds how long a remembered persona-hooks process
	// stays in memory.
	PluginPersonaHookTTL = 24 * time.Hour
)

// Delivery outcome tokens for the owner-message relay decision.
const (
	DeliveredUserInput = "user_input"
	DeliveredRelayed   = "relayed"

	RelayNoPlugin    = "no_plugin"
	RelayBusy        = "busy"
	RelayOutdated    = "plugin_outdated"
	RelayUnavailable = "plugin_unavailable"
	RelayRefused     = "plugin_refused"
	RelayUnconfirmed = "plugin_unconfirmed"
)

// pluginMessage is one message handed to a plugin, as the poll answers it.
// The base type stays unexported; PluginMessage is an alias so the node adapter
// and its white-box tests keep the JSON wire shape without adding an
// app-exported-record.
type pluginMessage struct {
	ID         string `json:"id"`
	Text       string `json:"text"`
	DeadlineMS int64  `json:"deadline_ms"`
}

// PluginMessage is the cross-package alias.
type PluginMessage = pluginMessage

// pluginInterrupt asks the plugin to abort the running main-loop turn.
type pluginInterrupt struct {
	ID         string `json:"id"`
	DeadlineMS int64  `json:"deadline_ms"`
}

// PluginInterrupt is the cross-package alias.
type PluginInterrupt = pluginInterrupt

// pluginSettings is a session-only model / effort override handed on /poll.
type pluginSettings struct {
	ID     string `json:"id"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
}

// PluginSettings is the cross-package alias.
type PluginSettings = pluginSettings

type pluginQueuedSettings struct {
	Settings pluginSettings
	At       time.Time
}

// pluginDelivery is what a woken poll returns to the plugin.
type pluginDelivery struct {
	Messages    []pluginMessage  `json:"messages"`
	Interrupt   *pluginInterrupt `json:"interrupt,omitempty"`
	Settings    *pluginSettings  `json:"settings,omitempty"`
	Permissions bool             `json:"permissions,omitempty"`
	Elicitation bool             `json:"elicitation,omitempty"`
}

// PluginDelivery is the cross-package alias.
type PluginDelivery = pluginDelivery

// pluginAck is what the plugin said became of a message, interrupt or settings.
type pluginAck struct {
	Submitted bool
	Reason    string
}

// PluginAck is the cross-package alias.
type PluginAck = pluginAck

// pluginCaps are the capabilities one poll advertises.
type pluginCaps struct {
	BusyInput   bool
	Interrupt   bool
	Settings    bool
	Permissions bool
}

// PluginCaps is the cross-package alias.
type PluginCaps = pluginCaps

// pluginEffort carries the time of the step itself so a later poll cannot
// outrank a newer session choice.
type pluginEffort struct {
	AtMS  int64  `json:"at_ms"`
	Level string `json:"level,omitempty"`
	Reset bool   `json:"reset,omitempty"`
}

// PluginEffort is the cross-package alias.
type PluginEffort = pluginEffort

// PluginSession is a session whose plugin polls this node. Fields are exported
// so the node adapter and white-box tests reach them through the alias; the
// declared type is unexported, so the package adds no exported-field record.
type pluginSession struct {
	Pid               int
	Version, Engine   string
	Caps              pluginCaps
	PermAuthorized    bool
	ClassicPassedOver bool
	Effort            pluginEffort
	EffortSeen        time.Time
	Seen              time.Time
	// Poll is the waiting poll's hand-off, nil while none waits; Done ends it
	// early (a newer poll).
	Poll chan PluginDelivery
	Done chan struct{}
	Acks map[string]chan PluginAck
}

// PluginSession is the cross-package alias.
type PluginSession = pluginSession

// pluginCompaction is a main-loop compaction the plugin reported for a
// pane-less outside Claude.
type pluginCompaction struct {
	Pid       int
	ProcStart string
	Trigger   string
	Started   time.Time
}

// PluginCompaction is the cross-package alias.
type PluginCompaction = pluginCompaction

// pluginPersonaHook records that session id runs Persona's managed hooks.
type pluginPersonaHook struct {
	Pid int
	At  time.Time
}

// PluginPersonaHook is the cross-package alias.
type PluginPersonaHook = pluginPersonaHook

// PluginStatus is one session in claude-plugin.status.
type pluginStatus struct {
	SessionID     string    `json:"session_id"`
	PID           int       `json:"pid"`
	PluginVersion string    `json:"plugin_version"`
	EngineVersion string    `json:"engine_version"`
	Polling       bool      `json:"polling"`
	SeenAt        time.Time `json:"seen_at"`
}

// PluginStatus is the cross-package alias.
type PluginStatus = pluginStatus

// PluginRegistry is every session whose plugin polled since the registry was
// created; its zero value is ready. The permission ledger stays with the node
// adapter (the process-long resident kernel); this core owns the session,
// queue, compaction and persona-hook state machine.
type pluginRegistry struct {
	// Refreshed is the last immediate process refresh, Unix nanoseconds.
	Refreshed    atomic.Int64
	Mu           sync.Mutex
	Sessions     map[string]*PluginSession
	Queued       map[string]pluginQueuedSettings
	Compactions  map[string]PluginCompaction
	PersonaHooks map[string]PluginPersonaHook
}

// PluginRegistry is the cross-package alias.
type PluginRegistry = pluginRegistry

// ClipReason bounds a plugin-supplied reason/version string.
func ClipReason(s string) string {
	if len(s) > 64 {
		return s[:64]
	}
	return s
}

// ValidReqID matches the plugin bridge's ID format: 1..128 ASCII letters,
// digits, '_' or '-'.
func ValidReqID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// PermAttempt salts the interaction id with (pid, reqID) so concurrent
// processes reusing a req_id never collide; renewals stay deterministic.
func PermAttempt(pid int, reqID string) string {
	return "p" + itoa(pid) + ":" + reqID
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
