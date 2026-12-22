package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/notifylog"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/update"
)

func TestKnowledgeOutageNotice(t *testing.T) {
	s, hub := newQuietServiceOn(t, &memStore{})
	hub.notifyResult = NotifyResult{OK: true, Held: true, Reason: "ln_p1_held"}
	const id = "kb-outage-example"
	for range 2 {
		if err := (knowledgeHost{s, s}).OutageNotice(t.Context(), id, "Knowledge base processing is delayed", "kb.compress failed"); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range hub.pushed() {
		if n.ID != id || n.Kind != NotifyPush || n.Asked || n.Level != "P1" || n.RelatedKey != "kb-outage:"+id || n.Link != "/kb" {
			t.Fatalf("outage push: %+v", n)
		}
	}
	var saved struct {
		Items []assistantwire.NotificationRecord
	}
	if ok, err := s.store().Setting(t.Context(), notifylog.LogSettingKey, &saved); !ok || err != nil {
		t.Fatalf("saved outage notice: found %v, error %v", ok, err)
	}
	if pushes, records := hub.pushed(), saved.Items; len(pushes) != 2 || len(records) != 1 || string(records[0].ID) != id ||
		records[0].Source != "kb_outage" || records[0].PushLevel != "P1" || records[0].Kind != assistantwire.NotificationKindNotifyUser ||
		!records[0].Held || records[0].HeldReason != "ln_p1_held" {
		t.Fatalf("outage pushes: %+v, records: %+v", pushes, records)
	}
}

// needsKnowledgeUIModule skips a test of the knowledge pages' module's behaviour when the build has none
// (persona_without_knowledge_ui, persona_core_only).
func needsKnowledgeUIModule(t testing.TB) {
	t.Helper()
	if !knowledgeuihost.InBuild(moduleswitch.Set{}) {
		t.Skip("the knowledge-ui module is not in this build (persona_without_knowledge_ui, persona_core_only)")
	}
}

// wantHistoryTools are the four tools the history importer lists
// through knowledgeuihost.Tools, in that order.
var wantHistoryTools = []string{"kb_history_plan", "kb_history_status", "kb_history_stop", "kb_history_resume"}

// The history import's files as the core's tests read them from the knowledge base's directory (the module's
// kbhistory/files.go, plan.go and status.go write them): its plans, its STOP and its status.

type historyPlanFile struct {
	Source      string            `json:"source"`
	GeneratedAt time.Time         `json:"generated_at"`
	ApprovedAt  *time.Time        `json:"approved_at,omitempty"`
	Chats       []historyPlanChat `json:"chats"`
	// Approved is what each chat would be read as when the owner approved, ApprovedUnlisted a chat outside the list.
	Approved         map[string]kb.ReadPlan `json:"approved,omitempty"`
	ApprovedUnlisted *kb.ReadPlan           `json:"approved_unlisted,omitempty"`
}

type historyPlanChat struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Muted, Collapsed, Done, Bot, Estimate and FiledAs as the source listed them.
	Muted     bool   `json:"muted,omitempty"`
	Collapsed bool   `json:"collapsed,omitempty"`
	Done      bool   `json:"done,omitempty"`
	Bot       bool   `json:"bot,omitempty"`
	Estimate  int    `json:"estimate"`
	FiledAs   string `json:"filed_as,omitempty"`
}

type historyStopFile struct {
	By   string            `json:"by,omitempty"`
	Code string            `json:"code,omitempty"`
	Args map[string]string `json:"args,omitempty"`
	Text string            `json:"text,omitempty"`
}

type historyStatusLine struct {
	SlowUntil   time.Time `json:"slow_until,omitzero"`
	SlowPending bool      `json:"slow_pending,omitempty"`
}

func historyDirOf(data string) string { return filepath.Join(data, "history") }

func historyPlanPathOf(data, source string) string {
	return filepath.Join(historyDirOf(data), "plan-"+kb.SafeID(source)+".json")
}

func readHistoryJSON(t *testing.T, path string, v any) bool {
	t.Helper()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return true
}

func writeHistoryJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// loadHistoryPlanErr is the source's plan in data; false when there is none (a file that does not read fails the
// test, so the error is always nil).
func loadHistoryPlanErr(t *testing.T, data, source string) (*historyPlanFile, bool, error) {
	t.Helper()
	var p historyPlanFile
	if !readHistoryJSON(t, historyPlanPathOf(data, source), &p) {
		return nil, false, nil
	}
	return &p, true, nil
}

// saveHistoryPlan and writeHistoryStop write a plan and a STOP as the import does.
func saveHistoryPlan(t *testing.T, data string, p historyPlanFile) {
	t.Helper()
	writeHistoryJSON(t, historyPlanPathOf(data, p.Source), p)
}

func writeHistoryStop(t *testing.T, data string, st historyStopFile) {
	t.Helper()
	writeHistoryJSON(t, filepath.Join(historyDirOf(data), "STOP"), st)
}

// readHistoryStop is what STOP says, and whether it is there.
func readHistoryStop(t *testing.T, data string) (historyStopFile, bool) {
	t.Helper()
	var st historyStopFile
	return st, readHistoryJSON(t, filepath.Join(historyDirOf(data), "STOP"), &st)
}

// readHistoryStatus are the sources' lines of status.json.
func readHistoryStatus(t *testing.T, data string) map[string]historyStatusLine {
	t.Helper()
	out := map[string]historyStatusLine{}
	readHistoryJSON(t, filepath.Join(historyDirOf(data), "status.json"), &out)
	return out
}

// historyIndexedNow: the knowledge base the module reaches through its host is open on data and has the search
// index (what the import of data waits for).
func historyIndexedNow(s *Service, data string) bool {
	e := s.knowledge.Current()
	return e != nil && e.Store.Dir == data && e.Store.SearchIndexReady()
}

// With the history import module absent (left out of the build, switched off as knowledge-history, or as knowledge-ui,
// the pages' id it had until #16266) the kb_history_* tools are not offered and answer as unknown, the selection
// page's chat list says the source has no history and asks nothing, an installed provider's checkpoint and markers are
// refused (there is no importer to report on) and module.knowledge-history is not announced. With it, all of these are
// there. module.knowledge-ui, the knowledge pages Android gates, follows only its own id (and is never announced by
// Persona Core alone, modapi.FullEditionClientModules). The marks of what the owner sent from Persona on a knowledge
// base day are the core's: there either way.
func TestKnowledgeUIFollowsItsModule(t *testing.T) {
	coreOnly := update.ThisEdition == nodeproto.EditionCore
	for _, c := range []struct {
		name      string
		off       []string
		on, pages bool
	}{
		{"build", nil, knowledgeuihost.InBuild(moduleswitch.Set{}), !coreOnly},
		{"history import switched off", []string{knowledgeuihost.ModuleID}, false, !coreOnly},
		{"pages switched off", []string{knowledgeuihost.PagesModuleID}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeHub()
			// An installed provider bound to the caller below: without the module only the missing importer refuses it.
			f.hello.KB = &KBSettings{History: &assistantwire.KBHistory{Enabled: true}, ImportProvider: &assistantwire.KBImportProvider{
				Extension: "knowledge-provider", StorageID: "install", InstalledAt: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC),
				Connector: "chat", SourceID: "d1", FiledAs: "chat"}}
			f.answerApp(AppConnectors, assistantwire.ConnectorsArchives, func(json.RawMessage) (any, error) {
				return assistantwire.Archives{Archives: []assistantwire.ArchiveSource{{ID: "chat", History: true}}}, nil
			})
			f.answerApp(AppConnectors, assistantwire.ConnectorsHistoryChats, func(json.RawMessage) (any, error) {
				return assistantwire.HistoryChatsResult{Chats: []connectorwire.HistoryChat{{ID: "d1", Name: "Direct One", Kind: "dm"}}}, nil
			})
			st := &kbSentLedgerStore{kbStore: newKBStore()}
			s := New(Options{Hub: f, Store: func() Store { return st }, Logf: t.Logf, KB: &knowledge.Options{Dir: t.TempDir()}, ModulesOff: c.off})
			t.Cleanup(s.knowledge.End)
			if _, err := s.knowledge.HistoryTool(context.Background(), "kb_history_status", nil); (err == nil || err.Error() != "unknown tool kb_history_status") != c.on {
				t.Fatalf("history import layer %v, want %v: %v", !c.on, c.on, err)
			}
			flags := s.moduleFeatures()
			if slices.Contains(flags, "module."+knowledgeuihost.ModuleID) != c.on || slices.Contains(flags, "module."+knowledgeuihost.PagesModuleID) != c.pages {
				t.Errorf("flags %v: want module.%s %v, module.%s %v", flags, knowledgeuihost.ModuleID, c.on, knowledgeuihost.PagesModuleID, c.pages)
			}
			var names []string
			for _, tool := range s.Tools(context.Background()) {
				names = append(names, tool.Name)
			}
			for _, name := range wantHistoryTools {
				if slices.Contains(names, name) != c.on {
					t.Errorf("tool %s offered: %v (module on: %v)", name, !c.on, c.on)
				}
			}
			if !c.on {
				if _, err := s.runTool(context.Background(), "", "", "kb_history_status", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "unknown tool") {
					t.Errorf("kb_history_status without the module: %v", err)
				}
			}
			kbEng(t, s)
			w := selectionCall(t, s, "GET", "/api/v1/kb/selection/candidates?source=chat", "", roleFull)
			if (w.Code == http.StatusOK) != c.on || !c.on && w.Code != http.StatusNotFound {
				t.Errorf("candidates: HTTP %d %s (module on: %v)", w.Code, w.Body, c.on)
			}
			if n := len(f.appParams(AppConnectors, assistantwire.ConnectorsHistoryChats)); (n > 0) != c.on {
				t.Errorf("asked the source %d times (module on: %v)", n, c.on)
			}
			if day := sentLedgerDay(t, s, st); day.SentOrigin != "available" || day.Messages[0].SentBy != "assistant" || day.Messages[1].SentBy != "" {
				t.Errorf("sent marks (module on: %v): %+v", c.on, day)
			}
			if !c.on {
				if _, _, ok := s.knowledge.ProviderBinding(context.Background(), assistantwire.KBProviderRequest{Extension: "knowledge-provider", StorageID: "install", InstalledAt: "2026-11-01T12:00:00Z"}); !ok {
					t.Fatal("fixture: the binding does not match the caller")
				}
				for _, method := range []string{assistantwire.MethodKBProviderCheckpoint, assistantwire.MethodKBProviderSentMarkers} {
					params := `{}`
					if method == assistantwire.MethodKBProviderSentMarkers {
						params = `{"day":"2026-11-01","approval":"any"}`
					}
					out, handled, err := s.knowledge.RPCRequest(context.Background(), method, json.RawMessage(`{"extension":"knowledge-provider","storage_id":"install","installed_at":"2026-11-01T12:00:00Z","params":`+params+`}`))
					if !handled {
						t.Fatalf("unhandled %s", method)
					}
					requireKBProviderRPCError(t, out, err, "permission_denied", "knowledge import selection unavailable")
				}
			}
		})
	}
}

func TestKnowledgeUIToolsFollowTheModuleSwitchBeforeTheLayerStarts(t *testing.T) {
	for _, c := range []struct {
		name string
		off  []string
		on   bool
	}{{"build", nil, knowledgeuihost.InBuild(moduleswitch.Set{})}, {"switched off", []string{knowledgeuihost.ModuleID}, false}} {
		t.Run(c.name, func(t *testing.T) {
			s := withKnowledge(&Service{moduleSwitch: moduleswitch.Off(c.off...)})
			var names []string
			for _, tool := range s.Tools(context.Background()) {
				names = append(names, tool.Name)
			}
			for _, name := range wantHistoryTools {
				if slices.Contains(names, name) != c.on {
					t.Errorf("tool %s offered before the layer starts: %v (module on: %v)", name, !c.on, c.on)
				}
			}
		})
	}
}

// What an import wrote stays the knowledge base's: with the knowledge-ui module absent (built out or switched off,
// as here) the imported lines read through kb.day as any other, the chat's import state is still there for an
// importer to resume from, and a page written again adds nothing.
func TestImportedHistoryStaysReadableWithoutTheModule(t *testing.T) {
	s := kbServiceOnOpts(t, newFakeHub(), newKBStore(), t.TempDir(), nil, Options{ModulesOff: []string{knowledgeuihost.ModuleID}})
	e := kbEng(t, s)
	y := time.Now().In(e.Store.Zone()).AddDate(0, 0, -1)
	start := time.Date(y.Year(), y.Month(), y.Day(), 9, 0, 0, 0, e.Store.Zone())
	page := make([]kb.SourceMessage, 6)
	for i := range page {
		page[i] = kb.SourceMessage{ID: "m" + strconv.Itoa(i), SenderID: "u1", SenderName: "Alice Example", Type: "TEXT",
			Text: "synthetic imported line " + strconv.Itoa(i), At: start.Add(time.Duration(i) * time.Minute)}
	}
	chat := &kb.Chat{Source: "example", SourceID: "thread", Connector: "example", Kind: "dm", Name: "Example"}
	write := func() int {
		t.Helper()
		added, err := e.WriteHistory(context.Background(), chat, page, kb.HistoryWrite{Mode: kb.HistoryFull})
		if err != nil {
			t.Fatal(err)
		}
		return added
	}
	if added := write(); added != len(page) {
		t.Fatalf("first write added %d lines", added)
	}
	id := kb.ChatID("example", "thread")
	if err := e.Store.PutHistoryState(id, kb.HistoryState{Connector: "example", SourceID: "thread", Source: "example",
		Mode: kb.HistoryFull, Cursor: "m0", Read: 6, Written: 6, State: kb.HistoryRunning, UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if added := write(); added != 0 {
		t.Fatalf("a page read again added %d lines", added)
	}
	params, _ := json.Marshal(assistantwire.KBDayParams{ID: assistantwire.KBEntityID(id), Day: start.Format("2006-01-02")})
	out, _, err := s.knowledge.Request(context.Background(), assistantwire.MethodKBDay, params)
	if err != nil {
		t.Fatal(err)
	}
	day := out.(assistantwire.KBDayResult)
	got := 0
	for _, m := range day.Messages {
		if strings.Contains(m.Text, "synthetic imported line ") {
			got++
		}
	}
	if got != len(page) {
		t.Fatalf("kb.day without the module read %d imported lines, want %d: %+v", got, len(page), day.Messages)
	}
	reopened, err := kb.NewStore(e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if st, ok, err := reopened.HistoryState(id); err != nil || !ok || st.Cursor != "m0" || st.Written != 6 || st.State != kb.HistoryRunning {
		t.Fatalf("import state after a restart: %+v, %v, %v", st, ok, err)
	}
}

// The old pages switch remains authoritative. Direct history choices are
// adopted by the installation during bootstrap (TestHistoryHandoffPostgres).
func TestModulesRowKnowledgeUIAlsoSwitchesOffTheHistoryImport(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		disabled []string
		off      []string
	}{
		{[]string{knowledgeuihost.PagesModuleID}, []string{knowledgeuihost.PagesModuleID, knowledgeuihost.ModuleID}},
		{[]string{knowledgeuihost.PagesModuleID, knowledgeuihost.ModuleID}, []string{knowledgeuihost.PagesModuleID, knowledgeuihost.ModuleID}},
	} {
		st := &memStore{}
		if err := st.PutSetting(ctx, modulesKey, ModuleSwitch{Disabled: c.disabled}); err != nil {
			t.Fatal(err)
		}
		off := ReadModuleSwitch(ctx, st, t.Logf)
		for _, id := range []string{knowledgeuihost.PagesModuleID, knowledgeuihost.ModuleID} {
			if slices.Contains(off, id) != slices.Contains(c.off, id) {
				t.Errorf("disabled %v: switched off %v, want %s off: %v", c.disabled, off, id, slices.Contains(c.off, id))
			}
		}
		var stored ModuleSwitch
		if _, err := st.Setting(ctx, modulesKey, &stored); err != nil || !slices.Equal(stored.Disabled, c.disabled) {
			t.Errorf("the stored row changed: %+v (%v), want disabled %v", stored, err, c.disabled)
		}
		s := New(Options{Hub: newFakeHub(), Store: func() Store { return st }, Logf: t.Logf, KB: &knowledge.Options{Dir: t.TempDir()}, ModulesOff: off})
		if _, err := s.knowledge.HistoryTool(ctx, "kb_history_status", nil); err == nil || err.Error() != "unknown tool kb_history_status" {
			t.Errorf("disabled %v: the history import still runs (%v)", c.disabled, err)
		}
		s.knowledge.End()
	}
}

// kbSentLedgerStore is a store with a sent-as-user ledger: the rows it was given, by connector and time.
type kbSentLedgerStore struct {
	*kbStore
	rows   []db.SentAsUser
	fail   bool   // the ledger does not answer
	onRead func() // runs as the ledger is read
}

func (st *kbSentLedgerStore) SentAsUsersForArchive(_ context.Context, connector string, since, until time.Time) ([]db.SentAsUser, error) {
	if st.onRead != nil {
		st.onRead()
	}
	if st.fail {
		return nil, errors.New("ledger unavailable")
	}
	var out []db.SentAsUser
	for _, row := range st.rows {
		if row.Connector == connector && !row.At.Before(since) && row.At.Before(until) {
			out = append(out, row)
		}
	}
	return out, nil
}

// sentLedgerDay archives two lines of yesterday in a chat of the connector "example", the first sent from Persona
// (st's ledger has it), and gives the day as an extension with sent.read reads it (kb.extension_day).
func sentLedgerDay(t *testing.T, s *Service, st *kbSentLedgerStore) assistantwire.KBDayResult {
	t.Helper()
	e := kbEng(t, s)
	chat := &kb.Chat{ID: "example-thread", Source: "example", SourceID: "thread", Name: "Example"}
	if err := e.Store.PutChat(chat); err != nil {
		t.Fatal(err)
	}
	y := time.Now().In(e.Store.Zone()).AddDate(0, 0, -1)
	at := time.Date(y.Year(), y.Month(), y.Day(), 12, 0, 0, 0, e.Store.Zone())
	// i18n-ignore: the archive's canonical owner label
	owner := "我"
	if err := e.Store.AppendMessages(chat, []kb.Line{{At: at, Sender: owner, Text: "sent from Persona"}, {At: at.Add(time.Minute), Sender: owner, Text: "typed by hand"}}); err != nil {
		t.Fatal(err)
	}
	st.rows = []db.SentAsUser{{ID: 7, At: at.Add(10 * time.Second), Connector: "example", Target: json.RawMessage(`{"chat":"thread"}`), Text: "sent from Persona"}}
	params, _ := json.Marshal(assistantwire.KBDayParams{ID: assistantwire.KBEntityID(chat.ID), Day: at.Format("2006-01-02")})
	out, ok, err := s.knowledge.Request(context.Background(), assistantwire.MethodKBExtensionDay, params)
	if err != nil || !ok {
		t.Fatalf("kb.extension_day: %v %v", ok, err)
	}
	return out.(assistantwire.KBDayResult)
}
