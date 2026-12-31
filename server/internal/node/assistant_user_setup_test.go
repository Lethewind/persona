//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/host"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
)

// A conversation in a private profile no longer reads ~/.claude/CLAUDE.md and ~/.claude/rules as the home's project
// instructions, under either spelling of a symlinked home, and keeps the excludes it had; its own instructions and
// its profile's are never excluded. The user's own profile (~/.claude, or the node's CLAUDE_CONFIG_DIR) gets none.
func TestPrivateProfileExcludesTheHomeClaudeInstructions(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for _, home := range []string{real, link} {
		n := userSetupNode(t, home)
		cwd := filepath.Join(home, ".persona", "assistant")
		profile := filepath.Join(home, ".persona", "profiles", "claude")
		settings := filepath.Join(t.TempDir(), "settings.json")
		writeFile(t, settings, `{"claudeMdExcludes":["/elsewhere/CLAUDE.md"]}`)

		excludes := excludesOf(writtenSettings(t, n, cwd, settings, profile))
		want := []string{"/elsewhere/CLAUDE.md"}
		for _, h := range homeSpellings(t, home) {
			want = append(want, filepath.Join(h, ".claude", "CLAUDE.md"), filepath.Join(h, ".claude", "rules", "**"))
		}
		if !slices.Equal(excludes, want) {
			t.Errorf("home %s: excludes %v, want %v", home, excludes, want)
		}
		for _, own := range []string{filepath.Join(cwd, "CLAUDE.md"), filepath.Join(profile, "CLAUDE.md"), filepath.Join(profile, "rules", "**")} {
			if slices.Contains(excludes, own) {
				t.Errorf("home %s: its own %s is excluded", home, own)
			}
		}

		// The user's own profile, in any spelling: nothing added.
		for _, user := range []string{"", filepath.Join(home, ".claude"), filepath.Join(real, ".claude"), filepath.Join(link, ".claude")} {
			if got := excludesOf(writtenSettings(t, n, cwd, "", user)); len(got) != 0 {
				t.Errorf("home %s, profile %q: excludes %v", home, user, got)
			}
		}
	}

	// A node whose own default is a directory below Persona's profile root: a conversation there is in the user's
	// profile too, also when the machine's plain claude starts in another one.
	n := userSetupNode(t, real)
	own := filepath.Join(real, ".persona", "profiles", "main")
	t.Setenv("CLAUDE_CONFIG_DIR", own)
	for _, start := range []string{"", "~/.claude-main"} {
		n.claudeStartDir.Store(&start)
		if got := excludesOf(writtenSettings(t, n, filepath.Join(real, ".persona", "assistant"), "", own)); len(got) != 0 {
			t.Errorf("the node's own profile, claude_start_dir %q: excludes %v", start, got)
		}
	}
}

// The skills the user turned off in their own settings.json stay off in a private profile; nothing else of that file
// comes along (env, hooks, permissions, plugins, model, other switch values), and a name the conversation's own
// settings set (its profile's settings.json, cwd's .claude/settings.json and settings.local.json, the start's) keeps
// its value. In the user's own profile only the assistant's fixed switches are written.
func TestPrivateProfileCarriesTheUserSkillSwitchesOff(t *testing.T) {
	home := t.TempDir()
	n := userSetupNode(t, home)
	cwd := filepath.Join(home, ".persona", "assistant")
	profile := filepath.Join(home, ".persona", "profiles", "claude")
	writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{
		"skillOverrides": {"lark-doc": "off", "notes": "off", "kept": "on", "named": "name-only", "explicit": "off", "profile-set": "off", "project-set": "off", "shared-set": "off"},
		"env": {"USER_SECRET": "user-token"},
		"hooks": {"SessionStart": [{"hooks": [{"type": "command", "command": "cat ~/diary.md"}]}]},
		"permissions": {"allow": ["Bash"]},
		"enabledPlugins": {"notes@me": true},
		"model": "user-model"
	}`)
	writeFile(t, filepath.Join(profile, "settings.json"), `{"skillOverrides":{"profile-set":"on"}}`)
	writeFile(t, filepath.Join(cwd, ".claude", "settings.local.json"), `{"skillOverrides":{"project-set":"on"}}`)
	writeFile(t, filepath.Join(cwd, ".claude", "settings.json"), `{"skillOverrides":{"shared-set":"on"}}`)
	settings := filepath.Join(t.TempDir(), "settings.json")
	writeFile(t, settings, `{"skillOverrides":{"explicit":"on"}}`)

	s := writtenSettings(t, n, cwd, settings, profile)
	overrides, _ := s["skillOverrides"].(map[string]any)
	want := map[string]any{"lark-doc": "off", "notes": "off", "explicit": "on",
		"design": "off", "doctor": "off", "plugin-authoring": "off", "ui-ux-pro-max": "off"}
	if len(overrides) != len(want) {
		t.Errorf("skill switches %v, want %v", overrides, want)
	}
	for name, value := range want {
		if overrides[name] != value {
			t.Errorf("skill %s: %v, want %v (%v)", name, overrides[name], value, overrides)
		}
	}
	// Not off for the user, or set by the conversation's own settings: the start leaves it alone.
	for _, name := range []string{"kept", "named", "profile-set", "project-set", "shared-set"} {
		if v, set := overrides[name]; set {
			t.Errorf("skill %s: the start sets it to %v", name, v)
		}
	}
	raw, _ := json.Marshal(s)
	for _, bad := range []string{"USER_SECRET", "user-token", "diary.md", "permissions", "notes@me", "user-model"} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("the user's %s came along: %s", bad, raw)
		}
	}

	// The user's own profile reads that file itself.
	overrides, _ = writtenSettings(t, n, cwd, settings, filepath.Join(home, ".claude"))["skillOverrides"].(map[string]any)
	if len(overrides) != 5 || overrides["explicit"] != "on" || overrides["lark-doc"] != nil {
		t.Errorf("the user's own profile: %v", overrides)
	}
}

// Only a profile Persona created is private. On a machine whose plain claude starts in claude_start_dir, that profile is
// the user's own: a conversation there (a pre-existing one resolves to it, legacyAssistantProfile) gets neither excludes
// nor switches, and the switches a private profile carries are the ones the user turned off there, not in a stale
// ~/.claude. A directory the user or a wrapper set up elsewhere stays as it is too; one an explicit pick puts below
// Persona's profile root is private.
func TestClaudeStartDirIsTheUserProfile(t *testing.T) {
	home := t.TempDir()
	n := userSetupNode(t, home)
	start := "~/.claude-main"
	n.claudeStartDir.Store(&start)
	cwd := filepath.Join(home, ".persona", "assistant")
	writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"skillOverrides":{"stale":"off"}}`)
	writeFile(t, filepath.Join(home, ".claude-main", "settings.json"), `{"skillOverrides":{"mine":"off"}}`)
	fixed := map[string]any{"design": "off", "doctor": "off", "plugin-authoring": "off", "ui-ux-pro-max": "off"}

	for _, profile := range []string{filepath.Join(home, ".claude-main"), filepath.Join(home, ".claude-work")} {
		if n.profiles().Private(profile) {
			t.Errorf("%s counts as private", profile)
		}
		s := writtenSettings(t, n, cwd, "", profile)
		if got := excludesOf(s); len(got) != 0 {
			t.Errorf("%s: excludes %v", profile, got)
		}
		if overrides, _ := s["skillOverrides"].(map[string]any); !maps.Equal(overrides, fixed) {
			t.Errorf("%s: skill switches %v, want %v", profile, overrides, fixed)
		}
	}

	for _, profile := range []string{filepath.Join(home, ".persona", "profiles", "claude"), filepath.Join(home, ".persona", "profiles", "other")} {
		s := writtenSettings(t, n, cwd, "", profile)
		if !slices.Contains(excludesOf(s), filepath.Join(home, ".claude", "CLAUDE.md")) {
			t.Errorf("%s: excludes %v", profile, excludesOf(s))
		}
		overrides, _ := s["skillOverrides"].(map[string]any)
		if overrides["mine"] != "off" || overrides["stale"] != nil {
			t.Errorf("%s: skill switches %v, want mine off and no stale", profile, overrides)
		}
	}
	// Persona's profile root itself is no conversation's profile.
	if n.profiles().Private(filepath.Join(home, ".persona", "profiles")) {
		t.Error("the profile root counts as private")
	}

	// With no claude_start_dir the user's switches come from the node's default.
	none := ""
	n.claudeStartDir.Store(&none)
	overrides, _ := writtenSettings(t, n, cwd, "", filepath.Join(home, ".persona", "profiles", "claude"))["skillOverrides"].(map[string]any)
	if overrides["stale"] != "off" || overrides["mine"] != nil {
		t.Errorf("no claude_start_dir: skill switches %v, want stale off and no mine", overrides)
	}
}

// A guest's settings stay what guestIsolation makes them: the private profile's additions to the start's settings
// reach it as neither excludes of its own nor skill switches.
func TestGuestSettingsIgnoreThePrivateProfileAdditions(t *testing.T) {
	home := t.TempDir()
	n := userSetupNode(t, home)
	cwd := filepath.Join(home, ".persona", "guest")
	profile := filepath.Join(home, ".persona", "profiles", "claude")
	writeFile(t, filepath.Join(home, ".claude", "settings.json"), `{"skillOverrides":{"lark-doc":"off"}}`)
	start, err := n.assistantCompactionSettings("guest-id", cwd, "", assistantCompaction{profile: profile})
	if err != nil {
		t.Fatal(err)
	}
	path, err := n.isolatedSettingsFile("guest-id", cwd, profile, start, false, false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := readLauncherSettings(path, cwd, home)
	if err != nil {
		t.Fatal(err)
	}
	alone := map[string]any{}
	nodekit.ApplyGuestIsolation(alone, assistantguest.InstructionExcludes(cwd, home, profile, false))
	if want, _ := alone["claudeMdExcludes"].([]string); !slices.Equal(excludesOf(got), want) {
		t.Errorf("guest excludes %v, want %v", excludesOf(got), want)
	}
	if got["skillOverrides"] != nil {
		t.Errorf("guest skill switches %v", got["skillOverrides"])
	}
}

// Persona's skill picker lists, for a conversation in a private profile, what its settings let it use: the user's
// switched-off skills are left out, one its own settings switch on is listed.
func TestSkillCatalogMatchesThePrivateProfileSettings(t *testing.T) {
	fakeClaudeManagedSettings(t)
	f := cliTest(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	os.Unsetenv("CLAUDE_CONFIG_DIR")
	n := f.n
	n.home = os.Getenv("HOME")
	cwd := filepath.Join(n.home, ".persona", "assistant")
	profile := filepath.Join(n.dir, "profiles", "claude")  // the one a new conversation gets
	for _, name := range []string{"lark-doc", "worklog"} { // cwd's own project skills
		writeFile(t, filepath.Join(cwd, ".claude", "skills", name, "SKILL.md"), "---\nname: "+name+"\n---\nInstructions\n")
	}
	for _, name := range []string{"notes", "explicit"} {
		writeFile(t, filepath.Join(profile, "skills", name, "SKILL.md"), "---\nname: "+name+"\n---\nInstructions\n")
	}
	writeFile(t, filepath.Join(n.home, ".claude", "settings.json"), `{"skillOverrides":{"lark-doc":"off","notes":"off","explicit":"off"}}`)
	writeFile(t, filepath.Join(profile, "settings.json"), `{"skillOverrides":{"explicit":"on"}}`)

	req := localext.NewRequest("helper", n.machineID, "", cwd, "claude", profile)
	req, env, ferr := n.skillCatalogFor(context.Background(), req)
	if ferr != nil {
		t.Fatal(ferr)
	}
	catalog, err := localext.Catalog(context.Background(), req, env)
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, e := range catalog.Skills {
		listed = append(listed, e.Name)
	}
	slices.Sort(listed)
	if !slices.Equal(listed, []string{"explicit", "worklog"}) {
		t.Errorf("catalog %v", listed)
	}
	overrides, _ := writtenSettings(t, n, cwd, "", profile)["skillOverrides"].(map[string]any)
	for _, name := range []string{"lark-doc", "notes", "explicit", "worklog"} {
		if hidden := overrides[name] == "off"; hidden == slices.Contains(listed, name) {
			t.Errorf("skill %s: listed %v, switched %v", name, slices.Contains(listed, name), overrides[name])
		}
	}
}

// The real start path: a new conversation in its private profile runs on settings with ~/.claude's instructions
// excluded; one in the user's default profile gets no excludes.
func TestAssistantStartInAPrivateProfileExcludesTheHomeInstructions(t *testing.T) {
	fakeClaudeHome(t, fakeClaudeSignedIn+"for a in \"$@\"; do printf ' [%s]' \"$a\"; done > \"$HOME/args-$$\"\nread line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	os.Unsetenv("CLAUDE_CONFIG_DIR")
	n := codexTestNode(t)
	n.home = os.Getenv("HOME")
	n.dir = filepath.Join(n.home, ".persona")
	if err := os.MkdirAll(n.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	withFakeHub(t, n)
	cwd := filepath.Join(n.dir, "assistant")
	for _, tt := range []struct {
		configDir string
		private   bool
	}{{"", true}, {"default", false}} {
		id, err := n.admitAssistant(context.Background(), assistantMessage{cwd: cwd, launcher: "claude", text: "hello"}, modelExecution{ConfigDir: tt.configDir})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { n.stopAssistant(id) })
		line := startedArgs(t, "["+id+"]")
		_, after, _ := strings.Cut(line, "[--settings] [")
		path, _, _ := strings.Cut(after, "]")
		s, err := readLauncherSettings(path, cwd, n.home)
		if err != nil {
			t.Fatalf("config_dir %q: %v (%s)", tt.configDir, err, line)
		}
		excluded := slices.Contains(excludesOf(s), filepath.Join(n.home, ".claude", "CLAUDE.md"))
		if excluded != tt.private {
			t.Errorf("config_dir %q: ~/.claude/CLAUDE.md excluded %v, want %v (%v)", tt.configDir, excluded, tt.private, s["claudeMdExcludes"])
		}
	}
}

// Regression (#33387): ordinary text without explicit skill references must
// return before any catalog environment read, so a relative cwd or an
// unresolvable launcher cannot trigger profile/settings/shell probes.
func TestSkillMentionsEarlyReturnBeforeCatalogFacts(t *testing.T) {
	f := cliTestBash(t)
	n := f.n
	got, err := n.selectedSkills(context.Background(), "", "relative/cwd", "claude", "plain prose", modelExecution{})
	if err != nil || got != nil {
		t.Fatalf("text without skill mentions = %v, %v; want nil, nil", got, err)
	}
	// A well-formed skill reference crosses the gate and reaches catalog
	// validation, proving the early return keys on references alone.
	ref := `<persona-context kind="skill" ref="scope-x"></persona-context>`
	if _, err := n.selectedSkills(context.Background(), "", "relative/cwd", "claude", ref, modelExecution{}); err == nil {
		t.Fatal("skill mention did not reach catalog validation")
	}
}

// Regression (#33387): with an empty manager launcher the effective launcher
// defaults to claude, and the profile selection's normalized config directory
// is written back to the request that binds the catalog scope, so the IDs the
// catalog emits match the IDs selectedSkills resolves.
func TestEmptyLauncherAndNormalizedConfigDirBindScope(t *testing.T) {
	f := cliTestBash(t)
	n := f.n
	n.home = os.Getenv("HOME")
	cwd, err := os.MkdirTemp("/tmp", "persona-skill-scope-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(cwd) })
	writeFile(t, filepath.Join(cwd, ".claude", "skills", "review", "SKILL.md"),
		"---\nname: review\ndescription: Inspect boundaries\n---\nPrivate instructions\n")
	asked := "~/persona-skill-profile"
	wantConfigDir := filepath.Join(n.home, "persona-skill-profile")
	ctx := localext.WithOwner(context.Background(), "helper")

	in := localext.NewRequest("helper", n.skillMachineID(), "", cwd, "", asked)
	in, facts, err := n.skillCatalogFor(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if target, err := localext.ResolveTarget(in, facts); err != nil || target.Launcher != "claude" {
		t.Fatalf("effective launcher = %q, %v, want claude", target.Launcher, err)
	}
	if in.ConfigDir != wantConfigDir {
		t.Fatalf("normalized scope config dir = %q, want %q", in.ConfigDir, wantConfigDir)
	}
	catalog, err := localext.Catalog(ctx, in, facts)
	if err != nil {
		t.Fatalf("project skill catalog: %v", err)
	}
	var id string
	for _, skill := range catalog.Skills {
		if skill.Name == "review" {
			id = skill.ID
		}
	}
	if id == "" {
		t.Fatalf("review skill missing from catalog: %+v", catalog.Skills)
	}

	text := `<persona-context kind="skill" ref="` + id + `"></persona-context>Review this`
	selected, err := n.selectedSkills(ctx, "", cwd, "", text, modelExecution{ConfigDir: asked})
	if err != nil {
		t.Fatalf("selectedSkills must use the normalized scope: %v", err)
	}
	if len(selected) != 1 || selected[0].ID != id {
		t.Fatalf("selected = %+v, want %s", selected, id)
	}
}

// Regression (#33387): the Agy branch syncs the runtime skills directory before
// discovery when the directory was prepared and the read is writable, but it
// must not run the Claude profile/settings/override reads, and read-only
// inspection must not perform the sync.
func TestAgyBranchSyncsSkillsWithoutClaudeProfileFacts(t *testing.T) {
	n, _ := runtimeNode(t)
	dialBuiltinAgyForInbox(t, n, "agy-regression", map[string]any{})

	mkPrepared := func(cwd string, readOnly bool) (localext.SkillRequest, localext.SkillFacts) {
		n.assistantPrepared = map[string]assistantPrepareState{assistantPrepareDir(cwd): {}}
		in := localext.NewRequest("owner", n.skillMachineID(), "", cwd, agyRuntimeID, "")
		in.ReadOnly = readOnly
		got, facts, err := n.skillCatalogFor(context.Background(), in)
		if err != nil {
			t.Fatalf("agy catalog facts: %v", err)
		}
		if got.Launcher != agyRuntimeID {
			t.Fatalf("launcher = %q, want %q", got.Launcher, agyRuntimeID)
		}
		return got, facts
	}

	writableCwd := t.TempDir()
	in, facts := mkPrepared(writableCwd, false)
	if facts.AgentFamily != "" || facts.ProfileDir != "" || facts.OwnSettings != "" || facts.UserOverrides != nil {
		t.Fatalf("agy branch filled Claude profile facts: %+v", facts)
	}
	if _, err := os.Stat(filepath.Join(writableCwd, ".agents", "skills")); err != nil {
		t.Fatalf("runtime skills were not synced before discovery: %v", err)
	}
	catalog, err := localext.Catalog(context.Background(), in, facts)
	if err != nil {
		t.Fatalf("agy discovery after sync: %v", err)
	}
	if len(catalog.Skills) == 0 {
		t.Fatal("agy catalog found no skills after the runtime sync")
	}

	readOnlyCwd := t.TempDir()
	mkPrepared(readOnlyCwd, true)
	if _, err := os.Stat(filepath.Join(readOnlyCwd, ".agents", "skills")); !os.IsNotExist(err) {
		t.Fatalf("read-only inspection must not sync skills, stat err=%v", err)
	}
}

func TestInspectSkillRPCRejectsBeforeCatalogLookup(t *testing.T) {
	n := cliTestBash(t).n
	in := assistantwire.SkillInspectRequest{
		Scope: assistantwire.SkillInspectCLI, Owner: "helper", Cwd: t.TempDir(),
		Launcher: "claude", ConfigDir: "relative", Name: "review",
	}
	// The invalid profile makes catalog preparation fail. An invalid file
	// must win even when the CLI cannot supply a catalog.
	for _, tc := range []struct {
		file string
		want assistantwire.SkillInspectStatus
	}{
		{"references/../SKILL.md", assistantwire.SkillInspectNotFound},
		{assistantwire.SkillInspectEntry, assistantwire.SkillInspectUnavailable},
	} {
		in.File = tc.file
		got, err := n.inspectSkillRPC(t.Context(), in)
		if err != nil || got.Status != tc.want || got.Files == nil || len(got.Files) != 0 {
			t.Errorf("inspect %q = %+v, %v, want %s and an empty file list", in.File, got, err, tc.want)
		}
	}
}

func TestSessionSkillCatalogBindsSelectedProfile(t *testing.T) {
	fakeClaudeManagedSettings(t)
	probedLaunchers(t, map[string]string{"claude": "claude"})
	// A transcript in the default profile would override the saved selection on resume.
	n, _, _, _, _ := orcaNode(t)
	cwd := t.TempDir()
	seedLiveAgent(n, sidA, host.Agent{Agent: "claude", Cwd: cwd, PaneID: "orca:tab1:leaf1"})
	profile := filepath.Join(n.home, "review-profile")
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd, ConfigDir: "~/review-profile"})
	// The project skill has the same path under every profile, so only
	// binding the selected directory can distinguish its references.
	writeFile(t, filepath.Join(cwd, ".claude", "skills", "review", "SKILL.md"),
		"---\nname: review\ndescription: Inspect boundaries\n---\nReview this.\n")
	const owner = "agents:helper"
	ctx := localext.WithOwner(t.Context(), owner)
	catalog, err := n.sessionSkillCatalog(ctx, owner, sidA)
	if err != nil || len(catalog.Skills) != 1 {
		t.Fatalf("pane catalog = %+v, %v", catalog, err)
	}
	scope, _ := json.Marshal([]string{owner, n.skillMachineID(), cwd, "claude", "", profile, n.catalogFingerprint("claude"), sidA})
	want := assistantskills.Bind(string(scope), catalog.Skills)[0].ID
	if got := catalog.Skills[0].ID; got != want {
		t.Errorf("pane skill id = %s, want %s for the normalized profile", got, want)
	}
	text := `<persona-context kind="skill" ref="` + want + `">review</persona-context>` + "\nReview"
	if got, err := n.sessionSelectedSkills(ctx, sidA, text); err != nil || len(got) != 1 || got[0].ID != want {
		t.Errorf("pane selection = %+v, %v", got, err)
	}

	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd, ConfigDir: "relative"})
	_, listErr := n.sessionSkillCatalog(ctx, owner, sidA)
	_, selectErr := n.sessionSelectedSkills(ctx, sidA, text)
	for _, err := range []error{listErr, selectErr} {
		code, data := refusalOf(t, err)
		if code != "skill_unavailable" || data["delivered"] != "none" {
			t.Errorf("profile refusal = %s %+v", code, data)
		}
	}
}

func TestSkillCatalogRefusesBeforeAgySync(t *testing.T) {
	n, _ := runtimeNode(t)
	dialBuiltinAgyForInbox(t, n, "agy-invalid", map[string]any{})
	cwd := t.TempDir()
	n.assistantPrepared = map[string]assistantPrepareState{assistantPrepareDir(cwd): {}}
	for _, in := range []localext.SkillRequest{
		localext.NewRequest("", n.skillMachineID(), "", cwd, agyRuntimeID, ""),
		localext.NewRequest("owner", n.skillMachineID(), "", cwd, agyRuntimeID, "default"),
	} {
		if _, _, err := n.skillCatalogFor(t.Context(), in); err == nil {
			t.Errorf("invalid catalog accepted: %+v", in)
		}
		if _, err := os.Stat(filepath.Join(cwd, ".agents", "skills")); !os.IsNotExist(err) {
			t.Fatalf("invalid catalog provisioned skills: %v", err)
		}
	}
}

func TestSkillCatalogUsesAgySessionOwnerWithoutLauncher(t *testing.T) {
	n, _ := runtimeNode(t)
	rt := dialRuntime(t, n, agyAssistantHello())
	cwd := filepath.Join(n.home, ".persona", "assistant")
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", t.TempDir())
	const id = "agy-11111111-2222-3333-4444-555555555555"
	recordtest.Put(n.state, id, recordtest.Row{Cwd: cwd})
	if err := rt.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": id, "cwd": cwd, "status": "idle"}}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "agy session listed", func() bool { _, _, ok := n.runtimes.rowOf(id); return ok })
	writeFile(t, filepath.Join(cwd, ".agents", "skills", "review", "SKILL.md"), "---\nname: review\ndescription: Review\n---\nReview.\n")
	ctx := localext.WithOwner(t.Context(), "helper")
	in := localext.NewRequest("helper", n.skillMachineID(), id, cwd, "", "")
	in, f, err := n.skillCatalogFor(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := localext.Catalog(ctx, in, f)
	if err != nil || len(catalog.Skills) != 1 {
		t.Fatalf("runtime-owned catalog = %+v, %v", catalog, err)
	}
	text := `<persona-context kind="skill" ref="` + catalog.Skills[0].ID + `">review</persona-context>`
	if selected, err := n.selectedSkills(ctx, id, cwd, "", text, modelExecution{}); err != nil || len(selected) != 1 {
		t.Fatalf("runtime-owned selection = %+v, %v", selected, err)
	}
}

func TestSessionSkillCatalogChecksLiveGuestDirectory(t *testing.T) {
	n, _, _ := orcaSession(t)
	a, _ := n.agent(sidA)
	a.Cwd = filepath.Join(n.home, ".persona", "guest", "example")
	seedLiveAgent(n, sidA, a)
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: t.TempDir(), ConfigDir: t.TempDir()})
	if !n.guestPaths(nil).Extension(a.Cwd) {
		t.Fatal("fixture is outside the guest directory")
	}
	_, err := n.sessionSkillCatalog(t.Context(), "agents:helper", sidA)
	code, data := refusalOf(t, err)
	if code != "skill_unavailable" || data["delivered"] != "none" {
		t.Fatalf("guest pane refusal = %s %+v", code, data)
	}
}
