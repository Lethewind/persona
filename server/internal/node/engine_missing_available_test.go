//go:build !node_shard || node_launcher

package node

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A computer left on the default herdr without herdr, which has T3 Code (#31300): the start's engine_missing refusal
// names T3 Code, in its words and as data available, and says where to switch the engine, in every language.
func TestEngineMissingNamesTheEnginesThisComputerHas(t *testing.T) {
	where := map[i18n.Lang]string{
		i18n.En:     "Settings › Computers › this computer › Engine",
		i18n.ZhHans: "设置 › 电脑 › 这台电脑 › 引擎",             // i18n-ignore: the zh-Hans words under test
		i18n.Ja:     "設定 › コンピューター › このコンピューター › エンジン", // i18n-ignore: the ja words under test
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		n, _ := downHerdrNode(t)
		withLaunchHerdr(t, &fakeLaunch{})
		findHerdr = func(context.Context, string) string { return "" }
		n.engRep.said([]proto.Engine{
			// herdr's binary may be on PATH with its server down: it is the engine refused, never one offered.
			{ID: proto.EngineHerdr, Name: proto.EngineNames[proto.EngineHerdr], Available: true},
			{ID: proto.EngineOrca, Name: proto.EngineNames[proto.EngineOrca]},
			{ID: proto.EngineT3Code, Name: proto.EngineNames[proto.EngineT3Code], Available: true},
		})
		_, err := requestCtx(t, i18n.With(context.Background(), lang), n, "session.start", map[string]any{"cwd": n.home})
		if !isRefusal(err, engineMissing) {
			t.Fatalf("%s: err %v", lang, err)
		}
		var re *rpc.Error
		errors.As(err, &re)
		if !strings.Contains(re.Message, "T3 Code") || !strings.Contains(re.Message, where[lang]) || strings.Contains(re.Message, "Orca") {
			t.Errorf("%s: words %q, want T3 Code and %q", lang, re.Message, where[lang])
		}
		var data struct {
			Engine    string   `json:"engine"`
			Reason    string   `json:"reason"`
			Available []string `json:"available"`
		}
		if json.Unmarshal(re.Data, &data) != nil || data.Engine != proto.EngineHerdr || data.Reason != engineUnavailable ||
			len(data.Available) != 1 || data.Available[0] != proto.EngineT3Code {
			t.Errorf("%s: data %s", lang, re.Data)
		}
	}
}

// With no other engine available the refusal keeps its install words and carries no available list.
func TestEngineMissingWithNoOtherEngineKeepsItsWords(t *testing.T) {
	for _, report := range [][]proto.Engine{nil, {{ID: proto.EngineHerdr, Available: true}, {ID: proto.EngineT3Code}}} {
		n, _ := downHerdrNode(t)
		withLaunchHerdr(t, &fakeLaunch{})
		findHerdr = func(context.Context, string) string { return "" }
		n.engRep.said(report)
		ctx := i18n.With(context.Background(), i18n.En)
		_, err := requestCtx(t, ctx, n, "session.start", map[string]any{"cwd": n.home})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != engineMissing {
			t.Fatalf("err %v", err)
		}
		if want := i18n.T(i18n.En, "rpc-errors.engine_unavailable", i18n.Args{"engine": "herdr"}); re.Message != want {
			t.Errorf("words %q, want %q", re.Message, want)
		}
		var data map[string]any
		if json.Unmarshal(re.Data, &data) != nil || data["reason"] != engineUnavailable || data["available"] != nil {
			t.Errorf("data %s", re.Data)
		}
	}
}

// herdr is there but will not start: the refusal keeps why in its detail and still names the engine to switch to.
func TestEngineStartFailedNamesTheEnginesThisComputerHas(t *testing.T) {
	n, _ := downHerdrNode(t)
	withLaunchHerdr(t, &fakeLaunch{fail: errors.New("exit status 1: config.toml: parse error")})
	n.engRep.said([]proto.Engine{{ID: proto.EngineT3Code, Name: proto.EngineNames[proto.EngineT3Code], Available: true}})
	_, err := requestCtx(t, i18n.With(context.Background(), i18n.En), n, "session.start", map[string]any{"cwd": n.home})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != engineMissing {
		t.Fatalf("err %v", err)
	}
	want := i18n.T(i18n.En, "rpc-errors.engine_start_failed_switch", i18n.Args{"engine": "herdr", "available": "T3 Code"})
	if re.Message != want || !strings.Contains(want, "T3 Code") {
		t.Errorf("words %q, want %q", re.Message, want)
	}
	if d := string(re.Data); !strings.Contains(d, `"available":["t3code"]`) || !strings.Contains(d, "parse error") {
		t.Errorf("data %s", d)
	}
}
