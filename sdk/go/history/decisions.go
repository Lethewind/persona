package history

import "time"

// KBHistoryWidening is the plain projection of the history-consent slice's widening verdict,
// whether the selection now reads more of the plan than the owner approved,
// how many listed chats that is, and whether the out-of-list search chats would read more. The driver uses the
// count for its notice and stop reason; the host's provider checkpoint uses Changed as a gate.
type KBHistoryWidening struct {
	Changed  bool `json:"changed"`
	Count    int  `json:"count"`
	Unlisted bool `json:"unlisted"`
}

// KBHistoryStop is the plain STOP record of a knowledge-base history import (the history/STOP file): when it was
// written, why (a code with its arguments and optional person/source words), by whom and for which source. The
// consent adapter owns the file's JSON shape and the lenient reading of a STOP written by hand as plain text; the
// driver keeps its own log/event reason vocabulary and maps this view to it.
type KBHistoryStop struct {
	At     time.Time         `json:"at,omitzero"`
	Code   string            `json:"code,omitempty"`
	Args   map[string]string `json:"args,omitempty"`
	Text   string            `json:"text,omitempty"`
	By     string            `json:"by,omitempty"`
	Source string            `json:"source,omitempty"`
}
