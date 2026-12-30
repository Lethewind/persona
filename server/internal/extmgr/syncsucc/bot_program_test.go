package syncsucc_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/serve"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// These tests run the bot's successor as a real program of a real manager on a real database. The program says what the
// test has it say. Only the assistant is made up: it notes what it is given.

type spoken struct {
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Code   string          `json:"code,omitempty"` // of the hub's refusal
	Error  string          `json:"error,omitempty"`
	PID    int             `json:"pid,omitempty"` // of the program that says it
}

// speaking is the program: what it is told at the socket at, it calls the hub with. Before it is initialized it tries a
// message of its own, and tells how that went. What the hub has it send it tells there too, each on a line of its own.
func speaking(at string) serve.Program {
	send := func(_ context.Context, method string, params json.RawMessage) (any, error) {
		conn, err := net.Dial("unix", at)
		if err != nil {
			return nil, err
		}
		defer conn.Close()
		return struct{}{}, json.NewEncoder(conn).Encode(spoken{Method: method, Params: params, PID: os.Getpid()})
	}
	return serve.Program{ID: "lark", Version: "1.0.0", Namespaces: map[string]serve.Handler{"channel": send}, Init: func(ctx context.Context, _ extension.InitializeParams, hub *serve.Hub) (map[string]any, error) {
		conn, err := net.Dial("unix", at)
		if err != nil {
			return nil, err
		}
		say := func(method string, params json.RawMessage) spoken {
			err := hub.Call(ctx, method, params, nil)
			var re *rpc.Error
			if errors.As(err, &re) {
				return spoken{Code: re.Code, Error: re.Message}
			}
			if err != nil {
				return spoken{Code: "-", Error: err.Error()}
			}
			return spoken{}
		}
		in, out := json.NewDecoder(conn), json.NewEncoder(conn)
		early := say("channel.receive", json.RawMessage(`{"contribution":"feishu","message":{"id":"om_early","text":"early","owner":true}}`))
		early.PID = os.Getpid()
		_ = out.Encode(early)
		go func() {
			for {
				var next spoken
				if in.Decode(&next) != nil {
					return
				}
				_ = out.Encode(say(next.Method, next.Params))
			}
		}()
		return nil, nil
	}}
}

type program struct {
	conn net.Conn
	in   *json.Decoder
	out  *json.Encoder
	// early is how its message from before it was initialized went.
	early spoken
}

func (p *program) say(t *testing.T, method, params string) spoken {
	t.Helper()
	if err := p.out.Encode(spoken{Method: method, Params: json.RawMessage(params)}); err != nil {
		t.Fatal(err)
	}
	_ = p.conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	var got spoken
	if err := p.in.Decode(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

// botStore is the database with saves of the bot's settings, and reads of its owner, that can fail.
type botStore struct {
	*db.DB
	url    string
	fail   atomic.Bool
	unread atomic.Bool
	asked  atomic.Int32           // reads of the owner that failed
	after  atomic.Pointer[func()] // done once the owner was asked for alone
}

func (s *botStore) CapabilityTenure(ctx context.Context, capability string) (capabilitywire.Tenure, error) {
	if capability == "lark.bot" && s.unread.Load() {
		s.asked.Add(1)
		return capabilitywire.Tenure{}, errors.New("synthetic outage")
	}
	return s.DB.CapabilityTenure(ctx, capability)
}

func (s *botStore) PutSetting(ctx context.Context, key string, v any) error {
	if key == "bots.feishu" && s.fail.Load() {
		return errors.New("synthetic outage")
	}
	return s.DB.PutSetting(ctx, key, v)
}

func (s *botStore) PutSettingsAsOwner(ctx context.Context, hold capabilitywire.Hold, values map[string]any) error {
	if _, bot := values["bots.feishu"]; bot && s.fail.Load() {
		return errors.New("synthetic outage")
	}
	err := s.DB.PutSettingsAsOwner(ctx, hold, values)
	if len(values) == 0 {
		if after := s.after.Swap(nil); after != nil {
			(*after)()
		}
	}
	return err
}

type successor struct {
	t        *testing.T
	store    *botStore
	manager  *extmgr.Manager
	programs chan *program
	stop     func()
	mu       sync.Mutex
	given    []spoken // what the assistant was given
	sent     []spoken // what the programs were given to send
	away     bool     // the assistant takes nothing
	log      []string
}

// hand changes the bot's owner in the database alone, as another hub does.
func (s *botStore) hand(t *testing.T, owners ...capabilitywire.Owner) capabilitywire.Tenure {
	t.Helper()
	held, err := s.CapabilityTenure(t.Context(), "lark.bot")
	if err != nil {
		t.Fatal(err)
	}
	for _, to := range owners {
		id := map[capabilitywire.Owner]capabilitywire.SuccessorID{capabilitywire.OwnerExtension: "lark"}[to]
		if held, err = s.ChangeCapabilityOwner(t.Context(), "lark.bot", held, to, id, func(pgx.Tx) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	return held
}

const groupBot = `{"enabled":true,"app_id":"cli_example","token_source":"extension","token_provider":"example/tokens","domain":"http://127.0.0.1:1",
	"owner":{"open_id":"ou_owner","chat_id":"oc_owner","at":"2026-01-01T00:00:00Z"},
	"group_access":{"mode":"everyone_in_allowed_chats","allowed_chats":[{"id":"oc_group"}]}}`

func successorStore(t *testing.T) *botStore {
	t.Helper()
	if !botport.InBuild() {
		t.Skip("the lark module is not in this build")
	}
	store := &botStore{}
	store.DB, store.url = openStoreAt(t)
	for key, v := range map[string]string{"bots.feishu": groupBot, "extension_sandbox": `{"seeded":true,"on":{"lark":false}}`} {
		if err := store.PutSetting(t.Context(), key, json.RawMessage(v)); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func startSuccessor(t *testing.T, store *botStore) *successor {
	t.Helper()
	dir, err := os.MkdirTemp("", "bp-") // short: sockets live under it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	at := filepath.Join(dir, "speak.sock")
	listener, err := net.Listen("unix", at)
	if err != nil {
		t.Fatal(err)
	}
	s := &successor{t: t, store: store, programs: make(chan *program, 8)}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			p := &program{conn: conn, in: json.NewDecoder(conn), out: json.NewEncoder(conn)}
			if p.in.Decode(&p.early) != nil {
				continue
			}
			if p.early.Method == "" {
				s.programs <- p
				continue
			}
			s.mu.Lock()
			s.sent = append(s.sent, p.early)
			s.mu.Unlock()
			_ = conn.Close()
		}
	}()
	spec, err := extension.ParseMarket(extension.Official.Spec)
	if err != nil {
		t.Fatal(err)
	}
	files := packageFiles(t, "lark", "1.0.0", `"activation_events":["on_startup"],"permissions":{"storage":{"records":["chat"]}},"contributes":{"channel":[
		{"id":"feishu","name":"Successor","kind":"im","capabilities":{"asks":"buttons"}},{"id":"examplechat","name":"Ordinary","kind":"im","capabilities":{}}]}`)
	files["bin/run"] = strings.Replace(files["bin/run"], "SYNCSUCC_TEST_PLUGIN=1", "SYNCSUCC_TEST_PLUGIN=1 SYNCSUCC_TEST_SPEAKS="+at, 1)
	now := time.Now().UTC()
	row := extension.Record{Granted: extension.Permissions{Storage: &extension.StoragePermission{Records: []string{"chat"}}}, ID: "lark", Source: extension.SourceInstalled, Origin: extension.MarketOrigin(extension.MarketID(spec), "lark"),
		MarketKey: extension.Official.SigningKey, Version: "1.0.0", Manifest: json.RawMessage(files[extension.ManifestFile]), Enabled: true, InstalledAt: now, UpdatedAt: now}
	for name, body := range files {
		path := filepath.Join(dir, "home", "extensions", "installed", row.StorageKey(), row.Version, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(body), 0o755)); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.PutExtension(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	s.manager = extmgr.New(extmgr.Options{Dir: filepath.Join(dir, "home"), Store: store, Lang: func() i18n.Lang { return i18n.En },
		Config: &extmgr.Config{Listen: ":18660", Token: "synthetic", PublicURL: "http://hub.example:18660"},
		Assistant: func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.given = append(s.given, spoken{Method: method, Params: slices.Clone(params)})
			if s.away {
				return nil, errors.New("synthetic outage") // as when it stays away, without the minute the hub waits for it then
			}
			return json.RawMessage(`{"status":"answered","text":"Done"}`), nil
		},
		Logf: func(format string, args ...any) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.log = append(s.log, fmt.Sprintf(format, args...))
		}})
	run, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.manager.Run(run) }()
	s.stop = sync.OnceFunc(func() { cancel(); <-done; _ = listener.Close() })
	t.Cleanup(s.stop)
	select {
	case <-s.manager.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("the manager did not start")
	}
	return s
}

func (s *successor) program() *program {
	s.t.Helper()
	select {
	case p := <-s.programs:
		// It is ready only after it said so: a call of a channel that is not reserved goes through from then on.
		if !soon(func() bool {
			return p.say(s.t, "channel.status", `{"contribution":"feishu"}`).Code == "" || s.owner() != capabilitywire.OwnerExtension
		}) {
			s.t.Fatal("the program was never ready")
		}
		return p
	case <-time.After(30 * time.Second):
		s.t.Fatalf("the program did not start: %s", strings.Join(s.log, "\n"))
		return nil
	}
}

func (s *successor) owner() capabilitywire.Owner {
	held, err := s.store.CapabilityTenure(s.t.Context(), "lark.bot")
	if err != nil {
		s.t.Fatal(err)
	}
	return held.Owner
}

// took are the params of what the assistant was given with method.
func (s *successor) took(method string) []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []json.RawMessage
	for _, g := range s.given {
		if g.Method == method {
			out = append(out, g.Params)
		}
	}
	return out
}

func soon(ok func() bool) bool {
	tick, end := time.NewTicker(5*time.Millisecond), time.After(10*time.Second)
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

func refused(t *testing.T, what, code string, got spoken) {
	t.Helper()
	if got.Code != code {
		t.Fatalf("%s: %q %q, want %q", what, got.Code, got.Error, code)
	}
}

// What the bot's program says goes on as the owner it was started under, not as the program would have it. The channel beside it
// that is not reserved says nothing of an owner, and goes on after the bot changed hands.
func TestAProgramSpeaksAsTheOwnerItWasStartedUnder(t *testing.T) {
	store := successorStore(t)
	first := store.hand(t, capabilitywire.OwnerExtension)
	s := startSuccessor(t, store)
	p := s.program()
	refused(t, "before it was initialized", extension.CodePermissionDenied, p.early)
	n := 0
	receive := func(p *program, id string, want int64) {
		t.Helper()
		n++
		refused(t, "a message", "", p.say(t, "channel.receive", fmt.Sprintf(`{"contribution":%q,"owner_generation":99,"generation":99,
			"message":{"id":"om_%d","text":"hello","chat_id":"oc_owner","chat_kind":"direct","owner":true,"owner_generation":99,"generation":99}}`, id, n)))
		got := s.took(assistantwire.MethodChannelReceive)
		var in assistantwire.ChannelReceive
		if err := json.Unmarshal(got[len(got)-1], &in); err != nil || len(got) != n || in.Channel != id || in.OwnerGeneration != want {
			t.Fatalf("message %d: %d given, the last %s %v, want generation %d", n, len(got), got[len(got)-1], err, want)
		}
	}
	presses := 0
	press := func(p *program, want int64) {
		t.Helper()
		presses++
		refused(t, "a press", "", p.say(t, "channel.press", `{"contribution":"feishu","message_id":"om_ask","token":"tok","action":"allow","owner":true}`))
		got := s.took(assistantwire.MethodChannelPress)
		var in assistantwire.ChannelPress
		if err := json.Unmarshal(got[len(got)-1], &in); err != nil || len(got) != presses || in.OwnerGeneration != want {
			t.Fatalf("press %d: %d given, the last %s %v, want generation %d", presses, len(got), got[len(got)-1], err, want)
		}
	}
	receive(p, "feishu", first.Generation)
	press(p, first.Generation)
	receive(p, "examplechat", 0)

	last := store.hand(t, capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension)
	receive(p, "examplechat", 0)

	for _, on := range []bool{false, true} {
		(&managed{t: t, manager: s.manager}).do("PUT", "/api/v1/extensions/lark/-/enabled", map[string]any{"enabled": on}, http.StatusOK)
	}
	p = s.program()
	refused(t, "before it was initialized again", extension.CodePermissionDenied, p.early)
	receive(p, "feishu", last.Generation)
	press(p, last.Generation)
}

// A program that was started while the built-in had the bot does not serve it, whoever has it later.
func TestAProgramStartedUnderTheBuiltinSpeaksForNobody(t *testing.T) {
	store := successorStore(t)
	s := startSuccessor(t, store)
	p := s.program()
	for _, later := range []bool{false, true} {
		if later {
			store.hand(t, capabilitywire.OwnerExtension)
		}
		for method, params := range map[string]string{
			"channel.receive": `{"contribution":"feishu","message":{"id":"om_1","text":"hello","chat_id":"oc_owner","chat_kind":"direct","owner":true}}`,
			"channel.press":   `{"contribution":"feishu","message_id":"om_ask","token":"tok","action":"allow","owner":true}`,
			"channel.status":  `{"contribution":"feishu"}`,
		} {
			refused(t, method, extension.CodePermissionDenied, p.say(t, method, params))
		}
	}
	if got := len(s.took(assistantwire.MethodChannelReceive)) + len(s.took(assistantwire.MethodChannelPress)); got != 0 {
		t.Fatalf("the assistant was given %d of them", got)
	}
}

// An owner that cannot be read as the program starts is no answer: it is not started without its channel, which it would
// stay without, but tried again.
func TestAProgramIsStartedAgainUntilItsOwnerIsRead(t *testing.T) {
	store := successorStore(t)
	held := store.hand(t, capabilitywire.OwnerExtension)
	store.unread.Store(true)
	s := startSuccessor(t, store)
	if !soon(func() bool { return store.asked.Load() > 0 }) {
		t.Fatal("the owner was not read")
	}
	select {
	case p := <-s.programs:
		t.Fatalf("it runs, and its message went %+v", p.early)
	default:
	}
	store.unread.Store(false)
	p := s.program()
	refused(t, "a message", "", p.say(t, "channel.receive", `{"contribution":"feishu","message":{"id":"om_1","text":"hello","chat_id":"oc_owner","chat_kind":"direct","owner":true}}`))
	var in assistantwire.ChannelReceive
	if err := json.Unmarshal(s.took(assistantwire.MethodChannelReceive)[0], &in); err != nil || in.OwnerGeneration != held.Generation {
		t.Fatalf("given as generation %d, %v", in.OwnerGeneration, err)
	}
}

const question = "what is the synthetic launch word"

func visitor(id string) string {
	return fmt.Sprintf(`{"contribution":"feishu","message":{"id":%q,"text":%q,"chat_id":"oc_group","chat_kind":"topic","topic_id":"omt_1","topic_root":"om_root","owner":false,
		"guest":{"version":2,"sender_id":"ou_visitor","chat_id":"oc_group","trigger":"mention","request_id":%q}}}`, id, question, id)
}

// holding are the tables of the database that have the words in any column.
func (s *botStore) holding(t *testing.T, words string) []string {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, s.url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	rows, err := conn.Query(ctx, `SELECT quote_ident(tablename) FROM pg_tables WHERE schemaname = 'public'`)
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) < 50 {
		t.Fatalf("%d tables, %v", len(tables), err)
	}
	var out []string
	for _, table := range tables {
		var n int
		if err := conn.QueryRow(ctx, `SELECT count(*) FROM `+table+` r WHERE strpos(r::text, $1) > 0`, words).Scan(&n); err != nil {
			t.Fatal(table, err)
		}
		if n > 0 {
			out = append(out, table)
		}
	}
	slices.Sort(out)
	return out
}

func (s *botStore) visitors(t *testing.T) []assistantwire.FeishuGuestSource {
	t.Helper()
	var set extmgr.FeishuBotSettings
	if _, err := s.Setting(t.Context(), "bots.feishu", &set); err != nil {
		t.Fatal(err)
	}
	return set.GuestSources
}

// A visitor's question is kept by its ids before the program hears that it was taken, and is given to the assistant once.
// The words are nowhere: not in any table, not in the log. It never becomes a message of the owner's.
func TestAVisitorsQuestionIsKeptByItsIds(t *testing.T) {
	store := successorStore(t)
	store.hand(t, capabilitywire.OwnerExtension)
	s := startSuccessor(t, store)
	p := s.program()
	ask := func(id, params, code string, kept, given int) {
		t.Helper()
		refused(t, id, code, p.say(t, "channel.receive", params))
		if got := len(store.visitors(t)); got != kept {
			t.Fatalf("%s: %d kept, want %d", id, got, kept)
		}
		if !soon(func() bool { return len(s.took(assistantwire.MethodFeishuGuest)) >= given }) || len(s.took(assistantwire.MethodFeishuGuest)) != given {
			t.Fatalf("%s: the assistant was given %d, want %d", id, len(s.took(assistantwire.MethodFeishuGuest)), given)
		}
	}
	store.fail.Store(true)
	ask("om_1, not saved", visitor("om_1"), assistantwire.CodeTryAgain, 0, 0)
	store.fail.Store(false)
	ask("om_1", visitor("om_1"), "", 1, 1)
	ask("om_1 again", visitor("om_1"), "", 1, 1)
	var turn assistantwire.FeishuGuestTurn
	if err := json.Unmarshal(s.took(assistantwire.MethodFeishuGuest)[0], &turn); err != nil || turn.Question != question || turn.ChatID != "oc_group" || turn.Conversation != "omt_1" {
		t.Fatalf("asked %+v, %v", turn, err)
	}
	if src := store.visitors(t)[0]; src.MessageID != "om_1" || src.ChatID != "oc_group" || src.Sender != "ou_visitor" || src.Conv != "omt_1" || !src.InThread || src.ID != turn.ID {
		t.Fatalf("kept %+v", src)
	}

	for what, change := range map[string][2]string{
		"another request": {`"request_id":"om_2"`, `"request_id":"om_x"`}, "another chat": {`"guest":{"version":2,"sender_id":"ou_visitor","chat_id":"oc_group"`, `"guest":{"version":2,"sender_id":"ou_visitor","chat_id":"oc_x"`},
		"a private chat": {`"chat_kind":"topic"`, `"chat_kind":"direct"`}, "nobody": {`"sender_id":"ou_visitor"`, `"sender_id":""`},
	} {
		changed := strings.Replace(visitor("om_2"), change[0], change[1], 1)
		if changed == visitor("om_2") {
			t.Fatal(what, "changes nothing")
		}
		ask(what, changed, assistantwire.CodeGuestIgnored, 1, 1)
	}

	// The bot went away and came back: what this program still says is kept nowhere.
	store.hand(t, capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension)
	ask("om_3, from the old program", strings.Replace(visitor("om_3"), "omt_1", "omt_3", 1), extension.CodePermissionDenied, 1, 1)

	if got := store.holding(t, question); len(got) != 0 {
		t.Fatalf("the words are in %v", got)
	}
	if got := store.holding(t, "om_1"); !slices.Equal(got, []string{"settings"}) {
		t.Fatalf("its id is in %v, want the bot's settings alone", got)
	}
	if got := store.holding(t, string(turn.ID)); !slices.Contains(got, "settings") || len(got) < 2 {
		t.Fatalf("its own id is in %v, want the audit too", got)
	}
	if got := len(s.took(assistantwire.MethodChannelReceive)) + len(s.took(assistantwire.MethodFeishuMessage)); got != 0 {
		t.Fatalf("%d of them came as the owner's", got)
	}
	s.mu.Lock()
	log := strings.Join(s.log, "\n")
	s.mu.Unlock()
	if strings.Contains(log, question) {
		t.Fatal("the words are in the log")
	}

	// A restart asks nothing again, and the same message brings no second answer.
	s.stop()
	s = startSuccessor(t, store)
	p = s.program()
	ask("om_1 after a restart", visitor("om_1"), "", 1, 0)
}

// A program from before says how the channel is, and brings visitors who may not ask. None of it shows: not the state, not
// the request, not the refusal, and the chat's one note is left for the program that is there now.
func TestAProgramFromBeforeLeavesNothing(t *testing.T) {
	store := successorStore(t)
	store.hand(t, capabilitywire.OwnerExtension)
	s := startSuccessor(t, store)
	web := &managed{t: t, manager: s.manager}
	p := s.program()
	account := func() string {
		raw, _, err := s.manager.AppCall(t.Context(), assistantwire.AppCall{AppID: assistantwire.AppChannels, Method: assistantwire.ChannelsList})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	requests := func() int {
		got, _ := web.do("GET", "/api/v1/bots/feishu/group-access", nil, http.StatusOK)["recent_requests"].([]any)
		return len(got)
	}
	status := func(name string) string {
		return fmt.Sprintf(`{"contribution":"feishu","state":"connected","account":{"name":%q}}`, name)
	}
	stranger := func(id string) string { return strings.ReplaceAll(visitor(id), "oc_group", "oc_elsewhere") }
	busy := func(id string) string { return visitor(id) } // the topic of om_1, which is not answered yet
	refusals := func() int { return len(store.holding(t, "bot_guest_refused")) }

	refused(t, "its state", "", p.say(t, "channel.status", status("before the handover")))
	refused(t, "a question", "", p.say(t, "channel.receive", visitor("om_1")))
	if got := account(); !strings.Contains(got, "before the handover") || requests() != 0 {
		t.Fatalf("%d requests, channels %s", requests(), got)
	}
	store.hand(t, capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension)
	for what, call := range map[string][2]string{
		"its state": {"channel.status", status("after the handover")}, "a stranger": {"channel.receive", stranger("om_2")},
		"a second question": {"channel.receive", busy("om_3")}, "a long one": {"channel.receive", strings.Replace(visitor("om_4"), question, strings.Repeat("x", 3000), 1)},
	} {
		refused(t, what, extension.CodePermissionDenied, p.say(t, call[0], call[1]))
	}
	if got := account(); strings.Contains(got, "after the handover") || requests() != 0 || refusals() != 0 {
		t.Fatalf("%d requests, %d refusals, channels %s", requests(), refusals(), got)
	}

	for _, on := range []bool{false, true} {
		web.do("PUT", "/api/v1/extensions/lark/-/enabled", map[string]any{"enabled": on}, http.StatusOK)
	}
	p = s.program()
	refused(t, "its state", "", p.say(t, "channel.status", status("the one there now")))
	refused(t, "a stranger", "", p.say(t, "channel.receive", stranger("om_2")))
	refused(t, "a second question", "", p.say(t, "channel.receive", busy("om_3")))
	if got := account(); !strings.Contains(got, "the one there now") || requests() != 1 || refusals() == 0 {
		t.Fatalf("now: %d requests, %d refusals, channels %s", requests(), refusals(), got)
	}

	// The bot changes hands after this one was let in: it is not kept.
	kept := len(store.visitors(t))
	turn := func() { store.hand(t, capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension) }
	store.after.Store(&turn)
	refused(t, "on the way", extension.CodePermissionDenied, p.say(t, "channel.receive", strings.Replace(visitor("om_5"), "omt_1", "omt_5", 1)))
	if got := len(store.visitors(t)); got != kept {
		t.Fatalf("%d kept, want %d", got, kept)
	}
}

// While the assistant is away the hub tells the owner once of a message that did not get through. A program from before a
// handover does not use that up, nor is anything it brings handed on: the owner hears of it from the one that is there now.
func TestAProgramFromBeforeLeavesTheOwnersNoticeAlone(t *testing.T) {
	store := successorStore(t)
	store.hand(t, capabilitywire.OwnerExtension)
	s := startSuccessor(t, store)
	p := s.program()
	store.hand(t, capabilitywire.OwnerBuiltin, capabilitywire.OwnerExtension)
	s.mu.Lock()
	s.away = true
	s.mu.Unlock()
	const message = `{"contribution":"feishu","message":{"id":"om_1","text":"hello","chat_id":"oc_owner","chat_kind":"direct","owner":true}}`
	for method, params := range map[string]string{"channel.receive": message,
		"channel.press": `{"contribution":"feishu","message_id":"om_ask","token":"tok","action":"allow","owner":true}`} {
		if got := p.say(t, method, params); got.Code != extension.CodePermissionDenied {
			t.Errorf("%s from before: %q %q", method, got.Code, got.Error)
		}
	}
	if got := append(s.took(assistantwire.MethodChannelReceive), s.took(assistantwire.MethodChannelPress)...); len(got) != 0 {
		t.Errorf("handed on with the owner's actions: %s", got)
	}

	for _, on := range []bool{false, true} {
		(&managed{t: t, manager: s.manager}).do("PUT", "/api/v1/extensions/lark/-/enabled", map[string]any{"enabled": on}, http.StatusOK)
	}
	p = s.program()
	for range 2 {
		if got := p.say(t, "channel.receive", message); got.Code == "" && got.Error == "" {
			t.Fatal("taken while the assistant is away")
		}
	}
	told := func() (by []int) {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, m := range s.sent {
			if strings.Contains(string(m.Params), "om_1") {
				by = append(by, m.PID)
			}
		}
		return by
	}
	if !soon(func() bool { return slices.Contains(told(), p.early.PID) }) || len(told()) != 1 {
		t.Fatalf("the owner was told by %v, want once by %d", told(), p.early.PID)
	}
}

func TestProgramVisitorRepliesOnlyAtSource(t *testing.T) {
	store := successorStore(t)
	held := store.hand(t, capabilitywire.OwnerExtension)
	s := startSuccessor(t, store)
	p := s.program()
	raw, ok, err := s.manager.AppCall(t.Context(), assistantwire.AppCall{AppID: assistantwire.AppChannels, Method: assistantwire.ChannelsList, Params: json.RawMessage(`{}`)})
	if err != nil || !ok || strings.Count(string(raw), `"id":"feishu"`) != 1 || !strings.Contains(string(raw), `"plugin":"lark"`) {
		t.Fatalf("provider list %s, %v", raw, err)
	}
	refused(t, "visitor", "", p.say(t, "channel.receive", visitor("om_source")))
	if !soon(func() bool { return len(s.took(assistantwire.MethodFeishuGuest)) == 1 }) {
		t.Fatal("missing guest question")
	}
	src := store.visitors(t)[0]
	if src.Generation != held.Generation {
		t.Fatalf("wrong source generation %d", src.Generation)
	}
	reply := func(parent string) error {
		_, _, err := s.manager.AppCall(t.Context(), assistantwire.AppCall{AppID: assistantwire.AppFeishu, Method: assistantwire.FeishuText, Params: json.RawMessage(fmt.Sprintf(`{"guest":%q,"text":"answer","reply_to":%q}`, src.ID, parent))})
		return err
	}
	if reply("om_elsewhere") == nil {
		t.Fatal("wrong target")
	}
	if err := reply("om_source"); err != nil {
		t.Fatal(err)
	}
	if reply("") == nil {
		t.Fatal("replayed visitor reply")
	}
	if !soon(func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.sent) > 0 }) {
		t.Fatal("no delivery")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sent) != 1 || s.sent[0].Method != "send" || !strings.Contains(string(s.sent[0].Params), `"reply_to":"om_source"`) {
		t.Fatalf("not a single anchored reply: %+v", s.sent)
	}
}

func TestProgramMustUseTheSavedChat(t *testing.T) {
	store := successorStore(t)
	store.hand(t, capabilitywire.OwnerExtension)
	s := startSuccessor(t, store)
	p := s.program()
	for _, payload := range []string{
		`"chat_id":"oc_wrong","chat_kind":"direct"`,
		`"chat_id":"oc_group","chat_kind":"group"`,
		`"chat_id":"oc_owner","chat_kind":"direct","thread":"other"`,
		`"chat_id":"oc_owner","chat_kind":"group"`,
	} {
		refused(t, payload, extension.CodePermissionDenied, p.say(t, "channel.receive", `{"contribution":"feishu","message":{"id":"om_event","text":"hello","owner":true,`+payload+`}}`))
	}
	if len(s.took(assistantwire.MethodChannelReceive)) != 0 {
		t.Fatal("unverified owner message delivered")
	}
}
