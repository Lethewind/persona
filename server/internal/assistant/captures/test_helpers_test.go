package captures

import "github.com/nwverse/persona/server/internal/assistant/infotagcap"

// sortHost is a Host that only normalizes categories, against the manager's five (the root's infoCategories). It
// embeds the Host interface so the read-only test fakes satisfy the full surface without implementing route
// handling; the read paths under test never call Handle.
type sortHost struct {
	Host
}

func (sortHost) NormalCategories(cats []string) ([]string, bool) {
	return infotagcap.Normalize(cats, []string{"health", "finance", "relationships", "emotion", "legal_id"})
}

// slugTrack is a track that has only its slug.
type slugTrack struct {
	Track
	slug string
}

func (t slugTrack) Slug() string { return t.slug }
