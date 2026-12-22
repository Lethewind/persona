package node

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Universal cursor helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

func cursorACPTestPeerPair(t *testing.T, onReq func(context.Context, string, json.RawMessage) (any, error), onEvt func(string, json.RawMessage)) *rpc.Peer {
	t.Helper()
	serverConn, clientConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	srv := rpc.New("srv", serverConn)
	srv.OnRequest = onReq
	srv.OnEvent = onEvt
	cli := rpc.New("cli", clientConn)
	go func() { _ = srv.Serve(ctx, serverConn) }()
	go func() { _ = cli.Serve(ctx, clientConn) }()
	t.Cleanup(func() {
		cancel()
		_ = serverConn.Close()
		_ = clientConn.Close()
	})
	return cli
}

func setupCursorACPQueueTest(t *testing.T, uuid string) (*Node, string) {
	t.Helper()
	home := t.TempDir()
	cursorHome := filepath.Join(home, ".cursor")
	t.Setenv("PERSONA_CURSOR_HOME", cursorHome)
	if err := os.MkdirAll(cursorHome, 0o755); err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	traceFile := filepath.Join(t.TempDir(), "trace.jsonl")
	useFakeCursorACP(t, cursorHome, "normal", uuid, traceFile)
	n, _, _, _ := setupCursorACPTestNode(t, home, nil)
	return n, workDir
}

func runFakeCursorACPServer() {
	scenario := os.Getenv("FAKE_CURSOR_ACP_SCENARIO")
	cursorHome := os.Getenv("PERSONA_CURSOR_HOME")
	traceFile := os.Getenv("FAKE_CURSOR_ACP_TRACE")

	if scenario == "unknown_subcommand" {
		_, _ = fmt.Fprintln(os.Stderr, "error: unknown command 'acp'")
		os.Exit(2)
	}
	if scenario == "handshake_crash" {
		_, _ = fmt.Fprintln(os.Stderr, "fatal: handshake crash")
		os.Exit(1)
	}

	// Capture startup argv/env/cwd into trace file.
	startupModel := ""
	for i := 0; i < len(os.Args)-1; i++ {
		if os.Args[i] == "--model" {
			startupModel = os.Args[i+1]
		}
	}
	cwd, _ := os.Getwd()
	appendCursorACPTrace(traceFile, map[string]any{
		"event":          "spawn",
		"pid":            os.Getpid(),
		"cwd":            cwd,
		"model_flag":     startupModel,
		"herdr_pane_id":  os.Getenv("HERDR_PANE_ID"),
		"hc_terminal_id": os.Getenv("HC_TERMINAL_ID"),
		"tmux_pane":      os.Getenv("TMUX_PANE"),
	})

	enc := json.NewEncoder(os.Stdout)
	var writeMu sync.Mutex
	send := func(v any) {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = enc.Encode(v)
	}

	pendingServerReq := make(map[int64]chan cursor.EAcpRPCMessage)
	var pendingMu sync.Mutex
	var nextSrvID int64 = 100

	callClient := func(method string, params any) cursor.EAcpRPCMessage {
		pendingMu.Lock()
		nextSrvID++
		id := nextSrvID
		ch := make(chan cursor.EAcpRPCMessage, 1)
		pendingServerReq[id] = ch
		pendingMu.Unlock()
		send(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  method,
			"params":  params,
		})
		return <-ch
	}

	var curSession *fakeACPState
	var sessionMu sync.Mutex
	var parameterizedPicker bool

	buildParamConfigOptions := func(st *fakeACPState) []map[string]any {
		curModel := st.Model
		if curModel == "" {
			curModel = "auto-smart"
		}
		opts := []map[string]any{
			{
				"id": "mode", "name": "Mode", "category": "mode", "type": "select", "currentValue": st.Mode,
				"options": []map[string]any{
					{"value": "agent", "name": "Agent"},
					{"value": "plan", "name": "Plan"},
				},
			},
			{
				"id": "model", "name": "Model", "category": "model", "type": "select", "currentValue": curModel,
				"options": []map[string]any{
					{"value": "auto-smart", "name": "Auto"},
					{"value": "gemini-4-neon", "name": "Gemini 4 Neon"},
					{"value": "gpt-5.3-codex", "name": "Codex 5.3"},
					{"value": "gpt-5.5", "name": "GPT-5.5"},
				},
			},
		}
		switch curModel {
		case "gemini-4-neon":
			eff := st.Effort
			if eff == "" {
				eff = "medium"
			}
			ctxVal := st.Context
			if ctxVal == "" {
				ctxVal = "300k"
			}
			opts = append(opts,
				map[string]any{
					"id": "context", "name": "Context", "category": "model_config", "type": "select", "currentValue": ctxVal,
					"options": []map[string]any{{"value": "300k", "name": "300k"}, {"value": "1m", "name": "1m"}},
				},
				map[string]any{
					"id": "reasoning_effort", "name": "Reasoning Effort", "category": "thought_level", "type": "select", "currentValue": eff,
					"options": []map[string]any{
						{"value": "low", "name": "Low"},
						{"value": "medium", "name": "Medium"},
						{"value": "high", "name": "High"},
						{"value": "xhigh", "name": "Extra High"},
					},
				},
			)
		case "gpt-5.3-codex", "gpt-5.5":
			eff := st.Effort
			if eff == "" {
				eff = "medium"
			}
			opts = append(opts,
				map[string]any{
					"id": "reasoning", "name": "Reasoning", "category": "thought_level", "type": "select", "currentValue": eff,
					"options": []map[string]any{
						{"value": "low", "name": "Low"},
						{"value": "medium", "name": "Medium"},
						{"value": "high", "name": "High"},
						{"value": "extra-high", "name": "Extra High"},
					},
				},
			)
		}
		return opts
	}

	saveSession := func(st *fakeACPState) {
		if cursorHome == "" || st == nil || st.UUID == "" {
			return
		}
		dir := filepath.Join(cursorHome, "acp-sessions", st.UUID)
		_ = os.MkdirAll(dir, 0o755)
		meta, _ := json.Marshal(cursor.ECursorACPMeta{SchemaVersion: 1, Cwd: st.Cwd, Title: "Fake ACP Chat"})
		_ = os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o600)
		raw, _ := json.Marshal(st)
		_ = os.WriteFile(filepath.Join(dir, "store.db"), raw, 0o600)
	}

	loadSession := func(uuid string) *fakeACPState {
		if cursorHome == "" {
			return nil
		}
		raw, err := os.ReadFile(filepath.Join(cursorHome, "acp-sessions", uuid, "store.db"))
		if err != nil {
			return nil
		}
		var st fakeACPState
		if json.Unmarshal(raw, &st) != nil {
			return nil
		}
		return &st
	}

	cancelCh := make(chan struct{}, 16)

	handleClientRequest := func(msg cursor.EAcpRPCMessage) {
		replyOK := func(res any) {
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "result": res})
		}
		replyErr := func(code int, message string) {
			send(map[string]any{"jsonrpc": "2.0", "id": msg.ID, "error": map[string]any{"code": code, "message": message}})
		}

		switch msg.Method {
		case "initialize":
			var p map[string]any
			_ = json.Unmarshal(msg.Params, &p)
			if caps, _ := p["clientCapabilities"].(map[string]any); caps != nil {
				if meta, _ := caps["_meta"].(map[string]any); meta != nil {
					if v, _ := meta["parameterizedModelPicker"].(bool); v {
						parameterizedPicker = true
					}
				}
			}
			appendCursorACPTrace(traceFile, map[string]any{"event": "initialize", "params": p, "parameterized": parameterizedPicker})
			replyOK(map[string]any{
				"protocolVersion": 1,
				"agentInfo":       map[string]any{"name": "cursor-agent-fake", "version": "1.0.0"},
				"agentCapabilities": map[string]any{
					"loadSession":        true,
					"promptCapabilities": map[string]any{"image": true},
				},
			})

		case "session/new":
			if scenario == "auth_required" {
				replyErr(-32000, "Authentication required. Please run 'cursor-agent login' first.")
				return
			}
			var p struct {
				Cwd        string           `json:"cwd"`
				MCPServers []map[string]any `json:"mcpServers"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			appendCursorACPTrace(traceFile, map[string]any{
				"event":        "session/new",
				"cwd":          p.Cwd,
				"pid":          os.Getpid(),
				"persona_home": os.Getenv("PERSONA_HOME"),
				"mcpServers":   p.MCPServers,
			})
			uuid := "11111111-2222-4333-8444-555555555555"
			if fixed := os.Getenv("FAKE_CURSOR_ACP_UUID"); fixed == "random" {
				pid := uint32(os.Getpid())
				ns := uint64(time.Now().UnixNano())
				uuid = fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x",
					pid, uint16(ns>>32), uint16(ns>>20)&0x0fff, uint16(ns>>8)&0x0fff, ns&0xffffffffffff)
			} else if fixed != "" {
				uuid = fixed
			}
			initModel := startupModel
			initEffort := "medium"
			if scenario == "parameterized" {
				// Real cursor-agent acp ignores --model on session/new and starts from config default.
				initModel = "auto-smart"
				initEffort = "low"
			}
			st := &fakeACPState{
				UUID:   uuid,
				Cwd:    p.Cwd,
				Model:  initModel,
				Mode:   "agent",
				Effort: initEffort,
			}
			sessionMu.Lock()
			curSession = st
			sessionMu.Unlock()
			saveSession(st)
			// Emit available_commands_update to verify bridge ignores it.
			send(map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params": map[string]any{
					"sessionId": uuid,
					"update": map[string]any{
						"sessionUpdate":     "available_commands_update",
						"availableCommands": []map[string]any{{"name": "skill-1", "description": "noise"}},
					},
				},
			})
			if scenario == "parameterized" && parameterizedPicker {
				replyOK(map[string]any{
					"sessionId":     uuid,
					"modes":         map[string]any{"currentModeId": "agent"},
					"models":        map[string]any{"currentModelId": st.Model},
					"configOptions": buildParamConfigOptions(st),
				})
				return
			}
			if scenario == "parameterized" {
				// Without parameterizedModelPicker, real cursor-agent exposes only bracketed variant IDs and no thought_level option.
				replyOK(map[string]any{
					"sessionId": uuid,
					"modes":     map[string]any{"currentModeId": "agent"},
					"models": map[string]any{
						"currentModelId": "auto-smart[optimize_for=balanced]",
						"availableModels": []map[string]any{
							{"modelId": "auto-smart[optimize_for=balanced]", "name": "Auto"},
							{"modelId": "gemini-4-neon[context=300k,reasoning_effort=medium]", "name": "Gemini 4 Neon Medium"},
						},
					},
					"configOptions": []map[string]any{
						{
							"id": "model", "name": "Model", "category": "model", "type": "select",
							"currentValue": "auto-smart[optimize_for=balanced]",
							"options": []map[string]any{
								{"value": "auto-smart[optimize_for=balanced]", "name": "Auto"},
								{"value": "gemini-4-neon[context=300k,reasoning_effort=medium]", "name": "Gemini 4 Neon Medium"},
							},
						},
					},
				})
				return
			}
			replyOK(map[string]any{
				"sessionId": uuid,
				"modes":     map[string]any{"currentModeId": "agent"},
				"models":    map[string]any{"currentModelId": st.Model},
				"configOptions": []map[string]any{
					{
						"id":           "reasoning_effort",
						"name":         "Reasoning Effort",
						"category":     "thought_level",
						"type":         "select",
						"currentValue": "medium",
						"options": []map[string]any{
							{"value": "low", "name": "Low"},
							{"value": "medium", "name": "Medium"},
							{"value": "high", "name": "High"},
						},
					},
				},
			})

		case "session/load":
			if scenario == "auth_required" {
				replyErr(-32000, "Authentication required. Please run 'cursor-agent login' first.")
				return
			}
			var p struct {
				SessionID  string           `json:"sessionId"`
				Cwd        string           `json:"cwd"`
				MCPServers []map[string]any `json:"mcpServers"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			st := loadSession(p.SessionID)
			if st == nil {
				st = &fakeACPState{UUID: p.SessionID, Cwd: p.Cwd, Mode: "agent"}
			}
			if scenario == "parameterized" {
				// On restart, real cursor-agent acp defaults back to config unless re-applied.
				st.Model = "auto-smart"
				st.Effort = "low"
			}
			sessionMu.Lock()
			curSession = st
			sessionMu.Unlock()
			appendCursorACPTrace(traceFile, map[string]any{
				"event":              "session/load",
				"sessionId":          p.SessionID,
				"pid":                os.Getpid(),
				"persona_home":       os.Getenv("PERSONA_HOME"),
				"persona_session_id": os.Getenv("PERSONA_SESSION_ID"),
				"mcpServers":         p.MCPServers,
			})
			// Replay history via session/update before returning.
			for _, ev := range st.History {
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update":    ev,
					},
				})
			}
			loadResp := map[string]any{
				"modes":  map[string]any{"currentModeId": st.Mode},
				"models": map[string]any{"currentModelId": st.Model},
			}
			if scenario == "parameterized" && parameterizedPicker {
				loadResp["configOptions"] = buildParamConfigOptions(st)
			}
			replyOK(loadResp)

		case "session/set_mode":
			var p struct {
				SessionID string `json:"sessionId"`
				ModeID    string `json:"modeId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			appendCursorACPTrace(traceFile, map[string]any{"event": "session/set_mode", "modeId": p.ModeID})
			sessionMu.Lock()
			if curSession != nil {
				curSession.Mode = p.ModeID
				saveSession(curSession)
			}
			sessionMu.Unlock()
			replyOK(map[string]any{})

		case "session/set_model":
			var p struct {
				SessionID string `json:"sessionId"`
				ModelID   string `json:"modelId"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			appendCursorACPTrace(traceFile, map[string]any{"event": "session/set_model", "modelId": p.ModelID})
			sessionMu.Lock()
			if curSession != nil {
				curSession.Model = p.ModelID
				saveSession(curSession)
			}
			sessionMu.Unlock()
			replyOK(map[string]any{})

		case "session/set_config_option":
			var p struct {
				SessionID string `json:"sessionId"`
				ConfigID  string `json:"configId"`
				Value     string `json:"value"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			appendCursorACPTrace(traceFile, map[string]any{"event": "session/set_config_option", "configId": p.ConfigID, "value": p.Value})
			if p.ConfigID == "model" && os.Getenv("FAKE_CURSOR_ACP_REJECT_MODEL") == "1" {
				replyErr(-32602, "rejected model "+p.Value)
				return
			}
			sessionMu.Lock()
			var respOpts any = []any{}
			if curSession != nil {
				if p.ConfigID == "model" {
					curSession.Model = p.Value
					curSession.Context = ""
					// Real cursor-agent resets model-scoped thought_level when switching models
					// unless explicitly set next. Keep "medium" as the default for models with effort.
					if p.Value == "auto-smart" {
						curSession.Effort = ""
					} else {
						curSession.Effort = "medium"
					}
				} else if p.ConfigID == "context" {
					curSession.Context = p.Value
				} else {
					curSession.Effort = p.Value
				}
				saveSession(curSession)
				if scenario == "parameterized" && parameterizedPicker {
					respOpts = buildParamConfigOptions(curSession)
				}
			}
			sessionMu.Unlock()
			replyOK(map[string]any{"configOptions": respOpts})

		case "session/prompt":
			var p struct {
				SessionID string `json:"sessionId"`
				Prompt    []struct {
					Type     string `json:"type"`
					Text     string `json:"text"`
					Data     string `json:"data"`
					MimeType string `json:"mimeType"`
				} `json:"prompt"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			var text string
			var imgBlocks []map[string]any
			for _, b := range p.Prompt {
				if b.Type == "text" {
					text += b.Text
				} else if b.Type == "image" && b.Data != "" {
					mime := b.MimeType
					if mime == "" {
						mime = "image/png"
					}
					imgBlocks = append(imgBlocks, map[string]any{
						"type":     "image",
						"data":     b.Data,
						"mimeType": mime,
					})
				}
			}
			appendCursorACPTrace(traceFile, map[string]any{"event": "session/prompt", "text": text, "images": len(imgBlocks)})
			sessionMu.Lock()
			st := curSession
			sessionMu.Unlock()
			if st != nil {
				if text != "" {
					st.History = append(st.History, map[string]any{
						"sessionUpdate": "user_message_chunk",
						"content":       map[string]any{"type": "text", "text": text},
					})
				}
				for _, ib := range imgBlocks {
					st.History = append(st.History, map[string]any{
						"sessionUpdate": "user_message_chunk",
						"content":       ib,
					})
				}
			}

			switch {
			case strings.Contains(text, "RUN_PERM"):
				// Emit tool_call + tool_call_update carrying rawInput.command, then
				// request_permission WITHOUT rawInput and with a newline in toolCallId.
				// Use non-read-only commands (different on "second") to prove hub AlwaysKeys ("tool:Bash")
				// auto-approves subsequent Bash commands in the same session without mutating cli-config.json.
				cmd := "npm run build"
				if strings.Contains(text, "second") {
					cmd = "npm test"
				}
				callID := "call-bash\nwith-newline"
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update": map[string]any{
							"sessionUpdate": "tool_call",
							"toolCallId":    callID,
							"title":         "`" + cmd + "`",
							"kind":          "execute",
							"status":        "pending",
							"rawInput":      map[string]any{"command": cmd},
						},
					},
				})
				permResp := callClient("session/request_permission", map[string]any{
					"sessionId": p.SessionID,
					"toolCall": map[string]any{
						"toolCallId": callID,
						"title":      "`npm`",
						"kind":       "execute",
						"status":     "pending",
					},
					"options": []map[string]any{
						{"optionId": "allow-once", "name": "Allow Once", "kind": "allow_once"},
						{"optionId": "allow-always", "name": "Allow Always", "kind": "allow_always"},
						{"optionId": "reject-once", "name": "Reject", "kind": "reject_once"},
					},
				})
				appendCursorACPTrace(traceFile, map[string]any{"event": "perm_response", "result": permResp.Result})
				send(map[string]any{
					"jsonrpc": "2.0",
					"method":  "session/update",
					"params": map[string]any{
						"sessionId": p.SessionID,
						"update": map[string]any{
							"sessionUpdate": "tool_call_update",
							"toolCallId":    callID,
							"status":        "completed",
							"rawOutput":     map[string]any{"stdout": "M file.go"},
						},
					},
				})
				chunk := map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": "perm-done"},
				}
				send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": p.SessionID, "update": chunk}})
				if st != nil {
					st.History = append(st.History, chunk)
				}

			case strings.Contains(text, "ASK_PRIMARY"):
				resp := callClient("_cursor/ask_question", map[string]any{
					"toolCallId": "ask-1",
					"title":      "Pick stack",
					"questions": []map[string]any{
						{
							"id":            "q1",
							"prompt":        "Which format?",
							"allowMultiple": true,
							"options": []map[string]any{
								{"id": "opt-json", "label": "JSON"},
								{"id": "opt-yaml", "label": "YAML"},
							},
						},
					},
				})
				appendCursorACPTrace(traceFile, map[string]any{"event": "ask_primary_response", "result": resp.Result})

			case strings.Contains(text, "ASK_FALLBACK"):
				resp := callClient("session/request_permission", map[string]any{
					"sessionId": p.SessionID,
					"toolCall": map[string]any{
						"toolCallId": "ask-fb-1",
						"title":      "Choose deploy target",
						"kind":       "other",
						"status":     "pending",
						"content": []map[string]any{
							{"type": "content", "content": map[string]any{"type": "text", "text": "Where to deploy?"}},
						},
					},
					"options": []map[string]any{
						{"optionId": "env-staging", "name": "Staging", "kind": "allow_once"},
						{"optionId": "env-prod", "name": "Production", "kind": "allow_once"},
						{"optionId": "__ask_question_skip__", "name": "Skip", "kind": "reject_once"},
					},
				})
				appendCursorACPTrace(traceFile, map[string]any{"event": "ask_fallback_response", "result": resp.Result})

			case strings.Contains(text, "CREATE_PLAN"):
				resp := callClient("_cursor/create_plan", map[string]any{
					"toolCallId": "plan-1",
					"name":       "Migrate DB",
					"overview":   "Switch to pooled connections",
					"plan":       "1. Add pool\n2. Run tests",
					"todos":      []map[string]any{{"id": "t1", "content": "Add pool", "status": "pending"}},
				})
				appendCursorACPTrace(traceFile, map[string]any{"event": "create_plan_response", "result": resp.Result})

			case strings.Contains(text, "MULTI_CHUNK"):
				thought := map[string]any{
					"sessionUpdate": "agent_thought_chunk",
					"content":       map[string]any{"type": "text", "text": "Checking model and effort..."},
				}
				send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": p.SessionID, "update": thought}})
				chunks := []string{
					"Model: Gemini 4 Neon\n",
					"Effort: 0.50 (",
					"high)",
				}
				for _, c := range chunks {
					ev := map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": c},
					}
					send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": p.SessionID, "update": ev}})
				}
				if st != nil {
					st.History = append(st.History, thought, map[string]any{
						"sessionUpdate": "agent_message_chunk",
						"content":       map[string]any{"type": "text", "text": strings.Join(chunks, "")},
					})
				}

			case strings.Contains(text, "HOLD_UNTIL_CANCEL"):
				select {
				case <-cancelCh:
				case <-time.After(10 * time.Second):
				}
				saveSession(st)
				replyOK(map[string]any{"stopReason": "cancelled"})
				return

			case strings.Contains(text, "FAIL_USAGE_LIMIT"):
				saveSession(st)
				replyErr(-32000, "429 Too Many Requests: You've hit your usage limit.")
				return

			case strings.Contains(text, "FAIL_TRANSIENT"):
				saveSession(st)
				replyErr(-32000, "upstream 503 Service Unavailable")
				return

			case strings.Contains(text, "FAIL_AUTH"):
				saveSession(st)
				replyErr(-32000, "Authentication required. Please run 'cursor-agent login' first.")
				return

			default:
				replyText := "echo:" + text
				chunk := map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": replyText},
				}
				send(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{"sessionId": p.SessionID, "update": chunk}})
				if st != nil {
					st.History = append(st.History, chunk)
				}
			}

			saveSession(st)
			replyOK(map[string]any{"stopReason": "end_turn"})
		}
	}

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var msg cursor.EAcpRPCMessage
		if json.Unmarshal([]byte(line), &msg) != nil {
			continue
		}
		if msg.Method != "" && len(msg.ID) > 0 && string(msg.ID) != "null" {
			go handleClientRequest(msg)
			continue
		}
		if msg.Method == "session/cancel" {
			appendCursorACPTrace(traceFile, map[string]any{"event": "session/cancel"})
			select {
			case cancelCh <- struct{}{}:
			default:
			}
			continue
		}
		if len(msg.ID) > 0 {
			var id int64
			if json.Unmarshal(msg.ID, &id) == nil {
				pendingMu.Lock()
				ch := pendingServerReq[id]
				delete(pendingServerReq, id)
				pendingMu.Unlock()
				if ch != nil {
					ch <- msg
				}
			}
		}
	}
}

func readCursorACPTrace(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

func useFakeCursorACP(t *testing.T, cursorHome, scenario, uuid, traceFile string) {
	t.Helper()
	restore := setCursorACPCommandForTest(func(ctx context.Context, model string) (*exec.Cmd, error) {
		args := []string{"-test.run=^TestCursorACPHelperProcess$", "--"}
		if model != "" {
			args = append(args, "--model", model)
		}
		args = append(args, "acp")
		cmd := exec.CommandContext(ctx, os.Args[0], args...)
		cmd.Env = append(os.Environ(),
			"GO_WANT_FAKE_CURSOR_ACP=1",
			"FAKE_CURSOR_ACP_SCENARIO="+scenario,
			"FAKE_CURSOR_ACP_UUID="+uuid,
			"FAKE_CURSOR_ACP_TRACE="+traceFile,
			"PERSONA_CURSOR_HOME="+cursorHome,
			"HERDR_PANE_ID=%99",
			"HC_TERMINAL_ID=hc-1",
			"TMUX_PANE=%77",
		)
		return cmd, nil
	})
	t.Cleanup(restore)
}

func setCursorHookBuildForTest(fn func(context.Context, string) (string, error)) func() {
	return cursor.SetHookBuildForTest(fn)
}

func setCursorApprovalWaitForTest(d time.Duration) func() {
	return cursor.SetApprovalWaitForTest(d)
}

func setCursorWatchEveryForTest(d time.Duration) func() {
	return cursor.SetWatchEveryForTest(d)
}

type fakeACPState struct {
	UUID    string           `json:"uuid"`
	Cwd     string           `json:"cwd"`
	Model   string           `json:"model"`
	Mode    string           `json:"mode"`
	Effort  string           `json:"effort"`
	Context string           `json:"context"`
	History []map[string]any `json:"history"`
	Events  []map[string]any `json:"events"`
}

func appendCursorACPTrace(path string, entry map[string]any) {
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(entry)
	_, _ = f.Write(append(b, '\n'))
}

func setupCursorACPTestNode(t *testing.T, home string, onAsk func(proto.Interaction) proto.Resolution) (*Node, *RuntimeHost, *[]proto.Interaction, context.CancelFunc) {
	t.Helper()
	n, rh, asked, _, cleanup := setupCursorACPTestNodeWithEvents(t, home, onAsk)
	return n, rh, asked, cleanup
}

func setupCursorACPTestNodeWithEvents(t *testing.T, home string, onAsk func(proto.Interaction) proto.Resolution) (*Node, *RuntimeHost, *[]proto.Interaction, func() []cursorACPTestNotify, context.CancelFunc) {
	t.Helper()
	n, _ := testNode(t)
	n.home = home
	n.logger = log.New(io.Discard, "", 0)
	// shortTempDir: a unix socket path has a length limit (108 bytes on Linux), which a long test name under t.TempDir()
	// passes.
	runtimeSock := filepath.Join(shortTempDir(t), "runtime.sock")
	n.setCursorHistory(false)

	var askedMu sync.Mutex
	var asked []proto.Interaction
	var notifyMu sync.Mutex
	var notifies []cursorACPTestNotify

	// Wire a fake hub RPC peer so Node.ask forwards interaction.create cards to onAsk.
	nodeEnd, hubEnd := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())

	hubPeer := rpc.New("h", hubEnd)
	hubPeer.OnEvent = func(method string, params json.RawMessage) {
		notifyMu.Lock()
		notifies = append(notifies, cursorACPTestNotify{Method: method, Params: slices.Clone(params)})
		notifyMu.Unlock()
	}
	hubPeer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		if method == "interaction.create" {
			var wrap struct {
				Interaction proto.Interaction `json:"interaction"`
			}
			if err := json.Unmarshal(params, &wrap); err != nil {
				return nil, err
			}
			ix := wrap.Interaction
			askedMu.Lock()
			asked = append(asked, ix)
			askedMu.Unlock()
			if onAsk != nil {
				return onAsk(ix), nil
			}
			return proto.Resolution{Dismiss: true}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	go func() { _ = hubPeer.Serve(ctx, hubEnd) }()

	nodePeer := rpc.New("n", nodeEnd)
	nodePeer.OnRequest = n.handle
	go func() { _ = nodePeer.Serve(ctx, nodeEnd) }()
	n.peer = nodePeer

	rh, err := listenNodeTestRuntime(ctx, n, runtimeSock)
	if err != nil {
		cancel()
		t.Fatalf("listenNodeTestRuntime: %v", err)
	}
	n.runtimes = rh.reg
	n.runtimeHost = rh
	rh.setCursorACPBridge(true)

	// Wait for cursor-acp bridge to complete runtime.hello.
	pollCursorACPCondition(t, 5*time.Second, 15*time.Millisecond, func() bool {
		return n.runtimes.connected(cursor.ECursorACPRuntimeID)
	})

	cleanup := func() {
		rh.stopBridges()
		cancel()
		_ = nodeEnd.Close()
		_ = hubEnd.Close()
		rh.waitDone()
	}
	t.Cleanup(cleanup)
	getNotifies := func() []cursorACPTestNotify {
		notifyMu.Lock()
		defer notifyMu.Unlock()
		return slices.Clone(notifies)
	}
	return n, rh, &asked, getNotifies, cleanup
}

func setCursorACPCommandForTest(fn func(context.Context, string) (*exec.Cmd, error)) func() {
	return cursor.SetACPCommandForTest(fn)
}

func pollCursorACPCondition(t *testing.T, timeout, interval time.Duration, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ticker.C:
			if cond() {
				return
			}
		case <-timer.C:
			if cond() {
				return
			}
			t.Fatalf("condition not met within %s", timeout)
		}
	}
}

// setupCursorACPTestNode wires a Node + RuntimeHost + in-process cursorACPBridge
// connected over net.Pipe(), with a controllable hub interaction handler.
type cursorACPTestNotify struct {
	Method string
	Params json.RawMessage
}
