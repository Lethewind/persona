package extwire

import (
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// DeploymentVerifier is one installed deployment_verifiers contribution, on or off.
type DeploymentVerifier struct {
	// Extension is the extension's canonical id (after a rename), Contribution the item's id.
	Extension, Contribution string
	// Name is the contribution's display name.
	Name string
	// Environments are the deployment environment identifiers it verifies.
	Environments []string
	// Hosts are the exact lowercase repository hosts it covers.
	Hosts []string
	// Repositories are the exact canonical repositories (<host>/<path>) it covers.
	Repositories []string
	// On: the extension is enabled, has no problem and the contribution is switched on.
	On bool
}

// DeploymentVerifierID identifies an installed deployment verifier ("ext:<extension>/<contribution>").
type DeploymentVerifierID string

// DeploymentVerifierInfo describes one installed deployment_verifiers contribution and its runtime availability.
type DeploymentVerifierInfo struct {
	ID           DeploymentVerifierID
	Extension    string
	Contribution string
	Name         string
	Environments []string
	Hosts        []string
	Repositories []string
	On           bool
	Available    bool
}

// DeployCheckRequest is the input to a read-only deployment verification check.
type DeployCheckRequest struct {
	Environment string
	Repository  string
	Commit      string
	PRURL       string
}

// DeployCheckOutcome is the validated result of a read-only deployment verification check.
type DeployCheckOutcome struct {
	State          wire.DeployState
	RunningCommit  string
	RunningVersion string
	CheckedAt      time.Time
	Detail         string
	TargetURL      string
	Verifier       string
	ErrorCode      string
}
