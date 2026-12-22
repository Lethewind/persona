package meetingbot

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/larkmeetingwire"
	"github.com/nwverse/persona/server/internal/modules/lark/feishubot"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func samplePNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 12))
	img.Set(0, 0, color.RGBA{R: 12, G: 34, B: 56, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSessionPersistsSharedDocsChatMediaAndDeduplicates(t *testing.T) {
	pngBytes := samplePNG(t)
	var docReads atomic.Int32

	var mu sync.Mutex
	var pages []map[string]any
	cursor := 0
	var srvURL string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case r.URL.Path == "/open-apis/bot/v3/info":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]any{"open_id": "ou_bot"}})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting_id": "7000555"}})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
		case r.URL.Path == "/open-apis/vc/v1/meetings/7000555":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"id": "7000555", "topic": "Perf Review", "status": 2}}})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			var resp map[string]any
			if cursor < len(pages) {
				resp = pages[cursor]
				cursor++
			} else {
				resp = map[string]any{"code": 0, "data": map[string]any{"events": []any{}, "has_more": false}}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(resp)
		case r.URL.Path == "/open-apis/docx/v1/documents/doxcnPerf":
			docReads.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"document": map[string]any{"title": "Q3 Performance Report"}}})
		case r.URL.Path == "/open-apis/docx/v1/documents/doxcnPerf/raw_content":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"content": "Latency improved 35% after caching."}})
		case r.URL.Path == "/open-apis/docx/v1/documents/doxcnNoScope", r.URL.Path == "/open-apis/docx/v1/documents/doxcnNoScope/raw_content":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 99991672, "msg": "missing scope docx:document:readonly"})
		case r.URL.Path == "/open-apis/im/v1/messages/om_img_1/resources/img_v3_chart":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		case r.URL.Path == "/open-apis/im/v1/messages/om_img_denied/resources/img_v3_denied":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 99991672, "msg": "missing scope im:resource"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	srvURL = srv.URL

	mu.Lock()
	pages = []map[string]any{
		{
			"code": 0,
			"data": map[string]any{
				"page_token": "pt_1",
				"events": []any{
					map[string]any{
						"event_type": "transcript_received",
						"transcript_received_items": []any{
							map[string]any{
								"speaker":       map[string]any{"id": map[string]any{"open_id": "ou_alice"}, "user_name": "Alice"},
								"text":          "Let's review the Q3 performance report.",
								"start_time_ms": 5000,
								"end_time_ms":   8000,
								"sentence_id":   "s1",
							},
						},
					},
					map[string]any{
						"event_type": "magic_share_started",
						"magic_share_started_items": []any{
							map[string]any{
								"share_id":   "sh_1",
								"start_time": 10000,
								"sharer":     map[string]any{"id": map[string]any{"open_id": "ou_alice"}, "user_name": "Alice"},
								"share_doc": map[string]any{
									"title":      "Q3 Performance Report",
									"url":        srvURL + "/docx/doxcnPerf",
									"obj_type":   "docx",
									"file_token": "doxcnPerf",
								},
							},
							map[string]any{
								"share_id":   "sh_2",
								"start_time": 15000,
								"sharer":     map[string]any{"id": map[string]any{"open_id": "ou_bob"}, "user_name": "Bob"},
								"share_doc": map[string]any{
									"title":      "Restricted Budget",
									"url":        srvURL + "/docx/doxcnNoScope",
									"obj_type":   "docx",
									"file_token": "doxcnNoScope",
								},
							},
						},
					},
					map[string]any{
						"event_type": "chat_received",
						"chat_received_items": []any{
							map[string]any{
								"item_id":      "om_img_1",
								"message_type": "image",
								"content":      `{"image_key":"img_v3_chart"}`,
								"time_ms":      20000,
								"sender":       map[string]any{"open_id": "ou_carol", "user_name": "Carol"},
							},
							map[string]any{
								"item_id":      "om_img_denied",
								"message_type": "image",
								"content":      `{"image_key":"img_v3_denied"}`,
								"time_ms":      22000,
								"sender":       map[string]any{"open_id": "ou_carol", "user_name": "Carol"},
							},
							map[string]any{
								"item_id":      "om_link_1",
								"message_type": "text",
								"content":      "Dashboard: https://example.com/perf",
								"time_ms":      25000,
								"sender":       map[string]any{"open_id": "ou_alice", "user_name": "Alice"},
							},
							map[string]any{
								"item_id":      "om_file_1",
								"message_type": "file",
								"content":      `{"file_key":"file_v3_1","file_name":"trace.csv"}`,
								"time_ms":      28000,
								"sender":       map[string]any{"open_id": "ou_bob", "user_name": "Bob"},
							},
						},
					},
				},
			},
		},
		{
			"code": 0,
			"data": map[string]any{
				"page_token": "pt_2",
				"events": []any{
					// Duplicate magic_share_started + magic_share_ended for sh_1, plus meeting_ended.
					map[string]any{
						"event_type": "magic_share_started",
						"magic_share_started_items": []any{
							map[string]any{
								"share_id": "sh_1",
								"share_doc": map[string]any{
									"title": "Q3 Performance Report",
									"url":   srvURL + "/docx/doxcnPerf",
								},
							},
						},
					},
					map[string]any{
						"event_type": "magic_share_ended",
						"magic_share_ended_items": []any{
							map[string]any{
								"share_id": "sh_1",
								"end_time": 45000,
							},
						},
					},
					map[string]any{
						"event_type": "meeting_ended",
					},
				},
			},
		},
	}
	mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	capPort := newFakeCapturePort(false)
	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      feishubot.New("cli_test", "secret", srvURL),
		ownerOpenID: "ou_owner",
		ownerChatID: "oc_p2p",
		botOpenID:   "ou_bot",
		enabled:     true,
		cap:         capPort,
	}
	svc := NewService(host)
	svc.SetIntervals(10*time.Millisecond, 50*time.Millisecond)
	baseTime := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	svc.SetClock(func() time.Time { return baseTime })

	svc.Start(ctx)
	svc.OnInvite(ctx, larkmeetingwire.Invite{
		EventID:       "ev_1",
		MeetingNo:     "123456789",
		InviterOpenID: "ou_owner",
		BotOpenID:     "ou_bot",
	})
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("Wait error: %v", err)
	}

	recID := RecordingID("7000555")
	arts, err := capPort.Artifacts(ctx, recID)
	if err != nil {
		t.Fatalf("Artifacts error: %v", err)
	}
	if len(arts) != 6 {
		t.Fatalf("got %d artifacts (%+v), want 6 deduplicated artifacts", len(arts), arts)
	}
	byID := map[recordingwire.ArtifactID]recordingwire.Artifact{}
	for _, a := range arts {
		byID[a.ID] = a
	}
	// 1) Readable magic-share doc with EndedAt updated from magic_share_ended.
	aDoc := byID["share:sh_1"]
	if aDoc.Kind != recordingwire.ArtifactDoc || aDoc.Title != "Q3 Performance Report" ||
		!strings.Contains(aDoc.Content, "35%") || aDoc.EndedAt.IsZero() || aDoc.UnreadableReason != "" {
		t.Fatalf("readable doc = %+v", aDoc)
	}
	// 2) Unreadable magic-share doc degrades cleanly without failing the meeting.
	aRestricted := byID["share:sh_2"]
	if aRestricted.Kind != recordingwire.ArtifactDoc || aRestricted.Title != "Restricted Budget" ||
		aRestricted.Content != "" || !strings.Contains(aRestricted.UnreadableReason, "docx:document:readonly") {
		t.Fatalf("restricted doc = %+v", aRestricted)
	}
	// 3) Downloaded chat image saved with dimensions & PNG mime.
	aImg := byID["chat_img:om_img_1:img_v3_chart"]
	if aImg.Kind != recordingwire.ArtifactImage || !aImg.HasImage || aImg.Mime != recordingwire.PhotoPNG || aImg.Width != 16 || aImg.Height != 12 {
		t.Fatalf("downloaded image = %+v", aImg)
	}
	// 4) Denied chat image degrades cleanly with im:resource reason.
	aImgDenied := byID["chat_img:om_img_denied:img_v3_denied"]
	if aImgDenied.Kind != recordingwire.ArtifactImage || aImgDenied.HasImage || !strings.Contains(aImgDenied.UnreadableReason, "im:resource") {
		t.Fatalf("denied image = %+v", aImgDenied)
	}
	// 5) Chat external link kept with caption.
	var aLink recordingwire.Artifact
	for _, a := range arts {
		if a.Kind == recordingwire.ArtifactLink {
			aLink = a
		}
	}
	if aLink.Kind != recordingwire.ArtifactLink || aLink.URL != "https://example.com/perf" || !strings.Contains(aLink.Caption, "Dashboard") {
		t.Fatalf("link = %+v", aLink)
	}
	// 6) Chat file kept with filename & reason.
	aFile := byID["chat_file:om_file_1:file_v3_1"]
	if aFile.Kind != recordingwire.ArtifactFile || aFile.Title != "trace.csv" || aFile.UnreadableReason == "" {
		t.Fatalf("file = %+v", aFile)
	}
	if docReads.Load() != 1 {
		t.Fatalf("docReads = %d, want 1 (deduplicated across polls)", docReads.Load())
	}
}

func TestSessionRecoveryKeepsArtifactsWithoutRefetching(t *testing.T) {
	var docReads, eventsHits atomic.Int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case r.URL.Path == "/open-apis/bot/v3/info":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "bot": map[string]any{"open_id": "ou_bot"}})
		case r.URL.Path == "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting_id": "7000777"}})
		case r.URL.Path == "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{}})
		case r.URL.Path == "/open-apis/vc/v1/meetings/7000777":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"meeting": map[string]any{"id": "7000777", "topic": "Recovered Sync", "status": 2}}})
		case r.URL.Path == "/open-apis/vc/v1/bots/events":
			eventsHits.Add(1)
			// Replays the already-persisted share event after restart, then ends.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"events": []any{
						map[string]any{
							"event_type": "magic_share_started",
							"magic_share_started_items": []any{
								map[string]any{
									"share_id": "sh_existing",
									"share_doc": map[string]any{
										"title":      "Persisted Plan",
										"url":        srvURL + "/docx/doxcnSaved",
										"obj_type":   "docx",
										"file_token": "doxcnSaved",
									},
								},
							},
						},
						map[string]any{"event_type": "meeting_ended"},
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/open-apis/docx/v1/documents/"):
			docReads.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"content": "should not be re-fetched"}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	srvURL = srv.URL

	recID := RecordingID("7000777")
	capPort := newFakeCapturePort(false)
	capPort.actives[recID] = recordingwire.ActiveCapture{
		ID:            recordingwire.ID(recID),
		Revision:      2,
		StartedAt:     time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC),
		Title:         "Recovered Sync",
		Device:        recordingwire.DeviceLark,
		Transcription: recordingwire.TranscriptionDevice,
		Capture: recordingwire.MeetingCapture{
			Kind:      recordingwire.CaptureKindLark,
			MeetingID: "7000777",
			MeetingNo: "987654321",
			BotOpenID: "ou_bot",
			PageToken: "pt_before_restart",
		},
	}
	// Pre-populate persisted artifact from before restart.
	_, _, _ = capPort.UpsertArtifact(context.Background(), recID, recordingwire.ArtifactUpsert{
		ID:      "share:sh_existing",
		Kind:    recordingwire.ArtifactDoc,
		Source:  recordingwire.ArtifactSourceMagicShare,
		ShareID: "sh_existing",
		Title:   "Persisted Plan",
		URL:     srvURL + "/docx/doxcnSaved",
		Content: "Original plan body persisted before restart.",
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	host := &fakeHost{
		t:           t,
		runCtx:      ctx,
		client:      feishubot.New("cli_test", "secret", srvURL),
		ownerOpenID: "ou_owner",
		ownerChatID: "oc_p2p",
		botOpenID:   "ou_bot",
		enabled:     true,
		cap:         capPort,
	}
	svc := NewService(host)
	svc.SetClock(func() time.Time { return time.Date(2026, 11, 10, 14, 5, 0, 0, time.UTC) })
	svc.SetIntervals(10*time.Millisecond, 50*time.Millisecond)
	svc.Start(ctx)
	if err := svc.Wait(ctx); err != nil {
		t.Fatalf("Wait error: %v", err)
	}

	arts, err := capPort.Artifacts(ctx, recID)
	if err != nil {
		t.Fatalf("Artifacts error: %v", err)
	}
	if len(arts) != 1 || arts[0].Content != "Original plan body persisted before restart." {
		t.Fatalf("recovered artifacts = %+v, want 1 preserved artifact", arts)
	}
	if eventsHits.Load() == 0 {
		t.Fatalf("expected recovered session to poll events, got 0 hits")
	}
	if docReads.Load() != 0 {
		t.Fatalf("docReads = %d, want 0 (already persisted before restart)", docReads.Load())
	}
}

type hookCapturePort struct {
	*fakeCapturePort
	onUpsert func()
}

func (h *hookCapturePort) UpsertArtifact(ctx context.Context, id string, in recordingwire.ArtifactUpsert) (recordingwire.Artifact, bool, error) {
	if h.onUpsert != nil {
		h.onUpsert()
	}
	return h.fakeCapturePort.UpsertArtifact(ctx, id, in)
}

type gateAudioConn struct {
	ready   chan struct{}
	release <-chan struct{}
	sent    atomic.Bool
}

func (g *gateAudioConn) Read(ctx context.Context) (bool, []byte, error) {
	if g.sent.CompareAndSwap(false, true) {
		close(g.ready)
		select {
		case <-g.release:
			return true, []byte{0x01, 0x02}, nil
		case <-ctx.Done():
			return false, nil, ctx.Err()
		}
	}
	return false, nil, io.EOF
}

func (g *gateAudioConn) WriteText(context.Context, []byte) error   { return nil }
func (g *gateAudioConn) WriteBinary(context.Context, []byte) error { return nil }
func (g *gateAudioConn) Close() error                              { return nil }

func TestPersistMaterialsConcurrentAudioAnchor(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	baseTime := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	items := []pendingMaterial{
		{
			isChat: true,
			seenAt: baseTime.Add(10 * time.Second),
			chat: larkmeetingwire.ChatItem{
				MessageID: "om_race_1",
				FileKey:   "file_race_1",
				FileName:  "first.csv",
				TimeMs:    baseTime.Add(10 * time.Second).UnixMilli(),
			},
		},
		{
			isChat: true,
			seenAt: baseTime.Add(11 * time.Second),
			chat: larkmeetingwire.ChatItem{
				MessageID: "om_race_2",
				FileKey:   "file_race_2",
				FileName:  "second.csv",
				TimeMs:    baseTime.Add(11 * time.Second).UnixMilli(),
			},
		},
		{
			isChat: false,
			seenAt: baseTime.Add(12 * time.Second),
			share: larkmeetingwire.ShareItem{
				ShareID: "sh_race_3",
				Title:   "Shared Deck",
				TimeMs:  baseTime.Add(12 * time.Second).UnixMilli(),
			},
		},
	}

	for range 16 {
		firstPersisted := make(chan struct{})
		audioReady := make(chan struct{})
		var releaseOnce sync.Once

		rawCap := newFakeCapturePort(true)
		capPort := &hookCapturePort{
			fakeCapturePort: rawCap,
			onUpsert: func() {
				releaseOnce.Do(func() { close(firstPersisted) })
			},
		}

		host := &fakeHost{
			t:           t,
			runCtx:      ctx,
			ownerOpenID: "ou_owner",
			botOpenID:   "ou_bot",
			enabled:     true,
			cap:         capPort,
			dialAudio: func(context.Context, string) (meetingAudioConn, error) {
				return &gateAudioConn{ready: audioReady, release: firstPersisted}, nil
			},
		}
		svc := NewService(host)
		svc.SetClock(func() time.Time { return baseTime.Add(5 * time.Second) })

		sess := &session{
			svc:         svc,
			capture:     capPort,
			recordingID: "rec_clock_race",
			meetingID:   "7000111",
			startedAt:   baseTime,
			clock:       newCaptionClock(baseTime),
		}

		feed := newFakeCaptureFeed(recordingwire.CaptureCallbacks{})
		var anchored atomic.Bool
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = sess.runAudioAttempt(ctx, feed, sess.meetingID, sess.recordingID, &anchored)
		}()

		<-audioReady
		sess.persistMaterials(ctx, items)
		wg.Wait()

		if !anchored.Load() {
			t.Fatal("expected audio stream to anchor captionClock")
		}
		arts, err := rawCap.Artifacts(ctx, sess.recordingID)
		if err != nil {
			t.Fatalf("Artifacts error: %v", err)
		}
		if len(arts) != 3 {
			t.Fatalf("got %d persisted artifacts, want 3", len(arts))
		}
	}
}

func TestReadDocForRoomOwnerTokenFallbackGate(t *testing.T) {
	var userTokenCalls atomic.Int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/docx/v1/documents/doxcnOwnerOnly":
			if auth == "Bearer "+testUserToken {
				userTokenCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"document": map[string]any{"title": "Shared Q4 Roadmap"}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1770032, "msg": "no permission"})
		case "/open-apis/docx/v1/documents/doxcnOwnerOnly/raw_content":
			if auth == "Bearer "+testUserToken {
				userTokenCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"content": "Owner-visible roadmap body."}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1770032, "msg": "no permission"})
		case "/open-apis/docx/v1/documents/doxcnBotReadable":
			if auth == "Bearer "+testUserToken {
				userTokenCalls.Add(1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"document": map[string]any{"title": "Public Spec"}}})
		case "/open-apis/docx/v1/documents/doxcnBotReadable/raw_content":
			if auth == "Bearer "+testUserToken {
				userTokenCalls.Add(1)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"content": "Bot-readable spec body."}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	srvURL = srv.URL

	ctx := context.Background()
	grant := &fakeGrant{token: testUserToken}
	host := &ownerHost{
		fakeHost: &fakeHost{
			t:           t,
			runCtx:      ctx,
			client:      feishubot.New("cli_test", "secret", srvURL),
			ownerOpenID: "ou_owner",
			botOpenID:   "ou_bot",
			enabled:     true,
		},
		g: grant,
	}
	svc := NewService(host)

	// 1. Arbitrary URL (allowOwnerFallback=false) that the bot cannot read must NOT use the owner token.
	doc, handled, err := svc.readDocForRoom(ctx, recordingwire.CaptureDocRead{URL: srvURL + "/docx/doxcnOwnerOnly", Owner: "ou_owner"})
	if err != nil || !handled || doc.Content != "" || doc.UsedOwnerToken || doc.UnreadableReason == "" {
		t.Fatalf("arbitrary denied doc: doc=%+v handled=%v err=%v", doc, handled, err)
	}
	if got := userTokenCalls.Load(); got != 0 {
		t.Fatalf("arbitrary denied doc used owner token %d times, want 0", got)
	}

	// 2. Arbitrary URL (allowOwnerFallback=false) that the bot CAN read succeeds without the owner token.
	doc, handled, err = svc.readDocForRoom(ctx, recordingwire.CaptureDocRead{URL: srvURL + "/docx/doxcnBotReadable", Owner: "ou_owner"})
	if err != nil || !handled || doc.Title != "Public Spec" || !strings.Contains(doc.Content, "Bot-readable spec body.") || doc.UsedOwnerToken {
		t.Fatalf("bot-readable doc: doc=%+v handled=%v err=%v", doc, handled, err)
	}
	if got := userTokenCalls.Load(); got != 0 {
		t.Fatalf("bot-readable doc used owner token %d times, want 0", got)
	}

	// 3. Meeting-captured URL (allowOwnerFallback=true) falls back to the owner token and flags UsedOwnerToken.
	doc, handled, err = svc.readDocForRoom(ctx, recordingwire.CaptureDocRead{URL: srvURL + "/docx/doxcnOwnerOnly", Owner: "ou_owner", AllowOwnerFallback: true})
	if err != nil || !handled || doc.Title != "Shared Q4 Roadmap" || !strings.Contains(doc.Content, "Owner-visible roadmap body.") || !doc.UsedOwnerToken {
		t.Fatalf("captured doc with owner fallback: doc=%+v handled=%v err=%v", doc, handled, err)
	}
	if got := userTokenCalls.Load(); got == 0 {
		t.Fatal("expected owner token fallback to be invoked for captured doc")
	}

	// 4. Non-Feishu URL is not handled.
	userTokenCalls.Store(0)
	_, handled, err = svc.readDocForRoom(ctx, recordingwire.CaptureDocRead{URL: "https://example.com/external-page", Owner: "ou_owner", AllowOwnerFallback: true})
	if err != nil || handled || userTokenCalls.Load() != 0 {
		t.Fatalf("external url: handled=%v err=%v ownerCalls=%d", handled, err, userTokenCalls.Load())
	}
}

func TestPersistChatMaterialOwnerTokenFallbackRestrictedToOwnerSender(t *testing.T) {
	var userTokenCalls atomic.Int32
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		auth := r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/docx/v1/documents/doxcnGuestPosted", "/open-apis/docx/v1/documents/doxcnOwnerPosted", "/open-apis/docx/v1/documents/doxcnMagicShared":
			if auth == "Bearer "+testUserToken {
				userTokenCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"document": map[string]any{"title": "Owner Doc"}}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1770032, "msg": "no permission"})
		case "/open-apis/docx/v1/documents/doxcnGuestPosted/raw_content", "/open-apis/docx/v1/documents/doxcnOwnerPosted/raw_content", "/open-apis/docx/v1/documents/doxcnMagicShared/raw_content":
			if auth == "Bearer "+testUserToken {
				userTokenCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"content": "Owner-only confidential content."}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1770032, "msg": "no permission"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	srvURL = srv.URL

	ctx := context.Background()
	capPort := newFakeCapturePort(false)
	host := &ownerHost{
		fakeHost: &fakeHost{
			t:           t,
			runCtx:      ctx,
			client:      feishubot.New("cli_test", "secret", srvURL),
			ownerOpenID: "ou_owner",
			botOpenID:   "ou_bot",
			enabled:     true,
			cap:         capPort,
		},
		g: &fakeGrant{token: testUserToken},
	}
	svc := NewService(host)
	baseTime := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	sess := &session{
		svc:         svc,
		client:      host.client,
		capture:     capPort,
		recordingID: "rec_chat_owner_gate",
		meetingID:   "7000999",
		owner:       "ou_owner",
		startedAt:   baseTime,
		clock:       newCaptionClock(baseTime),
	}

	// 1. Non-owner participant posts a link to an owner-only doc: must NOT call owner token and must NOT store content.
	sess.persistChatMaterial(ctx, sess.recordingID, larkmeetingwire.ChatItem{
		Sender:       "External Guest",
		SenderOpenID: "ou_guest",
		MessageID:    "om_guest_1",
		Links:        []string{srvURL + "/docx/doxcnGuestPosted"},
		TimeMs:       baseTime.Add(10 * time.Second).UnixMilli(),
	}, baseTime.Add(10*time.Second))
	if got := userTokenCalls.Load(); got != 0 {
		t.Fatalf("non-owner chat link triggered %d owner-token calls, want 0", got)
	}
	arts, err := capPort.Artifacts(ctx, sess.recordingID)
	if err != nil || len(arts) != 1 {
		t.Fatalf("after non-owner chat link: arts=%+v err=%v", arts, err)
	}
	if arts[0].Content != "" || arts[0].UnreadableReason == "" || arts[0].OwnerShared {
		t.Fatalf("non-owner chat link artifact must keep content empty with UnreadableReason and OwnerShared=false: %+v", arts[0])
	}

	// 2. Owner posts a link to an owner-only doc: owner-token fallback succeeds and marks OwnerShared=true.
	sess.persistChatMaterial(ctx, sess.recordingID, larkmeetingwire.ChatItem{
		Sender:       "Owner",
		SenderOpenID: "ou_owner",
		MessageID:    "om_owner_1",
		Links:        []string{srvURL + "/docx/doxcnOwnerPosted"},
		TimeMs:       baseTime.Add(20 * time.Second).UnixMilli(),
	}, baseTime.Add(20*time.Second))
	if got := userTokenCalls.Load(); got == 0 {
		t.Fatal("owner-posted chat link should invoke owner-token fallback")
	}
	arts, err = capPort.Artifacts(ctx, sess.recordingID)
	if err != nil || len(arts) != 2 {
		t.Fatalf("after owner chat link: arts=%+v err=%v", arts, err)
	}
	if !strings.Contains(arts[1].Content, "Owner-only confidential content.") || !arts[1].OwnerShared {
		t.Fatalf("owner chat link artifact = %+v, want content and OwnerShared=true", arts[1])
	}

	// 3. Magic share by a non-owner participant keeps owner-token fallback (already shown on screen).
	userTokenCalls.Store(0)
	sess.persistShareMaterial(ctx, sess.recordingID, larkmeetingwire.ShareItem{
		Action:         larkmeetingwire.ShareStarted,
		ShareID:        "sh_guest_1",
		URL:            srvURL + "/docx/doxcnMagicShared",
		ObjType:        "docx",
		FileToken:      "doxcnMagicShared",
		SharedBy:       "External Guest",
		SharedByOpenID: "ou_guest",
		TimeMs:         baseTime.Add(30 * time.Second).UnixMilli(),
	}, baseTime.Add(30*time.Second))
	if got := userTokenCalls.Load(); got == 0 {
		t.Fatal("magic share should still invoke owner-token fallback")
	}
	arts, err = capPort.Artifacts(ctx, sess.recordingID)
	if err != nil || len(arts) != 3 || !strings.Contains(arts[2].Content, "Owner-only confidential content.") {
		t.Fatalf("magic share artifact = %+v err=%v", arts, err)
	}

	// 4. Guest named "Owner" with non-owner or empty open_id gets 0 owner-token calls.
	userTokenCalls.Store(0)
	sess.persistChatMaterial(ctx, sess.recordingID, larkmeetingwire.ChatItem{
		Sender:       "Owner",
		SenderOpenID: "ou_guest_spoof",
		MessageID:    "om_spoof_1",
		Links:        []string{srvURL + "/docx/doxcnGuestPosted?v=spoof1"},
		TimeMs:       baseTime.Add(35 * time.Second).UnixMilli(),
	}, baseTime.Add(35*time.Second))
	sess.persistChatMaterial(ctx, sess.recordingID, larkmeetingwire.ChatItem{
		Sender:       "Owner",
		SenderOpenID: "",
		MessageID:    "om_spoof_2",
		Links:        []string{srvURL + "/docx/doxcnGuestPosted?v=spoof2"},
		TimeMs:       baseTime.Add(36 * time.Second).UnixMilli(),
	}, baseTime.Add(36*time.Second))
	if got := userTokenCalls.Load(); got != 0 {
		t.Fatalf("spoofed display name / empty open_id triggered %d owner-token calls, want 0", got)
	}

	// 5. Owner re-posts the link that a guest originally posted (previously unreadable under bot identity):
	// must refetch with owner identity, populate content, clear UnreadableReason, and set OwnerShared=true.
	userTokenCalls.Store(0)
	sess.persistChatMaterial(ctx, sess.recordingID, larkmeetingwire.ChatItem{
		Sender:       "Owner",
		SenderOpenID: "ou_owner",
		MessageID:    "om_owner_repost",
		Links:        []string{srvURL + "/docx/doxcnGuestPosted"},
		TimeMs:       baseTime.Add(40 * time.Second).UnixMilli(),
	}, baseTime.Add(40*time.Second))
	if got := userTokenCalls.Load(); got == 0 {
		t.Fatal("owner re-post of guest-posted unreadable link did not refetch with owner token")
	}
	arts, err = capPort.Artifacts(ctx, sess.recordingID)
	if err != nil {
		t.Fatalf("Artifacts after owner re-post: %v", err)
	}
	var reposted *recordingwire.Artifact
	for i := range arts {
		if arts[i].URL == srvURL+"/docx/doxcnGuestPosted" {
			reposted = &arts[i]
			break
		}
	}
	if reposted == nil || !strings.Contains(reposted.Content, "Owner-only confidential content.") || reposted.UnreadableReason != "" || !reposted.OwnerShared {
		t.Fatalf("reposted artifact = %+v, want content populated, empty UnreadableReason, OwnerShared=true", reposted)
	}
	// A duplicate owner post of the now-readable link does not refetch again.
	callsBeforeDup := userTokenCalls.Load()
	sess.persistChatMaterial(ctx, sess.recordingID, larkmeetingwire.ChatItem{
		Sender:       "Owner",
		SenderOpenID: "ou_owner",
		MessageID:    "om_owner_repost_dup",
		Links:        []string{srvURL + "/docx/doxcnGuestPosted"},
		TimeMs:       baseTime.Add(45 * time.Second).UnixMilli(),
	}, baseTime.Add(45*time.Second))
	if got := userTokenCalls.Load(); got != callsBeforeDup {
		t.Fatalf("duplicate owner post refetched (%d -> %d)", callsBeforeDup, got)
	}
}

func TestLinkFallbackTitlePreservesUTF8Runes(t *testing.T) {
	// 22 runes (62 UTF-8 bytes): byte 48 falls inside a 3-byte UTF-8 sequence.
	shortPath := "a/" + strings.Repeat("\u4e2d", 20)
	gotShort := linkFallbackTitle("https://example.com/" + shortPath)
	if !utf8.ValidString(gotShort) {
		t.Fatalf("linkFallbackTitle produced invalid UTF-8: %q", gotShort)
	}
	if want := "example.com/" + shortPath; gotShort != want {
		t.Fatalf("short multi-byte path = %q, want %q", gotShort, want)
	}

	// Percent-encoded UTF-8 path longer than 48 runes must truncate on a rune boundary.
	longPath := "p/" + strings.Repeat("\u4e2d", 50)
	gotLong := linkFallbackTitle("https://example.com/" + url.PathEscape(longPath))
	if !utf8.ValidString(gotLong) {
		t.Fatalf("linkFallbackTitle produced invalid UTF-8 on percent-encoded path: %q", gotLong)
	}
	wantLong := "example.com/" + string([]rune(longPath)[:48]) + "…"
	if gotLong != wantLong {
		t.Fatalf("long multi-byte path = %q, want %q", gotLong, wantLong)
	}

	// Plain ASCII paths over 48 runes keep the existing 48-char truncation.
	gotASCII := linkFallbackTitle("https://example.com/" + strings.Repeat("x", 50))
	if want := "example.com/" + strings.Repeat("x", 48) + "…"; gotASCII != want {
		t.Fatalf("ascii path = %q, want %q", gotASCII, want)
	}
}
