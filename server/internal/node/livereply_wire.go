package node

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/node/transcriptindex/livereply"
	"github.com/nwverse/persona/server/internal/transcript"
)

// displayHook takes a MessageDisplay hook's input (serveSock, kind hook.display; the hook was answered already). Only
// an Agent's main conversation: a subagent's batches are not its reply, and the headless assistant streams its own.
func (n *Node) displayHook(raw json.RawMessage) {
	in, ok := livereply.ParseDisplay(raw)
	if !ok || in.HookEventName() != "MessageDisplay" || !validID(in.SessionID()) || in.AgentID() != "" ||
		in.MessageID() == "" || in.Index() < 0 || n.isAssistantSession(in.SessionID()) {
		return
	}
	sid := in.SessionID()
	mu := n.pushLock(sid)
	mu.Lock()
	defer mu.Unlock()
	now := time.Now()
	if in.Delta() != "" {
		n.ttft.firstToken(sid, now, in.PromptID())
	}
	if n.liveBook.Take(in, now) {
		n.showLive(sid)
	}
}

// liveTurnHook is what UserPromptSubmit and Stop, from Persona's own hooks, mean for the live text.
func (n *Node) liveTurnHook(in hookInput) {
	sid := string(in.SessionID)
	if in.AgentID != "" {
		return
	}
	switch in.HookEventName {
	case "UserPromptSubmit":
		n.ttft.arm(sid, time.Now(), string(in.PromptID))
	case "Stop":
		n.ttft.clearPending(sid)
	}
	if !n.liveBook.Has(sid) {
		return
	}
	switch in.HookEventName {
	case "UserPromptSubmit":
		mu := n.pushLock(sid)
		mu.Lock()
		defer mu.Unlock()
		n.liveBook.Prompt(sid, string(in.PromptID))
		n.showLive(sid)
	case "Stop":
		n.liveBook.Stop(sid, string(in.PromptID), time.Now())
		n.liveBook.Arm(sid, func() { n.liveCheck(sid) })
	}
}

// liveRecheck is showLive for a session that Has a message, after its new transcript lines were pushed: the caller
// holds the session's pushLock.
func (n *Node) liveRecheck(id string) {
	if n.liveBook.Has(id) {
		n.showLive(id)
	}
}

// liveUnwatched clears what the hub keeps of a session nobody Has open any more (it would hand it to the next page
// that opens it, after the transcript went on without the node reading it). The message itself stays: a page that
// opens the session while Claude still shows it gets it back, once the watch's first read checked it (showLive).
func (n *Node) liveUnwatched(id string) {
	if !n.liveBook.Has(id) {
		return
	}
	mu := n.pushLock(id)
	mu.Lock()
	defer mu.Unlock()
	n.showLive(id)
}

// showLive tells the hub the session's live text when it changed: what of its message the transcript does not have
// yet, nothing while nobody watches it. A message that is over goes first: its turn ended (liveReplies.Due, livereply.TurnOver),
// or the transcript Has all of it. The caller holds the session's pushLock, which orders it after the items that
// replace it.
func (n *Node) showLive(id string) {
	want := ""
	if v := n.liveBook.View(id); v.Text() != "" {
		f := n.watchedFile(id)
		switch {
		case n.liveBook.Due(id, time.Now(), n.liveAgentGone(id)):
			n.liveBook.Drop(id, v.Msg(), false)
		case f == nil: // nobody watches: nothing is told
		default:
			ex := livereply.Exchange(f)
			if livereply.TurnOver(ex, v.Since()) {
				n.liveBook.Drop(id, v.Msg(), false)
				break
			}
			rest, over := livereply.Unlanded(v.Text(), livereply.MessageWords(ex), v.Prev())
			if over || rest == "" && v.Final() {
				n.liveBook.Drop(id, v.Msg(), true) // the transcript Has all of it, or a later message
			} else {
				want = rest
			}
		}
	}
	if !n.liveBook.Show(id, want) {
		if want == "" {
			n.liveBook.Forget(id)
		}
		return
	}
	if n.peer != nil {
		_ = n.peer.Notify("session.delta", map[string]any{"session_id": id, "text": want})
	}
	if want != "" {
		n.liveBook.Arm(id, func() { n.liveCheck(id) })
	} else {
		n.liveBook.Forget(id)
	}
}

// liveCheck runs every liveCheckEvery while a session's live text is on the apps or a Stop waits to clear it.
func (n *Node) liveCheck(id string) {
	n.liveBook.Disarm(id)
	if n.peer != nil {
		select {
		case <-n.peer.Done(): // this connection is over, and the hub forgot its live texts with it
			return
		default:
		}
	}
	mu := n.pushLock(id)
	mu.Lock()
	defer mu.Unlock()
	n.showLive(id)
	if n.liveBook.Has(id) && !n.liveBook.Idle(id) {
		n.liveBook.Arm(id, func() { n.liveCheck(id) })
	}
}

// liveAgentGone: the claude the session's hooks run under is gone (hookturn.go keeps which it is).
func (n *Node) liveAgentGone(id string) bool {
	t, ok := n.hooks.Get(id)
	return ok && t.Gone(processAlive)
}

// watchedFile is the session's transcript while the hub watches it, nil otherwise.
func (n *Node) watchedFile(id string) *transcript.File {
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.watchBook.Active(id); !ok {
		return nil
	}
	return n.localTranscripts.Files().Get(id)
}
