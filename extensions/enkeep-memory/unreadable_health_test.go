package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type synthHealthKB struct {
	entries []wire.KBEntry
	details map[string]wire.KBDetail
	days    map[string]wire.KBDayResult
}

func (s *synthHealthKB) List(context.Context, string) ([]wire.KBEntry, error) { return nil, nil }
func (s *synthHealthKB) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	if d, ok := s.details[kind+"/"+id]; ok {
		return d, nil
	}
	return wire.KBDetail{}, kbsrc.ErrNotFound
}
func (s *synthHealthKB) Day(_ context.Context, chat, day string) (wire.KBDayResult, error) {
	if r, ok := s.days[chat+"@"+day]; ok {
		return r, nil
	}
	return wire.KBDayResult{Day: day}, nil
}
func (s *synthHealthKB) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return s.entries, nil
}
func (s *synthHealthKB) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}
func (s *synthHealthKB) Owner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{Name: "Synth Owner"}, nil
}

func TestHealthPageSeparatesRefusalAndUnreadableSections(t *testing.T) {
	const day = "2026-06-05"
	const refuseMarker = "SYNTH_HEALTH_REFUSE"
	const unreadMarker = "SYNTH_HEALTH_UNREAD"

	dayBase := time.Date(2026, 6, 5, 9, 0, 0, 0, time.UTC)
	makeChat := func(id, name string) (wire.KBEntry, wire.KBDetail) {
		meta, _ := json.Marshal(map[string]any{"id": id, "source": "persona", "kind": "assistant", "name": name, "mine": true})
		return wire.KBEntry{Kind: "chats", ID: id, Name: name, Updated: dayBase, Source: "persona", Extra: "assistant"},
			wire.KBDetail{Kind: "chats", ID: id, Meta: meta}
	}
	eRef, dRef := makeChat("synth-orchard-ref", "Orchard Refused Chat")
	eUnr, dUnr := makeChat("synth-bakery-unr", "Bakery Truncated Chat")

	makeMsgs := func(n int, marker string) []wire.KBDayMessage {
		out := make([]wire.KBDayMessage, n)
		for i := 0; i < n; i++ {
			out[i] = wire.KBDayMessage{N: i + 1, Text: fmt.Sprintf("10:%02d 我: 第 %d 条记录 %s。", i, i+1, marker)}
		}
		return out
	}
	kb := &synthHealthKB{
		entries: []wire.KBEntry{eRef, eUnr},
		details: map[string]wire.KBDetail{
			"chats/synth-orchard-ref": dRef,
			"chats/synth-bakery-unr":  dUnr,
		},
		days: map[string]wire.KBDayResult{
			"synth-orchard-ref@" + day: {Day: day, Messages: makeMsgs(4, refuseMarker)},
			"synth-bakery-unr@" + day:  {Day: day, Messages: makeMsgs(4, unreadMarker)},
		},
	}

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 6, 3, 0, 0, 0, time.UTC)
	rt := &model.Route{Short: "synth-primary", Long: "synth-primary", Stats: model.OpenStats(dir, now), Now: func() time.Time { return now }}
	hub := model.Hub{
		Route: rt,
		TestCall: func(_ context.Context, params, out any) error {
			b, _ := json.Marshal(params)
			var p struct {
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
				Models []string `json:"models"`
			}
			_ = json.Unmarshal(b, &p)
			userText := ""
			if len(p.Messages) > 0 {
				userText = p.Messages[0].Content
			}
			if strings.Contains(userText, refuseMarker) {
				return &ext.Error{
					Code:    wire.ModelErrorCodeModelRefused,
					Message: "model.complete: ai: the model declined to answer",
				}
			}
			if strings.Contains(userText, unreadMarker) {
				data, _ := json.Marshal(wire.ModelInvalidOutput{
					Problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
					Text:    "",
				})
				return &ext.Error{
					Code:    wire.ModelErrorCodeInvalidOutput,
					Message: "model.complete: the reply has no JSON value (the reply was cut off at max_tokens)",
					Data:    data,
				}
			}
			reply := `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`
			res := struct {
				wire.ModelCompleteResult
				Candidate string `json:"candidate,omitempty"`
			}{
				ModelCompleteResult: wire.ModelCompleteResult{
					Text:       reply,
					JSON:       json.RawMessage(reply),
					Model:      p.Models[0],
					StopReason: "end_turn",
				},
				Candidate: p.Models[0],
			}
			rb, _ := json.Marshal(res)
			return json.Unmarshal(rb, out)
		},
	}

	cfg := curate.Defaults()
	cfg.Mode = "shadow"
	cfg.Language = "zh-Hans"
	cfg.AdmitAllBelowTokens = 0
	cfg.Graph = false
	cfg.ModelShort = "synth-primary"
	cfg.ModelLong = "synth-primary"

	a := &app{c: &curate.Curator{
		Src:   kb,
		Model: hub,
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return now },
		Live:  &curate.Live{},
	}}
	if _, err := a.c.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("RunDaily failed: %v", err)
	}
	v, err := a.health(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatalf("health: %v", err)
	}

	var refSec, unrSec *wire.Section
	for i := range v.Sections {
		sec := &v.Sections[i]
		switch sec.Title {
		case "模型拒答 " + day:
			refSec = sec
		case "回复截断或不可解析 " + day:
			unrSec = sec
		}
	}
	if refSec == nil {
		t.Fatalf("health view missing refusal section %q", "模型拒答 "+day)
	}
	if unrSec == nil {
		t.Fatalf("health view missing unreadable section %q", "回复截断或不可解析 "+day)
	}
	refJSON, _ := json.Marshal(refSec)
	unrJSON, _ := json.Marshal(unrSec)
	if !strings.Contains(string(refJSON), "Orchard Refused Chat") || strings.Contains(string(refJSON), "Bakery Truncated") {
		t.Fatalf("refusal section mixed rows: %s", string(refJSON))
	}
	if !strings.Contains(string(unrJSON), "Bakery Truncated Ch…") || strings.Contains(string(unrJSON), "Orchard Refused") {
		t.Fatalf("unreadable section mixed rows: %s", string(unrJSON))
	}
	if !strings.Contains(refSec.Footer, "跳过 1 批，摘要没读 4 行。") {
		t.Fatalf("refusal footer = %q", refSec.Footer)
	}
	if !strings.Contains(unrSec.Footer, "跳过 1 批，摘要没读 4 行。") {
		t.Fatalf("unreadable footer = %q", unrSec.Footer)
	}
}
