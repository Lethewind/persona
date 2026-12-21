package materialalgo

import (
	"math"
	"strings"
	"testing"
	"time"
)

const testUUID = "01234567-89ab-4cde-8f01-23456789abcd"

func TestCheckPhoto(t *testing.T) {
	good := func() PhotoUpload {
		return PhotoUpload{ID: PhotoID(testUUID), Mime: MIMEJPEG, Data: []byte("img"), Width: 10, Height: 20,
			Text: "t", Caption: "c", Digest: "d"}
	}
	if err := CheckPhoto(good()); err != nil {
		t.Fatalf("good photo: %v", err)
	}
	cases := []struct {
		name string
		mut  func(*PhotoUpload)
		want string
	}{
		{"uppercase id", func(u *PhotoUpload) { u.ID = PhotoID(strings.ToUpper(string(u.ID))) }, "lowercase UUID"},
		{"short id", func(u *PhotoUpload) { u.ID = "abc" }, "lowercase UUID"},
		{"bad hex", func(u *PhotoUpload) { u.ID = "zzzzzzzz-0000-4000-8000-000000000000" }, "lowercase UUID"},
		{"wrong dashes", func(u *PhotoUpload) { u.ID = "000000000000400080000000000000000000" }, "lowercase UUID"},
		{"surrounding space", func(u *PhotoUpload) { u.ID = PhotoID(" " + testUUID + " ") }, "lowercase UUID"},
		{"bad mime", func(u *PhotoUpload) { u.Mime = "image/gif" }, "mime must be"},
		{"empty data", func(u *PhotoUpload) { u.Data = nil }, "no image"},
		{"zero width", func(u *PhotoUpload) { u.Width = 0 }, "no image"},
		{"negative height", func(u *PhotoUpload) { u.Height = -1 }, "no image"},
		{"long text", func(u *PhotoUpload) { u.Text = strings.Repeat("a", MaxPhotoText+1) }, "text is at most"},
		{"long caption", func(u *PhotoUpload) { u.Caption = strings.Repeat("b", MaxPhotoCaption+1) }, "caption at most"},
		{"no digest", func(u *PhotoUpload) { u.Digest = "" }, "no digest"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := good()
			tc.mut(&u)
			err := CheckPhoto(u)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
			if !strings.HasPrefix(err.Error(), ErrBadPhoto.Error()+":") {
				t.Fatalf("error %q not wrapped on %q", err.Error(), ErrBadPhoto)
			}
		})
	}
	// Boundary lengths pass.
	u := good()
	u.Text = strings.Repeat("a", MaxPhotoText)
	u.Caption = strings.Repeat("b", MaxPhotoCaption)
	if err := CheckPhoto(u); err != nil {
		t.Fatalf("boundary lengths: %v", err)
	}
}

func TestPhotoAtClamping(t *testing.T) {
	start := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	now := start.Add(100 * time.Second)
	ended := start.Add(60 * time.Second)
	// Open recording clamps to now.
	if got := PhotoAt(start, nil, 200, now); got != 100 {
		t.Fatalf("open clamp = %v, want 100", got)
	}
	// Ended recording clamps to ended_at.
	if got := PhotoAt(start, &ended, 200, now); got != 60 {
		t.Fatalf("ended clamp = %v, want 60", got)
	}
	// Within span stays.
	if got := PhotoAt(start, &ended, 30, now); got != 30 {
		t.Fatalf("within = %v, want 30", got)
	}
	// Negative and NaN become 0.
	if got := PhotoAt(start, &ended, -5, now); got != 0 {
		t.Fatalf("negative = %v, want 0", got)
	}
	if got := PhotoAt(start, &ended, math.NaN(), now); got != 0 {
		t.Fatalf("NaN = %v, want 0", got)
	}
	// A recording whose end precedes its start yields a zero span, not negative.
	badEnd := start.Add(-5 * time.Second)
	if got := PhotoAt(start, &badEnd, 10, now); got != 0 {
		t.Fatalf("negative span = %v, want 0", got)
	}
}

func TestRefIndex(t *testing.T) {
	refs := []PhotoRef{{N: 2, ID: "a"}, {N: 5, ID: "b"}}
	if RefIndex(refs, 5) != 1 {
		t.Fatal("RefIndex 5 = 1")
	}
	if RefIndex(refs, 9) != -1 {
		t.Fatal("RefIndex missing = -1")
	}
	if RefIndex(nil, 1) != -1 {
		t.Fatal("RefIndex nil = -1")
	}
}

func TestCitedChanged(t *testing.T) {
	b := PhotoBook{
		Photos:  []StoredPhoto{{N: 1}, {N: 2}},
		Deleted: []PhotoRef{{N: 3}},
	}
	// No change.
	if CitedChanged(b, map[int]bool{1: true}, map[int]bool{1: true}) {
		t.Fatal("unchanged cited")
	}
	// Listed photo citation toggled on.
	if !CitedChanged(b, map[int]bool{}, map[int]bool{1: true}) {
		t.Fatal("listed 1 added citation should change")
	}
	// Listed photo citation toggled off.
	if !CitedChanged(b, map[int]bool{2: true}, map[int]bool{}) {
		t.Fatal("listed 2 removed citation should change")
	}
	// Deleted photo cited before but not after (the only citation).
	if !CitedChanged(b, map[int]bool{3: true}, map[int]bool{}) {
		t.Fatal("deleted 3 citation removed should change")
	}
	// Deleted photo cited in both does not change.
	if CitedChanged(b, map[int]bool{3: true}, map[int]bool{3: true}) {
		t.Fatal("deleted 3 stays cited")
	}
}

func TestRoomPhotosFilterAndClone(t *testing.T) {
	b := PhotoBook{
		Photos: []StoredPhoto{
			{N: 1, ID: "a", Queued: true},
			{N: 2, ID: "b", Queued: false, Forwarded: true},
			{N: 3, ID: "c", Queued: true},
		},
		Withdraw: []PhotoRef{{N: 2, ID: "b"}},
	}
	queued, withdraw := RoomPhotos(b)
	if len(queued) != 2 || queued[0].N != 1 || queued[1].N != 3 {
		t.Fatalf("queued = %+v", queued)
	}
	if queued[0].Cited {
		t.Fatal("room photos must not carry Cited")
	}
	if len(withdraw) != 1 || withdraw[0].N != 2 {
		t.Fatalf("withdraw = %+v", withdraw)
	}
	// Mutating the returned clone must not touch the book.
	withdraw[0].N = 99
	if b.Withdraw[0].N != 2 {
		t.Fatal("withdraw slice was not cloned")
	}
}

func TestPhotoBookTransitions(t *testing.T) {
	b := &PhotoBook{Photos: []StoredPhoto{{N: 1, Forwarded: false, Queued: true}},
		Deleted: []PhotoRef{{N: 2}}, Withdraw: []PhotoRef{{N: 3}}}

	// Sending flips Forwarded and moves rev once.
	write, rev, err := ApplySending(b, 1)
	if err != nil || !write || !rev || !b.Photos[0].Forwarded {
		t.Fatalf("Sending = %v %v %v", write, rev, err)
	}
	// Idempotent.
	if write, rev, err := ApplySending(b, 1); err != nil || write || rev {
		t.Fatalf("Sending repeat = %v %v %v", write, rev, err)
	}
	// Missing listed photo.
	if _, _, err := ApplySending(b, 9); err != ErrPhotoNotFound {
		t.Fatalf("Sending missing err = %v", err)
	}
	// Forwarded clears Queued without moving rev.
	write, rev, err = ApplyForwarded(b, 1)
	if err != nil || !write || rev || b.Photos[0].Queued {
		t.Fatalf("Forwarded = %v %v %v", write, rev, err)
	}
	// Repeat is a no-op.
	if write, _, err := ApplyForwarded(b, 1); err != nil || write {
		t.Fatalf("Forwarded repeat = %v %v", write, err)
	}
	// A deleted-but-known number is a no-op, not not-found.
	if write, _, err := ApplyForwarded(b, 2); err != nil || write {
		t.Fatalf("Forwarded deleted = %v %v", write, err)
	}
	// Unknown number is not-found.
	if _, _, err := ApplyForwarded(b, 9); err != ErrPhotoNotFound {
		t.Fatalf("Forwarded unknown err = %v", err)
	}
	// Withdrawn removes the pending withdrawal, writes but does not move rev.
	write, rev, err = ApplyWithdrawn(b, 3)
	if err != nil || !write || rev || len(b.Withdraw) != 0 {
		t.Fatalf("Withdrawn = %v %v %v", write, rev, err)
	}
	// Withdrawn again is a no-op.
	if write, _, err := ApplyWithdrawn(b, 3); err != nil || write {
		t.Fatalf("Withdrawn repeat = %v %v", write, err)
	}
}

func TestPhotoNoteRule(t *testing.T) {
	text, err := CleanNote("  hello  ")
	if err != nil || text != "hello" {
		t.Fatalf("CleanNote = %q %v", text, err)
	}
	if _, err := CleanNote("   "); err == nil {
		t.Fatal("blank note must fail")
	}
	if _, err := CleanNote(strings.Repeat("x", MaxPhotoNote+1)); err == nil {
		t.Fatal("overlong note must fail")
	}
	b := &PhotoBook{Photos: []StoredPhoto{{N: 1, Forwarded: true, Note: "old"}}}
	if _, _, err := ApplyNote(b, 1, "new"); err != nil {
		t.Fatalf("ApplyNote: %v", err)
	}
	if b.Photos[0].Note != "new" {
		t.Fatal("note not set")
	}
	if write, rev, err := ApplyNote(b, 1, "new"); err != nil || write || rev {
		t.Fatalf("ApplyNote same = %v %v %v", write, rev, err)
	}
	if _, _, err := ApplyNote(b, 2, "x"); err != ErrPhotoNotFound {
		t.Fatalf("ApplyNote missing = %v", err)
	}
	b.Photos[0].Forwarded = false
	if _, _, err := ApplyNote(b, 1, "x"); err != ErrPhotoNotFound {
		t.Fatalf("ApplyNote not forwarded = %v", err)
	}
}

func TestDropPhotosRemovesCitationsAndRenumbers(t *testing.T) {
	m := &Minutes{
		Points:    []Point{{Text: "p1", Photo: 1}, {Text: "p2"}},
		Decisions: []Point{{Text: "d1", Photo: 1}, {Text: "d2", Who: "Ada"}},
		Actions:   []Action{{ID: "a1", What: "x", Photo: 1}, {ID: "a2", What: "y"}},
		Open:      []Item{{Text: "o1", Photo: 1}, {Text: "o2"}},
	}
	DropPhotos(m, func(n int) bool { return n == 1 })
	if len(m.Points) != 1 || m.Points[0].Text != "p2" {
		t.Fatalf("points = %+v", m.Points)
	}
	if len(m.Decisions) != 1 || m.Decisions[0].Text != "d2" || m.Decisions[0].Who != "Ada" {
		t.Fatalf("decisions = %+v", m.Decisions)
	}
	if len(m.Open) != 1 {
		t.Fatalf("open = %+v", m.Open)
	}
	if len(m.Actions) != 1 || m.Actions[0].ID != "a1" || m.Actions[0].What != "y" {
		t.Fatalf("actions renumber = %+v", m.Actions)
	}
}

func TestDropUnlistedPhotosUsesBook(t *testing.T) {
	m := &Minutes{Points: []Point{{Text: "a", Photo: 1}, {Text: "b", Photo: 2}}}
	b := PhotoBook{Photos: []StoredPhoto{{N: 2}}} // only 2 listed
	DropUnlistedPhotos(m, b)
	if len(m.Points) != 1 || m.Points[0].Photo != 2 {
		t.Fatalf("unlisted drop = %+v", m.Points)
	}
}

func TestDropPhotosKeepsZeroCitation(t *testing.T) {
	// cites requires n > 0, so a zero Photo never matches even when gone(0).
	m := &Minutes{Points: []Point{{Text: "zero", Photo: 0}}}
	DropPhotos(m, func(int) bool { return true })
	if len(m.Points) != 1 {
		t.Fatal("zero citation must be kept")
	}
}
