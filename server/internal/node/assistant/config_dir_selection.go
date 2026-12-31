package assistant

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// ProfileSession combines the record and the live launch with the newest
// transcript discovered by the node. It holds no connection or registry lock.
type ProfileSession struct {
	selected, transcript string
	process              *Process
	busy                 bool
}

func NewProfileSession(selected, transcript string, process *Process, hasRunningSubagent func() bool) ProfileSession {
	busy := hasRunningSubagent != nil && process != nil && process.start.Agent == "claude" && process.Alive() && hasRunningSubagent()
	return ProfileSession{selected: selected, transcript: transcript, process: process, busy: busy}
}

func (d Profiles) normalize(ctx context.Context, launcher, dir string) (string, error) {
	if dir == "legacy" {
		var err error
		dir, err = d.Legacy(ctx, launcher)
		if err != nil {
			return "", err
		}
	}
	if dir == "default" {
		return dir, nil
	}
	dir = proto.ExpandHome(dir, d.home)
	if !filepath.IsAbs(dir) {
		return "", errors.New("config_dir must be absolute, start with ~/, or be default or legacy")
	}
	return filepath.Clean(dir), nil
}

// Select resolves the config dir a conversation should use
// for an ask on launcher, normalizing legacy/default/absolute values.
func (d Profiles) Select(ctx context.Context, id, launcher, asked string, resume bool, session ProfileSession, signedIn func(context.Context, string, string, string) string) (string, error) {
	if d.scope != nil {
		scope := *d.scope
		if asked == "legacy" {
			var err error
			asked, err = d.Legacy(ctx, launcher) // the dedicated node's own existing profile
			if err != nil {
				return "", err
			}
		}
		if asked != "" && asked != scope {
			return "", errors.New("config_dir must stay in the node's session scope")
		}
		return scope, nil
	}
	itself := resume && d.ClaudeItself(id, launcher, session.transcript) // the Agent SDK started it: no launcher's profile applies
	// The launcher's own profile when it sets one (a wrapper), normalized; "" when any profile goes.
	ownProfile := func() (string, error) {
		if _, managed := d.managed.Launcher(launcher); managed || itself {
			return "", nil
		}
		own, err := d.Launcher(ctx, launcher)
		if err != nil {
			return "", err
		}
		if own != "" {
			return d.normalize(ctx, launcher, own)
		}
		return "", nil
	}
	selected := ""
	held := false // a live process has the conversation: runs it on this launcher, or works in it (signedInResume)
	if resume {
		selected = session.selected
		p := session.process
		running := false
		if p != nil {
			p.mu.Lock()
			if selected == "" {
				selected = p.model.ConfigDir
			}
			running = p.Alive() && p.start.Launcher == launcher && SameAssistantProfile(p.model.ConfigDir, selected)
			held = nodekit.AssistantProfileHeld(running, p.Alive(), p.workingLocked(), p.releaseCompaction, session.busy)
			p.mu.Unlock()
		}
		// When one id has several copies, the newest is the conversation (transcriptPath).
		// A recorded profile holding no copy (a launcher switch) would make Claude answer
		// "No conversation found": resume where the newest copy is. One holding only an
		// older copy (a rollback continued the conversation elsewhere) would resume from
		// the old point and drop the later turns, so it moves too, unless:
		//   - a live process of the conversation runs in it: the next message goes to
		//     that process, and the record keeps naming the profile it writes to;
		//   - the launcher sets its own profile and would refuse the newest copy's: an
		//     older copy in that profile resumes, whichever profile was recorded, as a
		//     conflict would refuse every message. With no copy there, nothing this
		//     launcher can open holds the conversation and the conflict stays.
		// A profile whose copy is the newest, its projects/ shared through a symlink
		// included, keeps the conversation. Copies with the same modification time are
		// a tie the recorded profile keeps.
		if path := session.transcript; path != "" {
			project := filepath.Dir(path)
			projects := filepath.Dir(project)
			mine := filepath.Join(d.ConfigPath(selected), "projects", filepath.Base(project), filepath.Base(path))
			copied := selected != "" && profileFileExists(mine)
			if filepath.Base(projects) == "projects" && (!copied || !running && !HoldsNewestCopy(mine, path)) {
				newest := filepath.Dir(projects)
				// The pre-change resolution keeps the conversation when its
				// projects/ holds the transcript by real path. The path found
				// need not name it: ~/.claude/projects (or ~/.claude) may be
				// a symlink to a wrapper's profile, which is the one in use.
				legacy, err := d.Legacy(ctx, launcher)
				if err != nil {
					return "", err
				}
				if SameScopePath(projects, filepath.Join(d.ConfigPath(legacy), "projects")) {
					newest = legacy
				} else if SameScopePath(newest, filepath.Join(d.home, ".claude")) {
					// Preserve the old unset-profile global config.
					newest = "default"
				}
				own, err := ownProfile()
				if err != nil {
					return "", err
				}
				selected = newest
				if to, err := d.normalize(ctx, launcher, newest); own != "" && (err != nil || !SameAssistantProfile(to, own)) &&
					profileFileExists(filepath.Join(d.ConfigPath(own), "projects", filepath.Base(project), filepath.Base(path))) {
					// The wrapper's own profile holds an older copy: the only one it can resume. With no copy
					// there, every copy is where the wrapper cannot go, and the conflict below says so (#4310).
					selected = own
				}
			}
		}
		if selected == "" {
			var err error
			selected, err = d.Legacy(ctx, launcher)
			if err != nil {
				return "", err
			}
		}
	} else if asked != "" {
		selected = asked
	} else {
		var err error
		selected, err = d.Launcher(ctx, launcher)
		if err != nil {
			return "", err
		}
		if selected == "" {
			selected = filepath.Join(d.Root(), launcher)
		}
	}
	selected, err := d.normalize(ctx, launcher, selected)
	if err != nil {
		return "", err
	}
	// Another non-managed shell launcher's private or external profile this one is signed out of: resume where it is
	// signed in (#11694). Not for a start that names this very profile (a spawn after the send resolved it), nor for a
	// launcher with a profile of its own.
	if resume && !itself && !held {
		if pinned, err := d.normalize(ctx, launcher, asked); asked == "" || err == nil && !SameAssistantProfile(pinned, selected) {
			if own, err := ownProfile(); err == nil && own == "" {
				selected = signedIn(ctx, id, launcher, selected)
			}
		}
	}
	if resume {
		profile := d.ConfigPath(selected)
		owner := filepath.Base(profile)
		// A managed connection's private profile is not another launcher's sign-in. Refuse before stopping the old
		// process or delivering input, including a provider-only model -- except when both the profile owner and the
		// target launcher are managed API-key Claude gateways whose credentials travel purely in providerEnv and do not
		// rely on OAuth sign-in state in the profile directory. Reusing the transcript's configDir then lets
		// `claude --resume` continue the full conversation across same-protocol managed channels with zero compaction
		// or handoff while `personad launch` injects only the target channel's base URL and key in memory.
		// When the owning launcher was deleted from the managed catalog, keep isolating any profile holding OAuth
		// sign-in state on disk while allowing API-key transcripts to resume on the newly selected launcher.
		if owner != launcher && d.Private(profile) && SameScopePath(profile, filepath.Join(d.Root(), owner)) {
			if l, managed := d.managed.Catalog(owner); managed && !l.Local {
				if !d.canResumeAcrossManaged(owner, launcher, profile) {
					return "", ServiceTierRefusal(ctx, "assistant_launcher_profile_switch")
				}
			} else if ProfileHasOAuthLogin(profile) {
				return "", ServiceTierRefusal(ctx, "assistant_launcher_profile_switch")
			}
		}
	}
	if resume && asked != "" {
		explicit, err := d.normalize(ctx, launcher, asked)
		if err != nil {
			return "", err
		}
		if !SameAssistantProfile(selected, explicit) {
			return "", errors.New("config_dir cannot move an existing conversation; start a new conversation instead")
		}
	}
	// A wrapper can override a prefix assignment. Refuse a conflicting wrapper
	// rather than claim to resume one profile while actually opening another.
	own, err := ownProfile()
	if err != nil {
		return "", err
	}
	if own != "" && !SameAssistantProfile(selected, own) {
		return "", errors.New("config_dir conflicts with the launcher's own profile; restore that profile or use a compatible launcher")
	}
	return selected, nil
}

// Auth resolves the Claude profile claude.auth_status checks
// without creating directories or mutating state.
func (d Profiles) Auth(ctx context.Context, launcher, conversation, asked string, session ProfileSession, otherShell func(context.Context, string, string, string, func() bool) bool) (string, bool, error) {
	if d.scope != nil {
		scope := *d.scope
		if asked == "" || asked == "legacy" {
			return scope, false, nil
		}
		dir, err := d.normalize(ctx, launcher, asked)
		if err != nil {
			return "", false, err
		}
		if dir == "default" || !SameScopePath(dir, scope) {
			return "", false, errors.New("config_dir must stay in the node's session scope")
		}
		return scope, false, nil
	}
	itself := conversation != "" && d.ClaudeItself(conversation, launcher, session.transcript)
	own := ""
	if _, managed := d.managed.Launcher(launcher); !managed && !itself {
		raw, err := d.Launcher(ctx, launcher)
		if err != nil {
			return "", false, err
		}
		if raw != "" {
			var err error
			own, err = d.normalize(ctx, launcher, raw)
			if err != nil {
				return "", false, err
			}
		}
	}
	newProfile := func() (string, error) {
		sel := asked
		if sel == "" {
			if own != "" {
				return own, nil
			}
			var err error
			sel, err = d.Launcher(ctx, launcher)
			if err != nil {
				return "", err
			}
			if sel == "" {
				sel = filepath.Join(d.Root(), launcher)
			}
		}
		sel, err := d.normalize(ctx, launcher, sel)
		if err != nil {
			return "", err
		}
		if own != "" && !SameAssistantProfile(sel, own) {
			return "", errors.New("config_dir conflicts with the launcher's own profile; restore that profile or use a compatible launcher")
		}
		return sel, nil
	}
	if own != "" {
		sel, err := newProfile()
		return sel, false, err
	}
	selected := ""
	if conversation != "" {
		selected = session.selected
		p := session.process
		running := false
		if p != nil {
			p.mu.Lock()
			if selected == "" {
				selected = p.model.ConfigDir
			}
			running = p.Alive() && p.start.Launcher == launcher && SameAssistantProfile(p.model.ConfigDir, selected)
			p.mu.Unlock()
		}
		if path := session.transcript; path != "" && filepath.Base(path) == conversation+".jsonl" {
			project := filepath.Dir(path)
			projects := filepath.Dir(project)
			mine := filepath.Join(d.ConfigPath(selected), "projects", filepath.Base(project), filepath.Base(path))
			copied := selected != "" && profileFileExists(mine)
			if filepath.Base(projects) == "projects" && (!copied || !running && !HoldsNewestCopy(mine, path)) {
				newest := filepath.Dir(projects)
				st, lerr := os.Lstat(projects)
				if !d.Private(newest) || (lerr == nil && st.Mode()&os.ModeSymlink != 0) {
					legacy, err := d.Legacy(ctx, launcher)
					if err != nil {
						return "", false, err
					}
					if SameScopePath(projects, filepath.Join(d.ConfigPath(legacy), "projects")) {
						newest = legacy
					} else if SameScopePath(newest, filepath.Join(d.home, ".claude")) {
						newest = "default"
					}
				}
				selected = newest
			}
		}
	}
	if selected == "" {
		sel, err := newProfile()
		return sel, false, err
	}
	selected, err := d.normalize(ctx, launcher, selected)
	if err != nil {
		return "", false, err
	}
	if selected != "default" {
		profile := d.ConfigPath(selected)
		owner := filepath.Base(profile)
		if owner != launcher && d.Private(profile) && SameScopePath(profile, filepath.Join(d.Root(), owner)) {
			sel, err := newProfile()
			return sel, false, err
		}
		if l, managed := d.managed.Launcher(launcher); (!managed || l.Local) && otherShell(ctx, conversation, launcher, selected, nil) {
			sel, err := newProfile()
			return sel, false, err
		}
	}
	return selected, itself, nil
}

// Launcher resolves the CLAUDE_CONFIG_DIR a launcher itself
// sets, as seen from its managed provider env or the probe.
func (d Profiles) Launcher(ctx context.Context, launcher string) (string, error) {
	own, _, err := d.launcher(ctx, launcher)
	return own, err
}

// Keep the shell environment from this same probe for legacy selection.
func (d Profiles) launcher(ctx context.Context, launcher string) (string, map[string]string, error) {
	if proto.IsExternalLauncher(launcher) {
		return "", nil, nil
	}
	p, err := d.probe(ctx, launcher)
	if err != nil {
		return "", nil, err
	}
	dir, set := p.Env["CLAUDE_CONFIG_DIR"]
	if !set || launcher == "claude" && d.start != nil && proto.ExpandHome(*d.start, d.home) == dir {
		return "", p.Shell, nil
	}
	if dir == "" {
		dir = "default"
	}
	return dir, p.Shell, nil
}

// Legacy resolves the pre-change profile for an unrecorded
// session or an explicit "legacy" request.
func (d Profiles) Legacy(ctx context.Context, launcher string) (string, error) {
	own, started, err := d.launcher(ctx, launcher)
	if err != nil || own != "" {
		return own, err
	}
	if launcher == "claude" {
		if d.start != nil && *d.start != "" {
			return proto.ExpandHome(*d.start, d.home), nil
		}
	}
	// Neither names one: the login shell's, as this start's launcher probe saw it, else the kept shell probe's.
	dir, err := nodekit.LegacyShellConfigDir(ctx, started, func(ctx context.Context) (map[string]string, error) {
		p, err := d.probe(ctx, "")
		return p.Shell, err
	}, os.Getenv("CLAUDE_CONFIG_DIR"))
	if err != nil {
		return "", err
	}
	if dir == "" {
		return "default", nil
	}
	return proto.ExpandHome(dir, d.home), nil
}

// ClaudeItself reports whether conversation id, resumed on launcher, runs
// Claude Code's executable itself rather than a launcher alias or function.
func (d Profiles) ClaudeItself(id, launcher, transcript string) bool {
	if id == "" || launcher != "claude" {
		return false
	}
	if d.scope != nil {
		return false
	}
	if _, managed := d.managed.Launcher(launcher); managed {
		return false
	}
	return StartedOnAgentSDK(transcript, claude.ReadFirstEntrypoint, claude.FirstEntrypointReach)
}

// canResumeAcrossManaged reports whether target launcher may
// resume a conversation whose transcript lives in owner's private profile.
func (d Profiles) canResumeAcrossManaged(owner, launcher, profile string) bool {
	target, ok := d.managed.Launcher(launcher)
	if !ok || target.Withheld || !IsManagedAPIKeyClaude(target, modelswitch.ProviderEnv) {
		return false
	}
	if ownerFull, ok := d.managed.Launcher(owner); ok && !ownerFull.Withheld {
		return IsManagedAPIKeyClaude(ownerFull, modelswitch.ProviderEnv) && !ProfileHasOAuthLogin(profile)
	}
	ownerCat, ok := d.managed.Catalog(owner)
	if !ok || ownerCat.AgentType() != "claude" || !ownerCat.MessagesBase() || strings.TrimSpace(ownerCat.BaseURL) == "" {
		return false
	}
	return !ProfileHasOAuthLogin(profile)
}
