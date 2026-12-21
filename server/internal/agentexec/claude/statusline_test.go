package claude

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A line that goes away is emitted as null; only an unchanged line or an ended watch emits nothing.
func TestMergeLiveEmitsTheLineGoingAway(t *testing.T) {
	working := &proto.SessionLive{Verb: "Frosting", ElapsedS: 3, At: "2026-01-02T03:04:05Z"}
	reread := &proto.SessionLive{Verb: "Frosting", ElapsedS: 3, At: "2026-01-02T03:04:06Z"}
	for _, tc := range []struct {
		name     string
		prev, l  *proto.SessionLive
		ended    bool
		wantEmit bool
		wantNull bool
	}{
		{name: "first line", l: working, wantEmit: true},
		{name: "same line read again", prev: working, l: reread},
		{name: "line gone", prev: working, wantEmit: true, wantNull: true},
		{name: "still no line", prev: nil, l: nil},
		{name: "watch ended", prev: working, ended: true},
	} {
		got, emit := MergeLive(tc.prev, tc.l, tc.ended)
		if emit != tc.wantEmit || (emit && (got == nil) != tc.wantNull) {
			t.Errorf("%s: MergeLive = %+v, %v; want emit %v, null %v", tc.name, got, emit, tc.wantEmit, tc.wantNull)
		}
	}
}
