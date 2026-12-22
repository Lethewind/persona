package openaispeech

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEncodeWAV(t *testing.T) {
	pcm := make([]byte, 321) // odd length to verify even truncation
	for i := 0; i < 320; i += 2 {
		binary.LittleEndian.PutUint16(pcm[i:i+2], uint16(i))
	}
	wav := encodeWAV(pcm)
	if len(wav) != 44+320 {
		t.Fatalf("wav len=%d, want %d", len(wav), 44+320)
	}
	if string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || string(wav[12:16]) != "fmt " || string(wav[36:40]) != "data" {
		t.Fatalf("invalid WAV header markers: %q", wav[:44])
	}
	if got := binary.LittleEndian.Uint32(wav[24:28]); got != sampleRate {
		t.Fatalf("sample rate=%d, want %d", got, sampleRate)
	}
	if got := binary.LittleEndian.Uint32(wav[40:44]); got != 320 {
		t.Fatalf("data size=%d, want 320", got)
	}
	off, rate, ok := parseWAVHeader(wav)
	if !ok || off != 44 || rate != sampleRate {
		t.Fatalf("parseWAVHeader = (%d, %d, %v), want (44, %d, true)", off, rate, ok, sampleRate)
	}
}

func TestGlossaryPrompt(t *testing.T) {
	got := glossaryPrompt([]string{" Persona ", "persona", "", "Whisper", "Speaches"})
	if got != "Persona, Whisper, Speaches" {
		t.Fatalf("glossaryPrompt = %q", got)
	}
	var long []string
	for i := 0; i < 100; i++ {
		long = append(long, strings.Repeat("a", 20))
	}
	if p := glossaryPrompt(long); len([]rune(p)) > glossaryMaxRunes {
		t.Fatalf("glossaryPrompt exceeded cap: %d", len([]rune(p)))
	}
}

func TestTranscribeWAVMultipartAndSegments(t *testing.T) {
	var (
		gotAuth     string
		gotModel    string
		gotFormat   string
		gotLang     string
		gotPrompt   string
		gotFilename string
		gotWAVHead  []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("ParseMultipartForm: %v", err)
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		gotModel = r.FormValue("model")
		gotFormat = r.FormValue("response_format")
		gotLang = r.FormValue("language")
		gotPrompt = r.FormValue("prompt")
		file, hdr, err := r.FormFile("file")
		if err != nil {
			t.Errorf("FormFile: %v", err)
			return
		}
		defer file.Close()
		gotFilename = hdr.Filename
		data, _ := io.ReadAll(file)
		if len(data) >= 12 {
			gotWAVHead = data[:12]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text":     "Hello world. How are you?",
			"duration": 2.0,
			"segments": []map[string]any{
				{"start": 0.1, "end": 0.9, "text": " Hello world. "},
				{"start": 1.0, "end": 1.8, "text": "How are you?"},
			},
		})
	}))
	defer srv.Close()

	pcm := make([]byte, 2*bytesPerSec) // 2 seconds
	res, err := transcribeWAV(t.Context(), srv.Client(), srv.URL+"/v1/audio/transcriptions", "", "whisper-1", "", "Persona, Kokoro", pcm, 10.0)
	if err != nil {
		t.Fatalf("transcribeWAV keyless: %v", err)
	}
	if gotAuth != "" {
		t.Fatalf("expected no Authorization header when key is empty, got %q", gotAuth)
	}
	if gotModel != "whisper-1" || gotFormat != "verbose_json" || gotLang != "" || gotPrompt != "Persona, Kokoro" {
		t.Fatalf("unexpected fields: model=%q format=%q lang=%q prompt=%q", gotModel, gotFormat, gotLang, gotPrompt)
	}
	if gotFilename != "audio.wav" || !bytes.Equal(gotWAVHead[:4], []byte("RIFF")) || !bytes.Equal(gotWAVHead[8:12], []byte("WAVE")) {
		t.Fatalf("unexpected file upload: name=%q head=%q", gotFilename, gotWAVHead)
	}
	if len(res.sentences) != 2 {
		t.Fatalf("sentences=%+v, want 2", res.sentences)
	}
	if res.sentences[0].start != 10.1 || res.sentences[0].end != 10.9 || res.sentences[0].text != "Hello world." {
		t.Fatalf("sentence[0] = %+v", res.sentences[0])
	}
	if res.sentences[1].start != 11.0 || res.sentences[1].end != 11.8 || res.sentences[1].text != "How are you?" {
		t.Fatalf("sentence[1] = %+v", res.sentences[1])
	}

	// Verify Bearer auth and explicit language hint are forwarded when set.
	_, err = transcribeWAV(t.Context(), srv.Client(), srv.URL+"/v1/audio/transcriptions", "sk-test-token", "local-whisper", "ja", "", pcm, 0)
	if err != nil {
		t.Fatalf("transcribeWAV with key: %v", err)
	}
	if gotAuth != "Bearer sk-test-token" || gotLang != "ja" || gotModel != "local-whisper" {
		t.Fatalf("unexpected keyed request: auth=%q lang=%q model=%q", gotAuth, gotLang, gotModel)
	}
}

func TestTranscribeWAVFallbacksAndErrors(t *testing.T) {
	t.Run("json without segments falls back to window timestamps", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"text": "Plain text only"}`))
		}))
		defer srv.Close()
		pcm := make([]byte, bytesPerSec) // 1 s
		res, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, "", "whisper-1", "", "", pcm, 5.0)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.sentences) != 1 || res.sentences[0].start != 5.0 || res.sentences[0].end != 6.0 || res.sentences[0].text != "Plain text only" {
			t.Fatalf("unexpected fallback: %+v", res)
		}
	})

	t.Run("http status errors map to failure kinds", func(t *testing.T) {
		for _, tc := range []struct {
			status   int
			body     string
			wantKind string
		}{
			{http.StatusUnauthorized, `{"error":{"message":"Incorrect API key"}}`, failForbidden},
			{http.StatusForbidden, `{"error":"forbidden"}`, failForbidden},
			{http.StatusNotFound, `{"detail":"model not found"}`, failNotFound},
			{http.StatusTooManyRequests, `{"error":{"message":"rate limit"}}`, failBusy},
			{http.StatusInternalServerError, `internal error`, failFailed},
			{http.StatusServiceUnavailable, `overloaded`, failBusy},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			pcm := make([]byte, bytesPerSec/2)
			_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, "k", "whisper-1", "", "", pcm, 0)
			srv.Close()
			if err == nil || kindOf(err) != tc.wantKind {
				t.Errorf("status %d: err=%v (kind=%s), want %s", tc.status, err, kindOf(err), tc.wantKind)
			}
		}
	})
}

func TestTranscribeWAVAndProbeRejectHTTP200JSONErrors(t *testing.T) {
	rejectCases := []struct {
		name     string
		body     string
		wantKind string
	}{
		{
			name:     "nested json auth error",
			body:     `{"error":{"message":"Invalid API key"}}`,
			wantKind: failForbidden,
		},
		{
			name:     "plain string json rate limit error",
			body:     `{"error":"rate limit exceeded"}`,
			wantKind: failBusy,
		},
		{
			name:     "fastapi detail error without text field",
			body:     `{"detail":"Model whisper-99 not found"}`,
			wantKind: failFailed,
		},
		{
			name:     "gateway message auth error without text field",
			body:     `{"code":401,"message":"Unauthorized"}`,
			wantKind: failForbidden,
		},
		{
			name:     "json null body",
			body:     `null`,
			wantKind: failFailed,
		},
	}

	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			pcm := make([]byte, bytesPerSec/2)
			_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL+"/v1/audio/transcriptions", "sk-test", "whisper-1", "", "", pcm, 0)
			if err == nil || kindOf(err) != tc.wantKind {
				t.Fatalf("transcribeWAV got err=%v (kind=%s), want kind %s", err, kindOf(err), tc.wantKind)
			}

			readOff := false
			pl := newPlugin(settingsForm{}, "", "en", nil)
			res := pl.checkSettings(t.Context(), settingsForm{STTURL: srv.URL + "/v1", ReadAnswers: &readOff}, "sk-test", srv.Client())
			if res.Ok {
				t.Fatalf("checkSettings reported Ok=true for HTTP 200 error body %s", tc.body)
			}
		})
	}

	t.Run("valid empty silence and null error field still succeed", func(t *testing.T) {
		for _, body := range []string{`{"text":""}`, `{"text":"Hello","error":null}`, `{"text":"","segments":[],"error":false}`} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			}))
			pcm := make([]byte, bytesPerSec/2)
			_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, "", "whisper-1", "", "", pcm, 0)
			srv.Close()
			if err != nil {
				t.Errorf("valid body %s failed unexpectedly: %v", body, err)
			}
		}
	})
}

func TestParseSTTResponseTextPlainStartingWithBrace(t *testing.T) {
	t.Run("non-json text/plain starting with brace falls back to plain text", func(t *testing.T) {
		res, err := parseSTTResponse([]byte("{laughter} Hello world\n"), "text/plain; charset=utf-8", http.StatusOK, 4.0, 2.0)
		if err != nil {
			t.Fatalf("expected plain-text fallback, got err: %v", err)
		}
		if len(res.sentences) != 1 || res.sentences[0].text != "{laughter} Hello world" || res.sentences[0].start != 4.0 || res.sentences[0].end != 6.0 {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("text/plain carrying valid JSON error object is still rejected", func(t *testing.T) {
		for _, tc := range []struct {
			body     string
			wantKind string
		}{
			{`{"error":{"message":"Invalid API key"}}`, failForbidden},
			{`{"detail":"Model not found"}`, failFailed},
		} {
			_, err := parseSTTResponse([]byte(tc.body), "text/plain", http.StatusOK, 0, 1.0)
			if err == nil || kindOf(err) != tc.wantKind {
				t.Errorf("body %s: err=%v (kind=%s), want %s", tc.body, err, kindOf(err), tc.wantKind)
			}
		}
	})

	t.Run("application/json non-json starting with brace still fails decode", func(t *testing.T) {
		_, err := parseSTTResponse([]byte("{laughter} Hello world"), "application/json", http.StatusOK, 0, 1.0)
		if err == nil || kindOf(err) != failFailed {
			t.Fatalf("expected decode failure for application/json, got err=%v", err)
		}
	})
}
