package channelpace

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/pushrefuse"
)

// AnswerSend delivers one composed answer piece to a channel owner. The root supplies the channelSendFrom boundary,
// which owns image collection, the send-once current check and the hub map call.
type AnswerSend func(ctx context.Context, p channel.SendParams, machine string, card proto.ToneCardRef) error

// AnswerSink composes a run's answer and note into the pieces the channel takes, each by its ref, and sends it once.
// A send that can never succeed (cannot_send, the channel is gone) is logged and swallowed, matching the sink contract;
// any other error is returned so the run can try again with the same refs. exts are the run's channel values read
// under the book lock by the root.
func AnswerSink(ctx context.Context, id string, r *channel.Run, answer, note string, quiet bool, exts map[string]string, send AnswerSend, logf func(format string, args ...any)) error {
	if quiet {
		return nil
	}
	text := channel.TrimAnswer(channel.TrimAnswer(answer) + "\n\n" + note)
	ref := r.ID + ":" + fmt.Sprint(r.Base)
	if r.Held && !r.HeldAt.IsZero() {
		ref += ":" + fmt.Sprint(r.HeldAt.UnixNano())
	}
	machine := "" // files on its computer only in an answer the owner alone sees
	if channel.PrivateReply(exts) {
		machine = r.MachineID
	}
	params := channel.SendParams{Ref: ref, Text: text, Kind: channel.OutAnswer, ReplyTo: r.ReplyTo}
	err := send(ctx, params, machine, r.ToneCard)
	if errors.Is(err, pushrefuse.ErrCannotSend) || errors.Is(err, pushrefuse.ErrNoChannel) {
		logf("channels: %s: an answer could not be sent: %v", id, err)
		return nil
	}
	return err
}

// AnswerExtKeys are the run extension keys that decide whether an answer may reference the owner's machine files.
var AnswerExtKeys = []string{"public", "chat_kind", "chat", "chat_id", "thread", "topic_id", "reply_scope"}
