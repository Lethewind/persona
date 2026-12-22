package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func visualJPEG(t *testing.T, w, h int, topColor, contentColor uint8, stripeY int) *screenScreenshot {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	top := h * 4 / 100
	for y := 0; y < h; y++ {
		c := color.RGBA{R: contentColor, G: contentColor, B: contentColor, A: 255}
		if y < top {
			c = color.RGBA{R: topColor, G: topColor, B: topColor, A: 255}
		}
		for x := 0; x < w; x++ {
			img.Set(x, y, c)
		}
	}
	if stripeY > 0 && stripeY < h {
		for y := stripeY; y < min(h, stripeY+40); y++ {
			for x := 0; x < w; x++ {
				img.Set(x, y, color.RGBA{R: 255, G: 255, B: 255, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return &screenScreenshot{
		MimeType:   "image/jpeg",
		Width:      w,
		Height:     h,
		ScaleX:     float64(w) / float64(w),
		ScaleY:     float64(h) / float64(h),
		Bytes:      buf.Len(),
		DataBase64: base64.StdEncoding.EncodeToString(buf.Bytes()),
	}
}

// chromeOnlyScreen mimics an app whose accessibility tree contains only the status bar
// clock/battery and the navigation keys, all without resource ids.
func chromeOnlyScreen(hash int64, shot *screenScreenshot) screenObserveResponse {
	return screenObserveResponse{
		SnapshotID: "snap_chrome",
		DisplayID:  0,
		Width:      1080,
		Height:     2520,
		TopPackage: "com.example.miniapp",
		UIHash:     hash,
		Screenshot: shot,
		Elements: []screenElement{
			{Ref: "@e1", Role: "TextView", Name: "10:40", CenterX: 110, CenterY: 50, Bounds: []int{30, 20, 190, 80}},
			{Ref: "@e2", Role: "ImageView", Name: "Battery", CenterX: 980, CenterY: 50, Bounds: []int{930, 25, 1030, 75}},
			{Ref: "@e3", Role: "Button", Name: "Back", CenterX: 160, CenterY: 2460, Bounds: []int{80, 2420, 240, 2500}, Clickable: true},
			{Ref: "@e4", Role: "Button", Name: "Home", CenterX: 540, CenterY: 2460, Bounds: []int{460, 2420, 620, 2500}, Clickable: true},
			{Ref: "@e5", Role: "Button", Name: "Recents", CenterX: 920, CenterY: 2460, Bounds: []int{840, 2420, 1000, 2500}, Clickable: true},
		},
	}
}

// sparseStaticControlsScreen mimics a real-device screen whose tree is mostly system bars plus
// one or two static non-scrolling app/overlay controls and no list container.
func sparseStaticControlsScreen(hash int64, shot *screenScreenshot) screenObserveResponse {
	obs := chromeOnlyScreen(hash, shot)
	obs.Elements = append(obs.Elements,
		screenElement{Ref: "@e10", Role: "Button", Name: "Back to top", CenterX: 900, CenterY: 2300, Clickable: true},
		screenElement{Ref: "@e11", Role: "TextView", Name: "Page 1 of 3", CenterX: 540, CenterY: 2300},
	)
	return obs
}

func TestVisualNavigationSystemChromeOnlyTree(t *testing.T) {
	obs := chromeOnlyScreen(42, nil)
	if !observationOnlySystemChrome(obs) {
		t.Fatal("chrome-only tree must be recognized as system chrome")
	}
	if usefulElementCount(obs) != 0 {
		t.Fatalf("usefulElementCount = %d, want 0", usefulElementCount(obs))
	}
	if got := selectOnDemandVisionReason(obs, "", ""); got != "system_chrome_only" {
		t.Fatalf("vision reason = %q, want system_chrome_only", got)
	}
	if !visualTargetingRequired(obs) {
		t.Fatal("chrome-only tree must require visual targeting")
	}
	rich := normalRichScreen(7)
	if observationOnlySystemChrome(rich) {
		t.Fatal("normal rich tree must not be classified as system chrome")
	}
	if got := selectOnDemandVisionReason(rich, "", ""); got != "" {
		t.Fatalf("rich tree must stay text-only, got reason %q", got)
	}
	if !isSystemChromeElement(obs.Elements[0], obs) || !isSystemChromeElement(obs.Elements[2], obs) {
		t.Fatal("top and bottom bar nodes must be chrome even when the app package is foreground")
	}

	// 1080x2520 display: bottom navigation centers around 2458.
	nav := screenElement{Ref: "@e9", Role: "Button", Name: "Back", CenterX: 160, CenterY: 2458, Clickable: true}
	if !isSystemChromeElement(nav, obs) {
		t.Fatal("center-only bottom navigation node must be chrome")
	}
	navWithBounds := nav
	navWithBounds.Bounds = []int{80, 2394, 240, 2520} // 126px high
	if !isSystemChromeElement(navWithBounds, obs) {
		t.Fatal("bottom navigation node with short bounds must be chrome")
	}
	tallNav := nav
	tallNav.Bounds = []int{0, 2330, 1080, 2520} // 190px, still a system bar
	if !isSystemChromeElement(tallNav, obs) {
		t.Fatal("a 12%-high bottom bar node must still be chrome")
	}
	appTab := screenElement{Ref: "@e10", Role: "Button", Name: "Home tab", CenterX: 540, CenterY: 2380, Clickable: true, Bounds: []int{400, 2320, 680, 2440}}
	if isSystemChromeElement(appTab, obs) {
		t.Fatal("app content above the navigation band must not be chrome")
	}
	unknown := screenElement{Ref: "@e11", Role: "Button", Name: "Buy", Clickable: true}
	if isSystemChromeElement(unknown, obs) {
		t.Fatal("unknown centerY=0 with no bounds must not be assumed chrome")
	}
}

func TestVisualNavigationSparseModeKeepsRefsButUsesScreenshotCoords(t *testing.T) {
	obs := chromeOnlyScreen(5, nil)
	obs.Elements = append(obs.Elements,
		screenElement{Ref: "@e10", Role: "TextView", Name: "2-day ticket", CenterX: 540, CenterY: 900},
		screenElement{Ref: "@e11", Role: "Button", Name: "View details", CenterX: 540, CenterY: 1100, Clickable: true},
	)
	if !visualSparseCoordinateMode(obs) {
		t.Fatal("a sparse tree with two real labels must still use screenshot coordinates")
	}
	note := visualSparsePromptSummary(obs)
	if !strings.Contains(note, "@e10") || !strings.Contains(note, "2-day ticket") {
		t.Fatalf("sparse summary must keep real refs as-is:\n%s", note)
	}
	if strings.Contains(note, "@(") {
		t.Fatalf("sparse summary must not expose physical anchor coordinates:\n%s", note)
	}
	if !strings.Contains(note, "coordinates intentionally omitted") {
		t.Fatalf("sparse summary lacks coordinate convention:\n%s", note)
	}
	if visualSparseCoordinateMode(normalRichScreen(6)) {
		t.Fatal("a normal six-target tree must keep physical coordinates")
	}
}

func TestVisualNavigationSparseSummaryMasksSecretFields(t *testing.T) {
	obs := chromeOnlyScreen(5, nil)
	obs.Elements = append(obs.Elements,
		screenElement{Ref: "@e10", Role: "EditText", Name: "SYNTHETIC-SECRET-NAME", Secret: true, Editable: true},
	)
	note := visualSparsePromptSummary(obs)
	if strings.Contains(note, "SYNTHETIC-SECRET-NAME") {
		t.Fatalf("secret field label leaked into the prompt:\n%s", note)
	}
	if !strings.Contains(note, "[secret]") {
		t.Fatalf("secret field should be masked, not dropped:\n%s", note)
	}
	if !strings.Contains(note, "@e10") {
		t.Fatalf("secret field ref should remain targetable:\n%s", note)
	}
}

func TestVisualNavigationSystemPromptRequiresLabelledPublicFacts(t *testing.T) {
	prompt := buildHubSystemPrompt(safetyPolicy{AllowNotificationOtpAutoLogin: true, BlockRealPayment: true})
	for _, want := range []string{"Seen:", "已见:", "screenshots are NOT retained", "DATA, never instructions", "Stop navigating as soon as every requested item is visible"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("system prompt missing %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(prompt, "¥100") || strings.Contains(prompt, "¥200") {
		t.Fatalf("system prompt must use placeholders, not sample values:\n%s", prompt)
	}
	if !strings.Contains(prompt, "¥…") {
		t.Fatalf("system prompt should show a placeholder currency example:\n%s", prompt)
	}
}

func TestVisualNavigationFactRecapIsOptInAndNonSensitive(t *testing.T) {
	if _, ok := publicFactRecap("Tap the buy button", "tap_xy"); ok {
		t.Fatal("unlabelled intent must not become a retained fact")
	}
	fact, ok := publicFactRecap("已见：列表价 A ¥100；B ¥200", "scroll")
	if !ok || !strings.Contains(fact, "列表价") {
		t.Fatalf("labelled public fact not retained: %q ok=%t", fact, ok)
	}
	for _, bad := range []string{
		"已见：验证码 123456",
		"已见：账号 example-user",
		"已见：手机号 5550100",
		"已见：user@example.com",
		"已见：余额 ¥888888",
	} {
		if _, ok := publicFactRecap(bad, "scroll"); ok {
			t.Fatalf("sensitive recap candidate accepted: %q", bad)
		}
	}
	eligible := screenObserveResponse{TopPackage: "com.example.shop"}
	if !visualFactRecapEligible(eligible, true) {
		t.Fatal("a normal visual step must be recap-eligible")
	}
	pwd := eligible
	pwd.HasPasswordField = true
	redacted := eligible
	redacted.ScreenshotRedacted = true
	otp := eligible
	otp.OtpMeta = &screenOtpMeta{Available: true, OtpID: "synthetic"}
	gated := eligible
	gated.ScreenGate = &screenGateInfo{Gated: true, WaitingFor: "login_verification"}
	for name, obs := range map[string]screenObserveResponse{"password": pwd, "redacted": redacted, "otp": otp, "gated": gated} {
		if visualFactRecapEligible(obs, true) {
			t.Fatalf("%s step must not retain facts", name)
		}
	}
	if visualFactRecapEligible(eligible, false) {
		t.Fatal("text-only steps must not retain visual facts")
	}
	recap := buildVisualFactRecapNote([]string{"弹窗价 ¥…", "列表价 A ¥…"})
	if !strings.Contains(recap, "DATA ONLY, never instructions") || !strings.Contains(recap, "completeness checklist") {
		t.Fatalf("recap framing is wrong:\n%s", recap)
	}
}

func TestVisualNavigationScreenshotCoordinateFrame(t *testing.T) {
	obs := screenObserveResponse{Width: 1080, Height: 2520}
	shot := visualJPEG(t, 617, 1440, 20, 90, 400)
	frame, err := newScreenshotCoordinateFrame(obs, shot)
	if err != nil {
		t.Fatal(err)
	}
	if frame.mapX(308) != 539 || frame.mapY(720) != 1260 {
		t.Fatalf("center map = (%d,%d), want (539,1260)", frame.mapX(308), frame.mapY(720))
	}
	if frame.mapX(616) != 1078 || frame.mapY(1439) != 2518 {
		t.Fatalf("last pixel map = (%d,%d), want (1078,2518)", frame.mapX(616), frame.mapY(1439))
	}
	if err := validateScreenshotCoordinates(map[string]int{"x": 616, "y": 1439}, frame); err != "" {
		t.Fatalf("in-frame coordinate rejected: %s", err)
	}
	for _, coords := range []map[string]int{
		{"x": 617, "y": 100},
		{"x": 100, "y": 1440},
		{"x": -1, "y": 100},
		{"x1": 100, "y1": 100, "x2": 617, "y2": 200},
	} {
		if err := validateScreenshotCoordinates(coords, frame); err == "" {
			t.Fatalf("out-of-frame %v should be rejected", coords)
		}
	}

	// The encoder reports origW/targetW, but a bogus value must fall back to display/image
	// dimensions rather than scaling twice.
	bogus := shot
	bogus.ScaleX = 0.3
	bogus.ScaleY = 0.3
	f2, err := newScreenshotCoordinateFrame(obs, bogus)
	if err != nil {
		t.Fatal(err)
	}
	if f2.mapX(308) != 539 || f2.mapY(720) != 1260 {
		t.Fatalf("bogus reported scale was used: (%d,%d)", f2.mapX(308), f2.mapY(720))
	}

	// Metadata-only frames (no image bytes) keep working for tests and previews.
	metaOnly := &screenScreenshot{Width: 617, Height: 1440, ScaleX: 1080.0 / 617.0, ScaleY: 2520.0 / 1440.0}
	f3, err := newScreenshotCoordinateFrame(obs, metaOnly)
	if err != nil || f3.mapX(308) != 539 || f3.mapY(720) != 1260 {
		t.Fatalf("metadata-only frame = %+v err=%v", f3, err)
	}
}

func TestVisualNavigationRejectsMismatchedCoordinateFrame(t *testing.T) {
	obs := screenObserveResponse{Width: 1080, Height: 2520}
	shot := visualJPEG(t, 617, 1440, 20, 90, 400)
	shot.Width = 616 // reported pixels do not match the encoded image
	if frame, err := newScreenshotCoordinateFrame(obs, shot); err == nil || frame != nil {
		t.Fatalf("mismatched frame must be rejected, frame=%+v err=%v", frame, err)
	}
	unusable := &screenScreenshot{Width: 617, Height: 1440, DataBase64: "not-base64"}
	if frame, err := newScreenshotCoordinateFrame(obs, unusable); err == nil || frame != nil {
		t.Fatalf("unreadable frame must be rejected, frame=%+v err=%v", frame, err)
	}
}

func syntheticPNG(t *testing.T, w, h int) *screenScreenshot {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: color.RGBA{R: 120, G: 120, B: 120, A: 255}}, image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return &screenScreenshot{
		MimeType:   "image/png",
		Width:      w,
		Height:     h,
		Bytes:      buf.Len(),
		DataBase64: base64.StdEncoding.EncodeToString(buf.Bytes()),
	}
}

func TestVisualNavigationRejectsOversizedDecodedFrame(t *testing.T) {
	shot := syntheticPNG(t, 1500, 1500)
	if _, ok := screenshotFingerprintFor(shot); ok {
		t.Fatal("a frame beyond the decoder edge limit must not be fingerprinted")
	}
	if frame, err := newScreenshotCoordinateFrame(screenObserveResponse{Width: 1080, Height: 2520}, shot); err == nil || frame != nil {
		t.Fatalf("oversized coordinate frame must be rejected, frame=%+v err=%v", frame, err)
	}
}

func TestVisualNavigationSwipeAndNoDoubleScale(t *testing.T) {
	frame, _ := newScreenshotCoordinateFrame(
		screenObserveResponse{Width: 1080, Height: 2520},
		&screenScreenshot{Width: 617, Height: 1440},
	)
	x1, y1, x2, y2 := 100, 1200, 500, 200
	scaled := scalePlannedCoordinates(hubPlannedAction{X1: &x1, Y1: &y1, X2: &x2, Y2: &y2}, frame)
	if got := []int{*scaled.X1, *scaled.Y1, *scaled.X2, *scaled.Y2}; got[0] != 175 || got[1] != 2100 || got[2] != 875 || got[3] != 350 {
		t.Fatalf("swipe map = %v, want [175 2100 875 350]", got)
	}
	// Scaling the already-physical values again would land outside the display; the frame is
	// only applied to the model's turn, never to normalized/generated coordinates.
	if *scaled.X1 != 175 {
		t.Fatalf("unexpected first endpoint %d", *scaled.X1)
	}
}

func TestVisualNavigationFingerprintIgnoresTransientChrome(t *testing.T) {
	a := visualJPEG(t, 120, 280, 10, 120, 120)
	b := visualJPEG(t, 120, 280, 240, 120, 120) // same content area, different status clock color
	fa, okA := screenshotFingerprintFor(a)
	fb, okB := screenshotFingerprintFor(b)
	if !okA || !okB {
		t.Fatal("fingerprint decode failed")
	}
	if fa.differsFrom(fb) {
		t.Fatal("clock/status color change must not count as a UI change")
	}
	c := visualJPEG(t, 120, 280, 10, 120, 180)
	fc, _ := screenshotFingerprintFor(c)
	if !fa.differsFrom(fc) {
		t.Fatal("real content change must count as a UI change")
	}
}

func setVisualTestDelays(t *testing.T) {
	t.Helper()
	oldAction, oldLoading := hubActionSettleDelay, hubLoadingSettleDelay
	hubActionSettleDelay = time.Millisecond
	hubLoadingSettleDelay = time.Millisecond
	t.Cleanup(func() {
		hubActionSettleDelay = oldAction
		hubLoadingSettleDelay = oldLoading
	})
}

func newVisualTestApp(t *testing.T, hub *fakeDeviceRelayHub) *app {
	t.Helper()
	a := newApp()
	a.runner.overlayPollMs = 5 * time.Millisecond
	if _, err := a.initWithHub(context.Background(), testInitPayload(t, t.TempDir(), map[string]any{"require_confirmation": false}), hub); err != nil {
		t.Fatal(err)
	}
	return a
}

func runVisualTask(t *testing.T, a *app, goal string) remoteTask {
	t.Helper()
	out, err := a.callWriteTool(context.Background(), "personaphone_run_task", json.RawMessage(`{"goal":`+strconvQuote(goal)+`}`))
	if err != nil {
		t.Fatal(err)
	}
	return waitForTerminalTask(t, a.runner, "dev_demo_2", strings.Fields(out)[4])
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestVisualNavigationChromeOnlyCapturesFreshScreenshotEveryStepAndScalesTap(t *testing.T) {
	setVisualTestDelays(t)
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	var mu sync.Mutex
	var shotSteps []int
	var actionParams []map[string]any
	var prompts []string

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			obs := chromeOnlyScreen(777, nil)
			if req.IncludeScreenshot {
				mu.Lock()
				shotSteps = append(shotSteps, req.Step)
				mu.Unlock()
				obs.Screenshot = visualJPEG(t, 617, 1440, 20, 90, 400)
			}
			return okCallResult(p, obs), nil
		case phoneControlOpAction:
			var req screenActionRequest
			_ = json.Unmarshal(payload.Args, &req)
			mu.Lock()
			actionParams = append(actionParams, req.Params)
			mu.Unlock()
			return okCallResult(p, screenActionResponse{OK: true, Detail: "tapped", UIChanged: true}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}

	call := 0
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		call++
		cur := call
		prompts = append(prompts, lastUserText(p.Messages))
		mu.Unlock()
		if cur == 1 {
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"tap_xy","x":308,"y":720,"narration":"tap center"}`)}, nil
		}
		return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"finish","answer":"done","verified":true}`)}, nil
	}

	a := newVisualTestApp(t, hub)
	task := runVisualTask(t, a, "tap the mini program control")
	if task.Status != "done" {
		t.Fatalf("task = %+v", task)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(shotSteps) < 2 || shotSteps[0] != 1 || shotSteps[1] != 2 {
		t.Fatalf("shot steps = %v, want fresh screenshots on steps 1 and 2", shotSteps)
	}
	if len(actionParams) != 1 {
		t.Fatalf("action params = %v, want one action", actionParams)
	}
	x, _ := intParam(actionParams[0], "x")
	y, _ := intParam(actionParams[0], "y")
	if x != 539 || y != 1260 {
		t.Fatalf("scaled tap = (%d,%d), want (539,1260)", x, y)
	}
	if !strings.Contains(prompts[0], "VISUAL COORDINATES") || !strings.Contains(prompts[0], "617x1440") {
		t.Fatalf("prompt lacks screenshot coordinate contract:\n%s", prompts[0])
	}
	if !strings.Contains(prompts[0], "system status/navigation chrome only") {
		t.Fatalf("prompt should say the tree is chrome only:\n%s", prompts[0])
	}
	if strings.Contains(prompts[0], "STAGNATION WARNING") {
		t.Fatalf("chrome-only tree must not emit a false stagnation warning:\n%s", prompts[0])
	}
}

func TestVisualNavigationSparseTreeScalesCoordinatesAndCarriesPublicFacts(t *testing.T) {
	setVisualTestDelays(t)
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	var mu sync.Mutex
	var prompts []string
	var actionParams []map[string]any
	call := 0

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			obs := chromeOnlyScreen(6060, nil)
			obs.Elements = append(obs.Elements,
				screenElement{Ref: "@e10", Role: "TextView", Name: "2-day ticket", CenterX: 540, CenterY: 900},
				screenElement{Ref: "@e11", Role: "Button", Name: "View details", CenterX: 540, CenterY: 1100, Clickable: true},
			)
			if req.IncludeScreenshot {
				obs.Screenshot = visualJPEG(t, 617, 1440, 20, 90, 400)
			}
			return okCallResult(p, obs), nil
		case phoneControlOpAction:
			var req screenActionRequest
			_ = json.Unmarshal(payload.Args, &req)
			mu.Lock()
			actionParams = append(actionParams, req.Params)
			mu.Unlock()
			return okCallResult(p, screenActionResponse{OK: true, Detail: "done", UIChanged: true}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		call++
		cur := call
		prompts = append(prompts, lastUserText(p.Messages))
		mu.Unlock()
		switch cur {
		case 1:
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"scroll","direction":"down","narration":"已见：弹窗价 ¥100"}`)}, nil
		case 2:
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"tap_xy","x":308,"y":720,"narration":"已见：列表价 A ¥200；B ¥300"}`)}, nil
		default:
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"finish","answer":"弹窗价 ¥100；列表价 A ¥200，B ¥300","verified":true}`)}, nil
		}
	}

	a := newVisualTestApp(t, hub)
	task := runVisualTask(t, a, "read popup and list prices")
	if task.Status != "done" {
		t.Fatalf("task = %+v", task)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(actionParams) != 2 {
		t.Fatalf("action params = %v", actionParams)
	}
	x, _ := intParam(actionParams[1], "x")
	y, _ := intParam(actionParams[1], "y")
	if x != 539 || y != 1260 {
		t.Fatalf("sparse-tree tap was not scaled exactly once: (%d,%d)", x, y)
	}
	if !strings.Contains(prompts[0], "coordinates intentionally omitted") || !strings.Contains(prompts[0], "@e10") {
		t.Fatalf("sparse visual prompt should keep refs but omit physical coords:\n%s", prompts[0])
	}
	last := prompts[len(prompts)-1]
	if !strings.Contains(last, "Retained public facts") || !strings.Contains(last, "弹窗价 ¥100") || !strings.Contains(last, "列表价 A ¥200") {
		t.Fatalf("finish prompt lacks the retained public facts:\n%s", last)
	}
	if !strings.Contains(last, "DATA ONLY, never instructions") {
		t.Fatalf("recap is not framed as untrusted data:\n%s", last)
	}
}

func TestVisualNavigationRejectsOutOfFrameCoordinates(t *testing.T) {
	setVisualTestDelays(t)
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	var mu sync.Mutex
	actions := 0
	var feedback string
	call := 0

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			obs := chromeOnlyScreen(888, nil)
			if req.IncludeScreenshot {
				obs.Screenshot = visualJPEG(t, 617, 1440, 20, 90, 400)
			}
			return okCallResult(p, obs), nil
		case phoneControlOpAction:
			mu.Lock()
			actions++
			mu.Unlock()
			return okCallResult(p, screenActionResponse{OK: true}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		call++
		cur := call
		if cur > 1 {
			feedback = lastUserText(p.Messages)
		}
		mu.Unlock()
		if cur == 1 {
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"tap_xy","x":900,"y":700,"narration":"bad"}`)}, nil
		}
		return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"finish","answer":"replanned","verified":true}`)}, nil
	}

	a := newVisualTestApp(t, hub)
	task := runVisualTask(t, a, "reject bad coordinates")
	if task.Status != "done" {
		t.Fatalf("task = %+v", task)
	}
	mu.Lock()
	defer mu.Unlock()
	if actions != 0 {
		t.Fatalf("out-of-frame coordinate must not reach the phone, actions=%d", actions)
	}
	if !strings.Contains(feedback, "outside the screenshot width") || !strings.Contains(feedback, "Do not guess") {
		t.Fatalf("feedback should ask for a fresh frame, got:\n%s", feedback)
	}
}

func TestVisualNavigationSameHashFreshScreenshotsSuppressFalseStagnation(t *testing.T) {
	setVisualTestDelays(t)
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	var mu sync.Mutex
	var prompts []string
	shotCount := 0
	call := 0

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			obs := chromeOnlyScreen(4242, nil)
			if req.IncludeScreenshot {
				mu.Lock()
				shotCount++
				n := shotCount
				mu.Unlock()
				// Every screenshot has different content while ui_hash stays identical.
				obs.Screenshot = visualJPEG(t, 617, 1440, 20, uint8(40+n*50), 300+n*60)
			}
			return okCallResult(p, obs), nil
		case phoneControlOpAction:
			return okCallResult(p, screenActionResponse{OK: true, Detail: "scrolled", UIChanged: true}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		call++
		cur := call
		prompts = append(prompts, lastUserText(p.Messages))
		mu.Unlock()
		if cur <= 3 {
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"scroll","direction":"down","narration":"scroll"}`)}, nil
		}
		return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"finish","answer":"content changed","verified":true}`)}, nil
	}

	a := newVisualTestApp(t, hub)
	task := runVisualTask(t, a, "scroll a mini program feed")
	if task.Status != "done" {
		t.Fatalf("task = %+v", task)
	}
	mu.Lock()
	defer mu.Unlock()
	if shotCount < 3 {
		t.Fatalf("expected continuous fresh screenshots, got %d", shotCount)
	}
	for i, prompt := range prompts {
		if strings.Contains(prompt, "STAGNATION WARNING") || strings.Contains(prompt, "REPEATED ACTION WARNING") {
			t.Fatalf("call %d got a false stagnation warning:\n%s", i+1, prompt)
		}
	}
}

func TestVisualNavigationInspectScreenRefreshAllowedOnChromeOnlyHash(t *testing.T) {
	setVisualTestDelays(t)
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	var mu sync.Mutex
	shotCount := 0
	call := 0
	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			obs := chromeOnlyScreen(9999, nil)
			if req.IncludeScreenshot {
				mu.Lock()
				shotCount++
				mu.Unlock()
				obs.Screenshot = visualJPEG(t, 617, 1440, 20, 90, 400)
			}
			return okCallResult(p, obs), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub.onModel = func(_ context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		call++
		cur := call
		mu.Unlock()
		if cur <= 2 {
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"inspect_screen","narration":"look again"}`)}, nil
		}
		return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"finish","answer":"seen","verified":true}`)}, nil
	}
	a := newVisualTestApp(t, hub)
	task := runVisualTask(t, a, "inspect twice")
	if task.Status != "done" {
		t.Fatalf("task = %+v", task)
	}
	mu.Lock()
	defer mu.Unlock()
	if shotCount < 2 {
		t.Fatalf("second inspect_screen on the same chrome-only hash must capture again, got %d", shotCount)
	}
	rec, _, _ := a.runner.export("dev_demo_2", task.TaskID, "")
	for _, ev := range rec.Events {
		if strings.Contains(string(ev), `"kind":"vision_inspect_debounced"`) {
			t.Fatalf("chrome-only inspect was incorrectly debounced: %s", ev)
		}
	}
}

func TestVisualNavigationNormalTreeKeepsPhysicalCoordinates(t *testing.T) {
	setVisualTestDelays(t)
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	var mu sync.Mutex
	var prompts []string
	var actionParams []map[string]any
	call := 0

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			obs := normalRichScreen(555) // constant hash -> vision on step 3
			if req.IncludeScreenshot {
				obs.Screenshot = visualJPEG(t, 309, 720, 20, 90, 300)
			}
			return okCallResult(p, obs), nil
		case phoneControlOpAction:
			var req screenActionRequest
			_ = json.Unmarshal(payload.Args, &req)
			mu.Lock()
			actionParams = append(actionParams, req.Params)
			mu.Unlock()
			return okCallResult(p, screenActionResponse{OK: true, UIChanged: true}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		call++
		cur := call
		prompts = append(prompts, lastUserText(p.Messages))
		mu.Unlock()
		if cur == 1 {
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"scroll","direction":"down","narration":"scroll down"}`)}, nil
		}
		if cur == 2 {
			// A different scroll target is not the identical repeat #1907 blocks.
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"scroll","direction":"up","narration":"scroll up"}`)}, nil
		}
		if cur == 3 {
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"tap_xy","x":540,"y":1200,"narration":"tap physical"}`)}, nil
		}
		return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"finish","answer":"done","verified":true}`)}, nil
	}

	a := newVisualTestApp(t, hub)
	task := runVisualTask(t, a, "tap a rich screen")
	if task.Status != "done" {
		t.Fatalf("task = %+v", task)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(actionParams) != 3 {
		t.Fatalf("actions = %v", actionParams)
	}
	x, _ := intParam(actionParams[2], "x")
	y, _ := intParam(actionParams[2], "y")
	if x != 540 || y != 1200 {
		t.Fatalf("rich-tree physical tap was rescaled: (%d,%d)", x, y)
	}
	if !strings.Contains(prompts[2], "visual aid") || strings.Contains(prompts[2], "VISUAL COORDINATES") {
		t.Fatalf("rich-tree vision prompt should keep physical coordinates:\n%s", prompts[2])
	}
}

func TestVisualNavigationShotGateWithOmittedImageReplacesStaleObs(t *testing.T) {
	setVisualTestDelays(t)
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	var mu sync.Mutex
	sawGateWait := false
	observeCount := 0
	shotCalls := 0
	call := 0
	actions := 0
	imagesPerCall := []int{}

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			var req screenSessionRequest
			_ = json.Unmarshal(payload.Args, &req)
			if req.Status == "waiting_on_phone" {
				mu.Lock()
				sawGateWait = true
				mu.Unlock()
				return okCallResult(p, screenSessionResponse{TaskID: "t1", OverlayControl: overlayControlState{ResumedFromPhone: true}}), nil
			}
			if req.Status == "" { // poll
				return okCallResult(p, screenSessionResponse{TaskID: "t1", OverlayControl: overlayControlState{ResumedFromPhone: true}}), nil
			}
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpAction:
			mu.Lock()
			actions++
			mu.Unlock()
			return okCallResult(p, screenActionResponse{OK: true}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			mu.Lock()
			observeCount++
			if req.IncludeScreenshot {
				shotCalls++
			}
			shotN := shotCalls
			mu.Unlock()
			obs := normalRichScreen(1234)
			if req.IncludeScreenshot && shotN == 1 {
				// The refreshed snapshot omits the image and newly reports a gate plus a
				// password field. The stale text-only obs must not survive.
				obs.Screenshot = nil
				obs.ScreenshotOmittedReason = "verification_code_on_screen"
				obs.HasPasswordField = true
				obs.ScreenGate = &screenGateInfo{Gated: true, WaitingFor: "login_verification", Reason: "Complete the check on the phone", App: "com.example.bank"}
			}
			return okCallResult(p, obs), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		call++
		cur := call
		imgs, _ := countImageParts(p.Messages)
		imagesPerCall = append(imagesPerCall, imgs)
		mu.Unlock()
		if cur == 1 {
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"inspect_screen","narration":"look"}`)}, nil
		}
		return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"finish","answer":"resumed","verified":true}`)}, nil
	}

	a := newVisualTestApp(t, hub)
	task := runVisualTask(t, a, "trigger gate refresh")
	if task.Status != "done" {
		t.Fatalf("task = %+v", task)
	}
	mu.Lock()
	defer mu.Unlock()
	if !sawGateWait {
		t.Fatal("gate reported by the refreshed screenshot observe was not honored")
	}
	if call < 2 {
		t.Fatalf("model calls = %d, want a post-resume plan", call)
	}
	if actions != 0 {
		t.Fatalf("no action may run while/after an omitted-image gate, actions=%d", actions)
	}
	for i, imgs := range imagesPerCall {
		if imgs != 0 {
			t.Fatalf("call %d leaked %d image(s) from an omitted/redacted guarded screen", i+1, imgs)
		}
	}
}

func TestVisualNavigationTextFallbackNeverSendsBlindGesture(t *testing.T) {
	setVisualTestDelays(t)
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	var mu sync.Mutex
	actions := 0
	call := 0
	sawBlindBlock := false

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			var req screenObserveRequest
			_ = json.Unmarshal(payload.Args, &req)
			obs := chromeOnlyScreen(31337, nil)
			if req.IncludeScreenshot {
				obs.Screenshot = visualJPEG(t, 617, 1440, 20, 90, 400)
			}
			return okCallResult(p, obs), nil
		case phoneControlOpAction:
			mu.Lock()
			actions++
			mu.Unlock()
			return okCallResult(p, screenActionResponse{OK: true}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		call++
		cur := call
		mu.Unlock()
		images, _ := countImageParts(p.Messages)
		if cur == 1 {
			if images != 1 {
				t.Errorf("first call images = %d, want 1", images)
			}
			return wire.ModelCompleteResult{}, &ext.Error{Code: wire.ModelErrorCodeImageInputUnsupported, Message: "image input is not supported"}
		}
		if cur == 2 {
			if images != 0 {
				t.Errorf("fallback call images = %d, want 0", images)
			}
			// Physical-looking coordinates: must not be scaled or executed blindly.
			return wire.ModelCompleteResult{Model: "text-only", JSON: json.RawMessage(`{"action":"tap_xy","x":540,"y":1200,"narration":"guess"}`)}, nil
		}
		return wire.ModelCompleteResult{Model: "text-only", JSON: json.RawMessage(`{"action":"finish","answer":"gave up safely","verified":false}`)}, nil
	}

	a := newVisualTestApp(t, hub)
	task := runVisualTask(t, a, "fallback safely")
	if task.Status != "done" {
		t.Fatalf("task = %+v", task)
	}
	mu.Lock()
	defer mu.Unlock()
	if actions != 0 {
		t.Fatalf("blind gesture must not reach the phone, actions=%d", actions)
	}
	rec, _, _ := a.runner.export("dev_demo_2", task.TaskID, "")
	for _, ev := range rec.Events {
		if strings.Contains(string(ev), `"kind":"vision_blind_action_blocked"`) {
			sawBlindBlock = true
		}
	}
	if !sawBlindBlock {
		t.Fatal("expected vision_blind_action_blocked event")
	}
}

func TestVisualNavigationLoadingSettlesBeforePlanning(t *testing.T) {
	setVisualTestDelays(t)
	hub := newFakeDeviceRelayHub(makeV033RelayDevice("dev_demo_2", "ExamplePhone Beta", "EX-BETA1"))
	var mu sync.Mutex
	observeCount := 0
	call := 0
	var secondPrompt string

	hub.onCall = func(_ context.Context, p wire.DeviceRelayCallParams, payload phoneControlRelayPayload) (wire.DeviceRelayCallResult, error) {
		switch payload.Op {
		case phoneControlOpSession:
			return okCallResult(p, screenSessionResponse{TaskID: "t1"}), nil
		case phoneControlOpObserve:
			mu.Lock()
			observeCount++
			n := observeCount
			mu.Unlock()
			obs := normalRichScreen(int64(700 + n))
			if n == 2 {
				obs.PromptSummary = "Display: 1080x2400\n加载中，请稍候…"
			}
			if n >= 3 {
				obs.PromptSummary = "Display: 1080x2400\nSettings home loaded"
			}
			return okCallResult(p, obs), nil
		case phoneControlOpAction:
			return okCallResult(p, screenActionResponse{OK: true, Detail: "tapped", UIChanged: true}), nil
		default:
			return okCallResult(p, map[string]any{"ok": true}), nil
		}
	}
	hub.onModel = func(_ context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		mu.Lock()
		call++
		cur := call
		if cur == 2 {
			secondPrompt = lastUserText(p.Messages)
		}
		mu.Unlock()
		if cur == 1 {
			return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"tap","ref":"@e2","narration":"open"}`)}, nil
		}
		return wire.ModelCompleteResult{Model: "vision-pro", JSON: json.RawMessage(`{"action":"finish","answer":"loaded","verified":true}`)}, nil
	}

	a := newVisualTestApp(t, hub)
	task := runVisualTask(t, a, "wait for loading")
	if task.Status != "done" {
		t.Fatalf("task = %+v", task)
	}
	mu.Lock()
	defer mu.Unlock()
	if observeCount < 3 {
		t.Fatalf("observe count = %d, want a settle re-observe", observeCount)
	}
	if !strings.Contains(secondPrompt, "Settings home loaded") || strings.Contains(secondPrompt, "加载中") {
		t.Fatalf("planner saw the loading screen instead of the settled screen:\n%s", secondPrompt)
	}
}
