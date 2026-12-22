package prompts

import (
	"os"
	"testing"
)

func TestPromiseCheckReminderGolden(t *testing.T) {
	for _, language := range []string{"en", "zh-Hans", "ja"} {
		t.Run(language, func(t *testing.T) {
			got := RenderPromiseCheckReminder(language)
			path := "testdata/promise_check." + language + ".golden"
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("reminder changed: %q", got)
			}
		})
	}
}

func TestFollowUpGoldens(t *testing.T) {
	for lang, alias := range map[string]string{"en": "English", "ja": "日本語"} {
		if RenderCadenceCheck(lang) != RenderCadenceCheck(alias) ||
			RenderWaitCorrection(lang) != RenderWaitCorrection(alias) ||
			RenderPromiseRecovery(lang, 1, []string{"abc"}, []string{""}) != RenderPromiseRecovery(alias, 1, []string{"abc"}, []string{""}) {
			t.Fatal(lang, alias)
		}
	}
	for _, tc := range []struct{ lang, outLang string }{
		{"en", "English"},
		{"ja", "Japanese"},
		{"zh-Hans", "Simplified Chinese"},
	} {
		wantRecovery := "Unresolved follow-ups (estimate 1). Check the original promises and records before acting. No new permission. Use " + tc.outLang + " for user-facing text."
		wantCadence := "A recurring follow-up lacks a matching schedule. Check the frequency and reconcile it within existing permission. Write any user-facing reply in " + tc.outLang + "."
		wantWake := "The summary mentions waiting for the user, but no pending request was found. Recheck and continue within existing permission. Write any user-facing reply in " + tc.outLang + "."
		if got := RenderPromiseRecovery(tc.lang, 1, []string{"abc"}, []string{""}); got != wantRecovery+"\n- abc" {
			t.Error(got)
		}
		if got := RenderCadenceCheck(tc.lang); got != wantCadence {
			t.Error(got)
		}
		if got := RenderWaitCorrection(tc.lang); got != wantWake {
			t.Error(got)
		}
	}
}

func TestPromiseRecoveryLabelGoldens(t *testing.T) {
	const suffix = "\n- a daily check\n- b weekly check\n- c recurring check\n- d follow-up\nOnly the first 4 references are shown."
	for _, tc := range []struct{ lang, outLang string }{
		{"en", "English"},
		{"ja", "Japanese"},
		{"zh-Hans", "Simplified Chinese"},
	} {
		got := RenderPromiseRecovery(tc.lang, 5, []string{"a", "b", "c", "d"}, []string{"daily check", "weekly check", "recurring check", "follow-up"})
		wantPrefix := "Unresolved follow-ups (estimate 5). Check the original promises and records before acting. No new permission. Use " + tc.outLang + " for user-facing text."
		if got != wantPrefix+suffix {
			t.Error(got)
		}
	}
}
