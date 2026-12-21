package upgrade

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

func compiledReleasePolicy(t *testing.T) releasePolicy {
	t.Helper()
	p, err := CurrentReleasePolicy()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReleasePolicySnapshot(t *testing.T) {
	p := compiledReleasePolicy(t)
	got, err := os.ReadFile("testdata/release-policy.json")
	if err != nil {
		t.Fatal(err)
	}
	if want := p.snapshot(); !bytes.Equal(got, want) {
		t.Fatalf("release-policy.json differs from the compiled policy, expected exactly:\n%s", want)
	}
}

func TestUpgradeInventory(t *testing.T) {
	p := compiledReleasePolicy(t)
	t.Logf("proto/proto.go: protocol=%d min_client_protocol=%d min_app_build=%d", p.Protocol, p.MinClientProtocol, p.MinAppBuild)
	t.Logf("upgrade/hub-preflight.json: format=%d hub_from=%d manager_from=%d", p.format, p.Hub.From, p.Manager.From)
	for _, track := range []db.MigrationTrack{db.HubMigrationTrack(), db.ManagerMigrationTrack()} {
		window := db.CurrentCompatibility(track)
		t.Logf("db/migration_ledger.go: %s read=[%d,%d] write=[%d,%d]", track, window.Read.Min, window.Read.Max, window.Write.Min, window.Write.Max)
		steps := db.MigrationSteps(track)
		t.Logf("db/migration_step_catalog.go: %s registered steps=%d", track, len(steps))
		for _, step := range steps {
			t.Logf("  %d -> %d %s (cutoff %d)", step.FromGeneration, step.FromGeneration+1, step.ID, step.CutoffVersion)
		}
	}
	t.Logf("upgrade/candidate.go: recommendedBridgeVersion=%q", p.RecommendedBridge)
	t.Logf("%s: run TestRetirementInventory for consumers and evidence, TestRetirementGuards for removal checks", retirementFile)
}

func TestReleaseTransition(t *testing.T) {
	base := compiledReleasePolicy(t)
	// base is the previous stable policy (v0.20.0), which still admitted
	// client protocol 1; the cases below raise the floor to protocol 2.
	base.MinClientProtocol = 0
	base.RecommendedBridge = "v0.9.0"
	client := base
	client.MinClientProtocol = 2
	app := base
	app.MinAppBuild = 50
	manager := client
	manager.Manager.Write = [2]int64{2, 2}
	read := app
	read.Hub.Read[0] = 2
	cut := base
	cut.Hub.From = 1
	both := client
	both.Hub.From = 1
	advance := both
	advance.Hub.From = 2
	advance.Hub.Read[1], advance.Hub.Write[1] = 3, 3
	expand := client
	expand.Manager.Read[1], expand.Manager.Write[1] = 2, 2
	managerCut := expand
	managerCut.Manager.From = 1

	for _, tc := range []struct {
		name          string
		before, after releasePolicy
		reject        bool
	}{
		{"client only with inactive registered step", base, client, false},
		{"app only", base, app, false},
		{"manager write floor after client", client, manager, false},
		{"hub read floor after app", app, read, false},
		{"client and manager write floor", base, manager, true},
		{"app and hub read floor", base, read, true},
		{"client and new hub cutover", base, both, true},
		{"client and new manager cutover", base, managerCut, true},
		{"client and advancing target", cut, advance, true},
		{"client and wider maximum", base, expand, false},
		{"client and withdrawn historical cutover", cut, client, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateReleaseTransition(&tc.before, tc.after, releasePlan{Version: "0.10.0", Channel: "release", Bridge: "required"})
			if tc.reject {
				if err == nil || !strings.Contains(err.Error(), "same release") {
					t.Fatalf("want simultaneous floor rejection, got %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReleaseBridgeRoles(t *testing.T) {
	base := compiledReleasePolicy(t)
	// The bridge-safe shape is the previous stable release (v0.20.0), before
	// the client floor rose to protocol 2.
	base.MinClientProtocol = 0
	ordinary := releasePlan{Version: "0.10.0", Channel: "release", Bridge: "none"}
	if _, err := ValidateReleaseTransition(nil, base, ordinary); err == nil {
		t.Fatal("accepted a stable release without a baseline")
	}
	beta := releasePlan{Version: "0.10.0-beta.1", Channel: "beta", Bridge: "none"}
	if _, err := ValidateReleaseTransition(nil, base, beta); err != nil {
		t.Fatal(err)
	}
	beta.Bridge = "self"
	if _, err := ValidateReleaseTransition(&base, base, beta); err == nil {
		t.Fatal("beta claimed to be a stable bridge")
	}
	for _, role := range []string{"", "unspecified", "required"} {
		plan := ordinary
		plan.Bridge = role
		if _, err := ValidateReleaseTransition(&base, base, plan); err == nil {
			t.Errorf("accepted %q without an anchor", role)
		}
	}
	// A self-bridge is a non-tightening waypoint relative to the release it
	// follows. Raising the format, either client floor or a database minimum /
	// cutover is unsafe; widening a maximum generation window is exactly the
	// forward-compatible move a bridge may carry (the old hardcoded fingerprint
	// wrongly rejected those two widenings).
	for _, change := range []func(*releasePolicy){
		func(p *releasePolicy) { p.format = 2 },
		func(p *releasePolicy) { p.MinClientProtocol = 2 },
		func(p *releasePolicy) { p.MinAppBuild++ },
		func(p *releasePolicy) { p.Hub.From = 1 },
		func(p *releasePolicy) { p.Manager.From = 1 },
		func(p *releasePolicy) { p.Hub.Read[0] = 2 },
		// Shrinking a maximum generation window drops support the anchor must keep.
		func(p *releasePolicy) { p.Hub.Read[1] = 1 },
		func(p *releasePolicy) { p.Hub.Write[1] = 1 },
	} {
		p := base
		change(&p)
		plan := ordinary
		plan.Bridge = "self"
		if _, err := ValidateReleaseTransition(&base, p, plan); err == nil {
			t.Errorf("accepted unsafe bridge %+v", p)
		}
	}
	// Retaining an active cutover that the source already carried is still an
	// unsafe self-bridge: the anchor itself must have both cutovers off.
	retainedCutover := base
	retainedCutover.Hub.From = 1
	selfPlan := ordinary
	selfPlan.Bridge = "self"
	if _, err := ValidateReleaseTransition(&retainedCutover, retainedCutover, selfPlan); err == nil {
		t.Fatal("accepted a self-bridge retaining an active cutover")
	}
	// The generalized relation must still admit the future 2 -> 3 bridge: the
	// source stable already sits at client floor 2, the bridge keeps that floor
	// and only widens the database maxima with cutovers off.
	futureSource := compiledReleasePolicy(t)
	futureBridge := futureSource
	futureBridge.Hub.Read[1], futureBridge.Hub.Write[1] = 3, 3
	futureBridge.Manager.Read[1], futureBridge.Manager.Write[1] = 2, 2
	if intent, err := ValidateReleaseTransition(&futureSource, futureBridge, selfPlan); err != nil {
		t.Fatalf("floor-2 multi-generation bridge rejected: %v", err)
	} else if intent.bridgeTag != "v0.10.0" {
		t.Fatalf("future bridge tag = %q, want v0.10.0", intent.bridgeTag)
	}
	for _, change := range []func(*releasePolicy){
		func(p *releasePolicy) { p.Manager.Write[1]++ },
		func(p *releasePolicy) { p.Hub.Read[1]++ },
		func(p *releasePolicy) { p.Manager.Read[1] = 2 },
	} {
		p := base
		change(&p)
		plan := ordinary
		plan.Bridge = "self"
		intent, err := ValidateReleaseTransition(&base, p, plan)
		if err != nil {
			t.Errorf("rejected non-tightening window widening %+v: %v", p, err)
			continue
		}
		if intent.bridgeTag != "v0.10.0" {
			t.Errorf("bridge tag = %q, want v0.10.0", intent.bridgeTag)
		}
	}
	unsafe := base
	unsafe.Manager.Write = [2]int64{2, 2}
	if _, err := ValidateReleaseTransition(&base, unsafe, ordinary); err == nil {
		t.Fatal("a breaking release omitted bridge instructions")
	}
	if _, err := ValidateReleaseTransition(&unsafe, unsafe, ordinary); err == nil {
		t.Fatal("a patch dropped the required bridge instructions")
	}
	plan := ordinary
	plan.Bridge = "required"
	for _, anchor := range []string{"v0.10.0", "v0.11.0", "v0.9.0-beta.1", "v0.9.0/install.sh", "v0.09.0"} {
		p := base
		p.RecommendedBridge = anchor
		if _, err := ValidateReleaseTransition(&base, p, plan); err == nil {
			t.Errorf("accepted invalid anchor %q", anchor)
		}
	}
}

func TestReleaseNotes(t *testing.T) {
	base := compiledReleasePolicy(t)
	// Notes rendering exercises the bridge-safe previous stable shape.
	base.MinClientProtocol = 0
	base.RecommendedBridge = "v0.9.0"
	const changes = "You can now find saved trips faster."
	for _, tc := range []struct{ role, tag string }{
		{"none", ""}, {"self", "v0.10.0"}, {"required", "v0.9.0"},
	} {
		t.Run(tc.role, func(t *testing.T) {
			intent, err := ValidateReleaseTransition(&base, base, releasePlan{Version: "0.10.0", Channel: "release", Bridge: tc.role})
			if err != nil {
				t.Fatal(err)
			}
			got, err := RenderReleaseNotes(intent, changes)
			if err != nil {
				t.Fatal(err)
			}
			if err := VerifyReleaseNotes(intent, got); err != nil {
				t.Fatal(err)
			}
			if tc.role == "none" {
				if got != changes {
					t.Fatalf("ordinary notes changed: %q", got)
				}
				if err := VerifyReleaseNotes(intent, bridgeOpening("v0.9.0")); err == nil {
					t.Fatal("accepted unplanned installation instructions")
				}
				return
			}
			opening, err := RenderReleaseNotes(intent, "")
			if err != nil || got != opening+"\n\n"+changes {
				t.Fatalf("opening and changelog: %q, %v", got, err)
			}
			if !strings.HasPrefix(got, "Using a version older than "+tc.tag+"?") ||
				!strings.Contains(got, "当前版本低于 "+tc.tag) || // i18n-ignore
				!strings.HasSuffix(opening, "bridge=https://github.com/nwverse/persona/releases/download/"+tc.tag+` && curl -fsSL "$bridge/install.sh" | PERSONA_DL="$bridge" sh -s -- --hub`) {
				t.Fatalf("wrong instructions: %q", got)
			}
			parts := strings.Split(opening, "\n\n")
			for _, bad := range []string{
				"", changes + "\n\n" + opening, opening + " && exit", opening + "\n\n" + opening,
				strings.ReplaceAll(got, tc.tag, "vX.Y.Z"), strings.Replace(got, tc.tag, "v0.1.0", 1),
				strings.Replace(got, "download/"+tc.tag, "latest/download", 1),
				strings.Replace(got, parts[0], "", 1), strings.Replace(got, parts[1], "", 1),
			} {
				if err := VerifyReleaseNotes(intent, bad); err == nil {
					t.Errorf("accepted damaged bridge text %q", bad)
				}
			}
			for _, bad := range []string{"generation", "Cutoff", "preflight", "PostgreSQL", "vX.Y.Z", "{version}", opening} {
				if _, err := RenderReleaseNotes(intent, bad); err == nil {
					t.Errorf("accepted %q", bad)
				}
			}
		})
	}
}

func TestReleasePolicyBaseline(t *testing.T) {
	dir := t.TempDir()
	p := compiledReleasePolicy(t)
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"incomplete", bytes.Replace(p.snapshot(), []byte("  \"min_app_build\": 0,\n"), nil, 1)},
		{"noncanonical", bytes.TrimSpace(p.snapshot())},
		{"unsupported schema", bytes.Replace(p.snapshot(), []byte(`"schema": 1`), []byte(`"schema": 2`), 1)},
		{"invalid range", bytes.Replace(p.snapshot(), []byte("      1,"), []byte("      3,"), 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, "previous.json"), tc.raw, 0600); err != nil {
				t.Fatal(err)
			}
			before, err := (stableBaseline{Tag: "v1.0.0", Commit: strings.Repeat("a", 40), Policy: "previous.json", SHA256: fmt.Sprintf("%x", sha256.Sum256(tc.raw))}).read(dir, "2.0.0")
			if err == nil {
				_, err = ValidateReleaseTransition(before, p, releasePlan{Version: "2.0.0", Channel: "release", Bridge: "none"})
			}
			if err == nil {
				t.Fatal("accepted untrustworthy stable baseline")
			}
		})
	}
}

func TestReleaseNotesExample(t *testing.T) {
	doc, err := os.ReadFile("../../../docs/operations/hub-update.md")
	if err != nil {
		t.Fatal(err)
	}
	_, after, _ := strings.Cut(string(doc), "<!-- bridge-notes-start -->")
	example, _, _ := strings.Cut(after, "<!-- bridge-notes-end -->")
	plain := strings.NewReplacer(" <!-- i18n-ignore -->", "", "**", "", "\x60", "", "vX.Y.Z", "v1.2.3").Replace(strings.TrimSpace(example))
	if plain != bridgeOpening("v1.2.3") {
		t.Fatalf("hub-update.md bridge example differs from the generated opening:\n%s", plain)
	}
}
