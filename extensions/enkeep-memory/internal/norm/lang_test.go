package norm

import "testing"

func TestUserWord(t *testing.T) {
	for lang, want := range map[string]string{"zh-Hans": "用户", "zh_CN": "用户", "en-US": "the user", "ja": "ユーザー", "xx": "the user", "": "用户"} {
		if got := UserWord(lang); got != want {
			t.Errorf("%s: %q", lang, got)
		}
	}
}

func TestInLanguage(t *testing.T) {
	for _, c := range []struct {
		lang, text string
		ok         bool
	}{
		{"zh-Hans", "果农装箱时写清楚每一筐梨的产地是哪里", true},
		{"zh-Hans", "烘焙面包时用 oven-x-1.0，命令是 tool-x --provider provider-x", true},
		{"zh-Hans", "去 Garden 时带上 project-x 的 seed checklist", true},
		{"zh-Hans", "The gardener wants every row labelled", false},
		{"zh-Hans", "庭師は苗を全部植えてほしい", false},
		{"en", "The gardener wants every bed labelled, as in 「每垄都插牌子」", true},
		{"en", "Feed Kappa Samplo's goldfish before closing project-x", true},
		{"en", "果农装箱时写清楚每一筐梨的产地是哪里", false},
		{"ja", "庭師は苗を全部植えてほしい", true},
		{"ja", "果农装箱时写清楚", false},
		{"en", "OK", true}, // too little to judge
	} {
		if got := InLanguage(c.text, c.lang); got != c.ok {
			t.Errorf("%s %q: %v", c.lang, c.text, got)
		}
	}
}

func TestSelfReference(t *testing.T) {
	for _, c := range []struct {
		lang, text string
		bad        bool
	}{
		{"zh-Hans", "我要求花盆排成一行", true},
		{"zh-Hans", "主人的花园在河边", true},
		{"zh-Hans", "用户的 owner 身份", true},
		{"zh-Hans", "用户说「我刚种了葱」，这周多浇水", false},
		{"zh-Hans", "园丁做自我介绍时先讲月季", false},
		{"en", "I planted tulips by the gate", true},
		{"en", "Pass me the trowel by the shed", true},
		{"en", "The owner waters the ferns at dawn", true},
		{"en", "Thank the owner of the orchard first", false},
		{"en", "The user said \"I am planting\"", false},
		{"en", "The gardener wants pots lined up", false},
	} {
		if got := SelfReference(c.text, c.lang); got != c.bad {
			t.Errorf("%s %q: %v", c.lang, c.text, got)
		}
	}
}

func TestHasScriptContamination(t *testing.T) {
	cases := []struct {
		name string
		lang string
		text string
		want bool
	}{
		// Mixed-script pattern: Cyrillic token bleed inside Chinese prose.
		{"zh_cyrillic_fused_word", "zh-Hans", "园丁在修剪月季枝条时不област跳过消毒步骤", true},
		{"zh_cyrillic_word", "zh-Hans", "常用工具包括 Docker 与 область 监控脚本", true},
		{"zh_cyrillic_homoglyph", "zh-Hans", "排查 аpi 限流错误时先看响应头", true}, // Cyrillic U+0430 'а'
		{"zh_cyrillic_default_lang", "", "系统迁移前先做область快照备份", true},
		// Other alien script bleed in Chinese output.
		{"zh_arabic_bleed", "zh-Hans", "腌制长豆角时优先检查البيانات再装坛", true},
		{"zh_thai_bleed", "zh-Hans", "任务调度需要覆盖ภาษาไทย超时分支", true},
		{"zh_hangul_bleed", "zh-Hans", "花园小径偏好한국어铺满圆鹅卵石", true},
		{"zh_devanagari_bleed", "zh-Hans", "评估指标需避免परिणाम统计偏差", true},
		{"zh_hebrew_bleed", "zh-Hans", "发布前检查שלום配置项", true},
		{"zh_katakana_bleed_with_prolonged_mark", "zh-Hans", "数据整理使用データ增量同步", true},
		{"zh_hiragana_bleed", "zh-Hans", "判断边界条件的时候する校验", true},
		{"zh_greek_word_bleed", "zh-Hans", "模型输出出现περιοχή异常词", true},
		// Alien script bleed in English output.
		{"en_cyrillic_bleed", "en-US", "The baker prefers proofing rye dough without область shortcuts.", true},
		{"en_thai_bleed", "en", "Harvest ripe plums before ภาษาไทย heavy rains.", true},
		{"en_hangul_bleed", "en", "Keep hedges trimmed and 한국어 tidy.", true},
		// Normal mixed Chinese + English technical prose must NOT false-positive.
		{"zh_mixed_tech_prose", "zh-Hans", "使用 Go 1.25、Docker Compose、GitHub Actions 和 REST API 跑 lint 检查，核对 JSON/UTF-8 编码", false},
		{"zh_cli_flags_and_paths", "zh-Hans", "通过 git diff --stat 和 gofmt -w 检查 internal/norm/lang.go，再执行 go test -race", false},
		{"zh_acronyms_numbers_punct", "zh-Hans", "目标 P99 < 100ms（OAuth2/JWT + HTTP 200），预算 16 KB，占比 45%～60%。", false},
		{"zh_greek_math_symbols", "zh-Hans", "实验关注 α=0.05、β=0.8、延迟 Δt<50μs、3σ 阈值、λ 衰减与 Ω 复杂度", false},
		{"zh_latin_diacritics", "zh-Hans", "评审 résumé 模板和 naïve 方案，在 café 场景下保持简洁", false},
		{"zh_foreign_url_allowed", "zh-Hans", "参考文档 https://ru.wikipedia.org/wiki/Тест 了解协议细节", false},
		{"zh_empty_and_whitespace", "zh-Hans", "   \t\n ", false},
		// Target-language native scripts must pass cleanly.
		{"en_with_zh_quote_allowed", "en", "The gardener wants every bed labelled, as in 「每垄都插牌子」", false},
		{"ru_native_cyrillic", "ru-RU", "Садовник предпочитает сначала поливать грядки по утрам.", false},
		{"ko_native_hangul", "ko", "정원사는 Go 및 Docker 스티커가 붙은 화분에 물을 준다.", false},
		{"ja_native_kana_and_han", "ja", "庭師は水やり前に土の湿り気を確認する。", false},
		{"ar_native_arabic", "ar", "يزرع البستاني الطماطم في الربيع.", false},
		{"th_native_thai", "th", "ชาวสวนรดน้ำต้นมะม่วงทุกเช้า", false},
		{"hi_native_devanagari", "hi", "माली हर सुबह पौधों को पानी देता है।", false},
		{"el_native_greek", "el", "Ο κηπουρός ποτίζει τις ντομάτες κάθε πρωί.", false},
	}

	for _, tc := range cases {
		if got := HasScriptContamination(tc.text, tc.lang); got != tc.want {
			t.Errorf("%s (%s %q): HasScriptContamination = %v, want %v", tc.name, tc.lang, tc.text, got, tc.want)
		}
	}
}
