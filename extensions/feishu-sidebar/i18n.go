package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"
)

type localeTexts struct {
	en bool

	pageTitle         string
	statusNoHubErr    string
	statusNoHubGuide  string
	statusBadHubGuide string
	statusAccount     string

	pageNoHubBody     string
	pageNoHubHint     string
	pageBadConfigHint string
	openLinkTitle     string
	copyHint          string
	truncatedHint     string
	tooLongHint       string
	openSectionTitle  string
	notesSectionTitle string
	opensTargetPrefix string
	noteDesktop       string
	noteLogin         string
	notePrivacy       string

	errNoHubURL   string
	errBadPath    string
	errNotHTTPFmt string
}

var zhTexts = &localeTexts{
	en: false,

	pageTitle:         "飞书侧边栏",
	statusNoHubErr:    "还没有 hub 的对外地址",
	statusNoHubGuide:  "在这个扩展的设置里填「hub 对外地址」（飞书内置浏览器能访问到的地址）",
	statusBadHubGuide: "在扩展设置里把「hub 对外地址」改成 http(s) 地址",
	statusAccount:     "不用账号，不需要飞书应用",

	pageNoHubBody:     "还没有 hub 的对外地址，拼不出链接。",
	pageNoHubHint:     "去「设置 › 扩展 › 飞书侧边栏」填「hub 对外地址」（飞书内置浏览器能访问到的地址）。",
	pageBadConfigHint: "在「设置 › 扩展 › 飞书侧边栏」里改好 hub 的对外地址和默认路径。",
	openLinkTitle:     "在飞书主导航打开",
	copyHint:          "把下面的链接复制下来，发到飞书里点开（或直接用上面的入口）。",
	truncatedHint:     "链接太长，这里截断了：用上面的入口打开，或让助手拼一条。",
	tooLongHint:       "生成的链接超过 2000 字符上限，无法作为按钮直接打开；请缩短扩展设置里的默认路径，或让助手拼一条。",
	openSectionTitle:  "在飞书打开 Persona",
	notesSectionTitle: "说明",
	opensTargetPrefix: "打开的是：",
	noteDesktop:       "桌面端飞书 7.5+ 会在左侧主导航打开一个标签页。右键标签页可将它固定。",
	noteLogin:         "第一次打开要在飞书的内置浏览器里登录一次 Persona（网页版的登录态和 App 是分开的）。",
	notePrivacy:       "这个扩展不向飞书发请求，也不保存任何凭证。",

	errNoHubURL:   errNoHubURL.Error(),
	errBadPath:    errBadPath.Error(),
	errNotHTTPFmt: "「%s」不是 http(s) 地址",
}

var enTexts = &localeTexts{
	en: true,

	pageTitle:         "Feishu Sidebar",
	statusNoHubErr:    "Public Hub URL is not configured yet",
	statusNoHubGuide:  `Set "Public Hub URL" in this extension's settings (the address reachable from Feishu's built-in browser).`,
	statusBadHubGuide: `Update "Public Hub URL" in this extension's settings to a valid http(s) URL.`,
	statusAccount:     "No account or Feishu app required",

	pageNoHubBody:     "No public Hub URL is set yet, so a link cannot be generated.",
	pageNoHubHint:     `Go to Settings › Extensions › Feishu Sidebar and set "Public Hub URL" (the address reachable from Feishu's built-in browser).`,
	pageBadConfigHint: "Update the public Hub URL and default path in Settings › Extensions › Feishu Sidebar.",
	openLinkTitle:     "Open in Feishu sidebar",
	copyHint:          "Copy the link below and open it in Feishu (or use the link above directly).",
	truncatedHint:     "The link was truncated here because it is too long: open it using the link above, or ask the assistant to build one.",
	tooLongHint:       "The generated link exceeds the 2,000-character button limit; shorten the default path in extension settings, or ask the assistant to build one.",
	openSectionTitle:  "Open Persona in Feishu",
	notesSectionTitle: "Notes",
	opensTargetPrefix: "Opens: ",
	noteDesktop:       "Desktop Feishu 7.5+ opens a tab in the left navigation bar. Right-click the tab to pin it.",
	noteLogin:         "On first open, sign in to Persona inside Feishu's built-in browser (web login state is separate from the app).",
	notePrivacy:       "This extension sends no requests to Feishu and stores no credentials.",

	errNoHubURL:   `Public Hub URL is not set: configure "Public Hub URL" in this extension's settings.`,
	errBadPath:    "path must be a same-site relative path (starting with /, not a full URL, without ..)",
	errNotHTTPFmt: `"%s" is not an http(s) URL`,
}

func isEnglish(locale string) bool {
	l := strings.ToLower(strings.TrimSpace(locale))
	return l == "en" || strings.HasPrefix(l, "en-") || strings.HasPrefix(l, "en_")
}

func textsFor(locale string) *localeTexts {
	if isEnglish(locale) {
		return enTexts
	}
	return zhTexts
}

func localeOf(r *ext.UIRequest) string {
	if r == nil {
		return ""
	}
	return r.Locale
}

func (t *localeTexts) formatLinkError(err error) string {
	if err == nil {
		return ""
	}
	if !t.en {
		return err.Error()
	}
	if errors.Is(err, errNoHubURL) {
		return t.errNoHubURL
	}
	if errors.Is(err, errBadPath) {
		return t.errBadPath
	}
	var bad *badBaseURLError
	if errors.As(err, &bad) {
		return fmt.Sprintf(t.errNotHTTPFmt, bad.raw)
	}
	return err.Error()
}
