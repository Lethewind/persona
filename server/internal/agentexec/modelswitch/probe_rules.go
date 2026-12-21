package modelswitch

import (
	"errors"
	"strings"
)

// ForwardedModel verifies a launcher's argv forwards the requested --model
// without a fixed conflicting flag. It is pure argument classification.
func ForwardedModel(agent string, args []string, model string) error {
	if agent == "codex" {
		return nil // app-server's thread/turn fields override the CLI default.
	}
	matches := 0
	for i, arg := range args {
		if arg == "--model" || arg == "-m" {
			if i+1 < len(args) && args[i+1] == model {
				matches++
			} else {
				return errors.New("启动器固定了模型参数，不能覆盖具体模型")
			}
		}
		if strings.HasPrefix(arg, "--model=") {
			if strings.TrimPrefix(arg, "--model=") == model {
				matches++
			} else {
				return errors.New("启动器固定了模型参数，不能覆盖具体模型")
			}
		}
	}
	if matches == 0 {
		return errors.New("启动器没有可靠转发模型参数，请在模型供应商中修正它")
	}
	return nil
}
