package main

import (
	"context"
	_ "embed"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed persona-extension.json
var authorManifest []byte
var manifest = pluginkit.PackagedManifest(authorManifest)

func main() {
	// net/http can log unsolicited peer bytes, and the host forwards raw
	// stderr. Never send the default logger to that channel. SDK action
	// results and controlled schedule error codes remain available.
	log.SetOutput(io.Discard)
	ext.Main(program())
}

func program() ext.Program {
	var meta wire.Manifest
	if json.Unmarshal(manifest, &meta) != nil {
		panic("invalid manifest")
	}
	s := &importer{version: meta.Version}
	return ext.Program{
		ID: meta.ID, Version: meta.Version, Manifest: manifest,
		Init:       s.initialize,
		Namespaces: map[string]ext.Handler{"connector": s.connector},
		UI:         map[string]ext.Page{"rayneo": {Render: s.render, Action: s.action}, "journal": {Render: s.timeline, Action: s.timelineAction}},
		Schedules:  map[string]ext.ScheduleRunner{"sync": s.scheduled, "gateway": s.gatewayScheduled},
	}
}

func (s *importer) initialize(_ context.Context, in *ext.Init, host *ext.Hub) (map[string]any, error) {
	var cfg config
	if len(in.InitializeParams.Config) > 0 && jsonv2.Unmarshal(in.InitializeParams.Config, &cfg, jsonv2.RejectUnknownMembers(true)) != nil {
		return nil, &ext.Error{Code: "invalid", Message: "请检查语音问答、导入、摘要和定时同步设置。"}
	}
	cfg.VoiceModel = strings.TrimSpace(cfg.VoiceModel)
	if cfg.VoiceModel != "" && !voiceLine(cfg.VoiceModel, 256) {
		return nil, &ext.Error{Code: "invalid", Message: "请检查语音问答候选模型 ID。"}
	}
	if err := s.loadSelection(in.Info().DataDir); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: "无法读取设备绑定，已停止同步。"}
	}
	s.cfg = cfg
	s.uiPoint = in.Hub.ExtensionPoints["ui"]
	s.setupGateway(in)
	s.candidateEffort = slices.Contains(in.Hub.Capabilities, wire.HubCapabilityModelCandidateEffort)
	s.relayGranted = slices.Contains(in.Granted.Hub, "device.relay:wearable")
	s.statusEnabled = in.On("connectors", "rayneo")
	s.host = host
	s.models = slices.Contains(in.Granted.Hub, "models")
	s.granted = slices.Contains(in.Granted.Hub, "device.relay:wearable") && slices.Contains(in.Granted.Hub, "kb.write")
	s.rayneoActive = in.On("ui", "rayneo")
	s.timelineActive = in.On("ui", "journal")
	s.activeSchedule = in.On("schedules", "sync")
	// Also check recent local device hints for duplicates, even when the
	// legacy path is no longer publishing. They never enter official context.
	if (cfg.Review && cfg.Import && cfg.Summarize) || s.officialEnabled() || s.contextEnabled() ||
		(cfg.GatewayTagSetup && cfg.GatewayTagRelease && cfg.GatewayTaggedInbox) {
		s.feed.restore(s.dir)
	}
	if err := s.startOfficial(time.Now()); err != nil {
		return nil, err
	}
	s.recordDigestStart()
	// Historical backfill is deliberately not started during extension
	// initialization. It can occupy the shared model runner for many minutes
	// and make a foreground assistant turn appear interrupted. The explicit
	// backfill marker is retained for a dedicated background action only.
	return nil, nil
}

func (s *importer) automatic() bool { return s.cfg.Import && s.cfg.Periodic && s.activeSchedule }

func (s *importer) scheduled(ctx context.Context, h *ext.Hub, _ wire.ScheduleRunParams) (wire.ScheduleRunResult, error) {
	if s.automatic() && s.selection() != "" {
		if got, err := s.syncRun(ctx, h, false, scheduledSyncBudget); err != nil {
			return wire.ScheduleRunResult{}, err
		} else if got.count > 0 && h != nil && s.timelineActive {
			_ = h.Invalidate("journal")
		}
	}
	return wire.ScheduleRunResult{}, nil
}

// Rendering is side-effect free. Discovery requires an explicit button tap.
func (s *importer) render(_ context.Context, r *ext.UIRequest) (*wire.View, error) {
	var items []wire.Component
	var controls []wire.Component
	if s.canPick() {
		controls = append(controls, wire.Component{Type: wire.ComponentButton, Title: "选择在线设备", Action: &wire.Action{ID: "devices"}})
		if key := s.selection(); key != "" {
			controls = append(controls, wire.Component{Type: wire.ComponentButton, Title: "解除绑定 · " + key[:8], Action: &wire.Action{ID: "clear", Confirm: "解除绑定并暂停此设备的同步、短卡和问答？已有文档会保留。"}})
		}
	}
	if s.cfg.Voice {
		controls = append(controls, wire.Component{Type: wire.ComponentText, Text: "已允许语音问答。仅接受选定手机的原生问答请求，手机上还需单独开启。"})
	}
	if s.cfg.Push {
		controls = append(controls, wire.Component{Type: wire.ComponentText, Text: "扩展已允许短卡。请在配对的手机上开启眼镜短卡，在本页选择该手机。短卡和同步共用一个绑定。"})
	}
	if s.cfg.Push && !s.cfg.Import {
		items = []wire.Component{{Type: wire.ComponentText, Text: "转写导入已关闭。短卡可独立使用。"}}
	} else if err := s.readiness(); err != nil {
		items = []wire.Component{{Type: wire.ComponentText, Text: err.Message}}
	} else {
		mode := "仅手动同步"
		if s.automatic() {
			mode = "每 5 分钟自动同步，也可手动同步"
		}
		notice := "摘要已关闭。"
		if s.cfg.Summarize {
			notice = "新片段会交给 Persona 生成摘要，默认使用「信息处理」模型。"
			if !s.models {
				notice = "缺少模型权限，本次只保存原文。"
			}
		}
		if s.cfg.Review && s.cfg.Summarize {
			notice += "疑似本人的跟进事项交给收件箱分级，记忆线索可在知识库搜 rayneo-memory。"
		}
		items = []wire.Component{
			{Type: wire.ComponentText, Text: mode + "。每批最多 10 条，单次最多 12 批；自动同步约 100 秒，手动约 45 秒。队列为空或达到上限即停，仍有积压时稍后或再次同步继续。" + notice},
			{Type: wire.ComponentButton, Title: "检查设备状态", Action: &wire.Action{ID: "status"}},
			{Type: wire.ComponentButton, Title: "立即同步", Action: &wire.Action{ID: "sync", Confirm: "将转写原文保存为敏感文档，并向设备确认已保存的片段？"}},
		}
	}
	sections := []wire.Section{{Items: items}}
	if s.cfg.Gateway || s.portal.client != nil {
		sections[0].Title = "设备转写"
		sections = append([]wire.Section{s.gatewaySection(r)}, sections...)
	}
	if section, ok := s.recordDigestSection(r); ok {
		sections = append(sections, section)
	}
	if len(controls) > 0 {
		sections = append(sections, wire.Section{Items: controls})
	}
	sections = append(sections, wire.Section{Items: []wire.Component{{Type: wire.ComponentText, Text: "设备转写仅同步选定手机，知识库标签为 rayneo-io。官方智记使用 rayneo-gateway。关闭导入后，已有文档将保留。"}}})
	return &wire.View{Title: "RayNeo 全天智记", Sections: sections}, nil
}

func (s *importer) action(ctx context.Context, r *ext.UIRequest) (*wire.ActionResult, error) {
	switch {
	case strings.HasPrefix(r.Action, "record_digest_"):
		return s.recordDigestAction(ctx, r)
	case r.Action == "gateway_check" || r.Action == "gateway_sync":
		return s.gatewayAction(ctx, r)
	case r.Action == "gateway_preview":
		return s.previewAction(ctx, r)
	case r.Action == "gateway_preflight":
		return s.preflightAction(ctx, r)
	case r.Action == "wear_event":
		return s.wearEvent(ctx, r)
	case r.Action == "voice_turn":
		return s.voiceTurn(ctx, r)
	case r.Action == "home":
		view, err := s.render(ctx, r)
		return &wire.ActionResult{View: view}, err
	case r.Action == "devices" || r.Action == "clear" || strings.HasPrefix(r.Action, "pick_"):
		before := s.selection()
		result := s.pick(ctx, r.Hub, r.Action)
		if r.Hub != nil && s.timelineActive && before != s.selection() {
			_ = r.Hub.Invalidate("journal")
		}
		return result, nil
	}
	if r.Action != "status" && r.Action != "sync" {
		return nil, &ext.Error{Code: "invalid", Message: "不支持该操作。"}
	}
	status := r.Action == "status"
	result, err := s.run(ctx, r.Hub, status)
	if result.count > 0 && r.Hub != nil && s.timelineActive {
		_ = r.Hub.Invalidate("journal")
	}
	var message string
	switch {
	case err != nil:
		message = err.Message
	case status:
		message = result.note
	case result.count == 0 && result.note != "":
		message = result.note
	case result.count == 0:
		message = "没有待同步的片段。"
	default:
		message = successToast(result)
	}
	return &wire.ActionResult{Toast: message}, nil
}

// Only sanitized counts and fixed wording reach the toast; device text and
// identifiers never do.
func successToast(result syncResult) string {
	message := fmt.Sprintf("已保存并确认 %d 条片段。", result.count)
	if result.batches > 1 {
		message += fmt.Sprintf("共 %d 批。", result.batches)
	}
	if result.limited {
		message += "本次达到单次上限，可能仍有积压，稍后或再次同步继续。"
	}
	return message + result.note
}
