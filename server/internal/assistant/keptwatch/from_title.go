package keptwatch

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// TitleLookup reads an optional referenced session row.
type TitleLookup func(ctx context.Context, machine, session string) (proto.Session, bool)

// RowSpace reports the conversation's Space and whether that could be determined.
type RowSpace func(ctx context.Context, row proto.Session) (space string, known bool)

// TitleHidden says an extension caller must not see this conversation's title.
type TitleHidden func(ctx context.Context, row proto.Session) bool

// ResolveFromTitle chooses a quiet note's sender title without leaking a Space or hidden conversation title. The
// caller passes its already-checked scoped/extension flags; the fallback is the generic "External".
func ResolveFromTitle(ctx context.Context, fromMachine, fromSession, defaultTitle string, scoped, extension bool, lookup TitleLookup, rowSpace RowSpace, hidden TitleHidden) string {
	if fromMachine != "" && fromSession != "" {
		if row, found := lookup(ctx, fromMachine, fromSession); found && !row.IsDeleted() {
			canReadTitle := true
			if scoped && rowSpace != nil {
				space, known := rowSpace(ctx, row)
				canReadTitle = known && space == ""
			}
			if canReadTitle && extension && hidden != nil {
				canReadTitle = !hidden(ctx, row)
			}
			if canReadTitle {
				if title := Title(row.Title); title != "" {
					return cutTitle(title, QuietMessageTitleMost)
				}
			}
		}
	}
	if defaultTitle != "" {
		return cutTitle(Title(defaultTitle), QuietMessageTitleMost)
	}
	return "External"
}

func cutTitle(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n]))
	}
	return s
}
