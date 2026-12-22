package larkcli

import (
	"context"
	"errors"
	"strings"

	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
)

// Version always checks the host's profile gate, even for a cache hit.
func (r *Runner) Version(ctx context.Context) (string, error) {
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return "", err
	}
	version, err := cli.ReadVersion(ctx, r.cache, r.binary, func(ctx context.Context) ([]byte, error) {
		return r.executeProfile(ctx, profile, []string{"--version"}, outputVersion, "", nil)
	})
	return version, cacheError(err)
}

func (r *Runner) AuthStatus(ctx context.Context) (AuthStatus, error) { return r.authStatus(ctx, false) }

func (r *Runner) FreshAuthStatus(ctx context.Context) (AuthStatus, error) {
	return r.authStatus(ctx, true)
}

func (r *Runner) authStatus(ctx context.Context, live bool) (AuthStatus, error) {
	profile, err := r.resolveProfile(ctx)
	if err != nil {
		return AuthStatus{}, err
	}
	out, err := cli.ReadAuth(ctx, r.cache, profile, live, func(ctx context.Context) ([]byte, error) {
		return r.executeProfile(ctx, profile, []string{"auth", "status"}, outputAuth, "", nil)
	})
	if err != nil {
		return AuthStatus{}, cacheError(err)
	}
	return decodeAuth(out, r.now())
}

func cacheError(err error) error {
	if err == nil {
		return nil
	}
	var failure *Error
	if errors.As(err, &failure) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return cliError(KindTimeout, err)
	}
	return cliError(KindOther, err)
}

func (r *Runner) invalidateAuth() {
	if r == nil || r.cache == nil {
		return
	}
	cli.Invalidate(r.cache)
}

// InvalidateChatCache drops cached chat metadata and member rosters for chatID
// across profiles and identities (or all chats when chatID is empty) so
// callers can re-query immediately after membership changes such as inviting
// the bot into a group.
func (r *Runner) InvalidateChatCache(chatID string) {
	if r == nil || r.cache == nil {
		return
	}
	cli.InvalidateChat(r.cache, strings.TrimSpace(chatID))
}

func signedOut(kind ErrorKind) bool { return kind == KindNotLoggedIn || kind == KindExpired }
