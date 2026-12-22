package runtimeextras

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

var agyAuthRequiredRe = lazyre.New(`(?i)\bauth(?:entication)?[ _-]required\b`)

// BackendStartGrace returns the cancel grace window held on a workspace-backed runtime session.start.
func BackendStartGrace(hasBackendLaunch bool) time.Duration {
	if hasBackendLaunch {
		return 2 * time.Second
	}
	return 0
}

// PickLauncher returns own when known and non-empty, or "agy" as the fallback Antigravity launcher name.
func PickLauncher(own string, known bool) string {
	if known {
		if trimmed := strings.TrimSpace(own); trimmed != "" {
			return trimmed
		}
	}
	return "agy"
}

// NormalizeAgyPreExecError preserves refusals that happen before an Antigravity prompt.
// For sign-in failures (including uncoded ACP -32000), expose only safe launcher
// metadata. Never downgrade evidence of possible delivery.
func NormalizeAgyPreExecError(isAgy bool, err error, launcher string) error {
	if !isAgy || err == nil {
		return err
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		return err
	}
	// Older companions refused these settings before session/prompt without
	// attaching a receipt. Leave all explicit delivery evidence untouched.
	if err == re && len(re.Data) == 0 && (re.Code == proto.CodeOrchestratorOverrideUnsupported || re.Code == "invalid_orchestrator_model") {
		return &rpc.Error{Code: re.Code, Message: re.Message, Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
	}
	if len(re.Data) > 0 {
		var meta struct {
			Delivered string `json:"delivered"`
		}
		if json.Unmarshal(re.Data, &meta) == nil && (meta.Delivered == "unknown" || meta.Delivered == "yes") {
			return err
		}
	}
	matched := proto.IsAgySignInRefusal(re.Code) ||
		(re.Code == "" && agyAuthRequiredRe.MatchString(re.Message))
	if !matched {
		return err
	}
	safe := proto.SignInLauncher(launcher)
	payload := map[string]any{
		"delivered": "none",
		"retryable": false,
	}
	msg := "Antigravity is not signed in on this computer; sign in before retrying. Nothing was sent."
	if safe != "" {
		payload["launcher"] = safe
		msg = fmt.Sprintf("Antigravity launcher %q is not signed in on this computer; sign in before retrying. Nothing was sent.", safe)
	}
	data, _ := json.Marshal(payload)
	return &rpc.Error{
		Code:    proto.CodeAgyNotLoggedIn,
		Message: msg,
		Data:    data,
	}
}
