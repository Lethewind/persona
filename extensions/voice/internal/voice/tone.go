package voice

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/nwverse/persona-extensions/extensions/voice/internal/i18n"
)

// toneStyle is what GET /api/v1/style/resolve answers (docs/assistant/tone-cards.md), as a call reads it: the tone
// cards' revision (0: none was ever saved), the voice surface's tone card inside its guardrail ("" for none) and the
// name the owner gave the assistant ("" is Persona).
type toneStyle struct {
	Revision      int64  `json:"revision"`
	Block         string `json:"block"`
	AssistantName string `json:"assistant_name"`
}

// heard is what the program's last good tone read said, and when (Plugin.heard).
type heard struct {
	style toneStyle
	at    time.Time
}

// style reads the tone card a voice call with the owner speaks with, in lang (the call's), for conversation (the one
// the call is bound to, "" for protocol 1: only cards bound to voice itself, or wider, apply).
func (h *hubClient) style(ctx context.Context, lang i18n.Lang, conversation string) (toneStyle, error) {
	q := url.Values{"surface": {"voice"}, "audience": {"owner"}, "channel": {"voice"}}
	switch lang {
	case i18n.En, i18n.ZhHans, i18n.Ja:
		q.Set("lang", string(lang))
	}
	if conversation != "" {
		q.Set("conversation", conversation)
	}
	var out toneStyle
	err := h.call(ctx, "GET", "/api/v1/style/resolve?"+q.Encode(), nil, &out)
	return out, err
}

// tone starts reading the tone card and the assistant's name for a new upstream session, while its socket connects
// (within snapshotWait, as the bound conversation's snapshot), and returns what waits for them. An ordinary call takes
// both; a meeting call only the name (the room hears it: no card); dictation neither. A read that fails (an older
// hub's 404, a timeout) keeps what the call's last session read: none for its first. A changed card speaks from the
// call's next session (a new call, a reconnect, a wake). While the program's last read said no card was ever saved, a
// session does not wait for its read: it takes it if it is in, else no card and the name last heard, and the read
// still lands for the next session, so the first card saved speaks from the session after the one that read it.
func (c *conversation) tone(ctx context.Context) func() toneStyle {
	c.mu.Lock()
	dictation, meeting, conv, last := c.dictation, c.meeting != nil, c.toneConv, c.toneLast
	c.mu.Unlock()
	if dictation {
		return func() toneStyle { return toneStyle{} }
	}
	before := c.pl.heard.Load()
	got := make(chan toneStyle, 1)
	go func() {
		tctx, cancel := context.WithTimeout(ctx, snapshotWait)
		defer cancel()
		s, err := c.pl.hub.style(tctx, c.language(), conv)
		if err != nil {
			if he := (*hubError)(nil); !errors.As(err, &he) || he.Status != http.StatusNotFound {
				c.logf("tone card: %s", hubOutcome(err)) // an older hub has no such route: nothing to say
			}
			s = last
		} else {
			c.pl.heard.Store(&heard{style: s, at: time.Now()})
		}
		got <- s
	}()
	return func() toneStyle {
		var s toneStyle
		if before != nil && before.style.Revision == 0 {
			select {
			case s = <-got:
			default:
				s = toneStyle{AssistantName: before.style.AssistantName}
			}
		} else {
			s = <-got
		}
		if meeting {
			s.Block = ""
		}
		c.mu.Lock()
		c.toneLast = s
		c.mu.Unlock()
		return s
	}
}

// assistantName is the name the owner gave the assistant ("" is Persona) for a read-aloud in lang: what the program's
// last tone read heard, read again in the background once it is a minute old, and read now (within snapshotWait) when
// nothing was heard yet, so a read-aloud never names the assistant differently from a call.
func (pl *Plugin) assistantName(ctx context.Context, lang i18n.Lang) string {
	read := func(ctx context.Context) (string, bool) {
		ctx, cancel := context.WithTimeout(ctx, snapshotWait)
		defer cancel()
		s, err := pl.hub.style(ctx, lang, "")
		if err != nil {
			return "", false
		}
		pl.heard.Store(&heard{style: s, at: time.Now()})
		return s.AssistantName, true
	}
	h := pl.heard.Load()
	if h == nil {
		name, _ := read(ctx)
		return name
	}
	if time.Since(h.at) > time.Minute && pl.heard.CompareAndSwap(h, &heard{style: h.style, at: time.Now()}) {
		go read(context.WithoutCancel(ctx)) // one refresh at a time: the swap marks it begun
	}
	return h.style.AssistantName
}
