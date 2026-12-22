package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxDetailCacheEntries = 256
	settingsCheckBudget   = 8 * time.Second
	defaultCollectBytes   = 16 * 1024 * 1024
)

var errAuthEpochChanged = errors.New("authorization scope changed or was revoked during in-flight request")

type collectedKey struct {
	scopeFP string
	epoch   uint64
	id      int64
}

type app struct {
	allowLoopbackHTTP bool
	customHTTP        *http.Client
	baseBackoff       time.Duration
	maxBackoff        time.Duration
	minEmptyPoll      time.Duration
	collectByteBudget int
	sleepFn           func(context.Context, time.Duration) bool
	bpWaitFn          func(context.Context, time.Duration, <-chan struct{}) (bool, bool)
	nowFn             func() time.Time

	watchWG              sync.WaitGroup
	mu                   sync.RWMutex
	authEpochAtomic      atomic.Uint64
	authEpoch            uint64
	authCtx              context.Context
	authCancel           context.CancelFunc
	metaSeqCounter       uint64
	appliedMetaSeq       uint64
	hub                  *ext.Hub
	dataDir              string
	cfg                  normalizedConfig
	triageRules          string
	client               *hpcClient
	store                *stateStore
	me                   *meData
	hasMailboxRead       bool
	ownedMailboxes       []mailbox
	sharedMailboxes      []mailbox
	policy               isolationPolicy
	scopeFP              string
	missingMailRead      bool
	missingIsolationPerm bool
	lastErr              error
	lastOK               time.Time
	lastEvent            time.Time
	detailCache          map[string]messageDetail
	detailOrder          []string

	// Pure in-memory published Inbox snapshot read by connector.inbox.collect with zero I/O.
	publishedReady       bool
	publishedEpoch       uint64
	publishedMetaSeq     uint64
	publishedScopeFP     string
	publishedPolicy      isolationPolicy
	publishedPending     []storedInboxEntry
	publishedHistory     []storedInboxEntry
	publishedRecoverySum recoveryStatusSummary
	publishedErr         error
	collectedInMem       map[collectedKey]struct{}
	pendingAnchorID      int64
	historyAnchorID      int64
	historyWaitStreak    int
	collectWakeCh        chan struct{}
	// Optional test hook invoked mid-assembly in collectInbox before the final commit lock.
	collectMidHook func()
	// Optional test hooks invoked after initial validation/assembly and before final epoch checks.
	statusPreFinalizeHook    func()
	mailboxesPreFinalizeHook func()
}

type appSnapshot struct {
	authEpoch       uint64
	metaSeq         uint64
	authCtx         context.Context
	hub             *ext.Hub
	dataDir         string
	cfg             normalizedConfig
	triageRules     string
	client          *hpcClient
	store           *stateStore
	me              *meData
	hasMailboxRead  bool
	ownedMailboxes  []mailbox
	sharedMailboxes []mailbox
	policy          isolationPolicy
	scopeFP         string
}

func newApp(allowLoopbackHTTP bool, customHTTP *http.Client) *app {
	authCtx, authCancel := context.WithCancel(context.Background())
	a := &app{
		allowLoopbackHTTP: allowLoopbackHTTP,
		customHTTP:        customHTTP,
		baseBackoff:       2 * time.Second,
		maxBackoff:        60 * time.Second,
		minEmptyPoll:      time.Second,
		collectByteBudget: defaultCollectBytes,
		sleepFn:           sleepContext,
		nowFn:             func() time.Time { return time.Now().UTC() },
		authEpoch:         1,
		authCtx:           authCtx,
		authCancel:        authCancel,
		client:            newHPCClient("", "", customHTTP),
		detailCache:       make(map[string]messageDetail),
		collectedInMem:    make(map[collectedKey]struct{}),
		collectWakeCh:     make(chan struct{}, 1),
	}
	a.authEpochAtomic.Store(a.authEpoch)
	return a
}

func (a *app) program() ext.Program {
	conn := ext.Methods{
		"manifest": ext.Method(func(ctx context.Context, p wire.ConnectorParams) (wire.ConnectorManifest, error) {
			return wire.ConnectorManifest{
				Protocol:     2,
				ID:           connectorID,
				Name:         "HPC Mail",
				Capabilities: []string{"status", "tools", "catalog", "events", "inbox", "fallback"},
				Hosts:        []string{},
				AgentTools: []string{
					"hpcmail_status",
					"hpcmail_list_mailboxes",
					"hpcmail_list_messages",
					"hpcmail_search_messages",
					"hpcmail_read_message",
					"hpcmail_download_attachment",
				},
				PollSeconds: 120,
				Kinds:       []string{kindMailMessage, kindMailVerification},
			}, nil
		}),
		"status": ext.Method(func(ctx context.Context, p wire.ConnectorParams) (wire.ConnectorStatus, error) {
			return a.connectorStatus(), nil
		}),
		"tools.list": ext.Method(func(ctx context.Context, p wire.ConnectorParams) (map[string]any, error) {
			return map[string]any{"tools": wireReadTools()}, nil
		}),
		"tools.call": ext.Method(func(ctx context.Context, p wire.ConnectorCallParams) (wire.ConnectorCallResult, error) {
			ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			text, err := a.callTool(ctx, p.Name, p.Args)
			if err != nil {
				return wire.ConnectorCallResult{}, sanitizeToolError(err, a.currentAPIKey())
			}
			return wire.ConnectorCallResult{Text: text}, nil
		}),
		"catalog.list": ext.Method(func(ctx context.Context, p wire.ConnectorParams) (wire.ConnectorCatalog, error) {
			return a.wireCatalog(), nil
		}),
		"catalog.call": ext.Method(func(ctx context.Context, p wire.ConnectorCatalogCallParams) (wire.ConnectorCallResult, error) {
			ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			res, err := a.callCatalog(ctx, p)
			if err != nil {
				return wire.ConnectorCallResult{}, sanitizeToolError(err, a.currentAPIKey())
			}
			return res, nil
		}),
		"inbox.collect": ext.Method(func(ctx context.Context, p wire.ConnectorParams) (map[string]any, error) {
			things, err := a.collectInbox(ctx)
			if err != nil {
				return nil, sanitizeToolError(err, a.currentAPIKey())
			}
			return map[string]any{"things": things}, nil
		}),
		"inbox.reply": ext.Method(func(ctx context.Context, p wire.ConnectorInboxReply) (ext.Empty, error) {
			return ext.Empty{}, errReadOnlyInbox
		}),
	}

	return ext.Program{
		ID:       "hpc-mail",
		Version:  version,
		Manifest: manifest,
		Init:     a.init,
		Namespaces: map[string]ext.Handler{
			ext.ConnectorNamespace: conn.For(connectorID),
			"settings":             a.settingsNamespace,
		},
	}
}

func (a *app) currentAPIKey() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.client == nil {
		return ""
	}
	return a.client.apiKey
}

func sanitizeToolError(err error, apiKey string) error {
	if err == nil {
		return nil
	}
	var extErr *ext.Error
	if errors.As(err, &extErr) {
		return &ext.Error{
			Code:    redactSecrets(extErr.Code, apiKey),
			Message: clipText(redactSecrets(extErr.Message, apiKey), 400),
		}
	}
	if errors.Is(err, errAuthEpochChanged) {
		return &ext.Error{
			Code:    "forbidden",
			Message: clipText(redactSecrets(err.Error(), apiKey), 400),
		}
	}
	return errors.New(clipText(redactSecrets(err.Error(), apiKey), 400))
}

func (a *app) init(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	var rawCfg config
	if in != nil {
		if err := in.Config(&rawCfg); err != nil {
			return nil, fmt.Errorf("invalid hpc-mail configuration: %w", err)
		}
	}
	norm, err := rawCfg.normalize(a.allowLoopbackHTTP)
	if err != nil {
		return nil, err
	}

	var apiKey string
	if in != nil && strings.TrimSpace(in.Secrets["api_key"]) != "" {
		validatedKey, err := validateAPIKey(in.Secrets["api_key"])
		if err != nil {
			return nil, errors.New(redactSecrets(err.Error(), in.Secrets["api_key"]))
		}
		apiKey = validatedKey
	}

	dataDir := ""
	if in != nil {
		dataDir = in.Info().DataDir
	}
	store, err := openStateStore(dataDir)
	if err != nil {
		return nil, err
	}

	var rules string
	if in != nil {
		rules = pluginkit.TriageRules(in.InitializeParams.Config)
	}
	policy := newIsolationPolicy(norm, nil, false, nil, nil)
	scopeFP := ""
	if norm.BaseURL != "" && apiKey != "" {
		scopeFP = accountScopeFingerprint(norm.BaseURL, nil, apiKey, policy)
	}

	a.mu.Lock()
	a.bumpAuthEpochLocked()
	a.metaSeqCounter = 0
	a.appliedMetaSeq = 0
	a.hub = hub
	a.dataDir = dataDir
	a.cfg = norm
	a.triageRules = rules
	a.client = newHPCClient(norm.BaseURL, apiKey, a.customHTTP)
	a.store = store
	a.policy = policy
	a.scopeFP = scopeFP
	a.me = nil
	a.hasMailboxRead = false
	a.ownedMailboxes = nil
	a.sharedMailboxes = nil
	a.missingMailRead = false
	a.missingIsolationPerm = false
	a.lastErr = nil
	a.detailCache = make(map[string]messageDetail)
	a.detailOrder = nil
	a.publishedReady = false
	a.publishedEpoch = 0
	a.publishedMetaSeq = 0
	a.publishedScopeFP = ""
	a.publishedPolicy = isolationPolicy{}
	a.publishedPending = nil
	a.publishedHistory = nil
	a.publishedRecoverySum = recoveryStatusSummary{}
	a.publishedErr = nil
	a.collectedInMem = make(map[collectedKey]struct{})
	a.pendingAnchorID = 0
	a.historyAnchorID = 0
	a.historyWaitStreak = 0
	a.mu.Unlock()

	if norm.BaseURL != "" && apiKey != "" && ctx != nil {
		a.watchWG.Add(1)
		go func() {
			defer a.watchWG.Done()
			a.watchLoop(ctx)
		}()
	}
	return nil, nil
}

func (a *app) waitWatchLoopDone() {
	a.watchWG.Wait()
}

func (a *app) snapshotLocked() appSnapshot {
	return appSnapshot{
		authEpoch:       a.authEpoch,
		metaSeq:         a.appliedMetaSeq,
		authCtx:         a.authCtx,
		hub:             a.hub,
		dataDir:         a.dataDir,
		cfg:             a.cfg,
		triageRules:     a.triageRules,
		client:          a.client,
		store:           a.store,
		me:              a.me,
		hasMailboxRead:  a.hasMailboxRead,
		ownedMailboxes:  a.ownedMailboxes,
		sharedMailboxes: a.sharedMailboxes,
		policy:          a.policy,
		scopeFP:         a.scopeFP,
	}
}

func (a *app) snapshot() appSnapshot {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.snapshotLocked()
}

func (a *app) bumpAuthEpochLocked() {
	a.authEpoch++
	a.authEpochAtomic.Store(a.authEpoch)
	if a.authCancel != nil {
		a.authCancel()
	}
	a.authCtx, a.authCancel = context.WithCancel(context.Background())
}

func (a *app) currentAuthEpoch() uint64 {
	return a.authEpochAtomic.Load()
}

func (a *app) beginMetaRefresh() (epoch uint64, metaSeq uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.authCtx == nil {
		a.authCtx, a.authCancel = context.WithCancel(context.Background())
	}
	if a.authEpoch == 0 {
		a.authEpoch = 1
		a.authEpochAtomic.Store(1)
	}
	a.metaSeqCounter++
	return a.authEpoch, a.metaSeqCounter
}

func mailboxesRemoved(prev, next []mailbox) bool {
	if len(prev) == 0 {
		return false
	}
	nextSet := make(map[string]struct{}, len(next))
	for _, m := range next {
		addr := strings.ToLower(strings.TrimSpace(m.Address))
		if addr != "" {
			nextSet[addr] = struct{}{}
		}
	}
	for _, m := range prev {
		addr := strings.ToLower(strings.TrimSpace(m.Address))
		if addr == "" {
			continue
		}
		if _, ok := nextSet[addr]; !ok {
			return true
		}
	}
	return false
}

// authorizationChangedLocked returns true when scopes, restrictions, or previously visible mailboxes shrank or changed,
// while leaving authEpoch and active long-polls untouched when authorization is unchanged.
// Lock hierarchy invariant: store.mu may acquire a.mu.RLock via BeforeCommit, whereas a.mu NEVER acquires store.mu.
func (a *app) authorizationChangedLocked(hasMailboxRead bool, owned, shared []mailbox, policy isolationPolicy, scopeFP string) bool {
	if a.me == nil {
		return false
	}
	if a.scopeFP != scopeFP || a.hasMailboxRead != hasMailboxRead || a.policy.IncludeShared != policy.IncludeShared {
		return true
	}
	if mailboxesRemoved(a.ownedMailboxes, owned) {
		return true
	}
	if policy.IncludeShared && mailboxesRemoved(a.sharedMailboxes, shared) {
		return true
	}
	return false
}

func (a *app) updateAccountState(expectedEpoch, metaSeq uint64, me *meData, hasMailboxRead bool, owned, shared []mailbox, policy isolationPolicy, scopeFP string) (newEpoch uint64, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.authEpoch != expectedEpoch || metaSeq < a.appliedMetaSeq {
		return a.authEpoch, false
	}
	if a.authorizationChangedLocked(hasMailboxRead, owned, shared, policy, scopeFP) {
		a.bumpAuthEpochLocked()
		a.detailCache = make(map[string]messageDetail)
		a.detailOrder = nil
		a.publishedReady = false
		a.publishedEpoch = 0
		a.publishedMetaSeq = 0
		a.publishedScopeFP = ""
		a.publishedPolicy = isolationPolicy{}
		a.publishedPending = nil
		a.publishedHistory = nil
		a.publishedRecoverySum = recoveryStatusSummary{}
		a.publishedErr = nil
		a.collectedInMem = make(map[collectedKey]struct{})
		a.pendingAnchorID = 0
		a.historyAnchorID = 0
		a.historyWaitStreak = 0
	}
	a.appliedMetaSeq = metaSeq
	a.me = me
	a.hasMailboxRead = hasMailboxRead
	a.ownedMailboxes = owned
	a.sharedMailboxes = shared
	a.policy = policy
	a.scopeFP = scopeFP
	return a.authEpoch, true
}

func (a *app) clearAccountAuthWithStatusLocked(revokeErr error, missingMailRead, missingIsolationPerm bool) {
	a.bumpAuthEpochLocked()
	a.me = nil
	a.hasMailboxRead = false
	a.ownedMailboxes = nil
	a.sharedMailboxes = nil
	a.policy = isolationPolicy{}
	a.scopeFP = ""
	a.detailCache = make(map[string]messageDetail)
	a.detailOrder = nil
	a.publishedReady = false
	a.publishedEpoch = 0
	a.publishedMetaSeq = 0
	a.publishedScopeFP = ""
	a.publishedPending = nil
	a.publishedHistory = nil
	a.publishedRecoverySum = recoveryStatusSummary{}
	a.publishedPolicy = isolationPolicy{}
	a.publishedErr = revokeErr
	if revokeErr != nil {
		a.lastErr = revokeErr
		a.missingMailRead = missingMailRead
		a.missingIsolationPerm = missingIsolationPerm
	}
	a.collectedInMem = make(map[collectedKey]struct{})
	a.pendingAnchorID = 0
	a.historyAnchorID = 0
	a.historyWaitStreak = 0
}

func (a *app) clearAccountAuthLocked(revokeErr error) {
	a.clearAccountAuthWithStatusLocked(revokeErr, false, false)
}

func (a *app) clearAccountAuth(revokeErr error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.clearAccountAuthLocked(revokeErr)
}

func (a *app) clearAccountAuthIfCurrent(expectedEpoch, metaSeq uint64, revokeErr error) bool {
	return a.clearAccountAuthStatusIfCurrent(expectedEpoch, metaSeq, revokeErr, false, false)
}

func (a *app) clearAccountAuthStatusIfCurrent(expectedEpoch, metaSeq uint64, revokeErr error, missingMailRead, missingIsolationPerm bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.authEpoch != expectedEpoch || metaSeq < a.appliedMetaSeq {
		return false
	}
	a.appliedMetaSeq = metaSeq
	a.clearAccountAuthWithStatusLocked(revokeErr, missingMailRead, missingIsolationPerm)
	return true
}

func (a *app) clearAccountAuthIfEpochCurrent(expectedEpoch uint64, revokeErr error) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.authEpoch != expectedEpoch {
		return false
	}
	a.clearAccountAuthLocked(revokeErr)
	return true
}

func (a *app) signalCollectWakeup() {
	if a.collectWakeCh == nil {
		return
	}
	select {
	case a.collectWakeCh <- struct{}{}:
	default:
	}
}

func (a *app) currentAuthBarrierError() error {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.publishedErr != nil {
		return a.publishedErr
	}
	return errAuthEpochChanged
}

func mergeEpochContext(parent, authCtx context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	if authCtx == nil {
		return context.WithCancel(parent)
	}
	merged, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(authCtx, cancel)
	return merged, func() {
		stop()
		cancel()
	}
}

func (a *app) epochContext(parent context.Context, expectedEpoch uint64) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	a.mu.RLock()
	activeEpoch := a.authEpoch
	authCtx := a.authCtx
	a.mu.RUnlock()
	if activeEpoch != expectedEpoch || authCtx == nil {
		cctx, cancel := context.WithCancel(parent)
		cancel()
		return cctx, cancel
	}
	return mergeEpochContext(parent, authCtx)
}

func (a *app) requireEpochSnapshot(expectedEpoch uint64) (appSnapshot, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.authEpoch != expectedEpoch || a.client == nil || !a.client.configured() || !a.policy.canDetermineScope() {
		if a.publishedErr != nil {
			return appSnapshot{}, a.publishedErr
		}
		return appSnapshot{}, errAuthEpochChanged
	}
	return a.snapshotLocked(), nil
}

// epochCommitFinalizer validates authorization and executes commit (disk rename + in-memory publish or attachment
// replace) under one a.mu.RLock critical section so concurrent revocations cannot squeeze between check and rename.
// Lock order invariant: store.mu (when present) -> a.mu.RLock; commit itself must never acquire a.mu recursively.
func (a *app) epochCommitFinalizer(expectedEpoch uint64, expectedScopeFP string) func(func() error) error {
	return func(commit func() error) error {
		a.mu.RLock()
		defer a.mu.RUnlock()
		if a.authEpoch != expectedEpoch || a.scopeFP != expectedScopeFP || a.client == nil || !a.client.configured() || !a.policy.canDetermineScope() {
			if a.publishedErr != nil {
				return a.publishedErr
			}
			return errAuthEpochChanged
		}
		if commit == nil {
			return nil
		}
		return commit()
	}
}

func (a *app) commitSync(snap appSnapshot, c syncCommit) (int, error) {
	if snap.store == nil || snap.scopeFP == "" {
		return 0, errors.New("state store not initialized")
	}
	if c.ActiveAllows == nil {
		c.ActiveAllows = snap.policy.allowsAddress
	}
	c.Finalize = a.epochCommitFinalizer(snap.authEpoch, snap.scopeFP)
	return snap.store.commitSyncProgress(snap.scopeFP, c)
}

func (a *app) promoteCollected(snap appSnapshot, collectedIDs []int64, now time.Time) error {
	if snap.store == nil || snap.scopeFP == "" || len(collectedIDs) == 0 {
		return nil
	}
	return snap.store.promoteCollectedPendingWithGuard(snap.scopeFP, collectedIDs, now, a.epochCommitFinalizer(snap.authEpoch, snap.scopeFP))
}

func (a *app) reconcilePending(snap appSnapshot, now time.Time) error {
	if snap.store == nil || snap.scopeFP == "" {
		return nil
	}
	budget := a.collectByteBudget
	if budget <= 0 {
		budget = defaultCollectBytes
	}
	return snap.store.reconcilePendingOwnership(snap.scopeFP, snap.policy.allowsAddress, now, budget, snap.triageRules, a.epochCommitFinalizer(snap.authEpoch, snap.scopeFP))
}

func (a *app) publishInboxFromStore(expectedEpoch uint64, now time.Time) {
	snap, err := a.requireEpochSnapshot(expectedEpoch)
	if err != nil || snap.store == nil || snap.scopeFP == "" || !snap.policy.canDetermineScope() {
		return
	}
	pending, history := snap.store.listReplayableSplit(snap.scopeFP, now)
	sc := snap.store.snapshot(snap.scopeFP)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.authEpoch != expectedEpoch || a.scopeFP != snap.scopeFP || a.client == nil || !a.client.configured() || !a.policy.canDetermineScope() {
		return
	}
	a.publishedReady = true
	a.publishedEpoch = expectedEpoch
	a.publishedMetaSeq = a.appliedMetaSeq
	a.publishedScopeFP = snap.scopeFP
	a.publishedPolicy = snap.policy
	a.publishedPending = pending
	a.publishedHistory = history
	a.publishedRecoverySum = summarizeRecoveryStatus(sc, snap.policy.allowsAddress)
	a.publishedErr = nil
	if len(pending) == 0 {
		a.pendingAnchorID = 0
	}
	if len(history) == 0 {
		a.historyAnchorID = 0
		a.historyWaitStreak = 0
	}
}

func (a *app) peekCollectedInMem(expectedEpoch uint64, scopeFP string) []int64 {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.authEpoch != expectedEpoch || a.scopeFP != scopeFP || len(a.collectedInMem) == 0 {
		return nil
	}
	var out []int64
	for k := range a.collectedInMem {
		if k.scopeFP == scopeFP && k.epoch == expectedEpoch {
			out = append(out, k.id)
		}
	}
	return out
}

func (a *app) clearCollectedInMem(expectedEpoch uint64, scopeFP string, ids []int64) {
	if len(ids) == 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, id := range ids {
		delete(a.collectedInMem, collectedKey{scopeFP: scopeFP, epoch: expectedEpoch, id: id})
	}
}

// promoteCollectedAndClear peeks collectedInMem IDs for (epoch, scopeFP), persists promotion to InboxItems
// atomically, and only clears collectedInMem entries once persistence succeeds so disk failures retry safely.
func (a *app) promoteCollectedAndClear(snap appSnapshot, now time.Time) error {
	collected := a.peekCollectedInMem(snap.authEpoch, snap.scopeFP)
	if len(collected) == 0 {
		return nil
	}
	if err := a.promoteCollected(snap, collected, now); err != nil {
		return err
	}
	a.clearCollectedInMem(snap.authEpoch, snap.scopeFP, collected)
	return nil
}

func (a *app) nowUTC() time.Time {
	if a.nowFn != nil {
		return a.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (a *app) recordStatusErrorForEpoch(expectedEpoch uint64, err error, missingMailRead, missingIsolationPerm bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.authEpoch != expectedEpoch {
		return
	}
	a.lastErr = err
	a.missingMailRead = missingMailRead
	a.missingIsolationPerm = missingIsolationPerm
}

func (a *app) recordStatusOKForEpoch(expectedEpoch uint64, now time.Time, eventObserved bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.authEpoch != expectedEpoch {
		return
	}
	a.lastErr = nil
	a.missingMailRead = false
	a.missingIsolationPerm = false
	a.lastOK = now
	if eventObserved {
		a.lastEvent = now
	}
}

func (a *app) getCachedDetail(expectedEpoch uint64, scopeFP string, id int64) (messageDetail, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.authEpoch != expectedEpoch || a.scopeFP != scopeFP {
		return messageDetail{}, false
	}
	d, ok := a.detailCache[scopeFP+":"+int64String(id)]
	if !ok || !a.policy.allowsAddress(d.Address) {
		return messageDetail{}, false
	}
	return d, true
}

func (a *app) putCachedDetail(expectedEpoch uint64, scopeFP string, d messageDetail) bool {
	key := scopeFP + ":" + int64String(d.ID)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.authEpoch != expectedEpoch || a.scopeFP != scopeFP || !a.policy.allowsAddress(d.Address) {
		return false
	}
	if _, exists := a.detailCache[key]; !exists {
		if len(a.detailOrder) >= maxDetailCacheEntries {
			evict := a.detailOrder[0]
			a.detailOrder = a.detailOrder[1:]
			delete(a.detailCache, evict)
		}
		a.detailOrder = append(a.detailOrder, key)
	}
	a.detailCache[key] = d
	return true
}

func (a *app) connectorStatus() wire.ConnectorStatus {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if !a.client.configured() {
		return wire.ConnectorStatus{
			State: wire.ConnectorStateNotConfigured,
			Error: "Set your HPC Mail HTTPS base_url and read-only hpcm_ API key in extension settings.",
			Guide: []string{
				"Step 1: Save only your HPC Mail HTTPS origin in base_url (for example https://hpc.email) and confirm the extension is running.",
				"Step 2: Save your read-only API key in api_key (requires mail.read, plus mailbox.read whenever include_shared is false). Remove api_key before changing base_url.",
			},
		}
	}

	account := a.cfg.BaseURL
	if a.me != nil && a.me.User.Username != "" {
		account = fmt.Sprintf("%s (%s)", a.me.User.Username, a.cfg.BaseURL)
	}

	st := wire.ConnectorStatus{
		State:     wire.ConnectorStateOk,
		Account:   account,
		LastSync:  a.lastOK,
		LastEvent: a.lastEvent,
	}
	if notices := formatRecoveryNotices(a.publishedRecoverySum); len(notices) > 0 {
		st.Guide = notices
	}
	if a.lastErr == nil {
		return st
	}

	msg := clipText(redactSecrets(a.lastErr.Error(), a.client.apiKey), 240)
	st.Error = msg
	switch {
	case a.missingMailRead:
		st.State = wire.ConnectorStateNoPermission
		st.MissingScopes = []string{"mail.read"}
	case a.missingIsolationPerm:
		st.State = wire.ConnectorStateNoPermission
		st.MissingScopes = []string{"mailbox.read"}
	case errors.Is(a.lastErr, errUnauthorized):
		st.State = wire.ConnectorStateNotSignedIn
	case errors.Is(a.lastErr, errForbidden):
		st.State = wire.ConnectorStateNoPermission
	case isRateLimitErr(a.lastErr):
		st.State = wire.ConnectorStateRateLimited
	default:
		st.State = wire.ConnectorStateError
	}
	return st
}

func isRateLimitErr(err error) bool {
	var rl *rateLimitError
	return errors.As(err, &rl)
}

func (a *app) settingsNamespace(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method != "check" {
		return nil, ext.UnknownMethod("settings." + method)
	}
	var in wire.SettingsCheckParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, &ext.Error{Code: "invalid", Message: "invalid settings parameters"}
		}
	}
	var rawCfg config
	if len(in.Config) > 0 && string(in.Config) != "null" {
		if err := json.Unmarshal(in.Config, &rawCfg); err != nil {
			return wire.SettingsCheckResult{Ok: false, Error: "Unable to parse hpc-mail settings"}, nil
		}
	}
	norm, err := rawCfg.normalize(a.allowLoopbackHTTP)
	if err != nil {
		return wire.SettingsCheckResult{Ok: false, Error: clipText(redactSecrets(err.Error()), 280)}, nil
	}

	rawKey := strings.TrimSpace(in.Secrets["api_key"])
	if rawKey == "" {
		return wire.SettingsCheckResult{Ok: true}, nil
	}
	key, err := validateAPIKey(rawKey)
	if err != nil {
		return wire.SettingsCheckResult{Ok: false, Error: clipText(redactSecrets(err.Error(), rawKey), 280)}, nil
	}
	if norm.BaseURL == "" {
		return wire.SettingsCheckResult{Ok: false, Error: "base_url must be saved first before verifying api_key"}, nil
	}

	httpClient := a.customHTTP
	if httpClient == nil {
		httpClient = ext.SettingsCheckClient(in)
		httpClient.Timeout = settingsCheckBudget
	}
	checkClient := newHPCClient(norm.BaseURL, key, httpClient)
	checkCtx, cancel := context.WithTimeout(ctx, settingsCheckBudget)
	defer cancel()

	me, err := checkClient.getMe(checkCtx)
	if err != nil {
		return wire.SettingsCheckResult{Ok: false, Error: clipText(redactSecrets(err.Error(), key), 280)}, nil
	}
	if !me.Key.hasScope("mail.read") {
		return wire.SettingsCheckResult{Ok: false, Error: "HPC Mail API key lacks the required mail.read scope"}, nil
	}
	return wire.SettingsCheckResult{Ok: true}, nil
}
