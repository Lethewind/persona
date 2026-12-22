package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/wire"
)

var (
	androidViewer = regexp.MustCompile("^dev_[0-9a-f]{12}$")
	nativeNonce   = regexp.MustCompile("^[0-9a-f]{32}$")
)

// Only the Hub supplies the authenticated viewer. Form values cannot select a device.
func boundAndroid(p wire.UIParams, bound string) bool {
	device := p.ViewerDeviceID.String()
	return p.Platform == wire.PlatformAndroid && androidViewer.MatchString(device) &&
		bound != "" && bound == deviceKey(wire.DeviceRelayDeviceID(device))
}

func deviceKey(id wire.DeviceRelayDeviceID) string {
	raw := string(id)
	if raw == "" || strings.ContainsAny(raw, ",;，；*") || strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))
}

// Both the picker and sync reject ambiguous IDs, even if only one duplicate
// advertises v1. Never select a device by its name, order, or primary flag.
func eligible(list []wire.DeviceRelayDevice) map[string]wire.DeviceRelayDevice {
	seen := map[string]bool{}
	out := map[string]wire.DeviceRelayDevice{}
	for _, d := range list {
		key := deviceKey(d.DeviceID)
		if key == "" {
			continue
		}
		if seen[key] {
			delete(out, key)
			continue
		}
		seen[key] = true
		if d.Online && d.Channel == channel && d.ProtocolVersion == 1 {
			out[key] = d
		}
	}
	return out
}

// Selection is the only local preference. An explicit empty file prevents a
// cleared binding from falling back to a legacy configuration on restart.
func (s *importer) selection() string {
	if key := s.selected.Load(); key != nil {
		return *key
	}
	return deviceKey(s.cfg.Device)
}

const preference = "wearable.sha256"

func (s *importer) loadSelection(dir string) error {
	if dir == "" {
		return nil
	}
	if !filepath.IsAbs(dir) {
		return errors.New("invalid data directory")
	}
	s.dir = dir
	raw, err := os.ReadFile(filepath.Join(dir, preference))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	key := string(raw)
	if key != "" {
		if _, err := hex.DecodeString(key); err != nil || len(key) != 64 {
			return errors.New("invalid binding")
		}
	}
	s.selected.Store(&key)
	return nil
}

func (s *importer) saveSelection(key string) error {
	if s.dir == "" {
		return errors.New("missing extension data directory")
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(s.dir, ".selection-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(key); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(f.Name(), filepath.Join(s.dir, preference)); err != nil {
		return err
	}
	s.selected.Store(&key)
	return nil
}

func displayName(d wire.DeviceRelayDevice, key string) string {
	name := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, d.Name)
	name = strings.TrimSpace(name)
	if name == "" || strings.Contains(name, string(d.DeviceID)) {
		name = "穿戴设备"
	}
	chars := []rune(name)
	return string(chars[:min(32, len(chars))]) + " · " + key[:8]
}

// Only a one-time opaque action from the last list can bind a device. Check
// discovery again on confirmation. Neither discovery step sends a relay payload.
func (s *importer) pick(ctx context.Context, h hub, action string) *wire.ActionResult {
	toast := func(message string) *wire.ActionResult { return &wire.ActionResult{Toast: message} }
	if !s.canPick() {
		return toast("请先允许导入、短卡或问答并检查中枢权限。")
	}
	if !s.mu.TryLock() {
		return toast("正在处理其他请求，请稍后再试。")
	}
	defer s.mu.Unlock()
	if !s.pushes.mu.TryLock() {
		return toast("短卡发送中，请稍后再选择设备。")
	}
	defer s.pushes.mu.Unlock()
	var key string
	if action != "clear" {
		if action != "devices" {
			key = s.choices[action]
			s.choices = nil
			if key == "" {
				return toast("选项已失效，请重新选择设备。")
			}
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		list, err := h.DeviceRelayDevices(ctx, wire.DeviceRelayDevicesParams{Channel: channel})
		if err != nil {
			return toast("无法查询在线设备，请稍后重试。")
		}
		devices := eligible(list.Devices)
		if action == "devices" {
			return &wire.ActionResult{View: s.picker(devices)}
		}
		if _, ok := devices[key]; !ok {
			return toast(unavailable().Message)
		}
	}
	s.choices = nil
	if err := s.saveSelection(key); err != nil {
		return toast("无法保存设备选择，请检查扩展数据目录。")
	}
	view, _ := s.render(ctx, nil)
	return &wire.ActionResult{View: view}
}

func (s *importer) picker(devices map[string]wire.DeviceRelayDevice) *wire.View {
	s.choices = make(map[string]string)
	keys := make([]string, 0, len(devices))
	for k := range devices {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	items := []wire.Component{{Type: wire.ComponentText, Text: "选择一台在线设备。名称后的短码用于区分同名设备。启用的同步、短卡和问答都只使用该设备。"}}
	if len(keys) == 0 {
		items[0].Text = "未发现可用设备，请检查配对和 wearable v1 通道。"
	}
	for _, k := range keys[:min(len(keys), wire.ItemsMost-3)] {
		token := "pick_" + rand.Text()
		s.choices[token] = k
		name := displayName(devices[k], k)
		items = append(items, wire.Component{Type: wire.ComponentButton, Title: name, Action: &wire.Action{ID: token, Confirm: "将 " + name + " 设为同步、短卡和问答的唯一设备？"}})
	}
	items = append(items, wire.Component{Type: wire.ComponentButton, Title: "刷新列表", Action: &wire.Action{ID: "devices"}}, wire.Component{Type: wire.ComponentButton, Title: "返回", Action: &wire.Action{ID: "home"}})
	return &wire.View{Title: "选择在线设备", Sections: []wire.Section{{Items: items}}}
}
