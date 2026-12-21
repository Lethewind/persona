package node

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// agy's folder-trust dialog (#11424). In a folder it has not trusted yet (a new worktree, which task_plan makes by
// default), the Antigravity CLI first asks
//
//	Do you trust the contents of this project?
//	> Yes, I trust this folder
//	  No, exit
//
// and nothing reaches its input box until someone answers. Persona answers it for the folder the start chose, as
// Claude's start (claudeready.go trustKeys) and Codex's (codex_start.go codexTrustKeys: "the folder is trusted, they
// chose it") do. screen.ParseDialog reads the dialog (#10778); its unnumbered `>` list carries each option's keys.

// agyTrustWait bounds how long a start watches agy's pane for the dialog before the first message goes in; agyInitWait
// bounds how long it waits after the skeleton input box appears for herdr to stop reporting status unknown while agy
// finishes loading its model and start notices; agyTrustPoll is how often it looks (variables for tests). Past the
// bound the start goes on: the first-message check (workagent_first.go) flags a message it cannot confirm.
var (
	agyTrustWait = 15 * time.Second
	agyInitWait  = 8 * time.Second
	agyTrustPoll = 300 * time.Millisecond
)

// agyWelcomeGrace lets a transient first-run screen clear before the node acts on it (#19638). With no
// settings.json yet, agy also paints that screen for a moment while it loads its keyring sign-in, then draws its input
// box by itself (about half a second on a slow CPU), so one look at it proves nothing. A variable for tests.
var agyWelcomeGrace = 5 * time.Second

// agyNoticeDismiss is the line under a notice agy draws above its input box on start, which holds the keyboard.
const agyNoticeDismiss = "esc to dismiss"

// agyStartNotice reports whether screen text shows an agy start notice waiting for Esc.
func agyStartNotice(text string) bool {
	return strings.Contains(strings.ToLower(text), agyNoticeDismiss)
}

func agyInputReady(text string) bool { return panebind.InputReady(text) }

// agyTrustFolder answers agy's trust dialog in pane, if one shows, before the start types its first message. It returns
// once the input box is drawn with no dialog and herdr no longer reports status unknown, bounded by agyInitWait
// and agyTrustWait. herdr can report the process before agy takes the terminal, and agy can draw its input box before
// it finishes loading its model, mode and notices (#11437, #11345). A start notice over the box gets one Esc first.
func (n *Node) agyTrustFolder(ctx context.Context, pane string, exited *paneStartExit, welcome *agyWelcomeWatch) error {
	deadline := time.Now().Add(agyTrustWait)
	var initDeadline time.Time
	answered := "" // the dialog screen last answered: the same screen is not answered twice
	dismissed := false
	for {
		text, err := n.readPane(ctx, pane, "visible", 40)
		if err == nil {
			if err := n.checkAgyStartup(ctx, pane, text, exited, welcome); err != nil {
				return err
			}
			if keys := panebind.TrustKeys(text); keys != nil {
				initDeadline = time.Time{}
				if text != answered {
					if err := n.sendKeys(ctx, pane, keys...); err != nil {
						return err
					}
					log.Printf("agy start in pane %s: trusted the folder the start chose (#11424)", pane)
					answered = text
				}
			} else if !screen.Choosing(text) && agyInputReady(text) {
				// A notice agy shows over its input box on start ("Auto is now the default agent mode … esc to
				// dismiss", 1.5.13+) swallows typed input until it is dismissed (#11437): Esc once, then the box.
				if !dismissed && agyStartNotice(text) {
					if err := n.sendKeys(ctx, pane, "escape"); err != nil {
						return err
					}
					log.Printf("agy start in pane %s: dismissed agy's start notice before the first message (#11437)", pane)
					dismissed = true
				} else {
					a, aerr := n.paneAgent(ctx, pane)
					if aerr != nil || a == nil || a.Agent != agyAgent || a.AgentStatus != proto.StatusUnknown {
						return nil
					}
					if initDeadline.IsZero() {
						initDeadline = time.Now().Add(agyInitWait)
					}
					if !time.Now().Before(initDeadline) {
						return nil
					}
				}
			}
		}
		if time.Now().After(deadline) {
			if (welcome.confirmed || !welcome.since.IsZero()) && (err != nil || !agyInputReady(text) || screen.Choosing(text)) {
				return errAgySetup
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(agyTrustPoll):
		}
	}
}

// One start can see the same welcome screen before and after the host registers the process.
type agyWelcomeWatch struct {
	since     time.Time
	confirmed bool
}

var errAgySetup = errors.New("Antigravity CLI is waiting for first-run setup. Run agy in a terminal on this computer to finish setup.")

func agyEligibilityRefusal(ctx context.Context) error {
	return refusal(notDelivered, i18n.T(i18n.From(ctx), "rpc-errors.agy_eligibility"), map[string]any{
		"reason": "agy_eligibility", "retryable": false,
	})
}

func (n *Node) checkAgyStartup(ctx context.Context, pane, text string, exited *paneStartExit, welcome *agyWelcomeWatch) error {
	if panebind.EligibilityFailed(text) {
		return agyEligibilityRefusal(ctx)
	}
	if reason := startupErrorLine(text, "CLI error:", "error: invalid model selection", "Error: invalid model selection",
		"Error: Antigravity", "Invalid effort:", "Unknown model:"); reason != "" {
		return errors.New(reason)
	}
	ready := agyInputReady(text) && !screen.Choosing(text)
	palette := strings.Contains(text, "Welcome to Antigravity CLI") && strings.Contains(text, "Choose your color scheme")
	signedOut := strings.Contains(text, "Welcome to the Antigravity CLI. You are currently not signed in.")
	if ready || (!palette && !signedOut) {
		welcome.since = time.Time{}
	} else if welcome.since.IsZero() {
		welcome.since = time.Now()
	} else if time.Since(welcome.since) >= agyWelcomeGrace {
		if welcome.confirmed {
			return errAgySetup
		}
		if !palette || !panebind.ColorPicker(text) {
			// A sign-in in progress or an incomplete paint can take longer than the initial grace.
			if time.Since(welcome.since) >= agyTrustWait {
				return errAgySetup
			}
			return exited.check(ctx, n, pane, "Antigravity", text)
		}
		// Auth can replace a transient welcome page between polls. Recheck the actual choice before pressing a key.
		current, err := n.readPane(ctx, pane, "visible", 40)
		welcome.since = time.Time{}
		if err != nil || !strings.Contains(current, "Welcome to Antigravity CLI") || !panebind.ColorPicker(current) {
			return nil
		}
		welcome.confirmed = true
		return n.sendKeys(ctx, pane, "enter")
	}
	return exited.check(ctx, n, pane, "Antigravity", text)
}

// agyClearOverlay clears a late-arriving trust dialog or start notice before confirmWorkFirst retypes a dropped first
// message (#11345). It sends the needed keys once and polls until the overlay clears or agyTrustWait expires.
func (n *Node) agyClearOverlay(ctx context.Context, pane, text string) error {
	if keys := panebind.TrustKeys(text); keys != nil {
		if err := n.sendKeys(ctx, pane, keys...); err != nil {
			return err
		}
		log.Printf("agy retry in pane %s: trusted the folder before retrying the first message (#11345)", pane)
		return n.agyWaitOverlayGone(ctx, pane, true)
	}
	if agyStartNotice(text) {
		if err := n.sendKeys(ctx, pane, "escape"); err != nil {
			return err
		}
		log.Printf("agy retry in pane %s: dismissed late start notice before retrying the first message (#11345)", pane)
		return n.agyWaitOverlayGone(ctx, pane, false)
	}
	return nil
}

var errAgyEligibility = errors.New("Antigravity eligibility check failed")

func (n *Node) agyWaitOverlayGone(ctx context.Context, pane string, waitReady bool) error {
	deadline := time.Now().Add(agyTrustWait)
	for {
		if time.Now().After(deadline) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(agyTrustPoll):
		}
		text, err := n.readPane(ctx, pane, "visible", 40)
		if err != nil {
			continue
		}
		if panebind.EligibilityFailed(text) {
			return errAgyEligibility
		}
		if panebind.TrustKeys(text) != nil || agyStartNotice(text) {
			continue
		}
		if !waitReady || (!screen.Choosing(text) && agyInputReady(text)) {
			return nil
		}
	}
}
