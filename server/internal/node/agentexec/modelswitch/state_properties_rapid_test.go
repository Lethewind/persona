package modelswitch

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestRapidAwaitedAndShownModelStateMachine(t *testing.T) {
	var promoted, advanced, unchanged, droppedExpired, droppedShrunk, shownPick, shownTranscript int

	rapid.Check(t, func(rt *rapid.T) {
		base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
		offset := rapid.Int64Range(0, 500).Draw(rt, "offset")
		if rapid.IntRange(0, 9).Draw(rt, "negOffset") == 0 {
			offset = -rapid.Int64Range(1, 10).Draw(rt, "negVal")
		}
		checked := offset
		if offset >= 0 {
			checked = offset + rapid.Int64Range(0, 100).Draw(rt, "checkedDelta")
		}
		at := base
		if rapid.IntRange(0, 9).Draw(rt, "zeroAt") == 0 {
			at = time.Time{}
		}
		sw := &AwaitedSwitch{
			Model:   "opus",
			From:    "sonnet",
			Offset:  offset,
			Checked: checked,
			At:      at,
		}

		steps := rapid.IntRange(2, 6).Draw(rt, "steps")
		now := base
		for step := 0; step < steps && sw != nil; step++ {
			if rapid.IntRange(0, 4).Draw(rt, "expireStep") == 0 {
				now = now.Add(AwaitedModelTTL + time.Duration(rapid.Int64Range(1, 60).Draw(rt, "pastTTL"))*time.Second)
			} else {
				now = now.Add(time.Duration(rapid.Int64Range(0, 30).Draw(rt, "inTTL")) * time.Second)
			}
			var size int64
			switch rapid.SampledFrom([]string{"grow", "grow", "same", "shrink", "past_bound"}).Draw(rt, "sizeMode") {
			case "grow":
				size = max(sw.Checked, 0) + rapid.Int64Range(1, 200).Draw(rt, "growBy")
			case "same":
				size = sw.Checked
			case "shrink":
				size = sw.Checked - rapid.Int64Range(1, 100).Draw(rt, "shrinkBy")
			case "past_bound":
				size = max(sw.Offset, 0) + ModelRecordMost + 1
			}
			read := rapid.Bool().Draw(rt, "read")
			if size-sw.Offset > ModelRecordMost {
				read = false
			}
			recorded := read && rapid.Bool().Draw(rt, "recorded")

			prevChecked := sw.Checked
			d, nextChecked, pick := AdvanceAwaitedDecision(sw, now, size, read, recorded)

			invalidOrShrunk := sw.At.IsZero() || sw.Offset < 0 || size < 0 || size < sw.Offset || size < sw.Checked
			expired := !sw.At.IsZero() && now.Sub(sw.At) > AwaitedModelTTL

			switch {
			case invalidOrShrunk:
				if d != AwaitedDrop || pick != nil {
					rt.Fatalf("invalid/shrunk state must drop: sw=%+v size=%d got=(%d, %+v)", sw, size, d, pick)
				}
				droppedShrunk++
				sw = nil
			case expired:
				if d != AwaitedDrop || pick != nil {
					rt.Fatalf("expired switch must drop: sw=%+v now=%v got=(%d, %+v)", sw, now, d, pick)
				}
				droppedExpired++
				sw = nil
			case size == sw.Checked:
				if d != awaitedUnchanged || nextChecked != prevChecked || pick != nil {
					rt.Fatalf("unchanged size mutated state: got=(%d, %d, %+v)", d, nextChecked, pick)
				}
				unchanged++
			case !read:
				if size-sw.Offset <= ModelRecordMost {
					if d != awaitedUnchanged || nextChecked != prevChecked {
						rt.Fatalf("unread within bound should remain unchanged: got=(%d, %d)", d, nextChecked)
					}
					unchanged++
				} else {
					if d != AwaitedDrop || pick != nil {
						rt.Fatalf("unread past bound must drop: got=(%d, %+v)", d, pick)
					}
					droppedExpired++
					sw = nil
				}
			case recorded:
				if d != AwaitedPromote || pick == nil || pick.Model != sw.Model || pick.From != sw.From || !pick.At.Equal(now) {
					rt.Fatalf("recorded switch must promote: got=(%d, %+v)", d, pick)
				}
				promoted++
				sw = nil

				// Check ShownModelDecision invariant against the promoted pick.
				fromTranscript := rapid.SampledFrom([]string{"sonnet", "sonnet", "opus"}).Draw(rt, "fromTranscript")
				var age time.Duration
				if rapid.Bool().Draw(rt, "withinPendingTTL") {
					age = time.Duration(rapid.Int64Range(0, int64(PendingModelTTL/time.Second)).Draw(rt, "inPending")) * time.Second
				} else {
					age = PendingModelTTL + time.Duration(rapid.Int64Range(1, 60).Draw(rt, "pastPending"))*time.Second
				}
				checkNow := pick.At.Add(age)
				evOffset := time.Duration(rapid.Int64Range(-30, 30).Draw(rt, "evOffset")) * time.Second
				evAt := pick.At.Add(evOffset)

				shown := ShownModelDecision(pick, fromTranscript, checkNow, evAt)
				wantPick := fromTranscript == pick.From && checkNow.Sub(pick.At) <= PendingModelTTL && !evAt.After(pick.At)
				if wantPick {
					if shown != pick.Model {
						rt.Fatalf("ShownModelDecision = %q, want pick %q", shown, pick.Model)
					}
					shownPick++
				} else {
					if shown != fromTranscript {
						rt.Fatalf("ShownModelDecision = %q, want transcript %q", shown, fromTranscript)
					}
					shownTranscript++
				}
			default:
				if d != AwaitedAdvance || nextChecked != size || nextChecked < prevChecked || pick != nil {
					rt.Fatalf("read unrecorded switch must advance monotonically: prev=%d next=%d d=%d", prevChecked, nextChecked, d)
				}
				advanced++
				next := *sw
				next.Checked = nextChecked
				sw = &next
			}
		}
	})

	if promoted == 0 || advanced == 0 || unchanged == 0 || droppedExpired == 0 || droppedShrunk == 0 || shownPick == 0 || shownTranscript == 0 {
		t.Fatalf("insufficient state coverage: promoted=%d advanced=%d unchanged=%d droppedExpired=%d droppedShrunk=%d shownPick=%d shownTranscript=%d",
			promoted, advanced, unchanged, droppedExpired, droppedShrunk, shownPick, shownTranscript)
	}
}

func TestRapidProviderEnvGatewayAliasInvariant(t *testing.T) {
	var resolvedChains, brokeCycles, checkedNegativeBounds, checkedMergedNoProxy, checkedBareRelay int

	tierChoices := []string{
		"", "vendor/alpha", "vendor/beta", "vendor/alpha[1m]", "vendor/alpha[1M]",
		"opus", "sonnet", "haiku", "fable", "best", "opusplan", "default", "inherit",
		"opus[1m]", "opus[1M]", "opusplan[1m]", "opusplan[1M]",
	}

	rapid.Check(t, func(rt *rapid.T) {
		disableSuffix := rapid.Bool().Draw(rt, "disableSuffix")
		if disableSuffix {
			checkedBareRelay++
		}
		timeoutMS := rapid.SampledFrom([]int{-500, -1, 0, 45000}).Draw(rt, "timeoutMS")
		compactWin := rapid.SampledFrom([]int{-200, 0, 180000}).Draw(rt, "compactWin")
		if timeoutMS < 0 || compactWin < 0 {
			checkedNegativeBounds++
		}

		var envLines []string
		switch rapid.SampledFrom([]string{"random", "random", "chain", "cycle"}).Draw(rt, "envShape") {
		case "chain":
			envLines = []string{
				"ANTHROPIC_DEFAULT_OPUS_MODEL=sonnet",
				"ANTHROPIC_DEFAULT_SONNET_MODEL=fable",
				"ANTHROPIC_DEFAULT_FABLE_MODEL=vendor/beta",
				"ANTHROPIC_MODEL=opusplan[1M]",
			}
			resolvedChains++
		case "cycle":
			envLines = []string{
				"ANTHROPIC_DEFAULT_OPUS_MODEL=sonnet",
				"ANTHROPIC_DEFAULT_SONNET_MODEL=opus",
				"ANTHROPIC_MODEL=opusplan",
			}
			brokeCycles++
		default:
			opusEnv := rapid.SampledFrom(tierChoices).Draw(rt, "opusEnv")
			sonnetEnv := rapid.SampledFrom(tierChoices).Draw(rt, "sonnetEnv")
			fableEnv := rapid.SampledFrom(tierChoices).Draw(rt, "fableEnv")
			modelEnv := rapid.SampledFrom(tierChoices).Draw(rt, "modelEnv")
			if opusEnv != "" {
				envLines = append(envLines, "ANTHROPIC_DEFAULT_OPUS_MODEL="+opusEnv)
			}
			if sonnetEnv != "" {
				envLines = append(envLines, "ANTHROPIC_DEFAULT_SONNET_MODEL="+sonnetEnv)
			}
			if fableEnv != "" {
				envLines = append(envLines, "ANTHROPIC_DEFAULT_FABLE_MODEL="+fableEnv)
			}
			if modelEnv != "" {
				envLines = append(envLines, "ANTHROPIC_MODEL="+modelEnv)
			}
		}

		noProxy := rapid.SampledFrom([]string{"", "api.example.com", "a.example.com,b.example.com"}).Draw(rt, "noProxy")
		l := proto.ManagedLauncher{
			Name:                    "gw",
			Kind:                    "api",
			BaseURL:                 "https://gw.example.com/v1",
			APIKey:                  "sk-test",
			Model:                   rapid.SampledFrom([]string{"", "vendor/alpha", "opus", "opusplan[1M]"}).Draw(rt, "defaultModel"),
			OpusModel:               rapid.SampledFrom([]string{"", "vendor/beta", "opus"}).Draw(rt, "opusField"),
			TimeoutMS:               timeoutMS,
			CompactWindow:           compactWin,
			NoProxy:                 noProxy,
			Env:                     strings.Join(envLines, "\n"),
			DisableOneMillionSuffix: disableSuffix,
			Models: []proto.ProviderModel{
				{ID: "vendor/alpha", ContextWindow: 1000000, MaxOutputTokens: 128000},
				{ID: "vendor/beta", ContextWindow: 300000, MaxOutputTokens: 64000},
			},
		}

		reqModel := rapid.SampledFrom([]string{"", "opus", "opusplan[1M]", "vendor/alpha[1M]"}).Draw(rt, "reqModel")
		env := providerEnv(l, reqModel, "", false)

		// Invariant 1: No tier alias may ever survive in any gateway model env var.
		for _, k := range tierModelVars {
			if v, ok := env[k]; ok && isTierAlias(v) {
				rt.Fatalf("gateway leaked tier alias %s=%q (launcher=%+v req=%q)", k, v, l, reqModel)
			}
			if v, ok := env[k]; ok && (strings.Contains(strings.ToLower(v), "[1m][1m]")) {
				rt.Fatalf("double 1M marker in %s=%q", k, v)
			}
		}

		// Invariant 2: Timeout and compact window emitted must always be strictly positive.
		if v, ok := env["API_TIMEOUT_MS"]; ok {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				rt.Fatalf("non-positive API_TIMEOUT_MS=%q", v)
			}
		}
		if v, ok := env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]; ok {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				rt.Fatalf("non-positive CLAUDE_CODE_AUTO_COMPACT_WINDOW=%q", v)
			}
		}

		// Invariant 3: Self-consistency with LegacyManagedConfigDiffers (no spurious restart loops).
		launchEnv := providerEnv(l, "", "", false)
		if LegacyManagedConfigDiffers(launchEnv, l, nil) {
			rt.Fatalf("LegacyManagedConfigDiffers reported diff against its own providerEnv: l=%+v env=%v", l, launchEnv)
		}
		if mergesNoProxy(l) {
			spaced := make(map[string]string, len(launchEnv))
			for k, v := range launchEnv {
				spaced[k] = v
			}
			spaced["NO_PROXY"] = "localhost, " + launchEnv["NO_PROXY"]
			spaced["no_proxy"] = "localhost, " + launchEnv["no_proxy"]
			if LegacyManagedConfigDiffers(spaced, l, nil) {
				rt.Fatalf("spaced merged NO_PROXY triggered false diff: %q", spaced["NO_PROXY"])
			}
			checkedMergedNoProxy++
		}
	})

	if resolvedChains == 0 || brokeCycles == 0 || checkedNegativeBounds == 0 || checkedMergedNoProxy == 0 || checkedBareRelay == 0 {
		t.Fatalf("insufficient property coverage: chains=%d cycles=%d neg=%d noProxy=%d bare=%d",
			resolvedChains, brokeCycles, checkedNegativeBounds, checkedMergedNoProxy, checkedBareRelay)
	}
}

func TestRapidReplyAfterTranscriptStateMachine(t *testing.T) {
	var nonReplySteps, partialSteps, realReplyEnds, shrinkBelowScannedEnds, preMarkIgnored int

	const (
		preReply  = `{"type":"assistant","message":{"role":"assistant","model":"old-m","content":[{"type":"text","text":"pre"}]}}` + "\n"
		userLine  = `{"type":"user","message":{"role":"user","content":"ping"}}` + "\n"
		sideLine  = `{"type":"assistant","isSidechain":true,"message":{"role":"assistant","model":"m2"}}` + "\n"
		errLine   = `{"type":"assistant","isApiErrorMessage":true,"message":{"role":"assistant","model":"m2"}}` + "\n"
		realReply = `{"type":"assistant","message":{"role":"assistant","model":"real-m","content":[{"type":"text","text":"done"}]}}`
	)

	dir := t.TempDir()
	runIdx := 0
	rapid.Check(t, func(rt *rapid.T) {
		runIdx++
		path := filepath.Join(dir, "s-"+strconv.Itoa(runIdx)+".jsonl")
		if err := os.WriteFile(path, []byte(preReply), 0o600); err != nil {
			rt.Fatal(err)
		}
		markSize := int64(len(preReply))
		scanned := rapid.SampledFrom([]int64{-5, 0, markSize}).Draw(rt, "initScanned")
		if scanned < markSize {
			if ReplyAfter(path, markSize, &scanned) {
				rt.Fatalf("scanned < markSize falsely detected pre-mark reply")
			}
			if scanned != markSize {
				rt.Fatalf("scanned = %d, want clamped to markSize %d", scanned, markSize)
			}
			preMarkIgnored++
		}

		content := preReply
		ended := false
		steps := rapid.IntRange(2, 6).Draw(rt, "steps")
		for i := 0; i < steps && !ended; i++ {
			op := rapid.SampledFrom([]string{"nonreply", "partial_then_complete", "shrink_above_mark"}).Draw(rt, "op")
			switch op {
			case "nonreply":
				line := rapid.SampledFrom([]string{userLine, sideLine, errLine}).Draw(rt, "nonReplyLine")
				content += line
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					rt.Fatal(err)
				}
				if ReplyAfter(path, markSize, &scanned) {
					rt.Fatalf("non-reply line ended mark: %q", line)
				}
				if scanned != int64(len(content)) {
					rt.Fatalf("scanned=%d want %d", scanned, len(content))
				}
				nonReplySteps++
			case "partial_then_complete":
				before := scanned
				split := len(realReply) / 2
				content += realReply[:split]
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					rt.Fatal(err)
				}
				if ReplyAfter(path, markSize, &scanned) {
					rt.Fatal("partial assistant line ended mark")
				}
				if scanned != before {
					rt.Fatalf("partial line moved scanned from %d to %d", before, scanned)
				}
				partialSteps++
				content += realReply[split:] + "\n"
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					rt.Fatal(err)
				}
				if !ReplyAfter(path, markSize, &scanned) {
					rt.Fatal("completed real reply did not end mark")
				}
				realReplyEnds++
				ended = true
			case "shrink_above_mark":
				if int64(len(content)) > markSize {
					content = preReply
					if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
						rt.Fatal(err)
					}
					if !ReplyAfter(path, markSize, &scanned) {
						rt.Fatal("shrinkage below scanned offset did not end mark")
					}
					shrinkBelowScannedEnds++
					ended = true
				}
			}
		}
	})

	if nonReplySteps == 0 || partialSteps == 0 || realReplyEnds == 0 || shrinkBelowScannedEnds == 0 || preMarkIgnored == 0 {
		t.Fatalf("insufficient transcript coverage: nonReply=%d partial=%d real=%d shrink=%d preMark=%d",
			nonReplySteps, partialSteps, realReplyEnds, shrinkBelowScannedEnds, preMarkIgnored)
	}
}

func TestRapidRuntimeModesPartition(t *testing.T) {
	var staleSameLauncher, incompatible, allowed int

	names := []string{"", "rt-a", "rt-b", " rt-a "}
	rapid.Check(t, func(rt *rapid.T) {
		own := rapid.SampledFrom(names).Draw(rt, "own")
		launcher := rapid.SampledFrom(names).Draw(rt, "launcher")
		from := rapid.SampledFrom(names).Draw(rt, "from")

		in := RuntimeModeInput{RuntimeAssistant: true, RecordLauncher: own}
		handled, code, _ := RuntimeModeDecision(in, launcher, from)
		if !handled {
			rt.Fatal("RuntimeAssistant must always be handled")
		}

		tOwn, tLauncher, tFrom := strings.TrimSpace(own), strings.TrimSpace(launcher), strings.TrimSpace(from)
		// Whitespace invariance.
		h2, c2, _ := RuntimeModeDecision(RuntimeModeInput{RuntimeAssistant: true, RecordLauncher: tOwn}, tLauncher, tFrom)
		if h2 != handled || c2 != code {
			rt.Fatalf("whitespace sensitivity: (%v,%q) vs (%v,%q)", handled, code, h2, c2)
		}

		switch {
		case tOwn != "" && tFrom != "" && tFrom != tOwn:
			if code != proto.CodeSwitchStale {
				rt.Fatalf("own=%q launcher=%q from=%q: got %q, want CodeSwitchStale", tOwn, tLauncher, tFrom, code)
			}
			if tLauncher == tFrom {
				staleSameLauncher++
			}
		case firstNonEmpty(tOwn, tFrom) != "" && tLauncher != "" && tLauncher != firstNonEmpty(tOwn, tFrom):
			if code != proto.CodeLauncherIncompatible {
				rt.Fatalf("own=%q launcher=%q from=%q: got %q, want CodeLauncherIncompatible", tOwn, tLauncher, tFrom, code)
			}
			incompatible++
		default:
			if code != "" {
				rt.Fatalf("own=%q launcher=%q from=%q: unexpected code %q", tOwn, tLauncher, tFrom, code)
			}
			allowed++
		}
	})

	if staleSameLauncher == 0 || incompatible == 0 || allowed == 0 {
		t.Fatalf("insufficient partition coverage: staleSame=%d incompat=%d allowed=%d", staleSameLauncher, incompatible, allowed)
	}
}

func TestRapidFlagParsingTerminatorAndSettingsIsolation(t *testing.T) {
	t.Setenv(modelhttp.SourceHostsEnv, "*.example.com")
	var danglingBeforeSep, afterSepIgnored, nullShadowAvoided, clampedAdminBounds int

	rapid.Check(t, func(rt *rapid.T) {
		val := rapid.SampledFrom([]string{"low", "high", "max"}).Draw(rt, "effort")
		settingsPath := rapid.SampledFrom([]string{"/a.json", "/b.json"}).Draw(rt, "settings")
		dangling := rapid.Bool().Draw(rt, "dangling")

		var effortArgs []string
		var settingsArgs []string
		wantEffort := val
		wantSettings := settingsPath
		if dangling {
			danglingBeforeSep++
			effortArgs = []string{"--effort", "--", "--effort", "max"}
			wantEffort = ""
			settingsArgs = []string{"--settings", "--", "--settings", "/prompt.json"}
			wantSettings = "/fallback.json"
		} else {
			afterSepIgnored++
			effortArgs = []string{"--effort", val, "--", "--effort", "other", "--effort=other"}
			settingsArgs = []string{"--settings", settingsPath, "--", "--settings", "/prompt.json", "--settings=/prompt2.json"}
		}

		if got := claudeCatalogEffortArg(effortArgs); got != wantEffort {
			rt.Fatalf("claudeCatalogEffortArg(%v) = %q, want %q", effortArgs, got, wantEffort)
		}
		if got := PickOwnSettings(settingsArgs, "/fallback.json"); got != wantSettings {
			rt.Fatalf("PickOwnSettings(%v) = %q, want %q", settingsArgs, got, wantSettings)
		}

		// BuildClaudeSourceSettings must never panic on any adminCount and must ignore JSON null env values.
		adminCount := rapid.IntRange(-5, 6).Draw(rt, "adminCount")
		layers := []map[string]string{
			{"ANTHROPIC_BASE_URL": "https://gw.example.com/v1", "ANTHROPIC_CUSTOM_HEADERS": "X-Team: core"},
		}
		if adminCount < 0 || adminCount > len(layers) {
			clampedAdminBounds++
		}
		nullBase := rapid.Bool().Draw(rt, "nullBase")
		mineEnv := map[string]any{"KEEP": "1"}
		if nullBase {
			mineEnv["ANTHROPIC_BASE_URL"] = nil
			mineEnv["ANTHROPIC_CUSTOM_HEADERS"] = nil
			nullShadowAvoided++
		}
		bundle, err := json.Marshal(map[string]any{
			"merged": map[string]any{"env": mineEnv},
			"mine":   map[string]any{"env": mineEnv},
		})
		if err != nil {
			rt.Fatal(err)
		}
		raw, applied, err := BuildClaudeSourceSettings(bundle, false, layers, nil, adminCount, modelhttp.Source{Role: "main"})
		if err != nil || !applied || len(raw) == 0 {
			rt.Fatalf("BuildClaudeSourceSettings(admin=%d null=%v) failed: applied=%v err=%v", adminCount, nullBase, applied, err)
		}
	})

	if danglingBeforeSep == 0 || afterSepIgnored == 0 || nullShadowAvoided == 0 || clampedAdminBounds == 0 {
		t.Fatalf("insufficient terminator/settings coverage: dangling=%d afterSep=%d nullShadow=%d clamped=%d",
			danglingBeforeSep, afterSepIgnored, nullShadowAvoided, clampedAdminBounds)
	}
}

func TestRapidModelOutcomeAndAgyPrefixBoundaries(t *testing.T) {
	var prefixRejected, hostileAgyRejected, validAgyAccepted, nonPositiveLimitZero, windowedPicked int
	const conv = "11111111-2222-4333-8444-555555555555"

	rapid.Check(t, func(rt *rapid.T) {
		// 1. Prefix model boundary in queued classifyModelScreen.
		baseModel := rapid.SampledFrom([]string{"opus", "sonnet", "claude-sonnet-4"}).Draw(rt, "baseModel")
		suffix := rapid.SampledFrom([]string{"[1m]", "-6", "-preview"}).Draw(rt, "suffix")
		longerModel := baseModel + suffix
		screen := "❯ /model " + longerModel + "\n  ⎿  Set model to " + longerModel + "\n"
		if verdict := classifyModelScreen(screen, baseModel, "/model "+baseModel, "before", true, false); verdict != pollContinue {
			rt.Fatalf("longer model %q falsely satisfied queued %q: verdict=%d", longerModel, baseModel, verdict)
		}
		prefixRejected++

		// 2. AgyManagedConversation prefix safety subset invariant.
		pfx := rapid.SampledFrom([]string{
			"agy-work", "agy2", "agywrap",
			"../agy", "foo/bar", `foo\bar`, "user@host", "bad pfx",
			"agy-remote", "antigravity-desktop", "desktop-agy",
		}).Draw(rt, "agyPrefix")
		sep := rapid.SampledFrom([]string{"-", "_"}).Draw(rt, "sep")
		id := pfx + sep + conv
		managedConv, managedOK := AgyManagedConversation(id, pfx, "agy", func(s string) bool { return s == pfx })
		sessionConv, sessionOK := AgySessionConversation(id)
		if managedOK {
			if !sessionOK || managedConv != sessionConv {
				rt.Fatalf("AgyManagedConversation(%q) accepted (%q) not accepted by AgySessionConversation (%q, %v)", id, managedConv, sessionConv, sessionOK)
			}
			validAgyAccepted++
		} else if !validAgyPrefix(pfx) {
			hostileAgyRejected++
		}

		// 3. PickHandoffItems bound and time window invariant.
		baseTime := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
		n := rapid.IntRange(0, 8).Draw(rt, "nItems")
		items := make([]proto.Item, n)
		for i := range items {
			items[i] = proto.Item{ID: strconv.Itoa(i), TS: baseTime.Add(time.Duration(i+1) * time.Second)}
		}
		limit := rapid.IntRange(-3, 6).Draw(rt, "limit")
		after := baseTime.Add(time.Duration(rapid.IntRange(0, 4).Draw(rt, "afterSec")) * time.Second)
		until := baseTime.Add(time.Duration(rapid.IntRange(4, 10).Draw(rt, "untilSec")) * time.Second)
		got := PickHandoffItems(items, after, until, limit)
		if limit <= 0 {
			if len(got) != 0 {
				rt.Fatalf("PickHandoffItems(limit=%d) returned %d items", limit, len(got))
			}
			nonPositiveLimitZero++
			return
		}
		if len(got) > limit {
			rt.Fatalf("PickHandoffItems(limit=%d) returned %d items", limit, len(got))
		}
		for i, it := range got {
			if !it.TS.After(after) || it.TS.After(until) {
				rt.Fatalf("item %+v outside (%v, %v]", it, after, until)
			}
			if i > 0 && it.TS.Before(got[i-1].TS) {
				rt.Fatalf("PickHandoffItems out of order: %+v", got)
			}
		}
		if len(got) > 0 {
			windowedPicked++
		}
		// Ensure returned slice does not alias and reversing/mutating does not touch items.
		if len(got) > 0 {
			saved := slices.Clone(items)
			got[0].ID = "mutated"
			if !reflect.DeepEqual(items, saved) {
				rt.Fatal("PickHandoffItems aliased input items slice")
			}
		}
	})

	if prefixRejected == 0 || hostileAgyRejected == 0 || validAgyAccepted == 0 || nonPositiveLimitZero == 0 || windowedPicked == 0 {
		t.Fatalf("insufficient boundary coverage: prefix=%d hostileAgy=%d validAgy=%d nonPosLim=%d windowed=%d",
			prefixRejected, hostileAgyRejected, validAgyAccepted, nonPositiveLimitZero, windowedPicked)
	}
}
