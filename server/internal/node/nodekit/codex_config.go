package nodekit

import (
	"context"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
)

// CodexThreadConfig sets the shell and compaction defaults shared by start and resume.
func CodexThreadConfig(compactLimit int, compactPrompt string) map[string]any {
	config := map[string]any{
		"shell_environment_policy.inherit":                 "all",
		"shell_environment_policy.ignore_default_excludes": true,
	}
	if compactLimit > 0 {
		config["model_auto_compact_token_limit"] = compactLimit
	}
	if compactPrompt != "" {
		config["compact_prompt"] = compactPrompt
	}
	return config
}

// AssistantMCPEnv pins Persona's socket root for MCP clients that sanitize the
// parent environment. The process key still resolves to this node's conversation.
func AssistantMCPEnv(id, home string) map[string]string {
	env := map[string]string{"PERSONA_ASSISTANT": "1", "PERSONA_SESSION_ID": id}
	if home != "" {
		env["PERSONA_HOME"] = home
	}
	return env
}

// CodexRoutineScope identifies the read-only tool set. Thread config is fixed for the lifetime of the app-server. Changes of
// scope use the same idle-only restart path as other tool-set changes.
func CodexRoutineScope(readOnly, strict bool, role, routine string) string {
	// A manual follow-up can keep the routine's attribution. Only the
	// scheduler's task_execution flag requests its execution privileges.
	if strict && readOnly && role == "routine" {
		return routine
	}
	return ""
}

func CodexAssistantServers(canonicalOnly bool) []string {
	names := []string{"persona"}
	if !canonicalOnly {
		names = append(names, compat.MCPServer)
	}
	return names
}

func CodexAssistantConfig(config map[string]any, servers []string, binary string, env map[string]string, timeout int, routine string) map[string]any {
	for _, server := range servers {
		prefix := "mcp_servers." + server + "."
		config[prefix+"command"] = binary
		config[prefix+"args"] = []string{"mcp"}
		// Codex can reject unannotated calls under read-only + never
		// before the node sees an approval request. Grant only named
		// direct operations on the scoped, built-in server.
		serverEnv := env
		if routine != "" && server == "persona" {
			serverEnv = make(map[string]string, len(env)+1)
			maps.Copy(serverEnv, env)
			serverEnv[assistantwire.CodexReadonlyRoutineEnv] = "1"
			for _, name := range assistantwire.CodexReadonlyRoutineTools() {
				config[prefix+"tools."+name+".approval_mode"] = "approve"
			}
		}
		config[prefix+"env"] = serverEnv
		config[prefix+"tool_timeout_sec"] = timeout
		config[prefix+"startup_timeout_sec"] = 30
	}
	return config
}

// DefaultMainToolOutput bounds model-visible results in the long-lived main thread.
// Ask the running server so launcher, profile and workspace overrides all win.
// An unsupported or delayed config read leaves the runtime's policy alone.
func DefaultMainToolOutput(ctx context.Context, cwd string, config map[string]any, call func(context.Context, string, any, any) error) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var reply struct {
		Config *struct {
			Limit *int `json:"tool_output_token_limit"`
		}
	}
	if err := call(ctx, "config/read", map[string]any{"cwd": cwd}, &reply); err != nil || reply.Config == nil || reply.Config.Limit != nil {
		return
	}
	config["tool_output_token_limit"] = 4096
}

// PrepareScheduledCodex makes the empty start recoverable before the scheduler gets its ID.
// A full read persists paginated history without taking ownership of the thread's title.
func PrepareScheduledCodex(ctx context.Context, raw, model string, call func(context.Context, string, any, any) error, missing func(error) bool, resumable func() bool) error {
	if resumable() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	err := call(ctx, "thread/read", map[string]any{"threadId": raw, "includeTurns": true}, nil)
	// Some versions save the rollout but cannot list turns until a settings event.
	// As in terminal startup, reapply only the active model on that specific failure.
	if err != nil && (!missing(err) || !strings.Contains(err.Error(), "list_turns") || model == "") {
		return err
	}
	if !resumable() {
		return errors.New("Codex did not persist the scheduled thread for resume")
	}
	if err != nil {
		return call(ctx, "thread/settings/update", map[string]any{"threadId": raw, "model": model}, nil)
	}
	return nil
}

// RetryCodexResume retries only a writer conflict before dispatch. Never retry turn/start.
func RetryCodexResume(ctx context.Context, err error, conflict func(error) error, resume func(context.Context) error) error {
	busy := conflict(err)
	if busy == nil {
		return err
	}
	retry, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	for _, delay := range [...]time.Duration{100 * time.Millisecond, 200 * time.Millisecond} {
		select {
		case <-retry.Done():
			return busy
		case <-time.After(delay):
		}
		err = resume(retry)
		if busy = conflict(err); busy == nil {
			return err
		}
	}
	return busy
}
