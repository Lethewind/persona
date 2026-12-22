package prompts

import (
	"github.com/nwverse/persona-extensions/extensions/voice/internal/compat"
	"github.com/nwverse/persona-extensions/extensions/voice/internal/lazyre"
)

// MeetingRoomSpeech is a question a continuous (online) meeting call hands the room (meeting/room_speech): said aloud
// by anyone in the meeting, so never the owner's own. Question goes in word for word.
type MeetingRoomSpeech struct {
	Question string
}

func RenderMeetingRoomSpeech(d MeetingRoomSpeech) string { return render("meeting/room_speech", d) }

// meetingSpeechKindRe is the attribute of meeting/room_speech's block.
var meetingSpeechKindRe = lazyre.New(`\bkind="meeting-speech"`)

// IsMeetingRoomSpeech: text is a question RenderMeetingRoomSpeech wrapped, one of its leading context blocks is
// meeting/room_speech's. The block only takes trust away (the message reads as a heard question, not the owner's), so
// the owner typing one themselves costs them nothing but their own message's standing.
func IsMeetingRoomSpeech(text string) bool {
	blocks, _ := compat.FindLeadingContextBlocks(text)
	for _, b := range blocks {
		if meetingSpeechKindRe.MatchString(b.Attrs()) {
			return true
		}
	}
	return false
}
