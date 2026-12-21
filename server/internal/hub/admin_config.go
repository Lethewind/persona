package hub

import (
	"net/netip"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// AdminConfig is hub.json's "admin" section. The record and its rules live in hub/httpauth/admin_config.go; the root
// keeps this alias so every existing construction (AdminConfig{Access: accessLAN, …}) and JSON tag stays identical.
type AdminConfig = httpauth.AdminConfig

const firstSetupCode = httpauth.FirstSetupCode

const (
	accessLoopback = httpauth.AccessLoopback
	accessLAN      = httpauth.AccessLAN
	accessCIDRs    = httpauth.AccessCIDRs
	accessAny      = httpauth.AccessAny
)

func validAccess(s string) bool { return httpauth.ValidAccess(s) }

func parseCIDRs(list []string) ([]netip.Prefix, error) { return httpauth.ParseCIDRs(list) }

func splitList(s string) []string { return httpauth.SplitList(s) }

func adminEnv() *AdminConfig { return httpauth.AdminEnv() }

// jsonObject is hub.json as an edit sees it; the manager's editor is the same one the package uses.
type jsonObject = httpauth.JSONObject

var (
	parseJSONObject = managerconf.ParseObject
	marshalNoEscape = managerconf.MarshalNoEscape
)

func editHubJSON(dir string, edit func(o *jsonObject) error) error {
	return httpauth.EditHubJSON(dir, edit)
}

func readHubJSON(dir string) (*jsonObject, error) { return httpauth.ReadHubJSON(dir) }
