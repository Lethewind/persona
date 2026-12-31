package node

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
)

// Resuming a conversation where its launcher is signed in (#11694).
//
// A conversation resumes where its newest transcript copy is (Profiles.Select). Switching from another
// non-managed shell launcher's private profile (<data dir>/profiles/<other>) or external CLAUDE_CONFIG_DIR (such as
// ~/.claude-gpt) to plain claude copies the transcript and its directory to the first signed-in candidate (Persona's
// own profile, then legacyAssistantProfile) and resumes there, keeping the original. Scoped nodes, user-owned
// directories, managed connections (#10453), arbitrary unowned config_dir values, and held live processes stay put.
// Core pure predicates and atomic transcript copying live in internal/node/nodekit/resume_signin.go.

const (
	resumeSignedInKeep = 10 * time.Minute
	resumeOtherKeep    = time.Minute
)

// resumeSignInCache: the sign-in state of a launcher in a profile, as last asked (profileSignIn).
type resumeSignInCache struct {
	mu   sync.Mutex
	seen map[[2]string]resumeSignInAnswer
}

type resumeSignInAnswer struct {
	state string
	at    time.Time
}

// signedInResume is the profile conversation id resumes in on launcher (one that sets no profile of its own), given
// selected, the profile Profiles.Select resolved (normalized).
func (n *Node) signedInResume(ctx context.Context, id, launcher, selected string) string {
	if n.sessionScope != nil || selected == "default" {
		return selected
	}
	if n.gatewayManaged(launcher) {
		return selected
	}
	profile := n.profiles().ConfigPath(selected)
	newest := n.transcriptPath(id)
	if newest == "" || filepath.Base(newest) != id+".jsonl" {
		return selected
	}
	project := filepath.Base(filepath.Dir(newest))
	src := filepath.Join(profile, "projects", project, id+".jsonl")
	if !nodeassistant.HoldsNewestCopy(src, newest) {
		return selected
	}
	signedOut := func() bool {
		return n.profileSignIn(ctx, launcher, selected) == proto.ClaudeNotLoggedIn
	}
	if !n.isOtherShellLauncherProfile(ctx, id, launcher, selected, signedOut) || !signedOut() {
		return selected
	}
	for _, to := range n.signInCandidates(ctx, launcher, selected) {
		if n.profileSignIn(ctx, launcher, to) != proto.ClaudeLoggedIn {
			continue
		}
		dst := filepath.Join(n.profiles().ConfigPath(to), "projects", project)
		if err := nodekit.CopyClaudeConversation(filepath.Dir(src), dst, id); err != nil {
			n.logf("assistant %s: %s is signed out of %s and signed in to %s, but the transcript could not be copied there: %v",
				short(id), launcher, profile, n.profiles().ConfigPath(to), err)
			return selected
		}
		n.localTranscripts.Paths().SetNow(id, filepath.Join(dst, id+".jsonl"))
		n.logf("assistant %s: %s is signed out of %s: resumes in %s, where it is signed in (transcript copied)",
			short(id), launcher, profile, n.profiles().ConfigPath(to))
		return to
	}
	return selected
}

func (n *Node) isManagedCustomProfile(profile string) bool {
	if profile == "" {
		return false
	}
	entries := make([]proto.ManagedLauncher, 0)
	for _, l := range n.managed.Entries() {
		if l.Local {
			continue // its directory is a sign-in of the computer's, as a shell launcher's is
		}
		entries = append(entries, l)
	}
	return nodekit.IsManagedCustomClaudeProfile(profile, entries, func(l proto.ManagedLauncher) string {
		return shellcmd.LiteralPath(providerEnv(l, "", "", false)["CLAUDE_CONFIG_DIR"], n.home)
	}, nodeassistant.SameScopePath)
}

func (n *Node) isOtherShellLauncherProfile(ctx context.Context, id, launcher, selected string, probeFunctions func() bool) bool {
	profile := n.profiles().ConfigPath(selected)
	recordedLauncher := ""
	if n.state != nil && id != "" {
		if st, ok := n.state.Get(id); ok {
			recordedLauncher = st.Launcher()
		}
	}
	return nodekit.IsOtherShellLauncherProfile(
		n.home, n.profiles().Root(), launcher, selected, profile, n.profiles().Private(profile),
		n.claudeDirsOwner().DefaultDir(), n.profiles().UserDir(), recordedLauncher,
		func() (string, error) { return n.profiles().Legacy(ctx, launcher) },
		nodeassistant.SameScopePath, sessionScopeWithin, nodeassistant.SameAssistantProfile, n.profiles().ConfigPath,
		func(name string) bool { l, ok := n.managed.Catalog(name); return ok && !l.Local },
		isDesktopLauncher, n.isManagedCustomProfile,
		func(name string) (string, error) { return n.profiles().Launcher(ctx, name) },
		func() ([]proto.Launcher, error) { return n.shellLaunchers(ctx) },
		probeFunctions,
	)
}

func (n *Node) signInCandidates(ctx context.Context, launcher, selected string) []string {
	legacy, err := n.profiles().Legacy(ctx, launcher)
	if err != nil {
		legacy = ""
	}
	return nodekit.SignInCandidates(n.home, n.profiles().Root(), launcher, selected, legacy, nodeassistant.SameAssistantProfile, dirExists)
}

// profileSignIn is Claude Code's sign-in state for launcher in profile selected (proto.ClaudeLoggedIn,
// ClaudeNotLoggedIn or ClaudeAuthUnknown), kept for a while (resumeSignedInKeep, resumeOtherKeep).
func (n *Node) profileSignIn(ctx context.Context, launcher, selected string) string {
	key := [2]string{launcher, n.profiles().ConfigPath(selected)}
	c := &n.assistantState.resumeSignIn
	c.mu.Lock()
	if a, ok := c.seen[key]; ok {
		keep := resumeOtherKeep
		if a.state == proto.ClaudeLoggedIn {
			keep = resumeSignedInKeep
		}
		if time.Since(a.at) < keep {
			c.mu.Unlock()
			return a.state
		}
	}
	c.mu.Unlock()
	state := proto.ClaudeAuthUnknown
	if st, err := n.claudeAuthStatusProfile(ctx, launcher, selected); err == nil && st.State != "" {
		state = st.State
	}
	c.mu.Lock()
	if c.seen == nil {
		c.seen = map[[2]string]resumeSignInAnswer{}
	}
	c.seen[key] = resumeSignInAnswer{state: state, at: time.Now()}
	c.mu.Unlock()
	return state
}
