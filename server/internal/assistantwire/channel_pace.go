package assistantwire

import (
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
)

// ChannelPaceState is the lifecycle state of shared HTTP 429 coordination for one upstream channel.
type ChannelPaceState string

const (
	ChannelPaceNormal   ChannelPaceState = "normal"
	ChannelPacePacing   ChannelPaceState = "pacing"
	ChannelPaceCooling  ChannelPaceState = "cooling"
	ChannelPaceHalfOpen ChannelPaceState = "half-open"
)

// Valid reports whether s is a known channel pacing state.
func (s ChannelPaceState) Valid() bool {
	switch s {
	case ChannelPaceNormal, ChannelPacePacing, ChannelPaceCooling, ChannelPaceHalfOpen:
		return true
	default:
		return false
	}
}

// ChannelPaceAction is the admission verdict for a worker wake or concurrent dispatch on a channel.
type ChannelPaceAction string

const (
	ChannelPaceAdmit ChannelPaceAction = "admit"
	ChannelPaceProbe ChannelPaceAction = "probe"
	ChannelPaceDefer ChannelPaceAction = "defer"
)

// Valid reports whether a is a known channel pacing action.
func (a ChannelPaceAction) Valid() bool {
	switch a {
	case ChannelPaceAdmit, ChannelPaceProbe, ChannelPaceDefer:
		return true
	default:
		return false
	}
}

// ChannelPaceReason classifies why a channel pacing decision was made.
type ChannelPaceReason string

const (
	ChannelPaceReasonOK            ChannelPaceReason = "ok"
	ChannelPaceReasonDisabled      ChannelPaceReason = "disabled"
	ChannelPaceReasonPacing        ChannelPaceReason = "pacing"
	ChannelPaceReasonCooling       ChannelPaceReason = "cooling"
	ChannelPaceReasonHalfOpenProbe ChannelPaceReason = "half_open_probe"
	ChannelPaceReasonHalfOpenBusy  ChannelPaceReason = "half_open_busy"
	ChannelPaceReasonRampUp        ChannelPaceReason = "ramp_up"
)

// Valid reports whether r is a known channel pacing reason.
func (r ChannelPaceReason) Valid() bool {
	switch r {
	case ChannelPaceReasonOK,
		ChannelPaceReasonDisabled,
		ChannelPaceReasonPacing,
		ChannelPaceReasonCooling,
		ChannelPaceReasonHalfOpenProbe,
		ChannelPaceReasonHalfOpenBusy,
		ChannelPaceReasonRampUp:
		return true
	default:
		return false
	}
}

// ChannelPaceKey identifies a shared upstream channel/pool and optional normalized model.
type ChannelPaceKey struct {
	Channel string `json:"channel"`
	Model   string `json:"model,omitempty"`
}

// ChannelPaceDecision is the admission result for one pending wake or dispatch attempt.
type ChannelPaceDecision struct {
	Action     ChannelPaceAction `json:"action"`
	State      ChannelPaceState  `json:"state"`
	Reason     ChannelPaceReason `json:"reason"`
	RetryAt    time.Time         `json:"retry_at,omitzero"`
	ProbeToken uint64            `json:"probe_token,omitempty"`
}

// ChannelPaceStatus is the observable state and metrics snapshot for one shared upstream channel.
type ChannelPaceStatus struct {
	Key            ChannelPaceKey   `json:"key"`
	State          ChannelPaceState `json:"state"`
	Consecutive429 int              `json:"consecutive_429,omitempty"`
	CooldownLevel  int              `json:"cooldown_level,omitempty"`
	CoolingUntil   time.Time        `json:"cooling_until,omitzero"`
	NextPaceAt     time.Time        `json:"next_pace_at,omitzero"`
	ProbeInFlight  bool             `json:"probe_in_flight,omitempty"`
	ProbeStartedAt time.Time        `json:"probe_started_at,omitzero"`
	RampRemaining  int              `json:"ramp_remaining,omitempty"`
	Last429At      time.Time        `json:"last_429_at,omitzero"`
	LastSuccessAt  time.Time        `json:"last_success_at,omitzero"`
	DeferredCount  int64            `json:"deferred_count,omitempty"`
	ProbeCount     int64            `json:"probe_count,omitempty"`
	CooldownTrips  int64            `json:"cooldown_trips,omitempty"`
}

// ChannelPaceMode selects whether shared channel HTTP 429 coordination is active.
type ChannelPaceMode string

const (
	ChannelPaceModeDefault  ChannelPaceMode = ""
	ChannelPaceModeEnabled  ChannelPaceMode = "enabled"
	ChannelPaceModeDisabled ChannelPaceMode = "disabled"
)

// Valid reports whether m is a known channel pacing mode.
func (m ChannelPaceMode) Valid() bool {
	switch m {
	case ChannelPaceModeDefault, ChannelPaceModeEnabled, ChannelPaceModeDisabled:
		return true
	default:
		return false
	}
}

// ChannelPacePolicy configures tiered HTTP 429 pacing, shared channel cooldown, and half-open probe recovery.
// Zero values select safe backward-compatible defaults.
type ChannelPacePolicy struct {
	// Mode toggles shared channel 429 pacing and cooldown coordination (empty or "enabled": active; "disabled": off).
	Mode ChannelPaceMode `json:"mode,omitempty"`
	// ModelLimits bounds manager model calls independently of worker wake pacing.
	ModelLimits []aiwire.ModelLimit `json:"model_limits,omitempty"`
	// DispatchPacing opts concurrent non-429 wakes and task starts into gentle per-channel pacing when the channel
	// is cooling or recovering (default: false).
	DispatchPacing bool `json:"dispatch_pacing,omitempty"`
	// CooldownTriggerCount is the number of distinct transient 429 observations within BurstWindowSeconds required
	// to arm a shared channel cooldown. Default 2 so isolated single 429s stay in Tier 1 pacing on the primary model.
	CooldownTriggerCount int `json:"cooldown_trigger_count,omitempty"`
	// LongRetryAfterSeconds arms a shared cooldown directly when a single upstream Retry-After hint meets or exceeds
	// this threshold. Default 30.
	LongRetryAfterSeconds int `json:"long_retry_after_seconds,omitempty"`
	// PacingIntervalMs spaces concurrent wakes/starts during pacing and post-probe ramp-up. Default 2000 (2s).
	PacingIntervalMs int `json:"pacing_interval_ms,omitempty"`
	// CooldownInitialSeconds is the first shared cooldown floor when armed without a longer Retry-After. Default 15.
	CooldownInitialSeconds int `json:"cooldown_initial_seconds,omitempty"`
	// CooldownMaxSeconds caps shared channel cooldown holds. Default 300 (5m).
	CooldownMaxSeconds int `json:"cooldown_max_seconds,omitempty"`
	// BurstWindowSeconds bounds how long consecutive 429s stay grouped toward CooldownTriggerCount. Default 60.
	BurstWindowSeconds int `json:"burst_window_seconds,omitempty"`
	// ProbeTimeoutSeconds bounds how long an unanswered half-open probe blocks peers before a new probe may run.
	// Default 90.
	ProbeTimeoutSeconds int `json:"probe_timeout_seconds,omitempty"`
	// RampUpSuccesses is the number of clean completions required after a successful half-open probe before returning
	// from paced ramp-up to normal state. Default 2.
	RampUpSuccesses int `json:"ramp_up_successes,omitempty"`
	// FailoverCooldownTrips is the minimum shared cooldown trips required before Tier 3 failover may engage without
	// confirmed hard quota exhaustion or exhausted worker retry budgets. Default 2.
	FailoverCooldownTrips int `json:"failover_cooldown_trips,omitempty"`
}
