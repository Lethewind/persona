package models

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/spendcap"
	"github.com/nwverse/persona/server/internal/workflowbudget"
)

type workflowBudgetHost interface {
	WorkflowBudgetController() *workflowbudget.Controller
	OnWorkflowBudgetResumed(ctx context.Context, workflowID assistantwire.WorkflowID)
}

// withCard tags a push's card-ledger source through the shared platform context key the assistant root reads.
func withCard(ctx context.Context, source string) context.Context {
	return platform.WithCardSource(ctx, source)
}

// SpendingCapRoutes wires the process-wide spending cap limiter with Persona's
// model catalog/reference pricing, timezone, owner push notification, and
// settings persistence, and binds the spending-cap HTTP routes.
func (c *Component) SpendingCapRoutes() {
	c.SpendingCapRoutesWith(spendcap.Default())
}

// SpendingCapRoutesWith wires lim instead of spendcap.Default() so isolated
// tests can exercise the full settings, pricing, and owner notification flow
// without touching process-global state.
func (c *Component) SpendingCapRoutesWith(lim *spendcap.Limiter) {
	if lim == nil {
		lim = spendcap.Default()
	}
	ctrl, onResume := c.workflowBudgetWiring()
	lim.Configure(
		spendcap.WithPricer(c.modelPrice),
		spendcap.WithLocation(func() *time.Location {
			if c.host == nil {
				return time.UTC
			}
			if loc := c.host.Location(context.Background()); loc != nil {
				return loc
			}
			return time.UTC
		}),
		spendcap.WithLogf(func(format string, args ...any) {
			if c.host != nil {
				c.host.Logf(format, args...)
			}
		}),
		spendcap.WithNotify(c.notifySpendingCap),
		spendcap.WithWindowStore(c.spendingCapWindowStore()),
		spendcap.WithUsageObserver(c.workflowModelUsageObserver(ctrl)),
	)
	c.loadSpendingCapPolicy(context.Background(), lim)
	c.loadWorkflowBudgetPolicy(context.Background(), ctrl)

	langFn := func(r *http.Request) i18n.Lang {
		if c.host == nil {
			return i18n.Default
		}
		return c.RequestCtxLang(r.Context())
	}
	spendcap.Routes(
		c.host.Handle,
		func() spendcap.Store {
			if c.host == nil {
				return nil
			}
			return c.host.Store()
		},
		lim,
		requestrole.Full,
		langFn,
	)
	workflowbudget.Routes(
		c.host.Handle,
		func() workflowbudget.DigestStore {
			if c.host == nil {
				return nil
			}
			return c.host.Store()
		},
		func() *workflowbudget.Controller { return ctrl },
		requestrole.Full,
		langFn,
		onResume,
	)
}

func (c *Component) workflowBudgetWiring() (*workflowbudget.Controller, func(context.Context, assistantwire.WorkflowID)) {
	if c != nil && c.host != nil {
		if h, ok := c.host.(workflowBudgetHost); ok {
			return h.WorkflowBudgetController(), h.OnWorkflowBudgetResumed
		}
		var st workflowbudget.Store
		if raw, ok := c.host.Store().(workflowbudget.Store); ok {
			st = raw
		}
		var dst workflowbudget.DigestStore
		if raw, ok := c.host.Store().(workflowbudget.DigestStore); ok {
			dst = raw
		}
		return workflowbudget.NewController(st, workflowbudget.WithDigest(dst, time.Hour)), nil
	}
	return workflowbudget.NewController(nil), nil
}

func (c *Component) loadWorkflowBudgetPolicy(ctx context.Context, ctrl *workflowbudget.Controller) {
	if c == nil || c.host == nil || ctrl == nil {
		return
	}
	if st := c.host.Store(); st != nil {
		if err := workflowbudget.LoadPolicy(ctx, st, ctrl); err != nil {
			c.host.Logf("workflowbudget: load policy: %v", err)
		}
	}
	if err := ctrl.HydratePaused(ctx); err != nil {
		c.host.Logf("workflowbudget: hydrate paused: %v", err)
	}
}

func (c *Component) workflowModelUsageObserver(ctrl *workflowbudget.Controller) spendcap.UsageObserver {
	if ctrl == nil {
		return nil
	}
	return func(ctx context.Context, _, _ string, usage aiwire.Usage, costUSD float64) {
		sc, ok := workflowbudget.ExplicitScopeFromContext(ctx)
		if !ok {
			return
		}
		delta := workflowbudget.NewUsageDelta(
			int64(usage.InputTokens),
			int64(usage.OutputTokens),
			int64(usage.CacheReadInputTokens),
			int64(usage.CacheCreationInputTokens),
			costUSD,
			0,
		)
		if delta.TotalTokens() == 0 && costUSD <= 0 {
			return
		}
		bgCtx, cancel := context.WithTimeout(db.Background(context.WithoutCancel(ctx)), db.BackgroundWriteTimeout)
		defer cancel()
		if _, err := ctrl.RecordModelUsage(bgCtx, sc, delta); err != nil && c != nil && c.host != nil {
			c.host.Logf("workflowbudget: record model usage (%s): %v", sc.WorkflowID(), err)
		}
	}
}

func (c *Component) spendingCapWindowStore() spendcap.WindowStore {
	if c == nil || c.host == nil {
		return nil
	}
	ws, _ := c.host.Store().(spendcap.WindowStore)
	return ws
}

func (c *Component) loadSpendingCapPolicy(ctx context.Context, lim *spendcap.Limiter) {
	if lim == nil {
		return
	}
	lim.Configure(spendcap.WithWindowStore(c.spendingCapWindowStore()))
	if c == nil || c.host == nil {
		return
	}
	st := c.host.Store()
	if st == nil {
		return
	}
	if err := spendcap.LoadPolicy(ctx, st, lim); err != nil {
		c.host.Logf("spendcap: load policy: %v", err)
	}
	if err := lim.HydrateWindows(ctx); err != nil {
		c.host.Logf("spendcap: hydrate windows: %v", err)
	}
}

// notifySpendingCap delivers the once-per-window owner notification (P0 push +
// live WebSocket event) when a global spending cap threshold is crossed.
func (c *Component) notifySpendingCap(ctx context.Context, notice assistantwire.SpendingCapNotice) {
	if c.host == nil {
		return
	}
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	lang := c.host.Lang(ctx)
	windowKey := "spending-cap.window_daily"
	if notice.Window == assistantwire.SpendingCapWindowMonthly {
		windowKey = "spending-cap.window_monthly"
	}
	bodyKey := "spending-cap.notify_body_stop"
	switch notice.Action {
	case assistantwire.SpendingCapActionAskOwner:
		bodyKey = "spending-cap.notify_body_ask_owner"
	case assistantwire.SpendingCapActionWarnOnly:
		bodyKey = "spending-cap.notify_body_warn_only"
	}
	detail := noticeMetricDetail(notice)
	loc := time.UTC
	if l := c.host.Location(ctx); l != nil {
		loc = l
	}
	resetsAt := notice.ResetsAt.In(loc).Format("2006-01-02 15:04 MST")
	args := i18n.Args{
		"window":    i18n.T(lang, windowKey),
		"detail":    i18n.Verbatim(detail),
		"resets_at": i18n.Verbatim(resetsAt),
	}
	periodKey := notice.PeriodStart.UTC().Format("2006-01-02")
	n := assistantwire.Notification{
		ID:         fmt.Sprintf("spending_cap:%s:%s", notice.Window, periodKey),
		Kind:       assistantwire.NotifyPush,
		Title:      i18n.T(lang, "spending-cap.notify_title"),
		Body:       i18n.T(lang, bodyKey, args),
		Level:      assistantwire.LevelP0,
		RelatedKey: "spending_cap:" + notice.Window,
		GateClass:  assistantwire.PushGateUrgent,
	}
	c.host.Push(withCard(ctx, platform.CardSourceSpendingCap), n)
	c.host.Event(ctx, map[string]any{
		"type":   assistantwire.EventSpendingCapExceeded,
		"notice": notice,
	})
}

func noticeMetricDetail(n assistantwire.SpendingCapNotice) string {
	switch n.Metric {
	case assistantwire.SpendingCapMetricCostUSD:
		return fmt.Sprintf("$%.4f / $%.2f USD", n.UsedCostUSD, n.LimitCostUSD)
	case assistantwire.SpendingCapMetricTokens:
		return fmt.Sprintf("%d / %d tokens", n.UsedTokens, n.LimitTokens)
	case assistantwire.SpendingCapMetricCalls:
		return fmt.Sprintf("%d / %d calls", n.UsedCalls, n.LimitCalls)
	default:
		return cmp.Or(n.Summary, "limit reached")
	}
}
