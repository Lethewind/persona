package extension

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Deployment verifiers: an extension's deployment_verifiers contribution verifies whether a target environment
// is running a given commit for repositories on the declared hosts or exact repositories. The registry tracks
// which installed extension claims each (environment, repository) or (environment, host) pair and whether it is
// on; calling it (deploy.check) is the manager's (extmgr/deployment_verifiers.go).

// ReservedDeploymentEnvironments are the environments reserved for built-in hub verification: no extension may
// declare one.
var ReservedDeploymentEnvironments = []string{"local_hub"}

// DeploymentVerifierItem is a contribution to deployment_verifiers (manifest.schema.json).
type DeploymentVerifierItem = wire.DeploymentVerifierItem

// Bounds of one deployment_verifiers item, matching manifest.schema.json's DeploymentVerifierItem.
const (
	deploymentNameMost         = 80
	deploymentEnvironmentsMost = 16
	deploymentHostsMost        = 16
	deploymentRepositoriesMost = 64
	deploymentRepositoryLenMax = 512
)

var (
	deployEnvPattern = lazyre.New(`^[a-z][a-z0-9_-]{0,63}$`)
	deployRepoSeg    = lazyre.New(`^[A-Za-z0-9._-]+$`)
)

// DeploymentVerifier is one installed deployment_verifiers contribution, on or off.
type DeploymentVerifier = extwire.DeploymentVerifier

// checkDeploymentVerifier holds one deployment_verifiers item to the point's rules (Points' Item).
func checkDeploymentVerifier(p DeploymentVerifierItem) error {
	id := string(p.ID)
	if !idPattern.MatchString(id) {
		return fmt.Errorf("deployment_verifiers id %q: a-z0-9_-", id)
	}
	if !shortText(p.Name, deploymentNameMost) {
		return fmt.Errorf("deployment_verifiers %s: a name of 1 to %d characters, no control characters", id, deploymentNameMost)
	}
	if len(p.Environments) == 0 || len(p.Environments) > deploymentEnvironmentsMost {
		return fmt.Errorf("deployment_verifiers %s: 1 to %d environments", id, deploymentEnvironmentsMost)
	}
	for i, env := range p.Environments {
		if !deployEnvPattern.MatchString(env) {
			return fmt.Errorf("deployment_verifiers %s: environment %q: a-z0-9_- starting with a letter, at most 64 characters", id, env)
		}
		if slices.Contains(ReservedDeploymentEnvironments, env) {
			return fmt.Errorf("deployment_verifiers %s: environment %q is reserved (not %s)", id, env, strings.Join(ReservedDeploymentEnvironments, ", "))
		}
		if slices.Contains(p.Environments[:i], env) {
			return fmt.Errorf("deployment_verifiers %s: environment %q twice", id, env)
		}
	}
	if len(p.Hosts) == 0 && len(p.Repositories) == 0 {
		return fmt.Errorf("deployment_verifiers %s: at least one of hosts or repositories is required", id)
	}
	if len(p.Hosts) > deploymentHostsMost {
		return fmt.Errorf("deployment_verifiers %s: at most %d hosts", id, deploymentHostsMost)
	}
	for i, h := range p.Hosts {
		if !exactHost(h) {
			return fmt.Errorf("deployment_verifiers %s: host %q: an exact lowercase host name of at most %d characters, not an IP address",
				id, h, exactHostMost)
		}
		if slices.Contains(p.Hosts[:i], h) {
			return fmt.Errorf("deployment_verifiers %s: host %q twice", id, h)
		}
	}
	if len(p.Repositories) > deploymentRepositoriesMost {
		return fmt.Errorf("deployment_verifiers %s: at most %d repositories", id, deploymentRepositoriesMost)
	}
	for i, repo := range p.Repositories {
		if !exactDeploymentRepository(repo) {
			return fmt.Errorf("deployment_verifiers %s: repository %q: canonical <host>/<path> of at most %d characters",
				id, repo, deploymentRepositoryLenMax)
		}
		if slices.Contains(p.Repositories[:i], repo) {
			return fmt.Errorf("deployment_verifiers %s: repository %q twice", id, repo)
		}
	}
	return nil
}

// exactDeploymentRepository checks that repo is a canonical "<host>/<path>" where host is an exact lowercase
// host name (not an IP address) and path consists of one or more plain segments (no empty, "." or ".." segments).
func exactDeploymentRepository(repo string) bool {
	if len(repo) < 3 || len(repo) > deploymentRepositoryLenMax {
		return false
	}
	host, rest, ok := strings.Cut(repo, "/")
	if !ok || !exactHost(host) || rest == "" {
		return false
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg == "." || seg == ".." || !deployRepoSeg.MatchString(seg) {
			return false
		}
	}
	return true
}

// deploymentRepoHost normalizes a canonical "<host>/<path>" repository string (lowercasing the host) and returns
// both the normalized repository and its host.
func deploymentRepoHost(repo string) (normalized, host string, ok bool) {
	rawHost, rest, cut := strings.Cut(strings.TrimSpace(repo), "/")
	if !cut || rest == "" {
		return "", "", false
	}
	host = strings.ToLower(rawHost)
	normalized = host + "/" + rest
	if !exactDeploymentRepository(normalized) {
		return "", "", false
	}
	return normalized, host, true
}

// deploymentVerifierScopeKeys returns the unique scope keys ("<env>:host:<host>" and "<env>:repo:<repo>")
// claimed by a single DeploymentVerifierItem.
func deploymentVerifierScopeKeys(it DeploymentVerifierItem) []string {
	out := make([]string, 0, len(it.Environments)*(len(it.Hosts)+len(it.Repositories)))
	for _, env := range it.Environments {
		for _, h := range it.Hosts {
			out = append(out, env+":host:"+h)
		}
		for _, r := range it.Repositories {
			out = append(out, env+":repo:"+r)
		}
	}
	return out
}

// formatDeploymentScope turns an internal scope key ("<env>:host:<host>" or "<env>:repo:<repo>") into a compact
// human-readable token ("<env>@<target>") for error messages and permission summaries.
func formatDeploymentScope(key string) string {
	env, rest, ok := strings.Cut(key, ":")
	if !ok {
		return key
	}
	if target, ok := strings.CutPrefix(rest, "repo:"); ok {
		return env + "@" + target
	}
	if target, ok := strings.CutPrefix(rest, "host:"); ok {
		return env + "@" + target
	}
	return key
}

// deploymentVerifiersOf returns p's deployment_verifiers contributions as installed (Full), each On when active.
// Called with r.mu held; id is p's canonical id.
func deploymentVerifiersOf(id string, p *Extension) []DeploymentVerifier {
	if p == nil || p.Full == nil {
		return nil
	}
	var on []string
	if p.Record.Enabled && p.Problem == "" && p.Manifest != nil {
		on = p.Manifest.Items("deployment_verifiers")
	}
	var out []DeploymentVerifier
	for _, it := range p.Full.DeploymentVerifiers() {
		cid := string(it.ID)
		out = append(out, DeploymentVerifier{
			Extension:    id,
			Contribution: cid,
			Name:         it.Name,
			Environments: slices.Clone(it.Environments),
			Hosts:        slices.Clone(it.Hosts),
			Repositories: slices.Clone(it.Repositories),
			On:           slices.Contains(on, cid),
		})
	}
	return out
}

// DeploymentVerifiers returns every installed deployment_verifiers contribution, on or off, ordered by
// extension id and then manifest order.
func (r *Registry) DeploymentVerifiers() []DeploymentVerifier {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []DeploymentVerifier
	for _, id := range r.sortedIDs() {
		out = append(out, deploymentVerifiersOf(id, r.extensions[id])...)
	}
	return out
}

// DeploymentVerifierOf returns the contribution of extension, on or off, following renames.
func (r *Registry) DeploymentVerifierOf(extension, contribution string) (DeploymentVerifier, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := r.canonicalID(extension)
	for _, v := range deploymentVerifiersOf(id, r.extensions[id]) {
		if v.Contribution == contribution {
			return v, true
		}
	}
	return DeploymentVerifier{}, false
}

// DeploymentVerifierFor returns the installed deployment_verifiers contribution, on or off, matching
// (environment, repository). Exact (environment, repository) matches take precedence over (environment, host)
// matches; within the same specificity, an enabled contribution wins over a disabled one, deterministically by
// extension id.
func (r *Registry) DeploymentVerifierFor(environment, repository string) (DeploymentVerifier, bool) {
	env := strings.ToLower(strings.TrimSpace(environment))
	if env == "" || slices.Contains(ReservedDeploymentEnvironments, env) {
		return DeploymentVerifier{}, false
	}
	normRepo, host, ok := deploymentRepoHost(repository)
	if !ok {
		return DeploymentVerifier{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var exactOff, hostOn, hostOff *DeploymentVerifier
	for _, id := range r.sortedIDs() {
		for _, v := range deploymentVerifiersOf(id, r.extensions[id]) {
			if !slices.Contains(v.Environments, env) {
				continue
			}
			if slices.Contains(v.Repositories, normRepo) {
				if v.On {
					return v, true
				}
				if exactOff == nil {
					cp := v
					exactOff = &cp
				}
				continue
			}
			if slices.Contains(v.Hosts, host) {
				if v.On {
					if hostOn == nil {
						cp := v
						hostOn = &cp
					}
				} else if hostOff == nil {
					cp := v
					hostOff = &cp
				}
			}
		}
	}
	if exactOff != nil {
		return *exactOff, true
	}
	if hostOn != nil {
		return *hostOn, true
	}
	if hostOff != nil {
		return *hostOff, true
	}
	return DeploymentVerifier{}, false
}
