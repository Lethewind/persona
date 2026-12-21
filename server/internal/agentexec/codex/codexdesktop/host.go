package codexdesktop

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Driver is the node-free Codex desktop/queue driver. It owns the hold queue,
// queue projection and delivery state-machine decisions; every operation that
// touches the Node's live registries, transcript files, app-server connections
// or session state arrives through Host.
type Driver struct {
	h Host

	mu   sync.Locker
	home string

	codexQueues      QueueTextCache
	codexWithdrawals WithdrawalTracker
	echoes           echoLogFacade
	cx               cardFacade
	codices          RegistryView
	state            DesktopState
}

// Deps are the node-owned collaborators Driver needs. The node package builds
// these from *Node and its micro-packages via NewDeps.
type Deps struct {
	host        Host
	mu          sync.Locker
	home        string
	queues      QueueTextCache
	withdrawals WithdrawalTracker
	echoes      EchoLog
	cards       CardStore
	registry    RegistryView
	state       DesktopState
}

// NewDeps builds the Driver collaborator bundle.
func NewDeps(host Host, mu sync.Locker, home string, queues QueueTextCache, withdrawals WithdrawalTracker, echoes EchoLog, cards CardStore, registry RegistryView, state DesktopState) Deps {
	return Deps{host: host, mu: mu, home: home, queues: queues, withdrawals: withdrawals, echoes: echoes, cards: cards, registry: registry, state: state}
}

// NewDriver builds a Driver bound to the node-owned collaborators.
func NewDriver(d Deps) *Driver {
	if d.mu == nil {
		d.mu = &sync.Mutex{}
	}
	return &Driver{
		h:                d.host,
		mu:               d.mu,
		home:             d.home,
		codexQueues:      d.queues,
		codexWithdrawals: d.withdrawals,
		echoes:           echoLogFacade{inner: d.echoes},
		cx:               cardFacade{inner: d.cards},
		codices:          d.registry,
		state:            d.state,
	}
}

// Host is the narrow port into the Node runtime. Implementations live in the
// node package; the engine never imports node.
type Host interface {
	Logf(format string, args ...any)
	NotifyCodex()
	NotifyEcho(sessionID, clientID string, record EchoRecord)
	NotifySessionsSoon()

	Owner(id string) (Remote, ThreadInfo, error)
	OwnerCtx(ctx context.Context, id string) (Remote, ThreadInfo, error)
	InputTurn(ctx context.Context, id string) (func(), error)
	PaneForRoute(id string, route proto.SessionRouteRef) (string, error)

	LastCodexRow(id string) (proto.Session, bool)
	MetaOf(id string) QuickMeta
	CodexHome() string
	CodexPublicID(home, raw string) string

	CodexBlocked(id string) bool
	SteerBlocked(id string) bool
	DesktopQuestionUnavailable(id string) bool
	NativeQuestionVisible(row proto.Session, own any) bool
	OwnPersonaOf() any
	CodexCardsNow(ctx context.Context, session string) []QuestionCard
	CodexAppHistoryFile(src Source) string
	RefreshCodexAppHistory(session string) error
	CodexSourceArchived(id string, src Source, pass ListPass) bool

	TranscriptFile(id string) (TranscriptFileHandle, error)
	RefreshTranscript(id string, f TranscriptFileHandle) error
	Echoed(id string, f TranscriptFileHandle, items []proto.Item) []proto.Item

	SaveImages(images []proto.Image) ([]string, error)
	Execution() *sessionexec.Directory

	// WithSendTrace/SendTrace carry the per-send client message id through the
	// node-private context key so the unmoved transport still observes it.
	WithSendTrace(ctx context.Context, id string) context.Context
	SendTrace(ctx context.Context) string

	// OnceID reads the relay once id from the node-private context key.
	OnceID(ctx context.Context) assistantwire.RelayOnceID

	// CodexAppPick/ModifyCodexAppPick bridge the node-owned modes map under its
	// own lock. Modify runs the engine merge atomically against the current pick.
	CodexAppPick(id string) (AppPick, bool)
	ModifyCodexAppPick(id string, fn func(AppPick) AppPick)

	// AppModelMeta returns the model's effort descriptor from the node-owned
	// model/list cache (the white-box cache node tests seed directly).
	AppModelMeta(home, model string) (CodexModelEfforts, bool)

	AppThreads(home string) map[string]AppThread
	AppThreadOf(src Source, pass ListPass) (AppThread, bool)
}

// AppPick is the engine view of the phone-set model/effort pick for a Codex App
// chat. Fields stay unexported; NewAppPick builds one and the accessors let the
// node ModifyCodexAppPick implementation persist the engine's merge result.
type AppPick struct {
	model     string
	modelAt   time.Time
	effort    string
	hasEffort bool
	effortAt  time.Time
}

// NewAppPick builds a model/effort pick.
func NewAppPick(model string, modelAt time.Time, effort string, hasEffort bool, effortAt time.Time) AppPick {
	return AppPick{model: model, modelAt: modelAt, effort: effort, hasEffort: hasEffort, effortAt: effortAt}
}

// Model is the selected model id.
func (p AppPick) Model() string { return p.model }

// ModelAt is when the model was set.
func (p AppPick) ModelAt() time.Time { return p.modelAt }

// Effort is the selected reasoning effort.
func (p AppPick) Effort() string { return p.effort }

// HasEffort reports whether an explicit effort is set.
func (p AppPick) HasEffort() bool { return p.hasEffort }

// EffortAt is when the effort was set.
func (p AppPick) EffortAt() time.Time { return p.effortAt }

// Remote is the engine view of a live codex app-server connection.
type Remote interface {
	WireCall(ctx context.Context, method string, params any, out any) error
	HasWire() bool
	Context() context.Context
	SpecHome() string
	ThreadView(id string) (ThreadInfo, bool)
	TurnState(ctx context.Context, id string) (turnID string, paused bool, ok bool)
	// ApplyQueueStart records the optimistic thread-state transition after a
	// successful thread/queue/start (clears interrupted/external-turn, sets working).
	ApplyQueueStart(threadID, turnID string)
}

// ThreadInfo is the engine view of a loaded remote thread. Its fields stay
// unexported; NewThreadInfo builds one for the node bridge.
type ThreadInfo struct {
	id          string
	parent      string
	status      string
	turn        string
	ended       string
	interrupted bool
}

// NewThreadInfo builds a loaded-thread view.
func NewThreadInfo(id, parent, status, turn, ended string, interrupted bool) ThreadInfo {
	return ThreadInfo{id: id, parent: parent, status: status, turn: turn, ended: ended, interrupted: interrupted}
}

// codexRemote is the engine remote connection handle the moved bodies use.
type codexRemote = Remote

// QuickMeta is the small metadata slice the effort/settings and turn paths read.
type QuickMeta struct {
	model      string
	effort     string
	modelAt    time.Time
	effortAt   time.Time
	turnOpen   bool
	turnClosed bool
}

// NewQuickMeta builds the metadata slice.
func NewQuickMeta(model, effort string, modelAt, effortAt time.Time, turnOpen, turnClosed bool) QuickMeta {
	return QuickMeta{model: model, effort: effort, modelAt: modelAt, effortAt: effortAt, turnOpen: turnOpen, turnClosed: turnClosed}
}

// AppThread is one Codex App database row the driver reads. The node bridge
// maps its raw SQLite row onto these exported fields; the engine classifies the
// origin itself via AppThreadOrigin so the node side never recomputes it.
type AppThread struct {
	id             string
	rolloutPath    string
	title          string
	cwd            string
	source         string
	originator     string
	updatedAtMs    int64
	attachedParent string
	threadSource   string
	paginated      bool
	model          string
	effort         string
}

// NewAppThread maps one raw Codex App database row onto the engine DTO.
func NewAppThread(id, rolloutPath, title, cwd, source, originator string, updatedAtMs int64, attachedParent, threadSource string, paginated bool, model, effort string) AppThread {
	return AppThread{id: id, rolloutPath: rolloutPath, title: title, cwd: cwd, source: source, originator: originator, updatedAtMs: updatedAtMs, attachedParent: attachedParent, threadSource: threadSource, paginated: paginated, model: model, effort: effort}
}

// AppStateView is the App's sidebar state joined with its native project
// catalog and thread assignments. Its data fields stay unexported; the node
// bridge builds it with NewAppStateView, and the engine adds the lazy folder
// projection cache on the pointer it receives.
type AppStateView struct {
	unread      map[string]bool
	projectless map[string]bool
	assigned    map[string]string // thread → project id
	projects    map[string]appdb.CodexAppProject
	order       []string // the App's projects in sidebar order
	sidebar     []string // valid sorted thread ids the sidebar lists

	folderOnce  sync.Once
	folderIndex FolderIndex // folder → name/place projection, built once
}

// NewAppStateView builds the data projection a list pass returns.
func NewAppStateView(unread, projectless map[string]bool, assigned map[string]string, projects map[string]appdb.CodexAppProject, order, sidebar []string) *AppStateView {
	return &AppStateView{unread: unread, projectless: projectless, assigned: assigned, projects: projects, order: order, sidebar: sidebar}
}

// ListPass is the per-listing-pass port the node bridge implements. Every
// method returns exported DTOs/values the engine adapts to its internal shape.
type ListPass interface {
	AppThreads(home string) map[string]AppThread
	DirNames(home string) ([]string, error)
	AppState(home string) *AppStateView
	Stat(path string) (os.FileInfo, error)
	PaginatedThreadOf(src Source) (AppThread, bool)
	HistoryLastTurns(home string) map[string]string
	DesktopQueueCLI(home string) string
}

// Question is one question inside a Codex question card. Its fields stay
// unexported; NewQuestion builds one for the node bridge.
type Question struct {
	index    int
	question string
}

// NewQuestion builds one card question.
func NewQuestion(index int, question string) Question {
	return Question{index: index, question: question}
}

// CodexAsk is one open question occurrence the tail reports.
type CodexAsk struct {
	callID string
	at     time.Time
}

// NewCodexAsk builds one open question occurrence.
func NewCodexAsk(callID string, at time.Time) CodexAsk { return CodexAsk{callID: callID, at: at} }

// QuestionTail is the engine view of a codex rollout tail/asks reader. It
// exposes the exact synchronization the answer wait loop needs; the node
// bridge implements it over its *codexTail.
type QuestionTail interface {
	Lock()
	Unlock()
	Read() bool
	OpenQuestions() []CodexAsk
	ExpectReply(msg string)
	ReplySeen() bool
}

// TranscriptFileHandle is the subset of *transcript.File the driver uses.
type TranscriptFileHandle interface {
	LoadedItems() ([]proto.Item, error)
}

// QueueSnapshotFunc lists one queue page snapshot through a remote.
type QueueSnapshotFunc func(remote Remote, threadID string) (texts []string, clientIDs []string, err error)

// QueueAfterFunc is invoked after a queue refresh.
type QueueAfterFunc func(remote Remote, clientIDs []string)

// QueueTextCache is the short-TTL app-server queue text projection.
type QueueTextCache interface {
	Remember(threadID string, texts []string, now time.Time)
	Append(threadID, text string, now time.Time, ttl time.Duration)
	Cached(threadID string, now time.Time, ttl time.Duration) ([]string, bool)
	Refresh(threadID string, remote Remote, snap QueueSnapshotFunc, after QueueAfterFunc)
}

// Candidate is a tracked withdrawn queue candidate.
type Candidate interface {
	SessionID() string
	ClientMsgID() string
	Home() string
	ThreadID() string
	Source() int
}

// WithdrawalTracker tracks queued messages removed before the transcript.
type WithdrawalTracker interface {
	NoteQueued(sessionID, home, threadID, clientID string, source int, now time.Time)
	MarkConsumed(sessionID, clientID string, now time.Time)
	MarkWithdrawn(sessionID, clientID string, now time.Time) bool
	DropTracking(sessionID, clientID string)
	ObserveSnapshot(sessionID, home, threadID string, clientIDs []string, source int, authoritative bool, now time.Time, within time.Duration, hasExpected func(sessionID, clientID string) bool) []Candidate
	VerifyDeparture(cand Candidate, looks []time.Duration, inTranscript func(string, string) (bool, bool, bool), stillQueued func(Candidate) (bool, bool), matchedLine func(string, string) bool, markWithdrawn func(string, string))
	MergeWithdrawn(sessionID string, keep map[string]time.Time, matchedLine func(string, string) bool, now time.Time) []wireids.ClientMsgID
}

// EchoRecord is the engine view of an echo record. The node adapter maps its
// own echoRecord onto this value for NotifyEcho and the echo log. Fields stay
// unexported; the Line/Withdrawn accessors let the node NotifyEcho impl read an
// engine-carried record.
type EchoRecord struct {
	line      string
	withdrawn time.Time
}

// NewEchoRecord builds an echo record.
func NewEchoRecord(line string, withdrawn time.Time) EchoRecord {
	return EchoRecord{line: line, withdrawn: withdrawn}
}

// Line is the transcript line the echo matched.
func (e EchoRecord) Line() string { return e.line }

// Withdrawn is when the echoed message was withdrawn (zero when live).
func (e EchoRecord) Withdrawn() time.Time { return e.withdrawn }

// EchoLog tracks sends tied to transcript lines.
type EchoLog interface {
	Record(sessionID, clientID string) (EchoRecord, bool)
	Forget(sessionID, clientID string)
	MarkQueuedWithdrawn(sessionID, clientID string, now time.Time) (rec EchoRecord, marked, matchedLine bool)
	HasExpected(sessionID, clientID string) bool
	WithdrawnQueuedMap(sessionID string, now time.Time, keep time.Duration) map[string]time.Time
}

// CardStore lists/reads Codex question cards and tails.
type CardStore interface {
	Tail(sessionID, path string) QuestionTail
}

// RegistryView is the codex registry subset queue identity and process
// discovery need. Scan returns every discovered process. Checked returns the
// preferred snapshot and whether inspection completed cleanly: the node bridge
// uses its checked scanner when installed and otherwise the plain scan marked
// complete.
type RegistryView interface {
	Lock()
	Unlock()
	Threads() map[string]Source
	LegacyHome() string
	Scan() []Process
	Checked() ([]Process, bool)
}

// Process is the exported DTO for one scanned Codex-related process. Endpoint is
// set for app-server processes the Windows discovery distinguishes.
type Process struct {
	pid      int
	home     string
	desktop  bool
	endpoint string
}

// NewProcess builds one scanned process.
func NewProcess(pid int, home string, desktop bool, endpoint string) Process {
	return Process{pid: pid, home: home, desktop: desktop, endpoint: endpoint}
}

// DesktopState is the session state store subset effort/settings use.
type DesktopState interface {
	Loaded(ctx context.Context) error
	Get(id string) (DesktopPending, bool)
	Update(id string, fn func(*DesktopPending) bool)
}

// DesktopPending are the pending model/effort fields the driver reconciles.
// The names match the node sessionState JSON fields so the bridge maps directly.
type DesktopPending struct {
	desktopPendingModel  string
	desktopPendingEffort string
}

// NewDesktopPending builds the pending model/effort selection carried from the
// node bridge into the desktop driver.
func NewDesktopPending(model, effort string) DesktopPending {
	return DesktopPending{desktopPendingModel: model, desktopPendingEffort: effort}
}

// DesktopPendingModel returns the pending model id.
func (p DesktopPending) DesktopPendingModel() string { return p.desktopPendingModel }

// DesktopPendingEffort returns the pending reasoning effort.
func (p DesktopPending) DesktopPendingEffort() string { return p.desktopPendingEffort }

// Lowercase Driver methods delegate the moved bodies' call surface to Host.

func (n *Driver) logf(format string, args ...any) {
	if n != nil && n.h != nil {
		n.h.Logf(format, args...)
	}
}

func (n *Driver) notifyCodex() {
	if n != nil && n.h != nil {
		n.h.NotifyCodex()
	}
}

func (n *Driver) notifyEcho(sessionID, clientID string, rec EchoRecord) {
	if n != nil && n.h != nil {
		n.h.NotifyEcho(sessionID, clientID, rec)
	}
}

func (n *Driver) notifySessionsSoon() {
	if n != nil && n.h != nil {
		n.h.NotifySessionsSoon()
	}
}

func (n *Driver) codexOwner(id string) (codexRemote, ThreadInfo, error) {
	if n == nil || n.h == nil {
		return nil, ThreadInfo{}, errCodexNoOwner
	}
	c, t, err := n.h.Owner(id)
	return c, t, err
}

func (n *Driver) codexOwnerCtx(ctx context.Context, id string) (codexRemote, ThreadInfo, error) {
	if n == nil || n.h == nil {
		return nil, ThreadInfo{}, errCodexNoOwner
	}
	c, t, err := n.h.OwnerCtx(ctx, id)
	return c, t, err
}

func (n *Driver) inputTurn(ctx context.Context, id string) (func(), error) {
	return n.h.InputTurn(ctx, id)
}

func (n *Driver) paneForRoute(id string, route proto.SessionRouteRef) (string, error) {
	return n.h.PaneForRoute(id, route)
}

func (n *Driver) lastCodexRow(id string) (proto.Session, bool) {
	return n.h.LastCodexRow(id)
}

func (n *Driver) metaOf(id string) QuickMeta { return n.h.MetaOf(id) }

// appModelMeta reads the node-owned model effort cache through the Host seam.
func (n *Driver) appModelMeta(home, model string) (CodexModelEfforts, bool) {
	if n == nil || n.h == nil {
		return CodexModelEfforts{}, false
	}
	return n.h.AppModelMeta(home, model)
}

func (n *Driver) codexHome() string { return n.h.CodexHome() }

func (n *Driver) codexPublicID(home, raw string) string {
	return n.h.CodexPublicID(home, raw)
}

func (n *Driver) codexBlocked(id string) bool { return n.h.CodexBlocked(id) }

func (n *Driver) steerBlocked(id string) bool { return n.h.SteerBlocked(id) }

func (n *Driver) desktopQuestionUnavailable(id string) bool {
	return n.h.DesktopQuestionUnavailable(id)
}

func (n *Driver) nativeQuestionVisible(row proto.Session, own any) bool {
	return n.h.NativeQuestionVisible(row, own)
}

func (n *Driver) ownPersonaOf() any { return n.h.OwnPersonaOf() }

func (n *Driver) codexAppHistoryFile(src Source) string {
	return n.h.CodexAppHistoryFile(src)
}

func (n *Driver) refreshCodexAppHistory(session string) error {
	return n.h.RefreshCodexAppHistory(session)
}

func (n *Driver) codexSourceArchived(id string, src Source, pass *CodexListPass) bool {
	return n.h.CodexSourceArchived(id, src, pass)
}

// codexCardsNow returns the Host cards in the canonical QuestionCard shape.
func (n *Driver) codexCardsNow(ctx context.Context, session string) []QuestionCard {
	if n == nil || n.h == nil {
		return nil
	}
	return n.h.CodexCardsNow(ctx, session)
}

func (n *Driver) file(id string) (TranscriptFileHandle, error) {
	return n.h.TranscriptFile(id)
}

func (n *Driver) refresh(id string, f TranscriptFileHandle) error {
	return n.h.RefreshTranscript(id, f)
}

func (n *Driver) echoed(id string, f TranscriptFileHandle, items []proto.Item) []proto.Item {
	return n.h.Echoed(id, f, items)
}

func (n *Driver) saveImages(images []proto.Image) ([]string, error) {
	return n.h.SaveImages(images)
}

func (n *Driver) execution() *sessionexec.Directory {
	return n.h.Execution()
}

func (n *Driver) withSendTrace(ctx context.Context, id string) context.Context {
	if n == nil || n.h == nil {
		return context.WithValue(ctx, sendTraceFallbackKey{}, id)
	}
	return n.h.WithSendTrace(ctx, id)
}

func (n *Driver) sendTrace(ctx context.Context) string {
	if n == nil || n.h == nil {
		if id, _ := ctx.Value(sendTraceFallbackKey{}).(string); id != "" {
			return id
		}
		return ""
	}
	return n.h.SendTrace(ctx)
}

func (n *Driver) onceIDFrom(ctx context.Context) assistantwire.RelayOnceID {
	if n == nil || n.h == nil {
		return ""
	}
	return n.h.OnceID(ctx)
}

// sendTraceFallbackKey is only used when no Host is bound (engine unit tests);
// production goes through the node-private key via Host.WithSendTrace.
type sendTraceFallbackKey struct{}

// echoLogFacade preserves the lowercase echoLog call surface the moved bodies
// use while the node side implements the exported EchoLog port.
type echoLogFacade struct{ inner EchoLog }

func (f echoLogFacade) record(id, clientID string) (EchoRecord, bool) {
	if f.inner == nil {
		return EchoRecord{}, false
	}
	return f.inner.Record(id, clientID)
}

func (f echoLogFacade) forget(id, clientID string) {
	if f.inner != nil {
		f.inner.Forget(id, clientID)
	}
}

func (f echoLogFacade) markQueuedWithdrawn(id, clientID string, at time.Time) (EchoRecord, bool, bool) {
	if f.inner == nil {
		return EchoRecord{}, false, false
	}
	return f.inner.MarkQueuedWithdrawn(id, clientID, at)
}

func (f echoLogFacade) hasExpected(id, clientID string) bool {
	if f.inner == nil {
		return false
	}
	return f.inner.HasExpected(id, clientID)
}

func (f echoLogFacade) withdrawnQueuedMap(id string, now time.Time, maxAge time.Duration) map[string]time.Time {
	if f.inner == nil {
		return nil
	}
	return f.inner.WithdrawnQueuedMap(id, now, maxAge)
}

// cardFacade preserves the lowercase codexCards.tail call surface.
type cardFacade struct{ inner CardStore }

func (f cardFacade) tail(sessionID, path string) QuestionTail {
	if f.inner == nil {
		return nil
	}
	return f.inner.Tail(sessionID, path)
}

// CodexListPass adapts a node-supplied ListPass port for the engine call
// sites, adding the nil-safe fallbacks the moved bodies relied on.
type CodexListPass struct{ inner ListPass }

// NewListPass wraps a node-supplied ListPass port for engine call sites.
func NewListPass(inner ListPass) *CodexListPass { return &CodexListPass{inner: inner} }

// Inner returns the node-supplied port so the Host bridge can recover its
// node-side pass for methods that need the full node pass surface.
func (p *CodexListPass) Inner() ListPass {
	if p == nil {
		return nil
	}
	return p.inner
}

func (p *CodexListPass) AppThreads(home string) map[string]AppThread {
	if p == nil || p.inner == nil {
		return nil
	}
	return p.inner.AppThreads(home)
}

func (p *CodexListPass) DirNames(home string) ([]string, error) {
	if p == nil || p.inner == nil {
		return nil, nil
	}
	return p.inner.DirNames(home)
}

func (p *CodexListPass) AppState(home string) *AppStateView {
	if p == nil || p.inner == nil {
		return nil
	}
	return p.inner.AppState(home)
}

func (p *CodexListPass) Stat(path string) (os.FileInfo, error) {
	if p == nil || p.inner == nil {
		return os.Stat(path)
	}
	return p.inner.Stat(path)
}

func (p *CodexListPass) PaginatedThreadOf(src Source) (AppThread, bool) {
	if p == nil || p.inner == nil {
		return AppThread{}, false
	}
	return p.inner.PaginatedThreadOf(src)
}

func (p *CodexListPass) HistoryLastTurns(home string) map[string]string {
	if p == nil || p.inner == nil {
		return nil
	}
	return p.inner.HistoryLastTurns(home)
}

func (p *CodexListPass) DesktopQueueCLI(home string) string {
	if p == nil || p.inner == nil {
		return CodexDesktopQueueCLI(home)
	}
	return p.inner.DesktopQueueCLI(home)
}

// QuestionCard is one Codex question/approval card the reply and open-question
// helpers read. Its fields stay unexported; NewQuestionCard builds it for the
// node bridge from the interaction identity and the ask occurrence.
type QuestionCard struct {
	desktop *Source
	ix      questionIndex
	ask     questionAsk
}

// NewQuestionCard builds a card carrying both the interaction identity
// (id/createdAt/sourceUnavailable) and the ask occurrence (callID/at/questions).
func NewQuestionCard(desktop Source, id string, createdAt time.Time, sourceUnavailable bool, callID string, at time.Time, questions []Question) *QuestionCard {
	return &QuestionCard{
		desktop: &desktop,
		ix:      questionIndex{ID: id, CreatedAt: createdAt, QuestionSourceUnavailable: sourceUnavailable},
		ask:     questionAsk{CallID: callID, At: at, Questions: questions},
	}
}

type questionIndex struct {
	ID                        string
	CreatedAt                 time.Time
	QuestionSourceUnavailable bool
}

type questionAsk struct {
	CallID    string
	At        time.Time
	Questions []Question
}

// codexError mirrors nodekit.CodexError for errors.As at the wire boundary.
type codexError struct {
	Code    int
	Message string
}

func (e *codexError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// NewRPCError builds the JSON-RPC error the Driver classifies with errors.As.
// The concrete type stays unexported so the package exports no record.
func NewRPCError(code int, message string) error { return &codexError{Code: code, Message: message} }

var errCodexNoOwner = errors.New("没有可共享的 app-server 运行入口")

// ErrNoOwner is the bridge-visible form of errCodexNoOwner; the node adapter
// maps its own identically-worded sentinel to this value at the Host boundary.
var ErrNoOwner = errCodexNoOwner

const codeRouteUnavailable = "route_unavailable"

const echoWithin = 2 * time.Hour

var (
	codexConfirm = 12 * time.Second
	codexPoll    = 500 * time.Millisecond
)

// codexAnswerWaiting builds the waiting answer error from the shared codexask
// package.
func codexAnswerWaiting(message, reason string) error {
	return codexask.AnswerWaiting(message, reason)
}

// SessionRouteFrom is a context seam the node bridge overrides with its private
// route context key.
var SessionRouteFrom = func(context.Context) (proto.SessionRouteRef, bool) {
	return proto.SessionRouteRef{}, false
}

// canonicalCodexHomeIn resolves a home through an optional list pass.
func canonicalCodexHomeIn(home, base string, pass *CodexListPass) string {
	return canonicalCodexHome(home, base)
}
