package docwriter

import (
	"encoding/json"

	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
)

// encodeBook renders a whole book in the legacy canonical shape: 2-space
// indent plus a trailing newline (photos.json/artifacts.json). The Core
// re-marshals on UpdateBook but matching the bytes keeps replay goldens direct.
func encodeBook(v any) ([]byte, error) {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// decodeBook parses a CAS book patch's JSON into v. An empty patch (the
// synthetic missing-book starting state) leaves v at its zero value.
func decodeBook(data []byte, v any) error {
	if len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, v)
}

// normalizePhotoNext reproduces Core readPhotosLocked's high-water floor: a
// missing/hand-written book never hands out number 0 or a number already used by
// a photo or deleted reference.
func normalizePhotoNext(b *materialalgo.PhotoBook) {
	if b.Next < 1 {
		b.Next = 1
	}
	for _, p := range b.Photos {
		if p.N+1 > b.Next {
			b.Next = p.N + 1
		}
	}
	for _, d := range b.Deleted {
		if d.N+1 > b.Next {
			b.Next = d.N + 1
		}
	}
}

// normalizeArtifactNext is the artifact-book counterpart of normalizePhotoNext.
func normalizeArtifactNext(b *materialalgo.ArtifactBook) {
	if b.Next < 1 {
		b.Next = 1
	}
	for _, a := range b.Artifacts {
		if a.N+1 > b.Next {
			b.Next = a.N + 1
		}
	}
}
