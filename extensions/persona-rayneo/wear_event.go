package main

import (
	"context"
	"regexp"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

var wearBuild = regexp.MustCompile("^[1-9][0-9]{0,4}$")

// Android owns delivery on its authenticated link. Never dispatch a second card
// through the relay, reserve a push slot, or persist the event.
func (s *importer) wearEvent(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	bound := s.selection()
	if !s.rayneoActive || !s.pushEnabled() || !boundAndroid(r.UIParams, bound) {
		return nil, &ext.Error{Code: "disabled", Message: "连接短卡不可用。"}
	}
	v := r.Values
	if r.State != "" || len(v) != 4 || v["v"] != "1" || v["event"] != "connected" ||
		!nativeNonce.MatchString(v["nonce"]) || !wearBuild.MatchString(v["build"]) {
		return nil, &ext.Error{Code: "invalid", Message: "无效的连接事件。"}
	}
	const title = "Persona 已连接"
	body := "Next " + v["build"] + " · 雷鸟插件 " + s.version
	if s.version == "" || !pushText(title, 24) || !pushText(body, 96) || ctx.Err() != nil || s.selection() != bound {
		return nil, &ext.Error{Code: "unavailable", Message: "无法生成连接短卡。"}
	}
	return &wire.ActionResult{Toast: v["nonce"] + "\n" + title + "\n" + body}, nil
}
