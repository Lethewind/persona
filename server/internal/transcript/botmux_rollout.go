package transcript

import (
	"io"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// botmuxHeadMax: how much of a rollout's head is read for botmux's session id. The first line (session_meta, tens of
// KB of instructions) comes before the first prompt, whose first block is the id.
const botmuxHeadMax = 512 << 10

// botmuxSessionRe is botmux's session block, as written or with JSON's escapes of < and >.
var botmuxSessionRe = lazyre.New(`(?:<|\\u003c)session_id(?:>|\\u003e)([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})(?:<|\\u003c)/session_id(?:>|\\u003e)`)

// botmuxHeads caches what each rollout's head says: read again only while the head is still being written.
var botmuxHeads = struct {
	sync.Mutex
	byPath map[string]botmuxHead
}{byPath: map[string]botmuxHead{}}

type botmuxHead struct {
	size int64
	ids  []string
}

// BotmuxIDsIn is the botmux session ids in a rollout's head.
func BotmuxIDsIn(path string) []string {
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	botmuxHeads.Lock()
	h, ok := botmuxHeads.byPath[path]
	botmuxHeads.Unlock()
	// The first prompt, once written, is the head for good: no need to read a rollout that has its id again.
	if ok && (len(h.ids) > 0 || h.size == st.Size() || h.size >= botmuxHeadMax) {
		return h.ids
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	head, _ := io.ReadAll(io.LimitReader(f, botmuxHeadMax))
	f.Close()
	h = botmuxHead{size: int64(len(head))}
	for _, m := range botmuxSessionRe.FindAllSubmatch(head, -1) {
		if id := strings.ToLower(string(m[1])); !slices.Contains(h.ids, id) {
			h.ids = append(h.ids, id)
		}
	}
	botmuxHeads.Lock()
	botmuxHeads.byPath[path] = h
	botmuxHeads.Unlock()
	return h.ids
}
