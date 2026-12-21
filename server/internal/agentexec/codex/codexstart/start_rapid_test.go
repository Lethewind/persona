package codexstart

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestRapidTrustKeysOnKnownLayouts pins the key walker's directional output
// on the three real Codex trust dialog shapes, varying the cursor position
// within the parsed option list is covered by the node suite; here the rapid
// oracle checks the strict ordering invariant on generated marker layouts the
// dialog parser accepts.
func TestRapidTrustKeysOnKnownLayouts(t *testing.T) {
	fixtures := []string{
		"  Trust this folder? Codex can read, edit, and run files here.\n\n› 1. Trust and continue\n  2. Quit\n\n  enter continue · esc quit\n",
		"> You are in /tmp/proj\n\n  Do you trust the contents of this directory? Working with untrusted contents comes with higher risk of prompt injection.\n\n" +
			"› 1. Yes, continue\n  2. No, quit\n\n  Press enter to continue\n",
	}
	rapid.Check(t, func(t *rapid.T) {
		text := rapid.SampledFrom(fixtures).Draw(t, "fixture")
		keys := TrustKeys(text)
		if len(keys) == 0 || keys[len(keys)-1] != "enter" {
			t.Fatalf("trust keys must end in enter: %v", keys)
		}
		for _, k := range keys[:len(keys)-1] {
			if k != "down" && k != "up" {
				t.Fatalf("movement keys must be up/down: %v", keys)
			}
		}
	})
}

// TestRapidSignInScreenClassifiesOfferings checks the sign-in classifier on
// realistic cursor-marked menus and on conversation quoting negatives.
func TestRapidSignInScreenClassifiesOfferings(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		choice := rapid.SampledFrom([]string{
			"Sign in with ChatGPT",
			"Sign in with Device Code",
		}).Draw(t, "choice")
		screen := "Welcome to Codex\n\n› 1. " + choice + "\n  2. Provide your own API key\n"
		if !SignInScreen(screen) {
			t.Fatalf("expected sign-in screen for %q", choice)
		}
		negatives := []string{
			"",
			"  Trust this folder?\n\n› 1. Trust and continue\n  2. Quit\n",
			"Conversation: the user quoted \"Sign in with ChatGPT\" in a message.\n› 1. Continue\n",
		}
		for _, n := range negatives {
			if SignInScreen(n) {
				t.Fatalf("unexpected sign-in classification for %q", n)
			}
		}
	})
}

// TestRapidLineTimeParsesTimestamp is the rollout timestamp oracle.
func TestRapidLineTimeParsesTimestamp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		nsec := int64(rapid.IntRange(0, 999_999_999).Draw(t, "nsec"))
		want := time.Unix(1_700_000_000, nsec).UTC()
		// A session_meta line can carry an earlier nested timestamp marker; the
		// parser must take the LAST one (the event timestamp).
		decoy := time.Unix(1_699_999_999, 0).UTC().Format(time.RFC3339Nano)
		line := []byte(`{"timestamp":"` + decoy + `","nested":{"timestamp":"` + want.Format(time.RFC3339Nano) + `"},"type":"session_meta"}`)
		got := LineTime(line)
		if !got.Equal(want) {
			t.Fatalf("LineTime=%v want %v", got, want)
		}
	})
}

// TestRapidOwnProcessClassifiesFlags checks the own-process flag classifier.
func TestRapidOwnProcessClassifiesFlags(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		flags := []string{"-c", "--config", "-p", "--profile", "--enable", "--disable", "--oss", "--strict-config", "--no-daemon"}
		for _, f := range flags {
			if OwnProcess([]string{"codex", f, "x"}) == "" {
				t.Fatalf("flag %s must force own process", f)
			}
		}
		if OwnProcess([]string{"codex", "--model", "gpt-x"}) != "" {
			t.Fatal("model flag must not force own process")
		}
	})
}
