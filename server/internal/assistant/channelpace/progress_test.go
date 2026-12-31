package channelpace

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

// progressApp is the hub's channels app for one progress message; it records "method text".
type progressApp struct {
	calls []string
	id    string
	err   error
}

func (a *progressApp) call(_ context.Context, method string, params, result any) error {
	raw, _ := json.Marshal(params)
	var p struct{ Text, Kind string }
	_ = json.Unmarshal(raw, &p)
	a.calls = append(a.calls, strings.TrimSpace(strings.TrimPrefix(method, "channels.")+" "+p.Kind)+": "+p.Text)
	if a.err == nil && result != nil {
		return json.Unmarshal([]byte(`{"message_id":"`+a.id+`"}`), result)
	}
	return a.err
}

func (a *progressApp) progress(message string, most int) Progress {
	run := channel.Run{ID: "r1", Channel: "c", ReplyTo: "m1", Ext: map[string]string{"chat_kind": "direct"}}
	if message != "" {
		run.Ext["card"] = message
	}
	view := channel.View{ID: "c", Kind: channel.KindIM, Source: channel.SourcePlugin, Installed: true, Enabled: true,
		State: channel.StateConnected, Capabilities: channel.Capabilities{MaxText: most, Progress: true}}
	return NewProgress(view, run, i18n.En, a.call, func(string, ...any) {})
}

func TestProgressIsOneMessage(t *testing.T) {
	a := &progressApp{id: "9"}
	if keep := a.progress("", 0).Show(t.Context(), 7*time.Second, []string{"Read a file"}, ""); keep != "9" || !slices.Equal(a.calls, []string{"send note: Working · 7s so far\n- Read a file"}) {
		t.Fatalf("first: keep %q, %q", keep, a.calls)
	}
	a.calls = nil
	if keep := a.progress("9", 0).Show(t.Context(), 9*time.Second, nil, "So far"); keep != "" || !slices.Equal(a.calls, []string{"edit: Working · 9s so far\nSo far"}) {
		t.Fatalf("then: keep %q, %q", keep, a.calls)
	}
	// Without an id to change it by, or when it was not sent, nothing more is sent for this turn.
	for name, a := range map[string]*progressApp{"no id": {}, "not sent": {err: errors.New("away")}} {
		keep := a.progress("", 0).Show(t.Context(), time.Second, nil, "")
		p := a.progress(keep, 0)
		again := p.Show(t.Context(), 2*time.Second, nil, "")
		p.End(t.Context(), time.Second)
		if keep == "" || again != "" || len(a.calls) != 1 || p.Into(t.Context(), "ref", 0)(map[string]any{"ref": "ref", "text": "All green."}) {
			t.Errorf("%s: keep %q then %q, %q", name, keep, again, a.calls)
		}
	}
}

// The answer goes into the message when it is all of it: a piece of several, or one with pictures, is sent.
func TestProgressIntoRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		message := rapid.SampledFrom([]string{"", noMessage, "9"}).Draw(rt, "message")
		pieces, pictures, fails := rapid.IntRange(1, 3).Draw(rt, "pieces"), rapid.Bool().Draw(rt, "pictures"), rapid.Bool().Draw(rt, "fails")
		a := &progressApp{}
		if fails {
			a.err = errors.New("away")
		}
		into := a.progress(message, 0).Into(t.Context(), "ref", time.Second)
		for i := range pieces {
			params := map[string]any{"ref": "ref", "text": "All green."}
			if pieces > 1 {
				params["ref"] = "ref#" + string(rune('0'+i))
			}
			if pictures && i == pieces-1 {
				params["images"] = []channel.Blob{{}}
			}
			if took, want := into(params), message == "9" && pieces == 1 && !pictures && !fails; took != want {
				rt.Fatalf("piece %d of %d went into the message: %v, want %v", i, pieces, took, want)
			}
		}
		if want := map[bool]int{message == "9": 1}[true]; len(a.calls) != want {
			rt.Fatalf("the message was changed %d times, want %d: %q", len(a.calls), want, a.calls)
		}
	})
}

// However much a turn does, the text holds the latest steps and the end of the words, and fits one message.
func TestProgressTextRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		steps := rapid.SliceOfN(rapid.StringMatching(`[a-z]{1,300}`), 0, 9).Draw(rt, "steps")
		live := strings.Repeat("word ", rapid.IntRange(0, 400).Draw(rt, "words"))
		most := rapid.SampledFrom([]int{0, 40, 500}).Draw(rt, "most")
		a := &progressApp{id: "9"}
		a.progress("", most).Show(t.Context(), time.Minute, steps, live)
		text := strings.TrimPrefix(a.calls[0], "send note: ")
		if n := len([]rune(text)); n > 2000 || most > 0 && n > most || len(a.calls) != 1 {
			rt.Fatalf("%d characters in %d calls", n, len(a.calls))
		}
		if most > 0 {
			return
		}
		if n := strings.Count(text, "\n- "); n != min(len(steps), progressStepsMost) || (len(steps) > progressStepsMost) != strings.Contains(text, " earlier step") {
			rt.Fatalf("%d of %d steps: %q", n, len(steps), text)
		}
		if live != "" && !strings.HasSuffix(text, "word word") && !strings.HasSuffix(text, "\nword") {
			rt.Fatalf("the last words are missing: %q", text)
		}
	})
}
