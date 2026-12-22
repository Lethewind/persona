package x

import (
	"context"
	"errors"
	"net/url"
)

// ConnectionCheck is a safe summary of one read-only probe, without provider response text.
type ConnectionCheck struct {
	Ok                bool
	Category, Message string
}

// TestConnection uses an isolated API client: it cannot refresh or save credentials, change the sync status,
// populate caches, consume local read budget or alter the live client's rate-limit state.
// The provider may still charge the single identity/public-user request.
func (c *Connector) TestConnection(ctx context.Context) ConnectionCheck {
	c.mu.Lock()
	k := c.keys
	c.mu.Unlock()
	if !k.complete() {
		return ConnectionCheck{Category: "not_signed_in", Message: c.tx.notSignedIn}
	}
	api := &client{base: c.api.base, http: c.api.http, now: c.now, limits: map[string]limit{}}
	path := "/2/users/me"
	if k.AuthMode == "bearer" {
		handle := "X"
		if len(c.cfg.Handles) > 0 {
			normalized, err := normalizeHandle(c.cfg.Handles[0])
			if err != nil {
				return ConnectionCheck{Category: "invalid_settings", Message: c.tx.accountNotFound}
			}
			handle = normalized
		}
		path = "/2/users/by/username/" + url.PathEscape(handle)
	}
	var user oneUser
	err := api.getOnce(ctx, k, path, url.Values{"user.fields": {"id,username"}}, &user)
	if err == nil && (user.Data == nil || !validID(user.Data.ID)) {
		err = errNotFound
	}
	if err == nil {
		return ConnectionCheck{Ok: true, Category: "ok", Message: c.tx.connectionOK}
	}
	category := "unavailable"
	var rate *rateLimited
	switch {
	case errors.Is(err, errUnauthorized):
		category = "invalid_credentials"
	case errors.Is(err, errForbidden):
		category = "insufficient_permission"
	case errors.Is(err, errCredits):
		category = "credits_depleted"
	case errors.As(err, &rate):
		category = "rate_limited"
		if rate.UsageCap {
			category = "usage_cap_exceeded"
		}
	case errors.Is(err, errNotFound):
		category = "account_not_found"
	}
	return ConnectionCheck{Category: category, Message: c.connectionError(err)}
}

// CheckSettings checks a proposed configuration without mutating this connector or touching its data directory.
func (c *Connector) CheckSettings(ctx context.Context, cfg Settings) ConnectionCheck {
	switch cfg.AuthMode {
	case "", "bearer", "oauth1", "oauth2", "oauth2_confidential":
	default:
		return ConnectionCheck{Category: "invalid_settings", Message: c.tx.unreachable}
	}
	for _, raw := range cfg.Handles {
		if _, err := normalizeHandle(raw); err != nil {
			return ConnectionCheck{Category: "invalid_settings", Message: c.tx.accountNotFound}
		}
	}
	probe := New(cfg, Options{Base: c.api.base, Locale: c.locale, Now: c.now})
	c.mu.Lock()
	probe.keys = c.keys
	c.mu.Unlock()
	mode := cfg.AuthMode
	if mode == "" {
		mode = "bearer"
	}
	currentMode := probe.keys.AuthMode
	if currentMode == "" {
		currentMode = "oauth1"
	}
	// Changing mode must be saveable before the corresponding sign-in exists.
	if !probe.keys.complete() || mode != currentMode {
		return ConnectionCheck{Ok: true, Category: "ok", Message: c.tx.connectionOK}
	}
	return probe.TestConnection(ctx)
}
