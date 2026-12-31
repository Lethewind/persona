package channelpace

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/pushrefuse"
)

// WorkReceipts holds one status-only receipt per request. Unlike a held run it can never read
// a later transcript, route another answer, or grant access to the owner's files.
type WorkReceipts map[string]workReceipt

type workReceipt struct {
	Channel string `json:"channel"`
	Plugin  string `json:"plugin,omitempty"`
	Session string `json:"session"`
	Receipt string `json:"receipt"`
}

func (w WorkReceipts) Without(id string) WorkReceipts {
	next := maps.Clone(w)
	maps.DeleteFunc(next, func(_ string, r workReceipt) bool { return r.Channel == id })
	return next
}

// The manager reports the channel as disabled when either its program or its
// connector is off. Older views without a plugin ID still carry that state.
func canDeliver(v channel.View, id string) bool {
	return v.ID == id && v.State != channel.StateDisabled && (v.Plugin == "" || v.Installed && v.Enabled)
}

type WorkPort interface {
	PluginView(context.Context, string) (channel.View, bool, error)
	Lock()
	Unlock()
	GenerationLocked(string) uint64
	WorkBookLocked() *WorkReceipts
	SaveStateLocked(context.Context) error
	WorkPending(context.Context, string) bool
}

// SendPieces covers both the automatic turn answer and an explicitly anchored reply. Only
// channels returning a receipt opt into settlement. Neither the task list nor the session ID leaves the manager.
func SendPieces(ctx context.Context, p WorkPort, call channelroute.ChannelsCall, id string, reply channel.SendParams, session string, card proto.ToneCardRef, collect func(channel.View, string) (string, []channel.Blob, []channel.Blob), current func() bool, into func(map[string]any) bool) error {
	v, ok, err := p.PluginView(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w %s", pushrefuse.ErrNoChannel, id)
	}
	if !canDeliver(v, id) {
		return errPluginAway
	}
	pending := session != "" && reply.ReplyTo != "" && reply.Kind == channel.OutAnswer && p.WorkPending(ctx, session)
	var generation uint64
	if pending {
		p.Lock()
		generation = p.GenerationLocked(id)
		p.Unlock()
	}
	var receipt string
	var collectMedia func(string) (string, []channel.Blob, []channel.Blob)
	if collect != nil {
		collectMedia = func(text string) (string, []channel.Blob, []channel.Blob) { return collect(v, text) }
	}
	err = channelroute.SendPieces(v, reply, card, collectMedia, func(params map[string]any) error {
		if current != nil && !current() {
			return ErrAdmissionChanged
		}
		if pending {
			params["work_pending"] = true
		}
		if into != nil && into(params) {
			return nil
		}
		if !pending {
			return call(ctx, assistantwire.ChannelsSend, params, nil)
		}
		var out channel.SendResult
		if err := call(ctx, assistantwire.ChannelsSend, params, &out); err != nil {
			return err
		}
		if out.WorkReceipt != "" {
			receipt = out.WorkReceipt
		}
		return nil
	})
	if receipt != "" {
		p.Lock()
		defer p.Unlock()
		if p.GenerationLocked(v.ID) == generation {
			book := p.WorkBookLocked()
			if *book == nil {
				*book = make(WorkReceipts)
			}
			(*book)[channelroute.AnchorID(v.ID, reply.ReplyTo)] = workReceipt{Channel: v.ID, Plugin: v.Plugin, Session: session, Receipt: receipt}
			if saveErr := p.SaveStateLocked(ctx); err == nil {
				err = saveErr
			}
		}
	}
	return err
}

// SettleWork runs on the existing channel recovery tick. A failed call keeps its receipt
// for the next pass. Never hold the channel book across a todo read or an extension call.
func SettleWork(ctx context.Context, p WorkPort, call channelroute.ChannelsCall) {
	p.Lock()
	pending := maps.Clone(*p.WorkBookLocked())
	p.Unlock()
	if len(pending) == 0 {
		return
	}
	// Bound the entire sweep so a slow extension cannot starve normal channel recovery.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for key, r := range pending {
		if ctx.Err() != nil {
			return
		}
		if p.WorkPending(ctx, r.Session) {
			continue
		}
		// A replacement program cannot interpret its predecessor's receipts.
		v, ok, err := p.PluginView(ctx, r.Channel)
		if err != nil || !ok || !canDeliver(v, r.Channel) || r.Plugin != "" && v.Plugin != r.Plugin {
			continue
		}
		p.Lock()
		valid := (*p.WorkBookLocked())[key] == r
		p.Unlock()
		if !valid {
			continue
		}
		err = call(ctx, assistantwire.ChannelsEdit, map[string]string{"channel": r.Channel, "work_receipt": r.Receipt}, nil)
		if err != nil {
			continue
		}
		p.Lock()
		if book := *p.WorkBookLocked(); book[key] == r {
			delete(book, key)
			_ = p.SaveStateLocked(ctx)
		}
		p.Unlock()
	}
}
