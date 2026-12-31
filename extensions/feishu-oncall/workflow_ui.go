package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type checkLine struct {
	title, hint string
	passed      bool
}
type setupChecks struct {
	mu      sync.Mutex
	running bool
	lines   map[string][]checkLine
}

var checkOrder = []string{"profile", "group", "reader", "trace"}

func (b *feishuBot) startChecks(retry bool) {
	s := &b.checks
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return
	}
	s.running = true
	if !retry {
		s.lines = nil
	}
	if s.lines == nil {
		s.lines = make(map[string][]checkLine)
	}
	var pending []string
	for _, key := range checkOrder {
		good := len(s.lines[key]) > 0
		for _, l := range s.lines[key] {
			good = good && l.passed
		}
		if !good {
			pending = append(pending, key)
		}
	}
	stop := b.stopCh
	s.mu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		go func() {
			select {
			case <-ctx.Done():
			case <-stop:
				cancel()
			}
		}()
		for _, key := range pending {
			lines := b.checkSetup(ctx, key)
			s.mu.Lock()
			s.lines[key] = lines
			s.mu.Unlock()
		}
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
		if b.onCaseMutated != nil {
			b.onCaseMutated("")
		}
	}()
}

func (b *feishuBot) checkSetup(ctx context.Context, key string) []checkLine {
	cfg := b.cfg
	st := b.Status()
	verified := st.BotOpenID != "" && st.AppID != "" && (cfg.AppID == "" || cfg.AppID == st.AppID)
	var lines []checkLine
	add := func(name, hint string, ok bool) { lines = append(lines, checkLine{name, hint, ok}) }
	switch key {
	case "profile":
		add("飞书命令行", "检查安装和执行权限", adapterReady(resolveLarkCliBin()))
		add("机器人身份", "核对应用 ID 和配置名称", verified)
		add("接收群消息", "检查消息订阅", st.Channels.MessageReceive)
		add("机器人入群", "检查机器人入群订阅", st.Channels.BotAdded)
		add("卡片操作", "检查卡片回调订阅", st.Channels.CardCallback)
		if cfg.JoinMode != "" && cfg.JoinMode != "off" {
			b.mu.Lock()
			ready := b.joinReady
			b.mu.Unlock()
			add("本人入群", "检查监听配置、本人身份和用户入群订阅", ready && cfg.watchJoins() && b.bridge != nil && b.bridge.verifiedOwner(ctx, cfg.OwnerUnionID) && len(configuredIDs(cfg.JoinChats)) > 0 && len(configuredIDs(cfg.JoinInviters)) > 0)
		}
	case "group":
		chat := cfg.TestChat
		if !validFeishuOpenChatIDRe.MatchString(chat) {
			add("测试群", "填写测试群 ID", false)
			break
		}
		if !b.isAllowedChat(chat) {
			add("测试群", "群被排除或未列入允许名单", false)
			break
		}
		if !verified {
			add("测试群", "先核实机器人身份", false)
			break
		}
		name, kind := b.lookupChat(ctx, chat)
		if kind != "group" || name == "" {
			add("测试群", "检查机器人是否在群内及群信息权限", false)
			break
		}
		if b.policyLoader != nil {
			if blocked, _ := b.policyLoader.Load().CheckChatBlocked("", chat, name); blocked {
				add("测试群", "群名命中排除规则", false)
				break
			}
		}
		add("测试群与过滤规则", "", true)
		membership, err := b.larkAPI(ctx, "GET", "/open-apis/im/v1/chats/"+chat+"/members/is_in_chat", nil, nil)
		if err != nil || membership["is_in_chat"] != true {
			add("机器人在群内", "核对群成员和权限", false)
			break
		}
		add("机器人在群内", "", true)
		result, err := b.larkAPI(ctx, "GET", "/open-apis/im/v1/messages", map[string]string{"container_id_type": "chat", "container_id": chat, "page_size": "1"}, nil)
		_, valid := result["items"].([]any)
		add("读取群历史", "检查读取群消息权限", err == nil && valid)
	case "reader":
		status, err := b.probeReader(ctx)
		add("排障机器", "检查所选机器和节点程序", err == nil && status.Ready)
		if err == nil {
			add("知识库目录", "按需配置可读目录", status.Knowledge)
			add("诊断工具可执行", "检查工具路径和权限", strings.Contains(status.Adapters, "=visible") && !strings.Contains(status.Adapters, "=unavailable"))
		}
	case "trace":
		add("Trace 交接目录", "使用与收集器相同的私有目录", privateDirectory(cfg.TraceRoot))
		add("测试群允许导出", "核对双方的群名单", cfg.TestChat != "" && configuredIDs(cfg.TraceChats)[cfg.TestChat] && b.isAllowedChat(cfg.TestChat))
	}
	return lines
}

func (s *setupChecks) section(r *ext.UIRequest) wire.Section {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lines == nil {
		return wire.Section{}
	}
	sec := wire.Section{Title: uiText(r, "接入诊断")}
	if s.running {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Text: uiText(r, "正在检查连接和权限…")})
	}
	retry := false
	for _, key := range checkOrder {
		for _, l := range s.lines[key] {
			value := uiText(r, "通过")
			if !l.passed {
				value = uiText(r, l.hint)
				retry = true
			}
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentRow, Title: uiText(r, l.title), Subtitle: value})
		}
	}
	if !s.running {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Text: uiText(r, "未查询线上数据或验证写入。请在 Trace收集器中预览归档目标和待归档数量。")})
		if retry {
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: uiText(r, "重试未通过项"), Action: &wire.Action{ID: "setup_retry"}})
		}
	}
	return sec
}

func (b *feishuBot) joinSection(r *ext.UIRequest) wire.Section {
	sec := wire.Section{Title: uiText(r, "本人入群记录")}
	reasons := map[string]string{"identity": "请核实本人和机器人身份", "policy": "不符合群或操作人规则", "external": "外部群或群属性未知", "unknown": "本人主动加入或操作人未知", "observe": "观察中，符合邀请条件", "present": "机器人已在群内", "verify": "邀请结果待核实", "review": "等待确认邀请", "invited": "已邀请并核实", "duplicate": "已处理该群", "invite": "邀请被拒绝", "group": "请检查群信息权限"}
	for _, m := range b.store.joinRecords("") {
		desc := nonEmpty(reasons[m.Reason], "检查中")
		row := wire.Component{Type: wire.ComponentRow, Title: m.Chat, Subtitle: fmtTs(m.Received) + " · " + uiText(r, desc) + " · " + nonEmpty(m.Inviter, uiText(r, "未知操作人"))}
		if b.cfg.JoinMode != "observe" && b.allowedJoin(m) {
			switch m.State {
			case "review", "failed", "checking":
				row.Action = &wire.Action{ID: "join:" + m.ID, Confirm: fmt.Sprintf(uiText(r, "确认邀请诊断助手加入群 %s？"), m.Chat)}
				row.Badge = &wire.Badge{Text: uiText(r, "核对并邀请")}
			case "uncertain", "inviting":
				row.Action = &wire.Action{ID: "join:" + m.ID}
				row.Badge = &wire.Badge{Text: uiText(r, "核实结果")}
			}
		}
		sec.Items = append(sec.Items, row)
	}
	if len(sec.Items) == 0 {
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentText, Text: uiText(r, "还没有收到本人入群事件。")})
	}
	return sec
}

func (b *feishuBot) roundSection(r *ext.UIRequest, d *oncallCaseDetail) wire.Section {
	sec := wire.Section{Title: uiText(r, "排障与归档")}
	labels := map[string]string{"pending": "待导出", "failed": "导出失败，将自动重试", "skipped": "已按规则跳过", "exported": "已交给收集器，上传以收集器回执为准", "expired": "交接副本已清理"}
	for _, run := range d.Runs {
		route, err := b.store.route(run.ID)
		if err != nil {
			continue
		}
		var state string
		_ = b.store.workflow(func(db *sql.DB) error {
			return db.QueryRow("SELECT state FROM trace_exports WHERE run_id=?", run.ID).Scan(&state)
		})
		if state == "" && route.machine == "" {
			continue
		}
		title := fmtTs(run.StartedAt) + " · " + run.ID
		if route.machine != "" {
			title += " · " + route.machine
		}
		status := uiText(r, map[string]string{"completed": "排查完成", "failed": "排查失败", "running": "正在排查"}[run.Status])
		if route.waiting {
			status = uiText(r, "等待排障机")
		}
		if run.Status == "cancelled" {
			status = uiText(r, "已取消")
		}
		if labels[state] != "" {
			status = uiText(r, labels[state])
		}
		sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentRow, Title: title, Subtitle: status})
		button := func(op, label, confirmation string) {
			sec.Items = append(sec.Items, wire.Component{Type: wire.ComponentButton, Title: uiText(r, label), Action: &wire.Action{ID: actionID("round:"+op+":", run.ID), Confirm: confirmation}})
		}
		if route.waiting {
			if route.machine == b.cfg.machine() {
				button("retry", "重试本轮", "")
			} else if b.cfg.machine() != "" {
				button("move", "改派到已选机器", fmt.Sprintf(uiText(r, "将本轮改派到 %s？"), b.cfg.machine()))
			}
			button("cancel", "取消等待", uiText(r, "取消本轮排查并保留问题？"))
		}
		if state == "failed" || state == "expired" {
			button("export", "重新导出本轮", uiText(r, "重新交给 Trace收集器？"))
		}
	}
	return sec
}

func (b *feishuBot) controlRound(ctx context.Context, caseID, id, op string) error {
	if op != "export" {
		return b.controlWaiting(ctx, caseID, id, op)
	}
	c, err := b.store.GetCase(caseID)
	if err != nil || c == nil || b.traceTarget(*c) == "" {
		return errors.New("export not allowed")
	}
	return b.store.workflow(func(db *sql.DB) error {
		res, e := db.Exec(`UPDATE trace_exports SET state='pending',retry_at=0 WHERE run_id=? AND root_key=? AND state IN ('failed','expired')
 AND EXISTS(SELECT 1 FROM oncall_runs WHERE id=? AND case_id=?)`, id, traceDigest(b.cfg.TraceRoot), id, caseID)
		if e != nil {
			return e
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return errors.New("no export to retry")
		}
		return nil
	})
}
