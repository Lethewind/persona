package a2ahop

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Read the real logical index with one spelling per machine and no physical aliases.
type receiptHistory struct {
	logicalhistory.Host
	logicalhistory.DeviceServices
	logicalhistory.HistoryFeedServices
	st *db.DB
}

func (h receiptHistory) Store() platform.Store    { return h.st }
func (receiptHistory) Logf(string, ...any)        {}
func (receiptHistory) DeviceLayer() ports.Devices { return nil }
func (receiptHistory) ForgetSearchRefusals()      {}
func (receiptHistory) PhysicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error) {
	return conversationhistory.IndexLookup(index, func(m string) []string { return []string{m} })(machine, session)
}

// Keep the node list distinct from session.get. The manager handles the actual lookup and send calls.
type receiptDeliveryDeps struct {
	*admissionTestDeps
	host    Host
	history *logicalhistory.Component
	rows    map[Ref]proto.Session
}

func (d *receiptDeliveryDeps) Store() platform.Store { return d.host.Store() }
func (d *receiptDeliveryDeps) NodeSession(m, s string) (proto.Session, bool) {
	row, ok := d.rows[Ref{m, s}]
	return row, ok
}
func (d *receiptDeliveryDeps) Session(_ context.Context, m, s string) (proto.Session, bool) {
	return d.NodeSession(m, s)
}
func (d *receiptDeliveryDeps) Sessions(_ context.Context, machine string) ([]proto.Session, error) {
	var rows []proto.Session
	for ref, row := range d.rows {
		if ref.Machine == machine {
			rows = append(rows, row)
		}
	}
	return rows, nil
}
func (d *receiptDeliveryDeps) ProbeUnlistedSession(_ context.Context, machine, session string, _ bool) SessionPresenceView {
	_, listed := d.NodeSession(machine, session)
	return SessionPresenceView{Listed: listed, Absent: !listed}
}
func (d *receiptDeliveryDeps) Call(ctx context.Context, device, method string, params, out any) error {
	return d.host.Call(ctx, device, method, params, out)
}
func (d *receiptDeliveryDeps) SessionNow(ctx context.Context, m, s string) (proto.Session, bool, error) {
	var res struct {
		Session proto.Session
		OK      bool
	}
	err := d.Call(ctx, m, assistantwire.DeviceSessionGet, map[string]string{"session_id": s}, &res)
	return res.Session, res.OK, err
}
func (d *receiptDeliveryDeps) ReceiptRoute(m, s string) ReceiptRouteView {
	return ResolveReceiptRoute(m, s, d.history.ReceiptRoute, d.NodeSession, func(string, proto.Session) bool { return false })
}
func (*receiptDeliveryDeps) RefusalStops(context.Context, string, string) bool { return false }
func (*receiptDeliveryDeps) RecordDeliveredHop(context.Context, *Task, Event)  {}
func (*receiptDeliveryDeps) AdoptedTaskEntry(context.Context, string, proto.Session) prompts.TaskHandoff {
	return prompts.TaskHandoff{}
}

type ReceiptFixture struct {
	*Engine
	deps *receiptDeliveryDeps
	st   *db.DB
	cfg  assistantwire.A2AConfig
	task *Task
	i    int
}

func NewReceiptFixture(t *testing.T, st *db.DB, host Host, rows map[Ref]proto.Session, parent, child Ref) *ReceiptFixture {
	t.Helper()
	h := receiptHistory{st: st}
	d := &receiptDeliveryDeps{newAdmissionTestDeps(nil, 1), host, logicalhistory.New(h, logicalhistory.WithDeviceServices(h), logicalhistory.WithHistoryFeedServices(h)), rows}
	f := &ReceiptFixture{
		Engine: New(d, &WakeBook{NowFn: time.Now}, nil), deps: d, st: st,
		cfg: assistantwire.A2AConfig{Machines: []string{parent.Machine, child.Machine}, PublicURL: "https://persona.example.com"},
	}
	task, err := f.A2AStart(t.Context(), st, f.cfg, a2aSessionCaller(parent), child, "request", "", "Work.", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.task = task
	if started := f.process(t, f.cfg); started.State != a2aWorking || started.Events[0].Delivery != a2aDelivered {
		t.Fatalf("request did not reach child: %+v", started)
	}
	f.task, err = f.A2AMutate(t.Context(), st, f.cfg, a2aSessionCaller(child), task.ID, func(task *Task) (bool, error) {
		return Report(task, child, "done", a2aComplete, "Finished.")
	})
	if err != nil {
		t.Fatal(err)
	}
	f.i = len(f.task.Events) - 1
	return f
}

func (f *ReceiptFixture) process(t *testing.T, cfg assistantwire.A2AConfig) *Task {
	t.Helper()
	read := func() *Task {
		task, err := DecodeA2A(f.st.A2AGet(t.Context(), f.task.ID))
		if err != nil || task == nil {
			t.Fatalf("get task %s: %v %v", f.task.ID, task, err)
		}
		return task
	}
	if err := f.A2AProcess(t.Context(), f.st, cfg, read()); err != nil {
		t.Fatal(err)
	}
	return read()
}

func (f *ReceiptFixture) senderDone() {
	ref := f.task.Source()
	row := f.deps.rows[ref]
	row.Status, row.State = proto.StatusDone, proto.StateIdle
	f.deps.rows[ref] = row
}

func (f *ReceiptFixture) CheckRefused(t *testing.T, aged bool) {
	t.Helper()
	refused := f.cfg
	refused.Machines = []string{f.task.TargetMachine}
	task, i := f.process(t, refused), f.i
	if e := task.Events[i]; e.Delivery != a2aQueued || e.WaitingSince.IsZero() {
		t.Fatalf("refused sender did not start the receipt's window: %+v", e)
	}
	if aged {
		task.Events[i].WaitingSince = time.Now().Add(-a2aConfirmFor - time.Minute)
		if err := f.A2ASave(t.Context(), f.st, task); err != nil {
			t.Fatal(err)
		}
		if task = f.process(t, refused); task.Events[i].Delivery != a2aExpired || task.State != a2aComplete {
			t.Fatalf("aged receipt for a refused sender stayed active: %+v", task)
		}
		return
	}
	f.senderDone()
	if e := f.process(t, f.cfg).Events[i]; e.Delivery != a2aQueued || !e.WaitingSince.IsZero() {
		t.Fatalf("readmitted sender did not clear its clock before delivery: %+v", e)
	}
	if task = f.process(t, f.cfg); task.Events[i].Delivery != a2aDelivered || !task.Events[i].WaitingSince.IsZero() {
		t.Fatalf("sender allowed again did not take its receipt: %+v", task.Events[i])
	}
}

func (f *ReceiptFixture) SwitchSender(t *testing.T) Ref {
	t.Helper()
	ctx, sender, st := t.Context(), f.task.Source(), f.st
	if err := st.AdoptConversation(ctx, sender.Machine, "caller-root", "one", "codex", "h1"); err != nil {
		t.Fatal(err)
	}
	if err := st.BeginConversationSwitch(ctx, sender.Machine, "caller-root", db.ConversationSwitch{OperationID: "op", ExpectedEpoch: 1, SourceSegment: "one", Request: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	seg := logwire.Segment{ID: "two", MachineID: sender.Machine, SessionID: sender.Session, Engine: "codex", SourceHistory: "h2", Launcher: "codex"}
	if err := st.PrepareConversationSegment(ctx, sender.Machine, "caller-root", "op", seg, db.SegmentRoute{}, 2); err != nil {
		t.Fatal(err)
	}
	if err := st.ActivateConversationSegment(ctx, sender.Machine, "caller-root", "op", 1); err != nil {
		t.Fatal(err)
	}
	if err := st.ResolveConversationSwitch(ctx, sender.Machine, "caller-root", "op", "accepted", ""); err != nil {
		t.Fatal(err)
	}
	f.deps.history.LogicalChanged()
	f.deps.rows[Ref{sender.Machine, "caller-root"}] = proto.Session{SessionID: "caller-root", Status: proto.StatusDone, Agent: "codex"}
	f.senderDone()
	return sender
}

func (f *ReceiptFixture) CheckSwitched(t *testing.T, sentCalls func() []assistantwire.DeviceCall) {
	t.Helper()
	task := f.process(t, f.cfg)
	if e := task.Events[f.i]; e.Delivery != a2aDelivered && e.Delivery != a2aSending || !e.WaitingSince.IsZero() {
		t.Fatalf("receipt for a switched sender was not sent to its root: %+v", e)
	}
	sent := sentCalls()
	var p struct {
		Session string `json:"session_id"`
	}
	if len(sent) == 0 || sent[len(sent)-1].Device != task.SourceMachine || json.Unmarshal(sent[len(sent)-1].Params, &p) != nil || p.Session != task.SourceSession {
		t.Fatalf("receipt did not reach the active segment: %+v", sent)
	}
}
