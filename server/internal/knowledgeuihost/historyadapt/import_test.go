package historyadapt

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

// Exercise the marketplace process and archive together. Only the source is synthetic.
type historyImportHost struct {
	knowledgeuihost.Host
	assets assistantwire.KBHistoryAssets
	page   connectorwire.HistoryPage
	pages  int
}

func (h *historyImportHost) HistoryAssets(context.Context) (assistantwire.KBHistoryAssets, error) {
	return h.assets, nil
}
func (*historyImportHost) Location(context.Context) *time.Location { return time.UTC }
func (*historyImportHost) JobWake(string)                          {}
func (*historyImportHost) Lang(context.Context) i18n.Lang          { return "en" }
func (*historyImportHost) Notify(context.Context, string, string)  {}

func (*historyImportHost) Logf(string, ...any) {}
func (*historyImportHost) History(context.Context) *assistantwire.KBHistory {
	index := false
	return &assistantwire.KBHistory{Enabled: true, Sources: []assistantwire.KBHistorySource{{Name: "example", Profile: "standard", NeedsSearchIndex: &index}}}
}
func (*historyImportHost) Archives(context.Context) ([]assistantwire.ArchiveSource, error) {
	return []assistantwire.ArchiveSource{{ID: "example", History: true, HistoryFill: "local", Sources: []string{"other"}}}, nil
}
func (h *historyImportHost) HistoryPage(context.Context, string, connectorwire.HistoryQuery) (connectorwire.HistoryPage, error) {
	h.pages++
	return h.page, nil
}

func TestHistoryImportUsesHostRulesAndFiles(t *testing.T) {
	store, err := kb.NewStore(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	// Daily collection keeps the group, but this import keeps only personal windows.
	sel := kb.Defaults()
	sel.Messages.Rules[kb.RuleGroup] = kb.MessageRule{On: true}
	rules := kb.Defaults().Messages
	span, back := 1, 2
	rules.Rules[kb.RuleGroup] = kb.MessageRule{}
	rules.Rules[kb.RuleMentions] = kb.MessageRule{On: true, Context: &span}
	sel.History = map[string]kb.HistorySelection{"example": {Messages: &rules, BackDays: &back}}
	e := &kb.Engine{Store: store, TextDays: 365, Selection: func() *kb.Selection { return &sel }}
	host := &historyImportHost{assets: e.HistoryAssets(func(context.Context, string, bool) bool { return true })}
	_, dispatch := New(host)
	program, err := startProgram()
	if err != nil {
		t.Fatal(err)
	}
	defer program.kill()
	now := time.Now().In(store.Zone())
	start := time.Date(now.Year(), now.Month(), now.Day()-1, 12, 0, 0, 0, store.Zone())
	p := kb.NewHistoryPlan("example")
	chat := connectorwire.HistoryChat{ID: "thread", Kind: "group", Name: "Group", Source: "other"}
	if err := p.Regenerate([]connectorwire.HistoryChat{chat}, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.ApproveHistory(p, now); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 7; i++ {
		id := strconv.Itoa(i)
		host.page.Messages = append(host.page.Messages, kbwire.SourceMessage{ID: id, Type: "TEXT", Text: "line-" + id, At: start.Add(time.Duration(i) * time.Minute), Mentioned: i == 3})
	}
	if ok, err := host.assets.Handoff(t.Context(), "example", "owner", false, &now, host.assets.HistoryRevision()); err != nil || !ok {
		t.Fatal("handoff", err)
	}
	for range 2 {
		if err := dispatch(t.Context(), program, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Closing the shared archive folds the per-line retention decisions
	// into the baseline checked below.
	if err := store.CloseArchive(); err != nil {
		t.Fatal(err)
	}
	reopened, err := kb.NewStore(store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	id := kb.ChatID("other", "thread")
	st, ok, err := reopened.HistoryState(id)
	if err != nil || !ok || st.State != kb.HistoryDone || st.Plan == nil || st.Plan.Days != back || host.pages != 1 {
		t.Fatalf("checkpoint %+v, err %v, pages %d", st, err, host.pages)
	}
	c, ok := reopened.Chat(id)
	if !ok || c.Pending != 0 || c.Connector != "example" || c.HistoryMode != kb.HistoryAnchor {
		t.Fatalf("chat %+v", c)
	}
	dir := filepath.Join(store.Dir, kb.KindChat, id)
	raw, err := os.ReadFile(filepath.Join(dir, "messages", start.Format(time.DateOnly)+".md"))
	text := string(raw)
	if err != nil || strings.Count(text, "line-") != 3 || !strings.Contains(text, "line-2") || !strings.Contains(text, "line-3") || !strings.Contains(text, "line-4") {
		t.Fatalf("window %q, %v", text, err)
	}
	ledger, err := os.ReadFile(filepath.Join(dir, "retention.json"))
	if err != nil || !strings.Contains(string(ledger), kb.RuleMentions) {
		t.Fatalf("retention %s, %v", ledger, err)
	}
}

func TestImportLockAcrossManagers(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	first, err := lockHistory(dir, "first", now)
	if err != nil {
		t.Fatal(err)
	}
	defer first.release()
	if _, err := lockHistory(dir, "second", now); err != errHistoryLocked {
		t.Fatalf("another manager acquired a live writer: %v", err)
	}
	if _, err := lockHistory(dir, "first", now); err != errHistoryLocked {
		t.Fatalf("another wake acquired the same lock: %v", err)
	}
}

type interruptedProgram struct {
	*pairProgram
	cancel  context.CancelFunc
	offered string
}

func (s *interruptedProgram) CallJSON(ctx context.Context, method, path string, body json.RawMessage, condition string, out any) (string, error) {
	var req struct{ Result json.RawMessage }
	if err := json.Unmarshal(body, &req); err != nil {
		return "", err
	}
	var res struct {
		Page *struct{}
		Ref  string
	}
	if json.Unmarshal(req.Result, &res) == nil && res.Page != nil {
		s.offered = res.Ref
		if s.cancel != nil {
			s.cancel()
			return "", context.Canceled
		}
	}
	return s.pairProgram.CallJSON(ctx, method, path, body, condition, out)
}

func TestImportProgramExitBeforeCommit(t *testing.T) {
	p := newPair(t, t.TempDir(), 2, 2, false, pairWhole("whole", 1))
	p.h.config.Sources[0].QuietPeriodsPerDay = &history.KBRange{0, 0}
	p.h.config.Sources[0].IntervalSeconds = &history.KBRange{.000001, .000001} // dispatch waits on the real clock
	_, dispatch := New(p.h)
	first, err := startProgram()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	old := &interruptedProgram{pairProgram: first, cancel: cancel}
	err = dispatch(ctx, old, nil)
	first.kill()
	if err != context.Canceled || old.offered == "" || p.h.pages != 1 {
		t.Fatal("no interrupted read", err, p.h.pages)
	}
	if _, ok, err := p.h.assets.HistoryState("source0-whole"); ok || err != nil {
		t.Fatal("commit survived process exit", err)
	}
	second, err := startProgram()
	if err != nil {
		t.Fatal(err)
	}
	defer second.kill()
	next := &interruptedProgram{pairProgram: second}
	if err = dispatch(t.Context(), next, nil); err != nil {
		t.Fatal(err)
	}
	if next.offered == "" || next.offered == old.offered || p.h.pages != 2 {
		t.Fatal("the replacement must reload the unsaved page with a fresh reference", p.h.pages)
	}
	p.done(t, "whole")
	if st := p.state(t, "whole"); st.Written != 1 {
		t.Fatal("wrong delivery count", st)
	}
}
