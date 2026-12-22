package larkcli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	versionTTL = 30 * time.Minute
	authTTL    = 30 * time.Second
	failureTTL = 5 * time.Second
	chatTTL    = 45 * time.Second
	membersTTL = 10 * time.Second
	chatLimit  = 128
)

// StatusCache belongs to one runner. C and M are the host's decoded chat and
// member types. Cached values are immutable; callers copy slices before use.
type StatusCache[C, M any] struct {
	clock      func() time.Time
	mu         sync.Mutex
	flights    singleflight.Group
	version    entry[string]
	executable executableIdentity
	generation uint64
	chatGen    uint64
	profile    string
	auth       entry[[]byte]
	chats      map[ChatKey]entry[C]
	members    map[ChatKey]entry[M]
}

func NewStatusCache[C, M any](now func() time.Time) *StatusCache[C, M] {
	if now == nil {
		now = time.Now
	}
	return &StatusCache[C, M]{clock: now}
}

type entry[T any] struct {
	value T
	err   error
	at    time.Time
}

func (e entry[T]) fresh(now time.Time, ttl time.Duration) bool {
	return !e.at.IsZero() && !now.Before(e.at) && now.Sub(e.at) < ttl
}

// A canceled waiter leaves other readers' time-bounded probes running.
func shared[T any](ctx context.Context, g *singleflight.Group, key string, load func(context.Context) (T, error)) (T, error) {
	ch := g.DoChan(key, func() (any, error) { return load(context.WithoutCancel(ctx)) })
	var zero T
	select {
	case result := <-ch:
		if result.Err != nil {
			return zero, result.Err
		}
		return result.Val.(T), nil
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

type executableIdentity struct {
	path, target  string
	size, modNano int64
}

// ReadVersion follows changes to the executable, including a symlink's target.
func ReadVersion[C, M any](ctx context.Context, s *StatusCache[C, M], binary func(context.Context) (string, error), load func(context.Context) ([]byte, error)) (string, error) {
	return shared(ctx, &s.flights, "version", func(ctx context.Context) (string, error) {
		now := s.clock()
		s.mu.Lock()
		last, id := s.version, s.executable
		s.mu.Unlock()
		if last.err != nil && last.fresh(now, failureTTL) {
			return "", last.err
		}
		bin, err := binary(ctx)
		var current executableIdentity
		if err == nil {
			if info, statErr := os.Stat(bin); statErr == nil {
				target, _ := filepath.EvalSymlinks(bin)
				current = executableIdentity{bin, target, info.Size(), info.ModTime().UnixNano()}
				if last.err == nil && last.value != "" && current == id && last.fresh(now, versionTTL) {
					return last.value, nil
				}
			}
		}
		var version string
		if err == nil {
			var raw []byte
			raw, err = load(ctx)
			if err == nil {
				version = parseVersion(string(raw))
				if version == "" {
					err = errors.New("invalid version output")
				}
			}
		}
		if err != nil || current.path != "" {
			s.mu.Lock()
			s.executable = current
			s.version = entry[string]{version, err, s.clock()}
			s.mu.Unlock()
		}
		return version, err
	})
}

// ReadAuth shares status reads only within one profile and generation. A live
// probe bypasses both the cache and the flight, retaining caller cancellation.
func ReadAuth[C, M any](ctx context.Context, s *StatusCache[C, M], profile string, live bool, load func(context.Context) ([]byte, error)) ([]byte, error) {
	s.mu.Lock()
	gen := s.generation
	s.mu.Unlock()
	probe := func(ctx context.Context) ([]byte, error) {
		if !live {
			s.mu.Lock()
			cached, match := s.auth, s.generation == gen && s.profile == profile
			s.mu.Unlock()
			ttl := authTTL
			if cached.err != nil {
				ttl = failureTTL
			}
			if match && cached.fresh(s.clock(), ttl) {
				return cached.value, cached.err
			}
		}
		raw, err := load(ctx)
		if err == nil && !json.Valid(raw) {
			raw, err = nil, errors.New("invalid auth status JSON")
		}
		s.mu.Lock()
		if s.generation == gen && ctx.Err() == nil {
			s.profile = profile
			s.auth = entry[[]byte]{raw, err, s.clock()}
		}
		s.mu.Unlock()
		return raw, err
	}
	if live {
		return probe(ctx)
	}
	return shared(ctx, &s.flights, "auth\x00"+profile+"\x00"+strconv.FormatUint(gen, 10), probe)
}

// Invalidate drops every identity-dependent entry. In-flight reads from the
// old generation can finish but cannot refill any of these caches.
func Invalidate[C, M any](s *StatusCache[C, M]) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.generation++
	s.chatGen++
	s.auth = entry[[]byte]{}
	s.chats = nil
	s.members = nil
}

// InvalidateChat drops cached chat metadata and member rosters for chatID
// across all profiles and identities (or all chats when chatID is empty)
// without disturbing cached auth or version status. In-flight chat/member loads
// started before invalidation cannot refill the cache.
func InvalidateChat[C, M any](s *StatusCache[C, M], chatID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chatGen++
	if chatID == "" {
		s.chats = nil
		s.members = nil
		return
	}
	for k := range s.chats {
		if k.chatID == chatID {
			delete(s.chats, k)
		}
	}
	for k := range s.members {
		if k.chatID == chatID {
			delete(s.members, k)
		}
	}
}

// ChatKey binds the resolved profile and actor to a validated chat ID.
type ChatKey struct{ profile, identity, chatID string }

func NewChatKey(profile, identity, chatID string) ChatKey {
	return ChatKey{profile, identity, chatID}
}

func store[T any](entries *map[ChatKey]entry[T], key ChatKey, value entry[T]) {
	if *entries == nil {
		*entries = make(map[ChatKey]entry[T])
	}
	if _, exists := (*entries)[key]; !exists && len(*entries) >= chatLimit {
		var oldest ChatKey
		var at time.Time
		for k, e := range *entries {
			if at.IsZero() || e.at.Before(at) {
				oldest, at = k, e.at
			}
		}
		delete(*entries, oldest)
	}
	(*entries)[key] = value
}

// ReadChat retains successful metadata for chatTTL and definitive negative
// results (bot absence) for failureTTL so manual bot invites take effect quickly.
func ReadChat[C, M any](ctx context.Context, s *StatusCache[C, M], key ChatKey, load func() (C, error), definitive func(error) bool) (C, error) {
	s.mu.Lock()
	cached, gen, cgen := s.chats[key], s.generation, s.chatGen
	s.mu.Unlock()
	ttl := chatTTL
	if cached.err != nil {
		ttl = failureTTL
	}
	if cached.fresh(s.clock(), ttl) {
		return cached.value, cached.err
	}
	value, err := load()
	if ctx.Err() == nil && (err == nil || definitive(err)) {
		s.mu.Lock()
		if gen == s.generation && cgen == s.chatGen {
			store(&s.chats, key, entry[C]{value, err, s.clock()})
		}
		s.mu.Unlock()
	}
	return value, err
}

// ReadMembers shares a roster read within its exact profile, actor and chat.
// Errors are never cached.
func ReadMembers[C, M any](ctx context.Context, s *StatusCache[C, M], key ChatKey, load func(context.Context) (M, error)) (M, error) {
	s.mu.Lock()
	gen, cgen := s.generation, s.chatGen
	s.mu.Unlock()
	flight := "members\x00" + key.profile + "\x00" + key.identity + "\x00" + key.chatID + "\x00" + strconv.FormatUint(gen, 10) + "\x00" + strconv.FormatUint(cgen, 10)
	return shared(ctx, &s.flights, flight, func(ctx context.Context) (M, error) {
		s.mu.Lock()
		cached, match := s.members[key], gen == s.generation && cgen == s.chatGen
		s.mu.Unlock()
		if match && cached.fresh(s.clock(), membersTTL) {
			return cached.value, nil
		}
		value, err := load(ctx)
		if err == nil {
			s.mu.Lock()
			if gen == s.generation && cgen == s.chatGen {
				store(&s.members, key, entry[M]{value: value, at: s.clock()})
			}
			s.mu.Unlock()
		}
		return value, err
	})
}
