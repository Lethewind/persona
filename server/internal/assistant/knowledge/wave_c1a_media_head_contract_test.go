package knowledge

// Wave C1a history-media contract goldens. The original recording photo/attachment URLs are Core-owned read routes
// that must keep answering GET and HEAD after the recording module moves into an extension or is compiled out. These
// tests lock HEAD/GET parity, the safe headers, the literal artifact_not_found code (previously only the 404 status was
// asserted), and the book-indexed-but-file-missing case.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func waveC1aSeedMedia(t *testing.T) (c *Component, recID string, photoBytes, imgBytes []byte) {
	t.Helper()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	recID = "44444444-4444-4444-8444-444444444444"
	f := newFakeHub()
	c = newKBService(t, f)
	e := kbEng(t, c)
	core, rid := kb.RecordingCore(e), recordingwire.ID(recID)
	r := &recordingwire.Recording{ID: rid, Revision: 1, StartedAt: now, Duration: 30, Language: "en-US",
		Device: "phone", Title: "Media history", Complete: true, Kind: recordingwire.RecordingMeeting,
		Segments: 1, Updated: now}
	r.Name = core.RecordingName(r)
	if err := core.CommitRecording(r, []kb.RecordingSegment{{Start: 0, End: 5, Text: "Media stays readable."}}); err != nil {
		t.Fatal(err)
	}

	photoBytes = []byte("\xff\xd8wave-c1a-photo-bytes\xff\xd9")
	imgBytes = []byte("\x89PNG\r\n\x1a\nwave-c1a-artifact-image")
	photoBook := recordingwire.PhotoBook{Next: 2, Rev: 1, Photos: []recordingwire.StoredPhoto{
		{N: 1, ID: "photo-1", At: 1, Mime: kb.PhotoJPEG, Width: 10, Height: 10, AddedAt: now, Digest: "p1"},
		// N:2 is indexed but its file is deliberately absent: the read must report photo_not_found, not a 500.
		{N: 2, ID: "photo-2", At: 2, Mime: kb.PhotoJPEG, Width: 10, Height: 10, AddedAt: now, Digest: "p2"},
	}}
	artifactBook := recordingwire.ArtifactBook{Next: 2, Rev: 1, Artifacts: []recordingwire.StoredArtifact{
		{N: 1, ID: "doc-1", Kind: recordingwire.ArtifactDoc, Title: "A doc without an image", AddedAt: now},
		{N: 2, ID: "img-2", Kind: recordingwire.ArtifactImage, HasImage: true, Mime: recordingwire.PhotoPNG,
			Width: 8, Height: 8, Title: "Chart", AddedAt: now},
	}}
	files := core.Locks().Files
	files.Lock()
	attDir := core.Path(rid, recordingwire.DirAttachments)
	if err := os.MkdirAll(attDir, 0o700); err != nil {
		files.Unlock()
		t.Fatal(err)
	}
	if err := core.WriteDurable(filepath.Join(attDir, photoBook.Photos[0].FileName()), photoBytes); err != nil {
		files.Unlock()
		t.Fatal(err)
	}
	if err := core.WriteDurable(filepath.Join(attDir, artifactBook.Artifacts[1].FileName()), imgBytes); err != nil {
		files.Unlock()
		t.Fatal(err)
	}
	if err := core.PutPhotoBook(rid, &photoBook, now, core.Zone()); err != nil {
		files.Unlock()
		t.Fatal(err)
	}
	if err := core.PutArtifactBook(rid, &artifactBook, now, core.Zone()); err != nil {
		files.Unlock()
		t.Fatal(err)
	}
	files.Unlock()
	return c, recID, photoBytes, imgBytes
}

func waveC1aMediaCode(t *testing.T, c *Component, method, path string) (int, string, http.Header) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	serveHTTP(c, w, req)
	var env struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &env)
	return w.Code, env.Code, w.Header()
}

// GET and HEAD on the original photo/image URLs agree on status and safe headers; over a real HTTP connection HEAD
// carries no body but still advertises the entity length.
func TestWaveC1aMediaGetHeadParityAndHeaders(t *testing.T) {
	c, id, photoBytes, imgBytes := waveC1aSeedMedia(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { serveHTTP(c, w, r) }))
	defer srv.Close()

	check := func(path, wantMime string, wantBytes []byte) {
		t.Helper()
		getResp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer getResp.Body.Close()
		if getResp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: %d", path, getResp.StatusCode)
		}
		if got := getResp.Header.Get("Content-Type"); got != wantMime {
			t.Fatalf("GET %s content-type %q want %q", path, got, wantMime)
		}
		if getResp.Header.Get("X-Content-Type-Options") != "nosniff" || getResp.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatalf("GET %s unsafe headers: %v", path, getResp.Header)
		}

		headResp, err := http.Head(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer headResp.Body.Close()
		if headResp.StatusCode != http.StatusOK {
			t.Fatalf("HEAD %s: %d", path, headResp.StatusCode)
		}
		if headResp.Header.Get("Content-Type") != wantMime ||
			headResp.Header.Get("X-Content-Type-Options") != "nosniff" ||
			headResp.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatalf("HEAD %s headers differ: %v", path, headResp.Header)
		}
		if headResp.ContentLength != int64(len(wantBytes)) {
			t.Fatalf("HEAD %s content-length %d want %d", path, headResp.ContentLength, len(wantBytes))
		}
		// The real server must suppress the HEAD entity body.
		buf := make([]byte, 16)
		n, _ := headResp.Body.Read(buf)
		if n != 0 {
			t.Fatalf("HEAD %s leaked %d body bytes", path, n)
		}
	}
	check("/api/v1/recordings/"+id+"/photos/1", kb.PhotoJPEG, photoBytes)
	check("/api/v1/recordings/"+id+"/artifacts/2", recordingwire.PhotoPNG, imgBytes)
}

// Error codes are identical for GET and HEAD and use the specific photo/artifact codes, including a book entry whose
// file was removed and a doc artifact that has no image bytes.
func TestWaveC1aMediaNotFoundCodesGetAndHead(t *testing.T) {
	c, id, _, _ := waveC1aSeedMedia(t)
	cases := []struct {
		path string
		code string
	}{
		{"/api/v1/recordings/" + id + "/photos/2", "photo_not_found"},       // indexed, file missing
		{"/api/v1/recordings/" + id + "/photos/9", "photo_not_found"},       // no book entry
		{"/api/v1/recordings/" + id + "/artifacts/1", "artifact_not_found"}, // doc without image
		{"/api/v1/recordings/" + id + "/artifacts/9", "artifact_not_found"}, // no entry
		{"/api/v1/recordings/77777777-7777-4777-8777-777777777777/photos/1", "recording_not_found"},
		{"/api/v1/recordings/77777777-7777-4777-8777-777777777777/artifacts/1", "recording_not_found"},
	}
	for _, tc := range cases {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			code, got, _ := waveC1aMediaCode(t, c, method, tc.path)
			if code != http.StatusNotFound || got != tc.code {
				t.Fatalf("%s %s: status=%d code=%q, want 404/%q", method, tc.path, code, got, tc.code)
			}
		}
	}
}
