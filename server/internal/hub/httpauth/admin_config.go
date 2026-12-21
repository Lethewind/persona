package httpauth

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// AdminConfig is hub.json's "admin": who may open the admin UI and how long a sign-in lasts
// (docs/operations/admin.md). The exported name aliases the unexported record so the
// application-layer package adds no app-exported-record while keeping every JSON tag and the
// cross-package construction the hub root performs through its own alias.
type AdminConfig = adminConfig

type adminConfig struct {
	Access       string   `json:"access,omitempty"`
	CIDRs        []string `json:"cidrs,omitempty"`
	SessionHours int      `json:"session_hours,omitempty"`
	// FirstSetup "code" requires the one-time setup code from every source, not only loopback.
	FirstSetup string `json:"first_setup,omitempty"`
}

const FirstSetupCode = "code"

const (
	AccessLoopback = "loopback"
	AccessLAN      = "lan"
	AccessCIDRs    = "cidrs"
	AccessAny      = "any"
)

func (c AdminConfig) SessionLifetime() int { return positiveOr(c.SessionHours, 12) }

func ValidAccess(s string) bool {
	switch s {
	case "", AccessLoopback, AccessLAN, AccessCIDRs, AccessAny:
		return true
	}
	return false
}

// ParseCIDRs accepts networks and single addresses (a bare address is a /32 or /128).
func ParseCIDRs(list []string) ([]netip.Prefix, error) {
	out := make([]netip.Prefix, 0, len(list))
	for _, raw := range list {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, netip.PrefixFrom(p.Addr().Unmap(), min(p.Bits(), p.Addr().Unmap().BitLen())).Masked())
			continue
		}
		if a, err := netip.ParseAddr(s); err == nil {
			a = a.Unmap().WithZone("")
			out = append(out, netip.PrefixFrom(a, a.BitLen()))
		} else {
			return nil, fmt.Errorf("not a network: %q", s)
		}
	}
	return out, nil
}

func SplitList(s string) []string {
	var out []string
	for _, item := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

// AdminEnv is the deployment-given scope (PERSONA_ADMIN_ACCESS/_CIDRS); nil when unset.
func AdminEnv() *AdminConfig {
	access := strings.TrimSpace(identity.Getenv("PERSONA_ADMIN_ACCESS"))
	if access == "" {
		return nil
	}
	return &AdminConfig{Access: access, CIDRs: SplitList(identity.Getenv("PERSONA_ADMIN_CIDRS"))}
}

// JSONObject is hub.json as an edit sees it.
type JSONObject = managerconf.Object

var (
	ParseJSONObject = managerconf.ParseObject
)

// HubJSONMu serializes this process's hub.json edits; the directory lock handles other processes.
var HubJSONMu sync.Mutex

func EditHubJSON(dir string, edit func(o *JSONObject) error) error {
	HubJSONMu.Lock()
	defer HubJSONMu.Unlock()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	unlock, err := managerconf.LockDir(dir)
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(dir, "hub.json")
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	o, err := ParseJSONObject(b)
	if err != nil {
		return fmt.Errorf("%s: %w (not changed)", path, err)
	}
	if err := edit(o); err != nil {
		return err
	}
	out, err := o.Indented()
	if err != nil {
		return err
	}
	return managerconf.WriteFileAtomic(path, out, 0o600)
}

func ReadHubJSON(dir string) (*JSONObject, error) {
	b, err := os.ReadFile(filepath.Join(dir, "hub.json"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return ParseJSONObject(b)
}

func positiveOr(value, fallback int) int {
	if value > 0 {
		return value
	}
	return fallback
}
