//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestResolveInteractionSessionTitlePrioritizesRealTitles(t *testing.T) {
	ft := newFleetTest(t)
	s := ft.s
	ctx := t.Context()

	s.titleSet("mac", "dir-1", "1117 | plan | Stored conversation title", titleByAssistant)
	s.titleSet("mac", "conv-1", "1117 | fix | Fix auth timeout", titleByAssistant)
	s.titleSet("other-mac", "conv-other", "Other machine secret title", titleByAssistant)
	s.titleSet("mac", "main-chat", "Stale main title", titleByAssistant)
	setSettings(t, s, func(v *Settings) {
		v.MachineID, v.Main, v.MainMachineID = "mac", "main-chat", "mac"
		v.Leaders = []string{"dir-1", "main-chat"}
	})
	ft.sessions("mac",
		proto.Session{MachineID: "mac", SessionID: "main-chat", Cwd: "/home/u/.persona/assistant", Title: "Three weeks ago first message", Assistant: true},
		proto.Session{MachineID: "mac", SessionID: "dir-1", Cwd: "/home/u/.persona/assistant", Title: "Raw first message", Assistant: true},
		proto.Session{MachineID: "mac", SessionID: "conv-1", Cwd: "/home/u/.persona/assistant", Title: "Persona", Assistant: true},
		proto.Session{MachineID: "mac", SessionID: "agent-1", Cwd: "/work/app", Title: "Fix carousel index"},
		proto.Session{MachineID: "mac", SessionID: "agent-todo", Cwd: "/work/app", Title: "Claude Code"},
		proto.Session{MachineID: "mac", SessionID: "agent-personal-todo", Cwd: "/work/app", Title: "Claude Code"},
		proto.Session{MachineID: "mac", SessionID: "untitled-conv", Cwd: "/home/u/.persona/assistant", Title: "assistant", Assistant: true},
	)
	b := &s.directions
	b.mu.Lock()
	if !s.directionsLocked(ctx) {
		b.mu.Unlock()
		t.Fatal("direction records unavailable")
	}
	b.m["dir-1"] = &direction{MachineID: "mac", By: directionByUser, At: time.Now(), Name: "Web approval UX", NameBy: directionByUser}
	b.mu.Unlock()

	ft.s.todos.mu.Lock()
	ft.s.todos.loaded = true
	ft.s.todos.todos = map[string]*Todo{
		"todo-1": {ID: "todo-1", Title: "Ship approval targeting", Origin: "dir-1", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), Agents: []TodoAgent{{MachineID: "mac", SessionID: "agent-todo", LinkedAt: time.Now().UTC()}}},
		"todo-2": {ID: "todo-2", Title: "Audit release checklist", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), Agents: []TodoAgent{{MachineID: "mac", SessionID: "agent-personal-todo", LinkedAt: time.Now().UTC()}}},
	}
	ft.s.todos.activeBySession = map[[2]string]string{{"mac", "agent-todo"}: "todo-1", {"mac", "agent-personal-todo"}: "todo-2"}
	ft.s.todos.mu.Unlock()
	ft.s.fleetTakeSnapshot(ft.s.snapshotWithCards(ctx))

	cases := []struct {
		name string
		ix   proto.Interaction
		want string
	}{
		{
			name: "direction name beats generic Persona and stored title",
			ix:   proto.Interaction{ID: "ix_dir", MachineID: "mac", SessionID: "dir-1", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "persona_settings"},
			want: "Web approval UX",
		},
		{
			name: "stored conversation title beats generic Persona",
			ix:   proto.Interaction{ID: "ix_conv", MachineID: "mac", SessionID: "conv-1", SessionTitle: "Persona", Kind: proto.IxQuestion, ToolName: "ask_user"},
			want: "1117 | fix | Fix auth timeout",
		},
		{
			name: "live node session title beats generic Persona",
			ix:   proto.Interaction{ID: "ix_agent", MachineID: "mac", SessionID: "agent-1", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "Bash"},
			want: "Fix carousel index",
		},
		{
			name: "linked todo title beats generic Persona and Claude Code",
			ix:   proto.Interaction{ID: "ix_todo", MachineID: "mac", SessionID: "agent-todo", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "Bash"},
			want: "Ship approval targeting",
		},
		{
			name: "linked personal todo title beats generic Persona and Claude Code",
			ix:   proto.Interaction{ID: "ix_personal_todo", MachineID: "mac", SessionID: "agent-personal-todo", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "Bash"},
			want: "Audit release checklist",
		},
		{
			name: "explicit real title is preserved",
			ix:   proto.Interaction{ID: "ix_real", MachineID: "mac", SessionID: "dir-1", SessionTitle: "Explicit custom title", Kind: proto.IxPermission, ToolName: "Bash"},
			want: "Explicit custom title",
		},
		{
			name: "main chat does not leak stale raw session title and falls back to Persona",
			ix:   proto.Interaction{ID: "ix_main", MachineID: "mac", SessionID: "main-chat", SessionTitle: "Persona", Kind: proto.IxQuestion, ToolName: "ask_user"},
			want: "Persona",
		},
		{
			name: "untitled conversation falls back to Persona",
			ix:   proto.Interaction{ID: "ix_empty", MachineID: "mac", SessionID: "untitled-conv", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "persona_settings"},
			want: "Persona",
		},
		{
			name: "cross-machine title is not leaked",
			ix:   proto.Interaction{ID: "ix_cross", MachineID: "mac", SessionID: "conv-other", Cwd: "/home/u/.persona/assistant", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "persona_settings"},
			want: "Persona",
		},
		{
			name: "mirror card preserves originating title and is not overwritten by main",
			ix:   proto.Interaction{ID: "ix_mirror", MirrorOf: "ix_orig", MachineID: "mac", SessionID: "dir-1", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "Bash"},
			want: "Persona",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := s.ownCard(ctx, tc.ix)
			if got.SessionTitle != tc.want {
				t.Fatalf("ownCard SessionTitle = %q, want %q", got.SessionTitle, tc.want)
			}
			gotWithTask := s.withTask(tc.ix)
			if gotWithTask.SessionTitle != tc.want {
				t.Fatalf("withTask SessionTitle = %q, want %q", gotWithTask.SessionTitle, tc.want)
			}
		})
	}
}

func TestResolveInteractionSessionTitleRespectsPrivacyBoundaries(t *testing.T) {
	ft := newFleetTest(t)
	s := ft.s
	ctx := t.Context()

	s.titleSet("mac", "health-conv", "Private medical lab note", titleByAssistant)
	s.titleSet("mac", "private-conv", "Just-me confidential chat", titleByAssistant)
	s.titleSet("mac", "hidden-conv", "Hidden directory project", titleByAssistant)
	setSettings(t, s, func(v *Settings) {
		v.MachineID, v.Main, v.MainMachineID = "mac", "main-chat", "mac"
	})
	hiddenSess := proto.Session{MachineID: "mac", SessionID: "hidden-conv", Cwd: "/work/secret", Title: "Hidden directory project"}
	hiddenSess.SetHiddenByDirectory(true)
	ft.sessions("mac",
		proto.Session{MachineID: "mac", SessionID: "health-conv", Cwd: "/home/u/.persona/health", Space: SpaceHealth, Title: "Private medical lab note", Assistant: true},
		proto.Session{MachineID: "mac", SessionID: "private-conv", Cwd: "/home/u/.persona/assistant", Title: "Just-me confidential chat", Assistant: true},
		hiddenSess,
	)

	healthIx := proto.Interaction{ID: "ix_health", MachineID: "mac", SessionID: "health-conv", Cwd: "/home/u/.persona/health", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "persona_settings"}
	if got := s.ownCard(ctx, healthIx); got.SessionTitle != "Persona" {
		t.Fatalf("health space leaked title: %q", got.SessionTitle)
	}
	healthNoCwd := proto.Interaction{ID: "ix_health_nocwd", MachineID: "mac", SessionID: "health-conv", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "persona_settings"}
	if got := s.withTask(healthNoCwd); got.SessionTitle != "Persona" {
		t.Fatalf("health space without cwd leaked title via withTask: %q", got.SessionTitle)
	}

	privateIx := proto.Interaction{ID: "ix_priv", MachineID: "mac", SessionID: "private-conv", Cwd: "/home/u/.persona/assistant", SessionTitle: "Persona", Private: true, Kind: proto.IxQuestion, ToolName: "ask_user"}
	if got := s.ownCard(ctx, privateIx); got.SessionTitle != "Persona" {
		t.Fatalf("private interaction leaked title: %q", got.SessionTitle)
	}

	hiddenIx := proto.Interaction{ID: "ix_hidden", MachineID: "mac", SessionID: "hidden-conv", Cwd: "/work/secret", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "Bash"}
	if got := s.ownCard(ctx, hiddenIx); got.SessionTitle != "Persona" {
		t.Fatalf("directory-hidden interaction leaked title: %q", got.SessionTitle)
	}

	// Hot-path withTask fails closed when neither Cwd nor live nodeSession is present to verify space policy.
	s.titleSet("mac", "unknown-space-conv", "Unverified space title", titleByAssistant)
	unknownIx := proto.Interaction{ID: "ix_unverified", MachineID: "mac", SessionID: "unknown-space-conv", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "persona_settings"}
	if got := s.withTask(unknownIx); got.SessionTitle != "Persona" {
		t.Fatalf("unverified-space withTask leaked title: %q", got.SessionTitle)
	}

	// hasSess == true with empty Cwd and empty Space must NOT skip policy lookup or mark spaceVerified.
	s.titleSet("mac", "stub-health", "Stub health secret", titleByAssistant)
	ft.sessions("mac",
		proto.Session{MachineID: "mac", SessionID: "health-conv", Cwd: "/home/u/.persona/health", Space: SpaceHealth, Title: "Private medical lab note", Assistant: true},
		proto.Session{MachineID: "mac", SessionID: "private-conv", Cwd: "/home/u/.persona/assistant", Title: "Just-me confidential chat", Assistant: true},
		proto.Session{MachineID: "mac", SessionID: "stub-health", Cwd: "", Space: "", Title: "Stub health secret", Assistant: true},
		hiddenSess,
	)
	ft.d.add("server", "Server")
	ft.d.setSessions("server", []proto.Session{{MachineID: "server", SessionID: "stub-health", Space: SpaceHealth, Title: "Stub health secret", Assistant: true}})
	stubIx := proto.Interaction{ID: "ix_stub", MachineID: "mac", SessionID: "stub-health", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "persona_settings"}
	if got := s.withTask(stubIx); got.SessionTitle != "Persona" {
		t.Fatalf("withTask leaked title for empty-cwd/empty-space session stub: %q", got.SessionTitle)
	}
	if got := s.ownCard(ctx, stubIx); got.SessionTitle != "Persona" {
		t.Fatalf("ownCard skipped hub policy lookup for empty-cwd/empty-space session stub: %q", got.SessionTitle)
	}

	// Non-default machine health session with empty Cwd must still be blocked via cross-machine canonical policy lookup.
	ft.d.add("remote-mac", "Remote Mac")
	s.titleSet("remote-mac", "remote-health", "Remote health lab", titleByAssistant)
	ft.d.setSessions("remote-mac", []proto.Session{{MachineID: "remote-mac", SessionID: "remote-health", Space: SpaceHealth, Title: "Remote health lab", Assistant: true}})
	remoteHealthIx := proto.Interaction{ID: "ix_remote_health", MachineID: "remote-mac", SessionID: "remote-health", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "persona_settings"}
	if got := s.ownCard(ctx, remoteHealthIx); got.SessionTitle != "Persona" {
		t.Fatalf("ownCard leaked non-default machine health session title: %q", got.SessionTitle)
	}

	// Empty ix.MachineID must never match arbitrary machines' stored titles or direction names.
	s.titleSet("other-mac", "remote-conv", "Remote machine secret", titleByAssistant)
	emptyMachineIx := proto.Interaction{ID: "ix_empty_mid", MachineID: "", SessionID: "remote-conv", Cwd: "/home/u/.persona/assistant", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "persona_settings"}
	if got := s.withTask(emptyMachineIx); got.SessionTitle != "Persona" {
		t.Fatalf("withTask leaked cross-machine title on empty MachineID: %q", got.SessionTitle)
	}
	if got := s.ownCard(ctx, emptyMachineIx); got.SessionTitle != "Persona" {
		t.Fatalf("ownCard leaked cross-machine title on empty MachineID: %q", got.SessionTitle)
	}

	// Local-only empty Cwd and empty Space stub (with no remote health row) must still fail closed in both withTask and ownCard.
	s.titleSet("mac", "stub-local-only", "Unverified local stub", titleByAssistant)
	ft.sessions("mac",
		proto.Session{MachineID: "mac", SessionID: "stub-local-only", Cwd: "", Space: "", Title: "Unverified local stub", Assistant: true},
		proto.Session{MachineID: "mac", SessionID: "real-hidden", Cwd: "/work/secret-bot/sub", Title: "Secret bot job"},
	)
	stubLocalIx := proto.Interaction{ID: "ix_stub_local", MachineID: "mac", SessionID: "stub-local-only", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "persona_settings"}
	if got := s.withTask(stubLocalIx); got.SessionTitle != "Persona" {
		t.Fatalf("withTask leaked title for local-only empty-cwd/empty-space stub: %q", got.SessionTitle)
	}
	if got := s.ownCard(ctx, stubLocalIx); got.SessionTitle != "Persona" {
		t.Fatalf("ownCard marked empty-cwd/empty-space stub verified and leaked title: %q", got.SessionTitle)
	}

	// Real agents.hidden_dirs rule (raw node row with HiddenByDirectory() == false) must block both ownCard and withTask.
	dirs := useAgentDirs(s)
	dirs.set(t, "mac", proto.HiddenAgentDir{Pattern: "/work/secret-bot", Enabled: true, Action: proto.AgentDirHide})
	realHiddenIx := proto.Interaction{ID: "ix_real_hidden", MachineID: "mac", SessionID: "real-hidden", Cwd: "/work/secret-bot/sub", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "Bash"}
	if got := s.ownCard(ctx, realHiddenIx); got.SessionTitle != "Persona" {
		t.Fatalf("ownCard leaked title for agents.hidden_dirs session: %q", got.SessionTitle)
	}
	if got := s.withTask(realHiddenIx); got.SessionTitle != "Persona" {
		t.Fatalf("withTask leaked title for agents.hidden_dirs raw node session: %q", got.SessionTitle)
	}
}

type unloadedAgentDirsSpy struct {
	calls atomic.Int64
}

func (u *unloadedAgentDirsSpy) HiddenAgentDirs(context.Context, string) ([]proto.HiddenAgentDir, string, error) {
	u.calls.Add(1)
	return nil, "", nil
}

func (u *unloadedAgentDirsSpy) EditHiddenAgentDirs(context.Context, string, func([]proto.HiddenAgentDir) ([]proto.HiddenAgentDir, error)) ([]proto.HiddenAgentDir, error) {
	u.calls.Add(1)
	return nil, nil
}

func (u *unloadedAgentDirsSpy) CachedHiddenAgentDirs(string) ([]proto.HiddenAgentDir, string, bool) {
	return nil, "", false
}

func TestResolveInteractionSessionTitleNilHubAndZeroIOHotPath(t *testing.T) {
	// Zero-value Service (s.hub == nil) must never panic in withTask or resolveInteractionSessionTitle.
	bare := withKnowledge(&Service{})
	bareIx := proto.Interaction{ID: "ix_bare", MachineID: "m1", SessionID: "s1", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "Bash"}
	if got := bare.withTask(bareIx); got.SessionTitle != "Persona" {
		t.Fatalf("bare withTask = %q, want Persona", got.SessionTitle)
	}
	if got := bare.resolveInteractionSessionTitle(t.Context(), bareIx); got.SessionTitle != "Persona" {
		t.Fatalf("bare resolveInteractionSessionTitle = %q, want Persona", got.SessionTitle)
	}

	// withTask hot path must perform zero DB reads and zero hub RPCs while still resolving cached titles.
	// Using a quiet Service with nil embedded Hub/Store ensures ANY accidental I/O fails immediately.
	var hubCalls atomic.Int64
	hubSpy := &hubOver{hello: func(context.Context) (Hello, error) {
		hubCalls.Add(1)
		return Hello{}, nil
	}, deviceCall: func(context.Context, DeviceCall) (json.RawMessage, error) {
		hubCalls.Add(1)
		return nil, nil
	}}
	var storeReads atomic.Int64
	storeSpy := &storeOver{setting: func(context.Context, string, any) (bool, error) {
		storeReads.Add(1)
		return false, nil
	}}
	devs := newFleetDevs()
	devs.add("mac", "Mac")
	devs.setSessions("mac", []proto.Session{{MachineID: "mac", SessionID: "dir-1", Cwd: "/home/u/.persona/assistant", Title: "Raw", Assistant: true}})
	hot := withKnowledge(&Service{hub: hubSpy, devs: devs})
	var fn func() Store = func() Store { return storeSpy }
	hot.storeFn.Store(&fn)
	hot.prefs.profile.Replace(new(storedSettings{}.With(Settings{
		MachineID:     "mac",
		Main:          "main-chat",
		MainMachineID: "mac",
		Leaders:       []string{"dir-1", "leader-no-rec", "main-chat"},
	})), time.Time{})
	hot.titles.loaded = true
	hot.titles.m = map[string]*convTitle{
		"dir-1": {Title: "Stored conv title", MachineID: "mac"},
	}
	hot.directions.loaded = true
	hot.directions.m = map[string]*direction{
		"dir-1": {MachineID: "mac", By: directionByUser, At: time.Now(), Name: "Cached direction", NameBy: directionByUser},
	}

	got := hot.withTask(proto.Interaction{ID: "ix_hot", MachineID: "mac", SessionID: "dir-1", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "Bash"})
	if got.SessionTitle != "Cached direction" {
		t.Fatalf("withTask cached title = %q, want %q", got.SessionTitle, "Cached direction")
	}
	// Leader in cfg.Leaders without a directions.m record must not panic in nameOf.
	gotNoRec := hot.withTask(proto.Interaction{ID: "ix_norec", MachineID: "mac", SessionID: "leader-no-rec", Cwd: "/home/u/.persona/assistant", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "Bash"})
	if gotNoRec.SessionTitle != "Persona" {
		t.Fatalf("withTask leader without record = %q, want Persona", gotNoRec.SessionTitle)
	}
	if hubCalls.Load() != 0 {
		t.Fatalf("withTask performed %d hub RPC calls, want 0", hubCalls.Load())
	}
	if storeReads.Load() != 0 {
		t.Fatalf("withTask performed %d store reads, want 0", storeReads.Load())
	}

	// Unloaded cachedAgentDirs must fail closed for non-assistant sessions without calling HiddenAgentDirs (zero DB).
	dirSpy := &unloadedAgentDirsSpy{}
	devs.setSessions("mac", []proto.Session{
		{MachineID: "mac", SessionID: "agent-cold", Cwd: "/work/app", Title: "Cold agent title"},
		{MachineID: "mac", SessionID: "raw-main", Cwd: "/home/u/.persona/assistant", Title: "Raw main first message", Assistant: false},
	})
	hot.agentDirs = dirSpy
	if gotCold := hot.withTask(proto.Interaction{ID: "ix_cold", MachineID: "mac", SessionID: "agent-cold", Cwd: "/work/app", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "Bash"}); gotCold.SessionTitle != "Persona" {
		t.Fatalf("withTask with unloaded hidden dirs = %q, want Persona (fail-closed)", gotCold.SessionTitle)
	}
	if dirSpy.calls.Load() != 0 {
		t.Fatalf("withTask triggered %d HiddenAgentDirs store calls, want 0", dirSpy.calls.Load())
	}

	// When settings cache is absent (hasCfg == false) and raw node row has Assistant == false but matches m.isAssistant,
	// mainChecked must remain false so main chat's raw first message is never leaked.
	hot.prefs.profile.Replace(nil, time.Time{})
	hot.agentDirs = nil
	if gotRawMain := hot.withTask(proto.Interaction{ID: "ix_raw_main", MachineID: "mac", SessionID: "raw-main", Cwd: "/home/u/.persona/assistant", SessionTitle: "Persona", Kind: proto.IxPermission, ToolName: "Bash"}); gotRawMain.SessionTitle != "Persona" {
		t.Fatalf("withTask leaked raw assistant session title with nil cached settings: %q", gotRawMain.SessionTitle)
	}
}

func TestApprovalMirrorInheritsResolvedDirectionTitle(t *testing.T) {
	ft := newMirrorFleetTest(t)
	ctx := context.Background()
	setSettings(t, ft.s, func(v *Settings) {
		v.Leaders = []string{"side"}
	})
	b := &ft.s.directions
	b.mu.Lock()
	if !ft.s.directionsLocked(ctx) {
		b.mu.Unlock()
		t.Fatal("direction records unavailable")
	}
	b.m["side"] = &direction{MachineID: "mac", By: directionByUser, At: time.Now(), Name: "Release reliability", NameBy: directionByUser}
	b.mu.Unlock()

	ix := mirrorTestCard("ix_mirror_dir")
	ix.SessionTitle = "Persona"
	done := make(chan struct{})
	go func() {
		_, _ = ft.s.waitInteraction(ctx, ix)
		close(done)
	}()
	ft.waitPending(1)
	waitFor(t, "original and main display copy", func() bool {
		return len(ft.toldOf(assistantwire.EventFleetInteraction)) == 2
	})
	for _, raw := range ft.toldOf(assistantwire.EventFleetInteraction) {
		var p assistantwire.FleetInteraction
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("bad interaction event: %v", err)
		}
		if p.Interaction.SessionTitle != "Release reliability" {
			t.Fatalf("card %s (mirror_of=%q) SessionTitle = %q, want %q", p.Interaction.ID, p.Interaction.MirrorOf, p.Interaction.SessionTitle, "Release reliability")
		}
	}
	allow := true
	if err := ft.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	<-done
}
