package main

import (
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

var (
	draftKeyMaterial = regexp.MustCompile(`(?i)(^|[^a-z])(pass[ _-]?phrase|(api|access|private|secret|vault)[ _-]?key|(access|refresh)[ _-]?token)([^a-z]|$)|密钥|私钥|令牌|[a-f0-9]{64}`)
	privateTitle     = regexp.MustCompile(`(?i)[\r\n]|([0-9][ -]?){11,}|\b[A-Z][0-9]{8}\b|\S+@\S+|身份证号|银行卡号|银行账号|证件号|护照号|病史|过敏史|血型`)
)

func sensitiveTitle(title string) bool {
	return draftKeyMaterial.MatchString(title) || privateTitle.MatchString(title)
}

func (open openResult) prepareDraft(raw wire.MCPToolArguments) (any, error) {
	if open.status != vaultReady || open.service == nil {
		return nil, unavailable()
	}
	var args toolArgs
	var input vault.Record
	if jsonv2.Unmarshal(raw, &args) != nil || jsonv2.Unmarshal(args["fields"], &input.Fields) != nil {
		return nil, draftError(vault.ErrInvalid)
	}
	switch {
	case args.text("template_id") != "" && (len(args) == 2 || len(args) == 3 && args.text("title") != ""):
		input.TemplateID, input.Title = args.text("template_id"), args.text("title")
	case len(args) == 2 && args.text("record_id") != "":
		input.ID = args.text("record_id")
	default:
		return nil, draftError(vault.ErrInvalid)
	}
	if sensitiveTitle(input.Title) {
		return nil, draftError(vault.ErrForbidden)
	}
	for _, value := range input.Fields {
		if draftKeyMaterial.MatchString(value) {
			return nil, draftError(vault.ErrForbidden)
		}
	}
	prefillVersion, err := open.prefillPostalCode(input)
	if err != nil {
		return nil, err
	}
	draft, err := open.service.PrepareDraft(input)
	if err != nil {
		return nil, draftError(err)
	}
	if prefillVersion != 0 && prefillVersion != draft.ExpectedVersion {
		return nil, draftError(vault.ErrConflict)
	}
	preview, err := json.Marshal(draft)
	if err != nil {
		return nil, unavailable()
	}
	return wire.MCPToolCallResult{Text: string(preview)}, nil
}

func (open openResult) prefillPostalCode(input vault.Record) (uint64, error) {
	fields := input.Fields
	postal, supplied := fields["postal_code"]
	if postal != "" || (input.ID == "" && input.TemplateID != "address") {
		return 0, nil
	}
	code := vault.LookupCityPostalCode(fields["province"], fields["city"])
	if code == "" && !supplied {
		return 0, nil
	}
	var version uint64
	if input.ID != "" {
		record, current, err := open.maskedRecord(input.ID)
		if err != nil {
			return 0, err
		}
		if record.TemplateID != "address" {
			return 0, draftError(vault.ErrInvalid)
		}
		if slices.ContainsFunc(record.Fields, func(field vault.FieldInfo) bool { return field.Key == "postal_code" }) {
			code = ""
		}
		version = current
	}
	if code == "" {
		delete(fields, "postal_code")
	} else {
		fields["postal_code"] = code
	}
	return version, nil
}

func (open openResult) maskedRecord(id string) (vault.RecordInfo, uint64, error) {
	state, err := open.service.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI})
	if err != nil {
		return vault.RecordInfo{}, 0, lookupError(err)
	}
	record, ok := findRecord(state.Records, id)
	if !ok {
		return vault.RecordInfo{}, 0, projectionError(vault.ErrInvalid)
	}
	return record, state.Version, nil
}

func (open openResult) oneTimeProjection(raw wire.MCPToolArguments) (vault.Selection, vault.Projection, error) {
	if open.status != vaultReady || open.service == nil {
		return vault.Selection{}, vault.Projection{}, unavailable()
	}
	var args toolArgs
	if jsonv2.Unmarshal(raw, &args) != nil {
		return vault.Selection{}, vault.Projection{}, projectionError(vault.ErrInvalid)
	}
	selection, ok := args.selection()
	if !ok || selection.RecordID == "" {
		return vault.Selection{}, vault.Projection{}, &ext.Error{Code: "invalid_params", Message: "查看明文只接受单条记录的 record_id，另选 recipe 或 fields。"}
	}
	projection, err := open.service.Project(selection, vault.View{Channel: vault.ChannelChat, OneTimeReveal: true})
	if err != nil {
		return vault.Selection{}, vault.Projection{}, projectionError(err)
	}
	return selection, projection, nil
}

func (app *vaultApp) describePlaintext(open openResult, raw wire.MCPToolArguments) (any, error) {
	selection, projection, err := open.oneTimeProjection(raw)
	if err != nil {
		return nil, err
	}
	record, _, err := open.maskedRecord(selection.RecordID)
	if err != nil {
		return nil, err
	}
	lang := langFor("zh-Hans")
	title := record.Title
	if record.MaxSensitivity == vault.L3 || sensitiveTitle(title) || strings.Contains(projection.Text, title) || strings.Contains(title, projection.Text) {
		title = builtinName(lang, record.TemplateID)
	}
	var scope string
	if selection.RecipeID != "" {
		scope = fmt.Sprintf("%s（%s）", lang.recipeLabel(selection.RecipeID), selection.RecipeID)
	} else {
		var labels []string
		for _, field := range record.Fields {
			if slices.Contains(selection.Fields, field.Key) {
				labels = append(labels, field.Label)
			}
		}
		scope = strings.Join(labels, "、")
	}
	if !app.touchActivity(open) {
		return nil, lockedToolError()
	}
	return wire.MCPToolDescribeResult{Summary: fmt.Sprintf("允许助手在聊天中查看「%s」的%s？仅本次查看明文，不修改密级。", title, scope)}, nil
}

type commitArgs struct {
	DraftID         string  `json:"draft_id"`
	ExpectedVersion *uint64 `json:"expected_version"`
}

func commitTarget(name wire.MCPToolName, raw wire.MCPToolArguments) (commitArgs, error) {
	switch name {
	case "personalprofile_lookup", "personalprofile_prepare_draft":
		return commitArgs{}, ext.Unsupported("只读工具不支持审批写入。")
	case "personalprofile_commit_draft":
	default:
		return commitArgs{}, &ext.Error{Code: wire.ErrorCodeNoContribution, Message: "未声明的资料库工具。"}
	}
	var args commitArgs
	if jsonv2.Unmarshal(raw, &args, jsonv2.RejectUnknownMembers(true)) != nil || strings.TrimSpace(args.DraftID) == "" || args.ExpectedVersion == nil {
		return commitArgs{}, &ext.Error{Code: "invalid_params", Message: "提交草稿只能提供原始 draft_id 和 expected_version。"}
	}
	return args, nil
}

func (app *vaultApp) describeDraft(_ context.Context, raw json.RawMessage) (any, error) {
	open, locale, err := app.toolSnapshot()
	if err != nil {
		return nil, err
	}
	var params wire.MCPToolCallParams
	if jsonv2.Unmarshal(raw, &params, jsonv2.RejectUnknownMembers(true)) != nil {
		return nil, draftError(vault.ErrInvalid)
	}
	if params.Contribution == "personalprofile_request_plaintext" {
		return app.describePlaintext(open, params.Args)
	}
	args, err := commitTarget(params.Contribution, params.Args)
	if err != nil {
		return nil, err
	}
	if open.status != vaultReady || open.service == nil {
		return nil, unavailable()
	}
	draft, err := open.service.ValidateDraft(args.DraftID, *args.ExpectedVersion)
	if err != nil {
		return nil, draftError(err)
	}
	lang := langFor(cmp.Or(locale, "zh-Hans"))
	action := lang.t("更新", "Update")
	if draft.Action == "create_record" {
		action = lang.t("新建", "Create")
	}
	summary := fmt.Sprintf(lang.t("%s%s记录 %s。写入字段：%s。当前版本 %d，预期版本 %d。", "%s %s record %s. Fields: %s. Current version %d, expected version %d."),
		action, builtinName(lang, draft.TemplateID), draft.RecordID, draft.Preview, *args.ExpectedVersion, draft.ExpectedVersion)
	if draft.NewSubject {
		summary += lang.t("同时新建「本人」主体。", " Also create the Myself subject.")
	}
	summary += lang.t("L1 字段可在聊天中显示原文。", " L1 fields can appear in chat as plaintext.")
	if !app.touchActivity(open) {
		return nil, lockedToolError()
	}
	return wire.MCPToolDescribeResult{Summary: summary}, nil
}

func (app *vaultApp) commitDraft(_ context.Context, raw json.RawMessage) (any, error) {
	open, _, err := app.toolSnapshot()
	if err != nil {
		return nil, err
	}
	var params wire.MCPToolDoParams
	if jsonv2.Unmarshal(raw, &params, jsonv2.RejectUnknownMembers(true)) != nil || strings.TrimSpace(string(params.RequestID)) == "" || utf8.RuneCountInString(string(params.RequestID)) > 64 {
		return nil, &ext.Error{Code: "invalid_params", Message: "仅接受宿主批准并附带 request_id 的请求。"}
	}
	if params.Contribution == "personalprofile_request_plaintext" {
		_, projection, err := open.oneTimeProjection(params.Args)
		if err != nil {
			return nil, err
		}
		if !app.touchActivity(open) {
			return nil, lockedToolError()
		}
		return wire.MCPToolCallResult{Text: projection.Text}, nil
	}
	args, err := commitTarget(params.Contribution, params.Args)
	if err != nil {
		return nil, err
	}
	if open.status != vaultReady || open.service == nil {
		return nil, unavailable()
	}
	receipt, err := open.service.CommitDraft(args.DraftID, *args.ExpectedVersion, string(params.RequestID))
	if err != nil {
		return nil, draftError(err)
	}
	app.touchActivity(open)
	return wire.MCPToolCallResult{Text: fmt.Sprintf("已保存记录 %s，版本 %d。新字段使用模板默认密级，已有密级不变。仅本人可在主导航「个人档案」手动调整并确认降至 L1；届时原文会进入对话。", receipt.RecordID, receipt.Version)}, nil
}

func draftError(err error) error {
	switch {
	case errors.Is(err, store.ErrLocked):
		return lockedToolError()
	case isConflictError(err):
		return &ext.Error{Code: "conflict", Message: "资料库版本已变化或与草稿不符。请先核对最新资料，勿重试旧审批。"}
	case errors.Is(err, vault.ErrExpired):
		return &ext.Error{Code: "expired", Message: "草稿已过期，不能提交。请本人确认是否重新准备。"}
	case errors.Is(err, vault.ErrReplay):
		return &ext.Error{Code: "replay", Message: "该请求已执行过或结果不确定。请在「个人档案」核对，勿重试。"}
	case errors.Is(err, vault.ErrUncertain):
		return &ext.Error{Code: "uncertain", Message: "写入结果不确定。请本人先在主导航「个人档案」核对，勿自动重试。"}
	case errors.Is(err, vault.ErrForbidden):
		return &ext.Error{Code: "forbidden", Message: "助手不能处理此内容或调整密级。银行卡、证件、健康隐私、车辆、保单和自定义类型记录请本人在主导航「个人档案」手动录入。勿发送或保存密码、密钥等凭据。"}
	case errors.Is(err, vault.ErrInvalid):
		return &ext.Error{Code: "invalid_params", Message: "草稿无效、已失效或字段与模板不符。请核对资料，勿自动重试。"}
	default:
		return unavailable()
	}
}
