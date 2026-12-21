package codexstart

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ThreadWaitPorts are the node boundaries the first-thread waiter needs. The
// node binds its rollout index, pane reads, key sending and claim registry.
type ThreadWaitPorts = threadWaitPorts

type threadWaitPorts struct {
	Poll        time.Duration
	MaxWait     time.Duration
	DialogPause time.Duration

	HomeBudget  func() time.Duration
	Homes       func(pane string) []string
	Rollouts    func(home string, by time.Time) []Rollout
	ThreadStart func(path string) (time.Time, string)
	PublicID    func(home, rawID string) string
	Claim       func(pane, id string) bool

	ReadPane       func(ctx context.Context, pane string) (string, error)
	StartupFailure func(ctx context.Context, pane, text string) error
	SendKeys       func(ctx context.Context, pane string, keys ...string) error
	SkipUpdateKeys func(text string) []string
	Sleep          func(ctx context.Context, d time.Duration) bool

	Now          func() time.Time
	EvalSymlinks func(path string) (string, error)
	PaneIsCodex  func(ctx context.Context, pane string) bool

	// SignInError is the coded refusal returned when the pane shows sign-in.
	SignInError error
	// StallError builds the coded stalled error for a Codex pane.
	StallError func(message string) error
}

// Rollout is the subset of the node's indexed rollout row the waiter compares.
// It is an alias over an unexported struct (codexdiscovery.Process pattern) so
// the library adds no exported-field record while the node builds keyed values.
type Rollout = rollout

type rollout struct {
	Path  string
	ID    string
	Cwd   string
	Mtime time.Time
}

// WaitThread polls rollouts and the pane screen until the launch's own thread
// is claimed, the screen reports a terminal failure/sign-in, or the budget
// expires. It is the faithful move of node waitCodexThread.
func WaitThread(ctx context.Context, pane, cwd, prompt string, began time.Time, p ThreadWaitPorts) (string, error) {
	now := p.Now
	if now == nil {
		now = time.Now
	}
	deadline := now().Add(p.MaxWait)
	resolved := cwd
	if r, err := p.EvalSymlinks(cwd); err == nil {
		resolved = r
	}
	for now().Before(deadline) {
		wait := min(time.Until(deadline), p.Poll)
		if wait > 0 && !p.Sleep(ctx, wait) {
			return "", ctx.Err()
		}
		scanBy := now().Add(p.HomeBudget())
		for _, home := range p.Homes(pane) {
			for _, r := range p.Rollouts(home, scanBy) {
				if (r.Cwd != cwd && r.Cwd != resolved) || r.Mtime.Before(began.Add(-time.Second)) {
					continue
				}
				// A thread begun by this launch (not one resumed in the same
				// directory) whose first message is ours.
				at, first := p.ThreadStart(r.Path)
				if !at.Before(began.Add(-2*time.Second)) && strings.TrimSpace(first) == strings.TrimSpace(prompt) {
					id := p.PublicID(home, r.ID)
					if p.Claim(pane, id) {
						return id, nil
					}
				}
			}
		}
		text, err := p.ReadPane(ctx, pane)
		if err != nil {
			continue
		}
		if err := p.StartupFailure(ctx, pane, text); err != nil {
			return "", err
		}
		if SignInScreen(text) {
			return "", p.SignInError
		}
		if keys := TrustKeys(text); keys != nil {
			_ = p.SendKeys(ctx, pane, keys...)
			if !p.Sleep(ctx, time.Second) {
				return "", ctx.Err()
			}
			continue
		}
		if keys := p.SkipUpdateKeys(text); keys != nil {
			_ = p.SendKeys(ctx, pane, keys...)
			_ = p.Sleep(ctx, p.DialogPause)
		}
	}
	message := fmt.Sprintf("Codex 已经在电脑上的新标签里打开了，但 %g 秒内没认出它这次的会话（第一条消息还没进它的会话记录）", p.MaxWait.Seconds())
	if p.PaneIsCodex(ctx, pane) {
		return "", p.StallError(message)
	}
	return "", fmt.Errorf("%s", message)
}
