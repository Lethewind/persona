//go:build !node_shard || node_larkgate

package node

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/proto"
)

func newDownloadPolicyTestNode(t *testing.T, policy proto.CommandGatePolicy, mode string) (*Node, *fakeHub, string, string) {
	t.Helper()
	home := t.TempDir()
	work := filepath.Join(home, "work")
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "Downloads"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := olCfg()
	cfg.CLI = &proto.LarkCLI{Bin: "/nonexistent/lark-cli"}
	cfg.Policy = policy
	n, fh := readCardBypassNode(t, cfg)
	n.home = home
	n.dir = filepath.Join(home, ".persona")
	n.persistModes(testThread, mode, "")
	n.larkRisks = map[string]string{
		"\x00im +messages-resources-download": "write",
		"\x00im +messages-send":               "write",
		"\x00im +chat-messages-list":          "read",
	}
	return n, fh, home, work
}

func TestLarkDownloadPolicyMatrix(t *testing.T) {
	needsLarkGate(t)
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires Unix path ownership and permission checks")
	}

	const dl = `lark-cli im +messages-resources-download --message-id om_1 --file-key img_1 --type image`

	t.Run("default disabled keeps strict behavior", func(t *testing.T) {
		for _, mode := range []string{proto.ModeDefault, proto.ModeBypass} {
			for _, out := range []string{
				"/tmp/persona-test-disabled-image.png",
				"~/Downloads/report.pdf",
				"./artifacts/img.png",
			} {
				n, fh, _, work := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: false}, mode)
				res, err := n.larkCheckOutcome(context.Background(), testThread, work, dl+" --output "+out,
					proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				if mode == proto.ModeBypass { // Full access lets the download through without a card (#25228)
					if res.decision != "allow" || len(fh.interactions()) != 0 {
						t.Fatalf("mode=%s out=%s: decision=%q cards=%d, want allow without card", mode, out, res.decision, len(fh.interactions()))
					}
					continue
				}
				if res.decision == "allow" || len(fh.interactions()) != 1 {
					t.Fatalf("mode=%s out=%s: decision=%q cards=%d, want card when disabled", mode, out, res.decision, len(fh.interactions()))
				}
			}
		}
	})

	t.Run("enabled allows ordinary local paths without card", func(t *testing.T) {
		for _, mode := range []string{proto.ModeDefault, proto.ModeBypass} {
			n, fh, home, work := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, mode)
			tmpSubdir := t.TempDir()
			_ = os.Chmod(tmpSubdir, 0o700)
			existingRegular := filepath.Join(tmpSubdir, "existing.png")
			if err := os.WriteFile(existingRegular, []byte("ok"), 0o600); err != nil {
				t.Fatal(err)
			}
			tmpDirect := filepath.Join("/tmp", "persona-dl-test-"+filepath.Base(tmpSubdir)+".png")
			t.Cleanup(func() { _ = os.Remove(tmpDirect) })

			for _, cmd := range []string{
				dl + " --output " + tmpDirect,
				dl + " --output " + existingRegular,
				dl + " --output ~/Downloads/report.pdf",
				dl + " --output ./artifacts/img.png",
				"mkdir -p ./artifacts && " + dl + " --output ./artifacts/img2.png",
				// Existing default-safe path inside ~/.persona/lark-read must remain allowed (superset).
				"cd " + filepath.Join(home, ".persona", "lark-read", "om_1") + " && " + dl + " --output lark-im-resources/img_1.png",
			} {
				before := len(fh.interactions())
				res, err := n.larkCheckOutcome(context.Background(), testThread, work, cmd,
					proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				if mode == proto.ModeBypass && res.decision != "allow" {
					t.Fatalf("mode=%s cmd=%q: decision=%q reason=%q, want allow", mode, cmd, res.decision, res.reason)
				}
				if len(fh.interactions()) != before {
					t.Fatalf("mode=%s cmd=%q raised unexpected card: %+v", mode, cmd, fh.interactions()[before:])
				}
			}
		}
	})

	t.Run("hard redline 2 denies lark-cli config paths even when enabled", func(t *testing.T) {
		n, fh, _, work := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)
		for _, out := range []string{"~/.lark-cli/config.json", "~/.config/lark-cli/x"} {
			res, err := n.larkCheckOutcome(context.Background(), testThread, work, dl+" --output "+out,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			if res.decision != "deny" || len(fh.interactions()) != 0 {
				t.Fatalf("out=%s: decision=%q cards=%d, want hard DENY", out, res.decision, len(fh.interactions()))
			}
		}
	})

	t.Run("rejects traversal, credentials, shell startup, dual output, symlinks, variables, unknown flags, missing output, dir changes, and mixed sends", func(t *testing.T) {
		// Default mode: Full access would let even these downloads through without a card (#25228).
		n, fh, home, work := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeDefault)

		// Set up symlink escape fixtures and filesystem hazard fixtures.
		sshDir := filepath.Join(home, ".ssh")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			t.Fatal(err)
		}
		bashrc := filepath.Join(home, ".bashrc")
		if err := os.WriteFile(bashrc, []byte("# rc\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		tmpBase := t.TempDir()
		symlinkDirToSSH := filepath.Join(tmpBase, "okdir")
		if err := os.Symlink(sshDir, symlinkDirToSSH); err != nil {
			t.Fatal(err)
		}
		symlinkFileToRC := filepath.Join(tmpBase, "link.png")
		if err := os.Symlink(bashrc, symlinkFileToRC); err != nil {
			t.Fatal(err)
		}
		danglingSymlink := filepath.Join(tmpBase, "dangling.png")
		if err := os.Symlink(filepath.Join(home, ".zshrc"), danglingSymlink); err != nil {
			t.Fatal(err)
		}
		danglingDirLink := filepath.Join(home, "Downloads", "dangling_dir")
		if err := os.Symlink(filepath.Join(home, ".nonexistent_target"), danglingDirLink); err != nil {
			t.Fatal(err)
		}
		homeLinkToSSH := filepath.Join(home, "Downloads", "to_ssh")
		if err := os.Symlink(sshDir, homeLinkToSSH); err != nil {
			t.Fatal(err)
		}
		worldWritableDir := filepath.Join(tmpBase, "world_writable")
		if err := os.MkdirAll(worldWritableDir, 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(worldWritableDir, 0o777); err != nil {
			t.Fatal(err)
		}
		existingDirTarget := filepath.Join(tmpBase, "adir")
		if err := os.MkdirAll(existingDirTarget, 0o700); err != nil {
			t.Fatal(err)
		}

		cases := []struct {
			name string
			cmd  string
		}{
			// Traversal
			{"dotdot absolute", dl + " --output /tmp/a/../../etc/cron.d/pwn"},
			{"dotdot relative", dl + " --output ../outside.png"},
			// Other credentials / state
			{"ssh authorized_keys", dl + " --output ~/.ssh/authorized_keys"},
			{"persona hub.json", dl + " --output ~/.persona/hub.json"},
			{"claude settings", dl + " --output ~/.claude/settings.json"},
			{"dotenv", dl + " --output ./.env"},
			{"gemini oauth token", dl + " --output ~/.gemini/antigravity-cli/antigravity-oauth-token"},
			// Shell RC / config / system dirs
			{"zshrc", dl + " --output ~/.zshrc"},
			{"bashrc", dl + " --output ~/.bashrc"},
			{"local bin git", dl + " --output ~/.local/bin/git"},
			{"dotconfig", dl + " --output ~/.config/git/config"},
			{"etc hosts", dl + " --output /etc/hosts"},
			{"usr bin", dl + " --output /usr/local/bin/helper"},
			// Dual --output (pflag last-wins)
			{"dual output second unsafe", dl + " --output " + filepath.Join(tmpBase, "ok.png") + " --output ~/.ssh/id_rsa"},
			{"dual output first unsafe", dl + " --output ~/.ssh/id_rsa --output " + filepath.Join(tmpBase, "ok.png")},
			// Symlink escapes and filesystem target hazards
			{"tmp symlink dir to ssh", dl + " --output " + filepath.Join(symlinkDirToSSH, "authorized_keys")},
			{"home symlink dir to ssh", dl + " --output " + filepath.Join(homeLinkToSSH, "authorized_keys")},
			{"symlink file to bashrc", dl + " --output " + symlinkFileToRC},
			{"dangling symlink file", dl + " --output " + danglingSymlink},
			{"dangling symlink ancestor", dl + " --output " + filepath.Join(danglingDirLink, "out.png")},
			{"world writable tmp subdir", dl + " --output " + filepath.Join(worldWritableDir, "out.png")},
			{"existing directory target", dl + " --output " + existingDirTarget},
			// Directory change before relative path
			{"cd before relative output", "cd ~/.ssh && " + dl + " --output authorized_keys"},
			// Variables / wildcards / file URI / ~otheruser / trailing slash
			{"quoted var", dl + ` --output "$OUT"`},
			{"unquoted var", dl + ` --output $OUT`},
			{"wildcard", dl + ` --output /tmp/img*.png`},
			{"file uri", dl + ` --output file:///tmp/a.png`},
			{"other user home", dl + ` --output ~other/a.png`},
			{"trailing slash", dl + " --output " + filepath.Join(tmpBase, "dir") + "/"},
			// Unknown flags
			{"short -o flag", dl + " -o " + filepath.Join(tmpBase, "a.png")},
			{"unknown flag", dl + " --unknown " + filepath.Join(tmpBase, "a.png")},
			// Missing --output
			{"missing output", `lark-cli im +messages-resources-download --message-id om_1 --file-key f_1 --type file`},
			// Remote ssh
			{"ssh remote download", `ssh host.example '` + dl + ` --output /tmp/a.png'`},
			// Mixed with outward write (Hard Redline 1)
			{"mixed with send", dl + " --output " + filepath.Join(tmpBase, "a.png") + ` && lark-cli im +messages-send --chat-id oc_1 --text hi`},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				before := len(fh.interactions())
				res, err := n.larkCheckOutcome(context.Background(), testThread, work, tc.cmd,
					proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
				if err != nil {
					t.Fatal(err)
				}
				if res.decision == "allow" {
					t.Fatalf("%s (%q) was allowed without card; want card or deny", tc.name, tc.cmd)
				}
				if len(fh.interactions()) == before && res.decision != "deny" {
					t.Fatalf("%s (%q): decision=%q with no card", tc.name, tc.cmd, res.decision)
				}
			})
		}
	})

	t.Run("scope boundaries block relaxed download for space, inbox, guest, and remote runtime", func(t *testing.T) {
		tmpTarget := filepath.Join(t.TempDir(), "scoped.png")
		cmd := dl + " --output " + tmpTarget

		// 1. Space session (inSpace)
		nSpace, fhSpace, homeSpace, _ := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)
		spaceDir := filepath.Join(homeSpace, ".persona", "health")
		if err := os.MkdirAll(spaceDir, 0o700); err != nil {
			t.Fatal(err)
		}
		res, err := nSpace.larkCheckOutcome(context.Background(), testThread, spaceDir, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision == "allow" || len(fhSpace.interactions()) != 1 {
			t.Fatalf("space session: decision=%q cards=%d err=%v, want card", res.decision, len(fhSpace.interactions()), err)
		}

		// 2. origin:inbox session -> DENY (Hard Redline 3)
		nInbox, fhInbox, _, workInbox := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeDefault)
		nInbox.processes.Session(testThread).origin = originInbox
		res, err = nInbox.larkCheckOutcome(context.Background(), testThread, workInbox, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision != "deny" || len(fhInbox.interactions()) != 0 {
			t.Fatalf("inbox session: decision=%q cards=%d err=%v, want DENY", res.decision, len(fhInbox.interactions()), err)
		}

		// 3. Guest session -> card
		nGuest, fhGuest, _, workGuest := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)
		stGuest, _ := nGuest.state.get(testThread)
		stGuest.Guest = []string{"kb_search"}
		nGuest.state.put(testThread, stGuest)
		res, err = nGuest.larkCheckOutcome(context.Background(), testThread, workGuest, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision == "allow" || len(fhGuest.interactions()) != 1 {
			t.Fatalf("guest session: decision=%q cards=%d err=%v, want card", res.decision, len(fhGuest.interactions()), err)
		}

		// 4. Remote runtime session -> card
		nRemote, fhRemote, _, workRemote := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)
		nRemote.gates().markRemote(testThread)
		res, err = nRemote.larkCheckOutcome(context.Background(), testThread, workRemote, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision == "allow" || len(fhRemote.interactions()) != 1 {
			t.Fatalf("remote runtime session: decision=%q cards=%d err=%v, want card", res.decision, len(fhRemote.interactions()), err)
		}
	})

	t.Run("hard redline 4 keeps explicit deny and confirm rules", func(t *testing.T) {
		tmpTarget := filepath.Join(t.TempDir(), "ruled.png")
		cmd := dl + " --output " + tmpTarget

		nDeny, fhDeny, _, workDeny := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)
		nDeny.editPolicy(func(c *proto.AssistantLark) {
			c.Rules = []proto.LarkRule{{Method: "CLI", Path: "/im/+messages-resources-download", Action: "deny"}}
		})
		res, err := nDeny.larkCheckOutcome(context.Background(), testThread, workDeny, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision != "deny" || len(fhDeny.interactions()) != 0 {
			t.Fatalf("explicit deny rule: decision=%q cards=%d err=%v", res.decision, len(fhDeny.interactions()), err)
		}

		nConfirm, fhConfirm, _, workConfirm := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeDefault)
		nConfirm.editPolicy(func(c *proto.AssistantLark) {
			c.Rules = []proto.LarkRule{{Method: "CLI", Path: "/im/+messages-resources-download", Action: "confirm"}}
		})
		res, err = nConfirm.larkCheckOutcome(context.Background(), testThread, workConfirm, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision == "allow" || len(fhConfirm.interactions()) != 1 {
			t.Fatalf("explicit confirm rule: decision=%q cards=%d err=%v", res.decision, len(fhConfirm.interactions()), err)
		}
	})

	t.Run("node invalidation fails closed and zeroes effective policy", func(t *testing.T) {
		tmpTarget := filepath.Join(t.TempDir(), "invalidated.png")
		cmd := dl + " --output " + tmpTarget

		n, fh, _, work := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeBypass)
		// Disconnect peer so assistantLark does not refresh from fakeHub.
		n.peer = nil
		if _, err := n.invalidateAssistantLark(context.Background(), buswire.None{}); err != nil {
			t.Fatal(err)
		}
		if !n.policyConfig().Policy.IsZero() {
			t.Fatalf("invalidated cache did not zero Policy: %+v", n.policyConfig().Policy)
		}
		res, err := n.larkCheckOutcome(context.Background(), testThread, work, cmd,
			proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
		if err != nil || res.decision != "deny" || len(fh.interactions()) != 0 {
			t.Fatalf("invalidated node: decision=%q cards=%d err=%v, want fail-closed deny", res.decision, len(fh.interactions()), err)
		}
	})
}

// TestLarkDownloadCaseFoldedStartupPathsViaNode keeps the *Node gate outcome
// coverage for case-folded startup/LaunchAgents output paths. The pure path
// predicates live in internal/node/larkgate's relocated
// TestLarkDownloadTargetHardening table (W10-1d2).
func TestLarkDownloadCaseFoldedStartupPathsViaNode(t *testing.T) {
	needsLarkGate(t)
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires Unix path ownership and permission checks")
	}
	const dl = `lark-cli im +messages-resources-download --message-id om_1 --file-key img_1 --type image`
	n, fh, _, work := newDownloadPolicyTestNode(t, proto.CommandGatePolicy{AllowLocalDownloadPaths: true}, proto.ModeDefault)
	for _, tc := range []struct {
		name string
		out  string
	}{
		{"upper .CONFIG", "~/.CONFIG/git/config"},
		{"mixed .Config", "~/.Config/app/settings.json"},
		{"upper .LOCAL/bin", "~/.LOCAL/bin/git"},
		{"mixed .local/BIN", "~/.local/BIN/git"},
		{"upper .LOCAL/BIN", "~/.LOCAL/BIN/tool"},
		{"macOS LaunchAgents", "~/Library/LaunchAgents/com.example.agent.plist"},
		{"lowercase launchagents", "~/library/launchagents/com.example.agent.plist"},
		{"upper LIBRARY LaunchAgents", "~/LIBRARY/LaunchAgents/com.example.agent.plist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := len(fh.interactions())
			res, err := n.larkCheckOutcome(context.Background(), testThread, work, dl+" --output "+tc.out,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			if res.decision == "allow" {
				t.Fatalf("%s (%s) was auto-allowed; want confirm or deny", tc.name, tc.out)
			}
			if len(fh.interactions()) == before && res.decision != "deny" {
				t.Fatalf("%s (%s): decision=%q with no card", tc.name, tc.out, res.decision)
			}
		})
	}
}
