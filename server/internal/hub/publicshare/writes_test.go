package publicshare

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
)

type writeGateway struct {
	readerGateway
	checks int
	wakes  int
}

func (gateway *writeGateway) CheckPasscode(hash, passcode string) bool {
	gateway.checks++
	return hash == "stored" && passcode == "correct"
}

func (gateway *writeGateway) WakeDigest() { gateway.wakes++ }

func (*writeGateway) SectionLabel(_, key, _, _ string) string { return key }

type failedWrites struct{ Store }

func (failedWrites) RecordReviewUnlock(context.Context, string, string, int, string) error {
	return context.DeadlineExceeded
}

func (failedWrites) CreateReviewComment(context.Context, db.ReviewComment) (db.ReviewComment, error) {
	return db.ReviewComment{}, context.DeadlineExceeded
}

func TestUnlockLimitsAcrossSnapshotsAndPeers(t *testing.T) {
	var access Access
	gateway := new(writeGateway)
	now := time.Now()
	reviewer := &db.ReviewReviewerIdentity{ID: "reviewer"}
	try := func(snapshot, peer string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/unlock", strings.NewReader(`{"passcode":"incorrect"}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		access.unlock(response, request, nil, gateway, &db.ReviewSnapshot{ID: snapshot, HasPasscode: true}, reviewer, peer, now)
		return response
	}
	for _, id := range []string{"one", "two", "three"} {
		for range 5 {
			requireDenial(t, try(id, "peer"), 403, "invalid_passcode")
		}
	}
	for _, id := range []string{"one", "four"} {
		response := try(id, "peer")
		requireDenial(t, response, 429, "rate_limited")
		if response.Header().Get("Retry-After") != "30" || gateway.checks != 15 {
			t.Fatal("denied attempts must not run the password hash")
		}
	}
	requireDenial(t, try("one", "other"), 403, "invalid_passcode")
	now = now.Add(10 * time.Second)
	requireDenial(t, try("one", "peer"), 429, "rate_limited")
	requireDenial(t, try("four", "peer"), 403, "invalid_passcode")
	now = now.Add(20 * time.Second)
	requireDenial(t, try("one", "peer"), 403, "invalid_passcode")
}

func TestCommentLimitsAndFailedWritesDoNotWakeDigest(t *testing.T) {
	var access Access
	gateway := new(writeGateway)
	now := time.Now()
	snapshot := &db.ReviewSnapshot{ID: "snapshot"}
	try := func(reviewer, peer string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/comments", strings.NewReader(`{"section_key":"intro","body":"note"}`))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		identity := &db.ReviewReviewerIdentity{ID: reviewer, DisplayName: "Reader"}
		access.comment(response, request, failedWrites{}, gateway, snapshot, identity, nil, peer, now)
		return response
	}
	for range 8 {
		requireDenial(t, try("first", "peer"), 503, "unavailable")
	}
	requireDenial(t, try("first", "peer"), 429, "rate_limited")
	requireDenial(t, try("second", "peer"), 503, "unavailable")
	response := try("third", "peer")
	requireDenial(t, response, 429, "rate_limited")
	if response.Header().Get("Retry-After") != "5" || gateway.wakes != 0 {
		t.Fatalf("retry delay %q, wakes %d", response.Header().Get("Retry-After"), gateway.wakes)
	}
}

func TestUnlockPersistenceFailureAndPasscodeRotation(t *testing.T) {
	store := openStore(t)
	id, path := publish(t, store, db.ReviewSnapshot{Title: "Private", Markdown: "protected", PasscodeHash: "stored", PasscodeVersion: 1})
	cookie := reviewerCookie(t, request(store, http.MethodGet, path))
	var access Access
	gateway := new(writeGateway)
	post := func(target Store, tail, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path+tail, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		response := httptest.NewRecorder()
		access.Serve(response, req, target, gateway)
		return response
	}
	const unlock = `{"passcode":"correct"}`
	const profile = `{"display_name":"Reader"}`
	requireDenial(t, post(store, "/unlock", unlock+`{}`), 400, "invalid_request")
	requireDenial(t, post(failedWrites{store}, "/unlock", unlock), 503, "unavailable")
	requireDenial(t, post(store, "/profile", profile), 403, "passcode_required")
	if response := post(store, "/unlock", unlock); response.Code != 200 {
		t.Fatalf("unlock: %d %s", response.Code, response.Body)
	}
	if response := post(store, "/profile", profile); response.Code != 200 {
		t.Fatalf("profile: %d %s", response.Code, response.Body)
	}
	const comment = `{"section_key":"intro","body":"feedback"}`
	if response := post(store, "/comments", comment); response.Code != 201 || gateway.wakes != 1 {
		t.Fatalf("comment: %d %s, wakes %d", response.Code, response.Body, gateway.wakes)
	}
	replacement := "new-hash"
	if _, err := store.UpdateReviewSnapshot(t.Context(), id, db.ReviewSnapshotUpdate{PasscodeHash: &replacement, BumpPasscode: true}); err != nil {
		t.Fatal(err)
	}
	requireDenial(t, post(store, "/profile", profile), 403, "passcode_required")
	requireDenial(t, post(store, "/comments", comment), 403, "passcode_required")
}

func TestAssetFilename(t *testing.T) {
	for _, test := range []struct{ name, ref, want string }{
		{"", `folder\image.png`, "image.png"},
		{" /dir/na\"me\n.png ", "", "name.png"},
		{"..", "", "asset"},
		{strings.Repeat("a", 121), "", strings.Repeat("a", 120)},
		{"a" + strings.Repeat("图", 45) + ".png", "", "a" + strings.Repeat("图", 39)},
		{"x" + strings.Repeat("📷", 35), "", "x" + strings.Repeat("📷", 29)},
	} {
		got := SanitizeAssetFilename(test.name, test.ref)
		if !utf8.ValidString(got) {
			t.Errorf("%q, %q: produced invalid UTF-8 %x", test.name, test.ref, []byte(got))
		}
		if len(got) > 120 {
			t.Errorf("%q, %q: length %d exceeds 120", test.name, test.ref, len(got))
		}
		if got != test.want {
			t.Errorf("%q, %q: got %q, want %q", test.name, test.ref, got, test.want)
		}
	}
}

func TestQuoteAdmissionCountsRunesBeforeWriting(t *testing.T) {
	store := openStore(t)
	_, path := publish(t, store, db.ReviewSnapshot{Title: "Review", Markdown: "Details"})
	cookie := reviewerCookie(t, request(store, http.MethodGet, path))
	var access Access
	gateway := new(writeGateway)
	post := func(quote, prefix string) *httptest.ResponseRecorder {
		body, err := json.Marshal(map[string]string{
			"section_key": "intro", "body": "note", "display_name": "Reviewer",
			"quote_text": quote, "quote_prefix": prefix,
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, path+"/comments", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		response := httptest.NewRecorder()
		access.Serve(response, req, store, gateway)
		return response
	}
	quote, prefix := strings.Repeat("é", 1000), strings.Repeat("é", 256)
	requireDenial(t, post(quote+"é", prefix), http.StatusBadRequest, "invalid_quote")
	requireDenial(t, post(quote, prefix+"é"), http.StatusBadRequest, "invalid_quote")
	if response := post(quote, prefix); response.Code != http.StatusCreated || gateway.wakes != 1 {
		t.Fatalf("comment: %d %s, wakes %d", response.Code, response.Body, gateway.wakes)
	}
}
