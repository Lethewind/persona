package doctor

import (
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// legacyAgyLaunchAgentCheck is the stable check name for obsolete standalone Antigravity agents.
const legacyAgyLaunchAgentCheck = "agy-legacy-launchagent"

// LegacyAgyLaunchAgentCheck is the exported check name for root wiring.
const LegacyAgyLaunchAgentCheck = legacyAgyLaunchAgentCheck

func plistStrings(b []byte) []string {
	d := xml.NewDecoder(bytes.NewReader(b))
	var out []string
	for {
		tok, err := d.Token()
		if err != nil {
			return out
		}
		if t, ok := tok.(xml.StartElement); ok && t.Name.Local == "string" {
			var s string
			if d.DecodeElement(&s, &t) == nil {
				out = append(out, strings.TrimSpace(s))
			}
		}
	}
}

func isAgyDesktopProgramArg(arg string) bool {
	return strings.Contains(arg, "antigravity/desktop.mjs") || strings.Contains(arg, "desktop-companion.mjs")
}

func readPlistLimited(path string) ([]byte, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 65536 {
		return nil, false
	}
	b, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(b) == 0 || len(b) > 65536 {
		return nil, false
	}
	return b, true
}

func isLegacyAgyDesktopPlist(path string) bool {
	b, ok := readPlistLimited(path)
	if !ok {
		return false
	}
	entries, _, err := plistTop(b)
	if err != nil {
		return false
	}
	if e := entries["Program"]; e.elem == "string" && isAgyDesktopProgramArg(strings.TrimSpace(e.text)) {
		return true
	}
	if e := entries["ProgramArguments"]; e.elem == "array" {
		for _, arg := range plistStrings(b[e.start:e.end]) {
			if isAgyDesktopProgramArg(arg) {
				return true
			}
		}
	}
	return false
}

// LaunchAgentLabel reads the Label from a plist, falling back to the file name without .plist.
func LaunchAgentLabel(path, name string) string {
	fallback := strings.TrimSuffix(name, ".plist")
	b, ok := readPlistLimited(path)
	if !ok {
		return fallback
	}
	entries, _, err := plistTop(b)
	if err != nil {
		return fallback
	}
	if e := entries["Label"]; e.elem == "string" {
		if label := strings.TrimSpace(e.text); label != "" && !strings.ContainsAny(label, "/\\") {
			return label
		}
	}
	return fallback
}

func checkLegacyAgyLaunchAgents(opts Options) (Check, bool) {
	if opts.LegacyAgyLaunchAgentsDir == "" {
		return Check{}, false
	}
	entries, err := os.ReadDir(opts.LegacyAgyLaunchAgentsDir)
	if err != nil {
		return Check{}, false
	}
	var items []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".plist") {
			continue
		}
		if strings.HasPrefix(name, "io.persona.antigravity-companion") ||
			strings.HasPrefix(name, "com.persona.antigravity") ||
			isLegacyAgyDesktopPlist(filepath.Join(opts.LegacyAgyLaunchAgentsDir, name)) {
			items = append(items, name)
		}
	}
	if len(items) == 0 {
		return Check{}, false
	}
	return Check{Name: legacyAgyLaunchAgentCheck, Status: DoctorWarn, Items: items,
		Detail: i18n.T(opts.Lang, "node-doctor.agy_legacy_launchagent_warn", i18n.Args{"count": len(items)}),
		Hint:   i18n.T(opts.Lang, "node-doctor.agy_legacy_launchagent_hint")}, true
}

func fixLegacyAgyLaunchAgents(ctx context.Context, opts Options, items []string) bool {
	if !opts.Fix || opts.InsideNode {
		return false
	}
	domain := ""
	if opts.LaunchdDomain != nil {
		domain = opts.LaunchdDomain()
	}
	if i := strings.LastIndex(opts.LaunchdTarget, "/"); i > 0 {
		domain = opts.LaunchdTarget[:i]
	}
	fixed := false
	for _, name := range items {
		path := filepath.Join(opts.LegacyAgyLaunchAgentsDir, name)
		if opts.Launchctl != nil && domain != "" {
			stopCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			out, err := opts.Launchctl(stopCtx, "bootout", domain+"/"+LaunchAgentLabel(path, name))
			cancel()
			if err != nil && !launchctlNotLoaded(out, err) {
				continue
			}
		}
		if err := os.Rename(path, path+".disabled"); err == nil {
			fixed = true
		} else if err := os.Remove(path); err == nil {
			fixed = true
		}
	}
	return fixed
}

func launchctlNotLoaded(out string, err error) bool {
	msg := strings.ToLower(out + " " + err.Error())
	return strings.Contains(msg, "could not find service") ||
		strings.Contains(msg, "no such process") ||
		strings.Contains(msg, "not loaded") ||
		strings.Contains(msg, "exit status 3") ||
		strings.Contains(msg, "exit status 113")
}
