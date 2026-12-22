package updateprogram

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/update"
)

// HistoryRecord and Settings retain the existing storage representation.
type HistoryRecord = historyRecord
type Settings = settings

// historyRecord is one update in the history (Settings › hub › Update history).
type historyRecord struct {
	FromVersion string                    `json:"from_version"`
	ToVersion   string                    `json:"to_version"`
	ToBuild     int64                     `json:"to_build"`
	Started     time.Time                 `json:"started"`
	Ended       time.Time                 `json:"ended"`
	Result      string                    `json:"result"` // updated | rolled_back | failed | cancelled | held (newer, not installed by itself: Reason)
	Reason      string                    `json:"reason,omitempty"`
	Auto        bool                      `json:"auto"`
	Source      string                    `json:"source,omitempty"`
	Commit      string                    `json:"commit,omitempty"`
	Backup      *update.DevelopmentBackup `json:"backup,omitempty"`
	// Layers is the status layers' result at the end of this update (one entry per hub, manager and computer).
	Layers []assistantwire.UpdateLayerSummary `json:"layers,omitempty"`
}

// settings are kept in Postgres (settings hub_update).
type settings struct {
	// Private to this installation. A match can resume the Edge refresh loop,
	// never authorize a slot release or select another update.
	EdgeRefreshProof     string                        `json:"edge_refresh_proof,omitempty"`
	ConfirmedDevelopment *devicewire.DevelopmentTarget `json:"confirmed_development,omitempty"`
	Source               string                        `json:"source,omitempty"`           // empty/release or web-dev
	DevelopmentAuto      bool                          `json:"development_auto,omitempty"` // opt-in; never inherited from release
	DevelopmentBad       []string                      `json:"development_bad,omitempty"`
	DevelopmentBackup    *update.DevelopmentBackup     `json:"development_backup,omitempty"`
	// The snapshot settings chosen in Settings › Hub › Update source › Web
	// development. Directory is a tri-state: nil keeps hub.json's directory
	// (else the recommended one), and a persisted path — including the
	// recommended one, which "Use recommended" stores — is the Web choice and
	// wins over hub.json. Retain 0 is unset (hub.json's, else three).
	DevelopmentBackupDirectory *string         `json:"development_backup_directory,omitempty"`
	DevelopmentBackupRetain    int             `json:"development_backup_retain,omitempty"`
	AutoUpdateNodes            *bool           `json:"auto_update_nodes,omitempty"` // nil: use the startup configuration
	Auto                       *bool           `json:"auto,omitempty"`              // nil: on (the default)
	AutoNoticeSeen             bool            `json:"auto_notice_seen"`
	HideUpdateNotice           bool            `json:"hide_update_notice,omitempty"`
	Bad                        []int64         `json:"bad,omitempty"` // builds that went back: not installed automatically again
	History                    []historyRecord `json:"history,omitempty"`
}

// Record applies a history transition and its private refresh proof together.
func (s *settings) Record(r HistoryRecord, proof string) {
	index := -1
	if r.Result == "updated" && r.Source == "web-dev" {
		index = slices.IndexFunc(s.History, func(prior historyRecord) bool {
			return prior.Result == r.Result && prior.Source == r.Source && prior.ToBuild == r.ToBuild &&
				prior.Commit == r.Commit && prior.Started.Equal(r.Started)
		})
	}
	if index >= 0 {
		r.Ended = s.History[index].Ended
		s.History[index] = r
	} else {
		s.History = append(s.History, r)
	}
	if r.Result == "updated" {
		s.EdgeRefreshProof = proof
		s.ConfirmedDevelopment = nil
		target := devicewire.DevelopmentBuild(r.Commit, r.ToVersion, r.ToBuild)
		if r.Source == "web-dev" && r.Reason == "" && target.Valid() {
			s.ConfirmedDevelopment = &target
		}
	}
	if r.Result == "rolled_back" && !slices.Contains(s.Bad, r.ToBuild) {
		s.Bad = append(s.Bad, r.ToBuild)
	}
	if r.Result == "rolled_back" && r.Source == "web-dev" && !slices.Contains(s.DevelopmentBad, r.Commit) {
		s.DevelopmentBad = append(s.DevelopmentBad, r.Commit)
	}
}
