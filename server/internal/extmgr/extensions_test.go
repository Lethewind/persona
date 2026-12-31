package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/ext"
	standardMessages "github.com/nwverse/persona/server/extensions/imessage"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/connector/conformance/githubtest"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/extension/sourcevalidate"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// TestMain doubles as a plugin: re-run with PERSONA_TEST_PLUGIN=1 the test binary serves on PERSONA_PLUGIN_SOCKET.
// Otherwise the tests run on a database of their own (dbtest, #583).
func TestMain(m *testing.M) {
	githubtest.RunChild() // not from an init: the program is registered by another package's, which may run later
	if os.Getenv("PERSONA_TEST_PLUGIN") == "drain" {
		serveDrainWorker()
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "run-fixture" {
		builtinext.RegisterStandard(standardFixture())
	}
	if len(os.Args) > 1 {
		for _, program := range builtinext.StandardExtensions(moduleswitch.Set{}) {
			if program.Subcommand != os.Args[1] {
				continue
			}
			version := "1.0.0"
			if len(os.Args) == 3 {
				version = os.Args[2]
			}
			if err := program.Run(context.Background(), version); err != nil {
				log.Fatal(err)
			}
			return
		}
	}
	if len(os.Args) > 1 && os.Args[1] == sandbox.ValidationRunCommand {
		os.Exit(sandbox.RunValidation(os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == sourcevalidate.Command {
		os.Exit(sourcevalidate.Run(os.Args[2:], os.Stdin, os.Stdout))
	}
	if len(os.Args) > 1 && os.Args[1] == sandbox.RunCommand { // a sandbox's first process (extension_sandbox_test.go)
		os.Exit(sandbox.Run(os.Args[2:], os.Stderr))
	}
	// A transcription contribution's program, also run as the built-in voice extension (transcription_test.go).
	if os.Getenv("PERSONA_TEST_PLUGIN") == "transcription" {
		serveTranscriptionExtensionForTest()
		return
	}
	// Wave C2c bridge fixtures: the wire-format transcription client in a separate process, and scripted
	// providers (transcription_bridge_test.go).
	switch os.Getenv("PERSONA_TEST_PLUGIN") {
	case "c2ctranscript":
		serveC2CTranscriptForTest()
		return
	case "c2creplay":
		serveC2CReplayProviderForTest()
		return
	case "c2cclosewatch":
		serveC2CCloseWatchProviderForTest()
		return
	case "quick":
		serveQuickExtensionForTest()
		return
	}
	if run, ok := builtinext.LookupProgram("voice"); ok && len(os.Args) > 1 && os.Args[1] == "voice" { // the built-in voice extension run by the hub (voice_extension_test.go)
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := run(ctx, "test"); err != nil {
			log.Fatal(err)
		}
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "1" {
		serveExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "connector" {
		serveConnectorExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "recall" {
		serveRecallExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "auth" {
		serveAuthExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "settingscheck" {
		serveSettingsCheckExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "errors" {
		serveErrorsExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "relay" {
		serveAuthRelayExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "lookup" {
		serveTextLookupExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "secrets" {
		serveSecretProviderExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "larktokens" {
		serveLarkTokenProviderExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "routine" {
		serveRoutineForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "schedules" { // schedules_test.go: the arm/pause reconcile fixture
		serveSchedulesForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "schedule" { // schedules_run_test.go: the run-dispatch fixture with per-job outcomes
		serveScheduleRunForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "inbox_scopes" {
		serveInboxScopesForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "modelchannel" {
		serveModelChannelExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "memory" { // memory_sources_test.go
		serveMemorySourceExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "offload" { // extension_offload_test.go
		serveOffloadExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "codeintel" { // code_intelligence_test.go
		serveCodeIntelExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "cloud" { // extension_cloud_test.go
		serveCloudExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "repos" {
		serveRepositoryProviderExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "deployverify" {
		serveDeploymentVerifierExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "secretuser" {
		serveSecretUserExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "ui" {
		serveUIExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "images" {
		serveImagesExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "system" {
		serveSystemExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "inboxui" {
		serveInboxUIExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "quota" {
		serveQuotaExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "usage" {
		serveUsageExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "lark_images" {
		serveLarkImageFixture()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "messaging" {
		serveMessagingExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "api" {
		serveAPIExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "scoped" {
		serveScopedExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "agentsrc" {
		serveAgentSourceExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "live" {
		serveLiveExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "dispatchpolicy" {
		serveDispatchForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "mcptools" { // assistant_tools_test.go: the mcp_tools read-tool fixture
		serveMCPToolsExtensionForTest()
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "imessage" {
		ext.Main(standardMessages.ManagerProgram())
		return
	}
	if os.Getenv("PERSONA_TEST_PLUGIN") == "imessageai" { // imessage_provider_ai_test.go: records connector calls while held
		serveIMessageAIPluginForTest()
		return
	}
	// The official market (#2351) is added only by the tests about it: the others' markets are their own.
	extension.Official = extension.OfficialMarket{}
	// A program that has not exited host.StopGrace after its stdin closed gets SIGTERM, and SIGKILL as long again
	// after that. The built-in Volcengine program these tests run outlived the production 5 s on every stop, so a test
	// that stops it a few times waited that long each time. No test here is about the grace (the host's own tests
	// are, with a grace of their own), so it is short.
	host.StopGrace = 100 * time.Millisecond
	// Shorten HTTP-only first /health delay (1 s in production) as in hub tests; also bounds install dial retries.
	host.HealthFirst = 50 * time.Millisecond
	// The Lark user sync's tests here run the module's real sync against a fake open platform; its request rates
	// (about one a second for searches) only made them wait. The rates have tests of their own in the module
	// (internal/modules/lark/larksync, unthrottledEnv), which these tests cannot import.
	if err := os.Setenv("PERSONA_TEST_LARKSYNC_UNTHROTTLED", "1"); err != nil {
		log.Fatal(err)
	}
	code := dbtest.Main(m)
	removeSandboxProgram()
	os.Exit(code)
}

func serveExtensionForTest() {
	ln, err := net.Listen("unix", os.Getenv("PERSONA_PLUGIN_SOCKET"))
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /echo", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"path": r.URL.Path, "query": r.URL.RawQuery, "auth": r.Header.Get("Authorization"),
			"hub": os.Getenv("PERSONA_HUB_URL"), "id": os.Getenv("PERSONA_PLUGIN_ID"), "extra": os.Getenv("EXTRA"),
			"config": os.Getenv("PERSONA_PLUGIN_CONFIG"), "token": os.Getenv("PERSONA_HUB_TOKEN"),
			"manager": os.Getenv("PERSONA_MANAGER"),
		})
	})
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		for {
			typ, b, err := c.Read(r.Context())
			if err != nil {
				return
			}
			if err := c.Write(r.Context(), typ, b); err != nil {
				return
			}
		}
	})
	_ = http.Serve(ln, mux)
}

func TestExtensionRelay(t *testing.T) {
	dir, err := os.MkdirTemp("", "jvp") // short: a unix socket path must stay under ~100 bytes
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	self, _ := os.Executable()
	h := newTestManager(t)
	h.cfg = &Config{Listen: ":18999", Token: "secret", dir: h.cfg.dir}
	h.extensions = newExtensions(dir, []ExtensionConfig{
		{ID: "voice", Kind: "voice", Command: self, Env: map[string]string{"PERSONA_TEST_PLUGIN": "1", "EXTRA": "x"},
			Config: json.RawMessage(`{"providers":[]}`)},
		{ID: "off", Kind: "voice", Command: self, Disabled: true},
		{ID: "Bad ID", Command: self},
	}, h.logf)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.startExtensions(ctx)
	api := http.NewServeMux()
	h.extensionRoutes(api)
	srv := httptest.NewServer(api)
	defer srv.Close()

	deadline := time.Now().Add(10 * time.Second)
	for {
		var got struct {
			Extensions []ExtensionView `json:"plugins"`
		}
		res, err := http.Get(srv.URL + "/api/v1/plugins")
		if err != nil {
			t.Fatal(err)
		}
		_ = json.NewDecoder(res.Body).Decode(&got)
		res.Body.Close()
		if len(got.Extensions) != 2 || got.Extensions[0].ID != "off" || got.Extensions[0].Status != "disabled" {
			t.Fatalf("%+v", got.Extensions)
		}
		if got.Extensions[1].Status == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never running: %+v", got.Extensions[1])
		}
		time.Sleep(100 * time.Millisecond)
	}

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/plugins/voice/echo?token=secret&a=1", nil)
	req.Header.Set("Authorization", "Bearer secret")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var echo map[string]string
	_ = json.NewDecoder(res.Body).Decode(&echo)
	res.Body.Close()
	want := map[string]string{"path": "/echo", "query": "a=1", "auth": "", "hub": "http://127.0.0.1:18999", "id": "voice", "extra": "x",
		"config": `{"providers":[]}`, "token": "secret", "manager": ""}
	if fmt.Sprint(echo) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", echo, want)
	}

	for _, path := range []string{"/api/v1/plugins/off/echo", "/api/v1/plugins/nope/echo"} {
		res, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: %d", path, res.StatusCode)
		}
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/plugins/voice/ws"
	c, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	for _, m := range []struct {
		typ  websocket.MessageType
		data []byte
	}{{websocket.MessageBinary, []byte{0, 1, 2, 255}}, {websocket.MessageText, []byte(`{"type":"start"}`)}} {
		if err := c.Write(ctx, m.typ, m.data); err != nil {
			t.Fatal(err)
		}
		typ, b, err := c.Read(ctx)
		if err != nil || typ != m.typ || string(b) != string(m.data) {
			t.Fatalf("echo %v %q %v", typ, b, err)
		}
	}

	if _, err := os.Stat(filepath.Join(dir, "extensions", "voice.sock")); err != nil {
		t.Fatal(err)
	}
}

func TestHubDirectURL(t *testing.T) {
	for in, want := range map[string]string{":18660": "http://127.0.0.1:18660", "0.0.0.0:80": "http://127.0.0.1:80",
		"hub.example.com:9": "http://hub.example.com:9", "bad": "http://127.0.0.1:18660"} {
		if got := hubDirectURL(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func TestExtensionElsewhere(t *testing.T) {
	dir, err := os.MkdirTemp("", "jvp")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "far.sock")
	h := newTestManager(t)
	h.cfg = &Config{Listen: ":18999", Token: "secret", dir: h.cfg.dir}
	h.extensions = newExtensions(dir, []ExtensionConfig{{ID: "far", Kind: "voice", Socket: sock}}, h.logf)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.startExtensions(ctx)
	status := func() string {
		for i := 0; i < 100; i++ {
			if s := h.extensions.listCtx(t.Context())[0].Status; s != "starting" {
				return s
			}
			time.Sleep(20 * time.Millisecond)
		}
		return "starting"
	}
	if s := status(); s != "error" {
		t.Fatalf("no socket yet: %s", s)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	p := h.extensions.byID["far"]
	if !p.healthy(ctx) {
		t.Fatal("socket answers")
	}
}
