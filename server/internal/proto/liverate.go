package proto

import "github.com/nwverse/persona/server/internal/wireids"

// Live-rate telemetry (#36157): a node keeps a bounded 5-second sliding
// window of output TPS, approximate RPM and active sessions and sends compact
// bucket updates to the hub; the hub aggregates every machine in memory and
// serves GET /api/v1/machines/live-rate. Nothing here is persisted.

// EventLiveRate is the node -> hub notification carrying a LiveRateFrame.
const EventLiveRate = "live_rate"

const (
	// LiveRateBucketSeconds is the fixed alignment width of every live-rate bucket.
	LiveRateBucketSeconds = 5
	// LiveRateWindowMinSeconds is the shortest query window (three minutes).
	LiveRateWindowMinSeconds = 180
	// LiveRateWindowMaxSeconds is the longest query/retention window (thirty minutes).
	LiveRateWindowMaxSeconds = 1800
	// LiveRateWindowDefaultSeconds is the window the API uses without ?window.
	LiveRateWindowDefaultSeconds = 180
	// LiveRateRetentionSeconds is how long a node keeps buckets (360 buckets).
	LiveRateRetentionSeconds = LiveRateWindowMaxSeconds
	// LiveRateRPMSpanSeconds is the trailing span the latest RPM reads (sixty seconds).
	LiveRateRPMSpanSeconds = 60
	// LiveRateStateFreshSeconds is how long after the latest activity a machine still reads live.
	LiveRateStateFreshSeconds = 15
)

// LiveRateState is whether a machine (or the fleet) has recent activity.
type LiveRateState string

const (
	LiveRateStateLive LiveRateState = "live"
	LiveRateStateIdle LiveRateState = "idle"
)

// LiveRateBasis is the metric basis every rate is derived from.
type LiveRateBasis string

const LiveRateBasisOutput LiveRateBasis = "output"

// LiveRateScope is one model+launcher combination's share of a bucket. Keeping
// the joint key lets the hub filter by model and launcher together exactly, as
// the minute usage buckets do; marginal model/launcher breakdowns sum these.
type LiveRateScope struct {
	Model    string `json:"model"`
	Launcher string `json:"launcher"` // "-" when the record does not name one
	Out      int64  `json:"out"`
	Req      int    `json:"req"`
}

// LiveRateBucket is one aligned five-second bucket on a node. Its totals are the
// bucket's whole current values, so a later frame replaces this bucket by Start.
type LiveRateBucket struct {
	Start    int64           `json:"start"` // Unix seconds of the bucket's start, aligned to 5
	Out      int64           `json:"out"`   // output tokens (reasoning included)
	Req      int             `json:"req"`   // deduplicated model requests (More chunks excluded)
	Sessions int             `json:"sessions"`
	Scopes   []LiveRateScope `json:"scopes,omitempty"`
}

// LiveRateFrame is a node's compact live-rate update. The meter is created per
// connection, so its first non-empty frame is Full and carries the whole
// retained ring reconstructed from the recent transcript tail; later frames
// carry only the buckets that changed since the last frame.
type LiveRateFrame struct {
	At      int64            `json:"at"` // Unix seconds the frame was produced
	Full    bool             `json:"full,omitempty"`
	Buckets []LiveRateBucket `json:"buckets"`
}

// LiveRateMachine is one machine's share of a live-rate report.
type LiveRateMachine struct {
	MachineID      wireids.MachineID `json:"machine"`
	Name           string            `json:"name,omitempty"`
	Online         bool              `json:"online"`
	Supported      bool              `json:"supported"` // its node has sent a live-rate frame
	State          LiveRateState     `json:"state"`     // live | idle
	LatestTPS      float64           `json:"latest_tps"`
	AvgTPS         float64           `json:"avg_tps"`
	TPM            float64           `json:"tpm"`
	LatestRPM      float64           `json:"latest_rpm"`
	AvgRPM         float64           `json:"avg_rpm"`
	ActiveSessions int               `json:"active_sessions"`
	Output         int64             `json:"output"`
	Requests       int               `json:"requests"`
	LastSeenAt     int64             `json:"last_seen_at,omitempty"`
}

// LiveRateBreakdown is one model's or launcher's totals over the query window.
type LiveRateBreakdown struct {
	Name     string  `json:"name"`
	Output   int64   `json:"output"`
	Requests int     `json:"requests"`
	TPS      float64 `json:"tps"`
	RPM      float64 `json:"rpm"`
}

// LiveRateReport is GET /api/v1/machines/live-rate's body: fleet totals plus the
// aligned five-second series and per-machine / per-model / per-launcher splits.
type LiveRateReport struct {
	WindowSeconds   int                 `json:"window_seconds"`
	BucketSeconds   int                 `json:"bucket_seconds"`
	SeriesStartedAt int64               `json:"series_started_at"`
	SeriesEndedAt   int64               `json:"series_ended_at"`
	GeneratedAt     int64               `json:"generated_at"`
	State           LiveRateState       `json:"state"` // live | idle
	Basis           LiveRateBasis       `json:"basis"` // output
	LatestTPS       float64             `json:"latest_tps"`
	AvgTPS          float64             `json:"avg_tps"`
	TPM             float64             `json:"tpm"`
	LatestRPM       float64             `json:"latest_rpm"`
	AvgRPM          float64             `json:"avg_rpm"`
	ActiveSessions  int                 `json:"active_sessions"`
	Points          []float64           `json:"points"`
	RPMPoints       []float64           `json:"rpm_points"`
	Sessions        []int               `json:"sessions"`
	Machines        []LiveRateMachine   `json:"machines"`
	Models          []LiveRateBreakdown `json:"models"`
	Launchers       []LiveRateBreakdown `json:"launchers"`
}
