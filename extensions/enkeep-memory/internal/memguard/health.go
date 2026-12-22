package memguard

import (
	"fmt"
	"time"
)

const (
	// Memory and storage alert thresholds.
	EventsWarnBytes  int64 = 32 * MiB
	EventsAlertBytes int64 = 64 * MiB
	StateWarnBytes   int64 = 110 * MiB
	StateAlertBytes  int64 = 150 * MiB
	RSSWarnPercent         = 85
	RSSWarnSustain         = 2 * time.Minute
)

// HealthAlert describes a threshold breach detected in RuntimeHealth.
type HealthAlert struct {
	Level   string `json:"level"`  // WARN | ALERT
	Metric  string `json:"metric"` // events | state | rss
	Message string `json:"message"`
}

// RuntimeHealth aggregates process memory telemetry, hot/cold storage file sizes, and evaluated alerts.
type RuntimeHealth struct {
	Sample             RuntimeSample `json:"sample"`
	StateBytes         int64         `json:"state_bytes"`
	EventsActiveBytes  int64         `json:"events_active_bytes"`
	EventsArchiveCount int           `json:"events_archive_count"`
	EventsArchiveBytes int64         `json:"events_archive_bytes"`
	RSSHighSustained   time.Duration `json:"rss_high_sustained,omitempty"`
	Alerts             []HealthAlert `json:"alerts,omitempty"`
}

var rssHighSince time.Time

// TrackRSSHigh updates the sustained high-RSS tracker (> 85% of active softLimit) and returns
// whether VmRSS currently exceeds the threshold along with how long it has stayed above it.
func TrackRSSHigh(sample RuntimeSample) (high bool, sustained time.Duration) {
	mu.Lock()
	defer mu.Unlock()
	now := nowFn()
	if sample.LimitBytes > 0 && sample.VmRSSBytes > 0 && sample.VmRSSBytes*100 > sample.LimitBytes*RSSWarnPercent {
		if rssHighSince.IsZero() {
			rssHighSince = now
		}
		return true, now.Sub(rssHighSince)
	}
	rssHighSince = time.Time{}
	return false, 0
}

// EvaluateHealth constructs RuntimeHealth from a RuntimeSample and storage byte sizes, evaluating all configured thresholds.
func EvaluateHealth(sample RuntimeSample, stateBytes, eventsActiveBytes int64, eventsArchiveCount int, eventsArchiveBytes int64) RuntimeHealth {
	rh := RuntimeHealth{
		Sample:             sample,
		StateBytes:         stateBytes,
		EventsActiveBytes:  eventsActiveBytes,
		EventsArchiveCount: eventsArchiveCount,
		EventsArchiveBytes: eventsArchiveBytes,
	}
	switch {
	case eventsActiveBytes > EventsAlertBytes:
		rh.Alerts = append(rh.Alerts, HealthAlert{
			Level:   "ALERT",
			Metric:  "events",
			Message: fmt.Sprintf("活跃 events.jsonl 达 %.1f MiB（超过 64 MiB 严重告警阈值，请核查轮转）", float64(eventsActiveBytes)/float64(MiB)),
		})
	case eventsActiveBytes > EventsWarnBytes:
		rh.Alerts = append(rh.Alerts, HealthAlert{
			Level:   "WARN",
			Metric:  "events",
			Message: fmt.Sprintf("活跃 events.jsonl 达 %.1f MiB（超过 32 MiB 告警阈值，轮转可能受阻）", float64(eventsActiveBytes)/float64(MiB)),
		})
	}
	switch {
	case stateBytes > StateAlertBytes:
		rh.Alerts = append(rh.Alerts, HealthAlert{
			Level:   "ALERT",
			Metric:  "state",
			Message: fmt.Sprintf("热态 state.json 达 %.1f MiB（超过 150 MiB 严重告警阈值，建议执行 compact-state）", float64(stateBytes)/float64(MiB)),
		})
	case stateBytes > StateWarnBytes:
		rh.Alerts = append(rh.Alerts, HealthAlert{
			Level:   "WARN",
			Metric:  "state",
			Message: fmt.Sprintf("热态 state.json 达 %.1f MiB（超过 110 MiB 告警阈值）", float64(stateBytes)/float64(MiB)),
		})
	}
	if high, sustained := TrackRSSHigh(sample); high {
		rh.RSSHighSustained = sustained
		pct := int(sample.VmRSSBytes * 100 / sample.LimitBytes)
		msg := fmt.Sprintf("进程 VmRSS=%d MiB 达软上限 %d MiB 的 %d%%（> 85%% 告警阈值）",
			sample.VmRSSBytes/MiB, sample.LimitBytes/MiB, pct)
		if sustained >= RSSWarnSustain {
			msg = fmt.Sprintf("进程 VmRSS=%d MiB 已持续 %s 超过软上限 %d MiB 的 85%%（当前 %d%%）",
				sample.VmRSSBytes/MiB, sustained.Round(time.Second), sample.LimitBytes/MiB, pct)
		}
		rh.Alerts = append(rh.Alerts, HealthAlert{
			Level:   "WARN",
			Metric:  "rss",
			Message: msg,
		})
	}
	return rh
}
