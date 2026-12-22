package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	screenHome        = ""
	screenMyCard      = "mycard"
	screenMyCardEdit  = "mycard_edit"
	screenProfile     = "profile"
	screenRecord      = "record"
	screenSensitivity = "sensitivity"
	screenSubjects    = "subjects"
	screenSubjectForm = "subject_form"
	screenRecordForm  = "record_form"
	screenSecurity    = "security"

	recipeAll    = "_all"
	recipeCustom = "_custom"

	maxSegmentedPresets   = 5
	maxSearchLen          = 120
	maxStateIDLen         = 64
	idleLockTimeout       = 15 * time.Minute
	expiryAlertWindowDays = 90
)

var errVaultKeyNotConfigured = errors.New("vault_key is not configured")

type pageState struct {
	Sheet          bool     `json:"sheet,omitempty"`
	Screen         string   `json:"sc,omitempty"`
	Query          string   `json:"q,omitempty"`
	ID             string   `json:"id,omitempty"`
	TemplateID     string   `json:"tm,omitempty"`
	Recipe         string   `json:"rc,omitempty"`
	SelectedFields []string `json:"sf,omitempty"`
	Reveal         bool     `json:"rv,omitempty"`
	Version        uint64   `json:"v,omitempty"`
	Notice         string   `json:"nt,omitempty"`
	NoticeTone     string   `json:"ntt,omitempty"`
}

func (st *pageState) clean() {
	st.Screen = trimCut(st.Screen, maxStateIDLen)
	st.Query = trimCut(st.Query, maxSearchLen)
	st.ID = trimCut(st.ID, maxStateIDLen)
	st.TemplateID = trimCut(st.TemplateID, maxStateIDLen)
	st.Recipe = trimCut(st.Recipe, maxStateIDLen)
	if len(st.SelectedFields) > 32 {
		st.SelectedFields = st.SelectedFields[:32]
	}
	st.Notice = trimCut(st.Notice, 400)
	if st.NoticeTone != "" && st.NoticeTone != wire.TonePositive && st.NoticeTone != wire.ToneCaution && st.NoticeTone != wire.ToneDanger && st.NoticeTone != wire.ToneNeutral {
		st.NoticeTone = ""
	}
}

func trimCut(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > maxRunes {
		return string(r[:maxRunes])
	}
	return s
}

type vaultApp struct {
	mu         sync.Mutex
	dataDir    string
	vaultKey   string
	hub        *ext.Hub
	locale     string
	state      openResult
	lastActive time.Time
	autoLocked bool
	now        func() time.Time
	idleLock   time.Duration
}

func newVaultApp() *vaultApp {
	return &vaultApp{
		now:      time.Now,
		idleLock: idleLockTimeout,
	}
}

func (app *vaultApp) currentTime() time.Time {
	if app.now != nil {
		return app.now()
	}
	return time.Now()
}

func (app *vaultApp) lockTimeout() time.Duration {
	if app.idleLock > 0 {
		return app.idleLock
	}
	return idleLockTimeout
}

func (app *vaultApp) configure(ctx context.Context, dataDir, vaultKey, locale string, hub *ext.Hub) {
	app.mu.Lock()
	defer app.mu.Unlock()
	app.dataDir = dataDir
	app.vaultKey = vaultKey
	app.hub = hub
	app.locale = locale
	app.reloadLocked(ctx)
}

func (app *vaultApp) reload(ctx context.Context) openResult {
	app.mu.Lock()
	defer app.mu.Unlock()
	return app.reloadLocked(ctx)
}

func (app *vaultApp) reloadLocked(ctx context.Context) openResult {
	if app.state.store != nil {
		app.state.store.Lock()
	}
	app.lastActive = time.Time{}
	app.autoLocked = false
	app.state = openVault(ctx, app.dataDir, app.vaultKey, app.hub)
	return app.state
}

func (app *vaultApp) snapshot() (openResult, string) {
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.state.status == vaultReady && app.state.store != nil && app.state.store.KeyMode() == store.KeyModePassphrase {
		if app.state.store.IsLocked() {
			app.endSessionLocked(false)
		} else if !app.lastActive.IsZero() && app.currentTime().Sub(app.lastActive) >= app.lockTimeout() {
			app.endSessionLocked(true)
		}
	}
	return app.state, app.locale
}

func (app *vaultApp) touchActivity(open openResult) bool {
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.state.service != open.service || open.store != nil && open.store.IsLocked() {
		return false
	}
	if open.store != nil && open.store.KeyMode() == store.KeyModePassphrase {
		app.lastActive = app.currentTime()
	}
	return true
}

func (app *vaultApp) wasAutoLocked() bool {
	app.mu.Lock()
	defer app.mu.Unlock()
	return app.autoLocked
}

func (app *vaultApp) canUseKey() bool {
	app.mu.Lock()
	defer app.mu.Unlock()
	return checkKey(app.vaultKey) == keyReady || app.hub != nil
}

func (app *vaultApp) unlock(passphrase string) (openResult, error) {
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.state.status != vaultLockedPassphrase || app.state.store == nil {
		return app.state, store.ErrKeyMode
	}
	if err := app.state.store.Unlock(passphrase); err != nil {
		return app.state, err
	}
	svc := vault.NewService(app.state.store)
	if _, err := svc.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI}); err != nil {
		app.state.store.Lock()
		return app.state, err
	}
	app.state.status = vaultReady
	app.state.service = svc
	app.lastActive = app.currentTime()
	app.autoLocked = false
	return app.state, nil
}

func (app *vaultApp) lockNow() bool {
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.state.status != vaultReady || app.state.store == nil || app.state.store.KeyMode() != store.KeyModePassphrase {
		return false
	}
	app.endSessionLocked(false)
	return true
}

func (app *vaultApp) endSessionLocked(auto bool) {
	app.state.store.Lock()
	app.state.status = vaultLockedPassphrase
	app.state.service = nil
	app.lastActive = time.Time{}
	app.autoLocked = auto
}

func (app *vaultApp) enablePassphrase(newPass string) error {
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.state.status != vaultReady || app.state.store == nil || app.state.store.KeyMode() != store.KeyModeVaultKey {
		return store.ErrKeyMode
	}
	_, err := app.state.store.EnablePassphrase(newPass)
	return app.finishRotationLocked(err)
}

func (app *vaultApp) changePassphrase(curPass, newPass string) error {
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.state.status != vaultReady || app.state.store == nil || app.state.store.KeyMode() != store.KeyModePassphrase || app.state.store.IsLocked() {
		return store.ErrLocked
	}
	_, err := app.state.store.ChangePassphrase(curPass, newPass)
	return app.finishRotationLocked(err)
}

func (app *vaultApp) disablePassphrase(ctx context.Context, curPass string) error {
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.state.status != vaultReady || app.state.store == nil || app.state.store.KeyMode() != store.KeyModePassphrase || app.state.store.IsLocked() {
		return store.ErrLocked
	}
	key := resolveKey(ctx, app.vaultKey, app.hub, true)
	if checkKey(key) != keyReady {
		return errVaultKeyNotConfigured
	}
	_, err := app.state.store.DisablePassphrase(curPass, key)
	return app.finishRotationLocked(err)
}

func (app *vaultApp) finishRotationLocked(err error) error {
	if err != nil && !errors.Is(err, store.ErrDirSync) {
		return err
	}
	if app.state.store.KeyMode() == store.KeyModePassphrase {
		app.lastActive = app.currentTime()
	} else {
		app.lastActive = time.Time{}
	}
	app.autoLocked = false
	return err
}

func (app *vaultApp) render(_ context.Context, request *ext.UIRequest) (*wire.View, error) {
	open, defaultLocale := app.snapshot()
	l := langFor(cmp.Or(request.Locale, defaultLocale, "zh-Hans"))
	var st pageState
	if err := request.DecodeState(&st); err != nil {
		st = pageState{}
	}
	st.clean()
	return app.renderState(open, request, st, l), nil
}

func (app *vaultApp) action(ctx context.Context, request *ext.UIRequest) (*wire.ActionResult, error) {
	open, defaultLocale := app.snapshot()
	l := langFor(cmp.Or(request.Locale, defaultLocale, "zh-Hans"))

	if open.status == vaultLockedPassphrase {
		if request.Action == "unlock" {
			return app.handleUnlockAction(request, l)
		}
		return &wire.ActionResult{View: app.renderBlockedView(open, l)}, nil
	}

	if request.Action == "refresh" && open.status != vaultReady {
		open = app.reload(ctx)
	} else if open.status != vaultReady || open.service == nil {
		return nil, &ext.Error{Code: "invalid", Message: "Vault is not ready"}
	}

	var st pageState
	if err := request.DecodeState(&st); err != nil {
		st = pageState{}
	}
	st.clean()
	st.Notice = ""
	st.NoticeTone = ""
	if request.Action == "refresh" {
		return &wire.ActionResult{View: app.renderState(open, request, st, l)}, nil
	}

	verb, arg, _ := strings.Cut(request.Action, ":")
	svc := open.service
	var toast string

	switch verb {
	case "search":
		st.Screen = screenHome
		st.ID = ""
		st.Query = trimCut(request.Values["q"], maxSearchLen)
		st.Reveal = false
	case "clear_search":
		st.Screen = screenHome
		st.ID = ""
		st.Query = ""
		st.Reveal = false
	case "open_mycard":
		st = pageState{Screen: screenMyCard, Query: st.Query}
	case "back":
		if st.Sheet {
			return &wire.ActionResult{Pop: true}, nil
		}
		switch {
		case arg == "mycard":
			st = pageState{Screen: screenMyCard, Query: st.Query}
		case arg == "subjects":
			st = pageState{Screen: screenSubjects, Query: st.Query}
		case strings.HasPrefix(arg, "record:"):
			id := strings.TrimPrefix(arg, "record:")
			st = pageState{Screen: screenRecord, Query: st.Query, ID: id}
		case arg == "record_cancel" && st.ID != "":
			st = pageState{Screen: screenRecord, Query: st.Query, ID: st.ID}
		default:
			st = pageState{Screen: screenHome, Query: st.Query}
		}
	case "open_profile", "open_pinned_profile", "open_search_profile":
		st = pageState{Screen: screenProfile, Query: st.Query, ID: arg}
	case "open_record", "open_pinned_record", "open_search_record":
		st = pageState{Screen: screenRecord, Query: st.Query, ID: arg}
	case "open_expiry_record":
		recID, _, _ := strings.Cut(arg, ":")
		st = pageState{Screen: screenRecord, Query: st.Query, ID: recID}
	case "open_slot_record":
		_, recID, _ := strings.Cut(arg, ":")
		st = pageState{Screen: screenRecord, Query: st.Query, ID: recID}
	case "side":
		switch arg {
		case "record_new", "empty_record_new":
			st = pageState{Screen: screenRecordForm, Query: st.Query}
		case "security":
			st = pageState{Screen: screenSecurity, Query: st.Query}
		case "lock_now":
			return app.handleLockNowAction(&st, open, request, l)
		default:
			return nil, &ext.Error{Code: "invalid", Message: "Unknown sidebar action"}
		}
	case "nav":
		switch {
		case arg == "mycard_edit":
			st = pageState{Screen: screenMyCardEdit, Query: st.Query}
		case arg == "security":
			st = pageState{Screen: screenSecurity, Query: st.Query}
		case arg == "subjects":
			st = pageState{Screen: screenSubjects, Query: st.Query}
		case arg == "subject_new":
			st = pageState{Screen: screenSubjectForm, Query: st.Query}
		case strings.HasPrefix(arg, "subject_edit:"):
			st = pageState{Screen: screenSubjectForm, Query: st.Query, ID: strings.TrimPrefix(arg, "subject_edit:")}
		case arg == "record_new":
			st = pageState{Screen: screenRecordForm, Query: st.Query}
		case strings.HasPrefix(arg, "record_new:"):
			st = pageState{Screen: screenRecordForm, Query: st.Query, TemplateID: strings.TrimPrefix(arg, "record_new:")}
		case strings.HasPrefix(arg, "record_edit:"):
			st = pageState{Screen: screenRecordForm, Query: st.Query, ID: strings.TrimPrefix(arg, "record_edit:")}
		case strings.HasPrefix(arg, "sensitivity:"):
			st = pageState{Screen: screenSensitivity, Query: st.Query, ID: strings.TrimPrefix(arg, "sensitivity:")}
		default:
			return nil, &ext.Error{Code: "invalid", Message: "Unknown navigation target"}
		}
	case "lock_now":
		return app.handleLockNowAction(&st, open, request, l)
	case "enable_passphrase":
		st.Screen = screenSecurity
		toast = app.handleEnablePassphrase(request, &st, l)
	case "change_passphrase":
		st.Screen = screenSecurity
		toast = app.handleChangePassphrase(request, &st, l)
	case "disable_passphrase":
		st.Screen = screenSecurity
		toast = app.handleDisablePassphrase(ctx, request, &st, l)
	case "pick_template":
		st.Screen = screenRecordForm
		st.ID = ""
		st.TemplateID = arg
	case "set_recipe":
		chosen := cmp.Or(arg, request.Values["recipe"])
		if chosen != "" {
			if chosen == recipeCustom && len(st.SelectedFields) == 0 {
				st.SelectedFields = defaultFieldsForRecipe(svc, st)
			}
			st.Recipe = chosen
		}
	case "apply_fields":
		raw := request.Values["fields"]
		var chosen []string
		if raw != "" {
			if err := json.Unmarshal([]byte(raw), &chosen); err != nil {
				st.Notice = l.t("字段勾选格式无效，请重新选择。", "Invalid field selection. Please pick fields again.")
				st.NoticeTone = wire.ToneCaution
				break
			}
		}
		if len(chosen) == 0 {
			st.Notice = l.t("请至少勾选一个字段。", "Select at least one field.")
			st.NoticeTone = wire.ToneCaution
			break
		}
		st.Recipe = recipeCustom
		st.SelectedFields = chosen
	case "reveal":
		if arg == "on" {
			if !isTrustedDevice(string(request.ViewerDeviceID)) {
				st.Reveal = false
				st.Notice = l.t(
					"无法确认当前设备身份，已拒绝显示原文。请在已配对的设备上重新打开此页面。",
					"Device identity could not be verified. Plaintext reveal was denied; reopen this page on a paired device.",
				)
				st.NoticeTone = wire.ToneDanger
				toast = l.t("设备未通过验证，已拒绝显示原文", "Device not verified; reveal denied")
			} else {
				st.Reveal = true
			}
		} else {
			st.Reveal = false
		}
	case "toggle_pin_record":
		toast = app.handleTogglePinRecord(svc, &st, arg, l)
	case "set_sens", "set_sens_confirm":
		toast = app.handleSetSensitivity(svc, &st, arg, verb == "set_sens_confirm", l)
	case "save_mycard":
		toast = app.handleSaveMyCard(svc, request, &st, l)
	case "save_subject":
		toast = app.handleSaveSubject(svc, request, &st, l)
	case "delete_subject":
		toast = app.handleDeleteSubject(svc, &st, arg, l)
	case "save_record":
		toast = app.handleSaveRecord(svc, request, &st, l)
	case "delete_record":
		toast = app.handleDeleteRecord(svc, &st, arg, l)
	case "delete_profile":
		toast = app.handleDeleteProfile(svc, &st, arg, l)
	default:
		return nil, &ext.Error{Code: "invalid", Message: "Unknown action"}
	}

	if request.UIVersion >= 18 && (verb == "nav" || verb == "side") && (st.Screen == screenMyCardEdit || st.Screen == screenRecordForm) {
		st.Sheet = true
		return &wire.ActionResult{Push: &wire.Push{UI: "declarative", Presentation: wire.PushPresentationSheet, State: ext.EncodeState(st)}}, nil
	}
	if st.Sheet && (verb == "save_record" || verb == "save_mycard") && toast != "" {
		return &wire.ActionResult{Pop: true, Toast: toast}, nil
	}
	view := app.renderState(open, request, st, l)
	return &wire.ActionResult{View: view, Toast: toast}, nil
}

func (app *vaultApp) handleLockNowAction(st *pageState, open openResult, request *ext.UIRequest, l uiLang) (*wire.ActionResult, error) {
	if app.lockNow() {
		return &wire.ActionResult{
			View: renderPassphraseUnlockView(
				l.t("资料库已立即锁定，输入主密码可重新解锁。", "Vault locked. Enter your master passphrase to unlock again."),
				wire.ToneNeutral, false, l,
			),
			Toast: l.t("资料库已锁定", "Vault locked"),
		}, nil
	}
	st.Screen = screenSecurity
	st.Notice = l.t("当前处于免密模式，启用主密码保护后可使用立即锁定与自动锁定。", "Immediate lock is available when master passphrase mode is enabled.")
	st.NoticeTone = wire.ToneCaution
	return &wire.ActionResult{View: app.renderState(open, request, *st, l)}, nil
}

func (app *vaultApp) handleUnlockAction(request *ext.UIRequest, l uiLang) (*wire.ActionResult, error) {
	pass := request.Values["passphrase"]
	if strings.TrimSpace(pass) == "" {
		return &wire.ActionResult{
			View: renderPassphraseUnlockView(
				l.t("请输入主密码后再点击解锁。", "Enter your master passphrase to unlock."),
				wire.ToneCaution, false, l,
			),
		}, nil
	}
	open, err := app.unlock(pass)
	if err != nil {
		var msg string
		switch {
		case errors.Is(err, store.ErrInvalidPassphrase):
			msg = l.t("主密码格式不正确（至少 8 个非空字符），请核对后重试。", "Passphrase must be at least 8 non-blank characters. Check and try again.")
		case errors.Is(err, store.ErrInvalidKey), errors.Is(err, store.ErrCorruptedVault):
			msg = l.t("主密码不正确或密文校验失败，资料库仍保持锁定，原文件未被修改。", "Incorrect passphrase or integrity check failed. The vault remains locked and untouched.")
		case errors.Is(err, store.ErrUnsupportedFormat):
			msg = l.t("资料库格式版本不受支持，原文件已完整保留。", "Unsupported vault format version. Original file preserved.")
		default:
			msg = l.t("解锁资料库失败，请检查本地存储权限后重试。", "Could not unlock the vault. Check local storage permissions and try again.")
		}
		return &wire.ActionResult{
			View: renderPassphraseUnlockView(msg, wire.ToneDanger, false, l),
		}, nil
	}
	st := pageState{Screen: screenHome}
	return &wire.ActionResult{
		View:  app.renderState(open, request, st, l),
		Toast: l.t("资料库已解锁", "Vault unlocked"),
	}, nil
}

func renderPassphraseUnlockView(notice, noticeTone string, autoLocked bool, l uiLang) *wire.View {
	view := &wire.View{NoCache: true, Title: l.appTitle()}
	if notice != "" {
		view.Sections = append(view.Sections, noticeSection(notice, noticeTone, l))
	} else if autoLocked {
		view.Sections = append(view.Sections, noticeSection(
			l.t("超过 15 分钟无操作，资料库已自动锁定。请输入主密码重新解锁。", "Vault auto-locked after 15 minutes of inactivity. Enter your master passphrase to unlock."),
			wire.ToneCaution, l,
		))
	}
	view.Sections = append(view.Sections, wire.Section{
		Key: "passphrase-unlock-sec",
		Footer: l.t(
			"锁定期间助手与所有查询工具均无法读取资料；主密码无法找回，请妥善保留离线备份。",
			"Assistant tools cannot access any data while locked. Master passphrases cannot be recovered; keep an offline backup.",
		),
		Items: []wire.Component{
			{
				Type:     wire.ComponentHeader,
				Key:      "unlock-header",
				Title:    l.t("个人档案已锁定（Argon2id 主密码保护）", "Personal Profile locked (Argon2id passphrase)"),
				Subtitle: l.t("本地 AES-256-GCM 加密 · 15 分钟无操作自动锁定", "Local AES-256-GCM encryption · 15-minute idle auto-lock"),
				Badges: []wire.Badge{
					{Text: l.t("已锁定", "Locked"), Tone: wire.ToneCaution},
				},
			},
			{
				Type:  wire.ComponentText,
				Style: wire.TextStyleBody,
				Key:   "unlock-desc",
				Text: l.t(
					"输入主密码解锁本地加密文件 vault.pv。主密码仅在本机内存参与密钥派生，不回显、不落盘、不会上传云端。",
					"Enter your master passphrase to unlock local encrypted vault.pv. Your passphrase is used only in local memory and is never echoed, saved, or uploaded.",
				),
			},
			{
				Type:        wire.ComponentField,
				Key:         "unlock-passphrase",
				Name:        "passphrase",
				Label:       l.t("主密码", "Master passphrase"),
				Kind:        wire.FieldKindSecret,
				Placeholder: l.t("输入主密码（至少 8 位）", "Enter master passphrase (8+ chars)"),
			},
			{
				Type:   wire.ComponentButton,
				Key:    "unlock-submit",
				Title:  l.t("解锁", "Unlock"),
				Action: &wire.Action{ID: "unlock", Submit: true},
			},
		},
	})
	return view
}

func (app *vaultApp) renderBlockedView(open openResult, l uiLang) *wire.View {
	var title, subtitle, badgeText, badgeTone string
	var items []wire.Component
	var footer string

	switch open.status {
	case vaultLockedPassphrase:
		return renderPassphraseUnlockView("", "", app.wasAutoLocked(), l)
	case vaultMissingKey:
		title = l.t("先设置本地加密密钥", "Set up your local encryption key")
		subtitle = l.t("本地 AES-256-GCM 单文件加密，配置一次即可日常使用", "Local AES-256-GCM encrypted vault, configured once")
		badgeText = l.t("待配置", "Setup needed")
		badgeTone = wire.ToneCaution
		items = []wire.Component{
			{Type: wire.ComponentText, Style: wire.TextStyleBody, Text: l.t(
				"1. 在本机生成 32 字节随机密钥（例如 openssl rand -hex 32），在「设置 › 扩展 › 个人档案」中填写 64 位十六进制值。不要把密钥发到聊天里。",
				"1. Generate 32 random bytes locally (for example: openssl rand -hex 32) and enter the 64 hexadecimal digits in Settings › Extensions › Personal Profile. Never paste the key into chat.",
			)},
			{Type: wire.ComponentText, Style: wire.TextStyleBody, Text: l.t(
				"2. 请在设备和 Persona 之外独立备份密钥。升级快照不包含 Manager 密钥，丢失全部密钥副本将无法恢复数据。",
				"2. Keep an independent backup outside Persona and off this device. Upgrade snapshots do not include Manager secrets, and losing every copy makes the vault unrecoverable.",
			)},
		}
		footer = l.t(
			"每条记录与每个字段均默认从严保护（L1 可对话直出 / L2 默认仅摘要 / L3 绝不进对话）。仅你可在本页调整密级，助手不能降低密级。",
			"Every record and field uses conservative defaults (L1 chat plaintext / L2 masked in chat / L3 local only). Only you can change levels here; the assistant cannot lower sensitivity.",
		)
	case vaultLockedMissingKey:
		title = l.t("资料库已锁定（缺少密钥）", "Vault locked (key missing)")
		subtitle = l.t("检测到已有加密文件 vault.pv，原文件已完整保留", "Existing encrypted vault.pv detected and preserved untouched")
		badgeText = l.t("已保护原文件", "File preserved")
		badgeTone = wire.ToneCaution
		items = []wire.Component{
			{Type: wire.ComponentText, Style: wire.TextStyleBody, Text: l.t(
				"当前数据目录中已存在加密资料库 vault.pv，但未配置 vault_key。扩展已拒绝打开，绝不会静默新建空库或覆盖原文件。",
				"An encrypted vault.pv file already exists in this data directory, but vault_key is not configured. The vault stayed locked and will never create a replacement or overwrite your data.",
			)},
			{Type: wire.ComponentText, Style: wire.TextStyleBody, Text: l.t(
				"请在「设置 › 扩展 › 个人档案」中重新填写独立备份的 64 位十六进制密钥，然后点击下方「重新检查」。",
				"Re-enter your backed-up 64-character hexadecimal key in Settings › Extensions › Personal Profile, then choose Check again.",
			)},
		}
	case vaultInvalidKey:
		title = l.t("密钥格式不正确", "Invalid key format")
		subtitle = l.t("需要 32 字节（64 位十六进制）随机密钥", "Requires 32 random bytes as 64 hexadecimal digits")
		badgeText = l.t("格式无效", "Invalid key")
		badgeTone = wire.ToneDanger
		msg := l.t(
			"当前填写的 vault_key 不是有效的 64 位十六进制字符串。请在「设置 › 扩展 › 个人档案」中修正后重试。",
			"The configured vault_key is not a valid 64-character hexadecimal string. Fix it in Settings › Extensions › Personal Profile and try again.",
		)
		if open.vaultExists {
			msg += " " + l.t("已有加密文件 vault.pv 未被修改。", "Your existing vault.pv file was not modified.")
		}
		items = []wire.Component{{Type: wire.ComponentText, Style: wire.TextStyleBody, Text: msg}}
	case vaultUnsupportedFormat:
		title = l.t("资料库格式不受支持", "Unsupported vault format")
		subtitle = l.t("原加密文件已原样保留，未执行写入", "Original ciphertext preserved without modification")
		badgeText = l.t("版本不兼容", "Unsupported")
		badgeTone = wire.ToneDanger
		items = []wire.Component{{Type: wire.ComponentText, Style: wire.TextStyleBody, Text: l.t(
			"vault.pv 使用了当前扩展不支持的文件格式版本。已拒绝打开并完整保留原文件，请升级扩展或核对备份文件。",
			"vault.pv uses a format version not supported by this extension. The file was left untouched; update the extension or verify your backup.",
		)}}
	case vaultWrongKeyOrCorrupted:
		title = l.t("无法解锁资料库", "Cannot unlock vault")
		subtitle = l.t("密钥不匹配或密文校验失败，已保留原文件", "Key mismatch or integrity check failed; original file preserved")
		badgeText = l.t("校验失败", "Locked")
		badgeTone = wire.ToneDanger
		items = []wire.Component{
			{Type: wire.ComponentText, Style: wire.TextStyleBody, Text: l.t(
				"使用当前 vault_key 解密或校验 vault.pv 失败。为防止数据覆盖，扩展已拒绝打开并完整保留现有文件。",
				"Decrypting or verifying vault.pv with the configured vault_key failed. To protect your data, the extension refused to open and left the existing file intact.",
			)},
			{Type: wire.ComponentText, Style: wire.TextStyleBody, Text: l.t(
				"请确认「设置 › 扩展 › 个人档案」中的密钥与备份一致，或从已验证的备份文件恢复 vault.pv。",
				"Verify that vault_key in Settings › Extensions › Personal Profile matches your backup, or restore vault.pv from a verified backup.",
			)},
		}
	default:
		title = l.t("资料库暂时不可用", "Vault unavailable")
		subtitle = l.t("读取本地存储目录失败，原文件未被覆盖", "Could not access local storage; existing data untouched")
		badgeText = l.t("读取失败", "Unavailable")
		badgeTone = wire.ToneDanger
		items = []wire.Component{{Type: wire.ComponentText, Style: wire.TextStyleBody, Text: l.t(
			"请检查扩展数据目录的读写权限，确认无误后点击「重新检查」。",
			"Check read/write permissions on the extension data directory, then tap Check again.",
		)}}
	}

	sectionItems := make([]wire.Component, 0, len(items)+2)
	sectionItems = append(sectionItems, wire.Component{
		Type:     wire.ComponentHeader,
		Key:      "blocked-header",
		Title:    title,
		Subtitle: subtitle,
		Badges:   []wire.Badge{{Text: badgeText, Tone: badgeTone}},
	})
	sectionItems = append(sectionItems, items...)
	sectionItems = append(sectionItems, wire.Component{
		Type:   wire.ComponentButton,
		Key:    "blocked-refresh",
		Title:  l.t("重新检查", "Check again"),
		Action: &wire.Action{ID: "refresh"},
	})
	return &wire.View{
		NoCache: true,
		Title:   l.appTitle(),
		Sections: []wire.Section{{
			Key:    "blocked-section",
			Footer: footer,
			Items:  sectionItems,
		}},
	}
}

func (app *vaultApp) renderState(open openResult, request *ext.UIRequest, st pageState, l uiLang) *wire.View {
	if open.status != vaultReady || open.service == nil {
		return app.renderBlockedView(open, l)
	}
	svc := open.service
	overview, err := svc.Overview(vault.ActorOwnerUI, app.currentTime(), expiryAlertWindowDays)
	if err != nil {
		return app.renderBlockedView(openResult{status: classifyStoreError(err), vaultExists: true}, l)
	}
	owner, card, alerts := overview.OwnerState, overview.Card, overview.Alerts
	st.Version = owner.Version
	alertMap := make(map[string]vault.ExpiryAlert, len(alerts))
	for _, a := range alerts {
		alertMap[a.RecordID] = a
	}

	// Build Left Pane (PaneSide): navigation, My Card, pinned, 3 calm groups, legacy profiles if any, utilities.
	var searchHits []vault.Hit
	var searchErr bool
	if !st.Sheet && st.Query != "" {
		if res, err := svc.Search(st.Query, vault.ChannelOwnerUI); err == nil {
			searchHits = res.Hits
		} else {
			searchErr = true
		}
	}
	var sideSections []wire.Section
	if !st.Sheet {
		sideSections = app.renderSidePane(open, owner, card, alertMap, searchHits, searchErr, &st, l)
	}

	// Build Right Pane (PaneMain): currently selected screen.
	var title string
	var mainSections []wire.Section

	switch st.Screen {
	case screenMyCardEdit:
		title, mainSections = renderMyCardForm(request, card, &st, l)
	case screenMyCard:
		if isMyCardEmpty(card) {
			title, mainSections = renderMyCardForm(request, card, &st, l)
		} else {
			title, mainSections = app.renderMyCardDetail(svc, request, owner, card, alerts, &st, l)
		}
	case screenSecurity:
		title, mainSections = app.renderSecurityView(open, owner, &st, l)
	case screenProfile:
		if p, ok := findProfile(owner.Profiles, st.ID); ok {
			title, mainSections = app.renderLegacyProfileDetail(svc, request, owner, p, &st, l)
		} else {
			st = pageState{Screen: screenHome, Query: st.Query, Version: owner.Version}
		}
	case screenRecord:
		if r, ok := findRecord(owner.Records, st.ID); ok {
			title, mainSections = app.renderRecordDetail(svc, request, owner, r, alertMap, &st, l)
		} else {
			st = pageState{Screen: screenHome, Query: st.Query, Version: owner.Version}
		}
	case screenSensitivity:
		if r, ok := findRecord(owner.Records, st.ID); ok {
			title, mainSections = renderSensitivityView(r, &st, l)
		} else {
			st = pageState{Screen: screenHome, Query: st.Query, Version: owner.Version}
		}
	case screenSubjects:
		title, mainSections = renderSubjectsView(owner, &st, l)
	case screenSubjectForm:
		title, mainSections = renderSubjectForm(owner, &st, l)
	case screenRecordForm:
		title, mainSections = renderRecordForm(svc, request, owner, card, &st, l)
	}

	if len(mainSections) == 0 {
		st.Screen = screenHome
		st.Reveal = false
		st.Version = owner.Version
		if st.Query != "" {
			title, mainSections = app.renderSearchDefaultMain(svc, request, owner, alertMap, searchHits, searchErr, &st, l)
		} else if isMyCardEmpty(card) {
			title, mainSections = renderMyCardForm(request, card, &st, l)
		} else {
			title, mainSections = app.renderMyCardDetail(svc, request, owner, card, alerts, &st, l)
		}
	}

	if !app.touchActivity(open) {
		return renderPassphraseUnlockView("", "", app.wasAutoLocked(), l)
	}
	st.clean()
	if title == "" {
		title = l.appTitle()
	}

	if request.UIVersion >= 18 {
		compactFormSections(mainSections)
	}
	if st.Sheet {
		for i := range mainSections {
			mainSections[i].Pane = ""
		}
		return &wire.View{NoCache: true, Title: title, Sections: mainSections, State: ext.EncodeState(st)}
	}
	sections := make([]wire.Section, 0, len(sideSections)+len(mainSections))
	sections = append(sections, sideSections...)
	sections = append(sections, mainSections...)

	return &wire.View{
		NoCache: true,
		Title:   title,
		Layout:  wire.LayoutSplit,
		Search: &wire.Search{
			Placeholder: l.t("搜索资料、地址、快捷词、尾号…", "Search records, regions, keywords, last 4…"),
			Value:       st.Query,
			Action:      wire.Action{ID: "search"},
		},
		Sections: sections,
		State:    ext.EncodeState(st),
	}
}

func (app *vaultApp) renderSidePane(
	open openResult,
	owner vault.OwnerState,
	card vault.MyCard,
	alertMap map[string]vault.ExpiryAlert,
	searchHits []vault.Hit,
	searchErr bool,
	st *pageState,
	l uiLang,
) []wire.Section {
	passphraseMode := open.store != nil && open.store.KeyMode() == store.KeyModePassphrase
	var sections []wire.Section

	if st.Query != "" {
		sections = append(sections, renderSideSearchSection(owner, alertMap, searchHits, searchErr, l))
	} else {
		// 1. Top entry: My Card
		sections = append(sections, wire.Section{
			Key:   "side-mycard",
			Pane:  wire.PaneSide,
			Items: []wire.Component{myCardSideRow(card, l)},
		})

		primaryIdentityID := card.IdentityID

		// 2. Optional Pinned section (shown ONLY when pinned items exist)
		var pinnedItems []wire.Component
		var unpinnedProfiles []vault.ProfileInfo
		for _, p := range owner.Profiles {
			if p.Pinned {
				pinnedItems = append(pinnedItems, sideProfileRow(p, "open_pinned_profile", l))
			} else {
				unpinnedProfiles = append(unpinnedProfiles, p)
			}
		}

		var everyday, finance, more []vault.RecordInfo
		for _, r := range owner.Records {
			if r.Pinned {
				pinnedItems = append(pinnedItems, sideRecordRow(r, "open_pinned_record", owner.CustomTypes, alertMap, l))
				continue
			}
			// Primary self identity is represented directly by My Card at the top of the sidebar.
			if r.ID == primaryIdentityID {
				continue
			}
			switch r.TemplateID {
			case "address", "invoice", "contact":
				everyday = append(everyday, r)
			case "document", "bank_card", "vehicle", "insurance", "utility_account":
				finance = append(finance, r)
			default:
				more = append(more, r)
			}
		}

		if len(pinnedItems) > 0 {
			sections = append(sections, wire.Section{
				Key:   "side-pinned",
				Pane:  wire.PaneSide,
				Title: l.t("常用置顶", "Pinned"),
				Items: pinnedItems,
			})
		}

		// 3. Three calm real-item sections (only showing non-empty sections)
		sortGroupRecords(everyday, []string{"address", "invoice", "contact"})
		sortGroupRecords(finance, []string{"document", "bank_card", "vehicle", "insurance", "utility_account"})
		sortGroupRecords(more, []string{"membership", "key_contact", "emergency_health", "custom", "identity"})

		if len(everyday) > 0 {
			sections = append(sections, wire.Section{
				Key:   "side-group-everyday",
				Pane:  wire.PaneSide,
				Title: l.t("常用填表", "Everyday Forms"),
				Items: sideRecordRows(everyday, "open_record", owner.CustomTypes, alertMap, l),
			})
		}
		if len(finance) > 0 {
			sections = append(sections, wire.Section{
				Key:   "side-group-finance",
				Pane:  wire.PaneSide,
				Title: l.t("证件与资产", "Documents & Assets"),
				Items: sideRecordRows(finance, "open_record", owner.CustomTypes, alertMap, l),
			})
		}
		if len(more) > 0 {
			sections = append(sections, wire.Section{
				Key:   "side-group-more",
				Pane:  wire.PaneSide,
				Title: l.t("亲友与更多", "People & More"),
				Items: sideRecordRows(more, "open_record", owner.CustomTypes, alertMap, l),
			})
		}

		// Single calm empty prompt when vault has zero categorized records
		if len(pinnedItems) == 0 && len(everyday) == 0 && len(finance) == 0 && len(more) == 0 && len(unpinnedProfiles) == 0 {
			sections = append(sections, wire.Section{
				Key:  "side-empty",
				Pane: wire.PaneSide,
				Items: []wire.Component{{
					Type:      wire.ComponentRow,
					Key:       "side-empty-add",
					Icon:      wire.NavIconPlus,
					IconColor: "blue",
					Title:     l.t("添加第一条常用资料", "Add your first record"),
					Subtitle:  l.t("收货地址、发票抬头、证件或银行卡", "Address, invoice, document, or bank card"),
					Action:    &wire.Action{ID: "side:empty_record_new"},
				}},
			})
		}

		// 4. Quiet legacy profiles tail section (shown ONLY if upgraded 0.1.x vault still contains profiles)
		if len(unpinnedProfiles) > 0 {
			items := make([]wire.Component, 0, len(unpinnedProfiles))
			for _, p := range unpinnedProfiles {
				items = append(items, sideProfileRow(p, "open_profile", l))
			}
			sections = append(sections, wire.Section{
				Key:   "side-legacy-profiles",
				Pane:  wire.PaneSide,
				Title: l.t("旧版组合（只读）", "Legacy Profiles"),
				Items: items,
			})
		}
	}

	// 5. Compact bottom utility rows
	utilItems := []wire.Component{
		{
			Type:      wire.ComponentRow,
			Key:       "side-util-add",
			Icon:      wire.NavIconPlus,
			IconColor: "blue",
			Title:     l.t("添加资料", "Add record"),
			Action:    &wire.Action{ID: "side:record_new"},
		},
		{
			Type:   wire.ComponentRow,
			Key:    "side-util-security",
			Icon:   wire.NavIconShield,
			Title:  l.t("安全与设置", "Security & Settings"),
			Action: &wire.Action{ID: "side:security"},
		},
	}
	if passphraseMode {
		utilItems = append(utilItems, wire.Component{
			Type:   wire.ComponentRow,
			Key:    "side-util-lock",
			Icon:   wire.NavIconLock,
			Title:  l.t("立即锁定", "Lock now"),
			Action: &wire.Action{ID: "side:lock_now"},
		})
	}
	sections = append(sections, wire.Section{
		Key:   "side-utilities",
		Pane:  wire.PaneSide,
		Items: utilItems,
	})
	return sections
}

func renderSideSearchSection(
	owner vault.OwnerState,
	alertMap map[string]vault.ExpiryAlert,
	hits []vault.Hit,
	searchErr bool,
	l uiLang,
) wire.Section {
	if searchErr {
		return wire.Section{
			Key:  "side-search-err",
			Pane: wire.PaneSide,
			Link: &wire.SectionLink{Title: l.t("清除", "Clear"), Action: wire.Action{ID: "clear_search"}},
			Items: []wire.Component{{
				Type:  wire.ComponentRow,
				Key:   "side-search-err-row",
				Icon:  wire.NavIconWarning,
				Title: l.t("搜索失败，请重试", "Search failed"),
			}},
		}
	}
	if len(hits) == 0 {
		return wire.Section{
			Key:   "side-search-empty",
			Pane:  wire.PaneSide,
			Title: l.t("搜索结果", "Search Results"),
			Link:  &wire.SectionLink{Title: l.t("清除", "Clear"), Action: wire.Action{ID: "clear_search"}},
			Items: []wire.Component{{
				Type:     wire.ComponentRow,
				Key:      "side-search-none",
				Icon:     wire.NavIconSearch,
				Title:    l.t("没有匹配的资料", "No matching items"),
				Subtitle: l.t("可搜名称、快捷词、省市区或尾号", "Try name, keywords, city, or last 4"),
			}},
		}
	}

	items := make([]wire.Component, 0, len(hits))
	for _, hit := range hits {
		if hit.ProfileID != "" {
			items = append(items, wire.Component{
				Type:     wire.ComponentRow,
				Key:      "side-hit-p-" + hit.ProfileID,
				Icon:     wire.NavIconList,
				Title:    hit.Title,
				Subtitle: l.t("旧版组合", "Legacy profile"),
				Action:   &wire.Action{ID: "open_search_profile:" + hit.ProfileID},
			})
			continue
		}
		row := wire.Component{
			Type:     wire.ComponentRow,
			Key:      "side-hit-r-" + hit.RecordID,
			Icon:     templateDisplayIcon(hit.TemplateID, owner.CustomTypes, l),
			Title:    hit.Title,
			Subtitle: templateDisplayName(hit.TemplateID, owner.CustomTypes, l),
			Action:   &wire.Action{ID: "open_search_record:" + hit.RecordID},
		}
		if alert, ok := alertMap[hit.RecordID]; ok {
			b := expiryAlertBadge(alert, l)
			row.Badge = &b
		}
		items = append(items, row)
	}
	return wire.Section{
		Key:   "side-search-results",
		Pane:  wire.PaneSide,
		Title: l.t(fmt.Sprintf("搜索结果（%d）", len(items)), fmt.Sprintf("Search Results (%d)", len(items))),
		Link:  &wire.SectionLink{Title: l.t("清除", "Clear"), Action: wire.Action{ID: "clear_search"}},
		Items: items,
	}
}

func (app *vaultApp) renderSearchDefaultMain(
	svc *vault.Service,
	request *ext.UIRequest,
	owner vault.OwnerState,
	alertMap map[string]vault.ExpiryAlert,
	hits []vault.Hit,
	searchErr bool,
	st *pageState,
	l uiLang,
) (string, []wire.Section) {
	if !searchErr && len(hits) > 0 {
		first := hits[0]
		if first.RecordID != "" {
			if r, ok := findRecord(owner.Records, first.RecordID); ok {
				st.Screen = screenRecord
				st.ID = r.ID
				return app.renderRecordDetail(svc, request, owner, r, alertMap, st, l)
			}
		} else if first.ProfileID != "" {
			if p, ok := findProfile(owner.Profiles, first.ProfileID); ok {
				st.Screen = screenProfile
				st.ID = p.ID
				return app.renderLegacyProfileDetail(svc, request, owner, p, st, l)
			}
		}
	}
	return l.t("搜索结果", "Search Results"), []wire.Section{{
		Key:  "main-search-empty",
		Pane: wire.PaneMain,
		Items: []wire.Component{{
			Type:   wire.ComponentEmpty,
			Key:    "main-search-no-match",
			Icon:   wire.NavIconSearch,
			Title:  l.t("没有匹配的资料", "No matching items"),
			Detail: l.t("支持按名称、快捷词、省市区及手机号/税号/账号尾号搜索。", "Search by title, keywords, region, or last 4 digits."),
		}},
	}}
}

func sortGroupRecords(records []vault.RecordInfo, templateOrder []string) {
	rank := make(map[string]int, len(templateOrder))
	for i, id := range templateOrder {
		rank[id] = i
	}
	slices.SortStableFunc(records, func(a, b vault.RecordInfo) int {
		ra, oka := rank[a.TemplateID]
		if !oka {
			ra = len(templateOrder)
		}
		rb, okb := rank[b.TemplateID]
		if !okb {
			rb = len(templateOrder)
		}
		return cmp.Or(cmp.Compare(ra, rb), cmp.Compare(a.Title, b.Title), cmp.Compare(a.ID, b.ID))
	})
}

func maskPhoneForUI(phone string) string {
	phone = strings.TrimSpace(phone)
	if len(phone) == 11 {
		allDigits := true
		for i := 0; i < len(phone); i++ {
			if phone[i] < '0' || phone[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return phone[:3] + "****" + phone[7:]
		}
	}
	if phone == "" {
		return ""
	}
	return "****"
}

func maskEmailForUI(email string) string {
	email = strings.TrimSpace(email)
	if email == "" {
		return ""
	}
	at := strings.IndexByte(email, '@')
	if at <= 0 || at >= len(email)-1 {
		return "****"
	}
	initial, _ := utf8.DecodeRuneInString(email)
	return string(initial) + "***" + email[at:]
}

func avatarInitials(publicName string, l uiLang) string {
	publicName = strings.TrimSpace(publicName)
	if publicName == "" {
		return l.t("我", "Me")
	}
	r, _ := utf8.DecodeRuneInString(publicName)
	if unicode.Is(unicode.Han, r) {
		return string(r)
	}
	if unicode.IsLetter(r) || unicode.IsDigit(r) {
		parts := strings.Fields(publicName)
		if len(parts) >= 2 {
			r1, _ := utf8.DecodeRuneInString(parts[0])
			r2, _ := utf8.DecodeRuneInString(parts[1])
			return strings.ToUpper(string(r1) + string(r2))
		}
		return strings.ToUpper(string(r))
	}
	return l.t("我", "Me")
}

func myCardSideRow(card vault.MyCard, l uiLang) wire.Component {
	if isMyCardEmpty(card) {
		return wire.Component{
			Type:      wire.ComponentRow,
			Key:       "side-nav-mycard",
			Icon:      wire.NavIconPerson,
			IconColor: "blue",
			Title:     l.t("我的名片", "My Card"),
			Subtitle:  l.t("设置称呼、手机号与邮箱", "Set up name, phone & email"),
			Action:    &wire.Action{ID: "open_mycard"},
		}
	}
	pubName := card.PublicName
	title := l.t("我的名片", "My Card")
	val := ""
	if pubName != "" {
		title = pubName
		val = l.t("我的名片", "My Card")
	}
	var subParts []string
	if mp := maskPhoneForUI(card.Phone); mp != "" {
		subParts = append(subParts, mp)
	}
	if me := maskEmailForUI(card.Email); me != "" {
		subParts = append(subParts, me)
	}
	if len(subParts) == 0 && card.DefaultCity != "" {
		subParts = append(subParts, card.DefaultCity)
	}
	sub := strings.Join(subParts, " · ")
	if sub == "" {
		sub = l.t("我的名片", "My Card")
	}
	return wire.Component{
		Type:     wire.ComponentRow,
		Key:      "side-nav-mycard",
		Avatar:   &wire.Avatar{Text: avatarInitials(pubName, l)},
		Title:    title,
		Subtitle: sub,
		Value:    val,
		Action:   &wire.Action{ID: "open_mycard"},
	}
}

func sideRecordRows(records []vault.RecordInfo, actionPrefix string, customTypes []vault.CustomType, alertMap map[string]vault.ExpiryAlert, l uiLang) []wire.Component {
	out := make([]wire.Component, 0, len(records))
	for _, r := range records {
		out = append(out, sideRecordRow(r, actionPrefix, customTypes, alertMap, l))
	}
	return out
}

func sideRecordRow(r vault.RecordInfo, actionPrefix string, customTypes []vault.CustomType, alertMap map[string]vault.ExpiryAlert, l uiLang) wire.Component {
	row := wire.Component{
		Type:     wire.ComponentRow,
		Key:      "side-" + actionPrefix + "-" + r.ID,
		Icon:     templateDisplayIcon(r.TemplateID, customTypes, l),
		Title:    r.Title,
		Subtitle: calmRecordSubtitle(r, customTypes, alertMap, l),
		Action:   &wire.Action{ID: actionPrefix + ":" + r.ID},
	}
	if r.Pinned {
		row.IconColor = "amber"
	}
	// Surface status badge ONLY on expiring/expired documents.
	if alert, ok := alertMap[r.ID]; ok {
		b := expiryAlertBadge(alert, l)
		row.Badge = &b
		if alert.DaysLeft <= 0 {
			row.IconColor = "red"
		} else {
			row.IconColor = "amber"
		}
	}
	return row
}

func sideProfileRow(p vault.ProfileInfo, actionPrefix string, l uiLang) wire.Component {
	row := wire.Component{
		Type:     wire.ComponentRow,
		Key:      "side-" + actionPrefix + "-" + p.ID,
		Icon:     wire.NavIconList,
		Title:    p.Title,
		Subtitle: l.t("旧版组合", "Legacy profile"),
		Action:   &wire.Action{ID: actionPrefix + ":" + p.ID},
	}
	if p.Pinned {
		row.Icon = wire.NavIconStar
		row.IconColor = "amber"
	}
	return row
}

// calmRecordSubtitle returns a concise, privacy-safe subtitle for a record row or header
// without ever leaking unmasked L2/L3 plaintext.
func calmRecordSubtitle(r vault.RecordInfo, customTypes []vault.CustomType, alertMap map[string]vault.ExpiryAlert, l uiLang) string {
	if alert, ok := alertMap[r.ID]; ok {
		return l.t("到期：", "Expires: ") + alert.ExpiryDate
	}
	maskedByKey := make(map[string]string, len(r.Fields))
	for _, f := range r.Fields {
		maskedByKey[f.Key] = f.MaskedValue
	}
	switch r.TemplateID {
	case "contact":
		var parts []string
		if v := maskedByKey["phone"]; v != "" && v != "****" {
			parts = append(parts, v)
		}
		if v := maskedByKey["email"]; v != "" && v != "****" {
			parts = append(parts, v)
		}
		if len(parts) > 0 {
			return strings.Join(parts, " · ")
		}
	case "address":
		if v := maskedByKey["phone"]; v != "" && v != "****" {
			return l.templateName(r.TemplateID) + " · " + v
		}
	case "invoice":
		if v := maskedByKey["tax_id"]; v != "" && v != "****" {
			return l.t("税号 ", "Tax ID ") + v
		}
	case "bank_card":
		if v := maskedByKey["card_number"]; v != "" && v != "****" {
			return v
		}
	case "document":
		if v := maskedByKey["doc_number"]; v != "" && v != "****" {
			return v
		}
	case "vehicle":
		if v := maskedByKey["plate_number"]; v != "" && v != "****" {
			return v
		}
	case "insurance":
		if v := maskedByKey["policy_number"]; v != "" && v != "****" {
			return v
		}
	case "membership":
		if v := maskedByKey["member_number"]; v != "" && v != "****" {
			return v
		}
	case "utility_account":
		if v := maskedByKey["account_number"]; v != "" && v != "****" {
			return v
		}
	case "key_contact":
		if v := maskedByKey["phone"]; v != "" && v != "****" {
			return v
		}
	case "emergency_health":
		if v := maskedByKey["emergency_contact_phone"]; v != "" && v != "****" {
			return l.t("紧急电话 ", "SOS ") + v
		}
	}
	if kw := joinKeywords(r.Alias, r.Tags); kw != "" {
		return kw
	}
	return templateDisplayName(r.TemplateID, customTypes, l)
}

func (app *vaultApp) renderMyCardDetail(
	svc *vault.Service,
	request *ext.UIRequest,
	owner vault.OwnerState,
	card vault.MyCard,
	alerts []vault.ExpiryAlert,
	st *pageState,
	l uiLang,
) (string, []wire.Section) {
	deviceDenied := false
	if st.Reveal && !isTrustedDevice(string(request.ViewerDeviceID)) {
		st.Reveal = false
		deviceDenied = true
	}

	var sections []wire.Section
	if st.Notice != "" {
		sections = append(sections, noticeSection(st.Notice, st.NoticeTone, l))
	} else if deviceDenied {
		sections = append(sections, noticeSection(
			l.t("无法确认当前设备身份，已拒绝显示原文。请在已配对的设备上重新打开。", "Device identity could not be verified. Plaintext reveal was denied; reopen on a paired device."),
			wire.ToneDanger, l,
		))
	}

	pubName := card.PublicName
	headTitle := cmp.Or(pubName, l.t("我的名片", "My Card"))
	if st.Reveal && card.Name != "" {
		headTitle = card.Name
	}
	headSub := l.t("我的名片", "My Card")
	if card.DefaultCity != "" {
		headSub += " · " + card.DefaultCity
	}

	sections = append(sections, wire.Section{
		Key:  "mc-head",
		Pane: wire.PaneMain,
		Link: &wire.SectionLink{Title: l.t("编辑", "Edit"), Action: wire.Action{ID: "nav:mycard_edit"}},
		Items: []wire.Component{{
			Type:     wire.ComponentHeader,
			Key:      "mc-header",
			Avatar:   &wire.Avatar{Text: avatarInitials(pubName, l)},
			Title:    headTitle,
			Subtitle: headSub,
		}},
	})

	var rows []wire.Component
	var chips []chipPair
	native := nativeCopyEnabled(request)
	add := func(key, title, text, preview string) {
		if text == "" {
			return
		}
		field, ok := cardField(owner, card, key)
		if !ok || field.EffectiveSensitivity == vault.L3 {
			preview = "****"
		}
		row := wire.Component{Type: wire.ComponentRow, Key: "mc-row-" + key, Title: title, Value: preview}
		if st.Reveal {
			row.Value = text
			if !native {
				chips = append(chips, chipPair{title, text})
			}
		}
		if native && ok {
			addRowCopy(&row, text, field.EffectiveSensitivity, l)
		}
		rows = append(rows, row)
	}
	add("name", l.t("姓名", "Name"), card.Name, cmp.Or(pubName, "****"))
	if card.Gender != "" {
		add("gender", l.t("性别", "Gender"), l.genderLabel(card.Gender), l.genderLabel(card.Gender))
	}
	add("display_name", l.t("对外称呼", "Display Name"), card.DisplayName, card.PublicName)
	add("phone", l.t("常用手机号", "Mobile Phone"), card.Phone, maskPhoneForUI(card.Phone))
	add("email", l.t("常用邮箱", "Email"), card.Email, maskEmailForUI(card.Email))

	if native {
		if address, ok := findRecord(owner.Records, card.AddressID); ok {
			for _, recipe := range address.AvailableRecipes {
				if recipe.ID != "delivery_full" && recipe.ID != "address_full" {
					continue
				}
				selection := vault.Selection{RecordID: address.ID, RecipeID: recipe.ID}
				proj, err := svc.Project(selection, vault.View{Channel: vault.ChannelOwnerUI, Reveal: true, ViewerDeviceID: string(request.ViewerDeviceID)})
				if err == nil {
					if action := copyAction("mc-address", proj.Text, proj.Sensitivity, l); action != nil {
						rows = append(rows, wire.Component{Type: wire.ComponentButton, Key: "mc-address", Title: l.t("复制收货地址", "Copy delivery address"), Action: action})
					}
				}
				break
			}
		}
		rows = append(rows, revealButton(st.Reveal, l))
	} else if st.Reveal && len(chips) > 0 {
		rows = append(rows,
			wire.Component{
				Type: wire.ComponentMarkdown,
				Key:  "mc-chips",
				Text: formatChipsMarkdown(chips),
			},
			wire.Component{
				Type:  wire.ComponentText,
				Key:   "mc-chips-caption",
				Style: wire.TextStyleCaption,
				Text:  l.t("点击任意高亮字段值可直接复制单项", "Tap any highlighted field value to copy it individually"),
			},
			wire.Component{
				Type:   wire.ComponentButton,
				Key:    "mc-hide-btn",
				Title:  l.t("隐藏原文", "Hide plaintext"),
				Action: &wire.Action{ID: "reveal:off"},
			},
		)
	} else if !isMyCardEmpty(card) {
		rows = append(rows, wire.Component{
			Type:   wire.ComponentButton,
			Key:    "mc-reveal-btn",
			Title:  l.t("显示原文并复制", "Reveal to copy"),
			Action: &wire.Action{ID: "reveal:on"},
		})
	}

	if len(rows) > 0 {
		sections = append(sections, wire.Section{
			Key:   "mc-fields",
			Pane:  wire.PaneMain,
			Title: l.t("基本资料", "Contact Info"),
			Items: rows,
		})
	}

	// Quiet transparency line
	if summary := strings.TrimSpace(card.PublicSummary); summary != "" {
		row := wire.Component{
			Type:     wire.ComponentRow,
			Key:      "mc-public-summary",
			Icon:     wire.NavIconShield,
			Title:    l.t("对话默认摘要", "Default chat summary"),
			Subtitle: summary,
		}
		if id := card.IdentityID; id != "" {
			row.Value = l.t("密级与权限", "Permissions")
			row.Action = &wire.Action{ID: "nav:sensitivity:" + id}
		}
		sections = append(sections, wire.Section{
			Key:   "mc-privacy",
			Pane:  wire.PaneMain,
			Items: []wire.Component{row},
		})
	}

	// Non-sensitive expiry alerts on overview when documents or dated records are expiring/expired
	if len(alerts) > 0 {
		sections = append(sections, expiryAlertsSection(owner, alerts, l))
	}

	return l.t("我的名片", "My Card"), sections
}

func expiryAlertBadge(alert vault.ExpiryAlert, l uiLang) wire.Badge {
	switch {
	case alert.DaysLeft < 0:
		days := -alert.DaysLeft
		return wire.Badge{
			Text: l.t(fmt.Sprintf("已过期 %d 天", days), fmt.Sprintf("Expired %dd ago", days)),
			Tone: wire.ToneDanger,
		}
	case alert.DaysLeft == 0:
		return wire.Badge{
			Text: l.t("今天到期", "Expires today"),
			Tone: wire.ToneDanger,
		}
	default:
		return wire.Badge{
			Text: l.t(fmt.Sprintf("剩余 %d 天", alert.DaysLeft), fmt.Sprintf("%dd left", alert.DaysLeft)),
			Tone: wire.ToneCaution,
		}
	}
}

// expiryAlertsSection renders a compact, non-sensitive expiry section across documents, vehicles, policies, memberships, and custom types.
// It uses only ExpiryAlert metadata and never displays L3 values.
func expiryAlertsSection(owner vault.OwnerState, alerts []vault.ExpiryAlert, l uiLang) wire.Section {
	recTitles := make(map[string]string, len(owner.Records))
	for _, r := range owner.Records {
		recTitles[r.ID] = r.Title
	}
	hasExpired := false
	items := make([]wire.Component, 0, len(alerts))
	for _, a := range alerts {
		badge := expiryAlertBadge(a, l)
		title := strings.TrimSpace(a.DocType)
		if title == "" {
			recTitle := strings.TrimSpace(recTitles[a.RecordID])
			alertTitle := strings.TrimSpace(a.Title)
			switch {
			case a.TemplateID == "document":
				title = l.t("个人证件", "Personal Document")
			case recTitle != "" && alertTitle != "" && recTitle != alertTitle:
				title = recTitle + " · " + alertTitle
			default:
				title = cmp.Or(recTitle, alertTitle, templateDisplayName(a.TemplateID, owner.CustomTypes, l))
			}
		}
		icon := wire.NavIconCalendar
		iconColor := "amber"
		if a.DaysLeft <= 0 {
			hasExpired = true
			icon = wire.NavIconWarning
			iconColor = "red"
		} else if a.DaysLeft <= 30 {
			icon = wire.NavIconWarning
			iconColor = "amber"
		}
		itemKey := "expiry-alert-" + a.RecordID
		actionID := "open_expiry_record:" + a.RecordID
		if a.FieldKey != "" && a.FieldKey != "expiry_date" {
			itemKey += "-" + a.FieldKey
			actionID += ":" + a.FieldKey
		}
		items = append(items, wire.Component{
			Type:      wire.ComponentRow,
			Key:       itemKey,
			Icon:      icon,
			IconColor: iconColor,
			Title:     title,
			Subtitle:  l.t("到期日期：", "Expires: ") + a.ExpiryDate,
			Badge:     &badge,
			Action:    &wire.Action{ID: actionID},
		})
	}
	secColor := "amber"
	if hasExpired {
		secColor = "red"
	}
	return wire.Section{
		Key:       "home-expiry-alerts",
		Pane:      wire.PaneMain,
		Title:     l.t(fmt.Sprintf("到期提醒（%d）", len(alerts)), fmt.Sprintf("Expiry alerts (%d)", len(alerts))),
		Icon:      wire.NavIconWarning,
		IconColor: secColor,
		Footer:    l.t("点击条目查看或更新；提醒卡片不展示敏感号码。", "Tap an item to view or update; sensitive numbers are never displayed here."),
		Items:     items,
	}
}

func (app *vaultApp) renderSecurityView(open openResult, owner vault.OwnerState, st *pageState, l uiLang) (string, []wire.Section) {
	passphraseMode := open.store != nil && open.store.KeyMode() == store.KeyModePassphrase

	var sections []wire.Section
	if st.Notice != "" {
		sections = append(sections, noticeSection(st.Notice, st.NoticeTone, l))
	}

	// Section 1: Current protection status + immediate lock when in passphrase mode.
	var statusItems []wire.Component
	var statusFooter string
	if passphraseMode {
		statusItems = append(statusItems,
			wire.Component{
				Type:     wire.ComponentHeader,
				Key:      "sec-header",
				Title:    l.t("Argon2id 主密码保护已启用", "Argon2id master passphrase enabled"),
				Subtitle: l.t("主密码仅在本机内存派生密钥；每次解锁后 15 分钟无操作将自动重新锁定", "Derived locally in memory via Argon2id; auto-locks after 15 minutes of inactivity"),
				Badges: []wire.Badge{
					{Text: l.t("主密码已启用", "Passphrase active"), Tone: wire.TonePositive},
				},
				Facts: []wire.Fact{
					{Label: l.t("保护模式", "Protection"), Value: l.t("Argon2id 主密码（已解锁）", "Argon2id passphrase (unlocked)")},
					{Label: l.t("空闲锁定", "Auto-lock"), Value: l.t("15 分钟无操作", "15 minutes idle")},
					{Label: l.t("资料版本", "Version"), Value: strconv.FormatUint(owner.Version, 10)},
				},
			},
			wire.Component{
				Type:   wire.ComponentButton,
				Key:    "sec-lock-now",
				Title:  l.t("立即锁定", "Lock now"),
				Action: &wire.Action{ID: "lock_now"},
			},
		)
		statusFooter = l.t(
			"锁定后将立即清除内存密钥，所有页面与助手工具均无法读取资料，直至重新输入主密码。",
			"Locking clears the in-memory derived key immediately; pages and assistant tools cannot read data until unlocked again.",
		)
	} else {
		statusItems = append(statusItems, wire.Component{
			Type:     wire.ComponentHeader,
			Key:      "sec-header",
			Title:    l.t("当前为免密模式（vault_key）", "Key mode active (vault_key)"),
			Subtitle: l.t("由宿主托管或手动配置的 32 字节随机密钥解封本地数据密钥（DEK），适合高频日常使用", "Unlocked by the 32-byte random vault_key managed by Persona or configured manually"),
			Facts: []wire.Fact{
				{Label: l.t("保护模式", "Protection"), Value: l.t("免密模式（vault_key）", "Key mode (vault_key)")},
				{Label: l.t("自动锁定", "Auto-lock"), Value: l.t("启用主密码后开启（15 分钟）", "Active after enabling passphrase (15m)")},
				{Label: l.t("资料版本", "Version"), Value: strconv.FormatUint(owner.Version, 10)},
			},
		})
	}
	sections = append(sections, wire.Section{
		Key:    "sec-status",
		Pane:   wire.PaneMain,
		Footer: statusFooter,
		Items:  statusItems,
	})

	// Subjects management entry (cleanly accessible from Settings without cluttering the sidebar)
	sections = append(sections, wire.Section{
		Key:   "sec-manage",
		Pane:  wire.PaneMain,
		Title: l.t("通用管理", "General"),
		Items: []wire.Component{{
			Type:     wire.ComponentRow,
			Key:      "sec-subjects-row",
			Icon:     wire.NavIconPerson,
			Title:    l.t("归属人管理（本人 / 家人 / 公司）", "Subjects (People & Orgs)"),
			Subtitle: l.t("仅在添加多位归属人后，表单中才会显示归属人选择项", "Subject selector appears in forms only when multiple subjects exist"),
			Value:    strconv.Itoa(len(owner.Subjects)),
			Action:   &wire.Action{ID: "nav:subjects"},
		}},
	})

	if !passphraseMode {
		// Enable master passphrase section
		if owner.Version == 0 {
			sections = append(sections, wire.Section{
				Key:   "sec-enable",
				Pane:  wire.PaneMain,
				Title: l.t("启用主密码保护", "Enable master passphrase"),
				Icon:  wire.NavIconLock,
				Items: []wire.Component{
					{
						Type:  wire.ComponentText,
						Style: wire.TextStyleBody,
						Key:   "sec-enable-empty",
						Text: l.t(
							"资料库尚未写入加密文件 vault.pv。请先填写我的名片或新建第一条记录，再返回此处启用主密码保护。",
							"No encrypted vault.pv file exists yet. Set up My Card or create your first record before enabling a master passphrase.",
						),
					},
					{
						Type:   wire.ComponentButton,
						Key:    "sec-create-first",
						Title:  l.t("去新建第一条记录", "Create first record"),
						Action: &wire.Action{ID: "nav:record_new"},
					},
				},
			})
			return l.t("安全与设置", "Security & Settings"), sections
		}

		warnBadge := wire.Badge{Text: l.t("不可逆警示", "Important"), Tone: wire.ToneDanger}
		sections = append(sections, wire.Section{
			Key:   "sec-enable",
			Pane:  wire.PaneMain,
			Title: l.t("启用主密码保护", "Enable master passphrase"),
			Icon:  wire.NavIconLock,
			Footer: l.t(
				"主密码至少 8 位且不会回显、不会上传；启用后每次重启或空闲 15 分钟需重新输入主密码解锁。",
				"Passphrase must be at least 8 characters and is never echoed or uploaded; the vault locks on restart and after 15 minutes idle.",
			),
			Items: []wire.Component{
				{
					Type:      wire.ComponentRow,
					Key:       "sec-enable-warn",
					Icon:      wire.NavIconWarning,
					IconColor: "red",
					Title:     l.t("启用前必读安全警示", "Read carefully before enabling"),
					Subtitle: l.t(
						"启用主密码将轮换全新数据密钥并重新加密全库；历史托管密钥将永久失效；主密码无法找回，请确保已有离线备份。",
						"Enabling a master passphrase rotates a fresh data key (DEK) and re-encrypts the vault; previous vault_key secrets will permanently stop working; a forgotten passphrase cannot be recovered, so keep an offline backup.",
					),
					Badge: &warnBadge,
				},
				{
					Type:        wire.ComponentField,
					Key:         "sec-new-pass",
					Name:        "new_passphrase",
					Label:       l.t("新主密码（至少 8 位）", "New master passphrase (8+ chars)"),
					Kind:        wire.FieldKindSecret,
					Placeholder: l.t("输入至少 8 位主密码", "At least 8 non-blank characters"),
				},
				{
					Type:        wire.ComponentField,
					Key:         "sec-confirm-pass",
					Name:        "confirm_passphrase",
					Label:       l.t("确认新主密码", "Confirm new passphrase"),
					Kind:        wire.FieldKindSecret,
					Placeholder: l.t("再次输入新主密码", "Re-enter new passphrase"),
				},
				{
					Type:  wire.ComponentField,
					Key:   "sec-ack-rotate",
					Name:  "ack_rotate",
					Label: l.t("我已知晓：将轮换数据密钥、历史托管密钥永久失效、主密码无法找回且已做好离线备份", "I understand: DEK will rotate, old vault_key will stop working, passphrase cannot be recovered, and I have an offline backup"),
					Kind:  wire.FieldKindToggle,
					Value: "false",
				},
				{
					Type:  wire.ComponentButton,
					Key:   "sec-enable-btn",
					Title: l.t("启用主密码并轮换密钥", "Enable passphrase & rotate DEK"),
					Action: &wire.Action{
						ID:     "enable_passphrase",
						Submit: true,
						Confirm: l.t(
							"确认启用主密码？系统将生成全新数据密钥并重新加密全库，历史托管密钥将永久失效，且主密码无法找回。",
							"Enable master passphrase now? A fresh DEK will re-encrypt the entire vault, old vault_key secrets will permanently stop working, and forgotten passphrases cannot be recovered.",
						),
					},
				},
			},
		})
		return l.t("安全与设置", "Security & Settings"), sections
	}

	// Passphrase mode: Change passphrase + Disable passphrase.
	sections = append(sections, wire.Section{
		Key:   "sec-change",
		Pane:  wire.PaneMain,
		Title: l.t("修改主密码", "Change master passphrase"),
		Icon:  wire.NavIconEdit,
		Footer: l.t(
			"修改主密码会同步轮换全新数据密钥并重新加密全库，旧主密码将立即失效。",
			"Changing your passphrase also rotates a brand-new DEK and re-encrypts the vault; your previous passphrase stops working immediately.",
		),
		Items: []wire.Component{
			{
				Type:        wire.ComponentField,
				Key:         "sec-chg-cur",
				Name:        "change_current_passphrase",
				Label:       l.t("当前主密码", "Current master passphrase"),
				Kind:        wire.FieldKindSecret,
				Placeholder: l.t("输入当前主密码", "Enter current passphrase"),
			},
			{
				Type:        wire.ComponentField,
				Key:         "sec-chg-new",
				Name:        "change_new_passphrase",
				Label:       l.t("新主密码（至少 8 位）", "New master passphrase (8+ chars)"),
				Kind:        wire.FieldKindSecret,
				Placeholder: l.t("输入至少 8 位新主密码", "At least 8 non-blank characters"),
			},
			{
				Type:        wire.ComponentField,
				Key:         "sec-chg-confirm",
				Name:        "change_confirm_passphrase",
				Label:       l.t("确认新主密码", "Confirm new passphrase"),
				Kind:        wire.FieldKindSecret,
				Placeholder: l.t("再次输入新主密码", "Re-enter new passphrase"),
			},
			{
				Type:   wire.ComponentButton,
				Key:    "sec-chg-btn",
				Title:  l.t("更新主密码", "Update passphrase"),
				Action: &wire.Action{ID: "change_passphrase", Submit: true},
			},
		},
	})

	if !app.canUseKey() {
		noKeyBadge := wire.Badge{Text: l.t("需先配置 vault_key", "vault_key required"), Tone: wire.ToneCaution}
		sections = append(sections, wire.Section{
			Key:   "sec-disable",
			Pane:  wire.PaneMain,
			Title: l.t("关闭主密码并切回免密模式", "Disable passphrase (switch to key mode)"),
			Icon:  wire.NavIconUnlock,
			Items: []wire.Component{{
				Type:      wire.ComponentRow,
				Key:       "sec-dis-nokey",
				Icon:      wire.NavIconWarning,
				IconColor: "amber",
				Title:     l.t("尚未配置有效的 vault_key", "Valid vault_key not configured"),
				Subtitle: l.t(
					"切回免密模式需要先在「设置 › 扩展 › 个人档案」中配置有效的 64 位十六进制 vault_key，配置完成后再返回此处关闭主密码。",
					"Configure a valid 64-character hexadecimal vault_key in Settings › Extensions › Personal Profile before disabling the master passphrase.",
				),
				Badge: &noKeyBadge,
			}},
		})
		return l.t("安全与设置", "Security & Settings"), sections
	}

	disBadge := wire.Badge{Text: l.t("切回免密", "Key mode"), Tone: wire.ToneCaution}
	sections = append(sections, wire.Section{
		Key:   "sec-disable",
		Pane:  wire.PaneMain,
		Title: l.t("关闭主密码并切回免密模式", "Disable passphrase (switch to key mode)"),
		Icon:  wire.NavIconUnlock,
		Footer: l.t(
			"切回免密模式将轮换数据密钥并改用宿主托管或手动配置的 vault_key 加密；15 分钟自动锁定将停止。",
			"Switching to key mode rotates the DEK and wraps it with your configured vault_key; 15-minute idle auto-lock will stop.",
		),
		Items: []wire.Component{
			{
				Type:      wire.ComponentRow,
				Key:       "sec-dis-warn",
				Icon:      wire.NavIconWarning,
				IconColor: "amber",
				Title:     l.t("将改由宿主托管或手动配置的 vault_key 自动解锁", "Will unlock automatically using vault_key"),
				Subtitle: l.t(
					"关闭主密码后，资料库将用全新的数据密钥重加密并由当前 vault_key 托管，不再需要输入主密码。",
					"Disabling the passphrase re-encrypts the vault with a new DEK wrapped by your configured vault_key.",
				),
				Badge: &disBadge,
			},
			{
				Type:        wire.ComponentField,
				Key:         "sec-dis-cur",
				Name:        "disable_current_passphrase",
				Label:       l.t("当前主密码", "Current master passphrase"),
				Kind:        wire.FieldKindSecret,
				Placeholder: l.t("输入当前主密码以确认身份", "Enter current passphrase to verify"),
			},
			{
				Type:  wire.ComponentField,
				Key:   "sec-ack-disable",
				Name:  "ack_disable",
				Label: l.t("确认关闭主密码并切回 vault_key 免密模式", "Confirm disabling passphrase and switching to vault_key mode"),
				Kind:  wire.FieldKindToggle,
				Value: "false",
			},
			{
				Type:  wire.ComponentButton,
				Key:   "sec-dis-btn",
				Title: l.t("关闭主密码并切回免密模式", "Disable passphrase"),
				Role:  wire.ButtonRoleDestructive,
				Action: &wire.Action{
					ID:     "disable_passphrase",
					Submit: true,
					Confirm: l.t(
						"确定关闭主密码并切回免密模式？全库将轮换全新数据密钥并改用当前 vault_key 保护。",
						"Disable master passphrase and switch back to vault_key mode? The vault will re-encrypt with a fresh DEK.",
					),
				},
			},
		},
	})
	return l.t("安全与设置", "Security & Settings"), sections
}

func validPassphraseInput(pass string) bool {
	return len(pass) <= 1024 && utf8.RuneCountInString(pass) >= 8 && strings.TrimSpace(pass) != ""
}

func (app *vaultApp) handleEnablePassphrase(request *ext.UIRequest, st *pageState, l uiLang) string {
	if request.Values["ack_rotate"] != "true" {
		st.Notice = l.t(
			"请先勾选确认选项，知晓启用主密码将轮换数据密钥、历史托管密钥永久失效且主密码无法找回。",
			"Please check the acknowledgement toggle confirming DEK rotation, invalidation of old vault_key secrets, and that forgotten passphrases cannot be recovered.",
		)
		st.NoticeTone = wire.ToneCaution
		return ""
	}
	newPass := request.Values["new_passphrase"]
	confirmPass := request.Values["confirm_passphrase"]
	if !validPassphraseInput(newPass) {
		st.Notice = l.t(
			"主密码至少需要 8 个非空字符（且不超过 1024 字节），请重新输入。",
			"Master passphrase must be at least 8 non-blank characters (and at most 1024 bytes).",
		)
		st.NoticeTone = wire.ToneCaution
		return ""
	}
	if newPass != confirmPass {
		st.Notice = l.t("两次输入的新主密码不一致，请核对后重试。", "New passphrase and confirmation do not match.")
		st.NoticeTone = wire.ToneCaution
		return ""
	}
	if err := app.enablePassphrase(newPass); err != nil {
		switch {
		case errors.Is(err, store.ErrDirSync):
			st.Notice = l.t(
				"主密码已生效，旧 vault_key 已失效。仅目录同步失败，请立即妥善保存主密码并备份资料库。",
				"Your master passphrase is active. The old vault_key no longer works. Only directory sync failed. Save the passphrase securely and back up the vault now.",
			)
			st.NoticeTone = wire.ToneCaution
		case errors.Is(err, os.ErrNotExist):
			st.Notice = l.t("请先创建至少一条记录或主体以初始化 vault.pv，再启用主密码。", "Create at least one record or subject to initialize vault.pv before enabling a passphrase.")
			st.NoticeTone = wire.ToneCaution
		case errors.Is(err, store.ErrInvalidPassphrase):
			st.Notice = l.t("主密码不符合安全要求（至少 8 个非空字符）。", "Passphrase does not meet requirements (at least 8 non-blank characters).")
			st.NoticeTone = wire.ToneCaution
		case errors.Is(err, store.ErrKeyMode):
			st.Notice = l.t("当前已处于主密码模式，无需重复启用。", "Master passphrase mode is already enabled.")
			st.NoticeTone = wire.ToneCaution
		default:
			st.Notice = l.t("启用主密码失败，现有资料库未被覆盖，请稍后重试。", "Could not enable master passphrase. Existing vault was preserved.")
			st.NoticeTone = wire.ToneDanger
		}
		return ""
	}
	st.Notice = l.t(
		"主密码已启用：已生成全新数据密钥并重新加密全库，历史托管密钥已永久失效，15 分钟无操作将自动锁定。",
		"Master passphrase enabled: vault re-encrypted with a fresh DEK, old vault_key secrets invalidated, and 15-minute auto-lock is active.",
	)
	st.NoticeTone = wire.TonePositive
	return l.t("主密码已启用", "Passphrase enabled")
}

func (app *vaultApp) handleChangePassphrase(request *ext.UIRequest, st *pageState, l uiLang) string {
	curPass := request.Values["change_current_passphrase"]
	newPass := request.Values["change_new_passphrase"]
	confirmPass := request.Values["change_confirm_passphrase"]
	if strings.TrimSpace(curPass) == "" {
		st.Notice = l.t("请输入当前主密码。", "Enter your current master passphrase.")
		st.NoticeTone = wire.ToneCaution
		return ""
	}
	if !validPassphraseInput(newPass) {
		st.Notice = l.t(
			"新主密码至少需要 8 个非空字符（且不超过 1024 字节），请重新输入。",
			"New passphrase must be at least 8 non-blank characters (and at most 1024 bytes).",
		)
		st.NoticeTone = wire.ToneCaution
		return ""
	}
	if newPass != confirmPass {
		st.Notice = l.t("两次输入的新主密码不一致，请核对后重试。", "New passphrase and confirmation do not match.")
		st.NoticeTone = wire.ToneCaution
		return ""
	}
	if err := app.changePassphrase(curPass, newPass); err != nil {
		switch {
		case errors.Is(err, store.ErrDirSync):
			st.Notice = l.t(
				"新主密码已生效，旧主密码已失效。仅目录同步失败，请立即妥善保存新主密码并备份资料库。",
				"Your new master passphrase is active. The old passphrase no longer works. Only directory sync failed. Save the new passphrase securely and back up the vault now.",
			)
			st.NoticeTone = wire.ToneCaution
		case errors.Is(err, store.ErrInvalidKey):
			st.Notice = l.t("当前主密码不正确，未修改资料库。", "Current passphrase is incorrect. No changes were made.")
			st.NoticeTone = wire.ToneDanger
		case errors.Is(err, store.ErrInvalidPassphrase):
			st.Notice = l.t("新主密码不符合安全要求（至少 8 个非空字符）。", "New passphrase does not meet requirements (at least 8 non-blank characters).")
			st.NoticeTone = wire.ToneCaution
		default:
			st.Notice = l.t("修改主密码失败，原主密码仍有效，请稍后重试。", "Could not change passphrase. Your existing passphrase remains active.")
			st.NoticeTone = wire.ToneDanger
		}
		return ""
	}
	st.Notice = l.t(
		"主密码已更新，全库已使用全新数据密钥（DEK）重新加密。",
		"Master passphrase updated and vault re-encrypted with a fresh DEK.",
	)
	st.NoticeTone = wire.TonePositive
	return l.t("主密码已更新", "Passphrase updated")
}

func (app *vaultApp) handleDisablePassphrase(ctx context.Context, request *ext.UIRequest, st *pageState, l uiLang) string {
	if !app.canUseKey() {
		st.Notice = l.t(
			"未检测到有效的 64 位十六进制 vault_key。请先在「设置 › 扩展 › 个人档案」中配置有效的 vault_key 后再关闭主密码。",
			"No valid 64-character hexadecimal vault_key is configured. Configure vault_key in Settings › Extensions › Personal Profile first.",
		)
		st.NoticeTone = wire.ToneCaution
		return ""
	}
	if request.Values["ack_disable"] != "true" {
		st.Notice = l.t(
			"请先勾选确认关闭主密码并切回免密模式。",
			"Please check the confirmation toggle before disabling the master passphrase.",
		)
		st.NoticeTone = wire.ToneCaution
		return ""
	}
	curPass := request.Values["disable_current_passphrase"]
	if strings.TrimSpace(curPass) == "" {
		st.Notice = l.t("请输入当前主密码以确认关闭。", "Enter your current master passphrase to confirm.")
		st.NoticeTone = wire.ToneCaution
		return ""
	}
	if err := app.disablePassphrase(ctx, curPass); err != nil {
		switch {
		case errors.Is(err, store.ErrDirSync):
			st.Notice = l.t(
				"vault_key 免密模式已生效，旧主密码已失效。仅目录同步失败，请立即妥善备份当前 vault_key 和资料库。",
				"Key mode is active. The old master passphrase no longer works. Only directory sync failed. Back up the current vault_key and vault securely now.",
			)
			st.NoticeTone = wire.ToneCaution
		case errors.Is(err, errVaultKeyNotConfigured), errors.Is(err, store.ErrMissingKey):
			st.Notice = l.t(
				"未检测到有效的 64 位十六进制 vault_key，请先在扩展设置中配置。",
				"Configure a valid 64-character hexadecimal vault_key in extension settings first.",
			)
			st.NoticeTone = wire.ToneCaution
		case errors.Is(err, store.ErrInvalidKey):
			st.Notice = l.t("当前主密码不正确，主密码保护仍保持开启。", "Current passphrase is incorrect. Passphrase protection remains enabled.")
			st.NoticeTone = wire.ToneDanger
		default:
			st.Notice = l.t("关闭主密码失败，原加密方式未变更，请稍后重试。", "Could not disable passphrase. Existing protection remains active.")
			st.NoticeTone = wire.ToneDanger
		}
		return ""
	}
	st.Notice = l.t(
		"已关闭主密码并轮换全新数据密钥，资料库已切回 vault_key 免密模式。",
		"Master passphrase disabled and DEK rotated. The vault is back in vault_key mode.",
	)
	st.NoticeTone = wire.TonePositive
	return l.t("已切回免密模式", "Switched to key mode")
}

// renderLegacyProfileDetail renders a minimal read-only + copy + delete view for legacy 0.1.x profiles.
func (app *vaultApp) renderLegacyProfileDetail(
	svc *vault.Service,
	request *ext.UIRequest,
	owner vault.OwnerState,
	p vault.ProfileInfo,
	st *pageState,
	l uiLang,
) (string, []wire.Section) {
	revealedFields := p.Fields
	deviceDenied := false
	if st.Reveal || nativeCopyEnabled(request) {
		if !isTrustedDevice(string(request.ViewerDeviceID)) {
			st.Reveal = false
			deviceDenied = true
		} else if revOwner, err := svc.InspectOwner(vault.ActorOwnerUI, vault.View{
			Channel:        vault.ChannelOwnerUI,
			Reveal:         true,
			ViewerDeviceID: string(request.ViewerDeviceID),
		}); err == nil {
			if rp, ok := findProfile(revOwner.Profiles, p.ID); ok {
				revealedFields = rp.Fields
			}
		} else {
			st.Reveal = false
			deviceDenied = true
		}
	}

	var sections []wire.Section
	if st.Notice != "" {
		sections = append(sections, noticeSection(st.Notice, st.NoticeTone, l))
	} else if deviceDenied {
		sections = append(sections, noticeSection(
			l.t("无法确认当前设备身份，已拒绝显示原文。请在已配对的设备上重新打开。", "Device identity could not be verified. Plaintext reveal was denied; reopen on a paired device."),
			wire.ToneDanger, l,
		))
	}

	sections = append(sections, wire.Section{
		Key:  "profile-head",
		Pane: wire.PaneMain,
		Items: []wire.Component{{
			Type:     wire.ComponentHeader,
			Key:      "profile-header",
			Title:    p.Title,
			Subtitle: l.t("旧版组合（0.1.x 只读兼容）· 现已支持在单条地址记录中直接组合收件信息", "Legacy profile (read-only) · Single address records now include full delivery fields"),
		}},
	})

	sections = append(sections, buildCopySection(svc, request, copyTarget{
		profileID:      p.ID,
		fields:         p.Fields,
		revealedFields: revealedFields,
		recipes:        p.AvailableRecipes,
	}, st, l))

	recordTitles := make(map[string]string, len(owner.Records))
	for _, r := range owner.Records {
		recordTitles[r.ID] = r.Title
	}
	fieldItems := make([]wire.Component, 0, len(revealedFields))
	for _, f := range revealedFields {
		val := f.MaskedValue
		if st.Reveal && f.PlainValue != "" {
			val = f.PlainValue
		}
		fieldItems = append(fieldItems, wire.Component{
			Type:     wire.ComponentRow,
			Key:      "pfield-" + f.Key,
			Title:    l.fieldLabel(f.Key, f.Label),
			Subtitle: recordTitles[f.SourceRecordID],
			Value:    val,
			Action:   &wire.Action{ID: "open_slot_record:" + f.Key + ":" + f.SourceRecordID},
		})
		if nativeCopyEnabled(request) {
			addRowCopy(&fieldItems[len(fieldItems)-1], f.PlainValue, f.EffectiveSensitivity, l)
		}
	}
	sections = append(sections, wire.Section{
		Key:   "profile-fields",
		Pane:  wire.PaneMain,
		Title: l.t("引用字段", "Bound Fields"),
		Items: fieldItems,
	})

	sections = append(sections, wire.Section{
		Key:  "profile-actions",
		Pane: wire.PaneMain,
		Items: []wire.Component{{
			Type:  wire.ComponentButton,
			Key:   "p-del",
			Title: l.t("删除旧版组合", "Delete legacy profile"),
			Role:  wire.ButtonRoleDestructive,
			Action: &wire.Action{
				ID: "delete_profile:" + p.ID,
				Confirm: l.t(
					fmt.Sprintf("确定删除旧版组合「%s」？引用的原始资料记录不会被删除。", p.Title),
					fmt.Sprintf("Delete legacy profile %q? Underlying records will not be deleted.", p.Title),
				),
			},
		}},
	})
	return p.Title, sections
}

func (app *vaultApp) renderRecordDetail(
	svc *vault.Service,
	request *ext.UIRequest,
	owner vault.OwnerState,
	r vault.RecordInfo,
	alertMap map[string]vault.ExpiryAlert,
	st *pageState,
	l uiLang,
) (string, []wire.Section) {
	revealedFields := r.Fields
	deviceDenied := false
	if st.Reveal || nativeCopyEnabled(request) {
		if !isTrustedDevice(string(request.ViewerDeviceID)) {
			st.Reveal = false
			deviceDenied = true
		} else if revOwner, err := svc.InspectOwner(vault.ActorOwnerUI, vault.View{
			Channel:        vault.ChannelOwnerUI,
			Reveal:         true,
			ViewerDeviceID: string(request.ViewerDeviceID),
		}); err == nil {
			if rr, ok := findRecord(revOwner.Records, r.ID); ok {
				revealedFields = rr.Fields
			}
		} else {
			st.Reveal = false
			deviceDenied = true
		}
	}

	var sections []wire.Section
	if st.Notice != "" {
		sections = append(sections, noticeSection(st.Notice, st.NoticeTone, l))
	} else if deviceDenied {
		sections = append(sections, noticeSection(
			l.t("无法确认当前设备身份，已拒绝显示原文。请在已配对的设备上重新打开。", "Device identity could not be verified. Plaintext reveal was denied; reopen on a paired device."),
			wire.ToneDanger, l,
		))
	}

	// Crisp header: NO sensitivity / default / encrypted badge spam!
	var badges []wire.Badge
	if alert, ok := alertMap[r.ID]; ok {
		badges = append(badges, expiryAlertBadge(alert, l))
	}
	if r.Pinned {
		badges = append(badges, wire.Badge{Text: l.t("已置顶", "Pinned"), Color: "amber"})
	}

	subParts := []string{templateDisplayName(r.TemplateID, owner.CustomTypes, l)}
	if len(owner.Subjects) > 1 && r.SubjectTitle != "" {
		subParts = append(subParts, r.SubjectTitle)
	}
	if kw := joinKeywords(r.Alias, r.Tags); kw != "" {
		subParts = append(subParts, kw)
	}
	sections = append(sections, wire.Section{
		Key:  "record-head",
		Pane: wire.PaneMain,
		Link: &wire.SectionLink{Title: l.t("编辑", "Edit"), Action: wire.Action{ID: "nav:record_edit:" + r.ID}},
		Items: []wire.Component{{
			Type:     wire.ComponentHeader,
			Key:      "record-header",
			Title:    r.Title,
			Subtitle: strings.Join(subParts, " · "),
			Badges:   badges,
		}},
	})

	// Quick copy & preset switcher at top of detail pane
	sections = append(sections, buildCopySection(svc, request, copyTarget{
		recordID:       r.ID,
		templateID:     r.TemplateID,
		fields:         r.Fields,
		revealedFields: revealedFields,
		recipes:        r.AvailableRecipes,
	}, st, l))

	// Clean fields list (no badge spam on every field!)
	fieldItems := buildCleanFieldRows(r.TemplateID, revealedFields, st.Reveal, nativeCopyEnabled(request), l)
	if len(fieldItems) > 0 {
		sections = append(sections, wire.Section{
			Key:   "record-fields",
			Pane:  wire.PaneMain,
			Title: l.t("字段明细", "Details"),
			Items: fieldItems,
		})
	}

	// Quiet transparency line + Sensitivity entry
	sections = append(sections, wire.Section{
		Key:  "record-privacy",
		Pane: wire.PaneMain,
		Items: []wire.Component{{
			Type:     wire.ComponentRow,
			Key:      "record-chat-summary",
			Icon:     wire.NavIconShield,
			Title:    l.t("对话默认摘要", "Default chat summary"),
			Subtitle: buildChatSummaryPreview(svc, r, l),
			Value:    l.t("密级与权限", "Permissions"),
			Action:   &wire.Action{ID: "nav:sensitivity:" + r.ID},
		}},
	})

	pinLabel := l.t("置顶", "Pin")
	if r.Pinned {
		pinLabel = l.t("取消置顶", "Unpin")
	}
	sections = append(sections, wire.Section{
		Key:  "record-actions",
		Pane: wire.PaneMain,
		Items: []wire.Component{
			{Type: wire.ComponentButton, Key: "r-pin", Title: pinLabel, Action: &wire.Action{ID: "toggle_pin_record:" + r.ID}},
			{
				Type:  wire.ComponentButton,
				Key:   "r-del",
				Title: l.t("删除记录", "Delete record"),
				Role:  wire.ButtonRoleDestructive,
				Action: &wire.Action{
					ID: "delete_record:" + r.ID,
					Confirm: l.t(
						fmt.Sprintf("确定删除记录「%s」？删除后无法恢复。", r.Title),
						fmt.Sprintf("Delete record %q? This cannot be undone.", r.Title),
					),
				},
			},
		},
	})
	return r.Title, sections
}

func buildCleanFieldRows(templateID string, fields []vault.FieldInfo, revealed, native bool, l uiLang) []wire.Component {
	var items []wire.Component
	actionRows := 0
	attachCopy := func(row *wire.Component, text string, level vault.Sensitivity) {
		if !native || actionRows >= wire.RowsWithActionsMost {
			return
		}
		if addRowCopy(row, text, level, l) {
			actionRows++
		}
	}
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		val := f.MaskedValue
		if revealed && f.PlainValue != "" {
			val = f.PlainValue
		}
		if f.Key == "entries" {
			pairs := parseDisplayEntryLines(val)
			plain := parseDisplayEntryLines(f.PlainValue)
			for idx, pair := range pairs {
				items = append(items, wire.Component{
					Type:  wire.ComponentRow,
					Key:   fmt.Sprintf("rfield-entry-%d", idx),
					Title: pair.label,
					Value: pair.value,
				})
				if idx < len(plain) {
					value := plain[idx].value
					if !revealed && f.EffectiveSensitivity == vault.L3 {
						value = f.PlainValue
					}
					attachCopy(&items[len(items)-1], value, f.EffectiveSensitivity)
				}
			}
			continue
		}
		if slot, ok := strings.CutPrefix(f.Key, "label_"); ok && i+1 < len(fields) && fields[i+1].Key == "value_"+slot {
			next := fields[i+1]
			labelVal := f.MaskedValue
			if revealed && f.PlainValue != "" {
				labelVal = f.PlainValue
			}
			nextVal := next.MaskedValue
			if revealed && next.PlainValue != "" {
				nextVal = next.PlainValue
			}
			items = append(items, wire.Component{
				Type:  wire.ComponentRow,
				Key:   "rfield-pair-" + slot,
				Title: cmp.Or(labelVal, l.fieldLabel(f.Key, f.Label)),
				Value: nextVal,
			})
			attachCopy(&items[len(items)-1], next.PlainValue, next.EffectiveSensitivity)
			i++
			continue
		}
		if f.Key == "gender" && !strings.HasPrefix(templateID, "ct_") && revealed && f.PlainValue != "" {
			val = l.genderLabel(f.PlainValue)
		}
		items = append(items, wire.Component{
			Type:  wire.ComponentRow,
			Key:   "rfield-" + f.Key,
			Title: l.fieldLabelFor(templateID, f.Key, f.Label),
			Value: val,
		})
		attachCopy(&items[len(items)-1], f.PlainValue, f.EffectiveSensitivity)
	}
	return items
}

func buildChatSummaryPreview(svc *vault.Service, r vault.RecordInfo, l uiLang) string {
	var chatKeys []string
	hasL3 := false
	for _, f := range r.Fields {
		if f.EffectiveSensitivity == vault.L3 {
			hasL3 = true
			continue
		}
		chatKeys = append(chatKeys, f.Key)
	}
	if len(chatKeys) == 0 {
		return l.t("仅本机可见，绝不进入对话", "Local only; never shared in chat")
	}
	proj, err := svc.Project(vault.Selection{RecordID: r.ID, Fields: chatKeys}, vault.View{Channel: vault.ChannelChat})
	if err != nil {
		return l.t("仅本机可见，绝不进入对话", "Local only; never shared in chat")
	}
	summary := cmp.Or(proj.Summary, proj.Text)
	if summary == "" {
		return l.t("默认仅返回脱敏摘要", "Masked summary in chat by default")
	}
	summary = strings.ReplaceAll(summary, "\n", " · ")
	if runes := []rune(summary); len(runes) > 360 {
		summary = string(runes[:359]) + "…"
	}
	if hasL3 {
		summary += l.t(" · 机密字段仅本机可见", " · secret fields local only")
	}
	return summary
}

type copyTarget struct {
	recordID       string
	profileID      string
	templateID     string
	fields         []vault.FieldInfo
	revealedFields []vault.FieldInfo
	recipes        []vault.Recipe
}

type chipPair struct {
	label string
	value string
}

func parseDisplayEntryLines(text string) []chipPair {
	var pairs []chipPair
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		idx := strings.IndexAny(line, ":：")
		if idx < 0 {
			pairs = append(pairs, chipPair{"•", line})
			continue
		}
		_, width := utf8.DecodeRuneInString(line[idx:])
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+width:])
		if k != "" && v != "" {
			pairs = append(pairs, chipPair{k, v})
		}
	}
	return pairs
}

func buildChipsForFields(templateID string, fields []vault.FieldInfo, l uiLang) []chipPair {
	var chips []chipPair
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f.PlainValue == "" {
			continue
		}
		if f.Key == "entries" {
			chips = append(chips, parseDisplayEntryLines(f.PlainValue)...)
			continue
		}
		if slot, ok := strings.CutPrefix(f.Key, "label_"); ok && i+1 < len(fields) && fields[i+1].Key == "value_"+slot {
			next := fields[i+1]
			if next.PlainValue != "" {
				chips = append(chips, chipPair{cmp.Or(f.PlainValue, l.fieldLabelFor(templateID, f.Key, f.Label)), next.PlainValue})
			}
			i++
			continue
		}
		if f.Key == "gender" && !strings.HasPrefix(templateID, "ct_") {
			chips = append(chips, chipPair{l.fieldLabelFor(templateID, f.Key, f.Label), l.genderLabel(f.PlainValue)})
			continue
		}
		chips = append(chips, chipPair{l.fieldLabelFor(templateID, f.Key, f.Label), f.PlainValue})
	}
	return chips
}

// markdownInlineCode wraps val safely as a CommonMark inline code span, escaping any backticks.
func markdownInlineCode(val string) string {
	val = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(val)
	maxRun := 0
	cur := 0
	for i := 0; i < len(val); i++ {
		if val[i] == '`' {
			cur++
			if cur > maxRun {
				maxRun = cur
			}
		} else {
			cur = 0
		}
	}
	fence := strings.Repeat("`", maxRun+1)
	needsPad := strings.HasPrefix(val, "`") || strings.HasSuffix(val, "`") ||
		(len(val) > 0 && strings.HasPrefix(val, " ") && strings.HasSuffix(val, " ") && strings.Trim(val, " ") != "")
	if needsPad {
		return fence + " " + val + " " + fence
	}
	return fence + val + fence
}

func sanitizeMarkdownLabel(label string) string {
	return strings.NewReplacer(
		"[", "(", "]", ")", "<", "", ">", "", "`", "'", "*", "", "_", "", "\n", " ", "\r", " ",
	).Replace(strings.TrimSpace(label))
}

func formatChipsMarkdown(chips []chipPair) string {
	var parts []string
	totalRunes := 0
	for _, c := range chips {
		if c.value == "" {
			continue
		}
		lbl := sanitizeMarkdownLabel(c.label)
		part := markdownInlineCode(c.value)
		if lbl != "" {
			part = lbl + "：" + part
		}
		partRunes := utf8.RuneCountInString(part)
		sepRunes := 0
		if len(parts) > 0 {
			sepRunes = 3 // " · "
		}
		if totalRunes+sepRunes+partRunes > wire.StringMost-16 {
			break
		}
		parts = append(parts, part)
		totalRunes += sepRunes + partRunes
	}
	return strings.Join(parts, " · ")
}

func buildPresetChoices(target copyTarget, activeRecipe string, l uiLang) []wire.Choice {
	hasRecipe := func(id string) bool {
		for _, rc := range target.recipes {
			if rc.ID == id {
				return true
			}
		}
		return false
	}

	var choices []wire.Choice
	add := func(id string) {
		for _, ch := range choices {
			if ch.Value == id {
				return
			}
		}
		choices = append(choices, wire.Choice{Value: id, Title: l.recipeLabel(id)})
	}

	if target.templateID == "address" && hasRecipe("delivery_full") {
		add("delivery_full")
		if hasRecipe("address_full") {
			add("address_full")
		}
		if hasRecipe("address_detail") {
			add("address_detail")
		}
		if activeRecipe == "phone_only" && hasRecipe("phone_only") {
			add("phone_only")
		}
		if len(target.fields) > 1 {
			add(recipeCustom)
		}
		return choices
	}

	orderedRecipes := slices.Clone(target.recipes)
	slices.SortStableFunc(orderedRecipes, func(a, b vault.Recipe) int {
		return cmp.Compare(len(b.Fields), len(a.Fields))
	})
	coversAll := false
	for _, rc := range orderedRecipes {
		if len(rc.Fields) == len(target.fields) {
			coversAll = true
		}
		add(rc.ID)
	}
	if !coversAll {
		add(recipeAll)
	}
	if len(target.fields) > 1 {
		add(recipeCustom)
	}
	return choices
}

func buildCopySection(svc *vault.Service, request *ext.UIRequest, target copyTarget, st *pageState, l uiLang) wire.Section {
	choices := buildPresetChoices(target, st.Recipe, l)

	activeRecipe := st.Recipe
	validRecipe := false
	for _, ch := range choices {
		if ch.Value == activeRecipe {
			validRecipe = true
			break
		}
	}
	if !validRecipe && len(choices) > 0 {
		activeRecipe = choices[0].Value
		st.Recipe = activeRecipe
	}

	var items []wire.Component
	if len(choices) > 1 {
		if len(choices) <= maxSegmentedPresets {
			items = append(items, wire.Component{
				Type:    wire.ComponentSegmented,
				Key:     "copy-preset-seg",
				Name:    "recipe",
				Value:   activeRecipe,
				Choices: choices,
				Action:  &wire.Action{ID: "set_recipe"},
			})
		} else {
			for _, ch := range choices {
				title := ch.Title
				if ch.Value == activeRecipe {
					title = "✓ " + title
				}
				items = append(items, wire.Component{
					Type:   wire.ComponentButton,
					Key:    "copy-preset-" + ch.Value,
					Title:  title,
					Action: &wire.Action{ID: "set_recipe:" + ch.Value},
				})
			}
		}
	}

	allKeys := make([]string, 0, len(target.fields))
	validKeySet := make(map[string]bool, len(target.fields))
	for _, f := range target.fields {
		allKeys = append(allKeys, f.Key)
		validKeySet[f.Key] = true
	}

	var selection vault.Selection
	selection.RecordID = target.recordID
	selection.ProfileID = target.profileID
	switch activeRecipe {
	case recipeAll:
		selection.Fields = allKeys
	case recipeCustom:
		var kept []string
		for _, k := range st.SelectedFields {
			if validKeySet[k] && !slices.Contains(kept, k) {
				kept = append(kept, k)
			}
		}
		if len(kept) == 0 {
			kept = allKeys
		}
		st.SelectedFields = kept
		selection.Fields = kept

		fieldChoices := make([]wire.Choice, 0, len(target.fields))
		for _, f := range target.fields {
			fieldChoices = append(fieldChoices, wire.Choice{
				Value: f.Key,
				Title: l.fieldLabelFor(target.templateID, f.Key, f.Label),
			})
		}
		encoded, _ := json.Marshal(kept)
		items = append(items,
			wire.Component{
				Type:    wire.ComponentField,
				Key:     "copy-custom-fields",
				Name:    "fields",
				Label:   l.t("选择要拼装的字段", "Choose fields to combine"),
				Kind:    wire.FieldKindMultichoice,
				Value:   string(encoded),
				Choices: fieldChoices,
			},
			wire.Component{
				Type:   wire.ComponentButton,
				Key:    "copy-apply-fields",
				Title:  l.t("应用勾选组合", "Apply selection"),
				Action: &wire.Action{ID: "apply_fields", Submit: true},
			},
		)
	default:
		selection.RecipeID = activeRecipe
	}

	projView := vault.View{
		Channel:        vault.ChannelOwnerUI,
		Reveal:         st.Reveal || nativeCopyEnabled(request),
		ViewerDeviceID: string(request.ViewerDeviceID),
	}
	proj, err := svc.Project(selection, projView)
	if err != nil {
		st.Reveal = false
		proj, err = svc.Project(selection, vault.View{Channel: vault.ChannelOwnerUI})
	}
	if err == nil {
		if nativeCopyEnabled(request) && proj.Text != "" {
			if action := copyAction("bundle", proj.Text, proj.Sensitivity, l); action != nil {
				items = append(items, wire.Component{Type: wire.ComponentButton, Key: "copy-bundle", Title: l.t("复制所选内容", "Copy selection"), Action: action})
			}
			items = append(items, revealButton(st.Reveal, l))
		} else if st.Reveal && proj.Text != "" {
			items = append(items, wire.Component{
				Type: wire.ComponentCode,
				Key:  "copy-code-block",
				Text: proj.Text,
			})
			if chips := buildChipsForFields(target.templateID, target.revealedFields, l); len(chips) > 0 {
				if md := formatChipsMarkdown(chips); md != "" {
					items = append(items,
						wire.Component{
							Type: wire.ComponentMarkdown,
							Key:  "copy-field-chips",
							Text: md,
						},
						wire.Component{
							Type:  wire.ComponentText,
							Key:   "copy-chips-caption",
							Style: wire.TextStyleCaption,
							Text:  l.t("点击任意高亮字段值可直接复制单项", "Tap any highlighted field value to copy it individually"),
						},
					)
				}
			}
			items = append(items, wire.Component{
				Type:   wire.ComponentButton,
				Key:    "copy-hide-btn",
				Title:  l.t("隐藏原文", "Hide plaintext"),
				Action: &wire.Action{ID: "reveal:off"},
			})
		} else {
			items = append(items,
				wire.Component{
					Type:     wire.ComponentRow,
					Key:      "copy-status-masked",
					Icon:     wire.NavIconLock,
					Title:    l.t("已掩码预览", "Masked preview"),
					Subtitle: proj.Summary,
				},
				wire.Component{
					Type:   wire.ComponentButton,
					Key:    "copy-reveal-btn",
					Title:  l.t("显示原文并复制", "Reveal plaintext to copy"),
					Action: &wire.Action{ID: "reveal:on"},
				},
			)
		}
	}

	return wire.Section{
		Key:   "copy-section",
		Pane:  wire.PaneMain,
		Title: l.t("快捷复制", "Quick Copy"),
		Items: items,
	}
}

func renderSensitivityView(r vault.RecordInfo, st *pageState, l uiLang) (string, []wire.Section) {
	var sections []wire.Section
	if st.Notice != "" {
		sections = append(sections, noticeSection(st.Notice, st.NoticeTone, l))
	}

	recPolicyText := l.t("跟随推荐默认", "Follow recommended defaults")
	if r.Sensitivity != vault.Inherit {
		recPolicyText = l.sensitivityName(r.Sensitivity) + l.t("（整条已调整）", " (record override)")
	}
	sections = append(sections, wire.Section{
		Key:  "sens-head",
		Pane: wire.PaneMain,
		Link: &wire.SectionLink{Title: l.t("返回记录", "Back to record"), Action: wire.Action{ID: "back:record:" + r.ID}},
		Items: []wire.Component{{
			Type:     wire.ComponentHeader,
			Key:      "sens-header",
			Title:    l.t("密级与权限", "Privacy & Permissions") + " · " + r.Title,
			Subtitle: l.t("对话直出 · 摘要与按次授权（推荐） · 仅本机可见（助手无权降低权限）", "Direct in chat · Summary & ask (recommended) · Local only (assistant cannot lower)"),
			Badges:   []wire.Badge{l.sensitivityBadge(r.MaxSensitivity, r.Sensitivity != vault.Inherit)},
		}},
	})

	// Record-level sensitivity controls
	recBadge := l.sensitivityBadge(r.MaxSensitivity, r.Sensitivity != vault.Inherit)
	recItems := []wire.Component{{
		Type:     wire.ComponentRow,
		Key:      "sens-rec-cur",
		Icon:     wire.NavIconShield,
		Title:    l.t("整条记录权限", "Record-level permission"),
		Subtitle: recPolicyText,
		Badge:    &recBadge,
	}}
	for _, opt := range []struct {
		level vault.Sensitivity
		title string
	}{
		{vault.Inherit, l.t("恢复推荐默认", "Reset to recommended defaults")},
		{vault.L1, l.t("整条设为：对话直出", "Set record to: Direct in chat")},
		{vault.L2, l.t("整条设为：摘要与按次授权（推荐）", "Set record to: Summary & ask (recommended)")},
		{vault.L3, l.t("整条设为：仅本机可见", "Set record to: Local only")},
	} {
		if opt.level == r.Sensitivity {
			continue
		}
		recItems = append(recItems, sensitivityActionButton(r, "", r.Title, opt.level, opt.title, l))
	}
	sections = append(sections, wire.Section{
		Key:    "sens-record",
		Pane:   wire.PaneMain,
		Title:  l.t("条目级权限", "Record level"),
		Footer: l.t("整条调整会作用于未单独设置的字段；将「摘要与按次授权」或「仅本机可见」降为「对话直出」必须二次确认。", "Record overrides apply to fields without a field override; enabling Direct in chat requires confirmation."),
		Items:  recItems,
	})

	// Field-level sensitivity controls
	for _, f := range r.Fields {
		label := l.fieldLabelFor(r.TemplateID, f.Key, f.Label)
		overridden := f.OverrideSensitivity != vault.Inherit
		b := l.sensitivityBadge(f.EffectiveSensitivity, overridden || r.Sensitivity != vault.Inherit)
		statusDesc := l.t("推荐：", "Default: ") + l.sensitivityName(f.DefaultSensitivity)
		if overridden {
			statusDesc += l.t(" · 当前手动设为：", " · Custom: ") + l.sensitivityName(f.OverrideSensitivity)
		} else if r.Sensitivity != vault.Inherit {
			statusDesc += l.t(" · 继承整条：", " · Inheriting record: ") + l.sensitivityName(r.Sensitivity)
		}
		fItems := []wire.Component{{
			Type:     wire.ComponentRow,
			Key:      "sens-f-cur-" + f.Key,
			Title:    label,
			Subtitle: statusDesc,
			Value:    f.MaskedValue,
			Badge:    &b,
		}}
		for _, opt := range []struct {
			level vault.Sensitivity
			title string
		}{
			{vault.Inherit, l.t("恢复推荐默认", "Reset to default")},
			{vault.L1, l.t("设为：对话直出", "Set: Direct in chat")},
			{vault.L2, l.t("设为：摘要与按次授权（推荐）", "Set: Summary & ask (recommended)")},
			{vault.L3, l.t("设为：仅本机可见", "Set: Local only")},
		} {
			if opt.level == f.OverrideSensitivity {
				continue
			}
			fItems = append(fItems, sensitivityActionButton(r, f.Key, r.Title+" · "+label, opt.level, opt.title, l))
		}
		sections = append(sections, wire.Section{
			Key:   "sens-field-" + f.Key,
			Pane:  wire.PaneMain,
			Title: label,
			Items: fItems,
		})
	}
	return l.t("密级与权限", "Privacy & Permissions") + " · " + r.Title, sections
}

func sensitivityActionButton(r vault.RecordInfo, fieldKey, targetName string, level vault.Sensitivity, title string, l uiLang) wire.Component {
	needsConfirm := r.NeedsChatDisclosureConfirmation(fieldKey, level)
	prefix := "set_sens"
	confirmText := ""
	if needsConfirm {
		prefix = "set_sens_confirm"
		confirmText = l.confirmChatDisclosure(targetName)
	}
	actionID := fmt.Sprintf("%s:%s:%s:%d", prefix, r.ID, fieldKey, level)
	key := fmt.Sprintf("sens-btn-%s-%d", cmp.Or(fieldKey, "rec"), level)
	return wire.Component{
		Type:  wire.ComponentButton,
		Key:   key,
		Title: title,
		Action: &wire.Action{
			ID:      actionID,
			Confirm: confirmText,
		},
	}
}

func (app *vaultApp) handleSetSensitivity(svc *vault.Service, st *pageState, arg string, confirmed bool, l uiLang) string {
	parts := strings.Split(arg, ":")
	if len(parts) != 3 {
		st.Notice = l.t("权限参数无效。", "Invalid sensitivity parameters.")
		st.NoticeTone = wire.ToneDanger
		return ""
	}
	recID, fieldKey := parts[0], parts[1]
	lvlNum, err := strconv.Atoi(parts[2])
	if err != nil || lvlNum < 0 || lvlNum > int(vault.L3) {
		st.Notice = l.t("无效的权限选项。", "Invalid sensitivity level.")
		st.NoticeTone = wire.ToneDanger
		return ""
	}
	change := vault.SensitivityChange{
		RecordID:                recID,
		FieldKey:                fieldKey,
		Level:                   vault.Sensitivity(lvlNum),
		ConfirmedChatDisclosure: confirmed,
	}
	newVer, err := svc.SetSensitivity(vault.ActorOwnerUI, st.Version, change)
	if err != nil {
		switch {
		case errors.Is(err, vault.ErrConfirmationRequired):
			st.Notice = l.t(
				"将资料调整为「对话直出」会允许助手在对话中读取原文，必须经过二次确认后才能提交。",
				"Enabling direct chat access exposes plaintext in chat and requires explicit confirmation.",
			)
			st.NoticeTone = wire.ToneDanger
		case isConflictError(err):
			st.Notice = l.t(
				"资料库已被其他操作更新，本次权限修改未覆盖。请确认最新状态后再重试。",
				"The vault changed in another request. Your sensitivity update was not applied; review the latest state and retry.",
			)
			st.NoticeTone = wire.ToneCaution
		default:
			st.Notice = l.t("更新权限失败，请刷新后重试。", "Could not update sensitivity. Refresh and try again.")
			st.NoticeTone = wire.ToneDanger
		}
		return ""
	}
	st.Version = newVer
	return l.t("权限已更新", "Permissions updated")
}

func (app *vaultApp) handleTogglePinRecord(svc *vault.Service, st *pageState, id string, l uiLang) string {
	newVer, pinned, err := svc.TogglePin(vault.ActorOwnerUI, st.Version, vault.PinTarget{RecordID: id})
	if err != nil {
		if isConflictError(err) {
			st.Notice = l.t("资料库已被其他操作更新，请刷新后再试。", "The vault changed in another request. Refresh and try again.")
			st.NoticeTone = wire.ToneCaution
		} else {
			st.Notice = l.t("更新置顶状态失败。", "Could not update pin state.")
			st.NoticeTone = wire.ToneDanger
		}
		return ""
	}
	st.Version = newVer
	if pinned {
		return l.t("已置顶", "Pinned")
	}
	return l.t("已取消置顶", "Unpinned")
}

func defaultFieldsForRecipe(svc *vault.Service, st pageState) []string {
	owner, err := svc.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI})
	if err != nil {
		return nil
	}
	if st.Recipe != "" && st.Recipe != recipeAll && st.Recipe != recipeCustom {
		for _, rc := range vault.Recipes() {
			if rc.ID == st.Recipe {
				return slices.Clone(rc.Fields)
			}
		}
	}
	if st.Screen == screenProfile {
		if p, ok := findProfile(owner.Profiles, st.ID); ok {
			out := make([]string, 0, len(p.Fields))
			for _, f := range p.Fields {
				out = append(out, f.Key)
			}
			return out
		}
	}
	if st.Screen == screenRecord {
		if r, ok := findRecord(owner.Records, st.ID); ok {
			out := make([]string, 0, len(r.Fields))
			for _, f := range r.Fields {
				out = append(out, f.Key)
			}
			return out
		}
	}
	return nil
}

func noticeSection(msg, tone string, l uiLang) wire.Section {
	icon := wire.NavIconInfo
	if tone == wire.ToneDanger || tone == wire.ToneCaution {
		icon = wire.NavIconWarning
	}
	badge := wire.Badge{Text: l.t("提示", "Notice"), Tone: cmp.Or(tone, wire.ToneNeutral)}
	return wire.Section{
		Key:  "notice-sec",
		Pane: wire.PaneMain,
		Items: []wire.Component{{
			Type:  wire.ComponentRow,
			Key:   "notice-row",
			Icon:  icon,
			Title: msg,
			Badge: &badge,
		}},
	}
}

func findProfile(profiles []vault.ProfileInfo, id string) (vault.ProfileInfo, bool) {
	for _, p := range profiles {
		if p.ID == id {
			return p, true
		}
	}
	return vault.ProfileInfo{}, false
}

func findRecord(records []vault.RecordInfo, id string) (vault.RecordInfo, bool) {
	for _, r := range records {
		if r.ID == id {
			return r, true
		}
	}
	return vault.RecordInfo{}, false
}

func findSubject(subjects []vault.Subject, id string) (vault.Subject, bool) {
	for _, s := range subjects {
		if s.ID == id {
			return s, true
		}
	}
	return vault.Subject{}, false
}
