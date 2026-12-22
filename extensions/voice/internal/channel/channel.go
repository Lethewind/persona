package channel

import (
	"github.com/nwverse/persona-extensions/extensions/voice/internal/lazyre"
)

// Kind is what sort of way in a channel is.
type Kind string

// Asks is how what an agent asks reaches the channel.
type Asks string

// Waiting is how many answers and questions a channel waits on.
type Waiting struct {
	Answers int `json:"answers"`
	Asks    int `json:"asks"`
}

// The built-in channels' ids.
const (
	App       = "app"
	Feishu    = "feishu"
	LarkAgent = "lark_agent"
)

var idPattern = lazyre.New(`^[a-z][a-z0-9_]{0,31}$`)

var uuidHead = lazyre.New(`^[0-9a-f]{8}$`)

// ValidID says whether id can name a channel: lowercase letters, digits and _, a letter first, at most 32 — and not
// eight hex digits, which is how the apps' own client_msg_ids (UUIDs) begin.
func ValidID(id string) bool { return idPattern.MatchString(id) && !uuidHead.MatchString(id) }
