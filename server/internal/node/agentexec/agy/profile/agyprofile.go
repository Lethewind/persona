// Package agyprofile holds validation, patching, and runtime-drain helpers for
// managed Antigravity profiles.
//
//persona:layer library
package profile

import (
	"cmp"
	"context"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrDrainAfterCommit marks a drain error that occurred after Enabled=false was
// already written to profiles.json, so RPC callers still notify clients of the
// committed launcher change while surfacing the drain error.
var (
	ErrDrainAfterCommit = errors.New("agy-profile: drain failed after committing disable")
	ErrExists           = errors.New("agy-profile: profile already exists")
	ErrNotFound         = errors.New("agy-profile: unknown profile")
)

// MapError translates profile domain sentinels into structured RPC refusals.
// Post-commit drain failures pass through unchanged so callers still observe
// ErrDrainAfterCommit and emit launcher-change notifications.
func MapError(err error) error {
	switch {
	case errors.Is(err, ErrDrainAfterCommit):
		return err
	case errors.Is(err, ErrExists):
		return Refusal("already_exists", "Antigravity profile already exists.")
	case errors.Is(err, ErrNotFound):
		return Refusal("not_found", "Antigravity profile not found.")
	default:
		return err
	}
}

// WrapDrainAfterCommit marks err with ErrDrainAfterCommit while preserving err
// for errors.Is / errors.As callers.
func WrapDrainAfterCommit(err error) error {
	if err == nil {
		return nil
	}
	return errors.Join(ErrDrainAfterCommit, err)
}

// Refusal builds a structured RPC error for profile operations.
func Refusal(code, message string) error {
	return &rpc.Error{Code: code, Message: message}
}

// Label normalizes an optional profile display name.
func Label(label *string) string {
	if label == nil {
		return ""
	}
	return strings.TrimSpace(*label)
}

// ValidateChange checks method-specific constraints for a profile mutation.
func ValidateChange(method string, change assistantwire.AgyProfileChange, validID func(string) bool) error {
	if change.PoolMode != "" {
		if method != assistantwire.AgyProfilesPatchRPC || change.ID != "" || change.DisplayName != nil || change.Enabled != proto.BoolUnset ||
			(change.PoolMode != assistantwire.AgyPoolExplicit && !change.PoolMode.CrossAccount()) {
			return Refusal("invalid_request", "Invalid Antigravity scheduling mode change.")
		}
		if change.PoolMode.CrossAccount() && !change.ConfirmNonIsolated {
			return Refusal("confirmation_required", "Confirm the risks of cross-account scheduling.")
		}
		return nil
	}
	if !validID(string(change.ID)) {
		return Refusal("invalid_request", "Invalid Antigravity profile ID or display name.")
	}
	return nil
}

// ApplyPatch updates the target profile, persists via write, and drains active
// workers when the patch disables the profile.
func ApplyPatch[T any](
	profiles []T,
	change assistantwire.AgyProfileChange,
	idOf func(T) string,
	setName func(*T, string),
	setEnabled func(*T, bool),
	write func([]T) error,
	drain func(string) error,
) error {
	idx := slices.IndexFunc(profiles, func(p T) bool { return idOf(p) == string(change.ID) })
	if idx < 0 {
		return Refusal("not_found", "Antigravity profile not found.")
	}
	if change.DisplayName != nil {
		setName(&profiles[idx], cmp.Or(Label(change.DisplayName), string(change.ID)))
	}
	if change.Enabled != proto.BoolUnset {
		setEnabled(&profiles[idx], change.Enabled == proto.BoolTrue)
	}
	if err := write(profiles); err != nil {
		return err
	}
	if change.Enabled == proto.BoolFalse && drain != nil {
		return WrapDrainAfterCommit(drain(string(change.ID)))
	}
	return nil
}

// ApplyRemove validates existence of id, acquires the per-profile login lock,
// disables and drains active workers, runs cleanup, and removes id from profiles.
// When allowUnregistered is true and id is not registered, cleanup still runs
// if exists reports an entry on disk; otherwise ErrNotFound is returned without
// acquiring lockLogin.
func ApplyRemove[T any](
	profiles []T,
	id string,
	allowUnregistered bool,
	exists func() (bool, error),
	lockLogin func() (io.Closer, error),
	idOf func(T) string,
	isEnabled func(T) bool,
	disable func(*T),
	write func([]T) error,
	drain func(string) error,
	cleanup func() error,
) error {
	index := slices.IndexFunc(profiles, func(p T) bool { return idOf(p) == id })
	if index < 0 {
		if !allowUnregistered || exists == nil {
			return ErrNotFound
		}
		ok, err := exists()
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
	}
	if lockLogin != nil {
		login, err := lockLogin()
		if err != nil {
			return err
		}
		if login != nil {
			defer login.Close()
		}
	}
	disabled := false
	if index >= 0 && isEnabled(profiles[index]) {
		disable(&profiles[index])
		if err := write(profiles); err != nil {
			return err
		}
		disabled = true
	}
	wrapAfterDisable := func(err error) error {
		if disabled {
			return WrapDrainAfterCommit(err)
		}
		return err
	}
	if drain != nil {
		if err := drain(id); err != nil {
			return wrapAfterDisable(err)
		}
	}
	if cleanup != nil {
		if err := cleanup(); err != nil {
			return wrapAfterDisable(err)
		}
	}
	if index >= 0 {
		if err := write(slices.Delete(profiles, index, index+1)); err != nil {
			return wrapAfterDisable(err)
		}
	}
	return nil
}

// WithLaunchers replaces any native agy@ launchers in list with enabled
// managed profiles from home, sorted by priority then id. Managed profiles run
// through the companion and therefore leave RunHere false. Only the node can
// attest that the current built-in companion enforces Inbox isolation.
func WithLaunchers(home string, list []proto.Launcher, canEnforceReadonly, supportsInbox bool) []proto.Launcher {
	profiles, err := loadAgyProfiles(home)
	if err != nil || len(profiles) == 0 {
		return list
	}
	slices.SortFunc(profiles, func(a, b profile) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), cmp.Compare(a.ID, b.ID))
	})
	out := slices.DeleteFunc(slices.Clone(list), func(l proto.Launcher) bool {
		return strings.HasPrefix(l.Name, agyProfilePrefix)
	})
	for _, p := range profiles {
		if p.Enabled {
			out = append(out, proto.Launcher{
				Name: agyProfilePrefix + p.ID, Agent: "agy", Source: agyProfileSource,
				DisplayName: p.DisplayName, ProfileID: proto.AgyProfileID(p.ID), IsolationMode: "file",
				QuotaScope: agyProfileScope(p.ID), Assistant: true, SupervisionPolicy: true, ModelRun: true,
				EnforceReadonly: canEnforceReadonly, BuiltinCompanion: supportsInbox, InboxPolicy: supportsInbox,
			})
		}
	}
	return out
}

// DrainPeers asks every local Antigravity runtime peer to drain launcher.
// A nil or failing peer is recorded without skipping remaining healthy peers.
func DrainPeers(ctx context.Context, peers []*rpc.Peer, launcher string) error {
	var drainErr error
	for _, peer := range peers {
		var reply struct {
			Drained bool `json:"drained"`
		}
		if peer == nil || peer.Call(ctx, "runtime.profile_drain", map[string]string{"id": launcher}, &reply) != nil || !reply.Drained {
			drainErr = errors.New("agy-profile: could not stop Antigravity profile workers")
		}
	}
	return drainErr
}
