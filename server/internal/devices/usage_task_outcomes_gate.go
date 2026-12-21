package devices

import "context"

// usageTaskOutcomesEnabled is checked after normal usage authorization.
// Read the manager's existing assistant profile, without a second independent
// setting. It is the single gate shared with the Hub dispatch assembly
// (contract batch 10; the file originated at 450fe242e3a and the usage backend
// owns it).
//
// The context is checked both before and after the Store read: a context that
// is cancelled while the read is in flight must still be treated as off, even
// if the Store call returns a value without an error or the cancellation is
// observed only after it returns. Any missing/non-boolean/read failure is off.
func (d *Devices) usageTaskOutcomesEnabled(ctx context.Context) bool {
	if d.opts.Store == nil || ctx.Err() != nil {
		return false
	}
	var profile struct {
		Enabled bool `json:"usage_task_outcomes"`
	}
	found, err := d.opts.Store.Setting(ctx, "assistant", &profile)
	// Re-check after the read so a cancellation during the read cannot let a
	// concurrently committed true value through.
	if ctx.Err() != nil {
		return false
	}
	return err == nil && found && profile.Enabled
}
