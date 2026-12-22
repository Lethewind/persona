// Package i18n is the extension's own text in the hub's three interface languages: tool answers, the page, the card
// wording it compiles, the preview prompts and the templates. The catalogs live in locales/<lang>/persona.json.
package i18n

import (
	"embed"
	"encoding/json"
	"path"
	"sort"
	"strings"
	"sync"
)

// Lang is an interface language: a directory under locales.
type Lang string

// The languages the hub speaks.
const (
	ZhHans Lang = "zh-Hans"
	En     Lang = "en"
	Ja     Lang = "ja"
)

// Langs are the languages in catalog order.
var Langs = []Lang{ZhHans, En, Ja}

// Default is the language when no one has said one, as on the hub.
const Default = ZhHans

// Fallback is the language a key missing from a catalog is looked up in.
const Fallback = En

var matches = map[string]Lang{"zh": ZhHans, "en": En, "ja": Ja}

//go:embed locales
var files embed.FS

var (
	once     sync.Once
	catalogs map[Lang]map[string]string
)

// catalog is l's texts by key.
func catalog(l Lang) map[string]string {
	once.Do(func() {
		catalogs = map[Lang]map[string]string{}
		for _, lang := range Langs {
			raw, err := files.ReadFile(path.Join("locales", string(lang), "persona.json"))
			if err != nil {
				panic("i18n: " + err.Error()) // embedded and tested: never at run time
			}
			var kv map[string]string
			if err := json.Unmarshal(raw, &kv); err != nil {
				panic("i18n: " + string(lang) + ": " + err.Error())
			}
			catalogs[lang] = kv
		}
	})
	return catalogs[l]
}

// Resolve maps a BCP 47 tag to a supported language by its primary subtag; any other language is en, an empty tag "".
func Resolve(tag string) Lang {
	primary, _, _ := strings.Cut(strings.ReplaceAll(strings.TrimSpace(tag), "_", "-"), "-")
	if primary == "" {
		return ""
	}
	if l, ok := matches[strings.ToLower(primary)]; ok {
		return l
	}
	return En
}

// Args are a text's {placeholders}.
type Args map[string]string

// T is key's text in l, then in English, then the key itself, with {name} placeholders filled.
func T(l Lang, key string, args ...Args) string {
	text, ok := catalog(l)[key]
	if !ok {
		text, ok = catalog(Fallback)[key]
	}
	if !ok {
		return key
	}
	for _, a := range args {
		for k, v := range a {
			text = strings.ReplaceAll(text, "{"+k+"}", v)
		}
	}
	return text
}

// Has says whether every language has key.
func Has(key string) bool {
	for _, l := range Langs {
		if _, ok := catalog(l)[key]; !ok {
			return false
		}
	}
	return true
}

// Keys are every key of l's catalog, sorted.
func Keys(l Lang) []string {
	out := make([]string, 0, len(catalog(l)))
	for k := range catalog(l) {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
