package updateprogram

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type idlePeer interface {
	Call(context.Context, string, any, any) error
	Done() <-chan struct{}
}

// IdleSource identifies the exact serving connection observed under the machine lock.
// The zero value is unavailable and cannot authorize a handover.
type IdleSource struct {
	peer       idlePeer
	connected  time.Time
	uid, owner string
	device     string
	refusal    string
}

func unavailableIdleSource(device, reason string) IdleSource {
	return IdleSource{device: device, refusal: reason}
}

// NewIdleSource only uses the new RPC on a peer announcing NativeIdle.
// Legacy nodes continue serving normally. Defer planned release until they
// can attest to native activity and guard admission, even with update_busy=false.
func NewIdleSource(peer idlePeer, connected time.Time, info proto.NodeInfo, owner, mid string, rows []proto.Session, cards map[[2]string][2]int, online, ready bool) IdleSource {
	if !online {
		return unavailableIdleSource(mid, "device_offline")
	}
	if !ready {
		return unavailableIdleSource(mid, "session_list_unready")
	}
	if peer == nil || !reflect.TypeOf(peer).Comparable() || info.MachineUID == "" {
		return unavailableIdleSource(mid, "connection_unavailable")
	}
	if !slices.Contains(info.Capabilities, nodeproto.NativeIdle) {
		return unavailableIdleSource(mid, "native_idle_unsupported")
	}
	for _, row := range rows {
		// Clear only the Hub's card projection on this copy. Native activity,
		// queued work, uncertain states and actual waiting prompts still block.
		if row.State == proto.StateNeedsYou && waitsOnlyUnwaited(&row, cards[[2]string{mid, row.SessionID}]) {
			row.State, row.PendingInteractions = "", 0
		}
		if proto.BlocksPlannedSwitch(row) {
			return unavailableIdleSource(mid, "session_busy_or_unknown")
		}
	}
	select {
	case <-peer.Done():
		return unavailableIdleSource(mid, "connection_unavailable")
	default:
	}
	return IdleSource{peer: peer, connected: connected, uid: info.MachineUID, owner: owner, device: mid}
}

func IdleRefusal(device, reason string) error {
	if device == "" {
		return errors.New(reason)
	}
	return fmt.Errorf("device %q: %s", device, reason)
}

func BusyRefusal(items []BusyItem) error {
	if len(items) == 0 {
		return nil
	}
	return IdleRefusal(items[0].MachineID, items[0].Code)
}

// CheckIdleRoster pins fleet membership independently of the filtered list.
// No admission is paused until the whole roster returns fresh native proof.
// An authoritative empty roster needs no node RPC.
// The deadline is below Edge's idleCheckWait, including the final native read.
func CheckIdleRoster[T comparable](roster func() ([]T, error), source func(T) IdleSource, busy func() error, reserve bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	machines, err := roster()
	if err != nil {
		return err
	}
	if err := busy(); err != nil {
		return err
	}
	targets := make([]IdleSource, len(machines))
	seen := map[string]bool{}
	for i, m := range machines {
		t := source(m)
		if t.refusal != "" {
			return IdleRefusal(t.device, t.refusal)
		}
		if t.peer == nil {
			return IdleRefusal(t.device, "connection_unavailable")
		}
		if seen[t.uid] {
			return IdleRefusal(t.device, "duplicate_node_identity")
		}
		seen[t.uid] = true
		targets[i] = t
	}
	proofs := make([]string, len(targets))
	for _, seal := range []bool{false, true} {
		if ctx.Err() != nil {
			return IdleRefusal("", "idle_check_timed_out")
		}
		var wg sync.WaitGroup
		refusals := make([]string, len(targets))
		for i, t := range targets {
			wg.Go(func() {
				var response struct {
					Proof string `json:"proof"`
					Held  bool   `json:"held"`
				}
				params := map[string]string{"machine_uid": t.uid}
				if seal {
					params["confirm"] = proofs[i]
				}
				if err := t.peer.Call(ctx, nodeproto.MethodUpdateCheckIdle, params, &response); err != nil {
					refusals[i] = "native_idle_rpc_failed"
					if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
						refusals[i] = "idle_check_timed_out"
					}
					return
				}
				switch {
				case seal && !response.Held:
					refusals[i] = "native_idle_proof_not_confirmed"
				case !seal && response.Proof == "":
					refusals[i] = "native_idle_proof_missing"
				case !seal:
					proofs[i] = response.Proof
				}
			})
		}
		wg.Wait()
		for i, refusal := range refusals {
			if refusal != "" {
				return IdleRefusal(targets[i].device, refusal)
			}
		}
		current, err := roster()
		if err != nil {
			return err
		}
		if !slices.Equal(machines, current) {
			return IdleRefusal("", "device_roster_changed")
		}
		if err := busy(); err != nil {
			return err
		}
		for i, t := range targets {
			if t != source(machines[i]) {
				return IdleRefusal(t.device, "idle_source_changed")
			}
		}
		if !reserve {
			break
		}
	}
	if ctx.Err() != nil {
		return IdleRefusal("", "idle_check_timed_out")
	}
	return nil
}

// UnwaitedCards counts each session's authoritative pending cards (by machine and session): all of them, and those
// that no live turn waits on and restart recovery restores without changing the decision. Display copies never make a
// destination conversation block a restart on their own.
func UnwaitedCards(cards []proto.Interaction) map[[2]string][2]int {
	out := map[[2]string][2]int{}
	for _, ix := range cards {
		if ix.MirrorOf != "" {
			continue // restart interruption is counted from authoritative operations only
		}
		k := [2]string{ix.MachineID, ix.SessionID}
		n := out[k]
		n[0]++
		if ix.UnwaitedAcrossRestart() {
			n[1]++
		}
		out[k] = n
	}
	return out
}

// AppendBlockers projects the restart blockers shown to the caller. A planned
// Edge release independently verifies the native tasks on every machine.
func AppendBlockers(out []BusyItem, mid, name string, info proto.NodeInfo, local, slot, hubOnly bool,
	list, archived []proto.Session, unwaited map[[2]string][2]int, title func(proto.Session) string) []BusyItem {
	resident := info.NodeUpdate // advertised only by a resident supervisor
	// Sessions hosted by the node's session host (session_host_v1) outlive a Hub restart whatever else the node
	// advertises: the host is unconditional in current nodes, and node_update only says whether the node can
	// update itself right now, which says nothing about the sessions. Requiring it kept such sessions "busy" for
	// hours (the node could not self-update). The legacy node_runner_v1 opt-in keeps its original conditions.
	sessionHost := info.Protocol > 0 && slices.Contains(info.Capabilities, nodeproto.SessionHost)
	legacyRunner := info.Protocol > 0 && slices.Contains(info.Capabilities, nodeproto.NodeRunner)
	for _, rows := range [2][]proto.Session{list, archived} {
		for i := range rows {
			s := &rows[i]
			// Terminal-host sessions outlive the node transport: herdr's and the Herdr App's panes, and Orca's
			// terminals and chats, belong to that app's own process. Unknown hosts and direct assistant
			// processes still wait: an ephemeral SSH node may own them.
			if !local && (sessionHost || slot && resident && legacyRunner) {
				continue
			}
			if slot && hubOnly && !local &&
				(resident || s.Host == proto.EngineHerdr || s.Host == proto.EngineHerdrCore || s.Host == proto.EngineOrca) {
				continue
			}
			// On a turn, not working on in the background (#2228): a server an agent left running would hold the
			// update back for as long as it runs, and the restart does not stop it.
			if s.Status == proto.StatusWorking || s.State == proto.StateNeedsYou && !waitsOnlyUnwaited(s, unwaited[[2]string{mid, s.SessionID}]) {
				code := BusyConversationNeedsYou
				if s.Status == proto.StatusWorking {
					code = BusyConversationTurn
				}
				out = append(out, BusyItem{MachineID: mid, Machine: name, SessionID: s.SessionID, Title: title(*s), Code: code})
			}
		}
	}
	return out
}

// waitsOnlyUnwaited: s needs the user only for cards no turn waits on: its turn is not running, nothing blocks its
// terminal, and every card it counts is one from proto.Interaction.UnwaitedAcrossRestart (cards, all and unwaited,
// from UnwaitedCards). A card the manager counts that the hub was not shown keeps it busy.
func waitsOnlyUnwaited(s *proto.Session, cards [2]int) bool {
	all, unwaited := cards[0], cards[1]
	return s.Status != proto.StatusWorking && s.Status != proto.StatusBlocked && unwaited > 0 && unwaited == all &&
		s.PendingInteractions <= unwaited
}
