package botlink_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/testkit"
)

// These tests run the real manager on a real database. Only the open platform is made up: clients that note what they
// send, and connections that can be told not to end.

const (
	botCapability  = "example.bot"
	botSettingsKey = "bots.feishu"
)

// platform is what the manager's clients and connections do. The provider is process-wide, so tests reset it.
type platform struct {
	mu      sync.Mutex
	host    botport.MeetingHost
	conns   []*platformConn
	sent    []string // the app id of the client each send went through
	stuck   chan struct{}
	barred  bool // the saved owner is the extension: no connection may start
	broken  int  // connections started while barred
	live    int
	maxLive int
}

var feishu = &platform{}

func init() {
	client := func(appID, domain string) botport.Client { return &platformClient{appID: appID, domain: domain} }
	botport.Provide("lark", botport.Provider{
		New: func(appID, _, domain string, _ *http.Client) botport.Client { return client(appID, domain) },
		NewWithTokens: func(appID string, _ botcard.TokenSource, domain string, _ *http.Client) botport.Client {
			return client(appID, domain)
		},
		NewConn: func(api botport.Client, handler botcard.Handler, _ func(string, ...any)) botport.Conn {
			return &platformConn{handler: handler, canceled: make(chan struct{})}
		},
		NewSyncService: func(botport.SyncHost) botport.SyncService { return nil },
		NewMeetingService: func(h botport.MeetingHost) botport.MeetingService {
			feishu.mu.Lock()
			defer feishu.mu.Unlock()
			feishu.host = h
			return attendanceMeeting{botport.NopMeetingService()}
		},
		BotSuccessor: capabilitywire.SuccessorDecl{Capability: botCapability, Point: "channel", ExtensionID: "example", ContributionID: "feishu"},
	})
}

type platformClient struct {
	botport.Client
	card          atomic.Value
	appID, domain string
}

func (c *platformClient) AppID() string  { return c.appID }
func (c *platformClient) Domain() string { return c.domain }
func (c *platformClient) BotInfo(context.Context) (botcard.BotInfo, error) {
	return botcard.BotInfo{Name: "Example", OpenID: "ou_bot"}, nil
}

func (c *platformClient) note() (string, error) {
	feishu.mu.Lock()
	defer feishu.mu.Unlock()
	feishu.sent = append(feishu.sent, c.appID)
	return "om_sent", nil
}
func (c *platformClient) Send(_ context.Context, _, _, kind, body, _ string) (string, error) {
	if kind == botcard.TypeInteractive {
		c.card.Store(body)
	}
	return c.note()
}
func (c *platformClient) SendUser(ctx context.Context, owner, kind, body, key string) (string, string, error) {
	id, err := c.Send(ctx, "open_id", owner, kind, body, key)
	return id, "oc_owner", err
}
func (c *platformClient) Reply(context.Context, string, string, string, string, bool) (string, error) {
	return c.note()
}

func (c *platformClient) ChatKind(context.Context, string) (string, string, error) {
	return "topic", "thread", nil
}

type platformConn struct {
	handler  botcard.Handler
	canceled chan struct{}
}

func (c *platformConn) State() botcard.ConnState { return botcard.ConnState{Connected: true} }
func (c *platformConn) Run(ctx context.Context) {
	p := feishu
	p.mu.Lock()
	p.conns = append(p.conns, c)
	p.live++
	p.maxLive = max(p.maxLive, p.live)
	if p.barred {
		p.broken++
	}
	p.mu.Unlock()
	<-ctx.Done()
	close(c.canceled)
	p.mu.Lock()
	stuck := p.stuck
	p.mu.Unlock()
	if stuck != nil {
		<-stuck
	}
	p.mu.Lock()
	p.live--
	p.mu.Unlock()
}

func (p *platform) stick() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stuck == nil {
		p.stuck = make(chan struct{})
	}
}

func (p *platform) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stuck != nil {
		close(p.stuck)
		p.stuck = nil
	}
}

func (p *platform) counts() (live, maxLive, started, broken, sent int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.live, p.maxLive, len(p.conns), p.broken, len(p.sent)
}

// outageStore is the database with reads that can fail or wait.
type outageStore struct {
	*db.DB
	fail       atomic.Bool // the read of the bot: its settings and its owner
	failTenure atomic.Bool // the bot's owner read by itself
	reads      atomic.Int32
	hold       atomic.Pointer[heldRead]
	installed  chan struct{} // when set, the installed extensions are listed only once it is closed
}

type heldRead struct{ read, release chan struct{} }

var errOutage = errors.New("synthetic outage")

func (s *outageStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == botSettingsKey && s.fail.Load() {
		return false, errOutage
	}
	return s.DB.Setting(ctx, key, out)
}

func (s *outageStore) SettingWithTenure(ctx context.Context, key, capability string, out any) (capabilitywire.Tenure, error) {
	s.reads.Add(1)
	if s.fail.Load() {
		return capabilitywire.Tenure{}, errOutage
	}
	held, err := s.DB.SettingWithTenure(ctx, key, capability, out)
	if h := s.hold.Swap(nil); h != nil {
		close(h.read)
		<-h.release
	}
	return held, err
}

func (s *outageStore) CapabilityTenure(ctx context.Context, capability string) (capabilitywire.Tenure, error) {
	if capability == botCapability && s.failTenure.Load() {
		return capabilitywire.Tenure{}, errOutage
	}
	return s.DB.CapabilityTenure(ctx, capability)
}

func (s *outageStore) Extensions(ctx context.Context) ([]extension.Record, error) {
	if s.installed != nil {
		<-s.installed
	}
	return s.DB.Extensions(ctx)
}

type world struct {
	t       testing.TB
	manager *extmgr.Manager
}

func openStore(t *testing.T) *outageStore {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	url, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	store, err := db.Open(t.Context(), url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	lease, err := store.AcquireManagerWriterLease(t.Context(), "botlink-test", 5*time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("writer lease: %v", err)
	}
	store.SetWriterLease(lease)
	return &outageStore{DB: store}
}

// paired is the bot switched on with app, its tokens from an extension so that no secret is needed.
func paired(app string) extmgr.FeishuBotSettings {
	set := unpaired(app)
	set.Owner = &extmgr.BotOwner{OpenID: "ou_owner", ChatID: "oc_owner", At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	set.TopicChats = []extmgr.BotChat{{ChatID: "oc_group"}}
	return set
}

func unpaired(app string) extmgr.FeishuBotSettings {
	return extmgr.FeishuBotSettings{Enabled: true, AppID: app, TokenSource: "extension", TokenProvider: "example/tokens"}
}

func (s *outageStore) save(t testing.TB, set extmgr.FeishuBotSettings) {
	t.Helper()
	if err := s.PutSetting(context.Background(), botSettingsKey, set); err != nil {
		t.Fatal(err)
	}
}

func (s *outageStore) handTo(t testing.TB, owner capabilitywire.Owner) {
	t.Helper()
	ctx := context.Background()
	held, err := s.DB.CapabilityTenure(ctx, botCapability)
	if err != nil {
		t.Fatal(err)
	}
	if held.Owner == owner {
		return
	}
	id := capabilitywire.SuccessorID("")
	if owner == capabilitywire.OwnerExtension {
		id = "example"
	}
	if _, err := s.ChangeCapabilityOwner(ctx, botCapability, held, owner, id, func(pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	bar(owner == capabilitywire.OwnerExtension)
}

// bar says whether the built-in may start a connection.
func bar(on bool) {
	feishu.mu.Lock()
	defer feishu.mu.Unlock()
	feishu.barred = on
}

func start(t *testing.T, store extmgr.Store, change func(*extmgr.Options)) *world {
	t.Helper()
	w := launch(t, store, change)
	w.started()
	return w
}

func (w *world) started() {
	w.t.Helper()
	select {
	case <-w.manager.Started():
	case <-time.After(30 * time.Second):
		w.t.Fatal("the manager did not start")
	}
}

func launch(t *testing.T, store extmgr.Store, change func(*extmgr.Options)) *world {
	t.Helper()
	dir := t.TempDir()
	opts := extmgr.Options{Dir: filepath.Join(dir, "home"), Store: store, Lang: func() i18n.Lang { return i18n.En },
		Config: &extmgr.Config{Token: "synthetic", PublicURL: "http://hub.example", Listen: ":18662"}, Logf: func(string, ...any) {}}
	if change != nil {
		change(&opts)
	}
	feishu.mu.Lock()
	feishu.host, feishu.conns, feishu.sent, feishu.broken, feishu.maxLive = nil, nil, nil, 0, feishu.live
	feishu.mu.Unlock()
	w := &world{t: t, manager: extmgr.New(opts)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.manager.Run(ctx) }()
	t.Cleanup(func() {
		feishu.release()
		cancel()
		<-done
		eventually(t, "every connection to end", func() bool { live, _, _, _, _ := feishu.counts(); return live == 0 })
		feishu.mu.Lock()
		feishu.barred = false
		feishu.mu.Unlock()
	})
	return w
}

type fataler interface {
	Helper()
	Fatalf(string, ...any)
}

func eventually(t fataler, what string, ok func() bool) {
	t.Helper()
	if !within(5*time.Second, ok) {
		t.Fatalf("waited in vain for %s", what)
	}
}

// within asks ok until it says yes or d is over.
func within(d time.Duration, ok func() bool) bool {
	tick, end := time.NewTicker(2*time.Millisecond), time.After(d)
	defer tick.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-end:
			return false
		}
	}
	return true
}

func (w *world) role(standby bool) {
	w.t.Helper()
	raw, err := json.Marshal(assistantwire.Hello{Assistant: assistantwire.Placement{Standby: standby}})
	if err != nil {
		w.t.Fatal(err)
	}
	w.manager.Hello(raw)
}

func (w *world) http(method, path string, body any) (int, map[string]any) {
	raw, _ := json.Marshal(body)
	r := httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(string(raw)))
	r.Header.Set(extwire.HeaderRole, "full")
	r.Header.Set(extwire.HeaderOwner, "1")
	r.Header.Set(extwire.HeaderAdmin, "1")
	r.Header.Set(extwire.HeaderDevice, "phone") // group collaboration is decided on one of the owner's devices
	rec := httptest.NewRecorder()
	w.manager.ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (w *world) call(method string, params any) error {
	raw, _ := json.Marshal(params)
	_, _, err := w.manager.AppCall(context.Background(), assistantwire.AppCall{AppID: assistantwire.AppFeishu, Method: method, Params: raw})
	return err
}

// meetingClient is how the meeting cards reach the bot: they take the client without botAPI.
func (w *world) meetingClient() bool {
	feishu.mu.Lock()
	host := feishu.host
	feishu.mu.Unlock()
	client, _, _, _, ok := host.BotClient()
	return ok && client != nil
}

// identityReady reads whether there is a client at all, paired or not.
func (w *world) identityReady() bool {
	_, out := w.http("GET", "/api/v1/bots/feishu/identity", nil)
	ready, _ := out["ready"].(bool)
	return ready
}

// restarted switches the bot off and on. Each waits its turn at the connection, so one that was on its way has started
// or been given up by then.
func (w *world) restarted() {
	w.t.Helper()
	for _, on := range []bool{false, true} {
		eventually(w.t.(fataler), "the switch", func() bool {
			code, _ := w.http("PUT", "/api/v1/bots/feishu", map[string]any{"enabled": on})
			return code == http.StatusOK
		})
	}
}

func (w *world) connected(n int) {
	w.t.Helper()
	eventually(w.t.(fataler), "the bot's connections", func() bool { live, _, _, _, _ := feishu.counts(); return live == n })
}

// unreachable checks that nothing the bot can be asked for gets a client, now.
func (w *world) unreachable(when string) {
	w.t.Helper()
	_, _, _, _, before := feishu.counts()
	if w.meetingClient() {
		w.t.Errorf("%s: a meeting card gets a client", when)
	}
	if w.identityReady() {
		w.t.Errorf("%s: the identity is ready", when)
	}
	for name, p := range map[string]map[string]any{
		"the owner": {"text": "hello"}, "a group": {"text": "hello", "chat_id": "oc_group"}, "a guest": {"text": "hello", "guest": "g1"},
	} {
		if err := w.call(assistantwire.FeishuText, p); err == nil {
			w.t.Errorf("%s: a text for %s went out", when, name)
		}
	}
	for _, method := range []string{assistantwire.FeishuPost, assistantwire.FeishuUpdateCard, assistantwire.FeishuCardCreate, assistantwire.FeishuTest} {
		if err := w.call(method, map[string]any{"card": `{"elements":[]}`, "message_id": "om_1"}); err == nil {
			w.t.Errorf("%s: %s went out", when, method)
		}
	}
	if _, _, _, _, after := feishu.counts(); after != before {
		w.t.Errorf("%s: %d sends reached the platform", when, after-before)
	}
}

func entered(app, user string) []byte {
	raw, _ := json.Marshal(map[string]any{"schema": "2.0",
		"header": map[string]any{"event_type": botcard.EventP2PEntered, "event_id": "ev_" + user, "app_id": app},
		"event":  map[string]any{"chat_id": "oc_" + user, "operator_id": map[string]any{"open_id": "ou_" + user}}})
	return raw
}

// The old client goes at once, while the old connection has yet to end, whatever took it away.
func TestTheOldClientGoesBeforeTheOldConnectionEnds(t *testing.T) {
	for name, leave := range map[string]func(*world){
		"standby":      func(w *world) { w.role(true) },
		"switched off": func(w *world) { w.http("PUT", "/api/v1/bots/feishu", map[string]any{"enabled": false}) },
		"another app": func(w *world) {
			w.http("PUT", "/api/v1/bots/feishu", map[string]any{"app_id": "cli_new", "app_secret": "synthetic"})
		},
	} {
		for _, set := range []extmgr.FeishuBotSettings{paired("cli_old"), unpaired("cli_old")} {
			t.Run(name+map[bool]string{true: " paired", false: " unpaired"}[set.Owner != nil], func(t *testing.T) {
				store := openStore(t)
				store.save(t, set)
				w := start(t, store, nil)
				w.connected(1)
				feishu.mu.Lock()
				old := feishu.conns[len(feishu.conns)-1]
				feishu.mu.Unlock()
				if set.Owner == nil {
					_, _ = old.handler(t.Context(), entered("cli_old", "before"))
					eventually(t, "the welcome", func() bool { _, _, _, _, sent := feishu.counts(); return sent == 1 })
				} else if err := w.call(assistantwire.FeishuText, map[string]any{"text": "hello"}); err != nil || !w.meetingClient() {
					t.Fatalf("before: %v", err)
				}

				feishu.stick()
				done := make(chan struct{})
				go func() { defer close(done); leave(w) }()
				select {
				case <-old.canceled:
				case <-time.After(5 * time.Second):
					t.Fatal("the old connection was never told to end")
				}
				_, _, started, _, sent := feishu.counts()
				_, _ = old.handler(t.Context(), entered("cli_old", "after"))
				if w.meetingClient() || name != "another app" && w.identityReady() {
					t.Error("a client is there while the old connection ends")
				}
				if err := w.call(assistantwire.FeishuText, map[string]any{"text": "hello", "chat_id": "oc_group"}); err == nil {
					t.Error("a group reply went out")
				}
				if live, most, now, _, after := feishu.counts(); live != 1 || most != 1 || now != started || after != sent {
					t.Errorf("live %d, most %d, started %d, sends %d", live, most, now-started, after-sent)
				}
				feishu.release()
				<-done
				w.connected(map[bool]int{true: 1, false: 0}[name == "another app"])
				if _, _, _, _, after := feishu.counts(); after != sent { // a welcome goes out on its own goroutine
					t.Errorf("%d sends after the client went", after-sent)
				}
			})
		}
	}
}

// Another hub changed the settings and the owner while this one was on standby. The new host goes by what is saved.
func TestANewHostGoesByWhatIsSaved(t *testing.T) {
	store := openStore(t)
	store.save(t, paired("cli_old"))
	w := start(t, store, nil)
	w.connected(1)
	reads := store.reads.Load()
	w.role(false)
	w.role(false)
	if got := store.reads.Load(); got != reads {
		t.Fatalf("the same role again read the settings %d times", got-reads)
	}

	w.role(true)
	w.connected(0)
	store.save(t, paired("cli_new"))
	store.handTo(t, capabilitywire.OwnerExtension)
	w.role(false)
	w.unreachable("the extension has it")
	eventually(t, "the owner to be read", func() bool { return store.reads.Load() > reads })
	w.restarted()
	if _, _, started, broken, _ := feishu.counts(); started != 1 || broken != 0 {
		t.Fatalf("the built-in connected again: %d starts", started)
	}

	w.role(true)
	store.handTo(t, capabilitywire.OwnerBuiltin)
	w.role(false)
	w.connected(1)
	if err := w.call(assistantwire.FeishuText, map[string]any{"text": "hello"}); err != nil {
		t.Fatal(err)
	}
	feishu.mu.Lock()
	defer feishu.mu.Unlock()
	if got := feishu.sent[len(feishu.sent)-1]; got != "cli_new" {
		t.Fatalf("sent as %s", got)
	}
}

// A read that began before the promotion says who had the bot then. It counts for nothing.
func TestAReadFromBeforeThePromotionIsVoid(t *testing.T) {
	store := openStore(t)
	store.save(t, paired("cli_old"))
	w := start(t, store, nil)
	w.connected(1)
	w.role(true)
	w.connected(0)
	held := &heldRead{read: make(chan struct{}), release: make(chan struct{})}
	store.hold.Store(held)
	w.role(false)
	<-held.read // it has seen the built-in
	w.role(true)
	store.handTo(t, capabilitywire.OwnerExtension)
	w.role(false)
	w.unreachable("while the old read is under way")
	reads := store.reads.Load()
	close(held.release)
	eventually(t, "a new read", func() bool { return store.reads.Load() > reads })
	eventually(t, "the settings", func() bool { return w.call(assistantwire.FeishuStatusGet, nil) == nil })
	w.unreachable("after the old read")
	if _, _, started, broken, _ := feishu.counts(); started != 1 || broken != 0 {
		t.Fatalf("the old read connected the built-in: %d starts", started)
	}
}

// The quarantine flag turns before Hello says so. In between the manager is still a standby: whatever restarts the bot
// then must not connect it with the owner it knew before.
func TestTheRoleTurnsOnlyWithTheSettingsCleared(t *testing.T) {
	store := openStore(t)
	store.save(t, paired("cli_old"))
	var quarantined atomic.Bool
	w := start(t, store, func(o *extmgr.Options) { o.DRQuarantine = quarantined.Load })
	w.connected(1)
	quarantined.Store(true)
	w.role(false) // the hub's own word is host; the flag alone makes this one a standby
	w.connected(0)
	store.handTo(t, capabilitywire.OwnerExtension)
	quarantined.Store(false)
	for _, on := range []bool{false, true} {
		w.http("PUT", "/api/v1/bots/feishu", map[string]any{"enabled": on})
	}
	w.unreachable("before Hello")
	w.role(false)
	w.unreachable("after Hello")
	w.restarted()
	w.unreachable("switched off and on")
	if _, _, started, broken, _ := feishu.counts(); started != 1 || broken != 0 {
		t.Fatalf("the built-in connected: %d starts", started)
	}
}

// Without a database the settings are only in memory: a promotion keeps them, and the built-in has the bot.
func TestANewHostWithoutADatabaseKeepsItsSettings(t *testing.T) {
	w := start(t, nil, nil)
	if code, out := w.http("PUT", "/api/v1/bots/feishu", map[string]any{"enabled": true, "app_id": "cli_kept", "app_secret": "synthetic"}); code != http.StatusOK {
		t.Fatal(code, out)
	}
	w.connected(1)
	w.role(true)
	w.connected(0)
	w.role(false)
	w.connected(1)
	if _, out := w.http("GET", "/api/v1/bots/feishu", nil); out["app_id"] != "cli_kept" || !w.identityReady() {
		t.Fatalf("after: %v", out)
	}
}

func TestAnExtensionOwnerStartsNothing(t *testing.T) {
	store := openStore(t)
	store.save(t, paired("cli_old"))
	store.handTo(t, capabilitywire.OwnerExtension)
	w := start(t, store, nil)
	w.unreachable("the extension has it")
	if err := w.call(assistantwire.FeishuStatusGet, nil); err != nil {
		t.Fatalf("the bot is off, not unread: %v", err)
	}
	if _, _, started, _, _ := feishu.counts(); started != 0 {
		t.Fatalf("%d connections", started)
	}
}

// The owner is read with the settings, so there is one way for the read to fail, and it is the settings' own: every way to
// ask for the bot answers the same as with a store that has no owners, so what the callers keep, retry or give up is the
// same too. It comes back by itself at a later look.
func TestAnUnreadBotIsAnUnreadSetting(t *testing.T) {
	answers := func(t *testing.T, as func(*outageStore) extmgr.Store) map[string]string {
		store := openStore(t)
		store.save(t, paired("cli_old"))
		store.fail.Store(true)
		w := start(t, as(store), nil)
		out := map[string]string{}
		for _, method := range []string{assistantwire.FeishuStatusGet, assistantwire.FeishuGroupKBScopeGet, assistantwire.FeishuPost,
			assistantwire.FeishuText, assistantwire.FeishuUpdateCard, assistantwire.FeishuCardCreate, assistantwire.FeishuTest} {
			for name, p := range map[string]map[string]any{
				"":          {"card": `{"elements":[]}`, "text": "hello", "message_id": "om_1", "uuid": "k1"},
				" in group": {"card": `{"elements":[]}`, "text": "hello", "message_id": "om_1", "uuid": "k1", "chat_id": "oc_group"},
				" reminder": {"card": `{"elements":[]}`, "uuid": "k1", "todo_reminder_pairing": map[string]any{"owner": "ou_owner", "paired_at": "2026-01-01T00:00:00Z"}},
			} {
				err := w.call(method, p)
				if err == nil {
					t.Fatalf("%s%s answered", method, name)
				}
				raw, _ := json.Marshal(err)
				out[method+name] = err.Error() + string(raw)
			}
		}
		for _, path := range []string{"/api/v1/bots/feishu", "/api/v1/bots/feishu/identity"} {
			code, body := w.http("GET", path, nil)
			raw, _ := json.Marshal(body)
			out[path] = http.StatusText(code) + string(raw)
		}
		if w.meetingClient() {
			t.Error("a meeting card gets a client")
		}
		if _, _, started, _, sent := feishu.counts(); started != 0 || sent != 0 {
			t.Errorf("%d connections, %d sends", started, sent)
		}
		store.fail.Store(false)
		// The cooldown is 5 s.
		if !within(10*time.Second, func() bool { return w.call(assistantwire.FeishuStatusGet, nil) == nil }) {
			t.Fatal("it never came back")
		}
		w.connected(1)
		if _, most, _, _, _ := feishu.counts(); most != 1 {
			t.Errorf("%d connections at once", most)
		}
		return out
	}
	var settings, both map[string]string
	t.Run("settings", func(t *testing.T) {
		settings = answers(t, func(s *outageStore) extmgr.Store { return struct{ extmgr.Store }{s} })
	})
	t.Run("both", func(t *testing.T) { both = answers(t, func(s *outageStore) extmgr.Store { return s }) })
	for what, want := range settings {
		if both[what] != want {
			t.Errorf("%s: %s, want %s", what, both[what], want)
		}
	}
}

// Nothing asks for the owner by itself, so nothing about it alone can take the bot away.
func TestTheOwnerIsNoSecondRead(t *testing.T) {
	store := openStore(t)
	store.save(t, paired("cli_old"))
	store.failTenure.Store(true)
	w := start(t, store, nil)
	for _, when := range []string{"started", "promoted"} {
		w.connected(1)
		if err := w.call(assistantwire.FeishuText, map[string]any{"text": "hello"}); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if when == "started" {
			w.role(true)
			w.connected(0)
			w.role(false)
		}
	}
}

// The role may change while the extensions are still starting. The connection is the bot's own and ends all the same: one
// that stayed would go on taking messages that nobody is given.
func TestTheRoleTurnsBeforeTheExtensionsAreReady(t *testing.T) {
	store := openStore(t)
	store.save(t, paired("cli_old"))
	store.installed = make(chan struct{})
	open := sync.OnceFunc(func() { close(store.installed) })
	w := launch(t, store, nil)
	t.Cleanup(open)
	w.connected(1)
	feishu.mu.Lock()
	old := feishu.conns[0]
	feishu.mu.Unlock()
	w.role(true)
	select {
	case <-old.canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("the old connection was never told to end")
	}
	w.connected(0)
	store.save(t, paired("cli_new"))
	w.role(false)
	w.connected(1)
	select {
	case <-w.manager.Started():
		t.Fatal("the extensions were ready already")
	default:
	}
	open()
	w.started()
	w.connected(1)
	if _, most, started, _, _ := feishu.counts(); most != 1 || started != 2 {
		t.Fatalf("%d connections, %d at once", started, most)
	}
	if err := w.call(assistantwire.FeishuText, map[string]any{"text": "hello"}); err != nil {
		t.Fatal(err)
	}
	feishu.mu.Lock()
	defer feishu.mu.Unlock()
	if got := feishu.sent[len(feishu.sent)-1]; got != "cli_new" {
		t.Fatalf("sent as %s", got)
	}
}

// reports are the bots the hub was told of, one entry for each report.
type reports struct {
	mu   sync.Mutex
	bots []string
}

func (r *reports) Call(context.Context, string, any, any) error { return errOutage }
func (r *reports) Notify(method string, params any) error {
	if method == extwire.EventReport {
		raw, _ := json.Marshal(params)
		var told extwire.Report
		_ = json.Unmarshal(raw, &told)
		id := ""
		for _, bot := range told.BotIdentities {
			id += bot.ID
		}
		r.mu.Lock()
		r.bots = append(r.bots, id)
		r.mu.Unlock()
	}
	return nil
}
func (r *reports) last() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.bots) == 0 {
		return "none"
	}
	return r.bots[len(r.bots)-1]
}

// A new host whose first read fails goes on showing the bot it knew. Once a later look reads the settings, the hub hears
// whose bot it is now, without anything else having to change.
func TestANewHostTellsWhatItReadInTheEnd(t *testing.T) {
	store := openStore(t)
	store.save(t, paired("cli_old"))
	hub := &reports{}
	w := start(t, store, func(o *extmgr.Options) { o.Hub = hub })
	eventually(t, "the first report", func() bool { return hub.last() == "cli_old" })
	w.role(true)
	eventually(t, "a standby's report", func() bool { return hub.last() == "" })
	store.save(t, paired("cli_new"))
	store.fail.Store(true)
	w.role(false)
	eventually(t, "the report of what it knew", func() bool { return hub.last() == "cli_old" })
	store.fail.Store(false)
	// The cooldown is 5 s.
	if !within(10*time.Second, func() bool { return w.call(assistantwire.FeishuStatusGet, nil) == nil }) {
		t.Fatal("it never came back")
	}
	eventually(t, "the report of what it read", func() bool { return hub.last() == "cli_new" })
}

// saved is the owner the database has.
func (s *outageStore) saved(t testing.TB) capabilitywire.Owner {
	t.Helper()
	held, err := s.DB.CapabilityTenure(context.Background(), botCapability)
	if err != nil {
		t.Fatal(err)
	}
	return held.Owner
}

// A handover first ends the connection, then changes the owner; the way back connects once. Until the old connection has
// ended the built-in is the owner still, with no client.
func TestAHandoverEndsTheConnectionFirst(t *testing.T) {
	store := openStore(t)
	store.save(t, paired("cli_old"))
	w := start(t, store, nil)
	w.connected(1)
	feishu.mu.Lock()
	old := feishu.conns[0]
	feishu.mu.Unlock()
	feishu.stick()
	done := make(chan error, 1)
	go func() { done <- w.manager.SwitchBot(context.Background(), capabilitywire.OwnerExtension) }()
	select {
	case <-old.canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("the connection was never told to end")
	}
	if store.saved(t) != capabilitywire.OwnerBuiltin || w.meetingClient() {
		t.Fatal("the owner changed, or a client is left, while the connection is there")
	}
	if err := w.manager.SwitchBot(context.Background(), capabilitywire.OwnerExtension); err == nil {
		t.Fatal("a second handover began")
	}
	bar(true)
	feishu.release()
	if err := <-done; err != nil || store.saved(t) != capabilitywire.OwnerExtension {
		t.Fatalf("handed over: %v", err)
	}
	w.restarted()
	w.unreachable("handed over")
	if _, _, started, broken, _ := feishu.counts(); started != 1 || broken != 0 {
		t.Fatalf("%d connections", started)
	}

	bar(false)
	if err := w.manager.SwitchBot(context.Background(), capabilitywire.OwnerBuiltin); err != nil {
		t.Fatal(err)
	}
	w.connected(1)
	if err := w.call(assistantwire.FeishuText, map[string]any{"text": "hello"}); err != nil {
		t.Fatal(err)
	}
}

// A connection that does not end keeps the bot where it is.
func TestAHandoverGivesUpOnAConnectionThatStays(t *testing.T) {
	testkit.Slow(t, "waits the 10 s an old connection has to end")
	store := openStore(t)
	store.save(t, paired("cli_old"))
	w := start(t, store, nil)
	w.connected(1)
	feishu.stick()
	if err := w.manager.SwitchBot(t.Context(), capabilitywire.OwnerExtension); err == nil || store.saved(t) != capabilitywire.OwnerBuiltin {
		t.Fatalf("%v, the owner is %s", err, store.saved(t))
	}
	feishu.release()
	w.connected(1)
	if _, most, _, _, _ := feishu.counts(); most != 1 {
		t.Fatalf("%d connections at once", most)
	}
}

// Only the host that has read the owner may change it.
func TestAHandoverNeedsAHostThatHasReadTheOwner(t *testing.T) {
	store := openStore(t)
	store.save(t, paired("cli_old"))
	w := start(t, store, nil)
	w.connected(1)
	refused := func(when string) {
		t.Helper()
		if err := w.manager.SwitchBot(t.Context(), capabilitywire.OwnerExtension); err == nil || store.saved(t) != capabilitywire.OwnerBuiltin {
			t.Fatalf("%s: %v, the owner is %s", when, err, store.saved(t))
		}
	}
	w.role(true)
	refused("on standby")
	store.fail.Store(true)
	w.role(false)
	refused("while the owner is unread")
	store.fail.Store(false)
	w.role(true)
	w.role(false)
	w.connected(1)

	// The database changed since this host read it: nothing is overwritten, and what it says is read again.
	store.handTo(t, capabilitywire.OwnerExtension)
	if err := w.manager.SwitchBot(t.Context(), capabilitywire.OwnerExtension); !errors.Is(err, capabilitywire.ErrNotOwner) {
		t.Fatalf("over another change: %v", err)
	}
	w.connected(0)
	w.unreachable("another hub gave it away")
}

// The database makes a handover wait for a write under the old owner. The manager answers meanwhile.
func TestAHandoverWaitsWithoutHoldingTheManager(t *testing.T) {
	store := openStore(t)
	store.save(t, paired("cli_old"))
	store.handTo(t, capabilitywire.OwnerExtension)
	w := start(t, store, nil)
	eventually(t, "the settings", func() bool { return w.call(assistantwire.FeishuStatusGet, nil) == nil })
	held, err := store.DB.CapabilityTenure(t.Context(), botCapability)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	err = store.AsCapabilityOwner(t.Context(), botCapability, held, func(pgx.Tx) error {
		reads := store.reads.Load()
		go func() { done <- w.manager.SwitchBot(context.Background(), capabilitywire.OwnerBuiltin) }()
		eventually(t, "the handover to begin", func() bool { return w.call(assistantwire.FeishuStatusGet, nil) != nil })
		for range 20 { // each is answered at once, or the write would never end
			if w.meetingClient() {
				t.Error("a client is there during a handover")
			}
		}
		select {
		case err := <-done:
			t.Errorf("the owner changed under the write: %v", err)
		default:
		}
		if got := store.reads.Load(); got != reads {
			t.Errorf("the owner was read %d times during the handover", got-reads)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	bar(false)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	w.connected(1)
}

// Whatever happens in whatever order: at most one connection, none while the extension has the bot, and no client while
// the bot may not be used.
func TestOneConnectionWhateverHappens(t *testing.T) {
	store := openStore(t)
	store.save(t, paired("cli_a"))
	w := start(t, store, nil)
	var pending sync.WaitGroup
	defer pending.Wait()
	rapid.Check(t, func(rt *rapid.T) {
		// What should hold now.
		enabled, standby, unread, stuck := true, true, false, false
		owner := capabilitywire.OwnerBuiltin
		usable := func() bool { return enabled && !standby && !unread && owner == capabilitywire.OwnerBuiltin }
		check := func(did string) {
			if !stuck && !standby && !unread { // a new host's read decides whether there is a client
				eventually(rt, "the settings to be read after "+did, func() bool { return w.call(assistantwire.FeishuStatusGet, nil) == nil })
			}
			if !usable() {
				eventually(rt, "no client after "+did, func() bool { return !w.meetingClient() })
				if w.meetingClient() {
					rt.Fatalf("after %s: the client came back", did)
				}
			}
			if !stuck {
				want := 0
				if usable() {
					want = 1
				}
				steady := 0 // two looks in a row, so that a change on its way is not missed
				eventually(rt, "the connections to settle after "+did, func() bool {
					if live, _, _, _, _ := feishu.counts(); live != want || w.meetingClient() != usable() {
						steady = 0
						return false
					}
					steady++
					return steady == 2
				})
			}
			if _, most, _, broken, _ := feishu.counts(); most > 1 || broken != 0 {
				rt.Fatalf("after %s: %d connections at once, %d under the extension", did, most, broken)
			}
		}

		feishu.release()
		pending.Wait()
		store.fail.Store(false)
		w.role(true)
		check("reset")
		store.save(t, paired("cli_a"))
		store.handTo(t, owner)
		w.role(false)
		standby = false
		check("start")

		for range rapid.IntRange(2, 10).Draw(rt, "steps") {
			switch did := rapid.SampledFrom([]string{"switch", "standby", "host", "elsewhere", "hand over", "outage", "recover", "stick", "release"}).Draw(rt, "do"); did {
			case "switch":
				if unread || standby {
					continue
				}
				on, before := rapid.Bool().Draw(rt, "enabled"), enabled
				enabled = on
				done := make(chan struct{})
				pending.Go(func() {
					defer close(done)
					// A new host refuses a save until it has read the settings: the owner saves again.
					if !within(5*time.Second, func() bool {
						code, out := w.http("PUT", "/api/v1/bots/feishu", map[string]any{"enabled": on})
						if code != http.StatusOK && code != http.StatusServiceUnavailable {
							t.Errorf("the switch: %d %v", code, out)
						}
						return code != http.StatusServiceUnavailable
					}) {
						t.Error("the switch was refused for 5 s")
					}
				})
				// A changed switch is saved before the wait for a stuck connection; an unchanged one waits for nothing.
				eventually(rt, "the switch to be saved", func() bool {
					select {
					case <-done:
						return true
					default:
					}
					var set extmgr.FeishuBotSettings
					_, _ = store.DB.Setting(context.Background(), botSettingsKey, &set)
					return stuck && on != before && set.Enabled == on
				})
				check(did)
			case "standby":
				w.role(true)
				standby, unread = true, false
				if w.meetingClient() {
					rt.Fatal("a standby has a client")
				}
				check(did)
			case "host":
				if standby {
					standby, unread = false, store.fail.Load()
				}
				w.role(false)
				if !usable() && w.meetingClient() {
					rt.Fatal("a new host has a client it may not use")
				}
				check(did)
			case "hand over":
				if standby || unread || stuck {
					continue
				}
				eventually(rt, "the settings to be read", func() bool { return w.call(assistantwire.FeishuStatusGet, nil) == nil })
				to := capabilitywire.OwnerExtension
				if owner == to {
					to = capabilitywire.OwnerBuiltin
				}
				if to == capabilitywire.OwnerBuiltin {
					bar(false)
				}
				if err := w.manager.SwitchBot(context.Background(), to); err != nil {
					rt.Fatalf("hand over to %s: %v", to, err)
				}
				owner, unread = to, store.fail.Load()
				bar(to == capabilitywire.OwnerExtension)
				check(did)
			case "elsewhere": // another hub has it for a while
				w.role(true)
				standby, unread = true, false
				owner = rapid.SampledFrom([]capabilitywire.Owner{capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension}).Draw(rt, "owner")
				store.handTo(t, owner)
				enabled = rapid.Bool().Draw(rt, "enabled")
				set := paired(rapid.SampledFrom([]string{"cli_a", "cli_b"}).Draw(rt, "app"))
				set.Enabled = enabled
				store.save(t, set)
				check(did)
			case "outage":
				if !standby && !unread { // what was read stays, so let a new host's read end first
					eventually(rt, "the settings to be read", func() bool { return w.call(assistantwire.FeishuStatusGet, nil) == nil })
				}
				store.fail.Store(true)
				check(did)
			case "recover":
				store.fail.Store(false)
				if unread { // a promotion reads at once, without the cooldown
					w.role(true)
					w.role(false)
					unread = false
				}
				check(did)
			case "stick":
				feishu.stick()
				stuck = true
			case "release":
				feishu.release()
				pending.Wait()
				stuck = false
				check(did)
			}
		}
	})
}
