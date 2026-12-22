package github

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

const inboxFile = "inbox.json"
const inboxFileVersion = 1

type inboxSnapshot struct {
	Version int                              `json:"version"`
	Scope   string                           `json:"scope"`
	Seen    map[string]string                `json:"seen"`
	Things  map[string]*connector.InboxThing `json:"things"`
	CI      map[string]inboxCICheck          `json:"ci,omitempty"`
}

type inboxCICheck struct {
	PR      int       `json:"pr"`
	Checked time.Time `json:"checked"`
}

// WithDataDir enables persistence for the inbox and message cursors. Set it before starting the connector.
func (c *Connector) WithDataDir(dir string) *Connector {
	c.dataDir = dir
	return c
}

// inboxScope binds the snapshot to the verified account and effective inbox policy.
func (c *Connector) inboxScope() (account, scope string) {
	c.mu.Lock()
	login, id, opts, filter := c.status.Account, c.accountID, c.opts, c.filter
	c.mu.Unlock()
	account = c.accountScope(login, id)
	if account == "" {
		return "", ""
	}
	raw, _ := json.Marshal(struct {
		Account string
		Options InboxOptions
		Filter  InboxFilter
	}{account, opts.withDefaults(), filter})
	sum := sha256.Sum256(raw)
	return account, hex.EncodeToString(sum[:])
}

func (c *Connector) accountScope(login string, id int64) string {
	if login == "" {
		return ""
	}
	if id > 0 {
		return c.cfg.host() + "/id:" + strconv.FormatInt(id, 10)
	}
	return c.cfg.host() + "/" + strings.ToLower(login)
}

// restoreInboxLocked runs after the account has been verified. An empty inbox
// can retry the restore when the hub replays its inbox settings at startup.
// The inbox mutex must be held.
func (c *Connector) restoreInboxLocked() bool {
	if c.dataDir == "" {
		return true
	}
	account, scope := c.inboxScope()
	if account == "" {
		return false
	}
	st := &c.inbox
	if st.loadedFor == account {
		if st.loadedScope == scope || len(st.things) != 0 || st.dirty {
			return true
		}
	} else if st.loadedFor != "" {
		st.clear()
		st.optionsGen++
	}
	st.loadedFor, st.loadedScope = account, scope
	raw, readErr := os.ReadFile(filepath.Join(c.dataDir, inboxFile))
	if readErr != nil {
		return true
	}
	var saved inboxSnapshot
	if err := json.Unmarshal(raw, &saved); err != nil || saved.Version != inboxFileVersion ||
		saved.Scope != scope || saved.Seen == nil || saved.Things == nil {
		return true
	}
	ci := make(map[string]*ciMeta, len(saved.CI))
	for thread, thing := range saved.Things {
		if thing == nil || thing.Thread != thread {
			return true
		}
		if thing.Kind == "ci_failed" && thing.Done == "" {
			check, found := saved.CI[thread]
			repo, branch, valid := splitCIThread(thread)
			if !found || !valid {
				return true
			}
			ci[thread] = &ciMeta{repo: repo, branch: branch, pr: check.PR, checked: check.Checked}
		}
	}
	st.seen, st.things, st.ci = saved.Seen, saved.Things, ci
	st.pruneInboxThings(c.now(), nil, false)
	st.restored = len(st.things) != 0
	return true
}

// saveInboxLocked writes one snapshot of the changed inbox at the end of a poll.
// Keep it dirty on failure so a later poll can retry the best-effort save.
func (c *Connector) saveInboxLocked() {
	st := &c.inbox
	if c.dataDir == "" || !st.dirty {
		return
	}
	account, scope := c.inboxScope()
	if account == "" || account != st.loadedFor {
		return
	}
	saved := inboxSnapshot{
		Version: inboxFileVersion, Scope: scope, Seen: st.seen, Things: st.things,
		CI: make(map[string]inboxCICheck),
	}
	for thread, m := range st.ci {
		if t := st.things[thread]; t != nil && t.Done == "" {
			saved.CI[thread] = inboxCICheck{PR: m.pr, Checked: m.checked}
		}
	}
	if writeDataJSON(filepath.Join(c.dataDir, inboxFile), saved) == nil {
		st.loadedScope = scope
		st.dirty = false
	}
}

func (st *inboxState) clear() {
	st.things, st.seen, st.ci, st.repos = nil, nil, nil, nil
	st.lastModified, st.loadedFor, st.loadedScope = "", "", ""
	st.lastPoll, st.fullAt = time.Time{}, time.Time{}
	st.restored, st.dirty = false, false
}

// writeDataJSON replaces a state file atomically using a private temporary file beside it.
func writeDataJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
