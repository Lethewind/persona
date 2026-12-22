// Windows-only local experiment. One store is bound to one existing Desktop chat.
package focusbox

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/nwverse/persona/server/internal/agentexec/codex/focusbox/outboxwire"
	"golang.org/x/sys/windows"
)

const (
	Held      = outboxwire.Held
	Unknown   = outboxwire.Unknown
	Queued    = outboxwire.Queued
	Consumed  = outboxwire.Consumed
	Cancelled = outboxwire.Cancelled
)

type MessageID = outboxwire.MessageID
type Target = outboxwire.Target
type Message = outboxwire.Message
type Box outboxwire.Snapshot

const rowLimit = 256
const retiredLimit = 65536

func retiredKey(id string) string      { return fmt.Sprintf("%x", sha256.Sum256([]byte(id))) }
func (b Box) RetiredID(id string) bool { return b.Retired[retiredKey(id)] }

// Never forget an attempted ID. Only terminal rows are eligible, and the
// retired key and new hold are written in the same sealed snapshot.
func (b Box) reclaim() int {
	if len(b.Retired) >= retiredLimit {
		return -1
	}
	for i, m := range b.Rows {
		if m.State == Consumed || m.State == Cancelled {
			return i
		}
	}
	return -1
}
func (b Box) Full() bool { return len(b.Rows) >= rowLimit && b.reclaim() < 0 }

type Store struct{ dir string }

func Open(dir string) Store { return Store{dir: dir} }

var ErrConflict = errors.New("message identity conflict")
var ErrBlocked = errors.New("earlier unresolved message or invalid transition")

// Bind the sealed snapshot to its absolute file path and the Windows user.
func seal(path string, b []byte, protect bool) ([]byte, error) {
	if len(b) == 0 {
		return nil, errors.New("empty snapshot")
	}
	salt := []byte(strings.ToLower(path))
	entropy := windows.DataBlob{Size: uint32(len(salt)), Data: &salt[0]}
	in := windows.DataBlob{Size: uint32(len(b)), Data: &b[0]}
	var out windows.DataBlob
	var err error
	if protect {
		err = windows.CryptProtectData(&in, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, &entropy, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, err
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	return append([]byte(nil), unsafe.Slice(out.Data, out.Size)...), nil
}
func write(path string, b *Box) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	enc, err := seal(path, raw, true)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".focus-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(enc); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	from, err := windows.UTF16PtrFromString(f.Name())
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

// A process death releases the file lock. Never create an empty replacement on read errors.
func (s Store) with(init *Target, fn func(*Box, func() error) error) error {
	if !filepath.IsAbs(s.dir) {
		return errors.New("absolute store directory required")
	}
	dir := filepath.Clean(s.dir)
	if init != nil {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
	}
	lock, err := os.OpenFile(filepath.Join(dir, "outbox.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	h := windows.Handle(lock.Fd())
	var ol windows.Overlapped
	if err = windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &ol); err != nil {
		return fmt.Errorf("outbox busy: %w", err)
	}
	defer windows.UnlockFileEx(h, 0, 1, 0, &ol)
	path := filepath.Join(dir, "outbox.dpapi")
	data, err := os.ReadFile(path)
	if init != nil {
		if err == nil {
			return os.ErrExist
		}
		if !os.IsNotExist(err) {
			return err
		}
		if init.Session == "" || init.Thread == "" || !filepath.IsAbs(init.Home) {
			return ErrConflict
		}
		return write(path, &Box{Version: 1, Target: *init})
	}
	if err != nil {
		return err
	}
	raw, err := seal(path, data, false)
	if err != nil {
		return err
	}
	var b Box
	if err = json.Unmarshal(raw, &b); err != nil || (b.Version != 1 && b.Version != 2) || (b.Version == 2 && len(b.Retired) == 0) {
		return errors.New("invalid outbox")
	}
	return fn(&b, func() error { b.Revision++; return write(path, &b) })
}
func (s Store) Init(t Target) error { return s.with(&t, nil) }
func (s Store) Read() (b Box, err error) {
	err = s.with(nil, func(snapshot *Box, _ func() error) error { b = *snapshot; return nil })
	return
}
func (s Store) Hold(t Target, id, text string) (state string, err error) {
	return s.hold(t, id, text, nil)
}
func (s Store) hold(t Target, id, text string, expected *Box) (state string, err error) {
	if strings.TrimSpace(id) == "" || len(id) > 256 || strings.TrimSpace(text) == "" || len(text) > 65536 {
		return "", ErrConflict
	}
	err = s.with(nil, func(b *Box, save func() error) error {
		if expected != nil && expected.Revision != b.Revision {
			return ErrBlocked
		}
		if b.Target != t || b.RetiredID(id) {
			return ErrConflict
		}
		for _, m := range b.Rows {
			if string(m.ID) == id {
				if m.Digest != sha256.Sum256([]byte(text)) {
					return ErrConflict
				}
				state = string(m.State)
				return nil
			}
		}
		if b.Disabled {
			return ErrBlocked
		}
		if len(b.Rows) >= rowLimit {
			i := b.reclaim()
			if i < 0 {
				return ErrBlocked
			}
			if b.Retired == nil {
				b.Retired = make(map[string]bool)
			}
			// Older readers must refuse to rewrite snapshots with retired IDs.
			b.Version = 2
			b.Retired[retiredKey(string(b.Rows[i].ID))] = true
			b.Rows = append(b.Rows[:i], b.Rows[i+1:]...)
		}
		b.Rows = append(b.Rows, Message{ID: MessageID(id), Text: text, State: Held, Digest: sha256.Sum256([]byte(text))})
		if e := save(); e != nil {
			return e
		}
		state = Held
		return nil
	})
	return
}

// Probe must be read-only. It can return Consumed only for a unique native
// user record on this thread. A missing queue row never permits replay.
type Transport interface {
	Probe(Target, Message) (string, error)
	Add(Target, Message) error
}

func (s Store) Act(id, action string, tx Transport) (state string, err error) {
	return s.act(id, action, tx, nil)
}
func (s Store) act(id, action string, tx Transport, expected *Box) (state string, err error) {
	err = s.with(nil, func(b *Box, save func() error) error {
		if expected != nil && (expected.Target != b.Target || expected.Revision != b.Revision) {
			return ErrBlocked
		}
		blocked := false
		for i := range b.Rows {
			m := &b.Rows[i]
			if string(m.ID) != id {
				if m.State != Cancelled && m.State != Consumed {
					blocked = true
				}
				continue
			}
			state = string(m.State)
			set := func(next outboxwire.State) error {
				m.State = next
				if next == Consumed || next == Cancelled {
					m.Text = ""
				}
				if e := save(); e != nil {
					return e
				}
				state = string(next)
				return nil
			}
			if action == "cancel" && state == Held {
				return set(Cancelled)
			}
			if tx == nil {
				return ErrBlocked
			}
			switch action {
			case "release-once":
				if blocked || state != Held {
					return ErrBlocked
				}
			case "check":
				if state != Unknown && state != Queued {
					return ErrBlocked
				}
			default:
				return ErrBlocked
			}
			found, e := tx.Probe(b.Target, *m)
			if e != nil {
				return e
			}
			if found == Consumed || found == Queued {
				return set(outboxwire.State(found))
			}
			if found != "" {
				return ErrConflict
			}
			if action == "check" {
				return set(Unknown)
			}
			// Durable uncertainty BEFORE the write. On crash even pre-write uncertainty
			// needs inspection. No restart, CLI or follower fallback is allowed.
			if e = set(Unknown); e != nil {
				return e
			}
			if e = tx.Add(b.Target, *m); e != nil {
				return e
			}
			return set(Queued)
		}
		return os.ErrNotExist
	})
	return
}
