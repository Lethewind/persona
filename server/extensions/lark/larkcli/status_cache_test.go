package larkcli

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"
)

func TestStatusInvalidationFencesPendingLoad(t *testing.T) {
	cache := NewStatusCache[string, string](time.Now)
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	ctx := t.Context()
	go func() {
		_, err := ReadAuth(ctx, cache, "example", false, func(context.Context) ([]byte, error) {
			close(started)
			<-release
			return []byte(`"old"`), nil
		})
		done <- err
	}()
	<-started
	Invalidate(cache)
	read := func(profile, value string) {
		t.Helper()
		got, err := ReadAuth(ctx, cache, profile, false, func(context.Context) ([]byte, error) {
			return []byte(fmt.Sprintf("%q", value)), nil
		})
		if err != nil || string(got) != fmt.Sprintf("%q", profile) {
			t.Fatalf("profile %q got %s, %v", profile, got, err)
		}
	}
	read("example", "example")
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	read("example", "unexpected reload")
	read("other", "other")
}

func TestChatCacheIsolationAndEviction(t *testing.T) {
	now := time.Now()
	cache := NewStatusCache[string, string](func() time.Time { return now })
	read := func(profile, actor string, id string, value string) {
		t.Helper()
		key := ChatKey{profile, actor, id}
		want := profile + "/" + actor + "/" + id
		if value == "" {
			value = want
		}
		chat, err := ReadChat(t.Context(), cache, key, func() (string, error) { return value, nil }, func(error) bool { return false })
		if err != nil || chat != want {
			t.Fatalf("chat %q got %q, %v", want, chat, err)
		}
		members, err := ReadMembers(t.Context(), cache, key, func(context.Context) (string, error) { return value, nil })
		if err != nil || members != want {
			t.Fatalf("members %q got %q, %v", want, members, err)
		}
		now = now.Add(time.Millisecond)
	}
	read("a", "bot", "old", "")
	read("b", "bot", "old", "")
	read("a", "user", "old", "")
	read("a", "bot", "old", "unexpected reload")
	for i := range chatLimit {
		read("a", "bot", fmt.Sprint(i), "")
	}
	if len(cache.chats) != chatLimit || len(cache.members) != chatLimit {
		t.Fatalf("bounded caches: %d, %d", len(cache.chats), len(cache.members))
	}
	old := ChatKey{"a", "bot", "old"}
	if cache.chats[old].value != "" || cache.members[old].value != "" {
		t.Fatal("oldest entries retained")
	}
	Invalidate(cache)
	if len(cache.chats)+len(cache.members) != 0 {
		t.Fatal("roster survived invalidation")
	}
}

func TestVersionRetriesAfterFailureTTL(t *testing.T) {
	now := time.Now()
	cache := NewStatusCache[string, string](func() time.Time { return now })
	binary := func(context.Context) (string, error) { return os.Executable() }
	attempts := 0
	load := func(context.Context) ([]byte, error) {
		attempts++
		if attempts == 1 {
			return nil, context.DeadlineExceeded
		}
		return []byte("lark-cli version 1.2.3"), nil
	}
	for range 2 {
		if _, err := ReadVersion(t.Context(), cache, binary, load); err != context.DeadlineExceeded {
			t.Fatalf("cached failure = %v, want deadline exceeded", err)
		}
	}
	now = now.Add(failureTTL)
	for range 2 {
		if version, err := ReadVersion(t.Context(), cache, binary, load); err != nil || version != "1.2.3" {
			t.Fatalf("version after retry = %q, %v", version, err)
		}
	}
	if attempts != 2 {
		t.Fatalf("version probes = %d, want one failure and one success", attempts)
	}
}

func TestReadChatNegativeTTLExpiresAtFailureTTLWhilePositiveUsesChatTTL(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	cache := NewStatusCache[string, string](func() time.Time { return now })
	ctx := t.Context()

	negKey := ChatKey{"example", "bot", "oc_test_neg_ttl"}
	posKey := ChatKey{"example", "bot", "oc_test_pos_ttl"}
	notInChatErr := fmt.Errorf("bot_not_in_chat")

	negCalls, posCalls := 0, 0
	readNeg := func(ret string, err error) (string, error) {
		return ReadChat(ctx, cache, negKey, func() (string, error) {
			negCalls++
			return ret, err
		}, func(e error) bool { return e == notInChatErr })
	}
	readPos := func(ret string) (string, error) {
		return ReadChat(ctx, cache, posKey, func() (string, error) {
			posCalls++
			return ret, nil
		}, func(error) bool { return false })
	}

	if _, err := readNeg("", notInChatErr); err != notInChatErr {
		t.Fatalf("initial negative ReadChat err = %v", err)
	}
	if got, err := readPos("ok-1"); err != nil || got != "ok-1" {
		t.Fatalf("initial positive ReadChat = (%q, %v)", got, err)
	}

	// At failureTTL - 1s, both negative and positive entries remain cached.
	now = now.Add(failureTTL - time.Second)
	if _, err := readNeg("joined", nil); err != notInChatErr {
		t.Fatalf("negative ReadChat before failureTTL = %v, want cached err", err)
	}
	if got, err := readPos("ok-2"); err != nil || got != "ok-1" {
		t.Fatalf("positive ReadChat before failureTTL = (%q, %v), want cached ok-1", got, err)
	}
	if negCalls != 1 || posCalls != 1 {
		t.Fatalf("calls before failureTTL = (neg=%d, pos=%d), want (1, 1)", negCalls, posCalls)
	}

	// At failureTTL (5s), negative entry expires and re-queries while positive stays cached.
	now = now.Add(time.Second)
	if got, err := readNeg("joined", nil); err != nil || got != "joined" {
		t.Fatalf("negative ReadChat at failureTTL = (%q, %v), want fresh joined", got, err)
	}
	if got, err := readPos("ok-2"); err != nil || got != "ok-1" {
		t.Fatalf("positive ReadChat at failureTTL = (%q, %v), want cached ok-1", got, err)
	}
	if negCalls != 2 || posCalls != 1 {
		t.Fatalf("calls at failureTTL = (neg=%d, pos=%d), want (2, 1)", negCalls, posCalls)
	}

	// Positive entry stays cached up to chatTTL - 1s and expires at chatTTL (45s).
	now = now.Add(chatTTL - failureTTL - time.Second)
	if got, err := readPos("ok-2"); err != nil || got != "ok-1" {
		t.Fatalf("positive ReadChat before chatTTL = (%q, %v), want cached ok-1", got, err)
	}
	if posCalls != 1 {
		t.Fatalf("positive calls before chatTTL = %d, want 1", posCalls)
	}
	now = now.Add(time.Second)
	if got, err := readPos("ok-2"); err != nil || got != "ok-2" {
		t.Fatalf("positive ReadChat at chatTTL = (%q, %v), want fresh ok-2", got, err)
	}
	if posCalls != 2 {
		t.Fatalf("positive calls at chatTTL = %d, want 2", posCalls)
	}
}

func TestInvalidateChatDropsOnlyTargetChatAndFencesInFlightLoad(t *testing.T) {
	now := time.Now()
	cache := NewStatusCache[string, string](func() time.Time { return now })
	ctx := t.Context()

	// Nil cache is a safe no-op.
	InvalidateChat[string, string](nil, "oc_test_target")

	// Seed version, auth, target chat across multiple profiles/identities, and unrelated + suffix-similar chats.
	versionCalls, authCalls := 0, 0
	binary := func(context.Context) (string, error) { return os.Executable() }
	readVersion := func() {
		t.Helper()
		v, err := ReadVersion(ctx, cache, binary, func(context.Context) ([]byte, error) {
			versionCalls++
			return []byte("lark-cli version 1.2.3"), nil
		})
		if err != nil || v != "1.2.3" {
			t.Fatalf("ReadVersion = (%q, %v)", v, err)
		}
	}
	readAuth := func() {
		t.Helper()
		_, err := ReadAuth(ctx, cache, "example", false, func(context.Context) ([]byte, error) {
			authCalls++
			return []byte(`"ok"`), nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	readVersion()
	readAuth()

	targetBot := ChatKey{"example", "bot", "oc_test_target"}
	targetUser := ChatKey{"example", "user", "oc_test_target"}
	targetOtherProfile := ChatKey{"other_profile", "bot", "oc_test_target"}
	suffixChat := ChatKey{"example", "bot", "oc_test_target_extra"}
	otherBot := ChatKey{"example", "bot", "oc_test_other"}

	for _, tc := range []struct {
		key ChatKey
		val string
	}{
		{targetBot, "before"},
		{targetUser, "user-before"},
		{targetOtherProfile, "profile-b-before"},
		{suffixChat, "suffix-keep"},
		{otherBot, "other"},
	} {
		if got, err := ReadChat(ctx, cache, tc.key, func() (string, error) { return tc.val, nil }, func(error) bool { return false }); err != nil || got != tc.val {
			t.Fatalf("seed %+v = %q, %v", tc.key, got, err)
		}
	}
	if got, err := ReadMembers(ctx, cache, targetBot, func(context.Context) (string, error) { return "members-before", nil }); err != nil || got != "members-before" {
		t.Fatalf("seed targetBot members = %q, %v", got, err)
	}
	if got, err := ReadMembers(ctx, cache, targetOtherProfile, func(context.Context) (string, error) { return "members-b-before", nil }); err != nil || got != "members-b-before" {
		t.Fatalf("seed targetOtherProfile members = %q, %v", got, err)
	}
	if got, err := ReadMembers(ctx, cache, suffixChat, func(context.Context) (string, error) { return "members-suffix-keep", nil }); err != nil || got != "members-suffix-keep" {
		t.Fatalf("seed suffixChat members = %q, %v", got, err)
	}

	InvalidateChat(cache, "oc_test_target")

	// Version, auth, unrelated chat, and similar-suffix chat survive targeted invalidation.
	readVersion()
	readAuth()
	if versionCalls != 1 || authCalls != 1 {
		t.Fatalf("InvalidateChat evicted version/auth cache: version=%d auth=%d, want 1/1", versionCalls, authCalls)
	}
	if got, err := ReadChat(ctx, cache, otherBot, func() (string, error) { return "unexpected", nil }, func(error) bool { return false }); err != nil || got != "other" {
		t.Fatalf("InvalidateChat evicted unrelated chat: got %q, %v", got, err)
	}
	if got, err := ReadChat(ctx, cache, suffixChat, func() (string, error) { return "unexpected", nil }, func(error) bool { return false }); err != nil || got != "suffix-keep" {
		t.Fatalf("InvalidateChat evicted similar-suffix chat: got %q, %v", got, err)
	}
	if got, err := ReadMembers(ctx, cache, suffixChat, func(context.Context) (string, error) { return "unexpected", nil }); err != nil || got != "members-suffix-keep" {
		t.Fatalf("InvalidateChat evicted similar-suffix members: got %q, %v", got, err)
	}
	// Target chat & members re-load cleanly across all profiles and identities.
	if got, err := ReadChat(ctx, cache, targetBot, func() (string, error) { return "after", nil }, func(error) bool { return false }); err != nil || got != "after" {
		t.Fatalf("reloaded targetBot = %q, %v", got, err)
	}
	if got, err := ReadChat(ctx, cache, targetUser, func() (string, error) { return "user-after", nil }, func(error) bool { return false }); err != nil || got != "user-after" {
		t.Fatalf("reloaded targetUser = %q, %v", got, err)
	}
	if got, err := ReadChat(ctx, cache, targetOtherProfile, func() (string, error) { return "profile-b-after", nil }, func(error) bool { return false }); err != nil || got != "profile-b-after" {
		t.Fatalf("reloaded targetOtherProfile = %q, %v", got, err)
	}
	if got, err := ReadMembers(ctx, cache, targetBot, func(context.Context) (string, error) { return "members-after", nil }); err != nil || got != "members-after" {
		t.Fatalf("reloaded targetBot members = %q, %v", got, err)
	}
	if got, err := ReadMembers(ctx, cache, targetOtherProfile, func(context.Context) (string, error) { return "members-b-after", nil }); err != nil || got != "members-b-after" {
		t.Fatalf("reloaded targetOtherProfile members = %q, %v", got, err)
	}

	// An in-flight ReadChat started before InvalidateChat must not refill stale state.
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	fencedKey := ChatKey{"example", "bot", "oc_test_fenced"}
	staleErr := fmt.Errorf("stale negative")
	go func() {
		_, err := ReadChat(ctx, cache, fencedKey, func() (string, error) {
			close(started)
			<-release
			return "", staleErr
		}, func(err error) bool { return err == staleErr })
		done <- err
	}()
	<-started
	InvalidateChat(cache, "oc_test_fenced")
	close(release)
	if err := <-done; err != staleErr {
		t.Fatalf("in-flight ReadChat err = %v, want staleErr", err)
	}
	if got, err := ReadChat(ctx, cache, fencedKey, func() (string, error) { return "fresh-after-join", nil }, func(error) bool { return false }); err != nil || got != "fresh-after-join" {
		t.Fatalf("post-invalidation ReadChat = %q, %v, want fresh-after-join", got, err)
	}

	// An in-flight ReadMembers started before InvalidateChat must be fenced:
	// a post-invalidation ReadMembers runs a new singleflight immediately while
	// the old flight is still blocked, and the old result never overwrites cache.
	mStarted, mRelease := make(chan struct{}), make(chan struct{})
	mDone := make(chan string, 1)
	fencedMembersKey := ChatKey{"example", "bot", "oc_test_fenced_members"}
	go func() {
		got, err := ReadMembers(ctx, cache, fencedMembersKey, func(context.Context) (string, error) {
			close(mStarted)
			<-mRelease
			return "members-stale", nil
		})
		if err != nil {
			t.Errorf("in-flight ReadMembers err = %v", err)
		}
		mDone <- got
	}()
	<-mStarted
	InvalidateChat(cache, "oc_test_fenced_members")
	// Must complete without waiting for mRelease (distinct flight key via chatGen).
	if got, err := ReadMembers(ctx, cache, fencedMembersKey, func(context.Context) (string, error) {
		return "members-fresh", nil
	}); err != nil || got != "members-fresh" {
		close(mRelease)
		t.Fatalf("post-invalidation ReadMembers = (%q, %v), want members-fresh", got, err)
	}
	close(mRelease)
	if stale := <-mDone; stale != "members-stale" {
		t.Fatalf("old ReadMembers returned %q, want members-stale", stale)
	}
	// Cache must retain members-fresh and must not be overwritten by members-stale.
	if got, err := ReadMembers(ctx, cache, fencedMembersKey, func(context.Context) (string, error) {
		return "unexpected-reload", nil
	}); err != nil || got != "members-fresh" {
		t.Fatalf("ReadMembers after old flight finished = (%q, %v), want cached members-fresh", got, err)
	}

	// Empty chatID clears all chats and members while preserving version and auth.
	InvalidateChat(cache, "")
	readVersion()
	readAuth()
	if versionCalls != 1 || authCalls != 1 {
		t.Fatalf("InvalidateChat(\"\") evicted version/auth cache: version=%d auth=%d, want 1/1", versionCalls, authCalls)
	}
	if got, err := ReadChat(ctx, cache, otherBot, func() (string, error) { return "other-reloaded", nil }, func(error) bool { return false }); err != nil || got != "other-reloaded" {
		t.Fatalf("InvalidateChat(\"\") kept stale otherBot: got %q, %v", got, err)
	}
}
