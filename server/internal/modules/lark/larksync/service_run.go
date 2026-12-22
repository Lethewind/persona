package larksync

import (
	"context"
	"encoding/json"
	"errors"
	"hash/fnv"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	extauth "github.com/nwverse/persona/server/extensions/lark/larkauth"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/larksyncwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// A binding's runs. Each binding has a runtime of its own: its refresh lock (the platform rotates the refresh token,
// so two refreshes of one token would leave the second with an invalid grant), its running flag and its reader (whose
// rate limits are its own). Nothing a binding does touches another's: its failures, its backoff and its health are
// its own.

var unsafeKBID = lazyre.New(`[^\p{L}\p{N}._@+-]+`)

// safeID turns a source id into a directory-safe knowledge-base item ID (matching kb.SafeID).
func safeID(s string) string {
	s = unsafeKBID.ReplaceAllString(s, "_")
	s = strings.Trim(s, "._")
	if len(s) > 120 {
		s = strings.ToValidUTF8(s[:120], "")
	}
	return s
}

// bindingRuntime is one binding's in-memory state.
type bindingRuntime struct {
	refreshMu sync.Mutex
	// unsaved is a rotated token pair the settings could not take yet: the old refresh token no longer works, so it
	// is kept here and saved before anything else is asked of the binding.
	unsaved *larksyncwire.Token
	// refreshActive counts callers holding or waiting on refreshMu (protected by s.rtMu), so tryDropRuntime never
	// detaches a runtime while an accessToken refresh or adopt shares its refreshMu.
	refreshActive int
	running       atomic.Bool

	// runMu protects gen, revoked, cursorsPendingDelete and runCancel (innermost leaf lock; never held across I/O).
	runMu                sync.Mutex
	gen                  uint64
	revoked              bool
	cursorsPendingDelete bool
	runCancel            context.CancelFunc

	// commitMu serializes CommitLarkSyncRun against DeleteLarkSyncCursors for this key so a revoked run never
	// writes stale cursors after deletion and a delayed forget never wipes a re-authorized binding's cursors.
	commitMu sync.Mutex

	syncerMu sync.Mutex
	syncer   larksyncwire.Syncer
}

func (rt *bindingRuntime) beginRun(cancel context.CancelFunc) uint64 {
	rt.runMu.Lock()
	defer rt.runMu.Unlock()
	rt.runCancel = cancel
	return rt.gen
}

func (rt *bindingRuntime) endRun(gen uint64) {
	rt.runMu.Lock()
	if rt.gen == gen {
		rt.runCancel = nil
	}
	rt.runMu.Unlock()
}

func (rt *bindingRuntime) isRevoked(gen uint64) bool {
	rt.runMu.Lock()
	defer rt.runMu.Unlock()
	return rt.gen != gen
}

func (rt *bindingRuntime) markRevoked() context.CancelFunc {
	rt.runMu.Lock()
	defer rt.runMu.Unlock()
	rt.gen++
	rt.revoked = true
	rt.cursorsPendingDelete = true
	cancel := rt.runCancel
	rt.runCancel = nil
	return cancel
}

func (rt *bindingRuntime) clearRevoked() {
	rt.runMu.Lock()
	rt.revoked = false
	rt.runMu.Unlock()
}

func (rt *bindingRuntime) hasPendingCursorDelete() bool {
	rt.runMu.Lock()
	defer rt.runMu.Unlock()
	return rt.cursorsPendingDelete
}

func (rt *bindingRuntime) clearPendingCursorDelete() {
	rt.runMu.Lock()
	rt.cursorsPendingDelete = false
	rt.runMu.Unlock()
}

// runtime is key's runtime, made on first use.
func (s *Service) runtime(key string) *bindingRuntime {
	s.rtMu.Lock()
	defer s.rtMu.Unlock()
	return s.runtimeLocked(key)
}

func (s *Service) runtimeLocked(key string) *bindingRuntime {
	if s.runtimes == nil {
		s.runtimes = map[string]*bindingRuntime{}
	}
	rt := s.runtimes[key]
	if rt == nil {
		rt = &bindingRuntime{}
		s.runtimes[key] = rt
	}
	return rt
}

// acquireRefreshRuntime pins key's runtime while a caller uses rt.refreshMu so deleting the binding cannot detach
// the runtime and split refreshMu across a concurrent re-authorization.
func (s *Service) acquireRefreshRuntime(key string) (*bindingRuntime, func()) {
	s.rtMu.Lock()
	rt := s.runtimeLocked(key)
	rt.refreshActive++
	s.rtMu.Unlock()
	return rt, func() {
		s.rtMu.Lock()
		rt.refreshActive--
		s.tryDropRuntimeLocked(key, rt)
		s.rtMu.Unlock()
	}
}

// claimRun acquires key's runtime and marks it running under s.rtMu so deletion cannot detach it before running is
// observed. Returns nil when a run is already under way on key.
func (s *Service) claimRun(key string) *bindingRuntime {
	s.rtMu.Lock()
	defer s.rtMu.Unlock()
	rt := s.runtimeLocked(key)
	if !rt.running.CompareAndSwap(false, true) {
		return nil
	}
	return rt
}

func (s *Service) releaseRun(key string, rt *bindingRuntime) {
	s.rtMu.Lock()
	rt.running.Store(false)
	s.tryDropRuntimeLocked(key, rt)
	s.rtMu.Unlock()
}

// tryDropRuntime removes rt from s.runtimes once it is revoked, has flushed its pending cursor deletion, and has no
// active run or token refresh referencing it.
func (s *Service) tryDropRuntime(key string, rt *bindingRuntime) {
	s.rtMu.Lock()
	s.tryDropRuntimeLocked(key, rt)
	s.rtMu.Unlock()
}

func (s *Service) tryDropRuntimeLocked(key string, rt *bindingRuntime) {
	if s.runtimes[key] != rt || rt.running.Load() || rt.refreshActive != 0 {
		return
	}
	rt.runMu.Lock()
	drop := rt.revoked && !rt.cursorsPendingDelete
	rt.runMu.Unlock()
	if drop {
		delete(s.runtimes, key)
	}
}

// markRevokedLocked marks each deleted binding's runtime revoked and returns any active run cancel functions for the
// caller to invoke after releasing s.mu.
func (s *Service) markRevokedLocked(keys ...string) []context.CancelFunc {
	var cancels []context.CancelFunc
	s.rtMu.Lock()
	for _, k := range keys {
		if cancel := s.runtimeLocked(k).markRevoked(); cancel != nil {
			cancels = append(cancels, cancel)
		}
	}
	s.rtMu.Unlock()
	return cancels
}

// flushPendingCursorDelete removes deleted cursors once under rt.commitMu. cursorsPendingDelete stays true until
// DeleteLarkSyncCursors completes so tryDropRuntime cannot detach rt while cursor deletion is in flight.
func (s *Service) flushPendingCursorDelete(ctx context.Context, key string, rt *bindingRuntime) {
	if !rt.hasPendingCursorDelete() {
		return
	}
	if store := s.host.SyncStore(); store != nil {
		if err := store.DeleteLarkSyncCursors(context.WithoutCancel(ctx), key); err != nil {
			s.host.Logf("lark sync: %s: drop cursors: %v", key, err)
		}
	}
	rt.clearPendingCursorDelete()
}

// readerOf is the runtime's reader, made on first use.
func (s *Service) readerOf(rt *bindingRuntime) larksyncwire.Syncer {
	rt.syncerMu.Lock()
	defer rt.syncerMu.Unlock()
	if rt.syncer == nil {
		rt.syncer = s.makeSyncer()
	}
	return rt.syncer
}

// errorKindOf is the error kind of err (ErrKindOther when it is not the module's).
func errorKindOf(err error) string {
	var e *larksyncwire.Error
	if errors.As(err, &e) && e != nil {
		return e.Kind
	}
	return larksyncwire.ErrKindOther
}

// tokenFunc is the token function a run of key is handed: every call gives the stored access token, refreshed
// first when it ends within refreshAt. The reader asks before every request, so a call never means the token
// was refused (that would refresh on every request); a refused token ends the run with ErrKindAuth, and the run
// refreshes once and reads again (runHeld). handed is the last token it gave (for that refresh).
func (s *Service) tokenFunc(key string) (token func(ctx context.Context) (string, error), handed func() string) {
	var mu sync.Mutex
	last := ""
	token = func(ctx context.Context) (string, error) {
		tok, err := s.accessToken(ctx, key, "")
		if err == nil {
			mu.Lock()
			last = tok
			mu.Unlock()
		}
		return tok, err
	}
	handed = func() string {
		mu.Lock()
		defer mu.Unlock()
		return last
	}
	return token, handed
}

// accessToken is key's access token, refreshed when it ends soon or is refused (the token a reader saw
// refused). Refreshing is single-flight per binding: a caller that waited for another's refresh reads the token it
// saved and does not refresh again. The rotated pair is saved, sealed, before it is handed out; an invalid grant marks
// the binding needs_reauth, and nothing tries again until the owner authorizes again.
func (s *Service) accessToken(ctx context.Context, key, refused string) (string, error) {
	rt, release := s.acquireRefreshRuntime(key)
	defer release()
	rt.refreshMu.Lock()
	defer rt.refreshMu.Unlock()
	if rt.unsaved != nil {
		if err := s.saveToken(ctx, key, *rt.unsaved); err != nil {
			if errors.Is(err, errNoBinding) {
				rt.unsaved = nil
			}
			return "", err
		}
		rt.unsaved = nil
	}
	st, err := s.load(ctx)
	if err != nil {
		return "", err
	}
	b := st.binding(key)
	if b == nil || !b.authorized() {
		return "", &larksyncwire.Error{Kind: larksyncwire.ErrKindInvalidGrant, Op: "token", Msg: "not authorized"}
	}
	if b.Health == larksyncwire.HealthNeedsReauth {
		return "", &larksyncwire.Error{Kind: larksyncwire.ErrKindInvalidGrant, Op: "token", Msg: "authorize again"}
	}
	access, err := s.open(b.AccessTokenEnc)
	if err != nil {
		return "", err
	}
	now := s.clock()
	// An end the platform never gave (zero) is not "ending soon": the token is refreshed only once it is refused.
	fresh := b.TokenExpiresAt.IsZero() || b.TokenExpiresAt.After(now.Add(refreshAt))
	if access != "" && access != refused && fresh {
		return access, nil
	}
	refresh, err := s.open(b.RefreshTokenEnc)
	if err != nil {
		return "", err
	}
	ua := s.getUserAuth()
	if ua == nil {
		return "", errUnavailable
	}
	app, err := s.app(ctx, &st, b.BotID)
	if err != nil {
		return "", err
	}
	tok, err := extauth.RefreshToken(ctx, func(rctx context.Context) (larksyncwire.Token, error) { return ua.Refresh(rctx, app, refresh) })
	if err != nil {
		if errorKindOf(err) == larksyncwire.ErrKindInvalidGrant {
			detail := errorDetail(err)
			s.host.Logf("lark sync: %s: the refresh token was refused (%s): authorize again", key, detail)
			_, _ = s.change(context.WithoutCancel(ctx), func(st *syncState) error {
				if b := st.binding(key); b != nil {
					b.Health, b.LastError, b.AuthFailedAt = larksyncwire.HealthNeedsReauth, detail, now
				}
				return nil
			})
		}
		return "", err
	}
	if tok.RefreshToken == "" {
		tok.RefreshToken = refresh // a platform that did not rotate it
	}
	if err := s.saveToken(ctx, key, tok); err != nil {
		if !errors.Is(err, errNoBinding) {
			rt.unsaved = &tok
			s.host.Logf("lark sync: %s: persist rotated token failed after retries (kept in memory): %v", key, err)
		}
		return "", err
	}
	return tok.AccessToken, nil
}

// saveToken keeps a refreshed pair on key's binding, sealed (rt.refreshMu held).
func (s *Service) saveToken(ctx context.Context, key string, tok larksyncwire.Token) error {
	access, refresh, err := extauth.SealTokenPair(tok.AccessToken, tok.RefreshToken, s.seal)
	if err != nil {
		return err
	}
	return extauth.PersistToken(ctx, func(attemptCtx context.Context) (syncState, error) {
		return s.change(attemptCtx, func(st *syncState) error {
			b := st.binding(key)
			if b == nil {
				return errNoBinding
			}
			b.AccessTokenEnc, b.RefreshTokenEnc, b.TokenExpiresAt = access, refresh, tok.ExpiresAt
			if !tok.RefreshExpiresAt.IsZero() {
				b.RefreshExpiresAt = tok.RefreshExpiresAt
			}
			if len(tok.Scopes) > 0 {
				b.GrantedScopes = slices.Clone(tok.Scopes)
				st.clearDegradedIfVerified(b.BotID)
			}
			return nil
		})
	}, errNoBinding)
}

// errorDetail is err as a binding's last error: the platform's words, never a token.
func errorDetail(err error) string {
	if err == nil {
		return ""
	}
	var e *larksyncwire.Error
	if errors.As(err, &e) && e != nil {
		return extauth.FormatErrorDetail(e.Kind, e.Code, e.Msg)
	}
	return cutUTF8(err.Error(), 300)
}

// startRun starts a full run of key unless one is running; false when one is.
func (s *Service) startRun(ctx context.Context, key string) bool {
	rt := s.claimRun(key)
	if rt == nil {
		return false
	}
	go func() {
		defer s.releaseRun(key, rt)
		if err := s.runHeld(ctx, key, larksyncwire.ModeFull, rt); err != nil {
			s.host.Logf("lark sync: %s: %v", key, err)
		}
	}()
	return true
}

// runSync runs a full sync of key now and waits for it; errRunning when a run is already under way.
func (s *Service) runSync(ctx context.Context, key string) error {
	return s.runMode(ctx, key, larksyncwire.ModeFull)
}

// runMode runs key in mode (ModeFull or ModeIM) and waits for it; errRunning when a run of either mode
// is already under way on this binding (full and IM incremental runs share rt.running and never overlap).
func (s *Service) runMode(ctx context.Context, key, mode string) error {
	rt := s.claimRun(key)
	if rt == nil {
		return errRunning
	}
	defer s.releaseRun(key, rt)
	return s.runHeld(ctx, key, mode, rt)
}

// runHeld is one run of key in mode (rt.running held): read with the binding's reader (sharing its per-binding
// rate limiter across full and IM incremental runs), then commit the cursors, the staged index records and the outbox
// rows in one transaction, so a run that fails before or during the hand-over moves nothing; then the binding's health
// and schedule, and the knowledge base is told.
func (s *Service) runHeld(ctx context.Context, key, mode string, rt *bindingRuntime) error {
	store := s.host.SyncStore()
	if store == nil {
		return errUnavailable
	}
	runCtx, cancelRun := context.WithCancel(ctx)
	runGen := rt.beginRun(cancelRun)
	defer func() {
		rt.endRun(runGen)
		cancelRun()
	}()
	st, err := s.load(runCtx)
	if err != nil {
		if rt.isRevoked(runGen) {
			return errNoBinding
		}
		return err
	}
	b := st.binding(key)
	if b == nil || b.pending() {
		return errNoBinding
	}
	app, err := s.app(runCtx, &st, b.BotID)
	if err != nil {
		if rt.isRevoked(runGen) {
			return errNoBinding
		}
		s.finishRun(ctx, key, mode, larksyncwire.Result{}, err, nil, false, 0, 0, b.AuthorizedAt, namesRound{})
		return err
	}
	reader := s.readerOf(rt)
	if reader == nil {
		return errUnavailable
	}
	tier := b.Tier
	if !larksyncwire.ValidTier(tier) {
		tier = st.tierOf(b.BotID)
	}
	label := b.Label
	if a := st.account(b.AccountID); a != nil && label == "" {
		label = a.Label
	}
	budget := runBudget
	if mode == larksyncwire.ModeIM {
		budget = imBudget
	}
	binding := larksyncwire.Binding{Key: key, BotID: b.BotID, AccountID: b.AccountID, Label: label, Tier: tier, Mode: mode,
		App: app, Backfill: backfillWindow, Budget: budget, AuthorizedAt: b.AuthorizedAt, GrantedScopes: slices.Clone(b.GrantedScopes)}
	cursors, err := store.LarkSyncCursors(runCtx, key)
	if err != nil {
		if rt.isRevoked(runGen) {
			return errNoBinding
		}
		s.finishRun(ctx, key, mode, larksyncwire.Result{}, nil, err, false, 0, 0, b.AuthorizedAt, namesRound{})
		return err
	}
	linksBackfillVer := 0
	remediatedQueue := ""
	runCursors := cursors
	if tier == larksyncwire.TierFull && b.LinksBackfillVersion < linksBackfillVersion {
		if updated, done := s.prepareDroppedLinksBackfill(runCtx, store, binding, &st, reader, cursors); done {
			linksBackfillVer = linksBackfillVersion
			if updated != "" {
				remediatedQueue = updated
				runCursors = maps.Clone(cursors)
				if runCursors == nil {
					runCursors = map[string]string{}
				}
				runCursors[larksyncwire.PendingLinksCursor] = updated
			}
		}
	}
	if mode == larksyncwire.ModeFull {
		if updated := s.prepareExternalLinksBackfill(runCtx, store, binding, runCursors); updated != "" {
			remediatedQueue = updated
			runCursors = maps.Clone(runCursors)
			if runCursors == nil {
				runCursors = map[string]string{}
			}
			runCursors[larksyncwire.PendingLinksCursor] = updated
		}
	}
	rawToken, handed := s.tokenFunc(key)
	token := func(tctx context.Context) (string, error) {
		if rt.isRevoked(runGen) {
			return "", errNoBinding
		}
		return rawToken(tctx)
	}
	idx := &runStagingIndex{store: store}
	res, runErr := reader.Run(runCtx, binding, token, runCursors, idx)
	if rt.isRevoked(runGen) {
		return errNoBinding
	}
	if errorKindOf(runErr) == larksyncwire.ErrKindAuth && runCtx.Err() == nil {
		// The access token was refused before it ran out (revoked, or the app's secret changed): refresh once and
		// read again from the same cursors, with nothing of the first try kept. A refused refresh is an invalid grant
		// (needs_reauth); refused again after a good refresh, the run ends as auth (needs_reauth too).
		if refused := handed(); refused == "" {
			// No token was ever handed: the token func itself failed (the settings, the seal), which the reader
			// reports as auth. That is not the owner's to fix by authorizing again.
			runErr = &larksyncwire.Error{Kind: larksyncwire.ErrKindTransient, Op: "token", Msg: errorDetail(runErr)}
		} else if _, err := s.accessToken(runCtx, key, refused); err != nil {
			runErr = err
		} else if rt.isRevoked(runGen) {
			return errNoBinding
		} else {
			idx = &runStagingIndex{store: store}
			res, runErr = reader.Run(runCtx, binding, token, runCursors, idx)
		}
	}
	if rt.isRevoked(runGen) {
		return errNoBinding
	}
	commitRun := func(cctx context.Context, moved map[string]string, recs []larksyncwire.IndexRecord, rows []larksyncwire.OutboxRow) (bool, error) {
		rt.commitMu.Lock()
		defer rt.commitMu.Unlock()
		if rt.isRevoked(runGen) {
			return true, nil
		}
		return false, store.CommitLarkSyncRun(cctx, key, moved, recs, rows)
	}
	var commitErr error
	var chats, docs int
	progress := false
	backfillVer := 0
	committedLinksBackfillVer := 0
	var names namesRound
	if runErr == nil {
		moved := movedCursors(res)
		if remediatedQueue != "" {
			if _, ok := moved[larksyncwire.PendingLinksCursor]; !ok {
				moved[larksyncwire.PendingLinksCursor] = remediatedQueue
			}
		}
		progress = madeProgress(cursors, res, moved)
		var rows []larksyncwire.OutboxRow
		rows, chats, docs = outboxRows(binding, res, s.clock())
		var revoked bool
		revoked, commitErr = commitRun(runCtx, moved, idx.records(), rows)
		if revoked {
			return errNoBinding
		}
		if commitErr == nil {
			s.logUnreadable(key, res)
			s.logSkippedChats(key, res.Errors)
			s.logSearchOutcome(key, moved, res.Errors)
			committedLinksBackfillVer = linksBackfillVer
			if rt.isRevoked(runGen) {
				return errNoBinding
			}
			if len(res.Messages) > 0 {
				s.host.EmitLarkMessages(binding.Key, res.Messages)
			}
			if tier == larksyncwire.TierFull && b.BackfillVersion < backfillVersion {
				book := cursors[larksyncwire.SenderNamesCursor]
				if v, ok := moved[larksyncwire.SenderNamesCursor]; ok {
					book = v
				}
				prog := cursors[larksyncwire.SenderNamesProgressCursor]
				repaired, done, repairErr := s.backfillSenderNames(runCtx, store, binding, &st, reader, token, handed, book, prog, commitRun)
				if rt.isRevoked(runGen) {
					return errNoBinding
				}
				chats += repaired
				names.ran = true
				if repairErr != nil {
					if kind := errorKindOf(repairErr); namesBlocking(kind) {
						// Only what the owner must fix (authorize again, approve the contact scope) reaches the
						// binding's health; the scope reset below keeps new unnamed messages eligible.
						res.Errors = append(res.Errors, larksyncwire.ResourceError{
							Resource: larksyncwire.SenderNamesCursor, Kind: kind, Detail: errorDetail(repairErr),
						})
					} else {
						// A lookup that timed out, was rate limited or failed passingly only degrades naming: the
						// messages are already committed, and the next round resumes from the saved progress.
						names.warning = strings.TrimSpace(larksyncwire.SenderNamesCursor + " " + kind + " " + errorDetail(repairErr))
					}
				}
				if done {
					backfillVer = backfillVersion
				}
			}
		}
	}
	if rt.isRevoked(runGen) {
		return errNoBinding
	}
	if gone := s.finishRun(ctx, key, mode, res, runErr, commitErr, progress, backfillVer, committedLinksBackfillVer, b.AuthorizedAt, names); gone {
		// The binding was removed while it ran without going through the delete route: drop its cursors only if it is
		// still absent so a concurrent re-authorization's cursors are never wiped.
		rt.commitMu.Lock()
		if cur, err := s.load(context.WithoutCancel(ctx)); err == nil {
			if curBinding := cur.binding(key); curBinding == nil || curBinding.pending() {
				if derr := store.DeleteLarkSyncCursors(context.WithoutCancel(ctx), key); derr != nil {
					s.host.Logf("lark sync: %s: drop cursors: %v", key, derr)
				}
			}
		}
		rt.commitMu.Unlock()
		return errNoBinding
	}
	if runErr == nil && commitErr == nil {
		if chats > 0 {
			s.host.KBKick(larksyncwire.ConnectorID, connectorwire.ScopeChats)
		}
		if docs > 0 {
			s.host.KBKick(larksyncwire.ConnectorID, connectorwire.ScopeItems)
		}
	}
	return errors.Join(runErr, commitErr)
}

// madeProgress reports whether a run delivered any content or advanced at least one cursor beyond its
// pre-run value. Used by ModeIM scheduling so a partial run that made forward progress keeps the 15-minute cadence
// instead of backing off for an hour.
func madeProgress(prev map[string]string, res larksyncwire.Result, moved map[string]string) bool {
	if len(res.Messages) > 0 || len(res.Docs) > 0 {
		return true
	}
	for k, v := range moved {
		if v != "" && v != prev[k] {
			return true
		}
	}
	return false
}

// backfillSenderNames performs a one-time, idempotent sender-name and unnamed-DM backfill for chat messages
// that landed in the outbox and knowledge base with empty SenderName or empty DM Chat.Name (e.g. pre-#15486 rows, or
// personal/external tenants where contact/v3 cannot see external users). It scans chat outbox rows in sequence order,
// skips messages/DMs already repaired by a newer row, restricts lookups to rows owned by binding.Key (verified through
// lark_sync_index for multi-tenant isolation), resolves sender and p2p chat names via ChatNameResolver (with chat
// members, chat info, and message-carried fallbacks) or legacy NameResolver, updates im:p2p_chats cursors when DM
// names are learned, and emits repair chat batches so kb.Engine.Ingest updates lines, Person.Name, and DM Chat.Name
// in place. done is true when the binding can be marked at backfillVersion.
//
// It runs in rounds (one per sync run until done): each round's lookups have their own budget (namesBudget,
// apart from the run's), stop where the budget runs out, and save how far they got
// (larksyncwire.SenderNamesProgressCursor, progress is its stored value) together with the names learned (the name
// book), so the next round resumes instead of starting over.
func (s *Service) backfillSenderNames(
	ctx context.Context,
	store larksyncwire.Store,
	binding larksyncwire.Binding,
	st *syncState,
	reader larksyncwire.Syncer,
	token func(ctx context.Context) (string, error),
	handed func() string,
	nameBook string,
	progress string,
	commitRun func(ctx context.Context, moved map[string]string, recs []larksyncwire.IndexRecord, rows []larksyncwire.OutboxRow) (bool, error),
) (repairedChats int, done bool, repairErr error) {
	chatResolver, hasChatResolver := reader.(larksyncwire.ChatNameResolver)
	legacyResolver, hasLegacyResolver := reader.(larksyncwire.NameResolver)
	if !hasChatResolver && !hasLegacyResolver {
		return 0, false, nil
	}
	type candidate struct {
		chat kbwire.SourceChat
		msg  kbwire.SourceMessage
	}
	type dmCandidate struct {
		chat        kbwire.SourceChat
		sampleMsgID string
	}
	candidates := map[string]candidate{}
	var order []string
	unnamedDMs := map[string]dmCandidate{}
	var dmOrder []string
	var after int64
	for {
		rows, err := store.LarkSyncOutboxAfter(ctx, larksyncwire.OutboxChat, after, 100)
		if err != nil {
			s.host.Logf("lark sync: %s: sender-name backfill scan: %v", binding.Key, err)
			return 0, false, err
		}
		for _, row := range rows {
			after = row.Seq
			var cb connectorwire.ChatBatch
			if err := json.Unmarshal(row.Payload, &cb); err != nil {
				continue
			}
			if cb.Chat.Kind == "dm" && cb.Chat.ID != "" {
				if strings.TrimSpace(cb.Chat.Name) != "" {
					delete(unnamedDMs, cb.Chat.ID)
				} else {
					dc, exists := unnamedDMs[cb.Chat.ID]
					if !exists {
						dmOrder = append(dmOrder, cb.Chat.ID)
						dc.chat = cb.Chat
					}
					if dc.sampleMsgID == "" {
						for _, m := range cb.Messages {
							if m.ID != "" {
								dc.sampleMsgID = m.ID
								break
							}
						}
					}
					unnamedDMs[cb.Chat.ID] = dc
				}
			}
			for _, m := range cb.Messages {
				if m.ID == "" || m.Mine {
					continue
				}
				if strings.TrimSpace(m.SenderName) != "" {
					delete(candidates, m.ID)
					continue
				}
				if m.SenderID == "" {
					continue
				}
				// Skip bot/app senders in group/topic chats (contact/v3 and chat/members omit bots); keep bot
				// senders in 1-on-1 DMs when ChatNameResolver is available because GET /chats/:chat_id can name them.
				if strings.HasPrefix(m.SenderID, "cli_") && (cb.Chat.Kind != "dm" || !hasChatResolver) {
					continue
				}
				if _, exists := candidates[m.ID]; !exists {
					order = append(order, m.ID)
				}
				candidates[m.ID] = candidate{chat: cb.Chat, msg: m}
			}
		}
		if len(rows) < 100 {
			break
		}
	}
	if len(candidates) == 0 && len(unnamedDMs) == 0 {
		return 0, true, nil
	}

	// Count authorized chat-enabled bindings so a single-binding setup can still repair legacy outbox rows whose
	// index entries are absent, while multi-binding setups strictly scope lookups to this binding's own messages.
	fullBindings := 0
	for _, b := range st.bindings {
		if !b.authorized() {
			continue
		}
		t := b.Tier
		if !larksyncwire.ValidTier(t) {
			t = st.tierOf(b.BotID)
		}
		if t == larksyncwire.TierFull {
			fullBindings++
		}
	}
	keySet := map[string]bool{}
	var keys []string
	var ids []string
	for _, id := range order {
		if _, ok := candidates[id]; ok {
			ids = append(ids, id)
			k := larksyncwire.KeyMessage + id
			if !keySet[k] {
				keySet[k] = true
				keys = append(keys, k)
			}
		}
	}
	var dmIDs []string
	for _, cid := range dmOrder {
		if dc, ok := unnamedDMs[cid]; ok {
			dmIDs = append(dmIDs, cid)
			if dc.sampleMsgID != "" {
				k := larksyncwire.KeyMessage + dc.sampleMsgID
				if !keySet[k] {
					keySet[k] = true
					keys = append(keys, k)
				}
			}
		}
	}
	indexMap := map[string]larksyncwire.IndexRecord{}
	for start := 0; start < len(keys); start += 100 {
		end := min(start+100, len(keys))
		got, err := store.LarkSyncIndex(ctx, keys[start:end])
		if err != nil {
			s.host.Logf("lark sync: %s: sender-name backfill index: %v", binding.Key, err)
			return 0, false, err
		}
		for k, v := range got {
			indexMap[k] = v
		}
	}
	isOwned := func(msgID string) bool {
		if msgID != "" {
			if rec, exists := indexMap[larksyncwire.KeyMessage+msgID]; exists {
				return slices.ContainsFunc(rec.Sources, func(s larksyncwire.SourceRef) bool { return s.Binding == binding.Key })
			}
		}
		return fullBindings <= 1
	}

	owned := map[string]candidate{}
	var ownedOrder []string
	for _, id := range ids {
		if isOwned(id) {
			owned[id] = candidates[id]
			ownedOrder = append(ownedOrder, id)
		}
	}
	ownedDMs := map[string]kbwire.SourceChat{}
	var ownedDMOrder []string
	for _, cid := range dmIDs {
		dc := unnamedDMs[cid]
		if isOwned(dc.sampleMsgID) {
			ownedDMs[cid] = dc.chat
			ownedDMOrder = append(ownedDMOrder, cid)
		}
	}
	if len(owned) == 0 && len(ownedDMs) == 0 {
		return 0, true, nil
	}

	uniqueSenders := map[string]bool{}
	var openIDs []string
	chatSenderSets := map[string]map[string]bool{}
	sampleMessages := map[string]string{}
	sampleTimes := map[string]time.Time{}
	sampleChats := map[string]string{}
	for _, id := range ownedOrder {
		c := owned[id]
		sid := c.msg.SenderID
		if !strings.HasPrefix(sid, "cli_") && !uniqueSenders[sid] {
			uniqueSenders[sid] = true
			openIDs = append(openIDs, sid)
		}
		if c.chat.ID != "" {
			if chatSenderSets[c.chat.ID] == nil {
				chatSenderSets[c.chat.ID] = map[string]bool{}
			}
			chatSenderSets[c.chat.ID][sid] = true
		}
		if sampleMessages[sid] == "" {
			sampleMessages[sid] = id
			sampleTimes[sid] = c.msg.At
			sampleChats[sid] = c.chat.ID
		}
	}
	slices.Sort(openIDs)
	chatSenders := make(map[string][]string, len(chatSenderSets))
	for cid, set := range chatSenderSets {
		list := make([]string, 0, len(set))
		for sid := range set {
			list = append(list, sid)
		}
		slices.Sort(list)
		chatSenders[cid] = list
	}
	p2pChatIDs := slices.Clone(ownedDMOrder)
	slices.Sort(p2pChatIDs)

	typedOpenIDs := make([]larksyncwire.OpenID, len(openIDs))
	for i, id := range openIDs {
		typedOpenIDs[i] = larksyncwire.OpenID(id)
	}
	typedP2P := make([]larksyncwire.ChatID, len(p2pChatIDs))
	for i, cid := range p2pChatIDs {
		typedP2P[i] = larksyncwire.ChatID(cid)
	}

	resolveBinding := binding
	resolveBinding.Budget = namesBudget
	req := larksyncwire.NameResolveRequest{
		OpenIDs:        typedOpenIDs,
		ChatSenders:    chatSenders,
		P2PChatIDs:     typedP2P,
		SampleMessages: sampleMessages,
		SampleTimes:    sampleTimes,
		SampleChats:    sampleChats,
		NameBook:       nameBook,
		Progress:       progress,
	}
	runResolve := func() (larksyncwire.NameResolveResult, error) {
		if hasChatResolver {
			return chatResolver.ResolveNamesWithFallback(ctx, resolveBinding, token, req)
		}
		names, rerr := legacyResolver.ResolveUserNames(ctx, resolveBinding, token, openIDs)
		return larksyncwire.NameResolveResult{UserNames: names}, rerr
	}
	res, err := runResolve()
	if errorKindOf(err) == larksyncwire.ErrKindAuth && ctx.Err() == nil {
		if refused := handed(); refused != "" {
			if _, rerr := s.accessToken(ctx, binding.Key, refused); rerr == nil {
				res, err = runResolve()
			}
		}
	}
	if err != nil {
		s.host.Logf("lark sync: %s: sender-name backfill resolve: %v", binding.Key, err)
	} else if res.Partial {
		s.host.Logf("lark sync: %s: sender-name backfill round ran out of its budget; the next round resumes", binding.Key)
	}
	// Complete when every lookup was tried without an error (unresolvable users included) and the round was not cut
	// short by its budget.
	complete := err == nil && !res.Partial
	// What the round learned is kept whatever happened to it: the progress and the name book.
	var cursorUpdates map[string]string
	if res.Progress != progress {
		cursorUpdates = map[string]string{larksyncwire.SenderNamesProgressCursor: res.Progress}
	}
	if res.NameBook != "" && res.NameBook != nameBook {
		if cursorUpdates == nil {
			cursorUpdates = map[string]string{}
		}
		cursorUpdates[larksyncwire.SenderNamesCursor] = res.NameBook
	}
	if len(res.UserNames) == 0 && len(res.P2PChatNames) == 0 {
		if len(cursorUpdates) > 0 {
			revoked, cerr := commitRun(ctx, cursorUpdates, nil, nil)
			if revoked {
				return 0, false, errNoBinding
			}
			if cerr != nil {
				s.host.Logf("lark sync: %s: sender-name backfill progress: %v", binding.Key, cerr)
				return 0, false, cerr
			}
		}
		return 0, complete, err
	}

	byChat := map[string]*connectorwire.ChatBatch{}
	var chatOrder []string
	resolvedDMNames := map[string]string{}
	for _, id := range ownedOrder {
		c := owned[id]
		name := strings.TrimSpace(res.UserNames[c.msg.SenderID])
		if name == "" && c.chat.Kind == "dm" {
			name = strings.TrimSpace(res.P2PChatNames[c.chat.ID])
		}
		if name == "" {
			continue
		}
		cb := byChat[c.chat.ID]
		if cb == nil {
			chatCopy := c.chat
			cb = &connectorwire.ChatBatch{Chat: chatCopy}
			byChat[c.chat.ID] = cb
			chatOrder = append(chatOrder, c.chat.ID)
		}
		msgCopy := c.msg
		msgCopy.SenderName = name
		if cb.Chat.Kind == "dm" && cb.Chat.Name == "" && !msgCopy.Mine {
			peer := strings.TrimSpace(res.P2PChatNames[c.chat.ID])
			if peer == "" {
				peer = name
			}
			cb.Chat.Name = peer
			resolvedDMNames[c.chat.ID] = peer
		}
		cb.Messages = append(cb.Messages, msgCopy)
	}
	for _, cid := range ownedDMOrder {
		peer := strings.TrimSpace(res.P2PChatNames[cid])
		if peer == "" {
			continue
		}
		resolvedDMNames[cid] = peer
		if cb := byChat[cid]; cb != nil {
			if cb.Chat.Name == "" {
				cb.Chat.Name = peer
			}
			continue
		}
		chatCopy := ownedDMs[cid]
		chatCopy.Name = peer
		byChat[cid] = &connectorwire.ChatBatch{Chat: chatCopy}
		chatOrder = append(chatOrder, cid)
	}
	var repairRows []larksyncwire.OutboxRow
	for _, cid := range chatOrder {
		cb := byChat[cid]
		slices.SortStableFunc(cb.Messages, func(x, y kbwire.SourceMessage) int { return x.At.Compare(y.At) })
		raw, merr := json.Marshal(cb)
		if merr != nil {
			continue
		}
		repairRows = append(repairRows, larksyncwire.OutboxRow{Kind: larksyncwire.OutboxChat, CanonicalKey: "chat:" + cid, Payload: raw})
	}
	if len(resolvedDMNames) > 0 {
		if existingCursors, cerr := store.LarkSyncCursors(ctx, binding.Key); cerr == nil {
			const p2pKey = larksyncwire.ResIM + ":p2p_chats"
			saved := map[string]string{}
			if raw := strings.TrimSpace(existingCursors[p2pKey]); raw != "" {
				_ = json.Unmarshal([]byte(raw), &saved)
			}
			changed := false
			for cid, peer := range resolvedDMNames {
				if peer != "" && saved[cid] == "" {
					saved[cid] = peer
					changed = true
				}
			}
			if changed {
				if raw, merr := json.Marshal(saved); merr == nil {
					if cursorUpdates == nil {
						cursorUpdates = map[string]string{}
					}
					cursorUpdates[p2pKey] = string(raw)
				}
			}
		}
	}
	if len(repairRows) > 0 || len(cursorUpdates) > 0 {
		revoked, cerr := commitRun(ctx, cursorUpdates, nil, repairRows)
		if revoked {
			return 0, false, errNoBinding
		}
		if cerr != nil {
			s.host.Logf("lark sync: %s: sender-name backfill commit: %v", binding.Key, cerr)
			return 0, false, cerr
		}
	}
	return len(repairRows), complete, err
}

// namesRound is what a run's sender-name backfill round left for the binding: whether one ran, and why it
// stopped short ("" when it did not). It never fails the run.
type namesRound struct {
	ran     bool
	warning string
}

// namesBlocking says whether a sender-name lookup error of kind is the owner's to fix (authorize again,
// approve a scope) and so shows in the binding's health. Anything else (a timeout, a rate limit, a passing failure)
// only degrades naming.
func namesBlocking(kind string) bool {
	switch kind {
	case larksyncwire.ErrKindAuth, larksyncwire.ErrKindInvalidGrant, larksyncwire.ErrKindScope:
		return true
	}
	return false
}

// prepareDroppedLinksBackfill performs a one-time, read-only scan of already-synced chat outbox messages for
// binding.Key to recover cloud document and wiki links that were previously dropped when readLinkedDocs hit its run
// budget. Links whose canonical document key already has body content in lark_sync_index (or a synced wiki alias with
// body content in the doc outbox) are skipped; remaining links are merged into PendingLinksCursor as backfill entries
// without duplicating queued tokens or downgrading existing live entries. Nothing is committed here: the caller feeds
// the returned cursor into reader.Run and commits atomically with the run.
func (s *Service) prepareDroppedLinksBackfill(
	ctx context.Context,
	store larksyncwire.Store,
	binding larksyncwire.Binding,
	st *syncState,
	reader larksyncwire.Syncer,
	cursors map[string]string,
) (updatedCursor string, done bool) {
	backfiller, ok := reader.(larksyncwire.PendingLinkBackfiller)
	if !ok {
		return "", false
	}
	type msgLinks struct {
		links []larksyncwire.PendingLinkCandidate
	}
	byMsg := map[string]*msgLinks{}
	var msgOrder []string
	var after int64
	for {
		rows, err := store.LarkSyncOutboxAfter(ctx, larksyncwire.OutboxChat, after, 100)
		if err != nil {
			s.host.Logf("lark sync: %s: dropped-links backfill scan: %v", binding.Key, err)
			return "", false
		}
		for _, row := range rows {
			after = row.Seq
			var cb connectorwire.ChatBatch
			if err := json.Unmarshal(row.Payload, &cb); err != nil {
				continue
			}
			for _, m := range cb.Messages {
				if m.ID == "" || !strings.Contains(m.Text, "http") {
					continue
				}
				extracted := backfiller.ExtractDocLinks(m.Text)
				if len(extracted) == 0 {
					continue
				}
				for i := range extracted {
					extracted[i].MessageAt = m.At
				}
				entry := byMsg[m.ID]
				if entry == nil {
					entry = &msgLinks{}
					byMsg[m.ID] = entry
					msgOrder = append(msgOrder, m.ID)
				}
				entry.links = append(entry.links, extracted...)
			}
		}
		if len(rows) < 100 {
			break
		}
	}
	if len(byMsg) == 0 {
		return "", true
	}

	fullBindings := 0
	for _, b := range st.bindings {
		if !b.authorized() {
			continue
		}
		t := b.Tier
		if !larksyncwire.ValidTier(t) {
			t = st.tierOf(b.BotID)
		}
		if t == larksyncwire.TierFull {
			fullBindings++
		}
	}

	msgKeys := make([]string, 0, len(msgOrder))
	for _, id := range msgOrder {
		msgKeys = append(msgKeys, larksyncwire.KeyMessage+id)
	}
	msgIndex := map[string]larksyncwire.IndexRecord{}
	for start := 0; start < len(msgKeys); start += 100 {
		end := min(start+100, len(msgKeys))
		got, err := store.LarkSyncIndex(ctx, msgKeys[start:end])
		if err != nil {
			s.host.Logf("lark sync: %s: dropped-links backfill message index: %v", binding.Key, err)
			return "", false
		}
		for k, v := range got {
			msgIndex[k] = v
		}
	}

	byToken := map[string]larksyncwire.PendingLinkCandidate{}
	var tokenOrder []string
	hasWiki := false
	for _, id := range msgOrder {
		rec, exists := msgIndex[larksyncwire.KeyMessage+id]
		mine := false
		if exists {
			mine = slices.ContainsFunc(rec.Sources, func(s larksyncwire.SourceRef) bool { return s.Binding == binding.Key })
		} else if fullBindings <= 1 {
			mine = true
		}
		if !mine {
			continue
		}
		for _, c := range byMsg[id].links {
			if c.Token == "" || c.ObjType == "" {
				continue
			}
			if c.ObjType == larksyncwire.LinkObjWiki {
				hasWiki = true
			}
			if prev, seen := byToken[c.Token]; seen {
				if c.MessageAt.After(prev.MessageAt) {
					prev.MessageAt = c.MessageAt
				}
				if prev.URL == "" || (strings.Contains(prev.URL, "/wiki/") && !strings.Contains(c.URL, "/wiki/") && c.URL != "") {
					prev.URL = c.URL
				}
				byToken[c.Token] = prev
				continue
			}
			byToken[c.Token] = c
			tokenOrder = append(tokenOrder, c.Token)
		}
	}
	if len(tokenOrder) == 0 {
		return "", true
	}

	docKeys := make([]string, 0, len(tokenOrder))
	for _, tok := range tokenOrder {
		docKeys = append(docKeys, larksyncwire.KeyDoc+tok)
	}
	docIndex := map[string]larksyncwire.IndexRecord{}
	for start := 0; start < len(docKeys); start += 100 {
		end := min(start+100, len(docKeys))
		got, err := store.LarkSyncIndex(ctx, docKeys[start:end])
		if err != nil {
			s.host.Logf("lark sync: %s: dropped-links backfill doc index: %v", binding.Key, err)
			return "", false
		}
		for k, v := range got {
			docIndex[k] = v
		}
	}

	aliasHasBody := map[string]bool{}
	if hasWiki {
		var docAfter int64
		for {
			rows, err := store.LarkSyncOutboxAfter(ctx, larksyncwire.OutboxDoc, docAfter, 100)
			if err != nil {
				s.host.Logf("lark sync: %s: dropped-links backfill doc outbox: %v", binding.Key, err)
				return "", false
			}
			for _, row := range rows {
				docAfter = row.Seq
				var it kbwire.Item
				if err := json.Unmarshal(row.Payload, &it); err != nil {
					continue
				}
				if it.BodyHash == "" && strings.TrimSpace(it.Content) == "" {
					continue
				}
				for _, al := range it.Aliases {
					if al != "" {
						aliasHasBody[al] = true
					}
				}
			}
			if len(rows) < 100 {
				break
			}
		}
	}

	var missing []larksyncwire.PendingLinkCandidate
	for _, tok := range tokenOrder {
		if rec, exists := docIndex[larksyncwire.KeyDoc+tok]; exists && rec.BodyHash != "" {
			continue
		}
		if aliasHasBody[tok] {
			continue
		}
		missing = append(missing, byToken[tok])
	}
	if len(missing) == 0 {
		return "", true
	}
	updated, added := backfiller.MergePendingLinks(cursors[larksyncwire.PendingLinksCursor], missing)
	if added == 0 {
		return "", true
	}
	return updated, true
}

// logUnreadable writes to the hub's log each minute the run kept only as its reason (no permission on it, a
// transcript that cannot be exported), and how many other documents it kept that way: the knowledge base holds the
// reason with each one, the log says it happened.
func (s *Service) logUnreadable(key string, res larksyncwire.Result) {
	docs := 0
	for _, d := range res.Docs {
		if !strings.HasPrefix(d.Note, "unreadable") {
			continue
		}
		if d.ObjType == "minutes" {
			s.host.Logf("lark sync: %s: minute %s kept without its transcript: %s", key, d.ObjToken, d.Note)
			continue
		}
		docs++
	}
	if docs > 0 {
		s.host.Logf("lark sync: %s: %d documents kept without their content (each one's reason is in the knowledge base)", key, docs)
	}
}

// logSkippedChats writes to the hub's log each chat the run passed over because the platform never hands out its
// messages: the binding's status lists them, the log says when.
func (s *Service) logSkippedChats(key string, errs []larksyncwire.ResourceError) {
	for _, e := range errs {
		if e.Kind == larksyncwire.ErrKindUnreadable {
			s.host.Logf("lark sync: %s: %s skipped (%s): %s", key, e.Resource, e.Kind, e.Detail)
		}
	}
}

// logSearchOutcome makes zero-hit and failed docs_search / minutes_search passes visible in the hub's log alongside
// their cursor telemetry and ResourceError health updates.
func (s *Service) logSearchOutcome(key string, moved map[string]string, errs []larksyncwire.ResourceError) {
	for _, e := range errs {
		if e.Resource == larksyncwire.ResDocSearch || e.Resource == larksyncwire.ResMinuteSearch {
			s.host.Logf("lark sync: %s: %s failed (%s): %s", key, e.Resource, e.Kind, e.Detail)
		}
	}
	if raw := strings.TrimSpace(moved[larksyncwire.ResDocSearch]); raw != "" {
		var prog docSearchProgress
		if err := json.Unmarshal([]byte(raw), &prog); err == nil && prog.Done && prog.LastHits == 0 {
			s.host.Logf("lark sync: %s: %s completed with 0 hits (windows=%d, zero_runs=%d)", key, larksyncwire.ResDocSearch, prog.WindowsChecked, prog.ZeroRuns)
		}
	}
	if raw := strings.TrimSpace(moved[larksyncwire.ResMinuteSearch]); raw != "" {
		var prog minuteSearchProgress
		if err := json.Unmarshal([]byte(raw), &prog); err == nil && prog.Done && prog.LastHits == 0 {
			s.host.Logf("lark sync: %s: %s completed with 0 hits (windows=%d, zero_runs=%d)", key, larksyncwire.ResMinuteSearch, prog.WindowsChecked, prog.ZeroRuns)
		}
	}
}

// externalKBLinkLimit caps how many bodyless KB items one run inspects for external Feishu/Lark link backfill.
const externalKBLinkLimit = 1000

// prepareExternalLinksBackfill reads link-only Feishu/Lark document, wiki, and minutes stubs recorded in the knowledge
// base by other connectors (when Host supports BodylessKBItems) and merges any missing ones into PendingLinksCursor so
// docs_standard bindings (which do not read IM) and full_with_im bindings alike backfill their bodies cleanly.
func (s *Service) prepareExternalLinksBackfill(
	ctx context.Context,
	store larksyncwire.Store,
	binding larksyncwire.Binding,
	cursors map[string]string,
) string {
	reader, ok := s.host.(interface {
		BodylessKBItems(ctx context.Context, excludeSource string, limit int) ([]kbwire.Item, error)
	})
	if !ok {
		return ""
	}
	kbItems, err := reader.BodylessKBItems(ctx, larksyncwire.ConnectorID, externalKBLinkLimit)
	if err != nil {
		s.host.Logf("lark sync: %s: external KB link scan: %v", binding.Key, err)
		return ""
	}
	if len(kbItems) == 0 {
		return ""
	}
	var keys []string
	keySeen := map[string]bool{}
	hasWiki := false
	for _, it := range kbItems {
		objType, tok, ok := docLinkFromURL(it.URL)
		if !ok || tok == "" {
			continue
		}
		if objType == "wiki" {
			hasWiki = true
		}
		k := larksyncwire.KeyDoc + tok
		if objType == "minutes" {
			k = larksyncwire.KeyMinute + tok
		}
		if !keySeen[k] {
			keySeen[k] = true
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return ""
	}
	haveBody := map[string]bool{}
	for start := 0; start < len(keys); start += 100 {
		end := min(start+100, len(keys))
		got, err := store.LarkSyncIndex(ctx, keys[start:end])
		if err != nil {
			s.host.Logf("lark sync: %s: external KB link index: %v", binding.Key, err)
			return ""
		}
		for k, rec := range got {
			if rec.BodyHash != "" {
				haveBody[k] = true
			}
		}
	}
	aliasHasBody := map[string]bool{}
	if hasWiki {
		var docAfter int64
		for {
			rows, err := store.LarkSyncOutboxAfter(ctx, larksyncwire.OutboxDoc, docAfter, 100)
			if err != nil {
				s.host.Logf("lark sync: %s: external KB link doc outbox: %v", binding.Key, err)
				return ""
			}
			for _, row := range rows {
				docAfter = row.Seq
				var it kbwire.Item
				if err := json.Unmarshal(row.Payload, &it); err != nil {
					continue
				}
				if it.BodyHash == "" && strings.TrimSpace(it.Content) == "" {
					continue
				}
				for _, al := range it.Aliases {
					if al != "" {
						aliasHasBody[al] = true
					}
				}
			}
			if len(rows) < 100 {
				break
			}
		}
	}
	existing := ""
	if cursors != nil {
		existing = cursors[larksyncwire.PendingLinksCursor]
	}
	updated, added := mergeExternalKBLinks(existing, kbItems, haveBody, aliasHasBody, s.clock())
	if added == 0 {
		return ""
	}
	return updated
}

// movedCursors are the cursors of res to save: none of a resource that failed (the reader should not have
// moved them; this holds it to that).
func movedCursors(res larksyncwire.Result) map[string]string {
	out := map[string]string{}
	for k, v := range res.Cursors {
		if slices.ContainsFunc(res.Errors, func(e larksyncwire.ResourceError) bool { return e.Resource == k }) {
			continue
		}
		out[k] = v
	}
	return out
}

// outboxRows turn a run's result into the outbox's rows: one chat batch per chat (filed as
// "larksync-<chat id>", whichever binding read it) and one item per document. It also says how many of each.
func outboxRows(b larksyncwire.Binding, res larksyncwire.Result, now time.Time) (rows []larksyncwire.OutboxRow, chats, docs int) {
	byChat := map[string]*connectorwire.ChatBatch{}
	var order []string
	for _, m := range res.Messages {
		cb := byChat[m.ChatID]
		if cb == nil {
			kind := "group"
			if m.ChatType == "p2p" {
				kind = "dm"
			}
			cb = &connectorwire.ChatBatch{Chat: kbwire.SourceChat{ID: m.ChatID, Name: m.ChatName, Kind: kind, Topic: m.ChatType == "topic"}}
			byChat[m.ChatID] = cb
			order = append(order, m.ChatID)
		}
		if cb.Chat.Name == "" {
			cb.Chat.Name = m.ChatName
		}
		var media []string
		for _, f := range m.Files {
			media = append(media, f.Ref)
		}
		cb.Messages = append(cb.Messages, kbwire.SourceMessage{ID: m.ID, SenderID: m.SenderID, SenderName: m.SenderName,
			Mine: m.Mine, Type: m.Type, Text: m.Text, At: m.At, Media: media})
	}
	for _, id := range order {
		cb := byChat[id]
		slices.SortStableFunc(cb.Messages, func(x, y kbwire.SourceMessage) int { return x.At.Compare(y.At) })
		raw, err := json.Marshal(cb)
		if err != nil {
			continue
		}
		rows = append(rows, larksyncwire.OutboxRow{Kind: larksyncwire.OutboxChat, CanonicalKey: "chat:" + id, Payload: raw})
		chats++
	}
	for _, d := range res.Docs {
		token := d.ObjToken
		if token == "" {
			token = strings.TrimPrefix(strings.TrimPrefix(d.Key, larksyncwire.KeyDoc), larksyncwire.KeyMinute)
		}
		kind := d.Kind
		if kind == "" {
			kind = "docs"
		}
		sources := d.Sources
		if len(sources) == 0 {
			sources = []kbwire.SourceRef{{Channel: larksyncwire.ConnectorID, Binding: b.Key, Account: b.AccountID, SeenAt: now}}
		}
		var signals []string
		if kind == "docs" {
			signals = kbwire.CanonicalSignals(d.Signals)
		}
		it := kbwire.Item{Kind: kind, Source: larksyncwire.ConnectorID, ID: safeID(token), Title: d.Title, URL: d.URL, At: d.At,
			Note: d.Note, Seen: now, Signals: signals, CanonicalKey: d.Key, Aliases: d.Aliases, Revision: d.Revision, BodyHash: d.BodyHash, Content: d.Body,
			Sources: sources}
		raw, err := json.Marshal(it)
		if err != nil {
			continue
		}
		rows = append(rows, larksyncwire.OutboxRow{Kind: larksyncwire.OutboxDoc, CanonicalKey: d.Key, Payload: raw})
		docs++
	}
	return rows, chats, docs
}

// finishRun keeps how a run of key went: its health, last error, counts and when it runs next. A failed run
// (an error before the hand-over, or the hand-over itself) counts towards the binding's circuit. IM incremental runs
// (ModeIM) advance NextIMRunAt without disturbing the daily full run's NextRunAt; when a ModeIM run was partial only
// because a large chat hit its budget/cap while still making forward progress, NextIMRunAt stays at 15 minutes
// (imEvery) instead of backing off for an hour. gone: the binding was removed meanwhile.
func (s *Service) finishRun(ctx context.Context, key, mode string, res larksyncwire.Result, runErr, commitErr error, progress bool, backfillVer, linksBackfillVer int, authorizedAt time.Time, names namesRound) (gone bool) {
	now := s.clock()
	_, err := s.change(context.WithoutCancel(ctx), func(st *syncState) error {
		b := st.binding(key)
		if b == nil {
			return errNoBinding
		}
		if !b.AuthorizedAt.Equal(authorizedAt) {
			// A grant renewed during this run is already due now. Its health and schedule must not be
			// overwritten by the old grant's missing-scope result or daily backoff.
			return nil
		}
		imOnly := mode == larksyncwire.ModeIM
		if imOnly {
			b.LastIMRunAt = now
		} else {
			b.LastRunAt = now
		}
		if backfillVer > b.BackfillVersion {
			b.BackfillVersion = backfillVer
		}
		if linksBackfillVer > b.LinksBackfillVersion {
			b.LinksBackfillVersion = linksBackfillVer
		}
		if names.ran {
			b.NamesWarning = cutUTF8(names.warning, 300)
			if backfillVer >= backfillVersion {
				b.NamesRounds = 0
			} else {
				b.NamesRounds++
			}
		}
		for _, e := range res.Errors {
			if e.Resource == larksyncwire.SenderNamesCursor && e.Kind == larksyncwire.ErrKindScope {
				// New unnamed messages can arrive after an earlier repair completed. Keep those eligible
				// for repair when the owner restores contact access, not just pre-upgrade messages.
				b.BackfillVersion = 0
				break
			}
		}
		errs, skipped := splitScopeGaps(st.effectiveTier(*b), b.GrantedScopes, res.Errors)
		errs, unreadable := splitUnreadable(errs)
		health, detail := larksyncwire.HealthOK, ""
		failed := false
		switch {
		case runErr != nil:
			health, detail, failed = healthOf(errorKindOf(runErr)), errorDetail(runErr), true
		case commitErr != nil:
			health, detail, failed = larksyncwire.HealthFailing, errorDetail(commitErr), true
		case len(errs) > 0:
			worst := ""
			for _, e := range errs {
				if severityOf(e.Kind) > severityOf(worst) {
					worst = e.Kind
					detail = strings.TrimSpace(e.Resource + " " + e.Kind + " " + e.Detail)
				}
			}
			health = healthOf(worst)
		}
		if b.Health == larksyncwire.HealthNeedsReauth && runErr != nil && health != larksyncwire.HealthNeedsReauth {
			health, detail = larksyncwire.HealthNeedsReauth, extauth.PreserveReauthError(b.LastError, detail, runErr)
		}
		o := runOutcome{at: now, code: syncHealthCode(health), partial: res.Partial}
		if failed {
			o.failed = []string{stepRun}
		} else {
			o.completed = append([]string{stepRun}, res.Completed...)
			for _, e := range errs {
				o.failed = append(o.failed, e.Resource)
			}
		}
		b.observe(imOnly, st.effectiveTier(*b) == larksyncwire.TierFull, o)
		if imOnly && health == larksyncwire.HealthOK && b.Health == larksyncwire.HealthScopeMissing {
			// Keep a full run's missing-scope status (e.g. Drive/Wiki) until the next full run clears it.
		} else {
			b.Health, b.LastError = health, cutUTF8(detail, 300)
		}
		if runErr == nil && commitErr == nil {
			b.SkippedScopes = skipped
			b.UnreadableChats = mergeUnreadableChats(b.UnreadableChats, unreadable, res.Cursors)
			if !imOnly {
				b.LastMessages, b.LastDocs = len(res.Messages), len(res.Docs)
			} else if len(res.Messages) > 0 || len(res.Docs) > 0 {
				b.LastRunAt = now
				b.LastMessages, b.LastDocs = len(res.Messages), len(res.Docs)
			}
		}
		switch {
		case failed:
			b.Failures++
			wait := failSoon
			if b.Failures >= 3 {
				wait = failBackoff[min(b.Failures-3, len(failBackoff)-1)]
			}
			if imOnly {
				b.NextIMRunAt = now.Add(wait)
			} else {
				b.NextRunAt = now.Add(wait)
				b.NextIMRunAt = b.NextRunAt
			}
		case health == larksyncwire.HealthRateLimited:
			b.Failures = 0
			if imOnly {
				b.NextIMRunAt = now.Add(partialNext)
			} else {
				b.NextRunAt = now.Add(partialNext)
				b.NextIMRunAt = b.NextRunAt
			}
		case res.Partial:
			b.Failures = 0
			if imOnly {
				if progress && health != larksyncwire.HealthScopeMissing {
					b.NextIMRunAt = now.Add(imEvery)
				} else {
					b.NextIMRunAt = now.Add(partialNext)
				}
			} else {
				b.NextRunAt = now.Add(partialNext)
				b.NextIMRunAt = b.NextRunAt
				if progress && health == larksyncwire.HealthOK {
					b.NextIMRunAt = now.Add(imEvery) // a backlog can take many full runs: new messages do not wait for it
				}
			}
		default:
			b.Failures = 0
			if imOnly {
				if health == larksyncwire.HealthScopeMissing {
					b.NextIMRunAt = now.Add(partialNext)
				} else {
					b.NextIMRunAt = now.Add(imEvery)
				}
			} else {
				b.NextRunAt = nextSlot(now, st.scheduleHour(), key)
				b.NextIMRunAt = now.Add(imEvery)
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, errNoBinding) {
		s.host.Logf("lark sync: %s: keep the run: %v", key, err)
	}
	return errors.Is(err, errNoBinding)
}

// splitScopeGaps separates a run's scope gaps (one kind of document refused for a missing scope, isScopeGap) from its
// errors: the gaps become the tier's scopes they name, in tier order, and never reach the binding's health. A gap
// naming no scope of the tier stays an error, so a refusal is never dropped unexplained.
func splitScopeGaps(tier string, granted []string, all []larksyncwire.ResourceError) (errs []larksyncwire.ResourceError, skipped []string) {
	named := map[string]bool{}
	for _, e := range all {
		if isScopeGap(e) {
			if found := larksyncwire.MissingScopesFromError(tier, e.Detail, granted); len(found) > 0 {
				for _, sc := range found {
					named[sc] = true
				}
				continue
			}
		}
		errs = append(errs, e)
	}
	for _, sc := range larksyncwire.ScopesFor(tier) {
		if named[sc] {
			skipped = append(skipped, sc)
		}
	}
	return errs, skipped
}

// unreadableChatsMost caps a binding's UnreadableChats.
const unreadableChatsMost = 50

// unreadableChat is a chat the sync passes over because the platform never hands out its messages.
type unreadableChat struct {
	ChatID string `json:"chat_id"`
	Name   string `json:"name,omitempty"`
}

// splitUnreadable separates a run's unreadable resources (ErrKindUnreadable: content the platform never hands out,
// such as a group chat in restricted mode) from its errors: they are skipped, not failed, so they never reach the
// binding's health.
func splitUnreadable(all []larksyncwire.ResourceError) (errs, unreadable []larksyncwire.ResourceError) {
	for _, e := range all {
		if e.Kind == larksyncwire.ErrKindUnreadable {
			unreadable = append(unreadable, e)
			continue
		}
		errs = append(errs, e)
	}
	return errs, unreadable
}

// mergeUnreadableChats is a binding's UnreadableChats after a run: the chats it found unreadable join (or refresh their
// name), and a chat the run read (its cursor moved) leaves. Chats a run did not reach (budget, IM rotation) stay. The
// list keeps the latest unreadableChatsMost.
func mergeUnreadableChats(prev []unreadableChat, found []larksyncwire.ResourceError, cursors map[string]string) []unreadableChat {
	var out []unreadableChat
	for _, c := range prev {
		if _, read := cursors[chatResourceStem+c.ChatID]; !read {
			out = append(out, c)
		}
	}
	for _, e := range found {
		id, ok := strings.CutPrefix(e.Resource, chatResourceStem)
		if !ok || id == "" {
			continue
		}
		c := unreadableChat{ChatID: id, Name: e.Name}
		if i := slices.IndexFunc(out, func(o unreadableChat) bool { return o.ChatID == id }); i >= 0 {
			if c.Name == "" {
				c.Name = out[i].Name
			}
			out = slices.Delete(out, i, i+1)
		}
		out = append(out, c)
	}
	if len(out) > unreadableChatsMost {
		out = out[len(out)-unreadableChatsMost:]
	}
	return out
}

// healthOf is the health an error kind leaves a binding in.
func healthOf(kind string) string {
	switch kind {
	case "":
		return larksyncwire.HealthOK
	case larksyncwire.ErrKindAuth, larksyncwire.ErrKindInvalidGrant:
		return larksyncwire.HealthNeedsReauth
	case larksyncwire.ErrKindScope:
		return larksyncwire.HealthScopeMissing
	case larksyncwire.ErrKindRateLimited:
		return larksyncwire.HealthRateLimited
	default:
		return larksyncwire.HealthFailing
	}
}

// severityOf orders error kinds by what the owner must do about them: authorize again, then approve a scope,
// then wait.
func severityOf(kind string) int {
	switch kind {
	case "":
		return 0
	case larksyncwire.ErrKindAuth, larksyncwire.ErrKindInvalidGrant:
		return 4
	case larksyncwire.ErrKindScope:
		return 3
	case larksyncwire.ErrKindRateLimited:
		return 1
	default:
		return 2
	}
}

// nextSlot is a binding's next daily run after now: hour o'clock in now's time zone, at a minute of its own
// (spread from its key, so bindings do not all start at once).
func nextSlot(now time.Time, hour int, key string) time.Time {
	f := fnv.New32a()
	_, _ = f.Write([]byte(key))
	minute := int(f.Sum32() % 60)
	slot := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())
	for !slot.After(now) {
		slot = slot.AddDate(0, 0, 1)
	}
	return slot
}

// isDue says whether b is due for a full daily run at now.
func isDue(b syncBinding, now time.Time) bool {
	return b.Enabled && b.authorized() && b.Health != larksyncwire.HealthNeedsReauth && !now.Before(b.NextRunAt)
}

// isIMDue says whether b is due for a lightweight 15-minute IM incremental run at now. Only chat-enabled
// (TierFull) bindings that have completed at least one full run participate; failure/rate-limit backoff is respected.
func isIMDue(b syncBinding, fallbackTier string, now time.Time) bool {
	if !b.Enabled || !b.authorized() || b.Health == larksyncwire.HealthNeedsReauth {
		return false
	}
	tier := b.Tier
	if !larksyncwire.ValidTier(tier) {
		tier = fallbackTier
	}
	if tier != larksyncwire.TierFull {
		return false
	}
	if b.LastRunAt.IsZero() {
		return false
	}
	if b.NextIMRunAt.IsZero() {
		if b.Failures > 0 {
			return false
		}
		return !now.Before(b.LastRunAt.Add(imEvery))
	}
	return !now.Before(b.NextIMRunAt)
}

// Loop is the scheduler: every tickEvery it runs the due bindings, reminds of authorizations that end
// soon and prunes the outbox. A member hub and a hub without the database run none.
func (s *Service) Loop(ctx context.Context) {
	if !s.available() {
		return
	}
	tick := s.tick
	if tick == nil {
		t := time.NewTicker(tickEvery)
		defer t.Stop()
		tick = t.C
	}
	s.tickOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			s.tickOnce(ctx)
		}
	}
}

// tickOnce is one look of the scheduler; it returns once the runs it started are over.
func (s *Service) tickOnce(ctx context.Context) {
	if s.host.IsMember() || ctx.Err() != nil {
		return
	}
	now := s.clock()
	if store := s.host.SyncStore(); store != nil && (s.lastPrune.IsZero() || now.Sub(s.lastPrune) >= pruneEvery) {
		if n, err := store.PruneLarkSyncOutbox(ctx, now.Add(-outboxKeep)); err != nil {
			s.host.Logf("lark sync: prune: %v", err)
		} else {
			s.lastPrune = now
			if n > 0 {
				s.host.Logf("lark sync: pruned %d outbox rows", n)
			}
		}
	}
	s.remind(ctx)
	st, err := s.load(ctx)
	if err != nil {
		return
	}
	type dueRun struct {
		key, mode string
	}
	var due []dueRun
	imPoll := st.imPollEnabled()
	for _, b := range st.bindings {
		if isDue(b, now) {
			due = append(due, dueRun{key: b.Key, mode: larksyncwire.ModeFull})
		} else if imPoll && isIMDue(b, st.tierOf(b.BotID), now) {
			due = append(due, dueRun{key: b.Key, mode: larksyncwire.ModeIM})
		}
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, parallelRuns)
	for _, item := range due {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			if err := s.runMode(ctx, item.key, item.mode); err != nil && !errors.Is(err, errRunning) {
				s.host.Logf("lark sync: %s: %v", item.key, err)
			}
		}()
	}
	wg.Wait()
}

// daysLeft is how many days (rounded up) b's authorization has left at now.
func daysLeft(b syncBinding, now time.Time) int {
	return int(math.Ceil(b.authEnds().Sub(now).Hours() / 24))
}

// remind tells the owner, once each at 14, 7 and 1 days before, that a binding's authorization ends; an
// authorization that ended leaves the binding needs_reauth.
func (s *Service) remind(ctx context.Context) {
	now := s.clock()
	type item struct {
		key, label string
		days       int
	}
	var tell []item
	_, err := s.change(ctx, func(st *syncState) error {
		// Authorizations started on the page and never finished are dropped once they ran out (their sealed
		// verifier or device code with them).
		st.bindings = slices.DeleteFunc(st.bindings, func(b syncBinding) bool {
			if !b.pending() {
				return false
			}
			if !b.AuthExpiresAt.IsZero() {
				return now.After(b.AuthExpiresAt.Add(staleAuth - authFor))
			}
			return now.After(b.AuthStartedAt.Add(staleAuth))
		})
		for i := range st.bindings {
			b := &st.bindings[i]
			if !b.authorized() || b.Health == larksyncwire.HealthNeedsReauth {
				continue
			}
			if end := b.authEnds(); !b.RemindedFor.Equal(end) {
				b.RemindedDays, b.RemindedFor = nil, end
			}
			days := daysLeft(*b, now)
			if days <= 0 {
				b.Health, b.LastError = larksyncwire.HealthNeedsReauth, "authorization ended"
				b.FullSync = b.FullSync.Observe(now, 0, connectorwire.SyncReadLoginRefused)
				continue
			}
			fresh := false
			for _, th := range reauthReminders {
				if days <= th && !slices.Contains(b.RemindedDays, th) {
					b.RemindedDays = append(b.RemindedDays, th)
					fresh = true
				}
			}
			// A binding whose daily sync is off (one a meeting's authorization made, say) is not the sync's to remind of.
			if fresh && b.Enabled {
				label := b.Label
				if a := st.account(b.AccountID); label == "" && a != nil {
					label = textfmt.FirstNonEmpty(a.Label, a.Name)
				}
				tell = append(tell, item{b.Key, label, days})
			}
		}
		return nil
	})
	if err != nil {
		return
	}
	for _, r := range tell {
		args := i18n.Args{"label": r.label, "count": r.days}
		s.host.PushLocalized(func(l i18n.Lang) map[string]any {
			return map[string]any{
				"aps": map[string]any{"alert": map[string]any{
					"title": i18n.T(l, "hub-larksync.reauth_title", args),
					"body":  i18n.T(l, "hub-larksync.reauth_body", args),
				}, "thread-id": "lark_sync", "interruption-level": "passive"},
				"lark_sync": map[string]any{"binding": r.key, "reauth_due_days": r.days},
			}
		}, "lark_sync.reauth."+r.key)
	}
}
