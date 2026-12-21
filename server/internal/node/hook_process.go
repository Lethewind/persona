package node

import (
	"sync"

	"github.com/nwverse/persona/server/internal/hooks"
)

func newHookTurns() *hooks.Turns {
	return hooks.NewTurns(func(pid int, start string) bool { return processAlive(pid, start) && claudeCanBypass(pid) })
}

// sameProcess says whether pid is still the process that was seen with that start. Where the start is known it is the
// check against a reused pid (a different program with the old number); otherwise only whether the pid is alive.
func sameProcess(pid int, start string) bool {
	return hooks.ProcessAlive(pid, start, procStartMark, alive)
}

// processAliveFn is sameProcess; guarded by processAliveMu so tests swapping it in cleanup never race with
// background notifySessions goroutines reading it.
var (
	processAliveMu sync.RWMutex
	processAliveFn = sameProcess
)

func processAlive(pid int, start string) bool {
	processAliveMu.RLock()
	fn := processAliveFn
	processAliveMu.RUnlock()
	return fn(pid, start)
}

func swapProcessAlive(fn func(int, string) bool) func() {
	processAliveMu.Lock()
	was := processAliveFn
	processAliveFn = fn
	processAliveMu.Unlock()
	return func() {
		processAliveMu.Lock()
		processAliveFn = was
		processAliveMu.Unlock()
	}
}
