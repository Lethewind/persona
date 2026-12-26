package profile

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agyProfileDir      = "agy-profiles"
	agyProfileRegistry = "profiles.json"
	agyProfileSource   = proto.AgyProfileSource
	agyProfilePrefix   = "agy@"
)

var agyProfileID = lazyre.New(proto.AgyProfileIDPattern)

type profile struct {
	ID          string    `json:"id"`
	DisplayName string    `json:"display_name"`
	Enabled     bool      `json:"enabled"`
	Priority    int       `json:"priority"`
	CreatedAt   time.Time `json:"created_at"`
}

func validAgyProfileID(id string) bool {
	return proto.ValidAgyProfileID(id)
}

func validAgyProfileName(name string) bool {
	return len(name) <= 128 && !strings.ContainsAny(name, "@\r\n\t\x00")
}

func agyProfileScope(id string) string { return proto.AgyProfileUsageSource(proto.AgyProfileID(id)) }

func openAgyProfileRegistry(home string, create bool) (*os.Root, error) {
	if !filepath.IsAbs(home) {
		return nil, errors.New("agy-profile: an absolute home directory is required")
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	persona, err := openAgyProfileDir(root, ".persona", create)
	if err != nil {
		return nil, err
	}
	defer persona.Close()
	return openAgyPrivateDir(persona, agyProfileDir, create)
}

func openAgyProfileDir(parent *os.Root, name string, create bool) (*os.Root, error) {
	if create {
		if err := parent.Mkdir(name, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	disk, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !disk.IsDir() {
		return nil, errors.New("agy-profile: expected a directory without symlinks")
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if opened, err := dir.Stat("."); err != nil || !os.SameFile(disk, opened) {
		dir.Close()
		return nil, errors.New("agy-profile: directory changed during access")
	}
	return dir, nil
}

func readAgyProfiles(root *os.Root) ([]profile, error) {
	info, err := root.Lstat(agyProfileRegistry)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || osproc.PosixFileMode && info.Mode().Perm() != 0o600 {
		return nil, errors.New("agy-profile: registry must be a regular file with mode 0600")
	}
	data, err := root.ReadFile(agyProfileRegistry)
	if err != nil {
		return nil, err
	}
	var profiles []profile
	if err := json.Unmarshal(data, &profiles); err != nil {
		return nil, errors.New("agy-profile: invalid registry")
	}
	seen := make(map[string]bool, len(profiles))
	for _, profile := range profiles {
		if !validAgyProfileID(profile.ID) || !validAgyProfileName(profile.DisplayName) || seen[profile.ID] {
			return nil, errors.New("agy-profile: invalid registry entry")
		}
		seen[profile.ID] = true
	}
	return profiles, nil
}

func writeAgyProfiles(root *os.Root, profiles []profile) error {
	return writeAgyProfileFile(root, agyProfileRegistry, profiles)
}

func writeAgyProfileFile(root *os.Root, name string, value any) error {
	stage := "." + name + ".tmp"
	if err := root.Remove(stage); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	file, err := root.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(stage)
	enc := json.NewEncoder(file)
	enc.SetIndent("", "  ")
	err = enc.Encode(value)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return root.Rename(stage, name)
}

func lockAgyProfiles(root *os.Root, name string) (*os.File, error) {
	if info, err := root.Lstat(name); err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("agy-profile: invalid registry lock")
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return link.LockFileHandle(filepath.Join(root.Name(), name), false)
}

// AddAgyProfile registers a profile and prepares its private HOME.
func AddAgyProfile(home, id, name string, priority int) error {
	if !validAgyProfileID(id) {
		return errors.New("agy-profile: invalid profile ID")
	}
	name = cmp.Or(strings.TrimSpace(name), id)
	if !validAgyProfileName(name) {
		return errors.New("agy-profile: display name must be a label without an email address")
	}
	root, err := openAgyProfileRegistry(home, true)
	if err != nil {
		return err
	}
	defer root.Close()
	lock, err := lockAgyProfiles(root, ".profiles.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	profiles, err := readAgyProfiles(root)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(profiles, func(p profile) bool { return p.ID == id }) {
		return ErrExists
	}
	if err := prepareAgyProfileHome(root, home, id, true); err != nil {
		return err
	}
	profiles = append(profiles, profile{
		ID: id, DisplayName: name, Enabled: true, Priority: priority, CreatedAt: time.Now().UTC(),
	})
	return writeAgyProfiles(root, profiles)
}

// RemoveAgyProfile unregisters a profile. Purge also removes its local data.
// LocalDrain asks the node-local socket to confirm profile workers stopped.
// The node root injects its socket implementation; nil means no local drain.
var LocalDrain func(home, id string) error

// Remove removes a registered profile. When purge is true its on-disk profile
// tree is removed as well. The node root supplies the local worker drain.
func Remove(home, id string, purge bool) error {
	var cleanup func(*os.Root, string) error
	if purge {
		cleanup = func(root *os.Root, id string) error { return root.RemoveAll(id) }
	}
	drain := func(id string) error {
		if LocalDrain == nil {
			return nil
		}
		return LocalDrain(home, id)
	}
	return RemoveWith(home, id, drain, cleanup, purge)
}

// RemoveWith runs the remove state machine with caller-supplied drain and
// cleanup ports (used by the node root and its white-box tests).
func RemoveWith(home, id string, drain func(string) error, cleanup func(*os.Root, string) error, allowUnregistered bool) error {
	return removeProfile(home, id, drain, cleanup, allowUnregistered)
}

func removeProfile(home, id string, drain func(string) error, cleanup func(*os.Root, string) error, allowUnregistered bool) error {
	if !validAgyProfileID(id) {
		return errors.New("agy-profile: invalid profile ID")
	}
	root, err := openAgyProfileRegistry(home, false)
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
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
	profiles, err := readAgyProfiles(root)
	if err != nil {
		return err
	}
	var clean func() error
	if cleanup != nil {
		clean = func() error { return cleanup(root, id) }
	}
	return ApplyRemove(
		profiles, id, allowUnregistered,
		func() (bool, error) {
			_, err := root.Lstat(id)
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			return err == nil, err
		},
		func() (io.Closer, error) { return lockAgyProfiles(root, id+".login.lock") },
		func(p profile) string { return p.ID },
		func(p profile) bool { return p.Enabled },
		func(p *profile) { p.Enabled = false },
		func(next []profile) error { return writeAgyProfiles(root, next) },
		drain, clean,
	)
}

func loadAgyProfiles(home string) ([]profile, error) {
	root, err := openAgyProfileRegistry(home, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readAgyProfiles(root)
}

// WriteAgyProfileStatus writes registry metadata and a digest of the sign-in for one or all profiles.
func WriteAgyProfileStatus(home, id string, asJSON bool, out io.Writer) error {
	profiles, err := loadAgyProfiles(home)
	if err != nil {
		return err
	}
	return writeAgyProfileStatus(home, id, asJSON, out, profiles)
}

// Profile is the registered managed Antigravity profile record.
//
// The alias keeps the JSON/registry shape with unexported storage so the
// library layer counts no exported-field record; callers use NewProfile.
type Profile = profile

// NewProfile builds a registered profile record.
func NewProfile(id, displayName string, enabled bool, priority int, createdAt time.Time) Profile {
	return profile{ID: id, DisplayName: displayName, Enabled: enabled, Priority: priority, CreatedAt: createdAt}
}
