package doctor

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// shorten cuts s to at most n runes, with … when it cut.
func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// Stable fixed-item / check names shared with the node root and the web grouping table.
const (
	// AgyHooksCheckName is the Antigravity global hooks check and its --fix fixed item.
	AgyHooksCheckName = "agy-hooks"
	// LaunchdCheckName is the LaunchAgent ProcessType check name.
	LaunchdCheckName = "launchd-process-type"
	// LaunchdReloadedName is the fixed item reported when the agent was reloaded.
	LaunchdReloadedName = "launchd-reload"
)

// DefaultRestartWait is how long --fix waits for a reloaded node's sockets to answer.
const DefaultRestartWait = 15 * time.Second

// SeverityRank orders check statuses for consumers that group or sort by
// severity: fail=2, warn=1, ok=0; an unknown status ranks below ok. The report
// itself keeps the stable check sequence (locked by the golden/order tests);
// this is the reusable severity rule for projections such as the machine page.
func SeverityRank(status string) int {
	switch status {
	case DoctorFail:
		return 2
	case DoctorWarn:
		return 1
	case DoctorOK:
		return 0
	default:
		return -1
	}
}

// SortBySeverity returns a fail-first stable copy of checks. Equal severities
// keep their original relative order.
func SortBySeverity(checks []Check) []Check {
	out := slices.Clone(checks)
	slices.SortStableFunc(out, func(a, b Check) int {
		return SeverityRank(b.Status) - SeverityRank(a.Status)
	})
	return out
}

// NotBack marks the socket checks the reloaded node did not bring back in time:
// still failing, but said to be right after a restart, with where the node says why.
func NotBack(rep *Report, names []string, wait time.Duration, logPath string, lang i18n.Lang) {
	if wait <= 0 {
		wait = DefaultRestartWait
	}
	for i := range rep.Checks {
		c := &rep.Checks[i]
		if c.Status == DoctorOK || !slices.Contains(names, c.Name) {
			continue
		}
		c.Detail = i18n.T(lang, "node-doctor.launchd_not_back_detail", i18n.Args{"detail": c.Detail, "wait": wait})
		if logPath == "" {
			c.Hint = i18n.T(lang, "node-doctor.launchd_not_back_hint")
		} else {
			c.Hint = i18n.T(lang, "node-doctor.launchd_not_back_log_hint", i18n.Args{"path": logPath})
		}
	}
}

// WaitForRestart polls the sockets that answered before a LaunchAgent reload until
// they answer again or the wait expires; it returns the names still not back.
func WaitForRestart(ctx context.Context, opts Options, before Report, probe func(context.Context, string) Check) []string {
	var want []string
	for _, c := range before.Checks {
		if (c.Name == "node.sock" || c.Name == "runtime.sock") && c.Status == DoctorOK {
			want = append(want, c.Name)
		}
	}
	wait := opts.RestartWait
	if wait <= 0 {
		wait = DefaultRestartWait
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		want = slices.DeleteFunc(want, func(name string) bool {
			path := opts.NodeSock
			if name == "runtime.sock" {
				path = opts.RuntimeSock
			}
			return probe(ctx, path).Status == DoctorOK
		})
		if len(want) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return want
		case <-time.After(200 * time.Millisecond):
		}
	}
}
