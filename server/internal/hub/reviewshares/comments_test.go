package reviewshares

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

type commentStore struct {
	Store
	snap     db.ReviewSnapshot
	comments []db.ReviewComment
	created  []db.ReviewComment
}

func (s *commentStore) ReviewSnapshotByID(context.Context, string) (*db.ReviewSnapshot, []db.ReviewSnapshotAsset, []db.ReviewComment, error) {
	snap := s.snap
	return &snap, nil, s.comments, nil
}

func (s *commentStore) CreateReviewComment(_ context.Context, c db.ReviewComment) (db.ReviewComment, error) {
	s.created = append(s.created, c)
	return c, nil
}

type commentHost struct {
	Host
}

func (commentHost) SectionLabel(_ string, sectionKey, storedLabel, _ string) string {
	if storedLabel != "" {
		return storedLabel
	}
	return sectionKey
}

func TestOwnerReplyCommentValidatesExplicitSectionKey(t *testing.T) {
	parent := db.ReviewComment{
		ID:           "cmt_parent",
		SnapshotID:   "snap_1",
		SectionKey:   "sec-1",
		SectionLabel: "Intro",
		Body:         "Parent body",
	}

	t.Run("rejects invalid explicit section_key on reply", func(t *testing.T) {
		for _, badKey := range []string{
			"bad section!",
			"../escape",
			strings.Repeat("a", 129),
		} {
			store := &commentStore{
				snap:     db.ReviewSnapshot{ID: "snap_1", Markdown: "# Intro"},
				comments: []db.ReviewComment{parent},
			}
			owner := NewOwner(store, commentHost{}, new(Digests), "owner")
			payload, err := json.Marshal(map[string]any{
				"parent_id":   parent.ID,
				"section_key": badKey,
				"body":        "Owner reply",
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/review-shares/snap_1/comments", strings.NewReader(string(payload)))
			req.SetPathValue("id", "snap_1")
			w := httptest.NewRecorder()

			owner.Comment(w, req)

			if w.Code != http.StatusBadRequest {
				t.Fatalf("section_key=%q: status = %d, want %d (body: %s)", badKey, w.Code, http.StatusBadRequest, w.Body.String())
			}
			var errResp struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &errResp); err != nil || errResp.Code != "invalid_section" {
				t.Fatalf("section_key=%q: code = %q (err=%v), want invalid_section (body: %s)", badKey, errResp.Code, err, w.Body.String())
			}
			if len(store.created) != 0 {
				t.Fatalf("section_key=%q: invalid reply was persisted: %+v", badKey, store.created)
			}
		}
	})

	t.Run("inherits parent section_key when omitted and accepts valid explicit section_key", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			key  string
			want string
		}{
			{name: "omitted inherits parent", key: "", want: "sec-1"},
			{name: "whitespace inherits parent", key: "   ", want: "sec-1"},
			{name: "valid explicit accepted", key: "sec-2", want: "sec-2"},
		} {
			store := &commentStore{
				snap:     db.ReviewSnapshot{ID: "snap_1", Markdown: "# Intro"},
				comments: []db.ReviewComment{parent},
			}
			owner := NewOwner(store, commentHost{}, new(Digests), "owner")
			payload, err := json.Marshal(map[string]any{
				"parent_id":   parent.ID,
				"section_key": tc.key,
				"body":        "Owner reply",
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/review-shares/snap_1/comments", strings.NewReader(string(payload)))
			req.SetPathValue("id", "snap_1")
			w := httptest.NewRecorder()

			owner.Comment(w, req)

			if w.Code != http.StatusCreated {
				t.Fatalf("%s: status = %d, want %d (body: %s)", tc.name, w.Code, http.StatusCreated, w.Body.String())
			}
			if len(store.created) != 1 || store.created[0].SectionKey != tc.want {
				t.Fatalf("%s: created = %+v, want SectionKey=%q", tc.name, store.created, tc.want)
			}
		}
	})
}
