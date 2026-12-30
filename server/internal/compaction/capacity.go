package compaction

import (
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

func SmallerCapacity(a, b int) int {
	if b > 0 && (a <= 0 || b < a) {
		return b
	}
	return a
}

func ContextLimit(s string) int {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

var codexContextLimit = lazyre.New(`(?m)^\s*model_context_window\s*=\s*([0-9][0-9_]*)\s*(?:#.*)?$`)

func CodexCapacity(args []string) int {
	capacity := 0
	for i, arg := range args {
		if (arg == "-c" || arg == "--config") && i+1 < len(args) {
			arg = args[i+1]
		} else if v, ok := strings.CutPrefix(arg, "--config="); ok {
			arg = v
		}
		for _, m := range codexContextLimit.FindAllStringSubmatch(arg, -1) {
			capacity = SmallerCapacity(capacity, ContextLimit(strings.ReplaceAll(m[1], "_", "")))
		}
	}
	return capacity
}
