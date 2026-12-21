package managerconf

import (
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/link"
)

// Binding is the built-in manager's binding to its hub when it is a service of its own (docs/assistant/managers.md
// "The built-in manager as its own service"), in its manager.json under the keys a manager made in the app keeps
// them under: where the hub is, the token the hub gave it for a one-time code (`persona-manager join --builtin`), and
// the hub's TLS fingerprint (plus optional staged next fingerprint during rotation) on an https address with the hub's
// own certificate.
type Binding struct {
	Hub             string `json:"hub,omitempty"`
	HubID           string `json:"hub_id,omitempty"`
	Token           string `json:"token,omitempty"`
	Fingerprint     string `json:"fingerprint,omitempty"`
	FingerprintNext string `json:"fingerprint_next,omitempty"`
}

// bindingKeys are Binding's keys in manager.json.
var bindingKeys = []string{"hub", "hub_id", "token", "fingerprint", "fingerprint_next"}

// ErrNotBound: the built-in manager's manager.json has no token (it was never bound, or the binding was dropped).
var ErrNotBound = errors.New("the built-in manager is not bound to a hub: persona-hub manager-code on the hub's " +
	"machine prints a code, persona-manager join --builtin <hub address> <code> binds it")

// ReadBinding is the binding in the built-in manager's manager.json in the data directory home; ErrNotBound without a
// token.
func ReadBinding(home string) (Binding, error) {
	var b Binding
	raw, err := ReadFile(DefaultFile(home))
	if err != nil {
		return b, err
	}
	if raw == nil {
		return b, ErrNotBound
	}
	o, err := ParseObject(raw)
	if err != nil {
		return b, err
	}
	if err := json.Unmarshal(o.Marshal(), &b); err != nil {
		return Binding{}, err
	}
	b.Hub = strings.TrimSpace(b.Hub)
	b.HubID = strings.TrimSpace(b.HubID)
	b.Token = strings.TrimSpace(b.Token)
	b.Fingerprint = strings.TrimSpace(b.Fingerprint)
	b.FingerprintNext = strings.TrimSpace(b.FingerprintNext)
	if b.FingerprintNext == b.Fingerprint {
		b.FingerprintNext = ""
	}
	if b.Token == "" || b.Hub == "" {
		return Binding{}, ErrNotBound
	}
	return b, nil
}

// WriteBinding puts b into the built-in manager's manager.json in home (its other keys as they were; 0600, Edit), in
// place of any binding it had.
func WriteBinding(home string, b Binding) error {
	fp := strings.TrimSpace(b.Fingerprint)
	fpNext := strings.TrimSpace(b.FingerprintNext)
	if fpNext == fp {
		fpNext = ""
	}
	entries := [][2]string{
		{"hub", strings.TrimSpace(b.Hub)},
		{"hub_id", strings.TrimSpace(b.HubID)},
		{"token", strings.TrimSpace(b.Token)},
		{"fingerprint", fp},
		{"fingerprint_next", fpNext},
	}
	return Edit(DefaultFile(home), func(o *Object) error {
		for _, k := range bindingKeys {
			o.Del(k)
		}
		for _, kv := range entries {
			if kv[1] != "" {
				if err := o.Set(kv[0], kv[1]); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// UpdateHubPins atomically updates only the hub TLS pin keys ("fingerprint", "fingerprint_next") in
// manager.json at file when the file carries a matching pinned binding (same hub and token when provided,
// non-empty existing fingerprint, and valid pin continuity). Unrelated sections and concurrent re-bindings
// are left untouched; genuinely missing or unpinned files are no-ops, while dangling symlinks return an error.
//
// verifiedPrevFP asserts that the caller ALREADY verified SPKI continuity from verifiedPrevFP to fp via
// link.ApplyPinAnnouncement in memory (allowing disk self-heal when an earlier prepare write failed
// transiently before commit). Unverified callers MUST pass "" for verifiedPrevFP.
func UpdateHubPins(file, expectedHub, expectedToken, verifiedPrevFP, fp, fpNext string) (bool, error) {
	file = strings.TrimSpace(file)
	fp = strings.TrimSpace(fp)
	fpNext = strings.TrimSpace(fpNext)
	expectedHub = strings.TrimSpace(expectedHub)
	expectedToken = strings.TrimSpace(expectedToken)
	verifiedPrevFP = strings.TrimSpace(verifiedPrevFP)
	if file == "" || fp == "" {
		return false, nil
	}
	if fpNext == fp {
		fpNext = ""
	}
	if _, err := os.Lstat(file); errors.Is(err, os.ErrNotExist) {
		return false, danglingLink(file)
	}
	var updated bool
	err := editIf(file, func(o *Object) (bool, error) {
		var cur struct {
			Hub             string `json:"hub"`
			Token           string `json:"token"`
			Fingerprint     string `json:"fingerprint"`
			FingerprintNext string `json:"fingerprint_next"`
		}
		if err := json.Unmarshal(o.Marshal(), &cur); err != nil {
			return false, err
		}
		cur.Hub = strings.TrimSpace(cur.Hub)
		cur.Token = strings.TrimSpace(cur.Token)
		cur.Fingerprint = strings.TrimSpace(cur.Fingerprint)
		cur.FingerprintNext = strings.TrimSpace(cur.FingerprintNext)
		if cur.Fingerprint == "" {
			return false, nil
		}
		if expectedHub != "" && cur.Hub != expectedHub {
			return false, nil
		}
		if expectedToken != "" && cur.Token != expectedToken {
			return false, nil
		}
		nextFP, nextFPNext, changed := link.ApplyPinAnnouncement(cur.Fingerprint, cur.FingerprintNext, fp, fpNext)
		if !changed {
			// Heal disk after an in-memory prepare->commit where the prepare write transiently failed:
			// allow advancing only from the caller-verified previous active pin (never regressing a newer promotion).
			if verifiedPrevFP == "" || cur.Fingerprint != verifiedPrevFP || fp == cur.Fingerprint {
				return false, nil
			}
			if link.ValidPin(cur.Fingerprint) && (!link.ValidPin(fp) || (fpNext != "" && !link.ValidPin(fpNext))) {
				return false, nil
			}
			nextFP, nextFPNext = fp, fpNext
		}
		if err := o.Set("fingerprint", nextFP); err != nil {
			return false, err
		}
		if nextFPNext != "" {
			if err := o.Set("fingerprint_next", nextFPNext); err != nil {
				return false, err
			}
		} else {
			o.Del("fingerprint_next")
		}
		updated = true
		return true, nil
	})
	return updated, err
}

// The built-in manager's own service, as `persona-manager install --builtin` installs it and `persona-hub setup`
// names it: the systemd user unit BuiltinService+".service" on Linux, the launchd agent BuiltinLabel on a Mac.
const (
	BuiltinService     = "persona-manager-assistant"
	BuiltinLabel       = launchdLabelPrefix + "assistant"
	launchdLabelPrefix = "com.persona.manager."
)

// LaunchdLabel names the installed launch agent for a manager.
func LaunchdLabel(id string) string { return launchdLabelPrefix + id }

// BuiltinCodeEnv is where `persona-manager install --builtin --join` (and `join --builtin` given no code) reads the
// one-time code from (`persona-hub setup` puts it there): not the command line, which any user of the machine can read
// while it runs, and the hub trades the built-in manager's code from its own machine without any other credential.
const BuiltinCodeEnv = "PERSONA_MANAGER_CODE"

// BuiltinInstallArgs is the command line `persona-hub setup` runs the manager's program with (personad's form): bind
// the built-in manager at hub with the code in BuiltinCodeEnv unless its binding works, then install its service.
func BuiltinInstallArgs(hub string) []string {
	return []string{"manager", "install", "--builtin", "--join", hub}
}

// LocalHubURL is the hub on this machine, from its listen address (hub.json's listen): loopback when it listens on
// every address, else the address it listens on; the default port on loopback when listen is not host:port.
func LocalHubURL(listen string) string {
	host, rawPort, err := net.SplitHostPort(strings.TrimSpace(listen))
	if err != nil {
		return defaultHubURL
	}
	port, ok := validListenPort(rawPort)
	if !ok {
		return defaultHubURL
	}
	if host == "" {
		host = "127.0.0.1"
	} else if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Zone() != "" || ip.Unmap().IsUnspecified() {
			host = "127.0.0.1"
		} else {
			host = ip.Unmap().String()
		}
	} else if _, err := url.Parse("http://" + net.JoinHostPort(host, port)); err != nil {
		return defaultHubURL
	}
	return "http://" + net.JoinHostPort(host, port)
}

// BuiltinCheckArgs is the command line that says, before anything is changed, whether the manager's program can
// install the built-in manager's service here (exit 0): `persona-hub setup --manager-service` runs it first.
func BuiltinCheckArgs() []string {
	return []string{"manager", "install", "--builtin", "--check"}
}

// BuiltinRestartedNewVersion is printed by `manager install --builtin` when it restarts an active service
// because its binary changed or its running executable was replaced or deleted; `hub setup` reads it to report
// the restart without restarting the service a second time.
const BuiltinRestartedNewVersion = "restarted (new version)"

// BuiltinServiceStamp is where `manager install --builtin` and `hub setup` record the SHA-256 digest of the
// binary the built-in manager's service was last started or confirmed running with.
func BuiltinServiceStamp(home string) string {
	return filepath.Join(DefaultDir(home), ".service-binary.sha256")
}
