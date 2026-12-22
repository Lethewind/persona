package voice

import (
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/channel"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
)

// Which channel a message of the bound conversation came by (observe.go sourceOf, docs/extensions/channels.md
// "Source markers"), from its client_msg_id: "<channel id>-<message id>". The built-in read the hub's channel list
// (GET /api/v1/channels) to name it; no extension scope opens that list (#17851), so the package decides by the id
// alone, with a fixed rule:
//
//   - an id with no prefix, or a prefix that cannot name a channel (channel.ValidID: an app's UUID begins with eight hex
//     digits), is the user's own;
//   - so is one of the apps' own sources (appSources) or voice's;
//   - any other prefix is a turn from elsewhere: the built-in channels the hub ships (builtinChannels) are named in
//     the call's language, every other one is "another channel".
//
// So a chat app's bot of an extension is told of as "another channel", where the built-in said its name.

// appSources are the client_msg_id prefixes of Persona's own apps (the channel kind app: the apps, the web client, the
// watch and Siri), whose messages are the user's own.
var appSources = []string{channel.App, "web", "watch", "siri"}

// voiceSource is voice's own prefix (voiceMessageID): what this call, or another, sent.
const voiceSource = "voice"

// builtinChannels are the channels the hub ships that a message comes by, and their name's key in the voice-channels
// catalog.
var builtinChannels = map[string]string{
	channel.Feishu: "voice-channels.feishu",
}

// channelOf says whether a message of id clientMsgID came by a channel other than the apps and voice, and that
// channel's name in l: a built-in's own, else "another channel".
func channelOf(l i18n.Lang, clientMsgID string) (foreign bool, name string) {
	head, _, ok := strings.Cut(clientMsgID, "-")
	if !ok || !channel.ValidID(head) || head == voiceSource || slices.Contains(appSources, head) {
		return false, "" // the apps' own (a UUID, or an app's prefix), voice, or typed with no id
	}
	if key, ok := builtinChannels[head]; ok {
		return true, i18n.T(l, key)
	}
	return true, i18n.T(l, "voice-channels.other")
}
