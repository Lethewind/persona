package assistant

// SettingsEnvReader reads the stringified "env" object of a Claude settings or
// launcher file. The node root supplies the real JSON reader; the leaf never
// holds an untyped map payload.
type SettingsEnvReader func(arg, cwd, home string) (map[string]string, error)

// SettingsCompaction reads the compaction window/capacity a settings file
// declares. A missing/unreadable file yields zero values.
func SettingsCompaction(arg, cwd, home string, read SettingsEnvReader) (window, capacity int) {
	if arg == "" || read == nil {
		return 0, 0
	}
	env, err := read(arg, cwd, home)
	if err != nil {
		return 0, 0
	}
	return ContextLimit(env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]), ContextLimit(env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"])
}

// CapWindow holds an eligible conversation to the manager window when the
// launcher declares a larger one. It returns the effective window and whether
// Persona pins it.
func CapWindow(declared, managerWindow int, eligible bool) (window int, pinWindow bool) {
	if eligible && managerWindow > 0 && (declared == 0 || declared > managerWindow) {
		return managerWindow, true
	}
	return declared, false
}
