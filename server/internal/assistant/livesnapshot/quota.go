package livesnapshot

import (
	"math"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// The model allowance line of the live snapshot (#34143, docs/assistant/assistant.md "Live snapshots and prefix
// caching"): the merged usage accounts the usage bars and the scheduler's headroom read (Devices.UsageAccounts,
// docs/server/usage-windows.md), one short entry each, so the assistant can see which account still has room and when one starts over before it hands
// work out. Nothing here asks a provider or spends allowance: the accounts come from the manager's read-only cache.
//
// The node sends a snapshot section again only when its text changes (node/assistant_context.go), so the numbers are
// coarse: used percent in steps of 10 until 90, and the time to a reset in whole hours, then whole days from two days.

const (
	// quotaLimit: the accounts the line names (the fullest first); the rest are counted.
	quotaLimit = 6
	// quotaWhere: the computers or gateways named per account, each cut to quotaWhereRunes.
	quotaWhere      = 2
	quotaWhereRunes = 24
	quotaNameRunes  = 40
)

// Quota is the line's data for accounts at now (in the user's zone loc); nil when neither account data
// nor fresh guardrail warnings are available from the fleet. Pure.
//
// Windows that already started over are left out (their numbers belong to the last period), as are accounts with no
// window left: a prepaid balance or an extension's notice is not an allowance that resets. A stale account keeps its
// numbers marked stale with when they were read; it is never passed off as current.
func Quota(accounts []proto.UsageAccount, known bool, now time.Time, loc *time.Location, sources ...any) *prompts.SnapshotQuota {
	out := &prompts.SnapshotQuota{Guardrails: quotaGuardrails(sources, now)}
	if !known {
		if len(out.Guardrails) == 0 {
			return nil
		}
		return out
	}
	seen := map[string]bool{}
	for _, a := range accounts {
		if a.ID != "" {
			if seen[a.ID] {
				continue
			}
			seen[a.ID] = true
		}
		row := prompts.SnapshotQuotaAccount{Name: textfmt.Cut(a.Name, quotaNameRunes), Failed: a.Problem != ""}
		if row.Name == "" {
			row.Name = textfmt.Cut(a.Provider, quotaNameRunes)
		}
		for _, w := range a.Windows {
			if qw, ok := quotaWindow(w, now, loc); ok {
				row.Windows = append(row.Windows, qw)
			}
		}
		if len(row.Windows) == 0 {
			continue
		}
		if a.Stale || a.StaleAt != nil && !now.Before(*a.StaleAt) { // the client rule of docs/server/usage-windows.md
			row.Stale, row.SampledAt = true, a.SampledAt.In(loc)
		}
		for _, w := range append(append([]string(nil), a.Machines...), a.Sources...) {
			if w != "" && len(row.Where) < quotaWhere {
				row.Where = append(row.Where, textfmt.Cut(w, quotaWhereRunes))
			}
		}
		if len(out.Accounts) == quotaLimit {
			out.More++
			continue
		}
		out.Accounts = append(out.Accounts, row)
	}
	return out
}

// quotaDocumentSource is the physical device layer's optional quota-document read. Logical device wrappers do not
// necessarily promote it, so the snapshot accepts the layer as any and asserts here, as the dispatcher does.
type quotaDocumentSource interface {
	UsageQuotaDocuments() []devices.UsageQuotaDocument
}

// quotaGuardrails turns checked quota documents into a small, stable advisory list. Only the coarse level and the
// warning flag appear: no observed percentage, threshold or account id enters the prompt, and stale or unknown
// readings disappear rather than claiming a state. Provider/level dedupe keeps ordinary percentage movements from
// changing the prefix.
func quotaGuardrails(sources []any, now time.Time) []prompts.SnapshotQuotaGuardrail {
	type row = prompts.SnapshotQuotaGuardrail
	seen := map[string]row{}
	for _, src := range sources {
		if src == nil {
			continue
		}
		v := reflect.ValueOf(src)
		if v.Kind() == reflect.Ptr && v.IsNil() {
			continue
		}
		reader, ok := src.(quotaDocumentSource)
		if !ok {
			continue
		}
		for _, doc := range reader.UsageQuotaDocuments() {
			snap, ok := quotaroute.Parse(doc.Document(), doc.ReadAt())
			if !ok || snap.Stale(now) {
				continue
			}
			for _, pool := range snap.Pools() {
				g, ok := snap.PoolGuardrail(pool)
				if !ok {
					continue
				}
				level := g.Level()
				if level == "" || level == quotaroute.GuardrailLevelUnknown ||
					level == quotaroute.GuardrailLevelNormal && !g.Warning() {
					continue
				}
				provider := strings.TrimSpace(g.Provider())
				if provider == "" {
					provider = strings.TrimSpace(pool.Provider())
				}
				if provider == "" {
					provider = "quota source"
				}
				provider = textfmt.Cut(provider, quotaNameRunes)
				r := row{Provider: provider, Level: level, Warning: g.Warning()}
				key := provider + "\x00" + level + "\x00" + map[bool]string{true: "1", false: "0"}[r.Warning]
				seen[key] = r
			}
		}
	}
	keys := make([]string, 0, len(seen))
	for key := range seen {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]prompts.SnapshotQuotaGuardrail, 0, min(len(keys), quotaLimit))
	for _, key := range keys {
		if len(out) == quotaLimit {
			break
		}
		out = append(out, seen[key])
	}
	return out
}

// quotaWindow is w as the line shows it at now; false when it already started over.
func quotaWindow(w proto.UsageWindow, now time.Time, loc *time.Location) (prompts.SnapshotQuotaWindow, bool) {
	out := prompts.SnapshotQuotaWindow{Label: w.Label, Model: textfmt.Cut(w.Model, quotaNameRunes), Used: quotaUsed(w.UsedPercent)}
	if out.Label == "" {
		out.Label = proto.WindowLabel(w.WindowMinutes)
	}
	if w.ResetsAt != nil {
		left := w.ResetsAt.Sub(now)
		if left <= 0 {
			return out, false
		}
		out.Resets = w.ResetsAt.In(loc)
		switch {
		case left >= 48*time.Hour:
			out.Days = int(math.Round(left.Hours() / 24))
		case left >= time.Hour:
			out.Hours = int(left / time.Hour)
		}
	}
	return out, true
}

// quotaUsed is a used percentage as the line shows it: in steps of 10 (down) below 90, whole percents from 90 on,
// where each one counts, and 100 for anything at or over the limit.
func quotaUsed(p float64) int {
	switch {
	case math.IsNaN(p) || p <= 0:
		return 0
	case p >= 100:
		return 100
	case p >= 90:
		return int(p)
	default:
		return int(p/10) * 10
	}
}
