// Package ledger holds the deployment wait records saved in task supervision.
//
//persona:layer contract
package ledger

import "time"

const (
	LocalEnvironment = "local_hub"
	LocalRepository  = "nwverse/persona"
)

// Target names the commit a deployment wait observes.
type Target struct {
	Environment string `json:"environment"`
	Repository  string `json:"repository"`
	Commit      string `json:"commit"`
}

func (d Target) Local() bool {
	return d.Environment == LocalEnvironment && d.Repository == LocalRepository
}

// Observation is the evidence that ended a deployment wait.
type Observation struct {
	Commit       string    `json:"running_commit,omitempty"`
	Version      string    `json:"running_version,omitempty"`
	CheckedAt    time.Time `json:"checked_at,omitzero"`
	PendingSince time.Time `json:"pending_since,omitzero"`
}

func (o Observation) HasBuild() bool { return o.Commit != "" || o.Version != "" }
