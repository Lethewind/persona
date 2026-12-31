package mainchat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var errSave = errors.New("not saved")

// providers are the main conversation's collaborators in memory. The settings commit one change at a time and renew the
// revision as the assistant's do; everything else records what it was asked.
type providers struct {
	*platformtest.FakeBase
	commits sync.Mutex // one change at a time

	rollingState string

	mu        sync.Mutex
	profile   Profile
	unread    bool
	failSave  error
	rows      map[string]proto.Session
	deleted   map[string]bool
	picks     map[string]models.ModelPick
	started   []assistantwire.StartParams
	failStart error
	onStart   func() // once, while the node is asked, with nothing held here
	onReserve func() // once, as a rotation takes its reservation: after its checks, before its commit
	made      int
	refuse    bool // the watched conversation got a write
	archived  []string
	titles    map[string]string
	followed  [][2]string
	granted   [][2]string
	formers   int
	withdrawn []string
	beside    []map[string]any // each CommitArchived's
}

const box = "box"

func newProviders(t testing.TB) *providers {
	p := &providers{FakeBase: platformtest.NewBase(t), rows: map[string]proto.Session{}, deleted: map[string]bool{},
		picks: map[string]models.ModelPick{}, titles: map[string]string{}}
	p.profile = NewProfile(Selection{}, box, "claude", NewRotationPolicy(true, 240, 100, 7), false)
	p.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceAssistantHandoff {
			return json.RawMessage(`{"summary":"the plan so far","recent":[{"role":"user","text":"hi"}]}`), nil
		}
		return proto.UserInputIndex{}, nil
	})
	return p
}

func (p *providers) chat() *Chat { return New(p, p, p, p, p, p, p, p) }

// withMain makes id the main conversation: idle for eight days.
func (p *providers) withMain(id string) *providers {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.profile.selection = p.profile.selection.Chosen(id, box)
	at := time.Now().Add(-8 * 24 * time.Hour)
	p.rows[id] = proto.Session{MachineID: box, SessionID: id, Assistant: true, Status: proto.StatusIdle, UpdatedAt: at}
	return p
}

func (p *providers) selection() Selection { return p.Profile(context.Background()).selection }

// choose is the user's own choice in the settings, which takes no lock of the main conversation.
func (p *providers) choose(t testing.TB, id string) {
	if err := p.Amend(context.Background(), func(now Profile) (Selection, error) { return now.selection.Chosen(id, box), nil }); err != nil {
		t.Error(err)
	}
}

func (p *providers) once(hook *func()) {
	p.mu.Lock()
	run := *hook
	*hook = nil
	p.mu.Unlock()
	if run != nil {
		run()
	}
}

func (p *providers) commit(change Change, save func() error) error {
	p.commits.Lock()
	defer p.commits.Unlock()
	before := p.Profile(context.Background())
	to, err := change(before)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failSave != nil {
		return p.failSave
	}
	if err := save(); err != nil {
		return err
	}
	p.made++
	p.profile.selection = to.Renewed(before.selection, false, fmt.Sprint("rev", p.made))
	return nil
}

func (p *providers) Profile(context.Context) Profile {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.profile
}

func (p *providers) Saved(ctx context.Context) (Profile, bool) { return p.Profile(ctx), !p.unread }
func (p *providers) Unread() error                             { return errors.New("settings unread") }
func (p *providers) Changed(context.Context)                   {}

func (p *providers) Commit(_ context.Context, change Change) error {
	return p.commit(change, func() error { return nil })
}

func (p *providers) Amend(ctx context.Context, change Change) error { return p.Commit(ctx, change) }

func (p *providers) CommitArchived(ctx context.Context, change Change, away Former, beside map[string]any) error {
	return p.commit(change, func() error {
		p.beside = append(p.beside, maps.Clone(beside))
		if err := p.MemStore().PutSettings(ctx, beside); err != nil {
			return err
		}
		p.archived = append(p.archived, away.session)
		return nil
	})
}

func (p *providers) Find(ctx context.Context, id, _ string) (string, proto.Session, bool) {
	row, ok := p.Row(ctx, box, id)
	return row.MachineID, row, ok
}

func (p *providers) Row(_ context.Context, _, id string) (proto.Session, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	row, ok := p.rows[id]
	return row, ok
}

func (p *providers) Available(_ context.Context, _, id string) error {
	if p.deleted[id] {
		return errors.New("deleted")
	}
	return nil
}

func (p *providers) HistoryKnown(context.Context, string, string) bool { return false }

func (p *providers) ConfirmedMachine(_ context.Context, s Selection, assistant string) string {
	if s.machine == "" {
		return assistant
	}
	return s.machine
}

func (p *providers) ExternalScope(context.Context, string, string) bool { return true }

func (p *providers) NewSessionID() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.made++
	return fmt.Sprint("new", p.made)
}

func (p *providers) StartConversationOn(_ context.Context, in assistantwire.StartParams, main bool) (proto.Session, error) {
	p.once(&p.onStart)
	id := in.NewSessionID
	if id == "" {
		id = p.NewSessionID()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.started = append(p.started, in)
	if p.failStart != nil || !main {
		return proto.Session{}, p.failStart
	}
	row := proto.Session{MachineID: box, SessionID: id, Assistant: true, Status: proto.StatusIdle, UpdatedAt: time.Now()}
	p.rows[id] = row
	return row, nil
}

type watched struct{ p *providers }

func (w watched) Reserve() bool {
	w.p.once(&w.p.onReserve)
	return !w.p.refuse
}
func (watched) End() {}

func (p *providers) Watch(string) (Reservation, bool) { return watched{p}, true }
func (p *providers) Compaction(maincompact.Ref) (bool, time.Time, time.Time) {
	return false, time.Time{}, time.Time{}
}
func (p *providers) Queued(string) int                         { return 0 }
func (p *providers) InMeetingTurn(string, string) bool         { return false }
func (p *providers) HasPendingInteraction(string, string) bool { return false }

func (p *providers) Rename(_, id, title string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.titles[id] = title
}

func (p *providers) Archive(_ context.Context, _, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.archived = append(p.archived, id)
	return nil
}

func (p *providers) Archived(context.Context, string, string) {}
func (p *providers) WithdrawCards(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.withdrawn = append(p.withdrawn, id)
}

func (p *providers) RollingState(context.Context, string, string) string { return p.rollingState }
func (p *providers) TasksFollow(_ context.Context, from, to string) {
	p.followed = append(p.followed, [2]string{from, to})
}
func (p *providers) FormerTasksFollow(context.Context)                    { p.formers++ }
func (p *providers) GrantsMayFollow(context.Context, string, string) bool { return true }
func (p *providers) GrantsFollow(_ context.Context, from, to string) {
	p.granted = append(p.granted, [2]string{from, to})
}
func (p *providers) LauncherAgent(context.Context, string, string) string                { return "claude" }
func (p *providers) RequestCtxLang(context.Context) i18n.Lang                            { return i18n.En }
func (p *providers) InheritCompactWindowOverrides(context.Context, string, string) error { return nil }

func (p *providers) ModelPickOf(_ context.Context, _, sid string) (models.ModelPick, bool) {
	pick, ok := p.picks[sid]
	return pick, ok
}

func (p *providers) ModelPickRefusal(context.Context, string, string, i18n.Lang, bool) error {
	return nil
}

func (p *providers) KeepStartPick(_ context.Context, sess *proto.Session, launcher, model, effort, runtime, channel string, _ bool) {
	p.picks[sess.SessionID] = models.ModelPick{MachineID: sess.MachineID, Launcher: launcher, Model: model, Effort: effort, Runtime: runtime, Channel: channel}
}

func (p *providers) UpdateModelPick(_ context.Context, sid string, change func(models.ModelPick, bool) (*models.ModelPick, bool)) error {
	current, had := p.picks[sid]
	if next, write := change(current, had); write {
		p.picks[sid] = *next
	}
	return nil
}

func (p *providers) ExternalPickContext(ctx context.Context, _, _ string, _ models.ModelPick) (context.Context, error) {
	return ctx, nil
}

func (p *providers) didArchive(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Contains(p.archived, id)
}

func code(err error) string {
	var refused *rpc.Error
	if errors.As(err, &refused) {
		return refused.Code
	}
	return ""
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
