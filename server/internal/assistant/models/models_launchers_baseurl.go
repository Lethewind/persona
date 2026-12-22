package models

import (
	"net"
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// Tiered Base URLs (#36162). A provider's Base URL (or the ANTHROPIC_BASE_URL its env sets) may be a loopback address
// such as http://127.0.0.1:8088: right on the hub's own computer, where the gateway listens, and unreachable from any
// other. Each computer is therefore told the address it can reach, decided here once for everything it gets (the
// catalog, launchers.pull and launchers.managed), so the node writes the same ANTHROPIC_BASE_URL into every settings
// file it makes for the provider:
//
//  1. a computer's own entry in MachineBaseURLs;
//  2. the hub's own computer, through its local entry or a link one on it (and one the device layer does not know): the
//     address as stored, loopback or not;
//  3. any other computer (link, SSH): RemoteBaseURL, else the stored address when it is not loopback;
//  4. else, for such a computer, nothing: the provider is out of its scope (err_scope_loopback), naming the address.

// deliveredBase is the Base URL one computer gets for a provider.
type deliveredBase struct {
	// URL replaces the stored Base URL and any ANTHROPIC_BASE_URL the provider's env sets, when Override.
	URL      string
	Override bool
	// Loopback is the loopback address that is all the provider has for this (remote) computer: it is not given it.
	Loopback string
}

// loopbackBase: base is an http(s) address whose host is this computer's own (localhost, 127.0.0.0/8, ::1).
func loopbackBase(base string) bool {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// shownBase is base as a message may name it: scheme, host and port, nothing that could carry a credential.
func shownBase(base string) string {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// machineRemote: machine is a computer other than the hub's own (a link or SSH node), as the device layer lists it.
// One it does not know, or lists without a kind, is not: it keeps the address as stored, as before #36162. Nor is a
// link entry that reaches the hub's own computer (the device layer merged it with the local entry by machine_uid,
// Summary.HubOwn): a gateway on the hub's loopback is right there (#36529).
func (c *Component) machineRemote(machine string) bool {
	devs := c.host.DeviceLayer()
	if devs == nil || machine == "" {
		return false
	}
	d, ok := devs.Summary(machine)
	return ok && !d.HubOwn && d.Kind != "" && d.Kind != "local"
}

// launchBase is base as provider l's agent takes it (proto.ManagedLauncher.LaunchBaseURL).
func launchBase(l StoredLauncher, base string) string {
	m := l.ManagedLauncher
	m.BaseURL = strings.TrimRight(strings.TrimSpace(base), "/")
	return m.LaunchBaseURL()
}

// deliveredBaseFor is the Base URL machine gets for provider l (the rules above). The device layer is asked only when
// the provider has something to tier (a remote address, or a loopback one): any other provider goes as stored.
func (c *Component) deliveredBaseFor(l StoredLauncher, machine string) deliveredBase {
	if l.Kind == proto.KindFallback {
		return deliveredBase{}
	}
	for m, base := range l.MachineBaseURLs {
		if base != "" && (m == machine || c.host.SameMachine(m, machine)) {
			return deliveredBase{URL: launchBase(l, base), Override: true}
		}
	}
	if l.RemoteBaseURL != "" {
		if !c.machineRemote(machine) {
			return deliveredBase{}
		}
		return deliveredBase{URL: launchBase(l, l.RemoteBaseURL), Override: true}
	}
	stored := l.LaunchBaseURL()
	env, fromEnv := "", false
	if l.EnvSealed != "" {
		if opened, err := c.OpenKey(l.EnvSealed); err == nil {
			env, fromEnv = EnvValue(opened, "ANTHROPIC_BASE_URL")
		}
	}
	effective := stored
	if fromEnv {
		effective = env
	}
	if !loopbackBase(effective) || !c.machineRemote(machine) {
		return deliveredBase{}
	}
	if fromEnv && stored != "" && !loopbackBase(stored) {
		// The env's loopback address is the hub's way to the gateway; the stored one is everyone else's.
		return deliveredBase{URL: stored, Override: true}
	}
	return deliveredBase{Loopback: effective}
}

// withEnvValue is env (one NAME=value a line) with every line that sets name setting value instead.
func withEnvValue(env, name, value string) string {
	lines := strings.Split(env, "\n")
	for i, line := range lines {
		if _, ok := EnvValue(line, name); ok {
			lines[i] = name + "=" + value
		}
	}
	return strings.Join(lines, "\n")
}

// apply puts machine's Base URL (d) into m, the provider as that computer gets it.
func (d deliveredBase) apply(m *proto.ManagedLauncher) {
	if !d.Override {
		return
	}
	m.BaseURL = d.URL
	if m.Env != "" {
		m.Env = withEnvValue(m.Env, "ANTHROPIC_BASE_URL", d.URL)
	}
}
