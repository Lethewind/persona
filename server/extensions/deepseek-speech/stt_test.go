package deepseekspeech

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
}

func TestTranscribeWAVMultipartAndResponse(t *testing.T) {
	var (
		gotAuth     string
		gotFields   map[string][]string
		gotFilename string
		gotWAVHead  []byte
	)
	const key = "sk-deepseek-test-key-0123456789"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("ParseMultipartForm: %v", err)
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		gotFields = r.MultipartForm.Value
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
			"request_id":  "req-1",
			"text":        " Hello DeepSeek. ",
			"duration_ms": 1500,
		})
	}))
	defer srv.Close()

	pcm := make([]byte, 2*bytesPerSec) // 2 seconds
	res, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, key, pcm, 10.0)
	if err != nil {
		t.Fatalf("transcribeWAV: %v", err)
	}
	if gotAuth != "Bearer "+key {
		t.Fatalf("Authorization=%q, want Bearer key", gotAuth)
	}
	if len(gotFields) != 0 {
		t.Fatalf("unexpected extra multipart fields: %v", gotFields)
	}
	if gotFilename != "audio.wav" || !bytes.Equal(gotWAVHead[:4], []byte("RIFF")) || !bytes.Equal(gotWAVHead[8:12], []byte("WAVE")) {
		t.Fatalf("unexpected file upload: name=%q head=%q", gotFilename, gotWAVHead)
	}
	if len(res.sentences) != 1 {
		t.Fatalf("sentences=%+v, want 1", res.sentences)
	}
	if res.sentences[0].start != 10.0 || res.sentences[0].end != 12.0 || res.sentences[0].text != "Hello DeepSeek." {
		t.Fatalf("sentence[0] = %+v", res.sentences[0])
	}
	if res.duration != 1.5 {
		t.Fatalf("duration=%v, want 1.5", res.duration)
	}
}

func TestTranscribeWAVFallbacksAndErrors(t *testing.T) {
	t.Run("empty text yields no sentences and the chunk duration", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"request_id":"r","text":"","duration_ms":0}`))
		}))
		defer srv.Close()
		res, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, "k", make([]byte, bytesPerSec), 5.0)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.sentences) != 0 || res.duration != 1.0 {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("http status errors map to failure kinds without the key", func(t *testing.T) {
		const key = "sk-secret-do-not-leak"
		for _, tc := range []struct {
			status   int
			body     string
			wantKind string
		}{
			{http.StatusUnauthorized, `{"error":{"message":"invalid api key"}}`, failForbidden},
			{http.StatusForbidden, `{"error":"forbidden"}`, failForbidden},
			{http.StatusNotFound, `{"detail":"not found"}`, failNotFound},
			{http.StatusTooManyRequests, `{"error":{"message":"rate limit"}}`, failBusy},
			{http.StatusInternalServerError, `internal error`, failFailed},
			{http.StatusServiceUnavailable, `overloaded`, failBusy},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			pcm := make([]byte, bytesPerSec/2)
			_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, key, pcm, 0)
			srv.Close()
			if err == nil || kindOf(err) != tc.wantKind {
				t.Errorf("status %d: err=%v (kind=%s), want %s", tc.status, err, kindOf(err), tc.wantKind)
			}
			if err != nil && strings.Contains(err.Error(), key) {
				t.Errorf("status %d: error leaked the key: %v", tc.status, err)
			}
		}
	})

	t.Run("audio over 120 seconds is refused before the network", func(t *testing.T) {
		tooLong := make([]byte, (maxASRSeconds+1)*bytesPerSec)
		_, err := transcribeWAV(t.Context(), &http.Client{}, "http://127.0.0.1:1", "k", tooLong, 0)
		if err == nil || kindOf(err) != failFailed {
			t.Fatalf("expected failure for long audio, got %v", err)
		}
	})
}

func TestTranscribeWAVRejectsHTTP200JSONErrors(t *testing.T) {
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
			name:     "detail error without text field",
			body:     `{"detail":"upstream error"}`,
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
			_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, "sk-test", pcm, 0)
			if err == nil || kindOf(err) != tc.wantKind {
				t.Fatalf("transcribeWAV got err=%v (kind=%s), want kind %s", err, kindOf(err), tc.wantKind)
			}
		})
	}

	t.Run("valid empty silence and null error field still succeed", func(t *testing.T) {
		for _, body := range []string{`{"request_id":"r","text":"","duration_ms":0}`, `{"text":"Hello","error":null}`, `{"text":"","error":false}`} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			}))
			pcm := make([]byte, bytesPerSec/2)
			_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, "sk-test", pcm, 0)
			srv.Close()
			if err != nil {
				t.Errorf("valid body %s failed unexpectedly: %v", body, err)
			}
		}
	})
}

func TestTranscribeWAVClassifiesHTTP200ErrorByBodyCode(t *testing.T) {
	cases := []struct {
		name          string
		body          string
		wantKind      string
		wantStatus    int
		wantTransient bool
	}{
		{
			name:          "gateway 429 code without rate limit substring",
			body:          `{"code":429,"message":"Too many requests"}`,
			wantKind:      failBusy,
			wantStatus:    http.StatusTooManyRequests,
			wantTransient: true,
		},
		{
			name:          "gateway 500 code classifies as transient 5xx",
			body:          `{"code":500,"message":"Internal server error"}`,
			wantKind:      failFailed,
			wantStatus:    http.StatusInternalServerError,
			wantTransient: true,
		},
		{
			name:          "nested error 503 code classifies as busy and transient",
			body:          `{"error":{"code":503,"message":"Backend unavailable"}}`,
			wantKind:      failBusy,
			wantStatus:    http.StatusServiceUnavailable,
			wantTransient: true,
		},
		{
			name:          "gateway 401 code without auth keywords classifies as forbidden",
			body:          `{"code":401,"message":"Bad credentials"}`,
			wantKind:      failForbidden,
			wantStatus:    http.StatusUnauthorized,
			wantTransient: false,
		},
		{
			name:          "gateway 404 code classifies as not found",
			body:          `{"code":404,"message":"Route missing"}`,
			wantKind:      failNotFound,
			wantStatus:    http.StatusNotFound,
			wantTransient: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			_, err := transcribeWAV(t.Context(), srv.Client(), srv.URL, "sk-test", make([]byte, bytesPerSec/2), 0)
			if err == nil {
				t.Fatalf("transcribeWAV succeeded, want error with status %d", tc.wantStatus)
			}
			if gotKind := kindOf(err); gotKind != tc.wantKind {
				t.Errorf("kindOf(err) = %q, want %q (err=%v)", gotKind, tc.wantKind, err)
			}
			if gotStatus := statusOf(err); gotStatus != tc.wantStatus {
				t.Errorf("statusOf(err) = %d, want %d (err=%v)", gotStatus, tc.wantStatus, err)
			}
			if gotTransient := isTransient(err); gotTransient != tc.wantTransient {
				t.Errorf("isTransient(err) = %v, want %v (err=%v)", gotTransient, tc.wantTransient, err)
			}
		})
	}

	t.Run("transcribeWithRetries retries HTTP 200 body code 429 and succeeds", func(t *testing.T) {
		origDelays := retryDelays
		retryDelays = []time.Duration{0, 0, 0}
		t.Cleanup(func() { retryDelays = origDelays })

		var attempts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			if attempts.Add(1) == 1 {
				_, _ = w.Write([]byte(`{"code":429,"message":"Too many requests"}`))
				return
			}
			_, _ = w.Write([]byte(`{"request_id":"req-2","text":"Recovered text","duration_ms":500}`))
		}))
		defer srv.Close()

		job := &transcriptionJob{
			pl:       &Plugin{client: srv.Client(), key: "sk-test"},
			ctx:      t.Context(),
			endpoint: srv.URL,
		}
		res, _, err := job.transcribeWithRetries(make([]byte, bytesPerSec/2), 0, false)
		if err != nil {
			t.Fatalf("transcribeWithRetries failed after HTTP 200 code 429: %v", err)
		}
		if attempts.Load() != 2 {
			t.Fatalf("attempts = %d, want 2", attempts.Load())
		}
		if len(res.sentences) != 1 || res.sentences[0].text != "Recovered text" {
			t.Fatalf("sentences = %+v, want [Recovered text]", res.sentences)
		}
	})
}
