package models

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretkey"
)

type visionTestHostStub struct{ Host }

// PhysicalDeviceLayer is absent from this lightweight test host.
func (visionTestHostStub) PhysicalDeviceLayer() DeviceLayer { return nil }

type visionTestHost struct {
	visionTestHostStub
	*platformtest.FakeBase
	modelExts []assistantwire.ModelExtension
	settings  SettingsView
}

func newVisionTestComponent(t *testing.T) (*Component, *visionTestHost) {
	t.Helper()
	h := &visionTestHost{
		FakeBase: platformtest.NewBase(t),
	}
	c := New(h)
	c.SetModelsSecret(secretkey.New(filepath.Join(t.TempDir(), "secret.key")))
	return c, h
}

func (h *visionTestHost) AppCall(_ context.Context, app, method string, _ any, out any) error {
	if app == assistantwire.AppPlugins && method == assistantwire.PluginsModels {
		raw, err := json.Marshal(map[string]any{"extensions": h.modelExts})
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (h *visionTestHost) Settings(context.Context) SettingsView       { return h.settings }
func (h *visionTestHost) SecretRefs() LauncherSecrets                 { return nil }
func (h *visionTestHost) DeviceLayer() DeviceLayer                    { return nil }
func (h *visionTestHost) PhysicalDeviceLayer() DeviceLayer            { return nil }
func (h *visionTestHost) MachinePending(context.Context, string) bool { return false }
func (h *visionTestHost) Standalone() bool                            { return true }
func (h *visionTestHost) RequestCtxLang(context.Context) i18n.Lang    { return i18n.En }
func (h *visionTestHost) StartEventWrite(fn func())                   { fn() }

func testVisionJPEGBytes() []byte {
	return []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0x01, 0x00, 0xFF, 0xD9}
}

func testVisionPNGBytes() []byte {
	return []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x00}
}

func testVisionWebPBytes() []byte {
	return []byte{'R', 'I', 'F', 'F', 0x10, 0x00, 0x00, 0x00, 'W', 'E', 'B', 'P', 'V', 'P', '8', ' '}
}

func testVisionGIFBytes() []byte {
	return []byte("GIF89a\x01\x00\x01\x00\x00\x00\x00;")
}

func rpcCodeOf(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func completeExtensionRaw(ctx context.Context, c *Component, ext, params string) (assistantwire.ModelCompleteResult, error) {
	return c.extensionComplete(ctx, assistantwire.ExtensionComplete{
		Extension: ext,
		Params:    json.RawMessage(params),
	})
}

func putTestLaunchers(t *testing.T, c *Component, list ...StoredLauncher) {
	t.Helper()
	if err := c.PutSetting(context.Background(), LaunchersManagedKey, list); err != nil {
		t.Fatalf("putTestLaunchers: %v", err)
	}
}

func TestExtensionCompleteMultimodalValidationBounds(t *testing.T) {
	c, h := newVisionTestComponent(t)
	h.modelExts = []assistantwire.ModelExtension{{ID: "kb-curator", Name: "KB Curator"}}
	ctx := context.Background()

	jpegB64 := base64.StdEncoding.EncodeToString(testVisionJPEGBytes())
	pngB64 := base64.StdEncoding.EncodeToString(testVisionPNGBytes())
	webpB64 := base64.StdEncoding.EncodeToString(testVisionWebPBytes())
	gifB64 := base64.StdEncoding.EncodeToString(testVisionGIFBytes())

	// Build an oversize >4MiB image payload.
	oversizeRaw := append(testVisionJPEGBytes(), make([]byte, modelCallImageBytesMost+1)...)
	oversizeB64 := base64.StdEncoding.EncodeToString(oversizeRaw)

	// Build 9 valid tiny images (> modelCallImagesMost = 8).
	nineParts := make([]assistantwire.ModelContentPart, 0, 10)
	nineParts = append(nineParts, assistantwire.ModelContentPart{Type: assistantwire.ModelContentPartText, Text: "many"})
	for range 9 {
		nineParts = append(nineParts, assistantwire.ModelContentPart{
			Type:        assistantwire.ModelContentPartImage,
			MimeType:    assistantwire.ModelImageMIMEJPEG,
			ImageBase64: jpegB64,
		})
	}
	nineJSON, _ := json.Marshal(assistantwire.ModelCompleteParams{
		Messages: []assistantwire.ModelMessage{{Role: ai.RoleUser, Parts: nineParts}},
	})

	// Build 17 text parts (> modelCallPartsMost = 16).
	seventeenParts := make([]assistantwire.ModelContentPart, 17)
	for i := range seventeenParts {
		seventeenParts[i] = assistantwire.ModelContentPart{Type: assistantwire.ModelContentPartText, Text: "x"}
	}
	seventeenJSON, _ := json.Marshal(assistantwire.ModelCompleteParams{
		Messages: []assistantwire.ModelMessage{{Role: ai.RoleUser, Parts: seventeenParts}},
	})

	// Build 3 x 3 MiB images = 9 MiB (> modelCallTotalImageBytesMost = 8 MiB).
	threeMiBRaw := append(testVisionJPEGBytes(), make([]byte, (3<<20)-len(testVisionJPEGBytes()))...)
	threeMiBB64 := base64.StdEncoding.EncodeToString(threeMiBRaw)
	totalOverJSON, _ := json.Marshal(assistantwire.ModelCompleteParams{
		Messages: []assistantwire.ModelMessage{{
			Role: ai.RoleUser,
			Parts: []assistantwire.ModelContentPart{
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: threeMiBB64},
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: threeMiBB64},
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: threeMiBB64},
			},
		}},
	})

	oversizeJSON, _ := json.Marshal(assistantwire.ModelCompleteParams{
		Messages: []assistantwire.ModelMessage{{
			Role: ai.RoleUser,
			Parts: []assistantwire.ModelContentPart{
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: oversizeB64},
			},
		}},
	})

	shortPNG := base64.StdEncoding.EncodeToString([]byte{0x89, 0x50, 0x4E})
	shortWebP := base64.StdEncoding.EncodeToString([]byte{'R', 'I', 'F', 'F', 0x00, 0x00, 0x00, 0x00, 'W', 'A', 'V', 'E'})
	svgB64 := base64.StdEncoding.EncodeToString([]byte("<svg xmlns='http://www.w3.org/2000/svg'/>"))

	badCases := map[string]string{
		"empty_content_and_no_parts": `{"messages":[{"role":"user"}]}`,
		"assistant_image_forbidden":  `{"messages":[{"role":"user","content":"hi"},{"role":"assistant","parts":[{"type":"image","mime_type":"image/jpeg","image_base64":"` + jpegB64 + `"}]},{"role":"user","content":"next"}]}`,
		"unsupported_mime":           `{"messages":[{"role":"user","parts":[{"type":"image","mime_type":"image/svg+xml","image_base64":"` + jpegB64 + `"}]}]}`,
		"svg_disguised_as_png":       `{"messages":[{"role":"user","parts":[{"type":"image","mime_type":"image/png","image_base64":"` + svgB64 + `"}]}]}`,
		"mismatched_magic_jpeg_png":  `{"messages":[{"role":"user","parts":[{"type":"image","mime_type":"image/jpeg","image_base64":"` + pngB64 + `"}]}]}`,
		"mismatched_magic_gif_webp":  `{"messages":[{"role":"user","parts":[{"type":"image","mime_type":"image/gif","image_base64":"` + webpB64 + `"}]}]}`,
		"mismatched_magic_webp_wav":  `{"messages":[{"role":"user","parts":[{"type":"image","mime_type":"image/webp","image_base64":"` + shortWebP + `"}]}]}`,
		"truncated_png_header":       `{"messages":[{"role":"user","parts":[{"type":"image","mime_type":"image/png","image_base64":"` + shortPNG + `"}]}]}`,
		"invalid_base64":             `{"messages":[{"role":"user","parts":[{"type":"image","mime_type":"image/jpeg","image_base64":"!!!not-b64!!!"}]}]}`,
		"empty_image_base64":         `{"messages":[{"role":"user","parts":[{"type":"image","mime_type":"image/jpeg","image_base64":""}]}]}`,
		"image_with_text_field":      `{"messages":[{"role":"user","parts":[{"type":"image","text":"bad","mime_type":"image/jpeg","image_base64":"` + jpegB64 + `"}]}]}`,
		"text_with_image_field":      `{"messages":[{"role":"user","parts":[{"type":"text","text":"hi","mime_type":"image/jpeg"}]}]}`,
		"empty_text_part":            `{"messages":[{"role":"user","parts":[{"type":"text","text":"   "}]}]}`,
		"unknown_part_type":          `{"messages":[{"role":"user","parts":[{"type":"audio","text":"hi"}]}]}`,
		"single_image_over_4mib":     string(oversizeJSON),
		"total_images_over_8":        string(nineJSON),
		"parts_over_16":              string(seventeenJSON),
		"total_image_bytes_over_8m":  string(totalOverJSON),
	}
	for name, body := range badCases {
		t.Run(name, func(t *testing.T) {
			if _, err := completeExtensionRaw(ctx, c, "kb-curator", body); rpcCodeOf(err) != bus.CodeInvalidParams {
				t.Fatalf("%s: got err=%v (code=%q), want invalid_params", name, err, rpcCodeOf(err))
			}
		})
	}

	// Positive CheckModelCall verification for all four allowed image formats + plain text backward compat.
	checked, err := CheckModelCall(assistantwire.ModelCompleteParams{
		Messages: []assistantwire.ModelMessage{
			{Role: ai.RoleUser, Content: "plain legacy turn"},
			{Role: ai.RoleAssistant, Parts: []assistantwire.ModelContentPart{{Type: assistantwire.ModelContentPartText, Text: "text-only parts"}}},
			{
				Role:    ai.RoleUser,
				Content: "leading text",
				Parts: []assistantwire.ModelContentPart{
					{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: jpegB64},
					{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEPNG, ImageBase64: pngB64},
					{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEWebP, ImageBase64: webpB64},
					{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEGIF, ImageBase64: gifB64},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("CheckModelCall valid multimodal: %v", err)
	}
	if !checked.hasImages || len(checked.messageParts) != 3 || checked.messageParts[0] != nil || checked.messageParts[1] != nil || len(checked.messageParts[2]) != 5 {
		t.Fatalf("unexpected checked call shape: hasImages=%v parts=%d", checked.hasImages, len(checked.messageParts))
	}
}

func TestExtensionCompleteMultimodalEndToEndAndImageInputMetadata(t *testing.T) {
	c, h := newVisionTestComponent(t)
	h.modelExts = []assistantwire.ModelExtension{{ID: "persona-phone", Name: "Persona Phone"}}
	ctx := context.Background()

	var mu sync.Mutex
	var gotRequests []map[string]any
	var gotPaths []string
	var gotModels []string

	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		gotPaths = append(gotPaths, r.URL.Path)
		gotRequests = append(gotRequests, body)
		model, _ := body["model"].(string)
		gotModels = append(gotModels, model)
		mu.Unlock()

		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"model\":\"" + model + "\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"{\\\"action\\\":\\\"tap_xy\\\",\\\"x\\\":500,\\\"y\\\":900}\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":140,\"completion_tokens\":15}}\n\ndata: [DONE]\n\n"))
		case strings.HasSuffix(r.URL.Path, "/responses"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"saw responses image\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"model\":\"" + model + "\",\"usage\":{\"input_tokens\":110,\"output_tokens\":12}}}\n\n"))
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model":       model,
				"stop_reason": "end_turn",
				"content":     []any{map[string]any{"type": "text", "text": "saw messages image"}},
				"usage":       map[string]any{"input_tokens": 130, "output_tokens": 11},
			})
		}
	}))
	defer gw.Close()

	keySealed, err := c.SealKey("test-provider-key")
	if err != nil {
		t.Fatal(err)
	}
	putTestLaunchers(t, c,
		StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Kind:    "api",
				API:     "chat",
				Name:    "vision-chat",
				BaseURL: gw.URL + "/v1",
				Model:   "text-only-m",
				Models: []proto.ProviderModel{
					{ID: "text-only-m", Name: "Text Only", ImageInput: BoolPtr(false)},
					{ID: "vision-m", Name: "Vision Model", ImageInput: BoolPtr(true)},
					{ID: "unknown-meta-m", Name: "Unknown Meta"},
				},
			},
			KeySealed: keySealed,
		},
		StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Kind:    "api",
				API:     "messages",
				Name:    "vision-msg",
				BaseURL: gw.URL + "/v1",
				Model:   "claude-vision",
				Models:  []proto.ProviderModel{{ID: "claude-vision", ImageInput: BoolPtr(true)}},
			},
			KeySealed: keySealed,
		},
		StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{
				Kind:    "api",
				API:     "responses",
				Name:    "vision-resp",
				BaseURL: gw.URL + "/v1",
				Model:   "gpt-vision",
				Models:  []proto.ProviderModel{{ID: "gpt-vision", ImageInput: BoolPtr(true)}},
			},
			KeySealed: keySealed,
		},
	)

	jpegB64 := base64.StdEncoding.EncodeToString(testVisionJPEGBytes())
	webpB64 := base64.StdEncoding.EncodeToString(testVisionWebPBytes())

	// 1. Bind extension.persona-phone to text-only-m (image_input: false) -> blocked locally with image_input_unsupported, 0 upstream requests!
	if err := c.SaveModelRecord(ctx, "extension.persona-phone", 0, assistantwire.ModelBinding{Provider: "launcher.vision-chat", Model: "text-only-m"}); err != nil {
		t.Fatalf("save text-only-m: %v", err)
	}
	imgParams, _ := json.Marshal(assistantwire.ModelCompleteParams{
		System: "ui planner",
		Messages: []assistantwire.ModelMessage{{
			Role: ai.RoleUser,
			Parts: []assistantwire.ModelContentPart{
				{Type: assistantwire.ModelContentPartText, Text: "find Dec 25"},
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: jpegB64},
			},
		}},
		JSONSchema: json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"type":"string"},"x":{"type":"integer"},"y":{"type":"integer"}}}`),
	})
	_, err = completeExtensionRaw(ctx, c, "persona-phone", string(imgParams))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeImageInputUnsupported {
		t.Fatalf("text-only model: err = %v, want code %s", err, assistantwire.CodeImageInputUnsupported)
	}
	var info assistantwire.ModelImageInputUnsupported
	if json.Unmarshal(re.Data, &info) != nil || info.Model != "text-only-m" || info.Reason != "model_metadata_image_input_false" {
		t.Fatalf("unsupported data = %s (%+v)", string(re.Data), info)
	}
	mu.Lock()
	if len(gotRequests) != 0 {
		t.Fatalf("text-only model must not hit upstream, got %d requests", len(gotRequests))
	}
	mu.Unlock()

	// 2. Plain-text request on text-only-m still succeeds normally (100% backward compatibility).
	if _, err := completeExtensionRaw(ctx, c, "persona-phone", `{"messages":[{"role":"user","content":"plain text step"}]}`); err != nil {
		t.Fatalf("plain text on text-only-m failed: %v", err)
	}
	mu.Lock()
	gotRequests = nil
	gotPaths = nil
	gotModels = nil
	mu.Unlock()

	// 3. Candidate chain [text-only-m, vision-m]: skips text-only-m without calling upstream and succeeds on vision-m!
	candParams, _ := json.Marshal(assistantwire.ModelCompleteParams{
		System: "ui planner",
		Models: []string{"text-only-m", "vision-m"},
		Messages: []assistantwire.ModelMessage{{
			Role:    ai.RoleUser,
			Content: "leading text",
			Parts: []assistantwire.ModelContentPart{
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: jpegB64},
			},
		}},
		JSONSchema: json.RawMessage(`{"type":"object","required":["action"],"properties":{"action":{"type":"string"},"x":{"type":"integer"},"y":{"type":"integer"}}}`),
	})
	res, err := completeExtensionRaw(ctx, c, "persona-phone", string(candParams))
	if err != nil {
		t.Fatalf("candidate vision fallback failed: %v", err)
	}
	if res.Candidate != "vision-m" || len(res.Attempts) != 1 || res.Attempts[0].Model != "text-only-m" || res.Attempts[0].Code != assistantwire.CodeImageInputUnsupported {
		t.Fatalf("unexpected candidate result: %+v", res)
	}
	if string(res.JSON) == "" {
		t.Fatalf("expected decoded json in result: %+v", res)
	}
	mu.Lock()
	if len(gotModels) != 1 || gotModels[0] != "vision-m" {
		t.Fatalf("upstream should only see vision-m, got %v", gotModels)
	}
	chatMsgs := gotRequests[0]["messages"].([]any)
	userContent := chatMsgs[len(chatMsgs)-1].(map[string]any)["content"].([]any)
	if len(userContent) != 2 || userContent[0].(map[string]any)["type"] != "text" || userContent[1].(map[string]any)["type"] != "image_url" {
		t.Fatalf("chat completions multimodal content = %#v", userContent)
	}
	mu.Unlock()

	// 4. Anthropic Messages + OpenAI Responses providers pass images through cleanly (including webp).
	for idx, tc := range []struct {
		provider string
		model    string
		wantText string
		wantPath string
	}{
		{"launcher.vision-msg", "claude-vision", "saw messages image", "/v1/messages"},
		{"launcher.vision-resp", "gpt-vision", "saw responses image", "/v1/responses"},
	} {
		if err := c.SaveModelRecord(ctx, "extension.persona-phone", int64(idx+1), assistantwire.ModelBinding{Provider: tc.provider, Model: tc.model}); err != nil {
			t.Fatalf("save %s: %v", tc.provider, err)
		}
		mu.Lock()
		gotPaths = nil
		mu.Unlock()
		webpParams, _ := json.Marshal(assistantwire.ModelCompleteParams{
			Messages: []assistantwire.ModelMessage{{
				Role: ai.RoleUser,
				Parts: []assistantwire.ModelContentPart{
					{Type: assistantwire.ModelContentPartText, Text: "look"},
					{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEWebP, ImageBase64: webpB64},
				},
			}},
		})
		out, err := completeExtensionRaw(ctx, c, "persona-phone", string(webpParams))
		if err != nil || out.Text != tc.wantText {
			t.Fatalf("%s: out=%+v err=%v", tc.provider, out, err)
		}
		mu.Lock()
		if len(gotPaths) != 1 || gotPaths[0] != tc.wantPath {
			t.Fatalf("%s: gotPaths=%v want %s", tc.provider, gotPaths, tc.wantPath)
		}
		mu.Unlock()
	}
}

func TestExtensionCompleteUpstreamRejectsImageMapsToStructuredCodeAndSkipsCircuitTrip(t *testing.T) {
	c, h := newVisionTestComponent(t)
	h.modelExts = []assistantwire.ModelExtension{{ID: "persona-phone", Name: "Persona Phone"}}
	ctx := context.Background()

	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"This model does not support image input"}}`))
	}))
	defer gw.Close()

	keySealed, err := c.SealKey("test-key")
	if err != nil {
		t.Fatal(err)
	}
	putTestLaunchers(t, c, StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Kind:    "api",
			API:     "chat",
			Name:    "unknown-gw",
			BaseURL: gw.URL + "/v1",
			Model:   "mystery-text",
			// ImageInput intentionally nil (unknown)
			Models: []proto.ProviderModel{{ID: "mystery-text"}},
		},
		KeySealed: keySealed,
	})
	if err := c.SaveModelRecord(ctx, "extension.persona-phone", 0, assistantwire.ModelBinding{Provider: "launcher.unknown-gw", Model: "mystery-text"}); err != nil {
		t.Fatal(err)
	}
	jpegB64 := base64.StdEncoding.EncodeToString(testVisionJPEGBytes())
	params, _ := json.Marshal(assistantwire.ModelCompleteParams{
		Messages: []assistantwire.ModelMessage{{
			Role: ai.RoleUser,
			Parts: []assistantwire.ModelContentPart{
				{Type: assistantwire.ModelContentPartText, Text: "see"},
				{Type: assistantwire.ModelContentPartImage, MimeType: assistantwire.ModelImageMIMEJPEG, ImageBase64: jpegB64},
			},
		}},
	})
	for range 12 {
		_, err = completeExtensionRaw(ctx, c, "persona-phone", string(params))
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != assistantwire.CodeImageInputUnsupported {
			t.Fatalf("expected image_input_unsupported when upstream rejects image, got %v", err)
		}
	}
	// Image-capability rejections must never trip the purpose circuit breaker for healthy text calls.
	key := PurposeHealthKey{Purpose: "extension.persona-phone", Provider: "launcher.unknown-gw", Model: "mystery-text"}
	if c.purposeHealth.IsTripped(key) {
		t.Fatal("image_input_unsupported erroneously tripped purpose circuit breaker")
	}
}

func TestModelRunDefenseInDepthRejectsImages(t *testing.T) {
	c, _ := newVisionTestComponent(t)
	jpegB64 := base64.StdEncoding.EncodeToString(testVisionJPEGBytes())

	// Direct checkModelImageSupport rejects RunLauncher cleanly before spawning any CLI.
	err := c.checkModelImageSupport(context.Background(), "launcher.agy", ai.Config{RunLauncher: "agy", ViaMachine: "m1", Model: "gemini-4-neon"}, true)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeImageInputUnsupported {
		t.Fatalf("RunLauncher check = %v, want %s", err, assistantwire.CodeImageInputUnsupported)
	}

	// Defense-in-depth inside modelRun itself never inlines base64 into prompt text.
	_, err = c.modelRun(context.Background(), ai.Config{RunLauncher: "agy", ViaMachine: "m1"}, ai.Request{
		Messages: []ai.Message{{Role: ai.RoleUser, Content: "look"}},
		MessageParts: [][]ai.ContentPart{{
			ai.TextPart("look"),
			ai.ImagePart(ai.ImageMIMEJPEG, jpegB64),
		}},
	})
	if !ai.IsImageInputUnsupported(err) {
		t.Fatalf("modelRun with image = %v, want ErrImageInputUnsupported", err)
	}
}

func TestDiscoveryRecognizesImageMIMEModalities(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[
				{"id":"deepseek-v4.1-flash","object":"model","type":"chat","name":"DeepSeek V4.1 Flash",
				 "modalities":{"input":["text","image/jpeg","image/png","image/gif","image/webp"],"output":["text"]},
				 "limit":{"context":1000000,"output":384000}},
				{"id":"glm-5.3-flash","object":"model","type":"chat",
				 "modalities":{"input":["text","image/jpeg","image/png","video/mp4"],"output":["text"]}},
				{"id":"example-wildcard","object":"model","type":"chat",
				 "modalities":{"input":["text","IMAGE/*"],"output":["text/plain"]}},
				{"id":"example-input-modalities","object":"model","input_modalities":["text","image/png"]},
				{"id":"example-arch-modalities","object":"model",
				 "architecture":{"input_modalities":["text","image/webp"],"output_modalities":["text/*"]}},
				{"id":"deepseek-v4-pro","object":"model","type":"chat",
				 "modalities":{"input":["text"],"output":["text"]}},
				{"id":"example-video-only","object":"model","type":"chat",
				 "modalities":{"input":["text","video/mp4","application/pdf"],"output":["text"]}},
				{"id":"example-empty-subtype","object":"model","type":"chat",
				 "modalities":{"input":["text","image/"],"output":["text"]}},
				{"id":"example-malformed-subtype","object":"model","type":"chat",
				 "modalities":{"input":["text","image/a/b"],"output":["text"]}}
			]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer gw.Close()

	c, _ := newVisionTestComponent(t)
	ctx := i18n.With(context.Background(), i18n.En)
	out := c.ProviderDiscover(ctx, ProbeInput{API: "chat", BaseURL: gw.URL + "/v1", APIKey: "sk-test"})
	if out["error"] != nil {
		t.Fatalf("unexpected discover error: %v", out["error"])
	}
	listed, _ := out["models"].([]proto.ProviderModel)
	want := map[string]bool{
		"deepseek-v4.1-flash":       true,
		"glm-5.3-flash":             true,
		"example-wildcard":          true,
		"example-input-modalities":  true,
		"example-arch-modalities":   true,
		"deepseek-v4-pro":           false,
		"example-video-only":        false,
		"example-empty-subtype":     false,
		"example-malformed-subtype": false,
	}
	if len(listed) != len(want) {
		t.Fatalf("got %d models, want %d: %+v", len(listed), len(want), listed)
	}
	for _, m := range listed {
		w, ok := want[m.ID]
		if !ok {
			t.Fatalf("unexpected model %s", m.ID)
		}
		if m.ImageInput == nil || *m.ImageInput != w {
			t.Errorf("%s: image_input = %v, want %v", m.ID, m.ImageInput, w)
		}
	}
}

func TestRefreshStoredImageInputMetadataRepairsStaleFalse(t *testing.T) {
	var hits atomic.Int32
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			hits.Add(1)
			_, _ = w.Write([]byte(`{"object":"list","data":[
				{"id":"deepseek-v4.1-flash","object":"model","type":"chat",
				 "modalities":{"input":["text","image/jpeg","image/png","image/gif","image/webp"],"output":["text"]},
				 "limit":{"context":1000000,"output":384000}},
				{"id":"deepseek-v4-pro","object":"model","type":"chat",
				 "modalities":{"input":["text"],"output":["text"]}},
				{"id":"kimi-k3.1-pro","object":"model","type":"chat",
				 "modalities":{"input":["text","image/jpeg","image/png"],"output":["text"]}}
			]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer gw.Close()

	c, _ := newVisionTestComponent(t)
	ctx := i18n.With(context.Background(), i18n.En)
	sealed, err := c.SealKey("sk-stored-key")
	if err != nil {
		t.Fatal(err)
	}
	putTestLaunchers(t, c,
		StoredLauncher{
			KeySealed: sealed,
			ManagedLauncher: proto.ManagedLauncher{
				Name:    "opencode",
				Kind:    "api",
				API:     "chat",
				BaseURL: gw.URL + "/v1",
				Model:   "deepseek-v4.1-flash",
				Models: []proto.ProviderModel{
					{ID: "deepseek-v4.1-flash", ContextWindow: 1048576, MaxOutputTokens: 384000, ImageInput: BoolPtr(false)},
					{ID: "deepseek-v4-pro", ContextWindow: 1048576, ImageInput: BoolPtr(false)},
				},
			},
		},
		StoredLauncher{
			KeySealed: sealed,
			ManagedLauncher: proto.ManagedLauncher{
				Name:    "already-ok",
				Kind:    "api",
				API:     "chat",
				BaseURL: "http://127.0.0.1:1/v1",
				Model:   "vision-m",
				Models: []proto.ProviderModel{
					{ID: "vision-m", ImageInput: BoolPtr(true)},
					{ID: "unknown-m"},
				},
			},
		},
	)

	// Before refresh, stale image_input=false blocks multimodal requests on deepseek-v4.1-flash.
	err = c.checkModelImageSupport(ctx, "launcher.opencode", ai.Config{Model: "deepseek-v4.1-flash"}, true)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != assistantwire.CodeImageInputUnsupported {
		t.Fatalf("before refresh: err = %v, want %s", err, assistantwire.CodeImageInputUnsupported)
	}

	// Draft overrides (explicit api_key or alternate base_url) must never mutate stored metadata.
	outDraft := c.ProviderDiscover(ctx, ProbeInput{Name: "opencode", APIKey: "sk-draft-override"})
	if outDraft["error"] != nil {
		t.Fatalf("draft discover error: %v", outDraft["error"])
	}
	if got := c.modelImageInputSupport(ctx, "launcher.opencode", "deepseek-v4.1-flash"); got == nil || *got {
		t.Fatalf("draft discover mutated stored image_input: got %v, want false", got)
	}

	// Startup refresh repairs stale image_input=false on deepseek-v4.1-flash while skipping already-ok.
	hits.Store(0)
	c.refreshStoredImageInputMetadata(ctx)
	if hits.Load() != 1 {
		t.Fatalf("gateway /v1/models hits = %d, want 1", hits.Load())
	}

	var oc *StoredLauncher
	for _, l := range c.StoredLaunchers(ctx) {
		if l.Name == "opencode" {
			copyL := l
			oc = &copyL
			break
		}
	}
	if oc == nil {
		t.Fatal("opencode launcher missing after refresh")
	}
	if oc.KeySealed != sealed {
		t.Fatal("refresh unexpectedly modified KeySealed")
	}
	if len(oc.Models) != 2 {
		t.Fatalf("refresh altered saved model count: got %d (%+v), want 2", len(oc.Models), oc.Models)
	}
	if oc.Models[0].ID != "deepseek-v4.1-flash" || oc.Models[0].ImageInput == nil || !*oc.Models[0].ImageInput {
		t.Fatalf("deepseek-v4.1-flash image_input = %v, want true", oc.Models[0].ImageInput)
	}
	if oc.Models[1].ID != "deepseek-v4-pro" || oc.Models[1].ImageInput == nil || *oc.Models[1].ImageInput {
		t.Fatalf("deepseek-v4-pro image_input = %v, want false (true text-only must stay false)", oc.Models[1].ImageInput)
	}

	// After refresh, checkModelImageSupport allows deepseek-v4.1-flash and still rejects deepseek-v4-pro.
	if err := c.checkModelImageSupport(ctx, "launcher.opencode", ai.Config{Model: "deepseek-v4.1-flash"}, true); err != nil {
		t.Fatalf("after refresh deepseek-v4.1-flash rejected: %v", err)
	}
	err = c.checkModelImageSupport(ctx, "launcher.opencode", ai.Config{Model: "deepseek-v4-pro"}, true)
	if !errors.As(err, &re) || re.Code != assistantwire.CodeImageInputUnsupported {
		t.Fatalf("after refresh deepseek-v4-pro err = %v, want %s", err, assistantwire.CodeImageInputUnsupported)
	}
}
