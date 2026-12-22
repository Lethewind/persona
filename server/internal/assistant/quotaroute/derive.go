package quotaroute

import "time"

// SourceWindow is one plain usage window of an account, as a source without a quota document reports it.
type SourceWindow struct {
	windowMinutes  int
	usedPercent    float64
	resetsAt       *time.Time
	protectPercent *float64
	// model names the models the window measures; "" for the account's own window.
	model string
	// exclusive is the source's own word that model's window replaces the account's window of the same length.
	exclusive bool
}

// SourceAccount is one account with its plain usage windows.
type SourceAccount struct {
	id               string
	plan             string
	windows          []SourceWindow
	creditsAvailable bool
}

// NewSourceWindow is a usage window of minutes length with used percent of it gone, resetting at resetsAt (nil: not
// known) and protected at protect (nil: the default reserve). model names the models it measures ("" for the
// account's own window) and exclusive is the source's own word that it replaces the account's window of that length.
func NewSourceWindow(minutes int, used float64, resetsAt *time.Time, protect *float64, model string, exclusive bool) SourceWindow {
	return SourceWindow{windowMinutes: minutes, usedPercent: used, resetsAt: resetsAt, protectPercent: protect, model: model, exclusive: exclusive}
}

// Readable reports whether the window can be judged at now: it has a length, and a reset time that is ahead and
// within one window, or no use at all.
func (w SourceWindow) Readable(now time.Time, p Params) bool {
	_, ok := ScoreWindow(Window{windowMinutes: w.windowMinutes, usedPercent: w.usedPercent, resetsAt: w.resetsAt, protectPercent: w.protectPercent}, now, p)
	return ok
}

// NewSourceAccount is an account on plan with its windows. It carries no id: its bucket is named by its position.
func NewSourceAccount(plan string, windows []SourceWindow) SourceAccount {
	return SourceAccount{plan: plan, windows: windows}
}

// WithCreditsAvailable marks whether the account explicitly reports spendable credits behind its rate-limit windows.
func (a SourceAccount) WithCreditsAvailable(available bool) SourceAccount {
	a.creditsAvailable = available
	return a
}

// DerivedPoolID is the id of the pool Derive makes.
const DerivedPoolID = "derived"

// Derive builds a pool from plain account windows, for a source that sends no quota document (an older extension,
// another schema, a computer's own subscription reading). Each account becomes one account bucket. A window that
// names a model becomes a model bucket of its own, exclusive only when the source said so; the others are the
// account's windows. The pool is metered and its route policy unknown, so the worst schedulable account is assumed:
// nothing is claimed that the source did not say.
func Derive(provider string, accounts []SourceAccount) Pool {
	pool := Pool{id: DerivedPoolID, provider: provider, poolKind: KindMetered, routePolicy: PolicyUnknown, healthy: true}
	for i, a := range accounts {
		b := AccountBucket{id: a.id, accountID: a.id, plan: a.plan, schedulable: true, creditsAvailable: a.creditsAvailable}
		if b.id == "" {
			b.id = "account-" + itoa(i+1)
		}
		for j, w := range a.windows {
			win := Window{windowMinutes: w.windowMinutes, usedPercent: w.usedPercent, resetsAt: w.resetsAt, protectPercent: w.protectPercent}
			if w.model == "" {
				b.windows = append(b.windows, win)
				continue
			}
			b.modelBuckets = append(b.modelBuckets, ModelBucket{id: "model-" + itoa(j+1), models: []string{w.model},
				exclusive: w.exclusive, windows: []Window{win}})
		}
		pool.accountBuckets = append(pool.accountBuckets, b)
	}
	return pool
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
