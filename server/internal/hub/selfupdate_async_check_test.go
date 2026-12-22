//go:build !hub_shard || hub_update

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

const fixtureCheckVersion = "v2.0.0"

type checkProgressFixture struct {
	ID      string `json:"check_id"`
	Stage   string `json:"check_stage"`
	Version string `json:"candidate_version,omitempty"`
}

func newCheckPublisher(t *testing.T, checks string) *fakePublisher {
	t.Helper()
	const build = 202611021700
	script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = hub ]; then echo '{"format":1,"checks":%s}'; exit; fi
echo %s
echo 'channel release, build %d'
`, checks, fixtureCheckVersion, build)
	return newPublisherWithProgram(t, fixtureCheckVersion, build, script, func(m *update.Manifest) {
		m.HubPreflight = json.RawMessage(`{"format":1}`)
	})
}

func serveUpdateCheck(ctx context.Context, mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(ctx, method, "/api/v1/hub/update/check"+path, strings.NewReader(body))
	req.Header.Set("Accept-Language", "en")
	mux.ServeHTTP(w, req)
	return w
}

func decodeCheckReply[T any](t *testing.T, response *httptest.ResponseRecorder, status int) T {
	t.Helper()
	var reply T
	if response.Code != status {
		t.Fatalf("response = %d %s, want %d", response.Code, response.Body, status)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

func TestAsyncUpdateCheckSlowCandidateAndLegacyJoin(t *testing.T) {
	p := newCheckPublisher(t, "[]")
	h, _, _, _ := updatingHub(t, p, update.Release)
	u := h.upd
	u.settings.Auto = new(false)

	var manifests, downloads atomic.Int32
	releaseDownload := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(releaseDownload) }) }
	t.Cleanup(unblock)
	transport := u.client.Transport
	u.client.Transport = updateCheckTransport(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Path == testFeedPath():
			manifests.Add(1)
		case strings.HasSuffix(r.URL.Path, ".gz"):
			downloads.Add(1)
			select {
			case <-releaseDownload:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
		}
		return transport.RoundTrip(r)
	})

	mux := http.NewServeMux()
	u.routes(mux)
	ctx, cancel := context.WithCancel(t.Context())
	first := decodeCheckReply[checkProgressFixture](t, serveUpdateCheck(ctx, mux, "POST", "?async=1", "{}"), 202)
	cancel() // Disconnecting the initiating client must leave the shared download running.
	waitFor(t, "candidate download", func() bool { return downloads.Load() == 1 })
	progress := decodeCheckReply[checkProgressFixture](t, serveUpdateCheck(t.Context(), mux, "GET", "/"+first.ID, ""), 202)
	if first.ID == "" || progress.ID != first.ID || progress.Stage != "downloading" || progress.Version != fixtureCheckVersion {
		t.Fatalf("download progress = %+v, initial reply = %+v", progress, first)
	}
	const concurrent = 4
	replies := make(chan *httptest.ResponseRecorder, concurrent)
	for range concurrent {
		go func() { replies <- serveUpdateCheck(t.Context(), mux, "POST", "?async=1", "{}") }()
	}
	for range concurrent {
		if joined := decodeCheckReply[checkProgressFixture](t, <-replies, 202); joined.ID != first.ID {
			t.Fatalf("second check got %s, want %s", joined.ID, first.ID)
		}
	}

	// A non-opted-in request uses the synchronous response contract even when a
	// client that understands background checks started the work.
	legacy := make(chan *httptest.ResponseRecorder, 1)
	go func() { legacy <- serveUpdateCheck(t.Context(), mux, "POST", "", "{}") }()
	legacyStillWaiting := time.NewTimer(2 * updateprogram.QuickReply)
	defer legacyStillWaiting.Stop()
	select {
	case w := <-legacy:
		t.Fatalf("legacy reply returned before the candidate was ready: %d %s", w.Code, w.Body)
	case <-legacyStillWaiting.C:
	}
	unblock()
	select {
	case completed := <-legacy:
		legacyView := decodeCheckReply[updateView](t, completed, 200)
		if legacyView.Latest == nil || legacyView.Latest.Version != fixtureCheckVersion || !legacyView.CanUpdate {
			t.Fatalf("legacy check response = %+v", legacyView)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("legacy check did not return after the download")
	}
	final := decodeCheckReply[updateView](t, serveUpdateCheck(t.Context(), mux, "GET", "/"+first.ID, ""), 200)
	if final.Latest == nil || final.Latest.Version != fixtureCheckVersion || !final.CanUpdate || final.LastCheck == nil {
		t.Fatalf("final check = %+v", final)
	}
	cached := decodeCheckReply[updateView](t, serveUpdateCheck(t.Context(), mux, "POST", "?async=1", "{}"), 200)
	if cached.LastCheck == nil || !cached.LastCheck.Equal(*final.LastCheck) || cached.Latest == nil || cached.Latest.Version != fixtureCheckVersion {
		t.Fatalf("cached check = %+v", cached)
	}
	if manifests.Load() != 1 || downloads.Load() != 1 {
		t.Fatalf("same candidate read %d manifests and downloaded %d programs, want one of each", manifests.Load(), downloads.Load())
	}
	if missing := serveUpdateCheck(t.Context(), mux, "GET", "/unknown", ""); missing.Code != 404 {
		t.Fatalf("unknown check = %d", missing.Code)
	}
}

func TestAsyncUpdateCheckReturnsCandidateBlock(t *testing.T) {
	p := newCheckPublisher(t, `[{"category":"config","severity":"blocking","code":"check_required","next_step":"review_update"}]`)
	h, _, _, _ := updatingHub(t, p, update.Release)
	u := h.upd
	u.settings.Auto = new(false)
	mux := http.NewServeMux()
	u.routes(mux)
	w := serveUpdateCheck(t.Context(), mux, "POST", "?async=1", `{"preview":true}`)
	if w.Code == http.StatusAccepted {
		pending := decodeCheckReply[checkProgressFixture](t, w, 202)
		waitFor(t, "final block", func() bool {
			w = serveUpdateCheck(t.Context(), mux, "GET", "/"+pending.ID, "")
			return w.Code != http.StatusAccepted
		})
	}
	status := decodeCheckReply[updateView](t, w, 200)
	if status.Latest == nil || status.Latest.Version != fixtureCheckVersion || status.CanUpdate || status.Error == "" || status.Error != status.Why {
		t.Fatalf("missing candidate block or reason: %+v", status)
	}
	if status.Upgrade == nil || status.Upgrade.Risk != proto.HubUpgradeRiskHardBlock || len(status.Upgrade.Checks) != 1 ||
		status.Upgrade.Checks[0].Code != proto.HubUpgradeCodeCheckRequired || u.wantsAuto() {
		t.Fatalf("candidate finding = %+v", status.Upgrade)
	}
}

func TestAsyncUpdateCheckReadsOriginalPublisherFailure(t *testing.T) {
	p := newPublisher(t, fixtureCheckVersion, 202611021700)
	h, _, _, _ := updatingHub(t, p, update.Release)
	u := h.upd
	unblock := make(chan struct{})
	u.client.Transport = updateCheckTransport(func(r *http.Request) (*http.Response, error) {
		select {
		case <-unblock:
			return nil, errors.New("fixture publisher unavailable")
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	})
	mux := http.NewServeMux()
	u.routes(mux)
	w := serveUpdateCheck(t.Context(), mux, "POST", "?async=1", "{}")
	close(unblock)
	job := decodeCheckReply[checkProgressFixture](t, w, 202)
	waitFor(t, "publisher failure", func() bool {
		w = serveUpdateCheck(t.Context(), mux, "GET", "/"+job.ID, "")
		return w.Code != http.StatusAccepted
	})
	reply := decodeCheckReply[map[string]any](t, w, 502)
	if !strings.Contains(fmt.Sprint(reply["error"]), "fixture publisher unavailable") {
		t.Fatalf("publisher failure = %+v", reply)
	}
}
