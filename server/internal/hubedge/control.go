// Package hubedge owns the hub listeners and relays connections across blue-green slot handovers.
package hubedge

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// Options is how Run runs the edge.
type Options struct {
	Listeners     []net.Listener // the hub's ports, held for as long as the edge runs
	Binary        string         // the hub binary the first slot runs
	Args          []string       // a slot's arguments ("hub", "slot")
	RunDir        string         // where the slots' sockets go
	Control       string         // the control socket (`personad hub switch`)
	Version       string         // the edge's own build, for status
	ExternalSlots bool           // externally managed slots register over Control
	Logf          func(format string, args ...any)
	// RestoreUpdate restores the previous binary after failed activation or a missing confirmation.
	RestoreUpdate func(build int64, cause error) (binary string, ok bool, err error)
	// AdmitStart and AdmitSwitch check the install journal before launch.
	AdmitStart  func(binary string) (controlled bool, err error)
	AdmitSwitch func(Msg) error
	// ClaimActivationRollback fences commit before a failed activation can stop the candidate.
	ClaimActivationRollback func(build int64, controlled bool) error
	ExecEdge                func(binary string, listeners []*os.File) error

	// Budgets (zero: the defaults), for the tests.
	HoldMax, StandbyWait, ReleaseWait, ActivateWait, ConfirmWait time.Duration
}

// Proto versions the slot handshake and control status.
const Proto = 1

// CutoverProto versions the commit-fenced, controlled activation contract.
const CutoverProto = 2

// ControlledActivateWait includes the stopped PostgreSQL backup and the candidate's startup.
const ControlledActivateWait = 10 * time.Minute

// ErrUpdateCommitted reports that the requested update crossed its commit fence and cannot be rolled back.
var ErrUpdateCommitted = errors.New("the controlled update has committed")

// ErrBusy reports that the active slot became busy before the edge released it for an update switch.
var ErrBusy = errors.New("hubedge: the hub became busy before handover")

// JSON-lines messages on the control socket and private slot pipes.
const (
	// slot -> edge
	MsgRegister    = "register"  // external slot registers over the control socket (Slot, Standby, Version, Build, PID)
	MsgHello       = "hello"     // first thing: Proto, Version, Build, PID
	MsgStandby     = "standby"   // a standby slot checked itself (config, database) and waits for activate
	MsgReady       = "ready"     // listening on its sockets: the route may move to it
	MsgFailed      = "failed"    // could not start (Reason); it exits
	MsgSwitch      = "switch"    // the active slot asks to be replaced by Binary (Kind update or rollback)
	MsgConfirmed   = "confirmed" // the update this slot is the result of is confirmed (selfupdate.go confirm)
	MsgRefreshEdge = "refresh_edge"
	MsgIdle        = "idle" // reply to ask_idle: Seq, OK (true when still idle, false when busy)

	// edge -> slot
	MsgRegistered   = "registered"    // reply to register: Proto, Slot, Standby, Sockets, OK, Reason
	MsgActivate     = "activate"      // a standby slot starts serving (its database migrations, the machines…)
	MsgRelease      = "release"       // stop now, the way a planned stop does; the process exits
	MsgSwitchFailed = "switch_failed" // the binary asked for did not come up (Reason, or Busy): this slot stays active
	MsgAskIdle      = "ask_idle"      // recheck whether this slot is still idle right before releasing it (Seq)

	// hub switch <-> edge
	MsgStatus   = "status"   // request; the reply carries Proto, Version, Build, Binary, PID, Slot
	MsgHold     = "hold"     // hold new connections and mark the active slot released before stopping it externally
	MsgUnhold   = "unhold"   // resume routing to the active slot if an external switch aborts before stop
	MsgProgress = "progress" // a switch's phase (Phase), while it runs
	MsgDone     = "done"     // a switch's end: OK, or Reason
)

// Kinds of switch.
const (
	KindUpdate   = "update"   // the hub's self-update: confirmed by the new slot, else rolled back (Expect is its build)
	KindRollback = "rollback" // back to the binary that ran before (the files are already restored)
	KindDeploy   = "deploy"   // a binary put in place by hand or by deploy.sh (hub switch)
)

// Msg is every message; T says which, the rest is what that one carries.
type Msg struct {
	T                    string            `json:"t"`
	Proto                int               `json:"proto,omitempty"`
	Version              string            `json:"version,omitempty"`
	Build                int64             `json:"build,omitempty"`
	PID                  int               `json:"pid,omitempty"`
	Slot                 string            `json:"slot,omitempty"`
	TargetSlot           string            `json:"target_slot,omitempty"`
	Standby              bool              `json:"standby,omitempty"`
	Sockets              map[string]string `json:"sockets,omitempty"`
	StandbySlots         map[string]string `json:"standby_slots,omitempty"`
	ExternalSlots        bool              `json:"external_slots,omitempty"`
	Held                 bool              `json:"held,omitempty"`
	Binary               string            `json:"binary,omitempty"`
	Prev                 string            `json:"prev,omitempty"` // the binary to go back to when Binary fails while taking over
	Kind                 string            `json:"kind,omitempty"`
	AllowClientIncompat  bool              `json:"allow_client_incompat,omitempty"` // switch (KindDeploy): pass --allow-client-incompat to Edge admission
	Expect               int64             `json:"expect,omitempty"`                // the build Binary must say it is (0: any)
	Phase                string            `json:"phase,omitempty"`
	Edge                 string            `json:"edge,omitempty"`          // status: the edge's own version (Version and Build are the serving slot's)
	EdgeReplaced         bool              `json:"edge_replaced,omitempty"` // the file at the resident edge's startup path was replaced
	NativeIdle           bool              `json:"native_idle,omitempty"`   // planned release checks native tasks as well as the session list
	EdgeRefresh          bool              `json:"edge_refresh,omitempty"`
	RecoveryGate         bool              `json:"recovery_gate,omitempty"`          // status: the resident Edge enforces the install journal
	ClientCompatOverride bool              `json:"client_compat_override,omitempty"` // status: the resident Edge honors AllowClientIncompat on deploy switches
	Controlled           bool              `json:"controlled,omitempty"`             // activation includes a stopped database backup
	CutoverProto         int               `json:"cutover_proto,omitempty"`          // status: controlled activation contract, zero for older Edges
	Idle                 bool              `json:"idle,omitempty"`                   // switch: recheck with the requesting slot right before release
	Busy                 bool              `json:"busy,omitempty"`                   // switch_failed: aborted because the requesting slot answered busy
	Seq                  int64             `json:"seq,omitempty"`                    // ask_idle / idle correlation number
	HandoverGen          int64             `json:"handover_gen,omitempty"`           // child-mode manager handover generation (G+1)
	HandoverTakeBack     bool              `json:"handover_takeback,omitempty"`      // child-mode rollback asks old child for <G+1>:takeback
	OK                   bool              `json:"ok,omitempty"`
	Reason               string            `json:"reason,omitempty"`
}

// lineWriter writes messages whole, one per line, from any goroutine.
type lineWriter struct {
	mu    sync.Mutex
	w     io.Writer
	frame Msg // reused while mu is held
}

func (l *lineWriter) send(m Msg) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.writeLocked(m)
}

func (l *lineWriter) writeLocked(m Msg) error {
	l.frame = m
	err := json.NewEncoder(l.w).Encode(&l.frame)
	l.frame = Msg{}
	return err
}

const maxControlLine = 1 << 20 // includes the terminating newline on the control socket

var errControlSize = errors.New("control record exceeds 1 MiB")

// readFirstControl bounds the handshake, including its newline. A registered slot continues
// on io.MultiReader(br, c) to consume prefetched bytes and then the rest of the connection.
func readFirstControl(c net.Conn) (Msg, *bufio.Reader, error) {
	br := bufio.NewReader(io.LimitReader(c, maxControlLine+1))
	line, err := br.ReadBytes('\n')
	var m Msg
	if len(line) > maxControlLine {
		err = errControlSize
	} else if err == nil {
		err = json.Unmarshal(line, &m)
	}
	return m, br, err
}

// scanMsgs skips malformed and unknown-shaped lines without consuming later frames.
func scanMsgs(r io.Reader, accept func(Msg)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 4096), maxControlLine)
	for sc.Scan() {
		var m Msg
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.T != "" {
			accept(m)
		}
	}
}

// ErrNoEdge: nothing answers on the control socket (the hub runs without an edge, or is not running).
var ErrNoEdge = errors.New("hubedge: no edge answers")

func call(control string, m Msg, within time.Duration, progress func(string)) (Msg, error) {
	c, err := net.DialTimeout("unix", control, 3*time.Second)
	if err != nil {
		return Msg{}, fmt.Errorf("%w: %v", ErrNoEdge, err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(within))
	if err := (&lineWriter{w: c}).send(m); err != nil {
		return Msg{}, err
	}
	sc := bufio.NewScanner(c)
	for sc.Scan() {
		var r Msg
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		if r.T == MsgProgress {
			if progress != nil {
				progress(r.Phase)
			}
			continue
		}
		return r, nil
	}
	if err := sc.Err(); err != nil {
		return Msg{}, err
	}
	return Msg{}, errors.New("hubedge: the edge closed the connection without an answer")
}

// Status asks the edge on control what serves now.
func Status(control string) (Msg, error) {
	return call(control, Msg{T: MsgStatus}, 10*time.Second, nil)
}

// Hold queues new connections before an external stop and permits eligible relays to replay.
// It is used by an explicit deployment cutover, which does not require fleet idleness.
func Hold(control string) (Msg, error) {
	return command(control, Msg{T: MsgHold, Kind: KindDeploy}, 10*time.Second, nil)
}

// Unhold resumes routing to the serving slot after a canceled cutover.
func Unhold(control string) (Msg, error) {
	return command(control, Msg{T: MsgUnhold}, 10*time.Second, nil)
}

// SwitchSlot activates the registered standby with the given name.
func SwitchSlot(control, targetSlot string, within time.Duration, progress func(string)) (Msg, error) {
	return command(control, Msg{T: MsgSwitch, TargetSlot: targetSlot, Kind: KindDeploy}, within, progress)
}

// Switch reports progress until completion or timeout. An admitted switch outlives its caller.
func Switch(control, binary, prev string, within time.Duration, progress func(phase string)) (Msg, error) {
	return SwitchDeploy(control, binary, prev, false, within, progress)
}

// SwitchDeploy reports progress until completion or timeout, forwarding allowClientIncompat to Edge deploy admission.
func SwitchDeploy(control, binary, prev string, allowClientIncompat bool, within time.Duration, progress func(phase string)) (Msg, error) {
	return command(control, Msg{T: MsgSwitch, Binary: binary, Prev: prev, Kind: KindDeploy, AllowClientIncompat: allowClientIncompat}, within, progress)
}

func command(control string, m Msg, within time.Duration, progress func(string)) (Msg, error) {
	r, err := call(control, m, within, progress)
	if err == nil && !r.OK {
		err = errors.New(r.Reason)
	}
	return r, err
}
