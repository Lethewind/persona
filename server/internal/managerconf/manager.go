package managerconf

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// A manager made in the app (docs/assistant/managers.md, "A second manager") is the same program as the assistant the hub starts, with
// a directory of its own: manager.json there says who it is and where the hub is, and everything it keeps on disk (the
// knowledge base, secret.key, its extensions) is under it, never under the hub's. Its state is in a Postgres of its own,
// never the hub's: the container `personad manager install` makes for it (internal/manager), or the one the user gave.

// ManagerFile is a manager's configuration, in its directory (0600: it holds the manager's bus token).
const ManagerFile = "manager.json"

// ManagerConfig is manager.json.
type ManagerConfig struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Hub is the hub's base URL as this manager reaches it (http(s)://host:port), HubID the hub it joined.
	Hub   string `json:"hub"`
	HubID string `json:"hub_id,omitempty"`
	Token string `json:"token"`
	// Fingerprint pins the hub's TLS key on an https Hub with the hub's own certificate (link.Pin); "" trusts the
	// system's CAs. FingerprintNext holds the optional staged next pin during smooth TLS rotation.
	Fingerprint     string `json:"fingerprint,omitempty"`
	FingerprintNext string `json:"fingerprint_next,omitempty"`
	// DatabaseURL is its own database: its container's (DatabaseContainer), or the one --database-url gave (made
	// when missing). Empty until `personad manager install` (or run) made its container.
	DatabaseURL string `json:"database_url,omitempty"`
	// DatabaseContainer is the Docker container its Postgres runs in when install made it (persona-mgr-<id>-pg); ""
	// for a database the user gave, which uninstall never touches.
	DatabaseContainer string `json:"database_container,omitempty"`
}

// managerID is the shape of a manager's id (the hub's busManagerID).
var managerID = lazyre.New(`^[a-z][a-z0-9-]{0,31}$`)

func (c *ManagerConfig) check() error {
	switch {
	case !managerID.MatchString(c.ID):
		return fmt.Errorf("manager id %q: lower-case letters, digits and -", c.ID)
	case c.ID == assistantwire.AssistantID:
		return errors.New("the hub runs the manager " + c.ID + " itself (personad assistant)")
	case !strings.HasPrefix(c.Hub, "http://") && !strings.HasPrefix(c.Hub, "https://"):
		return fmt.Errorf("hub %q: want http(s)://host:port", c.Hub)
	case strings.TrimSpace(c.Token) == "":
		return errors.New("no token")
	}
	return nil
}

// DefaultManagerDir is where `personad manager join` puts manager id when not told: managers/<id> in this machine's
// data directory (~/.persona/managers/<id>).
func DefaultManagerDir(id string) string { return filepath.Join(identity.HomeDir(), "managers", id) }

// ReadManagerConfig reads manager.json in dir.
func ReadManagerConfig(dir string) (*ManagerConfig, error) {
	b, err := os.ReadFile(filepath.Join(dir, ManagerFile))
	if err != nil {
		return nil, err
	}
	var c ManagerConfig
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, ManagerFile), err)
	}
	c.Fingerprint = strings.TrimSpace(c.Fingerprint)
	c.FingerprintNext = strings.TrimSpace(c.FingerprintNext)
	if c.FingerprintNext == c.Fingerprint {
		c.FingerprintNext = ""
	}
	if err := c.check(); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, ManagerFile), err)
	}
	return &c, nil
}

// WriteManagerConfig writes manager.json in dir (made 0700 when missing), 0600, in one step: a manager running from
// it reads either the old one or the new one. Only who it is changes: its sections of the configuration and anything
// else in the file stay as they are.
func WriteManagerConfig(dir string, c ManagerConfig) error {
	return WriteManagerConfigTo(dir, c, os.Stderr)
}

// WriteManagerConfigTo is WriteManagerConfig, saying on warn where it kept a manager.json that did not read.
func WriteManagerConfigTo(dir string, c ManagerConfig, warn io.Writer) error {
	c.Fingerprint = strings.TrimSpace(c.Fingerprint)
	c.FingerprintNext = strings.TrimSpace(c.FingerprintNext)
	if c.FingerprintNext == c.Fingerprint {
		c.FingerprintNext = ""
	}
	if err := c.check(); err != nil {
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	who, err := ParseObject(b)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, ManagerFile)
	var aside string
	var why error
	// One that does not read (cut short, edited wrong) is kept beside it rather than refused: the install code that
	// gave this identity is spent already. Said, since its sections (the gate rules among them) are not in the new one.
	if b, err := os.ReadFile(path); err == nil {
		if _, err := ParseObject(b); err != nil || len(bytes.TrimSpace(b)) == 0 {
			if err == nil {
				err = errors.New("empty")
			}
			aside = path + ".unreadable-" + time.Now().UTC().Format("20060102T150405Z")
			if err := os.Rename(path, aside); err != nil {
				return err
			}
			why = err
		}
	}
	err = Edit(path, func(o *Object) error {
		for _, k := range managerIdentity {
			if v, ok := who.Get(k); ok {
				o.SetRaw(k, v)
			} else {
				o.Del(k)
			}
		}
		return nil
	})
	if aside != "" {
		if err != nil {
			return fmt.Errorf("%w (the one that did not read is kept as %s)", err, aside)
		}
		fmt.Fprintf(warn, "manager: %s did not read (%v): kept as %s, and a new one written with only who the "+
			"manager is; copy its sections (gate rules, connectors, extensions, bots) back into it\n", path, why, aside)
	}
	return err
}

// managerIdentity are ManagerConfig's keys in manager.json.
var managerIdentity = []string{"id", "name", "hub", "hub_id", "token", "fingerprint", "fingerprint_next", "database_url", "database_container"}
