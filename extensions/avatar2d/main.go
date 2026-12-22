package main

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/livekit/protocol/logger"
	lk "github.com/livekit/server-sdk-go/v2"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/codec"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/importer"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/store"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/ui"
	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
)

type Doc = map[string]any

//go:embed persona-extension.json
var authorManifest []byte

var manifest = pluginkit.PackagedManifest(authorManifest)

//go:embed internal/rig/placeholder.zip
var placeholder []byte

type settings struct {
	Pack    string `json:"pack_path"`
	Listen  string `json:"listen"`
	Quality string `json:"quality"`
	Max     int    `json:"max_sessions"`
	Enabled bool   `json:"openh264_enabled"`
	Path    string `json:"openh264_path"`
}

func parseSettings(raw json.RawMessage) (settings, error) {
	cfg := settings{Listen: "127.0.0.1:18790", Max: 4, Quality: "auto", Enabled: true}
	if len(raw) > 0 && json.Unmarshal(raw, &cfg) != nil {
		return cfg, errors.New("请检查设置的类型、同时通话数及路径。")
	}
	cfg.Pack = strings.TrimSpace(cfg.Pack)
	cfg.Path = strings.TrimSpace(cfg.Path)
	cfg.Listen = strings.TrimSpace(cfg.Listen)
	if cfg.Listen == "" {
		cfg.Listen = "127.0.0.1:18790"
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	n, e := strconv.ParseUint(port, 10, 16)
	if err != nil || e != nil || len(port) > 5 || n < 1024 || (host != "localhost" && host != "127.0.0.1") {
		return cfg, errors.New("服务地址只能是本机环回地址，端口要在 1024 到 65535 之间。")
	}
	cfg.Listen = fmt.Sprintf("127.0.0.1:%d", n)
	if cfg.Quality == "" {
		cfg.Quality = "auto"
	}
	if cfg.Quality != "auto" && cfg.Quality != "512" && cfg.Quality != "720" {
		return cfg, errors.New("画面只能选自动、512 或 720。")
	}
	if cfg.Max < 1 || cfg.Max > 8 {
		return cfg, errors.New("同时通话数要在 1 到 8 之间。")
	}
	if cfg.Pack != "" && !filepath.IsAbs(cfg.Pack) {
		return cfg, errors.New("本机角色包目录要填完整路径。")
	}
	if cfg.Path != "" && !filepath.IsAbs(cfg.Path) {
		return cfg, errors.New("OpenH264 文件要填完整路径。")
	}
	return cfg, nil
}
func serviceKey(data string) (string, error) {
	dir := filepath.Join(data, "keys")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() {
		return "", errors.New("invalid service key directory")
	}
	path := filepath.Join(dir, "service.key")
	if st, err = os.Lstat(path); err == nil {
		if !st.Mode().IsRegular() || st.Size() > 4096 {
			return "", errors.New("invalid service key file")
		}
		b, err := os.ReadFile(path)
		if err != nil || len(bytes.TrimSpace(b)) == 0 {
			return "", errors.New("unreadable or empty service key file")
		}
		return string(bytes.TrimSpace(b)), nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	var b [32]byte
	rand.Read(b[:])
	key := hex.EncodeToString(b[:])
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	_, err = io.WriteString(f, key+"\n")
	if e := f.Close(); err == nil {
		err = e
	}
	return key, err
}

type app struct {
	ctx                   context.Context
	hub                   *ext.Hub
	cfg                   settings
	data                  string
	marker                bool
	stateMu               sync.RWMutex
	state, phase, message string
	engine                *service
	listening             bool
	busy                  *busy
}

func (a *app) Settings() Doc {
	return Doc{"pack_path": a.cfg.Pack, "listen": a.cfg.Listen, "max_sessions": a.cfg.Max, "quality": a.cfg.Quality, "openh264_enabled": a.cfg.Enabled}
}
func (a *app) Invalidate() {
	if a.hub != nil {
		_ = a.hub.Invalidate("packs")
	}
}
func (a *app) Status() Doc {
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	d := Doc{"state": a.state, "phase": a.phase, "message": a.message, "notice": codec.Notice, "openh264_version": codec.Version}
	if a.state == "error" {
		d["error"] = a.message
	}
	return d
}
func (a *app) Ready() bool { a.stateMu.RLock(); defer a.stateMu.RUnlock(); return a.engine != nil }
func (a *app) set(state, phase, msg string, e *service) {
	a.stateMu.Lock()
	a.state, a.phase, a.message, a.engine = state, phase, msg, e
	a.stateMu.Unlock()
	a.Invalidate()
}
func (a *app) Retry() {
	a.stateMu.Lock()
	if a.state == "starting" || a.state == "installing" || a.state == "ready" || a.phase == "settings" {
		a.stateMu.Unlock()
		return
	}
	a.state = "starting"
	a.stateMu.Unlock()
	go a.start()
}
func (a *app) listen(network, address string, h http.Handler) error {
	if network == "unix" {
		if f, err := os.Lstat(address); err == nil {
			if f.Mode()&os.ModeSocket == 0 {
				return errors.New("management socket path is occupied")
			}
			if err = os.Remove(address); err != nil {
				return err
			}
		}
	}
	ln, err := net.Listen(network, address)
	if err != nil {
		return err
	}
	if network == "unix" {
		if err = os.Chmod(address, 0600); err != nil {
			ln.Close()
			return err
		}
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 2 * time.Minute, IdleTimeout: time.Minute}
	go func() { <-a.ctx.Done(); _ = srv.Close() }()
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.set("error", "port", "服务已停止，请重新启动扩展。", nil)
		}
	}()
	return nil
}
func (a *app) start() {
	if !a.listening {
		if err := a.listen("tcp", a.cfg.Listen, a.routes(false)); err != nil {
			a.set("error", "port", "服务地址已被占用或无法监听，请检查端口。", nil)
			return
		}
		a.listening = true
	}
	a.set("installing", "openh264", "正在准备并校验 Cisco OpenH264。", nil)
	lib, err := codec.Load(a.ctx, a.data, a.cfg.Path, a.cfg.Enabled)
	if err != nil {
		a.set("error", "openh264", err.Error(), nil)
		return
	}
	a.set("starting", "engine", "正在加载角色包。", nil)
	svc := &service{app: a, lib: lib, calls: map[string]*session{}, started: time.Now()}
	svc.key, err = serviceKey(a.data)
	if err == nil && a.cfg.Pack != "" {
		err = store.ValidateLocal(a.cfg.Pack)
	}
	if err == nil {
		svc.store, err = store.New(a.data, a.cfg.Pack)
	}
	if err == nil {
		svc.readHistory()
		_, err = svc.refresh(false)
	}
	if err != nil {
		a.set("error", "engine", err.Error(), nil)
		return
	}
	a.set("ready", "engine", "数字人已就绪。", svc)
}

// UI and tools use exactly the management routes and response schemas of
// the Unix socket, without opening a second connection or exposing a key.
func (a *app) Request(method, path string, body Doc) (Doc, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(a.ctx, method, path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	w := httptest.NewRecorder()
	a.routes(true).ServeHTTP(w, req)
	var result Doc
	if json.Unmarshal(w.Body.Bytes(), &result) != nil {
		return nil, errors.New("invalid management response")
	}
	if w.Code >= 400 {
		return nil, &ui.RequestError{Status: w.Code, Code: text(result["error"]), Message: text(result["message"])}
	}
	return result, nil
}
func (a *app) namespace(name string) ext.Handler {
	return func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if name == "settings" && method == "check" {
			var p struct{ Config json.RawMessage }
			if json.Unmarshal(raw, &p) != nil {
				return Doc{"ok": false, "error": "无效设置"}, nil
			}
			cfg, err := parseSettings(p.Config)
			if err == nil && cfg.Pack != "" {
				err = store.ValidateLocal(cfg.Pack)
			}
			if err != nil {
				return Doc{"ok": false, "error": err.Error()}, nil
			}
			return Doc{"ok": true}, nil
		}
		var params Doc
		_ = json.Unmarshal(raw, &params)
		result, err := ui.Handle(a, name+"."+method, params)
		var bad *ui.Error
		if errors.As(err, &bad) {
			return nil, &ext.Error{Code: bad.Code, Message: bad.Message}
		}
		return result, err
	}
}
func program() ext.Program { return programFor(&app{busy: newBusy()}) }
func programFor(a *app) ext.Program {
	var m Doc
	if err := json.Unmarshal(manifest, &m); err != nil {
		panic(err)
	}
	return ext.Program{
		ID: "avatar2d", Version: text(m["version"]),
		Manifest:   manifest,
		Namespaces: map[string]ext.Handler{"settings": a.namespace("settings"), "ui": a.namespace("ui"), "mcp_tools": a.namespace("mcp_tools")},
		Init: func(ctx context.Context, in *ext.Init, h *ext.Hub) (Doc, error) {
			a.ctx, a.hub, a.data = ctx, h, in.Info().DataDir
			if a.busy != nil {
				go a.busy.run(ctx, h.Busy)
			}
			env := ext.Env()
			if a.data == "" {
				a.data = env.Data
			}
			if a.data == "" {
				var err error
				a.data, err = os.MkdirTemp("", "avatar2d-")
				if err != nil {
					return nil, err
				}
				go func() { <-ctx.Done(); _ = os.RemoveAll(a.data) }()
			}
			if err := os.MkdirAll(a.data, 0700); err != nil {
				return nil, err
			}
			var raw struct{ Extension, Plugin struct{ Socket string } }
			_ = json.Unmarshal(in.Raw, &raw)
			socket := env.Socket
			if socket == "" {
				socket = raw.Extension.Socket
			}
			if socket == "" {
				socket = raw.Plugin.Socket
			}
			if socket == "" {
				socket = filepath.Join(a.data, "avatar2d.sock")
			}
			cfg, err := parseSettings(in.InitializeParams.Config)
			a.cfg = cfg
			a.state = "starting"
			if err != nil {
				a.set("error", "settings", err.Error(), nil)
			}
			if e := a.listen("unix", socket, a.routes(true)); e != nil {
				return nil, e
			}
			if err == nil {
				go a.start()
			}
			return m["contributes"].(Doc), nil
		}}
}
func importPack(args []string) error {
	f := flag.NewFlagSet("import", flag.ContinueOnError)
	var o importer.Options
	check := f.String("check", "", "validate a pack directory")
	f.StringVar(&o.Base, "base", "", "base PNG")
	f.StringVar(&o.Sprites, "sprites", "", "sprite directory")
	f.StringVar(&o.Rects, "rects", "", "layout JSON")
	f.StringVar(&o.Out, "out", "", "output directory")
	f.StringVar(&o.ID, "id", "", "pack ID")
	f.StringVar(&o.Label, "label", "", "pack label")
	f.StringVar(&o.Rig, "rig", "", "rig overrides JSON")
	f.StringVar(&o.Preview, "preview", "", "write contact sheet PNG")
	f.BoolVar(&o.Force, "force", false, "replace an existing pack")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected import arguments")
	}
	var p *rig.Pack
	var err error
	if *check != "" {
		if o.Out != "" || o.Base != "" || o.Rects != "" || o.Sprites != "" || o.Rig != "" || o.ID != "" || o.Label != "" || o.Force {
			return errors.New("--check accepts only a pack path and optional --preview")
		}
		p, err = rig.Load(*check)
		if err == nil && o.Preview != "" {
			err = importer.Preview(p, o.Preview)
		}
	} else {
		if o.Base == "" || o.Sprites == "" || o.Rects == "" || o.Out == "" {
			return errors.New("import needs --base --sprites --rects --out, or --check")
		}
		p, err = importer.Build(o)
	}
	if err == nil {
		fmt.Printf("%s: %dx%d, %d variants, SHA-256 %s\n", p.ID, p.W, p.H, len(p.Variants()), p.SHA256)
	}
	return err
}
func run() error {
	lk.SetLogger(logger.GetDiscardLogger())
	if len(os.Args) == 1 || os.Args[1] == "manifest" {
		ext.Main(program())
		return nil
	}
	if os.Args[1] == "import" {
		return importPack(os.Args[2:])
	}
	if os.Args[1] != "serve" {
		return errors.New("usage: avatar2d [import|serve] [options]")
	}
	f := flag.NewFlagSet("serve", flag.ContinueOnError)
	data := f.String("data-dir", "", "private service data directory")
	pack := f.String("pack", "", "local pack")
	listen := f.String("listen", "127.0.0.1:18790", "loopback address")
	marker := f.Bool("marker", false, "include alignment markers")
	path := f.String("openh264-path", "", "local Cisco library")
	if err := f.Parse(os.Args[2:]); err != nil {
		return err
	}
	if *data == "" {
		return errors.New("serve requires --data-dir")
	}
	raw, _ := json.Marshal(Doc{"pack_path": *pack, "listen": *listen, "openh264_path": *path})
	cfg, err := parseSettings(raw)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a := &app{ctx: ctx, data: *data, cfg: cfg, marker: *marker}
	a.start()
	if !a.Ready() {
		return errors.New(text(a.Status()["message"]))
	}
	<-ctx.Done()
	return nil
}
func main() {
	if err := run(); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
