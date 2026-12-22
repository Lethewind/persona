package attentionmode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Writers of the mode take their turns, and Loop's end of a mode looks again before it writes (#37745).

// hookedStore is a store a test can stop in: at the next read of the mode, once the value is read and before the
// read returns, and at every write of the mode, once it is stored and before the write returns.
type hookedStore struct {
	*platformtest.MemStore

	mu      sync.Mutex
	onRead  func()
	onWrite func(mode string)
}

// atNextRead runs fn in the next read of the mode, and in no read after it.
func (s *hookedStore) atNextRead(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onRead = fn
}

// atWrites runs fn, with the mode written, in every write of the mode from now on.
func (s *hookedStore) atWrites(fn func(mode string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onWrite = fn
}

func (s *hookedStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	found, err := s.MemStore.Setting(ctx, key, out)
	if key == attentionSettingsKey {
		s.mu.Lock()
		hook := s.onRead
		s.onRead = nil
		s.mu.Unlock()
		if hook != nil {
			hook()
		}
	}
	return found, err
}

func (s *hookedStore) PutSetting(ctx context.Context, key string, v any) error {
	err := s.MemStore.PutSetting(ctx, key, v)
	if a, ok := v.(assistantwire.Attention); ok && key == attentionSettingsKey && err == nil {
		s.mu.Lock()
		hook := s.onWrite
		s.mu.Unlock()
		if hook != nil {
			hook(a.Mode)
		}
	}
	return err
}

// storedMode is the mode in st, as its JSON says.
func storedMode(t *testing.T, st *platformtest.MemStore) assistantwire.Attention {
	t.Helper()
	raw, ok := st.Raw(attentionSettingsKey)
	var a assistantwire.Attention
	if !ok || json.Unmarshal(raw, &a) != nil {
		t.Fatalf("stored mode %s (found %v)", raw, ok)
	}
	return a
}

// cachedMode is the mode c's Clock has cached; it fails the test when there is none.
func cachedMode(t *testing.T, c *Component) assistantwire.Attention {
	t.Helper()
	c.clock.mu.Lock()
	defer c.clock.mu.Unlock()
	if c.clock.cached == nil {
		t.Fatal("no mode cached")
	}
	return *c.clock.cached
}

// A mode's time runs out as the user sets a new one: Loop's turn has read the old mode, the user's PUT is stored and
// answered, and only then the turn goes on. The new mode stays stored and cached and the turn returns its end; it
// used to write normal over it.
func TestAnEndKeepsAModeSetMeanwhile(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	st := &hookedStore{MemStore: &platformtest.MemStore{}}
	over := assistantwire.Attention{Mode: assistantwire.AttentionQuiet, SetBy: assistantwire.AttentionByUser,
		SetAt: now.Add(-31 * time.Minute), Until: now.Add(-time.Minute)}
	if err := st.MemStore.PutSetting(context.Background(), attentionSettingsKey, over); err != nil {
		t.Fatal(err)
	}
	c, h := newMode(t, st, func() time.Time { return now })

	read, goOn := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(goOn) })
	defer release()
	st.atNextRead(func() { close(read); <-goOn })
	due := make(chan time.Time, 1)
	go func() { due <- c.attentionDue(context.Background()) }()
	select {
	case <-read: // the turn holds the mode whose time is over
	case <-time.After(10 * time.Second):
		t.Fatal("the turn did not read the stored mode")
	}
	if code, out := call(t, h, http.MethodPut, "full", `{"mode":"fragment","minutes":30}`); code != http.StatusOK {
		t.Fatalf("PUT: %d %v", code, out)
	}
	release()

	want := assistantwire.Attention{Mode: assistantwire.AttentionFragment, SetBy: assistantwire.AttentionByUser, SetAt: now,
		Until: now.Add(30 * time.Minute)}
	select {
	case next := <-due:
		if !next.Equal(want.Until) {
			t.Errorf("the turn's next end %v, want the new mode's %v", next, want.Until)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the turn did not return")
	}
	if got := storedMode(t, st.MemStore); !sameAttention(got, want) {
		t.Errorf("stored %+v, want the user's %+v", got, want)
	}
	if got := cachedMode(t, c); !sameAttention(got, want) {
		t.Errorf("cached %+v, want the user's %+v", got, want)
	}
	if p := c.Profile(context.Background()); p == nil || !sameAttention(*p, want) {
		t.Errorf("profile %+v, want the user's mode", p)
	}
	h.mu.Lock()
	logs := strings.Join(h.logs, "\n")
	h.mu.Unlock()
	if h.publishCount() != 1 || logs != "" {
		t.Errorf("published %d times (want once, the PUT's), logged %q", h.publishCount(), logs)
	}
}

// Two writes at once: the first is stored and held before it is cached, and the second is started meanwhile. The
// cache ends on what the store ends on; unserialized, the second was stored and cached inside the first's gap and
// the first then cached over it.
func TestWritesAtOnceLeaveTheCacheOnWhatIsStored(t *testing.T) {
	st := &hookedStore{MemStore: &platformtest.MemStore{}}
	c, _ := newMode(t, st, nil)
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	first := assistantwire.Attention{Mode: assistantwire.AttentionQuiet, SetBy: assistantwire.AttentionByUser, Until: until}
	second := assistantwire.Attention{Mode: assistantwire.AttentionFragment, SetBy: assistantwire.AttentionByUser, Until: until}

	stored, goOn := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(goOn) })
	defer release()
	st.atWrites(func(mode string) {
		if mode == first.Mode {
			close(stored)
			<-goOn
		}
	})
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- c.putAttention(context.Background(), first) }()
	select {
	case <-stored: // the first write is in the store and not yet in the cache
	case <-time.After(10 * time.Second):
		t.Fatal("the first write did not reach the store")
	}
	go func() { secondDone <- c.putAttention(context.Background(), second) }()
	// Writers that do not take turns let the second one finish here, which is the order that used to leave the cache
	// on the first. Writers that do keep it waiting for the first, which no hook can see: it gets a moment, and what
	// is checked below is the same however long that moment is.
	var secondErr error
	secondReturned := false
	select {
	case secondErr = <-secondDone:
		secondReturned = true
	case <-time.After(100 * time.Millisecond):
	}
	release()
	for name, done := range map[string]chan error{"first": firstDone, "second": secondDone} {
		if name == "second" && secondReturned {
			continue
		}
		select {
		case err := <-done:
			secondErr = errors.Join(secondErr, err)
		case <-time.After(10 * time.Second):
			t.Fatalf("the %s write did not return", name)
		}
	}
	if secondErr != nil {
		t.Fatal(secondErr)
	}
	inStore, inCache := storedMode(t, st.MemStore), cachedMode(t, c)
	if !sameAttention(inStore, second) {
		t.Errorf("stored %+v, want the later write's %+v", inStore, second)
	}
	if !sameAttention(inCache, inStore) {
		t.Errorf("cached %+v, stored %+v: the cache is not on what is stored", inCache, inStore)
	}
}

// The end looks at the store, not at the cache: a mode stored past this Clock (the cache still holds the one whose
// time is over) is kept and cached, and its end returned.
func TestAnEndReadsTheStoreNotTheCache(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	st := &platformtest.MemStore{}
	c, h := newMode(t, st, func() time.Time { return now })
	if err := c.putAttention(context.Background(), assistantwire.Attention{Mode: assistantwire.AttentionQuiet,
		Until: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	want := assistantwire.Attention{Mode: assistantwire.AttentionImmersive, SetBy: assistantwire.AttentionByUser, SetAt: now,
		Until: now.Add(time.Hour)}
	if err := st.PutSetting(context.Background(), attentionSettingsKey, want); err != nil {
		t.Fatal(err)
	}
	if got := cachedMode(t, c); got.Mode != assistantwire.AttentionQuiet {
		t.Fatalf("cached %+v before the end, want the mode whose time is over", got)
	}
	if next := c.attentionDue(context.Background()); !next.Equal(want.Until) {
		t.Errorf("next end %v, want the stored mode's %v", next, want.Until)
	}
	if got := storedMode(t, st); !sameAttention(got, want) {
		t.Errorf("stored %+v, want %+v kept", got, want)
	}
	if got := cachedMode(t, c); !sameAttention(got, want) {
		t.Errorf("cached %+v, want %+v", got, want)
	}
	if h.publishCount() != 1 {
		t.Errorf("published %d times, want once (the first write's)", h.publishCount())
	}
}

// An end that cannot read the store writes nothing and says so in the log: a failed read is not a normal mode.
func TestAnEndThatCannotReadTheStoreWritesNothing(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	st := &platformtest.MemStore{}
	c, h := newMode(t, st, func() time.Time { return now })
	over := assistantwire.Attention{Mode: assistantwire.AttentionQuiet, Until: now.Add(-time.Minute)}
	if err := c.putAttention(context.Background(), over); err != nil {
		t.Fatal(err)
	}
	st.FailSettings(errors.New("down"))
	if next := c.attentionDue(context.Background()); !next.IsZero() {
		t.Errorf("next end %v", next)
	}
	h.mu.Lock()
	logs := strings.Join(h.logs, "\n")
	h.mu.Unlock()
	if logs != "assistant: attention: back to normal: down" {
		t.Errorf("logged %q", logs)
	}
	if got := storedMode(t, st); !sameAttention(got, over) || st.Puts() != 1 || h.publishCount() != 1 {
		t.Errorf("stored %+v after %d writes, published %d times: the failed end wrote", got, st.Puts(), h.publishCount())
	}
}
