package openaispeech

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func TestSpeechInfoAndSpeak(t *testing.T) {
	var (
		gotAuth string
		gotReq  ttsRequestBody
	)
	pcmPayload := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/speech" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "audio/pcm")
		// Split across an odd-byte boundary to verify sample alignment.
		_, _ = w.Write(pcmPayload[:3])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		_, _ = w.Write(pcmPayload[3:])
	}))
	defer srv.Close()

	// Configured via stt_url alone: tts_url derives sibling /v1/audio/speech.
	pl := newPlugin(settingsForm{STTURL: srv.URL + "/v1", TTSModel: "kokoro", TTSVoice: "af_heart", TTSSampleRate: 24000}, "", "en", nil)
	h := pl.Handler()

	// GET /speech/openai/info -> ready, rate 24000.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/speech/openai/info", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("info status=%d body=%s", rec.Code, rec.Body.String())
	}
	var info wire.SpeechInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if info.Protocol != 1 || info.Rate != 24000 || info.Setup != "" {
		t.Fatalf("unexpected info: %+v", info)
	}

	// POST /speech/openai/speak (keyless, with speed).
	body := `{"text":"Hello from Persona","speed":1.25}`
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/openai/speak", bytes.NewBufferString(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("speak status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Content-Type") != "audio/pcm" || rec.Header().Get(headerAudioRate) != "24000" {
		t.Fatalf("unexpected headers: %+v", rec.Header())
	}
	if !bytes.Equal(rec.Body.Bytes(), pcmPayload) {
		t.Fatalf("pcm=%x, want %x", rec.Body.Bytes(), pcmPayload)
	}
	if gotAuth != "" {
		t.Fatalf("expected keyless request, got Authorization %q", gotAuth)
	}
	if gotReq.Model != "kokoro" || gotReq.Voice != "af_heart" || gotReq.Input != "Hello from Persona" || gotReq.ResponseFormat != "pcm" || gotReq.Speed == nil || *gotReq.Speed != 1.25 {
		t.Fatalf("unexpected upstream request: %+v", gotReq)
	}
}

func TestSpeakStripsWAVHeaderIfServerReturnsWAV(t *testing.T) {
	rawPCM := make([]byte, 64)
	for i := range rawPCM {
		rawPCM[i] = byte(i + 1)
	}
	wav := encodeWAV(rawPCM)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(wav)
	}))
	defer srv.Close()

	pl := newPlugin(settingsForm{TTSURL: srv.URL + "/v1/audio/speech"}, "secret-k", "en", nil)
	rec := httptest.NewRecorder()
	pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/openai/speak", bytes.NewBufferString(`{"text":"Hi"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get(headerAudioRate) != "16000" {
		t.Fatalf("rate header=%q, want 16000 from WAV header", rec.Header().Get(headerAudioRate))
	}
	if !bytes.Equal(rec.Body.Bytes(), rawPCM) {
		t.Fatalf("stripped pcm mismatch: len=%d, want %d", rec.Body.Len(), len(rawPCM))
	}
}

func TestSpeakStripsStreamedWAVHeaderLongerThan44Bytes(t *testing.T) {
	rawPCM := make([]byte, 64)
	for i := range rawPCM {
		rawPCM[i] = byte(i + 1)
	}
	// Build a WAV with 22050 Hz fmt chunk and a 35-byte (odd-length, padded to 36) LIST chunk
	// before "data", yielding an 88-byte header streamed in flushed chunks >= 44 bytes.
	const wavRate = 22050
	listPayload := bytes.Repeat([]byte("A"), 35)
	var wav bytes.Buffer
	wav.WriteString("RIFF")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(4+24+8+36+8+len(rawPCM)))
	wav.WriteString("WAVE")
	wav.WriteString("fmt ")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(16))
	_ = binary.Write(&wav, binary.LittleEndian, uint16(1))
	_ = binary.Write(&wav, binary.LittleEndian, uint16(1))
	_ = binary.Write(&wav, binary.LittleEndian, uint32(wavRate))
	_ = binary.Write(&wav, binary.LittleEndian, uint32(wavRate*2))
	_ = binary.Write(&wav, binary.LittleEndian, uint16(2))
	_ = binary.Write(&wav, binary.LittleEndian, uint16(16))
	wav.WriteString("LIST")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(len(listPayload)))
	wav.Write(listPayload)
	wav.WriteByte(0) // RIFF odd-size pad byte
	wav.WriteString("data")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(len(rawPCM)))
	wav.Write(rawPCM)
	data := wav.Bytes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		flusher, _ := w.(http.Flusher)
		// First chunk is 50 bytes (>= 44) and stops inside the LIST chunk before "data".
		_, _ = w.Write(data[:50])
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = w.Write(data[50:95])
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = w.Write(data[95:])
	}))
	defer srv.Close()

	pl := newPlugin(settingsForm{TTSURL: srv.URL + "/v1/audio/speech", TTSSampleRate: 24000}, "secret-k", "en", nil)
	rec := httptest.NewRecorder()
	pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/openai/speak", bytes.NewBufferString(`{"text":"Hi"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get(headerAudioRate) != "22050" {
		t.Fatalf("rate header=%q, want 22050 from WAV header", rec.Header().Get(headerAudioRate))
	}
	if !bytes.Equal(rec.Body.Bytes(), rawPCM) {
		t.Fatalf("stripped pcm mismatch: got len=%d prefix=%q, want len=%d", rec.Body.Len(), rec.Body.Bytes()[:min(16, rec.Body.Len())], len(rawPCM))
	}
}

func TestInspectWAVHeaderRejectsChunksCrossingCap(t *testing.T) {
	// Place a JUNK chunk so the next chunk header starts at maxWAVHeaderBytes-4,
	// crossing maxWAVHeaderBytes inside a buffer larger than maxWAVHeaderBytes.
	junkSize := maxWAVHeaderBytes - 12 - 8 - 4
	var wav bytes.Buffer
	wav.WriteString("RIFF")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(maxWAVHeaderBytes+128))
	wav.WriteString("WAVE")
	wav.WriteString("JUNK")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(junkSize))
	wav.Write(make([]byte, junkSize))
	wav.WriteString("LIST")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(16))
	wav.Write(make([]byte, 16))
	wav.WriteString("data")
	_ = binary.Write(&wav, binary.LittleEndian, uint32(32))
	wav.Write(make([]byte, 32))

	_, _, status := inspectWAVHeader(wav.Bytes())
	if status != wavHeaderNotWAV {
		t.Fatalf("status=%v, want wavHeaderNotWAV when chunk crosses maxWAVHeaderBytes", status)
	}
}

func TestSpeechSetupAndErrors(t *testing.T) {
	// Unconfigured URL -> info.setup == "url", speak -> 503 no_upstream.
	pl := newPlugin(settingsForm{}, "", "en", nil)
	rec := httptest.NewRecorder()
	pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/speech/openai/info", nil))
	var info wire.SpeechInfo
	_ = json.Unmarshal(rec.Body.Bytes(), &info)
	if info.Setup != setupURL {
		t.Fatalf("info.Setup=%q, want %q", info.Setup, setupURL)
	}
	rec = httptest.NewRecorder()
	pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/openai/speak", bytes.NewBufferString(`{"text":"Hi"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured speak status=%d, want 503", rec.Code)
	}

	// ReadAnswers off -> info.setup == "off", speak -> 503 off.
	off := false
	plOff := newPlugin(settingsForm{TTSURL: "http://127.0.0.1:8000/v1", ReadAnswers: &off}, "", "en", nil)
	rec = httptest.NewRecorder()
	plOff.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/speech/openai/info", nil))
	info = wire.SpeechInfo{}
	_ = json.Unmarshal(rec.Body.Bytes(), &info)
	if info.Setup != setupOff {
		t.Fatalf("off info.Setup=%q, want %q", info.Setup, setupOff)
	}
	rec = httptest.NewRecorder()
	plOff.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/openai/speak", bytes.NewBufferString(`{"text":"Hi"}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("off speak status=%d, want 503", rec.Code)
	}

	// Upstream 401 -> 502 upstream_forbidden; 429 -> 503 upstream_unavailable.
	for _, tc := range []struct {
		upStatus   int
		wantStatus int
		wantCode   string
	}{
		{http.StatusUnauthorized, http.StatusBadGateway, "upstream_forbidden"},
		{http.StatusTooManyRequests, http.StatusServiceUnavailable, "upstream_unavailable"},
		{http.StatusInternalServerError, http.StatusBadGateway, "upstream_failed"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.upStatus)
			_, _ = w.Write([]byte(`{"error":{"message":"upstream problem"}}`))
		}))
		p := newPlugin(settingsForm{TTSURL: srv.URL + "/v1"}, "bad-key", "en", nil)
		rec := httptest.NewRecorder()
		p.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/openai/speak", bytes.NewBufferString(`{"text":"Hello"}`)))
		srv.Close()
		var errBody map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &errBody)
		if rec.Code != tc.wantStatus || errBody["code"] != tc.wantCode {
			t.Errorf("upstream %d -> (%d, %q), want (%d, %q)", tc.upStatus, rec.Code, errBody["code"], tc.wantStatus, tc.wantCode)
		}
	}
}

func TestSpeakAndProbeRejectNonPCMTTSContentTypes(t *testing.T) {
	for _, tc := range []struct {
		name        string
		contentType string
		body        []byte
		wantStatus  int
		wantCode    string
	}{
		{
			name:        "http 200 json auth error",
			contentType: "application/json; charset=utf-8",
			body:        []byte(`{"error":{"message":"invalid api key"}}`),
			wantStatus:  http.StatusBadGateway,
			wantCode:    "upstream_forbidden",
		},
		{
			name:        "http 200 html proxy or spa page",
			contentType: "text/html; charset=utf-8",
			body:        []byte(`<!doctype html><html><body>Login required</body></html>`),
			wantStatus:  http.StatusBadGateway,
			wantCode:    "upstream_failed",
		},
		{
			name:        "http 200 compressed mp3 instead of pcm",
			contentType: "audio/mpeg",
			body:        []byte{0xff, 0xfb, 0x90, 0x64, 0x00, 0x00, 0x00, 0x00},
			wantStatus:  http.StatusBadGateway,
			wantCode:    "upstream_failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(tc.body)
			}))
			defer srv.Close()

			form := settingsForm{TTSURL: srv.URL + "/v1/audio/speech"}
			pl := newPlugin(form, "sk-test", "en", nil)

			rec := httptest.NewRecorder()
			pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/openai/speak", bytes.NewBufferString(`{"text":"Hello"}`)))
			var errBody map[string]string
			_ = json.Unmarshal(rec.Body.Bytes(), &errBody)
			if rec.Code != tc.wantStatus || errBody["code"] != tc.wantCode {
				t.Fatalf("speak got (%d, %q, ct=%q), want (%d, %q)", rec.Code, errBody["code"], rec.Header().Get("Content-Type"), tc.wantStatus, tc.wantCode)
			}
			_, ttsState := pl.board.get()
			if ttsState == nil || ttsState.OK {
				t.Fatalf("expected TTS board state to record failure, got %+v", ttsState)
			}

			checkPl := newPlugin(settingsForm{}, "", "en", nil)
			res := checkPl.checkSettings(t.Context(), form, "sk-test", srv.Client())
			if res.Ok {
				t.Fatalf("checkSettings falsely passed for content-type %q: %+v", tc.contentType, res)
			}
		})
	}

	t.Run("application/octet-stream raw pcm remains accepted", func(t *testing.T) {
		pcm := []byte{1, 2, 3, 4, 5, 6}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(pcm)
		}))
		defer srv.Close()

		pl := newPlugin(settingsForm{TTSURL: srv.URL + "/v1/audio/speech"}, "", "en", nil)
		rec := httptest.NewRecorder()
		pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/openai/speak", bytes.NewBufferString(`{"text":"Hello"}`)))
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pcm) {
			t.Fatalf("octet-stream speak got %d %x, want 200 %x", rec.Code, rec.Body.Bytes(), pcm)
		}
	})
}

func buildTestWAV(audioFormat, channels uint16, rate uint32, bitsPerSample uint16, payload []byte) []byte {
	blockAlign := channels * (bitsPerSample / 8)
	byteRate := rate * uint32(blockAlign)
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+len(payload)))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, audioFormat)
	_ = binary.Write(&buf, binary.LittleEndian, channels)
	_ = binary.Write(&buf, binary.LittleEndian, rate)
	_ = binary.Write(&buf, binary.LittleEndian, byteRate)
	_ = binary.Write(&buf, binary.LittleEndian, blockAlign)
	_ = binary.Write(&buf, binary.LittleEndian, bitsPerSample)
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(payload)))
	buf.Write(payload)
	return buf.Bytes()
}

func buildExtensibleTestWAV(channels uint16, rate uint32, bitsPerSample, validBits uint16, subFormat [16]byte, payload []byte) []byte {
	blockAlign := channels * (bitsPerSample / 8)
	byteRate := rate * uint32(blockAlign)
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4+8+40+8+len(payload)))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(40))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(wavFormatExtensible))
	_ = binary.Write(&buf, binary.LittleEndian, channels)
	_ = binary.Write(&buf, binary.LittleEndian, rate)
	_ = binary.Write(&buf, binary.LittleEndian, byteRate)
	_ = binary.Write(&buf, binary.LittleEndian, blockAlign)
	_ = binary.Write(&buf, binary.LittleEndian, bitsPerSample)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(22)) // cbSize
	_ = binary.Write(&buf, binary.LittleEndian, validBits)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4)) // dwChannelMask: front center
	buf.Write(subFormat[:])
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(payload)))
	buf.Write(payload)
	return buf.Bytes()
}

func TestInspectWAVHeaderValidatesFormatChannelsAndBitDepth(t *testing.T) {
	rawPCM := []byte{1, 2, 3, 4, 5, 6, 7, 8}

	t.Run("accepts WAVE_FORMAT_EXTENSIBLE mono PCM16", func(t *testing.T) {
		wav := buildExtensibleTestWAV(1, 24000, 16, 16, ksDataFormatSubtypePCM, rawPCM)
		off, rate, status := inspectWAVHeader(wav)
		if status != wavHeaderReady || rate != 24000 || !bytes.Equal(wav[off:], rawPCM) {
			t.Fatalf("got (%d, %d, %d), want ready at 24000 Hz", off, rate, status)
		}
		// Streaming partial extensible fmt chunk waits for more bytes.
		_, _, partial := inspectWAVHeader(wav[:40])
		if partial != wavHeaderNeedMore {
			t.Fatalf("partial extensible fmt status=%d, want wavHeaderNeedMore", partial)
		}
	})

	ieeeFloatGUID := [16]byte{0x03, 0x00, 0x00, 0x00, 0x00, 0x00, 0x10, 0x00, 0x80, 0x00, 0x00, 0xaa, 0x00, 0x38, 0x9b, 0x71}
	var dataBeforeFmt bytes.Buffer
	dataBeforeFmt.WriteString("RIFF")
	_ = binary.Write(&dataBeforeFmt, binary.LittleEndian, uint32(12+len(rawPCM)))
	dataBeforeFmt.WriteString("WAVE")
	dataBeforeFmt.WriteString("data")
	_ = binary.Write(&dataBeforeFmt, binary.LittleEndian, uint32(len(rawPCM)))
	dataBeforeFmt.Write(rawPCM)

	var shortFmt bytes.Buffer
	shortFmt.WriteString("RIFF")
	_ = binary.Write(&shortFmt, binary.LittleEndian, uint32(28))
	shortFmt.WriteString("WAVE")
	shortFmt.WriteString("fmt ")
	_ = binary.Write(&shortFmt, binary.LittleEndian, uint32(8))
	shortFmt.Write(make([]byte, 8))
	shortFmt.WriteString("data")
	_ = binary.Write(&shortFmt, binary.LittleEndian, uint32(4))
	shortFmt.Write(make([]byte, 4))

	for _, tc := range []struct {
		name string
		wav  []byte
	}{
		{"float32 wav", buildTestWAV(3, 1, 24000, 32, make([]byte, 16))},
		{"stereo pcm16 wav", buildTestWAV(1, 2, 24000, 16, make([]byte, 16))},
		{"mono pcm24 wav", buildTestWAV(1, 1, 24000, 24, make([]byte, 12))},
		{"mono pcm8 wav", buildTestWAV(1, 1, 16000, 8, make([]byte, 8))},
		{"alaw compressed wav", buildTestWAV(6, 1, 8000, 8, make([]byte, 8))},
		{"extensible float subtype", buildExtensibleTestWAV(1, 24000, 16, 16, ieeeFloatGUID, rawPCM)},
		{"extensible stereo pcm16", buildExtensibleTestWAV(2, 24000, 16, 16, ksDataFormatSubtypePCM, rawPCM)},
		{"extensible mismatched valid bits", buildExtensibleTestWAV(1, 24000, 16, 12, ksDataFormatSubtypePCM, rawPCM)},
		{"data before fmt", dataBeforeFmt.Bytes()},
		{"truncated fmt chunk", shortFmt.Bytes()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, status := inspectWAVHeader(tc.wav)
			if status != wavHeaderUnsupported {
				t.Fatalf("status=%d, want wavHeaderUnsupported", status)
			}
		})
	}
}

func TestSpeakAndProbeRejectUnsupportedOrMalformedWAV(t *testing.T) {
	rawPCM := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	floatWAV := buildTestWAV(3, 1, 24000, 32, make([]byte, 32))
	stereoWAV := buildTestWAV(1, 2, 24000, 16, make([]byte, 32))
	truncatedWAV := encodeWAV(rawPCM)[:24]

	for _, tc := range []struct {
		name        string
		contentType string
		body        []byte
	}{
		{"float32 audio/wav", "audio/wav", floatWAV},
		{"stereo audio/wav", "audio/wav", stereoWAV},
		{"float32 octet-stream", "application/octet-stream", floatWAV},
		{"non-wav body declared audio/wav", "audio/wav", []byte{1, 2, 3, 4, 5, 6, 7, 8}},
		{"non-wav body declared audio/x-wav", "audio/x-wav", []byte("not a wav header")},
		{"non-wav body declared audio/wave", "audio/wave", []byte("not a wav header")},
		{"non-wav body declared audio/vnd.wave", "audio/vnd.wave", []byte("not a wav header")},
		{"truncated header declared audio/wav", "audio/wav", truncatedWAV},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(tc.body)
			}))
			defer srv.Close()

			// Direct synthesize must fail with failFailed and never invoke onPCM.
			called := false
			err := synthesize(t.Context(), srv.Client(), srv.URL+"/v1/audio/speech", "sk-test", "tts-1", "alloy", "Hi", nil, 24000, func(_ int, _ []byte) error {
				called = true
				return nil
			})
			if err == nil || kindOf(err) != failFailed {
				t.Fatalf("synthesize err=%v, want failFailed", err)
			}
			if called {
				t.Fatalf("onPCM must not be called for unsupported or malformed WAV")
			}

			form := settingsForm{TTSURL: srv.URL + "/v1/audio/speech"}
			pl := newPlugin(form, "sk-test", "en", nil)
			rec := httptest.NewRecorder()
			pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/openai/speak", bytes.NewBufferString(`{"text":"Hi"}`)))
			var errBody map[string]string
			_ = json.Unmarshal(rec.Body.Bytes(), &errBody)
			if rec.Code != http.StatusBadGateway || errBody["code"] != "upstream_failed" {
				t.Fatalf("speak got (%d, %q), want (502, upstream_failed)", rec.Code, errBody["code"])
			}

			checkPl := newPlugin(settingsForm{}, "", "en", nil)
			res := checkPl.checkSettings(t.Context(), form, "sk-test", srv.Client())
			if res.Ok {
				t.Fatalf("checkSettings falsely passed for %s: %+v", tc.name, res)
			}
		})
	}

	t.Run("streamed truncated header declared audio/wav fails on EOF", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "audio/wav")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(truncatedWAV[:12])
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			_, _ = w.Write(truncatedWAV[12:])
		}))
		defer srv.Close()

		called := false
		err := synthesize(t.Context(), srv.Client(), srv.URL+"/v1/audio/speech", "", "tts-1", "alloy", "Hi", nil, 24000, func(_ int, _ []byte) error {
			called = true
			return nil
		})
		if err == nil || kindOf(err) != failFailed {
			t.Fatalf("synthesize err=%v, want failFailed", err)
		}
		if called {
			t.Fatalf("onPCM must not be called for streamed truncated WAV")
		}
	})

	t.Run("extensible mono pcm16 audio/wav streams cleanly", func(t *testing.T) {
		wav := buildExtensibleTestWAV(1, 22050, 16, 16, ksDataFormatSubtypePCM, rawPCM)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(wav)
		}))
		defer srv.Close()

		pl := newPlugin(settingsForm{TTSURL: srv.URL + "/v1/audio/speech"}, "", "en", nil)
		rec := httptest.NewRecorder()
		pl.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/speech/openai/speak", bytes.NewBufferString(`{"text":"Hi"}`)))
		if rec.Code != http.StatusOK || rec.Header().Get(headerAudioRate) != "22050" || !bytes.Equal(rec.Body.Bytes(), rawPCM) {
			t.Fatalf("extensible speak got (%d, rate=%q, body=%x), want (200, 22050, %x)", rec.Code, rec.Header().Get(headerAudioRate), rec.Body.Bytes(), rawPCM)
		}
	})
}
