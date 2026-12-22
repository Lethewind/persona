package assistant

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/errreport"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/update"
)

// HubDatabaseURL is the database_url of the hub on this machine (hub.json in the data directory,
// PERSONA_DATABASE_URL over it); "" when there is none. A manager never uses it (SameDatabase).
func HubDatabaseURL() string {
	url, _ := HubDatabaseURLAt(identity.HomeDir())
	return url
}

// HubDatabaseURLAt reads the Hub's database address without changing configuration.
func HubDatabaseURLAt(home string) (string, error) {
	cfg, err := readHubConfigAt(home)
	return cfg.DatabaseURL, err
}

// ErrHubDatabase: the database a manager was given is the hub's own.
var ErrHubDatabase = errors.New("this is the hub's own database: a manager keeps its state in a Postgres of its own")

// SameDatabase: a and b name the same database on the same server, as far as their URLs tell: host names compared
// without case, every loopback name (localhost, 127.0.0.0/8, ::1) as one, a missing port as 5432. A host= or port=
// option stands for the URL's own, as pgx reads it (host=/var/run/postgresql: a Unix socket's directory, compared
// as a cleaned path), and a port by its number.
func SameDatabase(a, b string) bool {
	server := func(raw string) string {
		u, err := neturl.Parse(raw)
		if err != nil {
			return raw
		}
		host, port := u.Hostname(), u.Port()
		if h := u.Query().Get("host"); h != "" {
			host = h
		}
		if p := u.Query().Get("port"); p != "" {
			port = p
		}
		if strings.HasPrefix(host, "/") {
			host = filepath.Clean(host)
		} else {
			host = strings.ToLower(host)
		}
		if port == "" {
			port = "5432"
		} else if n, err := strconv.ParseUint(port, 10, 16); err == nil {
			port = strconv.FormatUint(n, 10)
		}
		if ip := net.ParseIP(host); host == "localhost" || (ip != nil && ip.IsLoopback()) {
			host = "loopback"
		}
		return host + ":" + port
	}
	return server(a) == server(b) && db.DatabaseName(a) == db.DatabaseName(b)
}

// RunManagerWith is `personad manager run`: the manager whose manager.json is in dir, until ctx ends. Its data
// directory is dir (PERSONA_HOME too, for what it starts); its database is manager.json's database_url (made when it
// is missing on that server), which the launcher checks before use. When the hub refuses its
// token (removed in the app, or installed again elsewhere) it says so once and returns bus.ErrRevoked, not trying
// again with it.
func RunManagerWith(ctx context.Context, build update.Build, dir string, h MainHooks) error {
	logger := log.New(errreport.Stderr, "manager: ", log.LstdFlags) // its lines observed too (internal/telemetry)
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	c, err := managerconf.ReadManagerConfig(dir)
	if err != nil {
		return err
	}
	if h.PrepareDatabase == nil {
		return errors.New("standalone Manager startup requires database admission")
	}
	if err := h.PrepareDatabase(ctx, dir, c); err != nil {
		return err
	}
	// Its sections of the configuration are in its manager.json, beside who it is; a hub.json of its directory (an
	// older build read the sections there) moves in once. One that does not read stops it before it opens its
	// database (its service starts it again, and it says why again).
	file := filepath.Join(dir, managerconf.File)
	ext, err := moveConfig(dir, file, nil, logger.Printf)
	if err != nil {
		return err
	}
	url := c.DatabaseURL
	if url == "" {
		return errors.New("no database: run personad manager install, which makes its own Postgres in Docker, or give --database-url")
	}
	if created, err := db.EnsureDatabase(ctx, url); err != nil {
		return fmt.Errorf("database %s: %w", db.DatabaseName(url), err)
	} else if created {
		logger.Printf("[%s] made its database %s", c.ID, db.DatabaseName(url))
	}
	hostDataDir := h.HostDataDir
	if hostDataDir == "" {
		hostDataDir = identity.HomeDir()
	}
	// What it starts (extensions, tools) finds its data directory, not the hub's.
	_ = identity.Setenv("PERSONA_HOME", dir)
	deploy := identity.Getenv("PERSONA_ASSISTANT_DEPLOY")
	if deploy == "" {
		deploy = "external"
		if _, err := os.Stat("/.dockerenv"); err == nil {
			deploy = "docker"
		}
	}
	return run(ctx, build, runOptions{ID: c.ID, Hub: c.Hub, Token: c.Token, Fingerprint: c.Fingerprint, FingerprintNext: c.FingerprintNext, Deploy: deploy,
		Dir: dir, HostDataDir: hostDataDir, ConfigFile: file, ExtConfig: ext, DatabaseURL: url, StopWhenRevoked: true,
		Logf: logger.Printf, Ready: h.Ready, PendingRestart: h.PendingRestart, HubVersion: h.HubVersion,
		PreferManagerPackage: h.PreferManagerPackage, Handover: h.Handover, BeforeDatabaseClose: h.BeforeDatabaseClose})
}

// pinnedHTTPClient dials the hub only when its TLS key matches fp (or any extra pin).
func pinnedHTTPClient(fp string, extra ...string) *http.Client { return link.Pinned(fp, extra...) }
