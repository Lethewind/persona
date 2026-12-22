package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const agyPoolModeFile = profile.PoolModeFile

func init() {
	for _, method := range []string{assistantwire.AgyProfilesListRPC, assistantwire.AgyProfilesAddRPC, assistantwire.AgyProfilesPatchRPC, assistantwire.AgyProfilesDeleteRPC} {
		nodeRPC(methodName(method), func(n *Node, _ context.Context, raw json.RawMessage) (any, error) {
			return n.agyProfilesCall(method, raw)
		})
	}
}

func agyProfilesRefusal(code, message string) error {
	return profile.Refusal(code, message)
}

func (n *Node) agyProfilesCall(method string, raw json.RawMessage) (any, error) {
	if method != assistantwire.AgyProfilesListRPC {
		var change assistantwire.AgyProfileChange
		if json.Unmarshal(raw, &change) != nil || change.ID != "" && !validAgyProfileID(string(change.ID)) ||
			change.DisplayName != nil && !validAgyProfileName(*change.DisplayName) {
			return nil, agyProfilesRefusal("invalid_request", "Invalid Antigravity profile ID or display name.")
		}
		if err := profile.MapError(n.changeAgyProfiles(method, change)); err != nil {
			if errors.Is(err, profile.ErrDrainAfterCommit) && n.peer != nil {
				_ = n.peer.Notify("launchers.changed", map[string]any{})
			}
			var refusal *rpc.Error
			if errors.As(err, &refusal) {
				return nil, refusal
			}
			return nil, agyProfilesRefusal("agy_profile_change_failed", "The Antigravity profile change failed.")
		}
		if n.peer != nil {
			_ = n.peer.Notify("launchers.changed", map[string]any{})
		}
	}
	view, err := n.agyProfilesView()
	if err != nil {
		return nil, agyProfilesRefusal("agy_profiles_unavailable", "Antigravity profiles could not be read.")
	}
	return view, nil
}

func (n *Node) changeAgyProfiles(method string, change assistantwire.AgyProfileChange) error {
	if err := profile.ValidateChange(method, change, validAgyProfileID); err != nil {
		return err
	}
	switch method {
	case assistantwire.AgyProfilesAddRPC:
		return AddAgyProfile(n.home, string(change.ID), profile.Label(change.DisplayName), 0)
	case assistantwire.AgyProfilesPatchRPC:
		return patchAgyProfiles(n.home, change, n.drainAgyProfile)
	case assistantwire.AgyProfilesDeleteRPC:
		return removeAgyProfile(n.home, string(change.ID), n.drainAgyProfile, clearAgyProfileSignInAndIndex, false)
	default:
		return agyProfilesRefusal("invalid_request", "Unknown Antigravity profile operation.")
	}
}

func clearAgyProfileSignInAndIndex(root *os.Root, id string) error {
	return profile.ClearSignIn(root, id)
}

func patchAgyProfiles(home string, change assistantwire.AgyProfileChange, drain func(string) error) error {
	root, err := openAgyProfileRegistry(home, change.PoolMode != "")
	if change.PoolMode == "" && errors.Is(err, os.ErrNotExist) {
		return profile.ErrNotFound
	}
	if err != nil {
		return err
	}
	defer root.Close()
	lock, err := lockAgyProfiles(root, ".profiles.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	if change.PoolMode != "" {
		return writeAgyProfileFile(root, agyPoolModeFile, change.PoolMode)
	}
	profiles, err := readAgyProfiles(root)
	if err != nil {
		return err
	}
	return profile.ApplyPatch(
		profiles, change,
		func(p agyProfile) string { return p.ID },
		func(p *agyProfile, name string) { p.DisplayName = name },
		func(p *agyProfile, enabled bool) { p.Enabled = enabled },
		func(next []agyProfile) error { return writeAgyProfiles(root, next) },
		drain,
	)
}

func (n *Node) agyProfilesView() (assistantwire.AgyProfiles, error) {
	profiles, err := loadAgyProfiles(n.home)
	if err != nil {
		return assistantwire.AgyProfiles{}, err
	}
	mode := readAgyPoolMode(n.home)
	out := assistantwire.AgyProfiles{PoolMode: mode}
	seen := map[string]string{}
	dataDir, _ := n.agyDataRootForEnv(nil)
	identity, signedIn, isolation := agy.DefaultSignIn(filepath.Join(dataDir, agyProfileToken), nil, agyRuntimeGOOS, agy.KeychainStampFn)
	out.Profiles = append(out.Profiles, assistantwire.AgyProfileView{
		Launcher: "agy", Enabled: proto.BoolTrue, SignedIn: signedIn, PoolMode: mode, IsolationMode: isolation,
	})
	if key := agyProfileBinding(identity, signedIn == proto.BoolTrue); key != "" {
		seen[key] = "agy"
	}
	slices.SortFunc(profiles, func(a, b agyProfile) int {
		return cmp.Or(cmp.Compare(a.Priority, b.Priority), cmp.Compare(a.ID, b.ID))
	})
	for _, profile := range profiles {
		identity, signedIn, _ := readAgyProfileSignIn(n.home, profile.ID)
		name := agyProfilePrefix + profile.ID
		login := "personad node agy-profile login " + profile.ID
		view := assistantwire.AgyProfileView{
			ID: proto.AgyProfileID(profile.ID), DisplayName: profile.DisplayName, Launcher: name, Enabled: proto.BoolOf(profile.Enabled),
			SignedIn: proto.BoolOf(signedIn), PoolMode: mode, IsolationMode: "file", LoginCommand: login,
			HeadlessLoginCommand: login + " --no-browser",
		}
		if key := agyProfileBinding(identity, signedIn); key != "" {
			view.DuplicateOf = seen[key]
			if view.DuplicateOf == "" {
				seen[key] = name
			}
		}
		out.Profiles = append(out.Profiles, view)
	}
	return out, nil
}

func readAgyPoolMode(home string) assistantwire.AgyPoolMode {
	return profile.ReadPoolMode(home)
}
