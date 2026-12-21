package modelswitch

// LauncherModesDecision is the pure classification of the lock-held launcher
// switch decision. The root supplies the current ownership and pending state;
// the leaf returns the branch the Node should take.
type launcherModesDecision struct {
	Restarting bool

	OwnLauncher  string
	FromLauncher string
	Requested    string
	OffLauncher  bool
	Checked      bool

	HasWaiting      bool
	WaitingLauncher string
}

// LauncherModesDecision is the exported alias of launcherModesDecision.
type LauncherModesDecision = launcherModesDecision

// LauncherModesBranch is the resulting branch.
const (
	LauncherModesProceed = iota
	LauncherModesStale
	LauncherModesCancel
	LauncherModesBack
)

// DecideLauncherModes applies the exact stale/cancel/back predicates from
// Node.launcherModes after the write lock is taken.
func DecideLauncherModes(d LauncherModesDecision) int {
	back := d.Requested == d.OwnLauncher && d.OffLauncher && (!d.HasWaiting || d.WaitingLauncher == d.OwnLauncher)
	if d.FromLauncher != "" && d.FromLauncher != d.OwnLauncher {
		return LauncherModesStale
	}
	if (d.Requested != d.OwnLauncher || back) && !d.Checked {
		return LauncherModesStale
	}
	if d.Requested == d.OwnLauncher && !back {
		return LauncherModesCancel
	}
	return LauncherModesProceed
}
