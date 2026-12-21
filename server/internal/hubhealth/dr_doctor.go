package hubhealth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/netaddr"
)

const drDrillFreshnessWindow = 30 * 24 * time.Hour

// ReportDoctorDR queries GET /api/v1/admin/cli/dr/status and emits DR quarantine and drill-freshness findings.
// Healthy installations with no DR quarantine or verify drill never emit a problem.
func ReportDoctorDR(ctx context.Context, get func(context.Context, string) (*http.Response, error), now time.Time, okFn, problemFn, infoFn func(string, string), noteFn func(string)) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	resp, err := get(ctx, "/api/v1/admin/cli/dr/status")
	if err != nil {
		return
	}
	var body struct {
		Quarantine          db.DRQuarantine  `json:"quarantine"`
		ManagerQuarantine   *db.DRQuarantine `json:"manager_quarantine"`
		UnresolvedUncertain int64            `json:"unresolved_uncertain"`
		LatestVerifyAt      time.Time        `json:"latest_verify_at"`
		LatestVerifyOutcome string           `json:"latest_verify_outcome"`
	}
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || decodeErr != nil {
		return
	}
	const item = "Disaster recovery"
	mgrActive := body.ManagerQuarantine != nil && body.ManagerQuarantine.Active
	mgrSelfFenced := mgrActive && body.ManagerQuarantine.Cause == db.DRQuarantineCauseSelfFenced
	switch {
	case body.Quarantine.Active && body.Quarantine.Cause == db.DRQuarantineCauseSelfFenced:
		problemFn(item, fmt.Sprintf("hub is self-fenced (local_term=%d observed_term=%d from=%s); verify stale primary isolation before running personad dr unquarantine --confirm --force-self-fenced",
			body.Quarantine.LocalTerm, body.Quarantine.ObservedTerm, body.Quarantine.ObservedFrom))
	case mgrSelfFenced:
		problemFn(item, fmt.Sprintf("manager is self-fenced (promote_ref=%s); verify stale primary isolation before running personad dr unquarantine --confirm --force-self-fenced",
			body.ManagerQuarantine.PromoteRef))
	case body.Quarantine.Active:
		infoFn(item, fmt.Sprintf("quarantine safe-mode active (cause=%s promote_ref=%s unresolved_uncertain=%d); inspect uncertain side effects and run personad dr unquarantine --confirm",
			body.Quarantine.Cause, body.Quarantine.PromoteRef, body.UnresolvedUncertain))
	case mgrActive:
		infoFn(item, fmt.Sprintf("manager quarantine safe-mode active (cause=%s promote_ref=%s unresolved_uncertain=%d); inspect uncertain side effects and run personad dr unquarantine --confirm",
			body.ManagerQuarantine.Cause, body.ManagerQuarantine.PromoteRef, body.UnresolvedUncertain))
	case body.UnresolvedUncertain > 0:
		infoFn(item, fmt.Sprintf("quarantine inactive, but %d unresolved uncertain side effect(s) remain", body.UnresolvedUncertain))
	default:
		okFn(item, "quarantine inactive")
	}
	switch {
	case body.LatestVerifyAt.IsZero():
		noteFn("DR verify drill: no recorded drill yet (run personad dr verify --record-drill)")
	case body.LatestVerifyOutcome != "" && body.LatestVerifyOutcome != db.DREventOutcomeOK:
		noteFn(fmt.Sprintf("DR verify drill: latest drill %s at %s", body.LatestVerifyOutcome, body.LatestVerifyAt.UTC().Format(time.RFC3339)))
	case now.Sub(body.LatestVerifyAt) > drDrillFreshnessWindow:
		noteFn(fmt.Sprintf("DR verify drill: stale (last passed %s; recommended <= 30d)", body.LatestVerifyAt.UTC().Format(time.RFC3339)))
	default:
		noteFn(fmt.Sprintf("DR verify drill: fresh (last passed %s)", body.LatestVerifyAt.UTC().Format(time.RFC3339)))
	}
}

// ReportDoctorRoute inspects one interface name and emits ok or problem on the doctor report.
func ReportDoctorRoute(l i18n.Lang, iface, source string, okFn, problemFn func(string, string)) {
	name := strings.ToLower(iface)
	suspect := false
	for _, prefix := range []string{"tun", "utun", "tap", "wg", "tailscale", "vpn", "ipsec"} {
		suspect = suspect || strings.HasPrefix(name, prefix)
	}
	if target, err := filepath.EvalSymlinks(filepath.Join("/sys/class/net", iface)); err == nil {
		suspect = suspect || strings.HasPrefix(target, "/sys/devices/virtual/") && iface != "lo"
	}
	routeItem := i18n.T(l, "hub-doctor.item_route")
	args := i18n.Args{"source": source, "interface": iface}
	if suspect {
		problemFn(routeItem, i18n.T(l, "hub-doctor.route_suspect", args))
	} else {
		okFn(routeItem, i18n.T(l, "hub-doctor.route_ok", args))
	}
}

// ReportDoctorSystem runs the Linux routing and firewall checks for `personad hub doctor`.
func ReportDoctorSystem(ctx context.Context, l i18n.Lang, okFn, problemFn, infoFn func(string, string), noteFn func(string)) {
	if runtime.GOOS != "linux" {
		infoFn(i18n.T(l, "hub-doctor.item_routes_firewall"), i18n.T(l, "hub-doctor.routes_not_linux"))
		return
	}
	routeItem := i18n.T(l, "hub-doctor.item_route")
	reportRoute := func(iface, source string) { ReportDoctorRoute(l, iface, source, okFn, problemFn) }
	for _, item := range []struct {
		path string
		ipv6 bool
	}{{"/proc/net/route", false}, {"/proc/net/ipv6_route", true}} {
		b, err := os.ReadFile(item.path)
		if err != nil {
			infoFn(routeItem, i18n.T(l, "hub-doctor.route_unreadable", i18n.Args{"path": item.path}))
			continue
		}
		ifaces := DoctorRouteInterfaces(string(b), item.ipv6)
		if len(ifaces) == 0 {
			infoFn(routeItem, i18n.T(l, "hub-doctor.route_empty", i18n.Args{"path": item.path}))
		}
		for _, iface := range ifaces {
			reportRoute(iface, item.path)
		}
	}
	query := i18n.T(l, "hub-doctor.item_route_query")
	if b, err := runDoctorCommand(ctx, "ip", "-6", "route", "get", "2001:db8::1"); err == nil {
		fields := strings.Fields(string(b))
		for i := 0; i+1 < len(fields); i++ {
			if fields[i] == "dev" {
				reportRoute(fields[i+1], query)
				break
			}
		}
	} else {
		infoFn(query, i18n.T(l, "hub-doctor.route_query_skipped"))
	}
	firewall := i18n.T(l, "hub-doctor.item_firewall")
	for _, command := range [][]string{{"ufw", "status"}, {"nft", "list", "ruleset"}} {
		b, err := runDoctorCommand(ctx, command[0], command[1:]...)
		if err != nil {
			infoFn(firewall, i18n.T(l, "hub-doctor.firewall_skipped", i18n.Args{"command": command[0]}))
			continue
		}
		if strings.Contains(string(b), "Status: inactive") || strings.TrimSpace(string(b)) == "" {
			problemFn(firewall, i18n.T(l, "hub-doctor.firewall_off", i18n.Args{"command": command[0]}))
		} else {
			okFn(i18n.T(l, "hub-doctor.item_firewall_read"), i18n.T(l, "hub-doctor.firewall_read", i18n.Args{"command": strings.Join(command, " ")}))
			for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
				noteFn(strings.TrimRight(line, " \t\r"))
			}
		}
	}
}

func runDoctorCommand(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.WaitDelay = time.Second
	return cmd.Output()
}

// DoctorRouteInterfaces extracts default-route non-loopback interfaces from /proc/net/{route,ipv6_route}.
func DoctorRouteInterfaces(raw string, ipv6 bool) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(line)
		var iface, flags string
		if ipv6 {
			if len(f) < 10 {
				continue
			}
			iface, flags = f[9], f[8]
		} else {
			if len(f) < 11 || f[1] != "00000000" || f[7] != "00000000" {
				continue
			}
			iface, flags = f[0], f[3]
		}
		bits, err := strconv.ParseUint(flags, 16, 32)
		if err != nil || bits&1 == 0 || bits&0x200 != 0 || iface == "lo" || seen[iface] {
			continue
		}
		seen[iface] = true
		out = append(out, iface)
	}
	return out
}

// RelayRefusalDetail is true for a named relay's HTTP refusal (4xx/5xx).
func RelayRefusalDetail(detail string) bool {
	if !strings.Contains(detail, " (relay ") {
		return false
	}
	status, _, _ := strings.Cut(detail, " ")
	code, err := strconv.Atoi(status)
	return err == nil && code >= 400 && code < 600
}

var doctorAddressReasons = []struct {
	bit netaddr.Flags
	key string
}{
	{netaddr.FlagTemporary, "hub-doctor.reason_temporary"},
	{netaddr.FlagDeprecated, "hub-doctor.reason_deprecated"},
	{netaddr.FlagTentative, "hub-doctor.reason_tentative"},
	{netaddr.FlagDADFailed, "hub-doctor.reason_dad_failed"},
}

// DoctorAddressReason describes why an IP address is excluded from public IPv6 reachability.
func DoctorAddressReason(l i18n.Lang, a netaddr.Addr) string {
	var reasons []string
	if class := netaddr.Classify(a.IP); class != netaddr.GlobalIPv6 {
		reasons = append(reasons, i18n.T(l, "hub-doctor.reason_not_global", i18n.Args{"class": string(class)}))
	}
	if !a.FlagsKnown || !a.ScopeKnown {
		reasons = append(reasons, i18n.T(l, "hub-doctor.reason_flags_unknown"))
	}
	if a.ScopeKnown && a.Scope != 0 {
		reasons = append(reasons, i18n.T(l, "hub-doctor.reason_scope"))
	}
	if a.Virtual || a.InterfaceFlags&net.FlagLoopback != 0 {
		reasons = append(reasons, i18n.T(l, "hub-doctor.reason_virtual"))
	}
	if a.InterfaceFlags&net.FlagUp == 0 {
		reasons = append(reasons, i18n.T(l, "hub-doctor.reason_down"))
	}
	for _, flag := range doctorAddressReasons {
		if a.Flags&flag.bit != 0 {
			reasons = append(reasons, i18n.T(l, flag.key))
		}
	}
	if a.LifetimesKnown && (a.PreferredLifetime == 0 || a.ValidLifetime == 0) {
		reasons = append(reasons, i18n.T(l, "hub-doctor.reason_expired"))
	}
	return strings.Join(reasons, i18n.T(l, "hub-doctor.list_separator"))
}

// ReportDoctorIPv6 checks this machine's global IPv6 addresses and returns all discovered addresses.
func ReportDoctorIPv6(l i18n.Lang, okFn, problemFn func(string, string), noteFn func(string)) []netaddr.Addr {
	item := i18n.T(l, "hub-doctor.item_ipv6")
	addrs, err := netaddr.List()
	if err != nil {
		problemFn(item, i18n.T(l, "hub-doctor.ipv6_unreadable"))
		return addrs
	}
	stable := 0
	for _, a := range addrs {
		if !a.IP.Is6() {
			continue
		}
		if netaddr.Stable(a) {
			stable++
			okFn(item, i18n.T(l, "hub-doctor.ipv6_stable", i18n.Args{"ip": a.IP.String(), "interface": a.Interface}))
		} else {
			noteFn(i18n.T(l, "hub-doctor.ipv6_excluded", i18n.Args{"ip": a.IP.String(), "interface": a.Interface,
				"reason": DoctorAddressReason(l, a)}))
		}
	}
	if stable == 0 {
		problemFn(item, i18n.T(l, "hub-doctor.ipv6_none"))
	}
	return addrs
}
